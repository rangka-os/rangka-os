package meta

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Account hosts (contract 0082): a hosts: entry whose first label(s) come from a non-secret auth field the owner enters,
// such as '{auth.subdomain}.zendesk.com', or, for a domain the owner owns, {pattern: '{auth.site_host}', any_domain:
// true}. The validator (validate_account_hosts.go, check_account_hosts in rangka_validate.py), the connector runtime
// and the secrets API all read hosts: through HostRules, and check a value through HostRule.Resolve.

// ErrAccountHostInvalid is a value that does not fit its pattern (contract 0082 §2, §4).
var ErrAccountHostInvalid = errors.New("account_host_invalid")

// HostRule is one entry of hosts:. Fixed is set for a fixed host; Field for a pattern. Code and Msg describe a
// malformed entry (host_wildcard, account_host_pattern, account_host_suffix); a malformed entry allows nothing.
type HostRule struct {
	Fixed     string
	Pattern   string
	Field     string
	Tail      string // fixed text after the placeholder, in the same label
	Suffix    string // the fixed labels after the value, without the leading dot
	Labels    int    // the most labels the value may have (label patterns)
	AnyDomain bool
	Code, Msg string
}

// MaxAccountHostLabels is the largest labels: a pattern takes.
const MaxAccountHostLabels = 4

var (
	hostPatternRe = regexp.MustCompile(`^\{auth\.([a-z_][a-z0-9_]*)\}([a-z0-9-]*)((?:\.[a-z0-9-]+)*)$`)
	hostLabelRe   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	hostValueRe   = regexp.MustCompile(`^[a-z0-9.-]+$`)
	tldRe         = regexp.MustCompile(`^[a-z]{2,63}$`)
)

// publicSLD are second-level labels that, under a two-letter country code, form a public suffix (co.id, com.au,
// ac.uk): a pattern ending in one would let the value pick any company's domain (contract 0082 §3).
var publicSLD = map[string]bool{"ac": true, "co": true, "com": true, "edu": true, "go": true, "gov": true, "mil": true,
	"ne": true, "net": true, "or": true, "org": true, "sch": true, "web": true}

// sharedSuffixes are registrable domains under which anyone can get a name of their own (hosting and dynamic-DNS
// services, private registries): a pattern ending in one lets the value pick anyone's site (contract 0082 §3). The
// list is short on purpose; a vendor suffix is still reviewed like any hosts: entry.
var sharedSuffixes = []string{"github.io", "gitlab.io", "pages.dev", "workers.dev", "netlify.app", "vercel.app",
	"herokuapp.com", "appspot.com", "web.app", "firebaseapp.com", "blogspot.com", "wordpress.com", "glitch.me",
	"ngrok.io", "ngrok-free.app", "duckdns.org", "no-ip.org", "nip.io", "sslip.io", "eu.org", "ltd.uk", "plc.uk",
	"me.uk", "com.br", "com.cn", "com.tr", "com.mx", "co.nz", "co.za", "or.id", "web.id", "my.id", "biz.id", "ac.id",
	// cloud hosting where any customer names a site, bucket or distribution (review round 2)
	"s3.amazonaws.com", "azurewebsites.net", "cloudfront.net", "onrender.com", "fly.dev", "trycloudflare.com",
	"railway.app", "deno.dev", "repl.co", "surge.sh", "azurestaticapps.net", "elasticbeanstalk.com"}

// sharedSuffix reports whether suffix is, or ends in, a shared registrable domain.
func sharedSuffix(suffix string) bool {
	for _, x := range sharedSuffixes {
		if suffix == x || strings.HasSuffix(suffix, "."+x) {
			return true
		}
	}
	return false
}

// HostsDeclared returns hosts: (or experimental.hosts until it is released) and whether the connector declares it.
func HostsDeclared(c map[string]any) ([]any, bool) {
	if l, ok := c["hosts"].([]any); ok {
		return l, true
	}
	l, ok := asMap(c["experimental"])["hosts"].([]any)
	return l, ok
}

// HostRules parses the connector's hosts: entries, in order. Under experimental.hosts (before hosts: was released)
// only fixed hosts count: the validators check patterns in hosts: alone, so a pattern there allows nothing
// (contract 0082 §1).
func HostRules(c map[string]any) []HostRule {
	list, _ := HostsDeclared(c)
	_, released := c["hosts"].([]any)
	out := make([]HostRule, 0, len(list))
	for _, x := range list {
		r := ParseHostEntry(x)
		if !released && r.Fixed == "" && r.Code == "" {
			r.Code, r.Msg = "experimental", "an account host pattern counts only under hosts:"
		}
		out = append(out, r)
	}
	return out
}

