package server

import (
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

const (
	evilOrigin    = "https://evil.kopi.example"    // a sibling host under the same registrable domain
	consoleOrigin = "https://console.kopi.example" // an origin the operator lists in RANGKA_CORS_ORIGINS
)

// newCatalogueEnv is newEnv from this repo's v0 catalogue alone (no sibling rangka-connectors checkout), so the
// CORS tests run wherever a database is set and never skip for a missing sibling.
func newCatalogueEnv(t *testing.T, devOpen bool) *env {
	t.Helper()
	return newEnvWith(t, devOpen, func(dir string) (string, string) {
		for _, p := range []string{testdb.Catalogue("apps"), testdb.Catalogue("fixtures"), testdb.Catalogue("sites")} {
			if out, err := exec.Command("cp", "-r", p, filepath.Join(dir, filepath.Base(p))).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		}
		return filepath.Join(dir, "apps"), filepath.Join(dir, "sites", "kopi-senja")
	})
}

// from sends the request with these headers (Origin, Sec-Fetch-Site) and the env's own credential.
func (e *env) from(hdr map[string]string, status int, method, path string, body any) *resp {
	e.t.Helper()
	saved := e.hdr
	e.hdr = http.Header{}
	for k, v := range saved {
		e.hdr[k] = v
	}
	for k, v := range hdr {
		e.hdr.Set(k, v)
	}
	defer func() { e.hdr = saved }()
	return e.must(status, method, path, body)
}

func noCORS(t *testing.T, r *resp, what string) {
	t.Helper()
	for k := range r.Header {
		if strings.HasPrefix(k, "Access-Control-") {
			t.Fatalf("%s: %s = %q, want no CORS headers", what, k, r.Header.Get(k))
		}
	}
}

func credentialedCORS(t *testing.T, r *resp, origin, what string) {
	t.Helper()
	if r.Header.Get("Access-Control-Allow-Origin") != origin || r.Header.Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("%s: Allow-Origin %q Allow-Credentials %q, want %s with credentials", what,
			r.Header.Get("Access-Control-Allow-Origin"), r.Header.Get("Access-Control-Allow-Credentials"), origin)
	}
}

func wantVaryOrigin(t *testing.T, r *resp, what string) {
	t.Helper()
	if !strings.Contains(strings.Join(r.Header.Values("Vary"), ","), "Origin") {
		t.Fatalf("%s: Vary %q, want Origin", what, r.Header.Values("Vary"))
	}
}

