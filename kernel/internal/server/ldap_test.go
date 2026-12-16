package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/sso"
	"github.com/rangka-os/rangka-os/kernel/internal/sso/ldaptest"
)

// Contract 0153: LDAP / Active Directory sign-in against a real kernel and an in-process directory (ldaptest, LDAPS
// with a test CA).

type ldapEnv struct {
	*env
	dir *ldaptest.Server
}

// ldapSetup is kopi-senja with the owner signed in, a directory, and LDAP settings saved (merged over the defaults).
func ldapSetup(t *testing.T, settings map[string]any) *ldapEnv {
	t.Helper()
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	e := newEnv(t, false, nil)
	e.login()
	le := &ldapEnv{env: e, dir: ldaptest.New(t, ldaptest.LDAPS, ldaptest.Corp()...)}
	le.must(200, "PUT", "/api/v1/sso/ldap", le.body(settings))
	return le
}

func (le *ldapEnv) body(settings map[string]any) map[string]any {
	b := map[string]any{"enabled": true, "url": le.dir.URL, "ca_cert": le.dir.CAPEM, "bind_dn": ldaptest.Service,
		"bind_password": ldaptest.ServicePassword, "user_base": ldaptest.People, "user_filter": "(objectClass=person)",
		"domains": []any{"corp.example"}}
	for k, v := range settings {
		b[k] = v
	}
	return b
}

// post sends JSON (or another content type) without the env's jar: the given cookies and headers only.
func (le *ldapEnv) post(path string, body any, hdr http.Header, cookies ...*http.Cookie) (*http.Response, map[string]any) {
	le.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", le.ts.URL+path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header[k] = v
	}
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(c)
		}
	}
	res, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		le.t.Fatal(err)
	}
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	res.Body = io.NopCloser(bytes.NewReader(raw))
	var m map[string]any
	json.Unmarshal(raw, &m)
	return res, m
}

func (le *ldapEnv) signIn(username, password string, hdr http.Header) (*http.Response, map[string]any) {
	return le.post("/auth/ldap/kopi-senja/login", map[string]any{"username": username, "password": password, "to": "/app/#/deal"}, hdr)
}

func ldapCode(m map[string]any) string {
	if e, ok := m["error"].(map[string]any); ok {
		s, _ := e["code"].(string)
		return s
	}
	return ""
}

func memberRole(e *env, email, org string) string {
	v := dbOne(e, "select coalesce((select m.role from rk_members m join rk_users u on u.id = m.user_id where u.email = $1 and m.org_id = $2), '')", email, org)
	s, _ := v.(string)
	return s
}

