package connectors

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/hmac"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math"
	"math/big"
	"math/rand/v2"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Signed messages, composite headers, keys that are not text, freshness and replay (contract 0086 §3 to §5, §7).
//
//	verify:
//	  signature:
//	    header: Stripe-Signature
//	    parse: {separator: ',', pair: '=', keys: {t: timestamp, v1: signature}}
//	    message: '{timestamp}.{body.raw}'
//	    alg: hmac-sha256            # hmac-sha1 | hmac-sha256 | hmac-sha512 | ecdsa-sha256
//	    key: signing_secret
//	    key_encoding: text          # text | hex | base64, after key_prefix is removed
//	    encoding: hex
//	    timestamp: '{header.X-Slack-Request-Timestamp}'
//	    timestamp_format: unix      # unix | unix_ms | rfc3339
//	    max_age: 5m
//	    replay: '{body.signature.token}'
//
// Every accepted version of the key and every candidate signature are tried in constant time. Refusals name a
// reason only: the raw body, the headers and the signature are never logged.

var messagePlaceholder = regexp.MustCompile(`\{(?:(body|header|request|form|auth)\.([^{}]+)|(timestamp|signature))\}`)

// errNoValue is a placeholder of a signed message without a value.
var errNoValue = errors.New("signature parts incomplete")

// fillMessage fills a message, timestamp or replay template for one request. A {body.<path>} that is missing or null
// is empty text; any other placeholder without a value is errNoValue.
func fillMessage(tpl string, h *hookReq, auth func(string) (string, bool), withSig bool) (string, error) {
	var failed error
	out := messagePlaceholder.ReplaceAllStringFunc(tpl, func(s string) string {
		if failed != nil {
			return ""
		}
		m := messagePlaceholder.FindStringSubmatch(s)
		scope, name := m[1], m[2]
		if m[3] != "" {
			scope = m[3]
		}
		switch scope {
		case "body":
			if name == "raw" {
				return string(h.raw)
			}
			v, _, err := h.bodyPath(name)
			if err != nil {
				failed = errNoValue
			}
			return v
		case "header":
			if v := h.r.Header.Get(name); v != "" {
				return v
			}
		case "request":
			switch name {
			case "method":
				return h.r.Method
			case "url":
				return h.url()
			case "target":
				return h.r.URL.EscapedPath()
			case "body_sha256_hex":
				sum := sha256.Sum256(h.raw)
				return hex.EncodeToString(sum[:])
			}
		case "form":
			if name == "sorted" && h.kind == "form" {
				if v, ok := h.formSorted(); ok {
					return v
				}
			}
		case "auth":
			if auth != nil {
				if v, ok := auth(name); ok && v != "" {
					return v
				}
			}
		case "timestamp":
			if h.timestamp != "" {
				return h.timestamp
			}
		case "signature":
			if withSig && h.signature != "" {
				return h.signature
			}
		}
		failed = errNoValue
		return ""
	})
	if failed != nil {
		return "", failed
	}
	return out, nil
}

// decodeKey turns an auth value into HMAC key bytes: key_prefix removed, then key_encoding.
func decodeKey(k, prefix, encoding string) ([]byte, error) {
	k = strings.TrimSpace(k)
	if prefix != "" {
		k = strings.TrimPrefix(k, prefix)
	}
	switch strings.ToLower(encoding) {
	case "", "text":
		return []byte(k), nil
	case "hex":
		return hex.DecodeString(strings.ToLower(k))
	case "base64":
		if b, err := base64.StdEncoding.DecodeString(k); err == nil {
			return b, nil
		}
		return base64.RawStdEncoding.DecodeString(strings.TrimRight(k, "="))
	}
	return nil, fmt.Errorf("unsupported key encoding %q", encoding)
}

// publicDER reads a public key's DER bytes: PEM, or base64 DER (as SendGrid and DANA show it).
func publicDER(k string) ([]byte, error) {
	k = strings.TrimSpace(k)
	if b, _ := pem.Decode([]byte(k)); b != nil {
		return b.Bytes, nil
	}
	return base64.StdEncoding.DecodeString(strings.Join(strings.Fields(k), ""))
}

