package connectors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0163 §2: named secrets in a request body (Telegram setWebhook's secret_token).

const tgWebhookSecret = "whsec_0163-telegram-test-zz"

func setWebhookConn(base string) map[string]any {
	return map[string]any{"name": "c", "hosts": []any{meta0161Host(base)},
		"auth": map[string]any{"type": "token", "fields": []any{
			map[string]any{"name": "bot_token", "secret": true},
			map[string]any{"name": "webhook_secret", "secret": true},
			map[string]any{"name": "other", "secret": true},
		}},
		"actions": []any{
			map[string]any{"name": "set_webhook", "secret_in_path": "auth.bot_token", "secret_in_body": []any{"auth.webhook_secret"},
				"request": map[string]any{"method": "POST", "url": base + "/bot{auth.bot_token}/setWebhook",
					"body": map[string]any{"url": "{input.url}", "secret_token": "{auth.webhook_secret}"}},
				"output": map[string]any{"ok": "ok", "said": "description"}},
			map[string]any{"name": "form_keys", "secret_in_body": []any{"auth.webhook_secret", "auth.other"},
				"request": map[string]any{"method": "POST", "url": base + "/send", "encoding": "form",
					"body": map[string]any{"userkey": "{auth.webhook_secret}", "passkey": "{auth.other}", "to": "{input.to}"}}},
		}}
}

func TestRenderBodySecret(t *testing.T) {
	ctx := context.Background()
	r := signedResolver(setWebhookConn("https://api.telegram.org"), map[string]any{"bot_token": tgToken, "webhook_secret": tgWebhookSecret})
	out, err := r.Render(ctx, "o", "c", "set_webhook", map[string]any{"url": "https://rangka.example/hooks/o/telegram/update_received"})
	if err != nil {
		t.Fatal(err)
	}
	body := out.Body.(map[string]any)
	if body["secret_token"] != tgWebhookSecret || !out.Secret || out.Host != "api.telegram.org" {
		t.Fatalf("rendered body %v secret=%v host=%s", body, out.Secret, out.Host)
	}
	if !strings.Contains(string(out.BodyBytes), `"secret_token":"`+tgWebhookSecret+`"`) {
		t.Fatalf("encoded body %s", out.BodyBytes)
	}
	m := out.Masked()
	if mb := m.Body.(map[string]any); mb["secret_token"] != "[redacted:webhook_secret]" || mb["url"] != "https://rangka.example/hooks/o/telegram/update_received" {
		t.Fatalf("masked body %v", mb)
	}
	if strings.Contains(string(m.BodyBytes), tgWebhookSecret) || !strings.Contains(string(m.BodyBytes), `"secret_token":"[redacted:webhook_secret]"`) {
		t.Fatalf("masked bytes %s", m.BodyBytes)
	}
	if m.URL != "https://api.telegram.org/bot[redacted:bot_token]/setWebhook" {
		t.Fatalf("masked URL %s", m.URL)
	}
	if s := out.scrub.String("vendor said: bad secret " + tgWebhookSecret); strings.Contains(s, tgWebhookSecret) {
		t.Fatalf("not scrubbed: %s", s)
	}
	// a secret too short for the scrubber is still masked where it is the whole value, in the map and the bytes
	out, err = signedResolver(setWebhookConn("https://api.telegram.org"), map[string]any{"bot_token": tgToken, "webhook_secret": "ab"}).
		Render(ctx, "o", "c", "set_webhook", map[string]any{"url": "https://rangka.example/ab"})
	if err != nil {
		t.Fatal(err)
	}
	m = out.Masked()
	var mb map[string]any
	if err := json.Unmarshal(m.BodyBytes, &mb); err != nil {
		t.Fatal(err)
	}
	if mb["secret_token"] != "[redacted:webhook_secret]" || mb["url"] != "https://rangka.example/ab" || m.Body.(map[string]any)["secret_token"] != "[redacted:webhook_secret]" {
		t.Fatalf("short secret masked as %s / %v", m.BodyBytes, m.Body)
	}
	// a form body: each named value masked in its pair, the other pairs kept
	out, err = signedResolver(setWebhookConn("https://api.telegram.org"), map[string]any{"webhook_secret": "u&1", "other": "p=2 x"}).
		Render(ctx, "o", "c", "form_keys", map[string]any{"to": "0812"})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(out.Masked().BodyBytes); strings.Contains(got, "u%261") || strings.Contains(got, "p%3D2") || !strings.Contains(got, "to=0812") ||
		!strings.Contains(got, "userkey=%5Bredacted%3Awebhook_secret%5D") || !strings.Contains(got, "passkey=%5Bredacted%3Aother%5D") {
		t.Fatalf("masked form %s", got)
	}
}

// The kernel checks the template again before anything is sent, and the 0017 §5 host rules apply to a body secret.
func TestRenderBodySecretRefusals(t *testing.T) {
	ctx := context.Background()
	vals := map[string]any{"bot_token": tgToken, "webhook_secret": tgWebhookSecret, "other": "another-secret-0163"}
	in := map[string]any{"url": "https://rangka.example/h"}
	cases := []struct {
		name string
		edit func(req map[string]any)
		want error
	}{
		{"inside text", func(req map[string]any) {
			req["body"] = map[string]any{"secret_token": "x-{auth.webhook_secret}"}
		}, ErrRequestBody},
		{"twice", func(req map[string]any) {
			req["body"] = map[string]any{"secret_token": "{auth.webhook_secret}", "again": "{auth.webhook_secret}"}
		}, ErrRequestBody},
		{"absent", func(req map[string]any) { req["body"] = map[string]any{"url": "{input.url}"} }, ErrRequestBody},
		{"unnamed secret", func(req map[string]any) {
			req["body"] = map[string]any{"secret_token": "{auth.webhook_secret}", "o": "{auth.other}"}
		}, ErrRequestBody},
		{"text body", func(req map[string]any) { req["body"] = "secret_token={auth.webhook_secret}" }, ErrRequestBody},
		{"xml", func(req map[string]any) { req["encoding"] = "xml" }, ErrRequestBody},
		{"plain http", func(req map[string]any) { req["url"] = "http://api.telegram.org/setWebhook" }, ErrHostRefused},
		{"undeclared host", func(req map[string]any) { req["url"] = "https://api.elsewhere.example/setWebhook" }, ErrHostRefused},
	}
	for _, c := range cases {
		conn := setWebhookConn("https://api.telegram.org")
		act := conn["actions"].([]any)[0].(map[string]any)
		if c.name == "plain http" || c.name == "undeclared host" {
			delete(act, "secret_in_path") // the body secret alone makes the request carry a secret
		}
		c.edit(act["request"].(map[string]any))
		_, err := signedResolver(conn, vals).Render(ctx, "o", "c", "set_webhook", in)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
		if err != nil && strings.Contains(err.Error(), tgWebhookSecret) {
			t.Errorf("%s: the error holds the secret: %v", c.name, err)
		}
	}
	// unset: needs auth, nothing sent
	_, err := signedResolver(setWebhookConn("https://api.telegram.org"), map[string]any{"bot_token": tgToken}).Render(ctx, "o", "c", "set_webhook", in)
	if !errors.Is(err, ErrNeedsAuth) {
		t.Fatalf("unset secret: %v", err)
	}
}

// A mock Telegram on loopback TLS: setWebhook gets the secret in its body; an answer that echoes the body, a 400 that
// quotes it and every audit row hold no form of it.
func TestCallBodySecretTelegramMock(t *testing.T) {
	ctx := context.Background()
	db, err := pg.NewPool(ctx, testdb.New(t), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := db.Exec(ctx, store.SystemSQL()); err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		got = append(got, m)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/bot"+tgToken+"/setWebhook" || m["secret_token"] != tgWebhookSecret {
			w.WriteHeader(400)
			fmt.Fprintf(w, `{"ok":false,"error_code":400,"description":"Bad Request: secret %v"}`, m["secret_token"])
			return
		}
		fmt.Fprintf(w, `{"ok":true,"result":true,"description":"Webhook was set; body %s"}`, strings.ReplaceAll(string(b), `"`, `'`))
	}))
	defer srv.Close()
	rt := func(secret string) *Runtime {
		return &Runtime{Resolver: *signedResolver(setWebhookConn(srv.URL), map[string]any{"bot_token": tgToken, "webhook_secret": secret}), DB: db, HTTP: srv.Client()}
	}
	out, err := rt(tgWebhookSecret).Call(ctx, "o1", "c", "set_webhook", map[string]any{"url": "https://rangka.example/hooks/o1/telegram/update_received"})
	if err != nil {
		t.Fatal(err)
	}
	if out["ok"] != true || strings.Contains(fmt.Sprint(out), tgWebhookSecret) || !strings.Contains(fmt.Sprint(out["said"]), "[redacted:webhook_secret]") {
		t.Fatalf("output %v", out)
	}
	if len(got) != 1 || got[0]["secret_token"] != tgWebhookSecret || got[0]["url"] != "https://rangka.example/hooks/o1/telegram/update_received" {
		t.Fatalf("the vendor got %v", got)
	}
	// a refused secret: the vendor's 400 quotes it, the error and the audit do not
	wrong := "whsec_0163-wrong-secret-yy"
	_, err = rt(wrong).Call(ctx, "o1", "c", "set_webhook", map[string]any{"url": "https://rangka.example/x"})
	if err == nil || strings.Contains(err.Error(), wrong) || !strings.Contains(err.Error(), "[redacted:webhook_secret]") {
		t.Fatalf("400 error: %v", err)
	}
	res, err := db.Query(ctx, "select kind, summary, data::text from rk_audit where actor = 'connector:c' order by id")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 2 {
		t.Fatalf("want 2 audit rows (call, 400), got %v", res.Rows)
	}
	for _, row := range res.Rows {
		text := fmt.Sprint(row...)
		for _, secret := range []string{tgWebhookSecret, wrong, tgToken} {
			if strings.Contains(text, secret) {
				t.Fatalf("audit row holds a secret: %s", text)
			}
		}
	}
}
