package server

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/api"
	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Saved views (contract 0102).

// crewOutletModel has a field hidden from outlet staff (pay) and an outlet, so row scope applies to it.
const crewOutletModel = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json\n" +
	"name: crew\nnaming: CRW-{####}\nlabel: {id: Kru}\ntitle_field: crew_name\nfields:\n" +
	"  - {name: crew_name, type: data, label: {id: Nama}, in_list: true}\n" +
	"  - {name: outlet, type: link, to: outlet, label: {id: Outlet}}\n" +
	"  - {name: shift, type: select, label: {id: Shift}, options: [{value: pagi, label: {id: Pagi}}, {value: malam, label: {id: Malam}}]}\n" +
	"  - {name: pay, type: currency, label: {id: Upah}, in_list: true, hidden_for: [outlet_staff]}\n" +
	"  - {name: bonus, type: currency, label: {id: Bonus}, hidden_for: [head_office]}\n" +
	"permissions:\n  - {role: outlet_staff, read: true, export: true}\n  - {role: head_office, read: true}\n"

const headOfficeRole = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/role.json\n" +
	"name: head_office\nlabel: {id: Kantor pusat}\n"

type viewsWorld struct {
	owner, staff1, staff2, rep, office *env
}

// viewsEnv: the owner, outlet staff at OUT-01 and at OUT-02, a sales rep and head office; crew members at both outlets.
func viewsEnv(t *testing.T) *viewsWorld {
	t.Helper()
	return viewsEnvWith(t)
}

