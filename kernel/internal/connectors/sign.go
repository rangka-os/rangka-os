package connectors

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Canonical-string signatures (contract 0002, refinement of 11 Nov 2026): vendors such as DOKU sign a request with an
// HMAC over a few lines built from headers, the request path and a digest of the body, not over the raw body. The
// same line templates sign an outgoing call (auth.sign) and verify an incoming webhook (verify.signature.lines).
//
// Placeholders in a line or a sign header:
//
//	{auth.<field>}        the org's value of an auth field (outgoing and incoming)
//	{settings.<field>}    a connector setting (outgoing)
//	{request.id}          a fresh UUID v4 per outgoing call
//	{request.timestamp}   the call's time, UTC, 2006-01-02T15:04:05Z
//	{request.method}      GET, POST, ...
//	{request.target}      the path (outgoing: of the rendered URL; incoming: the hook's path), no host, no query
//	{request.digest}      base64(SHA-256(body bytes)); a line that names it is left out when there is no body
//	{header.<Name>}       an incoming request header (verify only)
//
// Outgoing only (contract 0087 §3): {request.epoch} (Unix seconds), {request.epoch_ms} (Unix milliseconds),
// {request.timestamp_compact} (YYYYMMDDHHmmss in timestamp_offset, else UTC) and {request.body} (the body as sent,
// lines only, at most maxSignBody bytes).
//
// Outgoing only (contract 0085): {request.date_rfc7231} (the call's time as an HTTP-date, GMT),
// {request.target_query} (the path and the query string as sent) and {request.http_version} (HTTP/1.1: a request
// that names it is sent over HTTP/1.1 only). auth.sign.value composes the signature header around {signature}.
//
// The lines are joined with "\n", without a trailing newline. A placeholder without a value fails: an outgoing call
// is not sent, an incoming webhook is refused (401). Nothing in this path is decided by an LLM.

var signPlaceholder = regexp.MustCompile(`\{(auth|settings|request|header)\.([A-Za-z0-9_-]+)\}`)

// signSpec is auth.sign of a connector.
type signSpec struct {
	alg      string
	key      string // auth field holding the HMAC key
	encoding string // base64 | hex
	header   string // where the signature goes
	prefix   string // put before the signature (HMACSHA256=)
	// value is the whole header value around {signature} (contract 0085 §2); "" = prefix + signature
	value   string
	lines   []string
	headers map[string]string // extra headers, each a line template ({request.id}, {auth.client_id})
	// tsOffset is timestamp_offset (+07:00): {request.timestamp} in that offset instead of UTC (contract 0077 §2)
	tsOffset string
	// aws-sigv4 (contract 0077 §1)
	service, region, keyID, sessionToken string
	// secret lists the connector's secret auth fields: none of them is filled into value (contract 0085 §2)
	secret map[string]bool
	// never lists auth fields that sign but are never sent: a template naming one is ErrKeySent (contract 0077 §4)
	never map[string]bool
}

func parseSign(v any) *signSpec {
	m := meta.AsMap(v)
	if m == nil {
		return nil
	}
	field := func(k string) string { return strings.TrimPrefix(strings.TrimSpace(meta.Str(m, k)), "auth.") }
	s := &signSpec{alg: meta.Str(m, "alg"), key: field("key"), encoding: meta.Str(m, "encoding"),
		header: meta.Str(m, "header"), prefix: meta.Str(m, "prefix"), value: meta.Str(m, "value"), headers: map[string]string{}, tsOffset: meta.Str(m, "timestamp_offset"),
		service: meta.Str(m, "service"), region: meta.Str(m, "region"), keyID: field("key_id"), sessionToken: field("session_token")}
	for _, l := range meta.AsList(m["lines"]) {
		s.lines = append(s.lines, fmt.Sprint(l))
	}
	for k, h := range meta.AsMap(m["headers"]) {
		s.headers[k] = fmt.Sprint(h)
	}
	return s
}

// errSignValue is a placeholder without a value.
var errSignValue = errors.New("signature placeholder without a value")

