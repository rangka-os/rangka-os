package connectors

import (
	"context"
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
	"sync"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/secrets"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// OAuth2 (contract 0017 §8, contract 0084): for auth.type oauth2 the kernel keeps access_token and expires_at (and a
// rotated refresh_token) as secrets of the org, or in memory for a read-only driver, and obtains a new access token at
// auth.token_url before a call when it is missing or expires within a minute, and once when the vendor answers 401.
// The grant is refresh_token (the owner's pasted refresh token), client_credentials or jwt_bearer (an RS256 assertion
// from a service-account key). One token request at a time per (org, connector): single flight in this instance, an
// advisory lock across instances. A refused token request drops the access token, so the connector shows needs_auth,
// and is audited for the owner; an unreachable token endpoint is a retryable failure that drops nothing.

var errNoOAuth = errors.New("not an oauth2 connector")

// ErrTokenUnavailable is a token endpoint that cannot be reached, times out, or answers 429 or 5xx (contract 0084 §4):
// retried like a 5xx call, nothing dropped.
var ErrTokenUnavailable = errors.New("oauth2_token_unavailable")

// ErrConfig is a token request the connector's definition makes impossible (a CR or LF in a header, a field the
// kernel cannot write): permanent, nothing dropped (contract 0084 §4).
var ErrConfig = errors.New("connector_config")

// ErrKeySent (render.go) also refuses a request that would carry the assertion's private key (contract 0084 §2).

// maxTokenLife caps a token's lifetime from its answer: a larger or overflowing expires_in counts as a year
// (contract 0084 §1).
const maxTokenLife = 365 * 24 * time.Hour

// tokenValue is the charset of a token_url placeholder value (contract 0084 §1): no ':', '@', '/', '%', '?', '#' or
// '\\', so a value can neither add a port or user info nor leave its path segment.
var tokenValue = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// storeErr classifies an error of the secrets store met during the token step: a missing key or a field the kernel
// cannot write is the definition's (permanent), anything else (the database) is transient (contract 0084 §4).
func storeErr(err error) error {
	if err == nil || errors.Is(err, ErrNeedsAuth) || errors.Is(err, ErrTokenUnavailable) || errors.Is(err, ErrConfig) {
		return err
	}
	for _, e := range []error{secrets.ErrKeyMissing, secrets.ErrReadOnlyDriver, secrets.ErrUnknownField, secrets.ErrEmptyValue} {
		if errors.Is(err, e) {
			return fmt.Errorf("%w: %v", ErrConfig, err)
		}
	}
	return fmt.Errorf("%w: %v", ErrTokenUnavailable, err)
}

// boundToken is the token this instance obtained and the account it was obtained for (contract 0084 §3).
type boundToken struct{ token, account string }

// tokenAccount fingerprints what a token belongs to (contract 0084 §3 with 0082 §5): the account fields of contract
// 0082 (host fields and the non-secret fields token_url names), the client (client_id, client_secret), the keys
// (the assertion key and key id, the token_sign key) and every other auth field the token request names. A change of
// tenant, host, client, secret or key changes it, so the token obtained for the old values is due at once; a field the
// token request does not use (a mail server's port) leaves the token alone. Kept in memory only, as a hash.
func (rt *Runtime) tokenAccount(ctx context.Context, org, connector string, c map[string]any) (string, error) {
	h := sha256.New()
	for _, n := range tokenFields(c) {
		v, ok, err := rt.authValue(ctx, org, connector, n)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%d:%s=%v:%d:%s;", len(n), n, ok, len(v), v)
	}
	// a consent connection's app (contract 0090 §5): a site or host app's client id is no auth field, so its
	// fingerprint joins here and a changed app drops the token as a changed client field does
	if consentOf(c) != nil {
		conn, err := rt.connection(ctx, org, connector)
		if err != nil {
			return "", err
		}
		if conn != nil {
			fmt.Fprintf(h, "consent:%s;", conn.ClientHash)
		}
	}
	// and the settings the token request names: a changed scope, audience or host setting is another token too
	set := settings(c)
	for _, n := range tokenSettings(c) {
		v := ""
		if x, ok := set[n]; ok && x != nil {
			v = fmt.Sprint(x)
		}
		fmt.Fprintf(h, "settings.%d:%s=%d:%s;", len(n), n, len(v), v)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// tokenFields lists, sorted and once each, the declared auth fields a token belongs to (tokenAccount): never the ones
// the kernel writes (access_token, expires_at) nor the refresh token, which rotates by itself.
func tokenFields(c map[string]any) []string {
	auth := meta.AsMap(c["auth"])
	declared := map[string]bool{}
	for _, x := range meta.AsList(auth["fields"]) {
		if n := meta.Str(meta.AsMap(x), "name"); n != "" {
			declared[n] = true
		}
	}
	seen := map[string]bool{}
	add := func(n string) {
		n = strings.TrimPrefix(strings.TrimSpace(n), "auth.")
		if declared[n] && n != "access_token" && n != "expires_at" && n != "refresh_token" {
			seen[n] = true
		}
	}
	for _, n := range meta.AccountFields(c) {
		add(n)
	}
	add("client_id")
	add("client_secret")
	add(meta.Str(meta.AsMap(auth["assertion"]), "key"))
	add(meta.Str(meta.AsMap(auth["assertion"]), "key_id"))
	add(meta.Str(meta.AsMap(auth["token_sign"]), "key"))
	var walk func(x any)
	walk = func(x any) {
		switch t := x.(type) {
		case string:
			for _, m := range placeholder.FindAllStringSubmatch(t, -1) {
				if n, ok := strings.CutPrefix(m[1], "auth."); ok {
					add(n)
				}
			}
		case map[string]any:
			for _, v := range t {
				walk(v)
			}
		case []any:
			for _, v := range t {
				walk(v)
			}
		}
	}
	for _, k := range []string{"token_url", "scope", "audience", "resource", "token_params", "token_headers", "token_sign", "assertion"} {
		walk(auth[k])
	}
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// tokenSettings lists, sorted and once each, the {settings.x} the token request uses: token_url, scope, audience,
// resource, token_params, token_headers, token_sign and the assertion.
func tokenSettings(c map[string]any) []string {
	auth := meta.AsMap(c["auth"])
	parts := []any{}
	for _, k := range []string{"token_url", "scope", "audience", "resource", "token_params", "token_headers", "token_sign", "assertion"} {
		parts = append(parts, auth[k])
	}
	seen := map[string]bool{}
	var walk func(x any)
	walk = func(x any) {
		switch t := x.(type) {
		case string:
			for _, m := range placeholder.FindAllStringSubmatch(t, -1) {
				if n, ok := strings.CutPrefix(m[1], "settings."); ok {
					seen[n] = true
				}
			}
		case map[string]any:
			for _, v := range t {
				walk(v)
			}
		case []any:
			for _, v := range t {
				walk(v)
			}
		}
	}
	walk(parts)
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

const refreshMargin = time.Minute

const jwtBearerGrant = "urn:ietf:params:oauth:grant-type:jwt-bearer"

// grantOf is auth.grant, refresh_token when absent.
func grantOf(auth map[string]any) string {
	if g := meta.Str(auth, "grant"); g != "" {
		return g
	}
	return "refresh_token"
}

// kernelObtains says the kernel obtains the access token without the owner (client_credentials, jwt_bearer): a missing
// one does not make the connector needs_auth (contract 0084 §3).
func kernelObtains(c map[string]any) bool {
	auth := meta.AsMap(c["auth"])
	if meta.Str(auth, "type") != "oauth2" {
		return false
	}
	g := grantOf(auth)
	return g == "client_credentials" || g == "jwt_bearer"
}

func (rt *Runtime) refreshIfDue(ctx context.Context, org, connector string) error {
	return rt.obtainToken(ctx, org, connector, "")
}

// flight is the in-process lock of one (org, connector) token request: callers queue here, not on a database
// connection each, and the ones that waited read the token the first one stored.
func (rt *Runtime) flight(key string) *sync.Mutex {
	m, _ := rt.flights.LoadOrStore(key, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// obtainToken gets a new access token when the current one is missing or due, or, with refused set, when the current
// one is still the token the vendor answered 401 to (another worker may already have replaced it).
func (rt *Runtime) obtainToken(ctx context.Context, org, connector, refused string) error {
	c, ok := rt.connector(connector)
	auth := meta.AsMap(c["auth"])
	if !ok || meta.Str(auth, "type") != "oauth2" || rt.Secrets == nil {
		return errNoOAuth
	}
	key := org + "|" + connector
	var account string
	due := func() (bool, error) {
		tok, haveTok, err := rt.Secrets.Value(ctx, org, connector, "access_token")
		if err != nil {
			return false, storeErr(err)
		}
		if !haveTok {
			return true, nil
		}
		if account, err = rt.tokenAccount(ctx, org, connector, c); err != nil {
			return false, storeErr(err)
		}
		if b, ok := rt.tokens.Load(key); ok && b.(boundToken).token == tok && b.(boundToken).account != account {
			return true, nil // obtained for another tenant, host, client or key
		}
		if refused != "" {
			return tok == refused, nil
		}
		exp, haveExp, err := rt.Secrets.Value(ctx, org, connector, "expires_at")
		if err != nil {
			return false, storeErr(err)
		}
		if !haveExp {
			return false, nil // no expiry known: use the token until the vendor refuses it
		}
		t, ok := parseExpiry(exp)
		return ok && rt.now().Add(refreshMargin).After(t), nil
	}
	if d, err := due(); err != nil || !d {
		return err
	}
	mu := rt.flight(key)
	mu.Lock()
	defer mu.Unlock()
	rt.Secrets.Forget(org, connector)
	if d, err := due(); err != nil || !d {
		return err
	}
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		return storeErr(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, 2))", "oauth2|"+org+"|"+connector); err != nil {
		return storeErr(err)
	}
	rt.Secrets.Forget(org, connector) // another instance may have stored a token while we waited
	if d, err := due(); err != nil || !d {
		return err
	}
	account, err = rt.tokenAccount(ctx, org, connector, c)
	if err != nil {
		return storeErr(err)
	}
	if err := rt.refresh(ctx, org, connector, c); err != nil {
		switch {
		case errors.Is(err, ErrConfig), errors.Is(err, ErrKeySent):
			return err // the definition is wrong: permanent, the token is kept
		case errors.Is(err, ErrNeedsAuth):
			return err // a credential is not set: nothing was sent, the owner's setup is missing
		case errors.Is(err, ErrTokenUnavailable):
			return err // the vendor is down or busy: retried, the token is kept
		case errors.Is(err, ErrEgressRefused) && meta.IsCompanyConnector(connector):
			return err // the address is the problem, not the token: keep it, the call fails as connector_host_private
		}
		if errors.Is(err, errTokenUnavailable) {
			// the host (or the token endpoint) is down, not the grant (contract 0090 §3.3): keep the tokens, retry later
			return &CallError{Message: "oauth_unavailable: " + err.Error(), Retryable: true}
		}
		if keepToken(err) {
			return err // not the token's fault (contract 0079 §2): keep it
		}
		// the owner reconnects: drop the stale access token so the connector shows needs_auth
		rt.Secrets.Discard(context.WithoutCancel(ctx), org, connector, "access_token", "system:oauth2")
		code, what := "oauth2_token_failed", "OAuth2 token request failed"
		if grantOf(auth) == "refresh_token" {
			code, what = "oauth2_refresh_failed", "OAuth2 refresh failed"
		}
		store.Audit(context.WithoutCancel(ctx), rt.DB, org, "connector:"+connector, "connector.needs_auth", "connector/"+connector,
			what+"; the owner must connect again", map[string]any{"code": code})
		rt.needsAuthNotice(ctx, org, connector) // a call's and a poll's refresh alike (contract 0080 §8)
		return fmt.Errorf("%w: %s: %v", ErrNeedsAuth, what, err)
	}
	if tok, ok, err := rt.Secrets.Value(ctx, org, connector, "access_token"); err == nil && ok {
		rt.tokens.Store(key, boundToken{token: tok, account: account})
	}
	return storeErr(tx.Commit(ctx))
}

// keepToken reports whether a failed refresh says nothing about the token, so the access token stays: the token_url
// belongs to another environment, the pinned environment is gone, or the environment could not be read (transient).
func keepToken(err error) bool {
	var ce *CallError
	return errors.Is(err, ErrEnvironmentHost) || errors.Is(err, ErrEnvironmentGone) || (errors.As(err, &ce) && ce.Retryable)
}

func parseExpiry(s string) (time.Time, bool) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return time.Unix(n, 0), true
	}
	return time.Time{}, false
}

// tokenURL is auth.token_url with its {auth.<field>} placeholders filled: fields that are not secret only,
// path-escaped (contract 0084 §1, the rule of contract 0082's tokenURL). A field that is unset is needs_auth.
func (rt *Runtime) tokenURL(ctx context.Context, org, connector string, c map[string]any) (string, error) {
	raw := meta.Str(meta.AsMap(c["auth"]), "token_url")
	sec := secretFields(c)
	var failed error
	out := placeholder.ReplaceAllStringFunc(raw, func(ph string) string {
		field, ok := strings.CutPrefix(ph[1:len(ph)-1], "auth.")
		switch {
		case !ok:
			failed = fmt.Errorf("auth.token_url may use only {auth.<field>}, not %s", ph)
		case sec[field]:
			failed = fmt.Errorf("%w: auth.token_url may not carry the secret %s", ErrHostRefused, field)
		default:
			v, have, err := rt.authValue(ctx, org, connector, field)
			switch {
			case err != nil:
				failed = storeErr(err)
			case !have || v == "":
				failed = fmt.Errorf("%w: %s.%s is not set", ErrNeedsAuth, connector, field)
			case !tokenValue.MatchString(v) || v == "." || v == "..":
				failed = fmt.Errorf("%w: %s.%s is not a token_url value (letters, digits, '-', '.', '_')", ErrHostRefused, connector, field)
			}
			return v
		}
		return ""
	})
	if failed != nil {
		return "", failed
	}
	// the rendered URL has no user info, and a literal authority (host and port) stays exactly what the file says
	u, err := url.Parse(out)
	if err != nil || u.User != nil {
		return "", fmt.Errorf("%w: auth.token_url does not render to a URL without user info", ErrHostRefused)
	}
	if lit := meta.URLAuthority(raw); !strings.Contains(lit, "{") && !strings.EqualFold(u.Host, lit) {
		return "", fmt.Errorf("%w: auth.token_url renders to host %s, not %s", ErrHostRefused, u.Host, lit)
	}
	return out, nil
}

// tokenParam is one body parameter of the token request, in the order the kernel adds them.
type tokenParam struct{ name, value string }

type tokenParams []tokenParam

func (p *tokenParams) set(name, value string) {
	for i := range *p {
		if (*p)[i].name == name {
			(*p)[i].value = value
			return
		}
	}
	*p = append(*p, tokenParam{name, value})
}

func (p *tokenParams) drop(name string) {
	out := (*p)[:0]
	for _, x := range *p {
		if x.name != name {
			out = append(out, x)
		}
	}
	*p = out
}

func (rt *Runtime) refresh(ctx context.Context, org, connector string, c map[string]any) error {
	// one snapshot of the account for the whole refresh: the token_url, the credentials sent and the tokens stored
	// all belong to it, and the store is refused when the account changed meanwhile (contract 0082 §5)
	ctx, snap, err := rt.withAccount(ctx, org, connector)
	if err != nil {
		return err
	}
	auth := meta.AsMap(c["auth"])
	grant := grantOf(auth)
	// a consent connector refreshes through the client that obtained its token (contract 0090 §5): the connection's
	// pinned app after a consent, else the connector's own client_id and client_secret (pasted tokens)
	var app *oauthApp
	if def := consentOf(c); def != nil && grant == "refresh_token" {
		a, ok, err := rt.issuingApp(ctx, org, connector, c, def)
		if err != nil {
			return storeErr(err)
		}
		if !ok {
			return errors.New("the OAuth client that issued the token is not available (client_id is not set, or the app changed)")
		}
		if a.Source == AppHost { // the host holds the client secret and talks to the vendor (contract 0090 §3.3)
			refreshTok, have, err := rt.authValue(ctx, org, connector, "refresh_token")
			if err != nil {
				return storeErr(err)
			}
			if !have || refreshTok == "" {
				return fmt.Errorf("%w: %s.refresh_token is not set", ErrNeedsAuth, connector)
			}
			ans, err := rt.Apps.Host.refresh(ctx, a.Name, org, connector, refreshTok)
			if err != nil {
				return err
			}
			return rt.storeRefreshed(ctx, org, connector, c, snap, refreshTok, ans)
		}
		app = &a
	}
	tokenURL, err := rt.tokenURL(ctx, org, connector, c)
	if err != nil {
		return err
	}
	u, err := url.Parse(tokenURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("auth.token_url must be an https URL")
	}
	// the token request carries the client secret, the refresh token or an assertion: like any secret it goes only to
	// a declared host (contract 0017 §5), an account host resolved with the org's value included (contract 0082 §6). A
	// company connector always declares hosts:; a catalogue one is held to them when it does, and a token_url whose
	// host is templated must declare them (contract 0084 §1).
	_, declared := meta.HostsDeclared(c)
	hosts, err := rt.hostsFor(ctx, org, connector, c)
	if err != nil {
		return err
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(meta.URLAuthority(meta.Str(auth, "token_url")), "{") && !declared {
		return fmt.Errorf("%w: auth.token_url templates its host without hosts:", ErrHostRefused)
	}
	if declared || meta.IsCompanyConnector(connector) {
		if !hosts.allowed[host] {
			return fmt.Errorf("%w: auth.token_url host %s is not in hosts", ErrHostRefused, host)
		}
	}
	// contract 0079 §2: a refresh is a request like any other, so it never reaches a host of another environment
	env, err := rt.Environment(ctx, org, connector, c)
	if errors.Is(err, ErrEnvironmentGone) {
		return err
	}
	if err != nil { // the environment could not be read (a database error): try again later, the token is fine
		return &CallError{Message: "connector environment: " + err.Error(), Retryable: true}
	}
	if h := strings.ToLower(u.Hostname()); foreignHost(c, env, h) {
		return fmt.Errorf("%w: auth.token_url host %s belongs to another environment than %s", ErrEnvironmentHost, h, env.Name)
	}
	scrub, err := rt.Scrubber(ctx, org, connector)
	if err != nil {
		return storeErr(err)
	}
	sec := secretFields(c)
	set := settings(c)
	need := func(f string) (string, error) {
		v, ok, err := rt.authValue(ctx, org, connector, f)
		if err != nil {
			return "", storeErr(err)
		}
		if !ok || v == "" {
			return "", fmt.Errorf("%w: %s.%s is not set", ErrNeedsAuth, connector, f)
		}
		return v, nil
	}
	privateKey := strings.TrimPrefix(meta.Str(meta.AsMap(auth["assertion"]), "key"), "auth.")
	// fill renders a token template: {auth.<field>} (secret fields only where secretOK, never the assertion key) and
	// {settings.<name>}
	fill := func(tpl string, secretOK bool) (string, error) {
		var failed error
		out := placeholder.ReplaceAllStringFunc(tpl, func(ph string) string {
			head, name, _ := strings.Cut(ph[1:len(ph)-1], ".")
			switch head {
			case "auth":
				if privateKey != "" && name == privateKey {
					failed = fmt.Errorf("%w: the assertion key %s never leaves the kernel", ErrKeySent, name)
					return ""
				}
				if sec[name] && !secretOK {
					failed = fmt.Errorf("%w: the secret %s may not be sent there", ErrHostRefused, name)
					return ""
				}
				v, err := need(name)
				if err != nil {
					failed = err
				}
				return v
			case "settings":
				if v, ok := set[name]; ok && v != nil {
					return fmt.Sprint(v)
				}
				return ""
			}
			failed = fmt.Errorf("unknown placeholder %s in the token request", ph)
			return ""
		})
		return out, failed
	}
	var params tokenParams
	refreshTok := ""
	switch grant {
	case "refresh_token":
		if refreshTok, err = need("refresh_token"); err != nil {
			return err
		}
		params.set("grant_type", "refresh_token")
		params.set("refresh_token", refreshTok)
	case "client_credentials":
		params.set("grant_type", "client_credentials")
	case "jwt_bearer":
		jwt, err := rt.assertion(ctx, org, connector, c, tokenURL, fill, need)
		if err != nil {
			return err
		}
		scrub.Add("assertion", jwt)
		params.set("grant_type", jwtBearerGrant)
		params.set("assertion", jwt)
	default:
		return fmt.Errorf("auth.grant %q is not refresh_token, client_credentials or jwt_bearer", grant)
	}
	for _, k := range []string{"scope", "audience", "resource"} {
		if tpl := meta.Str(auth, k); tpl != "" {
			v, err := fill(tpl, false)
			if err != nil {
				return err
			}
			if v != "" {
				params.set(k, v)
			}
		}
	}
	headers := map[string]string{}
	switch ca := meta.Str(auth, "client_auth"); ca {
	case "", "post":
		if app != nil {
			params.set("client_id", app.ClientID)
			if app.ClientSecret != "" {
				params.set("client_secret", app.ClientSecret)
			}
			break
		}
		id, err := need("client_id")
		if err != nil {
			return err
		}
		params.set("client_id", id)
		if s, ok, _ := rt.authValue(ctx, org, connector, "client_secret"); ok && s != "" {
			params.set("client_secret", s)
		}
	case "basic":
		var id, secret string
		if app != nil {
			id, secret = app.ClientID, app.ClientSecret
		} else {
			if id, err = need("client_id"); err != nil {
				return err
			}
			if secret, err = need("client_secret"); err != nil {
				return err
			}
		}
		// RFC 6749 §2.3.1: each part form-encoded before base64
		cred := base64.StdEncoding.EncodeToString([]byte(url.QueryEscape(id) + ":" + url.QueryEscape(secret)))
		headers["Authorization"] = "Basic " + cred
		scrub.Add("client_secret", cred)
	case "none":
	default:
		return fmt.Errorf("auth.client_auth %q is not post, basic or none", ca)
	}
	extra := meta.AsMap(auth["token_params"])
	for _, k := range sortedKeys(extra) {
		if extra[k] == nil {
			params.drop(k)
			continue
		}
		v, err := fill(fmt.Sprint(extra[k]), true)
		if err != nil {
			return err
		}
		params.set(k, v)
	}
	var body []byte
	if meta.Str(auth, "token_body") == "json" {
		obj := map[string]string{}
		for _, p := range params {
			obj[p.name] = p.value
		}
		if body, err = json.Marshal(obj); err != nil {
			return err
		}
		headers["Content-Type"] = "application/json"
	} else {
		form := url.Values{}
		for _, p := range params {
			form.Set(p.name, p.value)
		}
		body = []byte(form.Encode())
		headers["Content-Type"] = "application/x-www-form-urlencoded"
	}
	th := meta.AsMap(auth["token_headers"])
	for _, k := range sortedKeys(th) {
		v, err := fill(fmt.Sprint(th[k]), true)
		if err != nil {
			return err
		}
		headers[k] = v
	}
	// token_sign: the auth.sign shape over the token request (SNAP BI's B2B token, contract 0084 §1)
	if spec := parseSign(auth["token_sign"]); spec != nil {
		out := &Rendered{Method: http.MethodPost, URL: u.String(), Headers: headers, BodyBytes: body}
		authFn := func(field string) (string, bool, error) {
			if privateKey != "" && field == privateKey && field != strings.TrimPrefix(spec.key, "auth.") {
				return "", false, fmt.Errorf("%w: auth.token_sign would send the assertion key %s", ErrKeySent, field)
			}
			v, have, err := rt.authValue(ctx, org, connector, field)
			if err != nil || !have {
				return "", false, err
			}
			return v, true, nil
		}
		if err := signRequest(spec, out, u.EscapedPath(), authFn, set); err != nil {
			return err
		}
		headers = out.Headers
	}
	for k, v := range headers {
		if strings.ContainsAny(k+v, "\r\n") {
			return fmt.Errorf("%w: token request header %s has a line break", ErrConfig, k)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(string(body)))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrConfig, err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Accept", "application/json")
	var refuse func(string) bool
	if env != nil {
		refuse = envRefusal(c, env.Name)
	}
	// a company connector and an any_domain host dial through the public policy (contract 0082 §4)
	public := meta.IsCompanyConnector(connector) || hosts.anyDomain[host]
	cl, _ := rt.clientFor(public, true, host, nil, false, refuse) // without a certificate it never fails
	resp, err := cl.Do(req)
	if err != nil {
		msg := scrub.String(err.Error())
		switch {
		case (errors.Is(err, ErrEgressRefused) && public) || errors.Is(err, ErrEnvironmentHost):
			return &scrubbedErr{msg: msg, err: err}
		case errors.Is(err, ErrEgressRefused), errors.Is(err, ErrHostRefused):
			return errors.New(msg)
		}
		return fmt.Errorf("%w: %s", ErrTokenUnavailable, msg)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if resp.StatusCode == 429 || resp.StatusCode >= 500 {
		return fmt.Errorf("%w: HTTP %d: %s", ErrTokenUnavailable, resp.StatusCode, cut(scrub.String(string(raw))))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := cut(scrub.String(string(raw)))
		if app != nil && app.ClientSecret != "" {
			// a site app's client secret is not a connector secret, so the scrubber does not know it: drop it by value
			msg = strings.ReplaceAll(msg, app.ClientSecret, "[redacted:client_secret]")
		}
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
	}
	var answer any
	if err := json.Unmarshal(raw, &answer); err != nil {
		return errors.New("the token answer is not JSON")
	}
	return rt.storeAnswer(ctx, org, connector, c, snap, refreshTok, answer, meta.AsMap(auth["token_response"]))
}

// storeRefreshed stores a host app's refresh answer (contract 0090 §3.3) like any token answer.
func (rt *Runtime) storeRefreshed(ctx context.Context, org, connector string, c map[string]any, snap *accountSnap, refreshTok string, tok tokenAnswer) error {
	answer := map[string]any{"access_token": tok.AccessToken}
	if tok.RefreshToken != "" {
		answer["refresh_token"] = tok.RefreshToken
	}
	if tok.ExpiresIn > 0 {
		answer["expires_in"] = strconv.FormatInt(tok.ExpiresIn, 10)
	}
	return rt.storeAnswer(ctx, org, connector, c, snap, refreshTok, answer, nil)
}

// storeAnswer stores a token answer bound to the account snapshot the token step started with: the access token, a
// rotated refresh token and the expiry, read through token_response's paths (contract 0084 §1, §3).
func (rt *Runtime) storeAnswer(ctx context.Context, org, connector string, c map[string]any, snap *accountSnap, refreshTok string, answer any, tr map[string]any) error {
	path := func(key, def string) string {
		if p := meta.Str(tr, key); p != "" {
			return p
		}
		return def
	}
	access := answerText(answer, path("access_token", "access_token"))
	if access == "" {
		return errors.New("the token answer has no access_token")
	}
	const by = "system:oauth2"
	if err := rt.Secrets.Obtain(ctx, org, connector, "access_token", access, by, snap.account); err != nil {
		return storeErr(err)
	}
	if nr := answerText(answer, path("refresh_token", "refresh_token")); nr != "" && nr != refreshTok && fieldDeclared(c, "refresh_token") {
		if err := rt.Secrets.Obtain(ctx, org, connector, "refresh_token", nr, by, snap.account); err != nil {
			return storeErr(err)
		}
		if rt.Secrets.Driver() != "db" {
			// env, file and vault cannot be written: the rotated refresh token lives in this instance's memory and a
			// restart reads the old one (contract 0084 §3); the owner updates the binding
			store.Audit(context.WithoutCancel(ctx), rt.DB, org, "connector:"+connector, "connector.oauth2_rotation_memory_only", "connector/"+connector,
				"the vendor rotated the refresh token; update its binding for driver "+rt.Secrets.Driver()+" before a restart", map[string]any{"code": "oauth2_rotation_memory_only"})
		}
	}
	var exp time.Time
	now := rt.now()
	if p := meta.Str(tr, "expires_at"); p != "" {
		if t, ok := parseExpiry(answerText(answer, p)); ok && t.After(now) {
			exp = t // an expiry in the past is unknown: the token is used until the vendor refuses it
		}
	}
	if exp.IsZero() {
		if n, err := strconv.ParseInt(answerText(answer, path("expires_in", "expires_in")), 10, 64); err == nil && n > 0 {
			life := maxTokenLife
			if n < int64(maxTokenLife/time.Second) {
				life = time.Duration(n) * time.Second
			}
			exp = now.Add(life)
		} else if err != nil && strings.Trim(answerText(answer, path("expires_in", "expires_in")), "0123456789") == "" &&
			answerText(answer, path("expires_in", "expires_in")) != "" {
			exp = now.Add(maxTokenLife) // digits too many for int64: a year
		}
	}
	if exp.After(now.Add(maxTokenLife)) {
		exp = now.Add(maxTokenLife)
	}
	if fieldDeclared(c, "expires_at") {
		if !exp.IsZero() {
			return storeErr(rt.Secrets.Obtain(ctx, org, connector, "expires_at", exp.UTC().Format(time.RFC3339), by, snap.account))
		}
		// an answer without an expiry: the old one belongs to the old token
		if _, had, _ := rt.Secrets.Value(ctx, org, connector, "expires_at"); had {
			return storeErr(rt.Secrets.Discard(ctx, org, connector, "expires_at", by))
		}
	}
	return nil
}

// answerText reads a dotted path of a JSON answer as text: a string as is, a whole number without a fraction.
func answerText(v any, path string) string {
	for _, k := range strings.Split(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return ""
		}
		v = m[k]
	}
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	}
	return ""
}

// fieldDeclared says the connector declares an auth field of that name.
func fieldDeclared(c map[string]any, name string) bool {
	for _, x := range meta.AsList(meta.AsMap(c["auth"])["fields"]) {
		if meta.Str(meta.AsMap(x), "name") == name {
			return true
		}
	}
	return false
}

// scrubbedErr keeps err in the chain (errors.Is) while showing only the scrubbed text.
type scrubbedErr struct {
	msg string
	err error
}

func (e *scrubbedErr) Error() string { return e.msg }
func (e *scrubbedErr) Unwrap() error { return e.err }
