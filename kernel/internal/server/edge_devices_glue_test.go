package server

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

// Contract 0138 beside waves 1-10: a device read starts flows and never a script (0108: a flow's writes run no
// script), and the IP allowlist (0114) guards the owner's update routes while rangka-edge, on its device token, keeps
// reading its config and sending reads from wherever the outlet is.

func TestDeviceReadStartsFlowsNotScripts(t *testing.T) {
	x := newDeviceEnvSite(t, func(site string) {
		writeTree(t, filepath.Join(site, "scripts"), map[string]string{
			"catat_menu.rk": scriptHead + "script: catat_menu\nmodel: menu\non: after_save\n",
			"catat_menu.js": `function after_save(doc, ctx) { rk.log("menu " + doc.menu_name); }`,
		})
	})
	// a person's write runs the script (the env's own menu was one already)
	runs := func() int64 {
		return sqlOne(t, x.owner, "select count(*) from rk_script_runs where script = 'catat_menu'").(int64)
	}
	before := runs()
	x.owner.must(201, "POST", "/api/v1/r/menu", map[string]any{"menu_name": "Teh manis", "price": 8000})
	if n := runs(); n != before+1 {
		t.Fatalf("script runs after a person's write: %d, then %d", before, n)
	}
	// a scan starts the connector's flow, whose write runs no script
	res := x.send(deviceRead("dev:glue:1", 1, "barcode_scanner", "scanner.scanned", map[string]any{"code": "8991002101111"}))
	wantResult(t, res[0], "dev:glue:1", "accepted", "")
	deadline := time.Now().Add(30 * time.Second)
	for {
		if n := sqlOne(t, x.owner, "select count(*) from r_menu where menu_name = 'Scan 8991002101111'").(int64); n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the scan's flow did not create its menu: %s", flowJobs(t, x))
		}
		if _, err := x.owner.s.Queue.RunOne(context.Background()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n := runs(); n != before+1 {
		t.Fatalf("a device read's flow ran the script: %d runs", n)
	}
}

func TestDeviceUpdatesBehindIPAllowlistEdgeNot(t *testing.T) {
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	x := newDeviceEnv(t)
	office := http.Header{"X-Forwarded-For": {"10.20.30.40"}}
	home := http.Header{"X-Forwarded-For": {"203.0.113.7"}}
	x.owner.hdr = office
	x.owner.must(200, "PUT", "/api/v1/ip-allowlist", map[string]any{"roles": map[string]any{"owner": []any{"10.20.0.0/16"}}})
	x.owner.must(200, "PUT", "/api/v1/devices/updates/OUT-01", map[string]any{"mode": "rollout"})

	x.owner.hdr = home
	for _, c := range []struct{ method, path string }{{"GET", "/api/v1/devices/updates"}, {"PUT", "/api/v1/devices/updates/OUT-01"}, {"DELETE", "/api/v1/devices/updates/OUT-01"}} {
		if r := x.owner.do(c.method, c.path, map[string]any{"mode": "rollout"}); r.Status != 403 || get(r.JSON, "error", "code") != "ip_not_allowed" {
			t.Fatalf("%s %s from outside the list: %d %s", c.method, c.path, r.Status, r.Body)
		}
	}
	// rangka-edge signs in with its device token, not as a member: the outlet's own network is not the office's
	x.dev.hdr = http.Header{"Rangka-Edge-Sync": {"v1"}, "X-Forwarded-For": {"203.0.113.7"}}
	cfg := x.dev.must(200, "GET", "/api/v1/edge/config", nil)
	if get(cfg.JSON, "update", "manifest_url") != "" || cfg.JSON["update"] == nil {
		t.Fatalf("config from the outlet: %s", cfg.Body)
	}
	res := x.send(deviceRead("dev:glue:ip", 1, "barcode_scanner", "scanner.scanned", map[string]any{"code": "8991002101128"}))
	wantResult(t, res[0], "dev:glue:ip", "accepted", "")
	x.dev.must(200, "POST", "/api/v1/edge/heartbeat", heartbeat(true, 0))
}
