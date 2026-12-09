package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/sso"
	"github.com/rangka-os/rangka-os/kernel/internal/sso/ssotest"
)

// Contract 0096: SAML sign-in, SSO required and SCIM against a real kernel and a test identity provider.

const ssoEntity = "https://idp.corp.example/entity"

type samlEnv struct {
	*env
	idp  *ssotest.IdP
	base string
}

// samlSetup is kopi-senja with the owner signed in and SAML settings saved (settings merged over the defaults).
func samlSetup(t *testing.T, settings map[string]any) *samlEnv {
	t.Helper()
	e := newEnv(t, false, nil)
	e.login()
	se := &samlEnv{env: e, idp: ssotest.New(ssoEntity, fixedNow()), base: e.s.Auth.Issuer}
	body := map[string]any{"enabled": true, "idp_entity_id": ssoEntity, "idp_sso_url": se.idp.SSOURL, "idp_certs": []any{se.idp.CertPEM},
		"domains": []any{"corp.example"}, "attr_groups": "groups"}
	for k, v := range settings {
		body[k] = v
	}
	e.must(200, "PUT", "/api/v1/sso", body)
	return se
}

// raw sends a request without the env's jar: hdr cookies only, no redirects followed.
func (se *samlEnv) raw(method, path string, form url.Values, cookies ...*http.Cookie) *http.Response {
	se.t.Helper()
	var rd io.Reader
	if form != nil {
		rd = strings.NewReader(form.Encode())
	}
	req, _ := http.NewRequest(method, se.ts.URL+path, rd)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("Accept", "application/json") // refusals answer {error: {code}} instead of the sign-in page
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(c)
		}
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		se.t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	res.Body = io.NopCloser(strings.NewReader(string(b)))
	return res
}

func resCookie(res *http.Response, name string) *http.Cookie {
	for _, c := range res.Cookies() {
		if c.Name == name && c.MaxAge >= 0 && c.Value != "" {
			return c
		}
	}
	return nil
}

func bodyOf(res *http.Response) string { b, _ := io.ReadAll(res.Body); return string(b) }

// flight is one SP-initiated sign-in in progress.
type flight struct {
	org, requestID, relay string
	bind                  *http.Cookie
}

func (se *samlEnv) start(org, query string, cookies ...*http.Cookie) flight {
	se.t.Helper()
	res := se.raw("GET", "/auth/saml/"+org+"/login"+query, nil, cookies...)
	if res.StatusCode != 302 {
		se.t.Fatalf("start: %d %s", res.StatusCode, bodyOf(res))
	}
	loc, _ := url.Parse(res.Header.Get("Location"))
	if !strings.HasPrefix(loc.String(), se.idp.SSOURL) || loc.Query().Get("SAMLRequest") == "" || loc.Query().Get("Signature") == "" {
		se.t.Fatalf("redirect: %s", loc)
	}
	f := flight{org: org, relay: loc.Query().Get("RelayState"), bind: resCookie(res, "rk_saml")}
	if f.bind == nil || !f.bind.HttpOnly || f.bind.Path != "/auth/saml/"+org+"/" {
		se.t.Fatalf("binding cookie: %+v", res.Cookies())
	}
	f.requestID = dbOne(se.env, "select request_id from rk_saml_requests where org_id = $1 and relay_hash = $2", org, auth.HashToken(f.relay)).(string)
	return f
}

// startLink asks to link the session's account (POST /auth/saml/{org}/link) and returns the flight.
func (se *samlEnv) startLink(org string, sess *http.Cookie) flight {
	return se.startLinkPw(org, sess, "")
}

