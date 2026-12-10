package server

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// rangka-edge's scanners and scales and its self-update (contract 0138): device.read starts the installed device
// connector's flows, /edge/config lists the site's device connectors and the outlet's update setting, the heartbeat
// keeps devices and update. testdata/device-connectors holds barcode_scanner and weighing_scale as in
// rangka-connectors, and rfid_reader, which the site does not install.

const scanFlow = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/flow.json
name: catat_scan
on: barcode_scanner.scanner.scanned
steps:
  - create: menu
    set: {menu_name: "'Scan ' + event.code", price: 1000}
`

// newDeviceEnv is newEdgeEnv with the device connectors: barcode_scanner installed by a site flow, weighing_scale
// by config.connectors, rfid_reader loaded but not installed.
func newDeviceEnv(t *testing.T) *edgeEnv {
	t.Helper()
	return newDeviceEnvSite(t, nil)
}

// newDeviceEnvSite is newDeviceEnv with mutate(site) run on the site before the kernel loads it.
func newDeviceEnvSite(t *testing.T, mutate func(site string)) *edgeEnv {
	t.Helper()
	owner := newEnvFrom(t, func(dir string) (string, string) {
		if out, err := exec.Command("cp", "-r", "../../testdata/device-apps/.", dir).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		if out, err := exec.Command("cp", "-r", "../../testdata/device-connectors", filepath.Join(dir, "rangka-connectors")).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		site := filepath.Join(dir, "site")
		os.MkdirAll(filepath.Join(site, "flows"), 0o755)
		if err := os.WriteFile(filepath.Join(site, "flows", "catat_scan.rk"), []byte(scanFlow), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg := filepath.Join(site, "config.rk")
		b, _ := os.ReadFile(cfg)
		os.WriteFile(cfg, append(b, []byte("connectors: [weighing_scale]\n")...), 0o644)
		if mutate != nil {
			mutate(site)
		}
		return filepath.Join(dir, "apps"), site
	})
	owner.login()
	kasir := edgeMember(owner, "kasir@toko.test", "OUT-01")
	menu := owner.must(201, "POST", "/api/v1/r/menu", map[string]any{"menu_name": "Kopi susu", "price": 18000}).JSON["name"].(string)
	dev, _ := owner.pair("OUT-01", "Kasir 1")
	dev.hdr = http.Header{"Rangka-Edge-Sync": {"v1"}}
	return &edgeEnv{owner: owner, dev: dev, kasir: kasir, menu: menu}
}

func deviceRead(key string, seq int, connector, trigger string, data any) map[string]any {
	return ev(key, seq, "device.read", 0, fixedNow(), map[string]any{"device": "pemindai", "connector": connector, "trigger": trigger, "data": data})
}

func flowJobs(t *testing.T, x *edgeEnv) string {
	return dump(t, x.owner, "select args::text from rk_jobs where kind = 'flow' order by id")
}

func TestEdgeDeviceRead(t *testing.T) {
	x := newDeviceEnv(t)
	scan := map[string]any{"code": "8991002101104", "symbology": "]E0"}
	res := x.send(deviceRead("dev:scan:1", 1, "barcode_scanner", "scanner.scanned", scan))
	wantResult(t, res[0], "dev:scan:1", "accepted", "")
	jobs := flowJobs(t, x)
	if strings.Count(jobs, `"catat_scan"`) != 1 || !strings.Contains(jobs, `"code": "8991002101104"`) || !strings.Contains(jobs, `"symbology": "]E0"`) {
		t.Fatalf("flow jobs after one scan: %s", jobs)
	}
	// the same event again: duplicate, the flow does not start twice
	res = x.send(deviceRead("dev:scan:1", 1, "barcode_scanner", "scanner.scanned", scan))
	wantResult(t, res[0], "dev:scan:1", "duplicate", "")
	// the same code scanned again is a new read: the flow starts again
	res = x.send(deviceRead("dev:scan:2", 2, "barcode_scanner", "scanner.scanned", scan))
	wantResult(t, res[0], "dev:scan:2", "accepted", "")
	if n := strings.Count(flowJobs(t, x), `"catat_scan"`); n != 2 {
		t.Fatalf("flow jobs after two scans: %d", n)
	}
	// a weight taken into a sale line: emitted as the connector maps it (mg a whole number, qty a number); no flow
	// listens, so it is only recorded
	weight := map[string]any{"mg": 1234000, "value": "1.234", "unit": "kg", "stable": true, "item": "TAHU", "qty": 1.234, "uom": "Kg"}
	res = x.send(deviceRead("dev:scale:1", 3, "weighing_scale", "scale.weighed", weight))
	wantResult(t, res[0], "dev:scale:1", "accepted", "")
	se := dump(t, x.owner, "select data::text from rk_audit where kind = 'connector.event' and data->>'trigger' = 'scale.weighed'")
	for _, want := range []string{`"mg": 1234000`, `"qty": 1.234`, `"item": "TAHU"`, `"uom": "Kg"`, `"stable": true`} {
		if !strings.Contains(se, want) {
			t.Fatalf("scale event %s lacks %s", se, want)
		}
	}
	if n := strings.Count(flowJobs(t, x), `"flow"`); n != 2 {
		t.Fatalf("a weight started a flow: %s", flowJobs(t, x))
	}

	// refusals: a connector that is not loaded, one loaded but not installed, a trigger the connector lacks, a
	// non-object data, a payload without the shape
	res = x.send(
		deviceRead("dev:r:1", 4, "cash_drawer", "drawer.opened", map[string]any{}),
		deviceRead("dev:r:2", 5, "rfid_reader", "rfid.tag_read", map[string]any{"tag": "A1"}),
		deviceRead("dev:r:3", 6, "barcode_scanner", "scanner.jammed", map[string]any{}),
		deviceRead("dev:r:4", 7, "barcode_scanner", "scanner.scanned", "8991002101104"),
		ev("dev:r:5", 8, "device.read", 0, fixedNow(), map[string]any{"connector": 12}),
		deviceRead("dev:r:6", 9, "barcode_scanner", "scanner.scanned", map[string]any{"code": strings.Repeat("9", 9000)}),
	)
	wantResult(t, res[0], "dev:r:1", "rejected", "unknown_connector")
	wantResult(t, res[1], "dev:r:2", "rejected", "unknown_connector")
	wantResult(t, res[2], "dev:r:3", "rejected", "unknown_trigger")
	wantResult(t, res[3], "dev:r:4", "rejected", "payload_invalid")
	wantResult(t, res[4], "dev:r:5", "rejected", "payload_invalid")
	wantResult(t, res[5], "dev:r:6", "rejected", "payload_invalid")
	if n := strings.Count(flowJobs(t, x), `"flow"`); n != 2 {
		t.Fatalf("a refused read started a flow: %s", flowJobs(t, x))
	}
	// a refused read answers the same refusal on a resend
	res = x.send(deviceRead("dev:r:2", 5, "rfid_reader", "rfid.tag_read", map[string]any{"tag": "A1"}))
	wantResult(t, res[0], "dev:r:2", "rejected", "unknown_connector")
}

func TestEdgeConfigConnectorsAndUpdate(t *testing.T) {
	x := newDeviceEnv(t)
	cfg := x.dev.must(200, "GET", "/api/v1/edge/config", nil)
	conns, _ := cfg.JSON["connectors"].([]any)
	if len(conns) != 2 || get(conns[0], "name") != "barcode_scanner" || get(conns[1], "name") != "weighing_scale" ||
		get(conns[0], "version") != "0.1.0" || !strings.Contains(get(conns[0], "rk").(string), "via: device") {
		t.Fatalf("connectors: %s", cfg.Body)
	}
	if _, has := cfg.JSON["update"]; has {
		t.Fatalf("update before the owner set one: %s", cfg.Body)
	}
	v1 := cfg.JSON["version"]

	// the owner holds OUT-01 at one version from their own manifest
	put := x.owner.must(200, "PUT", "/api/v1/devices/updates/OUT-01", map[string]any{"mode": "hold", "version": "v1.4.2", "manifest_url": "https://rilis.contoh.id/edge/manifest.json"})
	if put.JSON["mode"] != "hold" || put.JSON["version"] != "v1.4.2" || put.JSON["outlet"] != "OUT-01" {
		t.Fatalf("put: %s", put.Body)
	}
	cfg = x.dev.must(200, "GET", "/api/v1/edge/config", nil)
	if cfg.JSON["version"] == v1 || get(cfg.JSON, "update", "version") != "v1.4.2" || get(cfg.JSON, "update", "manifest_url") != "https://rilis.contoh.id/edge/manifest.json" {
		t.Fatalf("config with update: %s", cfg.Body)
	}
	// rollout: version empty, the manifest kept as sent
	x.owner.must(200, "PUT", "/api/v1/devices/updates/OUT-01", map[string]any{"mode": "rollout"})
	cfg = x.dev.must(200, "GET", "/api/v1/edge/config", nil)
	if u, _ := cfg.JSON["update"].(map[string]any); u == nil || u["version"] != "" || u["manifest_url"] != "" {
		t.Fatalf("rollout: %s", cfg.Body)
	}
	list := x.owner.must(200, "GET", "/api/v1/devices/updates", nil)
	if items, _ := list.JSON["items"].([]any); len(items) != 1 || get(items[0], "mode") != "rollout" || get(items[0], "updated_by") == "" {
		t.Fatalf("list: %s", list.Body)
	}
	// refusals
	for _, b := range []map[string]any{
		{"mode": "later"},
		{"mode": "hold"},
		{"mode": "hold", "version": "terbaru"},
		{"mode": "rollout", "version": "1.0.0"},
		{"mode": "rollout", "manifest_url": "http://rilis.contoh.id/m.json"},
		{"mode": "rollout", "manifest_url": "file:/media/usb/manifest.json"},
	} {
		if r := x.owner.do("PUT", "/api/v1/devices/updates/OUT-01", b); r.Status != 422 || get(r.JSON, "error", "code") != "update_invalid" {
			t.Fatalf("%v = %d %s", b, r.Status, r.Body)
		}
	}
	x.owner.must(422, "PUT", "/api/v1/devices/updates/OUT-99", map[string]any{"mode": "rollout"})
	// a cashier may not, nor a paired device
	kasir := x.owner.userEnv("kasir@toko.test", "rahasia-123")
	kasir.must(403, "GET", "/api/v1/devices/updates", nil)
	kasir.must(403, "PUT", "/api/v1/devices/updates/OUT-01", map[string]any{"mode": "rollout"})
	if r := x.dev.do("PUT", "/api/v1/devices/updates/OUT-01", map[string]any{"mode": "rollout"}); r.Status != 401 && r.Status != 403 {
		t.Fatalf("device put = %d", r.Status)
	}
	// cleared: the devices follow their own source again
	x.owner.must(204, "DELETE", "/api/v1/devices/updates/OUT-01", nil)
	cfg = x.dev.must(200, "GET", "/api/v1/edge/config", nil)
	if _, has := cfg.JSON["update"]; has || cfg.JSON["version"] != v1 {
		t.Fatalf("after delete: %s", cfg.Body)
	}
	if a := dump(t, x.owner, "select kind from rk_audit where kind like 'device.update%' order by id"); a != "device.update_set device.update_set device.update_cleared " {
		t.Fatalf("audit: %q", a)
	}
}

// A site without device connectors still lists an empty connectors list: rangka-edge then runs no scanner or scale.
func TestEdgeConfigNoDeviceConnectors(t *testing.T) {
	x := newEdgeEnv(t)
	cfg := x.dev.must(200, "GET", "/api/v1/edge/config", nil)
	if c, ok := cfg.JSON["connectors"].([]any); !ok || len(c) != 0 {
		t.Fatalf("connectors: %s", cfg.Body)
	}
}

func TestHeartbeatDevicesAndUpdate(t *testing.T) {
	x := newEdgeEnv(t)
	hb := heartbeat(true, 0)
	hb["devices"] = []any{
		map[string]any{"name": "pemindai", "driver": "scanner", "status": "ok", "error": "", "last_read_at": "2026-12-10T03:00:00Z"},
		map[string]any{"name": "timbangan", "driver": "scale", "status": "error", "error": strings.Repeat("é", 150), "last_read_at": nil},
		map[string]any{"name": strings.Repeat("x", 80), "driver": "laser", "status": "melted"},
	}
	hb["update"] = map[string]any{"state": "rolled_back", "version": "v1.5.0", "error": "crashed twice", "checked_at": "2026-12-10T02:00:00Z"}
	x.dev.must(200, "POST", "/api/v1/edge/heartbeat", hb)
	d := get(x.owner.must(200, "GET", "/api/v1/devices", nil).JSON, "items", 0)
	if get(d, "status", "devices", 0, "name") != "pemindai" || get(d, "status", "devices", 0, "last_read_at") != "2026-12-10T03:00:00Z" ||
		get(d, "status", "devices", 1, "status") != "error" || len(get(d, "status", "devices", 1, "error").(string)) != 200 ||
		get(d, "status", "devices", 2, "driver") != "unknown" || get(d, "status", "devices", 2, "status") != "unknown" ||
		len(get(d, "status", "devices", 2, "name").(string)) != 64 {
		t.Fatalf("devices: %v", get(d, "status", "devices"))
	}
	if get(d, "status", "update", "state") != "rolled_back" || get(d, "status", "update", "version") != "v1.5.0" || get(d, "status", "update", "checked_at") != "2026-12-10T02:00:00Z" {
		t.Fatalf("update: %v", get(d, "status", "update"))
	}
	// an odd state is kept as unknown; without devices and update (a browser) neither is stored
	hb["update"] = map[string]any{"state": "exploded"}
	x.dev.must(200, "POST", "/api/v1/edge/heartbeat", hb)
	d = get(x.owner.must(200, "GET", "/api/v1/devices", nil).JSON, "items", 0)
	if get(d, "status", "update", "state") != "unknown" {
		t.Fatalf("odd state: %v", get(d, "status", "update"))
	}
	x.dev.must(200, "POST", "/api/v1/edge/heartbeat", heartbeat(false, 0))
	d = get(x.owner.must(200, "GET", "/api/v1/devices", nil).JSON, "items", 0)
	if s, _ := get(d, "status").(map[string]any); s == nil || s["devices"] != nil || s["update"] != nil {
		t.Fatalf("browser heartbeat: %v", get(d, "status"))
	}
	// more than 16 devices: refused
	many := make([]any, 17)
	for i := range many {
		many[i] = map[string]any{"name": fmt.Sprint("d", i), "driver": "scale", "status": "ok"}
	}
	hb["devices"] = many
	x.dev.must(400, "POST", "/api/v1/edge/heartbeat", hb)
}
