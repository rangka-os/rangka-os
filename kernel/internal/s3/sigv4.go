package s3

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// AWS Signature Version 4, header form, for S3 (contract 0097 §7). Every request carries the SHA-256 of its payload
// in x-amz-content-sha256 and that hash is signed: the server checks the bytes it received against it.
//
// The connector signer (contract 0077, internal/connectors/sigv4.go on feat/connector-signing) has its own copy of
// awsEncode and hmacSHA256; they are kept apart because that one signs rendered connector requests and this one
// raw S3 requests, but the encoding rules are the same.

// emptySHA256 is the hex SHA-256 of an empty payload.
const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// unsignedHeaders are never signed: the transport or a proxy may change them.
var unsignedHeaders = map[string]bool{"authorization": true, "user-agent": true, "content-length": true,
	"accept-encoding": true, "connection": true, "expect": true, "transfer-encoding": true}

// sign adds x-amz-date, x-amz-content-sha256, x-amz-security-token (when set) and Authorization to req. The
// request's URL must already hold its final, AWS-encoded path (RawPath) and canonical query (RawQuery).
func sign(req *http.Request, cfg *Config, payloadHash string, now time.Time) {
	amzDate := now.UTC().Format("20060102T150405Z")
	day := amzDate[:8]
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	if !cfg.SessionToken.Empty() {
		req.Header.Set("X-Amz-Security-Token", cfg.SessionToken.Reveal())
	}
	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	creq, signed := canonicalRequest(req.Method, req.URL.EscapedPath(), req.URL.RawQuery, host, req.Header, payloadHash)
	scope := day + "/" + cfg.Region + "/s3/aws4_request"
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+cfg.AccessKey+"/"+scope+", SignedHeaders="+signed+
		", Signature="+signature(cfg.SecretKey.Reveal(), day, cfg.Region, amzDate, scope, creq))
}

// canonicalRequest is AWS's canonical request and the signed header list: host plus every header of h that is not
// in unsignedHeaders, names lower case, values trimmed with inner runs of spaces folded.
func canonicalRequest(method, escapedPath, rawQuery, host string, h http.Header, payloadHash string) (creq, signedHeaders string) {
	vals := map[string]string{"host": host}
	for k, v := range h {
		lk := strings.ToLower(k)
		if unsignedHeaders[lk] {
			continue
		}
		parts := make([]string, len(v))
		for i, s := range v {
			parts[i] = strings.Join(strings.Fields(s), " ")
		}
		vals[lk] = strings.Join(parts, ",")
	}
	names := make([]string, 0, len(vals))
	for k := range vals {
		names = append(names, k)
	}
	sort.Strings(names)
	var ch strings.Builder
	for _, n := range names {
		ch.WriteString(n + ":" + vals[n] + "\n")
	}
	signedHeaders = strings.Join(names, ";")
	if escapedPath == "" {
		escapedPath = "/"
	}
	creq = strings.Join([]string{method, escapedPath, canonicalQuery(rawQuery), ch.String(), signedHeaders, payloadHash}, "\n")
	return creq, signedHeaders
}

// signature is the hex HMAC of the string to sign under the day's derived key.
func signature(secret, day, region, amzDate, scope, creq string) string {
	sum := sha256.Sum256([]byte(creq))
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(sum[:])
	k := hmacSHA256([]byte("AWS4"+secret), day)
	k = hmacSHA256(k, region)
	k = hmacSHA256(k, "s3")
	k = hmacSHA256(k, "aws4_request")
	return hex.EncodeToString(hmacSHA256(k, toSign))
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

// encodePath AWS-encodes each segment of an object path, keeping the slashes.
func encodePath(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = awsEncode(s)
	}
	return strings.Join(segs, "/")
}

// canonicalQuery is the query with every name and value AWS-encoded, sorted by name then value. A name without "="
// (?uploads) has an empty value.
func canonicalQuery(raw string) string {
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

// encodeQuery builds the canonical query string from values; it is also sent as is.
func encodeQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	var parts []string
	for k, vs := range q {
		for _, v := range vs {
			parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(v))
		}
	}
	return canonicalQuery(strings.Join(parts, "&"))
}
