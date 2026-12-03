package server

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Open portal pages (contract 0109 §1): a member switches a public address on; visitors open it without signing in.

func openPortalEnv(t *testing.T) *env {
	t.Helper()
	return newEnvFrom(t, func(dir string) (string, string) {
		src := filepath.Join(testdb.RepoRoot(), "kernel", "testdata", "open-portal")
		if err := exec.Command("cp", "-r", src+"/.", dir).Run(); err != nil {
			t.Fatal(err)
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
	if !strings.Contains(string(c.must(200, "GET", "/p/kopi-senja/katalog", nil).Body), "<") {
		t.Fatalf("shell is empty")
	}
	e.must(409, "POST", "/api/v1/portal/katalog/links", map[string]any{"record": "x"})
	e.must(404, "POST", "/api/v1/portal/nope/open", map[string]any{})
	e.must(400, "POST", "/api/v1/portal/katalog/open", map[string]any{"record": "CB-001"})
	e.must(400, "POST", "/api/v1/portal/katalog/open", map[string]any{"slug": "x"})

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

	// audit: one switch per POST open (4 accepted: katalog x1, katalog_cabang x1, reopen x1 = 3), one close
	if n := auditCount(e, "portal.open.switch"); n != 3 {
		t.Fatalf("portal.open.switch = %d, want 3", n)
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