func TestLDAPSettingsAPI(t *testing.T) {
	le := ldapSetup(t, map[string]any{"role_map": []any{map[string]any{"group": "kasir", "role": "sales_rep"}}})
	r := le.must(200, "GET", "/api/v1/sso/ldap", nil)
	if get(r.JSON, "saved") != true || get(r.JSON, "settings", "bind_password_set") != true || strings.Contains(string(r.Body), ldaptest.ServicePassword) ||
		get(r.JSON, "settings", "user_attr") != "uid" || get(r.JSON, "plaintext_allowed") != false {
		t.Fatalf("view: %s", r.Body)
	}
	// the service password is sealed, never stored or audited in plain
	ct := dbOne(le.env, "select bind_password_ct from rk_org_ldap where org_id = 'kopi-senja'").([]byte)
	if len(ct) == 0 || bytes.Contains(ct, []byte(ldaptest.ServicePassword)) {
		t.Fatal("service password not sealed")
	}
	audit := string(le.must(200, "GET", "/api/v1/system/audit?kind=ldap.updated", nil).Body)
	if !strings.Contains(audit, "bind_password") || strings.Contains(audit, ldaptest.ServicePassword) {
		t.Fatalf("audit: %s", audit)
	}
	// a PUT without the password keeps it; invalid values name their field
	b := le.body(map[string]any{"label": "Akun kantor", "role_map": []any{map[string]any{"group": "kasir", "role": "sales_rep"}}})
	delete(b, "bind_password")
	if r := le.must(200, "PUT", "/api/v1/sso/ldap", b); get(r.JSON, "settings", "bind_password_set") != true || get(r.JSON, "settings", "label") != "Akun kantor" {
		t.Fatalf("keep password: %s", r.Body)
	}
	for field, bad := range map[string]map[string]any{
		"url":         {"url": "ldap://127.0.0.1:389"},
		"user_filter": {"user_filter": "(uid=x"},
		"role_map":    {"role_map": []any{map[string]any{"group": "kasir", "role": "owner"}}},
		"required":    {"enabled": false, "required": true},
	} {
		if r := le.do("PUT", "/api/v1/sso/ldap", le.body(bad)); r.Status != 422 || get(r.JSON, "error", "field") != field {
			t.Fatalf("%s: %d %s", field, r.Status, r.Body)
		}
	}
	// the connection test looks a person up with the service account only
	r = le.must(200, "POST", "/api/v1/sso/ldap/test", map[string]any{"username": "sari"})
	if get(r.JSON, "found") != true || get(r.JSON, "user", "dn") != "uid=sari,"+ldaptest.People || get(r.JSON, "user", "role") != "sales_rep" {
		t.Fatalf("test: %s", r.Body)
	}
	for _, d := range le.dir.Binds() {
		if d != ldaptest.Service {
			t.Fatalf("test bound as %s", d)
		}
	}
	if r := le.must(200, "POST", "/api/v1/sso/ldap/test", map[string]any{"username": "tidak-ada"}); get(r.JSON, "found") != false {
		t.Fatalf("unknown: %s", r.Body)
	}
	le.must(200, "PUT", "/api/v1/sso/ldap", le.body(map[string]any{"bind_password": "salah"}))
	if r := le.do("POST", "/api/v1/sso/ldap/test", map[string]any{}); r.Status != 422 || get(r.JSON, "error", "code") != "ldap_unavailable" ||
		get(r.JSON, "error", "step") != "service account bind refused" {
		t.Fatalf("bad service password: %d %s", r.Status, r.Body)
	}
	// without the kernel's master key no password can be stored
	kek := le.s.API.Secrets.KEK
	le.s.API.Secrets.KEK = nil
	if r := le.do("PUT", "/api/v1/sso/ldap", le.body(nil)); r.Status != 422 || get(r.JSON, "error", "code") != "secret_key_missing" {
		t.Fatalf("no master key: %d %s", r.Status, r.Body)
	}
	le.s.API.Secrets.KEK = kek
	// only the owner, with a browser session
	addMember(le.env, "rep@kopi.example", "kopi-senja", "sales_rep")
	rep := newClient(le.env)
	rep.must(200, "POST", "/auth/login", map[string]any{"email": "rep@kopi.example", "password": "kata-sandi-panjang"})
	for _, rt := range [][2]string{{"GET", "/api/v1/sso/ldap"}, {"PUT", "/api/v1/sso/ldap"}, {"DELETE", "/api/v1/sso/ldap"}, {"POST", "/api/v1/sso/ldap/test"}} {
		if r := rep.do(rt[0], rt[1], map[string]any{}); r.Status != 403 {
			t.Fatalf("%s %s by a sales rep: %d", rt[0], rt[1], r.Status)
		}
	}
	le.must(204, "DELETE", "/api/v1/sso/ldap", nil)
	if r := le.must(200, "GET", "/api/v1/sso/ldap", nil); get(r.JSON, "saved") != false {
		t.Fatalf("after delete: %s", r.Body)
	}
	if n := countRows(le.env, "select 1 from rk_audit where kind = 'ldap.removed' and org_id = 'kopi-senja'"); n != 1 {
		t.Fatalf("ldap.removed audits: %d", n)
	}
}

