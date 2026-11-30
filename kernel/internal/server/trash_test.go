package server

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Sampah over REST and MCP (contract 0104): a deleted invoice keeps its attachment and blob, is listed and shown,
// comes back with the same attachment id, and the owner purges it in person, which removes the blob.
func TestTrashAPI(t *testing.T) {
	e := newEnv(t, false, nil)
	e.login()
	name := e.newInvoice()
	up := e.upload("/api/v1/r/sales_invoice/"+name+"/attachments", "po.pdf", pdfBytes)
	if up.Status != 201 {
		t.Fatalf("upload: %s", up.Body)
	}
	attID := up.JSON["id"].(string)
	blob := e.blobPath("kopi-senja", pdfBytes)
	if m := e.must(200, "GET", "/api/v1/meta", nil).JSON; get(m, "models", "sales_invoice", "trash") != true {
		t.Fatalf("meta trash: %v", get(m, "models", "sales_invoice", "trash"))
	}

	e.must(204, "DELETE", "/api/v1/r/sales_invoice/"+name, nil)
	e.must(404, "GET", "/api/v1/r/sales_invoice/"+name, nil)
	if !exists(blob) {
		t.Fatal("the blob of a record in Sampah was removed")
	}
	l := e.must(200, "GET", "/api/v1/trash?model=sales_invoice", nil).JSON
	data := l["data"].([]any)
	if len(data) != 1 || get(data[0], "name") != name || get(data[0], "attachments") != 1.0 || get(data[0], "can_restore") != true ||
		get(data[0], "can_purge") != true || l["retention_days"] != 30.0 {
		t.Fatalf("list: %v", l)
	}
	uid := get(data[0], "uid").(string)
	one := e.must(200, "GET", "/api/v1/trash/sales_invoice/"+uid, nil).JSON
	if get(one, "files", 0, "id") != attID || get(one, "record", "name") != name || len(get(one, "record", "items").([]any)) != 1 {
		t.Fatalf("entry: %v", one)
	}
	if strings.Contains(fmt.Sprint(one), "_rid") {
		t.Fatal("_rid in a bin entry")
	}
	e.must(400, "GET", "/api/v1/trash/sales_invoice/not-a-uid", nil)
	e.must(404, "GET", "/api/v1/trash/sales_invoice/6f1c2b8e-1d2a-4c3b-9e4f-5a6b7c8d9e0f", nil)

	tok := personToken(e, "ceo@saga.co.id", "kopi-senja")
	mv := call(tok, "rangka_trash", map[string]any{"model": "sales_invoice"})
	if d, _ := mv["data"].([]any); len(d) != 1 || get(d[0], "uid") != uid {
		t.Fatalf("mcp list: %v", mv)
	}
	if m1 := call(tok, "rangka_trash", map[string]any{"model": "sales_invoice", "uid": uid}); get(m1, "record", "name") != name {
		t.Fatalf("mcp entry: %v", m1)
	}

	back := e.must(200, "POST", "/api/v1/trash/sales_invoice/"+uid+"/restore", nil).JSON
	if back["name"] != name {
		t.Fatalf("restore: %v", back)
	}
	atts := e.must(200, "GET", "/api/v1/r/sales_invoice/"+name+"/attachments", nil).JSON["data"].([]any)
	if len(atts) != 1 || get(atts[0], "id") != attID {
		t.Fatalf("attachments after restore: %v", atts)
	}
	if dl := e.must(200, "GET", get(atts[0], "url").(string), nil); !bytes.Equal(dl.Body, pdfBytes) {
		t.Fatal("download after restore")
	}
	if v := e.must(200, "GET", "/api/v1/r/sales_invoice/"+name+"/versions", nil).JSON; get(v, "uid") != uid || get(v, "data", 0, "op") != "restored" {
		t.Fatalf("history after restore: %v", v)
	}
	e.must(404, "POST", "/api/v1/trash/sales_invoice/"+uid+"/restore", nil)

	// purge: the owner in person; a token is refused; the blob goes with the last reference
	e.must(204, "DELETE", "/api/v1/r/sales_invoice/"+name, nil)
	if r := tok.do("DELETE", "/api/v1/trash/sales_invoice/"+uid, nil); r.Status != 403 || errCode(r) != "human_required" {
		t.Fatalf("token purge: %d %s", r.Status, r.Body)
	}
	if r := e.must(200, "DELETE", "/api/v1/trash/sales_invoice/"+uid, nil).JSON; r["purged"] != true {
		t.Fatalf("purge: %v", r)
	}
	e.s.API.WaitCleanups() // a purge removes its files after answering (contract 0104 §6)
	if exists(blob) {
		t.Fatal("blob left after the purge")
	}
	e.must(404, "POST", "/api/v1/trash/sales_invoice/"+uid+"/restore", nil)
	if au := e.must(200, "GET", "/api/v1/system/audit?kind=trash.purged", nil).JSON["data"].([]any); len(au) != 1 {
		t.Fatalf("purge audit: %v", au)
	}
}

