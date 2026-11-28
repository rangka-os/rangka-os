package webhooks_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/connectors"
	. "github.com/rangka-os/rangka-os/kernel/internal/webhooks"
)

// The Standard Webhooks specification's own vector: a receiver using any of its libraries verifies the kernel's
// signature (contract 0092 §3).
func TestSignatureStandardVector(t *testing.T) {
	secret := "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"
	body := []byte(`{"test": 2432232314}`)
	got := Signature([]string{secret}, "msg_p5jXN8AQM9LWM0D4loKWxJek", 1614265330, body)
	if want := "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="; got != want {
		t.Fatalf("signature %s, want %s", got, want)
	}
	h := http.Header{}
	h.Set("webhook-id", "msg_p5jXN8AQM9LWM0D4loKWxJek")
	h.Set("webhook-timestamp", "1614265330")
	h.Set("webhook-signature", "v1,bm90IGl0IGF0IGFsbCBub3QgaXQgYXQgYWxs "+got)
	now := time.Unix(1614265330, 0).Add(2 * time.Minute)
	if err := Verify(secret, h, body, now, 5*time.Minute); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if err := Verify(secret, h, []byte(`{"test": 2432232315}`), now, 5*time.Minute); err == nil {
		t.Fatal("a changed body verified")
	}
	if err := Verify(secret, h, body, now.Add(time.Hour), 5*time.Minute); err == nil {
		t.Fatal("an old timestamp verified")
	}
	other, _ := NewSecret()
	if err := Verify(other, h, body, now, 5*time.Minute); err == nil {
		t.Fatal("another secret verified")
	}
	// the id is signed: the same body under another idempotency key does not verify
	h.Set("webhook-id", "msg_other")
	if err := Verify(secret, h, body, now, 5*time.Minute); err == nil {
		t.Fatal("a replay under another id verified")
	}
}

func TestNewSecretAndRotation(t *testing.T) {
	a, err := NewSecret()
	if err != nil || !strings.HasPrefix(a, "whsec_") {
		t.Fatalf("secret %q %v", a, err)
	}
	if k, err := Key(a); err != nil || len(k) != 32 {
		t.Fatalf("key %d %v", len(k), err)
	}
	b, _ := NewSecret()
	sig := Signature([]string{b, a}, "msg_1", 1700000000, []byte("{}"))
	if parts := strings.Fields(sig); len(parts) != 2 {
		t.Fatalf("rotation signs with both: %q", sig)
	}
	h := http.Header{}
	h.Set("webhook-id", "msg_1")
	h.Set("webhook-timestamp", "1700000000")
	h.Set("webhook-signature", sig)
	for _, s := range []string{a, b} {
		if err := Verify(s, h, []byte("{}"), time.Unix(1700000000, 0), time.Minute); err != nil {
			t.Fatalf("a receiver with either secret verifies: %v", err)
		}
	}
}

func TestFilterProblem(t *testing.T) {
	for _, ok := range []string{
		"outlet == 'OUT-01'",
		"stage in ['won', 'lost'] && value >= 1000000 || !(docstatus == 2)",
		"has(record.customer) && grand_total - paid_amount > 0 ? true : false",
		"items[0].qty > 1 && {'a': 1}['a'] == 1",
		"name == 'a(b)'",
	} {
		if why := FilterProblem(ok); why != "" {
			t.Errorf("%s: %s", ok, why)
		}
	}
	for src, want := range map[string]string{
		"size(name) > 3":                  "calls size()",
		"name.startsWith('A')":            "calls startsWith()",
		"items.exists(i, i.qty > 1)":      "calls exists()",
		"name == 'x' && (value > 0":       "unbalanced parentheses",
		"name ==":                         "filter:",
		strings.Repeat("a", 1001):         "longer than 1,000",
		"name.replace('a', name) == name": "calls replace()",
	} {
		if why := FilterProblem(src); !strings.Contains(why, want) {
			t.Errorf("%.40s: %q, want %q", src, why, want)
		}
	}
}

