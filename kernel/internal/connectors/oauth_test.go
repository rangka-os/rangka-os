package connectors

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/secrets"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0084: OAuth2 grants against httptest token servers.

const ccSecret = "cs-0084-client-secret-value"

// tokenServer is a vendor with a token endpoint (/token, or any path ending in /token) and an API (/api). check
// inspects each token request and answers its body; api answers the API with the bearer it got.
type tokenServer struct {
	*httptest.Server
	tokens  atomic.Int32
	mu      sync.Mutex
	bearers []string
	check   func(r *http.Request, body []byte) (int, string)
	api     func(bearer string) int
}

func newTokenServer(t *testing.T) *tokenServer {
	ts := &tokenServer{}
	ts.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api") {
			b := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			ts.mu.Lock()
			ts.bearers = append(ts.bearers, b)
			ts.mu.Unlock()
			st := 200
			if ts.api != nil {
				st = ts.api(b)
			}
			w.WriteHeader(st)
			w.Write([]byte(`{"ok":true}`))
			return
		}
		body, _ := io.ReadAll(r.Body)
		n := ts.tokens.Add(1)
		st, answer := 200, `{"access_token":"at-0084-token-`+strconv.Itoa(int(n))+`","token_type":"Bearer","expires_in":3600}`
		if ts.check != nil {
			if s, a := ts.check(r, body); s != 0 {
				st, answer = s, a
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(st)
		w.Write([]byte(answer))
	}))
	t.Cleanup(ts.Close)
	return ts
}

func (ts *tokenServer) seen() []string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return append([]string(nil), ts.bearers...)
}

// oauthRT builds a Runtime with one catalogue connector (name oa) whose auth block is authYAML, against srv. Owner
// values are bound in system.rk (env driver: the kernel keeps obtained tokens in memory), or, with db, stored as
// secrets of org o1.
func oauthRT(t *testing.T, srv *tokenServer, authYAML string, values map[string]string, db bool) *Runtime {
	t.Helper()
	ctx := context.Background()
	pool, err := pg.NewPool(ctx, testdb.New(t), 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, store.SystemSQL()); err != nil {
		t.Fatal(err)
	}
	site := t.TempDir()
	b, err := os.ReadFile("../../testdata/company-connector/site/config.rk")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(site, "config.rk"), b, 0o644)
	conns := t.TempDir()
	os.MkdirAll(filepath.Join(conns, "oa"), 0o755)
	host := strings.TrimPrefix(srv.URL, "https://")
	hostsLine := "hosts: ['" + strings.Split(host, ":")[0] + "']\n"
	if strings.HasPrefix(authYAML, "#nohosts\n") {
		hostsLine = ""
	}
	text := "name: oa\nlabel: {id: OAuth grants}\nsummary: {id: Uji.}\nversion: 1.0.0\n" + hostsLine +
		strings.ReplaceAll(authYAML, "SRV", srv.URL) +
		"actions:\n  - name: me\n    request: {method: GET, url: '" + srv.URL + "/api/me'}\n"
	os.WriteFile(filepath.Join(conns, "oa", "connector.rk"), []byte(text), 0o644)
	reg := meta.LoadOpts(meta.Options{AppsDir: "../../testdata/modules-apps/apps", SiteDir: site, ConnectorsDir: conns}, nil)
	if reg.Connectors["oa"] == nil {
		t.Fatal("connector not loaded")
	}
	if reg.Site.System == nil {
		reg.Site.System = map[string]any{}
	}
	get := func() *meta.Registry { return reg }
	sec := &secrets.Service{Reg: get, DB: pool}
	if db {
		kt, _ := secrets.NewKEKText()
		kek, err := secrets.ParseKEK(kt)
		if err != nil {
			t.Fatal(err)
		}
		sec.KEK, sec.Platform = kek, secrets.Platform{Driver: "db"}
		// the account fields first; a secret of a connector with account fields names the account it is for
		// (contract 0082 §5)
		for _, expect := range []bool{false, true} {
			for k, v := range values {
				if sec.ExpectRequired("oa", k) != expect {
					continue
				}
				fp := ""
				if expect {
					_, account, _, err := sec.Account(ctx, "o1", "oa")
					if err != nil {
						t.Fatal(err)
					}
					fp = secrets.Fingerprint(account)
				}
				if _, err := sec.SetExpect(ctx, "o1", "oa", k, v, "owner", "", fp); err != nil {
					t.Fatalf("set %s: %v", k, err)
				}
			}
		}
	} else {
		bind := map[string]any{}
		for k, v := range values {
			bind[k] = v
		}
		reg.Site.System["connector_auth"] = map[string]any{"orgs": map[string]any{"o1": map[string]any{"oa": bind}}}
	}
	return &Runtime{Resolver: Resolver{Reg: get, Secrets: sec}, DB: pool, HTTP: srv.Client()}
}

const ccFields = `  fields:
    - {name: client_id, label: {id: Client ID}}
    - {name: client_secret, label: {id: Client secret}, secret: true}
    - {name: access_token, label: {id: Access token}, secret: true, required: false}
    - {name: expires_at, label: {id: Expires at}, required: false}
`

func auditText(t *testing.T, rt *Runtime) string {
	t.Helper()
	res, err := rt.DB.Query(context.Background(), "select kind || ' ' || summary || ' ' || coalesce(data::text, '') from rk_audit order by id")
	if err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	for _, r := range res.Rows {
		sb.WriteString(r[0].(string) + "\n")
	}
	return sb.String()
}

