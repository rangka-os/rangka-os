package meta

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// ConsentReservedParams are the authorization parameters the kernel sends itself (contract 0090 §1): auth.consent.params
// cannot set them.
var ConsentReservedParams = []string{"response_type", "client_id", "redirect_uri", "state", "scope", "code_challenge", "code_challenge_method"}

// ConsentFields are the auth fields a consent connector declares, all required: false; the three credentials secret.
var ConsentFields = []string{"client_id", "client_secret", "access_token", "refresh_token"}

var consentPlaceholder = regexp.MustCompile(`\{([^{}]*)\}`)

// Consent is a connector's auth.consent (contract 0090 §1), nil when it has none.
func Consent(c map[string]any) map[string]any {
	cs, _ := asMap(c["auth"])["consent"].(map[string]any)
	return cs
}

// ConsentHosts are the hosts a consent connector may talk to: hosts:, else experimental.hosts (0017 §5), lower case.
func ConsentHosts(c map[string]any) ([]string, bool) {
	raw, ok := c["hosts"].([]any)
	if !ok {
		raw, ok = asMap(c["experimental"])["hosts"].([]any)
	}
	var out []string
	for _, h := range raw {
		if s, isStr := h.(string); isStr {
			out = append(out, strings.ToLower(s))
		}
	}
	return out, ok
}

// consent is contract 0090 §1 and §7 (check_consent in rangka_validate.py): auth.consent on an oauth2 refresh-token
// connector, every consent URL on a declared host, well-formed scopes, no kernel-owned parameter, the four OAuth fields
// optional (the credentials secret), and no shared app for a company connector.
func (v *validator) consent(cn string, d *rk.Doc, c map[string]any) {
	cs := Consent(c)
	if cs == nil {
		return
	}
	auth := asMap(c["auth"])
	if auth["type"] != "oauth2" {
		v.rep.extra("error", d.Path, "auth/consent", "oauth_consent_invalid", `auth.consent needs auth.type: oauth2 (contract 0090 §1)`)
	}
	if g, has := auth["grant"]; has && g != "refresh_token" {
		v.rep.extra("error", d.Path, "auth/grant", "oauth_consent_invalid", fmt.Sprintf(`auth.consent needs the refresh_token grant, not "%s" (contract 0090 §1)`, pyStr(g)))
	}
	au, _ := cs["authorize_url"].(string)
	if strings.ContainsAny(au, "?#") {
		v.rep.extra("error", d.Path, "auth/consent/authorize_url", "oauth_consent_invalid", `auth.consent.authorize_url has a query string or fragment: put parameters in auth.consent.params (contract 0090 §1)`)
	}
	if _, has := cs["app"]; has && IsCompanyConnector(cn) {
		v.rep.extra("error", d.Path, "auth/consent/app", "oauth_consent_app", fmt.Sprintf(`company connector "%s" cannot name auth.consent.app: a company connector uses the owner's own OAuth app (contract 0090 §3)`, cn))
	}
	fields := map[string]map[string]any{}
	index := map[string]int{}
	for i, x := range asList(auth["fields"]) {
		f := asMap(x)
		if n, ok := f["name"].(string); ok {
			if _, seen := fields[n]; !seen {
				fields[n], index[n] = f, i
			}
		}
	}
	if au != "" {
		rest := au
		if i := strings.Index(rest, "://"); i >= 0 {
			rest = rest[i+3:]
		}
		hostPart, path := rest, ""
		if i := strings.IndexAny(rest, "/?#"); i >= 0 {
			hostPart, path = rest[:i], rest[i:]
		}
		if strings.Contains(hostPart, "{") {
			v.rep.extra("error", d.Path, "auth/consent/authorize_url", "oauth_consent_placeholder", `auth.consent.authorize_url has a placeholder in its host: write the vendor's host (contract 0090 §1)`)
		}
		for _, m := range consentPlaceholder.FindAllStringSubmatch(path, -1) {
			name, ok := strings.CutPrefix(m[1], "auth.")
			f, declared := fields[name]
			if !ok || !declared || f["secret"] == true {
				v.rep.extra("error", d.Path, "auth/consent/authorize_url", "oauth_consent_placeholder", fmt.Sprintf(`auth.consent.authorize_url placeholder {%s} must be {auth.<field>} of a declared auth field that is not secret (contract 0090 §1)`, m[1]))
			}
		}
	}
	hosts, declared := ConsentHosts(c)
	if !declared {
		v.rep.extra("error", d.Path, "auth/consent", "oauth_consent_host", fmt.Sprintf(`connector "%s" declares auth.consent without hosts: list the authorize, token, userinfo and revoke hosts (contract 0090 §1)`, cn))
	} else {
		for _, u := range []struct{ where, name string }{{"auth/token_url", "auth.token_url"}, {"auth/consent/authorize_url", "auth.consent.authorize_url"},
			{"auth/consent/userinfo/url", "auth.consent.userinfo.url"}, {"auth/consent/revoke_url", "auth.consent.revoke_url"}} {
			var raw any
			switch u.where {
			case "auth/token_url":
				raw = auth["token_url"]
			case "auth/consent/userinfo/url":
				raw = asMap(cs["userinfo"])["url"]
			default:
				raw = cs[strings.TrimPrefix(u.where, "auth/consent/")]
			}
			s, ok := raw.(string)
			if !ok || s == "" {
				continue
			}
			host := URLHost(s)
			if strings.Contains(host, "{") || contains(hosts, host) {
				continue
			}
			v.rep.extra("error", d.Path, u.where, "oauth_consent_host", fmt.Sprintf(`%s sends the consent to %s, which is not in hosts (%s) (contract 0090 §1)`, u.name, host, strings.Join(hosts, ", ")))
		}
	}
	sep := " "
	if s, ok := cs["scope_separator"].(string); ok && s != "" {
		sep = s
	}
	seen := map[string]bool{}
	for i, x := range asList(cs["scopes"]) {
		s, ok := x.(string)
		if !ok || s == "" || strings.ContainsAny(s, " \t\r\n") || strings.Contains(s, sep) {
			v.rep.extra("error", d.Path, fmt.Sprintf("auth/consent/scopes/%d", i), "oauth_consent_scopes", fmt.Sprintf(`auth.consent scope "%s" is empty or has whitespace or the separator (contract 0090 §1)`, pyStr(x)))
			continue
		}
		if seen[s] {
			v.rep.extra("error", d.Path, fmt.Sprintf("auth/consent/scopes/%d", i), "oauth_consent_scopes", fmt.Sprintf(`auth.consent scope "%s" appears twice (contract 0090 §1)`, s))
		}
		seen[s] = true
	}
	params := asMap(cs["params"])
	for _, k := range sortedKeysM(params) {
		if contains(ConsentReservedParams, k) {
			v.rep.extra("error", d.Path, "auth/consent/params/"+k, "oauth_consent_params", fmt.Sprintf(`auth.consent.params sets %s, which the kernel sends itself (contract 0090 §1)`, k))
		} else if s, ok := params[k].(string); ok && strings.Contains(s, "{") {
			v.rep.extra("error", d.Path, "auth/consent/params/"+k, "oauth_consent_params", fmt.Sprintf(`auth.consent.params.%s has a placeholder: parameters are literal text (contract 0090 §1)`, k))
		}
	}
	for _, n := range ConsentFields {
		f, ok := fields[n]
		if !ok {
			v.rep.extra("error", d.Path, "auth/fields", "oauth_consent_fields", fmt.Sprintf(`auth.consent needs auth field "%s" (contract 0090 §1)`, n))
			continue
		}
		at := fmt.Sprintf("auth/fields/%d", index[n])
		if f["required"] != false {
			v.rep.extra("error", d.Path, at, "oauth_consent_fields", fmt.Sprintf(`auth field "%s" must be required: false: with a shared OAuth app the owner sets none of it (contract 0090 §1)`, n))
		}
		if n != "client_id" && f["secret"] != true {
			v.rep.extra("error", d.Path, at, "oauth_consent_fields", fmt.Sprintf(`auth field "%s" must be secret: true (contract 0090 §1)`, n))
		}
	}
	if cs["pkce"] == false {
		v.rep.extra("warn", d.Path, "auth/consent/pkce", "oauth_consent_no_pkce", `auth.consent.pkce is false: the code is not bound to this kernel; use it only for a vendor that refuses PKCE (contract 0090 §1)`)
	}
}

