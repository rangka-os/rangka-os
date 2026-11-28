// Package mailtest runs in-process IMAP, POP3 and SMTP servers for tests (contract 0068). Each listens on
// 127.0.0.1 with a certificate made for the test; ClientTLS trusts it.
package mailtest

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"fmt"
	"math/big"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
	"github.com/emersion/go-sasl"
)

// TLS is a test certificate for 127.0.0.1 and localhost.
type TLS struct {
	Server *tls.Config
	Client *tls.Config // trusts the certificate only
}

// NewTLS makes a self-signed certificate.
func NewTLS(t testing.TB) *TLS {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "mailtest"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, DNSNames: []string{"localhost"},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &TLS{
		Server: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}},
		Client: &tls.Config{RootCAs: pool},
	}
}

func listen(t testing.TB, c *TLS, implicit bool) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	if implicit {
		return tls.NewListener(ln, c.Server)
	}
	return ln
}

func port(ln net.Listener) int { return ln.Addr().(*net.TCPAddr).Port }

// IMAP is an in-memory IMAP server with one user and an INBOX.
type IMAP struct {
	Port int
	user *imapmemserver.User
	// OAuth (contract 0091): when set by configure, the server offers AUTH=XOAUTH2 and AUTH=OAUTHBEARER and accepts
	// a bearer token SetTokens allows for its user. NoSASLIR leaves SASL-IR out of the capabilities.
	OAuth    bool
	NoSASLIR bool
	username string
	password string
	mu       sync.Mutex
	tokens   map[string]bool
	sasl     []string
}

// StartIMAP serves IMAP with implicit TLS (or STARTTLS when starttls) for one user. configure runs before the server
// starts.
func StartIMAP(t testing.TB, c *TLS, starttls bool, username, password string, configure ...func(*IMAP)) *IMAP {
	t.Helper()
	mem := imapmemserver.New()
	u := imapmemserver.NewUser(username, password)
	if err := u.Create("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	mem.AddUser(u)
	s := &IMAP{user: u, username: username, password: password}
	for _, f := range configure {
		f(s)
	}
	caps := imap.CapSet{imap.CapIMAP4rev1: {}}
	if s.OAuth && !s.NoSASLIR {
		caps[imap.CapSASLIR] = struct{}{}
	}
	opts := &imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			if s.OAuth {
				return &oauthSession{Session: mem.NewSession(), srv: s}, nil, nil
			}
			return mem.NewSession(), nil, nil
		},
		Caps:   caps,
		Logger: nopLogger{},
	}
	if starttls {
		opts.TLSConfig = c.Server
	} else {
		opts.InsecureAuth = true // the listener is TLS already
	}
	srv := imapserver.New(opts)
	ln := listen(t, c, !starttls)
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	s.Port = port(ln)
	return s
}

// SetTokens replaces the bearer tokens the server accepts.
func (s *IMAP) SetTokens(tokens ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens = map[string]bool{}
	for _, t := range tokens {
		s.tokens[t] = true
	}
}

// SASL lists the decoded initial responses of every AUTHENTICATE, in order.
func (s *IMAP) SASL() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sasl...)
}

func (s *IMAP) accept(raw []byte) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sasl = append(s.sasl, string(raw))
	user, tok, ok := parseBearer(raw)
	return user, ok && user == s.username && s.tokens[tok]
}

// oauthSession adds XOAUTH2 and OAUTHBEARER to the in-memory session.
type oauthSession struct {
	imapserver.Session
	srv *IMAP
}

func (o *oauthSession) AuthenticateMechanisms() []string { return []string{"XOAUTH2", "OAUTHBEARER"} }

func (o *oauthSession) Authenticate(mech string) (sasl.Server, error) {
	if mech != "XOAUTH2" && mech != "OAUTHBEARER" {
		return nil, &imap.Error{Type: imap.StatusResponseTypeNo, Text: "SASL mechanism not supported"}
	}
	return &bearerServer{mech: mech, accept: func(raw []byte) error {
		if _, ok := o.srv.accept(raw); !ok {
			return errBearer
		}
		return o.Session.Login(o.srv.username, o.srv.password)
	}}, nil
}

var errBearer = &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeAuthenticationFailed, Text: "Invalid credentials (Failure)"}

// bearerServer is the server side of XOAUTH2/OAUTHBEARER as Google runs it: a refused token gets a challenge with a
// JSON status, the client's (empty or %x01) answer, then the refusal.
type bearerServer struct {
	mech    string
	accept  func([]byte) error
	refused bool
}