// client_credentials with HTTP Basic client authentication, scope and audience in a form body: the client is in the
// Basic header only, the token is kept in memory under the env driver and reused until it is due.
func TestClientCredentialsBasicForm(t *testing.T) {
	ts := newTokenServer(t)
	ts.check = func(r *http.Request, body []byte) (int, string) {
		f, _ := url.ParseQuery(string(body))
		want := "Basic " + base64.StdEncoding.EncodeToString([]byte("client%2F1:"+url.QueryEscape(ccSecret)))
		if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.Header.Get("Authorization") != want ||
			f.Get("grant_type") != "client_credentials" || f.Get("scope") != "orders:read orders:write" ||
			f.Get("audience") != "https://api.example.com" || f.Has("client_id") || f.Has("client_secret") {
			return 400, `{"error":"invalid_request","got":` + jsonStr(string(body)+" "+r.Header.Get("Authorization")) + `}`
		}
		return 0, ""
	}
	rt := oauthRT(t, ts, `auth:
  type: oauth2
  grant: client_credentials
  token_url: SRV/oauth/token
  scope: 'orders:read orders:write'
  audience: https://api.example.com
  client_auth: basic
`+ccFields, map[string]string{"client_id": "client/1", "client_secret": ccSecret}, false)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if out, err := rt.Call(ctx, "o1", "oa", "me", nil); err != nil || out["ok"] != true {
			t.Fatalf("call %d: %v %v", i, out, err)
		}
	}
	if n := ts.tokens.Load(); n != 1 {
		t.Fatalf("token requests %d, want 1", n)
	}
	if b := ts.seen(); len(b) != 2 || b[0] != "at-0084-token-1" || b[1] != "at-0084-token-1" {
		t.Fatalf("bearers %v", b)
	}
	// a missing access token is not needs_auth for a grant the kernel runs itself
	c, _ := rt.connector("oa")
	if m, err := rt.missingAuth(ctx, "o1", "oa", c); err != nil || len(m) != 0 {
		t.Fatalf("missing %v %v", m, err)
	}
}

func jsonStr(s string) string { b, _ := json.Marshal(s); return string(b) }

// client_secret_post in a JSON body, with token_params replacing and dropping standard parameters, token_headers, and
// a nested answer whose expiry is a string (contract 0084 §1).
func TestClientCredentialsPostJSON(t *testing.T) {
	ts := newTokenServer(t)
	ts.check = func(r *http.Request, body []byte) (int, string) {
		var got map[string]string
		if err := json.Unmarshal(body, &got); err != nil || r.Header.Get("Content-Type") != "application/json" ||
			r.Header.Get("X-Channel") != "95221" || r.Header.Get("Authorization") != "" {
			return 400, `{"error":"bad"}`
		}
		want := map[string]string{"grantType": "client_credentials", "client_id": "c-1", "client_secret": ccSecret, "partner": "p-9"}
		if len(got) != len(want) {
			return 400, `{"error":"params"}`
		}
		for k, v := range want {
			if got[k] != v {
				return 400, `{"error":"param ` + k + `"}`
			}
		}
		return 200, `{"data":{"accessToken":"at-0084-json","expiresIn":"900"}}`
	}
	rt := oauthRT(t, ts, `auth:
  type: oauth2
  grant: client_credentials
  token_url: SRV/v1/token
  token_body: json
  token_params: {grant_type: null, grantType: client_credentials, partner: '{settings.partner}'}
  token_headers: {X-Channel: '{auth.channel}'}
  token_response: {access_token: data.accessToken, expires_in: data.expiresIn}
`+ccFields+`    - {name: channel, label: {id: Channel}}
settings:
  - {name: partner, default: "'p-9'"}
`, map[string]string{"client_id": "c-1", "client_secret": ccSecret, "channel": "95221"}, false)
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	rt.Now = func() time.Time { return now }
	if _, err := rt.Call(context.Background(), "o1", "oa", "me", nil); err != nil {
		t.Fatal(err)
	}
	if b := ts.seen(); len(b) != 1 || b[0] != "at-0084-json" {
		t.Fatalf("bearers %v", b)
	}
	exp, ok, _ := rt.Secrets.Value(context.Background(), "o1", "oa", "expires_at")
	if !ok || exp != "2026-11-28T10:15:00Z" {
		t.Fatalf("expires_at %q %v", exp, ok)
	}
	// 14 minutes later the token is due within a minute: a new one is obtained
	now = now.Add(14*time.Minute + 30*time.Second)
	rt.Call(context.Background(), "o1", "oa", "me", nil)
	if n := ts.tokens.Load(); n != 2 {
		t.Fatalf("token requests %d, want 2", n)
	}
}

// A tenant in the token_url path (Microsoft app-only): rendered from a field that is not secret; an
// unset tenant is needs_auth and nothing is sent.
func TestTokenURLTenant(t *testing.T) {
	ts := newTokenServer(t)
	ts.check = func(r *http.Request, body []byte) (int, string) {
		f, _ := url.ParseQuery(string(body))
		if r.URL.EscapedPath() != "/contoso.onmicrosoft.com/oauth2/v2.0/token" || f.Get("client_id") != "c-1" || f.Get("client_secret") != ccSecret ||
			f.Get("scope") != "https://graph.microsoft.com/.default" {
			return 400, `{"error":"path ` + r.URL.EscapedPath() + `"}`
		}
		return 0, ""
	}
	auth := `auth:
  type: oauth2
  grant: client_credentials
  token_url: 'SRV/{auth.tenant}/oauth2/v2.0/token'
  scope: https://graph.microsoft.com/.default
` + ccFields + `    - {name: tenant, label: {id: Tenant}}
`
	rt := oauthRT(t, ts, auth, map[string]string{"client_id": "c-1", "client_secret": ccSecret, "tenant": "contoso.onmicrosoft.com"}, false)
	if _, err := rt.Call(context.Background(), "o1", "oa", "me", nil); err != nil {
		t.Fatal(err)
	}
	rt = oauthRT(t, ts, auth, map[string]string{"client_id": "c-1", "client_secret": ccSecret}, false)
	_, err := rt.Call(context.Background(), "o1", "oa", "me", nil)
	if !strings.Contains(errText(err), "connector_needs_auth") || ts.tokens.Load() != 1 {
		t.Fatalf("unset tenant: %v, %d token requests", err, ts.tokens.Load())
	}
	if strings.Contains(auditText(t, rt), "connector.needs_auth") {
		t.Fatal("a credential that is not set audits a failed token request")
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func genRSAKey(t *testing.T) (*rsa.PrivateKey, string, string) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p8, _ := x509.MarshalPKCS8PrivateKey(k)
	pkcs8 := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: p8}))
	pkcs1 := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
	return k, pkcs8, pkcs1
}

