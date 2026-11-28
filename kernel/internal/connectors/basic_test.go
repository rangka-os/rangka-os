package connectors

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func basicConn(basic map[string]any, fields ...map[string]any) map[string]any {
	fl := []any{}
	for _, f := range fields {
		fl = append(fl, f)
	}
	return map[string]any{"name": "c", "hosts": []any{"api.twilio.com"},
		"settings": []any{map[string]any{"name": "user_suffix", "default": "'/token'"}},
		"auth":     map[string]any{"type": "basic", "fields": fl, "basic": basic},
		"actions": []any{map[string]any{"name": "a", "request": map[string]any{"method": "GET", "url": "https://api.twilio.com/2010-04-01/Accounts.json"}},
			map[string]any{"name": "own", "request": map[string]any{"method": "GET", "url": "https://api.twilio.com/x", "headers": map[string]any{"Authorization": "Bearer {auth.auth_token}"}}}}}
}

func basicOf(t *testing.T, h string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(h, "Basic "))
	if err != nil || !strings.HasPrefix(h, "Basic ") {
		t.Fatalf("not Basic: %q", h)
	}
	return string(raw)
}

// Contract 0087 §5: auth.basic sends a user name and a password built from auth fields, settings and literal text.
func TestBasicWithPassword(t *testing.T) {
	sid := map[string]any{"name": "account_sid"}
	tok := map[string]any{"name": "auth_token", "secret": true}
	ctx := context.Background()
	vals := map[string]any{"account_sid": "AC123", "auth_token": "tok-secret"}
	r := signedResolver(basicConn(map[string]any{"username": "{auth.account_sid}", "password": "{auth.auth_token}"}, sid, tok), vals)
	out, err := r.Render(ctx, "o", "c", "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := basicOf(t, out.Headers["Authorization"]); got != "AC123:tok-secret" || !out.Secret {
		t.Fatalf("credential %q secret=%v", got, out.Secret)
	}
	if s := out.scrub.String("echo " + out.Headers["Authorization"]); strings.Contains(s, strings.TrimPrefix(out.Headers["Authorization"], "Basic ")) {
		t.Fatalf("encoded credential not scrubbed: %s", s)
	}
	// an action's own Authorization wins
	if out, err := r.Render(ctx, "o", "c", "own", nil); err != nil || out.Headers["Authorization"] != "Bearer tok-secret" {
		t.Fatalf("own header: %v %v", out, err)
	}
	// literal text and settings: Mailgun (api : key), Zendesk (<email>/token : token), Freshdesk (key : X)
	for _, c := range []struct {
		basic map[string]any
		want  string
	}{
		{map[string]any{"username": "api", "password": "{auth.auth_token}"}, "api:tok-secret"},
		{map[string]any{"username": "{auth.account_sid}{settings.user_suffix}", "password": "{auth.auth_token}"}, "AC123/token:tok-secret"},
		{map[string]any{"username": "{auth.auth_token}", "password": "X"}, "tok-secret:X"},
	} {
		out, err := signedResolver(basicConn(c.basic, sid, tok), vals).Render(ctx, "o", "c", "a", nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := basicOf(t, out.Headers["Authorization"]); got != c.want {
			t.Errorf("%v = %q, want %q", c.basic, got, c.want)
		}
	}
	// a user name holding ':' or a control character, a password with a control character: basic_invalid
	for _, v := range []map[string]any{
		{"account_sid": "AC:123", "auth_token": "t"},
		{"account_sid": "AC\n123", "auth_token": "t"},
		{"account_sid": "AC123", "auth_token": "t\r\nX-Injected: 1"},
	} {
		_, err := signedResolver(basicConn(map[string]any{"username": "{auth.account_sid}", "password": "{auth.auth_token}"}, sid, tok), v).Render(ctx, "o", "c", "a", nil)
		if !errors.Is(err, ErrBasicInvalid) {
			t.Errorf("%q: %v", v, err)
		}
	}
	// an unset field: needs auth
	if _, err := signedResolver(basicConn(map[string]any{"username": "{auth.account_sid}", "password": "{auth.auth_token}"}, sid, tok), map[string]any{"auth_token": "t"}).Render(ctx, "o", "c", "a", nil); !errors.Is(err, ErrNeedsAuth) {
		t.Fatalf("unset: %v", err)
	}
	// a placeholder other than auth and settings fails the call
	if _, err := signedResolver(basicConn(map[string]any{"username": "{input.user}", "password": "{auth.auth_token}"}, sid, tok), vals).Render(ctx, "o", "c", "a", nil); !errors.Is(err, ErrBasicInvalid) {
		t.Fatalf("input placeholder: %v", err)
	}
	// a key that only signs is never sent in Basic
	pk := map[string]any{"name": "private_key", "secret": true}
	conn := basicConn(map[string]any{"username": "{auth.account_sid}", "password": "{auth.private_key}"}, sid, tok, pk)
	conn["auth"].(map[string]any)["sign"] = map[string]any{"alg": "rsa-sha256", "key": "private_key", "header": "X-Sig", "lines": []any{"{request.method}"}}
	if _, err := signedResolver(conn, map[string]any{"account_sid": "AC", "auth_token": "t", "private_key": testRSAKey}).Render(ctx, "o", "c", "a", nil); !errors.Is(err, ErrKeySent) {
		t.Fatalf("signing key in basic: %v", err)
	}
}