func (b *bearerServer) Next(resp []byte) ([]byte, bool, error) {
	if b.refused {
		if b.mech == "XOAUTH2" && len(resp) != 0 || b.mech == "OAUTHBEARER" && string(resp) != "\x01" {
			return nil, false, &imap.Error{Type: imap.StatusResponseTypeBad, Text: "unexpected answer to the error challenge"}
		}
		return nil, false, errBearer
	}
	if resp == nil {
		return nil, false, nil // no initial response: ask for it (an empty "+")
	}
	if err := b.accept(resp); err != nil {
		b.refused = true
		return []byte(BearerError), false, nil
	}
	return nil, true, nil
}

// BearerError is the JSON status a refused token gets (Google's shape).
const BearerError = `{"status":"400","schemes":"Bearer","scope":"https://mail.google.com/"}`

// parseBearer reads the user and token of an XOAUTH2 or OAUTHBEARER initial response.
func parseBearer(raw []byte) (user, token string, ok bool) {
	s := string(raw)
	if rest, isOB := strings.CutPrefix(s, "n,"); isOB {
		head, kv, found := strings.Cut(rest, ",")
		if !found || !strings.HasPrefix(head, "a=") {
			return "", "", false
		}
		user = strings.NewReplacer("=2C", ",", "=3D", "=").Replace(strings.TrimPrefix(head, "a="))
		s = kv
	}
	if !strings.HasSuffix(s, "\x01\x01") {
		return "", "", false
	}
	for _, part := range strings.Split(strings.TrimSuffix(s, "\x01\x01"), "\x01") {
		k, v, _ := strings.Cut(part, "=")
		switch k {
		case "user":
			user = v
		case "auth":
			token, ok = strings.CutPrefix(v, "Bearer ")
		}
	}
	return user, token, ok && user != ""
}

type nopLogger struct{}

func (nopLogger) Printf(string, ...any) {}

type literal struct{ *bytes.Reader }

func (l literal) Size() int64 { return int64(l.Len()) }

// Append adds a message to a folder (created when missing) and returns its UID.
func (s *IMAP) Append(t testing.TB, folder string, raw []byte) uint32 {
	t.Helper()
	if folder == "" {
		folder = "INBOX"
	}
	s.user.Create(folder, nil)
	d, err := s.user.Append(folder, literal{bytes.NewReader(raw)}, &imap.AppendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return uint32(d.UID)
}

// Sent is one message an SMTP server accepted.
type Sent struct {
	From string
	To   []string
	Data []byte
	Auth string // the user name that logged in
}

// SMTP is a fake SMTP server. Reply, when set, answers a command (MAIL, RCPT, DATA, AUTH) instead of 250/235: return
// "" to accept.
type SMTP struct {
	Port     int
	Username string
	Password string
	// OnlyLogin offers AUTH LOGIN only (Microsoft 365)
	OnlyLogin bool
	// NoStartTLS leaves STARTTLS out of the EHLO answer
	NoStartTLS bool
	Reply      func(cmd, arg string) string
	// OAuth adds XOAUTH2 and OAUTHBEARER to AUTH (contract 0091); SetTokens says which bearer tokens pass
	OAuth  bool
	mu     sync.Mutex
	sent   []Sent
	tokens map[string]bool
	sasl   []string
}

// SetTokens replaces the bearer tokens the server accepts.
func (s *SMTP) SetTokens(tokens ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens = map[string]bool{}
	for _, t := range tokens {
		s.tokens[t] = true
	}
}

// SASL lists the decoded initial responses of every XOAUTH2 or OAUTHBEARER AUTH, in order.
func (s *SMTP) SASL() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sasl...)
}

func (s *SMTP) bearer(raw []byte) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sasl = append(s.sasl, string(raw))
	user, tok, ok := parseBearer(raw)
	return user, ok && user == s.Username && s.tokens[tok]
}

// StartSMTP serves SMTP with implicit TLS, or STARTTLS when starttls.
func StartSMTP(t testing.TB, c *TLS, starttls bool, username, password string, configure func(*SMTP)) *SMTP {
	t.Helper()
	s := &SMTP{Username: username, Password: password}
	if configure != nil {
		configure(s)
	}
	ln := listen(t, c, !starttls)
	s.Port = port(ln)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn, c, !starttls)
		}
	}()
	return s
}

// Sent lists the accepted messages.
func (s *SMTP) Sent() []Sent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Sent(nil), s.sent...)
}

