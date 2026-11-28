// Package webhooks is the transport of outbound webhooks (contract 0092): secrets, Standard Webhooks signatures,
// the restricted filter, URL masking, scrubbing and the HTTP attempt. Matching events to subscriptions lives in the
// engine (engine/webhooks.go); the delivery job in the server (server/webhooks.go).
package webhooks

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	mrand "math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// The numbers of contract 0092.
const (
	Attempts       = 8                   // §7: attempts per delivery
	DisableAfter   = 10                  // §8: consecutive failed deliveries before the subscription is disabled
	MaxBody        = 256 << 10           // §2: a larger body is sent without its record
	Timeout        = 10 * time.Second    // §7
	MaxResponse    = 64 << 10            // §7: how much of an answer is read
	StoredResponse = 1 << 10             // §10: how much of the last answer is kept
	Retention      = 30 * 24 * time.Hour // §10
	DefaultRate    = 60                  // §8: attempts per minute
	MaxRate        = 600
	MaxPerOrg      = 100 // §1
	MaxEvents      = 50  // §1
	MaxURL         = 2048
	MaxLabel       = 80
	PreviousGrace  = 24 * time.Hour // §3: the previous secret still signs
	SecretPrefix   = "whsec_"
	UserAgent      = "Rangka-Webhooks/1"
	TestEvent      = "webhook:test"
	CustomPrefix   = "custom:"
)

// waits are the pauses after attempts 1 to 7 (§7).
var waits = []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute, time.Hour, 3 * time.Hour, 6 * time.Hour}

// Backoff is the wait after attempt n (1-based), ±10%.
func Backoff(n int) time.Duration {
	if n < 1 {
		n = 1
	}
	if n > len(waits) {
		n = len(waits)
	}
	d := waits[n-1]
	return d + time.Duration((mrand.Float64()*0.2-0.1)*float64(d))
}

// NewSecret makes a signing secret: whsec_ + base64 of 32 random bytes (§3).
func NewSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return SecretPrefix + base64.StdEncoding.EncodeToString(b), nil
}

// Key is the HMAC key of a secret: the base64-decoded bytes after whsec_.
func Key(secret string) ([]byte, error) {
	k, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, SecretPrefix))
	if err != nil || len(k) == 0 {
		return nil, errors.New("not a whsec_ secret")
	}
	return k, nil
}