// intValue reads a YAML/JSON whole number.
func intValue(x any) (int, bool) {
	switch n := x.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		if n == float64(int(n)) {
			return int(n), true
		}
	}
	return 0, false
}

// ParseHostEntry reads one hosts: entry: a fixed host, a pattern string (labels: 1) or {pattern, labels, any_domain}.
// An entry that is neither a string nor an object with a text pattern is left to the schema (Code "schema").
func ParseHostEntry(x any) HostRule {
	var r HostRule
	labels, hasLabels := 1, false
	switch t := x.(type) {
	case string:
		r.Pattern = t
	case map[string]any:
		p, ok := t["pattern"].(string)
		if !ok {
			return HostRule{Code: "schema"}
		}
		r.Pattern = p
		if v, has := t["labels"]; has {
			n, ok := intValue(v)
			if _, isBool := v.(bool); !ok || isBool || n < 1 || n > MaxAccountHostLabels {
				return HostRule{Pattern: p, Code: "schema"}
			}
			labels, hasLabels = n, true
		}
		if v, has := t["any_domain"]; has {
			b, ok := v.(bool)
			if !ok {
				return HostRule{Pattern: p, Code: "schema"}
			}
			r.AnyDomain = b
		}
	default:
		return HostRule{Code: "schema"}
	}
	p := r.Pattern
	if strings.Contains(p, "*") {
		r.Code, r.Msg = "host_wildcard", fmt.Sprintf(`host "%s" is a wildcard: a secret would go to any account at the vendor. Write the account's part as an auth field, e.g. {auth.subdomain}.example.com (contract 0082 §1)`, p)
		return r
	}
	if !strings.ContainsAny(p, "{}") {
		if _, isMap := x.(map[string]any); !isMap {
			r.Fixed = strings.ToLower(p)
			r.Pattern = ""
			return r
		}
	}
	m := hostPatternRe.FindStringSubmatch(p)
	if m == nil {
		r.Code, r.Msg = "account_host_pattern", fmt.Sprintf(`host pattern "%s" must start with one {auth.<field>} followed by fixed lower-case text, e.g. {auth.subdomain}.example.com (contract 0082 §1)`, p)
		return r
	}
	r.Field, r.Tail = m[1], m[2]
	if r.AnyDomain {
		if r.Tail != "" || m[3] != "" || hasLabels {
			r.Code, r.Msg = "account_host_pattern", fmt.Sprintf(`any_domain pattern "%s" must be exactly {auth.<field>}, without labels: the value is the whole host (contract 0082 §4)`, p)
		}
		return r
	}
	r.Labels = labels
	if m[3] == "" {
		r.Code, r.Msg = "account_host_suffix", fmt.Sprintf(`host pattern "%s" has no fixed suffix: write {auth.%s}.<vendor domain>, or use any_domain: true for a domain the owner owns (contract 0082 §1, §4)`, p, r.Field)
		return r
	}
	r.Suffix = m[3][1:]
	parts := strings.Split(r.Suffix, ".")
	for _, l := range parts {
		if !hostLabelRe.MatchString(l) {
			r.Code, r.Msg = "account_host_pattern", fmt.Sprintf(`host pattern "%s" has an invalid label "%s" in its suffix (contract 0082 §1)`, p, l)
			return r
		}
	}
	numeric := false
	for _, l := range parts {
		numeric = numeric || strings.Trim(l, "0123456789") == ""
	}
	if len(parts) < 2 || HostPrivate(r.Suffix) || numeric || !tldRe.MatchString(parts[len(parts)-1]) || sharedSuffix(r.Suffix) ||
		(len(parts) == 2 && publicSLD[parts[0]] && len(parts[1]) == 2) {
		r.Code, r.Msg = "account_host_suffix", fmt.Sprintf(`host pattern "%s" must end in a fixed domain of the vendor (at least two labels ending in a top-level domain, no all-numeric label, not a public or shared suffix such as co.id or github.io, not a private name) (contract 0082 §3)`, p)
		return r
	}
	return r
}

// Text is the entry as the catalogue shows it.
func (r HostRule) Text() string {
	if r.Fixed != "" {
		return r.Fixed
	}
	return r.Pattern
}

// Usable reports whether the entry allows anything (a fixed host or a well-formed pattern).
func (r HostRule) Usable() bool { return r.Code == "" && (r.Fixed != "" || r.Field != "") }

