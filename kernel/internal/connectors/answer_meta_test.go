package connectors

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0087 §2: output: reads the answer's status and headers through http (headers in lower case, repeated
// headers joined, Link by rel, no Set-Cookie), the values scrubbed like the rest of the output.
func TestOutputReadsAnswerHeaders(t *testing.T) {
	ctx := context.Background()
	db, err := pg.NewPool(ctx, testdb.New(t), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := db.Exec(ctx, store.SystemSQL()); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-WP-TotalPages", "3")
		h.Add("X-Multi", "a")
		h.Add("X-Multi", "b")
		h.Set("Link", `<https://shop.example.com/wp-json/wc/v3/orders?page=3>; rel="next", </wp-json/wc/v3/orders?page=1>; rel="prev first"`)
		h.Set("Set-Cookie", "session=abc; HttpOnly")
		h.Set("X-Echo", "token is "+r.Header.Get("X-Key"))
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"http": "body field", "id": 7}`)
	}))
	defer srv.Close()
	output := map[string]any{
		"total":     "int(http.headers['x-wp-totalpages'])",
		"status":    "http.status",
		"multi":     "http.headers['x-multi']",
		"next":      "http.links.next",
		"prev":      "http.links['prev']",
		"first":     "http.links['first']",
		"cookie":    "'set-cookie' in http.headers",
		"echo":      "http.headers['x-echo']",
		"body_http": "response.http",
		"id":        "id",
	}
	conn := map[string]any{"name": "c", "hosts": []any{"127.0.0.1"},
		"auth": map[string]any{"type": "token", "fields": []any{map[string]any{"name": "key", "secret": true}}},
		"actions": []any{
			map[string]any{"name": "a", "request": map[string]any{"method": "GET", "url": srv.URL + "/wp-json/wc/v3/orders?page=2", "headers": map[string]any{"X-Key": "{auth.key}"}}, "output": output},
			map[string]any{"name": "whole", "request": map[string]any{"method": "GET", "url": srv.URL + "/x", "headers": map[string]any{"X-Key": "{auth.key}"}}},
		}}
	r := signedResolver(conn, map[string]any{"key": "s3cr3t-value"})
	rt := &Runtime{Resolver: *r, DB: db, HTTP: srv.Client()}
	out, err := rt.Call(ctx, "o1", "c", "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	host := strings.TrimPrefix(srv.URL, "https://")
	want := map[string]any{"total": int64(3), "status": int64(201), "multi": "a, b",
		"next": "https://shop.example.com/wp-json/wc/v3/orders?page=3", "prev": "https://" + host + "/wp-json/wc/v3/orders?page=1",
		"first": "https://" + host + "/wp-json/wc/v3/orders?page=1", "cookie": false, "body_http": "body field", "id": float64(7)}
	for k, v := range want {
		if out[k] != v {
			t.Errorf("%s = %#v, want %#v", k, out[k], v)
		}
	}
	if echo, _ := out["echo"].(string); !strings.HasPrefix(echo, "token is ") || strings.Contains(echo, "s3cr3t-value") {
		t.Errorf("echoed secret not scrubbed: %q", echo)
	}
	whole, err := rt.Call(ctx, "o1", "c", "whole", nil)
	if err != nil {
		t.Fatal(err)
	}
	if whole["http"] != "body field" || len(whole) != 2 {
		t.Errorf("without output the body is kept as it was: %v", whole)
	}
}

// The header map is bounded: at most maxAnswerHeaders names, each value cut at maxAnswerHeaderValue bytes.
func TestAnswerMetaBounds(t *testing.T) {
	h := http.Header{}
	for i := 0; i < maxAnswerHeaders+20; i++ {
		h.Set("X-H"+strings.Repeat("a", i%5)+string(rune('a'+i%26))+string(rune('a'+i/26)), "v")
	}
	h.Set("X-Big", strings.Repeat("x", maxAnswerHeaderValue+100))
	m := answerMeta(200, h, nil)
	hs := m["headers"].(map[string]any)
	if len(hs) > maxAnswerHeaders {
		t.Fatalf("%d headers kept", len(hs))
	}
	if v, ok := hs["x-big"].(string); ok && len(v) > maxAnswerHeaderValue {
		t.Fatalf("value not cut: %d", len(v))
	}
	if l := parseLinks(`<a>; rel=next, <b>;rel="next", <c>; title="x,y"; rel="last"`, nil); l["next"] != "a" || l["last"] != "c" {
		t.Fatalf("links: %v", l)
	}
}

// Contract 0087 §2 (RFC 8288): a rel inside a quoted parameter is not a rel; a link anchored elsewhere is ignored;
// a cut header value ends on a character boundary.
func TestLinkQuotesAnchorsAndCuts(t *testing.T) {
	base, _ := url.Parse("https://shop.example.com/orders?page=2")
	l := parseLinks(`<https://a/x>; title="foo;rel=next"; rel=prev, <https://a/y>; anchor="#other"; rel=next, <https://a/z>; anchor="https://shop.example.com/orders?page=2"; rel="last", <https://a/w>; rel=first; rel=next`, base)
	if l["prev"] != "https://a/x" || l["next"] != "" || l["last"] != "https://a/z" || l["first"] != "https://a/w" {
		t.Fatalf("links: %v", l)
	}
	h := http.Header{}
	h.Set("X-Utf", strings.Repeat("a", maxAnswerHeaderValue-1)+"é")
	v := answerMeta(200, h, nil)["headers"].(map[string]any)["x-utf"].(string)
	if !utf8.ValidString(v) || len(v) != maxAnswerHeaderValue-1 {
		t.Fatalf("cut %d valid=%v", len(v), utf8.ValidString(v))
	}
}