// viewsEnvWith is viewsEnv with more changes to the site (scheduled delivery adds its mail server, contract 0121).
func viewsEnvWith(t *testing.T, more ...func(apps, site string)) *viewsWorld {
	t.Helper()
	owner, staff1 := scopedEnv(t, []string{"OUT-01"}, append([]func(apps, site string){func(apps, site string) {
		for p, c := range map[string]string{
			filepath.Join(apps, "crm", "models", "crew.rk"):        crewOutletModel,
			filepath.Join(apps, "core", "roles", "head_office.rk"): headOfficeRole,
		} {
			if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}}, more...)...)
	ctx := context.Background()
	add := func(email, role string, outlets []string) *env {
		id, err := auth.EnsureUser(ctx, owner.s.DB, email, "Anggota", "rangka-demo", "kopi-senja", role, "")
		if err != nil {
			t.Fatal(err)
		}
		if outlets != nil {
			if err := auth.SetOutlets(ctx, owner.s.DB, "kopi-senja", id, outlets); err != nil {
				t.Fatal(err)
			}
		}
		return loginAs(owner, email, "rangka-demo")
	}
	w := &viewsWorld{owner: owner, staff1: staff1}
	w.staff2 = add("staff2@example.test", "outlet_staff", []string{"OUT-02"})
	w.rep = add("rep2@example.test", "sales_rep", nil)
	w.office = add("office@example.test", "head_office", nil)
	for _, c := range []map[string]any{
		{"crew_name": "Ani", "outlet": "OUT-01", "shift": "pagi", "pay": 3000000},
		{"crew_name": "Budi", "outlet": "OUT-01", "shift": "malam", "pay": 12000000},
		{"crew_name": "Citra", "outlet": "OUT-02", "shift": "pagi", "pay": 15000000},
		{"crew_name": "Dodi", "outlet": "OUT-02", "shift": "malam", "pay": 2500000},
	} {
		owner.must(201, "POST", "/api/v1/r/crew", c)
	}
	return w
}

func viewsOf(e *env, model string) []any {
	e.t.Helper()
	return rowsOf(e.must(200, "GET", "/api/v1/views/"+model, nil))
}

func viewIDs(e *env, model string) string {
	var ids []string
	for _, v := range viewsOf(e, model) {
		ids = append(ids, get(v, "name").(string))
	}
	return strings.Join(ids, ",")
}

func crewNames(r *resp) string {
	var out []string
	for _, x := range rowsOf(r) {
		out = append(out, get(x, "crew_name").(string))
	}
	return strings.Join(out, ",")
}

func TestViewsPersonalCRUD(t *testing.T) {
	w := viewsEnv(t)
	v := w.staff1.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": "Shift pagi", "view_type": "report",
		"filter_rows": []any{map[string]any{"field": "shift", "op": "in", "value": []any{"pagi"}}}, "columns": []any{"crew_name", "shift"}, "sort": "crew_name", "page_size": 10}).JSON
	id := v["id"].(string)
	if !strings.HasPrefix(id, "vw_") || v["mine"] != true || v["can_edit"] != true || v["usable"] != true || v["owner"] != "staff@example.test" {
		t.Fatalf("created: %v", v)
	}
	// personal: nobody else sees it, the owner of the business included
	if got := viewIDs(w.staff1, "crew"); got != "Shift pagi" {
		t.Fatalf("staff1 views: %s", got)
	}
	for _, o := range []*env{w.owner, w.staff2} {
		if got := viewIDs(o, "crew"); got != "" {
			t.Fatalf("someone else sees a personal view: %s", got)
		}
		o.must(404, "GET", "/api/v1/views/crew/"+id, nil)
		if r := o.do("PATCH", "/api/v1/views/crew/"+id, map[string]any{"name": "x"}); r.Status != 404 || get(r.JSON, "error", "code") != "view_not_found" {
			t.Fatalf("patch by another: %d %s", r.Status, r.Body)
		}
		o.must(404, "DELETE", "/api/v1/views/crew/"+id, nil)
		o.must(404, "GET", "/api/v1/r/crew?view="+id, nil)
	}
	// applying it: the rows of the view, its sort and page size
	if got := crewNames(w.staff1.must(200, "GET", "/api/v1/r/crew?view="+id, nil)); got != "Ani" {
		t.Fatalf("applied: %s", got)
	}
	// a request filter narrows the view, never widens it
	if got := crewNames(w.staff1.must(200, "GET", "/api/v1/r/crew?view="+id+"&filter="+url.QueryEscape("shift == 'malam'"), nil)); got != "" {
		t.Fatalf("request filter widened the view: %s", got)
	}
	// rename, a name taken (letter case ignored), delete
	w.staff1.must(200, "PATCH", "/api/v1/views/crew/"+id, map[string]any{"name": "Pagi saja"})
	w.staff1.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": "Lain"})
	if r := w.staff1.do("POST", "/api/v1/views/crew", map[string]any{"name": "pagi SAJA"}); r.Status != 409 || get(r.JSON, "error", "code") != "view_name_taken" {
		t.Fatalf("duplicate name: %d %s", r.Status, r.Body)
	}
	// another person may use the same name
	w.staff2.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": "Pagi saja"})
	if r := w.staff1.do("POST", "/api/v1/views/crew", map[string]any{"name": "x", "colour": "red"}); r.Status != 400 {
		t.Fatalf("unknown key: %d %s", r.Status, r.Body)
	}
	w.staff1.must(204, "DELETE", "/api/v1/views/crew/"+id, nil)
	if got := viewIDs(w.staff1, "crew"); got != "Lain" {
		t.Fatalf("after delete: %s", got)
	}
	// a model the caller may not read has no views for them
	assertDenied(t, w.rep.do("GET", "/api/v1/views/crew", nil), "crew", "read")
	assertDenied(t, w.rep.do("POST", "/api/v1/views/crew", map[string]any{"name": "x"}), "crew", "read")
}

