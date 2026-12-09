package server

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"

	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Open portal pages (contract 0109 §1): a member switches a public address on; visitors open it without signing in.

func openPortalEnv(t *testing.T) *env { return openPortalEnvWith(t, nil) }

// openPortalEnvWith is openPortalEnv with the copied fixture adjusted by edit(dir) before it loads.
func openPortalEnvWith(t *testing.T, edit func(dir string)) *env {
	t.Helper()
	return newEnvFrom(t, func(dir string) (string, string) {
		src := filepath.Join(testdb.RepoRoot(), "kernel", "testdata", "open-portal")
		if err := exec.Command("cp", "-r", src+"/.", dir).Run(); err != nil {
			t.Fatal(err)
		}
		if edit != nil {
			edit(dir)
		}
		return filepath.Join(dir, "apps"), filepath.Join(dir, "site")
	})
}

func auditCount(e *env, kind string) int {
	e.t.Helper()
	res, err := e.s.DB.Query(context.Background(), `select count(*) from rk_audit where kind = $1`, kind)
	if err != nil {
		e.t.Fatal(err)
	}
	n, _ := res.Rows[0][0].(int64)
	return int(n)
}

func TestPortalOpenLinks(t *testing.T) {
	e := openPortalEnv(t)
	e.login()
	c := e.customer()

	// installing publishes nothing
	c.must(404, "GET", "/p/kopi-senja/katalog/data", nil)

	open := e.must(201, "POST", "/api/v1/portal/katalog/open", map[string]any{}).JSON
	id := open["id"].(string)
	if open["path"] != "/p/kopi-senja/katalog" || open["kind"] != "open" || !strings.HasPrefix(open["qr"].(string), "data:image/png") {
		t.Fatalf("open = %v", open)
	}
	// the shell answers; /data is resolved here (its body comes with the per-type handlers)
	shell := string(c.must(200, "GET", "/p/kopi-senja/katalog", nil).Body)
	if !strings.Contains(shell, "<") {
		t.Fatalf("shell is empty")
	}
	for _, js := range []string{"/portal/catalogue.js", "/portal/intake.js"} {
		if !strings.Contains(shell, js) {
			t.Fatalf("shell does not load %s", js)
		}
	}
	// an indexable catalogue: indexable shell with meta and og tags, and its logo
	idx := c.must(200, "GET", "/p/kopi-senja/katalog", nil)
	if idx.Header.Get("X-Robots-Tag") != "index, follow" || !strings.Contains(string(idx.Body), `og:title`) ||
		!strings.Contains(string(idx.Body), "<title>") || strings.Contains(string(idx.Body), "noindex") {
		t.Fatalf("indexable shell: %v\n%s", idx.Header, idx.Body)
	}
	if lg := c.must(200, "GET", "/p/kopi-senja/katalog/logo", nil); lg.Header.Get("Content-Type") != "image/svg+xml" || lg.Header.Get("Cache-Control") == "" || len(lg.Body) == 0 ||
		!strings.Contains(lg.Header.Get("Content-Security-Policy"), "sandbox") || !strings.Contains(lg.Header.Get("Content-Security-Policy"), "default-src 'none'") ||
		lg.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("logo: %v", lg.Header)
	}
	// a configured public base gives an absolute og:image; with none, never one built from the request's Host
	orig := e.s.Engine.Notices.BaseURL
	defer func() { e.s.Engine.Notices.BaseURL = orig }()
	e.s.Engine.Notices.BaseURL = ""
	if b := string(c.must(200, "GET", "/p/kopi-senja/katalog", nil).Body); strings.Contains(b, "og:image") {
		t.Fatalf("og:image without a configured base:\n%s", b)
	}
	e.s.Engine.Notices.BaseURL = "https://kopi.example/"
	if b := string(c.must(200, "GET", "/p/kopi-senja/katalog", nil).Body); !strings.Contains(b, `og:image" content="https://kopi.example/p/kopi-senja/katalog/logo"`) {
		t.Fatalf("og:image with base missing:\n%s", b)
	}
	e.s.Engine.Notices.BaseURL = orig
	c.must(404, "GET", "/p/kontoso/katalog/logo", nil)
	c.must(404, "GET", "/p/kopi-senja/kontak/logo", nil)
	c.must(404, "GET", "/p/kopi-senja/katalog_cabang/logo", nil)
	e.must(409, "POST", "/api/v1/portal/katalog/links", map[string]any{"record": "x"})
	e.must(404, "POST", "/api/v1/portal/nope/open", map[string]any{})
	e.must(400, "POST", "/api/v1/portal/katalog/open", map[string]any{"record": "CB-001"})
	e.must(400, "POST", "/api/v1/portal/katalog/open", map[string]any{"slug": "x"})

	// the unindexed intake page keeps noindex and exposes nothing
	e.must(201, "POST", "/api/v1/portal/kontak/open", map[string]any{})
	if sh := c.must(200, "GET", "/p/kopi-senja/kontak", nil); sh.Header.Get("X-Robots-Tag") != "noindex, nofollow" || strings.Contains(string(sh.Body), "og:") {
		t.Fatalf("kontak shell must stay noindex")
	}

	// close: 410 with the seller; reopen keeps id and slug
	e.must(200, "POST", "/api/v1/portal/katalog/open/close", map[string]any{"id": id})
	gone := c.must(410, "GET", "/p/kopi-senja/katalog/data", nil)
	if get(gone.JSON, "org", "name") == nil {
		t.Fatalf("410 body = %s", gone.Body)
	}
	e.must(404, "POST", "/api/v1/portal/katalog/open/close", map[string]any{"id": "pl_nope"})
	if re := e.must(200, "POST", "/api/v1/portal/katalog/open", map[string]any{}).JSON; re["id"] != id || re["closed_at"] != nil {
		t.Fatalf("reopen = %v", re)
	}

	// anchored: one address per cabang, none bare
	cab := e.must(201, "POST", "/api/v1/r/cabang", map[string]any{"nama": "Blok M"}).JSON["name"].(string)
	e.must(404, "POST", "/api/v1/portal/katalog_cabang/open", map[string]any{"record": "CB-999"}) // C9: unreadable or missing anchor
	e.must(400, "POST", "/api/v1/portal/katalog_cabang/open", map[string]any{})
	an := e.must(201, "POST", "/api/v1/portal/katalog_cabang/open", map[string]any{"record": cab}).JSON
	if an["slug"] != "blok-m" || an["path"] != "/p/kopi-senja/katalog_cabang/@blok-m" || an["title"] != "Blok M" {
		t.Fatalf("anchored = %v", an)
	}
	c.must(404, "GET", "/p/kopi-senja/katalog_cabang", nil)
	c.must(404, "GET", "/p/kopi-senja/katalog_cabang/data", nil)
	c.must(404, "GET", "/p/kopi-senja/katalog/@x", nil)
	c.must(404, "GET", "/p/kopi-senja/katalog_cabang/@nope", nil)
	c.must(200, "GET", "/p/kopi-senja/katalog_cabang/@blok-m", nil)
	e.must(200, "PATCH", "/api/v1/r/cabang/"+cab, map[string]any{"active": false})
	c.must(404, "GET", "/p/kopi-senja/katalog_cabang/@blok-m/data", nil)

	list := e.must(200, "GET", "/api/v1/portal/katalog_cabang/links", nil).JSON["data"].([]any)
	if len(list) != 1 || get(list[0], "title") != "Blok M" || get(list[0], "record") != cab {
		t.Fatalf("list = %v", list)
	}
	if one := e.must(200, "GET", "/api/v1/portal/katalog/links", nil).JSON["data"].([]any); len(one) != 1 || get(one[0], "id") != id {
		t.Fatalf("unanchored list = %v", one)
	}

	pages := e.must(200, "GET", "/api/v1/portal", nil).JSON["data"].([]any)
	types := map[string]any{}
	for _, p := range pages {
		types[get(p, "name").(string)] = get(p, "type")
	}
	if types["katalog"] != "catalogue" || types["kontak"] != "intake" {
		t.Fatalf("types = %v", types)
	}
	nav := e.must(200, "GET", "/api/v1/meta", nil).JSON["portals"].([]any)
	seen := map[string]any{}
	for _, p := range nav {
		seen[get(p, "name").(string)] = get(p, "type")
	}
	if seen["katalog"] != "catalogue" || seen["kontak"] != "intake" {
		t.Fatalf("meta portals = %v", nav)
	}

	// audit: one switch per POST open (katalog x1, katalog_cabang x1, reopen x1, kontak x1 = 4), one close
	if n := auditCount(e, "portal.open.switch"); n != 4 {
		t.Fatalf("portal.open.switch = %d, want 4", n)
	}
	if n := auditCount(e, "portal.open.close"); n != 1 {
		t.Fatalf("portal.open.close = %d, want 1", n)
	}
	res, err := e.s.DB.Query(context.Background(), `select created_by from rk_portal_links where id = $1`, id)
	if err != nil || res.Rows[0][0] != "ceo@saga.co.id" {
		t.Fatalf("created_by = %v, %v", res.Rows, err)
	}
}

