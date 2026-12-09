package connectors

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/rangka-os/rangka-os/kernel/internal/files"
	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// SFTP connectors (contract 0093 §6): a connector with a top-level sftp: block names one SFTP server, and its actions
// say sftp: put | get | list | move | delete instead of request:. A list action is what a poll trigger calls: its
// answer {files, cursor} goes through for_each, emit, dedupe and cursor: like an HTTP answer. Every connection dials
// through the egress policy, the server's host key must match a pinned key, only the sftp subsystem is opened, and
// every remote path is relative to the connector's root without "..".

// SFTP error codes (contract 0093 §6); none is retried.
var (
	ErrSFTPConfig     = errors.New("sftp_config")
	ErrSFTPHostKey    = errors.New("sftp_host_key")
	ErrSFTPAuth       = errors.New("sftp_auth")
	ErrSFTPPath       = errors.New("sftp_path")
	ErrSFTPInput      = errors.New("sftp_input")
	ErrSFTPNotFound   = errors.New("sftp_not_found")
	ErrSFTPExists     = errors.New("sftp_exists")
	ErrSFTPPermission = errors.New("sftp_permission")
	ErrSFTPTooLarge   = errors.New("sftp_too_large")
)

// Limits of contract 0093 §6.
const (
	sftpMaxFile     = 50 << 20
	sftpMaxText     = 1 << 20
	sftpMaxEntries  = 5000
	sftpListLimit   = 100
	sftpMaxPath     = 1024
	sftpDialTimeout = 30 * time.Second
	sftpHandshake   = 30 * time.Second
	sftpCallTimeout = 5 * time.Minute
)

// sftpOp is an action's sftp: (put, get, list, move, delete), "" for any other action.
func sftpOp(a map[string]any) string { return meta.Str(a, "sftp") }

func sftpBad(kind error, format string, args ...any) error {
	return &jobs.Permanent{Err: fmt.Errorf("%w: "+format, append([]any{kind}, args...)...)}
}

// sftpSetup is a connector's sftp: block rendered for one org, in memory only.
type sftpSetup struct {
	host     string
	port     int
	username string
	auth     []ssh.AuthMethod
	pins     *hostPins
	root     string
	scrub    *Scrubber
}

func (s *sftpSetup) addr() string { return net.JoinHostPort(s.host, strconv.Itoa(s.port)) }