// fillLine replaces the placeholders of one template. drop is true when the line names {request.digest} and the
// request has no body (DOKU leaves the Digest line out of a GET).
func fillLine(tpl string, val func(scope, name string) (string, bool), hasBody bool) (string, bool, error) {
	if !hasBody && strings.Contains(tpl, "{request.digest}") {
		return "", true, nil
	}
	var missing string
	out := signPlaceholder.ReplaceAllStringFunc(tpl, func(s string) string {
		m := signPlaceholder.FindStringSubmatch(s)
		v, ok := val(m[1], m[2])
		if !ok && missing == "" {
			missing = s
		}
		return v
	})
	if missing != "" {
		return "", false, fmt.Errorf("%w: %s", errSignValue, missing)
	}
	return out, false, nil
}

// canonical joins the filled lines with "\n".
func canonical(lines []string, val func(scope, name string) (string, bool), hasBody bool) (string, error) {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		s, drop, err := fillLine(l, val, hasBody)
		if err != nil {
			return "", err
		}
		if !drop {
			out = append(out, s)
		}
	}
	return strings.Join(out, "\n"), nil
}

// digest is base64(SHA-256(body)).
func digest(body []byte) string {
	sum := sha256.Sum256(body)
	return base64.StdEncoding.EncodeToString(sum[:])
}

func mac(newHash func() hash.Hash, key, msg string) []byte {
	m := hmac.New(newHash, []byte(key))
	m.Write([]byte(msg))
	return m.Sum(nil)
}

func encodeSig(sum []byte, encoding string) (string, error) {
	switch strings.ToLower(encoding) {
	case "", "hex":
		return hex.EncodeToString(sum), nil
	case "base64":
		return base64.StdEncoding.EncodeToString(sum), nil
	}
	return "", fmt.Errorf("unsupported signature encoding %q", encoding)
}

func decodeSig(s, encoding string) ([]byte, error) {
	switch strings.ToLower(encoding) {
	case "", "hex":
		return hex.DecodeString(strings.ToLower(s))
	case "base64":
		// strict: one text per byte string (no stray padding bits), so a signature has one spelling
		return base64.StdEncoding.Strict().DecodeString(s)
	}
	return nil, fmt.Errorf("unsupported signature encoding %q", encoding)
}

// uuid4 is a random RFC 4122 version 4 UUID.
func uuid4() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// signNow is the clock of outgoing signatures (tests pin it).
var signNow = func() time.Time { return time.Now() }

// signValues resolves the placeholders of one outgoing call. The returned error pointer holds the first auth failure
// (an unset field is ErrNeedsAuth, a field in s.never is ErrKeySent) or a streamed file that could not be read for the
// body hash (ErrRequestFile); fillLine reports any other missing value. The body hashes cover the exact bytes sent,
// whatever the encoding (contract 0083 §8): they are computed only when a template names them, so a streamed body
// with file parts is read for them only then.
func signValues(s *signSpec, out *Rendered, target string, now time.Time, auth func(field string) (string, bool, error), set map[string]any) (func(scope, name string) (string, bool), *error) {
	ts := now.UTC().Format("2006-01-02T15:04:05Z")
	compact := now.UTC().Format("20060102150405")
	if off, ok := parseOffset(s.tsOffset); ok {
		ts = now.In(off).Format("2006-01-02T15:04:05") + s.tsOffset
		compact = now.In(off).Format("20060102150405")
	}
	// the request target as the HTTP client writes it (URL.RequestURI): the path, then ? and the raw query when the
	// URL has one, so the signed query is byte for byte the one sent (contract 0085 §1)
	targetQuery := target
	if u, err := url.Parse(out.URL); err == nil && out.URL != "" && (u.RawQuery != "" || u.ForceQuery) {
		targetQuery = target + "?" + u.RawQuery
	}
	reqVals := map[string]string{
		"id":           uuid4(),
		"timestamp":    ts,
		"method":       out.Method,
		"target":       target,
		"date_rfc7231": now.UTC().Format(http.TimeFormat),
		"target_query": targetQuery,
		"http_version": "HTTP/1.1",
		// contract 0087 §3: one instant per call; the body is signed (lines only), never sent
		"epoch":             strconv.FormatInt(now.Unix(), 10),
		"epoch_ms":          strconv.FormatInt(now.UnixMilli(), 10),
		"timestamp_compact": compact,
	}
	authErr := new(error)
	var bodySum []byte
	val := func(scope, name string) (string, bool) {
		switch scope {
		case "request":
			switch name {
			case "body":
				// copied only when a line names it, after signRequest's size check (contract 0087 §3)
				b, err := out.bodyBytes()
				if err != nil {
					if *authErr == nil {
						*authErr = err
					}
					return "", false
				}
				return string(b), true
			case "digest", "digest_hex":
				if bodySum == nil {
					sum, err := out.bodySum()
					if err != nil {
						if *authErr == nil {
							*authErr = err
						}
						return "", false
					}
					bodySum = sum
				}
				if name == "digest" {
					return base64.StdEncoding.EncodeToString(bodySum), true
				}
				return hex.EncodeToString(bodySum), true
			}
			v, ok := reqVals[name]
			return v, ok
		case "settings":
			v, ok := set[name]
			if !ok || v == nil {
				return "", false
			}
			return fmt.Sprint(v), true
		case "auth":
			if s.never[name] {
				if *authErr == nil {
					*authErr = fmt.Errorf("%w: auth.%s signs requests and is never sent", ErrKeySent, name)
				}
				return "", false
			}
			v, ok, err := auth(name)
			if *authErr != nil {
				return "", false
			}
			if err != nil {
				*authErr = err
			} else if !ok || v == "" {
				// an unset auth field is the org's missing setup, like any other {auth.x}
				*authErr = fmt.Errorf("%w: auth.%s is not set", ErrNeedsAuth, name)
			}
			return v, ok && err == nil && v != ""
		}
		return "", false
	}
	return val, authErr
}

