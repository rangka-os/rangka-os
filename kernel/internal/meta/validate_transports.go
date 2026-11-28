package meta

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

var (
	exactAuth       = regexp.MustCompile(`^\{auth\.([a-z_][a-z0-9_]*)\}$`)
	anyPlaceholder  = regexp.MustCompile(`\{([a-z_][a-z0-9_]*(?:\.[a-z_][a-z0-9_]*)?)\}`)
	gqlPlaceholder  = regexp.MustCompile(`\{(input|auth|settings)\.[a-z_][a-z0-9_]*\}`)
	settingsOnly    = regexp.MustCompile(`^settings\.[a-z_][a-z0-9_]*$`)
	xmlPath         = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*(\.[A-Za-z_][A-Za-z0-9_-]*)*$`)
	nsPrefixRe      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)
	hostFingerprint = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}=?$`)
	hostKeyLine     = regexp.MustCompile(`^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp256|ecdsa-sha2-nistp384|ecdsa-sha2-nistp521|sk-ssh-ed25519@openssh\.com|sk-ecdsa-sha2-nistp256@openssh\.com) [A-Za-z0-9+/]+={0,2}( .*)?$`)
)

// transports is contract 0093 §7 (check_transports in rangka_validate.py): response:, request.soap, request.graphql
// and the sftp: block with its actions.
func (v *validator) transports(d *rk.Doc, c map[string]any) {
	var secret []string
	for _, x := range asList(asMap(c["auth"])["fields"]) {
		f := asMap(x)
		if n, ok := f["name"].(string); ok && f["secret"] == true {
			secret = append(secret, n)
		}
	}
	isSecret := func(n string) bool {
		for _, x := range secret {
			if x == n {
				return true
			}
		}
		return false
	}
	used := func(x any) []string {
		out := []string{}
		for _, n := range secret {
			if carriesSecret(x, []string{n}) {
				out = append(out, n)
			}
		}
		return out
	}
	errAt := func(at, code, msg string) { v.rep.extra("error", d.Path, at, code, msg) }
	block, hasBlock := c["sftp"].(map[string]any)
	actions, _ := c["actions"].([]any)
	for i, x := range actions {
		a, ok := x.(map[string]any)
		if !ok {
			continue
		}
		name := pyStr(a["name"])
		base := fmt.Sprintf("actions/%d", i)
		_, isSFTP := a["sftp"].(string)
		if isSFTP && !hasBlock {
			errAt(base+"/sftp", "sftp_missing", fmt.Sprintf(`action "%s" is an sftp action but connector %s has no sftp: block (contract 0093 §6)`, name, pyStr(c["name"])))
		}
		req, _ := a["request"].(map[string]any)
		soap, hasSOAP := req["soap"].(map[string]any)
		gql, hasGQL := req["graphql"].(map[string]any)
		// response:
		if r, has := a["response"]; has {
			format := ""
			var lists []any
			switch t := r.(type) {
			case string:
				format = t
			case map[string]any:
				format, _ = t["format"].(string)
				lists, _ = t["lists"].([]any)
			}
			_, isMail := a["mail"].(string)
			switch {
			case isMail || isSFTP:
				errAt(base+"/response", "response_format", fmt.Sprintf(`action "%s" is not an HTTP action: response applies to request: actions (contract 0093 §1)`, name))
			case hasSOAP && format != "soap":
				errAt(base+"/response", "response_format", fmt.Sprintf(`action "%s" has request.soap: its response is soap, not "%s" (contract 0093 §3)`, name, format))
			case len(lists) > 0 && format == "json":
				errAt(base+"/response/lists", "response_format", fmt.Sprintf(`action "%s": lists go with response xml or soap (contract 0093 §1)`, name))
			}
			for j, l := range lists {
				if s, ok := l.(string); !ok || !xmlPath.MatchString(s) {
					errAt(fmt.Sprintf("%s/response/lists/%d", base, j), "response_format", fmt.Sprintf(`action "%s": lists entry "%s" is not a dotted path of element names (contract 0093 §2)`, name, pyStr(l)))
				}
			}
		}
		method, _ := req["method"].(string)
		_, hasBody := req["body"]
		_, hasEnc := req["encoding"]
		if hasSOAP {
			at := base + "/request/soap"
			if strings.ToUpper(method) != "POST" {
				errAt(base+"/request/method", "soap_invalid", fmt.Sprintf(`action "%s" sends SOAP: its method must be POST (contract 0093 §3)`, name))
			}
			if hasBody || hasEnc {
				errAt(at, "soap_invalid", fmt.Sprintf(`action "%s" has request.soap: leave out request.body and request.encoding (contract 0093 §3)`, name))
			}
			nss := asMap(soap["namespaces"])
			for _, k := range sortedKeys(nss) {
				low := strings.ToLower(k)
				val, _ := nss[k].(string)
				if !nsPrefixRe.MatchString(k) || k == "soap" || k == "wsse" || k == "wsu" || strings.HasPrefix(low, "xml") {
					errAt(at+"/namespaces/"+k, "soap_invalid", fmt.Sprintf(`action "%s": namespace prefix "%s" is reserved or malformed (contract 0093 §3)`, name, k))
				} else if anyPlaceholder.MatchString(val) {
					errAt(at+"/namespaces/"+k, "soap_invalid", fmt.Sprintf(`action "%s": namespace %s is a literal URI, without placeholders (contract 0093 §3)`, name, k))
				}
			}
			if act, ok := soap["action"].(string); ok {
				bad := strings.Contains(act, `"`)
				for _, m := range anyPlaceholder.FindAllStringSubmatch(act, -1) {
					if !settingsOnly.MatchString(m[1]) {
						bad = true
					}
				}
				if bad {
					errAt(at+"/action", "soap_invalid", fmt.Sprintf(`action "%s": soap.action is a literal or {settings.x}, without a quote (contract 0093 §3)`, name))
				}
			}
			sec := asMap(soap["security"])
			if pw, has := sec["password"]; has {
				s, _ := pw.(string)
				m := exactAuth.FindStringSubmatch(s)
				if m == nil || !isSecret(m[1]) {
					errAt(at+"/security/password", "soap_invalid", fmt.Sprintf(`action "%s": soap.security.password must be {auth.<field>} of a secret auth field, not "%s" (contract 0093 §3)`, name, pyStr(pw)))
				}
			}
			for _, k := range []string{"action", "namespaces", "header", "body"} {
				if u := used(soap[k]); len(u) > 0 {
					errAt(at+"/"+k, "secret_misplaced", fmt.Sprintf(`action "%s" puts secret %s in soap.%s: only soap.security.password may carry it (contract 0093 §3)`, name, strings.Join(u, ", "), k))
				}
			}
			if u := used(sec["username"]); len(u) > 0 {
				errAt(at+"/security/username", "secret_misplaced", fmt.Sprintf(`action "%s" puts secret %s in soap.security.username: only soap.security.password may carry it (contract 0093 §3)`, name, strings.Join(u, ", ")))
			}
		}
		if hasGQL {
			at := base + "/request/graphql"
			if strings.ToUpper(method) != "POST" {
				errAt(base+"/request/method", "graphql_invalid", fmt.Sprintf(`action "%s" sends GraphQL: its method must be POST (contract 0093 §4)`, name))
			}
			if hasBody || hasEnc {
				errAt(at, "graphql_invalid", fmt.Sprintf(`action "%s" has request.graphql: leave out request.body and request.encoding (contract 0093 §4)`, name))
			}
			q, _ := gql["query"].(string)
			switch {
			case strings.TrimSpace(q) == "":
				errAt(at+"/query", "graphql_invalid", fmt.Sprintf(`action "%s": graphql.query is empty (contract 0093 §4)`, name))
			case gqlPlaceholder.MatchString(q):
				errAt(at+"/query", "graphql_invalid", fmt.Sprintf(`action "%s": graphql.query is sent as written; pass %s in variables (contract 0093 §4)`, name, gqlPlaceholder.FindString(q)))
			case GraphQLOperations(q)["subscription"]:
				errAt(at+"/query", "graphql_invalid", fmt.Sprintf(`action "%s": a subscription is not supported; poll a query instead (contract 0093 §4)`, name))
			}
			for _, k := range []string{"query", "variables"} {
				if u := used(gql[k]); len(u) > 0 {
					errAt(at+"/"+k, "secret_misplaced", fmt.Sprintf(`action "%s" puts secret %s in graphql.%s: send it in a header (contract 0093 §4)`, name, strings.Join(u, ", "), k))
				}
			}
		}
	}
	if !hasBlock {
		return
	}
	_, hasPW := block["password"]
	_, hasKey := block["private_key"]
	_, hasPass := block["passphrase"]
	switch {
	case !hasPW && !hasKey:
		errAt("sftp", "sftp_auth", "sftp needs password or private_key (contract 0093 §6)")
	case hasPW && hasKey:
		errAt("sftp", "sftp_auth", "sftp has both password and private_key: use one (contract 0093 §6)")
	}
	if hasPass && !hasKey {
		errAt("sftp/passphrase", "sftp_auth", "sftp.passphrase goes with private_key (contract 0093 §6)")
	}
	for _, k := range []string{"password", "private_key", "passphrase"} {
		x, has := block[k]
		if !has {
			continue
		}
		s, _ := x.(string)
		if m := exactAuth.FindStringSubmatch(s); m == nil || !isSecret(m[1]) {
			errAt("sftp/"+k, "sftp_auth", fmt.Sprintf(`sftp.%s must be {auth.<field>} of a secret auth field, not "%s" (contract 0093 §6)`, k, pyStr(x)))
		}
	}
	if hk, has := block["host_key"]; !has {
		errAt("sftp", "sftp_host_key", "sftp.host_key is required: pin the server's key, there is no trust on first use (contract 0093 §6)")
	} else if s, ok := hk.(string); ok && !anyPlaceholder.MatchString(s) {
		for _, e := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
			e = strings.TrimSpace(e)
			if e != "" && !hostFingerprint.MatchString(e) && !hostKeyLine.MatchString(e) {
				errAt("sftp/host_key", "sftp_host_key", fmt.Sprintf(`sftp.host_key entry "%s" is neither SHA256:<fingerprint> nor a public key line (contract 0093 §6)`, e))
			}
		}
	}
	if root, ok := block["root"].(string); ok {
		for _, seg := range strings.Split(strings.ReplaceAll(root, "\\", "/"), "/") {
			if seg == ".." {
				errAt("sftp/root", "sftp_root", fmt.Sprintf(`sftp.root "%s" may not hold .. (contract 0093 §6)`, root))
				break
			}
		}
	}
	for _, k := range sortedKeys(block) {
		if k == "password" || k == "private_key" || k == "passphrase" {
			continue
		}
		if u := used(block[k]); len(u) > 0 {
			errAt("sftp/"+k, "secret_misplaced", fmt.Sprintf(`sftp.%s names secret %s: only sftp.password, private_key and passphrase may carry it (contract 0093 §6)`, k, strings.Join(u, ", ")))
		}
	}
}