// newClient is another browser on the same kernel (its own cookie jar).
func newClient(e *env) *env {
	c := *e
	c.jar, _ = cookiejar.New(nil)
	c.token, c.hdr = "", nil
	return &c
}

// jarSession is the session cookie the env's browser holds.
func jarSession(e *env) *http.Cookie {
	u, _ := url.Parse(e.ts.URL)
	for _, c := range e.jar.Cookies(u) {
		if c.Name == auth.CookieName {
			return c
		}
	}
	e.t.Fatal("no session cookie in the jar")
	return nil
}

func TestLDAPSignIn(t *testing.T) {
	le := ldapSetup(t, map[string]any{"role_map": []any{map[string]any{"group": "kasir", "role": "sales_manager"}}})
	uid := addMember(le.env, "sari@corp.example", "kopi-senja", "sales_rep")
	res, m := le.signIn("Sari", "sari-pw", nil)
	if res.StatusCode != 200 || get(m, "location") != "/app/#/deal" || get(m, "user", "email") != "sari@corp.example" {
		t.Fatalf("sign-in: %d %v", res.StatusCode, m)
	}
	sess := resCookie(res, auth.CookieName)
	if sess == nil || !sess.HttpOnly {
		t.Fatalf("session cookie: %v", res.Cookies())
	}
	issuer := sso.LDAPIssuer("kopi-senja", ldaptest.People)
	if dbOne(le.env, "select method from rk_sessions where user_id = $1", uid) != "ldap" ||
		dbOne(le.env, "select user_id from rk_identities where issuer = $1 and subject = $2", issuer, "uid=sari,"+strings.ToLower(ldaptest.People)) != uid {
		t.Fatal("session method or identity link")
	}
	if memberRole(le.env, "sari@corp.example", "kopi-senja") != "sales_manager" || dbOne(le.env, "select full_name from rk_users where id = $1", uid) != "Sari Dewi" {
		t.Fatal("role from groups or name from the directory")
	}
	audit := string(le.must(200, "GET", "/api/v1/system/audit?kind=auth.login", nil).Body)
	if !strings.Contains(audit, `"via":"ldap"`) {
		t.Fatalf("audit: %s", audit)
	}
	// pinned to its organisation
	addMember(le.env, "sari@corp.example", "toko-lain", "sales_rep")
	if r, m := le.post("/auth/org", map[string]any{"org": "toko-lain"}, nil, sess); r.StatusCode != 403 || ldapCode(m) != "sso_session_pinned" {
		t.Fatalf("switch org: %d %v", r.StatusCode, m)
	}
	// refusals
	binds := len(le.dir.Binds())
	if r, m := le.signIn("sari", "", nil); r.StatusCode != 401 || ldapCode(m) != "bad_login" || len(le.dir.Binds()) != binds {
		t.Fatalf("empty password: %d %v (binds %d -> %d)", r.StatusCode, m, binds, len(le.dir.Binds()))
	}
	if r, m := le.signIn("sari", "salah", nil); r.StatusCode != 401 || ldapCode(m) != "bad_login" || resCookie(r, auth.CookieName) != nil {
		t.Fatalf("wrong password: %d %v", r.StatusCode, m)
	}
	if r, m := le.signIn("tidak-ada", "x", nil); r.StatusCode != 401 || ldapCode(m) != "bad_login" {
		t.Fatalf("unknown user: %d %v", r.StatusCode, m)
	}
	failed := string(le.must(200, "GET", "/api/v1/system/audit?kind=auth.login_failed", nil).Body)
	if !strings.Contains(failed, "ldap:kopi-senja:sari") || strings.Contains(failed, "salah") {
		t.Fatalf("failed audit: %s", failed)
	}
	req, _ := http.NewRequest("POST", le.ts.URL+"/auth/ldap/kopi-senja/login", strings.NewReader("username=sari&password=sari-pw"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if r, err := http.DefaultClient.Do(req); err != nil || r.StatusCode != 415 {
		t.Fatalf("form post (login CSRF): %v %v", r, err)
	}
	if r, m := le.post("/auth/ldap/toko-lain/login", map[string]any{"username": "sari", "password": "sari-pw"}, nil); r.StatusCode != 404 || ldapCode(m) != "sso_unavailable" {
		t.Fatalf("other organisation: %d %v", r.StatusCode, m)
	}
	// a person who is not a member and no jit
	if r, m := le.signIn("budi", "budi-pw", nil); r.StatusCode != 403 || ldapCode(m) != "sso_not_member" {
		t.Fatalf("not a member: %d %v", r.StatusCode, m)
	}
	// the sign-in page offers the directory of this organisation only
	pr := le.raw("GET", "/auth/providers?org=kopi-senja", nil)
	var p map[string]any
	json.NewDecoder(pr.Body).Decode(&p)
	if l, _ := p["ldap"].([]any); len(l) != 1 || get(l[0], "href") != "/auth/ldap/kopi-senja/login" || get(l[0], "label") != "LDAP" {
		t.Fatalf("providers: %v", p)
	}
	pr = le.raw("GET", "/auth/providers?org=toko-lain", nil)
	p = nil
	json.NewDecoder(pr.Body).Decode(&p)
	if l, _ := p["ldap"].([]any); len(l) != 0 {
		t.Fatalf("providers of another org: %v", p)
	}
}

// raw is a GET without the jar.
func (le *ldapEnv) raw(method, path string, form any) *http.Response {
	return (&samlEnv{env: le.env}).raw(method, path, nil)
}

func TestLDAPJITGateAndDeprovision(t *testing.T) {
	le := ldapSetup(t, map[string]any{"jit": true, "jit_role": "sales_rep", "group_base": ldaptest.Groups, "require_group": true,
		"role_map": []any{map[string]any{"group": "cn=manajer," + ldaptest.Groups, "role": "sales_manager"}, map[string]any{"group": "Gudang", "role": "sales_rep"}}})
	// budi is in manajer (uniqueMember) and gudang (memberUid): created at first sign-in with the first matching role
	res, m := le.signIn("budi", "budi-pw", nil)
	if res.StatusCode != 200 || memberRole(le.env, "budi@corp.example", "kopi-senja") != "sales_manager" {
		t.Fatalf("jit: %d %v", res.StatusCode, m)
	}
	first := resCookie(res, auth.CookieName)
	// sari is in no mapped group: refused, nothing created
	if r, m := le.signIn("sari", "sari-pw", nil); r.StatusCode != 403 || ldapCode(m) != "sso_no_group" {
		t.Fatalf("no group: %d %v", r.StatusCode, m)
	}
	if n := countRows(le.env, "select 1 from rk_users where email = 'sari@corp.example'"); n != 0 {
		t.Fatal("a person without a group was created")
	}
	// budi leaves manajer: role follows the next group
	le.dir.Set("cn=manajer,"+ldaptest.Groups, "uniqueMember")
	if r, _ := le.signIn("budi", "budi-pw", nil); r.StatusCode != 200 || memberRole(le.env, "budi@corp.example", "kopi-senja") != "sales_rep" {
		t.Fatalf("role from the next group: %d", r.StatusCode)
	}
	// budi leaves gudang too: refused, and the membership ends with every session
	le.dir.Set("cn=gudang,"+ldaptest.Groups, "memberUid")
	if r, m := le.signIn("budi", "budi-pw", nil); r.StatusCode != 403 || ldapCode(m) != "sso_no_group" {
		t.Fatalf("deprovision: %d %v", r.StatusCode, m)
	}
	if memberRole(le.env, "budi@corp.example", "kopi-senja") != "" || countRows(le.env, "select 1 from rk_sessions s join rk_users u on u.id = s.user_id where u.email = 'budi@corp.example'") != 0 {
		t.Fatal("membership or sessions left after deprovisioning")
	}
	if st, _ := (&samlEnv{env: le.env}).me(first); st != 401 {
		t.Fatalf("old session after deprovisioning: %d", st)
	}
	audit := string(le.must(200, "GET", "/api/v1/system/audit?kind=member.remove", nil).Body)
	if !strings.Contains(audit, `"via":"ldap"`) || !strings.Contains(audit, "no group") {
		t.Fatalf("audit: %s", audit)
	}
	// back in a group: jit never re-adds an existing account (contract 0096 §3.4); once the owner adds them again,
	// the link they kept signs them in
	le.dir.Set("cn=gudang,"+ldaptest.Groups, "memberUid", "budi")
	if r, m := le.signIn("budi", "budi-pw", nil); r.StatusCode != 403 || ldapCode(m) != "no_membership" {
		t.Fatalf("return before being added: %d %v", r.StatusCode, m)
	}
	addMember(le.env, "budi@corp.example", "kopi-senja", "sales_manager")
	if r, m := le.signIn("budi", "budi-pw", nil); r.StatusCode != 200 || memberRole(le.env, "budi@corp.example", "kopi-senja") != "sales_rep" {
		t.Fatalf("return: %d %v", r.StatusCode, m)
	}
}

func TestLDAPLinkOwnerAndDisabledAccount(t *testing.T) {
	le := ldapSetup(t, map[string]any{"user_attr": "sAMAccountName", "attr_id": "objectGUID", "user_filter": "", "require_group": true,
		"role_map": []any{map[string]any{"group": "kasir", "role": "sales_rep"}}})
	le.dir.Set("cn=Ani Rahma,"+ldaptest.People, "userAccountControl", "512")
	// the owner links their account explicitly (with their password); the group gate never refuses an owner
	sess := jarSession(le.env)
	if r, m := le.post("/auth/ldap/kopi-senja/link", map[string]any{"username": "ani", "directory_password": "salah", "password": "rangka-demo"}, nil, sess); r.StatusCode != 401 {
		t.Fatalf("link with a wrong directory password: %d %v", r.StatusCode, m)
	}
	if r, m := le.post("/auth/ldap/kopi-senja/link", map[string]any{"username": "ani", "directory_password": "ani-pw"}, nil, sess); r.StatusCode != 403 || ldapCode(m) != "reauth_required" {
		t.Fatalf("owner without password: %d %v", r.StatusCode, m)
	}
	if r, m := le.post("/auth/ldap/kopi-senja/link", map[string]any{"username": "ani", "directory_password": "ani-pw", "password": "rangka-demo"}, nil, sess); r.StatusCode != 204 {
		t.Fatalf("owner link: %d %v", r.StatusCode, m)
	}
	issuer := sso.LDAPIssuer("kopi-senja", ldaptest.People)
	if dbOne(le.env, "select u.email from rk_identities i join rk_users u on u.id = i.user_id where i.issuer = $1 and i.subject = '01ff00109abcdef01122334455667788'", issuer) != "ceo@saga.co.id" {
		t.Fatal("owner link by objectGUID")
	}
	res, m := le.signIn("ani", "ani-pw", nil)
	if res.StatusCode != 200 || get(m, "user", "email") != "ceo@saga.co.id" || memberRole(le.env, "ceo@saga.co.id", "kopi-senja") != "owner" {
		t.Fatalf("owner sign-in through the directory: %d %v", res.StatusCode, m)
	}
	// an LDAP session cannot link (a provider vouched for it)
	if r, m := le.post("/auth/ldap/kopi-senja/link", map[string]any{"username": "ani", "directory_password": "ani-pw"}, nil, resCookie(res, auth.CookieName)); r.StatusCode != 403 || ldapCode(m) != "reauth_required" {
		t.Fatalf("link from an LDAP session: %d %v", r.StatusCode, m)
	}
	// a disabled directory account: refused like a wrong password; an owner is never removed
	le.dir.Set("cn=Ani Rahma,"+ldaptest.People, "userAccountControl", "514")
	if r, m := le.signIn("ani", "ani-pw", nil); r.StatusCode != 401 || ldapCode(m) != "bad_login" || memberRole(le.env, "ceo@saga.co.id", "kopi-senja") != "owner" {
		t.Fatalf("disabled owner: %d %v", r.StatusCode, m)
	}
	// a non-owner linked to a disabled account loses the membership
	rep := addMember(le.env, "rep@corp.example", "kopi-senja", "sales_rep")
	if _, err := le.s.DB.Query(context.Background(), "update rk_identities set user_id = $1 where issuer = $2", rep, issuer); err != nil {
		t.Fatal(err)
	}
	if r, m := le.signIn("ani", "ani-pw", nil); r.StatusCode != 401 || ldapCode(m) != "bad_login" {
		t.Fatalf("disabled member: %d %v", r.StatusCode, m)
	}
	if memberRole(le.env, "rep@corp.example", "kopi-senja") != "" {
		t.Fatal("a member linked to a disabled directory account kept the membership")
	}
	audit := string(le.must(200, "GET", "/api/v1/system/audit?kind=member.remove", nil).Body)
	if !strings.Contains(audit, "directory account disabled") {
		t.Fatalf("audit: %s", audit)
	}
}

func TestLDAPThrottleTwoFactorAllowlistRequired(t *testing.T) {
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	le := ldapSetup(t, nil)
	addMember(le.env, "sari@corp.example", "kopi-senja", "sales_rep")
	addMember(le.env, "budi@corp.example", "kopi-senja", "sales_rep")
	// the login throttle (contract 0099 §3): the pair waits after three failures, even for the right password
	from := http.Header{"X-Forwarded-For": {"198.51.100.9"}}
	for i := 0; i < 3; i++ {
		if r, m := le.signIn("sari", "salah", from); r.StatusCode != 401 {
			t.Fatalf("wrong %d: %d %v", i, r.StatusCode, m)
		}
	}
	binds := len(le.dir.Binds())
	if r, m := le.signIn("sari", "sari-pw", from); r.StatusCode != 429 || ldapCode(m) != "too_many_attempts" || r.Header.Get("Retry-After") == "" {
		t.Fatalf("throttled: %d %v", r.StatusCode, m)
	}
	if len(le.dir.Binds()) != binds {
		t.Fatal("a throttled try reached the directory")
	}
	// another address is not delayed by that pair
	if r, m := le.signIn("sari", "sari-pw", http.Header{"X-Forwarded-For": {"198.51.100.10"}}); r.StatusCode != 200 {
		t.Fatalf("other address: %d %v", r.StatusCode, m)
	}
	// a role that must use two-factor gets the second step, as after a password
	le.s.Auth.TwoFactorRoles = func() []string { return []string{"sales_rep"} }
	r, m := le.signIn("budi", "budi-pw", http.Header{"X-Forwarded-For": {"198.51.100.11"}})
	if r.StatusCode != 200 || get(m, "step") == nil || get(m, "user") != nil {
		t.Fatalf("second step: %d %v", r.StatusCode, m)
	}
	le.s.Auth.TwoFactorRoles = func() []string { return nil }
	// the organisation's IP allowlist applies
	le.must(200, "PUT", "/api/v1/ip-allowlist", map[string]any{"roles": map[string]any{"sales_rep": []any{"10.20.0.0/16"}}})
	if r, m := le.signIn("budi", "budi-pw", http.Header{"X-Forwarded-For": {"203.0.113.7"}}); r.StatusCode != 403 || ldapCode(m) != "ip_not_allowed" {
		t.Fatalf("allowlist: %d %v", r.StatusCode, m)
	}
	if r, _ := le.signIn("budi", "budi-pw", http.Header{"X-Forwarded-For": {"10.20.1.2"}}); r.StatusCode != 200 {
		t.Fatalf("office: %d", r.StatusCode)
	}
	le.must(200, "PUT", "/api/v1/ip-allowlist", map[string]any{"roles": map[string]any{}})
	// required: password sign-in of non-owners is refused and their password sessions end; the owner keeps it
	rep := newClient(le.env)
	rep.must(200, "POST", "/auth/login", map[string]any{"email": "sari@corp.example", "password": "kata-sandi-panjang"})
	le.must(200, "PUT", "/api/v1/sso/ldap", le.body(map[string]any{"required": true}))
	if r := rep.do("GET", "/auth/me", nil); r.Status != 401 {
		t.Fatalf("password session after required: %d", r.Status)
	}
	if r := rep.do("POST", "/auth/login", map[string]any{"email": "sari@corp.example", "password": "kata-sandi-panjang"}); r.Status != 403 || get(r.JSON, "error", "code") != "password_disabled" {
		t.Fatalf("password sign-in when required: %d %s", r.Status, r.Body)
	}
	newClient(le.env).must(200, "POST", "/auth/login", map[string]any{"email": "ceo@saga.co.id", "password": "rangka-demo"})
	if r, _ := le.signIn("sari", "sari-pw", http.Header{"X-Forwarded-For": {"198.51.100.12"}}); r.StatusCode != 200 {
		t.Fatalf("directory sign-in when required: %d", r.StatusCode)
	}
}

// Contract 0153 §5 for SAML: require_group refuses and deprovisions, never an owner.
func TestSAMLRequireGroup(t *testing.T) {
	se := samlSetup(t, map[string]any{"require_group": true, "role_map": []any{map[string]any{"group": "kasir", "role": "sales_rep"}}})
	addMember(se.env, "sari@corp.example", "kopi-senja", "sales_manager")
	res := se.signIn("sari@corp.example", map[string][]string{"groups": {"kasir"}})
	if res.StatusCode != 303 || memberRole(se.env, "sari@corp.example", "kopi-senja") != "sales_rep" {
		t.Fatalf("with group: %d %s", res.StatusCode, bodyOf(res))
	}
	wantRefused(t, "without group", se.signIn("sari@corp.example", map[string][]string{"groups": {"tamu"}}), 403, "sso_no_group")
	if memberRole(se.env, "sari@corp.example", "kopi-senja") != "" {
		t.Fatal("membership kept without a group")
	}
	audit := string(se.must(200, "GET", "/api/v1/system/audit?kind=member.remove", nil).Body)
	if !strings.Contains(audit, `"via":"saml"`) {
		t.Fatalf("audit: %s", audit)
	}
	// an unlinked person without a group is refused and not removed
	addMember(se.env, "dewi@corp.example", "kopi-senja", "sales_rep")
	wantRefused(t, "unlinked without group", se.signIn("dewi@corp.example", nil), 403, "sso_no_group")
	if memberRole(se.env, "dewi@corp.example", "kopi-senja") != "sales_rep" {
		t.Fatal("an unlinked member was removed")
	}
	// the settings refuse the gate without groups to read
	if r := se.do("PUT", "/api/v1/sso", map[string]any{"enabled": true, "idp_entity_id": ssoEntity, "idp_sso_url": se.idp.SSOURL,
		"idp_certs": []any{se.idp.CertPEM}, "require_group": true}); r.Status != 422 || get(r.JSON, "error", "field") != "require_group" {
		t.Fatalf("gate without groups: %d %s", r.Status, r.Body)
	}
	// the certificate view
	v := se.must(200, "GET", "/api/v1/sso", nil)
	if info, _ := v.JSON["idp_cert_info"].([]any); len(info) != 1 || get(info[0], "expired") != false || len(get(info[0], "sha256").(string)) != 64 {
		t.Fatalf("idp_cert_info: %s", v.Body)
	}
}