func (s *SMTP) serve(conn net.Conn, c *TLS, secure bool) {
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(30 * time.Second))
	r := bufio.NewReader(conn)
	say := func(l string) { fmt.Fprintf(conn, "%s\r\n", l) }
	read := func() (string, bool) {
		l, err := r.ReadString('\n')
		if err != nil {
			return "", false
		}
		return strings.TrimRight(l, "\r\n"), true
	}
	reply := func(cmd, arg, ok string) bool {
		if s.Reply != nil {
			if x := s.Reply(cmd, arg); x != "" {
				say(x)
				return false
			}
		}
		say(ok)
		return true
	}
	say("220 mailtest ESMTP")
	var cur Sent
	authed := ""
	for {
		l, ok := read()
		if !ok {
			return
		}
		verb, arg, _ := strings.Cut(l, " ")
		switch strings.ToUpper(verb) {
		case "EHLO", "HELO":
			lines := []string{"250-mailtest"}
			if !secure && !s.NoStartTLS {
				lines = append(lines, "250-STARTTLS")
			}
			if secure {
				auth := "250-AUTH PLAIN LOGIN"
				if s.OnlyLogin {
					auth = "250-AUTH LOGIN"
				}
				if s.OAuth {
					auth += " XOAUTH2 OAUTHBEARER"
				}
				lines = append(lines, auth)
			}
			lines = append(lines, "250 8BITMIME")
			for _, x := range lines {
				say(x)
			}
		case "STARTTLS":
			say("220 go ahead")
			tc := tls.Server(conn, c.Server)
			if tc.Handshake() != nil {
				return
			}
			conn, r, secure = tc, bufio.NewReader(tc), true
			say = func(l string) { fmt.Fprintf(conn, "%s\r\n", l) }
		case "AUTH":
			mech, rest, _ := strings.Cut(arg, " ")
			var user, pass string
			if m := strings.ToUpper(mech); s.OAuth && (m == "XOAUTH2" || m == "OAUTHBEARER") {
				raw, _ := base64.StdEncoding.DecodeString(rest)
				u, ok := s.bearer(raw)
				if !ok {
					// Google's shape: a 334 with the JSON status, the client's answer, then 535; this careless
					// server also echoes what it got, which the kernel must scrub
					say("334 " + base64.StdEncoding.EncodeToString([]byte(BearerError)))
					read()
					say("535 5.7.8 Username and Password not accepted: " + rest)
					continue
				}
				if reply("AUTH", u, "235 2.7.0 Accepted") {
					authed = u
				}
				continue
			}
			switch strings.ToUpper(mech) {
			case "PLAIN":
				b, _ := base64.StdEncoding.DecodeString(rest)
				parts := strings.Split(string(b), "\x00")
				if len(parts) == 3 {
					user, pass = parts[1], parts[2]
				}
			case "LOGIN":
				say("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
				u, _ := read()
				say("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
				p, _ := read()
				bu, _ := base64.StdEncoding.DecodeString(u)
				bp, _ := base64.StdEncoding.DecodeString(p)
				user, pass = string(bu), string(bp)
			}
			if user != s.Username || pass != s.Password {
				// a careless server echoes what it got: the kernel must scrub it
				say("535 5.7.8 authentication failed for " + user + " with " + pass)
				continue
			}
			if reply("AUTH", user, "235 ok") {
				authed = user
			}
		case "MAIL":
			cur = Sent{From: addr(arg), Auth: authed}
			reply("MAIL", cur.From, "250 ok")
		case "RCPT":
			to := addr(arg)
			if reply("RCPT", to, "250 ok") {
				cur.To = append(cur.To, to)
			}
		case "DATA":
			say("354 go on")
			var data bytes.Buffer
			for {
				l, ok := read()
				if !ok {
					return
				}
				if l == "." {
					break
				}
				data.WriteString(strings.TrimPrefix(l, ".") + "\r\n")
			}
			cur.Data = data.Bytes()
			if reply("DATA", "", "250 queued") {
				s.mu.Lock()
				s.sent = append(s.sent, cur)
				s.mu.Unlock()
			}
		case "RSET", "NOOP":
			say("250 ok")
		case "QUIT":
			say("221 bye")
			return
		default:
			say("502 unknown")
		}
	}
}

func addr(arg string) string {
	if i, j := strings.Index(arg, "<"), strings.Index(arg, ">"); i >= 0 && j > i {
		return arg[i+1 : j]
	}
	return arg
}

// POP3Message is one message on the POP3 server.
type POP3Message struct {
	UIDL string
	Raw  []byte
}

// POP3 is a fake POP3 server. Commands lists every command it received (PASS hidden).
type POP3 struct {
	Port     int
	mu       sync.Mutex
	msgs     []POP3Message
	commands []string
	NoUIDL   bool
	tokens   map[string]bool
	sasl     []string
}

// SetTokens makes the server accept AUTH XOAUTH2 and AUTH OAUTHBEARER with these bearer tokens (contract 0091).
func (s *POP3) SetTokens(tokens ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens = map[string]bool{}
	for _, t := range tokens {
		s.tokens[t] = true
	}
}

// SASL lists the decoded initial responses of every AUTH, in order.
func (s *POP3) SASL() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sasl...)
}

