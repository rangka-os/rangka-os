package connectors

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
	"github.com/rangka-os/rangka-os/kernel/internal/secrets"
)

// Contract 0082 §6: account hosts at send time, with the env driver (no database). Each org binds its own subdomain;
// the token is bound to the same variable for every org, so only the host decides where it may go.

const acctToken = "acct-token-0082-zzzzzzzz"

func acctResolver(t *testing.T, values map[string]map[string]string) *Resolver {
	t.Helper()
	hd := map[string]any{
		"name":  "helpdesk",
		"hosts": []any{"api.example.com", "{auth.subdomain}.helpdesk.example.com"},
		"auth": map[string]any{"type": "token", "token_url": "https://{auth.subdomain}.helpdesk.example.com/oauth/token", "fields": []any{
			map[string]any{"name": "subdomain"},
			map[string]any{"name": "api_key", "secret": true},
		}},
		"actions": []any{
			map[string]any{"name": "get_ticket", "request": map[string]any{"method": "GET",
				"url":     "https://{auth.subdomain}.helpdesk.example.com/api/tickets/{input.id}",
				"headers": map[string]any{"Authorization": "Bearer {auth.api_key}"}}},
			map[string]any{"name": "status", "request": map[string]any{"method": "GET",
				"url": "https://{auth.subdomain}.helpdesk.example.com/status"}},
			map[string]any{"name": "fixed", "request": map[string]any{"method": "GET",
				"url": "https://api.example.com/me", "headers": map[string]any{"Authorization": "Bearer {auth.api_key}"}}},
			map[string]any{"name": "elsewhere", "request": map[string]any{"method": "GET",
				"url": "https://{input.host}/me", "headers": map[string]any{"Authorization": "Bearer {auth.api_key}"}}},
		},
	}
	store := map[string]any{
		"name":  "store",
		"hosts": []any{map[string]any{"pattern": "{auth.site_host}", "any_domain": true}},
		"auth": map[string]any{"type": "token", "fields": []any{
			map[string]any{"name": "site_host"},
			map[string]any{"name": "api_key", "secret": true},
		}},
		"actions": []any{map[string]any{"name": "orders", "request": map[string]any{"method": "GET",
			"url": "https://{auth.site_host}/wp-json/wc/v3/orders", "headers": map[string]any{"Authorization": "Bearer {auth.api_key}"}}}},
	}
	orgs := map[string]any{}
	for org, v := range values {
		orgs[org] = map[string]any{
			"helpdesk": map[string]any{"subdomain": v["subdomain"], "api_key": "${ACCT_TOKEN}"},
			"store":    map[string]any{"site_host": v["site_host"], "api_key": "${ACCT_TOKEN}"},
		}
	}
	reg := &meta.Registry{
		Connectors: map[string]*rk.Doc{"helpdesk": {Data: hd}, "store": {Data: store}},
		Site:       &meta.Site{System: map[string]any{"connector_auth": map[string]any{"orgs": orgs}}},
	}
	get := func() *meta.Registry { return reg }
	env := func(k string) (string, bool) { return acctToken, k == "ACCT_TOKEN" }
	return &Resolver{Reg: get, Secrets: &secrets.Service{Reg: get, Getenv: env}}
}

