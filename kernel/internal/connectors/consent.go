package connectors

// OAuth consent for connectors (contract 0090): the owner presses "Sambungkan", the kernel sends the browser to the
// vendor's authorization endpoint with a one-use state and a PKCE challenge, and the callback exchanges the code at
// the connector's token_url and stores the tokens as secrets of the org (contract 0017). The OAuth app (client id and
// secret) comes from the owner's fields, the installation, or the host (registry.go: oauthApp).

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// ConsentCallbackPath is the redirect URI's path under auth.issuer: one path for every connector and app (§4).
const ConsentCallbackPath = "/api/v1/connectors/oauth/callback"

const (
	consentStateTTL = 10 * time.Minute
	// consentDefaultReturn is where the callback sends the browser when the state names nowhere (unknown state)
	consentDefaultReturn = "/console/#/connectors"
	maxAccountLabel      = 200
)

// ConsentError is a refused consent step: the HTTP status and code of the API answer (or the result code of the
// callback's redirect), copy for the person, and a reason for the operator's log that never carries a token, code,
// state, verifier or client secret.
type ConsentError struct {
	Status        int
	Code, Message string
	Reason        string
}

func (e *ConsentError) Error() string { return e.Code + ": " + e.Reason }

func consentErr(status int, code, msg, reason string) *ConsentError {
	return &ConsentError{Status: status, Code: code, Message: msg, Reason: reason}
}

// consentDef is a connector's auth.consent (contract 0090 §1).
type consentDef struct {
	App, AuthorizeURL, Separator, Issuer string
	UserinfoURL, UserinfoAccount         string
	RevokeURL, RevokeToken               string
	Scopes                               []string
	PKCE                                 bool
	Params                               map[string]string
}

func consentOf(c map[string]any) *consentDef {
	cs := meta.Consent(c)
	if cs == nil {
		return nil
	}
	d := &consentDef{App: meta.Str(cs, "app"), AuthorizeURL: meta.Str(cs, "authorize_url"), Separator: meta.Str(cs, "scope_separator"),
		Issuer: meta.Str(cs, "issuer"), RevokeURL: meta.Str(cs, "revoke_url"), RevokeToken: meta.Str(cs, "revoke_token"),
		PKCE: cs["pkce"] != false, Params: map[string]string{}}
	if d.Separator == "" {
		d.Separator = " "
	}
	if d.RevokeToken == "" {
		d.RevokeToken = "refresh_token"
	}
	ui := meta.AsMap(cs["userinfo"])
	d.UserinfoURL, d.UserinfoAccount = meta.Str(ui, "url"), meta.Str(ui, "account")
	for _, x := range meta.AsList(cs["scopes"]) {
		if s, ok := x.(string); ok && s != "" {
			d.Scopes = append(d.Scopes, s)
		}
	}
	for k, v := range meta.AsMap(cs["params"]) {
		if s, ok := v.(string); ok && !reservedParam(k) {
			d.Params[k] = s
		}
	}
	return d
}

func reservedParam(k string) bool {
	for _, r := range meta.ConsentReservedParams {
		if r == k {
			return true
		}
	}
	return false
}

// SupportsConsent reports whether a connector declares auth.consent.
func (rt *Runtime) SupportsConsent(connector string) bool {
	c, ok := rt.connector(connector)
	return ok && consentOf(c) != nil
}

// ConsentRedirectURI is the callback the vendor (or the host) sends the browser to.
func ConsentRedirectURI(issuer string) string {
	return strings.TrimSuffix(issuer, "/") + ConsentCallbackPath
}

func randomToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// valuePart is the 0084 §1 rule for a value templated into a URL path: letters, digits, '-', '.' and '_', not '.'
// or '..', so it can neither leave its path segment nor change the authority.
var valuePart = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// authorizeURL renders auth.consent.authorize_url: {auth.<field>} of a non-secret field in the path only.
func (rt *Runtime) authorizeURL(ctx context.Context, org, connector string, c map[string]any, raw string) (string, error) {
	secret := map[string]bool{}
	for _, x := range meta.AsList(meta.AsMap(c["auth"])["fields"]) {
		f := meta.AsMap(x)
		secret[meta.Str(f, "name")] = f["secret"] == true
	}
	var bad error
	out := placeholder.ReplaceAllStringFunc(raw, func(m string) string {
		name, ok := strings.CutPrefix(m[1:len(m)-1], "auth.")
		if !ok || secret[name] {
			bad = fmt.Errorf("authorize_url placeholder %s is not a non-secret auth field", m)
			return ""
		}
		v, have, err := rt.authValue(ctx, org, connector, name)
		if err != nil {
			bad = err
			return ""
		}
		if !have || !valuePart.MatchString(v) || v == "." || v == ".." {
			bad = fmt.Errorf("auth field %s is unset or not a plain value", name)
			return ""
		}
		return v
	})
	if bad != nil {
		return "", bad
	}
	u, err := url.Parse(out)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("authorize_url is not a plain https URL")
	}
	if strings.ToLower(u.Hostname()) != meta.URLHost(raw) {
		return "", fmt.Errorf("authorize_url host changed when templated")
	}
	return out, nil
}

