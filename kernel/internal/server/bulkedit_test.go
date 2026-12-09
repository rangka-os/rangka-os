package server

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Inline list editing and bulk field edit (contract 0119).

// bulkItemModel is the catalogue's item with the checks of contract 0111 on rate (a bound and read_only_if), a pattern,
// a field hidden from and one read-only for sales reps, a computed field and a save rule.
const bulkItemModel = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: item
label: {id: Barang}
icon: stock
naming: BRG-{####}
title_field: item_name
fields:
  - {name: item_name, type: data, label: {id: Nama barang}, required: true, in_list: true}
  - {name: uom, type: data, label: {id: Satuan}, default: "'Pcs'", in_list: true}
  - {name: rate, type: currency, label: {id: Harga jual}, in_list: true, max: 10000000, read_only_if: "stock > 500"}
  - {name: stock, type: float, label: {id: Stok}, in_list: true}
  - {name: kode, type: data, label: {id: Kode}, pattern: "[A-Z]{3}-[0-9]{2}"}
  - {name: harga_beli, type: currency, label: {id: Harga beli}, hidden_for: [sales_rep]}
  - {name: catatan, type: data, label: {id: Catatan}, read_only_for: [sales_rep]}
  - {name: nilai, type: currency, label: {id: Nilai stok}, compute: "rate * stock"}
rules:
  - {name: box_minimum, on: save, check: "uom != 'Box' || rate >= 50000", message: {id: Harga per box minimal Rp 50.000}}
`

// bulkMemoModel has a workflow whose second draft state leaves only catatan editable (contract 0107 §4).
const bulkMemoModel = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: memo
label: {id: Memo}
fields:
  - {name: perihal, type: data, label: {id: Perihal}}
  - {name: catatan, type: data, label: {id: Catatan}}
  - name: tahap
    type: select
    label: {id: Tahap}
    options:
      - {value: draft, label: {id: Draft}}
      - {value: dicek, label: {id: Dicek}}
workflow:
  field: tahap
  initial: draft
  states:
    - {name: draft, label: Draft, docstatus: 0}
    - {name: dicek, label: Dicek, docstatus: 0, editable: [catatan]}
  transitions:
    - {name: cek, label: Cek, from: [draft], to: dicek, roles: [owner]}
`

func bulkEnv(t *testing.T) (e, owner, mgr, rep, rep2 *env) {
	t.Helper()
	return approvalEnv(t, func(apps, site string) {
		if err := os.WriteFile(filepath.Join(apps, "core", "models", "item.rk"), []byte(bulkItemModel), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(apps, "crm", "models", "memo.rk"), []byte(bulkMemoModel), 0o644); err != nil {
			t.Fatal(err)
		}
	})
}

func (e *env) sql(q string, args ...any) *pg.Result {
	e.t.Helper()
	res, err := e.s.DB.Query(pg.WithOrg(context.Background(), ""), q, args...)
	if err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
	return res
}

func (e *env) scalar(q string, args ...any) any {
	e.t.Helper()
	res := e.sql(q, args...)
	if len(res.Rows) == 0 {
		return nil
	}
	return res.Rows[0][0]
}

// waitBulk polls a bulk edit until it ends.
func waitBulk(t *testing.T, u *env, id string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		b := u.must(200, "GET", "/api/v1/bulk-edits/"+id, nil).JSON
		switch b["state"] {
		case "done", "cancelled", "failed":
			return b
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("bulk edit %s did not end", id)
	return nil
}

func bulkErrorsByName(b map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, x := range b["errors"].([]any) {
		m := x.(map[string]any)
		out[m["name"].(string)] = m
	}
	return out
}

func issueCode(m map[string]any) string {
	if is, ok := m["issues"].([]any); ok && len(is) > 0 {
		return is[0].(map[string]any)["code"].(string)
	}
	return ""
}

// The acceptance of rangka-os#372: 1,000 records in one job, in several slices, with a result per refused row. The
// refusals come from the record's own save: read_only_if on the stored record and a save rule.
func TestBulkEditThousand(t *testing.T) {
	old := engine.BulkSlice
	engine.BulkSlice = 300 * time.Millisecond // several slices, each handed back to the queue
	t.Cleanup(func() { engine.BulkSlice = old })
	e, owner, _, _, _ := bulkEnv(t)
	e.sql(`insert into r_item (org_id, name, item_name, uom, rate, stock)
		select 'kopi-senja', 'BLK-' || lpad(g::text, 4, '0'), 'Barang ' || g, 'Pcs', 10000, 0 from generate_series(1, 1000) g`)
	e.sql("update r_item set stock = 900 where name in ('BLK-0010', 'BLK-0020', 'BLK-0030')")
	e.sql("update r_item set uom = 'Box' where name in ('BLK-0040', 'BLK-0050')")
	names := make([]any, 0, 1000)
	for i := 1; i <= 1000; i++ {
		names = append(names, fmt.Sprintf("BLK-%04d", i))
	}

	// the value is checked once, before anything is queued
	for _, c := range []struct {
		field string
		value any
		code  string
	}{
		{"rate", "dua ribu", "bad_value"},
		{"rate", 20000000, "max"},
		{"kode", "abc", "pattern"},
		{"item_name", nil, "required"},
		{"item_name", "", "required"},
		{"nilai", 1, "field_not_editable"},
		{"name", "X", "field_not_editable"},
		{"nope", "X", "field_not_editable"},
	} {
		r := owner.do("POST", "/api/v1/bulk-edits", map[string]any{"model": "item", "field": c.field, "value": c.value, "names": names[:2]})
		if r.Status != 422 || get(r.JSON, "errors", 0, "code") != c.code {
			t.Fatalf("%s=%v: %d %s", c.field, c.value, r.Status, r.Body)
		}
	}
	tooMany := append(append([]any{}, names...), "BLK-1001")
	if r := owner.do("POST", "/api/v1/bulk-edits", map[string]any{"model": "item", "field": "rate", "value": 1, "names": tooMany}); r.Status != 422 ||
		get(r.JSON, "errors", 0, "code") != "too_many_records" {
		t.Fatalf("1,001 names: %d %s", r.Status, r.Body)
	}
	if r := owner.do("POST", "/api/v1/bulk-edits", map[string]any{"model": "item", "field": "rate", "value": 1, "names": names[:1], "where": map[string]any{}}); r.Status != 400 {
		t.Fatalf("names and where: %d %s", r.Status, r.Body)
	}
	if r := owner.do("POST", "/api/v1/bulk-edits", map[string]any{"model": "item", "field": "rate", "value": 1}); r.Status != 400 {
		t.Fatalf("no selection: %d %s", r.Status, r.Body)
	}
	if n := e.scalar("select count(*) from rk_bulk_edits"); n != int64(0) {
		t.Fatalf("a refused request stored %v bulk edits", n)
	}

	r := owner.must(202, "POST", "/api/v1/bulk-edits", map[string]any{"model": "item", "field": "rate", "value": 27500, "names": names})
	id := r.JSON["id"].(string)
	if !strings.HasPrefix(id, "blk_") || r.Header.Get("Location") != "/api/v1/bulk-edits/"+id || r.JSON["total"] != float64(1000) || r.JSON["can_cancel"] != true {
		t.Fatalf("start: %v %s", r.Header, r.Body)
	}
	// one running bulk edit per person
	if b := owner.do("POST", "/api/v1/bulk-edits", map[string]any{"model": "item", "field": "uom", "value": "Kg", "names": names[:1]}); b.Status != 409 ||
		get(b.JSON, "error", "code") != "bulk_edit_busy" {
		t.Fatalf("second while running: %d %s", b.Status, b.Body)
	}
	b := waitBulk(t, owner, id)
	if b["state"] != "done" || b["done"] != float64(1000) || b["updated"] != float64(995) || b["failed"] != float64(5) || b["skipped"] != float64(0) ||
		b["can_cancel"] != false || b["finished_at"] == nil || b["value"] != float64(27500) {
		t.Fatalf("result: %v", b)
	}
	errs := bulkErrorsByName(b)
	for _, n := range []string{"BLK-0010", "BLK-0020", "BLK-0030"} {
		if errs[n]["status"] != float64(422) || errs[n]["code"] != "validation" || issueCode(errs[n]) != "read_only" ||
			errs[n]["message"] != "Harga jual tidak bisa diubah saat ini" {
			t.Fatalf("%s: %v", n, errs[n])
		}
	}
	for _, n := range []string{"BLK-0040", "BLK-0050"} {
		if errs[n]["status"] != float64(422) || errs[n]["message"] != "Harga per box minimal Rp 50.000" {
			t.Fatalf("%s: %v", n, errs[n])
		}
	}
	if n := e.scalar("select count(*) from r_item where name like 'BLK-%' and rate = 27500"); n != int64(995) {
		t.Fatalf("%v items carry the new rate", n)
	}
	if n := e.scalar("select count(*) from rk_jobs where kind = 'bulk_edit' and state = 'completed'"); n != int64(1) {
		t.Fatalf("%v completed bulk_edit jobs", n)
	}
	// every edit is the record's own save: its history version, by the person, through the queue
	if n := e.scalar("select count(*) from rk_record_versions where model = 'item' and name like 'BLK-%' and via = 'job' and actor = 'ceo@saga.co.id'"); n != int64(995) {
		t.Fatalf("%v versions by the owner via job", n)
	}
	if n := e.scalar("select count(*) from rk_audit where kind in ('bulk_edit.started', 'bulk_edit.finished') and target = 'item'"); n != int64(2) {
		t.Fatalf("%v bulk edit audit entries", n)
	}
	if s := fmt.Sprint(e.scalar("select data::text from rk_audit where kind = 'bulk_edit.started'")); strings.Contains(s, "27500") {
		t.Fatalf("the audit carries the value: %s", s)
	}
	ns := noticesOfKind(t, owner, engine.BulkEditNoticeKind)
	if len(ns) != 1 || ns[0]["title"] != "Ubah massal barang selesai" || ns[0]["text"] != "Harga jual diubah di 995 data, 5 gagal." ||
		ns[0]["link"] != "/app/#/ubah-massal/"+id || ns[0]["severity"] != "info" {
		t.Fatalf("finished notice: %v", ns)
	}
	l := owner.must(200, "GET", "/api/v1/bulk-edits?model=item", nil).JSON
	if len(l["data"].([]any)) != 1 || get(l, "data", 0, "id") != id {
		t.Fatalf("list: %v", l)
	}
	if _, has := get(l, "data", 0).(map[string]any)["errors"]; has {
		t.Fatalf("the list carries errors: %v", l)
	}
	if l := owner.must(200, "GET", "/api/v1/bulk-edits?model=deal", nil).JSON; len(l["data"].([]any)) != 0 {
		t.Fatalf("list of another model: %v", l)
	}
	owner.must(409, "POST", "/api/v1/bulk-edits/"+id+"/cancel", nil)

	// inline: the form's PATCH, with the same read_only_if on the stored record
	pr := owner.do("PATCH", "/api/v1/r/item/BLK-0010", map[string]any{"rate": 30000})
	if pr.Status != 422 || get(pr.JSON, "errors", 0, "code") != "read_only" {
		t.Fatalf("inline patch: %d %s", pr.Status, pr.Body)
	}
	owner.must(200, "PATCH", "/api/v1/r/item/BLK-0011", map[string]any{"rate": 30000})
}

// Who may edit what: list-editable fields per caller, drafts only, row scope and conditional grants decided by each
// record's save, a workflow state's edit rights, people only, and nobody reads another person's bulk edit.
func TestBulkEditRulesAndScope(t *testing.T) {
	e, owner, mgr, rep, _ := bulkEnv(t)
	e.sql(`insert into r_item (org_id, name, item_name, uom, rate, stock) values ('kopi-senja', 'BLK-0001', 'A', 'Pcs', 1, 0), ('kopi-senja', 'BLK-0002', 'B', 'Pcs', 1, 0)`)
	two := []any{"BLK-0001", "BLK-0002"}

	// hidden from the rep, read-only for the rep, a table, a computed and a read-only field, the workflow field
	for _, c := range []struct {
		u            *env
		model, field string
	}{
		{rep, "item", "harga_beli"}, {rep, "item", "catatan"}, {owner, "sales_invoice", "items"}, {owner, "sales_invoice", "grand_total"},
		{owner, "sales_invoice", "paid_amount"}, {owner, "memo", "tahap"},
	} {
		r := c.u.do("POST", "/api/v1/bulk-edits", map[string]any{"model": c.model, "field": c.field, "value": "1", "names": two})
		if r.Status != 422 || get(r.JSON, "errors", 0, "code") != "field_not_editable" {
			t.Fatalf("%s.%s: %d %s", c.model, c.field, r.Status, r.Body)
		}
		if c.field == "harga_beli" && strings.Contains(string(r.Body), "Harga beli") {
			t.Fatalf("a hidden field's label: %s", r.Body)
		}
	}
	owner.must(404, "POST", "/api/v1/bulk-edits", map[string]any{"model": "nope", "field": "x", "value": 1, "names": two})
	owner.must(404, "POST", "/api/v1/bulk-edits", map[string]any{"model": "sales_invoice_item", "field": "qty", "value": 1, "names": two})

	// a token is not a person
	tok := e.userEnv("ceo@saga.co.id", "rangka-demo")
	tok.token = tok.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "cli"}).JSON["token"].(string)
	if r := tok.do("POST", "/api/v1/bulk-edits", map[string]any{"model": "item", "field": "uom", "value": "Kg", "names": two}); r.Status != 403 ||
		get(r.JSON, "error", "code") != "session_required" {
		t.Fatalf("token: %d %s", r.Status, r.Body)
	}

	// drafts only: a submitted invoice is refused under its row lock; where takes drafts alone
	inv := func() string {
		return owner.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0012", "outlet": "OUT-01",
			"items": []any{map[string]any{"item": "BRG-0044", "qty": 1}}}).JSON["name"].(string)
	}
	d1, d2 := inv(), inv()
	sub := owner.must(200, "POST", "/api/v1/r/sales_invoice/"+d2+"/submit", map[string]any{"force": true}).JSON["name"].(string)
	id := owner.must(202, "POST", "/api/v1/bulk-edits", map[string]any{"model": "sales_invoice", "field": "notes", "value": "Terima kasih", "names": []any{d1, sub}}).JSON["id"].(string)
	b := waitBulk(t, owner, id)
	errs := bulkErrorsByName(b)
	if b["updated"] != float64(1) || b["failed"] != float64(1) || errs[sub]["status"] != float64(409) || errs[sub]["code"] != "not_draft" {
		t.Fatalf("drafts only: %v", b)
	}
	if v := e.scalar("select notes from r_sales_invoice where name = $1", d1); v != "Terima kasih" {
		t.Fatalf("draft notes: %v", v)
	}
	drafts := e.scalar("select count(*) from r_sales_invoice where docstatus = 0 and customer = 'CUST-0012'").(int64)
	w := owner.must(202, "POST", "/api/v1/bulk-edits", map[string]any{"model": "sales_invoice", "field": "notes", "value": "Lunas tunai",
		"where": map[string]any{"filter": "customer == 'CUST-0012'"}}).JSON
	if w["total"] != float64(drafts) {
		t.Fatalf("where: total %v, %d drafts", w["total"], drafts)
	}
	if b := waitBulk(t, owner, w["id"].(string)); b["failed"] != float64(0) || b["updated"] != float64(drafts) {
		t.Fatalf("where result: %v", b)
	}
	if r := owner.do("POST", "/api/v1/bulk-edits", map[string]any{"model": "sales_invoice", "field": "notes", "value": "x",
		"where": map[string]any{"filter": "customer == 'NOPE'"}}); r.Status != 422 || get(r.JSON, "errors", 0, "code") != "no_records" {
		t.Fatalf("where without records: %d %s", r.Status, r.Body)
	}

	// a workflow state's edit rights (0107 §4): dicek leaves only catatan editable
	m1 := get(owner.must(201, "POST", "/api/v1/r/memo", map[string]any{"perihal": "A"}).JSON, "name").(string)
	m2 := get(owner.must(201, "POST", "/api/v1/r/memo", map[string]any{"perihal": "B"}).JSON, "name").(string)
	owner.must(200, "POST", "/api/v1/r/memo/"+m2+"/transition", map[string]any{"transition": "cek"})
	id = owner.must(202, "POST", "/api/v1/bulk-edits", map[string]any{"model": "memo", "field": "perihal", "value": "Baru", "names": []any{m1, m2}}).JSON["id"].(string)
	b = waitBulk(t, owner, id)
	errs = bulkErrorsByName(b)
	direct := owner.do("PATCH", "/api/v1/r/memo/"+m2, map[string]any{"perihal": "Baru"})
	if b["updated"] != float64(1) || errs[m2]["status"] != float64(direct.Status) || errs[m2]["code"] != get(direct.JSON, "error", "code") || errs[m2]["code"] != "state_locked" {
		t.Fatalf("workflow state: %v / %d %s", b, direct.Status, direct.Body)
	}

	// row scope and the write grant's if: (a rep writes only their own deals), answered as the rep's PATCH would be
	id = rep.must(202, "POST", "/api/v1/bulk-edits", map[string]any{"model": "deal", "field": "source", "value": "Pameran", "names": []any{"DEAL-00011", "DEAL-00012"}}).JSON["id"].(string)
	b = waitBulk(t, rep, id)
	errs = bulkErrorsByName(b)
	direct = rep.do("PATCH", "/api/v1/r/deal/DEAL-00012", map[string]any{"source": "Pameran"})
	if b["updated"] != float64(1) || b["failed"] != float64(1) || errs["DEAL-00012"]["status"] != float64(direct.Status) ||
		errs["DEAL-00012"]["code"] != get(direct.JSON, "error", "code") || errs["DEAL-00012"]["message"] != get(direct.JSON, "error", "message") {
		t.Fatalf("row scope: %v / %d %s", b, direct.Status, direct.Body)
	}
	if v := e.scalar("select source from r_deal where name = 'DEAL-00012'"); v == "Pameran" {
		t.Fatal("the rep changed someone else's deal")
	}

	// nobody else reads or cancels a bulk edit, the owner included
	mgr.must(404, "GET", "/api/v1/bulk-edits/"+id, nil)
	owner.must(404, "GET", "/api/v1/bulk-edits/"+id, nil)
	owner.must(404, "POST", "/api/v1/bulk-edits/"+id+"/cancel", nil)
	if l := mgr.must(200, "GET", "/api/v1/bulk-edits", nil).JSON; len(l["data"].([]any)) != 0 {
		t.Fatalf("manager's list: %v", l)
	}
	owner.must(404, "GET", "/api/v1/bulk-edits/blk_nope", nil)
}

