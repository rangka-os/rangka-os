package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
)

// Personal data requests under UU PDP (contract 0128). The v0 catalogue's customer marks its name, phone, NPWP and a
// new e-mail field personal; a sales invoice gets a personal buyer name and phone besides its link to the customer.

func pdpEnv(t *testing.T) (e, mgr *env) {
	t.Helper()
	e = newEnv(t, false, func(apps, site string) {
		edit := func(rel string, pairs ...string) {
			p := filepath.Join(apps, rel)
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			s := string(b)
			for i := 0; i < len(pairs); i += 2 {
				if !strings.Contains(s, pairs[i]) {
					t.Fatalf("%s: %q not found", rel, pairs[i])
				}
				s = strings.Replace(s, pairs[i], pairs[i+1], 1)
			}
			os.WriteFile(p, []byte(s), 0o644)
		}
		edit("core/models/customer.rk",
			"    label: {id: Nama pelanggan}\n", "    label: {id: Nama pelanggan}\n    personal: true\n",
			"    label: {id: Nomor WhatsApp}\n", "    label: {id: Nomor WhatsApp}\n    personal: true\n  - name: email\n    type: email\n    label: {id: Surel}\n    personal: true\n",
			"    label: {id: NPWP}\n", "    label: {id: NPWP}\n    personal: true\n  - name: referred_by\n    type: link\n    to: customer\n    label: {id: Direferensikan oleh}\n")
		edit("sales/models/sales_invoice.rk",
			"  - name: outlet\n", "  - name: buyer_name\n    type: data\n    label: {id: Nama pembeli}\n    personal: true\n  - name: buyer_phone\n    type: phone\n    label: {id: HP pembeli}\n    personal: true\n  - name: outlet\n")
	})
	if _, err := auth.EnsureUser(context.Background(), e.s.DB, "manager@kopisenja.id", "Manajer", "rahasia-123", "kopi-senja", "sales_manager", "USR-002"); err != nil {
		t.Fatal(err)
	}
	e.login()
	return e, e.userEnv("manager@kopisenja.id", "rahasia-123")
}

func sqlOne(t *testing.T, e *env, q string, args ...any) any {
	t.Helper()
	res, err := e.s.DB.Query(context.Background(), q, args...)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) == 0 {
		return nil
	}
	return res.Rows[0][0]
}

const sari = "Bu Sari Wulandari"