// The hourly purge removes entries past the retention and then their unused blobs (contract 0104 §7).
func TestTrashExpireRemovesBlobs(t *testing.T) {
	e := newEnv(t, false, nil)
	e.login()
	name := e.newInvoice()
	if up := e.upload("/api/v1/r/sales_invoice/"+name+"/attachments", "po.pdf", pdfBytes); up.Status != 201 {
		t.Fatalf("upload: %s", up.Body)
	}
	blob := e.blobPath("kopi-senja", pdfBytes)
	e.must(204, "DELETE", "/api/v1/r/sales_invoice/"+name, nil)
	ctx := pg.WithOrg(context.Background(), "")
	if _, err := e.s.DB.Exec(ctx, "update rk_deleted_records set deleted_at = now() - interval '40 days'"); err != nil {
		t.Fatal(err)
	}
	e.s.expireTrash(ctx, time.Now(), time.Time{})
	if n := dbOne(e, "select count(*) from rk_deleted_records"); n != int64(0) {
		t.Fatalf("entries left: %v", n)
	}
	if exists(blob) {
		t.Fatal("blob left after the retention purge")
	}
}

// A change set that lowers trash.retention_days is high risk with the reason, and its apply is audited.
func TestTrashRetentionChangeSet(t *testing.T) {
	e := newEnv(t, false, nil)
	e.login()
	cs := e.must(201, "POST", "/api/v1/changesets", map[string]any{"title": "Sampah seminggu", "ops": []any{map[string]any{"op": "patch", "path": "config.rk",
		"patch": []any{map[string]any{"op": "add", "path": "/trash", "value": map[string]any{"retention_days": 7}}}}}}).JSON
	if cs["risk"] != "high" || !strings.Contains(fmt.Sprint(cs), "lowers config.trash.retention_days from 30 to 7") {
		t.Fatalf("lowered trash retention: %v", cs)
	}
	id := cs["id"].(string)
	for _, step := range []string{"validate", "preview", "approve", "apply"} {
		e.must(200, "POST", "/api/v1/changesets/"+id+"/"+step, nil)
	}
	if d := e.s.Engine.TrashRetentionDays("kopi-senja"); d != 7 {
		t.Fatalf("after apply: %d", d)
	}
	au := e.must(200, "GET", "/api/v1/system/audit?kind=trash.retention_changed", nil).JSON["data"].([]any)
	if len(au) != 1 || !strings.Contains(get(au[0], "summary").(string), "30 → 7") {
		t.Fatalf("retention audit: %v", au)
	}
	if au := e.must(200, "GET", "/api/v1/system/audit?kind=history.retention_changed", nil).JSON["data"].([]any); len(au) != 0 {
		t.Fatalf("a trash change audited as history: %v", au)
	}
}

