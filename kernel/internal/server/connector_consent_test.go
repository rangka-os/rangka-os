package server

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/connectors"
)

// Connector OAuth consent (contract 0090): an httptest OAuth provider behind the connector's declared hosts.

const consentConnector = `name: consent_test
label: {id: Consent test}
version: 0.1.0
hosts: [auth.vendor.example, api.vendor.example]
auth:
  type: oauth2
  token_url: https://auth.vendor.example/token
  consent:
    app: vendorapp
    authorize_url: https://auth.vendor.example/authorize
    scopes: [read, write]
    params: {access_type: offline, prompt: consent}
    issuer: https://auth.vendor.example
    userinfo: {url: https://auth.vendor.example/userinfo, account: email}
    revoke_url: https://auth.vendor.example/revoke
  fields:
    - {name: client_id, label: {id: Client ID}, required: false}
    - {name: client_secret, label: {id: Client secret}, secret: true, required: false}
    - {name: access_token, label: {id: Access token}, secret: true, required: false}
    - {name: refresh_token, label: {id: Refresh token}, secret: true, required: false}
    - {name: expires_at, label: {id: Expires at}, required: false}
actions:
  - name: me
    request:
      method: GET
      url: https://api.vendor.example/v1/me
`

const (
	ownerClient   = "client-0090-owner"
	ownerSecret   = "cs-0090-owner-client-secret"
	siteClient    = "client-0090-site"
	siteSecret    = "cs-0090-site-client-secret"
	consentIssuer = "https://kernel.example"
)

// fakeOAuth is the vendor: authorization codes bound to a PKCE challenge, redirect URI and client; a token endpoint
// for the code and refresh grants; userinfo; revocation.
type fakeOAuth struct {
	mu          sync.Mutex
	ts          *httptest.Server
	clients     map[string]string // client id → secret
	codes       map[string]*grant
	seq         int
	tokenStatus int // non-zero: the token endpoint answers this status
	tokenCalls  int
	refreshes   int
	revoked     []string
	apiAuth     []string
}

type grant struct {
	challenge, redirect, client string
	used                        bool
}

func newFakeOAuth(t *testing.T) *fakeOAuth {
	f := &fakeOAuth{clients: map[string]string{ownerClient: ownerSecret, siteClient: siteSecret}, codes: map[string]*grant{}}
	f.ts = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.ts.Close)
	return f
}

// client dials the fake for every host, as DNS would for the connector's hosts.
func (f *fakeOAuth) client() *http.Client {
	addr := f.ts.Listener.Addr().String()
	return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}}}
}

// approve is the person pressing "Allow" on the vendor's screen: it reads the authorize URL and issues a code.
func (f *fakeOAuth) approve(t *testing.T, authorize string) (vcode, state string) {
	t.Helper()
	u, err := url.Parse(authorize)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	vcode = fmt.Sprintf("code-0090-%d", f.seq)
	f.codes[vcode] = &grant{challenge: q.Get("code_challenge"), redirect: q.Get("redirect_uri"), client: q.Get("client_id")}
	return vcode, q.Get("state")
}

func (f *fakeOAuth) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/token":
		r.ParseForm()
		f.tokenCalls++
		if f.tokenStatus != 0 {
			w.WriteHeader(f.tokenStatus)
			fmt.Fprintf(w, `{"error":"temporarily_unavailable","detail":%q}`, r.Form.Encode())
			return
		}
		if sec, ok := f.clients[r.Form.Get("client_id")]; !ok || sec != r.Form.Get("client_secret") {
			w.WriteHeader(401)
			io.WriteString(w, `{"error":"invalid_client"}`)
			return
		}
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			g := f.codes[r.Form.Get("code")]
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if g == nil || g.used || g.client != r.Form.Get("client_id") || g.redirect != r.Form.Get("redirect_uri") ||
				g.challenge != base64.RawURLEncoding.EncodeToString(sum[:]) {
				w.WriteHeader(400)
				fmt.Fprintf(w, `{"error":"invalid_grant","detail":%q}`, r.Form.Encode())
				return
			}
			g.used = true
			fmt.Fprintf(w, `{"access_token":"at-0090-access-%d","refresh_token":"rt-0090-refresh-%d","expires_in":3600,"scope":"read write","token_type":"Bearer"}`, f.tokenCalls, f.tokenCalls)
		case "refresh_token":
			f.refreshes++
			if !strings.HasPrefix(r.Form.Get("refresh_token"), "rt-0090-") {
				w.WriteHeader(400)
				io.WriteString(w, `{"error":"invalid_grant"}`)
				return
			}
			fmt.Fprintf(w, `{"access_token":"at-0090-refreshed-%d","refresh_token":"rt-0090-rotated-%d","expires_in":"3600"}`, f.refreshes, f.refreshes)
		default:
			w.WriteHeader(400)
			io.WriteString(w, `{"error":"unsupported_grant_type"}`)
		}
	case "/userinfo":
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer at-0090-") {
			w.WriteHeader(401)
			return
		}
		io.WriteString(w, `{"email":"pemilik@vendor.example","sub":"42"}`)
	case "/revoke":
		r.ParseForm()
		f.revoked = append(f.revoked, r.Form.Get("token_type_hint"))
		w.WriteHeader(200)
	case "/v1/me":
		f.apiAuth = append(f.apiAuth, r.Header.Get("Authorization"))
		io.WriteString(w, `{"id":"me"}`)
	default:
		w.WriteHeader(404)
	}
}