// renderSFTP fills the connector's sftp: block with the org's auth values and the settings (contract 0093 §6).
func (r *Resolver) renderSFTP(ctx context.Context, org, connector string, c map[string]any) (*sftpSetup, error) {
	spec := meta.AsMap(c["sftp"])
	if spec == nil {
		return nil, sftpBad(ErrSFTPConfig, "connector %s has no sftp: block", connector)
	}
	scrub, err := r.Scrubber(ctx, org, connector)
	if err != nil {
		return nil, err
	}
	set := settings(c)
	sec := secretFields(c)
	var lookupErr error
	unset := func(field string) {
		if fieldRequired(c, field) && lookupErr == nil {
			lookupErr = fmt.Errorf("%w: %s.%s is not set", ErrNeedsAuth, connector, field)
		}
	}
	lookup := func(name string, _, _ bool) (any, bool) {
		head, rest, dotted := strings.Cut(name, ".")
		switch {
		case dotted && head == "auth":
			val, have, err := r.authValue(ctx, org, connector, rest)
			if err != nil {
				lookupErr = err
				return nil, false
			}
			if !have || val == "" {
				unset(rest)
				return nil, false
			}
			return val, true
		case dotted && head == "settings":
			v, ok := set[rest]
			return v, ok && v != nil
		case !dotted:
			v, ok := set[name]
			return v, ok && v != nil
		}
		return nil, false
	}
	val := func(k string) string {
		v := template(spec[k], false, lookup)
		if v == nil {
			return ""
		}
		return strings.TrimSpace(fmt.Sprint(v))
	}
	// a credential is exactly one secret auth field, read whole (a PEM key keeps its line breaks)
	secretOf := func(k string) (string, bool, error) {
		raw, present := spec[k]
		if !present {
			return "", false, nil
		}
		s, _ := raw.(string)
		m := placeholder.FindStringSubmatch(s)
		field, isAuth := "", false
		if m != nil && m[0] == s {
			field, isAuth = strings.CutPrefix(m[1], "auth.")
		}
		if !isAuth || !sec[field] {
			return "", false, sftpBad(ErrSFTPConfig, "sftp.%s of %s must be {auth.<secret field>}", k, connector)
		}
		v, have, err := r.authValue(ctx, org, connector, field)
		if err != nil {
			return "", false, err
		}
		if !have || v == "" {
			unset(field)
			return "", false, nil
		}
		return v, true, nil
	}
	out := &sftpSetup{scrub: scrub, port: 22}
	out.host = strings.ToLower(val("host"))
	out.username = val("username")
	out.root = val("root")
	if p := val("port"); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 || n > 65535 {
			return nil, sftpBad(ErrSFTPConfig, "port %q is not a number", p)
		}
		out.port = n
	}
	if strings.Contains("/"+out.root+"/", "/../") || strings.ContainsAny(out.root, "\x00\\") {
		return nil, sftpBad(ErrSFTPConfig, "root %q may not hold ..", out.root)
	}
	pw, hasPW, err := secretOf("password")
	if err != nil {
		return nil, err
	}
	key, hasKey, err := secretOf("private_key")
	if err != nil {
		return nil, err
	}
	pass, hasPass, err := secretOf("passphrase")
	if err != nil {
		return nil, err
	}
	hostKey := val("host_key")
	if lookupErr != nil {
		return nil, lookupErr
	}
	if _, p := spec["password"]; p {
		if _, k := spec["private_key"]; k {
			return nil, sftpBad(ErrSFTPConfig, "sftp has both password and private_key: use one")
		}
	}
	switch {
	case hasKey:
		var signer ssh.Signer
		if hasPass {
			signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(key), []byte(pass))
		} else {
			signer, err = ssh.ParsePrivateKey([]byte(key))
		}
		if err != nil {
			// never the key's text, nor the parser's message about it
			return nil, sftpBad(ErrSFTPConfig, "private_key is not a PEM private key the kernel reads (OpenSSH, PKCS#1, PKCS#8 or SEC1; Ed25519, ECDSA or RSA), or its passphrase is wrong")
		}
		if ck, ok := signer.PublicKey().(ssh.CryptoPublicKey); ok {
			if rk, ok := ck.CryptoPublicKey().(*rsa.PublicKey); ok && rk.N.BitLen() < 2048 {
				return nil, sftpBad(ErrSFTPConfig, "private_key is RSA of %d bits: use 2048 or more", rk.N.BitLen())
			}
		}
		out.auth = []ssh.AuthMethod{ssh.PublicKeys(signer)}
	case hasPW:
		out.auth = []ssh.AuthMethod{ssh.Password(pw), ssh.KeyboardInteractive(passwordPrompts(pw))}
	default:
		if _, p := spec["password"]; !p {
			if _, k := spec["private_key"]; !k {
				return nil, sftpBad(ErrSFTPConfig, "sftp needs password or private_key")
			}
		}
		return nil, fmt.Errorf("%w: %s has no sftp credential set", ErrNeedsAuth, connector)
	}
	if out.host == "" {
		return nil, fmt.Errorf("%w: %s has no sftp host", ErrNeedsAuth, connector)
	}
	if out.username == "" {
		return nil, fmt.Errorf("%w: %s has no sftp username", ErrNeedsAuth, connector)
	}
	if hostKey == "" {
		if _, ok := spec["host_key"]; !ok {
			return nil, sftpBad(ErrSFTPConfig, "sftp.host_key is required: pin the server's key")
		}
		return nil, fmt.Errorf("%w: %s has no sftp host key", ErrNeedsAuth, connector)
	}
	if out.pins, err = parseHostKeys(hostKey); err != nil {
		return nil, err
	}
	// the host gets the credential: when the connector declares hosts:, it must be one of them
	_, declared := c["hosts"].([]any)
	if !declared {
		_, declared = meta.AsMap(c["experimental"])["hosts"].([]any)
	}
	if declared && !allowedHosts(c)[out.host] {
		return nil, fmt.Errorf("%w: %s may not send its credential to %s", ErrHostRefused, connector, out.host)
	}
	return out, nil
}

// hostPins are the pinned host keys: SHA256 fingerprints, and the key types when every entry is a whole public key.
type hostPins struct {
	fps   map[string]bool
	algos []string
}

// parseHostKeys reads host_key: SHA256:<base64> fingerprints or "<type> <base64> [comment]" lines, separated by
// commas or new lines (contract 0093 §6).
func parseHostKeys(s string) (*hostPins, error) {
	p := &hostPins{fps: map[string]bool{}}
	onlyKeys := true
	var algos []string
	for _, e := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		if fp, ok := strings.CutPrefix(e, "SHA256:"); ok {
			b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(fp, "="))
			if err != nil || len(b) != sha256.Size {
				return nil, sftpBad(ErrSFTPConfig, "host_key %q is not a SHA256 fingerprint", e)
			}
			p.fps["SHA256:"+base64.RawStdEncoding.EncodeToString(b)] = true
			onlyKeys = false
			continue
		}
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(e))
		if err != nil {
			return nil, sftpBad(ErrSFTPConfig, "host_key %q is neither SHA256:<fingerprint> nor a public key line (an MD5 fingerprint is not accepted)", cutText(e, 60))
		}
		p.fps[ssh.FingerprintSHA256(key)] = true
		if key.Type() == ssh.KeyAlgoRSA {
			algos = append(algos, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256)
		} else {
			algos = append(algos, key.Type())
		}
	}
	if len(p.fps) == 0 {
		return nil, sftpBad(ErrSFTPConfig, "host_key is empty")
	}
	if onlyKeys {
		p.algos = algos
	}
	return p, nil
}

