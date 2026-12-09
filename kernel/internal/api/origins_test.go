package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
)

func TestNormOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://Kopi.Example":       "https://kopi.example",
		"https://kopi.example:443":   "https://kopi.example",
		"http://kopi.example:80":     "http://kopi.example",
		"http://localhost:8000":      "http://localhost:8000",
		"https://kopi.example/":      "https://kopi.example",
		"http://[::1]:8080":          "http://[::1]:8080",
		"null":                       "",
		"*":                          "",
		"https://*.kopi.example":     "",
		"https://kopi.example/app":   "",
		"https://a@kopi.example":     "",
		"ftp://kopi.example":         "",
		"kopi.example":               "",
		"https://kopi.example?x=1":   "",
		"chrome-extension://abcdefg": "",
		"https://bücher.example":     "https://xn--bcher-kva.example",
		"https://BÜCHER.example:443": "https://xn--bcher-kva.example",
		"http://kopi.example:080":    "http://kopi.example",
		"http://kopi.example:08000":  "http://kopi.example:8000",
		"https://kopi.example:0443":  "https://kopi.example",
		"http://kopi.example:0":      "",
		"http://kopi.example:99999":  "",
		"http://kopi.example:":       "",
		"http://kopi.example:8o":     "",
	} {
		got, ok := normOrigin(in)
		if got != want || ok != (want != "") {
			t.Errorf("normOrigin(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	if o := issuerOrigin("https://Kopi.Example:443/rangka/"); o != "https://kopi.example" {
		t.Errorf("issuerOrigin = %q", o)
	}
	if o := issuerOrigin("not a url"); o != "" {
		t.Errorf("issuerOrigin of a broken issuer = %q", o)
	}
}

// The allow-list is the issuer's origin plus RANGKA_CORS_ORIGINS; a bad entry is logged and skipped.
func TestCORSOriginsList(t *testing.T) {
	var logged []string
	s := &Server{Auth: &auth.Service{Issuer: "https://kopi.example/id"}, Log: func(f string, a ...any) { logged = append(logged, f) }}
	s.corsOrigins.env = "http://localhost:8000 https://*.kopi.example,https://console.kopi.example https://bücher.example http://kopi.example:080 http://x.example:0 https://x.example/app"
	for o, want := range map[string]bool{
		"https://kopi.example": true, "http://localhost:8000": true, "https://console.kopi.example": true,
		"https://xn--bcher-kva.example": true, "http://kopi.example": true, "http://kopi.example:8080": false, "https://evil.kopi.example": false, "http://localhost:8001": false, "": false,
	} {
		if s.originAllowed(o) != want {
			t.Errorf("originAllowed(%q) != %v", o, want)
		}
	}
	if len(logged) != 3 {
		t.Errorf("logged %v, want one line for each rejected entry (wildcard, port 0, path)", logged)
	}
}

// An old browser (no Sec-Fetch-Site) proves the same origin by naming the host it called; X-Forwarded-Host counts
// only from a trusted proxy.
func TestSameOriginWriteHost(t *testing.T) {
	s := &Server{Auth: &auth.Service{Issuer: "http://localhost:8080"}}
	s.proxies.env = "10.0.0.1"
	req := func(origin, host, fwd, remote string) *http.Request {
		r := httptest.NewRequest("POST", "/api/v1/tokens", nil)
		r.Host, r.RemoteAddr = host, remote+":5000"
		r.Header.Set("Origin", origin)
		if fwd != "" {
			r.Header.Set("X-Forwarded-Host", fwd)
		}
		return r
	}
	for _, c := range []struct {
		origin, host, fwd, remote string
		want                      bool
	}{
		{"https://kopi.example", "kopi.example", "", "192.0.2.1", true},
		{"https://kopi.example", "kopi.example:443", "", "192.0.2.1", true},
		{"https://evil.kopi.example", "kopi.example", "", "192.0.2.1", false},
		{"https://kopi.example", "10.0.0.9:8080", "kopi.example", "10.0.0.1", true},
		{"https://kopi.example", "10.0.0.9:8080", "kopi.example", "192.0.2.1", false}, // untrusted proxy
		{"https://evil.kopi.example", "10.0.0.9:8080", "kopi.example", "10.0.0.1", false},
		{"http://localhost:8080", "127.0.0.1:8080", "", "127.0.0.1", true}, // the issuer
	} {
		if got := s.sameOriginWrite(req(c.origin, c.host, c.fwd, c.remote)); got != c.want {
			t.Errorf("%+v: sameOriginWrite = %v", c, got)
		}
	}
	// a browser that says same-site is not believed on its Host
	r := req("https://kopi.example", "kopi.example", "", "192.0.2.1")
	r.Header.Set("Sec-Fetch-Site", "same-site")
	if s.sameOriginWrite(r) {
		t.Error("Sec-Fetch-Site same-site passed on Host")
	}
}

// The exemptions match the escaped path, as the mux routes it: "/p%2Fx" is a one-segment path there, not a portal
// route, so a foreign-origin write to it is refused even when some route would take it.
func TestSameOriginWriteEscapedPath(t *testing.T) {
	s := &Server{Auth: &auth.Service{Issuer: "https://kopi.example"}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /{x}", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	mux.HandleFunc("POST /p/{rest...}", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(201) })
	h := s.cors(mux)
	for path, want := range map[string]int{"/p%2Fx": 403, "/hooks%2Fx": 403, "/_rangka%2Ftick": 403, "/oauth%2Ftoken": 403, "/p/x": 201} {
		r := httptest.NewRequest("POST", path, nil)
		r.Header.Set("Origin", "https://evil.kopi.example")
		r.Header.Set("Sec-Fetch-Site", "same-site")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("POST %s from a sibling = %d, want %d: %s", path, w.Code, want, w.Body)
		}
		if want == 403 && !strings.Contains(w.Body.String(), "origin_not_allowed") {
			t.Errorf("POST %s: %s", path, w.Body)
		}
	}
}

// --dev-open answers only on localhost, loopback addresses and the issuer's host (DNS rebinding guard); a kernel
// without --dev-open answers any Host.
func TestDevOpenHost(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	for _, c := range []struct {
		dev  bool
		host string
		want int
	}{
		{true, "localhost:8080", 200}, {true, "127.0.0.1:8080", 200}, {true, "[::1]:8080", 200}, {true, "app.localhost", 200},
		{true, "kopi.example:8080", 200}, {true, "rebind.attacker.example:8080", 403}, {true, "192.168.1.5:8080", 403},
		{true, "localhost.attacker.example", 403}, {false, "rebind.attacker.example:8080", 200},
	} {
		s := &Server{Auth: &auth.Service{Issuer: "http://kopi.example:8080", DevOpen: c.dev}}
		r := httptest.NewRequest("GET", "/api/v1/meta", nil)
		r.Host = c.host
		w := httptest.NewRecorder()
		s.cors(ok).ServeHTTP(w, r)
		if w.Code != c.want || (c.want == 403 && !strings.Contains(w.Body.String(), "host_not_allowed")) {
			t.Errorf("dev-open %v Host %s = %d %s, want %d", c.dev, c.host, w.Code, w.Body, c.want)
		}
	}
}