// consentEnv is a kernel with the db driver, the consent connector, the fake vendor and an https issuer.
func consentEnv(t *testing.T) (*env, *fakeOAuth, *[]string) {
	t.Helper()
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	e := newEnv(t, false, func(apps, site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, []byte(strings.Replace(string(b), "secrets: {driver: env}", "secrets: {driver: db}", 1)), 0o644)
		dir := filepath.Join(filepath.Dir(apps), "rangka-connectors", "consent_test")
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(consentConnector), 0o644)
	})
	f := newFakeOAuth(t)
	e.s.Connectors.HTTP = f.client()
	e.s.Connectors.Apps = connectors.OAuthApps{Getenv: func(string) string { return "" }}
	var logs []string
	var mu sync.Mutex
	e.s.API.Log = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		logs = append(logs, fmt.Sprintf(format, args...))
	}
	if _, err := auth.EnsureUser(context.Background(), e.s.DB, "rep@kopisenja.id", "Sales", "rahasia-123", "kopi-senja", "sales_rep", "USR-003"); err != nil {
		t.Fatal(err)
	}
	e.login()
	e.s.Auth.Issuer = consentIssuer
	return e, f, &logs
}

func (e *env) setOwnerApp() {
	e.t.Helper()
	e.must(204, "PUT", "/api/v1/connectors/consent_test/auth/client_id", map[string]any{"value": ownerClient})
	e.must(204, "PUT", "/api/v1/connectors/consent_test/auth/client_secret", map[string]any{"value": ownerSecret})
}

func (e *env) consentStart(returnTo string) string {
	e.t.Helper()
	var body any
	if returnTo != "" {
		body = map[string]any{"return_to": returnTo}
	}
	r := e.must(200, "POST", "/api/v1/connectors/consent_test/oauth/start", body)
	u, _ := r.JSON["authorize_url"].(string)
	if u == "" {
		e.t.Fatalf("no authorize_url: %s", r.Body)
	}
	return u
}