// linkTry posts a link request and returns the status and error code without failing.
func (se *samlEnv) linkTry(org string, sess *http.Cookie, password string) (int, string, *http.Response, string) {
	se.t.Helper()
	b, _ := json.Marshal(map[string]any{"to": "/console/", "password": password})
	req, _ := http.NewRequest("POST", se.ts.URL+"/auth/saml/"+org+"/link", strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	if sess != nil {
		req.AddCookie(sess)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		se.t.Fatal(err)
	}
	var out struct {
		Location string
		Error    struct{ Code string }
	}
	json.NewDecoder(res.Body).Decode(&out)
	res.Body.Close()
	return res.StatusCode, out.Error.Code, res, out.Location
}

func (se *samlEnv) startLinkPw(org string, sess *http.Cookie, password string) flight {
	se.t.Helper()
	st, code, res, location := se.linkTry(org, sess, password)
	if st != 200 {
		se.t.Fatalf("link: %d %s", st, code)
	}
	b := struct{ Location string }{location}
	loc, _ := url.Parse(b.Location)
	f := flight{org: org, relay: loc.Query().Get("RelayState"), bind: resCookie(res, "rk_saml")}
	f.requestID = dbOne(se.env, "select request_id from rk_saml_requests where org_id = $1 and relay_hash = $2", org, auth.HashToken(f.relay)).(string)
	return f
}

func (se *samlEnv) opts(f flight, nameID string) ssotest.Opts {
	return ssotest.Opts{Destination: sso.ACSURL(se.base, f.org), Audience: sso.EntityID(se.base, f.org), InResponseTo: f.requestID,
		NameID: nameID, IssueInstant: fixedNow().Add(-5 * time.Second)}
}

func (se *samlEnv) acs(f flight, response string, cookies ...*http.Cookie) *http.Response {
	se.t.Helper()
	form := url.Values{"SAMLResponse": {ssotest.Encode(response)}, "RelayState": {f.relay}}
	return se.raw("POST", "/auth/saml/"+f.org+"/acs", form, append([]*http.Cookie{f.bind}, cookies...)...)
}

// signIn runs a whole sign-in for nameID with attrs and returns the ACS answer.
func (se *samlEnv) signIn(nameID string, attrs map[string][]string, cookies ...*http.Cookie) *http.Response {
	f := se.start("kopi-senja", "?to=/app/%23/deal", cookies...)
	o := se.opts(f, nameID)
	o.Attrs = attrs
	return se.acs(f, se.idp.SignedAssertionResponse(o))
}

func (se *samlEnv) me(c *http.Cookie) (int, map[string]any) {
	res := se.raw("GET", "/auth/me", nil, c)
	var m map[string]any
	json.NewDecoder(res.Body).Decode(&m)
	return res.StatusCode, m
}

func addMember(e *env, email, org, role string) int64 {
	e.t.Helper()
	ctx := context.Background()
	if err := auth.EnsureOrg(ctx, e.s.DB, org, org); err != nil {
		e.t.Fatal(err)
	}
	id, err := auth.EnsureUser(ctx, e.s.DB, email, "", "kata-sandi-panjang", org, role, "")
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

func wantRefused(t *testing.T, name string, res *http.Response, status int, code string) {
	t.Helper()
	b := bodyOf(res)
	if res.StatusCode != status || resCookie(res, auth.CookieName) != nil {
		t.Fatalf("%s: %d (want %d) cookies %v: %s", name, res.StatusCode, status, res.Cookies(), b)
	}
	if !strings.Contains(b, `"code":"`+code+`"`) {
		t.Fatalf("%s: want code %s: %s", name, code, b)
	}
}

func TestSAMLSignInByEmail(t *testing.T) {
	se := samlSetup(t, nil)
	uid := addMember(se.env, "sari@corp.example", "kopi-senja", "sales_rep")
	res := se.signIn("sari@corp.example", map[string][]string{"displayName": {"Sari"}})
	if res.StatusCode != 303 || res.Header.Get("Location") != "/app/#/deal" {
		t.Fatalf("acs: %d %s %s", res.StatusCode, res.Header.Get("Location"), bodyOf(res))
	}
	sess := resCookie(res, auth.CookieName)
	if sess == nil || !sess.HttpOnly {
		t.Fatalf("session cookie: %v", res.Cookies())
	}
	if st, m := se.me(sess); st != 200 || get(m, "user", "email") != "sari@corp.example" {
		t.Fatalf("me: %d %v", st, m)
	}
	if dbOne(se.env, "select method from rk_sessions where user_id = $1", uid) != "saml" ||
		dbOne(se.env, "select user_id from rk_identities where issuer = $1 and subject = 'sari@corp.example'", sso.Issuer("kopi-senja", ssoEntity)) != uid {
		t.Fatal("session method or identity link")
	}
	if dbOne(se.env, "select full_name from rk_users where id = $1", uid) != "Sari" {
		t.Fatal("name from the assertion fills an empty name")
	}
	audit := string(se.must(200, "GET", "/api/v1/system/audit?kind=auth.login", nil).Body)
	if !strings.Contains(audit, `"via":"saml"`) {
		t.Fatalf("audit: %s", audit)
	}
	// the session is pinned to its organisation
	addMember(se.env, "sari@corp.example", "toko-lain", "sales_rep")
	r := se.raw("POST", "/auth/org", nil, sess)
	req, _ := http.NewRequest("POST", se.ts.URL+"/auth/org", strings.NewReader(`{"org":"toko-lain"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(sess)
	rr, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rr.Body)
	if rr.StatusCode != 403 || !strings.Contains(string(b), "sso_session_pinned") {
		t.Fatalf("switch org: %d %s (%d)", rr.StatusCode, b, r.StatusCode)
	}
}

func TestSAMLRefusals(t *testing.T) {
	se := samlSetup(t, nil)
	addMember(se.env, "sari@corp.example", "kopi-senja", "sales_rep")
	other := ssotest.New(ssoEntity, fixedNow())
	mk := func(f flight, mod func(*ssotest.Opts)) string {
		o := se.opts(f, "sari@corp.example")
		mod(&o)
		return se.idp.SignedAssertionResponse(o)
	}
	cases := map[string]func() *http.Response{
		"unsigned": func() *http.Response {
			f := se.start("kopi-senja", "")
			o := se.opts(f, "sari@corp.example")
			return se.acs(f, se.idp.ResponseXML(o, se.idp.AssertionXML(o)))
		},
		"untrusted key": func() *http.Response {
			f := se.start("kopi-senja", "")
			return se.acs(f, other.SignedAssertionResponse(se.opts(f, "sari@corp.example")))
		},
		"another organisation's audience": func() *http.Response {
			f := se.start("kopi-senja", "")
			return se.acs(f, mk(f, func(o *ssotest.Opts) { o.Audience = sso.EntityID(se.base, "toko-lain") }))
		},
		"expired": func() *http.Response {
			f := se.start("kopi-senja", "")
			return se.acs(f, mk(f, func(o *ssotest.Opts) { o.IssueInstant = fixedNow().Add(-time.Hour) }))
		},
		"wrong InResponseTo": func() *http.Response {
			f := se.start("kopi-senja", "")
			return se.acs(f, mk(f, func(o *ssotest.Opts) { o.InResponseTo = "id-forged" }))
		},
		"transient": func() *http.Response {
			f := se.start("kopi-senja", "")
			return se.acs(f, mk(f, func(o *ssotest.Opts) { o.NameIDFormat = "urn:oasis:names:tc:SAML:2.0:nameid-format:transient" }))
		},
		"wrapped": func() *http.Response {
			f := se.start("kopi-senja", "")
			o := se.opts(f, "sari@corp.example")
			evil := o
			evil.NameID, evil.AssertionID = "ceo@saga.co.id", "_evil"
			return se.acs(f, se.idp.WrapEvilFirst(o, se.idp.SignElement(se.idp.AssertionXML(o)), se.idp.AssertionXML(evil)))
		},
	}
	for name, run := range cases {
		wantRefused(t, name, run(), 401, "sso_invalid")
	}
	// state: no cookie, another browser's cookie, no RelayState (unsolicited), used twice
	f := se.start("kopi-senja", "")
	good := mk(f, func(*ssotest.Opts) {})
	noCookie := url.Values{"SAMLResponse": {ssotest.Encode(good)}, "RelayState": {f.relay}}
	wantRefused(t, "no cookie", se.raw("POST", "/auth/saml/kopi-senja/acs", noCookie), 400, "invalid_state")
	g := se.start("kopi-senja", "")
	wantRefused(t, "other browser", se.raw("POST", "/auth/saml/kopi-senja/acs", noCookie, g.bind), 400, "invalid_state")
	wantRefused(t, "unsolicited", se.raw("POST", "/auth/saml/kopi-senja/acs", url.Values{"SAMLResponse": {ssotest.Encode(good)}}, f.bind), 400, "invalid_state")
	// the rows above were not consumed by the wrong browser: the right one still signs in, once
	if res := se.acs(f, good); res.StatusCode != 303 {
		t.Fatalf("good: %d %s", res.StatusCode, bodyOf(res))
	}
	wantRefused(t, "request used twice", se.acs(f, good), 400, "invalid_state")
	// an assertion accepted once is refused again, even inside a fresh request's Response
	h := se.start("kopi-senja", "")
	o := se.opts(h, "sari@corp.example")
	a := se.idp.AssertionXML(se.opts(f, "sari@corp.example"))
	_ = a
	o.AssertionID = strings.Split(strings.Split(good, `saml:Assertion xmlns:saml="urn:oasis:names:tc:SAML:2.0:assertion" ID="`)[1], `"`)[0]
	wantRefused(t, "assertion replay", se.acs(h, se.idp.SignedAssertionResponse(o)), 401, "sso_invalid")
	if n := countRows(se.env, "select 1 from rk_audit where kind = 'auth.sso_failed' and data->>'reason' like '%replay%'"); n != 1 {
		t.Fatalf("replay reason audited %d times", n)
	}
	if n := countRows(se.env, "select 1 from rk_audit where kind = 'auth.sso_failed' and org_id = 'kopi-senja'"); n < 10 {
		t.Fatalf("failures audited: %d", n)
	}
	audit := string(se.must(200, "GET", "/api/v1/system/audit?kind=auth.sso_failed", nil).Body)
	if strings.Contains(audit, "sari@corp.example") || strings.Contains(audit, "PHNhbWxw") {
		t.Fatalf("audit carries message values: %s", audit)
	}
	// a disabled organisation and an unknown one answer 404
	if r := se.raw("GET", "/auth/saml/toko-lain/login", nil); r.StatusCode != 404 {
		t.Fatalf("unknown org: %d", r.StatusCode)
	}
}

// Account takeover rules (contract 0096 §3.1): no link by e-mail to an account another organisation shares, outside
// the domains, or without a membership; an explicit link from a signed-in member works.
func TestSAMLLinkingRules(t *testing.T) {
	se := samlSetup(t, nil)
	shared := addMember(se.env, "budi@corp.example", "kopi-senja", "sales_rep")
	addMember(se.env, "budi@corp.example", "toko-lain", "owner")
	addMember(se.env, "dewi@other.example", "kopi-senja", "sales_rep")
	addMember(se.env, "eko@corp.example", "toko-lain", "sales_rep")
	wantRefused(t, "shared account", se.signIn("budi@corp.example", nil), 403, "sso_link_required")
	wantRefused(t, "outside domains", se.signIn("dewi@other.example", nil), 403, "sso_link_required")
	wantRefused(t, "not a member", se.signIn("eko@corp.example", nil), 403, "sso_not_member")
	wantRefused(t, "nobody", se.signIn("new@corp.example", nil), 403, "sso_not_member")
	// the owner of this organisation alone is linked by e-mail, like any member
	if res := se.signIn("ceo@saga.co.id", nil); res.StatusCode == 303 {
		t.Fatal("ceo@saga.co.id is outside corp.example and must not be linked")
	}
	// budi links explicitly from a session (here in toko-lain, where he signs in with a password)
	sess := personSession(se.env, "budi@corp.example", "toko-lain")
	ck := &http.Cookie{Name: auth.CookieName, Value: strings.TrimPrefix(sess.hdr.Get("Cookie"), auth.CookieName+"=")}
	f := se.startLink("kopi-senja", ck)
	if dbOne(se.env, "select link_user from rk_saml_requests where request_id = $1", f.requestID) != shared {
		t.Fatal("link request not stored")
	}
	res := se.acs(f, se.idp.SignedAssertionResponse(se.opts(f, "budi-persistent-id")))
	if res.StatusCode != 303 {
		t.Fatalf("explicit link: %d %s", res.StatusCode, bodyOf(res))
	}
	if st, m := se.me(resCookie(res, auth.CookieName)); st != 200 || get(m, "user", "org") != "kopi-senja" {
		t.Fatalf("linked session: %d %v", st, m)
	}
	// from now on the NameID alone finds budi, whatever e-mail the provider sends
	if res := se.signIn("budi-persistent-id", map[string][]string{"email": {"someone@corp.example"}}); res.StatusCode != 303 {
		t.Fatalf("known link: %d %s", res.StatusCode, bodyOf(res))
	}
	// that NameID cannot be linked to another account
	sari := addMember(se.env, "sari@corp.example", "kopi-senja", "sales_rep")
	s2 := personSession(se.env, "sari@corp.example", "kopi-senja")
	ck2 := &http.Cookie{Name: auth.CookieName, Value: strings.TrimPrefix(s2.hdr.Get("Cookie"), auth.CookieName+"=")}
	g := se.startLink("kopi-senja", ck2)
	wantRefused(t, "link conflict", se.acs(g, se.idp.SignedAssertionResponse(se.opts(g, "budi-persistent-id"))), 409, "sso_identity_conflict")
	_ = sari
	// link without a session is refused at start
	// link without a session, or by GET (a link a cross-site page could start), links nobody
	if r := se.raw("POST", "/auth/saml/kopi-senja/link", url.Values{}); r.StatusCode != 401 {
		t.Fatalf("link without session: %d", r.StatusCode)
	}
	if r := se.raw("GET", "/auth/saml/kopi-senja/login?link=1", nil, ck2); r.StatusCode != 302 {
		t.Fatalf("login: %d", r.StatusCode)
	}
	if n := countRows(se.env, "select 1 from rk_saml_requests where link_user is not null and expires_at > $1", fixedNow()); n != 0 {
		t.Fatalf("a GET stored a link request (%d)", n)
	}
}

func TestSAMLJITAndRoles(t *testing.T) {
	se := samlSetup(t, map[string]any{"jit": true, "jit_role": "sales_rep", "role_map": []any{map[string]any{"group": "managers", "role": "sales_manager"}}})
	res := se.signIn("nina@corp.example", map[string][]string{"groups": {"staff", "managers"}, "displayName": {"Nina"}})
	if res.StatusCode != 303 {
		t.Fatalf("jit: %d %s", res.StatusCode, bodyOf(res))
	}
	id := dbOne(se.env, "select id from rk_users where email = 'nina@corp.example'").(int64)
	if dbOne(se.env, "select role from rk_members where org_id = 'kopi-senja' and user_id = $1", id) != "sales_manager" ||
		dbOne(se.env, "select password_hash from rk_users where id = $1", id) != nil {
		t.Fatal("jit member role or password")
	}
	// an account another organisation holds is never created again nor linked
	addMember(se.env, "omar@corp.example", "toko-lain", "sales_rep")
	wantRefused(t, "jit existing account", se.signIn("omar@corp.example", nil), 403, "sso_link_required")
	// outside the domains: no creation
	wantRefused(t, "jit other domain", se.signIn("x@evil.example", nil), 403, "sso_not_member")
	// a group change lowers the role and revokes the person's tokens
	tok := personToken(se.env, "nina@corp.example", "kopi-senja")
	tok.must(200, "GET", "/auth/me", nil)
	se.must(200, "PUT", "/api/v1/sso", map[string]any{"enabled": true, "idp_entity_id": ssoEntity, "idp_sso_url": se.idp.SSOURL, "idp_certs": []any{se.idp.CertPEM},
		"domains": []any{"corp.example"}, "attr_groups": "groups", "jit": true, "jit_role": "sales_rep",
		"role_map": []any{map[string]any{"group": "managers", "role": "sales_manager"}, map[string]any{"group": "staff", "role": "sales_rep"}}})
	if res := se.signIn("nina@corp.example", map[string][]string{"groups": {"staff"}}); res.StatusCode != 303 {
		t.Fatalf("again: %d %s", res.StatusCode, bodyOf(res))
	}
	if dbOne(se.env, "select role from rk_members where org_id = 'kopi-senja' and user_id = $1", id) != "sales_rep" {
		t.Fatal("role from groups")
	}
	tok.must(401, "GET", "/auth/me", nil)
	// the owner is never changed by a sign-in (linked explicitly: owners are never linked by e-mail)
	se.must(200, "PUT", "/api/v1/sso", map[string]any{"enabled": true, "idp_entity_id": ssoEntity, "idp_sso_url": se.idp.SSOURL, "idp_certs": []any{se.idp.CertPEM},
		"domains": []any{"corp.example", "saga.co.id"}, "attr_groups": "groups", "role_map": []any{map[string]any{"group": "staff", "role": "sales_rep"}}})
	ceo := dbOne(se.env, "select id from rk_users where email = 'ceo@saga.co.id'").(int64)
	if err := auth.LinkIdentity(context.Background(), se.s.DB, sso.Issuer("kopi-senja", ssoEntity), "ceo@saga.co.id", ceo); err != nil {
		t.Fatal(err)
	}
	if res := se.signIn("ceo@saga.co.id", map[string][]string{"groups": {"staff"}}); res.StatusCode != 303 {
		t.Fatalf("owner: %d %s", res.StatusCode, bodyOf(res))
	}
	if dbOne(se.env, "select role from rk_members m join rk_users u on u.id = m.user_id where u.email = 'ceo@saga.co.id' and m.org_id = 'kopi-senja'") != "owner" {
		t.Fatal("owner role changed by SSO")
	}
}

// SSO required (contract 0096 §4): non-owners lose password sign-in and their password sessions; owners keep it; a
// person with another organisation enters that one.
func TestSSORequired(t *testing.T) {
	se := samlSetup(t, nil)
	addMember(se.env, "sari@corp.example", "kopi-senja", "sales_rep")
	pw := &env{t: t, ts: se.ts, jar: newJar()}
	pw.must(200, "POST", "/auth/login", map[string]any{"email": "sari@corp.example", "password": "kata-sandi-panjang", "org": "kopi-senja"})
	pw.must(200, "GET", "/auth/me", nil)
	se.must(200, "PUT", "/api/v1/sso", map[string]any{"enabled": true, "idp_entity_id": ssoEntity, "idp_sso_url": se.idp.SSOURL, "idp_certs": []any{se.idp.CertPEM},
		"domains": []any{"corp.example"}, "sso_required": true})
	pw.must(401, "GET", "/auth/me", nil) // the password session ended
	se.must(200, "GET", "/auth/me", nil) // the owner's stays
	r := (&env{t: t, ts: se.ts, jar: newJar()}).do("POST", "/auth/login", map[string]any{"email": "sari@corp.example", "password": "kata-sandi-panjang"})
	if r.Status != 403 || get(r.JSON, "error", "code") != "password_disabled" || get(r.JSON, "error", "message") != auth.MsgSSORequired {
		t.Fatalf("password refused: %d %s", r.Status, r.Body)
	}
	if r := (&env{t: t, ts: se.ts, jar: newJar()}).do("POST", "/auth/login", map[string]any{"email": "sari@corp.example", "password": "salah"}); r.Status != 401 {
		t.Fatalf("a wrong password still says bad_login: %d", r.Status)
	}
	(&env{t: t, ts: se.ts, jar: newJar()}).must(200, "POST", "/auth/login", map[string]any{"email": "ceo@saga.co.id", "password": "rangka-demo"})
	// SAML still works for her
	if res := se.signIn("sari@corp.example", nil); res.StatusCode != 303 {
		t.Fatalf("saml under sso_required: %d %s", res.StatusCode, bodyOf(res))
	}
	// with a second organisation she enters that one with her password
	addMember(se.env, "sari@corp.example", "toko-lain", "sales_rep")
	r = (&env{t: t, ts: se.ts, jar: newJar()}).do("POST", "/auth/login", map[string]any{"email": "sari@corp.example", "password": "kata-sandi-panjang", "org": "kopi-senja"})
	if r.Status != 200 || get(r.JSON, "user", "org") != "toko-lain" {
		t.Fatalf("fallback org: %d %s", r.Status, r.Body)
	}
	// and cannot move that password session into kopi-senja
	mv := &env{t: t, ts: se.ts, jar: newJar()}
	mv.must(200, "POST", "/auth/login", map[string]any{"email": "sari@corp.example", "password": "kata-sandi-panjang", "org": "toko-lain"})
	if r := mv.do("POST", "/auth/org", map[string]any{"org": "kopi-senja"}); r.Status != 403 || get(r.JSON, "error", "code") != "password_disabled" {
		t.Fatalf("switch into sso org: %d %s", r.Status, r.Body)
	}
	// /auth/providers lists the organisation's button
	p := se.must(200, "GET", "/auth/providers", nil)
	if !strings.Contains(string(p.Body), `"href":"/auth/saml/kopi-senja/login"`) {
		t.Fatalf("providers: %s", p.Body)
	}
}

func TestSSOSettingsAPI(t *testing.T) {
	se := samlSetup(t, nil)
	v := se.must(200, "GET", "/api/v1/sso", nil)
	if get(v.JSON, "sp", "entity_id") != sso.EntityID(se.base, "kopi-senja") || !strings.HasPrefix(get(v.JSON, "sp", "certificate").(string), "-----BEGIN CERTIFICATE") ||
		strings.Contains(string(v.Body), "PRIVATE KEY") || get(v.JSON, "settings", "enabled") != true {
		t.Fatalf("view: %s", v.Body)
	}
	// field errors
	r := se.do("PUT", "/api/v1/sso", map[string]any{"enabled": true, "idp_entity_id": ssoEntity, "idp_sso_url": "http://idp.example/sso", "idp_certs": []any{se.idp.CertPEM}})
	if r.Status != 422 || get(r.JSON, "error", "field") != "idp_sso_url" {
		t.Fatalf("http sso url: %d %s", r.Status, r.Body)
	}
	r = se.do("PUT", "/api/v1/sso", map[string]any{"jit": true, "jit_role": "owner", "domains": []any{"corp.example"}})
	if r.Status != 422 || get(r.JSON, "error", "field") != "jit_role" {
		t.Fatalf("owner jit role: %d %s", r.Status, r.Body)
	}
	// metadata: public XML of the SP; the owner reads a provider's metadata
	md := se.raw("GET", "/auth/saml/kopi-senja/metadata", nil)
	if md.StatusCode != 200 || !strings.Contains(bodyOf(md), sso.ACSURL(se.base, "kopi-senja")) {
		t.Fatalf("metadata: %d", md.StatusCode)
	}
	der := strings.Join(strings.Split(strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(se.idp.CertPEM), "-----BEGIN CERTIFICATE-----"), "-----END CERTIFICATE-----")), "\n"), "")
	xml := `<md:EntityDescriptor xmlns:md="urn:oasis:names:tc:SAML:2.0:metadata" entityID="` + ssoEntity + `"><md:IDPSSODescriptor protocolSupportEnumeration="urn:oasis:names:tc:SAML:2.0:protocol"><md:KeyDescriptor use="signing"><ds:KeyInfo xmlns:ds="http://www.w3.org/2000/09/xmldsig#"><ds:X509Data><ds:X509Certificate>` + der + `</ds:X509Certificate></ds:X509Data></ds:KeyInfo></md:KeyDescriptor><md:SingleSignOnService Binding="urn:oasis:names:tc:SAML:2.0:bindings:HTTP-Redirect" Location="https://idp.corp.example/sso"/></md:IDPSSODescriptor></md:EntityDescriptor>`
	m := se.must(200, "POST", "/api/v1/sso/metadata", map[string]any{"xml": xml})
	if m.JSON["idp_entity_id"] != ssoEntity || m.JSON["idp_sso_url"] != "https://idp.corp.example/sso" {
		t.Fatalf("metadata parse: %s", m.Body)
	}
	// a metadata URL on the kernel's own network is refused by the public-only egress guard
	if r := se.do("POST", "/api/v1/sso/metadata", map[string]any{"url": "https://127.0.0.1:1/metadata"}); r.Status != 422 {
		t.Fatalf("internal metadata url: %d %s", r.Status, r.Body)
	}
	if r := se.do("POST", "/api/v1/sso/metadata", map[string]any{"url": "http://example.com/md"}); r.Status != 422 {
		t.Fatalf("http metadata url: %d %s", r.Status, r.Body)
	}
	// guard: a token, a non-owner
	owner := personToken(se.env, "ceo@saga.co.id", "kopi-senja")
	owner.must(403, "GET", "/api/v1/sso", nil)
	addMember(se.env, "sari@corp.example", "kopi-senja", "sales_rep")
	personSession(se.env, "sari@corp.example", "kopi-senja").must(403, "GET", "/api/v1/sso", nil)
	audit := string(se.must(200, "GET", "/api/v1/system/audit?kind=sso.updated", nil).Body)
	if !strings.Contains(audit, "idp_certs") || strings.Contains(audit, "BEGIN CERTIFICATE") {
		t.Fatalf("audit: %s", audit)
	}
	se.must(204, "DELETE", "/api/v1/sso", nil)
	if r := se.raw("GET", "/auth/saml/kopi-senja/login", nil); r.StatusCode != 404 {
		t.Fatalf("after delete: %d", r.StatusCode)
	}
}

// ---- SCIM ----

func scimEnv(t *testing.T, settings map[string]any) (*samlEnv, *env) {
	t.Helper()
	if settings == nil {
		settings = map[string]any{}
	}
	if _, ok := settings["scim_role"]; !ok {
		settings["scim_role"] = "sales_rep"
	}
	se := samlSetup(t, settings)
	tok := se.must(201, "POST", "/api/v1/sso/scim-tokens", map[string]any{"name": "entra"})
	v := tok.JSON["token"].(string)
	if !strings.HasPrefix(v, "rks_") {
		t.Fatalf("token: %s", tok.Body)
	}
	return se, &env{t: t, ts: se.ts, token: v}
}

func TestSCIMUsersLifecycle(t *testing.T) {
	se, sc := scimEnv(t, nil)
	r := sc.must(201, "POST", "/scim/v2/Users", map[string]any{"schemas": []any{"urn:ietf:params:scim:schemas:core:2.0:User"},
		"userName": "Tari@Corp.example", "externalId": "ext-1", "name": map[string]any{"givenName": "Tari", "familyName": "W"},
		"emails": []any{map[string]any{"value": "tari@corp.example", "primary": true}}, "active": true})
	id := r.JSON["id"].(string)
	if r.JSON["active"] != true || get(r.JSON, "roles", 0, "value") != "sales_rep" || r.Header.Get("Location") == "" || r.Header.Get("Content-Type") != "application/scim+json" {
		t.Fatalf("create: %s", r.Body)
	}
	if dbOne(se.env, "select full_name from rk_users where email = 'tari@corp.example'") != "Tari W" {
		t.Fatal("name")
	}
	sc.must(409, "POST", "/scim/v2/Users", map[string]any{"userName": "tari@corp.example"})
	l := sc.must(200, "GET", "/scim/v2/Users?filter="+url.QueryEscape(`userName eq "tari@corp.example"`), nil)
	if l.JSON["totalResults"] != float64(1) || get(l.JSON, "Resources", 0, "id") != id {
		t.Fatalf("filter: %s", l.Body)
	}
	if l := sc.must(200, "GET", "/scim/v2/Users?filter="+url.QueryEscape(`externalId eq "ext-1"`), nil); l.JSON["totalResults"] != float64(1) {
		t.Fatalf("externalId filter: %s", l.Body)
	}
	sc.must(400, "GET", "/scim/v2/Users?filter="+url.QueryEscape(`userName sw "t"`), nil)
	// the owner is invisible and protected
	if l := sc.must(200, "GET", "/scim/v2/Users?filter="+url.QueryEscape(`userName eq "ceo@saga.co.id"`), nil); l.JSON["totalResults"] != float64(0) {
		t.Fatalf("owner visible: %s", l.Body)
	}
	sc.must(409, "POST", "/scim/v2/Users", map[string]any{"userName": "ceo@saga.co.id"})
	// an account another organisation holds is not taken over
	addMember(se.env, "lia@corp.example", "toko-lain", "sales_rep")
	sc.must(409, "POST", "/scim/v2/Users", map[string]any{"userName": "lia@corp.example"})
	// a SCIM-provisioned person signs in with SAML (rule 3) even without an e-mail attribute
	if res := se.signIn("tari@corp.example", nil); res.StatusCode != 303 {
		t.Fatalf("saml after scim: %d %s", res.StatusCode, bodyOf(res))
	}
	// deactivation (Entra's string boolean) ends sessions and tokens
	tok := personToken(se.env, "tari@corp.example", "kopi-senja")
	sess := personSession(se.env, "tari@corp.example", "kopi-senja")
	p := sc.must(200, "PATCH", "/scim/v2/Users/"+id, map[string]any{"schemas": []any{"urn:ietf:params:scim:api:messages:2.0:PatchOp"},
		"Operations": []any{map[string]any{"op": "Replace", "path": "active", "value": "False"}}})
	if p.JSON["active"] != false {
		t.Fatalf("deactivate: %s", p.Body)
	}
	tok.must(401, "GET", "/auth/me", nil)
	sess.must(401, "GET", "/auth/me", nil)
	if dbOne(se.env, "select count(*) from rk_members m join rk_users u on u.id = m.user_id where u.email = 'tari@corp.example'") != int64(0) {
		t.Fatal("membership not removed")
	}
	if g := sc.must(200, "GET", "/scim/v2/Users/"+id, nil); g.JSON["active"] != false {
		t.Fatalf("deactivated user shown: %s", g.Body)
	}
	// Okta's shape brings her back with her role
	sc.must(200, "PATCH", "/scim/v2/Users/"+id, map[string]any{"Operations": []any{map[string]any{"op": "replace", "value": map[string]any{"active": true}}}})
	if dbOne(se.env, "select role from rk_members m join rk_users u on u.id = m.user_id where u.email = 'tari@corp.example' and m.org_id = 'kopi-senja'") != "sales_rep" {
		t.Fatal("reactivated")
	}
	// PUT changes the role
	sc.must(200, "PUT", "/scim/v2/Users/"+id, map[string]any{"userName": "tari@corp.example", "roles": []any{map[string]any{"value": "sales_manager"}}, "active": true})
	if dbOne(se.env, "select role from rk_members m join rk_users u on u.id = m.user_id where u.email = 'tari@corp.example' and m.org_id = 'kopi-senja'") != "sales_manager" {
		t.Fatal("put role")
	}
	sc.must(400, "PUT", "/scim/v2/Users/"+id, map[string]any{"userName": "tari@corp.example", "roles": []any{map[string]any{"value": "owner"}}, "active": true, "emails": []any{map[string]any{"value": "not-an-email", "primary": true}}})
	sc.must(204, "DELETE", "/scim/v2/Users/"+id, nil)
	sc.must(404, "GET", "/scim/v2/Users/"+id, nil)
	audit := string(se.must(200, "GET", "/api/v1/system/audit?kind=member.remove", nil).Body)
	if !strings.Contains(audit, `"via":"scim"`) || strings.Contains(audit, sc.token) {
		t.Fatalf("audit: %s", audit)
	}
}

func TestSCIMGroupsAndAuth(t *testing.T) {
	se, sc := scimEnv(t, nil)
	r := sc.must(201, "POST", "/scim/v2/Users", map[string]any{"userName": "rudi@corp.example"})
	id := r.JSON["id"].(string)
	g := sc.must(200, "GET", "/scim/v2/Groups?filter="+url.QueryEscape(`displayName eq "sales_manager"`), nil)
	if g.JSON["totalResults"] != float64(1) {
		t.Fatalf("groups: %s", g.Body)
	}
	all := sc.must(200, "GET", "/scim/v2/Groups", nil)
	if strings.Contains(string(all.Body), `"id":"owner"`) {
		t.Fatal("owner is a group")
	}
	sc.must(404, "GET", "/scim/v2/Groups/owner", nil)
	sc.must(200, "PATCH", "/scim/v2/Groups/sales_manager", map[string]any{"Operations": []any{map[string]any{"op": "add", "path": "members", "value": []any{map[string]any{"value": id}}}}})
	if dbOne(se.env, "select role from rk_members where org_id = 'kopi-senja' and user_id = $1", mustInt(id)) != "sales_manager" {
		t.Fatal("group add")
	}
	sc.must(200, "PATCH", "/scim/v2/Groups/sales_manager", map[string]any{"Operations": []any{map[string]any{"op": "remove", "path": `members[value eq "` + id + `"]`}}})
	if dbOne(se.env, "select role from rk_members where org_id = 'kopi-senja' and user_id = $1", mustInt(id)) != "sales_rep" {
		t.Fatal("group remove gives scim_role")
	}
	sc.must(501, "POST", "/scim/v2/Groups", map[string]any{"displayName": "x"})
	// auth: nothing, a session, an rk_ token, a revoked token
	(&env{t: t, ts: se.ts, jar: newJar()}).must(401, "GET", "/scim/v2/Users", nil)
	se.must(401, "GET", "/scim/v2/Users", nil)
	personToken(se.env, "ceo@saga.co.id", "kopi-senja").must(401, "GET", "/scim/v2/Users", nil)
	// a SCIM token reaches nothing else of the kernel
	sc.must(401, "GET", "/auth/me", nil)
	sc.must(401, "GET", "/api/v1/sso", nil)
	tokID := dbOne(se.env, "select id from rk_scim_tokens where org_id = 'kopi-senja'").(int64)
	se.must(204, "DELETE", "/api/v1/sso/scim-tokens/"+jsonInt(tokID), nil)
	sc.must(401, "GET", "/scim/v2/Users", nil)
}

// Two organisations on one kernel: neither provider, response nor SCIM token reaches the other.
func TestSSOTenantIsolation(t *testing.T) {
	se, sc := scimEnv(t, nil)
	ctx := context.Background()
	addMember(se.env, "pemilik@toko-lain.test", "toko-lain", "owner")
	addMember(se.env, "ana@corp.example", "toko-lain", "sales_rep")
	idp2 := ssotest.New("https://idp.toko-lain.test", fixedNow())
	k, c, err := sso.NewSPKey("toko-lain", fixedNow())
	if err != nil {
		t.Fatal(err)
	}
	if err := sso.Save(ctx, se.s.DB, &sso.Settings{Org: "toko-lain", Enabled: true, IDPEntityID: idp2.EntityID, IDPSSOURL: idp2.SSOURL,
		IDPCerts: []string{idp2.CertPEM}, Domains: []string{"corp.example"}, SPKeyPEM: k, SPCertPEM: c}, fixedNow()); err != nil {
		t.Fatal(err)
	}
	// kopi-senja's provider signs a response for toko-lain's SP: wrong key and its audience
	f := se.start("toko-lain", "")
	o := se.opts(f, "ana@corp.example")
	wantRefused(t, "other org's provider", se.acs(f, se.idp.SignedAssertionResponse(o)), 401, "sso_invalid")
	// a response toko-lain's provider made for kopi-senja is refused at toko-lain (audience)
	g := se.start("toko-lain", "")
	o = se.opts(g, "ana@corp.example")
	o.Audience, o.Destination, o.Recipient = sso.EntityID(se.base, "kopi-senja"), sso.ACSURL(se.base, "kopi-senja"), sso.ACSURL(se.base, "kopi-senja")
	wantRefused(t, "audience of the other org", se.acs(g, idp2.SignedAssertionResponse(o)), 401, "sso_invalid")
	// kopi-senja's request row is not toko-lain's
	h := se.start("kopi-senja", "")
	o = se.opts(h, "ana@corp.example")
	form := url.Values{"SAMLResponse": {ssotest.Encode(idp2.SignedAssertionResponse(o))}, "RelayState": {h.relay}}
	wantRefused(t, "request of the other org", se.raw("POST", "/auth/saml/toko-lain/acs", form, h.bind), 400, "invalid_state")
	// kopi-senja's SCIM token sees nobody of toko-lain and cannot take ana over
	if l := sc.must(200, "GET", "/scim/v2/Users?filter="+url.QueryEscape(`userName eq "ana@corp.example"`), nil); l.JSON["totalResults"] != float64(0) {
		t.Fatalf("scim sees another org: %s", l.Body)
	}
	anaID := dbOne(se.env, "select id from rk_users where email = 'ana@corp.example'").(int64)
	sc.must(404, "GET", "/scim/v2/Users/"+jsonInt(anaID), nil)
	sc.must(404, "PATCH", "/scim/v2/Users/"+jsonInt(anaID), map[string]any{"Operations": []any{map[string]any{"op": "replace", "path": "active", "value": false}}})
	sc.must(409, "POST", "/scim/v2/Users", map[string]any{"userName": "ana@corp.example"})
}

func mustInt(s string) int64 {
	var n int64
	for _, c := range s {
		n = n*10 + int64(c-'0')
	}
	return n
}

func jsonInt(n int64) string { b, _ := json.Marshal(n); return string(b) }
