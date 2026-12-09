package connectors

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// mekariAuth is Mekari's HMAC scheme written as auth.sign (contract 0085 §2).
func mekariAuth() map[string]any {
	return map[string]any{"type": "hmac",
		"fields": []any{map[string]any{"name": "client_id"}, map[string]any{"name": "client_secret", "secret": true}},
		"sign": map[string]any{"alg": "hmac-sha256", "key": "client_secret", "encoding": "base64", "header": "Authorization",
			"value":   `hmac username="{auth.client_id}", algorithm="hmac-sha256", headers="date request-line", signature="{signature}"`,
			"headers": map[string]any{"Date": "{request.date_rfc7231}"},
			"lines":   []any{"date: {request.date_rfc7231}", "{request.method} {request.target_query} {request.http_version}"}}}
}

func mekariConn(method, url string, query map[string]any) map[string]any {
	req := map[string]any{"method": method, "url": url}
	if query != nil {
		req["query"] = query
	}
	return map[string]any{"name": "c", "hosts": []any{"api.mekari.com"}, "auth": mekariAuth(),
		"actions": []any{map[string]any{"name": "a", "request": req}}}
}

// Mekari's published example (github.com/mekari-engineering/devcenter-kb, docs/hmac-authentication/php.md lines 128
// and 136-140, commit 20861240): POST /v2/klikpajak/v1/efaktur/out?auto_approval=false at Wed, 10 Nov 2021 07:24:29 GMT
// with the secret YOUR_MEKARI_API_CLIENT_SECRET signs to 6+Ah/UTmbqd+DDqlh6zYZ0HuCwVhtElYDOoucRPCaFg=.
func TestRenderMekariPublishedVector(t *testing.T) {
	pinSignNow(t, time.Date(2021, 11, 10, 14, 24, 29, 0, time.FixedZone("WIB", 7*3600)))
	r := signedResolver(mekariConn("POST", "https://api.mekari.com/v2/klikpajak/v1/efaktur/out", map[string]any{"auto_approval": "false"}),
		map[string]any{"client_id": "YOUR_MEKARI_API_CLIENT_ID", "client_secret": "YOUR_MEKARI_API_CLIENT_SECRET"})
	out, err := r.Render(context.Background(), "o", "c", "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := `hmac username="YOUR_MEKARI_API_CLIENT_ID", algorithm="hmac-sha256", headers="date request-line", signature="6+Ah/UTmbqd+DDqlh6zYZ0HuCwVhtElYDOoucRPCaFg="`
	if out.Headers["Authorization"] != want || out.Headers["Date"] != "Wed, 10 Nov 2021 07:24:29 GMT" {
		t.Fatalf("headers %v", out.Headers)
	}
	if !out.http1 || !out.Secret || strings.Contains(out.scrub.String("YOUR_MEKARI_API_CLIENT_SECRET"), "YOUR_MEKARI_API_CLIENT_SECRET") {
		t.Fatalf("http1 %v secret %v, or the key is not scrubbed", out.http1, out.Secret)
	}
}

// The query is signed with the bytes that are sent: request.query sorted by name, a space as +, + and @ as %XX.
// The signature was computed outside Go (Python urllib.parse.urlencode over the sorted pairs, email.utils HTTP-date,
// hmac/hashlib): JhZrgvyOkW5yrJwgsvyFIqKA2KyFE0H4LmlhdfMuq0M=.
func TestRenderTargetQueryIsTheQuerySent(t *testing.T) {
	pinSignNow(t, time.Date(2026, 11, 28, 3, 4, 5, 0, time.UTC))
	r := signedResolver(mekariConn("GET", "https://api.mekari.com/public/jurnal/api/v1/customers",
		map[string]any{"page": "2", "name": "Siti Aminah", "email": "siti+1@contoh.test"}),
		map[string]any{"client_id": "id-contoh", "client_secret": "rahasia-contoh-0001"})
	out, err := r.Render(context.Background(), "o", "c", "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.URL != "https://api.mekari.com/public/jurnal/api/v1/customers?email=siti%2B1%40contoh.test&name=Siti+Aminah&page=2" {
		t.Fatalf("url %s", out.URL)
	}
	if !strings.HasSuffix(out.Headers["Authorization"], `signature="JhZrgvyOkW5yrJwgsvyFIqKA2KyFE0H4LmlhdfMuq0M="`) {
		t.Fatalf("authorization %s", out.Headers["Authorization"])
	}
}

func TestTargetQueryForms(t *testing.T) {
	spec := parseSign(map[string]any{"alg": "hmac-sha256", "key": "k", "header": "X-Sig",
		"headers": map[string]any{"X-Target": "{request.target_query}", "X-Path": "{request.target}"}, "lines": []any{"{request.target_query}"}})
	for url, want := range map[string]string{
		"https://h.example/a/b":                "/a/b",
		"https://h.example":                    "/",
		"https://h.example/a?":                 "/a?",
		"https://h.example/a?x=1&b=a%20b#frag": "/a?x=1&b=a%20b",
		"https://h.example/a%2Fb/c?z=1&a=2":    "/a%2Fb/c?z=1&a=2",
	} {
		out := &Rendered{Method: "GET", URL: url, Headers: map[string]string{}}
		target := strings.TrimPrefix(url, "https://h.example")
		target, _, _ = strings.Cut(target, "?")
		if err := signRequest(spec, out, target, authOf(map[string]string{"k": "key"}), nil); err != nil {
			t.Fatal(err)
		}
		if out.Headers["X-Target"] != want || strings.Contains(out.Headers["X-Path"], "?") {
			t.Errorf("%s: target_query %q, target %q", url, out.Headers["X-Target"], out.Headers["X-Path"])
		}
		if out.http1 {
			t.Errorf("%s: pinned to HTTP/1.1 without {request.http_version}", url)
		}
	}
}

func TestComposedValueRules(t *testing.T) {
	keys := authOf(map[string]string{"client_id": "id", "client_secret": "s3cret"})
	sign := func(mod func(m map[string]any)) (*Rendered, error) {
		m := mekariAuth()["sign"].(map[string]any)
		mod(m)
		out := &Rendered{Method: "GET", URL: "https://api.mekari.com/x", Headers: map[string]string{}}
		return out, signRequest(parseSign(m), out, "/x", keys, nil)
	}
	for name, mod := range map[string]func(m map[string]any){
		"no signature":  func(m map[string]any) { m["value"] = `hmac username="{auth.client_id}"` },
		"two":           func(m map[string]any) { m["value"] = `{signature} {signature}` },
		"with prefix":   func(m map[string]any) { m["prefix"] = "hmac " },
		"in a line":     func(m map[string]any) { m["lines"] = []any{"{signature}"} },
		"in a header":   func(m map[string]any) { m["headers"] = map[string]any{"X-Sig": "{signature}"} },
		"unknown value": func(m map[string]any) { m["value"] = `{signature} {request.nope}` },
	} {
		if out, err := sign(mod); err == nil || out.Headers["Authorization"] != "" {
			t.Errorf("%s: %v %v", name, err, out.Headers)
		}
	}
	// the key itself in the value is a key sent
	if _, err := sign(func(m map[string]any) { m["value"] = `hmac {auth.client_secret} {signature}` }); !errors.Is(err, ErrKeySent) {
		t.Errorf("key in value: %v", err)
	}
	// a value whose own placeholder renders the text {signature} is not filled twice
	out, err := sign(func(m map[string]any) { m["value"] = `{auth.client_id}|{signature}` })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.Headers["Authorization"], "id|") || strings.Contains(out.Headers["Authorization"], "{") {
		t.Fatalf("value %s", out.Headers["Authorization"])
	}
	out = &Rendered{Method: "GET", URL: "https://api.mekari.com/x", Headers: map[string]string{}}
	m := mekariAuth()["sign"].(map[string]any)
	m["value"] = `{auth.client_id}:{signature}`
	if err := signRequest(parseSign(m), out, "/x", authOf(map[string]string{"client_id": "{signature}", "client_secret": "s"}), nil); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.Headers["Authorization"], "{signature}:") {
		t.Fatalf("value %s", out.Headers["Authorization"])
	}
}