// accountHash fingerprints the connector's non-secret auth fields (the tenant, the account), so a code obtained for
// one account is never stored after the owner pointed the connector at another (§4 step 6; 0082's account snapshot).
func (rt *Runtime) accountHash(ctx context.Context, org, connector string, c map[string]any) (string, error) {
	var parts []string
	for _, x := range meta.AsList(meta.AsMap(c["auth"])["fields"]) {
		f := meta.AsMap(x)
		n := meta.Str(f, "name")
		if n == "" || f["secret"] == true || n == "expires_at" || n == "client_id" {
			continue
		}
		v, _, err := rt.authValue(ctx, org, connector, n)
		if err != nil {
			return "", err
		}
		parts = append(parts, n+"="+strings.ToLower(v))
	}
	sort.Strings(parts)
	return sha256Hex(strings.Join(parts, "\n")), nil
}

// writable reports why the kernel cannot store tokens, nil when it can (§2).
func (rt *Runtime) consentStorage() *ConsentError {
	switch {
	case rt.Secrets == nil || !rt.Secrets.Writable():
		return consentErr(409, "secrets_read_only_driver", "Kunci penghubung di situs ini diatur lewat system.rk (driver env, file atau vault), jadi token persetujuan tidak bisa disimpan. Pakai driver db.", "secrets driver is read only")
	case rt.Secrets.KEK == nil:
		return consentErr(409, "secrets_key_missing", "Kernel belum punya kunci enkripsi (RANGKA_MASTER_KEY); jalankan rangka keygen lalu mulai ulang.", "no KEK")
	}
	return nil
}

// SweepConsentStates deletes expired consent states of every org (they hold a PKCE verifier): on every start and
// callback, and every minute from the kernel's chores (contract 0090 §4).
func (rt *Runtime) SweepConsentStates(ctx context.Context) error {
	_, err := rt.DB.Exec(pg.WithOrg(context.WithoutCancel(ctx), ""), "delete from rk_oauth_states where expires_at <= $1", rt.now())
	return err
}

