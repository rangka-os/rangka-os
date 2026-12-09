package server

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/sso"
	"github.com/rangka-os/rangka-os/kernel/internal/sso/ssotest"
)

// Regression tests of the 18.13 security review (fix round 1), ported from the reviewer's probes.

func sessionCookieOf(e *env) *http.Cookie {
	return &http.Cookie{Name: auth.CookieName, Value: strings.TrimPrefix(e.hdr.Get("Cookie"), auth.CookieName+"=")}
}

// oldSession opens a password session for email in org that started long ago (not fresh for linking).
func oldSession(e *env, email, org string) *http.Cookie {
	e.t.Helper()
	id := dbOne(e, "select id from rk_users where email = $1", email).(int64)
	tok := auth.RandomToken("", 32)
	if _, err := e.s.DB.Query(context.Background(), `insert into rk_sessions (id, user_id, org_id, created_at, expires_at, method)
		values ($1, $2, $3, $4, $5, 'password')`, auth.HashToken(tok), id, org, fixedNow().Add(-2*time.Hour), fixedNow().Add(22*time.Hour)); err != nil {
		e.t.Fatal(err)
	}
	return &http.Cookie{Name: auth.CookieName, Value: tok}
}

// H1 (probe TestProbeCrossOrgPivotViaLink): a SAML session that organisation A's provider vouched for cannot start a
// link in organisation B, so B's provider can never attach an attacker's identity to the victim.
func TestReviewH1NoLinkFromSAMLSession(t *testing.T) {
	se := samlSetup(t, nil)
	budi := addMember(se.env, "budi@corp.example", "kopi-senja", "sales_rep")
	addMember(se.env, "budi@corp.example", "toko-lain", "sales_manager")
	if err := auth.LinkIdentity(context.Background(), se.s.DB, sso.Issuer("kopi-senja", ssoEntity), "budi-a", budi); err != nil {
		t.Fatal(err)
	}
	resA := se.signIn("budi-a", nil)
	if resA.StatusCode != 303 {
		t.Fatalf("A sign-in: %d %s", resA.StatusCode, bodyOf(resA))
	}
	ckA := resCookie(resA, auth.CookieName)
	idpB := ssotest.New("https://idp.toko-lain.example/entity", fixedNow())
	if err := sso.Save(context.Background(), se.s.DB, &sso.Settings{Org: "toko-lain", Enabled: true, IDPEntityID: idpB.EntityID,
		IDPSSOURL: idpB.SSOURL, IDPCerts: []string{idpB.CertPEM}}, fixedNow()); err != nil {
		t.Fatal(err)
	}
	for _, org := range []string{"toko-lain", "kopi-senja"} {
		if st, code, _, _ := se.linkTry(org, ckA, ""); st != 403 || code != "reauth_required" {
			t.Fatalf("link in %s from a SAML session: %d %s", org, st, code)
		}
		// a password typed into a SAML session does not help either: the session itself must be a non-SAML one
		if st, code, _, _ := se.linkTry(org, ckA, "kata-sandi-panjang"); st != 403 || code != "reauth_required" {
			t.Fatalf("link in %s from a SAML session with password: %d %s", org, st, code)
		}
	}
	if n := countRows(se.env, "select 1 from rk_saml_requests where link_user is not null"); n != 0 {
		t.Fatalf("link requests stored: %d", n)
	}
	if n := countRows(se.env, "select 1 from rk_identities where issuer like 'saml:toko-lain:%'"); n != 0 {
		t.Fatal("an identity was linked in B")
	}
}

