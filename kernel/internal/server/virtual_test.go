package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0157: virtual models. testdata/virtual-models/server holds crm models: marketplace_stock read from the mock
// shop_mock connector (testdata/virtual-models/connectors), a stored stock_count that links to it, and outlet_stock,
// summed from stock_count by a read-only statement. The vendor is a fake transport.

const shopKey = "shop_test.kunci-rahasia-0157"

// shopProducts are the vendor's five products; SKU-3 has no stock, SKU-5 belongs to OUT-02, and SKU-2's description
// says "kopi" though its title does not (a vendor search the kernel must not second-guess).
var shopProducts = []map[string]any{
	{"sku": "SKU-1", "title": "Kopi susu botol", "status": "aktif", "stock": map[string]any{"available": 12}, "price": 25000, "location": "OUT-01", "updated_at": "2026-12-15T08:00:00Z"},
	{"sku": "SKU-2", "title": "Gula aren cair", "description": "untuk kopi", "status": "aktif", "stock": map[string]any{"available": 4}, "price": "18000", "location": "OUT-01", "updated_at": "2026-12-14T08:00:00Z"},
	{"sku": "SKU-3", "title": "Kopi bubuk 250 g", "status": "arsip", "stock": map[string]any{"available": 0}, "price": 65000, "location": "OUT-01", "updated_at": "2026-12-01"},
	{"sku": "SKU-4", "title": "Teh melati", "status": "aktif", "stock": map[string]any{"available": 30}, "price": 12500.5, "location": "OUT-01"},
	{"sku": "SKU-5", "title": "Kopi tubruk", "status": "aktif", "stock": map[string]any{"available": 7}, "price": 15000, "location": "OUT-02"},
}

type shopVendor struct {
	mu     sync.Mutex
	reqs   []*http.Request
	status int // when not 0, every answer has this status
}

func (*shopVendor) EgressExempt() {}

func (v *shopVendor) RoundTrip(r *http.Request) (*http.Response, error) {
	v.mu.Lock()
	v.reqs = append(v.reqs, r)
	status := v.status
	v.mu.Unlock()
	answer := func(code int, body any) (*http.Response, error) {
		b, _ := json.Marshal(body)
		return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(b))), Request: r}, nil
	}
	if status != 0 {
		return answer(status, map[string]any{"message": "gudang sedang sibuk"})
	}
	if sku, ok := strings.CutPrefix(r.URL.Path, "/v1/products/"); ok {
		for _, p := range shopProducts {
			if p["sku"] == sku {
				return answer(200, map[string]any{"data": p})
			}
		}
		return answer(404, map[string]any{"message": "not found"})
	}
	q := r.URL.Query()
	var rows []map[string]any
	for _, p := range shopProducts {
		if s := q.Get("search"); s != "" && !strings.Contains(strings.ToLower(p["title"].(string)+" "+sv0157(p["description"])), s) {
			continue
		}
		rows = append(rows, p) // status is not honoured: the kernel applies the filter again
	}
	page, _ := strconv.Atoi(q.Get("page"))
	size, _ := strconv.Atoi(q.Get("per_page"))
	if page < 1 || size < 1 {
		page, size = 1, 100
	}
	from, to := min((page-1)*size, len(rows)), min(page*size, len(rows))
	return answer(200, map[string]any{"data": map[string]any{"items": rows[from:to], "total": len(rows)}})
}

func sv0157(v any) string {
	s, _ := v.(string)
	return s
}

func (v *shopVendor) take() []*http.Request {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := v.reqs
	v.reqs = nil
	return out
}

func virtualEnv(t *testing.T) (*env, *shopVendor) {
	t.Helper()
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	e := newEnvCfg(t, false, func(dir string) (string, string) {
		for _, p := range []string{testdb.Catalogue("apps"), testdb.Catalogue("fixtures"), testdb.Catalogue("sites"), testdb.Sibling(t, "rangka-connectors")} {
			if out, err := exec.Command("cp", "-r", p, filepath.Join(dir, filepath.Base(p))).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		}
		apps, site := filepath.Join(dir, "apps"), filepath.Join(dir, "sites", "kopi-senja")
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, []byte(strings.Replace(string(b), "secrets: {driver: env}", "secrets: {driver: db}", 1)), 0o644)
		fx := filepath.Join("..", "..", "testdata", "virtual-models")
		for _, kind := range []string{"models", "roles"} {
			files, _ := filepath.Glob(filepath.Join(fx, "server", "crm", kind, "*.rk"))
			for _, f := range files {
				if out, err := exec.Command("cp", f, filepath.Join(apps, "crm", kind)).CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, out)
				}
			}
		}
		if out, err := exec.Command("cp", "-r", filepath.Join(fx, "connectors", "shop_mock"), filepath.Join(dir, "rangka-connectors", "shop_mock")).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return apps, site
	}, nil)
	v := &shopVendor{}
	e.s.Connectors.HTTP = &http.Client{Transport: v, Timeout: 10 * time.Second}
	e.login()
	e.must(204, "PUT", "/api/v1/connectors/shop_mock/auth/api_key", map[string]any{"value": shopKey})
	return e, v
}