// holdQueue keeps jobs instead of running them, so a test runs the slices itself.
type holdQueue struct{ n int64 }

func (q *holdQueue) Enqueue(context.Context, pg.Querier, string, string, map[string]any, engine.EnqueueOpts) (int64, error) {
	q.n++
	return q.n, nil
}

// Slices run as the person's membership is now: a demoted member gets their new grants, one who left stops it;
// cancel and a job that gives up end it with the rest skipped.
func TestBulkEditSlicesAndMembership(t *testing.T) {
	e, owner, mgr, _, rep2 := bulkEnv(t)
	saved := e.s.Engine.Queue
	e.s.Engine.Queue = &holdQueue{}
	t.Cleanup(func() { e.s.Engine.Queue = saved })
	ctx := context.Background()
	slice := func(id string, d time.Duration) bool {
		t.Helper()
		more, err := e.s.Engine.RunBulkEditSlice(ctx, "kopi-senja", id, time.Now().Add(d))
		if err != nil {
			t.Fatal(err)
		}
		return more
	}

	// the manager starts on two deals: theirs and a rep's; demoted to rep before it runs, only their own is edited
	id := mgr.must(202, "POST", "/api/v1/bulk-edits", map[string]any{"model": "deal", "field": "source", "value": "Rujukan", "names": []any{"DEAL-00012", "DEAL-00011"}}).JSON["id"].(string)
	if !slice(id, 0) { // no time: nothing done, more left
		t.Fatal("a slice without time finished")
	}
	if b := mgr.must(200, "GET", "/api/v1/bulk-edits/"+id, nil).JSON; b["state"] != "running" || b["done"] != float64(0) || b["started_at"] == nil {
		t.Fatalf("after an empty slice: %v", b)
	}
	e.sql("update rk_members set role = 'sales_rep' where user_id = (select id from rk_users where email = 'manager@kopisenja.id')")
	if slice(id, time.Minute) {
		t.Fatal("more after the last record")
	}
	b := mgr.must(200, "GET", "/api/v1/bulk-edits/"+id, nil).JSON
	if b["state"] != "done" || b["updated"] != float64(1) || b["failed"] != float64(1) || bulkErrorsByName(b)["DEAL-00011"] == nil {
		t.Fatalf("demoted: %v", b)
	}

	// a member who left: every record left fails with not_member
	id = rep2.must(202, "POST", "/api/v1/bulk-edits", map[string]any{"model": "item", "field": "uom", "value": "Lusin", "names": []any{"BRG-0044", "BRG-0045"}}).JSON["id"].(string)
	if err := auth.RemoveMember(ctx, e.s.DB, "kopi-senja", userID(t, e, "rep2@kopisenja.id")); err != nil {
		t.Fatal(err)
	}
	slice(id, time.Minute)
	b0, _ := e.s.Engine.GetBulkEdit(ctx, engine.Actor{Org: "kopi-senja", ID: "rep2@kopisenja.id"}, id)
	if b0.State != "done" || b0.Failed != 2 || b0.Updated != 0 || len(*b0.Errors) != 2 {
		t.Fatalf("member left: %+v", b0)
	}
	if v := e.scalar("select uom from r_item where name = 'BRG-0044'"); v == "Lusin" {
		t.Fatal("edited for someone who left")
	}

	// cancel between slices: the rest skipped, told at once, a second cancel is 409, a later slice does nothing
	id = owner.must(202, "POST", "/api/v1/bulk-edits", map[string]any{"model": "item", "field": "uom", "value": "Lusin", "names": []any{"BRG-0044", "BRG-0045"}}).JSON["id"].(string)
	slice(id, 0)
	c := owner.must(200, "POST", "/api/v1/bulk-edits/"+id+"/cancel", nil).JSON
	if c["state"] != "cancelled" || c["skipped"] != float64(2) || c["can_cancel"] != false {
		t.Fatalf("cancel: %v", c)
	}
	owner.must(409, "POST", "/api/v1/bulk-edits/"+id+"/cancel", nil)
	if slice(id, time.Minute) {
		t.Fatal("a cancelled bulk edit ran on")
	}
	if v := e.scalar("select uom from r_item where name = 'BRG-0044'"); v == "Lusin" {
		t.Fatal("a cancelled bulk edit edited")
	}
	ns := noticesOfKind(t, owner, engine.BulkEditNoticeKind)
	if len(ns) != 1 || ns[0]["title"] != "Ubah massal barang dibatalkan" || ns[0]["text"] != "Satuan diubah di 0 data, 2 dilewati." {
		t.Fatalf("cancel notice: %v", ns)
	}

	// a job that gave up ends the bulk edit failed
	id = owner.must(202, "POST", "/api/v1/bulk-edits", map[string]any{"model": "item", "field": "uom", "value": "Kg", "names": []any{"BRG-0044"}}).JSON["id"].(string)
	if err := e.s.Engine.FailBulkEdit(ctx, "kopi-senja", id); err != nil {
		t.Fatal(err)
	}
	if b := owner.must(200, "GET", "/api/v1/bulk-edits/"+id, nil).JSON; b["state"] != "failed" || b["skipped"] != float64(1) {
		t.Fatalf("failed: %v", b)
	}
	// three open bulk edits per organisation
	for _, u := range []*env{owner, mgr} {
		u.must(202, "POST", "/api/v1/bulk-edits", map[string]any{"model": "item", "field": "uom", "value": "Kg", "names": []any{"BRG-0044"}})
	}
	e.sql("update rk_bulk_edits set created_by = 'someone@else.id' where state = 'queued' and created_by = 'ceo@saga.co.id'")
	owner.must(202, "POST", "/api/v1/bulk-edits", map[string]any{"model": "item", "field": "uom", "value": "Kg", "names": []any{"BRG-0044"}})
	e.sql("update rk_bulk_edits set created_by = 'other@else.id' where state = 'queued' and created_by = 'ceo@saga.co.id'")
	if r := owner.do("POST", "/api/v1/bulk-edits", map[string]any{"model": "item", "field": "uom", "value": "Kg", "names": []any{"BRG-0044"}}); r.Status != 409 ||
		get(r.JSON, "error", "message") != "Masih ada 3 ubah massal yang berjalan di organisasi ini." {
		t.Fatalf("fourth in the organisation: %d %s", r.Status, r.Body)
	}
}

