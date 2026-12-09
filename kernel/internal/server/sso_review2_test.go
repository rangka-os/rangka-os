package server

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/sso"
)

// Regression tests of the 18.13 security re-review (fix round 2, findings N1–N6), ported from the reviewer's probes
// (reprobe_server_test.go).

// N1 (probe TestReprobeL4DrainWithLiveRequests): junk posted to requests the stranger started himself does not use
// up the organisation's bucket; only responses the provider signed count.
func TestReview2N1LiveRequestJunkDoesNotDrainOrg(t *testing.T) {
	se := samlSetup(t, nil)
	addMember(se.env, "sari@corp.example", "kopi-senja", "sales_rep")
	codes := map[int]int{}
	for i := 0; i < 52; i++ {
		f := se.start("kopi-senja", "")
		r := se.raw("POST", "/auth/saml/kopi-senja/acs", url.Values{"SAMLResponse": {"AAAA"}, "RelayState": {f.relay}}, f.bind)
		codes[r.StatusCode]++
	}
	if codes[401] != 52 {
		t.Fatalf("junk with live requests: %v (want 52×401)", codes)
	}
	if res := se.signIn("sari@corp.example", nil); res.StatusCode != 303 {
		t.Fatalf("sign-in after junk: %d %s", res.StatusCode, bodyOf(res))
	}
}

// N1: GET /auth/saml/{org}/login is limited per address, so a stranger cannot fill rk_saml_requests.
func TestReview2N1LoginRateLimited(t *testing.T) {
	se := samlSetup(t, nil)
	codes := map[int]int{}
	for i := 0; i < 90; i++ {
		r := se.raw("GET", "/auth/saml/kopi-senja/login", nil)
		codes[r.StatusCode]++
		if r.StatusCode == 429 {
			if b := bodyOf(r); !strings.Contains(b, `"code":"rate_limited"`) {
				t.Fatalf("429 body: %s", b)
			}
			if resCookie(r, "rk_saml") != nil {
				t.Fatal("a refused start set the binding cookie")
			}
		}
	}
	if codes[429] == 0 || codes[302] < 60 {
		t.Fatalf("starts: %v (want the burst of 60, then 429)", codes)
	}
	if n := countRows(se.env, "select 1 from rk_saml_requests where org_id = 'kopi-senja'"); n != int64(codes[302]) {
		t.Fatalf("request rows %d, starts %d", n, codes[302])
	}
}

// N2 (probe TestReprobeLinkPasswordBruteForce): wrong passwords confirming a link are limited per account (5 per
// 15 minutes) and per address (10), audited; a locked account is refused even with the right password.
func TestReview2N2LinkPasswordLimited(t *testing.T) {
	se := samlSetup(t, nil)
	for _, e := range []string{"sari@corp.example", "budi@corp.example", "rina@corp.example"} {
		addMember(se.env, e, "kopi-senja", "sales_rep")
	}
	sari := oldSession(se.env, "sari@corp.example", "kopi-senja")
	for i := 0; i < 5; i++ {
		if st, code, _, _ := se.linkTry("kopi-senja", sari, "guess-"+strconv.Itoa(i)); st != 401 || code != "bad_login" {
			t.Fatalf("wrong %d: %d %s", i, st, code)
		}
	}
	st, code, res, _ := se.linkTry("kopi-senja", sari, "guess-x")
	if st != 429 || code != "too_many_attempts" || res.Header.Get("Retry-After") == "" {
		t.Fatalf("6th wrong: %d %s", st, code)
	}
	if st, code, _, _ := se.linkTry("kopi-senja", sari, "kata-sandi-panjang"); st != 429 || code != "too_many_attempts" {
		t.Fatalf("right password while locked: %d %s", st, code)
	}
	if n := countRows(se.env, "select 1 from rk_audit where org_id = 'kopi-senja' and kind = 'auth.sso_link_refused' and data->>'code' = 'too_many_attempts'"); n != 2 {
		t.Fatalf("lockout audits: %d", n)
	}
	if n := countRows(se.env, "select 1 from rk_audit where org_id = 'kopi-senja' and kind = 'auth.sso_link_refused' and data->>'code' = 'bad_login'"); n != 5 {
		t.Fatalf("wrong password audits: %d", n)
	}
	// another account from the same address: a right password costs nothing; the address has 10 wrong in all
	budi := oldSession(se.env, "budi@corp.example", "kopi-senja")
	for i := 0; i < 4; i++ {
		if st, _, _, _ := se.linkTry("kopi-senja", budi, "guess-"+strconv.Itoa(i)); st != 401 {
			t.Fatalf("budi wrong %d: %d", i, st)
		}
	}
	if st, code, _, _ := se.linkTry("kopi-senja", budi, "kata-sandi-panjang"); st != 200 {
		t.Fatalf("budi right password: %d %s", st, code)
	}
	if st, _, _, _ := se.linkTry("kopi-senja", budi, "guess-y"); st != 401 {
		t.Fatalf("budi 5th wrong: %d", st)
	}
	rina := oldSession(se.env, "rina@corp.example", "kopi-senja")
	if st, code, _, _ := se.linkTry("kopi-senja", rina, "guess-z"); st != 429 || code != "too_many_attempts" {
		t.Fatalf("address limit: %d %s", st, code)
	}
}