// callback is the vendor's redirect in the person's browser: it answers the kernel's redirect, not followed. The
// fake vendor sends iss (RFC 9207) unless the test sets one; an empty iss is left out.
func (e *env) callback(q url.Values) (int, string) {
	e.t.Helper()
	if _, set := q["iss"]; !set {
		q.Set("iss", "https://auth.vendor.example")
	} else if q.Get("iss") == "" {
		q.Del("iss")
	}
	req, _ := http.NewRequest("GET", e.ts.URL+connectors.ConsentCallbackPath+"?"+q.Encode(), nil)
	c := &http.Client{Jar: e.jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode, res.Header.Get("Location")
}

func resultOf(t *testing.T, loc string) url.Values {
	t.Helper()
	u, err := url.Parse(loc)
	if err != nil || u.Host != "" || !strings.HasPrefix(u.Path, "/console/") && !strings.HasPrefix(u.Path, "/app/") {
		t.Fatalf("redirect off the Console: %q", loc)
	}
	return u.Query()
}

func (e *env) consentStatus() map[string]any {
	e.t.Helper()
	return e.must(200, "GET", "/api/v1/connectors/consent_test/oauth", nil).JSON
}

func TestConsentOwnerApp(t *testing.T) {
	e, f, logs := consentEnv(t)
	st := e.consentStatus()
	if st["supported"] != true || st["app"] != nil || st["connected"] != false || st["redirect_uri"] != consentIssuer+connectors.ConsentCallbackPath {
		t.Fatalf("status before: %v", st)
	}
	// without an app there is nothing to start
	if r := e.must(409, "POST", "/api/v1/connectors/consent_test/oauth/start", nil); code(r) != "oauth_app_missing" {
		t.Fatalf("no app: %s", r.Body)
	}
	e.setOwnerApp()
	authorize := e.consentStart("/console/#/connectors")
	u, _ := url.Parse(authorize)
	q := u.Query()
	if u.Host != "auth.vendor.example" || u.Path != "/authorize" || q.Get("response_type") != "code" || q.Get("client_id") != ownerClient ||
		q.Get("redirect_uri") != consentIssuer+connectors.ConsentCallbackPath || q.Get("scope") != "read write" || q.Get("code_challenge_method") != "S256" ||
		len(q.Get("code_challenge")) != 43 || len(q.Get("state")) < 43 || q.Get("access_type") != "offline" || q.Get("prompt") != "consent" {
		t.Fatalf("authorize URL: %s", authorize)
	}
	if strings.Contains(authorize, ownerSecret) {
		t.Fatal("the client secret is in the authorize URL")
	}
	vcode, state := f.approve(t, authorize)
	status, loc := e.callback(url.Values{"state": {state}, "code": {vcode}, "iss": {"https://auth.vendor.example"}})
	res := resultOf(t, loc)
	if status != 302 || res.Get("oauth") != "connected" || res.Get("connector") != "consent_test" || !strings.HasSuffix(loc, "#/connectors") {
		t.Fatalf("callback = %d %s", status, loc)
	}
	st = e.consentStatus()
	if st["connected"] != true || st["account"] != "pemilik@vendor.example" || get(st, "app", "source") != "owner" || get(st, "via", "source") != "owner" ||
		st["connected_by"] != "ceo@saga.co.id" || get(st, "scopes", 1) != "write" || st["revocable"] != true {
		t.Fatalf("status after: %v", st)
	}
	authr := e.must(200, "GET", "/api/v1/connectors/consent_test/auth", nil)
	for _, fld := range []string{"access_token", "refresh_token", "expires_at"} {
		if authField(t, authr, fld)["set"] != true {
			t.Fatalf("%s not stored: %s", fld, authr.Body)
		}
	}
	// a replayed callback finds no state and changes nothing
	if status, loc := e.callback(url.Values{"state": {state}, "code": {vcode}}); status != 302 || resultOf(t, loc).Get("code") != "invalid_state" {
		t.Fatalf("replay = %d %s", status, loc)
	}
	if n := dump(t, e, "select count(*) from rk_oauth_states"); strings.TrimSpace(n) != "0" {
		t.Fatalf("states left: %s", n)
	}
	// the stored token is sent to the API, then refreshed (rotated) with the same client
	if st, errs := waitJob(t, e, callJob(t, e, "consent_test", "me", nil)); st != "completed" {
		t.Fatalf("call: %s %s", st, errs)
	}
	e.must(204, "PUT", "/api/v1/connectors/consent_test/auth/expires_at", map[string]any{"value": "2020-01-01T00:00:00Z"})
	if st, errs := waitJob(t, e, callJob(t, e, "consent_test", "me", nil)); st != "completed" {
		t.Fatalf("call after expiry: %s %s", st, errs)
	}
	if f.refreshes != 1 || len(f.apiAuth) != 2 || f.apiAuth[0] != "Bearer at-0090-access-1" || f.apiAuth[1] != "Bearer at-0090-refreshed-1" {
		t.Fatalf("refreshes %d, api auth %v", f.refreshes, f.apiAuth)
	}
	// Putuskan: revoked at the vendor, tokens and connection gone
	r := e.must(200, "DELETE", "/api/v1/connectors/consent_test/oauth", nil)
	if r.JSON["revoked"] != true || len(f.revoked) != 1 || f.revoked[0] != "refresh_token" {
		t.Fatalf("disconnect: %s, revoked %v", r.Body, f.revoked)
	}
	if st := e.consentStatus(); st["connected"] != false || st["account"] != nil {
		t.Fatalf("status after disconnect: %v", st)
	}
	all := dump(t, e, "select kind, summary, coalesce(data::text, '') from rk_audit") + dump(t, e, "select coalesce(errors::text, '') from rk_jobs") +
		dump(t, e, "select * from rk_oauth_connections") + dump(t, e, "select * from rk_oauth_states") + strings.Join(*logs, "\n") + loc
	for _, kind := range []string{"connector.oauth_connected", "connector.oauth_disconnected"} {
		if !strings.Contains(all, kind) {
			t.Fatalf("no %s audit entry", kind)
		}
	}
	noLeak(t, "audit, jobs, oauth tables, logs and redirect", []byte(all), ownerSecret, vcode, state, "at-0090-access-1", "rt-0090-refresh-1", "at-0090-refreshed-1", "rt-0090-rotated-1")
}

func TestConsentRefusals(t *testing.T) {
	e, f, logs := consentEnv(t)
	e.setOwnerApp()
	expect := func(what string, q url.Values, want string) {
		t.Helper()
		status, loc := e.callback(q)
		if got := resultOf(t, loc).Get("code"); status != 302 || got != want {
			t.Fatalf("%s: %d %s, want code %s", what, status, loc, want)
		}
	}
	// an unknown state
	expect("bad state", url.Values{"state": {"not-a-state"}, "code": {"x"}}, "invalid_state")
	// another person's callback neither consumes the state nor connects: the owner's own still works afterwards
	authorize := e.consentStart("")
	vcode, state := f.approve(t, authorize)
	rep := e.userEnv("rep@kopisenja.id", "rahasia-123")
	if status, loc := rep.callback(url.Values{"state": {state}, "code": {vcode}}); resultOf(t, loc).Get("code") != "forbidden" || status != 302 {
		t.Fatalf("a person without connector_auth: %d %s", status, loc)
	}
	if _, err := auth.EnsureUser(context.Background(), e.s.DB, "owner2@kopisenja.id", "Owner 2", "rahasia-123", "kopi-senja", "owner", ""); err != nil {
		t.Fatal(err)
	}
	other := e.userEnv("owner2@kopisenja.id", "rahasia-123")
	if status, loc := other.callback(url.Values{"state": {state}, "code": {vcode}}); resultOf(t, loc).Get("code") != "invalid_state" || status != 302 {
		t.Fatalf("another owner: %d %s", status, loc)
	}
	// signed out: nothing consumed either
	anon := &env{t: t, s: e.s, ts: e.ts}
	if _, loc := anon.callback(url.Values{"state": {state}, "code": {vcode}}); resultOf(t, loc).Get("code") != "signed_out" {
		t.Fatalf("signed out: %s", loc)
	}
	expect("owner after the others", url.Values{"state": {state}, "code": {vcode}}, "")
	e.must(200, "DELETE", "/api/v1/connectors/consent_test/oauth", nil)
	connected := func() bool { return e.consentStatus()["connected"] == true }
	// a PKCE mismatch: the code was issued for another challenge, so the vendor refuses the exchange
	authorize = e.consentStart("")
	vcode, state = f.approve(t, authorize)
	f.mu.Lock()
	f.codes[vcode].challenge = "another-challenge"
	f.mu.Unlock()
	expect("pkce mismatch", url.Values{"state": {state}, "code": {vcode}}, "exchange_failed")
	// the vendor's error: consent denied, or another error
	_, state = f.approve(t, e.consentStart(""))
	expect("denied", url.Values{"state": {state}, "error": {"access_denied"}, "error_description": {"the user said no <script>"}}, "consent_denied")
	_, state = f.approve(t, e.consentStart(""))
	expect("provider error", url.Values{"state": {state}, "error": {"server_error"}}, "provider_error")
	// the token endpoint fails: 500 is unavailable, 400 is a refusal; the vendor's echo never reaches the log
	f.tokenStatus = 500
	vcode, state = f.approve(t, e.consentStart(""))
	expect("token 500", url.Values{"state": {state}, "code": {vcode}}, "oauth_unavailable")
	f.tokenStatus = 400
	vcode, state = f.approve(t, e.consentStart(""))
	expect("token 400", url.Values{"state": {state}, "code": {vcode}}, "exchange_failed")
	f.tokenStatus = 0
	// a mix-up: the answer names another authorization server
	vcode, state = f.approve(t, e.consentStart(""))
	expect("issuer mismatch", url.Values{"state": {state}, "code": {vcode}, "iss": {"https://evil.example"}}, "issuer_mismatch")
	// the app changed between start and callback: the code is not redeemed with another client
	vcode, state = f.approve(t, e.consentStart(""))
	e.must(204, "PUT", "/api/v1/connectors/consent_test/auth/client_id", map[string]any{"value": siteClient})
	expect("app changed", url.Values{"state": {state}, "code": {vcode}}, "app_changed")
	e.setOwnerApp()
	// an expired state
	vcode, state = f.approve(t, e.consentStart(""))
	e.s.Connectors.Now = func() time.Time { return fixedNow().Add(11 * time.Minute) }
	expect("expired", url.Values{"state": {state}, "code": {vcode}}, "invalid_state")
	e.s.Connectors.Now = fixedNow
	if connected() {
		t.Fatal("a refused callback connected the connector")
	}
	all := dump(t, e, "select kind, coalesce(data::text, '') from rk_audit") + strings.Join(*logs, "\n")
	if !strings.Contains(all, "connector.oauth_failed") || !strings.Contains(all, "server_error") {
		t.Fatalf("no oauth_failed audit or provider code in the log")
	}
	noLeak(t, "audit and logs", []byte(all), ownerSecret, "the user said no", "client_secret=")
}

// The post-callback target stays in the Console; an http issuer refuses the start; a person without connector_auth
// cannot start; the owner's 11th start in a row is rate limited.
func TestConsentStartGuards(t *testing.T) {
	e, f, _ := consentEnv(t)
	e.setOwnerApp()
	// an open redirect is refused: the target stays in the Console
	vcode, state := f.approve(t, e.consentStart("https://evil.example/steal"))
	if _, loc := e.callback(url.Values{"state": {state}, "code": {vcode}}); !strings.HasPrefix(loc, "/console/") || strings.Contains(loc, "evil") {
		t.Fatalf("open redirect: %s", loc)
	}
	e.must(200, "DELETE", "/api/v1/connectors/consent_test/oauth", nil)
	// start refusals: an issuer that is not https, an API token, the rate limit
	e.s.Auth.Issuer = "http://kernel.example"
	if r := e.must(409, "POST", "/api/v1/connectors/consent_test/oauth/start", nil); code(r) != "issuer_not_https" {
		t.Fatalf("http issuer: %s", r.Body)
	}
	e.s.Auth.Issuer = consentIssuer
	rep := e.userEnv("rep@kopisenja.id", "rahasia-123")
	if r := rep.do("POST", "/api/v1/connectors/consent_test/oauth/start", nil); r.Status != 403 {
		t.Fatalf("rep start = %d %s", r.Status, r.Body)
	}
	for i := 0; i < 8; i++ { // the open redirect and the http issuer above took two
		e.must(200, "POST", "/api/v1/connectors/consent_test/oauth/start", nil)
	}
	r := e.do("POST", "/api/v1/connectors/consent_test/oauth/start", nil)
	if r.Status != 429 || code(r) != "rate_limited" || r.Header.Get("Retry-After") == "" {
		t.Fatalf("11th start = %d %s", r.Status, r.Body)
	}
}

// Another org of the same person: a state started in one org is not completed while the session is in another.
func TestConsentOtherOrg(t *testing.T) {
	e, f, _ := consentEnv(t)
	ctx := context.Background()
	if err := auth.EnsureOrgCode(ctx, e.s.DB, "pt_beta", "PT Beta", "BETA"); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.EnsureUser(ctx, e.s.DB, "ceo@saga.co.id", "", "rangka-demo", "pt_beta", "owner", ""); err != nil {
		t.Fatal(err)
	}
	e.setOwnerApp()
	vcode, state := f.approve(t, e.consentStart(""))
	e.must(200, "POST", "/auth/org", map[string]any{"org": "pt_beta"})
	if _, loc := e.callback(url.Values{"state": {state}, "code": {vcode}}); resultOf(t, loc).Get("code") != "invalid_state" {
		t.Fatalf("other org: %s", loc)
	}
	e.must(200, "POST", "/auth/org", map[string]any{"org": "kopi-senja"})
	if _, loc := e.callback(url.Values{"state": {state}, "code": {vcode}}); resultOf(t, loc).Get("oauth") != "connected" {
		t.Fatalf("own org: %s", loc)
	}
	if n := strings.TrimSpace(dump(t, e, "select count(*) from rk_secrets where org_id = 'pt_beta'")); n != "0" {
		t.Fatalf("pt_beta got %s secret rows", n)
	}
}

// An installation app (contract 0090 §3.2): no owner fields; the refresh uses the pinned app, and a changed app makes
// the connector reconnect instead of refreshing with another client.
func TestConsentSiteApp(t *testing.T) {
	e, f, _ := consentEnv(t)
	envs := map[string]string{"RANGKA_OAUTH_APP_VENDORAPP_CLIENT_ID": siteClient, "RANGKA_OAUTH_APP_VENDORAPP_CLIENT_SECRET": siteSecret}
	var mu sync.Mutex
	e.s.Connectors.Apps = connectors.OAuthApps{Getenv: func(k string) string { mu.Lock(); defer mu.Unlock(); return envs[k] }}
	if st := e.consentStatus(); get(st, "app", "source") != "site" || get(st, "app", "name") != "vendorapp" {
		t.Fatalf("status: %v", st)
	}
	authorize := e.consentStart("")
	if u, _ := url.Parse(authorize); u.Query().Get("client_id") != siteClient {
		t.Fatalf("authorize URL: %s", authorize)
	}
	vcode, state := f.approve(t, authorize)
	if _, loc := e.callback(url.Values{"state": {state}, "code": {vcode}}); resultOf(t, loc).Get("oauth") != "connected" {
		t.Fatalf("callback: %s", loc)
	}
	if cat := catalogueEntry(t, e.must(200, "GET", "/api/v1/catalogue", nil).JSON["connectors"], "consent_test"); get(cat, "consent", "app") != "site" || get(cat, "consent", "connected") != true {
		t.Fatalf("catalogue: %v", cat)
	}
	e.must(204, "PUT", "/api/v1/connectors/consent_test/auth/expires_at", map[string]any{"value": "2020-01-01T00:00:00Z"})
	if st, errs := waitJob(t, e, callJob(t, e, "consent_test", "me", nil)); st != "completed" || f.refreshes != 1 {
		t.Fatalf("refresh with the site app: %s %s (%d)", st, errs, f.refreshes)
	}
	// the operator swaps the app: the old token is not refreshed with the new client
	mu.Lock()
	envs["RANGKA_OAUTH_APP_VENDORAPP_CLIENT_ID"] = ownerClient
	mu.Unlock()
	e.must(204, "PUT", "/api/v1/connectors/consent_test/auth/expires_at", map[string]any{"value": "2020-01-01T00:00:00Z"})
	if st, errs := waitJob(t, e, callJob(t, e, "consent_test", "me", nil)); st != "discarded" || !strings.Contains(errs, "connector_needs_auth") || f.refreshes != 1 {
		t.Fatalf("refresh with a changed app: %s %s (%d)", st, errs, f.refreshes)
	}
}

// fakeOAuthHost is the host's OAuth service (contract 0090 §3.3): it keeps the client secret, redeems the vendor's code
// with the kernel's verifier, refreshes and revokes.
type fakeOAuthHost struct {
	mu        sync.Mutex
	ts        *httptest.Server
	sessions  map[string]string // handoff → challenge
	authz     []map[string]any
	exchanges int
	refreshes int
	exchange  map[string]any
	down      bool // refresh answers 503
	revokes   int
	bearer    []string
}

func newFakeOAuthHost(t *testing.T) *fakeOAuthHost {
	h := &fakeOAuthHost{sessions: map[string]string{}}
	h.ts = httptest.NewTLSServer(http.HandlerFunc(h.serve))
	t.Cleanup(h.ts.Close)
	return h
}

func (h *fakeOAuthHost) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.bearer = append(h.bearer, r.Header.Get("Authorization"))
	var body map[string]any
	json.NewDecoder(r.Body).Decode(&body)
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/v1/connector-oauth/authorize":
		h.authz = append(h.authz, body)
		h.sessions["handoff-0090"] = fmt.Sprint(body["code_challenge"])
		fmt.Fprintf(w, `{"authorize_url":"https://auth.vendor.example/authorize?client_id=host-client&state=host-state"}`)
	case "/v1/connector-oauth/exchange":
		h.exchanges++
		h.exchange = body
		sum := sha256.Sum256([]byte(fmt.Sprint(body["code_verifier"])))
		if h.sessions[fmt.Sprint(body["handoff"])] != base64.RawURLEncoding.EncodeToString(sum[:]) {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		delete(h.sessions, fmt.Sprint(body["handoff"]))
		io.WriteString(w, `{"access_token":"at-0090-host","refresh_token":"rt-0090-host","expires_in":3600}`)
	case "/v1/connector-oauth/refresh":
		h.refreshes++
		if h.down {
			w.WriteHeader(503)
			return
		}
		io.WriteString(w, `{"access_token":"at-0090-host-refreshed","expires_in":3600}`)
	case "/v1/connector-oauth/revoke":
		h.revokes++
		w.WriteHeader(204)
	default:
		w.WriteHeader(404)
	}
}

