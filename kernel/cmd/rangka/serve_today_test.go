package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/server"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// serve --today: the business clock starts on the date at 10:00 WIB and ticks with the real one; refused without
// --dev-open or with a malformed date; without the flag the real clock is kept (Config.Now nil).
func TestTodayClock(t *testing.T) {
	real := time.Date(2026, 12, 11, 22, 30, 0, 0, time.UTC) // 05:30 WIB on 12 December: the date must not leak in
	tick := real
	clock, err := todayClock("2026-11-03", true, func() time.Time { return tick })
	if err != nil {
		t.Fatal(err)
	}
	if got := clock(); !got.Equal(time.Date(2026, 11, 3, 3, 0, 0, 0, time.UTC)) {
		t.Fatalf("start: %v", got)
	}
	tick = real.Add(90 * time.Minute)
	if got := clock(); !got.Equal(time.Date(2026, 11, 3, 4, 30, 0, 0, time.UTC)) {
		t.Fatalf("after 90 minutes: %v", got)
	}
	if c, err := todayClock("", false, time.Now); c != nil || err != nil {
		t.Fatalf("no date: %v %v", c != nil, err)
	}
	if _, err := todayClock("2026-11-03", false, time.Now); err == nil || !strings.Contains(err.Error(), "--dev-open") {
		t.Fatalf("without --dev-open: %v", err)
	}
	if _, err := todayClock("3/11/2026", true, time.Now); err == nil || !strings.Contains(err.Error(), "YYYY-MM-DD") {
		t.Fatalf("bad date: %v", err)
	}
	base := []string{"--apps", "a", "--db", "postgres://unused"}
	if _, err := serveConfig(append(base, "--today", "2026-11-03")); err == nil {
		t.Fatal("serve --today without --dev-open was accepted")
	}
	cfg, err := serveConfig(append(base, "--dev-open", "--today", "2026-11-03"))
	if err != nil || cfg.Now == nil || cfg.Now().UTC().Format("2006-01-02") != "2026-11-03" {
		t.Fatalf("serve --dev-open --today: %v %v", cfg.Now != nil, err)
	}
	if cfg, err = serveConfig(append(base, "--dev-open")); err != nil || cfg.Now != nil {
		t.Fatalf("serve --dev-open: Now set %v %v", cfg.Now != nil, err)
	}
}

// A kernel served with --dev-open --today gives that date to a record's today() default and to Engine.Today, as a
// test working through a month restarts it day by day.
func TestServeTodayDefaults(t *testing.T) {
	url := testdb.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	auth.BcryptCost = 4
	apps, site := testdb.Catalogue("apps"), testdb.Catalogue("sites/kopi-senja")
	cfg, err := serveConfig([]string{"--apps", apps, "--site", site, "--db", url, "--dev-open", "--today", "2026-11-03", "--org", "kopi-senja"})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Logf = func(string, ...any) {}
	cfg.FilesDir = t.TempDir()
	cfg.DeployTarget = "docker"
	reg, err := server.LoadRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pg.NewPool(ctx, url, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.Seed(ctx, pool, reg, server.SeedOptions{Org: "kopi-senja", FixturesDir: testdb.Catalogue("fixtures"),
		Email: "owner@contoh.test", Password: "rangka-demo", UserRecord: "USR-001", Now: cfg.Now}); err != nil {
		t.Fatal(err)
	}
	pool.Close()
	s, err := server.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := s.Engine.Today(); got != "2026-11-03" {
		t.Fatalf("Engine.Today = %s", got)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	res, err := http.Post(ts.URL+"/api/v1/r/activity", "application/json", strings.NewReader(`{"subject": "Telepon pelanggan", "lead": "LEAD-00031"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(res.Body).Decode(&body)
	if res.StatusCode != 201 || body["due_date"] != "2026-11-03" {
		t.Fatalf("new activity: %d %v", res.StatusCode, body)
	}
}
