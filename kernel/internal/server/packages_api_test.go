package server

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg/pkgtest"
)

// Contract 0004 §5, §11: /api/v1/packages lists, plans, refreshes and proposes purges through packages.Planner;
// reading and planning need meta.changesets.propose, purge and detached rows are owner only, the assistant reads only,
// and request-only plans from the cache and the bundle only.

// pkgSrc writes a module source: name@version with one model (plus extra fields).
func pkgSrc(t *testing.T, name, version, model string, fields ...string) string {
	t.Helper()
	src := t.TempDir()
	m := "name: " + model + "\nlabel: {id: " + model + "}\nfields:\n  - {name: judul, type: data, label: {id: Judul}}\n"
	for _, f := range fields {
		m += "  - {name: " + f + ", type: data, label: {id: " + f + "}}\n"
	}
	writeTree(t, src, map[string]string{
		"module.rk":               "name: " + name + "\nversion: " + version + "\ntitle: {id: " + strings.ToUpper(name[:1]) + name[1:] + "}\nrequires: {rangka: '>=0.5'}\n",
		"models/" + model + ".rk": m,
	})
	return src
}

type pkgFixture struct {
	e     *env
	cat   *pkgtest.Catalog
	cache *pkg.Cache
}

// pkgEnv starts a kernel over the v0 catalogue whose lock installs pipa 1.0.0 and arsip 1.0.0 (config.modules names
// both). The catalogue also has pipa 1.1.0 (not cached) and kontak 1.0.0 (cached, not installed); the index is cached.
func newPkgServer(t *testing.T, requestOnly bool) *pkgFixture {
	t.Helper()
	s := pkgtest.Keys(t)
	cache := pkgtest.NewCache(t)
	cat := s.NewCatalog(t)
	for _, src := range []string{
		pkgSrc(t, "pipa", "1.0.0", "pipa_tahap"),
		pkgSrc(t, "pipa", "1.1.0", "pipa_tahap", "catatan"),
		pkgSrc(t, "kontak", "1.0.0", "kontak_orang"),
		pkgSrc(t, "arsip", "1.0.0", "arsip_catatan"),
	} {
		cat.Add(src, func(m *pkg.Manifest) {
			m.Changelog = map[string]string{"id": "Perubahan " + m.Version, "en": "Changes " + m.Version}
		})
	}
	cat.Publish()
	t.Setenv("RANGKA_PACKAGE_INDEX", cat.URL())
	src := cat.Sources(cache)
	ctx := context.Background()
	if _, err := src.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	l := &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{}}
	for _, nv := range [][2]string{{"pipa", "1.0.0"}, {"arsip", "1.0.0"}, {"kontak", "1.0.0"}} {
		_, u, err := src.Ensure(ctx, nv[0], nv[1])
		if err != nil {
			t.Fatal(err)
		}
		if nv[0] != "kontak" {
			l.Units[nv[0]] = u
		}
	}
	e := newEnvCfg(t, false, func(dir string) (string, string) {
		apps, site := copyCatalogue(t, dir)
		writeLock(t, site, l)
		appendFile(t, filepath.Join(site, "config.rk"), "modules: {pipa: '^1.0', arsip: '^1.0'}\n")
		cfgPath := filepath.Join(site, "config.rk") // no plan: every module may be installed
		writeTree(t, site, map[string]string{"config.rk": strings.Replace(readFileT(t, cfgPath), "plan: tumbuh\n", "", 1)})
		return apps, site
	}, func(cfg *Config) {
		cfg.PackagesDir, cfg.Version, cfg.RequestOnly = cache.Dir, "dev", requestOnly
	})
	return &pkgFixture{e: e, cat: cat, cache: cache}
}

func appendFile(t *testing.T, fn, text string) {
	t.Helper()
	b := readFileT(t, fn)
	writeTree(t, filepath.Dir(fn), map[string]string{filepath.Base(fn): b + text})
}