// Credentialed CORS only for the kernel's own origin and RANGKA_CORS_ORIGINS; a sibling origin gets no CORS
// headers, its preflight is refused, and a cookie-authenticated write from it (minting an API token) is refused
// even as a simple request. A Bearer token is not ambient, so its write from any origin goes on (without CORS
// headers the browser just cannot read the answer).
func TestCORSAllowList(t *testing.T) {
	t.Setenv("RANGKA_CORS_ORIGINS", consoleOrigin+", https://nope/*")
	e := newCatalogueEnv(t, false)
	e.login()

	// a sibling origin: the read is answered (the server cannot stop the request) but carries no CORS headers
	r := e.from(map[string]string{"Origin": evilOrigin}, 200, "GET", "/api/v1/meta", nil)
	noCORS(t, r, "sibling GET")
	wantVaryOrigin(t, r, "sibling GET")
	// its credentialed token mint is refused, with Sec-Fetch-Site or without
	for _, h := range []map[string]string{{"Origin": evilOrigin}, {"Origin": evilOrigin, "Sec-Fetch-Site": "same-site"}} {
		r = e.from(h, 403, "POST", "/api/v1/tokens", map[string]any{"name": "stolen"})
		if get(r.JSON, "error", "code") != "origin_not_allowed" {
			t.Fatalf("sibling mint: %s", r.Body)
		}
		noCORS(t, r, "sibling mint")
	}
	// a form post without Origin but with Sec-Fetch-Site cross-site is refused too; "null" is no origin
	e.from(map[string]string{"Sec-Fetch-Site": "cross-site"}, 403, "POST", "/api/v1/tokens", map[string]any{"name": "x"})
	e.from(map[string]string{"Origin": "null"}, 403, "POST", "/api/v1/tokens", map[string]any{"name": "x"})
	// its preflight is refused without allow headers
	r = e.from(map[string]string{"Origin": evilOrigin, "Access-Control-Request-Method": "POST", "Access-Control-Request-Headers": "content-type"}, 403, "OPTIONS", "/api/v1/tokens", nil)
	noCORS(t, r, "sibling preflight")
	wantVaryOrigin(t, r, "sibling preflight")
	e.from(map[string]string{"Origin": evilOrigin, "Access-Control-Request-Method": "POST"}, 403, "OPTIONS", "/mcp", nil)

	// the configured origin: credentialed CORS, preflight passes, its write goes on
	r = e.from(map[string]string{"Origin": consoleOrigin}, 200, "GET", "/api/v1/meta", nil)
	credentialedCORS(t, r, consoleOrigin, "console GET")
	r = e.from(map[string]string{"Origin": consoleOrigin, "Access-Control-Request-Method": "POST"}, 204, "OPTIONS", "/api/v1/tokens", nil)
	credentialedCORS(t, r, consoleOrigin, "console preflight")
	if !strings.Contains(r.Header.Get("Access-Control-Allow-Headers"), "Rangka-Edge-Sync") || !strings.Contains(r.Header.Get("Access-Control-Allow-Methods"), "PATCH") {
		t.Fatalf("console preflight headers: %v", r.Header)
	}
	r = e.from(map[string]string{"Origin": consoleOrigin, "Sec-Fetch-Site": "same-site"}, 201, "POST", "/api/v1/tokens", map[string]any{"name": "console"})
	credentialedCORS(t, r, consoleOrigin, "console mint")
	// an origin is compared exactly: another port, scheme or a longer host is not the configured one
	for _, o := range []string{"https://console.kopi.example:8443", "http://console.kopi.example", "https://console.kopi.example.evil.example"} {
		noCORS(t, e.from(map[string]string{"Origin": o}, 200, "GET", "/api/v1/meta", nil), o)
		e.from(map[string]string{"Origin": o}, 403, "POST", "/api/v1/tokens", map[string]any{"name": "x"})
	}

	// the kernel's own origin: the web app's same-origin write (Sec-Fetch-Site same-origin, or an old browser whose
	// Origin names the host it calls); a request with neither header (curl, a server) also goes on
	e.from(map[string]string{"Origin": e.ts.URL, "Sec-Fetch-Site": "same-origin"}, 201, "POST", "/api/v1/tokens", map[string]any{"name": "app"})
	e.from(map[string]string{"Origin": e.ts.URL}, 201, "POST", "/api/v1/tokens", map[string]any{"name": "app-old-browser"})
	e.from(map[string]string{"Origin": "null", "Sec-Fetch-Site": "same-origin"}, 201, "POST", "/api/v1/tokens", map[string]any{"name": "app-no-referrer"})
	tok := e.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "cli"}).JSON["token"].(string)

	// a Bearer token from a foreign origin: the write goes on, still without CORS headers
	b := &env{t: t, s: e.s, ts: e.ts, token: tok}
	r = b.from(map[string]string{"Origin": evilOrigin, "Sec-Fetch-Site": "cross-site"}, 200, "POST", "/api/v1/notices/read", nil)
	noCORS(t, r, "bearer from a foreign origin")
}

// --dev-open answers without a credential, so it must not widen CORS: a foreign origin gets no CORS headers and
// its writes are refused; the kernel's own origin still works; a Host that is not local is refused.
func TestCORSDevOpen(t *testing.T) {
	t.Setenv("RANGKA_CORS_ORIGINS", "")
	e := newCatalogueEnv(t, true)
	noCORS(t, e.from(map[string]string{"Origin": "http://localhost:5173"}, 200, "GET", "/api/v1/meta", nil), "dev-open GET")
	e.from(map[string]string{"Origin": "http://localhost:5173"}, 403, "POST", "/api/v1/notices/read", nil)
	e.from(map[string]string{"Origin": "http://localhost:5173", "Access-Control-Request-Method": "POST"}, 403, "OPTIONS", "/mcp", nil)
	e.from(map[string]string{"Origin": e.ts.URL, "Sec-Fetch-Site": "same-origin"}, 200, "POST", "/api/v1/notices/read", nil)
	// DNS rebinding: a name that is not localhost, loopback or the issuer's host gets nothing, not even a read
	req, _ := http.NewRequest("GET", e.ts.URL+"/api/v1/meta", nil)
	req.Host = "rebind.attacker.example"
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 403 {
		t.Fatalf("dev-open with a rebinding Host = %d, want 403", res.StatusCode)
	}
}