func TestMaskAndScrub(t *testing.T) {
	if got := MaskURL("https://wms.contoh.id/in?token=abc123&mode=x"); got != "https://wms.contoh.id/in?token=***&mode=***" {
		t.Fatal(got)
	}
	if got := MaskURL("https://wms.contoh.id/in"); got != "https://wms.contoh.id/in" {
		t.Fatal(got)
	}
	// audit 18.9 L5: a token in the path is masked too, ordinary segments stay
	if got := MaskURL("https://hooks.contoh.id/services/T0AB12CD/B0XY34ZW/abcdefABCDEF1234567890xy?x=1"); got != "https://hooks.contoh.id/services/T0AB12CD/B0XY34ZW/***?x=***" {
		t.Fatal(got)
	}
	if got := MaskURL("https://wms.contoh.id/api/v2/events/k3y9a8b7c6d5e4f3"); got != "https://wms.contoh.id/api/v2/events/***" {
		t.Fatal(got)
	}
	if got := Scrub("POST https://h.id/hook/abcdefABCDEF1234567890xy failed", 0, URLSecrets("https://h.id/hook/abcdefABCDEF1234567890xy")...); strings.Contains(got, "abcdefABCDEF") {
		t.Fatal(got)
	}
	secret, _ := NewSecret()
	raw := "echo " + secret + " key " + strings.TrimPrefix(secret, "whsec_") + " sig v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE= token abc123\x00\x1b[31m"
	got := Scrub(raw, 0, append(SecretValues(secret), URLSecrets("https://x.id/?token=abc123")...)...)
	for _, leak := range []string{secret, strings.TrimPrefix(secret, "whsec_"), "g0hM9SsE", "abc123", "\x00", "\x1b"} {
		if strings.Contains(got, leak) {
			t.Fatalf("scrubbed text still has %q: %q", leak, got)
		}
	}
	if s := Scrub(strings.Repeat("é", 1000), 1024); len(s) > 1024 || !strings.HasSuffix(s, "é") {
		t.Fatalf("cut at a character boundary: %d", len(s))
	}
}

func TestBackoff(t *testing.T) {
	for n, base := range map[int]time.Duration{1: 30 * time.Second, 2: 2 * time.Minute, 7: 6 * time.Hour, 9: 6 * time.Hour} {
		for i := 0; i < 20; i++ {
			if d := Backoff(n); d < base*9/10 || d > base*11/10 {
				t.Fatalf("attempt %d: %v, want %v ±10%%", n, d, base)
			}
		}
	}
}

// Send from the receiver's side: the headers verify with the secret, a 5xx is a failure that names only the host,
// a refusal of the egress policy is flagged so the job does not retry, and the stored answer is scrubbed.
func TestSendFromTheReceiversSide(t *testing.T) {
	secret, _ := NewSecret()
	var got http.Header
	var gotBody []byte
	code := 200
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, gotBody = r.Header.Clone(), mustRead(r.Body)
		w.WriteHeader(code)
		w.Write([]byte("echo " + r.Header.Get("webhook-signature") + " " + secret)) // a careless receiver
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "https://"))
	_, lo, _ := net.ParseCIDR("127.0.0.0/8")
	lookup := func(context.Context, string) ([]string, error) { return []string{"127.0.0.1"}, nil }
	client := connectors.Egress{Allow: []*net.IPNet{lo}}.WithLookup(lookup).ForOwner().Client(srv.Client(), Timeout)
	refused := func(err error) bool { return errors.Is(err, connectors.ErrEgressRefused) }
	target := "https://example.com:" + port + "/in?token=rahasia-url"
	body := []byte(`{"id":"msg_1","type":"deal.created"}`)
	now := time.Now()
	a := Send(context.Background(), client, target, "msg_1", now, body, []string{secret}, nil, refused)
	if !a.OK() || a.Error != "" {
		t.Fatalf("attempt %+v", a)
	}
	if err := Verify(secret, got, gotBody, time.Now(), 5*time.Minute); err != nil {
		t.Fatalf("the receiver cannot verify: %v", err)
	}
	if got.Get("User-Agent") != UserAgent || got.Get("Content-Type") != "application/json" || got.Get("webhook-id") != "msg_1" {
		t.Fatalf("headers %v", got)
	}
	for _, leak := range []string{secret, got.Get("webhook-signature")} {
		if strings.Contains(a.Body, leak) {
			t.Fatalf("stored answer leaks %q: %q", leak, a.Body)
		}
	}
	code = 500
	a = Send(context.Background(), client, target, "msg_1", now, body, []string{secret}, nil, refused)
	if a.OK() || a.Code != 500 || strings.Contains(a.Error, "rahasia-url") || !strings.Contains(a.Error, "example.com") {
		t.Fatalf("500: %+v", a)
	}
	// without the allow-list the same receiver is refused, flagged, and its URL's token is not in the error
	strict := connectors.Egress{}.WithLookup(lookup).ForOwner().Client(srv.Client(), Timeout)
	a = Send(context.Background(), strict, target, "msg_1", now, body, []string{secret}, nil, refused)
	if !a.Refused || a.Code != 0 || strings.Contains(a.Error, "rahasia-url") {
		t.Fatalf("refused: %+v", a)
	}
}

func mustRead(r io.Reader) []byte { b, _ := io.ReadAll(r); return b }
