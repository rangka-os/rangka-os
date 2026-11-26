package connectors

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
	"github.com/rangka-os/rangka-os/kernel/internal/secrets"
)

// signedResolver is a Resolver over one in-memory connector "c" whose auth values are system.rk literals (env driver).
func signedResolver(conn map[string]any, auth map[string]any) *Resolver {
	reg := &meta.Registry{Connectors: map[string]*rk.Doc{"c": {Data: conn}},
		Site: &meta.Site{System: map[string]any{"connector_auth": map[string]any{"c": auth}}}}
	get := func() *meta.Registry { return reg }
	return &Resolver{Reg: get, Secrets: &secrets.Service{Reg: get, Getenv: func(string) (string, bool) { return "", false }}}
}

func connWith(auth map[string]any, url string, headers map[string]any) map[string]any {
	req := map[string]any{"method": "GET", "url": url}
	if headers != nil {
		req["headers"] = headers
	}
	return map[string]any{"name": "c", "hosts": []any{"example.amazonaws.com", "bank.example.com"}, "auth": auth,
		"actions": []any{map[string]any{"name": "a", "request": req}}}
}

var awsAuth = map[string]any{"type": "hmac",
	"fields": []any{map[string]any{"name": "access_key_id"}, map[string]any{"name": "secret_access_key", "secret": true}, map[string]any{"name": "region"}},
	"sign":   map[string]any{"alg": "aws-sigv4", "service": "service", "region": "{auth.region}", "key_id": "access_key_id", "key": "secret_access_key"}}

func TestRenderSigV4(t *testing.T) {
	pinSignNow(t, time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))
	vals := map[string]any{"access_key_id": awsKeyID, "secret_access_key": awsSecret, "region": "us-east-1"}
	r := signedResolver(connWith(awsAuth, "https://example.amazonaws.com/?Param2=value2&Param1=value1", nil), vals)
	out, err := r.Render(context.Background(), "o", "c", "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Secret || out.URL != "https://example.amazonaws.com/?Param1=value1&Param2=value2" ||
		!strings.HasSuffix(out.Headers["Authorization"], "Signature=b97d918cfa904a5beff61c982a1b6f458b799221646efd99d3219ec94cdf2500") {
		t.Fatalf("rendered %v %s %v", out.Secret, out.URL, out.Headers)
	}
	if got := out.scrub.String("echo " + awsSecret); strings.Contains(got, awsSecret) {
		t.Fatalf("secret not scrubbed: %s", got)
	}
	// a host outside hosts: is refused, signed or not
	r = signedResolver(connWith(awsAuth, "https://other.amazonaws.com/", nil), vals)
	if _, err := r.Render(context.Background(), "o", "c", "a", nil); !errors.Is(err, ErrHostRefused) {
		t.Fatalf("undeclared host: %v", err)
	}
	// the secret access key in an action header is never sent
	r = signedResolver(connWith(awsAuth, "https://example.amazonaws.com/", map[string]any{"X-Leak": "{auth.secret_access_key}"}), vals)
	if _, err := r.Render(context.Background(), "o", "c", "a", nil); !errors.Is(err, ErrKeySent) {
		t.Fatalf("key in header: %v", err)
	}
	// unset region: needs auth
	delete(vals, "region")
	r = signedResolver(connWith(awsAuth, "https://example.amazonaws.com/", nil), vals)
	if _, err := r.Render(context.Background(), "o", "c", "a", nil); !errors.Is(err, ErrNeedsAuth) {
		t.Fatalf("unset region: %v", err)
	}
}

func TestRenderRSAKeyInvalidIsReportedWithoutTheKey(t *testing.T) {
	auth := map[string]any{"type": "hmac", "fields": []any{map[string]any{"name": "client_id"}, map[string]any{"name": "private_key", "secret": true}},
		"sign": map[string]any{"alg": "rsa-sha256", "key": "private_key", "header": "X-SIGNATURE", "lines": []any{"{auth.client_id}"}}}
	bad := "-----BEGIN RSA PRIVATE KEY-----\nc2VjcmV0LWtleS1tYXRlcmlhbA==\n-----END RSA PRIVATE KEY-----"
	r := signedResolver(connWith(auth, "https://bank.example.com/token", nil), map[string]any{"client_id": "c1", "private_key": bad})
	_, err := r.Render(context.Background(), "o", "c", "a", nil)
	if !errors.Is(err, ErrKeyInvalid) || strings.Contains(err.Error(), "c2VjcmV0") {
		t.Fatalf("bad key: %v", err)
	}
	r = signedResolver(connWith(auth, "https://bank.example.com/token", nil), map[string]any{"client_id": "c1", "private_key": testRSAKey})
	out, err := r.Render(context.Background(), "o", "c", "a", nil)
	if err != nil || out.Headers["X-SIGNATURE"] == "" || !out.Secret {
		t.Fatalf("good key: %v %v", err, out)
	}
}

// testPKI is a CA, a server certificate for 127.0.0.1 and a client certificate, all made here.
type testPKI struct {
	pool                  *x509.CertPool
	server                tls.Certificate
	clientCert, clientKey string
	otherKey              string
}