// member makes a signed-in member with role, limited to outlets when given.
func (e *env) member(email, role, record string, outlets ...string) *env {
	e.t.Helper()
	ctx := context.Background()
	uid, err := auth.EnsureUser(ctx, e.s.DB, email, role, "rahasia-123", "kopi-senja", role, record)
	if err != nil {
		e.t.Fatal(err)
	}
	if len(outlets) > 0 {
		if err := auth.SetOutlets(ctx, e.s.DB, "kopi-senja", uid, outlets); err != nil {
			e.t.Fatal(err)
		}
	}
	return e.userEnv(email, "rahasia-123")
}

func rowNames(rows any) []string {
	var out []string
	for _, r := range rows.([]any) {
		out = append(out, r.(map[string]any)["name"].(string))
	}
	return out
}

// The list reads the vendor's pages (two products a page, until a short page), maps the fields and converts their
// types; a second list within the cache asks the vendor nothing; a mapped q is the vendor's search (SKU-2 matches
// by its description, which the model does not show); a pinned filter value is passed on and the whole filter applied
// again; sort and paging happen in the kernel; a record comes from the get action; 404 for one the vendor does not have.
func TestVirtualConnectorList(t *testing.T) {
	e, v := virtualEnv(t)
	r := e.must(200, "GET", "/api/v1/r/marketplace_stock", nil).JSON
	if r["total"] != float64(5) || strings.Join(rowNames(r["data"]), ",") != "SKU-1,SKU-2,SKU-3,SKU-4,SKU-5" {
		t.Fatalf("list: %v", r)
	}
	row := r["data"].([]any)[0].(map[string]any)
	if row["title"] != "Kopi susu botol" || row["stock"] != float64(12) || row["price"] != float64(25000) || row["status"] != "aktif" ||
		row["outlet"] != "OUT-01" || row["updated"] != "2026-12-15" || row["sku"] != "SKU-1" {
		t.Fatalf("mapped row: %v", row)
	}
	if p2 := r["data"].([]any)[1].(map[string]any); p2["price"] != float64(18000) { // "18000" reads as a number
		t.Fatalf("SKU-2 price: %v", p2)
	}
	if p4 := r["data"].([]any)[3].(map[string]any); p4["price"] != nil || p4["updated"] != nil { // 12500.5 is no rupiah
		t.Fatalf("SKU-4 price and date: %v", p4)
	}
	reqs := v.take()
	if len(reqs) != 3 {
		t.Fatalf("pages asked: %d", len(reqs))
	}
	for i, q := range reqs {
		if q.URL.Query().Get("page") != strconv.Itoa(i+1) || q.URL.Query().Get("per_page") != "2" || q.URL.Query().Get("channel") != "shopee" ||
			q.Header.Get("Authorization") != "Bearer "+shopKey {
			t.Fatalf("page %d: %s %v", i+1, q.URL, q.Header)
		}
	}
	// within the cache: nothing is asked again
	e.must(200, "GET", "/api/v1/r/marketplace_stock?limit=2", nil)
	if n := len(v.take()); n != 0 {
		t.Fatalf("cached list asked the vendor %d times", n)
	}
	// q goes to the vendor and is not matched again
	r = e.must(200, "GET", "/api/v1/r/marketplace_stock?q=kopi", nil).JSON
	if got := strings.Join(rowNames(r["data"]), ","); got != "SKU-1,SKU-2,SKU-3,SKU-5" {
		t.Fatalf("q=kopi: %s", got)
	}
	if reqs := v.take(); len(reqs) == 0 || reqs[0].URL.Query().Get("search") != "kopi" {
		t.Fatalf("search not sent: %v", reqs)
	}
	// a pinned value is passed on; the vendor ignores it, the kernel filters
	r = e.must(200, "GET", "/api/v1/r/marketplace_stock?filter="+urlq("status == 'arsip'"), nil).JSON
	if got := strings.Join(rowNames(r["data"]), ","); got != "SKU-3" || r["total"] != float64(1) {
		t.Fatalf("filter: %s %v", got, r["total"])
	}
	if reqs := v.take(); len(reqs) == 0 || reqs[0].URL.Query().Get("status") != "arsip" {
		t.Fatalf("status not sent: %v", reqs)
	}
	// sort and paging in the kernel
	r = e.must(200, "GET", "/api/v1/r/marketplace_stock?sort=-stock&limit=2&offset=1", nil).JSON
	if got := strings.Join(rowNames(r["data"]), ","); got != "SKU-1,SKU-5" || r["total"] != float64(5) {
		t.Fatalf("sorted page: %s %v", got, r["total"])
	}
	// one record through get_product
	rec := e.must(200, "GET", "/api/v1/r/marketplace_stock/SKU-4", nil).JSON
	if rec["title"] != "Teh melati" || rec["stock"] != float64(30) || rec["name"] != "SKU-4" {
		t.Fatalf("record: %v", rec)
	}
	if reqs := v.take(); len(reqs) != 1 || reqs[0].URL.Path != "/v1/products/SKU-4" {
		t.Fatalf("get: %v", reqs)
	}
	if r := e.do("GET", "/api/v1/r/marketplace_stock/SKU-404", nil); r.Status != 404 {
		t.Fatalf("missing record: %d %s", r.Status, r.Body)
	}
	// aggregate, pivot and export read the same rows
	if a := e.must(200, "GET", "/api/v1/aggregate/marketplace_stock?fn=sum:stock", nil).JSON; get(a, "values", "sum:stock") != float64(53) || a["count"] != float64(5) {
		t.Fatalf("aggregate: %v", a)
	}
	if x := e.must(200, "GET", "/api/v1/export/r/marketplace_stock?format=csv", nil); !strings.Contains(string(x.Body), "Teh melati") {
		t.Fatalf("export: %s", x.Body)
	}
	// the cache expires
	v.take()
	now := e.s.Engine.Now
	e.s.Engine.Now = func() time.Time { return now().Add(31 * time.Second) }
	e.must(200, "GET", "/api/v1/r/marketplace_stock", nil)
	if n := len(v.take()); n != 3 {
		t.Fatalf("after the cache: %d calls", n)
	}
	// connector.call audited, the key never
	if n := e.scalar("select count(*) from rk_audit where kind = 'connector.call' and actor = 'connector:shop_mock'"); n.(int64) < 5 {
		t.Fatalf("connector.call audited %v times", n)
	}
	if n := e.scalar("select count(*) from rk_audit where coalesce(data::text, '') like '%' || $1 || '%'", shopKey); n != int64(0) {
		t.Fatalf("%v audit rows hold the key", n)
	}
}

