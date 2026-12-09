package connectors

// The OAuth app registry (contract 0090 §3): where a consent connector's client id and secret come from. Three
// sources, picked in this order at start: the owner's own fields, the installation's app (the environment, then
// system.rk oauth_apps), the host's app. A connection remembers its source, so the refresh uses the same client.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// App sources (contract 0090 §3).
const (
	AppOwner = "owner"
	AppSite  = "site"
	AppHost  = "host"
)

// Environment of the registry, set by whoever runs the kernel (a company's files never set it).
const (
	OAuthHostEnv      = "RANGKA_OAUTH_HOST"
	OAuthHostTokenEnv = "RANGKA_OAUTH_HOST_TOKEN"
	OAuthHostAppsEnv  = "RANGKA_OAUTH_HOST_APPS"
	oauthAppEnvPrefix = "RANGKA_OAUTH_APP_"
)

// OAuthApps is the registry's configuration from the environment.
type OAuthApps struct {
	// Getenv reads RANGKA_OAUTH_APP_<APP>_CLIENT_ID / _CLIENT_SECRET (os.Getenv when nil).
	Getenv func(string) string
	// Host is the host's OAuth service (RANGKA_OAUTH_HOST); nil = no host apps.
	Host *OAuthHost
}

// OAuthHost is the host's OAuth service (contract 0090 §3.3): it holds the client secret, the kernel holds the state
// and the PKCE verifier.
type OAuthHost struct {
	URL, Token string
	Apps       map[string]bool
	HTTP       *http.Client // nil = 15 s, no redirects
}

// OAuthHostFromEnv reads RANGKA_OAUTH_HOST, RANGKA_OAUTH_HOST_TOKEN and RANGKA_OAUTH_HOST_APPS; nil when the host is
// not set. A host URL that is not https, or one without a token or apps, is a start error.
func OAuthHostFromEnv(getenv func(string) string) (*OAuthHost, error) {
	raw := strings.TrimSpace(getenv(OAuthHostEnv))
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" {
		return nil, fmt.Errorf("%s must be an https URL", OAuthHostEnv)
	}
	h := &OAuthHost{URL: strings.TrimSuffix(raw, "/"), Token: getenv(OAuthHostTokenEnv), Apps: map[string]bool{}}
	for _, a := range strings.Split(getenv(OAuthHostAppsEnv), ",") {
		if a = strings.TrimSpace(a); a != "" {
			h.Apps[a] = true
		}
	}
	if h.Token == "" || len(h.Apps) == 0 {
		return nil, fmt.Errorf("%s is set: set %s and %s too", OAuthHostEnv, OAuthHostTokenEnv, OAuthHostAppsEnv)
	}
	return h, nil
}

// oauthApp is the client a consent or refresh uses. A host app has no client id or secret in the kernel.
type oauthApp struct {
	Source, Name, ClientID, ClientSecret string
}

// fingerprint ties a state and a connection to the client: a code or refresh token is used only with the client
// that obtained it (§4 step 6, §5).
func (a oauthApp) fingerprint() string {
	return sha256Hex(a.Source + "|" + a.Name + "|" + a.ClientID)
}

func (r OAuthApps) getenv(k string) string {
	if r.Getenv != nil {
		return r.Getenv(k)
	}
	return os.Getenv(k)
}

// resolveApp picks the first available source: owner, site, host (§3).
func (rt *Runtime) resolveApp(ctx context.Context, org, connector string, c map[string]any, def *consentDef) (oauthApp, bool, error) {
	for _, src := range []string{AppOwner, AppSite, AppHost} {
		app, ok, err := rt.appFor(ctx, org, connector, c, def, src, def.App)
		if err != nil || ok {
			return app, ok, err
		}
	}
	return oauthApp{}, false, nil
}

