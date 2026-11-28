package connectors

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/secrets"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// testCA is a CA with one server certificate, for the TLS of db: and mqtt: tests.
type testCA struct {
	PEM    string // the CA certificate, as an owner pastes it into ca
	Server *tls.Config
}

func newTestCA(t *testing.T, names ...string) *testCA {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "rangka test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: names[0]},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		KeyUsage: x509.KeyUsageDigitalSignature}
	for _, n := range names {
		if ip := net.ParseIP(n); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, n)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	return &testCA{PEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})),
		Server: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}}
}

// pgTLSFront answers Postgres' SSLRequest, terminates TLS with the test certificate and forwards the plain protocol
// to backend: the throwaway test cluster runs without TLS, the connector still speaks TLS end to end to the front.
func pgTLSFront(t *testing.T, ca *testCA, backend string) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				head := make([]byte, 8)
				if _, err := io.ReadFull(c, head); err != nil {
					return
				}
				if binary.BigEndian.Uint32(head[4:]) != 80877103 { // not an SSLRequest: plain text is refused
					return
				}
				c.Write([]byte("S"))
				tc := tls.Server(c, ca.Server)
				if err := tc.Handshake(); err != nil {
					return
				}
				b, err := net.Dial("tcp", backend)
				if err != nil {
					return
				}
				defer b.Close()
				go io.Copy(b, tc)
				io.Copy(tc, b)
			}(c)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