// parseOffset reads timestamp_offset (+07:00).
func parseOffset(s string) (*time.Location, bool) {
	if len(s) != 6 || (s[0] != '+' && s[0] != '-') || s[3] != ':' {
		return nil, false
	}
	t, err := time.Parse("-07:00", s)
	if err != nil {
		return nil, false
	}
	_, secs := t.Zone()
	return time.FixedZone(s, secs), true
}

// signRequest adds the sign headers and the signature to a rendered request whose body bytes are final. auth reads
// an auth field's value (and marks the request as carrying a secret).
func signRequest(s *signSpec, out *Rendered, target string, auth func(field string) (string, bool, error), set map[string]any) error {
	if strings.EqualFold(s.alg, "aws-sigv4") {
		// the body is signed, never sent: not in the credential scope either (contract 0087 §3)
		if strings.Contains(s.region, bodyPlaceholder) || strings.Contains(s.service, bodyPlaceholder) {
			return errors.New("{request.body} goes in auth.sign.lines only, it is never sent")
		}
		return signSigV4(s, out, auth, set)
	}
	isRSA := strings.EqualFold(s.alg, "rsa-sha256")
	var newHash func() hash.Hash
	if !isRSA {
		var err error
		if newHash, err = hashOf(s.alg); err != nil {
			return err
		}
	}
	if s.header == "" || s.key == "" || len(s.lines) == 0 {
		return errors.New("auth.sign needs header, key and lines")
	}
	// contract 0085 §2: {signature} once, in value only
	if s.value != "" && s.prefix != "" {
		return errors.New("auth.sign takes value or prefix, not both")
	}
	if s.value != "" && strings.Count(s.value, sigPlaceholder) != 1 {
		return errors.New("auth.sign.value must contain {signature} exactly once")
	}
	templates := append([]string{s.value}, s.lines...)
	for _, h := range s.headers {
		templates = append(templates, h)
	}
	for _, tpl := range templates[1:] {
		if strings.Contains(tpl, sigPlaceholder) {
			return errors.New("{signature} goes in auth.sign.value only")
		}
	}
	for _, tpl := range templates {
		if strings.Contains(tpl, "{request.http_version}") {
			out.http1 = true // the signed version is the one sent (contract 0085 §3)
		}
	}
	// contract 0087 §3: the body is signed, never sent, and only up to maxSignBody
	for i, tpl := range templates {
		if i != 0 && i <= len(s.lines) {
			continue // a line
		}
		if strings.Contains(tpl, bodyPlaceholder) {
			return errors.New("{request.body} goes in auth.sign.lines only, it is never sent")
		}
	}
	if n := out.BodyLength(); n > maxSignBody {
		for _, l := range s.lines {
			if strings.Contains(l, bodyPlaceholder) {
				return fmt.Errorf("%w: the body is %d bytes, {request.body} signs at most %d", ErrSignBodyTooLarge, n, maxSignBody)
			}
		}
	}
	if s.tsOffset != "" {
		if _, ok := parseOffset(s.tsOffset); !ok {
			return fmt.Errorf("auth.sign.timestamp_offset %q is not +HH:MM", s.tsOffset)
		}
	}
	if target == "" {
		target = "/" // an URL without a path is sent as /
	}
	val, authErr := signValues(s, out, target, signNow(), auth, set)
	hasBody := out.HasBody()
	for k, tpl := range s.headers {
		v, _, err := fillLine(tpl, val, true)
		if *authErr != nil {
			return *authErr
		}
		if err != nil {
			return fmt.Errorf("auth.sign header %s: %w", k, err)
		}
		// the signed value replaces a header of the same name whatever its case (an action's own Request-Id)
		setHeader(out.Headers, k, v)
	}
	msg, err := canonical(s.lines, val, hasBody)
	if *authErr != nil {
		return *authErr
	}
	if err != nil {
		return fmt.Errorf("auth.sign: %w", err)
	}
	key, ok, err := auth(s.key)
	if err != nil {
		return err
	}
	if !ok || key == "" {
		return fmt.Errorf("%w: signing key %s is not set", ErrNeedsAuth, s.key)
	}
	var sum []byte
	if isRSA {
		if sum, err = rsaSign(key, msg); err != nil {
			return fmt.Errorf("auth.sign key %s: %w", s.key, err)
		}
	} else {
		sum = mac(newHash, key, msg)
	}
	sig, err := encodeSig(sum, s.encoding)
	if err != nil {
		return err
	}
	value := s.prefix + sig
	if s.value != "" {
		// each side of {signature} is filled on its own, so a value that renders the text {signature} stays as it is;
		// no secret field (the signing key included) is part of it, and a filled value cannot close a quoted parameter
		// or add one (contract 0085 §2)
		noKey := func(scope, name string) (string, bool) {
			if scope == "auth" && (name == s.key || s.secret[name]) {
				if *authErr == nil {
					*authErr = fmt.Errorf("%w: auth.sign.value names secret auth.%s", ErrKeySent, name)
				}
				return "", false
			}
			v, ok := val(scope, name)
			if ok && *authErr == nil && strings.ContainsFunc(v, func(r rune) bool { return r == '"' || r == '\\' || r < 0x20 || r == 0x7f }) {
				*authErr = fmt.Errorf("%w: the value of {%s.%s} holds a quote, a backslash or a control character", ErrSignValueInvalid, scope, name)
				return "", false
			}
			return v, ok
		}
		before, after, _ := strings.Cut(s.value, sigPlaceholder)
		var parts [2]string
		for i, tpl := range []string{before, after} {
			p, _, err := fillLine(tpl, noKey, true)
			if *authErr != nil {
				return *authErr
			}
			if err != nil {
				return fmt.Errorf("auth.sign.value: %w", err)
			}
			parts[i] = p
		}
		value = parts[0] + sig + parts[1]
	}
	setHeader(out.Headers, s.header, value)
	return nil
}

// bodyPlaceholder is the body as sent (contract 0087 §3), allowed in auth.sign.lines only; maxSignBody bounds it.
const (
	bodyPlaceholder = "{request.body}"
	maxSignBody     = 1 << 20
)

// sigPlaceholder marks where auth.sign.value puts the encoded signature (contract 0085 §2).
const sigPlaceholder = "{signature}"

// setHeader sets h, replacing a header of the same name in any case.
func setHeader(headers map[string]string, name, value string) {
	for h := range headers {
		if strings.EqualFold(h, name) {
			delete(headers, h)
		}
	}
	headers[name] = value
}