func TestViewsSharedAndRoleDefaults(t *testing.T) {
	w := viewsEnv(t)
	// only a view manager shares
	if r := w.staff1.do("POST", "/api/v1/views/crew", map[string]any{"name": "Tim", "shared_with": []any{"outlet_staff"}}); r.Status != 403 || get(r.JSON, "error", "code") != "view_share_forbidden" {
		t.Fatalf("staff shared: %d %s", r.Status, r.Body)
	}
	if r := w.owner.do("POST", "/api/v1/views/crew", map[string]any{"name": "Tim", "shared_with": []any{"kasir_hantu"}}); r.Status != 422 || !strings.Contains(string(r.Body), "unknown_role") {
		t.Fatalf("unknown role: %d %s", r.Status, r.Body)
	}
	team := w.owner.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": "Shift malam", "shared_with": []any{"outlet_staff"},
		"filter_rows": []any{map[string]any{"field": "shift", "op": "eq", "value": "malam"}}}).JSON
	tid := team["id"].(string)
	// seen by the role, not by others
	for _, s := range []*env{w.staff1, w.staff2} {
		vs := viewsOf(s, "crew")
		if len(vs) != 1 || get(vs[0], "id") != tid || get(vs[0], "mine") != false || get(vs[0], "can_edit") != false {
			t.Fatalf("staff views: %v", vs)
		}
	}
	// head office (a view manager) sees every shared view of a model it reads, a rep cannot read crew at all
	if got := viewIDs(w.office, "crew"); got != "Shift malam" {
		t.Fatalf("head office: %s", got)
	}
	// a view shared with a role a person does not have stays hidden from them
	inv := w.owner.must(201, "POST", "/api/v1/views/sales_invoice", map[string]any{"name": "Untuk sales", "shared_with": []any{"sales_rep"}}).JSON
	if got := viewIDs(w.staff1, "sales_invoice"); got != "" {
		t.Fatalf("staff sees a view shared with sales_rep: %s", got)
	}
	if got := viewIDs(w.rep, "sales_invoice"); got != "Untuk sales" {
		t.Fatalf("rep: %s", got)
	}
	everyone := w.office.must(201, "POST", "/api/v1/views/sales_invoice", map[string]any{"name": "Semua", "shared_with": []any{"*", "sales_rep"}}).JSON
	if get(everyone, "shared_with", 0) != "*" || len(everyone["shared_with"].([]any)) != 1 {
		t.Fatalf("everyone: %v", everyone)
	}
	if got := viewIDs(w.staff2, "sales_invoice"); got != "Semua" {
		t.Fatalf("staff2 sees: %s", got)
	}
	// viewers cannot change a shared view; a view manager can, even one made by the owner
	if r := w.staff1.do("PATCH", "/api/v1/views/crew/"+tid, map[string]any{"name": "x"}); r.Status != 403 || get(r.JSON, "error", "code") != "view_forbidden" {
		t.Fatalf("staff edits shared: %d %s", r.Status, r.Body)
	}
	w.staff1.must(403, "DELETE", "/api/v1/views/crew/"+tid, nil)
	w.office.must(200, "PATCH", "/api/v1/views/sales_invoice/"+get(inv, "id").(string), map[string]any{"name": "Untuk tim sales"})

	// role defaults: a view manager only, a role the view is shared with
	w.staff1.must(403, "PUT", "/api/v1/views/crew/defaults/outlet_staff", map[string]any{"view": tid})
	if r := w.owner.do("PUT", "/api/v1/views/crew/defaults/sales_rep", map[string]any{"view": tid}); r.Status != 422 || !strings.Contains(string(r.Body), "not_shared_with_role") {
		t.Fatalf("default for a role not shared: %d %s", r.Status, r.Body)
	}
	w.owner.must(200, "PUT", "/api/v1/views/crew/defaults/outlet_staff", map[string]any{"view": tid})
	l := w.staff1.must(200, "GET", "/api/v1/views/crew", nil).JSON
	if l["default"] != tid || get(l, "data", 0, "default_for", 0) != "outlet_staff" || l["can_share"] != false {
		t.Fatalf("staff default: %v", l)
	}
	if d := w.owner.must(200, "GET", "/api/v1/views/crew", nil).JSON; d["default"] != nil || d["can_share"] != true {
		t.Fatalf("owner has no default of their own: %v", d)
	}
	// unsharing drops the default; the view becomes the unsharer's personal view
	un := w.office.must(200, "PATCH", "/api/v1/views/crew/"+tid, map[string]any{"shared_with": []any{}}).JSON
	if un["owner"] != "office@example.test" || un["mine"] != true || len(un["default_for"].([]any)) != 0 {
		t.Fatalf("unshared: %v", un)
	}
	if l := w.staff1.must(200, "GET", "/api/v1/views/crew", nil).JSON; l["default"] != nil || len(rowsOf(&resp{JSON: l})) != 0 {
		t.Fatalf("after unshare: %v", l)
	}
	// deleting a view drops its defaults
	again := w.owner.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": "Lagi", "shared_with": []any{"*"}}).JSON
	w.owner.must(200, "PUT", "/api/v1/views/crew/defaults/outlet_staff", map[string]any{"view": again["id"]})
	w.owner.must(204, "DELETE", "/api/v1/views/crew/"+again["id"].(string), nil)
	var n int64
	res, err := w.owner.s.DB.Query(pg.WithOrg(context.Background(), "kopi-senja"), "select count(*) from rk_view_defaults")
	if err != nil {
		t.Fatal(err)
	}
	n = res.Rows[0][0].(int64)
	if n != 0 {
		t.Fatalf("defaults left after delete: %d", n)
	}
	w.owner.must(204, "DELETE", "/api/v1/views/crew/defaults/outlet_staff", nil)
	// shared changes are audited, personal ones are not
	audit := w.owner.must(200, "GET", "/api/v1/system/audit?limit=200", nil)
	kinds := map[string]int{}
	for _, a := range rowsOf(audit) {
		kinds[get(a, "kind").(string)]++
	}
	if kinds["view.shared"] < 3 || kinds["view.default_set"] != 2 || kinds["view.deleted"] != 1 || kinds["view.updated"] < 1 {
		t.Fatalf("audit kinds: %v", kinds)
	}
}