func TestDataRequestErasure(t *testing.T) {
	e, mgr := pdpEnv(t)
	ctx := context.Background()
	e.must(200, "PATCH", "/api/v1/r/customer/CUST-0031", map[string]any{"customer_name": sari, "phone": "081234567890", "email": "sari@contoh.id"})
	e.must(200, "PATCH", "/api/v1/r/customer/CUST-0012", map[string]any{"referred_by": "CUST-0031"}) // another person, not a linked record
	inv := e.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0031", "outlet": "OUT-01", "buyer_name": sari,
		"buyer_phone": "081234567890", "notes": "Antar ke rumah " + sari, "items": []any{map[string]any{"item": "BRG-0044", "qty": 1}}}).JSON
	submitted := e.must(200, "POST", "/api/v1/r/sales_invoice/"+inv["name"].(string)+"/submit", map[string]any{"force": true}).JSON
	invName := submitted["name"].(string)
	total := submitted["grand_total"]
	draft := withKey(e, "pdp-1").must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0031", "outlet": "OUT-01", "buyer_name": sari,
		"items": []any{map[string]any{"item": "BRG-0101", "qty": 1}}}).JSON["name"].(string)
	gone := e.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0031", "outlet": "OUT-01", "buyer_name": sari,
		"items": []any{map[string]any{"item": "BRG-0101", "qty": 2}}}).JSON["name"].(string)
	e.must(204, "DELETE", "/api/v1/r/sales_invoice/"+gone, nil)
	e.must(201, "POST", "/api/v1/r/customer/CUST-0031/comments", map[string]any{"body": "Telepon " + sari + " besok"})
	e.must(201, "POST", "/api/v1/r/sales_invoice/"+invName+"/comments", map[string]any{"body": "Kirim ke " + sari + " sebelum jam 10"})
	if up := e.upload("/api/v1/r/customer/CUST-0031/attachments", "ktp.pdf", pdfBytes); up.Status != 201 {
		t.Fatalf("upload: %s", up.Body)
	}
	owner := userID(t, e, "ceo@saga.co.id")
	if _, err := e.s.DB.Exec(ctx, `insert into rk_notices (id, org_id, event_id, user_id, kind, severity, title, text, link)
		values ('ntc_pdp', 'kopi-senja', 'ev_pdp', $1, 'test', 'info', $2, 'dari ' || $3::text, $4)`, owner, invName+" untuk "+sari, sari, "/app/#/r/sales_invoice/"+invName); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.DB.Exec(ctx, `insert into rk_imports (id, org_id, import, file_sha, preview) values ('imp_pdp', 'kopi-senja', 'pelanggan', 'x', $1::jsonb)`,
		`[{"customer_name": "`+sari+`"}]`); err != nil {
		t.Fatal(err)
	}
	if n := sqlOne(t, e, "select count(*) from rk_idempotency where target = $1", "sales_invoice/"+draft); n != int64(1) {
		t.Fatalf("idempotency rows of the draft: %v", n)
	}

	// owner only; validation
	if r := mgr.do("GET", "/api/v1/data-requests", nil); r.Status != 403 || errCode(r) != "permission_denied" {
		t.Fatalf("manager lists: %d %s", r.Status, r.Body)
	}
	if r := mgr.do("POST", "/api/v1/data-requests", map[string]any{"kind": "erasure", "model": "customer", "record": "CUST-0031", "requester": "x"}); r.Status != 403 {
		t.Fatalf("manager creates: %d %s", r.Status, r.Body)
	}
	for _, c := range []struct {
		body   map[string]any
		status int
		code   string
	}{
		{map[string]any{"kind": "hapus", "model": "customer", "record": "CUST-0031", "requester": "Bu Sari"}, 422, ""},
		{map[string]any{"kind": "erasure", "model": "outlet", "record": "OUT-01", "requester": "Bu Sari"}, 422, "not_personal"},
		{map[string]any{"kind": "erasure", "model": "customer", "record": "CUST-9999", "requester": "Bu Sari"}, 404, "not_found"},
		{map[string]any{"kind": "erasure", "model": "customer", "record": "CUST-0031", "requester": "  "}, 422, ""},
		{map[string]any{"kind": "erasure", "model": "customer", "record": "CUST-0031", "requester": strings.Repeat("a", 201)}, 422, ""},
		{map[string]any{"kind": "erasure", "model": "customer", "record": "CUST-0031", "requester": "Bu Sari", "received_at": "2030-01-01T00:00:00Z"}, 422, ""},
		{map[string]any{"kind": "erasure", "model": "customer", "record": "CUST-0031", "requester": "Bu Sari", "received_at": "kemarin"}, 422, ""},
		{map[string]any{"kind": "erasure", "model": "customer", "record": "CUST-0031", "requester": "Bu Sari", "corrections": map[string]any{"phone": "1"}}, 422, ""},
	} {
		r := e.do("POST", "/api/v1/data-requests", c.body)
		if r.Status != c.status || (c.code != "" && errCode(r) != c.code) {
			t.Fatalf("create %v: %d %s", c.body, r.Status, r.Body)
		}
	}
	if r := e.raw("POST", "/api/v1/data-requests", "application/json", strings.NewReader(`{"notes": "`+strings.Repeat("x", 70<<10)+`"}`)); r.Status != 413 {
		t.Fatalf("a large body: %d", r.Status)
	}

	req := e.must(201, "POST", "/api/v1/data-requests", map[string]any{"kind": "erasure", "model": "customer", "record": "CUST-0031",
		"requester": "Bu Sari lewat WhatsApp", "notes": "Minta semua datanya dihapus"}).JSON
	id := req["id"].(string)
	recv, _ := time.Parse(time.RFC3339, req["received_at"].(string))
	due, _ := time.Parse(time.RFC3339, req["due_at"].(string))
	if !strings.HasPrefix(id, "pdr_") || req["state"] != "open" || req["due_basis"] != "target" || due.Sub(recv) != 72*time.Hour || req["overdue"] != false ||
		req["due_in_hours"] != 72.0 || req["title"] != sari || req["model_label"] != "Pelanggan" {
		t.Fatalf("created: %v", req)
	}
	one := e.must(200, "GET", "/api/v1/data-requests/"+id, nil).JSON
	if get(one, "scope", "subject", "live") != true || get(one, "scope", "subject", "title") != sari || get(one, "scope", "too_large") != false {
		t.Fatalf("scope: %v", one["scope"])
	}
	var invGroup map[string]any
	for _, g := range get(one, "scope", "linked").([]any) {
		if gm := g.(map[string]any); gm["model"] == "sales_invoice" {
			invGroup = gm
		} else if gm["model"] == "customer" {
			t.Fatalf("customers that link the subject are other people: %v", gm)
		}
	}
	if invGroup == nil || invGroup["count"] != 5.0 || invGroup["in_trash"] != 1.0 || invGroup["field"] != "customer" ||
		!strings.Contains(strings.Join(toStrings(invGroup["personal_fields"]), ","), "buyer_name") {
		t.Fatalf("linked invoices: %v", get(one, "scope", "linked"))
	}
	if l := e.must(200, "GET", "/api/v1/data-requests", nil).JSON; get(l, "counts", "open") != 1.0 || len(l["data"].([]any)) != 1 {
		t.Fatalf("list: %v", l)
	}

	// in person only
	tok := personToken(e, "ceo@saga.co.id", "kopi-senja")
	if r := tok.do("POST", "/api/v1/data-requests/"+id+"/complete", nil); r.Status != 403 || errCode(r) != "human_required" {
		t.Fatalf("token completes: %d %s", r.Status, r.Body)
	}
	if r := e.do("GET", "/api/v1/data-requests/"+id+"/export", nil); r.Status != 409 || errCode(r) != "not_access" {
		t.Fatalf("export of an erasure: %d %s", r.Status, r.Body)
	}
	done := e.must(200, "POST", "/api/v1/data-requests/"+id+"/complete", nil).JSON
	e.s.API.WaitCleanups()
	if done["state"] != "done" || done["requester"] != "Dihapus" || done["notes"] != "Dihapus" || done["closed_by"] != "ceo@saga.co.id" ||
		get(done, "outcome", "records") != 3.0 || get(done, "outcome", "trash") != 1.0 || get(done, "outcome", "attachments") != 1.0 {
		t.Fatalf("completed: %v", done)
	}

	// the customer: name carries the marker, contact data is empty, the rest stays
	cust := e.must(200, "GET", "/api/v1/r/customer/CUST-0031", nil).JSON
	if n, _ := cust["customer_name"].(string); !strings.HasPrefix(n, "Dihapus-") || len(n) != len("Dihapus-")+8 || cust["phone"] != "" || cust["email"] != "" ||
		cust["city"] != "Depok" || cust["credit_limit"] != 25000000.0 {
		t.Fatalf("customer after the erasure: %v", cust)
	}
	if other := e.must(200, "GET", "/api/v1/r/customer/CUST-0012", nil).JSON; other["customer_name"] != "CV Maju Jaya" || other["referred_by"] != "CUST-0031" {
		t.Fatalf("a customer referred by the subject was touched: %v", other)
	}
	// the submitted invoice stays valid: same total and docstatus, personal fields replaced
	got := e.must(200, "GET", "/api/v1/r/sales_invoice/"+invName, nil).JSON
	if got["docstatus"] != 1.0 || got["grand_total"] != total || got["customer"] != "CUST-0031" || got["buyer_phone"] != "" ||
		!strings.HasPrefix(got["buyer_name"].(string), "Dihapus-") || got["buyer_name"] == cust["customer_name"] {
		t.Fatalf("invoice after the erasure: %v", got)
	}
	if strings.Contains(string(e.must(200, "GET", "/api/v1/r/sales_invoice/"+invName, nil).Body), "Sari") {
		t.Fatal("the invoice still names the person")
	}
	// history: no value left, one anonymised version
	for _, path := range []string{"/api/v1/r/sales_invoice/" + invName + "/versions", "/api/v1/r/customer/CUST-0031/versions", "/api/v1/r/sales_invoice/" + draft + "/versions"} {
		v := e.must(200, "GET", path, nil)
		if strings.Contains(string(v.Body), "Sari") || strings.Contains(string(v.Body), "081234567890") {
			t.Fatalf("%s still holds a value: %s", path, v.Body)
		}
		if get(v.JSON, "data", 0, "op") != "anonymised" {
			t.Fatalf("%s: newest version %v", path, get(v.JSON, "data", 0))
		}
	}
	if v := sqlOne(t, e, "select count(*) from rk_record_versions where changes::text like '%Sari%' or changes::text like '%081234567890%'"); v != int64(0) {
		t.Fatalf("versions still holding values: %v", v)
	}
	// comments: the customer's gone, the invoice's cleaned; the customer's file gone
	if l := e.must(200, "GET", "/api/v1/r/customer/CUST-0031/comments", nil).JSON; len(l["data"].([]any)) != 0 {
		t.Fatalf("subject comments: %v", l)
	}
	if b := get(e.must(200, "GET", "/api/v1/r/sales_invoice/"+invName+"/comments", nil).JSON, "data", 0, "body"); b != "Kirim ke [dihapus] sebelum jam 10" {
		t.Fatalf("invoice comment: %v", b)
	}
	if l := e.must(200, "GET", "/api/v1/r/customer/CUST-0031/attachments", nil).JSON; len(l["data"].([]any)) != 0 {
		t.Fatalf("subject attachments: %v", l)
	}
	if exists(e.blobPath("kopi-senja", pdfBytes)) {
		t.Fatal("the subject's blob is left")
	}
	// Sampah: the deleted invoice is anonymised
	bin := e.must(200, "GET", "/api/v1/trash?model=sales_invoice", nil).JSON["data"].([]any)
	entry := e.must(200, "GET", "/api/v1/trash/sales_invoice/"+get(bin[0], "uid").(string), nil)
	if strings.Contains(string(entry.Body), "Sari") || !strings.Contains(string(entry.Body), "Dihapus-") {
		t.Fatalf("bin entry: %s", entry.Body)
	}
	// residual copies
	if n := sqlOne(t, e, "select title || ' ' || text from rk_notices where id = 'ntc_pdp'"); n != invName+" untuk [dihapus] dari [dihapus]" {
		t.Fatalf("notice: %v", n)
	}
	if n := sqlOne(t, e, "select preview::text from rk_imports where id = 'imp_pdp'"); strings.Contains(n.(string), "Sari") {
		t.Fatalf("import preview: %v", n)
	}
	if n := sqlOne(t, e, "select count(*) from rk_idempotency where target = $1", "sales_invoice/"+draft); n != int64(0) {
		t.Fatalf("idempotency rows left: %v", n)
	}
	// audit: counts, never values
	au := auditKinds(t, e, "data_request.completed")
	if len(au) != 1 || get(au[0], "data", "kind") != "erasure" || fmt.Sprint(get(au[0], "data", "records")) != "3" {
		t.Fatalf("audit: %v", au)
	}
	if b, _ := json.Marshal(auditKinds(t, e, "data_request.created")); strings.Contains(string(b), "Sari") {
		t.Fatalf("an audit entry holds the requester: %s", b)
	}

	// closed: no second completion, no rejection; notified once
	if r := e.do("POST", "/api/v1/data-requests/"+id+"/complete", nil); r.Status != 409 || errCode(r) != "not_open" {
		t.Fatalf("again: %d %s", r.Status, r.Body)
	}
	if r := e.do("POST", "/api/v1/data-requests/"+id+"/reject", map[string]any{"reason": "x"}); r.Status != 409 || errCode(r) != "not_open" {
		t.Fatalf("reject a done request: %d %s", r.Status, r.Body)
	}
	n1 := e.must(200, "POST", "/api/v1/data-requests/"+id+"/notified", nil).JSON
	n2 := e.must(200, "POST", "/api/v1/data-requests/"+id+"/notified", nil).JSON
	if n1["notified_at"] == nil || n1["notified_at"] != n2["notified_at"] {
		t.Fatalf("notified: %v %v", n1["notified_at"], n2["notified_at"])
	}
}

