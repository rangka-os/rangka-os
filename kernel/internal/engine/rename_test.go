package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// renameFiles (contract 0124): a renamable master (rn_cust) linked from a document's field, from its child rows and
// from a multilink, a note with dynamic links, a renamable tree (rn_cat) with items, and a model without
// allow_rename. sales_rep may rename customers of its own city only, and never delete them.
var renameFiles = map[string]string{
	"crm/models/rn_cust.rk": memoHeader + `name: rn_cust
label: {id: Pelanggan uji}
naming: RC-{###}
title_field: nama
allow_rename: true
fields:
  - {name: nama, type: data, label: {id: Nama}, required: true}
  - {name: kota, type: data, label: {id: Kota}}
  - {name: induk, type: link, to: rn_cust, label: {id: Kantor pusat}}
permissions:
  - {role: sales_rep, if: "kota == 'Bandung'", read: true, write: true, rename: true}
`,
	"crm/models/rn_fixed.rk": memoHeader + `name: rn_fixed
label: {id: Tetap}
naming: FX-{###}
fields:
  - {name: nama, type: data, label: {id: Nama}}
`,
	"crm/models/rn_inv.rk": memoHeader + `name: rn_inv
label: {id: Faktur uji}
naming: RI-{###}
is_submittable: true
fields:
  - {name: pelanggan, type: link, to: rn_cust, label: {id: Pelanggan}, required: true}
  - {name: pengamat, type: multilink, to: rn_cust, label: {id: Pengamat}}
  - {name: baris, type: table, of: rn_inv_row, label: {id: Baris}}
`,
	"crm/models/rn_inv_row.rk": memoHeader + `name: rn_inv_row
label: {id: Baris faktur uji}
is_child: true
fields:
  - {name: penerima, type: link, to: rn_cust, label: {id: Penerima}}
  - {name: qty, type: int, label: {id: Jumlah}}
`,
	"crm/models/rn_note.rk": memoHeader + `name: rn_note
label: {id: Catatan uji}
naming: RN-{###}
fields:
  - {name: jenis, type: data, label: {id: Jenis}}
  - {name: tentang, type: dynamic_link, label: {id: Tentang}, model_field: jenis}
  - {name: bebas, type: dynamic_link, label: {id: Bebas}}
`,
	"crm/models/rn_profile.rk": memoHeader + `name: rn_profile
label: {id: Profil uji}
naming: PF-{###}
fields:
  - {name: pelanggan, type: link, to: rn_cust, label: {id: Pelanggan}, unique: true}
`,
	"crm/models/rn_cat.rk": memoHeader + `name: rn_cat
label: {id: Kategori uji}
naming: KT-{###}
allow_rename: true
tree: {parent: induk, leaf_field: is_group}
fields:
  - {name: nama, type: data, label: {id: Nama}}
  - {name: induk, type: link, to: rn_cat, label: {id: Induk}}
  - {name: is_group, type: check, label: {id: Kelompok}}
`,
	"crm/models/rn_task.rk": memoHeader + `name: rn_task
label: {id: Tugas uji}
naming: TG-{###}
title_field: nama
allow_rename: true
fields:
  - {name: nama, type: data, label: {id: Nama}}
  - {name: mulai, type: date, label: {id: Mulai}}
  - {name: selesai, type: date, label: {id: Selesai}}
  - {name: setelah, type: multilink, to: rn_task, label: {id: Setelah}}
views:
  gantt: {start: mulai, end: selesai, title: nama, depends_on: setelah}
`,
	"crm/models/rn_item.rk": memoHeader + `name: rn_item
label: {id: Barang uji}
naming: BR-{###}
fields:
  - {name: nama, type: data, label: {id: Nama}}
  - {name: kategori, type: link, to: rn_cat, label: {id: Kategori}}
`,
}

type rnFix struct {
	t     *testing.T
	e     *Engine
	ctx   context.Context
	owner Actor
}

func rnSetup(t *testing.T) *rnFix {
	e, owner := approvalSetupFiles(t, renameFiles, "")
	return &rnFix{t: t, e: e, ctx: context.Background(), owner: owner}
}

func (f *rnFix) create(model string, in map[string]any) string {
	f.t.Helper()
	res, err := f.e.Create(f.ctx, f.owner, model, in)
	if err != nil {
		f.t.Fatalf("create %s: %v", model, err)
	}
	return str(res.Record["name"])
}

func (f *rnFix) get(model, name string) store.Record {
	f.t.Helper()
	rec, err := f.e.Get(f.ctx, f.owner, model, name)
	if err != nil {
		f.t.Fatalf("get %s %s: %v", model, name, err)
	}
	return rec
}

func (f *rnFix) one(sql string, args ...any) any {
	f.t.Helper()
	res, err := f.e.DB.Query(f.ctx, sql, args...)
	if err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
	if len(res.Rows) == 0 {
		return nil
	}
	return res.Rows[0][0]
}

func (f *rnFix) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.e.DB.Exec(f.ctx, sql, args...); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

func rnCode(err error) string {
	var se *StatusError
	if errors.As(err, &se) {
		return se.Code
	}
	var ve *ValidationError
	if errors.As(err, &ve) && len(ve.Errors) > 0 {
		return ve.Errors[0].Code
	}
	var pe *PermissionError
	if errors.As(err, &pe) {
		return "permission_denied"
	}
	return ""
}

