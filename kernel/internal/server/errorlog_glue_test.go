package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/errlog"
)

// Contract 0131 beside waves 1-5: the error log is guarded like the audit screen (0123), sits behind the IP allowlist
// while /metrics, the installation's, does not (0114), and an erasure (0128) scrubs the subject's values from it.

func TestErrorLogGuardedLikeTheAuditScreen(t *testing.T) {
	e, _ := newErrorLogEnv(t, nil)
	e.must(200, "GET", "/api/v1/system/errors", nil)
	// the assistant reads as the owner elsewhere, but neither the audit screen nor the error log
	ai := assistantEnv(t, e, 10*time.Minute)
	for _, p := range []string{"/api/v1/audit", "/api/v1/system/errors", "/api/v1/system/errors/1"} {
		if r := ai.do("GET", p, nil); r.Status != 403 || errCode(r) != "forbidden" {
			t.Fatalf("assistant GET %s: %d %s", p, r.Status, r.Body)
		}
	}
	// an owner's API token reads both
	tok := personToken(e, "ceo@saga.co.id", "kopi-senja")
	tok.must(200, "GET", "/api/v1/system/errors", nil)
	tok.must(200, "GET", "/api/v1/audit", nil)
}

func TestErrorLogBehindIPAllowlistMetricsNot(t *testing.T) {
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	e, full := newErrorLogEnv(t, nil)
	e.s.API.MetricsToken = "metrics-token-1234567"
	office := http.Header{"X-Forwarded-For": {"10.20.30.40"}}
	home := http.Header{"X-Forwarded-For": {"203.0.113.7"}}
	e.hdr = office
	e.must(200, "PUT", "/api/v1/ip-allowlist", map[string]any{"roles": map[string]any{"owner": []any{"10.20.0.0/16"}}})
	e.must(200, "GET", "/api/v1/system/errors", nil)

	e.hdr = home
	for _, p := range []string{"/api/v1/system/errors", "/api/v1/system/jobs"} {
		if r := e.do("GET", p, nil); r.Status != 403 || get(r.JSON, "error", "code") != "ip_not_allowed" {
			t.Fatalf("GET %s at home: %d %s", p, r.Status, r.Body)
		}
	}
	if r := e.do("POST", "/api/v1/system/errors/1/resolve", nil); r.Status != 403 || get(r.JSON, "error", "code") != "ip_not_allowed" {
		t.Fatalf("resolve at home: %d %s", r.Status, r.Body)
	}
	// /metrics is the operator's scraper, no organisation's member: no allowlist applies to it
	req, _ := http.NewRequest("GET", full.URL+"/metrics", nil)
	req.Header.Set("Authorization", "Bearer metrics-token-1234567")
	req.Header.Set("X-Forwarded-For", "203.0.113.7")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("metrics from outside the list = %d", res.StatusCode)
	}
	// a refusal is a 403, not a failure: nothing in the error log
	e.hdr = office
	if g := e.errorGroups(""); len(g) != 0 {
		t.Fatalf("refusals in the error log: %v", g)
	}
}

func TestDataRequestErasureScrubsErrorLog(t *testing.T) {
	e := pdGlueEnv(t)
	p := e.must(201, "POST", "/api/v1/r/pd_person", map[string]any{"full_name": pdName, "phone": "081234567890"}).JSON["name"].(string)
	rec := &errlog.Recorder{DB: e.s.DB}
	ctx := context.Background()
	rec.Capture(errlog.Track(ctx), errlog.Entry{Org: "kopi-senja", Source: errlog.SourceFlow, Kind: "kirim_ucapan", Flow: "kirim_ucapan",
		Model: "pd_person", Record: p, Message: `whatsapp: number 081234567890 of "` + pdName + `" rejected`})
	rec.Capture(errlog.Track(ctx), errlog.Entry{Org: "kopi-senja", Source: errlog.SourceJob, Kind: "connector.call",
		Message: "upstream 502 for 081234567890"})
	rec.Capture(errlog.Track(ctx), errlog.Entry{Org: "kopi-senja", Source: errlog.SourceJob, Kind: "connector.call",
		Message: "upstream 502 for Budi Santoso"})
	groups := e.errorGroups("")
	if len(groups) != 3 {
		t.Fatalf("groups %v", groups)
	}

	er := pdRequest(e, "erasure", "pd_person", p)
	out := e.must(200, "POST", "/api/v1/data-requests/"+er+"/complete", nil).JSON
	if n, _ := get(out, "outcome", "error_log").(float64); n < 3 { // two groups' messages, two occurrences (one group is unrelated)
		t.Fatalf("outcome %v", out["outcome"])
	}
	for _, q := range []string{"select string_agg(message, ' | ') from rk_error_groups", "select string_agg(message || ' ' || record, ' | ') from rk_errors"} {
		all := sqlOne(t, e, q).(string)
		if strings.Contains(all, "081234567890") || strings.Contains(all, "Wulandari") {
			t.Fatalf("%s: %s", q, all)
		}
		if !strings.Contains(all, "[dihapus]") || !strings.Contains(all, "Budi Santoso") {
			t.Fatalf("%s: scrubbed too little or too much: %s", q, all)
		}
	}
	// the groups keep their fingerprints: the same failure again joins its group
	rec2 := &errlog.Recorder{DB: e.s.DB}
	rec2.Capture(errlog.Track(ctx), errlog.Entry{Org: "kopi-senja", Source: errlog.SourceJob, Kind: "connector.call", Message: "upstream 502 for 081299990000"})
	if n := len(e.errorGroups("")); n != 3 {
		t.Fatalf("groups after a later failure: %d", n)
	}
}