// rsaKey reads an RSA public key (PKIX or PKCS #1).
func rsaKey(k string) (*rsa.PublicKey, error) {
	der, err := publicDER(k)
	if err != nil {
		return nil, err
	}
	if pub, err := x509.ParsePKIXPublicKey(der); err == nil {
		if r, ok := pub.(*rsa.PublicKey); ok {
			return r, nil
		}
		return nil, errors.New("not an RSA public key")
	}
	return x509.ParsePKCS1PublicKey(der)
}

// publicKey reads an ECDSA public key: PEM, or base64 DER (as SendGrid shows it).
func publicKey(k string) (*ecdsa.PublicKey, error) {
	der, err := publicDER(k)
	if err != nil {
		return nil, err
	}
	pub, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, err
	}
	ec, ok := pub.(*ecdsa.PublicKey)
	if !ok {
		return nil, errors.New("not an ECDSA public key")
	}
	return ec, nil
}

// parseTimestamp reads a timestamp text in a declared format.
func parseTimestamp(s, format string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	switch format {
	case "", "unix":
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return time.Time{}, false
		}
		sec, frac := math.Modf(f)
		return time.Unix(int64(sec), int64(frac*1e9)), true
	case "unix_ms":
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return time.Time{}, false
		}
		return time.UnixMilli(n), true
	case "rfc3339":
		t, err := time.Parse(time.RFC3339Nano, s)
		return t, err == nil
	}
	return time.Time{}, false
}

// refuse is a 401 with a reason.
func refuse(reason string) (HookResult, bool) {
	return HookResult{Status: 401, Body: reason}, false
}

// candidates finds the signatures of a request: a body field, or a header (with prefix or parse). A parse role
// timestamp sets h.timestamp.
func candidates(sig map[string]any, h *hookReq) ([]string, string) {
	if field := meta.Str(sig, "field"); field != "" {
		v, ok, err := h.bodyPath(field)
		if v = strings.TrimSpace(v); err != nil || !ok || v == "" {
			return nil, "signature missing"
		}
		if p := meta.Str(sig, "prefix"); p != "" {
			if !strings.HasPrefix(v, p) {
				return nil, "signature prefix missing"
			}
			v = v[len(p):]
		}
		return []string{v}, ""
	}
	got := strings.TrimSpace(h.r.Header.Get(meta.Str(sig, "header")))
	if got == "" {
		return nil, "signature missing"
	}
	if ps := meta.AsMap(sig["parse"]); ps != nil {
		sep, pair := orDefault(meta.Str(ps, "separator"), ","), orDefault(meta.Str(ps, "pair"), "=")
		roles := meta.AsMap(ps["keys"])
		out := []string{}
		for _, it := range strings.Split(got, sep) {
			k, v, ok := strings.Cut(strings.TrimSpace(it), pair)
			if !ok {
				continue
			}
			switch meta.Str(roles, strings.TrimSpace(k)) {
			case "signature":
				if v = strings.TrimSpace(v); v != "" {
					out = append(out, v)
				}
			case "timestamp":
				if h.timestamp == "" {
					h.timestamp = strings.TrimSpace(v)
				}
			}
		}
		if len(out) == 0 {
			return nil, "signature missing"
		}
		return out, ""
	}
	if p := meta.Str(sig, "prefix"); p != "" {
		if !strings.HasPrefix(got, p) {
			return nil, "signature prefix missing"
		}
		got = got[len(p):]
	} else if a := meta.Str(sig, "alg"); a == "ecdsa-sha256" || a == "rsa-sha256" {
		// a public-key signature is base64 unless declared otherwise: no short prefix to strip
	} else if i := strings.Index(got, "="); i > 0 && i < 10 && meta.Str(sig, "encoding") != "base64" {
		got = got[i+1:]
	}
	return []string{got}, ""
}