// NewID makes an id: prefix + n random bytes in hex (wh_, msg_).
func NewID(prefix string, n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

// Signature is the webhook-signature header for one attempt: v1,<base64 HMAC-SHA256 of "id.ts.body"> per secret,
// space separated, in the order given (the newest first).
func Signature(secrets []string, id string, ts int64, body []byte) string {
	var out []string
	for _, s := range secrets {
		k, err := Key(s)
		if err != nil {
			continue
		}
		m := hmac.New(sha256.New, k)
		m.Write([]byte(id + "." + strconv.FormatInt(ts, 10) + "."))
		m.Write(body)
		out = append(out, "v1,"+base64.StdEncoding.EncodeToString(m.Sum(nil)))
	}
	return strings.Join(out, " ")
}

// Verify is the receiver's check (§3), the reference for the snippets in the contract: the timestamp within
// tolerance of now, and any v1 signature equal (in constant time) to the one secret computes.
func Verify(secret string, h http.Header, body []byte, now time.Time, tolerance time.Duration) error {
	id, tsText, sigs := h.Get("webhook-id"), h.Get("webhook-timestamp"), h.Get("webhook-signature")
	if id == "" || tsText == "" || sigs == "" {
		return errors.New("missing webhook headers")
	}
	ts, err := strconv.ParseInt(tsText, 10, 64)
	if err != nil {
		return errors.New("bad webhook-timestamp")
	}
	if d := now.Sub(time.Unix(ts, 0)); math.Abs(float64(d)) > float64(tolerance) {
		return errors.New("webhook-timestamp outside the tolerance")
	}
	want := Signature([]string{secret}, id, ts, body)
	if want == "" {
		return errors.New("bad secret")
	}
	for _, s := range strings.Fields(sigs) {
		if strings.HasPrefix(s, "v1,") && hmac.Equal([]byte(s), []byte(want)) {
			return nil
		}
	}
	return errors.New("no matching signature")
}

// FilterProblem checks a filter (§5): the validators' rules (meta.WebhookFilterProblem), then the kernel's parser
// and the restricted subset (no calls, no macros). "" when it is fine.
func FilterProblem(src string) string {
	if why := meta.WebhookFilterProblem(src); why != "" {
		return why
	}
	e, err := cel.Parse(src)
	if err != nil {
		return "filter: " + err.Error()
	}
	return subset(e)
}

func subset(e cel.Expr) string {
	switch x := e.(type) {
	case nil, *cel.Lit, *cel.Ident:
		return ""
	case *cel.Select:
		return subset(x.X)
	case *cel.Has:
		return subset(x.X)
	case *cel.Index:
		return first(subset(x.X), subset(x.I))
	case *cel.Unary:
		return subset(x.X)
	case *cel.Binary:
		return first(subset(x.L), subset(x.R))
	case *cel.Cond:
		return first(subset(x.C), subset(x.T), subset(x.F))
	case *cel.List:
		for _, el := range x.Elems {
			if why := subset(el); why != "" {
				return why
			}
		}
		return ""
	case *cel.MapLit:
		for i := range x.Keys {
			if why := first(subset(x.Keys[i]), subset(x.Vals[i])); why != "" {
				return why
			}
		}
		return ""
	case *cel.Call:
		return "filter calls " + x.Fn + "(): webhook filters allow no function or method calls (contract 0092 §5)"
	case *cel.Comp:
		return "filter uses " + x.Kind + "(): webhook filters allow no macros (contract 0092 §5)"
	}
	return fmt.Sprintf("filter: %T is not allowed", e)
}

func first(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

// MaskURL shows a URL with every query value, and every path segment that looks like a token, as *** (§1, audit
// 18.9 L5): owners put tokens in both places (https://hooks.example/T0/B0/<token>), and answers never show them.
func MaskURL(u string) string {
	base, query, hasQuery := strings.Cut(u, "?")
	if rest, ok := strings.CutPrefix(base, "https://"); ok {
		segs := strings.Split(rest, "/")
		for k := 1; k < len(segs); k++ { // segs[0] is the host
			if tokenLike(segs[k]) {
				segs[k] = "***"
			}
		}
		base = "https://" + strings.Join(segs, "/")
	}
	if !hasQuery {
		return base
	}
	var parts []string
	for _, kv := range strings.Split(query, "&") {
		if kv == "" {
			continue
		}
		k, _, _ := strings.Cut(kv, "=")
		parts = append(parts, k+"=***")
	}
	return base + "?" + strings.Join(parts, "&")
}

// tokenLike is a path segment that looks like a secret: 24 characters or more, or 16 or more mixing letters and
// digits. Ordinary words (/rangka/events, /api/v2) stay readable.
func tokenLike(seg string) bool {
	if len(seg) >= 24 {
		return true
	}
	if len(seg) < 16 {
		return false
	}
	letter, digit := false, false
	for _, r := range seg {
		switch {
		case r >= '0' && r <= '9':
			digit = true
		case unicode.IsLetter(r):
			letter = true
		}
	}
	return letter && digit
}

// URLSecrets are what Scrub must hide of u (§10): its query values and its token-like path segments.
func URLSecrets(u string) []string {
	pu, err := url.Parse(u)
	if err != nil {
		return nil
	}
	var out []string
	for _, vs := range pu.Query() {
		for _, v := range vs {
			if len(v) >= 3 {
				out = append(out, v)
			}
		}
	}
	for _, seg := range strings.Split(pu.EscapedPath(), "/") {
		if tokenLike(seg) {
			out = append(out, seg)
		}
	}
	return out
}

// Host is u's host name, for error messages that never carry the whole URL.
func Host(u string) string {
	if pu, err := url.Parse(u); err == nil {
		return pu.Hostname()
	}
	return "?"
}

var (
	secretLike    = regexp.MustCompile(`whsec_[A-Za-z0-9+/=]+`)
	signatureLike = regexp.MustCompile(`v1,[A-Za-z0-9+/]{20,}={0,2}`)
)

// Scrub makes text safe to store (§10): the given values (secrets, their keys in base64, query values) and anything
// that looks like a secret or a signature become [redacted]; control characters go; the result is at most max bytes
// (0 = no limit), cut at a character boundary.
func Scrub(s string, max int, values ...string) string {
	for _, v := range values {
		if len(v) >= 3 {
			s = strings.ReplaceAll(s, v, "[redacted]")
			s = strings.ReplaceAll(s, url.QueryEscape(v), "[redacted]")
		}
	}
	s = secretLike.ReplaceAllString(s, "[redacted]")
	s = signatureLike.ReplaceAllString(s, "v1,[redacted]")
	s = strings.Map(func(r rune) rune {
		if r == utf8.RuneError || (unicode.IsControl(r) && r != '\n' && r != '\t') {
			return -1
		}
		return r
	}, s)
	if max > 0 && len(s) > max {
		cut := max
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	return s
}

// SecretValues are what Scrub must hide for these secrets: each secret and its key in base64 without the prefix.
func SecretValues(secrets ...string) []string {
	var out []string
	for _, s := range secrets {
		if s == "" {
			continue
		}
		out = append(out, s, strings.TrimPrefix(s, SecretPrefix))
	}
	return out
}

// Attempt is the outcome of one POST.
type Attempt struct {
	Code    int    // HTTP status, 0 when no answer
	Body    string // the first StoredResponse bytes of the answer, scrubbed
	Error   string // scrubbed; names the host, never the URL
	Ms      int64
	Refused bool // the egress policy refused the address: no retry (§7)
}

// OK reports a 2xx answer.
func (a Attempt) OK() bool { return a.Code >= 200 && a.Code < 300 }

// Send posts body to target, signed with secrets (newest first) at ts, through client (the owner egress policy).
// hide are extra values Scrub removes from what is kept; refused tells an egress refusal (connectors.ErrEgressRefused)
// from other errors.
func Send(ctx context.Context, client *http.Client, target, id string, ts time.Time, body []byte, secrets []string, hide []string, refused func(error) bool) Attempt {
	hide = append(append(append([]string{}, hide...), SecretValues(secrets...)...), URLSecrets(target)...)
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return Attempt{Error: "bad target URL for " + Host(target)}
	}
	sig := Signature(secrets, id, ts.Unix(), body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("webhook-id", id)
	req.Header.Set("webhook-timestamp", strconv.FormatInt(ts.Unix(), 10))
	req.Header.Set("webhook-signature", sig)
	hide = append(hide, strings.Fields(sig)...)
	res, err := client.Do(req)
	ms := time.Since(start).Milliseconds()
	if err != nil {
		var ue *url.Error
		msg := err.Error()
		if errors.As(err, &ue) {
			msg = ue.Err.Error()
		}
		a := Attempt{Ms: ms, Error: Scrub("POST "+Host(target)+": "+msg, 300, hide...)}
		if refused != nil && refused(err) {
			a.Refused = true
			a.Error = Scrub("egress_refused: "+Host(target)+" resolves to an address the egress policy does not allow", 300, hide...)
		}
		return a
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, MaxResponse))
	a := Attempt{Code: res.StatusCode, Ms: ms, Body: Scrub(string(raw), StoredResponse, hide...)}
	if !a.OK() {
		a.Error = fmt.Sprintf("HTTP %d from %s", res.StatusCode, Host(target))
		if res.StatusCode >= 300 && res.StatusCode < 400 {
			a.Error += " (redirects are not followed)"
		}
	}
	return a
}