// ConsentStart is POST /api/v1/connectors/{c}/oauth/start (§4): it stores the state and PKCE verifier and answers the
// URL of the vendor's consent screen (or the host's, for a host app).
func (rt *Runtime) ConsentStart(ctx context.Context, org, connector, user, issuer, returnTo string) (string, time.Time, *ConsentError) {
	c, ok := rt.connector(connector)
	if !ok {
		return "", time.Time{}, consentErr(404, "not_found", "Konektor tidak ditemukan.", "unknown connector")
	}
	def := consentOf(c)
	if def == nil || meta.Str(meta.AsMap(c["auth"]), "type") != "oauth2" {
		return "", time.Time{}, consentErr(409, "consent_unsupported", "Konektor ini belum bisa disambungkan lewat tombol; isi kuncinya di bagian Kunci.", "no auth.consent")
	}
	if meta.ProvidedBy(c) == "host" {
		return "", time.Time{}, consentErr(409, "secret_host_provided", "Kunci konektor ini disediakan oleh Rangka Cloud.", "host connector")
	}
	if u, err := url.Parse(issuer); err != nil || u.Scheme != "https" || u.Host == "" {
		return "", time.Time{}, consentErr(409, "issuer_not_https", "Alamat situs (auth.issuer di system.rk) harus https agar penyedia bisa mengembalikanmu ke sini dengan aman.", "auth.issuer is not https")
	}
	if e := rt.consentStorage(); e != nil {
		return "", time.Time{}, e
	}
	app, ok, err := rt.resolveApp(ctx, org, connector, c, def)
	if err != nil {
		return "", time.Time{}, consentErr(500, "internal", "Terjadi kesalahan. Coba lagi.", "resolve app: "+err.Error())
	}
	if !ok {
		return "", time.Time{}, consentErr(409, "oauth_app_missing", "Belum ada aplikasi OAuth untuk konektor ini. Isi Client ID (dan Client secret) aplikasimu di bagian Kunci, atau minta pengelola situs memasang aplikasi bersama.", "no owner, site or host app")
	}
	// a public client (no secret) is protected against code injection only by PKCE (RFC 9700 §2.1.1): no downgrade
	if !def.PKCE && app.Source != AppHost && app.ClientSecret == "" {
		return "", time.Time{}, consentErr(409, "pkce_required", "Aplikasi OAuth ini tidak punya client secret, jadi persetujuannya wajib memakai PKCE. Isi Client secret, atau minta pembuat konektor menyalakan pkce.", "pkce: false with a public client")
	}
	// an account host or tenant field comes first (contract 0082 §5): the tokens are bound to that account
	if len(meta.AccountFields(c)) > 0 {
		if _, _, complete, err := rt.Secrets.Account(ctx, org, connector); err != nil {
			return "", time.Time{}, consentErr(500, "internal", "Terjadi kesalahan. Coba lagi.", "account: "+err.Error())
		} else if !complete {
			return "", time.Time{}, consentErr(409, "account_host_first", "Isi dulu alamat akun konektor ini di bagian Kunci, lalu tekan Sambungkan.", "an account field is unset")
		}
	}
	authURL, err := rt.authorizeURL(ctx, org, connector, c, def.AuthorizeURL)
	if err != nil {
		return "", time.Time{}, consentErr(409, "consent_field_missing", "Isi dulu kunci yang dipakai alamat persetujuan (misalnya tenant) di bagian Kunci.", err.Error())
	}
	account, err := rt.accountHash(ctx, org, connector, c)
	if err != nil {
		return "", time.Time{}, consentErr(500, "internal", "Terjadi kesalahan. Coba lagi.", "account: "+err.Error())
	}
	state, verifier := randomToken(), randomToken()
	now := rt.now()
	exp := now.Add(consentStateTTL)
	if err := rt.SweepConsentStates(ctx); err != nil {
		return "", time.Time{}, consentErr(500, "internal", "Terjadi kesalahan. Coba lagi.", "sweep states: "+err.Error())
	}
	scope := strings.Join(def.Scopes, def.Separator)
	if _, err := rt.DB.Exec(ctx, `insert into rk_oauth_states (state_hash, org_id, connector, person, app_source, app_name, client_hash, account_hash, verifier, scopes, return_to, expires_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`, sha256Hex(state), org, connector, user, app.Source, app.Name, app.fingerprint(), account,
		verifier, scope, returnTo, exp); err != nil {
		return "", time.Time{}, consentErr(500, "internal", "Terjadi kesalahan. Coba lagi.", "store state: "+err.Error())
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	if app.Source == AppHost {
		target, cerr := rt.Apps.Host.authorize(ctx, app.Name, org, connector, def, authURL, challenge, state, ConsentRedirectURI(issuer))
		if cerr != nil {
			return "", time.Time{}, cerr
		}
		return target, exp, nil
	}
	u, _ := url.Parse(authURL)
	q := url.Values{}
	for k, v := range def.Params {
		q.Set(k, v)
	}
	q.Set("response_type", "code")
	q.Set("client_id", app.ClientID)
	q.Set("redirect_uri", ConsentRedirectURI(issuer))
	q.Set("scope", scope)
	q.Set("state", state)
	if def.PKCE {
		q.Set("code_challenge", challenge)
		q.Set("code_challenge_method", "S256")
	}
	u.RawQuery = q.Encode()
	return u.String(), exp, nil
}

var oauthErrCode = regexp.MustCompile(`^[a-z_]{1,64}$`)

// ConsentResult is what a callback did: the connector and where to send the browser (both empty when the state was
// unknown), and the error when it failed.
type ConsentResult struct {
	Connector, ReturnTo string
	Err                 *ConsentError
}

// ConsentCallback is GET /api/v1/connectors/oauth/callback (§4): one-use state bound to org and person, the vendor's
// error, the issuer, the same app and account, the code exchange, the token store, userinfo and the audit.
func (rt *Runtime) ConsentCallback(ctx context.Context, q url.Values, org, user, issuer string) ConsentResult {
	if err := rt.SweepConsentStates(ctx); err != nil {
		return ConsentResult{Err: consentErr(500, "internal", "", "sweep states: "+err.Error())}
	}
	state := q.Get("state")
	if state == "" {
		return ConsentResult{Err: consentErr(400, "invalid_state", "", "no state")}
	}
	// one use: the row is deleted by the statement that reads it, and only for the person and org that started it, so
	// another person's callback neither consumes the state nor connects anything (code injection, login CSRF)
	res, err := rt.DB.Query(ctx, `delete from rk_oauth_states where state_hash = $1 and org_id = $2 and person = $3
		returning connector, app_source, app_name, client_hash, account_hash, verifier, scopes, return_to, expires_at`, sha256Hex(state), org, user)
	if err != nil {
		return ConsentResult{Err: consentErr(500, "internal", "", "consume state: "+err.Error())}
	}
	if len(res.Rows) == 0 {
		return ConsentResult{Err: consentErr(400, "invalid_state", "", "state unknown, used, or another person's or org's")}
	}
	row := res.Rows[0]
	st := struct{ connector, source, name, clientHash, accountHash, verifier, scopes, returnTo string }{
		fmt.Sprint(row[0]), fmt.Sprint(row[1]), fmt.Sprint(row[2]), fmt.Sprint(row[3]), fmt.Sprint(row[4]), fmt.Sprint(row[5]), fmt.Sprint(row[6]), fmt.Sprint(row[7])}
	out := ConsentResult{Connector: st.connector, ReturnTo: st.returnTo}
	fail := func(e *ConsentError) ConsentResult {
		out.Err = e
		store.Audit(context.WithoutCancel(ctx), rt.DB, org, user, "connector.oauth_failed", "connector/"+st.connector,
			"OAuth consent failed ("+e.Code+")", map[string]any{"code": e.Code, "app_source": st.source, "app": st.name})
		return out
	}
	if exp, _ := row[8].(time.Time); !rt.now().Before(exp) {
		return fail(consentErr(400, "invalid_state", "", "state expired"))
	}
	if e := q.Get("error"); e != "" {
		code := "provider_error"
		if e == "access_denied" {
			code = "consent_denied"
		}
		reason := "provider returned an error"
		if oauthErrCode.MatchString(e) {
			reason += " (" + e + ")"
		}
		return fail(consentErr(400, code, "", reason))
	}
	c, ok := rt.connector(st.connector)
	def := consentOf(c)
	if !ok || def == nil {
		return fail(consentErr(409, "consent_unsupported", "", "connector or its consent is gone"))
	}
	// mix-up defence (RFC 9207 §2.4): an iss in the answer must be this connector's authorization server, and a
	// connector that declares its issuer requires iss. A host app's answer comes from the host, which checks the
	// vendor's iss itself (§3.3).
	if iss := q.Get("iss"); iss != "" && iss != def.Issuer {
		return fail(consentErr(400, "issuer_mismatch", "", "iss does not match auth.consent.issuer"))
	} else if iss == "" && def.Issuer != "" && st.source != AppHost {
		return fail(consentErr(400, "issuer_mismatch", "", "no iss, but auth.consent.issuer is declared"))
	}
	app, ok, err := rt.appFor(ctx, org, st.connector, c, def, st.source, st.name)
	if err != nil {
		return fail(consentErr(500, "internal", "", "resolve app: "+err.Error()))
	}
	if !ok || app.fingerprint() != st.clientHash {
		return fail(consentErr(409, "app_changed", "", "the OAuth app changed since the start"))
	}
	if acc, err := rt.accountHash(ctx, org, st.connector, c); err != nil {
		return fail(consentErr(500, "internal", "", "account: "+err.Error()))
	} else if acc != st.accountHash {
		return fail(consentErr(409, "account_changed", "", "the connector's account fields changed since the start"))
	}
	var ans tokenAnswer
	var xerr error
	if app.Source == AppHost {
		handoff := q.Get("handoff")
		if handoff == "" || q.Get("code") != "" {
			return fail(consentErr(400, "provider_error", "", "a host consent returns a handoff, not a code"))
		}
		ans, xerr = rt.Apps.Host.exchange(ctx, handoff, state, st.verifier, org, st.connector)
	} else {
		code := q.Get("code")
		if code == "" || q.Get("handoff") != "" {
			return fail(consentErr(400, "provider_error", "", "no code"))
		}
		form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {ConsentRedirectURI(issuer)}}
		if def.PKCE {
			form.Set("code_verifier", st.verifier)
		}
		ans, xerr = rt.tokenPost(ctx, org, st.connector, c, app, form)
	}
	if xerr != nil {
		code := "exchange_failed"
		if errors.Is(xerr, errTokenUnavailable) {
			code = "oauth_unavailable"
		} else if errors.Is(xerr, ErrHostRefused) {
			code = "secret_host_refused"
		}
		return fail(consentErr(502, code, "", xerr.Error()))
	}
	account := rt.userinfo(ctx, st.connector, c, def, ans.AccessToken)
	scopes := ans.Scope
	if scopes == "" {
		scopes = st.scopes
	}
	if err := rt.storeConsent(ctx, org, st.connector, user, app, ans, account, scopes); err != nil {
		return fail(consentErr(500, "internal", "", "store tokens: "+err.Error()))
	}
	store.Audit(context.WithoutCancel(ctx), rt.DB, org, user, "connector.oauth_connected", "connector/"+st.connector, "OAuth consent connected",
		map[string]any{"app_source": app.Source, "app": app.Name, "scopes": scopes, "account": account})
	return out
}