// End to end: the server rebuilds the signing string from what it received (Date header, method, request URI and
// protocol, as an API gateway does) and checks the signature; the request arrives over HTTP/1.1 although the server
// and the base transport speak HTTP/2.
func TestSignedRequestLineMatchesWhatIsSent(t *testing.T) {
	h, _ := hashOf("hmac-sha256")
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		msg := "date: " + r.Header.Get("Date") + "\n" + r.Method + " " + r.RequestURI + " " + r.Proto
		sig, _ := encodeSig(mac(h, "rahasia", msg), "base64")
		if !strings.HasSuffix(r.Header.Get("Authorization"), `signature="`+sig+`"`) {
			w.WriteHeader(http.StatusUnauthorized)
		}
		io.WriteString(w, r.Proto)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	conn := mekariConn("GET", srv.URL+"/v2/talenta/v3/employees", map[string]any{"limit": "50", "modified_start_date": "2026-11-01 00:00:00"})
	conn["hosts"] = []any{"127.0.0.1"}
	r := signedResolver(conn, map[string]any{"client_id": "id", "client_secret": "rahasia"})
	out, err := r.Render(context.Background(), "o", "c", "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	rt := &Runtime{HTTP: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}, ForceAttemptHTTP2: true}}}
	send := func(out *Rendered) (int, string) {
		t.Helper()
		hr, cl, err := rt.prepare(context.Background(), "c", nil, out)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := cl.Do(hr)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, proto := send(out); code != 200 || proto != "HTTP/1.1" {
		t.Fatalf("signed request: %d %s", code, proto)
	}
	// the same request without the pin goes out over HTTP/2, where the signed request line would not match
	out.http1 = false
	if code, proto := send(out); code != http.StatusUnauthorized || proto != "HTTP/2.0" {
		t.Fatalf("unpinned request: %d %s", code, proto)
	}
}

// The HTTP/1.1 pin is layered like the client certificate: on the guarded transport, one pool per guarded transport,
// in the certificate's own slot when there is one; a transport the kernel cannot configure is refused.
func TestHTTP1PinTransports(t *testing.T) {
	p := newPKI(t)
	ref := certRefFor(t, p, "o1|bank")
	for _, eg := range []Egress{{}, {Public: true}} {
		rt := &Runtime{Egress: eg}
		a, err := rt.clientFor(false, true, "api.mekari.com", nil, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := rt.clientFor(false, true, "api.mekari.com", nil, true, nil)
		plain := rt.client(false, true, "api.mekari.com")
		at := a.Transport.(*http.Transport)
		if a.Transport != b.Transport || a.Transport == plain.Transport || at.Protocols.HTTP2() || !at.Protocols.HTTP1() ||
			strings.Join(at.TLSClientConfig.NextProtos, ",") != "http/1.1" {
			t.Fatalf("egress %+v: pinned transport %+v", eg, at.Protocols)
		}
		if eg.Public && at.DialContext == nil {
			t.Fatal("the pinned transport does not dial through the policy")
		}
		withCert, err := rt.clientFor(false, true, "bank.example.com", ref, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		ct := withCert.Transport.(*http.Transport)
		if len(ct.TLSClientConfig.Certificates) != 1 || ct.Protocols.HTTP2() || len(rt.certTransports.m) != 1 {
			t.Fatalf("certificate and pin: %+v", ct.TLSClientConfig)
		}
	}
	rt := &Runtime{HTTP: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("sent") })}}
	if _, err := rt.clientFor(false, true, "api.mekari.com", nil, true, nil); err == nil {
		t.Fatal("custom transport accepted")
	}
}

// A value filled into auth.sign.value cannot close the quoted parameter or add one, and no secret field is filled into
// it, whether or not it is the signing key (contract 0085 §2).
func TestComposedValueRefusesQuotesAndSecrets(t *testing.T) {
	for _, id := range []string{`id", algorithm="none`, `id\`, "id\x01", "id\x7f", "id\ttab"} {
		r := signedResolver(mekariConn("GET", "https://api.mekari.com/x", nil), map[string]any{"client_id": id, "client_secret": "s"})
		if _, err := r.Render(context.Background(), "o", "c", "a", nil); !errors.Is(err, ErrSignValueInvalid) {
			t.Errorf("client_id %q: %v", id, err)
		}
	}
	// a settings value too
	conn := mekariConn("GET", "https://api.mekari.com/x", nil)
	sg := conn["auth"].(map[string]any)["sign"].(map[string]any)
	sg["value"] = `hmac realm="{settings.realm}", signature="{signature}"`
	out := &Rendered{Method: "GET", URL: "https://api.mekari.com/x", Headers: map[string]string{}}
	if err := signRequest(parseSign(sg), out, "/x", authOf(map[string]string{"client_id": "id", "client_secret": "s"}), map[string]any{"realm": `a"b`}); !errors.Is(err, ErrSignValueInvalid) || out.Headers["Authorization"] != "" {
		t.Errorf("setting with a quote: %v %v", err, out.Headers)
	}
	// plain values pass
	r := signedResolver(mekariConn("GET", "https://api.mekari.com/x", nil), map[string]any{"client_id": "id-01_ok.2", "client_secret": "s"})
	if _, err := r.Render(context.Background(), "o", "c", "a", nil); err != nil {
		t.Fatal(err)
	}
	// another secret field in value is refused at send time, like the signing key
	conn = mekariConn("GET", "https://api.mekari.com/x", nil)
	a := conn["auth"].(map[string]any)
	a["fields"] = append(a["fields"].([]any), map[string]any{"name": "api_token", "secret": true})
	a["sign"].(map[string]any)["value"] = `hmac token="{auth.api_token}", signature="{signature}"`
	r = signedResolver(conn, map[string]any{"client_id": "id", "client_secret": "s", "api_token": "tok"})
	if _, err := r.Render(context.Background(), "o", "c", "a", nil); !errors.Is(err, ErrKeySent) {
		t.Fatalf("secret field in value: %v", err)
	}
}
