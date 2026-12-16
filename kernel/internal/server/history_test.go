package server

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// GET /api/v1/r/{model}/{name}/versions (contract 0101 §7): read permission and row scope as the record route,
// attribution of a session, an API token and MCP, paging.
func TestRecordVersionsAPI(t *testing.T) {
	owner, staff := scopedEnv(t, []string{"OUT-01"})
	inv := func(outlet string) string {
		return owner.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0012", "outlet": outlet,
			"items": []any{map[string]any{"item": "BRG-0044", "qty": 2}}}).JSON["name"].(string)
	}
	own, other := inv("OUT-01"), inv("OUT-02")
	owner.must(200, "PATCH", "/api/v1/r/sales_invoice/"+own, map[string]any{"notes": "satu"})
	staff.must(200, "PATCH", "/api/v1/r/sales_invoice/"+own, map[string]any{"notes": "dua"})
	owner.must(200, "PATCH", "/api/v1/r/sales_invoice/"+other, map[string]any{"notes": "rahasia outlet lain"})

	v := staff.must(200, "GET", "/api/v1/r/sales_invoice/"+own+"/versions", nil).JSON
	data := v["data"].([]any)
	if len(data) != 3 || v["next"] != nil {
		t.Fatalf("staff versions: %v", v)
	}
	if get(data[0], "op") != "updated" || get(data[0], "actor") != "staff@example.test" || get(data[0], "actor_kind") != "person" || get(data[0], "via") != "api" {
		t.Fatalf("newest: %v", data[0])
	}
	if get(data[0], "fields", 0, "field") != "notes" || get(data[0], "fields", 0, "old") != "satu" || get(data[0], "fields", 0, "new") != "dua" {
		t.Fatalf("diff: %v", get(data[0], "fields"))
	}
	if get(data[2], "op") != "created" || get(data[2], "tables", 0, "rows", 0, "op") != "added" {
		t.Fatalf("created: %v", data[2])
	}
	// another outlet's record: the record route's 403, never its history
	assertDenied(t, staff.do("GET", "/api/v1/r/sales_invoice/"+other, nil), "sales_invoice", "read")
	assertDenied(t, staff.do("GET", "/api/v1/r/sales_invoice/"+other+"/versions", nil), "sales_invoice", "read")
	owner.must(404, "GET", "/api/v1/r/sales_invoice/INV-NOPE/versions", nil)
	owner.must(400, "GET", "/api/v1/r/sales_invoice/"+own+"/versions?before=x", nil)

	// paging
	p1 := owner.must(200, "GET", "/api/v1/r/sales_invoice/"+own+"/versions?limit=2", nil).JSON
	next, _ := p1["next"].(string)
	if len(p1["data"].([]any)) != 2 || next == "" {
		t.Fatalf("page 1: %v", p1)
	}
	p2 := owner.must(200, "GET", "/api/v1/r/sales_invoice/"+own+"/versions?limit=2&before="+next, nil).JSON
	if len(p2["data"].([]any)) != 1 || p2["next"] != nil || get(p2, "data", 0, "op") != "created" {
		t.Fatalf("page 2: %v", p2)
	}

	// the incarnation id never leaves the kernel in a record; the page names it as uid
	if _, ok := owner.must(200, "GET", "/api/v1/r/sales_invoice/"+own, nil).JSON["_rid"]; ok {
		t.Fatal("_rid in a record")
	}
	if l := owner.must(200, "GET", "/api/v1/r/sales_invoice?limit=5", nil).JSON; strings.Contains(fmt.Sprint(l), "_rid") {
		t.Fatal("_rid in a list")
	}
	uid, _ := p1["uid"].(string)
	if len(uid) != 36 {
		t.Fatalf("page uid %q", uid)
	}
	m := owner.must(200, "GET", "/api/v1/meta", nil).JSON
	if get(m, "models", "sales_invoice", "track_changes") != true {
		t.Fatalf("meta track_changes: %v", get(m, "models", "sales_invoice", "track_changes"))
	}
	// the owner's routes by uid: the staff member is refused; the owner reads, finds by name and erases (a person only)
	staff.must(403, "GET", "/api/v1/versions/sales_invoice/"+uid, nil)
	staff.must(403, "DELETE", "/api/v1/versions/sales_invoice/"+uid, nil)
	if d := owner.must(200, "GET", "/api/v1/versions/sales_invoice/"+uid, nil).JSON["data"].([]any); len(d) != 3 {
		t.Fatalf("by uid: %v", d)
	}
	if inc := owner.must(200, "GET", "/api/v1/versions/sales_invoice?name="+own, nil).JSON["data"].([]any); len(inc) != 1 || get(inc[0], "uid") != uid {
		t.Fatalf("incarnations: %v", inc)
	}
	owner.must(400, "GET", "/api/v1/versions/sales_invoice/not-a-uid", nil)

	// an API token: kind token with its id; MCP: via mcp, and the tool lists the history under the same rules
	tok := personToken(owner, "ceo@saga.co.id", "kopi-senja")
	tok.must(200, "PATCH", "/api/v1/r/sales_invoice/"+own, map[string]any{"notes": "tiga"})
	id := dbOne(owner, "select id from rk_tokens order by id desc limit 1").(int64)
	newest := owner.must(200, "GET", "/api/v1/r/sales_invoice/"+own+"/versions?limit=1", nil).JSON
	if get(newest, "data", 0, "actor_kind") != "token" || get(newest, "data", 0, "token_id") != float64(id) {
		t.Fatalf("token write: %v", newest)
	}
	mv := call(tok, "rangka_record_versions", map[string]any{"model": "sales_invoice", "name": own, "limit": 10})
	if d, _ := mv["data"].([]any); len(d) != 4 || get(d[0], "fields", 0, "new") != "tiga" {
		t.Fatalf("mcp versions: %v", mv)
	}
	tok.must(403, "DELETE", "/api/v1/versions/sales_invoice/"+uid, nil) // erase needs the owner in person
	if r := owner.must(200, "DELETE", "/api/v1/versions/sales_invoice/"+uid, nil).JSON; r["erased"] != 4.0 {
		t.Fatalf("erase: %v", r)
	}
	if d := owner.must(200, "GET", "/api/v1/r/sales_invoice/"+own+"/versions", nil).JSON["data"].([]any); len(d) != 0 {
		t.Fatalf("after erase: %v", d)
	}
}

