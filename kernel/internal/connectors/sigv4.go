package connectors

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// AWS Signature Version 4 (contract 0077 §1): auth.sign with alg aws-sigv4 signs the rendered request the way AWS's
// SDKs do. Signed headers are host, x-amz-date and every X-Amz-* header of the request; Content-Type and Accept are
// set by Call after rendering, so they stay unsigned. The query string is rewritten to its canonical form, so the
// vendor reads exactly what was signed.

// signSigV4 adds X-Amz-Date (and X-Amz-Security-Token, X-Amz-Content-Sha256 for s3) and the Authorization header.
func signSigV4(s *signSpec, out *Rendered, auth func(field string) (string, bool, error), set map[string]any) error {
	if s.service == "" || s.region == "" || s.keyID == "" || s.key == "" {
		return errors.New("auth.sign aws-sigv4 needs service, region, key_id and key")
	}
	u, err := url.Parse(out.URL)
	if err != nil || u.Host == "" {
		return fmt.Errorf("aws-sigv4: url %q is not absolute", out.URL)
	}
	now := signNow().UTC()
	val, authErr := signValues(s, out, u.EscapedPath(), now, auth, set)
	region, _, err := fillLine(s.region, val, true)
	if *authErr != nil {
		return *authErr
	}
	if err != nil {
		return fmt.Errorf("auth.sign.region: %w", err)
	}
	get := func(field, what string) (string, error) {
		v, ok, err := auth(field)
		if err != nil {
			return "", err
		}
		if !ok || v == "" {
			return "", fmt.Errorf("%w: %s %s is not set", ErrNeedsAuth, what, field)
		}
		return v, nil
	}
	keyID, err := get(s.keyID, "access key id")
	if err != nil {
		return err
	}
	secret, err := get(s.key, "secret access key")
	if err != nil {
		return err
	}
	amzDate := now.Format("20060102T150405Z")
	day := amzDate[:8]
	sum := sha256.Sum256(out.BodyBytes)
	payload := hex.EncodeToString(sum[:])
	setHeader(out.Headers, "X-Amz-Date", amzDate)
	if s.sessionToken != "" {
		tok, ok, err := auth(s.sessionToken)
		if err != nil {
			return err
		}
		if ok && tok != "" { // temporary credentials only
			setHeader(out.Headers, "X-Amz-Security-Token", tok)
		}
	}
	if s.service == "s3" {
		setHeader(out.Headers, "X-Amz-Content-Sha256", payload)
	}
	u.RawQuery = sigv4Query(u.RawQuery)
	out.URL = u.String()

	signed := map[string]string{"host": strings.ToLower(u.Host)}
	for k, v := range out.Headers {
		if lk := strings.ToLower(k); strings.HasPrefix(lk, "x-amz-") {
			signed[lk] = strings.Join(strings.Fields(v), " ")
		}
	}
	names := make([]string, 0, len(signed))
	for k := range signed {
		names = append(names, k)
	}
	sort.Strings(names)
	var ch strings.Builder
	for _, n := range names {
		ch.WriteString(n + ":" + signed[n] + "\n")
	}
	signedHeaders := strings.Join(names, ";")
	creq := strings.Join([]string{out.Method, sigv4URI(u.EscapedPath(), s.service), u.RawQuery, ch.String(), signedHeaders, payload}, "\n")
	scope := day + "/" + region + "/" + s.service + "/aws4_request"
	creqSum := sha256.Sum256([]byte(creq))
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(creqSum[:])
	k := hmacSHA256([]byte("AWS4"+secret), day)
	k = hmacSHA256(k, region)
	k = hmacSHA256(k, s.service)
	k = hmacSHA256(k, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(k, toSign))
	setHeader(out.Headers, "Authorization", "AWS4-HMAC-SHA256 Credential="+keyID+"/"+scope+", SignedHeaders="+signedHeaders+", Signature="+sig)
	return nil
}

func hmacSHA256(key []byte, msg string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(msg))
	return m.Sum(nil)
}

// awsEncode is AWS's URI encoding: unreserved characters stay, every other byte is %XX (upper case).
func awsEncode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// sigv4URI is the canonical URI of a path as sent (escaped). S3 encodes each decoded segment once; every other
// service encodes the path as sent once more.
func sigv4URI(escaped, service string) string {
	if escaped == "" {
		return "/"
	}
	segs := strings.Split(escaped, "/")
	for i, seg := range segs {
		if service == "s3" {
			if dec, err := url.PathUnescape(seg); err == nil {
				seg = dec
			}
		}
		segs[i] = awsEncode(seg)
	}
	return strings.Join(segs, "/")
}

// sigv4Query is the canonical query: every name and value AWS-encoded, sorted by name then value.
func sigv4Query(raw string) string {
	if raw == "" {
		return ""
	}
	type kv struct{ k, v string }
	var pairs []kv
	for _, p := range strings.Split(raw, "&") {
		if p == "" {
			continue
		}
		k, v, _ := strings.Cut(p, "=")
		if dk, err := url.QueryUnescape(k); err == nil {
			k = dk
		}
		if dv, err := url.QueryUnescape(v); err == nil {
			v = dv
		}
		pairs = append(pairs, kv{awsEncode(k), awsEncode(v)})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	out := make([]string, len(pairs))
	for i, p := range pairs {
		out[i] = p.k + "=" + p.v
	}
	return strings.Join(out, "&")
}