// Grants with if:, row scope and failures (contract 0157 §2, §3): an outlet's member sees that outlet's products only,
// an auditor whose grant reads stock > 0 neither lists nor opens SKU-3; a vendor that fails is 502
// virtual_source_failed with the vendor's message.
func TestVirtualConnectorGate(t *testing.T) {
	e, v := virtualEnv(t)
	g := e.member("gudang@kopisenja.id", "gudang", "USR-010", "OUT-02")
	if r := g.must(200, "GET", "/api/v1/r/marketplace_stock", nil).JSON; strings.Join(rowNames(r["data"]), ",") != "SKU-5" || r["total"] != float64(1) {
		t.Fatalf("row scope list: %v", r)
	}
	if r := g.do("GET", "/api/v1/r/marketplace_stock/SKU-1", nil); r.Status != 403 {
		t.Fatalf("row scope record: %d %s", r.Status, r.Body)
	}
	au := e.member("auditor@kopisenja.id", "auditor", "USR-011")
	if r := au.must(200, "GET", "/api/v1/r/marketplace_stock", nil).JSON; strings.Contains(strings.Join(rowNames(r["data"]), ","), "SKU-3") || r["total"] != float64(4) {
		t.Fatalf("if: list: %v", r)
	}
	if r := au.do("GET", "/api/v1/r/marketplace_stock/SKU-3", nil); r.Status != 403 {
		t.Fatalf("if: record: %d %s", r.Status, r.Body)
	}
	au.must(200, "GET", "/api/v1/r/marketplace_stock/SKU-1", nil)
	// a failing vendor
	e.s.Engine.ResetVirtualCache()
	v.take()
	v.mu.Lock()
	v.status = 500
	v.mu.Unlock()
	r := e.do("GET", "/api/v1/r/marketplace_stock", nil)
	if r.Status != 502 || get(r.JSON, "error", "code") != "virtual_source_failed" || !strings.Contains(sv0157(get(r.JSON, "error", "message")), "Toko uji") {
		t.Fatalf("failing vendor: %d %s", r.Status, r.Body)
	}
	if n := len(v.take()); n != 1 {
		t.Fatalf("a failed call is not retried: %d", n)
	}
}

