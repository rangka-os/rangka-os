package server

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/realtime"
	"github.com/rangka-os/rangka-os/kernel/internal/valkey/valkeytest"
)

// Contract 0136 beside waves 1-8, with two kernel instances on one database and one Valkey: the end of a session or
// token (0114 §4) closes its event stream on the other instance; a dashboard's filters (0122) are part of its key in
// the shared cache; a dashboard served from that cache still writes access.report for a sensitive model (0123); and
// the drivers' state is in /system/status and /metrics (0131).

func valkeyPair(t *testing.T) (a, b *env, srv *valkeytest.Server) {
	t.Helper()
	old := realtime.RetryEvery
	realtime.RetryEvery = 50 * time.Millisecond
	t.Cleanup(func() { realtime.RetryEvery = old })
	srv = valkeytest.New(t)
	t.Setenv("RANGKA_VALKEY_URL", srv.URL())
	t.Setenv(EnvCacheDriver, "valkey")
	t.Setenv(EnvRealtimeDriver, "valkey")
	a = newEnv(t, false, func(apps, site string) {
		writeFile(t, filepath.Join(site, "custom", "sales_invoice.rk"), "model: sales_invoice\nsensitive: true\n")
		p := filepath.Join(apps, "sales", "dashboards", "sales_overview.rk")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, []byte(strings.Replace(string(b), "default_period: 90\n", "default_period: 90\ncache: 5m\n", 1)), 0o644)
	})
	if _, err := auth.EnsureUser(context.Background(), a.s.DB, "rep@saga.co.id", "Rani", "rangka-demo", "kopi-senja", "sales_rep", ""); err != nil {
		t.Fatal(err)
	}
	b = secondInstance(t, a)
	waitUntil(t, "both instances subscribed and one relay", func() bool {
		return a.s.Hub.Listening() && b.s.Hub.Listening() && a.s.Hub.Relaying() != b.s.Hub.Relaying()
	})
	a.login()
	b.login()
	return a, b, srv
}

// on is u's credential (cookies or token) against instance x.
func on(u, x *env) *env {
	return &env{t: u.t, s: x.s, ts: x.ts, apps: x.apps, site: x.site, jar: u.jar, token: u.token, hdr: u.hdr}
}

func TestSessionEndCrossesInstancesViaValkey(t *testing.T) {
	a, b, srv := valkeyPair(t)
	rep := a.userEnv("rep@saga.co.id", "rangka-demo")
	phone := a.userEnv("rep@saga.co.id", "rangka-demo")
	list := rep.must(200, "GET", "/api/v1/me/sessions", nil).JSON["sessions"].([]any)
	var phoneID string
	for _, s := range list {
		if get(s, "current") != true {
			phoneID = get(s, "id").(string)
		}
	}
	if len(list) != 2 || phoneID == "" {
		t.Fatalf("sessions %v", list)
	}
	// the phone's stream is open on instance B; the rep ends the phone's session on instance A
	phoneOnB, repOnB := sseStream(t, on(phone, b)), sseStream(t, on(rep, b))
	before := srv.Published.Load()
	rep.must(204, "DELETE", "/api/v1/me/sessions/"+phoneID, nil)
	waitClosed(t, phoneOnB, "a session ended on the other instance")
	stillOpen(t, repOnB, "another session's stream on B")
	if srv.Published.Load() <= before {
		t.Fatal("the session_end did not go through valkey")
	}
	on(phone, b).must(401, "GET", "/api/v1/meta", nil)

	// a token deleted through A's database connection closes its stream on B
	tok := a.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "laporan"}).JSON
	te := &env{t: t, s: b.s, ts: b.ts, jar: newJar(), token: tok["token"].(string)}
	ts := sseStream(t, te)
	if _, err := a.s.DB.Exec(context.Background(), "delete from rk_tokens where name = 'laporan'"); err != nil { // as revoking it does
		t.Fatal(err)
	}
	waitClosed(t, ts, "a token revoked on the other instance")
}