// tokenAnswer is a token endpoint's answer (RFC 6749 §5.1). expires_in may be a number or a string of digits.
type tokenAnswer struct {
	AccessToken, RefreshToken, Scope string
	ExpiresIn                        int64
}

var errTokenUnavailable = errors.New("oauth_unavailable")

func parseTokenAnswer(raw []byte) (tokenAnswer, error) {
	return parseTokenAnswerAt(raw, nil)
}

// parseTokenAnswerAt reads a token answer through auth.token_response's paths (contract 0084 §1, which applies to the
// consent's code exchange too: contract 0090 merge order); nil reads the RFC 6749 names.
func parseTokenAnswerAt(raw []byte, tr map[string]any) (tokenAnswer, error) {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return tokenAnswer{}, errors.New("the token answer is not JSON")
	}
	path := func(key string) string {
		if p := meta.Str(tr, key); p != "" {
			return p
		}
		return key
	}
	var t tokenAnswer
	t.AccessToken = answerText(m, path("access_token"))
	t.RefreshToken = answerText(m, path("refresh_token"))
	t.Scope, _ = m["scope"].(string)
	t.ExpiresIn, _ = strconv.ParseInt(answerText(m, path("expires_in")), 10, 64)
	if t.ExpiresIn > 366*24*3600 {
		t.ExpiresIn = 366 * 24 * 3600
	}
	if t.AccessToken == "" {
		return tokenAnswer{}, errors.New("the token answer has no access_token")
	}
	return t, nil
}

