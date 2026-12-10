package server

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg/pkgtest"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0004 Tests: the acceptance scenarios of #392, over the fixtures in kernel/testdata/packages: units
// src/pipeline-1.0.0, -1.1.0, -2.0.0 and contacts-1.0.0 (built and signed at test time), and a site with config.rk and
// custom/ overlays on deal and lead.

// pkgFixtureDir is a folder under kernel/testdata/packages.
func pkgFixtureDir(rel string) string {
	return filepath.Join(testdb.RepoRoot(), "kernel", "testdata", "packages", filepath.FromSlash(rel))
}

type acceptFixture struct {
	e     *env
	cache *pkg.Cache
	units map[string]pkg.LockUnit // name@version → lock entry
}

// newAcceptServer publishes and caches every fixture unit, lays out the fixture site over the v0 catalogue's core app
// with a lock that pins pipeline 1.0.0 and contacts 1.0.0, and starts a kernel on it. edit may change the site first.
func newAcceptServer(t *testing.T, edit func(site string)) *acceptFixture {
	t.Helper()
	s := pkgtest.Keys(t)
	cache := pkgtest.NewCache(t)
	cat := s.NewCatalog(t)
	for _, src := range []string{"contacts-1.0.0", "pipeline-1.0.0", "pipeline-1.1.0", "pipeline-2.0.0"} {
		cat.Add(pkgFixtureDir("src/"+src), nil)
	}
	cat.Publish()
	t.Setenv("RANGKA_PACKAGE_INDEX", cat.URL())
	src := cat.Sources(cache)
	ctx := context.Background()
	if _, err := src.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	f := &acceptFixture{cache: cache, units: map[string]pkg.LockUnit{}}
	for _, nv := range [][2]string{{"contacts", "1.0.0"}, {"pipeline", "1.0.0"}, {"pipeline", "1.1.0"}, {"pipeline", "2.0.0"}} {
		_, u, err := src.Ensure(ctx, nv[0], nv[1])
		if err != nil {
			t.Fatal(err)
		}
		f.units[nv[0]+"@"+nv[1]] = u
	}
	lock := &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{"contacts": f.units["contacts@1.0.0"], "pipeline": f.units["pipeline@1.0.0"]}}
	f.e = newEnvCfg(t, false, func(dir string) (string, string) {
		apps, site := filepath.Join(dir, "apps"), filepath.Join(dir, "sites", "kopi-senja")
		for _, d := range []string{apps, filepath.Dir(site)} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := exec.Command("cp", "-r", testdb.Catalogue("apps/core"), filepath.Join(apps, "core")).Run(); err != nil {
			t.Fatal(err)
		}
		if err := exec.Command("cp", "-r", pkgFixtureDir("site"), site).Run(); err != nil {
			t.Fatal(err)
		}
		writeTree(t, dir, map[string]string{"fixtures/team.rk": "user:\n  - {name: USR-001, full_name: Dede Kurniawan, role: Pemilik}\n"})
		writeLock(t, site, lock)
		if edit != nil {
			edit(site)
		}
		return apps, site
	}, func(cfg *Config) { cfg.PackagesDir, cfg.Version = cache.Dir, "dev" })
	return f
}

// moduleVersion is the version /api/v1/meta reports for module name.
func moduleVersion(e *env, name string) string {
	e.t.Helper()
	for _, m := range e.must(200, "GET", "/api/v1/meta", nil).JSON["modules"].([]any) {
		if get(m, "name") == name {
			v, _ := get(m, "version").(string)
			return v
		}
	}
	return ""
}

// approveApply approves and applies change set id as the signed-in owner.
func approveApply(e *env, id string) map[string]any {
	e.t.Helper()
	e.must(200, "POST", "/api/v1/changesets/"+id+"/approve", map[string]any{"note": "ok"})
	ap := e.must(200, "POST", "/api/v1/changesets/"+id+"/apply", nil).JSON
	if ap["status"] != "applied" {
		e.t.Fatalf("apply %s: %v", id, ap)
	}
	return ap
}