// Template is the host template an action URL writes for this pattern ({auth.subdomain}.zendesk.com).
func (r HostRule) Template() string {
	if r.Field == "" {
		return ""
	}
	if r.AnyDomain {
		return "{auth." + r.Field + "}"
	}
	return "{auth." + r.Field + "}" + r.Tail + "." + r.Suffix
}

// Resolve checks a value the org entered for the pattern's field and returns the host it gives, lower case
// (contract 0082 §2, §4). An error wraps ErrAccountHostInvalid and says why, without anything but the value.
func (r HostRule) Resolve(value string) (string, error) {
	if !r.Usable() || r.Field == "" {
		return "", fmt.Errorf("%w: not an account host pattern", ErrAccountHostInvalid)
	}
	bad := func(why string) (string, error) {
		return "", fmt.Errorf("%w: %s %q %s", ErrAccountHostInvalid, r.Field, value, why)
	}
	v := strings.ToLower(value)
	if v == "" {
		return bad("is empty")
	}
	if !hostValueRe.MatchString(v) {
		return bad("may hold only letters, digits, '-' and '.'")
	}
	labels := strings.Split(v, ".")
	for _, l := range labels {
		if l == "" {
			return bad("has an empty label")
		}
		if strings.HasPrefix(l, "xn--") {
			return bad("is punycode (xn--), which is not accepted")
		}
	}
	if r.AnyDomain {
		if len(labels) < 2 {
			return bad("is not a whole host name (example: toko.example.com)")
		}
		if !tldRe.MatchString(labels[len(labels)-1]) {
			return bad("does not end in a top-level domain")
		}
		if HostPrivate(v) {
			return bad("is a private name")
		}
	} else if len(labels) > r.Labels {
		if r.Labels == 1 {
			return bad("must be one label, without dots")
		}
		return bad(fmt.Sprintf("may have at most %d labels", r.Labels))
	}
	host := v
	if !r.AnyDomain {
		host = v + r.Tail + "." + r.Suffix
	}
	if len(host) > 253 {
		return bad("gives a host longer than 253 characters")
	}
	for _, l := range strings.Split(host, ".") {
		if !hostLabelRe.MatchString(l) {
			return bad("gives an invalid DNS label")
		}
		if strings.HasPrefix(l, "xn--") {
			return bad("gives a punycode (xn--) label, which is not accepted")
		}
	}
	if !r.AnyDomain && !strings.HasSuffix(host, "."+r.Suffix) {
		return bad("does not stay under " + r.Suffix)
	}
	return host, nil
}

// HostFields are the auth fields the connector's well-formed patterns name, in hosts: order without repeats: the
// fields that decide where its secrets go (contract 0082 §5).
func HostFields(c map[string]any) []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range HostRules(c) {
		if r.Usable() && r.Field != "" && !seen[r.Field] {
			seen[r.Field] = true
			out = append(out, r.Field)
		}
	}
	return out
}

// AccountFields are the fields that decide which account the connector's secrets belong to (contract 0082 §5): the
// host fields, and the non-secret fields auth.token_url names (a tenant in its path). Changing one drops the secrets,
// and every secret is bound to their values.
func AccountFields(c map[string]any) []string {
	out := HostFields(c)
	seen := map[string]bool{}
	for _, f := range out {
		seen[f] = true
	}
	secret := map[string]bool{}
	for _, x := range asList(asMap(c["auth"])["fields"]) {
		if f := asMap(x); f["secret"] == true {
			secret[str(f, "name")] = true
		}
	}
	tokenURL, _ := asMap(c["auth"])["token_url"].(string)
	for _, m := range tokenFieldRe.FindAllStringSubmatch(tokenURL, -1) {
		if !secret[m[1]] && !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

var tokenFieldRe = regexp.MustCompile(`\{auth\.([a-z_][a-z0-9_]*)\}`)

// HostFieldRule returns the first well-formed pattern naming field.
func HostFieldRule(c map[string]any, field string) (HostRule, bool) {
	for _, r := range HostRules(c) {
		if r.Usable() && r.Field == field {
			return r, true
		}
	}
	return HostRule{}, false
}

// AnyDomainHosts reports whether the connector has an any_domain pattern (the catalogue's host_risk).
func AnyDomainHosts(c map[string]any) bool {
	for _, r := range HostRules(c) {
		if r.Usable() && r.AnyDomain {
			return true
		}
	}
	return false
}