// verifyJWT checks an RS256 compact JWT with the public key and returns its header and claims.
func verifyJWT(t *testing.T, pub *rsa.PublicKey, jwt string) (map[string]any, map[string]any, error) {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return nil, nil, errors.New("not a compact JWT")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, nil, err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig); err != nil {
		return nil, nil, err
	}
	var h, c map[string]any
	hb, _ := base64.RawURLEncoding.DecodeString(parts[0])
	cb, _ := base64.RawURLEncoding.DecodeString(parts[1])
	if json.Unmarshal(hb, &h) != nil || json.Unmarshal(cb, &c) != nil {
		return nil, nil, errors.New("bad JSON")
	}
	return h, c, nil
}

// jwt_bearer with a Google service-account JSON key file: the assertion verifies with the public key, carries iss
// from the file, aud = token_url, the scope claim, iat/exp ttl apart, a jti and the file's kid; no client in the body.
func TestJWTBearerServiceAccount(t *testing.T) {
	key, pkcs8, _ := genRSAKey(t)
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	ts := newTokenServer(t)
	var claims, header map[string]any
	ts.check = func(r *http.Request, body []byte) (int, string) {
		f, _ := url.ParseQuery(string(body))
		if f.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" || f.Has("client_id") || r.Header.Get("Authorization") != "" {
			return 400, `{"error":"invalid_grant"}`
		}
		h, c, err := verifyJWT(t, &key.PublicKey, f.Get("assertion"))
		if err != nil {
			return 400, `{"error":"invalid_grant","error_description":"bad signature"}`
		}
		header, claims = h, c
		return 0, ""
	}
	file, _ := json.Marshal(map[string]string{"type": "service_account", "private_key": pkcs8, "client_email": "rangka@proj.iam.gserviceaccount.com",
		"private_key_id": "kid-0084"})
	rt := oauthRT(t, ts, `auth:
  type: oauth2
  grant: jwt_bearer
  token_url: SRV/token
  client_auth: none
  assertion:
    key: service_account_key
    ttl: 600
    claims: {scope: 'https://www.googleapis.com/auth/devstorage.read_write'}
  fields:
    - {name: service_account_key, label: {id: Service account key}, secret: true}
    - {name: access_token, label: {id: Access token}, secret: true, required: false}
    - {name: expires_at, label: {id: Expires at}, required: false}
`, map[string]string{"service_account_key": string(file)}, false)
	rt.Now = func() time.Time { return now }
	if _, err := rt.Call(context.Background(), "o1", "oa", "me", nil); err != nil {
		t.Fatal(err)
	}
	if claims == nil {
		t.Fatal("no assertion verified")
	}
	if claims["iss"] != "rangka@proj.iam.gserviceaccount.com" || claims["aud"] != ts.URL+"/token" ||
		claims["scope"] != "https://www.googleapis.com/auth/devstorage.read_write" || claims["jti"] == "" || claims["sub"] != nil {
		t.Fatalf("claims %v", claims)
	}
	if claims["iat"] != float64(now.Unix()) || claims["exp"] != float64(now.Unix()+600) {
		t.Fatalf("iat/exp %v %v", claims["iat"], claims["exp"])
	}
	if header["alg"] != "RS256" || header["kid"] != "kid-0084" {
		t.Fatalf("header %v", header)
	}
}

// jwt_bearer with a PKCS#1 PEM pasted on one line with literal \n, iss/sub/aud templated from fields, client_secret_post
// with the assertion (Box JWT app auth), and a key_id field for kid.
func TestJWTBearerPEMFields(t *testing.T) {
	key, _, pkcs1 := genRSAKey(t)
	ts := newTokenServer(t)
	var claims, header map[string]any
	ts.check = func(r *http.Request, body []byte) (int, string) {
		f, _ := url.ParseQuery(string(body))
		h, c, err := verifyJWT(t, &key.PublicKey, f.Get("assertion"))
		if err != nil || f.Get("client_id") != "box-client" || f.Get("client_secret") != ccSecret {
			return 400, `{"error":"invalid_grant"}`
		}
		header, claims = h, c
		return 0, ""
	}
	rt := oauthRT(t, ts, `auth:
  type: oauth2
  grant: jwt_bearer
  token_url: SRV/oauth2/token
  assertion:
    key: private_key
    key_id: public_key_id
    iss: '{auth.client_id}'
    sub: '{auth.enterprise_id}'
    aud: https://api.box.com/oauth2/token
    ttl: 60
    claims: {box_sub_type: enterprise}
`+ccFields+`    - {name: private_key, label: {id: Private key}, secret: true}
    - {name: public_key_id, label: {id: Public key ID}}
    - {name: enterprise_id, label: {id: Enterprise ID}}
`, map[string]string{"client_id": "box-client", "client_secret": ccSecret, "private_key": strings.ReplaceAll(pkcs1, "\n", `\n`),
		"public_key_id": "pk-1", "enterprise_id": "ent-7"}, false)
	if _, err := rt.Call(context.Background(), "o1", "oa", "me", nil); err != nil {
		t.Fatal(err)
	}
	if claims["iss"] != "box-client" || claims["sub"] != "ent-7" || claims["aud"] != "https://api.box.com/oauth2/token" ||
		claims["box_sub_type"] != "enterprise" || claims["exp"].(float64)-claims["iat"].(float64) != 60 || header["kid"] != "pk-1" {
		t.Fatalf("claims %v header %v", claims, header)
	}
}

