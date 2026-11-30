package server

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Fix round 1 of the saved views review (contract 0102).

var longName = strings.Repeat("Panjang ", 10)

// I-1: a member's views follow an e-mail change, a former member's leftovers are dropped, and removal deletes their
// personal views (shared ones stay), so a later member with the same address never inherits them.
func TestViewsFollowEmailAndRemoval(t *testing.T) {
	e, host := memberEnv(t)
	ctx := pg.WithOrg(context.Background(), "kopi-senja")
	host.must(200, "PUT", memberPath("sub-sari"), map[string]any{"email": "sari@example.com", "role": "sales_rep"})
	sari := personSession(e, "sari@example.com", "kopi-senja")
	mine := sari.must(201, "POST", "/api/v1/views/sales_invoice", map[string]any{"name": "Punya Sari", "filter": "grand_total > 0"}).JSON
	for _, q := range []string{
		// a shared view Sari made when she was a view manager, and a default she set
		`insert into rk_views (id, org_id, model, owner, name, shared_with) values ('vw_sari_team', 'kopi-senja', 'sales_invoice', 'sari@example.com', 'Tim Sari', '{sales_rep}')`,
		`insert into rk_view_defaults (org_id, model, role, view_id, set_by) values ('kopi-senja', 'sales_invoice', 'sales_rep', 'vw_sari_team', 'sari@example.com')`,
		// left over from a former member who had the new address
		`insert into rk_views (id, org_id, model, owner, name) values ('vw_ghost', 'kopi-senja', 'sales_invoice', 'sari.baru@example.com', 'Peninggalan')`,
		// a shared leftover under the new address with the 80-character name of one of Sari's views
		`insert into rk_views (id, org_id, model, owner, name) values ('vw_long', 'kopi-senja', 'sales_invoice', 'sari@example.com', '` + longName + `')`,
		`insert into rk_views (id, org_id, model, owner, name, shared_with) values ('vw_long_old', 'kopi-senja', 'sales_invoice', 'sari.baru@example.com', '` + longName + `', '{sales_rep}')`,
	} {
		if _, err := e.s.DB.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	host.must(200, "PUT", memberPath("sub-sari"), map[string]any{"email": "sari.baru@example.com", "role": "sales_rep"})
	if got := dbOne(e, "select owner from rk_views where id = $1", mine["id"]); got != "sari.baru@example.com" {
		t.Fatalf("the personal view stayed with the old address: %v", got)
	}
	if got := dbOne(e, "select owner from rk_views where id = 'vw_sari_team'"); got != "sari.baru@example.com" {
		t.Fatalf("the shared view stayed with the old address: %v", got)
	}
	if got := dbOne(e, "select set_by from rk_view_defaults where view_id = 'vw_sari_team'"); got != "sari.baru@example.com" {
		t.Fatalf("set_by stayed with the old address: %v", got)
	}
	if got := dbOne(e, "select name from rk_views where id = 'vw_long_old'").(string); len([]rune(got)) > engine.ViewMaxName || !strings.HasSuffix(got, "(vw_long_old)") {
		t.Fatalf("collision rename: %q", got)
	}
	if n := countRows(e, "select 1 from rk_views where id = 'vw_ghost'"); n != 0 {
		t.Fatal("a former member's personal view went to the person who took the address")
	}
	again := personSession(e, "sari.baru@example.com", "kopi-senja")
	vs := viewsOf(again, "sales_invoice")
	found := false
	for _, v := range vs {
		found = found || get(v, "name") == "Punya Sari" && get(v, "mine") == true
	}
	if len(vs) != 4 || !found {
		t.Fatalf("after the e-mail change: %v", vs)
	}
	// removal: personal views go, the shared one stays for the owner and head office to manage
	host.must(204, "DELETE", memberPath("sub-sari"), nil)
	if n := countRows(e, "select 1 from rk_views where id = $1", mine["id"]); n != 0 {
		t.Fatal("the removed member's personal view is still there")
	}
	if n := countRows(e, "select 1 from rk_views where id = 'vw_sari_team'"); n != 1 {
		t.Fatal("the removed member's shared view was deleted")
	}
	// whoever holds the address when it joins again finds no personal view from before
	host.must(200, "PUT", memberPath("sub-sari"), map[string]any{"email": "sari.baru@example.com", "role": "sales_rep"})
	for _, v := range viewsOf(personSession(e, "sari.baru@example.com", "kopi-senja"), "sales_invoice") {
		if len(get(v, "shared_with").([]any)) == 0 {
			t.Fatalf("the new member inherited a personal view: %v", v)
		}
	}
	if n := countRows(e, "select 1 from rk_views where owner = 'sari@example.com'"); n != 0 {
		t.Fatal("rows left under the old address")
	}
}

// M-1: a view manager renames, unshares and shares again a view whose filter reads a field hidden from them, without
// any answer naming that field; changing the filter is checked as theirs.
func TestViewsManagerEditsHiddenFilter(t *testing.T) {
	w := viewsEnv(t)
	v := w.owner.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": "Bonus", "shared_with": []any{"*"}, "filter": "bonus > 0"}).JSON
	id := v["id"].(string)
	for _, step := range []map[string]any{{"name": "Tambahan"}, {"shared_with": []any{"outlet_staff"}}, {"columns": []any{"crew_name"}}, {"shared_with": []any{}}} {
		r := w.office.must(200, "PATCH", "/api/v1/views/crew/"+id, step)
		if strings.Contains(string(r.Body), "bonus") {
			t.Fatalf("%v names the hidden field: %s", step, r.Body)
		}
	}
	got := w.office.must(200, "GET", "/api/v1/views/crew/"+id, nil).JSON
	if got["owner"] != "office@example.test" || got["name"] != "Tambahan" || got["usable"] != false || got["filter"] != "" {
		t.Fatalf("after the manager's edits: %v", got)
	}
	// the stored filter is unchanged
	if f := dbOne(w.owner, "select filter from rk_views where id = $1", id); f != "bonus > 0" {
		t.Fatalf("filter rewritten: %v", f)
	}
	r := w.office.do("PATCH", "/api/v1/views/crew/"+id, map[string]any{"filter": "bonus > 1"})
	if r.Status != 422 || strings.Contains(string(r.Body), "bonus") || !strings.Contains(string(r.Body), "unknown_field") {
		t.Fatalf("a filter the manager writes on a hidden field: %d %s", r.Status, r.Body)
	}
}

// M-2: at use, a view whose filter reads a hidden field and one whose filter reads a gone field look the same to a
// viewer who is not its author.
func TestViewsHiddenAndGoneLookAlike(t *testing.T) {
	w := viewsEnv(t)
	ctx := pg.WithOrg(context.Background(), "kopi-senja")
	for _, q := range []string{
		`insert into rk_views (id, org_id, model, owner, name, filter, shared_with) values ('vw_hid', 'kopi-senja', 'crew', 'ceo@saga.co.id', 'A', 'pay > 1', '{outlet_staff}')`,
		`insert into rk_views (id, org_id, model, owner, name, filter, shared_with) values ('vw_gone', 'kopi-senja', 'crew', 'ceo@saga.co.id', 'B', 'old_rate > 1', '{outlet_staff}')`,
	} {
		if _, err := w.owner.s.DB.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	by := map[string]map[string]any{}
	for _, v := range viewsOf(w.staff1, "crew") {
		by[get(v, "id").(string)] = v.(map[string]any)
	}
	if fmt.Sprint(by["vw_hid"]["problems"]) != fmt.Sprint(by["vw_gone"]["problems"]) || by["vw_gone"]["filter"] != "" || strings.Contains(fmt.Sprint(by["vw_gone"]), "old_rate") {
		t.Fatalf("hidden %v\ngone %v", by["vw_hid"], by["vw_gone"])
	}
	h, g := w.staff1.do("GET", "/api/v1/r/crew?view=vw_hid", nil), w.staff1.do("GET", "/api/v1/r/crew?view=vw_gone", nil)
	if h.Status != 409 || h.Status != g.Status || string(h.Body) != string(g.Body) {
		t.Fatalf("hidden %d %s\ngone %d %s", h.Status, h.Body, g.Status, g.Body)
	}
	// its author still learns which field is gone
	if r := w.owner.do("GET", "/api/v1/r/crew?view=vw_gone", nil); r.Status != 409 || !strings.Contains(string(r.Body), "old_rate") {
		t.Fatalf("author: %d %s", r.Status, r.Body)
	}
	// a contains row on a hidden numeric field answers exactly as one on a field that does not exist (re-review R-2)
	row := func(f string) map[string]any {
		return map[string]any{"name": "berisi", "filter_rows": []any{map[string]any{"field": f, "op": "contains", "value": "1"}}}
	}
	h, g = w.staff1.do("POST", "/api/v1/views/crew", row("pay")), w.staff1.do("POST", "/api/v1/views/crew", row("nosuch"))
	if h.Status != 422 || string(h.Body) != string(g.Body) {
		t.Fatalf("contains on hidden %d %s\nunknown %d %s", h.Status, h.Body, g.Status, g.Body)
	}
	// a manager who only unshares a view does not become the author of its filter (re-review N-1)
	w.office.must(200, "PATCH", "/api/v1/views/crew/vw_gone", map[string]any{"shared_with": []any{}})
	if r := w.office.do("GET", "/api/v1/r/crew?view=vw_gone", nil); r.Status != 409 || strings.Contains(string(r.Body), "old_rate") || string(r.Body) != string(g2(w)) {
		t.Fatalf("the unsharer: %d %s", r.Status, r.Body)
	}
	// sending only the rows checks the stored filter as theirs too: a gone field there is refused, never adopted
	// (re-review 2 R-4)
	if r := w.office.do("PATCH", "/api/v1/views/crew/vw_gone", map[string]any{"filter_rows": []any{}}); r.Status != 422 || strings.Contains(string(r.Body), "old_rate") {
		t.Fatalf("rows-only edit over a gone filter: %d %s", r.Status, r.Body)
	}
	if r := w.office.do("GET", "/api/v1/r/crew?view=vw_gone", nil); strings.Contains(string(r.Body), "old_rate") {
		t.Fatalf("the rows-only editor became the author: %s", r.Body)
	}
	// writing the filter makes them its author
	w.office.must(200, "PATCH", "/api/v1/views/crew/vw_gone", map[string]any{"filter": "shift == 'pagi'"})
	w.office.must(200, "GET", "/api/v1/r/crew?view=vw_gone", nil)
}

// g2 is staff1's answer for the hidden view: what anyone but the author gets.
func g2(w *viewsWorld) []byte { return w.staff1.do("GET", "/api/v1/r/crew?view=vw_hid", nil).Body }

// M-3, M-4: row values of any text (newlines, tabs, quotes, backslashes, unicode) save and filter exactly; each
// value and the filter the view runs are bounded.
func TestViewsRowValuesAndSizes(t *testing.T) {
	w := viewsEnv(t)
	for i, name := range []string{"a\nb", "tab\tdi", "O'Neil", `garis\miring`, "Ñoño 中文 😀", "kontrol\x01"} {
		w.owner.must(201, "POST", "/api/v1/r/crew", map[string]any{"crew_name": name, "outlet": "OUT-01"})
		v := w.owner.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": fmt.Sprintf("nilai %d", i),
			"filter_rows": []any{map[string]any{"field": "crew_name", "op": "eq", "value": name}}}).JSON
		l := w.owner.must(200, "GET", "/api/v1/r/crew?view="+v["id"].(string), nil)
		if got := crewNames(l); got != name {
			t.Fatalf("%q: rows %q", name, got)
		}
		c := w.owner.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": fmt.Sprintf("berisi %d", i),
			"filter_rows": []any{map[string]any{"field": "crew_name", "op": "in", "value": []any{name, "x"}}}}).JSON
		if got := crewNames(w.owner.must(200, "GET", "/api/v1/r/crew?view="+c["id"].(string), nil)); got != name {
			t.Fatalf("%q in: rows %q", name, got)
		}
	}
	long := strings.Repeat("x", engine.ViewMaxValue+1)
	for _, row := range []map[string]any{
		{"field": "crew_name", "op": "contains", "value": long},
		{"field": "crew_name", "op": "eq", "value": long},
		{"field": "crew_name", "op": "in", "value": []any{"a", long}},
		{"field": "pay", "op": "contains", "value": "1"}, // contains is for text fields
	} {
		if r := w.owner.do("POST", "/api/v1/views/crew", map[string]any{"name": "panjang", "filter_rows": []any{row}}); r.Status != 422 || !strings.Contains(string(r.Body), "bad_value") {
			t.Fatalf("%v: %d %s", row["op"], r.Status, truncate(string(r.Body), 200))
		}
	}
	w.owner.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": "pas", "filter_rows": []any{map[string]any{"field": "crew_name", "op": "contains", "value": long[1:]}}})
	// the 4,096 characters count the rows too
	vals := make([]any, 100)
	for i := range vals {
		vals[i] = fmt.Sprintf("nama-%03d-%s", i, strings.Repeat("y", 30))
	}
	if r := w.owner.do("POST", "/api/v1/views/crew", map[string]any{"name": "gemuk", "filter_rows": []any{map[string]any{"field": "crew_name", "op": "in", "value": vals}},
		"filter": "crew_name != ''"}); r.Status != 422 || !strings.Contains(string(r.Body), "too_long") {
		t.Fatalf("rows past the limit: %d %s", r.Status, truncate(string(r.Body), 200))
	}
}