// The OpenID endpoints public clients call from browsers answer any origin with "*" and no credentials; the
// token endpoint reads no cookie, so a foreign origin's post reaches it (and fails on its own terms).
func TestCORSOAuthPublic(t *testing.T) {
	t.Setenv("RANGKA_CORS_ORIGINS", "")
	e := newCatalogueEnv(t, false)
	e.login()
	for _, p := range []string{"/.well-known/openid-configuration", "/oauth/jwks"} {
		r := e.from(map[string]string{"Origin": evilOrigin}, 200, "GET", p, nil)
		if r.Header.Get("Access-Control-Allow-Origin") != "*" || r.Header.Get("Access-Control-Allow-Credentials") != "" {
			t.Fatalf("%s: %v", p, r.Header)
		}
	}
	r := e.from(map[string]string{"Origin": evilOrigin, "Access-Control-Request-Method": "POST", "Access-Control-Request-Headers": "content-type"}, 204, "OPTIONS", "/oauth/token", nil)
	if r.Header.Get("Access-Control-Allow-Origin") != "*" || r.Header.Get("Access-Control-Allow-Credentials") != "" {
		t.Fatalf("token preflight: %v", r.Header)
	}
	r = e.from(map[string]string{"Origin": evilOrigin, "Sec-Fetch-Site": "cross-site"}, 400, "POST", "/oauth/token", nil)
	if r.JSON["error"] != "unsupported_grant_type" && r.JSON["error"] != "invalid_request" {
		t.Fatalf("token from a foreign origin: %s", r.Body)
	}
	r = e.from(map[string]string{"Origin": evilOrigin}, 401, "GET", "/oauth/userinfo", nil)
	if r.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("userinfo: %v", r.Header)
	}
	// the consent form posts to the kernel's own origin; a foreign origin's form post with the cookie is refused
	e.from(map[string]string{"Origin": evilOrigin, "Sec-Fetch-Site": "same-site"}, 403, "POST", "/oauth/authorize", nil)
	noCORS(t, e.from(map[string]string{"Origin": evilOrigin}, 403, "POST", "/auth/logout", nil), "foreign logout")
}

// Webhooks are signed and server to server: an Origin header (or a cookie) on one never refuses it.
func TestCORSHooksUnaffected(t *testing.T) {
	e, _ := runtimeEnv(t)
	const path = "/hooks/kopi-senja/whatsapp_business/message_received"
	body := []byte(waMessage)
	req, _ := http.NewRequest("POST", e.ts.URL+path, strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hub-Signature-256", signed(body, waSecret))
	req.Header.Set("Origin", evilOrigin)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("signed hook with an Origin: %d", res.StatusCode)
	}
}

// Edge sync from a paired browser rides on the rk_device cookie: the web app's same-origin sync goes on, a
// sibling origin's is refused.
func TestCORSEdgeSync(t *testing.T) {
	t.Setenv("RANGKA_CORS_ORIGINS", "")
	x := newEdgeEnv(t)
	x.dev.hdr.Set("Origin", evilOrigin)
	x.dev.hdr.Set("Sec-Fetch-Site", "same-site")
	r := x.dev.must(403, "POST", "/api/v1/edge/events", map[string]any{"events": []any{x.shiftEv("k-evil", 1, "SESI-OUT01-K1-2610-009")}})
	noCORS(t, r, "sibling edge sync")
	x.dev.hdr.Set("Origin", x.owner.ts.URL)
	x.dev.hdr.Set("Sec-Fetch-Site", "same-origin")
	wantResult(t, x.send(x.shiftEv("k-1", 1, "SESI-OUT01-K1-2610-001"))[0], "k-1", "accepted", "")
}