// checkSignature verifies verify.signature (a header or body-field HMAC or ECDSA signature over the raw body, lines or
// a message) against the accepted keys, then the freshness window. auth reads other auth fields. It sets
// h.signature to the matched candidate.
func checkSignature(sig map[string]any, h *hookReq, keys []string, auth func(string) (string, bool), now time.Time) (HookResult, bool) {
	alg := strings.ToLower(meta.Str(sig, "alg"))
	if alg == "md5" {
		// md5 is a body-field plain hash only (concat, contract 0086 §8), never an HMAC
		return HookResult{Status: 500, Body: "verify.signature alg md5 is only for concat"}, false
	}
	if res, ok := signedConfig(sig); !ok {
		return res, false
	}
	if res, ok := signedItems(sig, h); !ok {
		return res, false
	}
	cands, missing := candidates(sig, h)
	if missing != "" {
		return refuse(missing)
	}
	if tpl := meta.Str(sig, "timestamp"); tpl != "" && h.timestamp == "" {
		if v, err := fillMessage(tpl, h, auth, false); err == nil {
			h.timestamp = strings.TrimSpace(v)
		}
	}
	enc := meta.Str(sig, "encoding")
	public := alg == "ecdsa-sha256" || alg == "rsa-sha256"
	if public && enc == "" {
		enc = "base64"
	}
	if public && len(cands) > maxPublicCandidates {
		// each candidate is a public-key verify per key version: bound the work one request can cause
		return refuse("too many signatures")
	}
	type cand struct {
		text string
		sum  []byte
	}
	decoded := []cand{}
	for _, c := range cands {
		if b, err := decodeSig(c, enc); err == nil && len(b) > 0 {
			decoded = append(decoded, cand{c, b})
		}
	}
	if len(decoded) == 0 {
		return refuse("signature is not " + strings.ToLower(orDefault(enc, "hex")))
	}
	msg := h.raw
	if lines := meta.AsList(sig["lines"]); len(lines) > 0 {
		// canonical lines (DOKU Non-SNAP): headers of this request, the hook's path, a digest of the raw body
		tpl := make([]string, len(lines))
		for i, l := range lines {
			tpl[i] = fmt.Sprint(l)
		}
		reqVals := map[string]string{"method": h.r.Method, "target": h.r.URL.EscapedPath(), "digest": digest(h.raw)}
		val := func(scope, name string) (string, bool) {
			switch scope {
			case "request":
				v, ok := reqVals[name]
				return v, ok
			case "header":
				v := h.r.Header.Get(name)
				return v, v != ""
			case "auth":
				if auth == nil {
					return "", false
				}
				return auth(name)
			}
			return "", false
		}
		text, err := canonical(tpl, val, len(h.raw) > 0)
		if err != nil {
			return refuse("signature lines incomplete")
		}
		msg = []byte(text)
	} else if tpl := meta.Str(sig, "message"); tpl != "" {
		text, err := fillMessage(tpl, h, auth, false)
		if err != nil {
			return refuse("signature parts incomplete")
		}
		msg = []byte(text)
	}
	matched := ""
	var matchedSum []byte
	var curveN *big.Int
	if alg == "rsa-sha256" {
		sum := sha256.Sum256(msg)
		for _, k := range keys {
			pub, err := rsaKey(k)
			if err != nil {
				return refuse("public key does not parse")
			}
			for _, c := range decoded {
				if rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], c.sum) == nil {
					matched, matchedSum = c.text, c.sum
				}
			}
		}
	} else if alg == "ecdsa-sha256" {
		sum := sha256.Sum256(msg)
		for _, k := range keys {
			pub, err := publicKey(k)
			if err != nil {
				return refuse("public key does not parse")
			}
			for _, c := range decoded {
				if ecdsa.VerifyASN1(pub, sum[:], c.sum) {
					matched, matchedSum, curveN = c.text, c.sum, pub.Curve.Params().N
				}
			}
		}
	} else {
		newHash, err := hashOf(alg)
		if err != nil {
			return HookResult{Status: 500, Body: err.Error()}, false
		}
		for _, k := range keys {
			kb, err := decodeKey(k, meta.Str(sig, "key_prefix"), meta.Str(sig, "key_encoding"))
			if err != nil || len(kb) == 0 {
				return refuse("key is not " + strings.ToLower(orDefault(meta.Str(sig, "key_encoding"), "text")))
			}
			m := hmac.New(newHash, kb)
			m.Write(msg)
			sum := m.Sum(nil)
			for _, c := range decoded {
				if hmac.Equal(sum, c.sum) && matched == "" {
					matched, matchedSum = c.text, c.sum
				}
			}
		}
	}
	if matched == "" {
		return refuse("signature does not match")
	}
	// {signature} in replay is the canonical form of the matched signature, never its spelling: hex case, base64
	// padding bits and ECDSA's s / n-s give one value per signature (contract 0086 §4)
	h.signature = canonicalSig(matchedSum, curveN)
	if ma := meta.Str(sig, "max_age"); ma != "" {
		d, err := time.ParseDuration(ma)
		if err != nil || d <= 0 {
			return HookResult{Status: 500, Body: "verify.signature.max_age is not a duration"}, false
		}
		ts, ok := parseTimestamp(h.timestamp, meta.Str(sig, "timestamp_format"))
		if !ok || now.Sub(ts) > d || ts.Sub(now) > d {
			return refuse("timestamp outside max_age")
		}
	}
	return HookResult{}, true
}