// Contract 0114 §5.2 over contract 0119's routes: a sales rep limited to the office network starts, reads and cancels
// bulk edits from the office only.
func TestIPAllowlistCoversBulkEdit(t *testing.T) {
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	_, owner, _, rep, _ := bulkEnv(t)
	office := http.Header{"X-Forwarded-For": {"10.20.30.40"}}
	home := http.Header{"X-Forwarded-For": {"203.0.113.7"}}
	owner.must(200, "PUT", "/api/v1/ip-allowlist", map[string]any{"roles": map[string]any{"sales_rep": []any{"10.20.0.0/16"}}})
	rep.hdr = office
	id := rep.must(202, "POST", "/api/v1/bulk-edits", map[string]any{"model": "deal", "field": "source", "value": "Kantor", "names": []any{"DEAL-00011"}}).JSON["id"].(string)
	rep.hdr = home
	for _, rt := range [][2]string{{"POST", "/api/v1/bulk-edits"}, {"GET", "/api/v1/bulk-edits"}, {"GET", "/api/v1/bulk-edits/" + id}, {"POST", "/api/v1/bulk-edits/" + id + "/cancel"}} {
		var body any
		if rt[0] == "POST" {
			body = map[string]any{"model": "deal", "field": "source", "value": "Rumah", "names": []any{"DEAL-00011"}}
		}
		if r := rep.do(rt[0], rt[1], body); r.Status != 403 || get(r.JSON, "error", "code") != "ip_not_allowed" {
			t.Fatalf("%s %s at home: %d %s", rt[0], rt[1], r.Status, r.Body)
		}
	}
	rep.hdr = office
	rep.must(200, "GET", "/api/v1/bulk-edits/"+id, nil)
}
