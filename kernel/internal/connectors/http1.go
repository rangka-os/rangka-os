package connectors

import (
	"crypto/tls"
	"errors"
	"net/http"
)

// A signature over the request line names the HTTP version, and a gateway rebuilds that line from the request it
// received (HTTP/2.0 over an h2 connection). A request whose auth.sign names {request.http_version} therefore goes out
// on a transport that offers only HTTP/1.1 (contract 0085 §3).

// pin returns c (already guarded) with a transport that speaks HTTP/1.1 only, one per guarded transport.
func (tc *transportCache) pin(c *http.Client) (*http.Client, error) {
	var base *http.Transport
	switch b := c.Transport.(type) {
	case nil:
		base = http.DefaultTransport.(*http.Transport)
	case *http.Transport:
		base = b
	case EgressExempt, refuseTransport:
		return c, nil // an in-process fake never dials; the refusal refuses
	default:
		return nil, errors.New("the HTTP transport cannot be limited to HTTP/1.1")
	}
	tc.Lock()
	defer tc.Unlock()
	if tc.m == nil {
		tc.m = map[http.RoundTripper]*http.Transport{}
	}
	t, ok := tc.m[c.Transport]
	if !ok {
		t = base.Clone() // keeps the guard's DialContext and Proxy = nil
		onlyHTTP1(t)
		tc.m[c.Transport] = t
	}
	out := *c
	out.Transport = t
	return &out, nil
}

// onlyHTTP1 limits a transport (a clone the kernel owns) to HTTP/1.1, over TLS (ALPN http/1.1) and in clear.
func onlyHTTP1(t *http.Transport) {
	p := new(http.Protocols)
	p.SetHTTP1(true)
	t.Protocols = p
	t.ForceAttemptHTTP2 = false
	t.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	cfg := &tls.Config{}
	if t.TLSClientConfig != nil {
		cfg = t.TLSClientConfig.Clone()
	}
	cfg.NextProtos = []string{"http/1.1"}
	t.TLSClientConfig = cfg
}