// verify checks a trigger's verify: block (0002, 0017 §7, 0086): signature (header, body field, concat), header +
// equals, field + equals. Every check the block declares must pass; a block that declares none, or a half check
// (header or field without equals, equals alone, an unknown key), refuses every request: a typo never turns a webhook
// into an unauthenticated one. A signature with replay: records the delivery's value (replay).
func (rt *Runtime) verify(ctx context.Context, org, connector string, present bool, verify map[string]any, h *hookReq) (HookResult, bool) {
	if !present {
		return HookResult{}, true
	}
	for k := range verify {
		switch k {
		case "signature", "header", "equals", "field", "challenge":
		default:
			return refuse("verify has an unknown check " + k)
		}
	}
	hd, fd, eq := meta.Str(verify, "header"), meta.Str(verify, "field"), meta.Str(verify, "equals")
	_, hasSig := verify["signature"]
	sig := meta.AsMap(verify["signature"])
	switch {
	case hasSig && sig == nil, hd != "" && eq == "", fd != "" && eq == "", eq != "" && hd == "" && fd == "":
		return refuse("verify has an incomplete check")
	case sig == nil && eq == "":
		return refuse("verify has no check")
	}
	if sig != nil {
		if res, ok := rt.verifySignature(ctx, org, connector, sig, h); !ok {
			return res, false
		}
	}
	if fd != "" {
		if res, ok := rt.verifyField(ctx, org, connector, fd, eq, h); !ok {
			return res, false
		}
	}
	if hd != "" {
		got := h.r.Header.Get(hd)
		if got == "" {
			return refuse("token missing")
		}
		keys, err := rt.authAccepted(ctx, org, connector, eq)
		if err != nil || len(keys) == 0 {
			return refuse("connector_needs_auth")
		}
		match := false
		for _, k := range keys {
			if subtle.ConstantTimeCompare([]byte(got), []byte(k)) == 1 {
				match = true
			}
		}
		if !match {
			return refuse("token does not match")
		}
	}
	return HookResult{}, true
}

// verifySignature checks verify.signature and records its replay value.
func (rt *Runtime) verifySignature(ctx context.Context, org, connector string, sig map[string]any, h *hookReq) (HookResult, bool) {
	if _, concat := sig["concat"]; concat {
		// the signature is a plain hash of body fields and the key (Midtrans)
		return rt.verifyBody(ctx, org, connector, sig, h.raw)
	}
	keys, err := rt.authAccepted(ctx, org, connector, meta.Str(sig, "key"))
	if err != nil || len(keys) == 0 {
		return refuse("connector_needs_auth")
	}
	auth := func(name string) (string, bool) {
		v, ok, err := rt.authValue(ctx, org, connector, name)
		return v, ok && err == nil && v != ""
	}
	if res, ok := checkSignature(sig, h, keys, auth, rt.now()); !ok {
		return res, false
	}
	if tpl := meta.Str(sig, "replay"); tpl != "" {
		return rt.replay(ctx, org, connector, tpl, h, auth)
	}
	return HookResult{}, true
}