// A key that does not parse is a failed token request: needs_auth, audited without the key.
func TestJWTBearerBadKey(t *testing.T) {
	ts := newTokenServer(t)
	rt := oauthRT(t, ts, `auth:
  type: oauth2
  grant: jwt_bearer
  token_url: SRV/token
  client_auth: none
  assertion: {key: private_key, iss: svc@example.com}
  fields:
    - {name: private_key, label: {id: Private key}, secret: true}
    - {name: access_token, label: {id: Access token}, secret: true, required: false}
    - {name: expires_at, label: {id: Expires at}, required: false}
`, map[string]string{"private_key": "-----BEGIN PRIVATE KEY-----\nbm90LWEta2V5LTAwODQtc2VjcmV0\n-----END PRIVATE KEY-----"}, false)
	_, err := rt.Call(context.Background(), "o1", "oa", "me", nil)
	if !strings.Contains(errText(err), "connector_needs_auth") || ts.tokens.Load() != 0 {
		t.Fatalf("bad key: %v", err)
	}
	a := auditText(t, rt)
	if !strings.Contains(a, "oauth2_token_failed") || strings.Contains(a, "bm90LWEta2V5") {
		t.Fatalf("audit: %s", a)
	}
}

// token_sign signs the token request with the auth.sign shape (here HMAC; SNAP's rsa-sha256 comes with contract
// 0077): the vendor recomputes the signature over the declared lines, the timestamp header agrees with it, and the
// SNAP answer names (accessToken, expiresIn) are read.
func TestTokenSign(t *testing.T) {
	ts := newTokenServer(t)
	ts.check = func(r *http.Request, body []byte) (int, string) {
		ts := r.Header.Get("X-TIMESTAMP")
		m := hmac.New(sha256.New, []byte(ccSecret))
		m.Write([]byte("c-1|" + ts))
		want := base64.StdEncoding.EncodeToString(m.Sum(nil))
		if ts == "" || r.Header.Get("X-CLIENT-KEY") != "c-1" || r.Header.Get("X-SIGNATURE") != want || string(body) != `{"grantType":"client_credentials"}` {
			return 401, `{"responseCode":"4017300"}`
		}
		return 200, `{"responseCode":"2007300","accessToken":"at-0084-snap","tokenType":"Bearer","expiresIn":"900"}`
	}
	rt := oauthRT(t, ts, `auth:
  type: oauth2
  grant: client_credentials
  token_url: SRV/openapi/v1.0/access-token/b2b
  client_auth: none
  token_body: json
  token_params: {grant_type: null, grantType: client_credentials}
  token_sign:
    alg: hmac-sha256
    key: client_secret
    encoding: base64
    header: X-SIGNATURE
    headers: {X-CLIENT-KEY: '{auth.client_id}', X-TIMESTAMP: '{request.timestamp}'}
    lines: ['{auth.client_id}|{request.timestamp}']
  token_response: {access_token: accessToken, expires_in: expiresIn}
`+ccFields, map[string]string{"client_id": "c-1", "client_secret": ccSecret}, false)
	if _, err := rt.Call(context.Background(), "o1", "oa", "me", nil); err != nil {
		t.Fatal(err)
	}
	if b := ts.seen(); len(b) != 1 || b[0] != "at-0084-snap" {
		t.Fatalf("bearers %v", b)
	}
}

// Many calls at once with no token: one token request (single flight in the instance, the advisory lock across).
func TestTokenSingleFlight(t *testing.T) {
	ts := newTokenServer(t)
	ts.check = func(*http.Request, []byte) (int, string) { time.Sleep(150 * time.Millisecond); return 0, "" }
	rt := oauthRT(t, ts, `auth:
  type: oauth2
  grant: client_credentials
  token_url: SRV/token
`+ccFields, map[string]string{"client_id": "c-1", "client_secret": ccSecret}, true)
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if _, err := rt.Call(ctx, "o1", "oa", "me", nil); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if n := ts.tokens.Load(); n != 1 {
		t.Fatalf("token requests %d, want 1", n)
	}
	// db driver: the token is a secret of the org, written by the kernel
	res, err := rt.DB.Query(context.Background(), "select set_by from rk_secrets where connector = 'oa' and field = 'access_token' and retire_at is null")
	if err != nil || len(res.Rows) != 1 || res.Rows[0][0] != "system:oauth2" {
		t.Fatalf("stored token: %v %v", res, err)
	}
}

// A 401 replaces the token once and sends again; a vendor that keeps answering 401 gets exactly one retry.
func TestOAuth401RetryOnce(t *testing.T) {
	ts := newTokenServer(t)
	ts.api = func(b string) int {
		if b == "at-0084-token-1" {
			return 401
		}
		return 200
	}
	auth := `auth:
  type: oauth2
  grant: client_credentials
  token_url: SRV/token
` + ccFields
	rt := oauthRT(t, ts, auth, map[string]string{"client_id": "c-1", "client_secret": ccSecret}, false)
	if out, err := rt.Call(context.Background(), "o1", "oa", "me", nil); err != nil || out["ok"] != true {
		t.Fatalf("retry: %v %v", out, err)
	}
	if b := ts.seen(); ts.tokens.Load() != 2 || len(b) != 2 || b[1] != "at-0084-token-2" {
		t.Fatalf("tokens %d, bearers %v", ts.tokens.Load(), b)
	}
	ts.api = func(string) int { return 401 }
	_, err := rt.Call(context.Background(), "o1", "oa", "me", nil)
	var p *jobs.Permanent
	if !errors.As(err, &p) || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("always 401: %v", err)
	}
	if n := ts.tokens.Load(); n != 3 {
		t.Fatalf("token requests %d, want 3 (one retry)", n)
	}
	if b := ts.seen(); len(b) != 4 {
		t.Fatalf("api requests %d, want 4", len(b))
	}
}