// appFor resolves one source. The site and host sources serve catalogue connectors that name consent.app only.
func (rt *Runtime) appFor(ctx context.Context, org, connector string, c map[string]any, def *consentDef, source, name string) (oauthApp, bool, error) {
	switch source {
	case AppOwner:
		if rt.Secrets == nil {
			return oauthApp{}, false, nil
		}
		id, have, err := rt.Secrets.Value(ctx, org, connector, "client_id")
		if err != nil || !have {
			return oauthApp{}, false, err
		}
		secret, _, err := rt.Secrets.Value(ctx, org, connector, "client_secret")
		if err != nil {
			return oauthApp{}, false, err
		}
		return oauthApp{Source: AppOwner, ClientID: id, ClientSecret: secret}, true, nil
	case AppSite:
		if name == "" || name != def.App || meta.IsCompanyConnector(connector) {
			return oauthApp{}, false, nil
		}
		app, ok := rt.siteApp(ctx, connector, name)
		return app, ok, nil
	case AppHost:
		h := rt.Apps.Host
		if name == "" || name != def.App || meta.IsCompanyConnector(connector) || h == nil || !h.Apps[name] {
			return oauthApp{}, false, nil
		}
		return oauthApp{Source: AppHost, Name: name}, true, nil
	}
	return oauthApp{}, false, nil
}

// siteApp is the installation's app (§3.2): the environment wins over system.rk oauth_apps, whose client_secret must
// be a ${VAR} reference (a literal reads as unset, so the app is unavailable).
func (rt *Runtime) siteApp(ctx context.Context, connector, name string) (oauthApp, bool) {
	env := oauthAppEnvPrefix + strings.ToUpper(name)
	if id := rt.Apps.getenv(env + "_CLIENT_ID"); id != "" {
		return oauthApp{Source: AppSite, Name: name, ClientID: id, ClientSecret: rt.Apps.getenv(env + "_CLIENT_SECRET")}, true
	}
	m, ok := meta.AsMap(rt.Reg().SystemConfig("oauth_apps"))[name].(map[string]any)
	if !ok || rt.Secrets == nil {
		return oauthApp{}, false
	}
	if list, has := m["connectors"]; has {
		allowed := false
		for _, x := range meta.AsList(list) {
			allowed = allowed || x == connector
		}
		if !allowed {
			return oauthApp{}, false
		}
	}
	id, ok := rt.Secrets.Resolve(ctx, meta.Str(m, "client_id"), "oauth_apps "+name+".client_id")
	if !ok {
		return oauthApp{}, false
	}
	app := oauthApp{Source: AppSite, Name: name, ClientID: id}
	if raw, has := m["client_secret"]; has {
		s, _ := raw.(string)
		if !strings.HasPrefix(s, "${") || !strings.HasSuffix(s, "}") {
			if rt.Log != nil {
				rt.Log("oauth apps: oauth_apps.%s.client_secret is not a ${VAR} reference; the app is unavailable", name)
			}
			return oauthApp{}, false
		}
		v, ok := rt.Secrets.Resolve(ctx, s, "oauth_apps "+name+".client_secret")
		if !ok {
			return oauthApp{}, false
		}
		app.ClientSecret = v
	}
	return app, true
}

// issuingApp is the client that obtained the connector's tokens: the connection's pinned source when it was
// connected through consent, else the owner's fields (pasted tokens, today's path). ok is false when that client is
// gone or changed (§5).
func (rt *Runtime) issuingApp(ctx context.Context, org, connector string, c map[string]any, def *consentDef) (oauthApp, bool, error) {
	row, err := rt.connection(ctx, org, connector)
	if err != nil {
		return oauthApp{}, false, err
	}
	if row == nil {
		return rt.appFor(ctx, org, connector, c, &consentDef{}, AppOwner, "")
	}
	if def == nil && row.Source != AppOwner {
		return oauthApp{}, false, nil // the connector no longer declares consent: its shared app is gone too
	}
	if def == nil {
		def = &consentDef{}
	}
	app, ok, err := rt.appFor(ctx, org, connector, c, def, row.Source, row.Name)
	if err != nil || !ok {
		return oauthApp{}, false, err
	}
	if app.fingerprint() != row.ClientHash {
		return oauthApp{}, false, nil
	}
	return app, true, nil
}