// The counter path of testdata/screens (a sale: create with an Idempotency-Key, then submit with another), timed with
// the history on and off (penjualan's TrackChanges flipped), interleaved so drift hits both. Set RANGKA_PERF=1 to
// run it; RANGKA_PERF_SALES sets the sales per side (default 150). It fails above 10% overhead (contract 0101 §12).
func TestCounterHistoryOverhead(t *testing.T) {
	if os.Getenv("RANGKA_PERF") == "" {
		t.Skip("set RANGKA_PERF=1 to measure the counter write path with and without record history")
	}
	n := 150
	if s := os.Getenv("RANGKA_PERF_SALES"); s != "" {
		fmt.Sscan(s, &n)
	}
	owner, _, _ := screensEnv(t)
	if _, err := auth.EnsureUser(context.Background(), owner.s.DB, "kasir@example.test", "Kasir", "rangka-demo", "kopi-senja", "kasir", ""); err != nil {
		t.Fatal(err)
	}
	kasir := &env{t: t, ts: owner.ts, jar: newJar()}
	kasir.must(200, "POST", "/auth/login", map[string]any{"email": "kasir@example.test", "password": "rangka-demo"})
	kopi := owner.must(201, "POST", "/api/v1/r/menu", map[string]any{"menu_name": "Kopi susu", "category": "Minuman", "price": 18000}).JSON["name"].(string)
	teh := owner.must(201, "POST", "/api/v1/r/menu", map[string]any{"menu_name": "Teh", "category": "Minuman", "price": 8000}).JSON["name"].(string)
	shift := kasir.must(201, "POST", "/api/v1/r/sesi_kasir", map[string]any{"opening_cash": 100000}).JSON["name"].(string)
	date := fixedNow().Format("2006-01-02")
	model := owner.s.Engine.Reg().Model("penjualan")
	seq := 0
	sale := func() time.Duration {
		seq++
		body := map[string]any{"shift": shift, "date": date, "buyer": "Pembeli",
			"items":    []any{map[string]any{"menu": kopi, "qty": 2}, map[string]any{"menu": teh, "qty": 1}},
			"payments": []any{map[string]any{"method": "cash", "amount": 50000}}}
		start := time.Now()
		d := withKey(kasir, fmt.Sprintf("perf-%d", seq)).must(201, "POST", "/api/v1/r/penjualan", body).JSON
		withKey(kasir, fmt.Sprintf("perf-%d-s", seq)).must(200, "POST", "/api/v1/r/penjualan/"+d["name"].(string)+"/submit", nil)
		return time.Since(start)
	}
	for i := 0; i < 20; i++ { // warm up both paths
		model.TrackChanges = i%2 == 0
		sale()
	}
	var on, off []time.Duration
	for i := 0; i < 2*n; i++ {
		model.TrackChanges = i%2 == 0
		d := sale()
		if model.TrackChanges {
			on = append(on, d)
		} else {
			off = append(off, d)
		}
	}
	model.TrackChanges = true
	med := func(ds []time.Duration) time.Duration {
		s := append([]time.Duration(nil), ds...)
		sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
		return s[len(s)/2]
	}
	mean := func(ds []time.Duration) time.Duration {
		var sum time.Duration
		for _, d := range ds {
			sum += d
		}
		return sum / time.Duration(len(ds))
	}
	mOn, mOff := med(on), med(off)
	overhead := float64(mOn-mOff) / float64(mOff) * 100
	t.Logf("counter sale (create + submit, %d per side): median with history %v, without %v, overhead %.1f%%; mean %v vs %v (%.1f%%)",
		n, mOn, mOff, overhead, mean(on), mean(off), float64(mean(on)-mean(off))/float64(mean(off))*100)
	if c := dbOne(owner, "select count(*) from rk_record_versions where model = 'penjualan'").(int64); c < int64(2*n/2) {
		t.Fatalf("history on wrote %d versions", c)
	}
	if overhead > 10 {
		t.Fatalf("record history adds %.1f%% to the counter path (limit 10%%)", overhead)
	}
}