func TestPortalOpenSlugNeverReused(t *testing.T) {
	e := openPortalEnv(t)
	e.login()
	a := e.must(201, "POST", "/api/v1/r/cabang", map[string]any{"nama": "Pusat"}).JSON["name"].(string)
	first := e.must(201, "POST", "/api/v1/portal/katalog_cabang/open", map[string]any{"record": a}).JSON
	if first["slug"] != "pusat" {
		t.Fatalf("first = %v", first)
	}
	e.must(200, "POST", "/api/v1/portal/katalog_cabang/open/close", map[string]any{"id": first["id"]})
	e.must(200, "PATCH", "/api/v1/r/cabang/"+a, map[string]any{"nama": "Lama"})
	b := e.must(201, "POST", "/api/v1/r/cabang", map[string]any{"nama": "Pusat"}).JSON["name"].(string)
	second := e.must(201, "POST", "/api/v1/portal/katalog_cabang/open", map[string]any{"record": b}).JSON
	if second["slug"] != "pusat-2" {
		t.Fatalf("second = %v", second)
	}
	d := e.must(201, "POST", "/api/v1/r/cabang", map[string]any{"nama": "Lain"}).JSON["name"].(string)
	e.must(409, "POST", "/api/v1/portal/katalog_cabang/open", map[string]any{"record": d, "slug": "pusat"})
	e.must(400, "POST", "/api/v1/portal/katalog_cabang/open", map[string]any{"record": d, "slug": "Pusat!"})
	// a slug asked for on a row that is reopened is ignored
	if re := e.must(200, "POST", "/api/v1/portal/katalog_cabang/open", map[string]any{"record": a, "slug": "baru"}).JSON; re["slug"] != "pusat" {
		t.Fatalf("reopen = %v", re)
	}
}

