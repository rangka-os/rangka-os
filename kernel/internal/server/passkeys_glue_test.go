package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/auth/passkeytest"
)

// passkeySignInHTTP signs in without a password with authenticator a; it answers the response.
func passkeySignInHTTP(e *env, a *passkeytest.Authenticator) *resp {
	e.t.Helper()
	o := e.must(200, "POST", "/auth/passkey/sign-in/options", nil).Body
	var opts auth.PasskeyOptions
	json.Unmarshal(o, &opts)
	answer, err := a.Get(o)
	if err != nil {
		e.t.Fatal(err)
	}
	return e.do("POST", "/auth/passkey/sign-in", map[string]any{"challenge_id": opts.Challenge, "credential": json.RawMessage(answer)})
}

// Contract 0127 beside 0114: a passkey sign-in is listed in the sessions as method passkey, and is refused from an
// address the IP allowlist does not allow for the role, as a password sign-in is (403 ip_not_allowed, audited).
func TestPasskeySessionsAndIPAllowlist(t *testing.T) {
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	e, _ := twoFactorEnv(t)
	office := http.Header{"Origin": {passkeyOrigin}, "X-Forwarded-For": {"10.20.30.40"}}
	home := http.Header{"Origin": {passkeyOrigin}, "X-Forwarded-For": {"203.0.113.7"}}
	e.hdr = office
	phone := passkeytest.New(passkeyOrigin)
	login := map[string]any{"email": "ceo@saga.co.id", "password": "rangka-demo"}
	// the owner must use two-factor: enrol with a passkey from the pending sign-in
	if r := e.must(200, "POST", "/auth/login", login); r.JSON["step"] != auth.StepEnrol {
		t.Fatalf("login: %s", r.Body)
	}
	o := e.must(200, "POST", "/auth/passkey/register/options", map[string]any{}).Body
	var opts auth.PasskeyOptions
	json.Unmarshal(o, &opts)
	answer, err := phone.Create(o)
	if err != nil {
		t.Fatal(err)
	}
	e.must(200, "POST", "/auth/passkey/register", map[string]any{"challenge_id": opts.Challenge, "credential": json.RawMessage(answer), "name": "HP"})
	e.must(204, "POST", "/auth/logout", nil)

	// from the office: a passkey session, listed as such with its address
	if r := passkeySignInHTTP(e, phone); r.Status != 200 {
		t.Fatalf("passkey sign-in at the office: %d %s", r.Status, r.Body)
	}
	var cur map[string]any
	for _, si := range e.must(200, "GET", "/api/v1/me/sessions", nil).JSON["sessions"].([]any) {
		if m := si.(map[string]any); m["current"] == true {
			cur = m
		}
	}
	if cur == nil || cur["method"] != "passkey" || cur["ip"] != "10.20.30.40" || cur["two_factor"] != true {
		t.Fatalf("current session: %v", cur)
	}

	// the owner role is limited to the office network
	e.must(200, "PUT", "/api/v1/ip-allowlist", map[string]any{"roles": map[string]any{"owner": []any{"10.20.0.0/16"}}})
	e.must(204, "POST", "/auth/logout", nil)
	e.hdr = home
	pw := e.do("POST", "/auth/login", login)
	pk := passkeySignInHTTP(e, phone)
	if pw.Status != 403 || get(pw.JSON, "error", "code") != "ip_not_allowed" {
		t.Fatalf("password sign-in from home: %d %s", pw.Status, pw.Body)
	}
	if pk.Status != 403 || get(pk.JSON, "error", "code") != "ip_not_allowed" {
		t.Fatalf("passkey sign-in from home: %d %s", pk.Status, pk.Body)
	}
	e.must(401, "GET", "/api/v1/meta", nil)
	// back at the office the passkey signs in again
	e.hdr = office
	if r := passkeySignInHTTP(e, phone); r.Status != 200 {
		t.Fatalf("passkey sign-in back at the office: %d %s", r.Status, r.Body)
	}
	refused := 0
	for _, x := range e.must(200, "GET", "/api/v1/system/audit?kind=auth.login_failed", nil).JSON["data"].([]any) {
		if m := x.(map[string]any); get(m, "data", "ip") == "203.0.113.7" {
			refused++
		}
	}
	if refused != 2 {
		t.Errorf("refused sign-ins audited: %d", refused)
	}
}
