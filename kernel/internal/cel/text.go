package cel

import (
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"hash"
	"net/url"
	"strings"
	"unicode/utf8"
)

// Hash, base64, URL and text functions for connectors and flows (contract 0087 §1). They are pure and bounded: every
// text argument is at most maxTextArg bytes and split gives at most maxSplit items. No function here reads an auth
// value or takes a key: expressions never see secrets.

const (
	maxTextArg = 1 << 20
	maxSplit   = 10000
)

var hashes = map[string]func() hash.Hash{"sha256": sha256.New, "sha512": sha512.New, "sha1": sha1.New, "md5": md5.New}

// textArg reads a text argument: null stays null (ok false), anything but text is an error, and a text above the
// bound is an error.
func textArg(fn string, v any) (string, bool, error) {
	switch s := Unwrap(v).(type) {
	case nil:
		return "", false, nil
	case string:
		if len(s) > maxTextArg {
			return "", false, errf("%s() takes text up to %d bytes, got %d", fn, maxTextArg, len(s))
		}
		return s, true, nil
	}
	return "", false, errf("%s() needs text, got %s (write string(x))", fn, typeName(v))
}

// textFunc evaluates the functions of contract 0087 §1; handled is false for any other name.
func textFunc(fn string, args []any) (out any, handled bool, err error) {
	if newHash, ok := hashes[fn]; ok {
		if len(args) < 1 || len(args) > 2 {
			return nil, true, errf("%s() takes text and an optional encoding ('hex' or 'base64')", fn)
		}
		enc := "hex"
		if len(args) == 2 {
			e, ok := Unwrap(args[1]).(string)
			if !ok || (e != "hex" && e != "base64") {
				return nil, true, errf("%s() encoding is 'hex' or 'base64', got %v", fn, Unwrap(args[1]))
			}
			enc = e
		}
		s, ok, err := textArg(fn, args[0])
		if err != nil || !ok || s == "" {
			return nil, true, err // nothing to hash: null, not the hash of nothing (contract 0087 §1)
		}
		h := newHash()
		h.Write([]byte(s))
		if enc == "base64" {
			return base64.StdEncoding.EncodeToString(h.Sum(nil)), true, nil
		}
		return hex.EncodeToString(h.Sum(nil)), true, nil
	}
	one := func() (string, bool, error) {
		if len(args) != 1 {
			return "", false, errf("%s() takes 1 argument, got %d", fn, len(args))
		}
		return textArg(fn, args[0])
	}
	switch fn {
	case "base64_encode", "base64url_encode", "base64_decode", "url_encode", "url_decode":
		s, ok, err := one()
		if err != nil || !ok {
			return nil, true, err
		}
		switch fn {
		case "base64_encode":
			return base64.StdEncoding.EncodeToString([]byte(s)), true, nil
		case "base64url_encode":
			return base64.RawURLEncoding.EncodeToString([]byte(s)), true, nil
		case "base64_decode":
			// canonical only (contract 0087 §1): one alphabet, padded correctly or not at all, no line breaks, no
			// stray bits, so a decoded value compares the same as its one encoding
			urlSafe, std := strings.ContainsAny(s, "-_"), strings.ContainsAny(s, "+/")
			if (urlSafe && std) || strings.ContainsAny(s, "\r\n") {
				return nil, true, errf("base64_decode(): not canonical base64 (one alphabet, no line breaks)")
			}
			enc := base64.RawStdEncoding
			switch {
			case urlSafe && strings.HasSuffix(s, "="):
				enc = base64.URLEncoding
			case urlSafe:
				enc = base64.RawURLEncoding
			case strings.HasSuffix(s, "="):
				enc = base64.StdEncoding
			}
			b, err := enc.Strict().DecodeString(s)
			if err != nil {
				return nil, true, errf("base64_decode(): not canonical base64: %v", err)
			}
			if !utf8.Valid(b) {
				return nil, true, errf("base64_decode(): the decoded bytes are not text (UTF-8)")
			}
			return string(b), true, nil
		case "url_encode":
			return url.QueryEscape(s), true, nil
		default:
			d, err := url.QueryUnescape(s)
			if err != nil {
				return nil, true, errf("url_decode(): %v", err)
			}
			return d, true, nil
		}
	case "url_query":
		if len(args) != 2 {
			return nil, true, errf("url_query() takes a URL and a parameter name")
		}
		name, ok := Unwrap(args[1]).(string)
		if !ok {
			return nil, true, errf("url_query() needs the parameter name as text")
		}
		s, ok, err := textArg(fn, args[0])
		if err != nil || !ok {
			return nil, true, err
		}
		raw := s
		if i := strings.IndexByte(s, '?'); i >= 0 {
			raw = s[i+1:]
		} else if strings.Contains(s, "://") {
			return nil, true, nil // a URL without a query
		}
		if i := strings.IndexByte(raw, '#'); i >= 0 {
			raw = raw[:i]
		}
		// pair by pair: a malformed pair fails only when it is the one asked for (contract 0087 §1)
		for _, pair := range strings.Split(raw, "&") {
			rk, rv, _ := strings.Cut(pair, "=")
			k, kerr := url.QueryUnescape(rk)
			if kerr != nil && rk != name {
				continue
			}
			if k != name && rk != name {
				continue
			}
			if kerr != nil || strings.Contains(pair, ";") {
				return nil, true, errf("url_query(): parameter %s is malformed", name)
			}
			v, err := url.QueryUnescape(rv)
			if err != nil {
				return nil, true, errf("url_query(): parameter %s: %v", name, err)
			}
			return v, true, nil
		}
		return nil, true, nil
	}
	return nil, false, nil
}

