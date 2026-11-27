package meta

import (
	"fmt"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// accountHosts is contract 0082 §3 (check_account_hosts in rangka_validate.py): every hosts: entry is a fixed host or
// a well-formed pattern on a required, non-secret auth field; any_domain is a warning, and an error on a company
// connector; a templated auth.token_url sends its secrets only to a declared pattern. An action URL's templated host
// is checked in secretHosts.
func (v *validator) accountHosts(cn string, d *rk.Doc, c map[string]any) {
	fields := map[string]map[string]any{}
	for _, x := range asList(asMap(c["auth"])["fields"]) {
		if f, ok := x.(map[string]any); ok {
			if n, ok := f["name"].(string); ok {
				if _, seen := fields[n]; !seen {
					fields[n] = f
				}
			}
		}
	}
	// an OAuth2 connector's credentials are secrets: bound to the account, scrubbed, never shown (contract 0082 §5)
	if asMap(c["auth"])["type"] == "oauth2" {
		for i, x := range asList(asMap(c["auth"])["fields"]) {
			f := asMap(x)
			n, _ := f["name"].(string)
			if (n == "access_token" || n == "refresh_token" || n == "client_secret") && f["secret"] != true {
				v.rep.extra("error", d.Path, fmt.Sprintf("auth/fields/%d", i), "oauth2_field_not_secret", fmt.Sprintf(`auth field "%s" of an oauth2 connector must be secret: true: the kernel sends and stores it as a credential (contract 0017 §8, 0082 §5)`, n))
			}
		}
	}
	hosts, declared := c["hosts"].([]any)
	var usable []HostRule
	for i, x := range hosts {
		r := ParseHostEntry(x)
		where := fmt.Sprintf("hosts/%d", i)
		switch r.Code {
		case "":
		case "schema":
			continue
		default:
			v.rep.extra("error", d.Path, where, r.Code, r.Msg)
			continue
		}
		usable = append(usable, r)
		if r.Field == "" {
			continue
		}
		f, ok := fields[r.Field]
		switch {
		case !ok:
			v.rep.extra("error", d.Path, where, "account_host_field", fmt.Sprintf(`host pattern "%s" names auth field "%s", which the connector does not have (contract 0082 §1)`, r.Pattern, r.Field))
		case f["secret"] == true:
			v.rep.extra("error", d.Path, where, "account_host_field", fmt.Sprintf(`host pattern "%s" names secret field "%s": a host is not a secret, and a secret never decides where secrets go (contract 0082 §1)`, r.Pattern, r.Field))
		case f["generate"] == true:
			v.rep.extra("error", d.Path, where, "account_host_field", fmt.Sprintf(`host pattern "%s" names generated field "%s": the owner enters the account (contract 0082 §1)`, r.Pattern, r.Field))
		case f["required"] == false:
			v.rep.extra("error", d.Path, where, "account_host_field", fmt.Sprintf(`host pattern "%s" names optional field "%s": a host field is required (contract 0082 §1)`, r.Pattern, r.Field))
		}
		if r.AnyDomain {
			if IsCompanyConnector(cn) {
				v.rep.extra("error", d.Path, where, "account_host_company", fmt.Sprintf(`company connector "%s" cannot use any_domain: only a reviewed catalogue connector may send keys to a domain the owner types (contract 0082 §4)`, cn))
			} else {
				v.rep.extra("warn", d.Path, where, "account_host_any_domain", fmt.Sprintf(`host pattern "%s" takes the whole host from auth field "%s": keys go to any public domain the owner enters (contract 0082 §4)`, r.Pattern, r.Field))
			}
		}
	}
	tokenURL, _ := asMap(c["auth"])["token_url"].(string)
	if !strings.ContainsAny(tokenURL, "{}") {
		return
	}
	var secret []string
	for n, f := range fields {
		if f["secret"] == true {
			secret = append(secret, n)
		}
	}
	if carriesSecret(tokenURL, secret) {
		v.rep.extra("error", d.Path, "auth/token_url", "secret_misplaced", `auth.token_url puts a secret in the URL: only non-secret auth fields may shape it (contract 0082 §1)`)
	}
	// a templated host must be one of the patterns; a fixed host (a tenant in the path) one of the fixed hosts when
	// hosts: is declared, as the refresh checks it (contract 0033 §2)
	host := URLHost(tokenURL)
	ok := declared && hostTemplateDeclared(host, usable)
	if !strings.Contains(host, "{") {
		ok = !declared
		for _, r := range usable {
			ok = ok || r.Fixed == host
		}
	}
	if !ok {
		v.rep.extra("error", d.Path, "auth/token_url", "secret_host_undeclared", fmt.Sprintf(`auth.token_url sends the client secret and refresh token to %s, which is not in hosts (%s) (contract 0017 §5, 0082 §1)`, host, hostNames(hosts)))
	}
}

// hostTemplateDeclared reports whether a URL's templated host is exactly one of the declared patterns.
func hostTemplateDeclared(host string, rules []HostRule) bool {
	for _, r := range rules {
		if r.Field != "" && r.Template() == host {
			return true
		}
	}
	return false
}

// hostNames lists hosts: as the reports print it.
func hostNames(hosts []any) string {
	names := []string{}
	for _, h := range hosts {
		if m, ok := h.(map[string]any); ok {
			if p, ok := m["pattern"].(string); ok {
				names = append(names, p)
				continue
			}
		}
		names = append(names, pyStr(h))
	}
	return strings.Join(names, ", ")
}