func cutText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// check is the host key callback: a key that matches no pin is refused, naming what the server offered.
func (p *hostPins) check(_ string, _ net.Addr, key ssh.PublicKey) error {
	fp := ssh.FingerprintSHA256(key)
	if p.fps[fp] {
		return nil
	}
	return fmt.Errorf("%w: the server offered %s %s, which is not a pinned host_key; compare it with the fingerprint your provider publishes before you pin it", ErrSFTPHostKey, key.Type(), fp)
}

// passwordPrompts answers keyboard-interactive only when every prompt asks for a password with echo off (contract 0093
// §6); any other prompt (a one-time code, a question) is refused, so the password never answers it.
func passwordPrompts(pw string) ssh.KeyboardInteractiveChallenge {
	return func(_, _ string, qs []string, echos []bool) ([]string, error) {
		ans := make([]string, len(qs))
		for i, q := range qs {
			if (i < len(echos) && echos[i]) || !strings.Contains(strings.ToLower(q), "password") {
				return nil, errors.New("keyboard-interactive prompt is not a password prompt")
			}
			ans[i] = pw
		}
		return ans, nil
	}
}

// dialer dials through the egress policy (a company connector always as public).
func (rt *Runtime) dialer(connector string, timeout time.Duration) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return rt.dialerFor(meta.IsCompanyConnector(connector), timeout)
}

// dialerFor is dialer with the policy chosen by the caller: public for a company connector and for a server from an
// any_domain pattern (contract 0082 §4).
func (rt *Runtime) dialerFor(public bool, timeout time.Duration) func(ctx context.Context, network, addr string) (net.Conn, error) {
	e := rt.Egress
	if public {
		e = e.forCompany()
	}
	d := &net.Dialer{Timeout: timeout}
	if e.Public {
		d.Control = e.control
	}
	if e.lookup == nil {
		return d.DialContext
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if net.ParseIP(host) == nil {
			addrs, err := e.lookup(ctx, host)
			if err != nil || len(addrs) == 0 {
				return nil, fmt.Errorf("lookup %s: %v", host, err)
			}
			addr = net.JoinHostPort(addrs[0], port)
		}
		return d.DialContext(ctx, network, addr)
	}
}

// sftpConnect opens one SSH connection and its sftp subsystem; close ends both.
// sftpListBytes bounds how many bytes of directory listing one list reads (contract 0093 §6, with 5,000 entries).
var sftpListBytes int64 = 8 << 20

// sftpClient is an open sftp session with a meter on the bytes the server sends, so a listing stops early.
type sftpClient struct {
	*sftp.Client
	meter *byteMeter
}

// byteMeter counts the bytes read from the server; past limit (when set) it calls over once.
type byteMeter struct {
	r     io.Reader
	n     atomic.Int64
	limit atomic.Int64
	mu    sync.Mutex
	over  func()
}

func (m *byteMeter) Read(p []byte) (int, error) {
	n, err := m.r.Read(p)
	if total := m.n.Add(int64(n)); n > 0 {
		if l := m.limit.Load(); l > 0 && total > l {
			m.mu.Lock()
			f := m.over
			m.over = nil
			m.mu.Unlock()
			if f != nil {
				f()
			}
		}
	}
	return n, err
}

// budget starts counting: over is called once more than limit bytes arrive; the returned stop ends the count.
func (m *byteMeter) budget(limit int64, over func()) (stop func()) {
	m.mu.Lock()
	m.over = over
	m.mu.Unlock()
	m.n.Store(0)
	m.limit.Store(limit)
	return func() {
		m.limit.Store(0)
		m.mu.Lock()
		m.over = nil
		m.mu.Unlock()
	}
}