// A shared view respects each viewer's row scope (acceptance of #368): the same view at two outlets.
func TestViewsRowScopePerViewer(t *testing.T) {
	w := viewsEnv(t)
	v := w.owner.must(201, "POST", "/api/v1/views/sales_invoice", map[string]any{"name": "Semua faktur", "shared_with": []any{"outlet_staff"},
		"filter": "grand_total >= 0", "sort": "-grand_total"}).JSON
	id := v["id"].(string)
	all := w.owner.must(200, "GET", "/api/v1/r/sales_invoice?limit=500&view="+id, nil)
	per := map[string]int{}
	for _, r := range rowsOf(all) {
		per[get(r, "outlet").(string)]++
	}
	if per["OUT-01"] == 0 || per["OUT-02"] == 0 {
		t.Fatalf("fixtures need invoices of both outlets: %v", per)
	}
	for _, c := range []struct {
		e      *env
		outlet string
	}{{w.staff1, "OUT-01"}, {w.staff2, "OUT-02"}} {
		l := c.e.must(200, "GET", "/api/v1/r/sales_invoice?limit=500&view="+id, nil)
		for _, r := range rowsOf(l) {
			if get(r, "outlet") != c.outlet {
				t.Fatalf("%s sees %v of %v through the shared view", c.outlet, get(r, "name"), get(r, "outlet"))
			}
		}
		if l.JSON["total"] != float64(per[c.outlet]) {
			t.Fatalf("%s: total %v, want %d", c.outlet, l.JSON["total"], per[c.outlet])
		}
		// the aggregate and the export of the view are scoped the same way
		if agg := c.e.must(200, "GET", "/api/v1/aggregate/sales_invoice?view="+id, nil).JSON; agg["count"] != float64(per[c.outlet]) {
			t.Fatalf("%s aggregate: %v", c.outlet, agg)
		}
	}
	// crew: same view, each outlet's own people
	cv := w.owner.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": "Pagi", "shared_with": []any{"outlet_staff"}, "filter": "shift == 'pagi'", "sort": "crew_name"}).JSON
	for _, c := range []struct {
		e    *env
		want string
	}{{w.owner, "Ani,Citra"}, {w.staff1, "Ani"}, {w.staff2, "Citra"}} {
		if got := crewNames(c.e.must(200, "GET", "/api/v1/r/crew?view="+cv["id"].(string), nil)); got != c.want {
			t.Fatalf("crew view: %s, want %s", got, c.want)
		}
	}
}

