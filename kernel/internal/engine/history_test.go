package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// produk carries a field hidden from sales reps (cost, also on its rows), a field whose values the history never
// keeps (pin) and a computed field (margin); a flow on produk.updated writes catatan_produk; log_harga opts out
// (contract 0101).
var historyFiles = map[string]string{
	"crm/models/produk.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: produk
label: {id: Produk}
naming: PRD-{####}
title_field: produk_name
fields:
  - {name: produk_name, type: data, label: {id: Nama}}
  - {name: price, type: currency, label: {id: Harga}}
  - {name: cost, type: currency, label: {id: Modal}, hidden_for: [sales_rep]}
  - {name: cost_note, type: text, label: {id: Catatan modal}, hidden_for: [sales_rep]}
  - {name: pin, type: data, label: {id: PIN kasir}, track_changes: false}
  - {name: notes, type: text, label: {id: Catatan}}
  - {name: margin, type: currency, label: {id: Margin}, compute: price - cost}
  - {name: parts, type: table, of: produk_part, label: {id: Bahan}}
permissions:
  - {role: sales_rep, read: true, create: true, write: true, if: "produk_name != 'Rahasia'"}
  - {role: sales_manager, read: true, create: true, write: true}
`,
	"crm/models/produk_part.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: produk_part
label: {id: Bahan produk}
is_child: true
fields:
  - {name: part, type: data, label: {id: Bahan}}
  - {name: qty, type: float, label: {id: Jumlah}}
  - {name: cost, type: currency, label: {id: Biaya}, hidden_for: [sales_rep]}
`,
	"crm/models/catatan_produk.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: catatan_produk
label: {id: Catatan produk}
naming: CTP-{#####}
fields:
  - {name: produk, type: link, to: produk, label: {id: Produk}}
  - {name: price, type: currency, label: {id: Harga}}
permissions:
  - {role: sales_rep, read: true, create: true}
`,
	"crm/models/log_harga.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: log_harga
label: {id: Log harga}
naming: LGH-{#####}
track_changes: false
fields:
  - {name: note, type: data, label: {id: Catatan}}
`,
	"crm/flows/produk_catat.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/flow.json
name: produk_catat
label: {id: Catat harga produk}
on: produk.updated
steps:
  - create: catatan_produk
    set: {produk: event.name, price: event.price}
`,
}

func historyPage(t *testing.T, e *Engine, a Actor, model, name string) []VersionItem {
	t.Helper()
	p, err := e.Versions(context.Background(), a, model, name, 0, 100)
	if err != nil {
		t.Fatalf("versions of %s %s for %s: %v", model, name, a.ID, err)
	}
	return p.Data
}

func fieldOf(v VersionItem, name string) *VersionField {
	for i := range v.Fields {
		if v.Fields[i].Field == name {
			return &v.Fields[i]
		}
	}
	return nil
}

func rawJSON(t *testing.T, m json.RawMessage) any {
	t.Helper()
	if m == nil {
		return nil
	}
	var v any
	if err := json.Unmarshal(m, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func storedChanges(t *testing.T, e *Engine, model string) string {
	t.Helper()
	res, err := e.DB.Query(context.Background(), "select coalesce(string_agg(changes::text, ' '), '') from rk_record_versions where model = $1", model)
	if err != nil {
		t.Fatal(err)
	}
	return str(res.Rows[0][0])
}

func TestRecordHistoryCreateUpdateChildRows(t *testing.T) {
	e, owner := approvalSetupFiles(t, historyFiles, "")
	ctx := WithSource(context.Background(), Source{Via: "api"})

	res, err := e.Create(ctx, owner, "produk", map[string]any{"produk_name": "Kopi susu", "price": 18000, "cost": 7000, "pin": "4321",
		"parts": []any{map[string]any{"part": "Susu", "qty": 1, "cost": 4000}, map[string]any{"part": "Kopi", "qty": 2, "cost": 3000}}})
	if err != nil {
		t.Fatal(err)
	}
	name := str(res.Record["name"])
	rows := rows(res.Record["parts"])
	susu, kopi := str(rows[0]["name"]), str(rows[1]["name"])

	vs := historyPage(t, e, owner, "produk", name)
	if len(vs) != 1 || vs[0].Op != "created" || vs[0].Actor != owner.ID || vs[0].ActorKind != "person" || vs[0].Via != "api" {
		t.Fatalf("after create: %+v", vs)
	}
	c := vs[0]
	if f := fieldOf(c, "price"); f == nil || f.Old != nil || rawJSON(t, f.New) != 18000.0 || f.Label != "Harga" {
		t.Fatalf("created price: %+v", f)
	}
	if fieldOf(c, "notes") != nil {
		t.Fatal("an empty field is not part of a created version")
	}
	if fieldOf(c, "margin") != nil {
		t.Fatal("a computed field is never in the history")
	}
	if f := fieldOf(c, "pin"); f == nil || !f.Changed || f.New != nil {
		t.Fatalf("pin must read changed without a value: %+v", f)
	}
	if len(c.Tables) != 1 || len(c.Tables[0].Rows) != 2 || c.Tables[0].Rows[0].Op != "added" || rawJSON(t, c.Tables[0].Rows[0].Values["part"]) != "Susu" {
		t.Fatalf("created rows: %+v", c.Tables)
	}

	// update: a field, a changed row, a removed row, an added row; untouched fields and rows do not show
	parts := []any{
		map[string]any{"name": susu, "part": "Susu", "qty": 2, "cost": 4000},
		map[string]any{"part": "Gula", "qty": 1, "cost": 500},
	}
	if _, err := e.Update(ctx, owner, "produk", name, map[string]any{"price": 20000, "parts": parts}); err != nil {
		t.Fatal(err)
	}
	vs = historyPage(t, e, owner, "produk", name)
	if len(vs) != 2 || vs[0].Op != "updated" || vs[1].Op != "created" {
		t.Fatalf("newest first: %+v", vs)
	}
	u := vs[0]
	if len(u.Fields) != 1 || u.Fields[0].Field != "price" || rawJSON(t, u.Fields[0].Old) != 18000.0 || rawJSON(t, u.Fields[0].New) != 20000.0 {
		t.Fatalf("updated fields: %+v", u.Fields)
	}
	got := map[string]VersionRow{}
	for _, r := range u.Tables[0].Rows {
		got[r.Op] = r
	}
	if r := got["changed"]; r.Row != susu || len(r.Fields) != 1 || r.Fields[0].Field != "qty" || rawJSON(t, r.Fields[0].Old) != 1.0 || rawJSON(t, r.Fields[0].New) != 2.0 {
		t.Fatalf("changed row: %+v", r)
	}
	if r := got["removed"]; r.Row != kopi || rawJSON(t, r.Values["part"]) != "Kopi" {
		t.Fatalf("removed row: %+v", r)
	}
	if r := got["added"]; r.Row == "" || r.Idx != 2 || rawJSON(t, r.Values["part"]) != "Gula" {
		t.Fatalf("added row: %+v", r)
	}

	// a save that changes nothing leaves no version
	if _, err := e.Update(ctx, owner, "produk", name, map[string]any{"price": 20000}); err != nil {
		t.Fatal(err)
	}
	if n := len(historyPage(t, e, owner, "produk", name)); n != 2 {
		t.Fatalf("a no-op save left a version: %d", n)
	}

	// pin: its value is never stored, only that it changed
	if _, err := e.Update(ctx, owner, "produk", name, map[string]any{"pin": "9876"}); err != nil {
		t.Fatal(err)
	}
	if raw := storedChanges(t, e, "produk"); strings.Contains(raw, "4321") || strings.Contains(raw, "9876") {
		t.Fatalf("a track_changes: false value reached rk_record_versions: %s", raw)
	}
	if f := fieldOf(historyPage(t, e, owner, "produk", name)[0], "pin"); f == nil || !f.Changed || f.Old != nil || f.New != nil {
		t.Fatalf("pin change: %+v", f)
	}

	// a long text is cut and marked
	long := strings.Repeat("é", 5000)
	if _, err := e.Update(ctx, owner, "produk", name, map[string]any{"notes": long}); err != nil {
		t.Fatal(err)
	}
	v := historyPage(t, e, owner, "produk", name)[0]
	if f := fieldOf(v, "notes"); f == nil || !f.Truncated || !v.Truncated || len(rawJSON(t, f.New).(string)) > historyValueBytes {
		t.Fatalf("long text: truncated %v %v", f != nil && f.Truncated, v.Truncated)
	}

	// delete keeps the versions with a final deleted one; the list then answers 404 like the record (the flow's
	// notes link the product: they go first)
	notes, _, err := e.List(ctx, owner, "catatan_produk", ListOpts{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range notes {
		if err := e.Delete(ctx, owner, "catatan_produk", str(n["name"])); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Delete(ctx, owner, "produk", name); err != nil {
		t.Fatal(err)
	}
	r, err := e.DB.Query(context.Background(), "select op from rk_record_versions where model = 'produk' and name = $1 order by id desc limit 1", name)
	if err != nil || len(r.Rows) != 1 || r.Rows[0][0] != "deleted" {
		t.Fatalf("deleted version: %v %v", r, err)
	}
	if _, err := e.Versions(ctx, owner, "produk", name, 0, 10); !IsNotFound(err) {
		t.Fatalf("versions of a deleted record = %v, want 404", err)
	}
}

func TestRecordHistorySubmitCancelAndRename(t *testing.T) {
	e, owner := approvalSetupFiles(t, nil, "")
	ctx := context.Background()
	draft := newInvoice(t, e, owner)
	if !strings.HasPrefix(draft, "DRAFT-") {
		t.Fatalf("draft name %s", draft)
	}
	res, err := e.Submit(ctx, owner, "sales_invoice", draft, true)
	if err != nil {
		t.Fatal(err)
	}
	num := str(res.Record["name"])
	if _, err := e.Cancel(ctx, owner, "sales_invoice", num); err != nil {
		t.Fatal(err)
	}
	vs := historyPage(t, e, owner, "sales_invoice", num)
	var ops []string
	for _, v := range vs {
		ops = append(ops, v.Op)
	}
	if strings.Join(ops, ",") != "cancelled,submitted,created" {
		t.Fatalf("ops under the number (the draft's versions follow the rename): %v", ops)
	}
	if f := fieldOf(vs[1], "name"); f == nil || rawJSON(t, f.Old) != draft || rawJSON(t, f.New) != num || f.Label != "Nomor" {
		t.Fatalf("submit names the draft: %+v", vs[1].Fields)
	}
	if vs[2].Name != draft || vs[1].Name != num || vs[0].Name != num {
		t.Fatalf("each version keeps the name it was written under: %s %s %s", vs[2].Name, vs[1].Name, vs[0].Name)
	}
	// create and submit in one unit: the pending create follows the rename too
	in := map[string]any{"customer": "CUST-0058", "outlet": "OUT-01", "items": []any{map[string]any{"item": "BRG-0101", "qty": 1}}}
	both, err := e.CreateAndSubmit(ctx, owner, "sales_invoice", in, true)
	if err != nil {
		t.Fatal(err)
	}
	if vs := historyPage(t, e, owner, "sales_invoice", str(both.Record["name"])); len(vs) != 2 || vs[0].Op != "submitted" || vs[1].Op != "created" {
		t.Fatalf("create and submit: %+v", vs)
	}
	// amend: the copy starts its own history
	am, err := e.Amend(ctx, owner, "sales_invoice", num)
	if err != nil {
		t.Fatal(err)
	}
	if vs := historyPage(t, e, owner, "sales_invoice", str(am.Record["name"])); len(vs) != 1 || vs[0].Op != "created" {
		t.Fatalf("amend: %+v", vs)
	}
}

func TestRecordHistoryMasking(t *testing.T) {
	e, owner := approvalSetupFiles(t, historyFiles, "")
	ctx := context.Background()
	rep := Actor{Org: owner.Org, ID: "rep@example.test", UserName: "USR-801", Roles: []string{"sales_rep"}, Human: true}
	both := Actor{Org: owner.Org, ID: "lead@example.test", UserName: "USR-802", Roles: []string{"sales_rep", "sales_manager"}, Human: true}
	res, err := e.Create(ctx, owner, "produk", map[string]any{"produk_name": "Teh", "price": 8000, "cost": 2000,
		"parts": []any{map[string]any{"part": "Teh", "qty": 1, "cost": 1000}}})
	if err != nil {
		t.Fatal(err)
	}
	name := str(res.Record["name"])
	row := str(rows(res.Record["parts"])[0]["name"])
	// an update of the hidden field only, then one of a visible field and a hidden one, then a row's hidden cost
	steps := []map[string]any{
		{"cost": 2500},
		{"price": 9000, "cost": 3000},
		{"parts": []any{map[string]any{"name": row, "part": "Teh", "qty": 1, "cost": 1200}}},
	}
	for _, p := range steps {
		if _, err := e.Update(ctx, owner, "produk", name, p); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(historyPage(t, e, owner, "produk", name)); n != 4 {
		t.Fatalf("owner sees %d versions, want 4", n)
	}
	repView := historyPage(t, e, rep, "produk", name)
	if len(repView) != 2 || repView[0].Op != "updated" || repView[1].Op != "created" {
		t.Fatalf("rep: the hidden-only updates must not show at all: %+v", repView)
	}
	for _, v := range repView {
		if fieldOf(v, "cost") != nil {
			t.Fatalf("rep sees cost: %+v", v.Fields)
		}
		for _, tb := range v.Tables {
			for _, r := range tb.Rows {
				if _, ok := r.Values["cost"]; ok {
					t.Fatalf("rep sees a row's cost: %+v", r)
				}
			}
		}
	}
	if f := fieldOf(repView[0], "price"); f == nil || rawJSON(t, f.New) != 9000.0 {
		t.Fatalf("rep sees the visible change: %+v", repView[0].Fields)
	}
	// a role that may see the field is enough
	bv := historyPage(t, e, both, "produk", name)
	if len(bv) != 4 || fieldOf(bv[1], "cost") == nil || rawJSON(t, fieldOf(bv[1], "cost").New) != 3000.0 {
		t.Fatalf("manager view: %+v", bv)
	}
	if len(bv[0].Tables) != 1 || bv[0].Tables[0].Rows[0].Op != "changed" {
		t.Fatalf("manager sees the row's cost change: %+v", bv[0].Tables)
	}
	// a cut in a hidden field is not told to the rep; a visible change in the same version still shows
	if _, err := e.Update(ctx, owner, "produk", name, map[string]any{"price": 9500, "cost_note": strings.Repeat("m", 6000)}); err != nil {
		t.Fatal(err)
	}
	if v := historyPage(t, e, rep, "produk", name)[0]; v.Truncated || fieldOf(v, "price") == nil || fieldOf(v, "cost_note") != nil {
		t.Fatalf("rep: %+v", v)
	}
	if v := historyPage(t, e, owner, "produk", name)[0]; !v.Truncated || fieldOf(v, "cost_note") == nil {
		t.Fatalf("owner: %+v", v)
	}
	// the read rule's if: is evaluated on the record now: renamed to Rahasia, the rep cannot open its history
	if _, err := e.Update(ctx, owner, "produk", name, map[string]any{"produk_name": "Rahasia"}); err != nil {
		t.Fatal(err)
	}
	var pe *PermissionError
	if _, err := e.Versions(ctx, rep, "produk", name, 0, 10); !errors.As(err, &pe) {
		t.Fatalf("rep reads the history of a record they cannot read: %v", err)
	}
	if _, err := e.Versions(ctx, both, "produk", name, 0, 10); err != nil {
		t.Fatalf("manager: %v", err)
	}
	// paging: newest first, then the rest from the cursor
	p1, err := e.Versions(ctx, owner, "produk", name, 0, 2)
	if err != nil || len(p1.Data) != 2 || p1.Next == nil {
		t.Fatalf("page 1: %+v %v", p1, err)
	}
	cur, _ := strconv.ParseInt(*p1.Next, 10, 64)
	p2, err := e.Versions(ctx, owner, "produk", name, cur, 10)
	if err != nil || len(p2.Data) != 4 || p2.Next != nil || p2.Data[3].Op != "created" {
		t.Fatalf("page 2: %+v %v", p2, err)
	}
}

func TestRecordHistoryAttributionAndOptOut(t *testing.T) {
	e, owner := approvalSetupFiles(t, historyFiles, "")
	ctx := WithSource(context.Background(), Source{Via: "api", Kind: "token", TokenID: 42})
	res, err := e.Create(ctx, owner, "produk", map[string]any{"produk_name": "Roti", "price": 10000})
	if err != nil {
		t.Fatal(err)
	}
	name := str(res.Record["name"])
	if _, err := e.Update(ctx, owner, "produk", name, map[string]any{"price": 12000}); err != nil {
		t.Fatal(err)
	}
	v := historyPage(t, e, owner, "produk", name)[0]
	if v.ActorKind != "token" || v.TokenID == nil || *v.TokenID != 42 || v.Flow != "" {
		t.Fatalf("token write: %+v", v)
	}
	// the flow's create on produk.updated is attributed to the person, the channel and the flow run
	notes, _, err := e.List(ctx, owner, "catatan_produk", ListOpts{Limit: 5})
	if err != nil || len(notes) != 1 {
		t.Fatalf("flow note: %v %v", notes, err)
	}
	fv := historyPage(t, e, owner, "catatan_produk", str(notes[0]["name"]))
	if len(fv) != 1 || fv[0].Flow != "produk_catat" || fv[0].RunID == "" || fv[0].Actor != owner.ID || fv[0].Via != "api" {
		t.Fatalf("flow version: %+v", fv)
	}
	// a kernel-run flow is system
	sys := Actor{Org: owner.Org, ID: "flow:produk_catat", System: true}
	if _, err := e.Update(WithSource(context.Background(), Source{Via: "schedule"}), sys, "produk", name, map[string]any{"price": 13000}); err != nil {
		t.Fatal(err)
	}
	if v := historyPage(t, e, owner, "produk", name)[0]; v.ActorKind != "system" || v.Via != "schedule" || v.Actor != "flow:produk_catat" {
		t.Fatalf("system write: %+v", v)
	}

	// imports: via import; an input that fails rolls back with its version, the run writes none
	ictx := WithVia(context.Background(), "import")
	out, err := e.CreateMany(ictx, owner, "produk", []map[string]any{{"produk_name": "Impor 1", "price": 1}, {"produk_name": "Impor 2", "price": 2}}, ManyOpts{})
	if err != nil || out[0].Err != nil || out[1].Err != nil {
		t.Fatalf("import: %v %+v", err, out)
	}
	if v := historyPage(t, e, owner, "produk", out[0].Name); len(v) != 1 || v[0].Via != "import" || v[0].Op != "created" {
		t.Fatalf("import version: %+v", v)
	}
	if _, err := e.CreateMany(ictx, owner, "produk", []map[string]any{{"produk_name": "Impor 3"}}, ManyOpts{DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if r, _ := e.DB.Query(context.Background(), "select count(*) from rk_record_versions where model = 'produk'"); toInt(r.Rows[0][0]) != 5 {
		t.Fatalf("a dry run wrote versions: %v", r.Rows)
	}

	// opt-out: no versions at all
	lg, err := e.Create(ctx, owner, "log_harga", map[string]any{"note": "a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Update(ctx, owner, "log_harga", str(lg.Record["name"]), map[string]any{"note": "b"}); err != nil {
		t.Fatal(err)
	}
	if raw := storedChanges(t, e, "log_harga"); raw != "" {
		t.Fatalf("an opted-out model has versions: %s", raw)
	}
	if !e.Reg().Model("produk").TrackChanges || e.Reg().Model("log_harga").TrackChanges {
		t.Fatal("TrackChanges flags")
	}
}

func TestRecordHistoryRetention(t *testing.T) {
	e, owner := approvalSetupFiles(t, historyFiles, "")
	ctx := context.Background()
	if d := e.HistoryRetentionDays(owner.Org); d != 3650 {
		t.Fatalf("default retention %d", d)
	}
	for _, n := range []string{"Lama", "Baru"} {
		if _, err := e.Create(ctx, owner, "produk", map[string]any{"produk_name": n}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.DB.Exec(ctx, `update rk_record_versions set at = now() - interval '3651 days' where changes->'fields'->'produk_name'->>'new' = 'Lama'`); err != nil {
		t.Fatal(err)
	}
	n, err := e.PurgeHistory(ctx, time.Now(), time.Time{})
	if err != nil || n != 1 {
		t.Fatalf("purge = %d %v", n, err)
	}
	if raw := storedChanges(t, e, "produk"); strings.Contains(raw, "Lama") || !strings.Contains(raw, "Baru") {
		t.Fatalf("after purge: %s", raw)
	}
	// a shorter retention per org (orgs.<id>.config.history), never under 30 days
	reg := *e.Reg()
	reg.Orgs = map[string]*meta.OrgDoc{owner.Org: {ID: owner.Org, Config: map[string]any{"history": map[string]any{"retention_days": 5}}}}
	e.SetRegistry(&reg)
	if d := e.HistoryRetentionDays(owner.Org); d != 30 {
		t.Fatalf("retention below 30 = %d", d)
	}
}

func TestDiffRecordBudget(t *testing.T) {
	m := &meta.Model{Name: "x"}
	for i := 0; i < 40; i++ {
		m.Fields = append(m.Fields, &meta.Field{Name: "f" + string(rune('a'+i%26)) + string(rune('a'+i/26)), Type: "text"})
	}
	after := store.Record{}
	for _, f := range m.Fields {
		after[f.Name] = strings.Repeat("x", 3000)
	}
	cs := diffRecord(nil, m, "created", nil, after)
	if !cs.Truncated || len(cs.Fields) != 40 {
		t.Fatalf("budget: truncated %v, %d fields", cs.Truncated, len(cs.Fields))
	}
	kept := 0
	for _, c := range cs.Fields {
		if c.New != nil {
			kept++
		} else if !c.Changed {
			t.Fatalf("a field past the budget must read changed: %+v", c)
		}
	}
	if kept == 0 || kept == 40 {
		t.Fatalf("kept %d values", kept)
	}
	b, _ := json.Marshal(cs)
	if len(b) > historyVersionBytes+8<<10 {
		t.Fatalf("version is %d bytes", len(b))
	}
}

// H1: a submit an approval runs records its versions, its hook's writes included, in the history of the record it
// numbers.
func TestRecordHistoryApprovedSubmit(t *testing.T) {
	e, _ := approvalSetup(t, managerPolicy+"on_submit: [ledger.post_receivable]\n")
	e.Hooks["ledger.post_receivable"] = func(h *HookCtx) (map[string]any, error) {
		_, err := h.SetSubmitted("sales_invoice", str(h.Record["name"]), map[string]any{"paid_amount": moneyOut(1000)})
		return nil, err
	}
	ctx := context.Background()
	draft, res := heldInvoice(t, e)
	d, err := e.Approve(ctx, mgr, res.Approvals[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	num := str(d.Record["name"])
	vs := historyPage(t, e, rep, "sales_invoice", num)
	var ops []string
	for _, v := range vs {
		ops = append(ops, v.Op+"/"+v.Actor+"/"+v.Hook)
	}
	if strings.Join(ops, ",") != "updated/rep@x/ledger.post_receivable,submitted/rep@x/,created/rep@x/" {
		t.Fatalf("approved invoice history: %v", ops)
	}
	if vs[2].Name != draft || fieldOf(vs[0], "paid_amount") == nil {
		t.Fatalf("draft name %s, hook fields %+v", vs[2].Name, vs[0].Fields)
	}
	if r, _ := e.DB.Query(ctx, "select count(*) from rk_record_versions where rid is null"); toInt(r.Rows[0][0]) != 0 {
		t.Fatal("orphaned versions without an incarnation")
	}
}

// H2: a record that takes a deleted record's name, by hand or through a colliding draft name, never shows the old
// record's history.
func TestRecordHistoryNameReuse(t *testing.T) {
	e, owner := approvalSetupFiles(t, historyFiles, "")
	ctx := context.Background()
	rep := Actor{Org: owner.Org, ID: "rep@example.test", UserName: "USR-801", Roles: []string{"sales_rep"}, Human: true}
	keep := func(a Actor, model string, in map[string]any) string {
		t.Helper()
		var name string
		if err := e.run(ctx, a, func(o *op) error {
			r, err := o.create(model, in, CreateOpts{KeepName: true, authorize: true, Guard: true, client: true})
			if err == nil {
				name = str(r.Record["name"])
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return name
	}
	// P1: the owner's note, deleted; a rep re-creates its name and reads only their own record's history
	old, err := e.Create(ctx, owner, "catatan_produk", map[string]any{"price": 999})
	if err != nil {
		t.Fatal(err)
	}
	name := str(old.Record["name"])
	if _, err := e.Update(ctx, owner, "catatan_produk", name, map[string]any{"price": 1234}); err != nil {
		t.Fatal(err)
	}
	if err := e.Delete(ctx, owner, "catatan_produk", name); err != nil {
		t.Fatal(err)
	}
	keep(rep, "catatan_produk", map[string]any{"name": name, "price": 2})
	vs := historyPage(t, e, rep, "catatan_produk", name)
	if len(vs) != 1 || vs[0].Op != "created" || vs[0].Actor != rep.ID {
		t.Fatalf("re-created name inherits history: %+v", vs)
	}
	if raw, _ := json.Marshal(vs); strings.Contains(string(raw), "1234") || strings.Contains(string(raw), "999") {
		t.Fatalf("old values leak: %s", raw)
	}
	// the deleted record's history is still there for the owner, by its uid
	inc, err := e.Incarnations(ctx, owner, "catatan_produk", name)
	if err != nil || len(inc) != 2 || !inc[1].Deleted || inc[0].Deleted {
		t.Fatalf("incarnations = %+v %v", inc, err)
	}
	gone, err := e.VersionsByUID(ctx, owner, "catatan_produk", inc[1].RID, 0, 10)
	if err != nil || len(gone.Data) != 3 || gone.Data[0].Op != "deleted" {
		t.Fatalf("deleted record by uid = %+v %v", gone, err)
	}
	var pe *PermissionError
	if _, err := e.VersionsByUID(ctx, rep, "catatan_produk", inc[1].RID, 0, 10); !errors.As(err, &pe) {
		t.Fatalf("a rep reads a deleted record's history by uid: %v", err)
	}
	if _, err := e.EraseVersions(ctx, rep, "catatan_produk", inc[1].RID); !errors.As(err, &pe) {
		t.Fatalf("a rep erases history: %v", err)
	}
	// m8: the owner erases the deleted record's history, audited; the live record's stays
	n, err := e.EraseVersions(ctx, owner, "catatan_produk", inc[1].RID)
	if err != nil || n != 3 {
		t.Fatalf("erase = %d %v", n, err)
	}
	if au, _ := store.ListAudit(ctx, e.DB, store.AuditFilter{Orgs: []string{owner.Org}, Kind: "history.erased"}); len(au) != 1 || au[0].Actor != owner.ID {
		t.Fatalf("erase audit = %+v", au)
	}
	if len(historyPage(t, e, rep, "catatan_produk", name)) != 1 {
		t.Fatal("the live record's history went with the erase")
	}
	var se *StatusError
	if _, err := e.VersionsByUID(ctx, owner, "catatan_produk", "nope", 0, 10); !errors.As(err, &se) || se.Status != 400 {
		t.Fatalf("bad uid = %v", err)
	}

	// P2: a deleted draft and a new draft on the same name, then submit: the number shows the new draft only
	d1 := newInvoice(t, e, owner)
	if err := e.Delete(ctx, owner, "sales_invoice", d1); err != nil {
		t.Fatal(err)
	}
	d2 := keep(owner, "sales_invoice", map[string]any{"name": d1, "customer": "CUST-0012", "outlet": "OUT-01",
		"items": []any{map[string]any{"item": "BRG-0044", "qty": 1}}})
	sub, err := e.Submit(ctx, owner, "sales_invoice", d2, true)
	if err != nil {
		t.Fatal(err)
	}
	vs = historyPage(t, e, owner, "sales_invoice", str(sub.Record["name"]))
	if len(vs) != 2 || vs[0].Op != "submitted" || vs[1].Op != "created" {
		t.Fatalf("colliding draft: %+v", vs)
	}
	if f := fieldOf(vs[1], "customer"); f == nil || rawJSON(t, f.New) != "CUST-0012" {
		t.Fatalf("colliding draft shows another customer: %+v", vs[1].Fields)
	}
}

// M1: a save of 10,000 rows stays within the version cap, with counts instead of rows.
func TestRecordHistoryHugeTable(t *testing.T) {
	e, owner := approvalSetupFiles(t, historyFiles, "")
	ctx := context.Background()
	parts := make([]any, 10000)
	for i := range parts {
		parts[i] = map[string]any{"part": fmt.Sprintf("Bahan nomor %05d dengan nama yang cukup panjang", i), "qty": i, "cost": 100}
	}
	res, err := e.Create(ctx, owner, "produk", map[string]any{"produk_name": "Besar", "price": 1, "parts": parts})
	if err != nil {
		t.Fatal(err)
	}
	r, err := e.DB.Query(ctx, "select length(changes::text) from rk_record_versions where model = 'produk'")
	if err != nil || len(r.Rows) != 1 || toInt(r.Rows[0][0]) > historyVersionBytes+1024 {
		t.Fatalf("stored version size = %v %v", r.Rows, err)
	}
	v := historyPage(t, e, owner, "produk", str(res.Record["name"]))[0]
	if !v.Truncated || len(v.Tables) != 1 || v.Tables[0].Counts == nil || v.Tables[0].Counts.Added != 10000 || len(v.Tables[0].Rows) != 0 {
		t.Fatalf("huge version: %+v", v)
	}
	if f := fieldOf(v, "produk_name"); f == nil || rawJSON(t, f.New) != "Besar" {
		t.Fatalf("fields kept when the rows are counted: %+v", v.Fields)
	}
}

// A table field hidden from a role hides its rows, in the record and in its history (contract 0027).
func TestRecordHistoryHiddenTable(t *testing.T) {
	files := map[string]string{}
	for k, v := range historyFiles {
		files[k] = v
	}
	files["crm/models/produk.rk"] = strings.Replace(historyFiles["crm/models/produk.rk"],
		"label: {id: Bahan}}", "label: {id: Bahan}, hidden_for: [sales_rep]}", 1)
	e, owner := approvalSetupFiles(t, files, "")
	ctx := context.Background()
	rep := Actor{Org: owner.Org, ID: "rep@example.test", UserName: "USR-801", Roles: []string{"sales_rep"}, Human: true}
	res, err := e.Create(ctx, owner, "produk", map[string]any{"produk_name": "Rahasia dapur", "parts": []any{map[string]any{"part": "Bumbu X", "qty": 1}}})
	if err != nil {
		t.Fatal(err)
	}
	name := str(res.Record["name"])
	got, err := e.Get(ctx, rep, "produk", name)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got["parts"]; ok {
		t.Fatalf("rep sees a hidden table: %v", got)
	}
	if _, ok := got[store.RIDKey]; ok {
		t.Fatal("the incarnation id left the kernel")
	}
	// a rep's save neither sets nor clears the hidden rows
	if _, err := e.Update(ctx, rep, "produk", name, map[string]any{"produk_name": "Bumbu", "parts": []any{}}); err != nil {
		t.Fatal(err)
	}
	if own, _ := e.Get(ctx, owner, "produk", name); len(rows(own["parts"])) != 1 {
		t.Fatalf("rep cleared hidden rows: %v", own["parts"])
	}
	for _, v := range historyPage(t, e, rep, "produk", name) {
		if len(v.Tables) != 0 {
			t.Fatalf("rep sees hidden rows in history: %+v", v.Tables)
		}
	}
	if v := historyPage(t, e, owner, "produk", name); len(v[len(v)-1].Tables) != 1 {
		t.Fatalf("owner history: %+v", v)
	}
}

// N1: a record the uid backfill has not reached has no history, never another record's by name; its next write gives
// it a uid and starts its history.
func TestRecordHistoryBeforeBackfill(t *testing.T) {
	e, owner := approvalSetupFiles(t, historyFiles, "")
	ctx := context.Background()
	old, err := e.Create(ctx, owner, "catatan_produk", map[string]any{"price": 5})
	if err != nil {
		t.Fatal(err)
	}
	name := str(old.Record["name"])
	if err := e.Delete(ctx, owner, "catatan_produk", name); err != nil {
		t.Fatal(err)
	}
	// a row from before the uid, with the deleted record's name
	if _, err := e.DB.Exec(ctx, `alter table r_catatan_produk alter column _rid drop not null`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.DB.Exec(ctx, `insert into r_catatan_produk (org_id, name, price, _rid) values ($1, $2, 7, null)`, owner.Org, name); err != nil {
		t.Fatal(err)
	}
	p, err := e.Versions(ctx, owner, "catatan_produk", name, 0, 10)
	if err != nil || len(p.Data) != 0 || p.UID != "" {
		t.Fatalf("a row without uid shows history: %+v %v", p, err)
	}
	if _, err := e.Update(ctx, owner, "catatan_produk", name, map[string]any{"price": 8}); err != nil {
		t.Fatal(err)
	}
	vs := historyPage(t, e, owner, "catatan_produk", name)
	if len(vs) != 1 || vs[0].Op != "updated" || rawJSON(t, fieldOf(vs[0], "price").Old) != 7.0 {
		t.Fatalf("after the first write: %+v", vs)
	}
}

// N2: thousands of versions hidden from a reader cost a bounded number of rows per request; the page answers next.
func TestRecordHistoryHiddenFlood(t *testing.T) {
	e, owner := approvalSetupFiles(t, historyFiles, "")
	ctx := context.Background()
	rep := Actor{Org: owner.Org, ID: "rep@example.test", UserName: "USR-801", Roles: []string{"sales_rep"}, Human: true}
	res, err := e.Create(ctx, owner, "produk", map[string]any{"produk_name": "Banjir", "cost": 1})
	if err != nil {
		t.Fatal(err)
	}
	name := str(res.Record["name"])
	rid, err := store.RecordRID(ctx, e.DB, owner.Org, "produk", name)
	if err != nil {
		t.Fatal(err)
	}
	for b := 0; b < 20; b++ { // 20,000 updates of the hidden cost only
		vs := make([]store.NewVersion, 1000)
		for i := range vs {
			vs[i] = store.NewVersion{Model: "produk", RID: rid, Name: name, Op: "updated", Actor: owner.ID, ActorKind: "system",
				Changes: json.RawMessage(fmt.Sprintf(`{"fields":{"cost":{"old":%d,"new":%d}}}`, b*1000+i, b*1000+i+1))}
		}
		if err := store.WriteVersions(ctx, e.DB, owner.Org, vs); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	p, err := e.Versions(ctx, rep, "produk", name, 0, 1)
	took := time.Since(start)
	if err != nil || len(p.Data) != 0 || p.Next == nil {
		t.Fatalf("rep page = %+v %v", p, err)
	}
	cur, _ := strconv.ParseInt(*p.Next, 10, 64)
	var scanned int64
	if r, _ := e.DB.Query(ctx, "select count(*) from rk_record_versions where rid = $1::uuid and id >= $2", rid, cur); r != nil {
		scanned = toInt(r.Rows[0][0])
	}
	if scanned > historyReadRows || took > 2*time.Second {
		t.Fatalf("one request scanned %d versions in %v (cap %d)", scanned, took, historyReadRows)
	}
	// following next reaches the created version in bounded steps
	pages := 1
	for p.Next != nil && len(p.Data) == 0 {
		cur, _ := strconv.ParseInt(*p.Next, 10, 64)
		if p, err = e.Versions(ctx, rep, "produk", name, cur, 1); err != nil {
			t.Fatal(err)
		}
		pages++
	}
	if len(p.Data) != 1 || p.Data[0].Op != "created" || pages > 20000/historyReadRows+2 {
		t.Fatalf("after %d pages: %+v", pages, p.Data)
	}
	if o, _ := e.Versions(ctx, owner, "produk", name, 0, 1); len(o.Data) != 1 || o.Next == nil {
		t.Fatalf("owner page: %+v", o)
	}
}

// N4: an action's result leaves like a GET: no incarnation id, no field hidden from the caller.
func TestActionResultRedacted(t *testing.T) {
	files := map[string]string{}
	for k, v := range historyFiles {
		files[k] = v
	}
	files["crm/models/produk.rk"] = historyFiles["crm/models/produk.rk"] + `actions:
  - {name: tandai, label: {id: Tandai}, hook: crm.mark_won}
`
	e, owner := approvalSetupFiles(t, files, "")
	e.Hooks["crm.mark_won"] = func(h *HookCtx) (map[string]any, error) {
		return map[string]any{"record": h.Record, "nested": []any{map[string]any{"copy": copyRecord(h.Record)}}}, nil
	}
	ctx := context.Background()
	rep := Actor{Org: owner.Org, ID: "rep@example.test", UserName: "USR-801", Roles: []string{"sales_rep"}, Human: true}
	res, err := e.Create(ctx, owner, "produk", map[string]any{"produk_name": "P", "cost": 777})
	if err != nil {
		t.Fatal(err)
	}
	out, err := e.RunAction(ctx, rep, "produk", str(res.Record["name"]), "tandai", nil, ActionOpts{})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out.Result)
	if strings.Contains(string(raw), "_rid") { // anywhere, the nested copy included
		t.Fatalf("action result leaks: %s", raw)
	}
	if rec := out.Result["record"].(store.Record); rec["cost"] != nil || rec["produk_name"] != "P" {
		t.Fatalf("record in the result: %v", rec)
	}
}

// R4: an approval-gated action's hook result reaches the approver redacted like RunAction's: no uid anywhere.
func TestApprovedActionResultRedacted(t *testing.T) {
	e, _ := approvalSetup(t, "", convertPolicy)
	e.Hooks["crm.convert_lead"] = func(h *HookCtx) (map[string]any, error) {
		return map[string]any{"record": h.Record, "more": []any{copyRecord(h.Record)}}, nil
	}
	ctx := context.Background()
	out, err := e.RunAction(ctx, rep, "lead", "LEAD-00031", "convert", nil, ActionOpts{})
	if err != nil || !out.Held {
		t.Fatalf("held: %+v %v", out, err)
	}
	d, err := e.Approve(ctx, mgr, out.Approvals[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(d.Action)
	if strings.Contains(string(b), "_rid") || d.Action["record"] == nil {
		t.Fatalf("approved action result: %s", b)
	}
}
