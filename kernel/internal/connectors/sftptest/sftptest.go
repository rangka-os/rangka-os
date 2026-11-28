// Package sftptest runs an in-process SSH server with the sftp subsystem for tests (contract 0093 §6). It listens on
// 127.0.0.1, serves one folder, and records every channel and request a client makes, so a test can prove that the
// kernel never asked for a shell or exec.
package sftptest

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"net"
	"os"
	"sync"
	"testing"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// Server is a running test server.
type Server struct {
	Addr string // 127.0.0.1:<port>
	Host string
	Port string
	Dir  string // the folder it serves (the login folder)
	// HostKey is the server's public key; Fingerprint its SHA256 fingerprint; AuthorizedLine its "ssh-ed25519 AAAA..."
	HostKey        ssh.PublicKey
	Fingerprint    string
	AuthorizedLine string

	mu       sync.Mutex
	requests []string // channel types and request types the clients made
	ln       net.Listener
}

// Options are the credentials the server accepts.
type Options struct {
	User     string
	Password string        // "" = no password login
	Key      ssh.PublicKey // nil = no key login
}

// Start serves a new temporary folder until the test ends.
func Start(t testing.TB, o Options) *Server {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{}
	if o.Password != "" {
		cfg.PasswordCallback = func(c ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			if c.User() == o.User && subtle.ConstantTimeCompare(pw, []byte(o.Password)) == 1 {
				return nil, nil
			}
			return nil, errDenied
		}
	}
	if o.Key != nil {
		cfg.PublicKeyCallback = func(c ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			if c.User() == o.User && string(k.Marshal()) == string(o.Key.Marshal()) {
				return nil, nil
			}
			return nil, errDenied
		}
	}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	s := &Server{Addr: ln.Addr().String(), Host: host, Port: port, Dir: t.TempDir(), HostKey: signer.PublicKey(),
		Fingerprint: ssh.FingerprintSHA256(signer.PublicKey()), ln: ln}
	s.AuthorizedLine = string(ssh.MarshalAuthorizedKey(signer.PublicKey()))
	s.AuthorizedLine = s.AuthorizedLine[:len(s.AuthorizedLine)-1] + " test@sftptest"
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c, cfg, o)
		}
	}()
	return s
}

type denied struct{}

func (denied) Error() string { return "denied" }

var errDenied = denied{}

func (s *Server) record(x string) {
	s.mu.Lock()
	s.requests = append(s.requests, x)
	s.mu.Unlock()
}

// Requests lists the channel types ("channel:session") and requests ("subsystem:sftp", "exec", "shell") clients made.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

func (s *Server) serve(c net.Conn, cfg *ssh.ServerConfig, o Options) {
	defer c.Close()
	_, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		s.record("channel:" + nc.ChannelType())
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.UnknownChannelType, "only sessions")
			continue
		}
		ch, creqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go func() {
			for r := range creqs {
				if r.Type == "subsystem" && len(r.Payload) >= 4 && string(r.Payload[4:]) == "sftp" {
					s.record("subsystem:sftp")
					r.Reply(true, nil)
					opts := []sftp.ServerOption{sftp.WithServerWorkingDirectory(s.Dir)}
					srv, err := sftp.NewServer(ch, opts...)
					if err != nil {
						ch.Close()
						return
					}
					go func() { srv.Serve(); ch.Close() }()
					continue
				}
				s.record(r.Type)
				r.Reply(false, nil)
			}
		}()
	}
}

// Write puts a file in the served folder.
func (s *Server) Write(t testing.TB, name string, data []byte) {
	t.Helper()
	p := s.Dir + "/" + name
	if err := os.MkdirAll(dirOf(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func dirOf(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			return p[:i]
		}
	}
	return "."
}