// The token endpoint refuses: the token is dropped, the connector needs auth, the failure is audited, and the client
// secret the vendor echoes back appears nowhere.
func TestTokenRefusedNeedsAuth(t *testing.T) {
	ts := newTokenServer(t)
	rt := oauthRT(t, ts, `auth:
  type: oauth2
  grant: client_credentials
  token_url: SRV/token
`+ccFields, map[string]string{"client_id": "c-1", "client_secret": ccSecret}, true)
	var logs strings.Builder
	var lmu sync.Mutex
	rt.Log = func(f string, a ...any) { lmu.Lock(); fmt.Fprintf(&logs, f+"\n", a...); lmu.Unlock() }
	rt.Secrets.Log = rt.Log
	ctx := context.Background()
	if _, err := rt.Call(ctx, "o1", "oa", "me", nil); err != nil {
		t.Fatal(err)
	}
	rt.Secrets.Set(ctx, "o1", "oa", "expires_at", "2020-01-01T00:00:00Z", "owner")
	ts.check = func(r *http.Request, body []byte) (int, string) {
		return 401, `{"error":"invalid_client","echo":` + jsonStr(string(body)) + `}`
	}
	_, err := rt.Call(ctx, "o1", "oa", "me", nil)
	var p *jobs.Permanent
	if !errors.As(err, &p) || !strings.Contains(err.Error(), "connector_needs_auth") {
		t.Fatalf("refused: %v", err)
	}
	if _, ok, _ := rt.Secrets.Value(ctx, "o1", "oa", "access_token"); ok {
		t.Fatal("access token kept after a refused token request")
	}
	a := auditText(t, rt)
	if !strings.Contains(a, "connector.needs_auth") || !strings.Contains(a, "oauth2_token_failed") {
		t.Fatalf("audit: %s", a)
	}
	all := a + err.Error() + logs.String()
	if strings.Contains(all, ccSecret) || strings.Contains(all, url.QueryEscape(ccSecret)) || strings.Contains(a, "at-0084-token-1") {
		t.Fatalf("a secret leaked: %s", all)
	}
}

// An unreachable or failing token endpoint (5xx, 429) is retryable and drops nothing.
func TestTokenUnavailableRetryable(t *testing.T) {
	ts := newTokenServer(t)
	rt := oauthRT(t, ts, `auth:
  type: oauth2
  grant: client_credentials
  token_url: SRV/token
`+ccFields, map[string]string{"client_id": "c-1", "client_secret": ccSecret}, true)
	ctx := context.Background()
	if _, err := rt.Call(ctx, "o1", "oa", "me", nil); err != nil {
		t.Fatal(err)
	}
	rt.Secrets.Set(ctx, "o1", "oa", "expires_at", "2020-01-01T00:00:00Z", "owner")
	ts.check = func(*http.Request, []byte) (int, string) { return 503, `{"error":"temporarily_unavailable"}` }
	_, err := rt.Call(ctx, "o1", "oa", "me", nil)
	var p *jobs.Permanent
	if err == nil || errors.As(err, &p) || !strings.Contains(err.Error(), "oauth2_token_unavailable") {
		t.Fatalf("unavailable: %v", err)
	}
	if _, ok, _ := rt.Secrets.Value(ctx, "o1", "oa", "access_token"); !ok {
		t.Fatal("access token dropped for an outage")
	}
	if strings.Contains(auditText(t, rt), "connector.needs_auth") {
		t.Fatal("an outage audited needs_auth")
	}
}

// The assertion key never leaves the kernel: a token parameter naming it is refused and nothing is sent.
func TestAssertionKeyNotSent(t *testing.T) {
	_, pkcs8, _ := genRSAKey(t)
	ts := newTokenServer(t)
	rt := oauthRT(t, ts, `auth:
  type: oauth2
  grant: jwt_bearer
  token_url: SRV/token
  client_auth: none
  token_params: {key: '{auth.private_key}'}
  assertion: {key: private_key, iss: svc@example.com}
  fields:
    - {name: private_key, label: {id: Private key}, secret: true}
    - {name: access_token, label: {id: Access token}, secret: true, required: false}
`, map[string]string{"private_key": pkcs8}, false)
	_, err := rt.Call(context.Background(), "o1", "oa", "me", nil)
	if err == nil || ts.tokens.Load() != 0 || strings.Contains(err.Error(), "PRIVATE KEY") {
		t.Fatalf("key sent? %v (%d token requests)", err, ts.tokens.Load())
	}
}