// checkedHost refuses a URL that is not https on one of the connector's declared hosts (0017 §5): the request would
// carry a client secret, a code, a verifier or a token.
func checkedHost(c map[string]any, raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("%w: %s is not an https URL", ErrHostRefused, meta.URLHost(raw))
	}
	// a consent connector declares hosts: (contract 0090 §1); one that does not gets nothing sent, even if it loaded
	hosts, declared := meta.ConsentHosts(c)
	h := strings.ToLower(u.Hostname())
	for _, x := range hosts {
		if declared && x == h {
			return h, nil
		}
	}
	return "", fmt.Errorf("%w: %s is not in hosts", ErrHostRefused, h)
}

// tokenPost sends a token request with the client in the form (as the refresh does, 0017 §8) and parses the answer.
// A 4xx or an answer without an access token is a refusal; a network error, 429 or 5xx is errTokenUnavailable. The
// vendor's text is never returned: only the status and an OAuth error code.
func (rt *Runtime) tokenPost(ctx context.Context, org, connector string, c map[string]any, app oauthApp, form url.Values) (tokenAnswer, error) {
	// token_url rendered like the refresh renders it ({auth.x}, contract 0084 §1) and held to the org's resolved hosts
	// (contract 0082 §6)
	tokenURL, err := rt.tokenURL(ctx, org, connector, c)
	if err != nil {
		return tokenAnswer{}, err
	}
	host, public, err := rt.consentHost(ctx, org, connector, c, tokenURL)
	if err != nil {
		return tokenAnswer{}, err
	}
	headers, err := clientAuth(c, app, form)
	if err != nil {
		return tokenAnswer{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return tokenAnswer{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := rt.client(public, true, host).Do(req)
	if err != nil {
		return tokenAnswer{}, fmt.Errorf("%w: token endpoint unreachable", errTokenUnavailable)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if resp.StatusCode == 429 || resp.StatusCode >= 500 {
		return tokenAnswer{}, fmt.Errorf("%w: token endpoint status %d", errTokenUnavailable, resp.StatusCode)
	}
	if resp.StatusCode != 200 {
		return tokenAnswer{}, fmt.Errorf("token endpoint refused (status %d%s)", resp.StatusCode, oauthErrorOf(raw))
	}
	return parseTokenAnswerAt(raw, meta.AsMap(meta.AsMap(c["auth"])["token_response"]))
}

// consentHost checks a consent request's URL against the connector's hosts for the org (checkedHost, with account
// host patterns resolved: contract 0082 §6) and says whether it dials through the public policy (a company connector
// or an any_domain host, 0082 §4).
func (rt *Runtime) consentHost(ctx context.Context, org, connector string, c map[string]any, raw string) (string, bool, error) {
	host, err := checkedHost(c, raw)
	hosts, herr := rt.hostsFor(ctx, org, connector, c)
	if herr != nil {
		return "", false, herr
	}
	if err != nil {
		u, perr := url.Parse(raw)
		h := ""
		if perr == nil {
			h = strings.ToLower(u.Hostname())
		}
		if perr != nil || u.Scheme != "https" || u.User != nil || !hosts.allowed[h] {
			return "", false, err
		}
		host = h
	}
	return host, meta.IsCompanyConnector(connector) || hosts.anyDomain[host], nil
}

// clientAuth puts the client in a consent request the way the refresh sends it: auth.client_auth post (the form, the
// default), basic (an Authorization header) or none (contract 0084 §1, applied to the exchange and the revoke by the
// contract 0090 merge order).
func clientAuth(c map[string]any, app oauthApp, form url.Values) (map[string]string, error) {
	headers := map[string]string{}
	switch ca := meta.Str(meta.AsMap(c["auth"]), "client_auth"); ca {
	case "", "post":
		form.Set("client_id", app.ClientID)
		if app.ClientSecret != "" {
			form.Set("client_secret", app.ClientSecret)
		}
	case "basic":
		cred := base64.StdEncoding.EncodeToString([]byte(url.QueryEscape(app.ClientID) + ":" + url.QueryEscape(app.ClientSecret)))
		headers["Authorization"] = "Basic " + cred
	case "none":
		form.Set("client_id", app.ClientID) // a public client still names itself (RFC 6749 §4.1.3)
	default:
		return nil, fmt.Errorf("auth.client_auth %q is not post, basic or none", ca)
	}
	return headers, nil
}

// oauthErrorOf is ", error <code>" when the answer's error looks like an OAuth error code, else "".
func oauthErrorOf(raw []byte) string {
	var m struct {
		Error any `json:"error"`
	}
	if json.Unmarshal(raw, &m) == nil {
		if s, ok := m.Error.(string); ok && oauthErrCode.MatchString(s) {
			return ", error " + s
		}
	}
	return ""
}

// userinfo reads the connected account's label (§1); any failure leaves it empty.
func (rt *Runtime) userinfo(ctx context.Context, connector string, c map[string]any, def *consentDef, token string) string {
	if def.UserinfoURL == "" || def.UserinfoAccount == "" {
		return ""
	}
	host, err := checkedHost(c, def.UserinfoURL)
	if err != nil {
		return ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, def.UserinfoURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := rt.client(meta.IsCompanyConnector(connector), true, host).Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return ""
	}
	var v any
	if json.NewDecoder(io.LimitReader(resp.Body, maxResponse)).Decode(&v) != nil {
		return ""
	}
	for _, p := range strings.Split(def.UserinfoAccount, ".") {
		v = meta.AsMap(v)[p]
	}
	s, ok := v.(string)
	if !ok {
		return ""
	}
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if len([]rune(s)) > maxAccountLabel {
		s = string([]rune(s)[:maxAccountLabel])
	}
	return s
}

// storeConsent writes the tokens and the connection in one transaction under the refresh's lock (§4 step 8): either
// all of it is stored or none. A refresh token or expiry the answer does not carry is deleted: it belonged to an
// earlier grant.
func (rt *Runtime) storeConsent(ctx context.Context, org, connector, user string, app oauthApp, ans tokenAnswer, account, scopes string) error {
	ctx = context.WithoutCancel(ctx)
	tx, err := rt.lockedTx(ctx, org, connector)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// the tokens are bound to the account the callback checked (contract 0082 §5 with 0090 §4): SetTx refuses them
	// when the account changed since
	_, binding, _, err := rt.Secrets.Account(ctx, org, connector)
	if err != nil {
		return err
	}
	exp := ""
	if ans.ExpiresIn > 0 {
		exp = rt.now().Add(time.Duration(ans.ExpiresIn) * time.Second).UTC().Format(time.RFC3339)
	}
	for _, f := range []struct{ name, value string }{{"access_token", ans.AccessToken}, {"refresh_token", ans.RefreshToken}, {"expires_at", exp}} {
		if err := rt.setOrDeleteTx(ctx, tx, org, connector, f.name, f.value, user, binding); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `insert into rk_oauth_connections (org_id, connector, app_source, app_name, client_hash, account, scopes, connected_by, connected_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		on conflict (org_id, connector) do update set app_source = excluded.app_source, app_name = excluded.app_name, client_hash = excluded.client_hash,
		account = excluded.account, scopes = excluded.scopes, connected_by = excluded.connected_by, connected_at = excluded.connected_at`,
		org, connector, app.Source, app.Name, app.fingerprint(), account, scopes, user, rt.now()); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	rt.Secrets.Forget(org, connector)
	return nil
}

// lockedTx begins a transaction holding the refresh's advisory lock for (org, connector) (0017 §8).
func (rt *Runtime) lockedTx(ctx context.Context, org, connector string) (*pg.Tx, error) {
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, 2))", "oauth2|"+org+"|"+connector); err != nil {
		tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

// setOrDeleteTx sets a declared field in tx, bound to account, or deletes it when value is empty and it has one. An undeclared field is
// skipped.
func (rt *Runtime) setOrDeleteTx(ctx context.Context, tx *pg.Tx, org, connector, field, value, actor, account string) error {
	if !declaresField(rt.Reg(), connector, field) {
		return nil
	}
	if value != "" {
		return rt.Secrets.SetTx(ctx, tx, org, connector, field, value, actor, account)
	}
	res, err := tx.Query(ctx, "select 1 from rk_secrets where org_id = $1 and connector = $2 and field = $3 limit 1", org, connector, field)
	if err != nil || len(res.Rows) == 0 {
		return err
	}
	return rt.Secrets.DeleteTx(ctx, tx, org, connector, field, actor)
}

func declaresField(reg *meta.Registry, connector, field string) bool {
	c := reg.Connectors[connector]
	if c == nil {
		return false
	}
	for _, x := range meta.AsList(meta.AsMap(meta.AsMap(c.Data)["auth"])["fields"]) {
		if meta.Str(meta.AsMap(x), "name") == field {
			return true
		}
	}
	return false
}

// connection is a row of rk_oauth_connections.
type connection struct {
	Source, Name, ClientHash, Account, Scopes, By string
	At                                            time.Time
}

func (rt *Runtime) connection(ctx context.Context, org, connector string) (*connection, error) {
	res, err := rt.DB.Query(ctx, `select app_source, app_name, client_hash, account, scopes, connected_by, connected_at
		from rk_oauth_connections where org_id = $1 and connector = $2`, org, connector)
	if err != nil || len(res.Rows) == 0 {
		return nil, err
	}
	r := res.Rows[0]
	at, _ := r[6].(time.Time)
	return &connection{Source: fmt.Sprint(r[0]), Name: fmt.Sprint(r[1]), ClientHash: fmt.Sprint(r[2]), Account: fmt.Sprint(r[3]),
		Scopes: fmt.Sprint(r[4]), By: fmt.Sprint(r[5]), At: at}, nil
}

// ForgetConnection drops the connection row: a pasted token or client field is the owner's own from then on (§4).
func (rt *Runtime) ForgetConnection(ctx context.Context, org, connector string) error {
	_, err := rt.DB.Exec(ctx, "delete from rk_oauth_connections where org_id = $1 and connector = $2", org, connector)
	return err
}

// ConsentStatus is GET /api/v1/connectors/{c}/oauth (§4). Nothing in it is a credential.
func (rt *Runtime) ConsentStatus(ctx context.Context, org, connector, issuer string) (map[string]any, error) {
	c, ok := rt.connector(connector)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknown, connector)
	}
	def := consentOf(c)
	out := map[string]any{"connector": connector, "supported": def != nil, "app": nil, "connected": false, "account": nil, "scopes": []string{},
		"connected_at": nil, "connected_by": nil, "redirect_uri": ConsentRedirectURI(issuer), "revocable": def != nil && def.RevokeURL != "",
		"driver_writable": rt.Secrets != nil && rt.Secrets.Writable()}
	if def == nil {
		return out, nil
	}
	app, ok, err := rt.resolveApp(ctx, org, connector, c, def)
	if err != nil {
		return nil, err
	}
	if ok {
		out["app"] = map[string]any{"source": app.Source, "name": app.Name}
	}
	connected, err := rt.hasTokens(ctx, org, connector)
	if err != nil {
		return nil, err
	}
	out["connected"] = connected
	if row, err := rt.connection(ctx, org, connector); err != nil {
		return nil, err
	} else if row != nil && connected {
		out["account"], out["connected_by"], out["connected_at"] = nilIfEmpty(row.Account), row.By, row.At.UTC().Format(time.RFC3339)
		out["scopes"] = splitScopes(row.Scopes)
		out["via"] = map[string]any{"source": row.Source, "name": row.Name}
	}
	return out, nil
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func splitScopes(s string) []string {
	out := []string{}
	for _, x := range strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ',' }) {
		out = append(out, x)
	}
	return out
}