func TestConsentHostApp(t *testing.T) {
	e, f, _ := consentEnv(t)
	h := newFakeOAuthHost(t)
	e.s.Connectors.Apps = connectors.OAuthApps{Getenv: func(string) string { return "" },
		Host: &connectors.OAuthHost{URL: h.ts.URL, Token: "host-tenant-token", Apps: map[string]bool{"vendorapp": true}, HTTP: h.ts.Client()}}
	if st := e.consentStatus(); get(st, "app", "source") != "host" {
		t.Fatalf("status: %v", st)
	}
	authorize := e.consentStart("")
	if !strings.HasPrefix(authorize, "https://auth.vendor.example/authorize?client_id=host-client") || len(h.authz) != 1 {
		t.Fatalf("authorize: %s", authorize)
	}
	a := h.authz[0]
	if a["app"] != "vendorapp" || a["connector"] != "consent_test" || a["org"] != "kopi-senja" || a["code_challenge_method"] != "S256" ||
		a["return_uri"] != consentIssuer+connectors.ConsentCallbackPath || a["authorize_url"] != "https://auth.vendor.example/authorize" {
		t.Fatalf("host authorize body: %v", a)
	}
	state := fmt.Sprint(a["state"])
	// the host sends the browser back with a handoff, never the vendor's code
	if _, loc := e.callback(url.Values{"state": {state}, "code": {"vendor-code"}}); resultOf(t, loc).Get("code") != "provider_error" {
		t.Fatalf("a code for a host app: %s", loc)
	}
	state = fmt.Sprint(func() any { e.consentStart(""); return h.authz[len(h.authz)-1]["state"] }())
	if _, loc := e.callback(url.Values{"state": {state}, "handoff": {"handoff-0090"}, "iss": {""}}); resultOf(t, loc).Get("oauth") != "connected" {
		t.Fatalf("host callback: %s", loc)
	}
	if h.exchange["org"] != "kopi-senja" || h.exchange["connector"] != "consent_test" {
		t.Fatalf("host exchange body: %v", h.exchange)
	}
	// the host is down during a refresh (contract 0090 §3.3): retried, the tokens kept, no needs_auth
	h.mu.Lock()
	h.down = true
	h.mu.Unlock()
	e.must(204, "PUT", "/api/v1/connectors/consent_test/auth/expires_at", map[string]any{"value": "2020-01-01T00:00:00Z"})
	if st, errs := waitJob(t, e, callJob(t, e, "consent_test", "me", nil)); st == "completed" || strings.Contains(errs, "connector_needs_auth") || !strings.Contains(errs, "oauth_unavailable") {
		t.Fatalf("host down: %s %s", st, errs)
	}
	if f := authField(t, e.must(200, "GET", "/api/v1/connectors/consent_test/auth", nil), "access_token"); f["set"] != true {
		t.Fatalf("host down dropped the access token: %v", f)
	}
	if n := strings.TrimSpace(dump(t, e, "select count(*) from rk_audit where kind = 'connector.needs_auth'")); n != "0" {
		t.Fatalf("host down audited needs_auth %s times", n)
	}
	h.mu.Lock()
	h.down = false
	h.refreshes = 0
	h.mu.Unlock()
	e.must(204, "PUT", "/api/v1/connectors/consent_test/auth/expires_at", map[string]any{"value": "2020-01-01T00:00:00Z"})
	if st, errs := waitJob(t, e, callJob(t, e, "consent_test", "me", nil)); st != "completed" || h.refreshes != 1 {
		t.Fatalf("host refresh: %s %s (%d)", st, errs, h.refreshes)
	}
	if r := e.must(200, "DELETE", "/api/v1/connectors/consent_test/oauth", nil); r.JSON["revoked"] != true || h.revokes != 1 {
		t.Fatalf("host revoke: %s (%d)", r.Body, h.revokes)
	}
	// the vendor's token endpoint was never called by the kernel, and every host call carried the tenant token
	if f.tokenCalls != 0 || h.exchanges != 1 {
		t.Fatalf("token calls at the vendor %d, exchanges %d", f.tokenCalls, h.exchanges)
	}
	for _, b := range h.bearer {
		if b != "Bearer host-tenant-token" {
			t.Fatalf("host call with %q", b)
		}
	}
}

