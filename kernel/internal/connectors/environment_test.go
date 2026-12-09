package connectors

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// envResolver serves one connector with a sandbox and a production environment; active is the stored choice ("" =
// none stored).
func envResolver(active string) *Resolver {
	c := map[string]any{
		"name":  "pay",
		"hosts": []any{"api.sandbox.example.com", "api.example.com"},
		"environments": []any{
			map[string]any{"name": "production", "values": map[string]any{"api_host": "api.example.com", "base": "https://api.example.com/v2"}},
			map[string]any{"name": "sandbox", "test": true, "values": map[string]any{"api_host": "api.sandbox.example.com", "base": "https://api.sandbox.example.com/v2"}},
		},
		"auth": map[string]any{"type": "none"},
		"actions": []any{
			map[string]any{"name": "get", "request": map[string]any{"method": "GET", "url": "https://{env.api_host}/payments/{input.ref}",
				"headers": map[string]any{"X-Base": "{env.base}"}}},
			map[string]any{"name": "base", "request": map[string]any{"method": "GET", "url": "{env.base}/ping"}},
			map[string]any{"name": "fixed", "request": map[string]any{"method": "GET", "url": "https://api.example.com/ping"}},
			map[string]any{"name": "any", "request": map[string]any{"method": "GET", "url": "https://{input.host}/ping"}},
		},
	}
	reg := &meta.Registry{Connectors: map[string]*rk.Doc{"pay": {Data: c}}}
	return &Resolver{Reg: func() *meta.Registry { return reg },
		ActiveEnv: func(ctx context.Context, org, connector string) (string, error) { return active, nil }}
}

// Contract 0079 §2: {env.x} comes from the active environment (the first test one by default), unescaped in a URL;
// a request to a host only another environment names is refused, with or without a secret.
func TestRenderEnvironment(t *testing.T) {
	ctx := context.Background()
	r := envResolver("")
	req, err := r.Render(ctx, "o1", "pay", "get", map[string]any{"ref": "A/1"})
	if err != nil {
		t.Fatal(err)
	}
	if req.URL != "https://api.sandbox.example.com/payments/A%2F1" || req.Headers["X-Base"] != "https://api.sandbox.example.com/v2" || req.Environment != "sandbox" {
		t.Errorf("default sandbox: %s %v %q", req.URL, req.Headers, req.Environment)
	}
	if req, err := r.Render(ctx, "o1", "pay", "base", nil); err != nil || req.URL != "https://api.sandbox.example.com/v2/ping" {
		t.Errorf("base URL: %v %v", req, err)
	}
	if _, err := r.Render(ctx, "o1", "pay", "fixed", nil); !errors.Is(err, ErrEnvironmentHost) {
		t.Errorf("sandbox to a production host: %v", err)
	}
	if _, err := r.Render(ctx, "o1", "pay", "any", map[string]any{"host": "API.example.com"}); !errors.Is(err, ErrEnvironmentHost) {
		t.Errorf("sandbox to a production host from input: %v", err)
	}
	if req, err := r.Render(ctx, "o1", "pay", "any", map[string]any{"host": "other.example.org"}); err != nil || req.Host != "other.example.org" {
		t.Errorf("a host no environment names: %v %v", req, err)
	}
	p := envResolver("production")
	if req, err := p.Render(ctx, "o1", "pay", "fixed", nil); err != nil || req.Environment != "production" {
		t.Errorf("production: %v %v", req, err)
	}
	if req, err := p.Render(ctx, "o1", "pay", "get", map[string]any{"ref": "1"}); err != nil || req.URL != "https://api.example.com/payments/1" {
		t.Errorf("production get: %v %v", req, err)
	}
	// a stored name the connector no longer declares falls back to the default
	if req, err := envResolver("staging").Render(ctx, "o1", "pay", "get", map[string]any{"ref": "1"}); err != nil || req.Environment != "sandbox" {
		t.Errorf("undeclared stored name: %v %v", req, err)
	}
}

// A connector without environments renders as before, with no environment.
func TestRenderWithoutEnvironments(t *testing.T) {
	c := map[string]any{"name": "plain", "auth": map[string]any{"type": "none"},
		"actions": []any{map[string]any{"name": "ping", "request": map[string]any{"method": "GET", "url": "https://api.example.com/ping"}}}}
	reg := &meta.Registry{Connectors: map[string]*rk.Doc{"plain": {Data: c}}}
	r := &Resolver{Reg: func() *meta.Registry { return reg }}
	req, err := r.Render(context.Background(), "o1", "plain", "ping", nil)
	if err != nil || req.Environment != "" || req.URL != "https://api.example.com/ping" {
		t.Fatalf("%v %v", req, err)
	}
}

