package meta

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// secretHosts is contract 0017 §1 and §5 (check_secret_hosts in rangka_validate.py): a secret field has no default; an
// action carries a secret only in headers (the query string with allow_secret_in: [query], as a warning), uses
// https and, when the connector declares hosts:, sends it only to those hosts (after templating the URL with the
// settings' defaults). A URL whose host stays templated is left to the kernel's check at send time.
func (v *validator) secretHosts(d *rk.Doc, c map[string]any) {
	var secret []string
	for i, x := range asList(asMap(c["auth"])["fields"]) {
		f := asMap(x)
		if n, ok := f["name"].(string); ok && f["secret"] == true {
			secret = append(secret, n)
		}
		if _, hasDefault := f["default"]; f["secret"] == true && hasDefault {
			v.rep.extra("error", d.Path, fmt.Sprintf("auth/fields/%d/default", i), "secret_literal", fmt.Sprintf(`secret field "%s" cannot have a default: bind its value per org (contract 0017 §1)`, pyStr(f["name"])))
		}
	}
	// contract 0002 (canonical-line signatures): an HMAC key is a secret field, else it is neither scrubbed nor
	// host-checked and a webhook signed with it can be forged by anyone who reads the plain field
	isSecret := func(n string) bool {
		for _, x := range secret {
			if x == n {
				return true
			}
		}
		return false
	}
	if sg := asMap(asMap(c["auth"])["sign"]); sg != nil {
		if k, _ := sg["key"].(string); k != "" && !isSecret(strings.TrimPrefix(k, "auth.")) {
			v.rep.extra("error", d.Path, "auth/sign/key", "sign_key_not_secret", fmt.Sprintf(`auth.sign.key "%s" must name a secret auth field (contract 0002)`, k))
		}
	}
	for i, x := range asList(c["triggers"]) {
		if sg := asMap(asMap(asMap(x)["verify"])["signature"]); sg != nil {
			// a public key (contract 0086 §5) need not be a secret
			if alg, _ := sg["alg"].(string); alg == "ecdsa-sha256" || alg == "rsa-sha256" {
				v.bodySignature(d, fmt.Sprintf("triggers/%d/verify/signature", i), sg)
				continue
			}
			if k, _ := sg["key"].(string); k != "" && !isSecret(strings.TrimPrefix(k, "auth.")) {
				v.rep.extra("error", d.Path, fmt.Sprintf("triggers/%d/verify/signature/key", i), "sign_key_not_secret", fmt.Sprintf(`verify.signature.key "%s" must name a secret auth field (contract 0002)`, k))
			}
			v.bodySignature(d, fmt.Sprintf("triggers/%d/verify/signature", i), sg)
		}
	}
	v.signingKeys(d, c, isSecret)
	v.smallGaps(d, c, isSecret)
	// the kernel sends the OAuth2 refresh (client secret, refresh token) only to a declared host (contract 0017 §5,
	// connectors/oauth.go): a token_url on a host hosts: leaves out fails at the first refresh. An authority templated with
	// {auth.x} is accountHosts' check (contract 0082 §1)
	if auth := asMap(c["auth"]); auth["type"] == "oauth2" {
		tu, ok1 := auth["token_url"].(string)
		hl, ok2 := c["hosts"].([]any)
		if ok1 && ok2 && !authAuthority(tu) {
			// an error for a company connector; a warning for a catalogue one (contract 0078 §7)
			level := "warn"
			if n, _ := c["name"].(string); IsCompanyConnector(n) {
				level = "error"
			}
			h, plain := TokenURLHost(tu)
			in := false
			for _, x := range hl {
				if s, ok := x.(string); ok && strings.ToLower(s) == h {
					in = true
				}
			}
			switch {
			case !plain:
				v.rep.extra(level, d.Path, "auth/token_url", "token_url_host_undeclared", fmt.Sprintf(`auth.token_url "%s" has no plain host the kernel can read (a placeholder other than {auth.<field>}, a port that is not a number, a backslash): the OAuth2 refresh always fails (contract 0017 §5)`, tu))
			case !in:
				v.rep.extra(level, d.Path, "auth/token_url", "token_url_host_undeclared", fmt.Sprintf(`auth.token_url host "%s" is not in hosts: the kernel sends the OAuth2 refresh only to a declared host (contract 0017 §5)`, h))
			}
		}
	}
	if len(secret) == 0 {
		return
	}
	hostList, declared := c["hosts"].([]any)
	defaults := map[string]string{}
	for _, x := range asList(c["settings"]) {
		s := asMap(x)
		n, ok1 := s["name"].(string)
		dv, ok2 := s["default"].(string)
		// a setting's default is CEL: only a quoted string literal templates the URL
		if ok1 && ok2 && len(dv) >= 2 && dv[0] == dv[len(dv)-1] && (dv[0] == '\'' || dv[0] == '"') {
			defaults[n] = dv[1 : len(dv)-1]
		}
	}
	for i, x := range asList(c["actions"]) {
		req := asMap(asMap(x)["request"])
		raw, ok := req["url"].(string)
		if req == nil || !ok || !carriesSecret(req, secret) {
			continue
		}
		name := pyStr(asMap(x)["name"])
		where := fmt.Sprintf("actions/%d/request/url", i)
		allowQuery := false
		for _, a := range asList(asMap(x)["allow_secret_in"]) {
			if a == "query" {
				allowQuery = true
			}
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
		base, qs, _ := strings.Cut(raw, "?")
		if pf := PathSecretField(c, asMap(x)); pf != "" { // contract 0161: the one secret the action sends in its path
			base = strings.ReplaceAll(base, "{auth."+pf+"}", "")
		}
		if u := used(base); len(u) > 0 {
			v.rep.extra("error", d.Path, where, "secret_misplaced", fmt.Sprintf(`action "%s" puts secret %s in the URL: send it in a header (contract 0017 §5)`, name, strings.Join(u, ", ")))
		}
		if inq := used([]any{qs, req["query"]}); len(inq) > 0 && allowQuery {
			v.rep.extra("warn", d.Path, fmt.Sprintf("actions/%d/allow_secret_in", i), "secret_in_query", fmt.Sprintf(`action "%s" sends secret %s in the query string (allow_secret_in); proxies and logs may keep it (contract 0017 §5)`, name, strings.Join(inq, ", ")))
		} else if len(inq) > 0 {
			at := where
			if len(used(req["query"])) > 0 {
				at = fmt.Sprintf("actions/%d/request/query", i)
			}
			v.rep.extra("error", d.Path, at, "secret_misplaced", fmt.Sprintf(`action "%s" puts secret %s in the query string: send it in a header, or allow it with allow_secret_in: [query] (contract 0017 §5)`, name, strings.Join(inq, ", ")))
		}
		inBody := used(req["body"])
		if named := BodySecretFields(c, asMap(x)); len(named) > 0 { // contract 0163: the secrets the action names for its body
			inBody = slices.DeleteFunc(inBody, func(n string) bool { return contains(named, n) })
		}
		if u := inBody; len(u) > 0 {
			v.rep.extra("error", d.Path, fmt.Sprintf("actions/%d/request/body", i), "secret_misplaced", fmt.Sprintf(`action "%s" puts secret %s in the body: send it in a header (contract 0017 §5)`, name, strings.Join(u, ", ")))
		}
		if strings.HasPrefix(strings.ToLower(raw), "http://") {
			v.rep.extra("error", d.Path, where, "secret_plain_http", fmt.Sprintf(`action "%s" sends a secret over plain http: use https (contract 0017 §5)`, name))
		}
		if !declared {
			continue
		}
		keys := make([]string, 0, len(defaults))
		for k := range defaults {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		u := raw
		for _, k := range keys {
			u = strings.ReplaceAll(u, "{"+k+"}", defaults[k])
		}
		host := URLHost(u)
		if strings.ContainsAny(host, "{$") {
			// templated with auth, input or settings: the kernel checks the rendered host at send time, against the
			// fixed hosts and the org's resolved account hosts (contract 0082 §6)
			continue
		}
		found := false
		for _, h := range hostList {
			if s, ok := h.(string); ok && strings.ToLower(s) == host {
				found = true
			}
		}
		if !found {
			v.rep.extra("error", d.Path, where, "secret_host_undeclared", fmt.Sprintf(`action "%s" sends a secret to %s, which is not in hosts (%s) (contract 0017 §5)`, name, host, hostNames(hostList)))
		}
	}
}

// composedSign is contract 0085 (check_composed_sign in rangka_validate.py): auth.sign.value holds {signature} once,
// never with prefix and never with a secret auth field; {signature} appears nowhere else; an HTTP version is the
// {request.http_version} placeholder, not literal text.
func (v *validator) composedSign(d *rk.Doc, sg map[string]any, names []string, isSecret func(string) bool) {
	if val, ok := sg["value"].(string); ok {
		if strings.Count(val, "{signature}") != 1 {
			v.rep.extra("error", d.Path, "auth/sign/value", "sign_invalid", "auth.sign.value must contain {signature} exactly once (contract 0085)")
		}
		if _, has := sg["prefix"]; has {
			v.rep.extra("error", d.Path, "auth/sign/prefix", "sign_invalid", "auth.sign takes value or prefix, not both (contract 0085)")
		}
		var named []string
		for _, n := range names {
			if isSecret(n) && strings.Contains(val, "{auth."+n+"}") {
				named = append(named, "auth."+n)
			}
		}
		if len(named) > 0 {
			v.rep.extra("error", d.Path, "auth/sign/value", "sign_invalid", fmt.Sprintf("auth.sign.value names secret %s: only the signature is computed from a secret (contract 0085)", strings.Join(named, ", ")))
		}
	}
	has := func(x any, re *regexp.Regexp) bool {
		for _, s := range stringsIn(x) {
			if re.MatchString(s) {
				return true
			}
		}
		return false
	}
	for _, k := range []string{"lines", "headers"} {
		if has(sg[k], signatureRef) {
			v.rep.extra("error", d.Path, "auth/sign/"+k, "sign_invalid", fmt.Sprintf("{signature} goes in auth.sign.value only, not in auth.sign.%s (contract 0085)", k))
		}
	}
	for _, k := range []string{"lines", "headers", "value"} {
		if has(sg[k], httpVersion) {
			v.rep.extra("warn", d.Path, "auth/sign/"+k, "sign_http_version", fmt.Sprintf("auth.sign.%s spells the HTTP version: write {request.http_version}, which also sends the request over HTTP/1.1 (contract 0085)", k))
		}
	}
}

// stringsIn lists the strings of a YAML value (a map's values in key order).
func stringsIn(x any) []string {
	switch t := x.(type) {
	case string:
		return []string{t}
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var out []string
		for _, k := range keys {
			out = append(out, stringsIn(t[k])...)
		}
		return out
	case []any:
		var out []string
		for _, e := range t {
			out = append(out, stringsIn(e)...)
		}
		return out
	}
	return nil
}

// smallGaps is contract 0087 (check_small_gaps in rangka_validate.py): {request.body} is signed, never sent; an action
// that turns signing off needs an auth.sign to turn off; auth.basic goes with type basic, fills {auth.<field>} and
// {settings.<field>} only, names a secret field and has no literal ':' in the user name.
func (v *validator) smallGaps(d *rk.Doc, c map[string]any, isSecret func(string) bool) {
	auth := asMap(c["auth"])
	sg, hasSign := auth["sign"].(map[string]any)
	if hasSign {
		for _, k := range []string{"headers", "value", "region", "service"} {
			for _, s := range stringsIn(sg[k]) {
				if strings.Contains(s, "{request.body}") {
					v.rep.extra("error", d.Path, "auth/sign/"+k, "sign_invalid", fmt.Sprintf("{request.body} is signed, never sent: it goes in auth.sign.lines only, not in auth.sign.%s (contract 0087)", k))
					break
				}
			}
		}
	}
	for i, x := range asList(c["actions"]) {
		if a, ok := x.(map[string]any); ok && a["sign"] == false && !hasSign {
			v.rep.extra("error", d.Path, fmt.Sprintf("actions/%d/sign", i), "sign_invalid", fmt.Sprintf(`action "%s" sets sign: false, but the connector has no auth.sign (contract 0087)`, pyStr(a["name"])))
		}
	}
	bs, ok := auth["basic"].(map[string]any)
	if !ok {
		return
	}
	if auth["type"] != "basic" {
		v.rep.extra("error", d.Path, "auth/basic", "basic_invalid", fmt.Sprintf(`auth.basic goes with auth.type basic, not "%s" (contract 0087)`, pyStr(auth["type"])))
	}
	fields, settings := map[string]bool{}, map[string]bool{}
	for _, x := range asList(auth["fields"]) {
		if n, ok := asMap(x)["name"].(string); ok {
			fields[n] = true
		}
	}
	for _, x := range asList(c["settings"]) {
		if n, ok := asMap(x)["name"].(string); ok {
			settings[n] = true
		}
	}
	namedSecret := false
	for _, k := range []string{"username", "password"} {
		tpl, _ := bs[k].(string)
		for _, ph := range regionBrace.FindAllString(tpl, -1) {
			m := basicKnown.FindStringSubmatch(ph)
			switch {
			case m == nil:
				v.rep.extra("error", d.Path, "auth/basic/"+k, "basic_invalid", fmt.Sprintf(`unknown placeholder "%s" in auth.basic.%s: it takes {auth.<field>} and {settings.<field>} (contract 0087)`, ph, k))
			case m[1] == "auth" && !fields[m[2]]:
				v.rep.extra("error", d.Path, "auth/basic/"+k, "basic_invalid", fmt.Sprintf(`auth.basic.%s names auth.%s, which is not an auth field (contract 0087)`, k, m[2]))
			case m[1] == "settings" && !settings[m[2]]:
				v.rep.extra("error", d.Path, "auth/basic/"+k, "basic_invalid", fmt.Sprintf(`auth.basic.%s names settings.%s, which is not a setting (contract 0087)`, k, m[2]))
			case m[1] == "auth" && isSecret(m[2]):
				namedSecret = true
			}
		}
	}
	if !namedSecret {
		v.rep.extra("error", d.Path, "auth/basic", "basic_invalid", "auth.basic names no secret auth field: a Basic credential needs one (contract 0087)")
	}
	if u, _ := bs["username"].(string); strings.Contains(regionBrace.ReplaceAllString(u, ""), ":") {
		v.rep.extra("error", d.Path, "auth/basic/username", "basic_invalid", "auth.basic.username holds ':', which ends the user name of a Basic credential (contract 0087)")
	}
}

var (
	basicKnown   = regexp.MustCompile(`^\{(auth|settings)\.([A-Za-z0-9_-]+)\}$`)
	signatureRef = regexp.MustCompile(`\{signature\}`)
	httpVersion  = regexp.MustCompile(`HTTP/[0-9]`)
	regionBrace  = regexp.MustCompile(`\{[^{}]*\}`)
	regionKnown  = regexp.MustCompile(`^\{(auth|settings)\.[A-Za-z0-9_-]+\}$`)
)

// signingKeys is contract 0077 (check_signing_keys in rangka_validate.py): aws-sigv4 takes service, region, key_id and
// key only; a session token and an mTLS client key are secret fields; the client certificate is an auth field; a key
// that only signs (rsa-sha256 or aws-sigv4 key, auth.tls client_key) is never named in a request or a sign template.
func (v *validator) signingKeys(d *rk.Doc, c map[string]any, isSecret func(string) bool) {
	auth := asMap(c["auth"])
	var names []string
	for _, x := range asList(auth["fields"]) {
		if n, ok := asMap(x)["name"].(string); ok {
			names = append(names, n)
		}
	}
	isField := func(n string) bool {
		for _, x := range names {
			if x == n {
				return true
			}
		}
		return false
	}
	sg, _ := auth["sign"].(map[string]any)
	tl, _ := auth["tls"].(map[string]any)
	var never []string
	keyOf := func(x any) string {
		k, _ := x.(string)
		return strings.TrimPrefix(strings.TrimSpace(k), "auth.")
	}
	if sg != nil {
		if st, _ := sg["session_token"].(string); st != "" && !isSecret(strings.TrimPrefix(st, "auth.")) {
			v.rep.extra("error", d.Path, "auth/sign/session_token", "sign_key_not_secret", fmt.Sprintf(`auth.sign.session_token "%s" must name a secret auth field (contract 0077)`, st))
		}
		alg, _ := sg["alg"].(string)
		if alg == "aws-sigv4" {
			for _, k := range []string{"header", "lines", "prefix", "encoding", "headers", "value"} {
				if _, has := sg[k]; has {
					v.rep.extra("error", d.Path, "auth/sign/"+k, "sign_invalid", fmt.Sprintf("auth.sign with alg aws-sigv4 builds its own Authorization header: it takes no %s (contract 0077)", k))
				}
			}
			if kid, _ := sg["key_id"].(string); kid != "" && !isField(strings.TrimPrefix(kid, "auth.")) {
				v.rep.extra("error", d.Path, "auth/sign/key_id", "sign_invalid", fmt.Sprintf(`auth.sign.key_id "%s" must name an auth field (contract 0077)`, kid))
			}
			region, _ := sg["region"].(string)
			for _, ph := range regionBrace.FindAllString(region, -1) {
				if !regionKnown.MatchString(ph) {
					v.rep.extra("error", d.Path, "auth/sign/region", "sign_invalid", fmt.Sprintf(`unknown placeholder "%s" in auth.sign.region: it takes {auth.<field>} and {settings.<field>} (contract 0077)`, ph))
				}
			}
		}
		if alg != "aws-sigv4" {
			v.composedSign(d, sg, names, isSecret)
		}
		if k := keyOf(sg["key"]); (alg == "rsa-sha256" || alg == "aws-sigv4") && k != "" {
			if _, ok := sg["key"].(string); ok {
				never = append(never, k)
			}
		}
	}
	if tl != nil {
		ck, ckOK := tl["client_key"].(string)
		cc, _ := tl["client_cert"].(string)
		if ck != "" && !isSecret(strings.TrimPrefix(ck, "auth.")) {
			v.rep.extra("error", d.Path, "auth/tls/client_key", "tls_key_not_secret", fmt.Sprintf(`auth.tls.client_key "%s" must name a secret auth field (contract 0077)`, ck))
		}
		if cc != "" && !isField(strings.TrimPrefix(cc, "auth.")) {
			v.rep.extra("error", d.Path, "auth/tls/client_cert", "tls_invalid", fmt.Sprintf(`auth.tls.client_cert "%s" must name an auth field (contract 0077)`, cc))
		}
		if k := keyOf(ck); ckOK && k != "" && !slices.Contains(never, k) {
			never = append(never, k)
		}
	}
	if len(never) == 0 {
		return
	}
	used := func(x any) string {
		var out []string
		for _, n := range never {
			if carriesSecret(x, []string{n}) {
				out = append(out, "auth."+n)
			}
		}
		return strings.Join(out, ", ")
	}
	if sg != nil {
		for _, k := range []string{"headers", "lines", "region"} {
			if u := used(sg[k]); u != "" {
				v.rep.extra("error", d.Path, "auth/sign/"+k, "private_key_sent", fmt.Sprintf("auth.sign.%s names %s: a key that only signs is never sent (contract 0077)", k, u))
			}
		}
	}
	for i, x := range asList(c["actions"]) {
		a, _ := x.(map[string]any)
		if req, ok := a["request"].(map[string]any); ok {
			if u := used(req); u != "" {
				v.rep.extra("error", d.Path, fmt.Sprintf("actions/%d/request", i), "private_key_sent", fmt.Sprintf(`action "%s" sends %s: a key that only signs is never sent (contract 0077)`, pyStr(a["name"]), u))
			}
		}
	}
	if bs, ok := auth["basic"].(map[string]any); ok {
		if u := used(bs); u != "" {
			v.rep.extra("error", d.Path, "auth/basic", "private_key_sent", fmt.Sprintf("auth.basic names %s: a key that only signs is never sent (contract 0077)", u))
		}
	} else if auth["type"] == "basic" {
		fields, _ := auth["fields"].([]any)
		for i, x := range fields {
			if f, ok := x.(map[string]any); ok && f["secret"] == true {
				if n, ok := f["name"].(string); ok && slices.Contains(never, n) {
					v.rep.extra("error", d.Path, fmt.Sprintf("auth/fields/%d", i), "private_key_sent", fmt.Sprintf("auth.type basic sends the first secret field, auth.%s: a key that only signs is never sent (contract 0077)", n))
				}
				break
			}
		}
	}
	if m, ok := c["mail"].(map[string]any); ok {
		if u := used(m); u != "" {
			v.rep.extra("error", d.Path, "mail", "private_key_sent", fmt.Sprintf("mail names %s: a key that only signs is never sent (contract 0077)", u))
		}
	}
}

func carriesSecret(x any, secret []string) bool {
	switch t := x.(type) {
	case string:
		for _, n := range secret {
			if strings.Contains(t, "{auth."+n+"}") {
				return true
			}
		}
	case map[string]any:
		for _, e := range t {
			if carriesSecret(e, secret) {
				return true
			}
		}
	case []any:
		for _, e := range t {
			if carriesSecret(e, secret) {
				return true
			}
		}
	}
	return false
}

// URLHost is the host of a request URL: after the scheme, before /, ?, #, user@ and :port, lower case. The kernel
// checks the rendered URL of a request that carries a secret with it at send time.
func URLHost(u string) string {
	rest := u
	if i := strings.Index(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.LastIndex(rest, "@"); i >= 0 {
		rest = rest[i+1:]
	}
	if !strings.HasPrefix(rest, "[") {
		if i := strings.Index(rest, ":"); i >= 0 {
			rest = rest[:i]
		}
	}
	return strings.ToLower(rest)
}

// URLAuthority is the authority of a URL as written: after the scheme, before /, ? and #, user info and port included,
// lower case. A placeholder in it is in the host (contract 0084 §1).
func URLAuthority(u string) string {
	rest := u
	if i := strings.Index(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	return strings.ToLower(rest)
}

// authAuthority reports whether a URL's authority is templated with {auth.<field>} placeholders only: an account host
// or a tenant the kernel renders (contracts 0082 §1, 0084 §1), checked by accountHosts and oauthGrants.
func authAuthority(u string) bool {
	a := URLAuthority(u)
	if !strings.Contains(a, "{") {
		return false
	}
	return !strings.ContainsAny(authPlaceholder.ReplaceAllString(a, "x"), "{}")
}

var authPlaceholder = regexp.MustCompile(`\{auth\.[a-z0-9_]+\}`)

// plainAuthority is an authority the kernel's url.Parse reads to a host: optional user info, a name of letters,
// digits, dots and hyphens, and an optional numeric port (rangka_validate.py PLAIN_AUTHORITY).
var plainAuthority = regexp.MustCompile(`^([^@/\\\[\]{}]*@)?[A-Za-z0-9.-]+(:[0-9]+)?$`)

// TokenURLHost is the host of an auth.token_url as URLHost reads it, and whether its authority is plain
// (token_url_host in rangka_validate.py).
func TokenURLHost(u string) (string, bool) {
	rest := u
	if i := strings.Index(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	return URLHost(u), plainAuthority.MatchString(rest)
}

var secretRef = regexp.MustCompile(`^\$\{([A-Z][A-Z0-9_]*)\}$`)

// connectorAuth is contract 0017 §2 (check_connector_auth in rangka_validate.py): system.rk connector_auth binds known
// connectors and fields, and a secret field is a ${VAR} reference.
func (v *validator) connectorAuth() {
	conns := v.reg.Connectors
	d := v.reg.Site.Docs["system.rk"]
	if d == nil || len(conns) == 0 {
		return
	}
	ca, ok := asMap(d.Data)["connector_auth"].(map[string]any)
	if !ok {
		return
	}
	type block struct {
		where string
		m     map[string]any
	}
	site := map[string]any{}
	for k, x := range ca {
		if k != "orgs" {
			site[k] = x
		}
	}
	blocks := []block{{"connector_auth", site}}
	orgs := asMap(ca["orgs"])
	for _, org := range sortedKeysM(orgs) {
		if m, ok := orgs[org].(map[string]any); ok {
			blocks = append(blocks, block{"connector_auth/orgs/" + org, m})
		}
	}
	for _, b := range blocks {
		for _, cn := range sortedKeysM(b.m) {
			c := conns[cn]
			if c == nil {
				v.rep.extra("error", d.Path, b.where+"/"+cn, "unknown_connector", fmt.Sprintf(`"%s" is not a connector%s`, cn, suggest(cn, keys(conns))))
				continue
			}
			bind, ok := b.m[cn].(map[string]any)
			if !ok {
				continue
			}
			fields := map[string]map[string]any{}
			var names []string
			for _, x := range asList(asMap(asMap(c.Data)["auth"])["fields"]) {
				f, ok := x.(map[string]any)
				if !ok {
					continue
				}
				if n, ok := f["name"].(string); ok {
					if _, seen := fields[n]; !seen {
						names = append(names, n)
					}
					fields[n] = f
				}
			}
			for _, fn := range sortedKeysM(bind) {
				f, ok := fields[fn]
				if s, isStr := bind[fn].(string); isStr {
					if m := secretRef.FindStringSubmatch(s); m != nil && PlatformEnv(m[1]) {
						v.rep.extra("error", d.Path, b.where+"/"+cn+"/"+fn, "platform_env", fmt.Sprintf(`%s.%s reads ${%s}, a variable of the platform (RANGKA_*, RAKA_*, DATABASE_URL, PG*, VAULT_*, AWS_*, ...): bind a variable of your own (contract 0017 §2)`, cn, fn, m[1]))
						continue
					}
				}
				switch {
				case !ok:
					v.rep.extra("error", d.Path, b.where+"/"+cn+"/"+fn, "unknown_auth_field", fmt.Sprintf(`connector %s has no auth field "%s"%s`, cn, fn, suggest(fn, names)))
				case f["secret"] == true:
					if s, isStr := bind[fn].(string); !isStr || !secretRef.MatchString(s) {
						v.rep.extra("error", d.Path, b.where+"/"+cn+"/"+fn, "secret_literal", fmt.Sprintf(`%s.%s is secret: bind it to a ${VAR} reference, not a literal (contract 0017 §2)`, cn, fn))
					}
				}
			}
		}
	}
}

// authUpstream is contract 0017 §2 for system.rk auth.upstream (check_auth_upstream in rangka_validate.py): a
// client_id or client_secret may not read a platform variable. The kernel refuses it at start too; the validator
// says so before a change set applies it (audit platform-env A8).
func (v *validator) authUpstream() {
	d := v.reg.Site.Docs["system.rk"]
	if d == nil {
		return
	}
	for i, x := range asList(asMap(asMap(d.Data)["auth"])["upstream"]) {
		u := asMap(x)
		for _, key := range []string{"client_id", "client_secret"} {
			s, ok := u[key].(string)
			if !ok {
				continue
			}
			if m := secretRef.FindStringSubmatch(s); m != nil && PlatformEnv(m[1]) {
				v.rep.extra("error", d.Path, fmt.Sprintf("auth/upstream/%d/%s", i, key), "platform_env", fmt.Sprintf(`auth.upstream %s reads ${%s}, a variable of the platform (RANGKA_*, RAKA_*, DATABASE_URL, PG*, VAULT_*, AWS_*, ...): bind a variable of your own (contract 0017 §2)`, key, m[1]))
			}
		}
	}
}

// twoFactorRoles is contract 0100 §1 (check_two_factor_roles in rangka_validate.py): every role in system.rk
// auth.two_factor_roles is a role of a module or app.
func (v *validator) twoFactorRoles() {
	d := v.reg.Site.Docs["system.rk"]
	if d == nil {
		return
	}
	roles := v.allRoleNames()
	for i, x := range asList(asMap(asMap(d.Data)["auth"])["two_factor_roles"]) {
		if r, ok := x.(string); ok && !roles[r] {
			v.rep.extra("error", d.Path, fmt.Sprintf("auth/two_factor_roles/%d", i), "unknown_role", fmt.Sprintf(`role "%s" is not a role of any module or app%s`, r, suggest(r, keys(roles))))
		}
	}
}

// notifyEmail is contract 0017 §2 for system.rk notify.email (check_notify_email in rangka_validate.py): the password
// is a ${VAR} reference, and no setting reads a platform variable.
func (v *validator) notifyEmail() {
	d := v.reg.Site.Docs["system.rk"]
	if d == nil {
		return
	}
	em, ok := asMap(asMap(d.Data)["notify"])["email"].(map[string]any)
	if !ok {
		return
	}
	for _, key := range []string{"host", "username", "password", "from"} {
		raw, has := em[key]
		var m []string
		if s, isStr := raw.(string); isStr {
			m = secretRef.FindStringSubmatch(s)
		}
		switch {
		case m != nil && PlatformEnv(m[1]):
			v.rep.extra("error", d.Path, "notify/email/"+key, "platform_env", fmt.Sprintf(`notify.email.%s reads ${%s}, a variable of the platform (RANGKA_*, RAKA_*, DATABASE_URL, PG*, VAULT_*, AWS_*, ...): bind a variable of your own (contract 0017 §2)`, key, m[1]))
		case key == "password" && has && m == nil:
			v.rep.extra("error", d.Path, "notify/email/password", "secret_literal", `notify.email.password is secret: bind it to a ${VAR} reference, not a literal (contract 0017 §2)`)
		}
	}
}

// filesUnreadKeys is contract 0097 §1 (check_files_unread_keys in rangka_validate.py): system.rk files.bucket,
// endpoint, access_key and secret_key are never read; the S3 bucket is the operator's environment.
func (v *validator) filesUnreadKeys() {
	d := v.reg.Site.Docs["system.rk"]
	if d == nil {
		return
	}
	f, ok := asMap(d.Data)["files"].(map[string]any)
	if !ok {
		return
	}
	for _, key := range []string{"bucket", "endpoint", "access_key", "secret_key"} {
		if val, has := f[key]; has && val != nil && val != "" {
			v.rep.extra("warning", d.Path, "files/"+key, "files_key_unread", fmt.Sprintf(`files.%s is not read: S3 storage is the operator's setting (RANGKA_FILES_DRIVER=s3 and RANGKA_S3_*); remove it (contract 0097 §1)`, key))
		}
	}
}

// pollTriggers is contract 0002 §A.1 (check_poll_triggers in rangka_validate.py): a trigger with via: poll names one
// of the connector's actions, which the kernel sends on every poll. A trigger without one is only described (a spec
// connector): the kernel does not poll it, and a flow listening to it gets poll_action_missing (validate_ext.go).
func (v *validator) pollTriggers(d *rk.Doc, c map[string]any) {
	actions := namesOf(c["actions"])
	for i, x := range asList(c["triggers"]) {
		t := asMap(x)
		if t == nil || t["via"] != "poll" {
			continue
		}
		act, ok := t["action"].(string)
		if !ok || act == "" {
			continue // only described (a spec connector): a flow listening to it gets poll_action_missing
		}
		if !contains(actions, act) {
			v.rep.extra("error", d.Path, fmt.Sprintf("triggers/%d/action", i), "unknown_action", fmt.Sprintf(`connector %s has no action "%s"%s`, pyStr(c["name"]), act, suggest(act, actions)))
		}
		if each := asMap(t["each"]); each != nil {
			if la, ok := each["action"].(string); ok && !contains(actions, la) {
				v.rep.extra("error", d.Path, fmt.Sprintf("triggers/%d/each/action", i), "unknown_action", fmt.Sprintf(`connector %s has no action "%s"%s`, pyStr(c["name"]), la, suggest(la, actions)))
			}
		}
	}
	v.confirmTriggers(d, c)
	v.webhookVerify(d, c)
	v.bodyTriggers(d, c)
}

// bodyTriggers is contract 0095 §6 (check_body_triggers in rangka_validate.py): body: is read on a webhook only, and
// body: edi has no JSON fields for a body-carried signature.
func (v *validator) bodyTriggers(d *rk.Doc, c map[string]any) {
	for i, x := range asList(c["triggers"]) {
		t := asMap(x)
		if t == nil {
			continue
		}
		b, has := t["body"]
		if !has {
			continue
		}
		where := fmt.Sprintf("triggers/%d/body", i)
		if t["via"] != "webhook" {
			v.rep.extra("error", d.Path, where, "trigger_body", "body: is for a webhook trigger: a poll reads its action's answer (contract 0095)")
			continue
		}
		if b == "edi" {
			if _, field := asMap(asMap(t["verify"])["signature"])["field"]; field {
				v.rep.extra("error", d.Path, where, "trigger_body", "body: edi has no JSON fields: a signature carried in the body (verify.signature.field) needs a JSON body (contract 0095)")
			}
		}
	}
}

// confirmTriggers (contract 0002, refinement of 19 Nov 2026; check_confirm_triggers in rangka_validate.py): a webhook
// trigger's confirm: names a GET action of the connector, its input is CEL text, and it reads one body (no for_each).
func (v *validator) confirmTriggers(d *rk.Doc, c map[string]any) {
	actions := namesOf(c["actions"])
	for i, x := range asList(c["triggers"]) {
		t := asMap(x)
		cf, has := t["confirm"]
		if t == nil || !has {
			continue
		}
		where := fmt.Sprintf("triggers/%d/confirm", i)
		m := asMap(cf)
		act, _ := m["action"].(string)
		if t["via"] != "webhook" {
			v.rep.extra("error", d.Path, where, "confirm_invalid", "confirm: is for a webhook trigger (contract 0002)")
		}
		if fe, _ := t["for_each"].(string); strings.TrimSpace(fe) != "" {
			v.rep.extra("error", d.Path, where, "confirm_invalid", "confirm: reads one notification: a trigger with confirm has no for_each (contract 0002)")
		}
		if act == "" {
			v.rep.extra("error", d.Path, where, "confirm_invalid", "confirm: needs action, a GET action of this connector (contract 0002)")
			continue
		}
		if !contains(actions, act) {
			v.rep.extra("error", d.Path, where+"/action", "unknown_action", fmt.Sprintf(`connector %s has no action "%s"%s`, pyStr(c["name"]), act, suggest(act, actions)))
			continue
		}
		for _, y := range asList(c["actions"]) {
			a := asMap(y)
			if a["name"] != act {
				continue
			}
			if mth, _ := asMap(a["request"])["method"].(string); strings.ToUpper(mth) != "GET" {
				v.rep.extra("error", d.Path, where+"/action", "confirm_invalid", fmt.Sprintf(`confirm action "%s" must be a GET: a webhook never makes the kernel write to the vendor (contract 0002)`, act))
			}
		}
		in := asMap(m["input"])
		keys := make([]string, 0, len(in))
		for k := range in {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if _, ok := in[k].(string); !ok {
				v.rep.extra("error", d.Path, where+"/input/"+k, "confirm_invalid", "confirm input values are CEL text over the body (contract 0002)")
			}
		}
	}
}

var (
	concatBrace = regexp.MustCompile(`\{[^{}]*\}`)
	concatKnown = regexp.MustCompile(`^\{(auth|body)\.[A-Za-z0-9_.-]+\}$`)
)

// bodySignature checks a body-field signature (contract 0002, refinement of 19 Nov 2026): field, concat and key come
// together, without header or lines; the hash is plain (no hmac- alg); concat uses the key, since a hash without the
// secret can be computed by anyone; a part's placeholders are {body.<path>} and {auth.<field>}.
func (v *validator) bodySignature(d *rk.Doc, where string, sg map[string]any) {
	_, hasField := sg["field"]
	_, hasConcat := sg["concat"]
	_, hasMsg := sg["message"]
	if !hasField && !hasConcat {
		return
	}
	if !hasConcat && hasMsg {
		// field + message: an HMAC or public-key signature carried in the body (contract 0086 §3)
		for _, k := range []string{"header", "lines"} {
			if _, has := sg[k]; has {
				v.rep.extra("error", d.Path, where+"/"+k, "verify_body_signature", fmt.Sprintf("a body signature (field) takes no %s (contract 0086)", k))
			}
		}
		return
	}
	field, _ := sg["field"].(string)
	key, _ := sg["key"].(string)
	key = strings.TrimPrefix(strings.TrimSpace(key), "auth.")
	parts, isList := sg["concat"].([]any)
	texts := true
	for _, p := range parts {
		if _, ok := p.(string); !ok {
			texts = false
		}
	}
	if field == "" || !isList || len(parts) == 0 || !texts || key == "" {
		v.rep.extra("error", d.Path, where, "verify_body_signature", "a body signature needs field, key and either concat (a list of text parts) or message (contracts 0002, 0086)")
		return
	}
	for _, k := range []string{"header", "lines"} {
		if _, has := sg[k]; has {
			v.rep.extra("error", d.Path, where+"/"+k, "verify_body_signature", fmt.Sprintf("a body signature (field, concat) takes no %s (contract 0002)", k))
		}
	}
	if alg, _ := sg["alg"].(string); alg != "" && alg != "sha1" && alg != "sha256" && alg != "sha512" && alg != "md5" {
		v.rep.extra("error", d.Path, where+"/alg", "verify_body_signature", fmt.Sprintf(`a body signature is a plain hash of the parts: alg sha1, sha256, sha512 or md5, not "%s" (contract 0002)`, alg))
	}
	if enc, _ := sg["encoding"].(string); enc != "" && enc != "hex" && enc != "base64" {
		v.rep.extra("error", d.Path, where+"/encoding", "verify_body_signature", fmt.Sprintf(`a body signature is hex or base64, not "%s" (contract 0002)`, enc))
	}
	usesKey := false
	for j, p := range parts {
		for _, ph := range concatBrace.FindAllString(p.(string), -1) {
			if !concatKnown.MatchString(ph) {
				v.rep.extra("error", d.Path, fmt.Sprintf("%s/concat/%d", where, j), "verify_body_signature", fmt.Sprintf(`unknown placeholder "%s": a part takes {body.<path>} and {auth.<field>} (contract 0002)`, ph))
			} else if ph == "{auth."+key+"}" {
				usesKey = true
			}
		}
	}
	if !usesKey {
		v.rep.extra("error", d.Path, where+"/concat", "verify_concat_no_key", fmt.Sprintf("verify.signature.concat must use {auth.%s}: a hash without the secret can be computed by anyone (contract 0002)", key))
	}
}
