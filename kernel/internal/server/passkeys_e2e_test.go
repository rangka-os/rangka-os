package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/auth/passkeytest"
)

// The issuer of the test site (system.rk auth.issuer): the relying party is localhost, the page origin this one.
const passkeyOrigin = "http://localhost:8080"

// End to end over HTTP (contract 0127): an owner who must use two-factor enrols with a passkey instead of the
// authenticator app, answers the second step of a password sign-in with it, signs in without a password, adds a second
// passkey from Keamanan (current password first), lists and removes them; the last second factor stays; origins and
// replays are refused; the API reports passkeys.
func TestPasskeysEndToEnd(t *testing.T) {
	e, _ := twoFactorEnv(t)
	e.hdr = http.Header{"Origin": {passkeyOrigin}}
	phone := passkeytest.New(passkeyOrigin)
	login := map[string]any{"email": "ceo@saga.co.id", "password": "rangka-demo"}
	if p := e.must(200, "GET", "/auth/providers", nil).JSON; p["passkeys"] != true {
		t.Fatalf("providers: %v", p)
	}

	// 1. the owner must enrol: a passkey from the pending enrolment
	if r := e.must(200, "POST", "/auth/login", login); r.JSON["step"] != auth.StepEnrol {
		t.Fatalf("login: %s", r.Body)
	}
	e.must(401, "POST", "/auth/two-factor/passkey/options", nil) // an enrol session has no passkey to answer with
	o := e.must(200, "POST", "/auth/passkey/register/options", map[string]any{}).Body
	answer, err := phone.Create(o)
	if err != nil {
		t.Fatal(err)
	}
	var opts auth.PasskeyOptions
	json.Unmarshal(o, &opts)
	reg := e.must(200, "POST", "/auth/passkey/register", map[string]any{"challenge_id": opts.Challenge, "credential": json.RawMessage(answer), "name": "HP pemilik"}).JSON
	if get(reg, "user", "email") != "ceo@saga.co.id" || get(reg, "passkey", "name") != "HP pemilik" {
		t.Fatalf("register: %v", reg)
	}
	e.must(200, "GET", "/api/v1/meta", nil)
	sec := e.must(200, "GET", "/api/v1/me/security", nil).JSON
	if get(sec, "two_factor", "passkey") != true || get(sec, "two_factor", "enabled") != false || get(sec, "passkeys", "available") != true {
		t.Fatalf("security: %v", sec)
	}
	mem := e.must(200, "GET", "/api/v1/orgs/kopi-senja/members", nil).JSON
	for _, m := range mem["data"].([]any) {
		if mm := m.(map[string]any); mm["email"] == "ceo@saga.co.id" && mm["two_factor"] != true {
			t.Errorf("members: the owner's passkey does not count as two-factor: %v", mm)
		}
	}

	// 2. a password sign-in asks for the second step; the passkey answers it
	e.must(204, "POST", "/auth/logout", nil)
	r := e.must(200, "POST", "/auth/login", login)
	if r.JSON["step"] != auth.StepTwoFactor || len(r.JSON["methods"].([]any)) != 1 || r.JSON["methods"].([]any)[0] != "passkey" {
		t.Fatalf("login: %s", r.Body)
	}
	if b := e.must(401, "GET", "/api/v1/meta", nil).JSON; get(b, "error", "code") != "two_factor_required" || get(b, "error", "methods", 0) != "passkey" {
		t.Fatalf("pending: %v", b)
	}
	o = e.must(200, "POST", "/auth/two-factor/passkey/options", nil).Body
	answer, err = phone.Get(o)
	if err != nil {
		t.Fatal(err)
	}
	json.Unmarshal(o, &opts)
	if b := e.must(200, "POST", "/auth/two-factor/passkey", map[string]any{"challenge_id": opts.Challenge, "credential": json.RawMessage(answer)}).JSON; get(b, "user", "email") != "ceo@saga.co.id" {
		t.Fatalf("second step: %v", b)
	}
	e.must(200, "GET", "/api/v1/meta", nil)

	// 3. a sign-in without a password
	e.must(204, "POST", "/auth/logout", nil)
	o = e.must(200, "POST", "/auth/passkey/sign-in/options", nil).Body
	json.Unmarshal(o, &opts)
	answer, _ = phone.Get(o)
	body := map[string]any{"challenge_id": opts.Challenge, "credential": json.RawMessage(answer)}
	if b := e.must(200, "POST", "/auth/passkey/sign-in", body).JSON; get(b, "user", "email") != "ceo@saga.co.id" || get(b, "user", "org") != "kopi-senja" {
		t.Fatalf("passkey sign-in: %v", b)
	}
	e.must(409, "POST", "/auth/passkey/sign-in", body) // the challenge is spent: a replay is refused
	ss := e.must(200, "GET", "/api/v1/me/sessions", nil).JSON
	found := false
	for _, si := range ss["sessions"].([]any) {
		m := si.(map[string]any)
		found = found || (m["current"] == true && m["method"] == "passkey")
	}
	if !found {
		t.Errorf("sessions: the current session is not a passkey one: %v", ss)
	}
	if e.cookieNamed(auth.KnownCookieName) == nil {
		t.Error("no rk_known after a passkey sign-in")
	}

	// 4. a second passkey from Keamanan: the current password first
	laptop := passkeytest.New(passkeyOrigin)
	if b := e.must(403, "POST", "/auth/passkey/register/options", map[string]any{}).JSON; get(b, "error", "code") != "password_required" {
		t.Fatalf("no password: %v", b)
	}
	e.must(401, "POST", "/auth/passkey/register/options", map[string]any{"password": "salah-sekali"})
	o = e.must(200, "POST", "/auth/passkey/register/options", map[string]any{"password": "rangka-demo"}).Body
	json.Unmarshal(o, &opts)
	answer, _ = laptop.Create(o)
	e.must(200, "POST", "/auth/passkey/register", map[string]any{"challenge_id": opts.Challenge, "credential": json.RawMessage(answer), "name": "Laptop"})
	list := e.must(200, "GET", "/api/v1/me/passkeys", nil).JSON
	items, _ := list["passkeys"].([]any)
	ids := map[string]string{}
	for _, it := range items {
		m := it.(map[string]any)
		ids[m["name"].(string)] = m["id"].(string)
	}
	if len(items) != 2 || ids["Laptop"] == "" || ids["HP pemilik"] == "" || list["available"] != true {
		t.Fatalf("list: %v", list)
	}
	firstID, secondID := ids["HP pemilik"], ids["Laptop"]

	// 5. another origin is refused (the kernel's cross-origin guard comes first); a request without one cannot
	// start a ceremony either
	e.hdr = http.Header{"Origin": {"https://evil.example"}}
	if b := e.must(403, "POST", "/auth/passkey/sign-in/options", nil).JSON; get(b, "error", "code") != "origin_not_allowed" {
		t.Fatalf("origin: %v", b)
	}
	e.hdr = nil
	if b := e.must(403, "POST", "/auth/passkey/sign-in/options", nil).JSON; get(b, "error", "code") != "passkey_origin" {
		t.Fatalf("no origin: %v", b)
	}
	e.hdr = http.Header{"Origin": {passkeyOrigin}}

	// 6. removing: the password again; the phone's passkey goes and with it the session it opened; the last one stays
	e.must(403, "DELETE", "/api/v1/me/passkeys/"+firstID, map[string]any{})
	e.must(204, "DELETE", "/api/v1/me/passkeys/"+firstID, map[string]any{"password": "rangka-demo"})
	e.must(401, "GET", "/api/v1/meta", nil) // this session was opened with the removed passkey
	o = e.must(200, "POST", "/auth/passkey/sign-in/options", nil).Body
	json.Unmarshal(o, &opts)
	answer, _ = laptop.Get(o)
	e.must(200, "POST", "/auth/passkey/sign-in", map[string]any{"challenge_id": opts.Challenge, "credential": json.RawMessage(answer)})
	if b := e.must(403, "DELETE", "/api/v1/me/passkeys/"+secondID, map[string]any{"password": "rangka-demo"}).JSON; get(b, "error", "code") != "two_factor_required" {
		t.Fatalf("the last second factor: %v", b)
	}
	e.must(404, "DELETE", "/api/v1/me/passkeys/nope", map[string]any{"password": "rangka-demo"})
	// the removed phone's passkey no longer signs in
	o = e.must(200, "POST", "/auth/passkey/sign-in/options", nil).Body
	json.Unmarshal(o, &opts)
	answer, _ = phone.Get(o)
	if b := e.must(401, "POST", "/auth/passkey/sign-in", map[string]any{"challenge_id": opts.Challenge, "credential": json.RawMessage(answer)}).JSON; get(b, "error", "code") != "passkey_invalid" {
		t.Fatalf("a removed passkey: %v", b)
	}
	if st := e.must(200, "GET", "/api/v1/system/status", nil).JSON; get(st, "capabilities", "auth", "passkeys") != true {
		t.Errorf("status: %v", get(st, "capabilities", "auth"))
	}
}