// transportRT builds a Runtime over the given connector files (name -> YAML; x_ names go to the site), with auth
// values bound per org through system.rk connector_auth.
func transportRT(t *testing.T, files map[string]string, auth map[string]map[string]any) *Runtime {
	t.Helper()
	ctx := context.Background()
	db, err := pg.NewPool(ctx, testdb.New(t), 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := db.Exec(ctx, store.SystemSQL()); err != nil {
		t.Fatal(err)
	}
	site, cat := t.TempDir(), t.TempDir()
	b, err := os.ReadFile("../../testdata/company-connector/site/config.rk")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(site, "config.rk"), b, 0o644)
	for name, y := range files {
		dir := filepath.Join(cat, name)
		if strings.HasPrefix(name, "x_") {
			dir = filepath.Join(site, "connectors", name)
		}
		os.MkdirAll(dir, 0o755)
		if err := os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(y), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reg := meta.LoadOpts(meta.Options{AppsDir: "../../testdata/modules-apps/apps", SiteDir: site, ConnectorsDir: cat}, nil)
	if reg.Site == nil {
		t.Fatal("no site")
	}
	if reg.Site.System == nil {
		reg.Site.System = map[string]any{}
	}
	orgs := map[string]any{}
	for o, m := range auth {
		orgs[o] = m
	}
	reg.Site.System["connector_auth"] = map[string]any{"orgs": orgs}
	cur := &atomic.Pointer[meta.Registry]{}
	cur.Store(reg)
	get := func() *meta.Registry { return cur.Load() }
	rt := &Runtime{Resolver: Resolver{Reg: get, Secrets: &secrets.Service{Reg: get, DB: db}}, DB: db}
	testRegs.Store(rt, cur)
	return rt
}

// testRegs holds each test runtime's registry, so a test can swap the auth values while subscriptions read them.
var testRegs sync.Map

// setTestAuth replaces org's auth values of a transportRT runtime (a key rotated through system.rk).
func setTestAuth(t *testing.T, rt *Runtime, auth map[string]map[string]any) {
	t.Helper()
	v, _ := testRegs.Load(rt)
	cur := v.(*atomic.Pointer[meta.Registry])
	old := cur.Load()
	reg := *old
	site := *old.Site
	sys := map[string]any{}
	for k, x := range old.Site.System {
		sys[k] = x
	}
	orgs := map[string]any{}
	for o, m := range auth {
		orgs[o] = m
	}
	sys["connector_auth"] = map[string]any{"orgs": orgs}
	site.System = sys
	reg.Site = &site
	cur.Store(&reg)
}

func TestParsePrivateNets(t *testing.T) {
	if n, err := ParsePrivateNets(" 10.20.0.0/16, 192.168.1.0/24 ,fd00::/8"); err != nil || len(n) != 3 {
		t.Fatalf("got %v %v", n, err)
	}
	for _, bad := range []string{"127.0.0.0/8", "169.254.169.254/32", "8.8.8.0/24", "10.0.0.0/7", "0.0.0.0/0", "::1/128", "nope"} {
		if _, err := ParsePrivateNets(bad); err == nil {
			t.Errorf("%s: accepted", bad)
		}
	}
}

// The private-network allowance (contract 0094 §3): only a company connector whose block says network: private
// reaches the operator's networks, and the address is recorded; a catalogue connector never does.
func TestTransportDialPrivate(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	_, lo, _ := net.ParseCIDR("127.0.0.0/8") // stands in for a private network: ParsePrivateNets never allows loopback
	rt := &Runtime{Egress: Egress{Public: true, Private: []*net.IPNet{lo}}}
	try := func(connector string, private bool) (string, error) {
		rec := &dialRecord{}
		c, err := rt.transportDial(connector, private, rec, time.Second)(context.Background(), "tcp", ln.Addr().String())
		if c != nil {
			c.Close()
		}
		return rec.get(), err
	}
	if addr, err := try("x_gudang", true); err != nil || addr != ln.Addr().String() {
		t.Errorf("company, private: %q %v", addr, err)
	}
	if _, err := try("x_gudang", false); !errors.Is(err, ErrEgressRefused) {
		t.Errorf("company, public: %v", err)
	}
	if _, err := try("gudang", true); !errors.Is(err, ErrEgressRefused) {
		t.Errorf("catalogue, private: %v", err)
	}
	rt.Egress = Egress{} // a self-hosted kernel without a policy: a company connector is still public only
	if _, err := try("x_gudang", false); !errors.Is(err, ErrEgressRefused) {
		t.Errorf("company under an open policy: %v", err)
	}
}

func TestTransportTLS(t *testing.T) {
	ca := newTestCA(t, "db.test")
	if _, err := transportTLS("verify-ca", "", "", "h"); !errors.Is(err, ErrTLSConfig) {
		t.Errorf("verify-ca without ca: %v", err)
	}
	if _, err := transportTLS("disable", "", "", "h"); !errors.Is(err, ErrTLSConfig) {
		t.Errorf("disable: %v", err)
	}
	if _, err := transportTLS("verify-full", "not pem", "", "h"); !errors.Is(err, ErrTLSConfig) {
		t.Errorf("bad ca: %v", err)
	}
	cfg, err := transportTLS("", ca.PEM, "", "db.test")
	if err != nil || cfg.ServerName != "db.test" || cfg.InsecureSkipVerify || cfg.MinVersion != tls.VersionTLS12 {
		t.Errorf("verify-full: %+v %v", cfg, err)
	}
}

// Review M3: a db: or mqtt: connection never reaches the kernel's own database or listening address, under any
// policy and through the private allowance too.
func TestTransportDialOwn(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	addr := ln.Addr().String()
	_, port, _ := net.SplitHostPort(addr)
	own := OwnAddresses("postgres://rangka@127.0.0.1:"+port+"/rangka?sslmode=disable", ":8080", func(string) ([]string, error) { return nil, errors.New("no dns") })
	found := map[string]bool{}
	for _, a := range own {
		found[a.String()] = true
	}
	if !found[addr] || !found["127.0.0.1:8080"] {
		t.Fatalf("own addresses %v", own)
	}
	_, lo, _ := net.ParseCIDR("127.0.0.0/8")
	for _, rt := range []*Runtime{
		{Own: own}, // a self-hosted kernel without a policy
		{Own: own, Egress: Egress{Public: true, Private: []*net.IPNet{lo}}}, // the allowance covers the address
	} {
		for _, conn := range []string{"gudang", "x_gudang"} {
			c, err := rt.transportDial(conn, true, &dialRecord{}, time.Second)(context.Background(), "tcp", addr)
			if c != nil {
				c.Close()
			}
			if !errors.Is(err, ErrEgressRefused) || !strings.Contains(err.Error(), "the kernel's own service") {
				t.Errorf("%s with %+v: %v", conn, rt.Egress, err)
			}
		}
	}
	// another port of the same host stays reachable for a catalogue connector under an open policy
	ln2, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln2.Close()
	go func() {
		c, err := ln2.Accept()
		if err == nil {
			c.Close()
		}
	}()
	c, err := (&Runtime{Own: own}).transportDial("gudang", false, &dialRecord{}, time.Second)(context.Background(), "tcp", ln2.Addr().String())
	if err != nil {
		t.Fatalf("another port: %v", err)
	}
	c.Close()
}