// StartPOP3 serves POP3 with implicit TLS, or STLS when starttls.
func StartPOP3(t testing.TB, c *TLS, starttls bool, username, password string, msgs ...POP3Message) *POP3 {
	t.Helper()
	s := &POP3{msgs: msgs}
	ln := listen(t, c, !starttls)
	s.Port = port(ln)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn, c, username, password)
		}
	}()
	return s
}

// Add puts a message on the server.
func (s *POP3) Add(m POP3Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.msgs = append(s.msgs, m)
}

// Commands lists the commands received so far.
func (s *POP3) Commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.commands...)
}

func (s *POP3) serve(conn net.Conn, c *TLS, username, password string) {
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(30 * time.Second))
	r := bufio.NewReader(conn)
	say := func(l string) { fmt.Fprintf(conn, "%s\r\n", l) }
	s.mu.Lock()
	msgs := append([]POP3Message(nil), s.msgs...)
	s.mu.Unlock()
	say("+OK mailtest POP3")
	user, authed := "", false
	for {
		l, err := r.ReadString('\n')
		if err != nil {
			return
		}
		l = strings.TrimRight(l, "\r\n")
		verb, arg, _ := strings.Cut(l, " ")
		verb = strings.ToUpper(verb)
		s.mu.Lock()
		if verb == "PASS" {
			s.commands = append(s.commands, "PASS ***")
		} else {
			s.commands = append(s.commands, l)
		}
		s.mu.Unlock()
		num := func() (int, bool) {
			f := strings.Fields(arg)
			if len(f) == 0 {
				return 0, false
			}
			n, err := strconv.Atoi(f[0])
			return n, err == nil && n >= 1 && n <= len(msgs)
		}
		body := func(raw []byte, headerOnly bool) {
			text := strings.ReplaceAll(string(raw), "\r\n", "\n")
			if headerOnly {
				if i := strings.Index(text, "\n\n"); i >= 0 {
					text = text[:i+1]
				}
			}
			for _, ln := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
				if strings.HasPrefix(ln, ".") {
					ln = "." + ln
				}
				say(ln)
			}
			say(".")
		}
		switch verb {
		case "STLS":
			say("+OK begin TLS")
			tc := tls.Server(conn, c.Server)
			if tc.Handshake() != nil {
				return
			}
			conn, r = tc, bufio.NewReader(tc)
			say = func(l string) { fmt.Fprintf(conn, "%s\r\n", l) }
		case "AUTH":
			s.mu.Lock()
			oauth := s.tokens != nil
			s.mu.Unlock()
			mech := strings.ToUpper(strings.TrimSpace(arg))
			if !oauth || (mech != "XOAUTH2" && mech != "OAUTHBEARER") {
				say("-ERR unsupported mechanism")
				continue
			}
			say("+ ")
			l, err := r.ReadString('\n')
			if err != nil {
				return
			}
			raw, _ := base64.StdEncoding.DecodeString(strings.TrimRight(l, "\r\n"))
			s.mu.Lock()
			s.sasl = append(s.sasl, string(raw))
			u, tok, ok := parseBearer(raw)
			ok = ok && u == username && s.tokens[tok]
			s.mu.Unlock()
			if !ok {
				say("+ " + base64.StdEncoding.EncodeToString([]byte(BearerError)))
				if _, err := r.ReadString('\n'); err != nil {
					return
				}
				say("-ERR [AUTH] Authentication failed.")
				continue
			}
			authed = true
			say("+OK logged in")
		case "USER":
			user = arg
			say("+OK")
		case "PASS":
			if user != username || arg != password {
				say("-ERR invalid login")
				continue
			}
			authed = true
			say("+OK logged in")
		case "UIDL":
			if !authed || s.NoUIDL {
				say("-ERR not supported")
				continue
			}
			say("+OK")
			for i, m := range msgs {
				say(fmt.Sprintf("%d %s", i+1, m.UIDL))
			}
			say(".")
		case "LIST":
			if n, ok := num(); ok {
				say(fmt.Sprintf("+OK %d %d", n, len(msgs[n-1].Raw)))
			} else {
				say("-ERR no such message")
			}
		case "RETR":
			if n, ok := num(); ok {
				say("+OK")
				body(msgs[n-1].Raw, false)
			} else {
				say("-ERR no such message")
			}
		case "TOP":
			if n, ok := num(); ok {
				say("+OK")
				body(msgs[n-1].Raw, true)
			} else {
				say("-ERR no such message")
			}
		case "DELE":
			say("+OK marked") // recorded in Commands; the kernel must never send it
		case "QUIT":
			say("+OK bye")
			return
		default:
			say("-ERR unknown")
		}
	}
}