// Read-only (contract 0157 §5): every write answers virtual_read_only, every route kept per record virtual_unsupported,
// over REST, MCP and the engine; GET /meta serves the source but not its mapping; a stored model links to a virtual
// record as a plain value; there is no table, and a backup holds none.
func TestVirtualReadOnly(t *testing.T) {
	e, _ := virtualEnv(t)
	for _, c := range []struct{ method, path string }{
		{"POST", "/api/v1/r/marketplace_stock"}, {"PUT", "/api/v1/r/marketplace_stock"}, {"PATCH", "/api/v1/r/marketplace_stock/SKU-1"},
		{"DELETE", "/api/v1/r/marketplace_stock/SKU-1"}, {"POST", "/api/v1/r/marketplace_stock/SKU-1/submit"}, {"POST", "/api/v1/r/marketplace_stock/submit"},
		{"POST", "/api/v1/r/marketplace_stock/SKU-1/actions/x"}, {"POST", "/api/v1/r/marketplace_stock/SKU-1/comments"},
		{"PUT", "/api/v1/r/marketplace_stock/SKU-1/tags"}, {"PUT", "/api/v1/r/marketplace_stock/SKU-1/follow"},
		{"POST", "/api/v1/r/marketplace_stock/SKU-1/attachments"}, {"POST", "/api/v1/compute/marketplace_stock"},
	} {
		r := e.do(c.method, c.path, map[string]any{"title": "x", "body": "x"})
		if r.Status != 409 || get(r.JSON, "error", "code") != "virtual_read_only" {
			t.Errorf("%s %s: %d %s", c.method, c.path, r.Status, r.Body)
		}
	}
	for _, p := range []string{"comments", "timeline", "versions", "attachments", "links", "print", "assignments", "tags", "shares", "follow", "reminders", "repeat"} {
		r := e.do("GET", "/api/v1/r/marketplace_stock/SKU-1/"+p, nil)
		if r.Status != 409 || get(r.JSON, "error", "code") != "virtual_unsupported" {
			t.Errorf("GET %s: %d %s", p, r.Status, r.Body)
		}
	}
	if r := e.do("POST", "/api/v1/bulk-edits", map[string]any{"model": "marketplace_stock", "field": "title", "value": "x", "names": []any{"SKU-1"}}); r.Status != 409 ||
		get(r.JSON, "error", "code") != "virtual_read_only" {
		t.Errorf("bulk edit: %d %s", r.Status, r.Body)
	}
	// MCP: writes and per-record tools refused, reads answered
	for _, tool := range []string{"rangka_comment_add", "rangka_tags_set", "rangka_record_timeline"} {
		res := rpc(e, 7, "tools/call", map[string]any{"name": tool, "arguments": map[string]any{"model": "marketplace_stock", "name": "SKU-1", "body": "x", "tags": []any{"a"}}})
		if res["isError"] != true || !strings.HasPrefix(sv0157(get(res, "structuredContent", "error", "code")), "virtual_") {
			t.Errorf("%s: %v", tool, res)
		}
	}
	if q := call(e, "rangka_query", map[string]any{"model": "marketplace_stock", "filter": "stock > 10"}); q["total"] != float64(2) {
		t.Errorf("rangka_query: %v", q)
	}
	if g := call(e, "rangka_get_record", map[string]any{"model": "marketplace_stock", "name": "SKU-5"}); g["title"] != "Kopi tubruk" {
		t.Errorf("rangka_get_record: %v", g)
	}
	// the engine: an import or a flow's create goes through the same refusal
	_, err := e.s.Engine.CreateMany(context.Background(), engine.Actor{Org: "kopi-senja", ID: "system", System: true, Roles: []string{"system"}}, "marketplace_stock",
		[]map[string]any{{"sku": "X"}}, engine.ManyOpts{})
	if se, ok := err.(*engine.StatusError); !ok || se.Code != "virtual_read_only" {
		t.Errorf("CreateMany: %v", err)
	}
	// meta
	m := get(e.must(200, "GET", "/api/v1/meta", nil).JSON, "models", "marketplace_stock").(map[string]any)
	vm := m["virtual"].(map[string]any)
	if vm["source"] != "connector" || vm["connector"] != "shop_mock" || vm["connector_label"] != "Toko uji" || vm["list"] != nil {
		t.Errorf("meta virtual: %v", vm)
	}
	can := m["can"].(map[string]any)
	if can["read"] != true || can["create"] != false || can["write"] != false || can["delete"] != false || can["import"] != false || can["print"] != false {
		t.Errorf("meta can: %v", can)
	}
	if q := get(e.must(200, "GET", "/api/v1/meta", nil).JSON, "models", "outlet_stock", "virtual").(map[string]any); q["source"] != "query" || q["query"] != nil {
		t.Errorf("meta query source: %v", q)
	}
	// a link into a virtual model is a plain value
	c := e.must(201, "POST", "/api/v1/r/stock_count", map[string]any{"item": "Kopi", "outlet": "OUT-01", "qty": 3, "sku": "SKU-NOPE"}).JSON
	if c["sku"] != "SKU-NOPE" {
		t.Errorf("plain link: %v", c)
	}
	if r := e.must(200, "GET", "/api/v1/r/stock_count?q=kopi", nil).JSON; r["total"] != float64(1) {
		t.Errorf("list with a link into a virtual model: %v", r)
	}
	// no table, none backed up
	if v := e.scalar("select to_regclass('r_marketplace_stock') is null and to_regclass('r_outlet_stock') is null and to_regclass('r_stock_count') is not null"); v != true {
		t.Errorf("tables: %v", v)
	}
	sums, err := backup.Sums(context.Background(), e.s.DB, "kopi-senja")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, s := range sums {
		seen[s.Name] = true
	}
	if seen["r_marketplace_stock"] || seen["r_outlet_stock"] || !seen["r_stock_count"] {
		t.Errorf("backup tables: %v", seen)
	}
}