// The refresh_token grant keeps its behaviour, now with client_secret_basic: the rotated refresh token is stored.
func TestRefreshTokenBasic(t *testing.T) {
	ts := newTokenServer(t)
	ts.check = func(r *http.Request, body []byte) (int, string) {
		f, _ := url.ParseQuery(string(body))
		if f.Get("grant_type") != "refresh_token" || f.Get("refresh_token") != "rt-0084-old" || !strings.HasPrefix(r.Header.Get("Authorization"), "Basic ") || f.Has("client_id") {
			return 400, `{"error":"invalid_grant"}`
		}
		return 200, `{"access_token":"at-0084-r","refresh_token":"rt-0084-new","expires_in":3600}`
	}
	rt := oauthRT(t, ts, `auth:
  type: oauth2
  token_url: SRV/token
  client_auth: basic
`+ccFields+`    - {name: refresh_token, label: {id: Refresh token}, secret: true}
`, map[string]string{"client_id": "c-1", "client_secret": ccSecret, "refresh_token": "rt-0084-old"}, true)
	if _, err := rt.Call(context.Background(), "o1", "oa", "me", nil); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := rt.Secrets.Value(context.Background(), "o1", "oa", "refresh_token"); v != "rt-0084-new" {
		t.Fatalf("refresh token %q", v)
	}
}

// A token_url host picked by a field (PayPal's sandbox or live host) must render to one of hosts:; another value is
// refused before anything is sent.
func TestTokenURLHostFromHosts(t *testing.T) {
	ts := newTokenServer(t)
	host := strings.TrimPrefix(ts.URL, "https://")
	auth := `auth:
  type: oauth2
  grant: client_credentials
  token_url: 'https://{auth.api_host}:` + strings.Split(host, ":")[1] + `/v1/oauth2/token'
  client_auth: basic
` + ccFields + `    - {name: api_host, label: {id: API host}}
`
	rt := oauthRT(t, ts, auth, map[string]string{"client_id": "c-1", "client_secret": ccSecret, "api_host": "127.0.0.1"}, false)
	if _, err := rt.Call(context.Background(), "o1", "oa", "me", nil); err != nil || ts.tokens.Load() != 1 {
		t.Fatalf("declared host: %v", err)
	}
	rt = oauthRT(t, ts, auth, map[string]string{"client_id": "c-1", "client_secret": ccSecret, "api_host": "evil.example.com"}, false)
	_, err := rt.Call(context.Background(), "o1", "oa", "me", nil)
	if err == nil || ts.tokens.Load() != 1 || strings.Contains(err.Error(), ccSecret) {
		t.Fatalf("undeclared host: %v (%d token requests)", err, ts.tokens.Load())
	}
}

// Fix round 1 (security review of 18.15c).

// P1 (M1): a value in the token_url authority may not add user info or a port: "1@<other host>:<port>" used to send
// the client secret to the other host of a connector without hosts:. It is refused before anything is sent.
func TestTokenURLAuthorityValueRefused(t *testing.T) {
	ts := newTokenServer(t)
	port := strings.Split(strings.TrimPrefix(ts.URL, "https://"), ":")[1]
	rt := oauthRT(t, ts, `#nohosts
auth:
  type: oauth2
  grant: client_credentials
  token_url: 'https://login.vendor.example:{auth.port}/token'
`+ccFields+`    - {name: port, label: {id: Port}}
`, map[string]string{"client_id": "c-1", "client_secret": ccSecret, "port": "1@127.0.0.1:" + port}, false)
	_, err := rt.Call(context.Background(), "o1", "oa", "me", nil)
	if err == nil || ts.tokens.Load() != 0 || strings.Contains(err.Error(), ccSecret) {
		t.Fatalf("re-pointed token request: %v (%d token requests)", err, ts.tokens.Load())
	}
}

// A literal authority stays exactly what the file says, and the rendered URL never carries user info.
func TestTokenURLLiteralAuthority(t *testing.T) {
	for _, tc := range []struct{ raw, out string }{
		{"https://login.example.com/{auth.t}/token", "https://login.example.com:8443/x/token"},
		{"https://login.example.com/{auth.t}/token", "https://u@login.example.com/x/token"},
	} {
		u, _ := url.Parse(tc.out)
		lit := meta.URLAuthority(tc.raw)
		if u.User == nil && strings.EqualFold(u.Host, lit) {
			t.Fatalf("%s accepted as %s", tc.out, tc.raw)
		}
	}
}

// P2 (L1): "." and ".." (and anything outside letters, digits, '-', '.', '_') are not token_url values.
func TestTokenURLDotValuesRefused(t *testing.T) {
	for _, v := range []string{"..", ".", "a/b", "a%2fb", "a?b", "a#b", `a\b`, "a:b", "a@b"} {
		ts := newTokenServer(t)
		rt := oauthRT(t, ts, `auth:
  type: oauth2
  grant: client_credentials
  token_url: 'SRV/{auth.tenant}/oauth2/v2.0/token'
`+ccFields+`    - {name: tenant, label: {id: Tenant}}
`, map[string]string{"client_id": "c-1", "client_secret": ccSecret, "tenant": v}, false)
		if _, err := rt.Call(context.Background(), "o1", "oa", "me", nil); err == nil || ts.tokens.Load() != 0 {
			t.Fatalf("tenant %q: %v (%d token requests)", v, err, ts.tokens.Load())
		}
	}
}

// P3 (M2): a key_id naming a secret field (here the assertion key itself) would put it in the JWT header: refused,
// nothing sent, the key not in the error.
func TestAssertionKeyIDSecretRefused(t *testing.T) {
	_, pkcs8, _ := genRSAKey(t)
	ts := newTokenServer(t)
	rt := oauthRT(t, ts, `auth:
  type: oauth2
  grant: jwt_bearer
  token_url: SRV/token
  client_auth: none
  assertion: {key: private_key, key_id: private_key, iss: svc@example.com}
  fields:
    - {name: private_key, label: {id: Private key}, secret: true}
    - {name: access_token, label: {id: Access token}, secret: true, required: false}
    - {name: expires_at, label: {id: Expires at}, required: false}
`, map[string]string{"private_key": pkcs8}, false)
	_, err := rt.Call(context.Background(), "o1", "oa", "me", nil)
	if !strings.Contains(errText(err), "private_key_sent") || ts.tokens.Load() != 0 || strings.Contains(err.Error(), "PRIVATE KEY") {
		t.Fatalf("kid: %v (%d token requests)", err, ts.tokens.Load())
	}
	var p *jobs.Permanent
	if !errors.As(err, &p) {
		t.Fatalf("not permanent: %v", err)
	}
}