// textMethod evaluates the text methods of contract 0087 §1 (the CEL strings extension's split, substring, indexOf,
// lastIndexOf); handled is false for any other name.
func textMethod(name, s string, args []any) (out any, handled bool, err error) {
	switch name {
	case "split", "substring", "indexOf", "lastIndexOf":
	default:
		return nil, false, nil
	}
	if len(s) > maxTextArg {
		return nil, true, errf("%s() takes text up to %d bytes, got %d", name, maxTextArg, len(s))
	}
	intArg := func(i int) (int64, error) {
		n, ok := toInt(Unwrap(args[i]))
		if !ok {
			return 0, errf("%s() needs a whole number, got %s", name, typeName(args[i]))
		}
		return n, nil
	}
	textAt := func(i int) (string, error) {
		t, ok := Unwrap(args[i]).(string)
		if !ok {
			return "", errf("%s() needs text, got %s", name, typeName(args[i]))
		}
		return t, nil
	}
	switch name {
	case "split":
		if len(args) < 1 || len(args) > 2 {
			return nil, true, errf("split() takes a separator and an optional limit")
		}
		sep, err := textAt(0)
		if err != nil {
			return nil, true, err
		}
		n := int64(-1)
		if len(args) == 2 {
			if n, err = intArg(1); err != nil {
				return nil, true, err
			}
		}
		if n == 0 {
			return []any{}, true, nil
		}
		if n < 0 || n > maxSplit+1 {
			n = maxSplit + 1
		}
		parts := strings.SplitN(s, sep, int(n))
		if len(parts) > maxSplit {
			return nil, true, errf("split() gives at most %d items", maxSplit)
		}
		out := make([]any, len(parts))
		for i, p := range parts {
			out[i] = p
		}
		return out, true, nil
	case "substring":
		if len(args) < 1 || len(args) > 2 {
			return nil, true, errf("substring() takes a start and an optional end")
		}
		r := []rune(s)
		start, err := intArg(0)
		if err != nil {
			return nil, true, err
		}
		end := int64(len(r))
		if len(args) == 2 {
			if end, err = intArg(1); err != nil {
				return nil, true, err
			}
		}
		if start < 0 || end > int64(len(r)) || start > end {
			return nil, true, errf("substring(%d, %d) is out of range for text of %d characters", start, end, len(r))
		}
		return string(r[start:end]), true, nil
	default: // indexOf, lastIndexOf
		if len(args) != 1 {
			return nil, true, errf("%s() takes 1 argument", name)
		}
		t, err := textAt(0)
		if err != nil {
			return nil, true, err
		}
		i := strings.Index(s, t)
		if name == "lastIndexOf" {
			i = strings.LastIndex(s, t)
		}
		if i < 0 {
			return int64(-1), true, nil
		}
		return int64(utf8.RuneCountInString(s[:i])), true, nil
	}
}
