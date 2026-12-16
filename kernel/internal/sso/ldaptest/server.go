// Package ldaptest is an in-process LDAP directory for contract 0153 tests: LDAPS, StartTLS or plaintext on a loopback
// port, a test CA, simple binds, and subtree searches whose filters are evaluated from the BER the client sent, so
// RFC 4515 escaping is tested end to end. Built on github.com/jimlambrt/gldap. Tests only.
package ldaptest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	ber "github.com/go-asn1-ber/asn1-ber"
	"github.com/go-ldap/ldap/v3"
	"github.com/hashicorp/go-hclog"
	"github.com/jimlambrt/gldap"
)

// Mode is how the server takes connections.
type Mode int

const (
	LDAPS    Mode = iota // TLS from the first byte
	StartTLS             // plaintext until the StartTLS extended operation
	Plain                // plaintext only (StartTLS refused)
)

// Entry is one directory entry. Password, when set, lets a simple bind as DN succeed.
type Entry struct {
	DN       string
	Attrs    map[string][]string
	Raw      map[string][]byte // binary attributes (objectGUID)
	Password string
}

// Server is a running directory.
type Server struct {
	URL   string // ldaps://127.0.0.1:port or ldap://127.0.0.1:port
	CAPEM string // the CA that signed the server certificate (for 127.0.0.1 and localhost)
	// RequireTLS refuses binds and searches on a connection that is not encrypted (confidentialityRequired).
	RequireTLS bool

	mu      sync.Mutex
	entries []*Entry
	binds   []string // the DNs of every bind tried, "" for an anonymous one
	filters []string // every search filter received
	tlsConn map[int]bool
	srv     *gldap.Server
	mode    Mode
}

// New starts a directory in mode with entries; it stops at the end of the test.
func New(t testing.TB, mode Mode, entries ...*Entry) *Server {
	t.Helper()
	caPEM, serverTLS := testTLS(t)
	s := &Server{CAPEM: caPEM, entries: entries, tlsConn: map[int]bool{}, mode: mode}
	srv, err := gldap.NewServer(gldap.WithLogger(hclog.New(&hclog.LoggerOptions{Output: io.Discard})), gldap.WithDisablePanicRecovery())
	if err != nil {
		t.Fatal(err)
	}
	s.srv = srv
	mux, _ := gldap.NewMux()
	mux.Bind(s.bind)
	mux.Search(s.search)
	mux.ExtendedOperation(func(w *gldap.ResponseWriter, r *gldap.Request) {
		if mode != StartTLS {
			w.Write(r.NewExtendedResponse(gldap.WithResponseCode(gldap.ResultUnavailable)))
			return
		}
		res := r.NewExtendedResponse(gldap.WithResponseCode(gldap.ResultSuccess))
		res.SetResponseName(gldap.ExtendedOperationStartTLS)
		w.Write(res)
		if err := r.StartTLS(serverTLS); err == nil {
			s.mu.Lock()
			s.tlsConn[r.ConnectionID()] = true
			s.mu.Unlock()
		}
	}, gldap.ExtendedOperationStartTLS)
	mux.DefaultRoute(func(w *gldap.ResponseWriter, r *gldap.Request) {
		w.Write(r.NewResponse(gldap.WithResponseCode(gldap.ResultUnwillingToPerform)))
	})
	srv.Router(mux)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	var opts []gldap.Option
	scheme := "ldap"
	if mode == LDAPS {
		opts, scheme = append(opts, gldap.WithTLSConfig(serverTLS)), "ldaps"
	}
	go srv.Run(addr, opts...)
	for i := 0; i < 2000 && !srv.Ready(); i++ {
		time.Sleep(time.Millisecond)
	}
	if !srv.Ready() {
		t.Fatal("ldaptest: server not ready")
	}
	t.Cleanup(func() { srv.Stop() })
	s.URL = scheme + "://" + addr
	return s
}

// Binds lists the DNs of the binds tried so far ("" for an anonymous bind).
func (s *Server) Binds() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.binds...)
}

// Filters lists the search filters received so far.
func (s *Server) Filters() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.filters...)
}

// Set replaces an attribute of the entry dn (tests change group membership or disable an account).
func (s *Server) Set(dn, attr string, values ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.entries {
		if strings.EqualFold(e.DN, dn) {
			if e.Attrs == nil {
				e.Attrs = map[string][]string{}
			}
			for k := range e.Attrs {
				if strings.EqualFold(k, attr) {
					delete(e.Attrs, k)
				}
			}
			if len(values) > 0 {
				e.Attrs[attr] = values
			}
		}
	}
}

func (s *Server) encrypted(id int) bool {
	return s.mode == LDAPS || s.tlsConn[id]
}