// fieldValues collects a body path's values; a segment ending in [] walks a list. A form body names one field.
func fieldValues(h *hookReq, path string) []any {
	if h.kind == "form" {
		v, err := h.formValues()
		if err != nil {
			return nil
		}
		out := []any{}
		for _, s := range v[path] {
			out = append(out, s)
		}
		return out
	}
	body, ok := h.signedJSON()
	if !ok {
		return nil
	}
	cur := []any{body}
	for _, seg := range strings.Split(path, ".") {
		flat := strings.HasSuffix(seg, "[]")
		name := strings.TrimSuffix(seg, "[]")
		next := []any{}
		for _, x := range cur {
			v := x
			if name != "" {
				v = meta.AsMap(x)[name]
			}
			if flat {
				next = append(next, meta.AsList(v)...)
			} else {
				next = append(next, v)
			}
		}
		cur = next
	}
	return cur
}

// verifyField checks that every value at a body path equals a secret auth field (Microsoft Graph clientState).
func (rt *Runtime) verifyField(ctx context.Context, org, connector, path, equals string, h *hookReq) (HookResult, bool) {
	vals := fieldValues(h, path)
	if len(vals) == 0 {
		return refuse("token missing")
	}
	keys, err := rt.authAccepted(ctx, org, connector, equals)
	if err != nil || len(keys) == 0 {
		return refuse("connector_needs_auth")
	}
	for _, v := range vals {
		s, ok := v.(string)
		if !ok || s == "" {
			return refuse("token missing")
		}
		match := false
		for _, k := range keys {
			if subtle.ConstantTimeCompare([]byte(s), []byte(k)) == 1 {
				match = true
			}
		}
		if !match {
			return refuse("token does not match")
		}
	}
	return HookResult{}, true
}

// replayKeep is how long a seen replay value is kept: twice the longest max_age (24 h).
const replayKeep = "48 hours"

// replay records what a genuine delivery uses once (0086 §4): the same value with the same raw body is a vendor retry
// and goes on; with another body it is refused. Values are kept per org and connector, not per trigger: a token one
// trigger has seen cannot be spent on a sibling trigger with the same key.
func (rt *Runtime) replay(ctx context.Context, org, connector, tpl string, h *hookReq, auth func(string) (string, bool)) (HookResult, bool) {
	v, err := fillMessage(tpl, h, auth, true)
	if err != nil || v == "" {
		return refuse("replay value missing")
	}
	vh := sha256.Sum256([]byte(v))
	bh := sha256.Sum256(h.raw)
	vk, bk := hex.EncodeToString(vh[:]), hex.EncodeToString(bh[:])
	res, err := rt.DB.Query(ctx, `insert into rk_hook_replays (org_id, connector, value_hash, body_hash) values ($1, $2, $3, $4)
		on conflict do nothing returning value_hash`, org, connector, vk, bk)
	if err != nil {
		rt.logf("connectors: replay: %v", err)
		return HookResult{Status: 500, Body: "could not record the delivery"}, false
	}
	if rand.IntN(200) == 0 {
		rt.DB.Exec(ctx, "delete from rk_hook_replays where at < now() - interval '"+replayKeep+"'")
	}
	if len(res.Rows) == 1 {
		return HookResult{}, true
	}
	seen, err := rt.DB.Query(ctx, `select body_hash from rk_hook_replays where org_id = $1 and connector = $2 and value_hash = $3`,
		org, connector, vk)
	if err != nil || len(seen.Rows) != 1 {
		return HookResult{Status: 500, Body: "could not record the delivery"}, false
	}
	if fmt.Sprint(seen.Rows[0][0]) == bk {
		return HookResult{}, true
	}
	return refuse("replayed")
}