// Access: the copy first, then completion; the ZIP holds the subject, its invoices, their history, the comments, the
// audit, the file and the summary.
func TestDataRequestAccess(t *testing.T) {
	e, _ := pdpEnv(t)
	e.must(200, "PATCH", "/api/v1/r/customer/CUST-0012", map[string]any{"city": "Jakarta Pusat"})
	e.must(201, "POST", "/api/v1/r/customer/CUST-0012/comments", map[string]any{"body": "Pelanggan lama"})
	if up := e.upload("/api/v1/r/customer/CUST-0012/attachments", "ktp.pdf", pdfBytes); up.Status != 201 {
		t.Fatalf("upload: %s", up.Body)
	}
	id := e.must(201, "POST", "/api/v1/data-requests", map[string]any{"kind": "access", "model": "customer", "record": "CUST-0012",
		"requester": "CV Maju Jaya lewat surel"}).JSON["id"].(string)
	if r := e.do("POST", "/api/v1/data-requests/"+id+"/complete", nil); r.Status != 409 || errCode(r) != "not_exported" {
		t.Fatalf("complete before the copy: %d %s", r.Status, r.Body)
	}
	tok := personToken(e, "ceo@saga.co.id", "kopi-senja")
	if r := tok.do("GET", "/api/v1/data-requests/"+id+"/export", nil); r.Status != 403 || errCode(r) != "human_required" {
		t.Fatalf("token export: %d %s", r.Status, r.Body)
	}
	r := e.must(200, "GET", "/api/v1/data-requests/"+id+"/export", nil)
	if r.Header.Get("Content-Type") != "application/zip" || !strings.Contains(r.Header.Get("Content-Disposition"), "data-pribadi-customer-CUST-0012-") ||
		r.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("export headers: %v", r.Header)
	}
	zr, err := zip.NewReader(bytes.NewReader(r.Body), int64(len(r.Body)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		files[f.Name] = b
	}
	need := []string{"permintaan.json", "data/customer/CUST-0012.json", "audit.json", "ringkasan.html", "komentar/customer/CUST-0012.json", "riwayat/customer/CUST-0012.json"}
	for _, n := range need {
		if _, ok := files[n]; !ok {
			t.Fatalf("%s missing from the copy: %v", n, zipNames(files))
		}
	}
	invoices, file := 0, false
	for n, b := range files {
		if strings.HasPrefix(n, "data/sales_invoice/") {
			invoices++
		}
		if strings.HasPrefix(n, "lampiran/customer/CUST-0012/") && strings.HasSuffix(n, "-ktp.pdf") && bytes.Equal(b, pdfBytes) {
			file = true
		}
	}
	if invoices == 0 || !file {
		t.Fatalf("invoices %d, file %v: %v", invoices, file, zipNames(files))
	}
	var subj map[string]any
	json.Unmarshal(files["data/customer/CUST-0012.json"], &subj)
	if get(subj, "subject") != true || get(subj, "record", "customer_name") != "CV Maju Jaya" || get(subj, "record", "_rid") != nil {
		t.Fatalf("subject record: %v", subj)
	}
	if !strings.Contains(string(files["ringkasan.html"]), "CV Maju Jaya") || !strings.Contains(string(files["komentar/customer/CUST-0012.json"]), "Pelanggan lama") {
		t.Fatal("summary or comments")
	}
	var meta map[string]any
	json.Unmarshal(files["permintaan.json"], &meta)
	if get(meta, "request", "id") != id || get(meta, "files") != 1.0 {
		t.Fatalf("permintaan.json: %v", meta)
	}
	if au := auditKinds(t, e, "data_request.exported"); len(au) != 1 {
		t.Fatalf("export audit: %v", au)
	}
	done := e.must(200, "POST", "/api/v1/data-requests/"+id+"/complete", nil).JSON
	if done["state"] != "done" || done["exported_at"] == nil {
		t.Fatalf("access done: %v", done)
	}
	e.must(200, "GET", "/api/v1/data-requests/"+id+"/export", nil) // the owner downloads it again
	// the customer is untouched
	if c := e.must(200, "GET", "/api/v1/r/customer/CUST-0012", nil).JSON; c["customer_name"] != "CV Maju Jaya" {
		t.Fatalf("customer after access: %v", c)
	}
}