func TestValkeyDashboardCacheAcrossFeatures(t *testing.T) {
	a, b, _ := valkeyPair(t)
	q1 := "/api/v1/dashboards/sales_overview?from=2026-10-01&to=2026-10-28&outlet=OUT-01"
	q2 := "/api/v1/dashboards/sales_overview?from=2026-10-01&to=2026-10-28&outlet=OUT-02"
	q3 := "/api/v1/dashboards/sales_overview?from=2026-09-01&to=2026-09-30&outlet=OUT-01"
	first := a.must(200, "GET", q1, nil)
	h0, m0 := b.s.Engine.Cache.Stats().Hits, b.s.Engine.Cache.Stats().Misses
	// the same filters on the other instance: Valkey's answer, the same dashboard
	same := b.must(200, "GET", q1, nil)
	if b.s.Engine.Cache.Stats().Hits != h0+1 {
		t.Fatalf("instance b did not read a's dashboard from valkey: %+v", b.s.Engine.Cache.Stats())
	}
	if get(same.JSON, "widgets", 0, "value") != get(first.JSON, "widgets", 0, "value") || get(same.JSON, "outlet") != "OUT-01" {
		t.Fatalf("cached %s\ncomputed %s", same.Body, first.Body)
	}
	// another outlet, another range: other keys, computed, each answering its own filters
	o2 := b.must(200, "GET", q2, nil)
	o3 := b.must(200, "GET", q3, nil)
	if st := b.s.Engine.Cache.Stats(); st.Hits != h0+1 || st.Misses != m0+2 {
		t.Fatalf("other filters served from another key: %+v", st)
	}
	if get(o2.JSON, "outlet") != "OUT-02" || get(o3.JSON, "from") != "2026-09-01" || get(o3.JSON, "outlet") != "OUT-01" {
		t.Fatalf("filters %v | %v", o2.JSON["outlet"], o3.JSON["from"])
	}

	// sales_invoice is sensitive: a read served from Valkey is still an access.report with its filters
	entries := func() []map[string]any { return accessOf(a, "access.report", "ceo@saga.co.id") }
	n := len(entries())
	if _, err := a.s.DB.Exec(context.Background(), "update rk_audit set at = at - interval '10 minutes' where kind like 'access.%'"); err != nil {
		t.Fatal(err) // past the collapse window, so the next read must write again
	}
	h1 := a.s.Engine.Cache.Stats().Hits
	a.must(200, "GET", q2, nil)
	if a.s.Engine.Cache.Stats().Hits != h1+1 {
		t.Fatal("not served from the cache")
	}
	x := entries()
	if len(x) != n+1 || x[0]["target"] != "dashboard/sales_overview" || get(x[0], "data", "outlet") != "OUT-02" || get(x[0], "data", "from") != "2026-10-01" {
		t.Fatalf("access entries after a cached read: %v", x)
	}

	// the drivers' state: status and metrics on each instance
	for _, e := range []*env{a, b} {
		st := e.must(200, "GET", "/api/v1/system/status", nil).JSON
		if get(st, "capabilities", "cache", "driver") != "valkey" || get(st, "capabilities", "cache", "fallback") != false || get(st, "capabilities", "realtime", "driver") != "valkey" {
			t.Fatalf("status %v", st["capabilities"])
		}
		e.s.API.MetricsToken = "metrics-token-1234567"
		req, _ := http.NewRequest("GET", e.ts.URL+"/metrics", nil)
		req.Header.Set("Authorization", "Bearer metrics-token-1234567")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		relay := "rangka_realtime_relay 0"
		if e.s.Hub.Relaying() {
			relay = "rangka_realtime_relay 1"
		}
		for _, want := range []string{`rangka_cache_up{driver="valkey"} 1`, "rangka_cache_fallback 0", `rangka_cache_requests_total{driver="valkey",result="hit"}`,
			`rangka_realtime_up{driver="valkey"} 1`, relay} {
			if !strings.Contains(string(body), want) {
				t.Fatalf("metrics miss %q:\n%s", want, body)
			}
		}
	}
}