// oauthApps is contract 0090 §3.2 for system.rk oauth_apps (check_oauth_apps in rangka_validate.py): client_secret is
// a ${VAR} reference, no value reads a platform variable, and connectors: names connectors.
func (v *validator) oauthApps() {
	conns := v.reg.Connectors
	d := v.reg.Site.Docs["system.rk"]
	if d == nil {
		return
	}
	apps := asMap(asMap(d.Data)["oauth_apps"])
	for _, app := range sortedKeysM(apps) {
		a, ok := apps[app].(map[string]any)
		if !ok {
			continue
		}
		for _, key := range []string{"client_id", "client_secret"} {
			raw, has := a[key]
			var m []string
			if s, isStr := raw.(string); isStr {
				m = secretRef.FindStringSubmatch(s)
			}
			where := "oauth_apps/" + app + "/" + key
			switch {
			case m != nil && PlatformEnv(m[1]):
				v.rep.extra("error", d.Path, where, "platform_env", fmt.Sprintf(`oauth_apps.%s.%s reads ${%s}, a variable of the platform (RANGKA_*, RAKA_*, DATABASE_URL, PG*, VAULT_*, AWS_*, ...): bind a variable of your own (contract 0017 §2)`, app, key, m[1]))
			case key == "client_secret" && has && m == nil:
				v.rep.extra("error", d.Path, where, "secret_literal", fmt.Sprintf(`oauth_apps.%s.client_secret is secret: bind it to a ${VAR} reference, not a literal (contract 0090 §3.2)`, app))
			}
		}
		for i, x := range asList(a["connectors"]) {
			s, ok := x.(string)
			if !ok {
				continue
			}
			if conns[s] == nil {
				v.rep.extra("error", d.Path, fmt.Sprintf("oauth_apps/%s/connectors/%d", app, i), "unknown_connector", fmt.Sprintf(`"%s" is not a connector%s`, s, suggest(s, keys(conns))))
			}
		}
	}
}