// N3 (probe TestReprobeLinkLockouts): a passwordless JIT account that another organisation later adds cannot link
// there (its only session is SAML, pinned to the first organisation); the way out of contract 0096 §3.2 is that
// the account belongs to one organisation again, after which that organisation's provider links it by e-mail.
func TestReview2N3PasswordlessAccountElsewhere(t *testing.T) {
	se := samlSetup(t, map[string]any{"jit": true, "jit_role": "sales_rep"})
	res := se.signIn("jit@corp.example", map[string][]string{"email": {"jit@corp.example"}})
	if res.StatusCode != 303 {
		t.Fatalf("JIT sign-in: %d %s", res.StatusCode, bodyOf(res))
	}
	jck := resCookie(res, auth.CookieName)
	addMember(se.env, "jit@corp.example", "toko-lain", "sales_rep")
	if err := sso.Save(context.Background(), se.s.DB, &sso.Settings{Org: "toko-lain", Enabled: true, IDPEntityID: ssoEntity,
		IDPSSOURL: se.idp.SSOURL, IDPCerts: []string{se.idp.CertPEM}, Domains: []string{"corp.example"}}, fixedNow()); err != nil {
		t.Fatal(err)
	}
	if st, code, _, _ := se.linkTry("toko-lain", jck, ""); st != 403 || code != "reauth_required" {
		t.Fatalf("JIT SAML session linking in B: %d %s", st, code)
	}
	signInB := func() (int, string) {
		f := se.start("toko-lain", "")
		r := se.acs(f, se.idp.SignedAssertionResponse(se.opts(f, "jit@corp.example")))
		return r.StatusCode, bodyOf(r)
	}
	if st, b := signInB(); st != 403 || !strings.Contains(b, "sso_link_required") {
		t.Fatalf("B's provider while A also holds the account: %d %s", st, b)
	}
	// the first organisation removes the person: the account is B's alone and B's provider links it
	if _, err := se.s.DB.Query(context.Background(), "delete from rk_members where org_id = 'kopi-senja' and user_id = (select id from rk_users where email = 'jit@corp.example')"); err != nil {
		t.Fatal(err)
	}
	if st, b := signInB(); st != 303 {
		t.Fatalf("B's provider once the account is B's alone: %d %s", st, b)
	}
}

// N4 (probe TestReprobeL3Guess): /auth/providers for a guessed organisation never shows its name, and one without
// SAML answers exactly like an unknown one.
func TestReview2N4ProvidersRevealNoName(t *testing.T) {
	se := samlSetup(t, nil)
	ctx := context.Background()
	auth.EnsureOrg(ctx, se.s.DB, "toko-lain", "Toko Lain Rahasia")
	auth.EnsureOrg(ctx, se.s.DB, "toko-mati", "Toko Mati Rahasia")
	auth.EnsureOrg(ctx, se.s.DB, "toko-tanpa-sso", "Toko Tanpa SSO Rahasia")
	if err := sso.Save(ctx, se.s.DB, &sso.Settings{Org: "toko-lain", Enabled: true, IDPEntityID: ssoEntity,
		IDPSSOURL: se.idp.SSOURL, IDPCerts: []string{se.idp.CertPEM}}, fixedNow()); err != nil {
		t.Fatal(err)
	}
	if err := sso.Save(ctx, se.s.DB, &sso.Settings{Org: "toko-mati", Enabled: false, IDPEntityID: ssoEntity,
		IDPSSOURL: se.idp.SSOURL, IDPCerts: []string{se.idp.CertPEM}}, fixedNow()); err != nil {
		t.Fatal(err)
	}
	anon := &env{t: t, ts: se.ts, jar: newJar()}
	b := string(anon.must(200, "GET", "/auth/providers?org=toko-lain", nil).Body)
	if strings.Contains(b, "Rahasia") || !strings.Contains(b, `"label":"SSO"`) {
		t.Fatalf("?org=toko-lain: %s", b)
	}
	r := se.raw("GET", "/auth/providers", nil, &http.Cookie{Name: "rk_org", Value: "toko-lain"})
	if b := bodyOf(r); strings.Contains(b, "Rahasia") {
		t.Fatalf("rk_org cookie: %s", b)
	}
	unknown := string(anon.must(200, "GET", "/auth/providers?org=nope", nil).Body)
	off := string(anon.must(200, "GET", "/auth/providers?org=toko-mati", nil).Body)
	none := string(anon.must(200, "GET", "/auth/providers?org=toko-tanpa-sso", nil).Body)
	if off != unknown || none != unknown || !strings.Contains(unknown, `"saml":[]`) {
		t.Fatalf("unknown %s / disabled %s / no settings %s", unknown, off, none)
	}
}