func (rt *Runtime) hasTokens(ctx context.Context, org, connector string) (bool, error) {
	if rt.Secrets == nil {
		return false, nil
	}
	for _, f := range []string{"access_token", "refresh_token"} {
		if _, have, err := rt.Secrets.Value(ctx, org, connector, f); err != nil {
			return false, err
		} else if have {
			return true, nil
		}
	}
	return false, nil
}

// ConsentSummary is the catalogue's consent entry (§2): the app a start would use now and whether tokens are set;
// nil for a connector without auth.consent.
func (rt *Runtime) ConsentSummary(ctx context.Context, org, connector string) map[string]any {
	c, ok := rt.connector(connector)
	def := consentOf(c)
	if !ok || def == nil {
		return nil
	}
	out := map[string]any{"app": nil, "connected": false}
	if app, ok, err := rt.resolveApp(ctx, org, connector, c, def); err == nil && ok {
		out["app"] = app.Source
	}
	if have, err := rt.hasTokens(ctx, org, connector); err == nil {
		out["connected"] = have
	}
	return out
}

// Disconnect is DELETE /api/v1/connectors/{c}/oauth (§4): revoke at the vendor (or the host) when declared, best
// effort, then delete the tokens and the connection.
func (rt *Runtime) Disconnect(ctx context.Context, org, connector, user string) (bool, *ConsentError) {
	c, ok := rt.connector(connector)
	if !ok {
		return false, consentErr(404, "not_found", "Konektor tidak ditemukan.", "unknown connector")
	}
	def := consentOf(c)
	if def == nil {
		return false, consentErr(409, "consent_unsupported", "Konektor ini tidak disambungkan lewat tombol; hapus kuncinya di bagian Kunci.", "no auth.consent")
	}
	if e := rt.consentStorage(); e != nil {
		return false, e
	}
	revoked := rt.revoke(ctx, org, connector, c, def)
	ctx = context.WithoutCancel(ctx)
	// the tokens and the connection go together, in one transaction under the refresh's lock
	tx, err := rt.lockedTx(ctx, org, connector)
	if err != nil {
		return false, consentErr(500, "internal", "Terjadi kesalahan. Coba lagi.", err.Error())
	}
	defer tx.Rollback(ctx)
	for _, f := range []string{"access_token", "refresh_token", "expires_at"} {
		if err := rt.setOrDeleteTx(ctx, tx, org, connector, f, "", user, ""); err != nil {
			return false, consentErr(500, "internal", "Terjadi kesalahan. Coba lagi.", "delete "+f+": "+err.Error())
		}
	}
	if _, err := tx.Exec(ctx, "delete from rk_oauth_connections where org_id = $1 and connector = $2", org, connector); err != nil {
		return false, consentErr(500, "internal", "Terjadi kesalahan. Coba lagi.", err.Error())
	}
	if err := tx.Commit(ctx); err != nil {
		return false, consentErr(500, "internal", "Terjadi kesalahan. Coba lagi.", err.Error())
	}
	rt.Secrets.Forget(org, connector)
	store.Audit(ctx, rt.DB, org, user, "connector.oauth_disconnected", "connector/"+connector, "OAuth consent disconnected", map[string]any{"revoked": revoked})
	return revoked, nil
}

