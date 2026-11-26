package connectors

import (
	"context"
	"errors"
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