// TestRenameRewritesEveryReference: a rename keeps the record's uid and moves every reference to the new name: link
// fields, child rows, multilinks, dynamic links (only those whose model field names the model), self links,
// comments, assignments, attachments, approvals, notices, portal links, flow keys and Sampah entries; it writes a
// renamed version and a record.renamed audit with both names.
func TestRenameRewritesEveryReference(t *testing.T) {
	f := rnSetup(t)
	org := f.owner.Org
	c1 := f.create("rn_cust", map[string]any{"nama": "Sinar", "kota": "Bandung"})
	c2 := f.create("rn_cust", map[string]any{"nama": "Terang"})
	f.e.Update(f.ctx, f.owner, "rn_cust", c1, map[string]any{"induk": c1}) // a self link
	branch := f.create("rn_cust", map[string]any{"nama": "Cabang", "induk": c1})
	inv := f.create("rn_inv", map[string]any{"pelanggan": c1, "pengamat": []any{c1, c2}, "baris": []any{map[string]any{"penerima": c1, "qty": 1}}})
	both := f.create("rn_inv", map[string]any{"pelanggan": c2, "pengamat": []any{c2}})
	note := f.create("rn_note", map[string]any{"jenis": "rn_cust", "tentang": c1, "bebas": c1})
	other := f.create("rn_note", map[string]any{"jenis": "rn_fixed", "tentang": c1})
	gone := f.create("rn_inv", map[string]any{"pelanggan": c1})
	if err := f.e.Delete(f.ctx, f.owner, "rn_inv", gone); err != nil { // into Sampah, linking c1
		t.Fatal(err)
	}
	rid := str(f.one("select _rid::text from r_rn_cust where org_id = $1 and name = $2", org, c1))
	if _, err := f.e.AddComment(f.ctx, f.owner, "rn_cust", c1, "Halo", CommentOpts{}); err != nil {
		t.Fatal(err)
	}
	f.exec("insert into rk_assignments (id, org_id, model, record, assignee, assigned_by) values ('asg_1', $1, 'rn_cust', $2, 7, 'x')", org, c1)
	att := &store.Attachment{Org: org, Model: "rn_cust", Record: c1, Filename: "a.txt", ContentType: "text/plain", Size: 1, SHA256: "ab", RID: rid}
	if err := store.InsertAttachment(f.ctx, f.e.DB, att); err != nil {
		t.Fatal(err)
	}
	f.exec(`insert into rk_approvals (id, org_id, model, name, verb, policy, approvers, state, snapshot, requested_by, requester)
		values ('apr_1', $1, 'rn_cust', $2, 'act', 'p', '{owner}', 'pending', 's', 'x', '{}')`, org, c1)
	f.exec(`insert into rk_notices (id, org_id, event_id, user_id, kind, severity, title, link, data)
		values ('ntc_1', $1, 'ev1', 7, 'comment', 'info', 't', $2, $3)`, org, "/app/#/r/rn_cust/"+c1, `{"model":"rn_cust","name":"`+c1+`"}`)
	f.exec(`insert into rk_portal_links (id, org_id, page, model, record, token_hash, expires_at, created_by)
		values ('pl_1', $1, 'kartu', 'rn_cust', $2, '\x01', now() + interval '1 day', 'x')`, org, c1)
	f.exec(`insert into rk_flow_keys (org_id, flow, key, docs) values ($1, 'f', 'k', $2)`, org, pg.Array([]string{"rn_cust/" + c1, "rn_inv/" + inv}))
	// the same names in another organisation are never touched
	f.exec(`insert into r_rn_cust (org_id, name, nama) values ('lain', $1, 'Lain')`, c1)
	f.exec(`insert into r_rn_inv (org_id, name, pelanggan, docstatus) values ('lain', 'LAIN-1', $1, 0)`, c1)
	f.exec(`insert into rk_comments (id, org_id, model, record, author, body) values ('cmt_lain', 'lain', 'rn_cust', $1, 'x', 'b')`, c1)

	res, err := f.e.Rename(f.ctx, f.owner, "rn_cust", c1, "PT-SINAR", false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Held || str(res.Record["name"]) != "PT-SINAR" || str(res.Record["induk"]) != "PT-SINAR" {
		t.Fatalf("result %+v", res.Record)
	}
	if _, err := f.e.Get(f.ctx, f.owner, "rn_cust", c1); !IsNotFound(err) {
		t.Fatalf("old name still there: %v", err)
	}
	if got := str(f.one("select _rid::text from r_rn_cust where org_id = $1 and name = 'PT-SINAR'", org)); got != rid {
		t.Fatalf("uid %s, want %s", got, rid)
	}
	ir := f.get("rn_inv", inv)
	if ir["pelanggan"] != "PT-SINAR" || !reflect.DeepEqual(ir["pengamat"], []any{"PT-SINAR", c2}) || rows(ir["baris"])[0]["penerima"] != "PT-SINAR" {
		t.Fatalf("invoice links %v %v %v", ir["pelanggan"], ir["pengamat"], ir["baris"])
	}
	if b := f.get("rn_inv", both); b["pelanggan"] != c2 {
		t.Fatalf("unrelated invoice changed: %v", b)
	}
	if f.get("rn_cust", branch)["induk"] != "PT-SINAR" {
		t.Fatal("link from the same model")
	}
	nr := f.get("rn_note", note)
	if nr["tentang"] != "PT-SINAR" || nr["bebas"] != c1 {
		t.Fatalf("dynamic links %v %v", nr["tentang"], nr["bebas"])
	}
	if f.get("rn_note", other)["tentang"] != c1 {
		t.Fatal("a dynamic link to another model must stay")
	}
	for _, q := range []string{
		"select count(*) from rk_comments where org_id = $1 and model = 'rn_cust' and record = 'PT-SINAR'",
		"select count(*) from rk_assignments where org_id = $1 and model = 'rn_cust' and record = 'PT-SINAR'",
		"select count(*) from rk_attachments where org_id = $1 and model = 'rn_cust' and record = 'PT-SINAR'",
		"select count(*) from rk_approvals where org_id = $1 and model = 'rn_cust' and name = 'PT-SINAR' and state = 'pending'",
		"select count(*) from rk_notices where org_id = $1 and link = '/app/#/r/rn_cust/PT-SINAR' and data->>'name' = 'PT-SINAR'",
		"select count(*) from rk_portal_links where org_id = $1 and record = 'PT-SINAR'",
		"select count(*) from rk_flow_keys where org_id = $1 and 'rn_cust/PT-SINAR' = any(docs)",
	} {
		if n := toInt(f.one(q, org)); n != 1 {
			t.Errorf("%s: %d", q, n)
		}
	}
	var binned map[string]any
	json.Unmarshal([]byte(str(f.one("select record::text from rk_deleted_records where org_id = $1 and name = $2", org, gone))), &binned)
	if binned["pelanggan"] != "PT-SINAR" {
		t.Fatalf("Sampah entry still links %v", binned["pelanggan"])
	}
	// the other organisation keeps its names
	if n := toInt(f.one("select count(*) from r_rn_cust where org_id = 'lain' and name = $1", c1)); n != 1 {
		t.Fatal("another org's record was renamed")
	}
	if got := str(f.one("select pelanggan from r_rn_inv where org_id = 'lain'")); got != c1 {
		t.Fatalf("another org's link rewritten to %s", got)
	}
	if got := str(f.one("select record from rk_comments where id = 'cmt_lain'")); got != c1 {
		t.Fatal("another org's comment moved")
	}
	// history and audit
	page, err := f.e.Versions(f.ctx, f.owner, "rn_cust", "PT-SINAR", 0, 10)
	if err != nil || len(page.Data) == 0 {
		t.Fatalf("versions %v", err)
	}
	v := page.Data[0]
	if v.Op != "renamed" || v.Name != "PT-SINAR" || len(v.Fields) != 1 || v.Fields[0].Field != "name" ||
		string(v.Fields[0].Old) != `"`+c1+`"` || string(v.Fields[0].New) != `"PT-SINAR"` {
		t.Fatalf("renamed version %+v", v)
	}
	audit, _ := store.ListAudit(f.ctx, f.e.DB, store.AuditFilter{Orgs: []string{org}, Kind: "record.renamed"})
	if len(audit) != 1 || audit[0].Target != "rn_cust/PT-SINAR" || !strings.Contains(audit[0].Summary, "from "+c1) {
		t.Fatalf("audit %+v", audit)
	}
	if d, _ := audit[0].Data.(map[string]any); d["was"] != c1 {
		t.Fatalf("audit data %v", audit[0].Data)
	}
	// a name with characters JSON may escape still finds the Sampah entries that link it
	if _, err := f.e.Rename(f.ctx, f.owner, "rn_cust", "PT-SINAR", "SINAR & <CO>", false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.Rename(f.ctx, f.owner, "rn_cust", "SINAR & <CO>", "SINAR-CO", false); err != nil {
		t.Fatal(err)
	}
	json.Unmarshal([]byte(str(f.one("select record::text from rk_deleted_records where org_id = $1 and name = $2", org, gone))), &binned)
	if binned["pelanggan"] != "SINAR-CO" {
		t.Fatalf("Sampah entry after renames through an escaped name: %v", binned["pelanggan"])
	}
}

// TestMergeUniqueLink: a unique link field that holds both records cannot keep both after a merge: 409 link_unique and
// nothing changes.
func TestMergeUniqueLink(t *testing.T) {
	f := rnSetup(t)
	keep := f.create("rn_cust", map[string]any{"nama": "A"})
	dup := f.create("rn_cust", map[string]any{"nama": "B"})
	f.create("rn_profile", map[string]any{"pelanggan": keep})
	f.create("rn_profile", map[string]any{"pelanggan": dup})
	if _, err := f.e.Rename(f.ctx, f.owner, "rn_cust", dup, keep, true); rnCode(err) != "link_unique" {
		t.Fatalf("unique link: %v", err)
	}
	f.get("rn_cust", dup)
}

// TestRenameRefusals: without allow_rename, a bad or taken name, the same name, without the grant (or outside its if:)
// and for a record the caller cannot read.
func TestRenameRefusals(t *testing.T) {
	f := rnSetup(t)
	fx := f.create("rn_fixed", map[string]any{"nama": "x"})
	if _, err := f.e.Rename(f.ctx, f.owner, "rn_fixed", fx, "FX-BARU", false); rnCode(err) != "rename_not_allowed" {
		t.Fatalf("no allow_rename: %v", err)
	}
	a := f.create("rn_cust", map[string]any{"nama": "A", "kota": "Bandung"})
	b := f.create("rn_cust", map[string]any{"nama": "B", "kota": "Jakarta"})
	for _, bad := range []string{"", " A", "A/B", "DRAFT-1", "a\tb", strings.Repeat("x", 141), a} {
		if _, err := f.e.Rename(f.ctx, f.owner, "rn_cust", a, bad, false); rnCode(err) != "bad_value" {
			t.Errorf("name %q: %v", bad, err)
		}
	}
	if _, err := f.e.Rename(f.ctx, f.owner, "rn_cust", a, b, false); rnCode(err) != "name_taken" || !strings.Contains(err.Error(), "Gabungkan") {
		t.Fatalf("taken: %v", err)
	}
	if _, err := f.e.Rename(f.ctx, f.owner, "rn_cust", "RC-999", "X", false); !IsNotFound(err) {
		t.Fatalf("missing: %v", err)
	}
	rep := Actor{Org: f.owner.Org, ID: "rep@x", UserName: "USR-002", Roles: []string{"sales_rep"}, Human: true}
	if _, err := f.e.Rename(f.ctx, rep, "rn_cust", b, "B-BARU", false); rnCode(err) != "permission_denied" {
		t.Fatalf("a record the rep cannot read answers 403, as every record route: %v", err)
	}
	if res, err := f.e.Rename(f.ctx, rep, "rn_cust", a, "A-BARU", false); err != nil || str(res.Record["name"]) != "A-BARU" {
		t.Fatalf("rep renames a Bandung customer: %v", err)
	}
	if _, err := f.e.Rename(f.ctx, rep, "rn_cust", "A-BARU", b, true); rnCode(err) == "" {
		t.Fatal("rep may not merge: no delete grant and cannot read the target")
	}
	if _, err := f.e.Rename(f.ctx, f.owner, "rn_inv", "RI-1", "RI-X", false); rnCode(err) != "rename_not_allowed" {
		t.Fatalf("rn_inv has no allow_rename: %v", err)
	}
	if al := f.e.Allowed(rep, "rn_fixed"); al["rename"] {
		t.Error("can.rename is false without allow_rename")
	}
	if al := f.e.Allowed(rep, "rn_cust"); !al["rename"] || al["delete"] {
		t.Errorf("rep can %v", al)
	}
}

// TestMergeMovesEverythingAndBinsTheSource: a merge moves links (a multilink holding both keeps the target once),
// comments and attachments (with the target's uid), assignments (a person's second open one is cancelled), deletes
// the source into Sampah with a merged version and gives the target a merged version and a record.merged audit.
func TestMergeMovesEverythingAndBinsTheSource(t *testing.T) {
	f := rnSetup(t)
	org := f.owner.Org
	keep := f.create("rn_cust", map[string]any{"nama": "Sinar"})
	dup := f.create("rn_cust", map[string]any{"nama": "Sinar (dobel)"})
	inv := f.create("rn_inv", map[string]any{"pelanggan": dup, "pengamat": []any{keep, dup}, "baris": []any{map[string]any{"penerima": dup}}})
	note := f.create("rn_note", map[string]any{"jenis": "rn_cust", "tentang": dup})
	keepRID := str(f.one("select _rid::text from r_rn_cust where org_id = $1 and name = $2", org, keep))
	dupRID := str(f.one("select _rid::text from r_rn_cust where org_id = $1 and name = $2", org, dup))
	if _, err := f.e.AddComment(f.ctx, f.owner, "rn_cust", dup, "Dobel", CommentOpts{}); err != nil {
		t.Fatal(err)
	}
	f.exec("insert into rk_assignments (id, org_id, model, record, assignee, assigned_by) values ('asg_k', $1, 'rn_cust', $2, 7, 'x'), ('asg_d', $1, 'rn_cust', $3, 7, 'x'), ('asg_e', $1, 'rn_cust', $3, 8, 'x')", org, keep, dup)
	att := &store.Attachment{Org: org, Model: "rn_cust", Record: dup, Filename: "a.txt", ContentType: "text/plain", Size: 1, SHA256: "ab", RID: dupRID}
	if err := store.InsertAttachment(f.ctx, f.e.DB, att); err != nil {
		t.Fatal(err)
	}
	// open links are one per record and page: the source's collides with the target's and stays behind, closed
	f.exec(`insert into rk_portal_links (id, org_id, page, model, record, kind, slug, created_by) values
		('pl_k', $1, 'kartu', 'rn_cust', $2, 'open', 'k', 'x'), ('pl_d', $1, 'kartu', 'rn_cust', $3, 'open', 'd', 'x')`, org, keep, dup)
	f.exec(`insert into rk_portal_links (id, org_id, page, model, record, token_hash, expires_at, created_by)
		values ('pl_t', $1, 'kartu', 'rn_cust', $2, '\x02', now() + interval '1 day', 'x')`, org, dup)
	f.exec(`insert into rk_notices (id, org_id, event_id, user_id, kind, severity, title, link, data)
		values ('ntc_d', $1, 'ev2', 7, 'comment', 'info', 't', $2, '{}')`, org, "/app/#/r/rn_cust/"+dup)
	res, err := f.e.Rename(f.ctx, f.owner, "rn_cust", dup, keep, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := str(f.one("select record || ':' || (closed_at is not null)::text from rk_portal_links where id = 'pl_d'")); got != dup+":true" {
		t.Fatalf("colliding open link: %s", got)
	}
	if got := str(f.one("select record from rk_portal_links where id = 'pl_t'")); got != keep {
		t.Fatalf("token link moved to %s", got)
	}
	if got := str(f.one("select link || ' ' || rid::text from rk_notices where id = 'ntc_d'")); got != "/app/#/r/rn_cust/"+keep+" "+keepRID {
		t.Fatalf("notice %s", got)
	}
	if res.Held || str(res.Record["name"]) != keep {
		t.Fatalf("merge answers %+v", res)
	}
	ir := f.get("rn_inv", inv)
	if ir["pelanggan"] != keep || !reflect.DeepEqual(ir["pengamat"], []any{keep}) || rows(ir["baris"])[0]["penerima"] != keep {
		t.Fatalf("invoice %v %v %v", ir["pelanggan"], ir["pengamat"], ir["baris"])
	}
	if f.get("rn_note", note)["tentang"] != keep {
		t.Fatal("dynamic link")
	}
	if _, err := f.e.Get(f.ctx, f.owner, "rn_cust", dup); !IsNotFound(err) {
		t.Fatal("the source is gone")
	}
	if n := toInt(f.one("select count(*) from rk_deleted_records where org_id = $1 and model = 'rn_cust' and name = $2", org, dup)); n != 1 {
		t.Fatal("the source is in Sampah")
	}
	if n := toInt(f.one("select count(*) from rk_comments where org_id = $1 and record = $2 and rid = $3::uuid", org, keep, keepRID)); n != 1 {
		t.Fatal("comment moved with the target's uid")
	}
	if n := toInt(f.one("select count(*) from rk_attachments where org_id = $1 and record = $2 and rid = $3::uuid", org, keep, keepRID)); n != 1 {
		t.Fatal("attachment moved with the target's uid")
	}
	if got := str(f.one("select state from rk_assignments where id = 'asg_d'")); got != "cancelled" {
		t.Fatalf("a second open assignment of the same person is cancelled, got %s", got)
	}
	if n := toInt(f.one("select count(*) from rk_assignments where org_id = $1 and record = $2 and state = 'open'", org, keep)); n != 2 {
		t.Fatalf("open assignments on the target: %d", n)
	}
	page, err := f.e.Versions(f.ctx, f.owner, "rn_cust", keep, 0, 5)
	if err != nil || page.Data[0].Op != "merged" || page.Data[0].Merge == nil || page.Data[0].Merge.From != dup {
		t.Fatalf("target version %+v %v", page.Data, err)
	}
	src, err := f.e.VersionsByUID(f.ctx, f.owner, "rn_cust", dupRID, 0, 5)
	if err != nil || src.Data[0].Op != "merged" || src.Data[0].Merge == nil || src.Data[0].Merge.Into != keep {
		t.Fatalf("source version %+v %v", src, err)
	}
	audit, _ := store.ListAudit(f.ctx, f.e.DB, store.AuditFilter{Orgs: []string{org}, Kind: "record.merged"})
	if len(audit) != 1 || audit[0].Target != "rn_cust/"+keep || audit[0].Data.(map[string]any)["was"] != dup {
		t.Fatalf("audit %+v", audit)
	}
	// refusals
	if _, err := f.e.Rename(f.ctx, f.owner, "rn_cust", keep, "RC-404", true); !IsNotFound(err) {
		t.Fatalf("missing target: %v", err)
	}
	if _, err := f.e.Rename(f.ctx, f.owner, "rn_cust", keep, keep, true); rnCode(err) != "bad_value" {
		t.Fatalf("merge into itself: %v", err)
	}
}

// TestMergeSubmittedLinksOwner: the owner's merge over a submitted document runs at once, through a self-approved
// owner request that is marked used. Documents themselves are never merged.
func TestMergeSubmittedLinksOwner(t *testing.T) {
	f := rnSetup(t)
	org := f.owner.Org
	keep := f.create("rn_cust", map[string]any{"nama": "Sinar", "kota": "Bandung"})
	dup := f.create("rn_cust", map[string]any{"nama": "Sinar 2", "kota": "Bandung"})
	inv := f.create("rn_inv", map[string]any{"pelanggan": dup})
	if _, err := f.e.Submit(f.ctx, f.owner, "rn_inv", inv, false); err != nil {
		t.Fatal(err)
	}
	invName := str(f.one("select name from r_rn_inv where org_id = $1 and pelanggan = $2", org, dup))
	rep := Actor{Org: org, ID: "rep@x", UserName: "USR-002", Roles: []string{"sales_rep"}, Human: true}
	if _, err := f.e.Rename(f.ctx, rep, "rn_cust", dup, keep, true); rnCode(err) != "permission_denied" {
		t.Fatalf("rep has no delete grant: %v", err)
	}
	res, err := f.e.Rename(f.ctx, f.owner, "rn_cust", dup, keep, true)
	if err != nil || res.Held {
		t.Fatalf("the owner's merge runs at once: %+v %v", res, err)
	}
	if got := str(f.one("select pelanggan from r_rn_inv where org_id = $1 and name = $2", org, invName)); got != keep {
		t.Fatalf("submitted invoice links %s", got)
	}
	if n := toInt(f.one("select count(*) from rk_approvals where org_id = $1 and verb = 'merge' and state = 'approved' and used_at is not null", org)); n != 1 {
		t.Fatalf("the owner's self-approved request is recorded and used: %d", n)
	}
	if _, err := f.e.Rename(f.ctx, f.owner, "rn_inv", invName, "RI-XX", true); rnCode(err) != "rename_not_allowed" {
		t.Fatalf("rn_inv: %v", err)
	}
}

// TestMergeHeldThenApproved: a person with rename and delete who is not the owner asks for a merge over a submitted
// document; it is held (202) with one owner request, and the owner's approval runs it.
func TestMergeHeldThenApproved(t *testing.T) {
	files := map[string]string{}
	for k, v := range renameFiles {
		files[k] = v
	}
	files["crm/models/rn_cust.rk"] = strings.Replace(renameFiles["crm/models/rn_cust.rk"],
		"  - {role: sales_rep, if: \"kota == 'Bandung'\", read: true, write: true, rename: true}\n",
		"  - {role: sales_rep, if: \"kota == 'Bandung'\", read: true, write: true, rename: true}\n  - {role: sales_manager, read: true, write: true, delete: true, rename: true}\n", 1)
	e, owner := approvalSetupFiles(t, files, "")
	f := &rnFix{t: t, e: e, ctx: context.Background(), owner: owner}
	keep := f.create("rn_cust", map[string]any{"nama": "Sinar"})
	dup := f.create("rn_cust", map[string]any{"nama": "Sinar 2"})
	inv := f.create("rn_inv", map[string]any{"pelanggan": dup})
	free := f.create("rn_cust", map[string]any{"nama": "Bebas"})
	if _, err := f.e.Submit(f.ctx, f.owner, "rn_inv", inv, false); err != nil {
		t.Fatal(err)
	}
	mgr := Actor{Org: owner.Org, ID: "mgr@x", UserName: "USR-004", Roles: []string{"sales_manager"}, Human: true}
	// nothing submitted links free: the manager merges it at once
	if res, err := f.e.Rename(f.ctx, mgr, "rn_cust", free, keep, true); err != nil || res.Held {
		t.Fatalf("free merge: %+v %v", res, err)
	}
	res, err := f.e.Rename(f.ctx, mgr, "rn_cust", dup, keep, true)
	if err != nil || !res.Held || len(res.Approvals) != 1 || res.Approvals[0].Verb != "merge" || res.Approvals[0].Approvers[0] != "owner" {
		t.Fatalf("held: %+v %v", res, err)
	}
	if _, err := f.e.Get(f.ctx, owner, "rn_cust", dup); err != nil {
		t.Fatal("a held merge changes nothing")
	}
	other := Actor{Org: owner.Org, ID: "mgr2@x", UserName: "USR-005", Roles: []string{"sales_manager"}, Human: true}
	if _, err := f.e.Approve(f.ctx, other, res.Approvals[0].ID); err == nil {
		t.Fatal("only the owner decides")
	}
	d, err := f.e.Approve(f.ctx, owner, res.Approvals[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if str(d.Record["name"]) != keep || d.Approval.Name != dup {
		t.Fatalf("decision %+v", d)
	}
	if _, err := f.e.Get(f.ctx, owner, "rn_cust", dup); !IsNotFound(err) {
		t.Fatal("approved merge deleted the source")
	}
	if got := str(f.one("select pelanggan from r_rn_inv where org_id = $1 and docstatus = 1", owner.Org)); got != keep {
		t.Fatalf("submitted invoice links %s", got)
	}
}

// TestMergeTree: merging a tree record moves its children under the target and re-paths them; a target below the
// source and a leaf target for a source with children are refused.
func TestMergeTree(t *testing.T) {
	f := rnSetup(t)
	org := f.owner.Org
	root := f.create("rn_cat", map[string]any{"nama": "Semua", "is_group": true})
	a := f.create("rn_cat", map[string]any{"nama": "Minuman", "induk": root, "is_group": true})
	b := f.create("rn_cat", map[string]any{"nama": "Minuman (dobel)", "induk": root, "is_group": true})
	leaf := f.create("rn_cat", map[string]any{"nama": "Kopi", "induk": b})
	plain := f.create("rn_cat", map[string]any{"nama": "Daun", "induk": root})
	item := f.create("rn_item", map[string]any{"nama": "Es kopi", "kategori": leaf})
	if _, err := f.e.Rename(f.ctx, f.owner, "rn_cat", root, b, true); rnCode(err) != "tree_cycle" {
		t.Fatalf("target below the source: %v", err)
	}
	if _, err := f.e.Rename(f.ctx, f.owner, "rn_cat", b, plain, true); rnCode(err) != "tree_parent_not_group" {
		t.Fatalf("leaf target: %v", err)
	}
	if _, err := f.e.Rename(f.ctx, f.owner, "rn_cat", leaf, a, true); rnCode(err) != "tree_group_posting" {
		t.Fatalf("an item posts to the leaf, a is a group: %v", err)
	}
	if _, err := f.e.Rename(f.ctx, f.owner, "rn_cat", b, a, true); err != nil {
		t.Fatal(err)
	}
	if f.get("rn_cat", leaf)["induk"] != a {
		t.Fatal("child moved under the target")
	}
	path := func(n string) string {
		return str(f.one("select _tree_path from r_rn_cat where org_id = $1 and name = $2", org, n))
	}
	rid := func(n string) string {
		return str(f.one("select _rid::text from r_rn_cat where org_id = $1 and name = $2", org, n))
	}
	if want := rid(root) + "/" + rid(a) + "/" + rid(leaf) + "/"; path(leaf) != want {
		t.Fatalf("path %s, want %s", path(leaf), want)
	}
	below, err := store.TreeRelatives(f.ctx, f.e.DB, org, f.e.Reg().Model("rn_cat"), a, true)
	if err != nil || !below[leaf] {
		t.Fatalf("descendants of the target %v %v", below, err)
	}
	// a rename never touches a path
	before := path(leaf)
	if _, err := f.e.Rename(f.ctx, f.owner, "rn_cat", a, "MINUMAN", false); err != nil {
		t.Fatal(err)
	}
	if path(leaf) != before || f.get("rn_cat", leaf)["induk"] != "MINUMAN" || f.get("rn_item", item)["kategori"] != leaf {
		t.Fatal("rename in a tree")
	}
}

// TestRenameUnderRLS runs a rename and a merge as a plain database role, so row-level security (contract 0010 §4)
// applies to every statement, and another organisation's rows of the same names stay as they are.
func TestRenameUnderRLS(t *testing.T) {
	f := rnSetup(t)
	ctx := f.ctx
	b := make([]byte, 4)
	rand.Read(b)
	role, pass := "rk_rn_"+hex.EncodeToString(b), "pw"+hex.EncodeToString(b)
	for _, s := range []string{"create role " + role + " login password '" + pass + "'", "grant usage on schema public to " + role,
		"grant all on all tables in schema public to " + role, "grant all on all sequences in schema public to " + role} {
		f.exec(s)
	}
	dsn := f.e.DB.Config().ConnString()
	u, _ := url.Parse(dsn)
	u.User = url.UserPassword(role, pass)
	plain, err := pg.NewPool(ctx, u.String(), 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		plain.Close()
		f.e.DB.Exec(context.Background(), "drop owned by "+role)
		f.e.DB.Exec(context.Background(), "drop role if exists "+role)
	})
	org := f.owner.Org
	c1 := f.create("rn_cust", map[string]any{"nama": "A"})
	c2 := f.create("rn_cust", map[string]any{"nama": "B"})
	inv := f.create("rn_inv", map[string]any{"pelanggan": c1, "pengamat": []any{c1}})
	f.exec(`insert into r_rn_cust (org_id, name, nama) values ('lain', $1, 'A'), ('lain', 'BARU', 'X')`, c1)
	f.exec(`insert into r_rn_inv (org_id, name, pelanggan, docstatus) values ('lain', 'LAIN-1', $1, 0)`, c1)
	pe := New(plain, f.e.Reg())
	pe.Now = FixedNow
	octx := pg.WithOrg(ctx, org)
	if _, err := pe.Rename(octx, f.owner, "rn_cust", c1, "BARU", false); err != nil {
		t.Fatalf("rename under RLS (BARU exists only in another org): %v", err)
	}
	if got := f.get("rn_inv", inv); got["pelanggan"] != "BARU" || !reflect.DeepEqual(got["pengamat"], []any{"BARU"}) {
		t.Fatalf("links under RLS %v", got)
	}
	if _, err := pe.Rename(octx, f.owner, "rn_cust", c2, "BARU", true); err != nil {
		t.Fatalf("merge under RLS: %v", err)
	}
	if n := toInt(f.one("select count(*) from r_rn_cust where org_id = 'lain'")); n != 2 {
		t.Fatalf("another org's rows: %d", n)
	}
	if got := str(f.one("select pelanggan from r_rn_inv where org_id = 'lain'")); got != c1 {
		t.Fatalf("another org's link: %s", got)
	}
}

// Contract 0124 x 0116, 0118, 0119 (integration): a rename and a merge move the date-flow claims of the record (a
// merge keeps the target's claim of the same flow and day), the names of the bulk edits still to run and the values
// they set (a link, a multilink entry kept once), leave ended bulk edits as they were, and a Gantt's depends_on
// multilink follows through its join table.
func TestRenameFollowsDateRunsBulkEditsAndGantt(t *testing.T) {
	f := rnSetup(t)
	org := f.owner.Org
	c1 := f.create("rn_cust", map[string]any{"nama": "Sinar"})
	keep := f.create("rn_cust", map[string]any{"nama": "Terang"})
	dup := f.create("rn_cust", map[string]any{"nama": "Terang (dobel)"})
	f.exec(`insert into rk_flow_date_runs (org_id, flow, model, record, day) values
		($1, 'ingat', 'rn_cust', $2, '2026-12-10'), ($1, 'ingat', 'rn_cust', $3, '2026-12-10'), ($1, 'ingat', 'rn_cust', $4, '2026-12-10'),
		($1, 'ingat', 'rn_cust', $4, '2026-12-09')`, org, c1, keep, dup)
	actor := `{"id": "x"}`
	f.exec(`insert into rk_bulk_edits (id, org_id, model, field, value, names, state, actor, created_by) values
		('blk_a', $1, 'rn_cust', 'kota', '"Bandung"', jsonb_build_array($2::text, $3::text), 'running', $5::jsonb, 'x'),
		('blk_b', $1, 'rn_inv', 'pelanggan', to_jsonb($2::text), '["RI-001"]', 'queued', $5::jsonb, 'x'),
		('blk_c', $1, 'rn_inv', 'pengamat', jsonb_build_array($4::text, $3::text), '["RI-001"]', 'queued', $5::jsonb, 'x'),
		('blk_d', $1, 'rn_cust', 'kota', '"Bogor"', jsonb_build_array($2::text), 'done', $5::jsonb, 'x'),
		('blk_e', $1, 'rn_inv', 'catatan', null, '["RI-001"]', 'queued', $5::jsonb, 'x')`, org, c1, keep, dup, actor)
	if _, err := f.e.Rename(f.ctx, f.owner, "rn_cust", c1, "PT-SINAR", false); err != nil {
		t.Fatal(err)
	}
	if n := f.one("select count(*) from rk_flow_date_runs where org_id = $1 and record = 'PT-SINAR'", org); n != int64(1) {
		t.Errorf("date run of the renamed record: %v", n)
	}
	js := func(id, col string) string {
		return str(f.one("select "+col+"::text from rk_bulk_edits where org_id = $1 and id = $2", org, id))
	}
	if got := js("blk_a", "names"); got != `["PT-SINAR", "`+keep+`"]` {
		t.Errorf("running job names: %s", got)
	}
	if got := js("blk_b", "value"); got != `"PT-SINAR"` {
		t.Errorf("queued link value: %s", got)
	}
	if got := js("blk_d", "names"); got != `["`+c1+`"]` {
		t.Errorf("a done job keeps what it did: %s", got)
	}
	if v := f.one("select value is null from rk_bulk_edits where org_id = $1 and id = 'blk_e'", org); v != true {
		t.Errorf("a null value stays null: %v", v)
	}
	// a merge: the target's claim of the day stays, the source's other day moves; the multilink value keeps keep once
	if _, err := f.e.Rename(f.ctx, f.owner, "rn_cust", dup, keep, true); err != nil {
		t.Fatal(err)
	}
	if n := f.one("select count(*) from rk_flow_date_runs where org_id = $1 and record = $2", org, keep); n != int64(2) {
		t.Errorf("claims of the target after the merge: %v", n)
	}
	if n := f.one("select count(*) from rk_flow_date_runs where org_id = $1 and record = $2", org, dup); n != int64(0) {
		t.Errorf("claims left on the merged source: %v", n)
	}
	if got := js("blk_c", "value"); got != `["`+keep+`"]` {
		t.Errorf("multilink value after the merge: %s", got)
	}

	// Gantt depends_on (0118) is a multilink: its join table follows the rename
	a := f.create("rn_task", map[string]any{"nama": "Bongkar", "mulai": "2026-12-01", "selesai": "2026-12-03"})
	b := f.create("rn_task", map[string]any{"nama": "Cat", "mulai": "2026-12-04", "selesai": "2026-12-05", "setelah": []any{a}})
	if _, err := f.e.Rename(f.ctx, f.owner, "rn_task", a, "TG-BONGKAR", false); err != nil {
		t.Fatal(err)
	}
	got := f.get("rn_task", b)["setelah"]
	if !reflect.DeepEqual(store.MultilinkNames(got), []string{"TG-BONGKAR"}) {
		t.Errorf("depends_on after the rename: %v", got)
	}
}

// Contract 0124 x 0116 §1, §2: a rename runs no flow, so a changed flow watching a link (whose before would hold the old
// name) does not run on the linking records, nor on the renamed record itself; an ordinary change still runs it.
func TestRenameRunsNoChangedFlow(t *testing.T) {
	files := map[string]string{}
	for k, v := range renameFiles {
		files[k] = v
	}
	files["crm/flows/rn_watch.rk"] = flowHead + `name: rn_watch
on: rn_inv.changed
fields: [pelanggan]
steps:
  - create: rn_note
    set: {jenis: "'ganti ' + before.pelanggan + ' -> ' + event.pelanggan"}
`
	files["crm/flows/rn_watch_cust.rk"] = flowHead + `name: rn_watch_cust
on: rn_cust.changed
fields: [nama, kota]
steps:
  - create: rn_note
    set: {jenis: "'pelanggan ' + before.name"}
`
	e, owner := approvalSetupFiles(t, files, "")
	f := &rnFix{t: t, e: e, ctx: context.Background(), owner: owner}
	c1 := f.create("rn_cust", map[string]any{"nama": "Sinar"})
	c2 := f.create("rn_cust", map[string]any{"nama": "Terang"})
	inv := f.create("rn_inv", map[string]any{"pelanggan": c1})
	notes := func() int64 { return f.one("select count(*) from r_rn_note where org_id = $1", owner.Org).(int64) }
	if _, err := e.Update(f.ctx, owner, "rn_inv", inv, map[string]any{"pelanggan": c2}); err != nil {
		t.Fatal(err)
	}
	if n := notes(); n != 1 {
		t.Fatalf("an ordinary change ran the flow %d times", n)
	}
	if _, err := e.Rename(f.ctx, owner, "rn_cust", c2, "PT-TERANG", false); err != nil {
		t.Fatal(err)
	}
	if n := notes(); n != 1 {
		t.Fatalf("the rename ran a changed flow: %d notes", n)
	}
	if got := str(f.get("rn_inv", inv)["pelanggan"]); got != "PT-TERANG" {
		t.Fatalf("link after the rename: %q", got)
	}
}