// M-5: clearing a default and the defaults an unshare or a delete takes are audited against the view.
func TestViewsDefaultAudit(t *testing.T) {
	w := viewsEnv(t)
	a := w.owner.must(201, "POST", "/api/v1/views/sales_invoice", map[string]any{"name": "A", "shared_with": []any{"outlet_staff", "sales_rep"}}).JSON["id"].(string)
	b := w.owner.must(201, "POST", "/api/v1/views/sales_invoice", map[string]any{"name": "B", "shared_with": []any{"outlet_staff"}}).JSON["id"].(string)
	w.owner.must(200, "PUT", "/api/v1/views/sales_invoice/defaults/sales_rep", map[string]any{"view": a})
	w.owner.must(204, "DELETE", "/api/v1/views/sales_invoice/defaults/sales_rep", nil)
	w.owner.must(200, "PUT", "/api/v1/views/sales_invoice/defaults/sales_rep", map[string]any{"view": a})
	w.owner.must(200, "PATCH", "/api/v1/views/sales_invoice/"+a, map[string]any{"shared_with": []any{"outlet_staff"}})
	w.owner.must(200, "PUT", "/api/v1/views/sales_invoice/defaults/outlet_staff", map[string]any{"view": a})
	w.owner.must(200, "PUT", "/api/v1/views/sales_invoice/defaults/outlet_staff", map[string]any{"view": b}) // replaces a
	w.owner.must(204, "DELETE", "/api/v1/views/sales_invoice/"+b, nil)
	res, err := w.owner.s.DB.Query(pg.WithOrg(context.Background(), "kopi-senja"),
		"select target, data->>'reason', data->'roles'->>0 from rk_audit where kind = 'view.default_cleared' order by id")
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprint([][]any{{"view/" + a, "cleared", "sales_rep"}, {"view/" + a, "unshared", "sales_rep"}, {"view/" + a, "replaced", "outlet_staff"}, {"view/" + b, "deleted", "outlet_staff"}})
	if got := fmt.Sprint(res.Rows); got != want {
		t.Fatalf("default_cleared:\n%s\nwant\n%s", got, want)
	}
	if n := countRows(w.owner, "select 1 from rk_audit where kind = 'view.default_set' and data->'roles'->>0 is null"); n != 0 {
		t.Fatalf("%d default_set events without roles", n)
	}
}