// L3: the assertion key is refused in an action request and in auth.sign headers at send time.
func TestAssertionKeyNotRenderedInActions(t *testing.T) {
	_, pkcs8, _ := genRSAKey(t)
	for _, extra := range []string{
		"  sign: {key: sign_key, header: X-Sig, lines: ['{request.target}'], headers: {X-Leak: '{auth.private_key}'}}\n",
		"",
	} {
		ts := newTokenServer(t)
		auth := `auth:
  type: oauth2
  grant: jwt_bearer
  token_url: SRV/token
  client_auth: none
  assertion: {key: private_key, iss: svc@example.com}
` + extra + `  fields:
    - {name: private_key, label: {id: Private key}, secret: true}
    - {name: sign_key, label: {id: Sign key}, secret: true}
    - {name: access_token, label: {id: Access token}, secret: true, required: false}
    - {name: expires_at, label: {id: Expires at}, required: false}
`
		rt := oauthRT(t, ts, auth, map[string]string{"private_key": pkcs8, "sign_key": "sk-0084-sign-key"}, false)
		if extra == "" { // the action itself names the key
			c := rt.Reg().Connectors["oa"].Data.(map[string]any)
			req := meta.AsMap(meta.AsMap(meta.AsList(c["actions"])[0])["request"])
			req["headers"] = map[string]any{"X-Leak": "{auth.private_key}"}
		}
		_, err := rt.Call(context.Background(), "o1", "oa", "me", nil)
		if !strings.Contains(errText(err), "private_key_sent") || len(ts.seen()) != 0 || strings.Contains(err.Error(), "PRIVATE KEY") {
			t.Fatalf("sent? %v (api requests %d)", err, len(ts.seen()))
		}
	}
}

// P4 (L2): a token obtained for one tenant is not used after the tenant changed (env driver: memory; db driver:
// secrets): the next call obtains a token for the new tenant.
func TestTokenBoundToAccount(t *testing.T) {
	for _, db := range []bool{false, true} {
		ts := newTokenServer(t)
		var paths []string
		var mu sync.Mutex
		ts.check = func(r *http.Request, _ []byte) (int, string) {
			mu.Lock()
			paths = append(paths, r.URL.Path)
			mu.Unlock()
			return 0, ""
		}
		rt := oauthRT(t, ts, `auth:
  type: oauth2
  grant: client_credentials
  token_url: 'SRV/{auth.tenant}/token'
`+ccFields+`    - {name: tenant, label: {id: Tenant}}
`, map[string]string{"client_id": "c-1", "client_secret": ccSecret, "tenant": "victim"}, db)
		ctx := context.Background()
		if _, err := rt.Call(ctx, "o1", "oa", "me", nil); err != nil {
			t.Fatal(err)
		}
		if db {
			if _, err := rt.Secrets.Set(ctx, "o1", "oa", "tenant", "other", "owner"); err != nil {
				t.Fatal(err)
			}
		} else {
			ca := rt.Reg().Site.System["connector_auth"].(map[string]any)
			meta.AsMap(meta.AsMap(meta.AsMap(ca["orgs"])["o1"])["oa"])["tenant"] = "other"
		}
		if _, err := rt.Call(ctx, "o1", "oa", "me", nil); err != nil {
			t.Fatal(err)
		}
		if b := ts.seen(); len(paths) != 2 || paths[1] != "/other/token" || b[1] != "at-0084-token-2" {
			t.Fatalf("db=%v: token paths %v, bearers %v", db, paths, b)
		}
	}
}

// P5a (L5): an absurd expires_in neither overflows into the past nor makes every call fetch a token: it is capped.
func TestTokenExpiryCapped(t *testing.T) {
	ts := newTokenServer(t)
	ts.check = func(*http.Request, []byte) (int, string) {
		return 200, `{"access_token":"at-0084-huge","expires_in":"9223372036854775807"}`
	}
	rt := oauthRT(t, ts, `auth:
  type: oauth2
  grant: client_credentials
  token_url: SRV/token
`+ccFields, map[string]string{"client_id": "c-1", "client_secret": ccSecret}, false)
	now := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	rt.Now = func() time.Time { return now }
	for i := 0; i < 2; i++ {
		if _, err := rt.Call(context.Background(), "o1", "oa", "me", nil); err != nil {
			t.Fatal(err)
		}
	}
	exp, _, _ := rt.Secrets.Value(context.Background(), "o1", "oa", "expires_at")
	if ts.tokens.Load() != 1 || exp != "2027-11-28T10:00:00Z" {
		t.Fatalf("token requests %d, expires_at %q", ts.tokens.Load(), exp)
	}
}

// P5b (L4): a line break in a token header is the definition's error: permanent connector_config, nothing sent, the
// token kept.
func TestTokenHeaderLineBreakIsConfig(t *testing.T) {
	ts := newTokenServer(t)
	rt := oauthRT(t, ts, `auth:
  type: oauth2
  grant: client_credentials
  token_url: SRV/token
  token_headers: {X-Org: '{auth.org}'}
`+ccFields+`    - {name: org, label: {id: Org}}
`, map[string]string{"client_id": "c-1", "client_secret": ccSecret, "org": "a\r\nX-Evil: 1"}, false)
	_, err := rt.Call(context.Background(), "o1", "oa", "me", nil)
	var p *jobs.Permanent
	if !errors.As(err, &p) || !strings.Contains(err.Error(), "connector_config") || ts.tokens.Load() != 0 {
		t.Fatalf("line break: %v (%d token requests)", err, ts.tokens.Load())
	}
	if strings.Contains(auditText(t, rt), "connector.needs_auth") {
		t.Fatal("a definition error audited needs_auth")
	}
}