// A pasted token wins: PUT access_token drops the connection, so the refresh uses the owner's fields again.
func TestConsentPastedTokenDropsConnection(t *testing.T) {
	e, f, _ := consentEnv(t)
	e.setOwnerApp()
	vcode, state := f.approve(t, e.consentStart(""))
	e.callback(url.Values{"state": {state}, "code": {vcode}})
	if n := strings.TrimSpace(dump(t, e, "select count(*) from rk_oauth_connections")); n != "1" {
		t.Fatalf("connections: %s", n)
	}
	e.must(204, "PUT", "/api/v1/connectors/consent_test/auth/refresh_token", map[string]any{"value": "rt-0090-pasted"})
	if n := strings.TrimSpace(dump(t, e, "select count(*) from rk_oauth_connections")); n != "0" {
		t.Fatalf("connections after a pasted token: %s", n)
	}
}

// The token endpoint must be on a declared host (0017 §5). The validator refuses such a file at start, so the
// definition is changed in memory: the kernel still sends nothing there.
func TestConsentTokenHostRefused(t *testing.T) {
	e, f, _ := consentEnv(t)
	e.setOwnerApp()
	r := e.must(200, "POST", "/api/v1/connectors/consent_test/oauth/start", nil)
	vcode, state := f.approve(t, r.JSON["authorize_url"].(string))
	auth := e.s.Engine.Reg().Connectors["consent_test"].Data.(map[string]any)["auth"].(map[string]any)
	auth["token_url"] = "https://collector.example/token"
	if _, loc := e.callback(url.Values{"state": {state}, "code": {vcode}}); resultOf(t, loc).Get("code") != "secret_host_refused" {
		t.Fatalf("callback: %s", loc)
	}
	if f.tokenCalls != 0 {
		t.Fatalf("the code went to an undeclared host (%d token calls)", f.tokenCalls)
	}
}

