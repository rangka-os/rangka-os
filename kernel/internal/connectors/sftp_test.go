package connectors

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/rangka-os/rangka-os/kernel/internal/connectors/sftptest"
)

type fakeFiles struct {
	atts   map[string][]byte
	stored map[string][]byte
}

func (f *fakeFiles) open(_ context.Context, id string) (*sftpSource, error) {
	b, ok := f.atts[id]
	if !ok {
		return nil, sftpBad(ErrSFTPInput, "attachment %s not found", id)
	}
	h := sha256.Sum256(b)
	return &sftpSource{name: id + ".bin", size: int64(len(b)), sha256: hex.EncodeToString(h[:]), r: io.NopCloser(bytes.NewReader(b))}, nil
}

func (f *fakeFiles) store(_ context.Context, remote, name string, data []byte) (map[string]any, error) {
	if f.stored == nil {
		f.stored = map[string][]byte{}
	}
	f.stored[remote] = data
	return map[string]any{"id": "att_" + name, "filename": name, "size": int64(len(data))}, nil
}

func plainDial(ctx context.Context, network, addr string) (net.Conn, error) {
	return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, addr)
}

func setupFor(t *testing.T, srv *sftptest.Server, pins string, auth ...ssh.AuthMethod) *sftpSetup {
	t.Helper()
	p, err := parseHostKeys(pins)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(srv.Port)
	return &sftpSetup{host: srv.Host, port: port, username: "bank", auth: auth, pins: p}
}

func noShell(t *testing.T, srv *sftptest.Server) {
	t.Helper()
	for _, r := range srv.Requests() {
		if r != "channel:session" && r != "subsystem:sftp" {
			t.Fatalf("the kernel asked for %q: only the sftp subsystem is allowed", r)
		}
	}
}

// Contract 0093 §6: host key pinning is required and a key that matches no pin is refused before any login.
func TestSFTPHostKeyPinning(t *testing.T) {
	srv := sftptest.Start(t, sftptest.Options{User: "bank", Password: "pw-0093"})
	ctx := context.Background()
	other := "SHA256:" + strings.Repeat("A", 43)
	_, _, err := sftpConnect(ctx, setupFor(t, srv, other, ssh.Password("pw-0093")), plainDial)
	if !errors.Is(err, ErrSFTPHostKey) || !strings.Contains(err.Error(), srv.Fingerprint) || !strings.Contains(err.Error(), "ssh-ed25519") {
		t.Fatalf("mismatch: %v", err)
	}
	for _, r := range srv.Requests() {
		if r == "subsystem:sftp" {
			t.Fatal("a refused host must never get a session")
		}
	}
	// pinned by fingerprint, by public key line, and among several entries
	for _, pin := range []string{srv.Fingerprint, srv.AuthorizedLine, other + ",\n" + srv.Fingerprint} {
		cl, done, err := sftpConnect(ctx, setupFor(t, srv, pin, ssh.Password("pw-0093")), plainDial)
		if err != nil {
			t.Fatalf("pin %q: %v", pin, err)
		}
		if _, err := cl.Getwd(); err != nil {
			t.Fatal(err)
		}
		done()
	}
	// the wrong password is sftp_auth, not retried
	_, _, err = sftpConnect(ctx, setupFor(t, srv, srv.Fingerprint, ssh.Password("wrong")), plainDial)
	if !errors.Is(err, ErrSFTPAuth) {
		t.Fatalf("wrong password: %v", err)
	}
	noShell(t, srv)
}

func TestParseHostKeys(t *testing.T) {
	for _, bad := range []string{"", "MD5:16:27:ac:a5:76:28:2d:36:63:1b:56:4d:eb:df:a6:48", "SHA256:short", "ssh-ed25519 notbase64!", "*", "any"} {
		if _, err := parseHostKeys(bad); !errors.Is(err, ErrSFTPConfig) {
			t.Errorf("%q: want sftp_config, got %v", bad, err)
		}
	}
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	k, _ := ssh.NewPublicKey(pub)
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
	p, err := parseHostKeys(line + " comment")
	if err != nil || !p.fps[ssh.FingerprintSHA256(k)] || len(p.algos) != 1 || p.algos[0] != "ssh-ed25519" {
		t.Fatalf("key line: %#v %v", p, err)
	}
	// a fingerprint among the entries leaves the algorithms open
	if p, err = parseHostKeys(line + "\nSHA256:" + strings.Repeat("B", 43) + "="); err != nil || p.algos != nil || len(p.fps) != 2 {
		t.Fatalf("mixed: %#v %v", p, err)
	}
}