// revoke posts the token to revoke_url with the client (RFC 7009), or asks the host. It reports whether the vendor
// accepted; nothing it answers is kept.
func (rt *Runtime) revoke(ctx context.Context, org, connector string, c map[string]any, def *consentDef) bool {
	if def.RevokeURL == "" {
		return false
	}
	field, other := def.RevokeToken, "access_token"
	if field == "access_token" {
		other = "refresh_token"
	}
	tok, have, err := rt.Secrets.Value(ctx, org, connector, field)
	if err != nil {
		return false
	}
	if !have {
		if tok, have, err = rt.Secrets.Value(ctx, org, connector, other); err != nil || !have {
			return false
		}
		field = other
	}
	app, ok, err := rt.issuingApp(ctx, org, connector, c, def)
	if err != nil || !ok {
		return false
	}
	if app.Source == AppHost {
		return rt.Apps.Host.revoke(ctx, app.Name, org, connector, tok, field) == nil
	}
	host, public, err := rt.consentHost(ctx, org, connector, c, def.RevokeURL)
	if err != nil {
		return false
	}
	form := url.Values{"token": {tok}, "token_type_hint": {field}}
	headers, err := clientAuth(c, app, form)
	if err != nil {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, def.RevokeURL, strings.NewReader(form.Encode()))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := rt.client(public, true, host).Do(req)
	if err != nil {
		return false
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponse))
	resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}