// POST /api/v1/trash/purge (contract 0104 §6): the owner in person purges a selection or empties Sampah, and the blobs
// nothing points at any more go.
func TestTrashPurgeManyAPI(t *testing.T) {
	e := newEnv(t, false, nil)
	e.login()
	n1, n2 := e.newInvoice(), e.newInvoice()
	if up := e.upload("/api/v1/r/sales_invoice/"+n1+"/attachments", "po.pdf", pdfBytes); up.Status != 201 {
		t.Fatalf("upload: %s", up.Body)
	}
	blob := e.blobPath("kopi-senja", pdfBytes)
	e.must(204, "DELETE", "/api/v1/r/sales_invoice/"+n1, nil)
	e.must(204, "DELETE", "/api/v1/r/sales_invoice/"+n2, nil)
	l := e.must(200, "GET", "/api/v1/trash?model=sales_invoice", nil).JSON["data"].([]any)
	if len(l) != 2 {
		t.Fatalf("Sampah: %v", l)
	}
	var first map[string]any
	for _, x := range l {
		if get(x, "name") == n1 {
			first = map[string]any{"model": "sales_invoice", "uid": get(x, "uid")}
		}
	}
	tok := personToken(e, "ceo@saga.co.id", "kopi-senja")
	if r := tok.do("POST", "/api/v1/trash/purge", map[string]any{"all": true}); r.Status != 403 || errCode(r) != "human_required" {
		t.Fatalf("token bulk purge: %d %s", r.Status, r.Body)
	}
	e.must(400, "POST", "/api/v1/trash/purge", map[string]any{"entries": []any{}})
	if r := e.must(200, "POST", "/api/v1/trash/purge", map[string]any{"entries": []any{first}}).JSON; r["purged"] != 1.0 {
		t.Fatalf("selected purge: %v", r)
	}
	e.s.API.WaitCleanups() // a purge removes its files after answering (contract 0104 §6)
	if exists(blob) {
		t.Fatal("blob left after the selected purge")
	}
	if r := e.must(200, "POST", "/api/v1/trash/purge", map[string]any{"all": true}).JSON; r["purged"] != 1.0 || r["more"] != false {
		t.Fatalf("empty Sampah: %v", r)
	}
	if au := e.must(200, "GET", "/api/v1/system/audit?kind=trash.emptied", nil).JSON["data"].([]any); len(au) != 1 {
		t.Fatalf("emptied audit: %v", au)
	}
}

// Fix round 2 R1 over REST and MCP: text only in an entry the caller cannot read gives the same answer as text nowhere.
func TestTrashSearchNoHiddenOracleAPI(t *testing.T) {
	owner, staff := scopedEnv(t, []string{"OUT-01"})
	mk := func(outlet, notes string) {
		n := owner.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0012", "outlet": outlet, "notes": notes,
			"items": []any{map[string]any{"item": "BRG-0044", "qty": 1}}}).JSON["name"].(string)
		owner.must(204, "DELETE", "/api/v1/r/sales_invoice/"+n, nil)
	}
	mk("OUT-02", "kode-QX7731") // another outlet: the staff member cannot read it
	mk("OUT-01", "biasa")
	shape := func(v map[string]any) string { return fmt.Sprintf("%d %v", len(v["data"].([]any)), v["next"]) }
	a := staff.must(200, "GET", "/api/v1/trash?q=kode-QX77", nil).JSON
	b := staff.must(200, "GET", "/api/v1/trash?q=kode-QX99", nil).JSON
	if shape(a) != shape(b) || len(a["data"].([]any)) != 0 {
		t.Fatalf("REST: q=QX77 %s, q=QX99 %s", shape(a), shape(b))
	}
	tok := personToken(staff, "staff@example.test", "kopi-senja")
	ma := call(tok, "rangka_trash", map[string]any{"q": "kode-QX77"})
	mb := call(tok, "rangka_trash", map[string]any{"q": "kode-QX99"})
	if shape(ma) != shape(mb) || len(ma["data"].([]any)) != 0 {
		t.Fatalf("MCP: q=QX77 %s, q=QX99 %s", shape(ma), shape(mb))
	}
	if v := owner.must(200, "GET", "/api/v1/trash?q=kode-QX77", nil).JSON; len(v["data"].([]any)) != 0 {
		t.Fatalf("notes is not the title: the owner's search matches names and titles only: %v", v)
	}
}