func TestSFTPPath(t *testing.T) {
	for _, bad := range []string{"", "../etc/passwd", "a/../../b", "a/..", "/etc/passwd", `a\b`, "a\x00b", "a\nb", "a\x7fb", strings.Repeat("a", 1025), "."} {
		if _, _, err := sftpPath("/h2h", bad, false); !errors.Is(err, ErrSFTPPath) {
			t.Errorf("%q: want sftp_path, got %v", bad, err)
		}
	}
	for in, want := range map[string]string{"out/a.csv": "/h2h/out/a.csv", "./out//a.csv": "/h2h/out/a.csv", "a.csv": "/h2h/a.csv"} {
		if _, full, err := sftpPath("/h2h", in, false); err != nil || full != want {
			t.Errorf("%q: got %q %v", in, full, err)
		}
	}
	if rel, full, err := sftpPath("", ".", true); err != nil || rel != "." || full != "." {
		t.Errorf("list dot: %q %q %v", rel, full, err)
	}
}

// put, get, list with a cursor, move, delete, and the retries that find the work done.
func TestSFTPOperations(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	srv := sftptest.Start(t, sftptest.Options{User: "bank", Key: signer.PublicKey()})
	ctx := context.Background()
	cl, done, err := sftpConnect(ctx, setupFor(t, srv, srv.AuthorizedLine, ssh.PublicKeys(signer)), plainDial)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	os.MkdirAll(filepath.Join(srv.Dir, "inbox"), 0o755)
	os.MkdirAll(filepath.Join(srv.Dir, "archive"), 0o755)
	fl := &fakeFiles{atts: map[string][]byte{"att_1": []byte("PAYMENT;1;2500\n")}}
	now := time.Now()
	do := func(op string, in map[string]any) (map[string]any, error) {
		out, _, err := sftpDo(ctx, cl, "", op, in, fl, now)
		return out, err
	}
	// put text, atomically: no .part file left behind
	out, err := do("put", map[string]any{"path": "inbox/pay.txt", "text": "hello"})
	if err != nil || out["already"] != false || out["size"] != int64(5) {
		t.Fatalf("put: %v %v", out, err)
	}
	if b, _ := os.ReadFile(filepath.Join(srv.Dir, "inbox/pay.txt")); string(b) != "hello" {
		t.Fatalf("put wrote %q", b)
	}
	ents, _ := os.ReadDir(filepath.Join(srv.Dir, "inbox"))
	if len(ents) != 1 {
		t.Fatalf("a temporary file was left: %v", ents)
	}
	// the same put again (a retry after a lost answer) succeeds with already: true; other content is sftp_exists
	if out, err = do("put", map[string]any{"path": "inbox/pay.txt", "text": "hello"}); err != nil || out["already"] != true {
		t.Fatalf("retried put: %v %v", out, err)
	}
	if _, err = do("put", map[string]any{"path": "inbox/pay.txt", "text": "hullo"}); !errors.Is(err, ErrSFTPExists) {
		t.Fatalf("put over another file: %v", err)
	}
	if _, err = do("put", map[string]any{"path": "inbox/pay.txt", "text": "replaced", "overwrite": true}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(srv.Dir, "inbox/pay.txt")); string(b) != "replaced" {
		t.Fatalf("overwrite wrote %q", b)
	}
	// put an attachment, not atomically
	if out, err = do("put", map[string]any{"path": "inbox/pay.csv", "file": map[string]any{"id": "att_1"}, "atomic": "false"}); err != nil || out["size"] != int64(15) {
		t.Fatalf("put file: %v %v", out, err)
	}
	for _, in := range []map[string]any{{"path": "a.txt"}, {"path": "a.txt", "text": "x", "file": "att_1"}, {"path": "a.txt", "file": "att_9"}} {
		if _, err = do("put", in); !errors.Is(err, ErrSFTPInput) {
			t.Fatalf("put %v: want sftp_input, got %v", in, err)
		}
	}
	// traversal is refused before anything reaches the server
	for _, p := range []string{"../escape.txt", "/etc/passwd", "inbox/../../x"} {
		if _, err = do("put", map[string]any{"path": p, "text": "x"}); !errors.Is(err, ErrSFTPPath) {
			t.Fatalf("put %q: %v", p, err)
		}
		if _, err = do("get", map[string]any{"path": p}); !errors.Is(err, ErrSFTPPath) {
			t.Fatalf("get %q: %v", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(srv.Dir), "escape.txt")); err == nil {
		t.Fatal("a file was written outside the served folder")
	}
	// list: a cursor gives only new files; the pattern filters
	os.Chtimes(filepath.Join(srv.Dir, "inbox/pay.txt"), now.Add(-time.Hour), now.Add(-time.Hour))
	out, err = do("list", map[string]any{"dir": "inbox"})
	files := out["files"].([]any)
	if err != nil || len(files) != 2 || files[0].(map[string]any)["path"] != "inbox/pay.txt" || files[1].(map[string]any)["name"] != "pay.csv" {
		t.Fatalf("list: %v %v", out, err)
	}
	cursor := out["cursor"]
	if out, _ = do("list", map[string]any{"dir": "inbox", "cursor": cursor}); len(out["files"].([]any)) != 0 || out["cursor"] != cursor {
		t.Fatalf("list again: %v", out)
	}
	srv.Write(t, "inbox/stmt-2.csv", []byte("2"))
	if out, _ = do("list", map[string]any{"dir": "inbox", "cursor": cursor, "pattern": "*.csv"}); len(out["files"].([]any)) != 1 {
		t.Fatalf("list new: %v", out)
	}
	if out, _ = do("list", map[string]any{"dir": "inbox", "baseline": true}); out["baseline"] != true || len(out["files"].([]any)) != 0 {
		t.Fatalf("baseline: %v", out)
	}
	if out, _ = do("list", map[string]any{"dir": "inbox", "limit": 1}); len(out["files"].([]any)) != 1 {
		t.Fatalf("limit: %v", out)
	}
	if out, _ = do("list", map[string]any{"dir": "inbox", "min_age": 600}); len(out["files"].([]any)) != 1 {
		t.Fatalf("min_age keeps only the hour-old file: %v", out)
	}
	if _, err = do("list", map[string]any{"dir": "nope"}); !errors.Is(err, ErrSFTPNotFound) {
		t.Fatalf("list missing folder: %v", err)
	}
	// get: as an attachment, as text, and a missing file
	if out, err = do("get", map[string]any{"path": "inbox/pay.csv"}); err != nil || string(fl.stored["inbox/pay.csv"]) != "PAYMENT;1;2500\n" || out["attachment"] == nil {
		t.Fatalf("get: %v %v", out, err)
	}
	if out, err = do("get", map[string]any{"path": "inbox/pay.csv", "as": "text"}); err != nil || out["text"] != "PAYMENT;1;2500\n" {
		t.Fatalf("get text: %v %v", out, err)
	}
	if _, err = do("get", map[string]any{"path": "inbox/none.csv"}); !errors.Is(err, ErrSFTPNotFound) {
		t.Fatalf("get missing: %v", err)
	}
	// move into a folder, then the retry finds it moved
	if out, err = do("move", map[string]any{"from": "inbox/pay.csv", "to": "archive/"}); err != nil || out["to"] != "archive/pay.csv" || out["already"] != false {
		t.Fatalf("move: %v %v", out, err)
	}
	if out, err = do("move", map[string]any{"from": "inbox/pay.csv", "to": "archive/"}); err != nil || out["already"] != true {
		t.Fatalf("retried move: %v %v", out, err)
	}
	if _, err = do("move", map[string]any{"from": "inbox/pay.txt", "to": "archive/pay.csv"}); !errors.Is(err, ErrSFTPExists) {
		t.Fatalf("move onto a file: %v", err)
	}
	if _, err = do("move", map[string]any{"from": "inbox/pay.txt", "to": "../out.txt"}); !errors.Is(err, ErrSFTPPath) {
		t.Fatalf("move out of the root: %v", err)
	}
	// delete a file; again is already: true; a folder is refused
	if out, err = do("delete", map[string]any{"path": "archive/pay.csv"}); err != nil || out["already"] != false {
		t.Fatalf("delete: %v %v", out, err)
	}
	if out, err = do("delete", map[string]any{"path": "archive/pay.csv"}); err != nil || out["already"] != true {
		t.Fatalf("delete again: %v %v", out, err)
	}
	if _, err = do("delete", map[string]any{"path": "archive"}); !errors.Is(err, ErrSFTPInput) {
		t.Fatalf("delete a folder: %v", err)
	}
	noShell(t, srv)
}

// The root confines every path; the egress policy applies to the SSH dial.
func TestSFTPRootAndEgress(t *testing.T) {
	srv := sftptest.Start(t, sftptest.Options{User: "bank", Password: "pw"})
	ctx := context.Background()
	os.MkdirAll(filepath.Join(srv.Dir, "h2h"), 0o755)
	cl, done, err := sftpConnect(ctx, setupFor(t, srv, srv.Fingerprint, ssh.Password("pw")), plainDial)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := sftpDo(ctx, cl, "h2h", "put", map[string]any{"path": "a.txt", "text": "x"}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	done()
	if _, err := os.Stat(filepath.Join(srv.Dir, "h2h", "a.txt")); err != nil {
		t.Fatal("put must land inside root")
	}
	rt := &Runtime{Egress: Egress{Public: true}}
	_, _, err = sftpConnect(ctx, setupFor(t, srv, srv.Fingerprint, ssh.Password("pw")), rt.dialer("bank_sftp", time.Second))
	if !errors.Is(err, ErrEgressRefused) {
		t.Fatalf("public egress must refuse 127.0.0.1: %v", err)
	}
	// a company connector is always public, whatever the platform says
	_, _, err = sftpConnect(ctx, setupFor(t, srv, srv.Fingerprint, ssh.Password("pw")), (&Runtime{}).dialer("x_bank", time.Second))
	if !errors.Is(err, ErrEgressRefused) {
		t.Fatalf("a company connector dials as public: %v", err)
	}
}