// proposeFile proposes, approves and applies one replace of a site file.
func proposeFile(e *env, path, content string) {
	e.t.Helper()
	cs := e.must(201, "POST", "/api/v1/changesets", map[string]any{"title": "Ubah " + path,
		"ops": []any{map[string]any{"op": "replace", "path": path, "content": content}}}).JSON
	e.must(200, "POST", "/api/v1/changesets/"+cs["id"].(string)+"/preview", nil)
	approveApply(e, cs["id"].(string))
}

func items(v any) []string {
	var out []string
	list, _ := v.([]any)
	for _, it := range list {
		file, _ := get(it, "file").(string)
		where, _ := get(it, "path").(string)
		code, _ := get(it, "code").(string)
		out = append(out, strings.Join(strings.Fields(file+" "+where+" "+code), " "))
	}
	return out
}

func hasLine(list []string, want string) bool {
	for _, l := range list {
		if l == want {
			return true
		}
	}
	return false
}

func (f *acceptFixture) lockText() string {
	return readFileT(f.e.t, filepath.Join(f.e.site, pkg.LockFile))
}

func TestUpgradeOverlayOnChangedField(t *testing.T) {
	f := newAcceptServer(t, nil)
	e := f.e
	e.login()
	deal := e.must(201, "POST", "/api/v1/r/deal", map[string]any{"title": "Toko Maju", "value": "kecil", "stage": "baru", "x_region": "Jabodetabek"}).JSON
	dealName := deal["name"].(string)

	// 1. custom/deal.rk labels amount and adds a stage option: pipeline 2.0.0 removes amount and makes stage data
	lock0 := f.lockText()
	cs := e.must(201, "POST", "/api/v1/packages/plan", map[string]any{"upgrade": []string{"pipeline"}, "to": "^2.0"}).JSON
	if cs["status"] != "invalid" {
		t.Fatalf("plan 2.0.0: status %v", cs["status"])
	}
	conflicts := items(get(cs, "preview", "packages", "conflicts"))
	for _, want := range []string{"custom/deal.rk labels/amount unknown_field", "custom/deal.rk options/stage not_select"} {
		if !hasLine(conflicts, want) {
			t.Errorf("conflicts lack %q: %v", want, conflicts)
		}
	}
	if f.lockText() != lock0 || moduleVersion(e, "pipeline") != "1.0.0" {
		t.Fatal("an invalid plan changed the lock or the live version")
	}
	if r := e.do("POST", "/api/v1/changesets/"+cs["id"].(string)+"/apply", nil); r.Status != 409 || errCode(r) != "not_approved" {
		t.Fatalf("apply of an invalid plan: %d %s", r.Status, r.Body)
	}

	// 2. only a label overlay on value, which 1.1.0 turns from data into a select (no column change): a warning
	proposeFile(e, "custom/deal.rk", "model: deal\nlabels: {value: {id: Nilai kontrak}}\nfields:\n  - {name: x_region, type: data, label: {id: Wilayah}}\n")
	cs = e.must(201, "POST", "/api/v1/packages/plan", map[string]any{"upgrade": []string{"pipeline"}}).JSON
	if cs["status"] != "previewed" {
		t.Fatalf("plan 1.1.0: status %v %v", cs["status"], get(cs, "preview", "packages", "conflicts"))
	}
	if changed := items(get(cs, "preview", "packages", "changed")); !hasLine(changed, "custom/deal.rk labels/value overlay_field_changed") {
		t.Fatalf("changed: %v", changed)
	}
	steps, _ := get(cs, "preview", "packages", "steps").([]any)
	if len(steps) == 0 {
		t.Fatal("no DDL steps (1.1.0 adds deal.probability)")
	}
	for _, s := range steps {
		if get(s, "destructive") == true || get(s, "risk") == "high" {
			t.Errorf("a destructive step: %v", s)
		}
	}
	approveApply(e, cs["id"].(string))
	upgradeID := cs["id"].(string)
	if v := moduleVersion(e, "pipeline"); v != "1.1.0" {
		t.Fatalf("after apply: %s", v)
	}
	m := e.must(200, "GET", "/api/v1/meta", nil).JSON
	if get(m, "models", "deal", "overlay") != "custom/deal.rk" || !strings.Contains(string(mustJSON(get(m, "models", "deal", "fields"))), "Nilai kontrak") {
		t.Fatalf("the overlay label is gone from /meta: %s", mustJSON(get(m, "models", "deal", "fields")))
	}
	got := e.must(200, "GET", "/api/v1/r/deal/"+dealName, nil).JSON
	if got["x_region"] != "Jabodetabek" || got["value"] != "kecil" {
		t.Fatalf("the record changed: %v", got)
	}
	if !columnExists(t, e, "r_deal", "probability") {
		t.Fatal("1.1.0 did not add deal.probability")
	}

	// 3. revert: the 1.0.0 lock is back, the added column stays, the registry reports 1.0.0
	if rv := e.must(200, "POST", "/api/v1/changesets/"+upgradeID+"/revert", nil).JSON; rv["status"] != "reverted" {
		t.Fatalf("revert: %v", rv)
	}
	if f.lockText() != lock0 {
		t.Fatal("revert did not restore the 1.0.0 lock")
	}
	if !columnExists(t, e, "r_deal", "probability") {
		t.Fatal("revert dropped the added column")
	}
	if v := moduleVersion(e, "pipeline"); v != "1.0.0" || e.s.Engine.Reg().App["pipeline"].Version != "1.0.0" {
		t.Fatalf("after revert: meta %s, registry %s", v, e.s.Engine.Reg().App["pipeline"].Version)
	}
	if got := e.must(200, "GET", "/api/v1/r/deal/"+dealName, nil).JSON; got["x_region"] != "Jabodetabek" {
		t.Fatalf("the record changed on revert: %v", got)
	}
}