func zipNames(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// Correction through the engine; refused on a submitted document (the request stays open); reject; deadlines.
func TestDataRequestCorrectionRejectDeadlines(t *testing.T) {
	e, _ := pdpEnv(t)
	for _, c := range []struct {
		corr map[string]any
		code string
	}{
		{map[string]any{"credit_limit": 1}, "not_personal"},
		{map[string]any{"warna": "biru"}, "unknown_field"},
	} {
		r := e.do("POST", "/api/v1/data-requests", map[string]any{"kind": "correction", "model": "customer", "record": "CUST-0047", "requester": "Toko", "corrections": c.corr})
		if r.Status != 422 || get(r.JSON, "errors", 0, "code") != c.code {
			t.Fatalf("corrections %v: %d %s", c.corr, r.Status, r.Body)
		}
	}
	if r := e.do("POST", "/api/v1/data-requests", map[string]any{"kind": "correction", "model": "customer", "record": "CUST-0047", "requester": "Toko"}); r.Status != 422 {
		t.Fatalf("correction without changes: %d", r.Status)
	}
	id := e.must(201, "POST", "/api/v1/data-requests", map[string]any{"kind": "correction", "model": "customer", "record": "CUST-0047",
		"requester": "Toko Sumber Rejeki", "corrections": map[string]any{"phone": "081299990000"}}).JSON
	if id["due_basis"] != "uu_pdp_30_1" {
		t.Fatalf("correction basis: %v", id["due_basis"])
	}
	done := e.must(200, "POST", "/api/v1/data-requests/"+id["id"].(string)+"/complete", nil).JSON
	if done["state"] != "done" || get(done, "outcome", "fields") != 1.0 {
		t.Fatalf("corrected: %v", done)
	}
	if c := e.must(200, "GET", "/api/v1/r/customer/CUST-0047", nil).JSON; c["phone"] != "081299990000" {
		t.Fatalf("phone after the correction: %v", c["phone"])
	}
	if v := e.must(200, "GET", "/api/v1/r/customer/CUST-0047/versions", nil).JSON; get(v, "data", 0, "op") != "updated" {
		t.Fatalf("correction version: %v", get(v, "data", 0))
	}

	// a submitted invoice cannot be corrected: cancel and amend it
	inv := e.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0047", "outlet": "OUT-01", "buyer_name": "Pak Joko",
		"items": []any{map[string]any{"item": "BRG-0101", "qty": 1}}}).JSON["name"].(string)
	inv = e.must(200, "POST", "/api/v1/r/sales_invoice/"+inv+"/submit", map[string]any{"force": true}).JSON["name"].(string)
	sub := e.must(201, "POST", "/api/v1/data-requests", map[string]any{"kind": "correction", "model": "sales_invoice", "record": inv,
		"requester": "Pak Joko", "corrections": map[string]any{"buyer_name": "Pak Joko Susilo"}}).JSON["id"].(string)
	if r := e.do("POST", "/api/v1/data-requests/"+sub+"/complete", nil); r.Status < 400 || r.Status == 500 {
		t.Fatalf("correcting a submitted invoice: %d %s", r.Status, r.Body)
	}
	if s := e.must(200, "GET", "/api/v1/data-requests/"+sub, nil).JSON["state"]; s != "open" {
		t.Fatalf("after a refused correction: %v", s)
	}
	if r := e.do("POST", "/api/v1/data-requests/"+sub+"/notified", nil); r.Status != 409 || errCode(r) != "still_open" {
		t.Fatalf("notified while open: %d %s", r.Status, r.Body)
	}
	if r := e.do("POST", "/api/v1/data-requests/"+sub+"/reject", map[string]any{"reason": " "}); r.Status != 422 {
		t.Fatalf("reject without a reason: %d", r.Status)
	}
	rej := e.must(200, "POST", "/api/v1/data-requests/"+sub+"/reject", map[string]any{"reason": "Faktur sudah dilaporkan; dibuat faktur pengganti"}).JSON
	if rej["state"] != "rejected" || rej["reason"] != "Faktur sudah dilaporkan; dibuat faktur pengganti" || rej["closed_at"] == nil {
		t.Fatalf("rejected: %v", rej)
	}

	// deadlines: received 80 hours ago is overdue; 60 hours ago is due within a day
	now := fixedNow()
	e.must(201, "POST", "/api/v1/data-requests", map[string]any{"kind": "access", "model": "customer", "record": "CUST-0058", "requester": "Warung",
		"received_at": now.Add(-80 * time.Hour).Format(time.RFC3339)})
	soon := e.must(201, "POST", "/api/v1/data-requests", map[string]any{"kind": "access", "model": "customer", "record": "CUST-0058", "requester": "Warung",
		"received_at": now.Add(-60 * time.Hour).Format(time.RFC3339)}).JSON
	if soon["due_basis"] != "uu_pdp_32_2" || soon["due_in_hours"] != 12.0 || soon["overdue"] != false {
		t.Fatalf("due soon: %v", soon)
	}
	l := e.must(200, "GET", "/api/v1/data-requests?state=open", nil).JSON
	if get(l, "counts", "open") != 2.0 || get(l, "counts", "overdue") != 1.0 || get(l, "counts", "due_soon") != 1.0 || len(l["data"].([]any)) != 2 ||
		get(l, "data", 1, "overdue") != true || get(l, "data", 1, "due_in_hours") != -8.0 {
		t.Fatalf("open list: %v", l)
	}
	if p := e.must(200, "GET", "/api/v1/data-requests?limit=1", nil).JSON; p["next"] == nil || len(p["data"].([]any)) != 1 {
		t.Fatalf("paging: %v", p)
	} else if p2 := e.must(200, "GET", "/api/v1/data-requests?limit=1&before="+p["next"].(string), nil).JSON; get(p2, "data", 0, "id") == get(p, "data", 0, "id") {
		t.Fatalf("second page repeats the first: %v", p2)
	}
	e.must(400, "GET", "/api/v1/data-requests?state=semua", nil)
}