func sftpConnect(ctx context.Context, s *sftpSetup, dial func(ctx context.Context, network, addr string) (net.Conn, error)) (*sftpClient, func(), error) {
	conn, err := dial(ctx, "tcp", s.addr())
	if err != nil {
		return nil, nil, err
	}
	conn.SetDeadline(time.Now().Add(sftpHandshake))
	accepted := false // the host key matched: a failure after this is the login (contract 0093 §6)
	cfg := &ssh.ClientConfig{
		User: s.username,
		Auth: s.auth,
		HostKeyCallback: func(h string, a net.Addr, k ssh.PublicKey) error {
			err := s.pins.check(h, a, k)
			accepted = err == nil
			return err
		},
		HostKeyAlgorithms: s.pins.algos,
		Timeout:           sftpDialTimeout,
	}
	cc, chans, reqs, err := ssh.NewClientConn(conn, s.addr(), cfg)
	if err != nil {
		conn.Close()
		if errors.Is(err, ErrSFTPHostKey) {
			return nil, nil, &jobs.Permanent{Err: unwrapHandshake(err)}
		}
		if accepted {
			// x/crypto gives no error type for a refused login, and a server may end it with an unexpected message:
			// once the pinned key was accepted, any failure is the login, never retried (repeated wrong logins lock
			// bank accounts)
			return nil, nil, &jobs.Permanent{Err: fmt.Errorf("%w: %w: the server refused the login of %s", ErrNeedsAuth, ErrSFTPAuth, s.username)}
		}
		return nil, nil, err
	}
	// the whole call, from here, has one deadline; a cancelled job closes the connection
	conn.SetDeadline(time.Now().Add(sftpCallTimeout))
	client := ssh.NewClient(cc, chans, reqs) // channels the server opens are refused, its requests discarded
	sess, err := client.NewSession()
	if err != nil {
		client.Close()
		return nil, nil, err
	}
	if err := sess.RequestSubsystem("sftp"); err != nil { // the sftp subsystem only: never a shell or exec
		client.Close()
		return nil, nil, err
	}
	wr, err1 := sess.StdinPipe()
	rd, err2 := sess.StdoutPipe()
	if err1 != nil || err2 != nil {
		client.Close()
		return nil, nil, errors.Join(err1, err2)
	}
	meter := &byteMeter{r: rd}
	pc, err := sftp.NewClientPipe(meter, wr)
	if err != nil {
		client.Close()
		return nil, nil, err
	}
	sc := &sftpClient{Client: pc, meter: meter}
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			client.Close()
		case <-done:
		}
	}()
	return sc, func() { close(done); sc.Close(); client.Close() }, nil
}

// unwrapHandshake keeps the host key message without the "ssh: handshake failed" prefix.
func unwrapHandshake(err error) error {
	for e := err; e != nil; e = errors.Unwrap(e) {
		if strings.HasPrefix(e.Error(), ErrSFTPHostKey.Error()) {
			return e
		}
	}
	return err
}

// sftpPath turns an input path into the remote path inside root (contract 0093 §6): relative, no "..", no control
// characters, no backslash; "." only where dot is allowed (a list folder).
func sftpPath(root, p string, dot bool) (rel, full string, err error) {
	if p == "" || len(p) > sftpMaxPath {
		return "", "", sftpBad(ErrSFTPPath, "a path is 1 to %d bytes", sftpMaxPath)
	}
	if !utf8.ValidString(p) || strings.ContainsAny(p, "\\") || strings.HasPrefix(p, "/") {
		return "", "", sftpBad(ErrSFTPPath, "path %q must be relative, without a backslash", p)
	}
	for _, r := range p {
		// C0, DEL and C1 controls, and bidi controls that make a name read otherwise in the audit and the UI
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return "", "", sftpBad(ErrSFTPPath, "path %q holds a control or bidi character", p)
		}
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", "", sftpBad(ErrSFTPPath, "path %q may not hold ..", p)
		}
	}
	rel = path.Clean(p)
	if rel == "." && !dot {
		return "", "", sftpBad(ErrSFTPPath, "path %q names no file", p)
	}
	if root == "" {
		return rel, rel, nil
	}
	return rel, path.Join(root, rel), nil
}

// sftpFiles is where get stores a file and put reads one: the org's attachments (contract 0011).
type sftpFiles interface {
	open(ctx context.Context, id string) (*sftpSource, error)
	store(ctx context.Context, remote, name string, data []byte) (map[string]any, error)
}

// sftpSource is an attachment put sends.
type sftpSource struct {
	name   string
	size   int64
	sha256 string
	r      io.ReadCloser
}

// sftpRemoteErr maps a server status to a code: missing and permission are not retried, the rest is.
func sftpRemoteErr(err error, what string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return sftpBad(ErrSFTPNotFound, "%s does not exist", what)
	case errors.Is(err, fs.ErrPermission):
		return sftpBad(ErrSFTPPermission, "%s: permission denied", what)
	}
	return fmt.Errorf("%s: %v", what, err)
}

func inBool(in map[string]any, k string, def bool) (bool, error) {
	switch v := in[k].(type) {
	case nil:
		return def, nil
	case bool:
		return v, nil
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "":
			return def, nil
		case "true", "yes", "1":
			return true, nil
		case "false", "no", "0":
			return false, nil
		}
	}
	return false, sftpBad(ErrSFTPInput, "%s must be true or false", k)
}

func inText(in map[string]any, k string) string {
	if v, ok := in[k]; ok && v != nil {
		return fmt.Sprint(v)
	}
	return ""
}

// sftpDo runs one operation on an open client (contract 0093 §6). data is what the audit row keeps.
func sftpDo(ctx context.Context, cl *sftpClient, root, op string, in map[string]any, fl sftpFiles, now time.Time) (map[string]any, map[string]any, error) {
	switch op {
	case "put":
		return sftpPut(ctx, cl, root, in, fl)
	case "get":
		return sftpGet(ctx, cl, root, in, fl)
	case "list":
		return sftpList(ctx, cl, root, in, now)
	case "move":
		return sftpMove(cl.Client, root, in)
	case "delete":
		return sftpDelete(cl.Client, root, in)
	}
	return nil, nil, sftpBad(ErrSFTPConfig, "sftp: %q (use put, get, list, move or delete)", op)
}