// M-6: a shared view's filter must be traceable to fields; a personal one may hold anything its author wrote; a
// legacy untraceable shared view shows only its name to others and cannot be a role default.
func TestViewsUntraceableShared(t *testing.T) {
	w := viewsEnv(t)
	untraceable := []string{
		"items.map(r, r).exists(x, x.qty > 1)",
		"customer['credit' + '_limit'] > 0",
		"(true ? customer : customer).credit_limit > 0",
		"[customer][0].credit_limit > 0",
		"{'a': customer}['a'].credit_limit > 0",
		"customer.exists(k, k == 'credit_limit')",
		// bracket reads with a literal key on what the check cannot type (re-review R-1)
		"items.map(r, r).exists(x, x['qty'] > 1)",
		"(true ? customer : customer)['credit_limit'] > 0",
		"[customer][0]['credit_limit'] > 0",
		"{'a': customer}['a']['credit_limit'] > 0",
		"items.map(r, r)[0]['qty'] > 1",
		"[items][0][0]['qty'] > 1",
		// a row or a table's rows used as a whole value (re-review 2 R-3)
		"string(items).contains('rate:1500')",
		"items.exists(r, string(r).matches('rate:[1-9][0-9]{3}'))",
		"items.exists(r, r.qty > 0 && string(r).contains('rate:1'))",
		"string(items[0]).contains('rate:1500')",
		"[items[0]].exists(x, string(x).contains('rate:1500'))",
		"string(true ? items : items).contains('rate:1500')",
		"items.map(r, r).exists(x, string(x).contains('rate:1500'))",
		"size(items.filter(r, string(r).contains('rate:1500'))) > 0",
		"items.join(',').contains('rate')",
		"items.exists(r, 'rate' in r)",
		"items.exists(r, r == {'item': 'a', 'qty': 2, 'rate': 1500})",
		"items.map(r, r).exists(x, x.exists(k, k == 'rate'))",
		"items.map(r, r).exists(x, x.all(k, k != 'rate') == false)",
	}
	for _, f := range untraceable {
		r := w.owner.do("POST", "/api/v1/views/sales_invoice", map[string]any{"name": "tim", "shared_with": []any{"*"}, "filter": f})
		if r.Status != 422 || !strings.Contains(string(r.Body), "filter_untraceable") {
			t.Fatalf("shared %q: %d %s", f, r.Status, r.Body)
		}
	}
	p := w.owner.must(201, "POST", "/api/v1/views/sales_invoice", map[string]any{"name": "pribadi", "filter": untraceable[0]}).JSON
	if p["usable"] != true || p["filter"] != untraceable[0] {
		t.Fatalf("the author's personal view: %v", p)
	}
	if r := w.owner.do("PATCH", "/api/v1/views/sales_invoice/"+p["id"].(string), map[string]any{"shared_with": []any{"outlet_staff"}}); r.Status != 422 || !strings.Contains(string(r.Body), "filter_untraceable") {
		t.Fatalf("sharing an untraceable personal view: %d %s", r.Status, r.Body)
	}
	// traceable forms are shared as before
	for i, f := range []string{"items.exists(i, i.qty > 1)", "items[0].qty > 1", "items[0]['qty'] > 1", "customer['name'] != ''", "customer.name != ''",
		"user.roles.exists(r, r == 'owner') || true", "user['roles'].size() >= 0", "[1, 2][0] > 0 && {'a': 1}['a'] == 1", "[1, 2].exists(x, x > 1)",
		"size(items) > 0", "items.size() > 0", "customer.name == 'x' || true", "items.map(r, r.qty).exists(q, q > 1)", "size(items.filter(i, i.qty > 1)) > 0",
		"items.all(i, i.rate >= 0) && items.exists_one(i, i.qty == 1) || true", "days_between(due_date, today()) > 30 || true", "string(customer) != ''"} {
		w.owner.must(201, "POST", "/api/v1/views/sales_invoice", map[string]any{"name": fmt.Sprintf("jelas %d", i), "shared_with": []any{"*"}, "filter": f})
	}
	// a legacy row stored before the rule
	if _, err := w.owner.s.DB.Exec(pg.WithOrg(context.Background(), "kopi-senja"),
		`insert into rk_views (id, org_id, model, owner, name, filter, shared_with) values ('vw_legacy', 'kopi-senja', 'sales_invoice', 'ceo@saga.co.id', 'Lama', $1, '{outlet_staff}')`, untraceable[0]); err != nil {
		t.Fatal(err)
	}
	for _, v := range viewsOf(w.staff1, "sales_invoice") {
		if get(v, "id") == "vw_legacy" && (get(v, "usable") != false || get(v, "filter") != "" || get(v, "name") != "Lama") {
			t.Fatalf("legacy untraceable view to staff: %v", v)
		}
	}
	if r := w.staff1.do("GET", "/api/v1/r/sales_invoice?view=vw_legacy", nil); r.Status != 409 || strings.Contains(string(r.Body), "qty") {
		t.Fatalf("legacy applied by staff: %d %s", r.Status, r.Body)
	}
	if r := w.owner.do("PUT", "/api/v1/views/sales_invoice/defaults/outlet_staff", map[string]any{"view": "vw_legacy"}); r.Status != 422 || !strings.Contains(string(r.Body), "filter_untraceable") {
		t.Fatalf("legacy as a default: %d %s", r.Status, r.Body)
	}
	if got := w.owner.must(200, "GET", "/api/v1/views/sales_invoice/vw_legacy", nil).JSON; got["filter"] != untraceable[0] {
		t.Fatalf("its author sees the filter: %v", got)
	}
}
