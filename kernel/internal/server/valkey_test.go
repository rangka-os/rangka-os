package server

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/realtime"
	"github.com/rangka-os/rangka-os/kernel/internal/valkey/valkeytest"
)

// Contract 0136. These tests use valkeytest, the in-repo RESP server: the machine that runs them has no
// valkey-server or redis-server binary to start.

// secondInstance starts another kernel on e's database and site, as a second replica behind a load balancer would.
func secondInstance(t *testing.T, e *env) *env {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	s, err := New(ctx, e.s.Cfg)
	if err != nil {
		t.Fatal(err)
	}
	relaxTwoFactor(s)
	s.Start(ctx)
	ts := httptest.NewServer(s.Handler())
	jar, _ := cookiejar.New(nil)
	b := &env{t: t, s: s, ts: ts, apps: e.apps, site: e.site, jar: jar}
	t.Cleanup(func() {
		ts.Close()
		cancel()
		s.Wait()
		s.Close()
	})
	return b
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func openEvents(t *testing.T, e *env, query string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("GET", e.ts.URL+"/api/v1/events"+query, nil)
	for _, c := range e.jar.Cookies(req.URL) {
		req.AddCookie(c)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

// The acceptance of rangka-os#394 item 1: two kernel instances share realtime events via Valkey. A record written on
// instance A reaches an open stream on instance B, through one relay and the Valkey channel; the dashboards cache is
// shared too, and a write on one instance drops it for the other.
func TestTwoInstancesShareRealtimeViaValkey(t *testing.T) {
	old := realtime.RetryEvery
	realtime.RetryEvery = 50 * time.Millisecond
	defer func() { realtime.RetryEvery = old }()
	srv := valkeytest.NewAuth(t, "valkey-test-pass")
	t.Setenv("RANGKA_VALKEY_URL", srv.URL())
	t.Setenv("RANGKA_VALKEY_PREFIX", "kopi:")
	t.Setenv(EnvCacheDriver, "valkey")
	t.Setenv(EnvRealtimeDriver, "valkey")
	a := newEnv(t, false, nil)
	b := secondInstance(t, a)
	waitUntil(t, "both instances subscribed and one relay", func() bool {
		return a.s.Hub.Listening() && b.s.Hub.Listening() && a.s.Hub.Relaying() != b.s.Hub.Relaying()
	})
	if srv.Subscribers("kopi:events") != 2 {
		t.Fatalf("subscribers %d", srv.Subscribers("kopi:events"))
	}
	a.login()
	b.login()
	res := openEvents(t, b, "?models=deal")
	time.Sleep(100 * time.Millisecond)
	before := srv.Published.Load()
	d := a.must(201, "POST", "/api/v1/r/deal", map[string]any{"deal_name": "Lewat Valkey", "customer": "CUST-0012", "expected_close": "2026-12-01"}).JSON
	evs := readEvents(t, res.Body, 1, 5*time.Second)
	if evs[0]["_event"] != "record" || evs[0]["model"] != "deal" || evs[0]["name"] != d["name"] || evs[0]["op"] != "created" {
		t.Fatalf("instance b got %v", evs)
	}
	if srv.Published.Load() <= before {
		t.Fatal("the event did not go through valkey")
	}
	// the status of each instance says valkey, which one relays, and the cache driver
	for _, e := range []*env{a, b} {
		st := e.must(200, "GET", "/api/v1/system/status", nil).JSON
		rt := get(st, "capabilities", "realtime").(map[string]any)
		if rt["driver"] != "valkey" || rt["ok"] != true || rt["relay"] != e.s.Hub.Relaying() {
			t.Fatalf("realtime status %v", rt)
		}
		if c := get(st, "capabilities", "cache").(map[string]any); c["driver"] != "valkey" || c["ok"] != true {
			t.Fatalf("cache status %v", c)
		}
		if strings.Contains(string(e.must(200, "GET", "/api/v1/system/status", nil).Body), "valkey-test-pass") {
			t.Fatal("the password reached the status")
		}
	}
	// a cached value set through instance A is read by instance B, and a write on B drops A's
	a.s.Engine.Cache.Set("dash:kopi-senja:shared", map[string]any{"v": int64(1)}, time.Minute)
	if v, ok := b.s.Engine.Cache.Get("dash:kopi-senja:shared"); !ok || meta.AsMap(v)["v"] != int64(1) {
		t.Fatalf("shared cache: %v %v", v, ok)
	}
	b.must(201, "POST", "/api/v1/r/deal", map[string]any{"deal_name": "Kedua", "customer": "CUST-0012", "expected_close": "2026-12-01"})
	if _, ok := a.s.Engine.Cache.Get("dash:kopi-senja:shared"); ok {
		t.Fatal("a write on instance b left instance a's dashboards cached")
	}
	for _, k := range srv.Keys() {
		if !strings.HasPrefix(k, "kopi:cache:") {
			t.Fatalf("key %q outside the prefix", k)
		}
	}
}

func TestValkeyDrivers(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	set, warns, err := ValkeyDrivers(nil, env(nil))
	if err != nil || set.Cache != "memory" || set.Realtime != "postgres" || set.Used() || len(warns) != 0 {
		t.Fatalf("default: %+v %v %v", set, warns, err)
	}
	set, _, err = ValkeyDrivers(nil, env(map[string]string{EnvRealtimeDriver: "valkey", "RANGKA_VALKEY_URL": "redis://cache:6379"}))
	if err != nil || set.Cache != "memory" || set.Realtime != "valkey" || set.Config.Prefix != "rangka:" {
		t.Fatalf("realtime only: %+v %v", set, err)
	}
	for _, m := range []map[string]string{
		{EnvCacheDriver: "redis"},
		{EnvRealtimeDriver: "nats"},
		{EnvCacheDriver: "valkey"}, // no URL
		{EnvCacheDriver: "valkey", "RANGKA_VALKEY_URL": "http://pw-not-shown@cache"},
	} {
		if _, _, err := ValkeyDrivers(nil, env(m)); err == nil || strings.Contains(err.Error(), "pw-not-shown") {
			t.Errorf("%v: %v", m, err)
		}
	}
	_, warns, err = ValkeyDrivers(nil, env(map[string]string{"RANGKA_VALKEY_URL": "redis://cache"}))
	if err != nil || len(warns) != 1 || !strings.Contains(warns[0], "not used") {
		t.Fatalf("url without driver: %v %v", warns, err)
	}
	reg := &meta.Registry{Site: &meta.Site{System: map[string]any{
		"cache":    map[string]any{"driver": "valkey", "url": "${VALKEY_URL}"},
		"realtime": map[string]any{"driver": "valkey"},
	}}}
	set, warns, err = ValkeyDrivers(reg, env(nil))
	if err != nil || set.Used() || len(warns) != 3 {
		t.Fatalf("system.rk only: %+v %v %v", set, warns, err)
	}
}
