package meta

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// Contract 0161: an action may send ONE secret auth field in its URL path, for a vendor that takes its key nowhere
// else (Telegram Bot API: https://api.telegram.org/bot{token}/sendMessage). The action names it, secret_in_path:
// auth.<field>; the URL is https:// with a fixed host listed in hosts:, and {auth.<field>} appears exactly once, in
// the path. Twin of check_path_secret in rangka_validate.py.

var pathSecretRef = regexp.MustCompile(`^auth\.([a-z_][a-z0-9_]*)$`)

// PathSecretField is the auth field an action's secret_in_path names when that field is a secret auth field of c, else
// "" (contract 0161). The renderer and the validators read it the same way.
func PathSecretField(c, a map[string]any) string {
	s, ok := a["secret_in_path"].(string)
	if !ok {
		return ""
	}
	m := pathSecretRef.FindStringSubmatch(s)
	if m == nil {
		return ""
	}
	for _, x := range asList(asMap(c["auth"])["fields"]) {
		f := asMap(x)
		if f["name"] == m[1] && f["secret"] == true {
			return m[1]
		}
	}
	return ""
}

// URLPath is the path of a request URL as written: after the authority, before ? and # ("" when there is none).
func URLPath(u string) string {
	rest := u
	if i := strings.Index(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	}
	i := strings.Index(rest, "/")
	if i < 0 {
		return ""
	}
	rest = rest[i:]
	if j := strings.IndexAny(rest, "?#"); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

func (v *validator) pathSecrets(d *rk.Doc, c map[string]any) {
	_, declared := c["hosts"].([]any)
	for i, x := range asList(c["actions"]) {
		a := asMap(x)
		if _, has := a["secret_in_path"]; !has {
			continue
		}
		name := pyStr(a["name"])
		field := PathSecretField(c, a)
		if field == "" {
			v.rep.extra("error", d.Path, fmt.Sprintf("actions/%d/secret_in_path", i), "secret_in_path_invalid", fmt.Sprintf(`action "%s": secret_in_path must name a secret auth field as auth.<field> (contract 0161)`, name))
			continue
		}
		raw, ok := asMap(a["request"])["url"].(string)
		if !ok {
			v.rep.extra("error", d.Path, fmt.Sprintf("actions/%d/secret_in_path", i), "secret_in_path_invalid", fmt.Sprintf(`action "%s": secret_in_path needs a request.url (contract 0161)`, name))
			continue
		}
		where := fmt.Sprintf("actions/%d/request/url", i)
		if !strings.HasPrefix(strings.ToLower(raw), "https://") || strings.ContainsAny(URLAuthority(raw), "{$") {
			v.rep.extra("error", d.Path, where, "secret_in_path_invalid", fmt.Sprintf(`action "%s": secret_in_path needs an https:// URL with a fixed host; auth.%s never shapes the host (contract 0161)`, name, field))
			continue
		}
		if !declared {
			v.rep.extra("error", d.Path, where, "secret_in_path_invalid", fmt.Sprintf(`action "%s": secret_in_path needs hosts: listing %s (contract 0161)`, name, URLHost(raw)))
			continue
		}
		if n := strings.Count(URLPath(raw), "{auth."+field+"}"); n != 1 {
			v.rep.extra("error", d.Path, where, "secret_in_path_invalid", fmt.Sprintf(`action "%s": secret_in_path needs {auth.%s} exactly once in the URL path, found %d (contract 0161)`, name, field, n))
		}
	}
}