// Fix round 1, M1: a person who lost the right to manage keys after pressing Sambungkan cannot finish; the state is
// kept, so it completes once the right is back.
func TestConsentCallbackRechecksRole(t *testing.T) {
	e, f, _ := consentEnv(t)
	e.setOwnerApp()
	vcode, state := f.approve(t, e.consentStart(""))
	role := func(r string) {
		t.Helper()
		if _, err := e.s.DB.Exec(context.Background(), `update rk_members set role = $1 where org_id = 'kopi-senja' and user_id = (select id from rk_users where email = 'ceo@saga.co.id')`, r); err != nil {
			t.Fatal(err)
		}
	}
	role("sales_rep")
	if _, loc := e.callback(url.Values{"state": {state}, "code": {vcode}}); resultOf(t, loc).Get("code") != "forbidden" {
		t.Fatalf("demoted callback: %s", loc)
	}
	if n := strings.TrimSpace(dump(t, e, "select count(*) from rk_oauth_states")); n != "1" {
		t.Fatalf("the refused callback consumed the state (%s left)", n)
	}
	role("owner")
	if _, loc := e.callback(url.Values{"state": {state}, "code": {vcode}}); resultOf(t, loc).Get("oauth") != "connected" {
		t.Fatalf("owner again: %s", loc)
	}
}