// N5: a regenerated SP key pair is audited once and flagged for the Console until the owner acknowledges it.
func TestReview2N5SPKeyRegeneratedNotice(t *testing.T) {
	se := samlSetup(t, nil)
	if v := get(se.must(200, "GET", "/api/v1/sso", nil).JSON, "sp", "certificate_regenerated_at"); v != nil {
		t.Fatalf("first pair flagged: %v", v)
	}
	if _, err := se.s.DB.Query(context.Background(), "delete from rk_sso_keys"); err != nil {
		t.Fatal(err)
	}
	if v := get(se.must(200, "GET", "/api/v1/sso", nil).JSON, "sp", "certificate_regenerated_at"); v == nil {
		t.Fatal("regenerated pair not flagged")
	}
	se.must(200, "GET", "/api/v1/sso", nil)
	if n := countRows(se.env, "select 1 from rk_audit where org_id = 'kopi-senja' and kind = 'sso.sp_key_regenerated'"); n != 1 {
		t.Fatalf("regeneration audits: %d", n)
	}
	// saving the settings keeps the flag: only the owner's acknowledgement clears it
	se.must(200, "PUT", "/api/v1/sso", map[string]any{"enabled": true, "idp_entity_id": ssoEntity, "idp_sso_url": se.idp.SSOURL, "idp_certs": []any{se.idp.CertPEM}})
	if v := get(se.must(200, "GET", "/api/v1/sso", nil).JSON, "sp", "certificate_regenerated_at"); v == nil {
		t.Fatal("flag lost on save")
	}
	personToken(se.env, "ceo@saga.co.id", "kopi-senja").must(403, "POST", "/api/v1/sso/sp-key/ack", map[string]any{})
	se.must(204, "POST", "/api/v1/sso/sp-key/ack", map[string]any{})
	if v := get(se.must(200, "GET", "/api/v1/sso", nil).JSON, "sp", "certificate_regenerated_at"); v != nil {
		t.Fatalf("flag after ack: %v", v)
	}
	se.must(204, "POST", "/api/v1/sso/sp-key/ack", map[string]any{})
	if n := countRows(se.env, "select 1 from rk_audit where org_id = 'kopi-senja' and kind = 'sso.sp_key_acknowledged'"); n != 1 {
		t.Fatalf("ack audits: %d", n)
	}
}

// N6 (probe TestReprobeSCIMVariants): SCIM Groups list only the members /Users shows; a shared member is in neither.
func TestReview2N6GroupsHideSharedMembers(t *testing.T) {
	se, sc := scimEnv(t, nil)
	budi := addMember(se.env, "budi@corp.example", "kopi-senja", "sales_rep")
	addMember(se.env, "budi@corp.example", "toko-lain", "sales_rep")
	sari := addMember(se.env, "sari@corp.example", "kopi-senja", "sales_rep")
	sc.must(404, "GET", "/scim/v2/Users/"+strconv.FormatInt(budi, 10), nil)
	for _, path := range []string{"/scim/v2/Groups/sales_rep", "/scim/v2/Groups"} {
		b := string(sc.must(200, "GET", path, nil).Body)
		if strings.Contains(b, "budi@corp.example") || strings.Contains(b, `"value":"`+strconv.FormatInt(budi, 10)+`"`) {
			t.Fatalf("%s lists the shared member: %s", path, b)
		}
		if !strings.Contains(b, `"value":"`+strconv.FormatInt(sari, 10)+`"`) {
			t.Fatalf("%s misses a visible member: %s", path, b)
		}
	}
	if b := string(sc.must(200, "GET", "/scim/v2/Groups/sales_rep", nil).Body); strings.Contains(b, "ceo@saga.co.id") {
		t.Fatalf("owner listed: %s", b)
	}
}
