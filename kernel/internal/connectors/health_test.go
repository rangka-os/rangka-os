package connectors

import (
	"testing"
	"time"
)

// Contract 0080 §4: only a rate that starts with a plain limit is compared.
func TestParseRate(t *testing.T) {
	cases := []struct {
		in    string
		count int64
		per   string
	}{
		{"120/minute", 120, "minute"},
		{"1 requests/s, and no bursts (a conservative cap)", 1, "second"},
		{"5000 per day", 5000, "day"},
		{"60 calls/min", 60, "minute"},
		{"1,000 / hour", 1000, "hour"},
		{"10 messages per Minute", 10, "minute"},
		{"per Midtrans account", 0, ""},
		{"vendor ceiling 30 messages per minute per Number Key", 0, ""},
		{"10000 requests per 10 minutes per mailbox", 0, ""},
		{"not published", 0, ""},
		{"", 0, ""},
		{"0/minute", 0, ""},
	}
	for _, c := range cases {
		got := ParseRate(c.in)
		if c.per == "" {
			if got != nil {
				t.Errorf("%q: want no limit, got %+v", c.in, *got)
			}
			continue
		}
		if got == nil || got.Count != c.count || got.Per != c.per {
			t.Errorf("%q: want %d/%s, got %+v", c.in, c.count, c.per, got)
		}
	}
}

// Contract 0080 §3: the first state that holds wins.
func TestClassifyHealth(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	cases := []struct {
		name          string
		f             healthFacts
		state, reason string
	}{
		{"host unavailable", healthFacts{disabled: "host_unavailable", keysMissing: true}, "disabled", "host_unavailable"},
		{"keys never set", healthFacts{keysMissing: true}, "not_configured", "keys_missing"},
		{"oauth token dropped after it worked", healthFacts{keysMissing: true, lastSuccess: ago(48 * time.Hour), lastNeedsAuth: ago(time.Hour)}, "needs_auth", "oauth2_refresh_failed"},
		{"keys removed after an old refusal", healthFacts{keysMissing: true, lastSuccess: ago(time.Hour), lastNeedsAuth: ago(48 * time.Hour)}, "not_configured", "keys_missing"},
		{"vendor refused the key", healthFacts{hasAuth: true, lastSuccess: ago(2 * time.Hour), lastErrorAt: ago(time.Hour), lastErrorCode: "call_failed", lastErrorStatus: 401,
			w24: HealthWindow{Calls: 5, Errors: 1}}, "needs_auth", "vendor_refused"},
		{"refused, then the owner set the key again", healthFacts{hasAuth: true, lastSuccess: ago(2 * time.Hour), lastErrorAt: ago(time.Hour), lastErrorCode: "call_failed",
			lastErrorStatus: 401, lastKeySet: ago(time.Minute), w24: HealthWindow{Calls: 5, Errors: 1}}, "degraded", "errors"},
		{"a 403 is a missing permission, not a refused key", healthFacts{hasAuth: true, lastSuccess: ago(2 * time.Hour), lastErrorAt: ago(time.Hour), lastErrorCode: "call_failed",
			lastErrorStatus: 403, w24: HealthWindow{Calls: 5, Errors: 1}}, "degraded", "vendor_forbidden"},
		{"403s failing", healthFacts{hasAuth: true, lastSuccess: ago(2 * time.Hour), lastErrorAt: ago(time.Minute), lastErrorCode: "call_failed",
			lastErrorStatus: 403, w24: HealthWindow{Calls: 1, Errors: 3}}, "failing", "vendor_forbidden"},
		{"401 from a connector without keys", healthFacts{lastSuccess: ago(2 * time.Hour), lastErrorAt: ago(time.Hour), lastErrorCode: "call_failed", lastErrorStatus: 401,
			w24: HealthWindow{Calls: 5, Errors: 1}}, "degraded", "errors"},
		{"a missing key in the past is not a refusal", healthFacts{lastSuccess: ago(2 * time.Hour), lastErrorAt: ago(time.Hour), lastErrorCode: "connector_needs_auth",
			w24: HealthWindow{Calls: 5, Errors: 1}}, "degraded", "errors"},
		{"mail login refused", healthFacts{lastSuccess: ago(2 * time.Hour), lastErrorAt: ago(time.Hour), lastErrorCode: "mail_auth",
			w24: HealthWindow{Calls: 5, Errors: 1}}, "needs_auth", "vendor_refused"},
		{"mail refused then success", healthFacts{lastSuccess: ago(time.Minute), lastErrorAt: ago(time.Hour), lastErrorCode: "mail_auth",
			w24: HealthWindow{Calls: 5, Errors: 1}}, "degraded", "errors"},
		{"an error a millisecond after the success is newer", healthFacts{lastSuccess: ago(time.Second), lastErrorAt: ago(time.Second - time.Millisecond), lastErrorCode: "call_failed",
			w24: HealthWindow{Calls: 1, Errors: 3}}, "failing", "errors"},
		{"failing", healthFacts{lastSuccess: ago(3 * time.Hour), lastErrorAt: ago(time.Minute), lastErrorCode: "call_failed",
			w24: HealthWindow{Calls: 2, Errors: 3}}, "failing", "errors"},
		{"many errors but recovered", healthFacts{lastSuccess: ago(time.Minute), lastErrorAt: ago(time.Hour), lastErrorCode: "call_failed",
			w24: HealthWindow{Calls: 2, Errors: 3}}, "degraded", "errors"},
		{"rate limited only", healthFacts{lastSuccess: ago(time.Minute), lastErrorAt: ago(time.Hour), lastErrorCode: "call_failed",
			w24: HealthWindow{Calls: 50, Errors: 2, RateLimited: 2}}, "degraded", "rate_limited"},
		{"healthy", healthFacts{lastSuccess: ago(time.Minute), w24: HealthWindow{Calls: 50}, active7d: true}, "healthy", "ok"},
		{"idle", healthFacts{}, "healthy", "idle"},
	}
	for _, c := range cases {
		st, why := classify(c.f)
		if st != c.state || why != c.reason {
			t.Errorf("%s: got %s/%s, want %s/%s", c.name, st, why, c.state, c.reason)
		}
	}
}

func TestErrorRate(t *testing.T) {
	w := HealthWindow{Calls: 3, Errors: 1}
	w.finish()
	if w.ErrorRate == nil || *w.ErrorRate != 0.25 {
		t.Fatalf("rate %v", w.ErrorRate)
	}
	z := HealthWindow{}
	z.finish()
	if z.ErrorRate != nil {
		t.Fatal("no traffic has no rate")
	}
}
