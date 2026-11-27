package meta

import (
	"fmt"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// oauthKeys are the auth keys of contract 0084 §1, in report order.
var oauthKeys = []string{"grant", "scope", "audience", "resource", "client_auth", "token_body", "token_params", "token_headers",
	"token_sign", "token_response", "assertion"}

var oauthReservedClaims = []string{"aud", "exp", "iat", "iss", "jti", "sub"}

// oauthGrants is contract 0084 §5 (check_oauth_grants in rangka_validate.py): the grant keys of auth.type oauth2, the
// fields each grant needs, the token fields the kernel writes, the placeholders of the token request and the
// assertion, and the assertion key (secret, never sent). A connector that uses none of the keys is left as before.
func (v *validator) oauthGrants(d *rk.Doc, c map[string]any) {
	auth := asMap(c["auth"])
	if auth == nil {
		return
	}
	used := false
	for _, k := range oauthKeys {
		if _, ok := auth[k]; ok {
			used = true
		}
	}
	if !used {
		return
	}
	if auth["type"] != "oauth2" {
		for _, k := range oauthKeys {
			if _, ok := auth[k]; ok {
				v.rep.extra("error", d.Path, "auth/"+k, "oauth2_grant_invalid", fmt.Sprintf("auth.%s is for auth.type oauth2 (contract 0084 §1)", k))
			}
		}
		return
	}
	fields := map[string]map[string]any{}
	for _, x := range asList(auth["fields"]) {
		if f := asMap(x); f != nil {
			if n, ok := f["name"].(string); ok {
				fields[n] = f
			}
		}
	}
	setNames := map[string]bool{}
	for _, x := range asList(c["settings"]) {
		if n, ok := asMap(x)["name"].(string); ok {
			setNames[n] = true
		}
	}
	secret := func(n string) bool { return fields[n] != nil && fields[n]["secret"] == true }
	grant, _ := auth["grant"].(string)
	if grant == "" {
		grant = "refresh_token"
	}
	ca, _ := auth["client_auth"].(string)
	if ca == "" {
		ca = "post"
	}
	_, hasAssertion := auth["assertion"]
	if hasAssertion && grant != "jwt_bearer" {
		v.rep.extra("error", d.Path, "auth/assertion", "oauth2_grant_invalid", "auth.assertion is for grant jwt_bearer (contract 0084 §2)")
	}
	if grant == "jwt_bearer" && !hasAssertion {
		v.rep.extra("error", d.Path, "auth/grant", "oauth2_grant_invalid", "grant jwt_bearer needs auth.assertion (contract 0084 §2)")
	}
	var need []string
	if grant == "refresh_token" {
		need = append(need, "refresh_token")
	}
	if ca == "post" || ca == "basic" {
		need = append(need, "client_id")
	}
	if ca == "basic" || (grant == "client_credentials" && ca == "post") {
		need = append(need, "client_secret")
	}
	for _, n := range need {
		if fields[n] == nil {
			v.rep.extra("error", d.Path, "auth/fields", "oauth2_grant_invalid", fmt.Sprintf(`grant %s with client_auth %s needs the auth field "%s" (contract 0084 §1)`, grant, ca, n))
		}
	}
	if grant == "client_credentials" || grant == "jwt_bearer" {
		if f := fields["access_token"]; f == nil || f["secret"] != true || f["required"] != false {
			v.rep.extra("error", d.Path, "auth/fields", "oauth2_token_field", fmt.Sprintf("grant %s: the kernel writes access_token; declare {name: access_token, secret: true, required: false} (contract 0084 §3)", grant))
		}
		if f := fields["expires_at"]; f == nil || f["required"] != false {
			v.rep.extra("error", d.Path, "auth/fields", "oauth2_token_field", fmt.Sprintf("grant %s: the kernel writes expires_at; declare {name: expires_at, required: false} (contract 0084 §3)", grant))
		}
	}
	as := asMap(auth["assertion"])
	rawKey, _ := as["key"].(string)
	key := strings.TrimPrefix(rawKey, "auth.")
	// placeholders: secretOK lets a secret field through (it goes to the token host); the assertion key never
	check := func(where, text string, secretOK bool) {
		for _, ph := range concatBrace.FindAllString(text, -1) {
			head, name, _ := strings.Cut(ph[1:len(ph)-1], ".")
			reason := ""
			switch {
			case head == "auth" && key != "" && name == key:
				continue // private_key_sent below
			case head == "auth" && fields[name] == nil:
				reason = fmt.Sprintf(`"%s" names no auth field`, ph)
			case head == "auth" && secret(name) && !secretOK:
				reason = fmt.Sprintf(`"%s" is a secret field, which may not go there`, ph)
			case head == "auth":
				continue
			case head == "settings" && !setNames[name]:
				reason = fmt.Sprintf(`"%s" names no setting`, ph)
			case head == "settings":
				continue
			default:
				reason = fmt.Sprintf(`"%s" is not {auth.<field>} or {settings.<name>}`, ph)
			}
			v.rep.extra("error", d.Path, "auth/"+where, "oauth2_placeholder", fmt.Sprintf("auth.%s: %s (contract 0084 §1)", strings.ReplaceAll(where, "/", "."), reason))
		}
	}
	if tu, ok := auth["token_url"].(string); ok {
		_, hosts := c["hosts"].([]any)
		authority := URLAuthority(tu)
		for _, ph := range concatBrace.FindAllString(tu, -1) {
			head, name, _ := strings.Cut(ph[1:len(ph)-1], ".")
			reason := ""
			switch {
			case head != "auth":
				reason = fmt.Sprintf(`"%s" is not {auth.<field>}`, ph)
			case fields[name] == nil:
				reason = fmt.Sprintf(`"%s" names no auth field`, ph)
			case secret(name):
				reason = fmt.Sprintf(`"%s" is a secret field, which may not go there`, ph)
			case strings.Contains(authority, strings.ToLower(ph)) && !hosts:
				reason = fmt.Sprintf(`"%s" is in the host: declare hosts:`, ph)
			default:
				continue
			}
			v.rep.extra("error", d.Path, "auth/token_url", "oauth2_placeholder", fmt.Sprintf("auth.token_url: %s (contract 0084 §1)", reason))
		}
	}
	for _, k := range []string{"scope", "audience", "resource"} {
		if s, ok := auth[k].(string); ok {
			check(k, s, false)
		}
	}
	for _, block := range []string{"token_params", "token_headers"} {
		m := asMap(auth[block])
		for _, k := range sortedKeysM(m) {
			if s, ok := m[k].(string); ok {
				check(block+"/"+k, s, true)
			}
		}
	}
	if as != nil {
		for _, k := range []string{"iss", "sub", "aud"} {
			if s, ok := as[k].(string); ok {
				check("assertion/"+k, s, false)
			}
		}
		claims := asMap(as["claims"])
		for _, k := range sortedKeysM(claims) {
			if s, ok := claims[k].(string); ok {
				check("assertion/claims/"+k, s, false)
			}
		}
		if kid, ok := as["key_id"].(string); ok && fields[strings.TrimPrefix(kid, "auth.")] == nil {
			v.rep.extra("error", d.Path, "auth/assertion/key_id", "oauth2_assertion_invalid", fmt.Sprintf(`auth.assertion.key_id "%s" names no auth field (contract 0084 §2)`, kid))
		} else if ok && secret(strings.TrimPrefix(kid, "auth.")) {
			v.rep.extra("error", d.Path, "auth/assertion/key_id", "oauth2_assertion_invalid", fmt.Sprintf(`auth.assertion.key_id "%s" is a secret field: the kid is sent in the JWT header (contract 0084 §2)`, kid))
		}
		for _, r := range oauthReservedClaims {
			if _, ok := claims[r]; ok {
				v.rep.extra("error", d.Path, "auth/assertion/claims/"+r, "oauth2_assertion_invalid", fmt.Sprintf("auth.assertion.claims may not set %s: the kernel sets it (contract 0084 §2)", r))
			}
		}
		if rawKey != "" && !secret(key) {
			v.rep.extra("error", d.Path, "auth/assertion/key", "sign_key_not_secret", fmt.Sprintf(`auth.assertion.key "%s" must name a secret auth field (contract 0084 §2)`, rawKey))
		}
	}
	if ts := asMap(auth["token_sign"]); ts != nil {
		if k, ok := ts["key"].(string); ok && k != "" && !secret(strings.TrimPrefix(k, "auth.")) {
			v.rep.extra("error", d.Path, "auth/token_sign/key", "sign_key_not_secret", fmt.Sprintf(`auth.token_sign.key "%s" must name a secret auth field (contract 0084 §1)`, k))
		}
	}
	if key == "" {
		return
	}
	// the assertion key never leaves the kernel (contract 0084 §2, 0077 §4)
	sent := func(where string, x any) {
		if carriesSecret(x, []string{key}) {
			v.rep.extra("error", d.Path, where, "private_key_sent", fmt.Sprintf(`auth.assertion.key "%s" is a private key and is never sent: remove {auth.%s} (contract 0084 §2)`, key, key))
		}
	}
	for i, x := range asList(c["actions"]) {
		sent(fmt.Sprintf("actions/%d/request", i), asMap(x)["request"])
	}
	if sg := asMap(auth["sign"]); sg != nil {
		sent("auth/sign", map[string]any{"headers": sg["headers"], "lines": sg["lines"]})
	}
	if ml, ok := c["mail"]; ok {
		sent("mail", ml)
	}
	for _, block := range []string{"token_params", "token_headers"} {
		m := asMap(auth[block])
		for _, k := range sortedKeysM(m) {
			sent("auth/"+block+"/"+k, m[k])
		}
	}
	if ts := asMap(auth["token_sign"]); ts != nil {
		sent("auth/token_sign", map[string]any{"headers": ts["headers"], "lines": ts["lines"]})
	}
	for _, k := range []string{"iss", "sub", "aud"} {
		sent("auth/assertion/"+k, as[k])
	}
	claims := asMap(as["claims"])
	for _, k := range sortedKeysM(claims) {
		sent("auth/assertion/claims/"+k, claims[k])
	}
}