func attachmentID(v any) string {
	if m := meta.AsMap(v); m != nil {
		return meta.Str(m, "id")
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func sftpPut(ctx context.Context, cl *sftpClient, root string, in map[string]any, fl sftpFiles) (map[string]any, map[string]any, error) {
	rel, full, err := sftpPath(root, inText(in, "path"), false)
	if err != nil {
		return nil, nil, err
	}
	overwrite, err := inBool(in, "overwrite", false)
	if err != nil {
		return nil, nil, err
	}
	atomic, err := inBool(in, "atomic", true)
	if err != nil {
		return nil, nil, err
	}
	fileID, text := attachmentID(in["file"]), in["text"]
	if (fileID == "") == (text == nil) {
		return nil, nil, sftpBad(ErrSFTPInput, "put takes exactly one of file and text")
	}
	var src io.Reader
	var size int64
	var sum string
	if fileID != "" {
		if fl == nil {
			return nil, nil, sftpBad(ErrSFTPInput, "attachments are off on this site (files disabled)")
		}
		f, err := fl.open(ctx, fileID)
		if err != nil {
			return nil, nil, err
		}
		defer f.r.Close()
		if f.size > sftpMaxFile {
			return nil, nil, sftpBad(ErrSFTPTooLarge, "file %s is over %d MB", fileID, sftpMaxFile>>20)
		}
		src, size, sum = io.LimitReader(f.r, sftpMaxFile+1), f.size, f.sha256
	} else {
		switch text.(type) {
		case map[string]any, []any:
			return nil, nil, sftpBad(ErrSFTPInput, "text is a map or a list, not text")
		}
		b := []byte(fmt.Sprint(text))
		if len(b) > sftpMaxText {
			return nil, nil, sftpBad(ErrSFTPTooLarge, "text is over %d bytes", sftpMaxText)
		}
		h := sha256.Sum256(b)
		src, size, sum = bytes.NewReader(b), int64(len(b)), hex.EncodeToString(h[:])
	}
	answer := func(already bool) (map[string]any, map[string]any, error) {
		return map[string]any{"path": rel, "size": size, "sha256": sum, "already": already},
			map[string]any{"op": "put", "path": rel, "size": size, "already": already, "summary": "put " + rel}, nil
	}
	if fi, err := cl.Stat(full); err == nil {
		if !fi.Mode().IsRegular() {
			return nil, nil, sftpBad(ErrSFTPExists, "%s exists and is not a file", rel)
		}
		if !overwrite {
			// a retry after a lost answer finds its own file: same size and same SHA-256
			if fi.Size() == size && size <= sftpMaxFile {
				if rs, err := remoteSum(cl.Client, full); err == nil && rs == sum {
					return answer(true)
				}
			}
			return nil, nil, sftpBad(ErrSFTPExists, "%s already exists (overwrite is false)", rel)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, sftpRemoteErr(err, rel)
	}
	if !atomic {
		flags := os.O_WRONLY | os.O_CREATE | os.O_TRUNC
		if !overwrite {
			flags = os.O_WRONLY | os.O_CREATE | os.O_EXCL
		}
		if err := writeRemote(cl.Client, full, flags, src); err != nil {
			return nil, nil, err
		}
		return answer(false)
	}
	var rnd [4]byte
	rand.Read(rnd[:])
	tmp := path.Join(path.Dir(full), "."+path.Base(full)+"."+hex.EncodeToString(rnd[:])+".part")
	if err := writeRemote(cl.Client, tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, src); err != nil {
		cl.Remove(tmp)
		return nil, nil, err
	}
	var rerr error
	if overwrite {
		if _, ok := cl.HasExtension("posix-rename@openssh.com"); ok {
			rerr = cl.PosixRename(tmp, full)
		} else {
			if err := cl.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
				rerr = err
			}
			if rerr == nil {
				rerr = cl.Rename(tmp, full)
			}
		}
	} else {
		rerr = cl.Rename(tmp, full)
	}
	if rerr != nil {
		cl.Remove(tmp)
		if _, err := cl.Stat(full); err == nil && !overwrite {
			return nil, nil, sftpBad(ErrSFTPExists, "%s already exists (overwrite is false)", rel)
		}
		return nil, nil, sftpRemoteErr(rerr, rel)
	}
	return answer(false)
}

func writeRemote(cl *sftp.Client, p string, flags int, src io.Reader) error {
	f, err := cl.OpenFile(p, flags)
	if err != nil {
		if errors.Is(err, fs.ErrExist) || errors.Is(err, os.ErrExist) {
			return sftpBad(ErrSFTPExists, "%s already exists", p)
		}
		return sftpRemoteErr(err, p)
	}
	n, err := io.Copy(f, src)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > sftpMaxFile {
		return sftpBad(ErrSFTPTooLarge, "over %d MB", sftpMaxFile>>20)
	}
	if err != nil {
		return sftpRemoteErr(err, p)
	}
	return nil
}

func remoteSum(cl *sftp.Client, p string) (string, error) {
	f, err := cl.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, sftpMaxFile+1)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func modified(fi fs.FileInfo) string { return fi.ModTime().UTC().Format(time.RFC3339) }

func sftpGet(ctx context.Context, cl *sftpClient, root string, in map[string]any, fl sftpFiles) (map[string]any, map[string]any, error) {
	rel, full, err := sftpPath(root, inText(in, "path"), false)
	if err != nil {
		return nil, nil, err
	}
	as := strings.ToLower(strings.TrimSpace(inText(in, "as")))
	if as == "" {
		as = "attachment"
	}
	if as != "attachment" && as != "text" {
		return nil, nil, sftpBad(ErrSFTPInput, "as is attachment or text, not %q", as)
	}
	fi, err := cl.Stat(full)
	if err != nil {
		return nil, nil, sftpRemoteErr(err, rel)
	}
	if !fi.Mode().IsRegular() {
		return nil, nil, sftpBad(ErrSFTPInput, "%s is not a file", rel)
	}
	limit := int64(sftpMaxFile)
	if as == "text" {
		limit = sftpMaxText
	}
	if fi.Size() > limit {
		return nil, nil, sftpBad(ErrSFTPTooLarge, "%s is %d bytes (at most %d)", rel, fi.Size(), limit)
	}
	f, err := cl.Open(full)
	if err != nil {
		return nil, nil, sftpRemoteErr(err, rel)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	f.Close()
	if err != nil {
		return nil, nil, sftpRemoteErr(err, rel)
	}
	if int64(len(data)) > limit {
		return nil, nil, sftpBad(ErrSFTPTooLarge, "%s grew over %d bytes", rel, limit)
	}
	name := files.SafeFilename(path.Base(rel))
	out := map[string]any{"path": rel, "name": name, "size": int64(len(data)), "modified": modified(fi)}
	if as == "text" {
		if !utf8.Valid(data) {
			return nil, nil, sftpBad(ErrSFTPInput, "%s is not UTF-8 text", rel)
		}
		out["text"] = string(data)
	} else {
		if fl == nil {
			return nil, nil, sftpBad(ErrSFTPInput, "attachments are off on this site (files disabled)")
		}
		att, err := fl.store(ctx, rel, name, data)
		if err != nil {
			return nil, nil, err
		}
		out["attachment"] = att
	}
	return out, map[string]any{"op": "get", "path": rel, "size": len(data), "summary": "get " + rel}, nil
}

func fileHash(fi fs.FileInfo) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%d", fi.Name(), fi.Size(), fi.ModTime().Unix())))
	return hex.EncodeToString(sum[:6])
}

func sftpList(ctx context.Context, cl *sftpClient, root string, in map[string]any, now time.Time) (map[string]any, map[string]any, error) {
	dir := inText(in, "dir")
	if dir == "" {
		dir = "."
	}
	rel, full, err := sftpPath(root, dir, true)
	if err != nil {
		return nil, nil, err
	}
	pattern := inText(in, "pattern")
	if _, err := path.Match(pattern, ""); err != nil {
		return nil, nil, sftpBad(ErrSFTPInput, "pattern %q: %v", pattern, err)
	}
	limit := sftpListLimit
	if n, ok := asInt(in["limit"]); ok && n > 0 && n < limit {
		limit = n
	}
	minAge, _ := asInt(in["min_age"])
	baselineOK, err := inBool(in, "baseline", false)
	if err != nil {
		return nil, nil, err
	}
	// the listing streams under a byte budget: a server that sends more is cut off, not read to the end
	lctx, cancel := context.WithCancel(ctx)
	var overBudget atomic.Bool
	stop := cl.meter.budget(sftpListBytes, func() { overBudget.Store(true); cancel() })
	entries, err := cl.ReadDirContext(lctx, full)
	stop()
	cancel()
	if overBudget.Load() {
		return nil, nil, sftpBad(ErrSFTPTooLarge, "%s lists more than %d MB: move processed files away", rel, sftpListBytes>>20)
	}
	if err != nil {
		return nil, nil, sftpRemoteErr(err, rel)
	}
	if len(entries) > sftpMaxEntries {
		return nil, nil, sftpBad(ErrSFTPTooLarge, "%s has %d entries (at most %d): move processed files away", rel, len(entries), sftpMaxEntries)
	}
	var list []fs.FileInfo
	for _, fi := range entries {
		if !fi.Mode().IsRegular() {
			continue
		}
		if pattern != "" {
			if ok, _ := path.Match(pattern, fi.Name()); !ok {
				continue
			}
		}
		if minAge > 0 && now.Sub(fi.ModTime()) < time.Duration(minAge)*time.Second {
			continue
		}
		list = append(list, fi)
	}
	sort.Slice(list, func(i, j int) bool {
		if !list[i].ModTime().Equal(list[j].ModTime()) {
			return list[i].ModTime().Before(list[j].ModTime())
		}
		return list[i].Name() < list[j].Name()
	})
	cursor := inText(in, "cursor")
	seen := map[string]bool{}
	rest, had := strings.CutPrefix(cursor, "sftp:")
	if had {
		for _, h := range strings.Split(rest, ",") {
			if h != "" {
				seen[h] = true
			}
		}
	}
	baseline := baselineOK && !had
	keep := []string{}
	out := []any{}
	for _, fi := range list {
		h := fileHash(fi)
		switch {
		case baseline, seen[h]:
			keep = append(keep, h)
		case len(out) < limit:
			p := fi.Name()
			if rel != "." {
				p = path.Join(rel, fi.Name())
			}
			out = append(out, map[string]any{"name": fi.Name(), "path": p, "size": fi.Size(), "modified": modified(fi)})
			keep = append(keep, h)
		}
	}
	sort.Strings(keep)
	next := "sftp:" + strings.Join(keep, ",")
	summary := fmt.Sprintf("%d files", len(out))
	if baseline {
		summary = "baseline"
	}
	return map[string]any{"files": out, "cursor": next, "baseline": baseline},
		map[string]any{"op": "list", "path": rel, "files": len(out), "baseline": baseline, "cursor_moved": next != cursor, "summary": summary}, nil
}

func sftpMove(cl *sftp.Client, root string, in map[string]any) (map[string]any, map[string]any, error) {
	fromRel, from, err := sftpPath(root, inText(in, "from"), false)
	if err != nil {
		return nil, nil, err
	}
	to := inText(in, "to")
	if strings.HasSuffix(to, "/") {
		to += path.Base(fromRel)
	}
	toRel, dest, err := sftpPath(root, to, false)
	if err != nil {
		return nil, nil, err
	}
	answer := func(already bool) (map[string]any, map[string]any, error) {
		return map[string]any{"from": fromRel, "to": toRel, "already": already},
			map[string]any{"op": "move", "path": fromRel, "to": toRel, "already": already, "summary": "move " + fromRel + " → " + toRel}, nil
	}
	_, ferr := cl.Stat(from)
	if _, err := cl.Stat(dest); err == nil {
		if errors.Is(ferr, fs.ErrNotExist) {
			return answer(true) // a retry: the move was done
		}
		return nil, nil, sftpBad(ErrSFTPExists, "%s already exists", toRel)
	}
	if ferr != nil {
		return nil, nil, sftpRemoteErr(ferr, fromRel)
	}
	if err := cl.Rename(from, dest); err != nil {
		return nil, nil, sftpRemoteErr(err, fromRel)
	}
	return answer(false)
}

func sftpDelete(cl *sftp.Client, root string, in map[string]any) (map[string]any, map[string]any, error) {
	rel, full, err := sftpPath(root, inText(in, "path"), false)
	if err != nil {
		return nil, nil, err
	}
	answer := func(already bool) (map[string]any, map[string]any, error) {
		return map[string]any{"path": rel, "already": already},
			map[string]any{"op": "delete", "path": rel, "already": already, "summary": "delete " + rel}, nil
	}
	fi, err := cl.Lstat(full)
	if errors.Is(err, fs.ErrNotExist) {
		return answer(true)
	}
	if err != nil {
		return nil, nil, sftpRemoteErr(err, rel)
	}
	if !fi.Mode().IsRegular() {
		return nil, nil, sftpBad(ErrSFTPInput, "%s is not a file", rel)
	}
	if err := cl.Remove(full); err != nil {
		return nil, nil, sftpRemoteErr(err, rel)
	}
	return answer(false)
}

// callSFTP runs an sftp action after Call's gate (contract 0093 §6).
func (rt *Runtime) callSFTP(ctx context.Context, org, connector, action string, c, a map[string]any, input map[string]any) (map[string]any, error) {
	setup, err := rt.renderSFTP(ctx, org, connector, c)
	if err != nil {
		return nil, rt.failSFTP(ctx, org, connector, action, nil, err)
	}
	in, err := actionInput(c, a, input, ErrSFTPInput)
	if err != nil {
		return nil, rt.failSFTP(ctx, org, connector, action, setup, err)
	}
	ctx, cancel := context.WithTimeout(ctx, sftpCallTimeout)
	defer cancel()
	cl, closeFn, err := sftpConnect(ctx, setup, rt.dialer(connector, sftpDialTimeout))
	if err != nil {
		return nil, rt.failSFTP(ctx, org, connector, action, setup, err)
	}
	var fl sftpFiles
	if rt.Files != nil {
		fl = &rtFiles{rt: rt, org: org, connector: connector}
	}
	out, data, err := sftpDo(ctx, cl, setup.root, sftpOp(a), in, fl, rt.now())
	closeFn()
	if err != nil {
		return nil, rt.failSFTP(ctx, org, connector, action, setup, err)
	}
	out = setup.scrub.Value(mapOutput(a, out, nil)).(map[string]any)
	summary := data["summary"]
	delete(data, "summary")
	data["action"] = action
	if err := store.Audit(ctx, rt.DB, org, "connector:"+connector, "connector.call", "connector/"+connector,
		fmt.Sprintf("%s → %s", action, summary), setup.scrub.Value(data)); err != nil {
		rt.logf("connectors: audit: %v", err)
	}
	return out, nil
}

// failSFTP turns an SFTP error into fail's codes: the codes of contract 0093 §6 are never retried; network errors,
// timeouts and other server failures are (call_failed).
func (rt *Runtime) failSFTP(ctx context.Context, org, connector, action string, setup *sftpSetup, err error) error {
	if errors.Is(err, ErrNeedsAuth) || errors.Is(err, ErrHostRefused) || (errors.Is(err, ErrEgressRefused) && meta.IsCompanyConnector(connector)) {
		return rt.fail(ctx, org, connector, action, nil, err)
	}
	var scrub *Scrubber
	if setup != nil {
		scrub = setup.scrub
	} else if s, e := rt.Scrubber(ctx, org, connector); e == nil {
		scrub = s
	}
	code := ""
	for _, e := range []error{ErrSFTPConfig, ErrSFTPHostKey, ErrSFTPAuth, ErrSFTPPath, ErrSFTPInput, ErrSFTPNotFound, ErrSFTPExists,
		ErrSFTPPermission, ErrSFTPTooLarge, ErrEgressRefused} {
		if errors.Is(err, e) {
			code = e.Error()
		}
	}
	retry := code == ""
	var perm *jobs.Permanent
	if errors.As(err, &perm) {
		retry = false
	}
	if code == "" {
		code = "call_failed"
	}
	msg := scrub.String(err.Error())
	if aerr := store.Audit(context.WithoutCancel(ctx), rt.DB, org, "connector:"+connector, "connector.error", "connector/"+connector,
		action+": "+msg, map[string]any{"action": action, "code": code}); aerr != nil {
		rt.logf("connectors: audit: %v", aerr)
	}
	out := &CallError{Message: code + ": " + strings.TrimPrefix(msg, code+": "), Retryable: retry}
	if !retry {
		return &jobs.Permanent{Err: out}
	}
	return out
}

// rtFiles reads put's attachments and stores get's files as _connector attachments (contract 0093 §6, 0068 §2).
type rtFiles struct {
	rt        *Runtime
	org       string
	connector string
}

func (f *rtFiles) open(ctx context.Context, id string) (*sftpSource, error) {
	row, err := store.GetAttachment(ctx, f.rt.DB, f.org, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, sftpBad(ErrSFTPInput, "attachment %s not found", id)
	}
	if err != nil {
		return nil, err
	}
	r, err := f.rt.Files.Open(f.org, row.SHA256)
	if err != nil {
		return nil, sftpBad(ErrSFTPInput, "attachment %s: %v", id, err)
	}
	return &sftpSource{name: row.Filename, size: row.Size, sha256: row.SHA256, r: r}, nil
}

func (f *rtFiles) store(ctx context.Context, remote, name string, data []byte) (map[string]any, error) {
	rt := f.rt
	if rt.FilesFull != nil && rt.FilesFull() {
		return nil, sftpBad(ErrSFTPInput, "the plan's file storage is full")
	}
	ps := sha256.Sum256([]byte(remote))
	record := f.connector + "/" + hex.EncodeToString(ps[:16])
	h := sha256.Sum256(data)
	sum := hex.EncodeToString(h[:])
	ct := files.SniffType(data, name)
	res, err := rt.DB.Query(ctx, `select id from rk_attachments where org_id = $1 and model = $2 and record = $3 and sha256 = $4 and filename = $5
		order by id limit 1`, f.org, ConnectorAttachmentModel, record, sum, name)
	if err != nil {
		return nil, fmt.Errorf("attachments: %w", err)
	}
	id := ""
	if len(res.Rows) > 0 {
		id, _ = res.Rows[0][0].(string)
	} else {
		if _, _, err := rt.Files.Put(f.org, bytes.NewReader(data)); err != nil {
			return nil, fmt.Errorf("attachments: %w", err)
		}
		row := &store.Attachment{Org: f.org, Model: ConnectorAttachmentModel, Record: record, Filename: name, ContentType: ct,
			Size: int64(len(data)), SHA256: sum, CreatedBy: "connector:" + f.connector}
		if err := store.InsertAttachment(ctx, rt.DB, row); err != nil {
			return nil, fmt.Errorf("attachments: %w", err)
		}
		id = row.ID
	}
	return map[string]any{"id": id, "filename": name, "content_type": ct, "size": int64(len(data)), "sha256": sum,
		"url": "/api/v1/attachments/" + id}, nil
}
