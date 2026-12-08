package engine

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// trashFiles adds to historyFiles a model that opts out of Sampah (contract 0104 §8).
func trashFiles() map[string]string {
	files := map[string]string{}
	for k, v := range historyFiles {
		files[k] = v
	}
	files["crm/models/catatan_sementara.rk"] = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: catatan_sementara
label: {id: Catatan sementara}
naming: CTS-{#####}
trash: false
fields:
  - {name: note, type: data, label: {id: Catatan}}
`
	files["crm/models/staf.rk"] = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: staf
label: {id: Staf}
naming: STF-{####}
title_field: nama
fields:
  - {name: nama, type: data, label: {id: Nama}}
  - {name: atasan, type: link, to: staf, label: {id: Atasan}}
`
	files["crm/models/pesanan_baris.rk"] = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: pesanan_baris
label: {id: Baris pesanan}
is_child: true
fields:
  - {name: barang, type: data, label: {id: Barang}}
  - {name: harga_beli, type: int, label: {id: Harga beli}, hidden_for: [sales_rep]}
`
	files["crm/models/pemasok.rk"] = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: pemasok
label: {id: Pemasok}
naming: PMS-{####}
fields:
  - {name: nama, type: data, label: {id: Nama}}
`
	files["crm/models/pesanan.rk"] = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: pesanan
label: {id: Pesanan}
naming: PSN-{####}
fields:
  - {name: nama, type: data, label: {id: Nama}}
  - {name: pemasok, type: link, to: pemasok, label: {id: Pemasok}, hidden_for: [sales_rep]}
  - {name: kode, type: int, label: {id: Kode internal}, hidden_for: [sales_rep]}
  - {name: baris, type: table, of: pesanan_baris, label: {id: Baris}}
permissions:
  - {role: sales_rep, read: true, create: true, write: true, delete: true}
`
	return files
}

func trashCount(t *testing.T, e *Engine, model, name string) int64 {
	t.Helper()
	res, err := e.DB.Query(context.Background(), "select count(*) from rk_deleted_records where model = $1 and name = $2", model, name)
	if err != nil {
		t.Fatal(err)
	}
	return toInt(res.Rows[0][0])
}

func trashUID(t *testing.T, e *Engine, a Actor, model, name string) string {
	t.Helper()
	p, err := e.TrashList(context.Background(), a, TrashQuery{Model: model, Q: name})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range p.Data {
		if it.Name == name {
			return it.UID
		}
	}
	t.Fatalf("%s %s is not in Sampah for %s: %+v", model, name, a.ID, p.Data)
	return ""
}

func statusCode(err error) string {
	var se *StatusError
	if errors.As(err, &se) {
		return se.Code
	}
	return ""
}

// The acceptance round trip (contract 0104 §2–§4): a record with child rows and attachments is deleted into Sampah and
// restored under its name and uid, with its rows, its attachment rows (same ids) and its history read on.
func TestTrashRestoreRoundTrip(t *testing.T) {
	e, owner := approvalSetupFiles(t, trashFiles(), "")
	ctx := WithSource(context.Background(), Source{Via: "api"})
	res, err := e.Create(ctx, owner, "produk", map[string]any{"produk_name": "Kopi susu", "price": 18000, "cost": 7000, "pin": "4321",
		"parts": []any{map[string]any{"part": "Susu", "qty": 1, "cost": 4000}, map[string]any{"part": "Kopi", "qty": 2, "cost": 3000}}})
	if err != nil {
		t.Fatal(err)
	}
	name := str(res.Record["name"])
	before, err := e.Get(ctx, owner, "produk", name)
	if err != nil {
		t.Fatal(err)
	}
	ridBefore, err := store.RecordRID(ctx, e.DB, owner.Org, "produk", name)
	if err != nil {
		t.Fatal(err)
	}
	att := &store.Attachment{Org: owner.Org, Model: "produk", Record: name, Filename: "foto.jpg", ContentType: "image/jpeg", Size: 12, SHA256: "ab12", CreatedBy: owner.ID}
	if err := store.InsertAttachment(ctx, e.DB, att); err != nil {
		t.Fatal(err)
	}

	gone, err := e.DeleteRecord(ctx, owner, "produk", name)
	if err != nil || len(gone) != 0 {
		t.Fatalf("delete: deleted for good %v, %v", gone, err)
	}
	if _, err := e.Get(ctx, owner, "produk", name); err == nil {
		t.Fatal("a deleted record is still readable")
	}
	if l, _ := store.ListAttachments(ctx, e.DB, owner.Org, "produk", name); len(l) != 0 {
		t.Fatalf("attachment rows stayed on the deleted name: %+v", l)
	}
	if n, err := store.CountBlobRefs(ctx, e.DB, owner.Org, "ab12"); err != nil || n != 1 {
		t.Fatalf("the bin entry must keep its blob referenced: %d, %v", n, err)
	}
	uid := trashUID(t, e, owner, "produk", name)
	if uid != ridBefore {
		t.Fatalf("bin entry uid %s, record uid was %s", uid, ridBefore)
	}
	item, err := e.TrashGet(ctx, owner, "produk", uid)
	if err != nil {
		t.Fatal(err)
	}
	if item.Title != "Kopi susu" || item.Attachments != 1 || len(item.Files) != 1 || item.Files[0].ID != att.ID || !item.CanRestore || !item.CanPurge {
		t.Fatalf("entry: %+v", item)
	}
	if rows := rows(item.Record["parts"]); len(rows) != 2 {
		t.Fatalf("entry record lost its child rows: %+v", item.Record)
	}
	if _, ok := item.Record[store.RIDKey]; ok {
		t.Fatal("the record uid leaked into the entry's record")
	}

	back, err := e.Restore(ctx, owner, "produk", uid)
	if err != nil {
		t.Fatal(err)
	}
	if str(back.Record["name"]) != name {
		t.Fatalf("restored as %v, want %s", back.Record["name"], name)
	}
	after, err := e.Get(ctx, owner, "produk", name)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"produk_name", "pin", "created_by", "created_at"} {
		if str(after[k]) != str(before[k]) {
			t.Errorf("%s: %v after restore, %v before", k, after[k], before[k])
		}
	}
	for _, k := range []string{"price", "cost", "margin"} {
		if str(after[k]) != str(before[k]) {
			t.Errorf("%s: %v after restore, %v before", k, after[k], before[k])
		}
	}
	br, ar := rows(before["parts"]), rows(after["parts"])
	if len(ar) != 2 {
		t.Fatalf("restored rows: %+v", ar)
	}
	for i := range br {
		if str(ar[i]["name"]) != str(br[i]["name"]) || str(ar[i]["part"]) != str(br[i]["part"]) || str(ar[i]["cost"]) != str(br[i]["cost"]) {
			t.Errorf("row %d: %+v after, %+v before", i, ar[i], br[i])
		}
	}
	if rid, _ := store.RecordRID(ctx, e.DB, owner.Org, "produk", name); rid != ridBefore {
		t.Fatalf("restored uid %s, want %s", rid, ridBefore)
	}
	l, _ := store.ListAttachments(ctx, e.DB, owner.Org, "produk", name)
	if len(l) != 1 || l[0].ID != att.ID || l[0].Filename != "foto.jpg" {
		t.Fatalf("attachments after restore: %+v", l)
	}
	if trashCount(t, e, "produk", name) != 0 {
		t.Fatal("the entry stayed in Sampah after the restore")
	}
	// the history reads on under the same uid: created, deleted, restored
	vs := historyPage(t, e, owner, "produk", name)
	var ops []string
	for _, v := range vs {
		ops = append(ops, v.Op)
	}
	if len(ops) != 3 || ops[0] != "restored" || ops[1] != "deleted" || ops[2] != "created" {
		t.Fatalf("history after restore: %v", ops)
	}
	// it can be deleted and restored again
	if err := e.Delete(ctx, owner, "produk", name); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Restore(ctx, owner, "produk", uid); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.ListAudit(ctx, e.DB, store.AuditFilter{Orgs: []string{owner.Org}, Kind: "record.restored"}); len(got) != 2 {
		t.Fatalf("record.restored audit entries: %d", len(got))
	}
}

// A restore is refused when the name was used again (409 name_taken) or a link target is gone (409 link_gone), and the
// entry stays in Sampah (contract 0104 §4).
func TestTrashRestoreRefused(t *testing.T) {
	e, owner := approvalSetupFiles(t, trashFiles(), "")
	ctx := context.Background()
	m := e.Reg().Model("produk")

	res, err := e.Create(ctx, owner, "produk", map[string]any{"produk_name": "Teh", "price": 8000})
	if err != nil {
		t.Fatal(err)
	}
	name := str(res.Record["name"])
	if err := e.Delete(ctx, owner, "produk", name); err != nil {
		t.Fatal(err)
	}
	uid := trashUID(t, e, owner, "produk", name)
	if err := store.Insert(ctx, e.DB, e.Reg(), owner.Org, m, store.Record{"name": name, "produk_name": "Teh baru"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Restore(ctx, owner, "produk", uid); statusCode(err) != "name_taken" {
		t.Fatalf("restore over a reused name: %v", err)
	}
	if trashCount(t, e, "produk", name) != 1 {
		t.Fatal("a refused restore must leave the entry in Sampah")
	}

	// a note links to a product; the note is deleted, then the product: the note cannot come back alone
	p, err := e.Create(ctx, owner, "produk", map[string]any{"produk_name": "Roti", "price": 5000})
	if err != nil {
		t.Fatal(err)
	}
	prd := str(p.Record["name"])
	n, err := e.Create(ctx, owner, "catatan_produk", map[string]any{"produk": prd, "price": 5000})
	if err != nil {
		t.Fatal(err)
	}
	note := str(n.Record["name"])
	if err := e.Delete(ctx, owner, "produk", prd); statusCode(err) != "linked" {
		t.Fatalf("a linked product must not be deletable: %v", err)
	}
	if err := e.Delete(ctx, owner, "catatan_produk", note); err != nil {
		t.Fatal(err)
	}
	if err := e.Delete(ctx, owner, "produk", prd); err != nil {
		t.Fatal(err)
	}
	noteUID := trashUID(t, e, owner, "catatan_produk", note)
	_, err = e.Restore(ctx, owner, "catatan_produk", noteUID)
	var se *StatusError
	if !errors.As(err, &se) || se.Code != "link_gone" || se.Status != 409 {
		t.Fatalf("restore with a gone link target: %v", err)
	}
	if trashCount(t, e, "catatan_produk", note) != 1 {
		t.Fatal("a refused restore must leave the entry in Sampah")
	}
	// restoring the product first lets the note come back
	if _, err := e.Restore(ctx, owner, "produk", trashUID(t, e, owner, "produk", prd)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Restore(ctx, owner, "catatan_produk", noteUID); err != nil {
		t.Fatal(err)
	}
}

// Sampah shows a person only what they could have read, masked by their current field rules; restore needs the
// delete grant, purge the owner (contract 0104 §4–§6).
func TestTrashVisibilityAndPermissions(t *testing.T) {
	e, owner := approvalSetupFiles(t, trashFiles(), "")
	ctx := context.Background()
	rep := Actor{Org: owner.Org, ID: "rep@example.test", UserName: "USR-801", Roles: []string{"sales_rep"}, Human: true}
	mk := func(nm string) string {
		res, err := e.Create(ctx, owner, "produk", map[string]any{"produk_name": nm, "price": 10000, "cost": 6000, "cost_note": "rahasia dapur",
			"parts": []any{map[string]any{"part": "Gula", "qty": 1, "cost": 500}}})
		if err != nil {
			t.Fatal(err)
		}
		n := str(res.Record["name"])
		if err := e.Delete(ctx, owner, "produk", n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	open, secret := mk("Biasa"), mk("Rahasia")
	p, err := e.TrashList(ctx, rep, TrashQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Data) != 1 || p.Data[0].Name != open {
		t.Fatalf("rep sees %+v, want only %s", p.Data, open)
	}
	if p.Data[0].CanRestore || p.Data[0].CanPurge {
		t.Fatalf("rep has no delete grant and is not the owner: %+v", p.Data[0])
	}
	if p.RetentionDays != 30 {
		t.Fatalf("default retention %d", p.RetentionDays)
	}
	uid := p.Data[0].UID
	item, err := e.TrashGet(ctx, rep, "produk", uid)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := item.Record["cost"]; ok {
		t.Fatalf("a hidden field leaked: %+v", item.Record)
	}
	if _, ok := item.Record["cost_note"]; ok {
		t.Fatalf("a hidden field leaked: %+v", item.Record)
	}
	for _, r := range rows(item.Record["parts"]) {
		if _, ok := r["cost"]; ok {
			t.Fatalf("a hidden child field leaked: %+v", r)
		}
	}
	if str(item.Record["produk_name"]) != "Biasa" {
		t.Fatalf("visible field missing: %+v", item.Record)
	}
	secretUID := trashUID(t, e, owner, "produk", secret)
	if _, err := e.TrashGet(ctx, rep, "produk", secretUID); statusCode(err) != "not_found" {
		t.Fatalf("an entry the rep could not read must be 404: %v", err)
	}
	if _, err := e.Restore(ctx, rep, "produk", secretUID); statusCode(err) != "not_found" {
		t.Fatalf("restoring an entry the rep cannot see: %v", err)
	}
	var pe *PermissionError
	if _, err := e.Restore(ctx, rep, "produk", uid); !errors.As(err, &pe) {
		t.Fatalf("restore without the delete grant: %v", err)
	}
	if _, err := e.PurgeTrash(ctx, rep, "produk", uid); !errors.As(err, &pe) {
		t.Fatalf("purge by a non-owner: %v", err)
	}
	// a search cannot probe a hidden field: cost_note is not searched, the title is
	if p, _ := e.TrashList(ctx, rep, TrashQuery{Q: "rahasia dapur"}); len(p.Data) != 0 {
		t.Fatalf("search matched a hidden value: %+v", p.Data)
	}
	if p, _ := e.TrashList(ctx, rep, TrashQuery{Q: "bias"}); len(p.Data) != 1 {
		t.Fatalf("search by title: %+v", p.Data)
	}
	// the owner purges: the entry goes and its attachments are handed back for blob clean-up
	atts, err := e.PurgeTrash(ctx, owner, "produk", uid)
	if err != nil || len(atts) != 0 {
		t.Fatalf("purge: %v %v", atts, err)
	}
	if trashCount(t, e, "produk", open) != 0 {
		t.Fatal("purged entry still there")
	}
	if _, err := e.Restore(ctx, owner, "produk", uid); statusCode(err) != "not_found" {
		t.Fatalf("restore after purge: %v", err)
	}
	if got, _ := store.ListAudit(ctx, e.DB, store.AuditFilter{Orgs: []string{owner.Org}, Kind: "trash.purged"}); len(got) != 1 {
		t.Fatalf("trash.purged audit entries: %d", len(got))
	}
}

// A model with trash: false deletes for good; append_only ledgers have no bin (contract 0104 §8).
func TestTrashOptOut(t *testing.T) {
	e, owner := approvalSetupFiles(t, trashFiles(), "")
	ctx := context.Background()
	if m := e.Reg().Model("catatan_sementara"); m.Trash {
		t.Fatal("trash: false not read")
	}
	if m := e.Reg().Model("produk_part"); m.Trash {
		t.Fatal("a child model keeps no bin of its own")
	}
	res, err := e.Create(ctx, owner, "catatan_sementara", map[string]any{"note": "x"})
	if err != nil {
		t.Fatal(err)
	}
	name := str(res.Record["name"])
	gone, err := e.DeleteRecord(ctx, owner, "catatan_sementara", name)
	if err != nil || len(gone) != 1 || gone[0].Name != name {
		t.Fatalf("delete without a bin: deleted for good %v, %v", gone, err)
	}
	if trashCount(t, e, "catatan_sementara", name) != 0 {
		t.Fatal("a trash: false model wrote a bin entry")
	}
}

// A cancelled document comes back cancelled, without its rules or recompute (contract 0104 §4).
func TestTrashRestoreCancelledDocument(t *testing.T) {
	e, owner := approvalSetupFiles(t, trashFiles(), "")
	ctx := context.Background()
	name := newInvoice(t, e, owner)
	sub, err := e.Submit(ctx, owner, "sales_invoice", name, true)
	if err != nil {
		t.Fatal(err)
	}
	name = str(sub.Record["name"])
	if err := e.Delete(ctx, owner, "sales_invoice", name); statusCode(err) != "immutable" {
		t.Fatalf("a submitted document must not reach Sampah: %v", err)
	}
	if _, err := e.Cancel(ctx, owner, "sales_invoice", name); err != nil {
		t.Fatal(err)
	}
	if err := e.Delete(ctx, owner, "sales_invoice", name); err != nil {
		t.Skipf("the cancelled invoice cannot be deleted in this catalogue: %v", err)
	}
	back, err := e.Restore(ctx, owner, "sales_invoice", trashUID(t, e, owner, "sales_invoice", name))
	if err != nil {
		t.Fatal(err)
	}
	if toInt(back.Record["docstatus"]) != 2 || str(back.Record["name"]) != name {
		t.Fatalf("restored cancelled invoice: %+v", back.Record)
	}
	got, err := e.Get(ctx, owner, "sales_invoice", name)
	if err != nil || len(rows(got["items"])) != 1 {
		t.Fatalf("restored invoice: %+v %v", got, err)
	}
}

// Entries past the org's retention are purged by the job, with their attachments handed back (contract 0104 §7).
func TestTrashExpire(t *testing.T) {
	e, owner := approvalSetupFiles(t, trashFiles(), "")
	ctx := context.Background()
	res, err := e.Create(ctx, owner, "produk", map[string]any{"produk_name": "Lama", "price": 1000})
	if err != nil {
		t.Fatal(err)
	}
	old := str(res.Record["name"])
	if err := store.InsertAttachment(ctx, e.DB, &store.Attachment{Org: owner.Org, Model: "produk", Record: old, Filename: "a.pdf", ContentType: "application/pdf", Size: 3, SHA256: "cd34"}); err != nil {
		t.Fatal(err)
	}
	res, err = e.Create(ctx, owner, "produk", map[string]any{"produk_name": "Baru", "price": 1000})
	if err != nil {
		t.Fatal(err)
	}
	fresh := str(res.Record["name"])
	for _, n := range []string{old, fresh} {
		if err := e.Delete(ctx, owner, "produk", n); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.DB.Exec(ctx, "update rk_deleted_records set deleted_at = now() - interval '31 days' where name = $1", old); err != nil {
		t.Fatal(err)
	}
	gone, err := e.ExpireTrash(ctx, time.Now(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(gone) != 1 || len(gone[0].Names) != 1 || len(gone[0].Attachments) != 1 || gone[0].Attachments[0].SHA256 != "cd34" {
		t.Fatalf("expired: %+v", gone)
	}
	if trashCount(t, e, "produk", old) != 0 || trashCount(t, e, "produk", fresh) != 1 {
		t.Fatal("retention purged the wrong entries")
	}
	if n, _ := store.CountBlobRefs(ctx, e.DB, owner.Org, "cd34"); n != 0 {
		t.Fatalf("blob still referenced after the purge: %d", n)
	}
	if got, _ := store.ListAudit(ctx, e.DB, store.AuditFilter{Orgs: []string{owner.Org}, Kind: "trash.expired"}); len(got) != 1 {
		t.Fatalf("trash.expired audit entries: %d", len(got))
	}
}

// Fix round 1 M1: a cancelled money document comes back with its stored IDR twins, on the document and its rows.
func TestTrashRestoreCancelledKeepsTwins(t *testing.T) {
	e, a := setupMoney(t)
	ctx := context.Background()
	rec := createBill(t, e, a, map[string]any{"currency": "USD", "rate": 16000, "items": []any{line(1, "10")}})
	sub, err := e.Submit(ctx, a, "bill", str(rec["name"]), true)
	if err != nil {
		t.Fatal(err)
	}
	name := str(sub.Record["name"])
	if _, err := e.Cancel(ctx, a, "bill", name); err != nil {
		t.Fatal(err)
	}
	before, err := e.Get(ctx, a, "bill", name)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Delete(ctx, a, "bill", name); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Restore(ctx, a, "bill", trashUID(t, e, a, "bill", name)); err != nil {
		t.Fatal(err)
	}
	after, err := e.Get(ctx, a, "bill", name)
	if err != nil {
		t.Fatal(err)
	}
	if idr(t, after, "total_idr") != idr(t, before, "total_idr") || idr(t, after, "total_idr") != 160000 {
		t.Fatalf("total_idr %v after restore, %v before", after["total_idr"], before["total_idr"])
	}
	if idr(t, firstLine(after), "amount_idr") != idr(t, firstLine(before), "amount_idr") {
		t.Fatalf("line amount_idr %v after restore, %v before", firstLine(after)["amount_idr"], firstLine(before)["amount_idr"])
	}
	if toInt(after["docstatus"]) != 2 {
		t.Fatalf("docstatus %v", after["docstatus"])
	}
}

// Fix round 1 M2, M3, L3, L5: a self link counts as present; a restore error says nothing of a field hidden from the
// caller; a model made append_only refuses; a value that no longer fits its field is refused, not dropped.
func TestTrashRestoreChecks(t *testing.T) {
	e, owner := approvalSetupFiles(t, trashFiles(), "")
	ctx := context.Background()
	rep := Actor{Org: owner.Org, ID: "rep@example.test", UserName: "USR-801", Roles: []string{"sales_rep"}, Human: true}

	// M2: a top manager is their own manager
	res, err := e.Create(ctx, owner, "staf", map[string]any{"nama": "Bu Direktur"})
	if err != nil {
		t.Fatal(err)
	}
	boss := str(res.Record["name"])
	if _, err := e.Update(ctx, owner, "staf", boss, map[string]any{"atasan": boss}); err != nil {
		t.Fatal(err)
	}
	if err := e.Delete(ctx, owner, "staf", boss); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Restore(ctx, owner, "staf", trashUID(t, e, owner, "staf", boss)); err != nil {
		t.Fatalf("a self-linked record must restore: %v", err)
	}

	// M3: the order's supplier is hidden from the rep; the supplier is gone
	sup, err := e.Create(ctx, owner, "pemasok", map[string]any{"nama": "PT Rahasia Abadi"})
	if err != nil {
		t.Fatal(err)
	}
	supName := str(sup.Record["name"])
	ord, err := e.Create(ctx, owner, "pesanan", map[string]any{"nama": "Order 1", "pemasok": supName})
	if err != nil {
		t.Fatal(err)
	}
	ordName := str(ord.Record["name"])
	if err := e.Delete(ctx, owner, "pesanan", ordName); err != nil {
		t.Fatal(err)
	}
	if err := e.Delete(ctx, owner, "pemasok", supName); err != nil {
		t.Fatal(err)
	}
	ordUID := trashUID(t, e, rep, "pesanan", ordName)
	_, err = e.Restore(ctx, rep, "pesanan", ordUID)
	if statusCode(err) != "link_gone" || strings.Contains(err.Error(), supName) || strings.Contains(err.Error(), "Pemasok") {
		t.Fatalf("the rep's restore error must not name the hidden supplier: %v", err)
	}
	if _, err := e.Restore(ctx, owner, "pesanan", ordUID); statusCode(err) != "link_gone" || !strings.Contains(err.Error(), supName) {
		t.Fatalf("the owner sees which link is gone: %v", err)
	}

	// L5: a stored value that no longer fits its field (price retyped) is refused with the field named
	p, err := e.Create(ctx, owner, "produk", map[string]any{"produk_name": "Ubah tipe", "price": 1000})
	if err != nil {
		t.Fatal(err)
	}
	pn := str(p.Record["name"])
	if err := e.Delete(ctx, owner, "produk", pn); err != nil {
		t.Fatal(err)
	}
	if _, err := e.DB.Exec(ctx, `update rk_deleted_records set record = jsonb_set(record, '{price}', '"bukan angka"') where name = $1`, pn); err != nil {
		t.Fatal(err)
	}
	puid := trashUID(t, e, owner, "produk", pn)
	var ve *ValidationError
	if _, err := e.Restore(ctx, owner, "produk", puid); !errors.As(err, &ve) || len(ve.Errors) == 0 || ve.Errors[0].Field != "price" {
		t.Fatalf("a value that no longer fits must be refused: %v", err)
	}

	// L3: a model made a ledger since the delete refuses a restore, the owner's too
	m := e.Reg().Model("produk")
	m.AppendOnly = true
	_, err = e.Restore(ctx, owner, "produk", puid)
	m.AppendOnly = false
	if statusCode(err) != "append_only" {
		t.Fatalf("restore into an append_only model: %v", err)
	}
}

// Fix round 1 L1, L2: the list's title is the current title field's value from the stored record, masked; next does
// not depend on whether hidden entries match.
func TestTrashListTitleAndNext(t *testing.T) {
	e, owner := approvalSetupFiles(t, trashFiles(), "")
	ctx := context.Background()
	rep := Actor{Org: owner.Org, ID: "rep@example.test", UserName: "USR-801", Roles: []string{"sales_rep"}, Human: true}
	var names []string
	for _, nm := range []string{"Kopi pagi", "Kopi siang"} {
		res, err := e.Create(ctx, owner, "produk", map[string]any{"produk_name": nm, "price": 1000, "cost_note": "kopi rahasia"})
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, str(res.Record["name"]))
		if err := e.Delete(ctx, owner, "produk", names[len(names)-1]); err != nil {
			t.Fatal(err)
		}
	}
	// the stored title column is not what the list shows
	if _, err := e.DB.Exec(ctx, "update rk_deleted_records set title = 'judul lama'"); err != nil {
		t.Fatal(err)
	}
	p, err := e.TrashList(ctx, rep, TrashQuery{Model: "produk"})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Data) != 2 || p.Data[0].Title != "Kopi siang" || p.Data[1].Title != "Kopi pagi" {
		t.Fatalf("titles: %+v", p.Data)
	}
	// "rahasia" matches only the hidden cost_note: nothing for the rep, and no next pointing at hidden matches
	if p, _ := e.TrashList(ctx, rep, TrashQuery{Q: "rahasia"}); len(p.Data) != 0 || p.Next != nil {
		t.Fatalf("hidden-only search: %+v next %v", p.Data, p.Next)
	}
	// a full page sets next whatever is left behind it
	if p, _ := e.TrashList(ctx, rep, TrashQuery{Q: "kopi", Limit: 2}); len(p.Data) != 2 || p.Next == nil {
		t.Fatalf("full page: %+v next %v", p.Data, p.Next)
	}
	if p, _ := e.TrashList(ctx, rep, TrashQuery{Q: "kopi", Limit: 1}); len(p.Data) != 1 || p.Next == nil {
		t.Fatalf("limit 1: %+v next %v", p.Data, p.Next)
	}
}

// Fix round 1 L6: the owner purges a selection or empties Sampah; each batch is audited; others are refused.
func TestTrashPurgeMany(t *testing.T) {
	e, owner := approvalSetupFiles(t, trashFiles(), "")
	ctx := context.Background()
	rep := Actor{Org: owner.Org, ID: "rep@example.test", UserName: "USR-801", Roles: []string{"sales_rep"}, Human: true}
	var keys []TrashKey
	for i := 0; i < 3; i++ {
		res, err := e.Create(ctx, owner, "produk", map[string]any{"produk_name": fmt.Sprintf("P%d", i), "price": 1000})
		if err != nil {
			t.Fatal(err)
		}
		n := str(res.Record["name"])
		if err := e.Delete(ctx, owner, "produk", n); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, TrashKey{Model: "produk", UID: trashUID(t, e, owner, "produk", n)})
	}
	var pe *PermissionError
	if _, _, err := e.PurgeTrashMany(ctx, rep, keys[:1], false, ""); !errors.As(err, &pe) {
		t.Fatalf("a rep purged: %v", err)
	}
	if _, _, err := e.PurgeTrashMany(ctx, owner, nil, false, ""); statusCode(err) != "bad_request" {
		t.Fatalf("an empty selection: %v", err)
	}
	got, _, err := e.PurgeTrashMany(ctx, owner, keys[:1], false, "")
	if err != nil || len(got.Names) != 1 {
		t.Fatalf("selected purge: %+v %v", got, err)
	}
	got, _, err = e.PurgeTrashMany(ctx, owner, nil, true, "produk")
	if err != nil || len(got.Names) != 2 {
		t.Fatalf("empty Sampah: %+v %v", got, err)
	}
	if n, _ := e.DB.Query(ctx, "select count(*) from rk_deleted_records"); toInt(n.Rows[0][0]) != 0 {
		t.Fatal("entries left after emptying")
	}
	for kind, want := range map[string]int{"trash.purged": 1, "trash.emptied": 1} {
		if got, _ := store.ListAudit(ctx, e.DB, store.AuditFilter{Orgs: []string{owner.Org}, Kind: kind}); len(got) != want {
			t.Fatalf("%s audit entries: %d", kind, len(got))
		}
	}
}

// Fix round 2 R3: a restore issue on a field hidden from the caller names the nearest visible ancestor, never the
// hidden field or a row position.
func TestTrashRestoreIssuePaths(t *testing.T) {
	e, owner := approvalSetupFiles(t, trashFiles(), "")
	ctx := context.Background()
	rep := Actor{Org: owner.Org, ID: "rep@example.test", UserName: "USR-801", Roles: []string{"sales_rep"}, Human: true}
	res, err := e.Create(ctx, owner, "pesanan", map[string]any{"nama": "Order 2", "kode": 7, "baris": []any{map[string]any{"barang": "Gula", "harga_beli": 900}}})
	if err != nil {
		t.Fatal(err)
	}
	n := str(res.Record["name"])
	if err := e.Delete(ctx, owner, "pesanan", n); err != nil {
		t.Fatal(err)
	}
	if _, err := e.DB.Exec(ctx, `update rk_deleted_records set record = jsonb_set(jsonb_set(record, '{kode}', '"x"'), '{baris,0,harga_beli}', '"y"') where name = $1`, n); err != nil {
		t.Fatal(err)
	}
	uid := trashUID(t, e, rep, "pesanan", n)
	var ve *ValidationError
	if _, err := e.Restore(ctx, rep, "pesanan", uid); !errors.As(err, &ve) {
		t.Fatalf("restore with values that no longer fit: %v", err)
	}
	var paths []string
	for _, is := range ve.Errors {
		paths = append(paths, is.Field)
		if strings.Contains(is.Message, "x") && strings.Contains(is.Message, "kode") {
			t.Fatalf("message names the hidden field: %+v", is)
		}
	}
	sort.Strings(paths) // normalize reports fields in map order
	if strings.Join(paths, ",") != "baris,record" {
		t.Fatalf("issue paths for the rep: %v (%+v)", paths, ve.Errors)
	}
	if _, err := e.Restore(ctx, owner, "pesanan", uid); !errors.As(err, &ve) {
		t.Fatalf("owner restore: %v", err)
	}
	paths = paths[:0]
	for _, is := range ve.Errors {
		paths = append(paths, is.Field)
	}
	sort.Strings(paths)
	if strings.Join(paths, ",") != "baris.0.harga_beli,kode" {
		t.Fatalf("the owner sees the real paths: %v", paths)
	}
}

// Fix round 2 R1, the reviewer's probe: text found only in a record the caller cannot read (in a field hidden from
// them too) must not change the list's answer, also when the row budget binds. q=QX77 (present only there) and
// q=QX99 (absent) give the same data and the same next.
func TestTrashSearchNoHiddenOracle(t *testing.T) {
	e, owner := approvalSetupFiles(t, trashFiles(), "")
	ctx := context.Background()
	rep := Actor{Org: owner.Org, ID: "rep@example.test", UserName: "USR-801", Roles: []string{"sales_rep"}, Human: true}
	res, err := e.Create(ctx, owner, "produk", map[string]any{"produk_name": "Rahasia", "price": 1, "cost_note": "kode-QX7731"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Delete(ctx, owner, "produk", str(res.Record["name"])); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ { // the rep's own entries, holding both probe words in a visible field
		r, err := e.Create(ctx, rep, "pesanan", map[string]any{"nama": fmt.Sprintf("QX77 QX99 %d %s", i, strings.Repeat("p", 200))})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.Delete(ctx, rep, "pesanan", str(r.Record["name"])); err != nil {
			t.Fatal(err)
		}
	}
	// trashReadRows is a package variable: this test must not run in parallel (no t.Parallel here or in the package)
	old := trashReadRows
	defer func() { trashReadRows = old }()
	shape := func(p *TrashPage) string {
		next := "-"
		if p.Next != nil {
			next = *p.Next
		}
		return fmt.Sprintf("%d next=%s", len(p.Data), next)
	}
	for _, budget := range []int{3, 6, 7, 500} { // the row budget binding before, at and after the hidden entry
		trashReadRows = budget
		for _, word := range []string{"zz-none", "kode-QX77"} { // a hidden-only probe and a miss: one answer
			a, err := e.TrashList(ctx, rep, TrashQuery{Q: word, Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			b, err := e.TrashList(ctx, rep, TrashQuery{Q: "kode-QX99", Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			if shape(a) != shape(b) || len(a.Data) != 0 {
				t.Fatalf("budget %d rows: q=%s answers %s, q=kode-QX99 answers %s", budget, word, shape(a), shape(b))
			}
		}
		a, _ := e.TrashList(ctx, rep, TrashQuery{Q: "QX77", Limit: 100})
		b, _ := e.TrashList(ctx, rep, TrashQuery{Q: "QX99", Limit: 100})
		if shape(a) != shape(b) {
			t.Fatalf("budget %d rows: q=QX77 answers %s, q=QX99 answers %s", budget, shape(a), shape(b))
		}
	}
}