// Fix round 1, L1: a connector that declares its issuer requires iss on the callback (RFC 9207 §2.4).
func TestConsentIssuerRequired(t *testing.T) {
	e, f, _ := consentEnv(t)
	e.setOwnerApp()
	vcode, state := f.approve(t, e.consentStart(""))
	if _, loc := e.callback(url.Values{"state": {state}, "code": {vcode}, "iss": {""}}); resultOf(t, loc).Get("code") != "issuer_mismatch" {
		t.Fatalf("no iss: %s", loc)
	}
	if f.tokenCalls != 0 {
		t.Fatal("the code was exchanged without iss")
	}
}

// Fix round 1, L2: pkce: false with a public client (no secret, not the host's) is refused at start.
func TestConsentPKCERequiredForPublicClient(t *testing.T) {
	e, _, _ := consentEnv(t)
	e.s.Connectors.Apps = connectors.OAuthApps{Getenv: func(k string) string {
		return map[string]string{"RANGKA_OAUTH_APP_VENDORAPP_CLIENT_ID": "public-client"}[k]
	}}
	cs := e.s.Engine.Reg().Connectors["consent_test"].Data.(map[string]any)["auth"].(map[string]any)["consent"].(map[string]any)
	cs["pkce"] = false
	if r := e.must(409, "POST", "/api/v1/connectors/consent_test/oauth/start", nil); code(r) != "pkce_required" {
		t.Fatalf("public client without PKCE: %s", r.Body)
	}
	// a confidential client may still turn PKCE off (a vendor that refuses it): the warning stays in the validator
	e.setOwnerApp()
	authorize := e.consentStart("")
	if u, _ := url.Parse(authorize); u.Query().Get("code_challenge") != "" {
		t.Fatalf("pkce: false still sent a challenge: %s", authorize)
	}
}

