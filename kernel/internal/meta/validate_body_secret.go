package meta

import (
	"fmt"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// Contract 0163 §2: an action may send named secret auth fields in its request body, for a vendor that takes a
// credential nowhere else (Telegram setWebhook's secret_token, Kredivo's server_key). The action names them,
// secret_in_body: [auth.<field>, ...]; the body is a JSON or form map, each named placeholder is the whole value of one
// key, exactly once, and the connector declares hosts:. A secret the action does not name stays secret_misplaced in the
// body. Twin of check_body_secrets in rangka_validate.py.

// BodySecretFields are the auth fields an action's secret_in_body names that are secret auth fields of c, in the
// order written, without repeats (contract 0163 §2). The renderer and the validators read it the same way.
func BodySecretFields(c, a map[string]any) []string {
	list, ok := a["secret_in_body"].([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, x := range list {
		if f := secretAuthRef(c, x); f != "" && !contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// secretAuthRef is the field of an auth.<field> reference to a secret auth field of c, else "".
func secretAuthRef(c map[string]any, x any) string {
	s, ok := x.(string)
	if !ok {
		return ""
	}
	m := pathSecretRef.FindStringSubmatch(s)
	if m == nil {
		return ""
	}
	for _, y := range asList(asMap(c["auth"])["fields"]) {
		f := asMap(y)
		if f["name"] == m[1] && f["secret"] == true {
			return m[1]
		}
	}
	return ""
}

// BodyPlaceholderUses counts the strings of a body that hold {auth.<field>}: whole when the string is exactly the
// placeholder, partial when it holds it among other text.
func BodyPlaceholderUses(x any, field string) (whole, partial int) {
	switch t := x.(type) {
	case string:
		ph := "{auth." + field + "}"
		if t == ph {
			return 1, 0
		}
		if n := strings.Count(t, ph); n > 0 {
			return 0, n
		}
	case map[string]any:
		for _, e := range t {
			w, p := BodyPlaceholderUses(e, field)
			whole, partial = whole+w, partial+p
		}
	case []any:
		for _, e := range t {
			w, p := BodyPlaceholderUses(e, field)
			whole, partial = whole+w, partial+p
		}
	}
	return whole, partial
}

func (v *validator) bodySecrets(d *rk.Doc, c map[string]any) {
	_, declared := c["hosts"].([]any)
	for i, x := range asList(c["actions"]) {
		a := asMap(x)
		sb, has := a["secret_in_body"]
		if !has {
			continue
		}
		name := pyStr(a["name"])
		at := fmt.Sprintf("actions/%d/secret_in_body", i)
		list, isList := sb.([]any)
		if !isList || len(list) == 0 {
			v.rep.extra("error", d.Path, at, "secret_in_body_invalid", fmt.Sprintf(`action "%s": secret_in_body lists the secret auth fields the body sends, as [auth.<field>] (contract 0163)`, name))
			continue
		}
		var fields []string
		bad := false
		for j, e := range list {
			f := secretAuthRef(c, e)
			switch {
			case f == "":
				v.rep.extra("error", d.Path, fmt.Sprintf("%s/%d", at, j), "secret_in_body_invalid", fmt.Sprintf(`action "%s": secret_in_body must name a secret auth field as auth.<field> (contract 0163)`, name))
				bad = true
			case contains(fields, f):
				v.rep.extra("error", d.Path, fmt.Sprintf("%s/%d", at, j), "secret_in_body_invalid", fmt.Sprintf(`action "%s": secret_in_body names auth.%s twice (contract 0163)`, name, f))
				bad = true
			default:
				fields = append(fields, f)
			}
		}
		if bad {
			continue
		}
		req := asMap(a["request"])
		if _, ok := req["url"].(string); !ok {
			v.rep.extra("error", d.Path, at, "secret_in_body_invalid", fmt.Sprintf(`action "%s": secret_in_body needs a request.url (contract 0163)`, name))
			continue
		}
		body, isMap := req["body"].(map[string]any)
		if !isMap {
			v.rep.extra("error", d.Path, at, "secret_in_body_invalid", fmt.Sprintf(`action "%s": secret_in_body needs a request.body map (contract 0163)`, name))
			continue
		}
		if enc := orDefault(str(req, "encoding"), "json"); enc != "json" && enc != "form" {
			v.rep.extra("error", d.Path, fmt.Sprintf("actions/%d/request/encoding", i), "secret_in_body_invalid", fmt.Sprintf(`action "%s": secret_in_body needs a json or form body, not %s (contract 0163)`, name, enc))
			continue
		}
		if !declared {
			v.rep.extra("error", d.Path, at, "secret_in_body_invalid", fmt.Sprintf(`action "%s": secret_in_body needs hosts: listing the host it sends to (contract 0163)`, name))
			continue
		}
		for _, f := range fields {
			whole, partial := BodyPlaceholderUses(body, f)
			if whole != 1 || partial != 0 {
				v.rep.extra("error", d.Path, fmt.Sprintf("actions/%d/request/body", i), "secret_in_body_invalid", fmt.Sprintf(`action "%s": secret_in_body needs {auth.%s} exactly once in the body, as the whole value of a key; found %d whole and %d inside other text (contract 0163)`, name, f, whole, partial))
			}
		}
	}
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}