func readFileT(t *testing.T, fn string) string {
	t.Helper()
	b, err := os.ReadFile(fn)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// roleEnv signs in a person of org kopi-senja with role.
func roleEnv(t *testing.T, e *env, email, role string) *env {
	t.Helper()
	if _, err := auth.EnsureUser(context.Background(), e.s.DB, email, role, "rangka-demo", "kopi-senja", role, "USR-001"); err != nil {
		t.Fatal(err)
	}
	r := &env{t: t, ts: e.ts, jar: newJar()}
	r.must(200, "POST", "/auth/login", map[string]any{"email": email, "password": "rangka-demo"})
	return r
}

func unitNames(v any) []string {
	var out []string
	for _, u := range v.([]any) {
		out = append(out, get(u, "name").(string)+"@"+get(u, "version").(string))
	}
	return out
}

func TestRESTPackages(t *testing.T) {
	f := newPkgServer(t, false)
	e := f.e
	e.login()
	st := e.must(200, "GET", "/api/v1/packages", nil).JSON
	if got := strings.Join(unitNames(st["installed"]), ","); got != "arsip@1.0.0,pipa@1.0.0" {
		t.Fatalf("installed: %s", got)
	}
	if get(st, "installed", 1, "check") != "ok" || get(st, "installed", 1, "key") != "rk-test" || get(st, "installed", 1, "source") != "index" {
		t.Fatalf("pipa: %v", get(st, "installed", 1))
	}
	if get(st, "updates", 0, "name") != "pipa" || get(st, "updates", 0, "to") != "1.1.0" || get(st, "updates", 0, "major") != false {
		t.Fatalf("updates: %v", st["updates"])
	}
	if d, ok := st["detached"].([]any); !ok || len(d) != 0 {
		t.Fatalf("detached: %v", st["detached"])
	}
	if get(st, "index", "url") != f.cat.URL() || get(st, "index", "serial") != 1.0 || get(st, "index", "request_only") != false || get(st, "index", "refreshed_at") == "0001-01-01T00:00:00Z" {
		t.Fatalf("index: %v", st["index"])
	}
	rep := repEnv(t, e)
	if r := rep.do("GET", "/api/v1/packages", nil); r.Status != 403 || get(r.JSON, "error", "code") != "forbidden" {
		t.Fatalf("sales_rep: %d %s", r.Status, r.Body)
	}
	if r := rep.do("POST", "/api/v1/packages/plan", map[string]any{"install": []string{"kontak"}}); r.Status != 403 {
		t.Fatalf("sales_rep plan: %d %s", r.Status, r.Body)
	}
	// the owner plans an install of a cached version: 201, previewed, high, source package
	cs := e.must(201, "POST", "/api/v1/packages/plan", map[string]any{"install": []string{"kontak"}}).JSON
	if cs["status"] != "previewed" || cs["risk"] != "high" || cs["source"] != "package" || cs["title"] != "Pasang Kontak" {
		t.Fatalf("plan: %v %v %v %v", cs["status"], cs["risk"], cs["source"], cs["title"])
	}
	// an uncached version on a kernel that may fetch: the default client cannot reach the test catalogue, so 502
	if r := e.do("POST", "/api/v1/packages/plan", map[string]any{"upgrade": []string{"pipa"}}); r.Status != 502 || get(r.JSON, "error", "code") != pkg.CodeFetch {
		t.Fatalf("uncached upgrade: %d %s", r.Status, r.Body)
	}
	if r := e.do("POST", "/api/v1/packages/plan", map[string]any{}); r.Status != 422 || get(r.JSON, "error", "code") != "bad_request" {
		t.Fatalf("empty plan: %d %s", r.Status, r.Body)
	}
}

func TestRESTPlanAssistantForbidden(t *testing.T) {
	f := newPkgServer(t, false)
	ai := assistantEnv(t, f.e, 10*time.Minute)
	for _, p := range []string{"/api/v1/packages/plan", "/api/v1/packages/refresh", "/api/v1/packages/purge"} {
		if r := ai.do("POST", p, map[string]any{"install": []string{"kontak"}}); r.Status != 403 || get(r.JSON, "error", "code") != "ai_forbidden" {
			t.Fatalf("assistant %s: %d %s", p, r.Status, r.Body)
		}
	}
	if st := ai.must(200, "GET", "/api/v1/packages", nil).JSON; len(st["installed"].([]any)) != 2 {
		t.Fatalf("assistant read: %v", st)
	}
}

// uninstallArsip writes three arsip_catatan rows, then plans, approves and applies the uninstall of arsip.
func uninstallArsip(t *testing.T, e *env) {
	t.Helper()
	for _, j := range []string{"satu", "dua", "=tiga"} {
		e.must(201, "POST", "/api/v1/r/arsip_catatan", map[string]any{"judul": j})
	}
	cs := e.must(201, "POST", "/api/v1/packages/plan", map[string]any{"uninstall": []string{"arsip"}}).JSON
	if cs["status"] != "previewed" || cs["title"] != "Lepas Arsip" || get(cs, "preview", "packages", "rows", "arsip_catatan") != 3.0 {
		t.Fatalf("uninstall plan: %v %v %v", cs["status"], cs["title"], get(cs, "preview", "packages"))
	}
	id := cs["id"].(string)
	e.must(200, "POST", "/api/v1/changesets/"+id+"/approve", map[string]any{"note": "ok"})
	if ap := e.must(200, "POST", "/api/v1/changesets/"+id+"/apply", nil).JSON; ap["status"] != "applied" {
		t.Fatalf("apply: %v", ap)
	}
}

func TestRESTPurgeConfirm(t *testing.T) {
	f := newPkgServer(t, false)
	e := f.e
	e.login()
	uninstallArsip(t, e)
	st := e.must(200, "GET", "/api/v1/packages", nil).JSON
	if get(st, "detached", 0, "name") != "arsip" || get(st, "detached", 0, "rows", "arsip_catatan") != 3.0 {
		t.Fatalf("detached: %v", st["detached"])
	}
	if r := e.do("POST", "/api/v1/packages/purge", map[string]any{"name": "arsip", "confirm": "arsi"}); r.Status != 422 || get(r.JSON, "error", "code") != "bad_request" {
		t.Fatalf("confirm differs: %d %s", r.Status, r.Body)
	}
	mgr := roleEnv(t, e, "manajer@kopisenja.id", "sales_manager")
	mgr.must(200, "GET", "/api/v1/packages", nil) // an approver may read and plan …
	if r := mgr.do("POST", "/api/v1/packages/purge", map[string]any{"name": "arsip", "confirm": "arsip"}); r.Status != 403 || get(r.JSON, "error", "code") != "forbidden" {
		t.Fatalf("non-owner purge: %d %s", r.Status, r.Body) // … but only the owner proposes a purge
	}
	cs := e.must(201, "POST", "/api/v1/packages/purge", map[string]any{"name": "arsip", "confirm": "arsip"}).JSON
	if cs["status"] != "previewed" || cs["title"] != "Hapus data Arsip" || get(cs, "preview", "reversible") != false {
		t.Fatalf("purge: %v %v %v", cs["status"], cs["title"], get(cs, "preview", "reversible"))
	}
	id := cs["id"].(string)
	e.must(200, "POST", "/api/v1/changesets/"+id+"/approve", map[string]any{"note": "ok"})
	if r := e.do("POST", "/api/v1/changesets/"+id+"/apply", nil); r.Status != 409 || get(r.JSON, "error", "code") != "purge_needs_operator" {
		t.Fatalf("REST apply of a purge: %d %s", r.Status, r.Body)
	}
	if !f.e.s.Engine.Reg().App["arsip"].Detached {
		t.Fatal("arsip is no longer detached")
	}
}

func TestRESTDetachedRows(t *testing.T) {
	f := newPkgServer(t, false)
	e := f.e
	e.login()
	uninstallArsip(t, e)
	if r := e.do("GET", "/api/v1/r/arsip_catatan", nil); r.Status != 404 {
		t.Fatalf("a detached model is still served: %d", r.Status)
	}
	r := e.must(200, "GET", "/api/v1/packages/detached/arsip_catatan?limit=2", nil)
	if r.Header.Get("X-Total-Count") != "3" || len(r.JSON["data"].([]any)) != 2 || get(r.JSON, "data", 0, "judul") != "=tiga" {
		t.Fatalf("page 1: %s %s", r.Header.Get("X-Total-Count"), r.Body)
	}
	if r := e.must(200, "GET", "/api/v1/packages/detached/arsip_catatan?limit=2&offset=2", nil); len(r.JSON["data"].([]any)) != 1 {
		t.Fatalf("page 2: %s", r.Body)
	}
	c := e.must(200, "GET", "/api/v1/packages/detached/arsip_catatan?format=csv", nil)
	if !strings.HasPrefix(c.Header.Get("Content-Type"), "text/csv") {
		t.Fatalf("csv type %s", c.Header.Get("Content-Type"))
	}
	recs, err := csv.NewReader(strings.NewReader(string(c.Body))).ReadAll()
	if err != nil || len(recs) != 4 || recs[0][0] != "name" || !strings.Contains(strings.Join(recs[0], ","), "judul") {
		t.Fatalf("csv: %v %q", err, c.Body)
	}
	if !strings.Contains(string(c.Body), ",'=tiga") { // a formula-looking cell is neutralised (CSV injection)
		t.Fatalf("csv cell not escaped: %q", c.Body)
	}
	if r := e.do("GET", "/api/v1/packages/detached/pipa_tahap", nil); r.Status != 404 {
		t.Fatalf("an installed model: %d %s", r.Status, r.Body)
	}
	mgr := roleEnv(t, e, "manajer@kopisenja.id", "sales_manager")
	if r := mgr.do("GET", "/api/v1/packages/detached/arsip_catatan", nil); r.Status != 403 {
		t.Fatalf("sales_manager: %d %s", r.Status, r.Body)
	}
	if r := assistantEnv(t, e, 10*time.Minute).do("GET", "/api/v1/packages/detached/arsip_catatan", nil); r.Status != 403 || get(r.JSON, "error", "code") != "ai_forbidden" {
		t.Fatalf("assistant: %d %s", r.Status, r.Body)
	}
}

// Review Focus 5: a request-only kernel plans from the cache and the bundle only (an uncached version is 409
// package_not_cached with no request to the catalogue), refuses refresh (409 package_fetch_unavailable), plans a
// cached version (201), and its purge apply answers purge_needs_operator.
func TestRequestOnlyPackageGates(t *testing.T) {
	f := newPkgServer(t, true)
	e := f.e
	e.login()
	before := f.cat.Requests()
	if r := e.do("POST", "/api/v1/packages/plan", map[string]any{"upgrade": []string{"pipa"}}); r.Status != 409 || get(r.JSON, "error", "code") != pkg.CodeNotCached {
		t.Fatalf("uncached upgrade: %d %s", r.Status, r.Body)
	}
	if r := e.do("POST", "/api/v1/packages/refresh", nil); r.Status != 409 || get(r.JSON, "error", "code") != pkg.CodeFetch {
		t.Fatalf("refresh: %d %s", r.Status, r.Body)
	}
	if n := f.cat.Requests() - before; n != 0 {
		t.Fatalf("request-only made %d request(s) to the catalogue", n)
	}
	cs := e.must(201, "POST", "/api/v1/packages/plan", map[string]any{"install": []string{"kontak"}}).JSON
	if cs["status"] != "previewed" {
		t.Fatalf("cached install: %v", cs["status"])
	}
	if st := e.must(200, "GET", "/api/v1/packages", nil).JSON; get(st, "index", "request_only") != true || get(st, "index", "offline") != true {
		t.Fatalf("index: %v", st["index"])
	}
	uninstallArsip(t, e)
	p := e.must(201, "POST", "/api/v1/packages/purge", map[string]any{"name": "arsip", "confirm": "arsip"}).JSON
	id := p["id"].(string)
	e.must(200, "POST", "/api/v1/changesets/"+id+"/approve", map[string]any{"note": "ok"})
	if r := e.do("POST", "/api/v1/changesets/"+id+"/apply", nil); r.Status != 409 || get(r.JSON, "error", "code") != "purge_needs_operator" {
		t.Fatalf("request-only purge apply: %d %s", r.Status, r.Body)
	}
	if n := f.cat.Requests() - before; n != 0 {
		t.Fatalf("request-only made %d request(s) to the catalogue", n)
	}
}

// rangka_packages answers what GET /packages answers, for a person and for the assistant; no MCP tool plans.
func TestMCPPackages(t *testing.T) {
	f := newPkgServer(t, false)
	e := f.e
	e.login()
	rest := e.must(200, "GET", "/api/v1/packages", nil).JSON
	ai := assistantEnv(t, e, 10*time.Minute)
	for who, m := range map[string]*env{"assistant": ai, "person": e} {
		got := call(m, "rangka_packages", nil)
		if !sameJSON(t, got, rest) {
			t.Fatalf("%s: rangka_packages = %v\nGET /packages = %v", who, got, rest)
		}
	}
	tools := rpc(ai, 2, "tools/list", nil)["tools"].([]any)
	for _, tl := range tools {
		n := get(tl, "name").(string)
		if strings.Contains(n, "package") && n != "rangka_packages" {
			t.Fatalf("a package tool besides rangka_packages: %s", n)
		}
		if n == "rangka_packages" && get(tl, "annotations", "readOnlyHint") != true {
			t.Fatalf("rangka_packages is not read-only: %v", tl)
		}
	}
	rep := repEnv(t, e)
	res := rpc(rep, 3, "tools/call", map[string]any{"name": "rangka_packages", "arguments": map[string]any{}})
	if res["isError"] != true || get(res, "structuredContent", "error", "code") != "forbidden" {
		t.Fatalf("sales_rep: %v", res)
	}
}

// sameJSON compares two decoded JSON values by their encoding.
func sameJSON(t *testing.T, a, b any) bool {
	t.Helper()
	ja, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	jb, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return string(ja) == string(jb)
}

// TestRESTDetachedRowsMissingTable: a detached model whose table is gone (dropped by an operator, or never made) is
// 404, for the page and the CSV, never 500 or an empty 200.
func TestRESTDetachedRowsMissingTable(t *testing.T) {
	f := newPkgServer(t, false)
	e := f.e
	e.login()
	uninstallArsip(t, e)
	if _, err := e.s.DB.Exec(context.Background(), "drop table r_arsip_catatan"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"", "?format=csv"} {
		if r := e.do("GET", "/api/v1/packages/detached/arsip_catatan"+q, nil); r.Status != 404 || get(r.JSON, "error", "code") != "not_found" {
			t.Errorf("missing table%s: %d %s", q, r.Status, r.Body)
		}
	}
}