// H1 and L1: linking needs a fresh non-SAML sign-in or the account's password; an owner always types the password.
func TestReviewH1LinkNeedsReauth(t *testing.T) {
	se := samlSetup(t, nil)
	addMember(se.env, "sari@corp.example", "kopi-senja", "sales_rep")
	stale := oldSession(se.env, "sari@corp.example", "kopi-senja")
	if st, code, _, _ := se.linkTry("kopi-senja", stale, ""); st != 403 || code != "reauth_required" {
		t.Fatalf("stale session: %d %s", st, code)
	}
	if st, code, _, _ := se.linkTry("kopi-senja", stale, "salah"); st != 401 || code != "bad_login" {
		t.Fatalf("wrong password: %d %s", st, code)
	}
	f := se.startLinkPw("kopi-senja", stale, "kata-sandi-panjang")
	if res := se.acs(f, se.idp.SignedAssertionResponse(se.opts(f, "sari-persistent"))); res.StatusCode != 303 {
		t.Fatalf("link with password: %d %s", res.StatusCode, bodyOf(res))
	}
	// the owner: a fresh password session is not enough, the password is
	pw := &env{t: t, ts: se.ts, jar: newJar()}
	r := pw.must(200, "POST", "/auth/login", map[string]any{"email": "ceo@saga.co.id", "password": "rangka-demo"})
	var ownerCk *http.Cookie
	for _, c := range (&http.Response{Header: r.Header}).Cookies() {
		if c.Name == auth.CookieName {
			ownerCk = c
		}
	}
	if st, code, _, _ := se.linkTry("kopi-senja", ownerCk, ""); st != 403 || code != "reauth_required" {
		t.Fatalf("owner without password: %d %s", st, code)
	}
	if st, _, _, _ := se.linkTry("kopi-senja", ownerCk, "rangka-demo"); st != 200 {
		t.Fatalf("owner with password: %d", st)
	}
}

// L1 (probe TestProbeOwnerByEmailAndSAMLSessionPowers): the owner is never linked by e-mail, even inside domains.
func TestReviewL1OwnerNotLinkedByEmail(t *testing.T) {
	se := samlSetup(t, map[string]any{"domains": []any{"corp.example", "saga.co.id"}})
	wantRefused(t, "owner by e-mail", se.signIn("ceo@saga.co.id", nil), 403, "sso_link_required")
	if n := countRows(se.env, "select 1 from rk_identities i join rk_users u on u.id = i.user_id where u.email = 'ceo@saga.co.id'"); n != 0 {
		t.Fatal("owner linked")
	}
}

// M1 (probe TestProbeSCIMBypassesSharedAccountRule): SCIM does not see a member another organisation shares, so
// cannot give them a userName that SAML rule 3 would then link.
func TestReviewM1SCIMCannotClaimSharedAccount(t *testing.T) {
	se, sc := scimEnv(t, nil)
	budi := addMember(se.env, "budi@corp.example", "kopi-senja", "sales_rep")
	addMember(se.env, "budi@corp.example", "toko-lain", "sales_rep")
	wantRefused(t, "shared account by email", se.signIn("budi@corp.example", nil), 403, "sso_link_required")
	id := strconv.FormatInt(budi, 10)
	sc.must(404, "GET", "/scim/v2/Users/"+id, nil)
	sc.must(404, "PUT", "/scim/v2/Users/"+id, map[string]any{"userName": "budi-x", "emails": []any{map[string]any{"value": "budi@corp.example", "primary": true}}, "active": true})
	if l := sc.must(200, "GET", "/scim/v2/Users?filter="+url.QueryEscape(`emails.value eq "budi@corp.example"`), nil); l.JSON["totalResults"] != float64(0) {
		t.Fatalf("shared member listed: %s", l.Body)
	}
	wantRefused(t, "NameID budi-x", se.signIn("budi-x", nil), 403, "sso_not_member")
	// a person SCIM provisioned who later joined another organisation: rule 3 no longer links them, and SCIM cannot
	// rename them
	r := sc.must(201, "POST", "/scim/v2/Users", map[string]any{"userName": "tari@corp.example"})
	tid := r.JSON["id"].(string)
	addMember(se.env, "tari@corp.example", "toko-lain", "sales_rep")
	wantRefused(t, "scim person now shared", se.signIn("tari@corp.example", nil), 403, "sso_link_required")
	sc.must(409, "PATCH", "/scim/v2/Users/"+tid, map[string]any{"Operations": []any{map[string]any{"op": "replace", "path": "userName", "value": "tari-x"}}})
	sc.must(409, "PATCH", "/scim/v2/Users/"+tid, map[string]any{"Operations": []any{map[string]any{"op": "replace", "path": "emails", "value": "attacker@evil.example"}}})
	// a role change of a person who is a member here stays possible
	sc.must(200, "PUT", "/scim/v2/Users/"+tid, map[string]any{"userName": "tari@corp.example", "roles": []any{map[string]any{"value": "sales_manager"}}})
}