// ---- the host's OAuth service (§3.3) ----

const hostTimeout = 15 * time.Second

func (h *OAuthHost) client() *http.Client {
	base := h.HTTP
	if base == nil {
		base = &http.Client{}
	}
	c := *base
	c.Timeout = hostTimeout
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return errors.New("the host does not redirect") }
	return &c
}

// post sends one JSON request to the host with the tenant's bearer token and decodes a JSON answer into out.
func (h *OAuthHost) post(ctx context.Context, path string, body, out any) (int, error) {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL+path, bytes.NewReader(b))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.Token)
	resp, err := h.client().Do(req)
	if err != nil {
		return 0, fmt.Errorf("%w: host unreachable", errTokenUnavailable)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if resp.StatusCode == 429 || resp.StatusCode >= 500 {
		return resp.StatusCode, fmt.Errorf("%w: host status %d", errTokenUnavailable, resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp.StatusCode, fmt.Errorf("host refused (status %d%s)", resp.StatusCode, oauthErrorOf(raw))
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, errors.New("the host's answer is not JSON")
		}
	}
	return resp.StatusCode, nil
}

// authorize asks the host for the consent URL (§3.3 step 1). The answer must point at the connector's authorization
// host, over https.
func (h *OAuthHost) authorize(ctx context.Context, app, org, connector string, def *consentDef, authURL, challenge, state, returnURI string) (string, *ConsentError) {
	var out struct {
		AuthorizeURL string `json:"authorize_url"`
	}
	_, err := h.post(ctx, "/v1/connector-oauth/authorize", map[string]any{"app": app, "org": org, "connector": connector, "scopes": def.Scopes,
		"params": def.Params, "authorize_url": authURL, "code_challenge": challenge, "code_challenge_method": "S256", "state": state, "return_uri": returnURI}, &out)
	if err != nil {
		return "", consentErr(502, "oauth_unavailable", "Rangka Cloud sedang tidak bisa memulai persetujuan. Coba lagi sebentar.", "host authorize: "+err.Error())
	}
	u, perr := url.Parse(out.AuthorizeURL)
	if perr != nil || u.Scheme != "https" || u.User != nil || strings.ToLower(u.Hostname()) != meta.URLHost(authURL) {
		return "", consentErr(502, "oauth_unavailable", "Rangka Cloud sedang tidak bisa memulai persetujuan. Coba lagi sebentar.", "host authorize: the answer is not the connector's authorization host")
	}
	return out.AuthorizeURL, nil
}

// exchange redeems a handoff for the vendor's token answer (§3.3 step 3).
func (h *OAuthHost) exchange(ctx context.Context, handoff, state, verifier, org, connector string) (tokenAnswer, error) {
	var raw json.RawMessage
	if _, err := h.post(ctx, "/v1/connector-oauth/exchange", map[string]any{"handoff": handoff, "state": state, "code_verifier": verifier,
		"org": org, "connector": connector}, &raw); err != nil {
		return tokenAnswer{}, err
	}
	return parseTokenAnswer(raw)
}

// refresh refreshes a token of a host app (§3.3 step 4).
func (h *OAuthHost) refresh(ctx context.Context, app, org, connector, refreshToken string) (tokenAnswer, error) {
	var raw json.RawMessage
	if _, err := h.post(ctx, "/v1/connector-oauth/refresh", map[string]any{"app": app, "org": org, "connector": connector, "refresh_token": refreshToken}, &raw); err != nil {
		return tokenAnswer{}, err
	}
	return parseTokenAnswer(raw)
}

// revoke asks the host to revoke a token of a host app (§3.3 step 5).
func (h *OAuthHost) revoke(ctx context.Context, app, org, connector, token, hint string) error {
	_, err := h.post(ctx, "/v1/connector-oauth/revoke", map[string]any{"app": app, "org": org, "connector": connector, "token": token, "token_type_hint": hint}, nil)
	return err
}