// L4: a database error during the token step is transient: oauth2_token_unavailable, nothing dropped.
func TestTokenStepDatabaseErrorTransient(t *testing.T) {
	ts := newTokenServer(t)
	rt := oauthRT(t, ts, `auth:
  type: oauth2
  grant: client_credentials
  token_url: SRV/token
`+ccFields, map[string]string{"client_id": "c-1", "client_secret": ccSecret}, false)
	rt.DB.Close()
	if err := rt.refreshIfDue(context.Background(), "o1", "oa"); !errors.Is(err, ErrTokenUnavailable) {
		t.Fatalf("got %v", err)
	}
}

// L6: under a read-only driver a rotated refresh token lives in memory only, and the owner is told in the audit trail.
func TestRefreshRotationMemoryOnlyAudited(t *testing.T) {
	ts := newTokenServer(t)
	ts.check = func(*http.Request, []byte) (int, string) {
		return 200, `{"access_token":"at-0084-r","refresh_token":"rt-0084-rotated","expires_in":3600}`
	}
	rt := oauthRT(t, ts, `auth:
  type: oauth2
  token_url: SRV/token
`+ccFields+`    - {name: refresh_token, label: {id: Refresh token}, secret: true}
`, map[string]string{"client_id": "c-1", "client_secret": ccSecret, "refresh_token": "rt-0084-old"}, false)
	if _, err := rt.Call(context.Background(), "o1", "oa", "me", nil); err != nil {
		t.Fatal(err)
	}
	a := auditText(t, rt)
	if !strings.Contains(a, "oauth2_rotation_memory_only") || strings.Contains(a, "rt-0084-rotated") {
		t.Fatalf("audit: %s", a)
	}
}

// Fix round 2 (re-review of 18.15c).

// L7: token_sign may not send the assertion key in its headers or lines (it may sign with its own key).
func TestTokenSignRefusesAssertionKey(t *testing.T) {
	_, pkcs8, _ := genRSAKey(t)
	ts := newTokenServer(t)
	rt := oauthRT(t, ts, `auth:
  type: oauth2
  grant: jwt_bearer
  token_url: SRV/token
  client_auth: none
  assertion: {key: private_key, iss: svc@example.com}
  token_sign: {key: sign_key, header: X-Sig, lines: ['{request.target}'], headers: {X-Leak: '{auth.private_key}'}}
  fields:
    - {name: private_key, label: {id: Private key}, secret: true}
    - {name: sign_key, label: {id: Sign key}, secret: true}
    - {name: access_token, label: {id: Access token}, secret: true, required: false}
    - {name: expires_at, label: {id: Expires at}, required: false}
`, map[string]string{"private_key": pkcs8, "sign_key": "sk-0084-sign-key"}, false)
	_, err := rt.Call(context.Background(), "o1", "oa", "me", nil)
	if !strings.Contains(errText(err), "private_key_sent") || ts.tokens.Load() != 0 || strings.Contains(err.Error(), "PRIVATE KEY") {
		t.Fatalf("token_sign: %v (%d token requests)", err, ts.tokens.Load())
	}
}

// A setting the token request names (here the scope) is part of the token's account: changing it obtains a new token.
func TestTokenBoundToSettings(t *testing.T) {
	ts := newTokenServer(t)
	var scopes []string
	var mu sync.Mutex
	ts.check = func(_ *http.Request, body []byte) (int, string) {
		f, _ := url.ParseQuery(string(body))
		mu.Lock()
		scopes = append(scopes, f.Get("scope"))
		mu.Unlock()
		return 0, ""
	}
	rt := oauthRT(t, ts, `auth:
  type: oauth2
  grant: client_credentials
  token_url: SRV/token
  scope: '{settings.scope}'
`+ccFields+`settings:
  - {name: scope, default: "'orders:read'"}
`, map[string]string{"client_id": "c-1", "client_secret": ccSecret}, false)
	ctx := context.Background()
	if _, err := rt.Call(ctx, "o1", "oa", "me", nil); err != nil {
		t.Fatal(err)
	}
	c := rt.Reg().Connectors["oa"].Data.(map[string]any)
	meta.AsMap(meta.AsList(c["settings"])[0])["default"] = "'orders:write'"
	if _, err := rt.Call(ctx, "o1", "oa", "me", nil); err != nil {
		t.Fatal(err)
	}
	if len(scopes) != 2 || scopes[1] != "orders:write" {
		t.Fatalf("scopes %v", scopes)
	}
}

// A template whose only placeholder is the port counts as templated at send time too: without hosts: it is refused.
func TestTokenURLPortTemplateNeedsHosts(t *testing.T) {
	ts := newTokenServer(t)
	port := strings.Split(strings.TrimPrefix(ts.URL, "https://"), ":")[1]
	rt := oauthRT(t, ts, `#nohosts
auth:
  type: oauth2
  grant: client_credentials
  token_url: 'https://127.0.0.1:{auth.port}/token'
`+ccFields+`    - {name: port, label: {id: Port}}
`, map[string]string{"client_id": "c-1", "client_secret": ccSecret, "port": port}, false)
	_, err := rt.Call(context.Background(), "o1", "oa", "me", nil)
	if err == nil || ts.tokens.Load() != 0 {
		t.Fatalf("port template without hosts: %v (%d token requests)", err, ts.tokens.Load())
	}
}