// Columns, sort and group on a field the viewer cannot see are dropped for them; a filter on one is refused, so a
// shared view is never an oracle for the hidden value (contract 0102 §4.2).
func TestViewsHiddenFields(t *testing.T) {
	w := viewsEnv(t)
	cols := w.owner.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": "Dengan upah", "shared_with": []any{"outlet_staff"},
		"columns": []any{"crew_name", "pay", "shift"}, "sort": "-pay"}).JSON
	vs := viewsOf(w.staff1, "crew")
	if len(vs) != 1 || fmt.Sprint(get(vs[0], "columns")) != "[crew_name shift]" || get(vs[0], "sort") != "" || get(vs[0], "usable") != true {
		t.Fatalf("staff sees hidden columns: %v", vs)
	}
	if strings.Contains(string(w.staff1.must(200, "GET", "/api/v1/views/crew", nil).Body), "pay") {
		t.Fatal("the view list names the hidden field to the staff member")
	}
	// the owner still sees the whole view
	if got := fmt.Sprint(get(viewsOf(w.owner, "crew")[0], "columns")); got != "[crew_name pay shift]" {
		t.Fatalf("owner columns: %s", got)
	}
	// its export has no pay column for the staff member
	csv := string(w.staff1.must(200, "GET", "/api/v1/export/r/crew?view="+cols["id"].(string), nil).Body)
	if strings.Contains(csv, "Upah") || strings.Contains(csv, "12000000") || !strings.Contains(csv, "Shift") {
		t.Fatalf("export through the view: %s", csv)
	}

	// the oracle: "Upah > 10 jt" shared with staff
	oracle := w.owner.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": "Upah besar", "shared_with": []any{"outlet_staff"},
		"filter": "pay > 10000000"}).JSON
	if !strings.Contains(fmt.Sprint(oracle["warnings"]), "field_hidden_for_role") {
		t.Fatalf("sharing a filter on a field the role cannot see gives no warning: %v", oracle)
	}
	oid := oracle["id"].(string)
	if got := crewNames(w.owner.must(200, "GET", "/api/v1/r/crew?sort=crew_name&view="+oid, nil)); got != "Budi,Citra" {
		t.Fatalf("owner through the view: %s", got)
	}
	for _, s := range []*env{w.staff1, w.staff2} {
		var listed map[string]any
		for _, v := range viewsOf(s, "crew") {
			if get(v, "id") == oid {
				listed = v.(map[string]any)
			}
		}
		if listed == nil || listed["usable"] != false || listed["filter"] != "" || get(listed, "problems", 0, "code") != "field_unavailable" {
			t.Fatalf("staff listing of the oracle view: %v", listed)
		}
		for _, p := range []string{"/api/v1/r/crew?view=", "/api/v1/aggregate/crew?view=", "/api/v1/export/r/crew?view="} {
			r := s.do("GET", p+oid, nil)
			if r.Status != 409 || get(r.JSON, "error", "code") != "view_unusable" || strings.Contains(string(r.Body), "pay") || strings.Contains(string(r.Body), "Upah") {
				t.Fatalf("%s through the oracle view: %d %s", p, r.Status, r.Body)
			}
		}
	}
	// the same through a filter row, a link hop and a table loop
	w.owner.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": "Baris upah", "shared_with": []any{"outlet_staff"},
		"filter_rows": []any{map[string]any{"field": "pay", "op": "gt", "value": 10000000}}})
	for _, v := range viewsOf(w.staff1, "crew") {
		if get(v, "name") == "Baris upah" && (get(v, "usable") != false || len(get(v, "filter_rows").([]any)) != 0) {
			t.Fatalf("filter row on a hidden field: %v", v)
		}
	}
	// a creator cannot save a filter on what they cannot see; a hidden field and one that does not exist get the same
	// answer, which never names the field (review M-1, M-2)
	for _, c := range []struct{ hidden, unknown map[string]any }{
		{map[string]any{"name": "a", "filter": "pay > 1"}, map[string]any{"name": "a", "filter": "nosuch > 1"}},
		{map[string]any{"name": "b", "filter": "crew_name != '' && [pay].exists(x, x > 1)"}, map[string]any{"name": "b", "filter": "crew_name != '' && [nosuch].exists(x, x > 1)"}},
		{map[string]any{"name": "c", "filter_rows": []any{map[string]any{"field": "pay", "op": "gt", "value": 1}}}, map[string]any{"name": "c", "filter_rows": []any{map[string]any{"field": "nosuch", "op": "gt", "value": 1}}}},
		{map[string]any{"name": "d", "columns": []any{"pay"}}, map[string]any{"name": "d", "columns": []any{"nosuch"}}},
		{map[string]any{"name": "e", "sort": "-pay"}, map[string]any{"name": "e", "sort": "-nosuch"}},
	} {
		h, u := w.staff1.do("POST", "/api/v1/views/crew", c.hidden), w.staff1.do("POST", "/api/v1/views/crew", c.unknown)
		if h.Status != 422 || !strings.Contains(string(h.Body), "unknown_field") || strings.Contains(string(h.Body), "pay") || string(h.Body) != string(u.Body) {
			t.Fatalf("staff saved %v: %d %s\nunknown: %d %s", c.hidden, h.Status, h.Body, u.Status, u.Body)
		}
	}
}