// N3: erasing a record's history needs a browser session; a cashier PIN session is refused before anything else.
func TestEraseHistoryRefusesPinSession(t *testing.T) {
	e := newEnv(t, false, func(apps, site string) { roleKey(t, apps, "sales_manager", "desk: false") })
	id := staffMember(e, "mgr@kopisenja.id", "sales_manager", "OUT-01")
	withPin(e, "mgr@kopisenja.id", "1357")
	e.login()
	d, _ := e.pair("OUT-01", "Kasir 1")
	d.must(200, "POST", "/auth/device/unlock", unlockBody(id, "1357"))
	r := d.must(403, "DELETE", "/api/v1/versions/sales_invoice/6f1c2b8e-1d2a-4c3b-9e4f-5a6b7c8d9e0f", nil)
	if errCodeOf(r) != "human_required" {
		t.Fatalf("PIN erase: %s", r.Body)
	}
}

// m3: a change set that lowers history.retention_days is high risk with the reason; its apply is audited, old → new.
func TestHistoryRetentionChangeSet(t *testing.T) {
	e := newEnv(t, false, nil)
	e.login()
	cs := e.must(201, "POST", "/api/v1/changesets", map[string]any{"title": "Riwayat setahun", "ops": []any{map[string]any{"op": "patch", "path": "config.rk",
		"patch": []any{map[string]any{"op": "add", "path": "/history", "value": map[string]any{"retention_days": 365}}}}}}).JSON
	if cs["risk"] != "high" {
		t.Fatalf("lowered retention: risk %v", cs["risk"])
	}
	reasons := fmt.Sprint(cs) // the reason is in the proposal's history note
	if !strings.Contains(reasons, "lowers config.history.retention_days from 3650 to 365") {
		t.Fatalf("reason missing: %v", reasons)
	}
	id := cs["id"].(string)
	e.must(200, "POST", "/api/v1/changesets/"+id+"/validate", nil)
	e.must(200, "POST", "/api/v1/changesets/"+id+"/preview", nil)
	e.must(200, "POST", "/api/v1/changesets/"+id+"/approve", nil)
	e.must(200, "POST", "/api/v1/changesets/"+id+"/apply", nil)
	au := e.must(200, "GET", "/api/v1/system/audit?kind=history.retention_changed", nil).JSON["data"].([]any)
	if len(au) != 1 || get(au[0], "actor") != "ceo@saga.co.id" || !strings.Contains(get(au[0], "summary").(string), "3650 → 365") {
		t.Fatalf("retention audit: %v", au)
	}
	if s := e.s.Engine.HistoryRetentionDays("kopi-senja"); s != 365 {
		t.Fatalf("retention after apply = %d", s)
	}
}