func newPKI(t *testing.T) *testPKI {
	t.Helper()
	key := func() (*ecdsa.PrivateKey, string) {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		der, _ := x509.MarshalPKCS8PrivateKey(k)
		return k, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	}
	caKey, _ := key()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test ca"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ = x509.ParseCertificate(caDER)
	issue := func(cn string, usage x509.ExtKeyUsage, serial int64) (string, string) {
		k, kp := key()
		tpl := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: cn}, NotBefore: time.Now().Add(-time.Hour),
			NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{usage}, KeyUsage: x509.KeyUsageDigitalSignature}
		if usage == x509.ExtKeyUsageServerAuth {
			tpl.DNSNames = []string{"bank.example.com"}
		}
		der, err := x509.CreateCertificate(rand.Reader, tpl, ca, &k.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), kp
	}
	p := &testPKI{pool: x509.NewCertPool()}
	p.pool.AddCert(ca)
	sc, sk := issue("bank", x509.ExtKeyUsageServerAuth, 2)
	if p.server, err = tls.X509KeyPair([]byte(sc), []byte(sk)); err != nil {
		t.Fatal(err)
	}
	p.clientCert, p.clientKey = issue("partner-001", x509.ExtKeyUsageClientAuth, 3)
	_, p.otherKey = key()
	return p
}

var tlsAuth = map[string]any{"type": "token",
	"fields": []any{map[string]any{"name": "client_cert"}, map[string]any{"name": "client_key", "secret": true}},
	"tls":    map[string]any{"client_cert": "client_cert", "client_key": "client_key"}}

func TestRenderTLSClientCert(t *testing.T) {
	p := newPKI(t)
	ctx := context.Background()
	r := signedResolver(connWith(tlsAuth, "https://bank.example.com/balance", nil), map[string]any{"client_cert": p.clientCert, "client_key": p.clientKey})
	out, err := r.Render(ctx, "o", "c", "a", nil)
	if err != nil || out.cert == nil || out.certID == "" || !out.Secret {
		t.Fatalf("render: %v %+v", err, out)
	}
	// the key one line with literal \n (an environment variable) reads the same
	r = signedResolver(connWith(tlsAuth, "https://bank.example.com/balance", nil), map[string]any{"client_cert": p.clientCert, "client_key": strings.ReplaceAll(strings.TrimSpace(p.clientKey), "\n", `\n`)})
	if out2, err := r.Render(ctx, "o", "c", "a", nil); err != nil || out2.certID == "" {
		t.Fatalf("one-line key: %v", err)
	}
	for name, tc := range map[string]struct {
		url  string
		vals map[string]any
		want error
	}{
		"unset key":     {"https://bank.example.com/x", map[string]any{"client_cert": p.clientCert}, ErrNeedsAuth},
		"unset cert":    {"https://bank.example.com/x", map[string]any{"client_key": p.clientKey}, ErrNeedsAuth},
		"key mismatch":  {"https://bank.example.com/x", map[string]any{"client_cert": p.clientCert, "client_key": p.otherKey}, ErrKeyInvalid},
		"not pem":       {"https://bank.example.com/x", map[string]any{"client_cert": "nope", "client_key": p.clientKey}, ErrKeyInvalid},
		"plain http":    {"http://bank.example.com/x", map[string]any{"client_cert": p.clientCert, "client_key": p.clientKey}, ErrHostRefused},
		"other host":    {"https://evil.example.net/x", map[string]any{"client_cert": p.clientCert, "client_key": p.clientKey}, ErrHostRefused},
		"key in header": {"https://bank.example.com/x", map[string]any{"client_cert": p.clientCert, "client_key": p.clientKey}, ErrKeySent},
	} {
		var hdr map[string]any
		if name == "key in header" {
			hdr = map[string]any{"X-Key": "{auth.client_key}"}
		}
		r := signedResolver(connWith(tlsAuth, tc.url, hdr), tc.vals)
		_, err := r.Render(ctx, "o", "c", "a", nil)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), "PRIVATE KEY") {
			t.Errorf("%s: key material in %v", name, err)
		}
	}
}

// The client presents the certificate to a server that requires one; without it the handshake fails.
func TestClientPresentsCertificate(t *testing.T) {
	p := newPKI(t)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.TLS.PeerCertificates[0].Subject.CommonName)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{p.server}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: p.pool}
	srv.StartTLS()
	defer srv.Close()
	r := signedResolver(connWith(tlsAuth, "https://bank.example.com/x", nil), map[string]any{"client_cert": p.clientCert, "client_key": p.clientKey})
	out, err := r.Render(context.Background(), "o", "c", "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	base := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: p.pool, ServerName: "bank.example.com"}}
	for _, eg := range []Egress{{}, {Public: true, Allow: allowLoopback(t)}} {
		rt := &Runtime{HTTP: &http.Client{Transport: base}, Egress: eg}
		c, err := rt.clientCert(false, true, "bank.example.com", out.cert, out.certID)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Get(srv.URL)
		if err != nil {
			t.Fatalf("egress %+v: %v", eg, err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(b) != "partner-001" {
			t.Fatalf("server saw %q", b)
		}
		// the same certificate reuses its pool; the base client is untouched
		c2, _ := rt.clientCert(false, true, "bank.example.com", out.cert, out.certID)
		if c2.Transport != c.Transport || base.TLSClientConfig.Certificates != nil {
			t.Fatal("transport not reused, or the base transport changed")
		}
		if _, err := rt.client(false, true, "bank.example.com").Get(srv.URL); err == nil {
			t.Fatal("no client certificate: the server should refuse the handshake")
		}
	}
	// a transport the kernel cannot configure refuses instead of sending without the certificate
	rt := &Runtime{HTTP: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("sent") })}}
	if _, err := rt.clientCert(false, true, "bank.example.com", out.cert, out.certID); err == nil {
		t.Fatal("custom transport accepted")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func allowLoopback(t *testing.T) []*net.IPNet {
	_, lo, err := net.ParseCIDR("127.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	return []*net.IPNet{lo}
}