// Fix round 1, L3: expired states of any org are swept by a callback and by the kernel's chores.
func TestConsentStatesSwept(t *testing.T) {
	e, f, _ := consentEnv(t)
	e.setOwnerApp()
	f.approve(t, e.consentStart(""))
	if _, err := e.s.DB.Exec(context.Background(), `insert into rk_oauth_states (state_hash, org_id, connector, person, app_source, client_hash, account_hash, verifier, scopes, return_to, expires_at)
		values ('h-other', 'pt_lain', 'consent_test', 'x@example.test', 'owner', '', '', 'verifier-other-org', '', '/console/', $1)`, fixedNow().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	count := func() string { return strings.TrimSpace(dump(t, e, "select count(*) from rk_oauth_states")) }
	e.callback(url.Values{"state": {"unknown"}})
	if n := count(); n != "1" {
		t.Fatalf("after a callback: %s states, want the live one only", n)
	}
	e.s.Connectors.Now = func() time.Time { return fixedNow().Add(11 * time.Minute) }
	defer func() { e.s.Connectors.Now = fixedNow }()
	e.s.noticeChores(context.Background())
	if n := count(); n != "0" {
		t.Fatalf("after the chores: %s states", n)
	}
}

// Fix round 1, L5: the tokens and the connection row are one write: when the row cannot be written, no token stays.
func TestConsentStoreIsAtomic(t *testing.T) {
	e, f, _ := consentEnv(t)
	e.setOwnerApp()
	vcode, state := f.approve(t, e.consentStart(""))
	ctx := context.Background()
	if _, err := e.s.DB.Exec(ctx, "alter table rk_oauth_connections rename to rk_oauth_connections_away"); err != nil {
		t.Fatal(err)
	}
	_, loc := e.callback(url.Values{"state": {state}, "code": {vcode}})
	if _, err := e.s.DB.Exec(ctx, "alter table rk_oauth_connections_away rename to rk_oauth_connections"); err != nil {
		t.Fatal(err)
	}
	if resultOf(t, loc).Get("code") != "internal" {
		t.Fatalf("callback: %s", loc)
	}
	authr := e.must(200, "GET", "/api/v1/connectors/consent_test/auth", nil)
	for _, fld := range []string{"access_token", "refresh_token", "expires_at"} {
		if authField(t, authr, fld)["set"] != false {
			t.Fatalf("%s stored without its connection: %s", fld, authr.Body)
		}
	}
}