// Review L2: a trailing dot or upper case does not hide a host of another environment.
func TestForeignHostNormalised(t *testing.T) {
	r := envResolver("")
	for _, h := range []string{"api.example.com.", "API.EXAMPLE.COM."} {
		if _, err := r.Render(context.Background(), "o1", "pay", "any", map[string]any{"host": h}); !errors.Is(err, ErrEnvironmentHost) {
			t.Errorf("%s: %v", h, err)
		}
	}
}

// Review L1: a redirect from the active environment's host to another environment's host is refused before it is
// followed, with or without a secret.
func TestRedirectToOtherEnvironmentRefused(t *testing.T) {
	var hits int
	prod := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer prod.Close()
	sb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://localhost:"+prod.URL[strings.LastIndex(prod.URL, ":")+1:]+"/x", http.StatusFound)
	}))
	defer sb.Close()
	refuse := func(h string) bool { return meta.NormHost(h) == "localhost" }
	refusing, _ := (&Runtime{}).clientFor(false, false, "127.0.0.1", nil, false, refuse)
	_, err := refusing.Get(sb.URL)
	if !errors.Is(err, ErrEnvironmentHost) || hits != 0 {
		t.Fatalf("redirect: %v, %d hits", err, hits)
	}
	following, _ := (&Runtime{}).clientFor(false, false, "127.0.0.1", nil, false, nil)
	if resp, err := following.Get(sb.URL); err != nil || hits != 1 {
		t.Fatalf("without an environment the redirect is followed: %v, %d hits", err, hits)
	} else {
		resp.Body.Close()
	}
	c := map[string]any{"environments": []any{
		map[string]any{"name": "sandbox", "test": true, "values": map[string]any{"h": "sb.example.com"}},
		map[string]any{"name": "production", "values": map[string]any{"h": "api.example.com"}},
	}}
	f := envRefusal(c, "sandbox")
	if f == nil || !f("API.example.com.") || f("sb.example.com") || f("other.example.org") || envRefusal(c, "") != nil {
		t.Fatal("envRefusal")
	}
}

// Review L4: a call pinned to an environment (the one active when its job was queued) runs there even after a
// switch; a pinned name the connector no longer declares falls back to the active one.
func TestRenderPinnedEnvironment(t *testing.T) {
	ctx := WithEnvironment(context.Background(), "production")
	req, err := envResolver("sandbox").Render(ctx, "o1", "pay", "fixed", nil)
	if err != nil || req.Environment != "production" {
		t.Fatalf("pinned production while sandbox is active: %v %v", req, err)
	}
	// re-review N2: a pin the connector no longer declares is refused, never sent to another environment
	if _, err := envResolver("production").Render(WithEnvironment(context.Background(), "staging"), "o1", "pay", "fixed", nil); !errors.Is(err, ErrEnvironmentGone) {
		t.Fatalf("an undeclared pin: %v", err)
	}
	plain := &Resolver{Reg: func() *meta.Registry {
		return &meta.Registry{Connectors: map[string]*rk.Doc{"plain": {Data: map[string]any{"name": "plain", "auth": map[string]any{"type": "none"},
			"actions": []any{map[string]any{"name": "ping", "request": map[string]any{"method": "GET", "url": "https://api.example.com/ping"}}}}}}}
	}}
	if _, err := plain.Render(WithEnvironment(context.Background(), "sandbox"), "o1", "plain", "ping", nil); !errors.Is(err, ErrEnvironmentGone) {
		t.Fatalf("a pin on a connector that dropped its environments: %v", err)
	}
}

// Re-review N6: an environment that cannot be read makes the OAuth2 refresh fail transiently (retried, the token
// kept), not as a refused token; a gone pin keeps the token too.
func TestRefreshEnvironmentReadError(t *testing.T) {
	c := map[string]any{"name": "oa", "hosts": []any{"auth.example.com", "auth-sb.example.com"},
		"environments": []any{
			map[string]any{"name": "sandbox", "test": true, "values": map[string]any{"h": "auth-sb.example.com"}},
			map[string]any{"name": "production", "values": map[string]any{"h": "auth.example.com"}},
		},
		"auth": map[string]any{"type": "oauth2", "token_url": "https://auth-sb.example.com/token"}}
	reg := &meta.Registry{Connectors: map[string]*rk.Doc{"oa": {Data: c}}}
	rt := &Runtime{Resolver: Resolver{Reg: func() *meta.Registry { return reg },
		ActiveEnv: func(context.Context, string, string) (string, error) { return "", errors.New("connection reset") }}}
	err := rt.refresh(context.Background(), "o1", "oa", c)
	var ce *CallError
	if !errors.As(err, &ce) || !ce.Retryable || !keepToken(err) {
		t.Fatalf("read error: %#v", err)
	}
	err = rt.refresh(WithEnvironment(context.Background(), "staging"), "o1", "oa", c)
	if !errors.Is(err, ErrEnvironmentGone) || !keepToken(err) {
		t.Fatalf("gone pin: %v", err)
	}
	if keepToken(errors.New("HTTP 400: invalid_grant")) {
		t.Fatal("a refused token is kept")
	}
}