func TestAccountHostRender(t *testing.T) {
	ctx := context.Background()
	bad := []string{"evil.com#", "evil.com/", "evil.com?", "x@evil", "evil.com:443", "evil%2ecom", "zendesk.com.evil.com",
		"a.b", "-x", "xn--tk-viaa", "to ko"}
	vals := map[string]map[string]string{"good": {"subdomain": "Toko-Contoh", "site_host": "shop.example.com"}}
	for i, v := range bad {
		vals["bad"+string(rune('a'+i))] = map[string]string{"subdomain": v, "site_host": v}
	}
	r := acctResolver(t, vals)

	req, err := r.Render(ctx, "good", "helpdesk", "get_ticket", map[string]any{"id": "42"})
	if err != nil {
		t.Fatal(err)
	}
	if req.Host != "toko-contoh.helpdesk.example.com" || !req.Secret || req.AnyDomain ||
		req.Headers["Authorization"] != "Bearer "+acctToken || !strings.HasSuffix(req.URL, "/api/tickets/42") {
		t.Fatalf("good: %+v", req)
	}
	if req, err := r.Render(ctx, "good", "helpdesk", "fixed", nil); err != nil || req.Host != "api.example.com" {
		t.Fatalf("fixed host: %v %v", req, err)
	}
	// a host from input carries a secret only when it renders to an allowed host (a fixed one, or the org's own account
	// host, which is safe); these hosts are neither
	for _, h := range []string{"evil.example", "toko-contoh.helpdesk.example.com.evil.example"} {
		if _, err := r.Render(ctx, "good", "helpdesk", "elsewhere", map[string]any{"host": h}); !errors.Is(err, ErrHostRefused) {
			t.Errorf("input host %s: %v", h, err)
		}
	}
	// adversarial values: nothing renders, with or without a secret, and the refusal never shows the token
	for i, v := range bad {
		org := "bad" + string(rune('a'+i))
		for _, action := range []string{"get_ticket", "status"} {
			req, err := r.Render(ctx, org, "helpdesk", action, map[string]any{"id": "1"})
			if !errors.Is(err, ErrHostRefused) {
				host := ""
				if req != nil {
					host = req.Host
				}
				t.Errorf("%s %q: rendered to %q (%v), want secret_host_refused", action, v, host, err)
				continue
			}
			if strings.Contains(err.Error(), acctToken) {
				t.Errorf("%q: the refusal shows the token", v)
			}
		}
	}
}

func TestAccountHostAnyDomain(t *testing.T) {
	ctx := context.Background()
	r := acctResolver(t, map[string]map[string]string{
		"good": {"subdomain": "toko", "site_host": "Shop.Example.com"},
		"lo":   {"subdomain": "toko", "site_host": "localhost"},
		"ip":   {"subdomain": "toko", "site_host": "169.254.169.254"},
		"loc":  {"subdomain": "toko", "site_host": "nas.local"},
		"port": {"subdomain": "toko", "site_host": "shop.example.com:8443"},
	})
	req, err := r.Render(ctx, "good", "store", "orders", nil)
	if err != nil || req.Host != "shop.example.com" || !req.AnyDomain {
		t.Fatalf("owner domain: %+v %v", req, err)
	}
	for _, org := range []string{"lo", "ip", "loc", "port"} {
		if _, err := r.Render(ctx, org, "store", "orders", nil); !errors.Is(err, ErrHostRefused) {
			t.Errorf("%s: %v, want secret_host_refused", org, err)
		}
	}
	// the owner's domain resolving to a private address is refused on the connection, even under the open policy
	// (checked at dial time, so a name that re-resolves to an internal address is refused too)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{}`)) }))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "https://"))
	rt := &Runtime{Resolver: *r, Egress: Egress{lookup: stubLookup(map[string]string{"shop.example.com": "127.0.0.1"})},
		HTTP: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}}
	u := "https://shop.example.com:" + port + "/wp-json/wc/v3/orders"
	if _, err := rt.client(req.AnyDomain, true, req.Host).Get(u); !errors.Is(err, ErrEgressRefused) {
		t.Fatalf("any_domain to loopback: %v, want egress_refused", err)
	}
}

func TestAccountHostTokenURL(t *testing.T) {
	ctx := context.Background()
	r := acctResolver(t, map[string]map[string]string{"good": {"subdomain": "toko"}, "none": {}})
	rt := &Runtime{Resolver: *r}
	c, _ := r.connector("helpdesk")
	got, err := rt.tokenURL(ctx, "good", "helpdesk", c)
	if err != nil || got != "https://toko.helpdesk.example.com/oauth/token" {
		t.Fatalf("token url: %q %v", got, err)
	}
	if _, err := rt.tokenURL(ctx, "none", "helpdesk", c); err == nil {
		t.Fatal("unset subdomain: no error")
	}
	c["auth"].(map[string]any)["token_url"] = "https://{auth.subdomain}.helpdesk.example.com/{auth.api_key}"
	if _, err := rt.tokenURL(ctx, "good", "helpdesk", c); !errors.Is(err, ErrHostRefused) {
		t.Fatalf("secret in token_url: %v", err)
	}
	hosts, err := r.hostsFor(ctx, "good", "helpdesk", c)
	if err != nil || !hosts.allowed["toko.helpdesk.example.com"] || !hosts.allowed["api.example.com"] || len(hosts.allowed) != 2 {
		t.Fatalf("hostsFor: %+v %v", hosts, err)
	}
}
