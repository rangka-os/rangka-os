package api

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Visitor normalisation (contract 0109 §2): the phone, email and name an open page's visitor types, in the one shape
// the record keeps. Catalogue and intake call these; a value that does not fit is refused, never repaired further.

const (
	portalNameMin  = 2
	portalNameMax  = 60
	portalEmailMax = 254
)

// portalPhone drops spaces, "-", ".", "(" and ")". A leading 00 reads as "+". A leading 0 or 62 becomes +62; any other
// +<cc> is kept. One 0 right after +62 is dropped ("+62 0812…" is +62812…). The result is "+" and 8 to 15 ASCII
// digits, the first not 0. phone() in web/portal/visitor.js is the same steps.
func portalPhone(s string) (string, bool) {
	s = strings.Map(func(r rune) rune {
		switch r {
		case ' ', '-', '.', '(', ')':
			return -1
		}
		return r
	}, s)
	if strings.HasPrefix(s, "00") {
		s = "+" + s[2:]
	}
	switch {
	case strings.HasPrefix(s, "+"):
	case strings.HasPrefix(s, "0"):
		s = "+62" + s[1:]
	case strings.HasPrefix(s, "62"):
		s = "+" + s
	default:
		return "", false
	}
	if strings.HasPrefix(s, "+620") {
		s = "+62" + s[4:]
	}
	if n := len(s) - 1; n < 8 || n > 15 || s[1] == '0' {
		return "", false
	}
	for i := 1; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return "", false
		}
	}
	return s, true
}

// portalEmail trims and lower-cases: one "@", a name before it, a "." inside the domain, no spaces, at most 254 bytes.
func portalEmail(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) > portalEmailMax || strings.Count(s, "@") != 1 {
		return "", false
	}
	local, domain, _ := strings.Cut(s, "@")
	if local == "" || !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") {
		return "", false
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return "", false
		}
	}
	return s, true
}

// portalName trims, refuses control characters (portalText would replace them) and keeps 2 to 60 characters.
func portalName(s string) (string, bool) {
	s = strings.TrimSpace(s)
	for _, r := range s {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	if n := utf8.RuneCountInString(s); n < portalNameMin || n > portalNameMax {
		return "", false
	}
	return s, true
}

// portalVisitorSpec lists the declared visitor keys for the page's data: {"name": {"required": true}, …}.
func portalVisitorSpec(p *meta.Portal) map[string]any {
	out := map[string]any{}
	for key, k := range map[string]meta.PortalVisitorKey{"name": p.Visitor.Name, "phone": p.Visitor.Phone, "email": p.Visitor.Email} {
		if k.Field != "" {
			out[key] = map[string]any{"required": k.Required}
		}
	}
	return out
}

// portalVisitorInput writes the declared visitor keys from body["visitor"] into input. On an order_page,
// body["guest"] stands in for visitor.name. It returns the visitor's normalised phone ("" when none).
func portalVisitorInput(p *meta.Portal, body, input map[string]any) (phone string, perr *portalErr) {
	return portalVisitorKeys(p, body, input, false)
}

// portalVisitorKept is portalVisitorInput for a table's request (call the waiter, ask for the bill): a missing or
// invalid key is left out, never refused, so a guest who has not typed a required phone can still call for help.
func portalVisitorKept(p *meta.Portal, body, input map[string]any) {
	portalVisitorKeys(p, body, input, true)
}

func portalVisitorKeys(p *meta.Portal, body, input map[string]any, lenient bool) (phone string, perr *portalErr) {
	raw, _ := body["visitor"].(map[string]any)
	if raw == nil {
		raw = map[string]any{}
	}
	if p.Type == "order_page" {
		if _, set := raw["name"]; !set && body["guest"] != nil {
			raw = map[string]any{"name": body["guest"], "phone": raw["phone"], "email": raw["email"]}
		}
	}
	keys := []struct {
		key  string
		spec meta.PortalVisitorKey
		norm func(string) (string, bool)
		msg  string
	}{
		{"name", p.Visitor.Name, portalName, "Nama 2 sampai 60 huruf, tanpa karakter kontrol."},
		{"phone", p.Visitor.Phone, portalPhone, "Nomor telepon tidak valid. Contoh: 0812 3456 7890."},
		{"email", p.Visitor.Email, portalEmail, "Alamat email tidak valid."},
	}
	for _, k := range keys {
		if k.spec.Field == "" {
			continue
		}
		v, present := raw[k.key]
		str, isStr := v.(string)
		if present && v != nil && !isStr {
			if lenient {
				continue
			}
			return "", visitorErr("visitor_"+k.key, k.key, k.msg)
		}
		if strings.TrimSpace(str) == "" {
			if k.spec.Required && !lenient {
				return "", visitorErr("visitor_required", k.key, "Isi "+map[string]string{"name": "nama", "phone": "nomor telepon", "email": "email"}[k.key]+" dulu ya.")
			}
			continue
		}
		n, ok := k.norm(str)
		if !ok {
			if lenient {
				continue
			}
			return "", visitorErr("visitor_"+k.key, k.key, k.msg)
		}
		input[k.spec.Field] = n
		if k.key == "phone" {
			phone = n
		}
	}
	return phone, nil
}

func visitorErr(code, key, msg string) *portalErr {
	return &portalErr{status: 400, code: code, key: key, msg: msg}
}