// R6: reverting a change set that raised the retention lowers it again: high risk (owner only) and audited.
func TestHistoryRetentionRevert(t *testing.T) {
	e := newEnv(t, false, nil)
	e.login()
	if _, err := auth.EnsureUser(context.Background(), e.s.DB, "mgr@kopisenja.id", "Manajer", "rahasia-123", "kopi-senja", "sales_manager", "USR-004"); err != nil {
		t.Fatal(err)
	}
	mgr := loginAs(e, "mgr@kopisenja.id", "rahasia-123")
	cs := e.must(201, "POST", "/api/v1/changesets", map[string]any{"title": "Riwayat lebih lama", "ops": []any{map[string]any{"op": "patch", "path": "config.rk",
		"patch": []any{map[string]any{"op": "add", "path": "/history", "value": map[string]any{"retention_days": 5000}}}}}}).JSON
	if cs["risk"] == "high" {
		t.Fatalf("raising the retention: risk %v", cs["risk"])
	}
	id := cs["id"].(string)
	for _, step := range []string{"validate", "preview", "approve", "apply"} {
		e.must(200, "POST", "/api/v1/changesets/"+id+"/"+step, nil)
	}
	if d := e.s.Engine.HistoryRetentionDays("kopi-senja"); d != 5000 {
		t.Fatalf("after apply: %d", d)
	}
	if r := mgr.do("POST", "/api/v1/changesets/"+id+"/revert", nil); r.Status != 403 || errCode(r) != "owner_required" {
		t.Fatalf("a sales_manager lowered the retention by revert: %d %s", r.Status, r.Body)
	}
	if d := e.s.Engine.HistoryRetentionDays("kopi-senja"); d != 5000 {
		t.Fatalf("the refused revert changed the retention: %d", d)
	}
	e.must(200, "POST", "/api/v1/changesets/"+id+"/revert", nil)
	if d := e.s.Engine.HistoryRetentionDays("kopi-senja"); d != 3650 {
		t.Fatalf("after revert: %d", d)
	}
	au := e.must(200, "GET", "/api/v1/system/audit?kind=history.retention_changed", nil).JSON["data"].([]any)
	if len(au) != 2 || !strings.Contains(get(au[0], "summary").(string), "5000 → 3650") || get(au[0], "actor") != "ceo@saga.co.id" {
		t.Fatalf("retention audit: %v", au)
	}
}

// S1: a request-only kernel with RANGKA_DB_POOL=2: the first tick of an instance returns at once when there is nothing
// to fill, and within its budget when there is, its own queries never waiting for a connection.
func TestTickPoolOfTwoWithBackfill(t *testing.T) {
	t.Setenv("RANGKA_DB_POOL", "2")
	for _, fill := range []bool{false, true} {
		url := testdb.New(t)
		if fill && testdb.Isolation() == store.IsolationDatabase {
			// rows without a record uid exist only in a database that ran before contract 0101; raw DDL on a parent does
			// not reach the org databases (contract 0160 §6), so that database is a shared-mode one
			t.Setenv(store.IsolationEnv, store.IsolationShared)
		}
		auth.BcryptCost = 4
		dir := t.TempDir()
		for _, p := range []string{testdb.Catalogue("apps"), testdb.Catalogue("fixtures"), testdb.Catalogue("sites")} {
			if err := exec.Command("cp", "-r", p, filepath.Join(dir, filepath.Base(p))).Run(); err != nil {
				t.Fatal(err)
			}
		}
		cfg := Config{AppsDir: filepath.Join(dir, "apps"), SiteDir: filepath.Join(dir, "sites", "kopi-senja"), DatabaseURL: url,
			Addr: ":0", Schemas: schema.Embedded(), Version: "test", Now: fixedNow, Logf: func(string, ...any) {},
			FilesDir: t.TempDir(), RequestOnly: true, InternalToken: "x"}
		ctx := pg.WithOrg(context.Background(), "")
		reg, err := LoadRegistry(cfg)
		if err != nil {
			t.Fatal(err)
		}
		pool, err := pg.NewPool(ctx, url, 4)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Seed(ctx, pool, reg, SeedOptions{Org: "kopi-senja", FixturesDir: filepath.Join(dir, "fixtures"),
			Email: "ceo@saga.co.id", Password: "rangka-demo", UserRecord: "USR-001", Now: fixedNow}); err != nil {
			t.Fatal(err)
		}
		if fill { // an upgraded database whose uid backfill has not run: rows to fill
			if _, err := pool.Exec(ctx, `alter table r_deal alter column _rid drop not null`); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `update r_deal set _rid = null`); err != nil {
				t.Fatal(err)
			}
		}
		pool.Close()
		s, err := New(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		start := time.Now()
		rep, err := s.Tick(c, 5*time.Second)
		took := time.Since(start)
		cancel()
		if err != nil || rep.Skipped || took > 6*time.Second || (!fill && took > 2*time.Second) {
			t.Fatalf("fill=%v: tick %+v %v after %v", fill, rep, err, took)
		}
		if fill {
			r, err := s.DB.Query(ctx, `select count(*) from r_deal where _rid is null`)
			if err != nil || r.Rows[0][0].(int64) != 0 {
				t.Fatalf("the tick left deals without uid: %v %v", r, err)
			}
		}
		s.Close()
	}
}
