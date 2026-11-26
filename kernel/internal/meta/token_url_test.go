package meta

import (
	"net/url"
	"testing"
)

// TestTokenURLHost (contract 0078 §7, rangka_validate.py token_url_host): a token_url whose authority the kernel's
// url.Parse cannot read to a host is not plain, so the validator reports it in Go and Python alike.
func TestTokenURLHost(t *testing.T) {
	for _, c := range []struct {
		in    string
		host  string
		plain bool
	}{
		{"https://auth.example.com/token", "auth.example.com", true},
		{"https://user@Auth.Example.com:8443/token?x=1", "auth.example.com", true},
		{"https://API.example.com./token", "api.example.com.", true},
		{"https://{sub}.example.com/oauth/token", "{sub}.example.com", false},
		{"https://auth.example.com:abc/token", "auth.example.com", false},
		{`https://auth.example.com\@evil.com/token`, "evil.com", false},
		{"https://[::1]/token", "[::1]", false},
	} {
		h, plain := TokenURLHost(c.in)
		if h != c.host || plain != c.plain {
			t.Errorf("TokenURLHost(%q) = %q, %v; want %q, %v", c.in, h, plain, c.host, c.plain)
		}
		// what is plain parses in the kernel to the same host
		if u, err := url.Parse(c.in); plain && (err != nil || u.Hostname() == "") {
			t.Errorf("%q is plain but url.Parse fails: %v", c.in, err)
		}
	}
}