// Contract 0126 §6, the acceptance of #366: the app changes fields a company overrides. pipeline 1.1.0 locks
// lead.budget, which the overlay made writable (read_only: false): a conflict, so the plan is invalid. With that
// override dropped, 1.1.0 retypes lead.phone, which the overlay hides: the override still applies, reported as
// overlay_field_changed, and survives the upgrade.
func TestUpgradeOverlayOverridesOnChangedFields(t *testing.T) {
	overlay := func(budget string) string {
		return "model: lead\nlabels: {lead_name: {id: Nama calon}}\nfields:\n  - {name: x_referrer, type: data, label: {id: Direferensikan oleh}}\n" +
			"overrides:\n  phone: {hidden: true, help: {id: Diisi kasir}}\n  budget: " + budget + "\n"
	}
	f := newAcceptServer(t, func(site string) {
		if err := os.WriteFile(filepath.Join(site, "custom", "lead.rk"), []byte(overlay("{read_only: false}")), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	e := f.e
	e.login()
	// at 1.0.0 the overrides apply: budget is writable, phone hidden
	lead := e.must(201, "POST", "/api/v1/r/lead", map[string]any{"lead_name": "Bu Sri", "budget": 5000000, "phone": "0812"}).JSON
	if lead["budget"] != float64(5000000) {
		t.Fatalf("read_only: false does not apply: %v", lead)
	}

	// 1. 1.1.0 locks budget: the override that loosens it is a conflict, and nothing changes
	lock0 := f.lockText()
	cs := e.must(201, "POST", "/api/v1/packages/plan", map[string]any{"upgrade": []string{"pipeline"}}).JSON
	if cs["status"] != "invalid" {
		t.Fatalf("plan 1.1.0 with a loosening override: status %v", cs["status"])
	}
	if conflicts := items(get(cs, "preview", "packages", "conflicts")); !hasLine(conflicts, "custom/lead.rk overrides/budget/read_only field_locked") {
		t.Fatalf("conflicts: %v", conflicts)
	}
	if f.lockText() != lock0 || moduleVersion(e, "pipeline") != "1.0.0" {
		t.Fatal("an invalid plan changed the lock or the live version")
	}

	// 2. the company keeps budget as the app has it: the plan is valid, and the retyped phone is a warning
	proposeFile(e, "custom/lead.rk", overlay("{in_list: true}"))
	cs = e.must(201, "POST", "/api/v1/packages/plan", map[string]any{"upgrade": []string{"pipeline"}}).JSON
	if cs["status"] != "previewed" {
		t.Fatalf("plan 1.1.0: status %v %v", cs["status"], get(cs, "preview", "packages", "conflicts"))
	}
	changed := items(get(cs, "preview", "packages", "changed"))
	for _, want := range []string{"custom/lead.rk overrides/phone overlay_field_changed", "custom/lead.rk overrides/budget overlay_field_changed"} {
		if !hasLine(changed, want) {
			t.Errorf("changed lacks %q: %v", want, changed)
		}
	}
	approveApply(e, cs["id"].(string))
	if v := moduleVersion(e, "pipeline"); v != "1.1.0" {
		t.Fatalf("after apply: %s", v)
	}
	fields := map[string]any{}
	for _, fl := range get(e.must(200, "GET", "/api/v1/meta", nil).JSON, "models", "lead", "fields").([]any) {
		fields[get(fl, "name").(string)] = fl
	}
	if get(fields["phone"], "type") != "phone" || get(fields["phone"], "hidden") != true || get(fields["phone"], "help", "id") != "Diisi kasir" {
		t.Errorf("phone after the upgrade: %v", fields["phone"])
	}
	if get(fields["budget"], "read_only") != true || get(fields["budget"], "locked") != true || get(fields["budget"], "in_list") != true {
		t.Errorf("budget after the upgrade: %v", fields["budget"])
	}
	// the stored value stays; a client can no longer change it
	name := lead["name"].(string)
	e.must(200, "PATCH", "/api/v1/r/lead/"+name, map[string]any{"budget": 1})
	if got := e.must(200, "GET", "/api/v1/r/lead/"+name, nil).JSON; got["budget"] != float64(5000000) || got["phone"] != "0812" {
		t.Fatalf("lead after the upgrade: %v", got)
	}
}

// Contract 0004 §5: an install is undone by uninstalling it; reverting the install change set is refused with the
// bad_lock item, and the uninstall that replaces it keeps the tables.
func TestRevertInstallRefusedUninstallWorks(t *testing.T) {
	f := newAcceptServer(t, func(site string) {
		os.RemoveAll(filepath.Join(site, "custom"))
		os.Remove(filepath.Join(site, pkg.LockFile))
		writeTree(t, site, map[string]string{"config.rk": strings.Replace(readFileT(t, filepath.Join(site, "config.rk")), "modules: {pipeline: '^1.0'}\n", "", 1)})
	})
	e := f.e
	e.login()
	cs := e.must(201, "POST", "/api/v1/packages/plan", map[string]any{"install": []string{"pipeline"}}).JSON
	if cs["status"] != "previewed" {
		t.Fatalf("install plan: %v %v", cs["status"], get(cs, "preview", "packages", "conflicts"))
	}
	approveApply(e, cs["id"].(string))
	e.must(201, "POST", "/api/v1/r/lead", map[string]any{"lead_name": "Bu Sri"})
	lock1 := f.lockText()
	r := e.do("POST", "/api/v1/changesets/"+cs["id"].(string)+"/revert", nil)
	if r.Status != 422 || !hasCode(get(r.JSON, "conflicts"), "bad_lock") {
		t.Fatalf("revert of an install: %d %s", r.Status, r.Body)
	}
	if errCode(r) != "revert_conflicts" {
		t.Errorf("revert of an install: code %q, want revert_conflicts: %s", errCode(r), r.Body)
	}
	if f.lockText() != lock1 || moduleVersion(e, "pipeline") != "2.0.0" {
		t.Fatal("a refused revert changed the lock")
	}
	un := e.must(201, "POST", "/api/v1/packages/plan", map[string]any{"uninstall": []string{"pipeline"}}).JSON
	if un["status"] != "previewed" {
		t.Fatalf("uninstall plan: %v %v", un["status"], get(un, "preview", "packages", "conflicts"))
	}
	approveApply(e, un["id"].(string))
	if e.do("GET", "/api/v1/r/lead", nil).Status != 404 || countRows(e, "select 1 from r_lead") != 1 {
		t.Fatal("the uninstall did not detach lead with its row")
	}
}

func hasCode(v any, code string) bool {
	list, _ := v.([]any)
	for _, it := range list {
		if get(it, "code") == code {
			return true
		}
	}
	return false
}

func columnExists(t *testing.T, e *env, table, column string) bool {
	t.Helper()
	r, err := e.s.DB.Query(context.Background(), "select count(*) from information_schema.columns where table_schema = current_schema() and table_name = $1 and column_name = $2", table, column)
	if err != nil {
		t.Fatal(err)
	}
	return r.Rows[0][0].(int64) == 1
}
