package connectors

import (
	"strings"
	"testing"
)

func TestOAuthHostFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if h, err := OAuthHostFromEnv(env(nil)); h != nil || err != nil {
		t.Fatalf("unset: %v %v", h, err)
	}
	h, err := OAuthHostFromEnv(env(map[string]string{OAuthHostEnv: "https://oauth.host.example/", OAuthHostTokenEnv: "tok", OAuthHostAppsEnv: "google, microsoft,"}))
	if err != nil || h.URL != "https://oauth.host.example" || !h.Apps["google"] || !h.Apps["microsoft"] || len(h.Apps) != 2 {
		t.Fatalf("host: %+v %v", h, err)
	}
	for _, bad := range []map[string]string{
		{OAuthHostEnv: "http://oauth.host.example", OAuthHostTokenEnv: "tok", OAuthHostAppsEnv: "google"},
		{OAuthHostEnv: "https://oauth.host.example"},
		{OAuthHostEnv: "https://oauth.host.example", OAuthHostTokenEnv: "tok"},
	} {
		if _, err := OAuthHostFromEnv(env(bad)); err == nil || !strings.Contains(err.Error(), "RANGKA_OAUTH_HOST") {
			t.Errorf("%v: err %v", bad, err)
		}
	}
}

// A token answer: expires_in as a number or digits, capped; no access token is a refusal.
func TestParseTokenAnswer(t *testing.T) {
	a, err := parseTokenAnswer([]byte(`{"access_token":"a","refresh_token":"r","expires_in":"3600","scope":"x y"}`))
	if err != nil || a.AccessToken != "a" || a.RefreshToken != "r" || a.ExpiresIn != 3600 || a.Scope != "x y" {
		t.Fatalf("%+v %v", a, err)
	}
	if a, _ := parseTokenAnswer([]byte(`{"access_token":"a","expires_in":99999999999}`)); a.ExpiresIn != 366*24*3600 {
		t.Fatalf("cap: %d", a.ExpiresIn)
	}
	if _, err := parseTokenAnswer([]byte(`{"token_type":"bearer"}`)); err == nil {
		t.Fatal("no access token accepted")
	}
}
