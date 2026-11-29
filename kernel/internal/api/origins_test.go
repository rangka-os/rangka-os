package api

import (
	"net/http"
	"net/http/httptest"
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
	s.corsOrigins.env = "http://localhost:8000 https://*.kopi.example,https://console.kopi.example"
	for o, want := range map[string]bool{
		"https://kopi.example": true, "http://localhost:8000": true, "https://console.kopi.example": true,
		"http://kopi.example": false, "https://evil.kopi.example": false, "http://localhost:8001": false, "": false,
	} {
		if s.originAllowed(o) != want {
			t.Errorf("originAllowed(%q) != %v", o, want)
		}
	}
	if len(logged) != 1 {
		t.Errorf("logged %v, want one line for the wildcard", logged)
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