func (s *Server) bind(w *gldap.ResponseWriter, r *gldap.Request) {
	resp := r.NewBindResponse(gldap.WithResponseCode(gldap.ResultInvalidCredentials))
	defer func() { w.Write(resp) }()
	m, err := r.GetSimpleBindMessage()
	if err != nil || m.AuthChoice != gldap.SimpleAuthChoice {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.binds = append(s.binds, m.UserName)
	if s.RequireTLS && !s.encrypted(r.ConnectionID()) {
		resp.SetResultCode(gldap.ResultConfidentialityRequired)
		return
	}
	if m.Password == "" {
		resp.SetResultCode(gldap.ResultSuccess) // an unauthenticated bind "succeeds", as on many real servers
		return
	}
	for _, e := range s.entries {
		if e.Password != "" && strings.EqualFold(e.DN, m.UserName) && string(m.Password) == e.Password {
			resp.SetResultCode(gldap.ResultSuccess)
			return
		}
	}
}

func (s *Server) search(w *gldap.ResponseWriter, r *gldap.Request) {
	done := r.NewSearchDoneResponse(gldap.WithResponseCode(gldap.ResultSuccess))
	defer func() { w.Write(done) }()
	m, err := r.GetSearchMessage()
	if err != nil {
		done.SetResultCode(gldap.ResultProtocolError)
		return
	}
	s.mu.Lock()
	s.filters = append(s.filters, m.Filter)
	if s.RequireTLS && !s.encrypted(r.ConnectionID()) {
		s.mu.Unlock()
		done.SetResultCode(gldap.ResultConfidentialityRequired)
		return
	}
	entries := append([]*Entry(nil), s.entries...)
	s.mu.Unlock()
	f, err := ldap.CompileFilter(m.Filter)
	if err != nil {
		done.SetResultCode(gldap.ResultProtocolError)
		return
	}
	base := strings.ToLower(m.BaseDN)
	baseFound := false
	var hits []*Entry
	for _, e := range entries {
		dn := strings.ToLower(e.DN)
		if dn == base {
			baseFound = true
		}
		if !(dn == base || strings.HasSuffix(dn, ","+base)) {
			continue
		}
		if m.Scope == gldap.BaseObject && dn != base {
			continue
		}
		if match(f, e) {
			hits = append(hits, e)
		}
	}
	if !baseFound && len(hits) == 0 {
		parent := false
		for _, e := range entries {
			if strings.HasSuffix(strings.ToLower(e.DN), ","+base) {
				parent = true
			}
		}
		if !parent {
			done.SetResultCode(gldap.ResultNoSuchObject)
			return
		}
	}
	for i, e := range hits {
		if m.SizeLimit > 0 && int64(i) >= m.SizeLimit {
			done.SetResultCode(gldap.ResultSizeLimitExceeded)
			return
		}
		res := r.NewSearchResponseEntry(e.DN)
		for k, v := range e.Attrs {
			if wanted(m.Attributes, k) {
				res.AddAttribute(k, v)
			}
		}
		for k, v := range e.Raw {
			if wanted(m.Attributes, k) {
				res.AddAttribute(k, []string{string(v)})
			}
		}
		w.Write(res)
	}
}

func wanted(attrs []string, k string) bool {
	if len(attrs) == 0 {
		return true
	}
	for _, a := range attrs {
		if a == "*" || strings.EqualFold(a, k) {
			return true
		}
	}
	return false
}

func (e *Entry) values(attr string) []string {
	if strings.EqualFold(attr, "objectClass") && len(e.get("objectClass")) == 0 {
		return []string{"top"}
	}
	if v := e.get(attr); v != nil {
		return v
	}
	for k, v := range e.Raw {
		if strings.EqualFold(k, attr) {
			return []string{string(v)}
		}
	}
	return nil
}

func (e *Entry) get(attr string) []string {
	for k, v := range e.Attrs {
		if strings.EqualFold(k, attr) {
			return v
		}
	}
	return nil
}

// match evaluates an RFC 4511 filter: and, or, not, equality (case-insensitive, DN-valued attributes compared as
// written), presence and substrings. An extensible match (AD's matching-rule bit tests) never matches.
func match(f *ber.Packet, e *Entry) bool {
	switch f.Tag {
	case ldap.FilterAnd:
		for _, c := range f.Children {
			if !match(c, e) {
				return false
			}
		}
		return true
	case ldap.FilterOr:
		for _, c := range f.Children {
			if match(c, e) {
				return true
			}
		}
		return false
	case ldap.FilterNot:
		return len(f.Children) == 1 && !match(f.Children[0], e)
	case ldap.FilterPresent:
		return len(e.values(string(f.Data.Bytes()))) > 0
	case ldap.FilterEqualityMatch:
		if len(f.Children) != 2 {
			return false
		}
		attr, want := string(f.Children[0].Data.Bytes()), string(f.Children[1].Data.Bytes())
		for _, v := range e.values(attr) {
			if strings.EqualFold(v, want) {
				return true
			}
		}
		return false
	case ldap.FilterSubstrings:
		if len(f.Children) != 2 {
			return false
		}
		attr := string(f.Children[0].Data.Bytes())
		for _, v := range e.values(attr) {
			lv, pos, ok := strings.ToLower(v), 0, true
			for _, part := range f.Children[1].Children {
				p := strings.ToLower(string(part.Data.Bytes()))
				switch part.Tag {
				case ldap.FilterSubstringsInitial:
					ok = ok && strings.HasPrefix(lv, p)
					pos = len(p)
				case ldap.FilterSubstringsAny:
					i := strings.Index(lv[min(pos, len(lv)):], p)
					ok = ok && i >= 0
					pos += i + len(p)
				case ldap.FilterSubstringsFinal:
					ok = ok && strings.HasSuffix(lv, p)
				}
			}
			if ok {
				return true
			}
		}
		return false
	}
	return false
}

// testTLS makes a CA and a server certificate for 127.0.0.1 and localhost.
func testTLS(t testing.TB) (caPEM string, cfg *tls.Config) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	now := time.Now()
	caTpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "ldaptest CA"}, NotBefore: now.Add(-time.Hour),
		NotAfter: now.Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "localhost"}, NotBefore: now.Add(-time.Hour),
		NotAfter: now.Add(24 * time.Hour), DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})),
		&tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
}

// String is for test logs.
func (s *Server) String() string { return fmt.Sprintf("ldaptest %s", s.URL) }