// A member who may share a page but cannot read its anchor gets 404 not_found, as for a missing record (C9).
func TestPortalOpenAnchorUnreadable(t *testing.T) {
	e := openPortalEnvWith(t, func(dir string) {
		mod := filepath.Join(dir, "modules", "jual")
		must := func(err error) {
			if err != nil {
				t.Fatal(err)
			}
		}
		must(os.WriteFile(filepath.Join(mod, "roles", "tamu.rk"), []byte("name: tamu\nlabel: {id: tamu}\n"), 0o644))
		f := filepath.Join(mod, "portal", "katalog_cabang.rk")
		b, err := os.ReadFile(f)
		must(err)
		must(os.WriteFile(f, append(b, []byte("share: [tamu]\n")...), 0o644))
		app := filepath.Join(dir, "apps", "toko", "app.rk")
		b, err = os.ReadFile(app)
		must(err)
		must(os.WriteFile(app, []byte(strings.Replace(string(b), "roles: [kasir, kantor]", "roles: [kasir, kantor, tamu]", 1)), 0o644))
	})
	e.login()
	cab := e.must(201, "POST", "/api/v1/r/cabang", map[string]any{"nama": "Blok M"}).JSON["name"].(string)
	if _, err := auth.EnsureUser(context.Background(), e.s.DB, "tamu@kopisenja.id", "Tamu", "rahasia-123", "kopi-senja", "tamu", "USR-009"); err != nil {
		t.Fatal(err)
	}
	m := loginAs(e, "tamu@kopisenja.id", "rahasia-123")
	m.must(404, "POST", "/api/v1/portal/katalog_cabang/open", map[string]any{"record": cab})
	res, err := e.s.DB.Query(context.Background(), `select count(*) from rk_portal_links where kind = 'open'`)
	if err != nil || res.Rows[0][0] != int64(0) {
		t.Fatalf("rows = %v, %v", res.Rows, err)
	}
}

// Requests racing to switch the same address on all succeed (201 or 200) and leave one row; none is a 409 or 500.
func TestPortalOpenConcurrent(t *testing.T) {
	e := openPortalEnv(t)
	e.login()
	cab := e.must(201, "POST", "/api/v1/r/cabang", map[string]any{"nama": "Blok M"}).JSON["name"].(string)
	for _, tc := range []struct {
		page string
		body map[string]any
	}{{"katalog", map[string]any{}}, {"katalog_cabang", map[string]any{"record": cab}}} {
		var wg sync.WaitGroup
		codes := make([]int, 8)
		for i := range codes {
			wg.Add(1)
			go func() {
				defer wg.Done()
				codes[i] = e.do("POST", "/api/v1/portal/"+tc.page+"/open", tc.body).Status
			}()
		}
		wg.Wait()
		created := 0
		for _, c := range codes {
			if c != http.StatusCreated && c != http.StatusOK {
				t.Fatalf("%s: statuses = %v", tc.page, codes)
			}
			if c == http.StatusCreated {
				created++
			}
		}
		if created != 1 {
			t.Fatalf("%s: %d created in %v, want 1", tc.page, created, codes)
		}
		res, err := e.s.DB.Query(context.Background(), `select count(*) from rk_portal_links where kind = 'open' and page = $1`, tc.page)
		if err != nil || res.Rows[0][0] != int64(1) {
			t.Fatalf("%s: rows = %v, %v", tc.page, res.Rows, err)
		}
	}
}
