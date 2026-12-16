package connectors

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0161: a secret in the URL path (Telegram Bot API).

const tgToken = "7012345678:AAH-test_Token-0161-zzzz"

func telegramConn(base string) map[string]any {
	return map[string]any{"name": "c", "hosts": []any{meta0161Host(base)},
		"auth": map[string]any{"type": "token", "fields": []any{map[string]any{"name": "bot_token", "secret": true}}},
		"actions": []any{
			map[string]any{"name": "send_message", "secret_in_path": "auth.bot_token",
				"request": map[string]any{"method": "POST", "url": base + "/bot{auth.bot_token}/sendMessage",
					"body": map[string]any{"chat_id": "{input.chat_id}", "text": "{input.text}"}},
				"output": map[string]any{"message_id": "result.message_id", "chat_id": "result.chat.id", "via": "result.via"}},
			map[string]any{"name": "get_me", "secret_in_path": "auth.bot_token",
				"request": map[string]any{"method": "GET", "url": base + "/bot{auth.bot_token}/getMe?q={input.q}"}},
		}}
}

func meta0161Host(base string) string {
	u, _ := url.Parse(base)
	return u.Hostname()
}

func TestRenderPathSecret(t *testing.T) {
	ctx := context.Background()
	r := signedResolver(telegramConn("https://api.telegram.org"), map[string]any{"bot_token": tgToken})
	out, err := r.Render(ctx, "o", "c", "send_message", map[string]any{"chat_id": "42", "text": "halo"})
	if err != nil {
		t.Fatal(err)
	}
	if out.URL != "https://api.telegram.org/bot"+tgToken+"/sendMessage" || !out.Secret || out.Host != "api.telegram.org" {
		t.Fatalf("rendered %q secret=%v host=%s", out.URL, out.Secret, out.Host)
	}
	want := "https://api.telegram.org/bot[redacted:bot_token]/sendMessage"
	if got := out.SafeURL(); got != want {
		t.Fatalf("SafeURL = %q, want %q", got, want)
	}
	if got := out.Masked().URL; got != want {
		t.Fatalf("Masked URL = %q", got)
	}
	if s := out.scrub.String("vendor said: bad token " + tgToken); strings.Contains(s, tgToken) {
		t.Fatalf("not scrubbed: %s", s)
	}
	// the query keeps its own values; only the path is redacted
	out, err = r.Render(ctx, "o", "c", "get_me", map[string]any{"q": "a b"})
	if err != nil {
		t.Fatal(err)
	}
	if got := out.SafeURL(); got != "https://api.telegram.org/bot[redacted:bot_token]/getMe?q=a+b" {
		t.Fatalf("SafeURL with query = %q", got)
	}
	// a token too short for the scrubber is still redacted from the path, and never from the host
	conn := telegramConn("https://bot.example.com")
	out, err = signedResolver(conn, map[string]any{"bot_token": "bot"}).Render(ctx, "o", "c", "send_message", map[string]any{"chat_id": "1", "text": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if got := out.SafeURL(); got != "https://bot.example.com/[redacted:bot_token][redacted:bot_token]/sendMessage" {
		t.Fatalf("short token SafeURL = %q", got)
	}
}

func TestRenderPathSecretEscaped(t *testing.T) {
	conn := telegramConn("https://api.telegram.org")
	conn["actions"].([]any)[1].(map[string]any)["input"] = []any{map[string]any{"name": "q"}}
	out, err := signedResolver(conn, map[string]any{"bot_token": "abc/def?ghi"}).Render(context.Background(), "o", "c", "get_me", map[string]any{"q": "1"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.URL, "/botabc%2Fdef%3Fghi/getMe") {
		t.Fatalf("not path-escaped: %s", out.URL)
	}
	if got := out.SafeURL(); strings.Contains(got, "abc") || !strings.Contains(got, "/bot[redacted:bot_token]/getMe?q=1") {
		t.Fatalf("SafeURL = %q", got)
	}
}

// The kernel checks again what the validators check: a path secret goes only to a fixed https host it declares.
func TestRenderPathSecretRefusals(t *testing.T) {
	ctx := context.Background()
	vals := map[string]any{"bot_token": tgToken}
	// a host shaped by input: refused before anything is sent
	conn := telegramConn("https://api.telegram.org")
	act := conn["actions"].([]any)[0].(map[string]any)
	act["request"].(map[string]any)["url"] = "https://{input.host}/bot{auth.bot_token}/sendMessage"
	if _, err := signedResolver(conn, vals).Render(ctx, "o", "c", "send_message", map[string]any{"host": "api.telegram.org", "chat_id": "1", "text": "x"}); !errors.Is(err, ErrHostRefused) {
		t.Fatalf("templated host: %v", err)
	}
	// plain http
	act["request"].(map[string]any)["url"] = "http://api.telegram.org/bot{auth.bot_token}/sendMessage"
	if _, err := signedResolver(conn, vals).Render(ctx, "o", "c", "send_message", map[string]any{"chat_id": "1", "text": "x"}); !errors.Is(err, ErrHostRefused) {
		t.Fatalf("http: %v", err)
	}
	// a host not in hosts:
	act["request"].(map[string]any)["url"] = "https://api.elsewhere.example/bot{auth.bot_token}/sendMessage"
	_, err := signedResolver(conn, vals).Render(ctx, "o", "c", "send_message", map[string]any{"chat_id": "1", "text": "x"})
	if !errors.Is(err, ErrHostRefused) || strings.Contains(err.Error(), tgToken) {
		t.Fatalf("undeclared host: %v", err)
	}
	// unset: needs auth, nothing sent
	if _, err := signedResolver(telegramConn("https://api.telegram.org"), map[string]any{}).Render(ctx, "o", "c", "send_message", map[string]any{"chat_id": "1", "text": "x"}); !errors.Is(err, ErrNeedsAuth) {
		t.Fatalf("unset token: %v", err)
	}
}

func TestRedactURLError(t *testing.T) {
	r := signedResolver(telegramConn("https://api.telegram.org"), map[string]any{"bot_token": "x1"})
	out, err := r.Render(context.Background(), "o", "c", "send_message", map[string]any{"chat_id": "1", "text": "x"})
	if err != nil {
		t.Fatal(err)
	}
	e := redactURLError(&url.Error{Op: "Post", URL: out.URL, Err: errors.New("dial tcp: refused")}, out)
	if strings.Contains(e.Error(), "/botx1/") || !strings.Contains(e.Error(), "[redacted:bot_token]") {
		t.Fatalf("error = %v", e)
	}
	// a failed redirect names its own URL: redacted the same way
	redirect := redactURLError(&url.Error{Op: "Get", URL: "https://api.telegram.org/botx1/next", Err: io.EOF}, out)
	if strings.Contains(redirect.Error(), "botx1") || !strings.Contains(redirect.Error(), "/bot[redacted:bot_token]/next") {
		t.Fatalf("redirect error = %v", redirect)
	}
}

// A mock Telegram on loopback TLS: the token reaches the vendor in the path and nowhere else. Neither the call's
// audit, nor its output, nor the error of a refused or failed call, nor a transport error holds it.
func TestCallPathSecretTelegramMock(t *testing.T) {
	ctx := context.Background()
	db, err := pg.NewPool(ctx, testdb.New(t), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := db.Exec(ctx, store.SystemSQL()); err != nil {
		t.Fatal(err)
	}
	var seen []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.Path)
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/bot" + tgToken + "/sendMessage":
			// Telegram's Message, echoing the request URL in a field as a careless vendor might
			fmt.Fprintf(w, `{"ok":true,"result":{"message_id":77,"chat":{"id":42},"date":1790000000,"text":%q,"via":%q}}`, string(b), "https://"+r.Host+r.URL.Path)
		default:
			w.WriteHeader(404)
			fmt.Fprintf(w, `{"ok":false,"error_code":404,"description":"Not Found: %s"}`, r.URL.Path)
		}
	}))
	defer srv.Close()
	conn := telegramConn(srv.URL)
	rt := func(token string) *Runtime {
		return &Runtime{Resolver: *signedResolver(conn, map[string]any{"bot_token": token}), DB: db, HTTP: srv.Client()}
	}
	out, err := rt(tgToken).Call(ctx, "o1", "c", "send_message", map[string]any{"chat_id": "42", "text": "halo"})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(out["message_id"]) != "77" || fmt.Sprint(out["chat_id"]) != "42" || !strings.HasSuffix(fmt.Sprint(out["via"]), "/bot[redacted:bot_token]/sendMessage") {
		t.Fatalf("output %v", out)
	}
	if len(seen) != 1 || seen[0] != "/bot"+tgToken+"/sendMessage" {
		t.Fatalf("the vendor saw %v", seen)
	}
	// the vendor answers 404 and echoes the path with the token: the error and the audit hold neither
	other := "7012345678:AAH-other-0161-yyyy"
	_, err = rt(other).Call(ctx, "o1", "c", "send_message", map[string]any{"chat_id": "42", "text": "halo"})
	if err == nil || strings.Contains(err.Error(), other) || !strings.Contains(err.Error(), "[redacted:bot_token]") {
		t.Fatalf("404 error: %v", err)
	}
	// a transport error (the vendor gone) names the URL without the token
	gone := httptest.NewTLSServer(http.NotFoundHandler())
	goneURL := gone.URL
	gone.Close()
	goneConn := telegramConn(goneURL)
	_, err = (&Runtime{Resolver: *signedResolver(goneConn, map[string]any{"bot_token": tgToken}), DB: db, HTTP: srv.Client()}).Call(ctx, "o1", "c", "send_message", map[string]any{"chat_id": "42", "text": "halo"})
	if err == nil || strings.Contains(err.Error(), tgToken) {
		t.Fatalf("transport error: %v", err)
	}
	res, err := db.Query(ctx, "select kind, summary, data::text from rk_audit where actor = 'connector:c' order by id")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 3 {
		t.Fatalf("want 3 audit rows (call, 404, transport), got %v", res.Rows)
	}
	for _, row := range res.Rows {
		text := fmt.Sprint(row...)
		for _, secret := range []string{tgToken, other, url.PathEscape(tgToken)} {
			if strings.Contains(text, secret) {
				t.Fatalf("audit row holds the token: %s", text)
			}
		}
	}
}