// Saved filters go through the client filter path (contract 0102 §4.1): the view's CEL lands in ListOpts.Filter, the
// field the per-request evaluation budget (contract 0088) charges, and is bounded in size on save.
func TestViewsFilterBudgetAndLimits(t *testing.T) {
	w := viewsEnv(t)
	v := w.owner.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": "Pagi", "filter": "crew_name != ''",
		"filter_rows": []any{map[string]any{"field": "shift", "op": "in", "value": []any{"pagi", "it's"}}}}).JSON
	owner := api.Actor(&auth.Principal{User: &auth.User{Email: "ceo@saga.co.id", Org: "kopi-senja", Roles: []string{"owner"}}})
	opts, _, err := w.owner.s.Engine.ApplyView(pg.WithOrg(context.Background(), "kopi-senja"), owner, "crew", v["id"].(string), engine.ListOpts{Filter: "pay > 0"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := `((shift in ['pagi', 'it\'s']) && (crew_name != '')) && (pay > 0)`; opts.Filter != want {
		t.Fatalf("applied filter:\n%s\nwant\n%s", opts.Filter, want)
	}
	for _, c := range []struct {
		body map[string]any
		code string
	}{
		{map[string]any{"name": "x", "filter": strings.Repeat("a", engine.ViewMaxFilter+1)}, "too_long"},
		{map[string]any{"name": "x", "filter": "crew_name =="}, "bad_filter"},
		{map[string]any{"name": "x", "filter": "salary > 1"}, "unknown_field"},
		{map[string]any{"name": "x", "filter": "outlet.nope == 1"}, "unknown_field"},
		{map[string]any{"name": strings.Repeat("n", engine.ViewMaxName+1)}, "bad_value"},
		{map[string]any{"name": "  "}, "bad_value"},
		{map[string]any{"name": "x", "view_type": "pivot"}, "bad_value"},
		{map[string]any{"name": "x", "page_size": 500}, "bad_value"},
		{map[string]any{"name": "x", "columns": make([]any, engine.ViewMaxColumns+1)}, "too_many"},
		{map[string]any{"name": "x", "filter_rows": rowsN(engine.ViewMaxRows + 1)}, "too_many"},
		{map[string]any{"name": "x", "filter_rows": []any{map[string]any{"field": "shift", "op": "like", "value": "a"}}}, "bad_value"},
		{map[string]any{"name": "x", "filter_rows": []any{map[string]any{"field": "shift", "op": "in", "value": "pagi"}}}, "bad_value"},
		{map[string]any{"name": "x", "group_by": "crew_name"}, "unknown_field"},
		{map[string]any{"name": "x", "board": "outlet"}, "unknown_field"},
	} {
		r := w.owner.do("POST", "/api/v1/views/crew", c.body)
		if r.Status != 422 || !strings.Contains(string(r.Body), c.code) {
			t.Fatalf("%v: %d %s", c.body["name"], r.Status, truncate(string(r.Body), 300))
		}
	}
	// a link hop, a table loop and option() are followed and accepted when visible
	for i, f := range []string{"outlet.name != ''", "shift == 'pagi' || option('shift', 'label') != ''", "[1, 2].exists(x, x > 1)"} {
		w.owner.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": fmt.Sprintf("ok %d", i), "filter": f})
	}
	w.owner.must(201, "POST", "/api/v1/views/sales_invoice", map[string]any{"name": "Baris", "filter": "items.exists(i, i.qty > 1) && customer.name != ''"})
	if r := w.owner.do("POST", "/api/v1/views/sales_invoice", map[string]any{"name": "Baris salah", "filter": "items.exists(i, i.nope > 1)"}); r.Status != 422 || !strings.Contains(string(r.Body), "unknown_field") {
		t.Fatalf("a missing child field: %d %s", r.Status, r.Body)
	}

	// 50 views per person and model
	for i := 0; i < engine.ViewMaxPerOwner; i++ {
		w.staff1.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": fmt.Sprintf("v%02d", i)})
	}
	if r := w.staff1.do("POST", "/api/v1/views/crew", map[string]any{"name": "satu lagi"}); r.Status != 409 || get(r.JSON, "error", "code") != "view_limit" {
		t.Fatalf("over the limit: %d %s", r.Status, r.Body)
	}
	// another model, another person: their own allowance
	w.staff1.must(201, "POST", "/api/v1/views/sales_invoice", map[string]any{"name": "satu lagi"})
	w.staff2.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": "satu lagi"})
}

func rowsN(n int) []any {
	out := make([]any, n)
	for i := range out {
		out[i] = map[string]any{"field": "shift", "op": "eq", "value": "pagi"}
	}
	return out
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// A field that is gone (an overlay dropped it, an upgrade renamed it) degrades per key (contract 0102 §4.3).
func TestViewsMissingFields(t *testing.T) {
	w := viewsEnv(t)
	ctx := pg.WithOrg(context.Background(), "kopi-senja")
	for _, q := range []string{
		`insert into rk_views (id, org_id, model, owner, name, view_type, columns, sort, group_by, board, filter)
		 values ('vw_cols', 'kopi-senja', 'crew', 'ceo@saga.co.id', 'Kolom lama', 'group', '{crew_name,old_rate,shift}', '-old_rate', 'old_group', 'old_board', 'shift == ''pagi''')`,
		`insert into rk_views (id, org_id, model, owner, name, filter, filter_rows)
		 values ('vw_filter', 'kopi-senja', 'crew', 'ceo@saga.co.id', 'Filter lama', 'old_rate > 5', '[]')`,
		`insert into rk_views (id, org_id, model, owner, name, filter_rows)
		 values ('vw_rows', 'kopi-senja', 'crew', 'ceo@saga.co.id', 'Baris lama', '[{"field":"old_rate","op":"gt","value":5}]')`,
		`insert into rk_views (id, org_id, model, owner, name, view_type) values ('vw_type', 'kopi-senja', 'crew', 'ceo@saga.co.id', 'Jenis lama', 'gallery')`,
	} {
		if _, err := w.owner.s.DB.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	by := map[string]map[string]any{}
	for _, v := range viewsOf(w.owner, "crew") {
		by[get(v, "id").(string)] = v.(map[string]any)
	}
	c := by["vw_cols"]
	if c["usable"] != true || fmt.Sprint(c["columns"]) != "[crew_name shift]" || c["sort"] != "" || c["group_by"] != "" || c["board"] != "" || len(c["problems"].([]any)) != 4 ||
		get(c, "problems", 0, "code") != "column_missing" || get(c, "problems", 0, "field") != "old_rate" {
		t.Fatalf("missing columns: %v", c)
	}
	if got := crewNames(w.owner.must(200, "GET", "/api/v1/r/crew?sort=crew_name&view=vw_cols", nil)); got != "Ani,Citra" {
		t.Fatalf("a view with gone columns still applies: %s", got)
	}
	for _, id := range []string{"vw_filter", "vw_rows"} {
		v := by[id]
		if v["usable"] != false || get(v, "problems", 0, "code") != "field_missing" || get(v, "problems", 0, "field") != "old_rate" {
			t.Fatalf("%s: %v", id, v)
		}
		r := w.owner.do("GET", "/api/v1/r/crew?view="+id, nil)
		if r.Status != 409 || get(r.JSON, "error", "code") != "view_unusable" || !strings.Contains(get(r.JSON, "error", "message").(string), "old_rate") {
			t.Fatalf("%s applied: %d %s", id, r.Status, r.Body)
		}
	}
	if by["vw_rows"]["filter_rows"] == nil || len(by["vw_rows"]["filter_rows"].([]any)) != 1 {
		t.Fatalf("the owner of a stale view still sees its rows to fix them: %v", by["vw_rows"])
	}
	if by["vw_type"]["view_type"] != "list" || by["vw_type"]["usable"] != true {
		t.Fatalf("an unknown view type: %v", by["vw_type"])
	}
	// a rename leaves the untouched filter alone; saving the filter fixes it
	w.owner.must(200, "PATCH", "/api/v1/views/crew/vw_filter", map[string]any{"name": "Filter baru"})
	w.owner.must(422, "PATCH", "/api/v1/views/crew/vw_filter", map[string]any{"filter": "old_rate > 6"})
	w.owner.must(200, "PATCH", "/api/v1/views/crew/vw_filter", map[string]any{"filter": "pay > 5"})
	w.owner.must(200, "GET", "/api/v1/r/crew?view=vw_filter", nil)
}

func TestViewsMCP(t *testing.T) {
	w := viewsEnv(t)
	v := w.owner.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": "Malam", "shared_with": []any{"outlet_staff"},
		"filter_rows": []any{map[string]any{"field": "shift", "op": "eq", "value": "malam"}}, "sort": "crew_name", "columns": []any{"crew_name", "pay"}}).JSON
	id := v["id"].(string)
	tok := w.staff2.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "agen"}).JSON["token"].(string)
	m := &env{t: t, ts: w.owner.ts, token: tok}
	l := call(m, "rangka_views", map[string]any{"model": "crew"})
	if len(l["data"].([]any)) != 1 || get(l, "data", 0, "id") != id || fmt.Sprint(get(l, "data", 0, "columns")) != "[crew_name]" {
		t.Fatalf("rangka_views: %v", l)
	}
	q := call(m, "rangka_query", map[string]any{"model": "crew", "view": id})
	if q["total"] != 1.0 || get(q, "data", 0, "crew_name") != "Dodi" || get(q, "data", 0, "pay") != nil || get(q, "view", "name") != "Malam" {
		t.Fatalf("rangka_query view: %v", q)
	}
	// an unknown view is an error, not an unfiltered list
	res := rpc(m, 9, "tools/call", map[string]any{"name": "rangka_query", "arguments": map[string]any{"model": "crew", "view": "vw_nope"}})
	if res["isError"] != true || !strings.Contains(fmt.Sprint(res["structuredContent"]), "view_not_found") {
		t.Fatalf("unknown view: %v", res)
	}
}