// A query source (contract 0157 §4): the statement's rows as records, summed under the caller's row scope; :today
// bound by the kernel; a caller whose grant on a listed model has if: is refused (virtual_denied).
func TestVirtualQuerySource(t *testing.T) {
	e, _ := virtualEnv(t)
	for _, c := range []map[string]any{{"item": "A", "outlet": "OUT-01", "qty": 5}, {"item": "B", "outlet": "OUT-01", "qty": 3}, {"item": "C", "outlet": "OUT-02", "qty": 7}} {
		e.must(201, "POST", "/api/v1/r/stock_count", c)
	}
	r := e.must(200, "GET", "/api/v1/r/outlet_stock?sort=name", nil).JSON
	rows := r["data"].([]any)
	if r["total"] != float64(2) || get(rows[0], "name") != "OUT-01" || get(rows[0], "qty") != float64(8) || get(rows[0], "lines") != float64(2) ||
		get(rows[1], "qty") != float64(7) || get(rows[0], "as_of") != e.s.Engine.Today() {
		t.Fatalf("owner: %v", r)
	}
	if rec := e.must(200, "GET", "/api/v1/r/outlet_stock/OUT-02", nil).JSON; rec["qty"] != float64(7) {
		t.Fatalf("record: %v", rec)
	}
	g := e.member("gudang@kopisenja.id", "gudang", "USR-010", "OUT-02")
	if r := g.must(200, "GET", "/api/v1/r/outlet_stock", nil).JSON; r["total"] != float64(1) || get(r, "data", 0, "name") != "OUT-02" {
		t.Fatalf("row scope: %v", r)
	}
	au := e.member("auditor@kopisenja.id", "auditor", "USR-011")
	if r := au.do("GET", "/api/v1/r/outlet_stock", nil); r.Status != 403 || get(r.JSON, "error", "code") != "virtual_denied" {
		t.Fatalf("conditional grant: %d %s", r.Status, r.Body)
	}
}
