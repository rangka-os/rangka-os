package store

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/richtext"
)

// Field types of contract 0111 §1. Each takes text and keeps a text column; coerceText normalises or refuses it.

var clockRe = regexp.MustCompile(`^([01]?[0-9]|2[0-3])[:.]([0-5][0-9])(?:[:.]([0-5][0-9]))?$`)

// NormalizeTime turns 8:30, 08.30, 08:30 or 08:30:15 into HH:MM (HH:MM:SS when seconds were given); ok is false for
// anything else.
func NormalizeTime(s string) (string, bool) {
	m := clockRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return "", false
	}
	h := m[1]
	if len(h) == 1 {
		h = "0" + h
	}
	out := h + ":" + m[2]
	if m[3] != "" {
		out += ":" + m[3]
	}
	return out, true
}

// NormalizeEmail trims s and lower-cases its domain; ok is false when s is not an e-mail address.
func NormalizeEmail(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 254 || strings.Count(s, "@") != 1 || strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return "", false
	}
	at := strings.IndexByte(s, '@')
	local, domain := s[:at], strings.ToLower(s[at+1:])
	if local == "" || len(local) > 64 || !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") ||
		strings.Contains(domain, "..") || strings.ContainsAny(domain, "()<>,;:\\\"[]") {
		return "", false
	}
	return local + "@" + domain, true
}

// NormalizeURL trims s, adds https:// when it has no scheme, and accepts only http and https URLs with a host.
func NormalizeURL(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" || strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 || strings.Contains(s, "\\") {
		return "", false
	}
	if !strings.Contains(s, "://") {
		if i := strings.IndexByte(s, ':'); i > 0 && !strings.ContainsAny(s[:i], "./") && !isPort(s[i+1:]) {
			return "", false // another scheme (javascript:, mailto:, data:)
		}
		s = "https://" + s
	}
	if len(s) > 2048 {
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return "", false
	}
	return s, true
}

// isPort reports whether s starts with digits up to the first / (tokoku.id:8080/x is a host and a port, not a scheme).
func isPort(s string) bool {
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Symbology is a barcode field's symbology: "code128" (the default) or "qr".
func Symbology(f *meta.Field) string {
	if s, _ := f.Raw["symbology"].(string); s == "qr" {
		return "qr"
	}
	return "code128"
}

// coerceTyped normalises the text of a contract 0111 type. handled is false for other types.
func coerceTyped(f *meta.Field, s string) (out string, handled bool, err error) {
	lbl := fieldLabel(f)
	switch f.Type {
	case "time":
		if strings.TrimSpace(s) == "" {
			return "", true, nil
		}
		t, ok := NormalizeTime(s)
		if !ok {
			return "", true, fmt.Errorf("%s: jam tidak valid. Contoh: 08:30", lbl)
		}
		return t, true, nil
	case "email":
		if strings.TrimSpace(s) == "" {
			return "", true, nil
		}
		e, ok := NormalizeEmail(s)
		if !ok {
			return "", true, fmt.Errorf("%s: alamat email tidak valid", lbl)
		}
		return e, true, nil
	case "url":
		if strings.TrimSpace(s) == "" {
			return "", true, nil
		}
		u, ok := NormalizeURL(s)
		if !ok {
			return "", true, fmt.Errorf("%s: alamat web tidak valid. Contoh: https://tokoku.id", lbl)
		}
		return u, true, nil
	case "barcode":
		s = strings.TrimSpace(s)
		if s == "" {
			return "", true, nil
		}
		if Symbology(f) == "qr" {
			if len([]rune(s)) > 1024 {
				return "", true, errors.New(lbl + ": isi kode QR paling banyak 1.024 karakter")
			}
			return s, true, nil
		}
		if len(s) > 80 || strings.IndexFunc(s, func(r rune) bool { return r < ' ' || r > '~' }) >= 0 {
			return "", true, errors.New(lbl + ": isi barcode hanya huruf, angka dan tanda baca biasa, paling banyak 80")
		}
		return s, true, nil
	case "richtext":
		h := richtext.Sanitize(s)
		if len(h) > richtext.MaxBytes {
			return "", true, errors.New(lbl + ": teks terlalu panjang (paling banyak 100.000 byte)")
		}
		return h, true, nil
	}
	return "", false, nil
}