// L5 (probe TestProbeSCIMReactivateAfterJoiningElsewhere): SCIM does not bring back a person who joined another
// organisation after deactivation.
func TestReviewL5NoReactivationAfterJoiningElsewhere(t *testing.T) {
	se, sc := scimEnv(t, nil)
	r := sc.must(201, "POST", "/scim/v2/Users", map[string]any{"userName": "tari@corp.example"})
	id := r.JSON["id"].(string)
	sc.must(200, "PATCH", "/scim/v2/Users/"+id, map[string]any{"Operations": []any{map[string]any{"op": "replace", "path": "active", "value": false}}})
	addMember(se.env, "tari@corp.example", "toko-lain", "sales_rep")
	sc.must(409, "PATCH", "/scim/v2/Users/"+id, map[string]any{"Operations": []any{map[string]any{"op": "replace", "path": "active", "value": true}}})
	if n := countRows(se.env, "select 1 from rk_members m join rk_users u on u.id = m.user_id where u.email = 'tari@corp.example' and m.org_id = 'kopi-senja'"); n != 0 {
		t.Fatal("reactivated")
	}
	sc.must(409, "PATCH", "/scim/v2/Users/"+id, map[string]any{"Operations": []any{map[string]any{"op": "replace", "path": "emails", "value": "attacker@evil.example"}}})
}

// L3: /auth/providers names only the organisation the sign-in is for, never every SAML organisation.
func TestReviewL3ProvidersOneOrg(t *testing.T) {
	se := samlSetup(t, nil)
	addMember(se.env, "pemilik@toko-lain.test", "toko-lain", "owner")
	idp2 := ssotest.New("https://idp.toko-lain.test", fixedNow())
	if err := sso.Save(context.Background(), se.s.DB, &sso.Settings{Org: "toko-lain", Enabled: true, IDPEntityID: idp2.EntityID,
		IDPSSOURL: idp2.SSOURL, IDPCerts: []string{idp2.CertPEM}}, fixedNow()); err != nil {
		t.Fatal(err)
	}
	anon := &env{t: t, ts: se.ts, jar: newJar()}
	b := string(anon.must(200, "GET", "/auth/providers", nil).Body)
	if !strings.Contains(b, `"org":"kopi-senja"`) || strings.Contains(b, "toko-lain") {
		t.Fatalf("default: %s", b)
	}
	b = string(anon.must(200, "GET", "/auth/providers?org=toko-lain", nil).Body)
	if !strings.Contains(b, `"org":"toko-lain"`) || strings.Contains(b, "kopi-senja") {
		t.Fatalf("?org=: %s", b)
	}
	if b = string(anon.must(200, "GET", "/auth/providers?org=nope", nil).Body); !strings.Contains(b, `"saml":[]`) {
		t.Fatalf("unknown org: %s", b)
	}
}

// L4: junk posts without a live request do not use up the organisation's sign-in bucket.
func TestReviewL4JunkDoesNotDrainOrg(t *testing.T) {
	se := samlSetup(t, nil)
	addMember(se.env, "sari@corp.example", "kopi-senja", "sales_rep")
	junk := url.Values{"SAMLResponse": {"AAAA"}, "RelayState": {"x"}}
	for i := 0; i < 55; i++ {
		if r := se.raw("POST", "/auth/saml/kopi-senja/acs", junk); r.StatusCode != 400 {
			t.Fatalf("junk %d: %d", i, r.StatusCode)
		}
	}
	if res := se.signIn("sari@corp.example", nil); res.StatusCode != 303 {
		t.Fatalf("sign-in after junk: %d %s", res.StatusCode, bodyOf(res))
	}
}

// M2: the SP key pair is not in organisation archives (backup test) and comes back as a new pair when missing.
func TestReviewM2SPKeyRegenerated(t *testing.T) {
	se := samlSetup(t, nil)
	addMember(se.env, "sari@corp.example", "kopi-senja", "sales_rep")
	before := get(se.must(200, "GET", "/api/v1/sso", nil).JSON, "sp", "certificate").(string)
	if n := countRows(se.env, "select 1 from information_schema.columns where table_name = 'rk_org_sso' and column_name like 'sp_%'"); n != 0 {
		t.Fatal("rk_org_sso still holds the key")
	}
	if _, err := se.s.DB.Query(context.Background(), "delete from rk_sso_keys"); err != nil {
		t.Fatal(err)
	}
	after := get(se.must(200, "GET", "/api/v1/sso", nil).JSON, "sp", "certificate").(string)
	if after == before || !strings.HasPrefix(after, "-----BEGIN CERTIFICATE") {
		t.Fatal("no new key pair")
	}
	if res := se.signIn("sari@corp.example", nil); res.StatusCode != 303 {
		t.Fatalf("sign-in with the new pair: %d %s", res.StatusCode, bodyOf(res))
	}
}

var _ = sessionCookieOf
