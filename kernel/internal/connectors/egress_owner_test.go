package connectors

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// Contract 0092 §7: an owner-chosen address (an outbound webhook) always dials through the public policy, even when
// the platform's policy is open; names that resolve to internal addresses are refused on the connection; redirects
// are never followed; the platform's allow-list still opens a CIDR.
func TestOwnerClientEgress(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "https://example.com/elsewhere", http.StatusFound)
			return
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "https://"))
	stub := func(ip string) func(context.Context, string) ([]string, error) {
		return func(context.Context, string) ([]string, error) { return []string{ip}, nil }
	}
	post := func(c *http.Client, path string) (*http.Response, error) {
		return c.Post("https://example.com:"+port+path, "application/json", strings.NewReader(`{}`))
	}
	// the platform policy is open (self-hosting), yet loopback, the metadata address and a private address are refused
	for name, ip := range map[string]string{"loopback": "127.0.0.1", "metadata": "169.254.169.254", "private": "10.0.0.5"} {
		c := Egress{}.WithLookup(stub(ip)).ForOwner().Client(srv.Client(), 0)
		if _, err := post(c, "/"); !errors.Is(err, ErrEgressRefused) {
			t.Fatalf("%s: %v, want egress_refused", name, err)
		}
	}
	// an IP literal is checked the same way
	if _, err := (Egress{}).ForOwner().Client(srv.Client(), 0).Post(srv.URL, "application/json", nil); !errors.Is(err, ErrEgressRefused) {
		t.Fatalf("127.0.0.1 literal: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("the receiver got %d requests", hits.Load())
	}
	// DNS rebinding: the first answer is public, the dial-time answer is loopback; the connection is refused
	var calls atomic.Int32
	rebind := func(context.Context, string) ([]string, error) {
		if calls.Add(1) == 1 {
			return []string{"93.184.216.34"}, nil
		}
		return []string{"127.0.0.1"}, nil
	}
	if _, err := rebind(context.Background(), "example.com"); err != nil { // what a pre-check would have seen
		t.Fatal(err)
	}
	if _, err := post(Egress{}.WithLookup(rebind).ForOwner().Client(srv.Client(), 0), "/"); !errors.Is(err, ErrEgressRefused) {
		t.Fatalf("rebinding: %v, want egress_refused", err)
	}
	// the allow-list opens loopback; a redirect is answered as it is, not followed
	_, lo, _ := net.ParseCIDR("127.0.0.0/8")
	c := Egress{Allow: []*net.IPNet{lo}}.WithLookup(stub("127.0.0.1")).ForOwner().Client(srv.Client(), 0)
	res, err := post(c, "/")
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("allowed: %v %v", res, err)
	}
	res.Body.Close()
	res, err = post(c, "/redirect")
	if err != nil || res.StatusCode != http.StatusFound {
		t.Fatalf("redirect: %v %v, want the 302 itself", res, err)
	}
	res.Body.Close()
	if hits.Load() != 2 {
		t.Fatalf("the receiver got %d requests, want 2 (no redirect followed)", hits.Load())
	}
}
