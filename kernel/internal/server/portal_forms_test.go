package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Public web forms (contract 0129): a site form, attachments, consent and notices on intake pages.

// a JPEG header: what http.DetectContentType reads as image/jpeg (pngBytes is workfields_test.go's PNG)
var jpegBytes = append([]byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0}, bytes.Repeat([]byte{2}, 64)...)

const keluhan = "/p/kopi-senja/keluhan"

func formsEnv(t *testing.T, edit func(dir string)) *env {
	t.Helper()
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	e := openPortalEnvWith(t, edit)
	e.login()
	e.must(201, "POST", "/api/v1/portal/keluhan/open", map[string]any{})
	return e
}

// visitorUpload posts one file to path/upload from addr as the intake page does: form, website, then file.
func (e *env) visitorUpload(path, addr, form, honey, filename string, data []byte) *resp {
	e.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("form", form)
	mw.WriteField("website", honey)
	if data != nil {
		fw, _ := mw.CreateFormFile("file", filename)
		fw.Write(data)
	}
	mw.Close()
	req, _ := http.NewRequest("POST", e.ts.URL+path+"/upload", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Forwarded-For", addr)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	r := &resp{Status: res.StatusCode, Header: res.Header, Body: b}
	json.Unmarshal(b, &r.JSON)
	return r
}

// later moves the engine clock to base+d for the rest of the test.
func (e *env) later(base time.Time, d time.Duration) {
	e.s.Engine.Now = func() time.Time { return base.Add(d) }
}

func TestPortalSiteForm(t *testing.T) {
	e := formsEnv(t, nil)
	// the site form is listed with the module's pages and opens like them
	list := e.must(200, "GET", "/api/v1/portal", nil).JSON["data"].([]any)
	found := false
	for _, x := range list {
		if get(x, "name") == "keluhan" && get(x, "type") == "intake" && get(x, "site") == true {
			found = true
		}
	}
	if !found {
		t.Fatalf("site form not listed: %v", list)
	}
	d := e.at("10.1.0.1").must(200, "GET", keluhan+"/data", nil).JSON
	if get(d, "page", "label") != "Keluhan" || get(d, "consent") != "Saya setuju data saya dipakai untuk menjawab keluhan ini." {
		t.Fatalf("data = %v", d)
	}
	att := d["attachments"].(map[string]any)
	if att["label"] != "Foto barang" || att["max_files"] != 2.0 || att["max_mb"] != 1.0 || att["required"] != true ||
		fmt.Sprint(att["accept"]) != "[image/jpeg image/png image/webp]" {
		t.Fatalf("attachments = %v", att)
	}
	// personal fields are marked (contract 0129 §3): alamat is, pesan and the visitor's name are not
	for _, f := range d["fields"].([]any) {
		if p := get(f, "name") == "alamat"; (get(f, "personal") == true) != p {
			t.Fatalf("field %v: personal mark", f)
		}
	}
	if get(d, "visitor", "name", "personal") != nil {
		t.Fatalf("visitor = %v", d["visitor"])
	}
	// the module's form has no attachments and no consent
	e.must(201, "POST", "/api/v1/portal/kontak/open", map[string]any{})
	k := e.at("10.1.0.2").must(200, "GET", "/p/kopi-senja/kontak/data", nil).JSON
	if k["attachments"] != nil || k["consent"] != nil {
		t.Fatalf("kontak data = %v", k)
	}
}

// A site page replaces the module's page of the same name (contract 0129 §1): the address stays, the form changes.
func TestPortalSiteFormReplaces(t *testing.T) {
	e := formsEnv(t, func(dir string) {
		os.WriteFile(filepath.Join(dir, "site", "portal", "kontak.rk"), []byte(`type: intake
model: prospek
label: {id: Kontak kami}
fields:
  - {field: pesan, required: true}
thanks: {id: Siap.}
`), 0o644)
	})
	e.must(201, "POST", "/api/v1/portal/kontak/open", map[string]any{})
	d := e.at("10.1.1.1").must(200, "GET", "/p/kopi-senja/kontak/data", nil).JSON
	if get(d, "page", "label") != "Kontak kami" || len(d["fields"].([]any)) != 1 {
		t.Fatalf("replaced kontak = %v", d)
	}
}

func TestPortalUploads(t *testing.T) {
	e := formsEnv(t, nil)
	base := fixedNow()
	e.s.Engine.Now = func() time.Time { return base }
	form := func(addr string) string { return e.formAt(keluhan, addr, base) }
	e.later(base, 3*time.Second)

	r := e.visitorUpload(keluhan, "10.2.0.1", form("10.2.0.1"), "", "foto.png", pngBytes)
	id, _ := r.JSON["upload"].(string)
	if r.Status != 201 || !strings.HasPrefix(id, "pu_") || len(id) != 35 || r.JSON["content_type"] != "image/png" ||
		r.JSON["filename"] != "foto.png" || r.JSON["size"] != float64(len(pngBytes)) {
		t.Fatalf("upload = %d %s", r.Status, r.Body)
	}
	if n := e.scalar(`select count(*) from rk_portal_uploads where id = $1 and org_id = 'kopi-senja'`, id); n != int64(1) {
		t.Fatalf("pending rows = %v", n)
	}
	if !exists(e.blobPath("kopi-senja", pngBytes)) {
		t.Fatal("blob not stored")
	}

	refuse := func(name string, r *resp, status int, c string) {
		t.Helper()
		if r.Status != status || (c != "" && code(r) != c) {
			t.Fatalf("%s = %d %s, want %d %s", name, r.Status, r.Body, status, c)
		}
	}
	// the sniffed type decides: a text file named .png is refused, and its bytes are not kept
	txt := []byte("bukan gambar, hanya teks biasa")
	refuse("text as png", e.visitorUpload(keluhan, "10.2.1.1", form("10.2.1.1"), "", "x.png", txt), 415, "portal_file_type")
	if exists(e.blobPath("kopi-senja", txt)) {
		t.Fatal("refused blob kept")
	}
	refuse("pdf on an image-only form", e.visitorUpload(keluhan, "10.2.1.2", form("10.2.1.2"), "", "a.pdf", []byte("%PDF-1.4\n%..")), 415, "portal_file_type")
	big := append(append([]byte{}, pngBytes...), bytes.Repeat([]byte{0}, 1<<20)...)
	refuse("over max_mb", e.visitorUpload(keluhan, "10.2.1.3", form("10.2.1.3"), "", "big.png", big), 413, "portal_file_too_large")
	refuse("no file", e.visitorUpload(keluhan, "10.2.1.4", form("10.2.1.4"), "", "", nil), 400, "portal_upload")
	refuse("no form token", e.visitorUpload(keluhan, "10.2.1.5", "", "", "f.png", pngBytes), 400, "portal_form_stale")
	young := e.formAt(keluhan, "10.2.1.6", base.Add(2*time.Second))
	refuse("form too fresh", e.visitorUpload(keluhan, "10.2.1.6", young, "", "f.png", pngBytes), 400, "portal_form_stale")
	refuse("empty file", e.visitorUpload(keluhan, "10.2.1.7", form("10.2.1.7"), "", "f.png", []byte{}), 400, "portal_upload")
	// a page without attachments has no upload route
	e.must(201, "POST", "/api/v1/portal/kontak/open", map[string]any{})
	kf := e.formAt("/p/kopi-senja/kontak", "10.2.1.8", base)
	refuse("kontak", e.visitorUpload("/p/kopi-senja/kontak", "10.2.1.8", kf, "", "f.png", pngBytes), 404, "")

	// honeypot: the same 201, nothing stored
	before := e.scalar(`select count(*) from rk_portal_uploads`)
	hp := e.visitorUpload(keluhan, "10.2.2.1", form("10.2.2.1"), "http://spam", "f.jpg", jpegBytes)
	if hp.Status != 201 || !strings.HasPrefix(fmt.Sprint(hp.JSON["upload"]), "pu_") || e.scalar(`select count(*) from rk_portal_uploads`) != before ||
		exists(e.blobPath("kopi-senja", jpegBytes)) {
		t.Fatalf("honeypot = %d %s", hp.Status, hp.Body)
	}

	// the bucket per address: 10, then 429 with Retry-After
	f := form("10.2.3.1")
	for i := 0; i < 10; i++ {
		if r := e.visitorUpload(keluhan, "10.2.3.1", f, "", "f.png", pngBytes); r.Status != 201 {
			t.Fatalf("upload %d = %d %s", i, r.Status, r.Body)
		}
	}
	r = e.visitorUpload(keluhan, "10.2.3.1", f, "", "f.png", pngBytes)
	if r.Status != 429 || code(r) != "rate_limited" || r.Header.Get("Retry-After") == "" {
		t.Fatalf("11th upload = %d %s %v", r.Status, r.Body, r.Header)
	}
}

// Uploads per link per day stop at daily_max × max_files (contract 0129 §2).
func TestPortalUploadDailyCap(t *testing.T) {
	e := formsEnv(t, func(dir string) {
		p := filepath.Join(dir, "site", "portal", "keluhan.rk")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, append(b, []byte("daily_max: 1\n")...), 0o644) // 1 × 2 files
	})
	base := fixedNow()
	e.later(base, 3*time.Second)
	for i, want := range []int{201, 201, 429} {
		addr := fmt.Sprintf("10.3.0.%d", i+1)
		r := e.visitorUpload(keluhan, addr, e.formAt(keluhan, addr, base), "", "f.png", pngBytes)
		if r.Status != want || (want == 429 && code(r) != "portal_daily_max") {
			t.Fatalf("upload %d = %d %s, want %d", i, r.Status, r.Body, want)
		}
	}
}

func TestPortalSubmitWithUploads(t *testing.T) {
	e := formsEnv(t, nil)
	ctx := context.Background()
	kantor := addMember(e, "kantor@contoh.test", "kopi-senja", "kantor")
	kasir := addMember(e, "kasir@contoh.test", "kopi-senja", "kasir")
	base := fixedNow()
	e.later(base, 3*time.Second)
	upload := func(addr string, data []byte) string {
		t.Helper()
		r := e.visitorUpload(keluhan, addr, e.formAt(keluhan, addr, base), "", "f.png", data)
		if r.Status != 201 {
			t.Fatalf("upload = %d %s", r.Status, r.Body)
		}
		return r.JSON["upload"].(string)
	}
	submit := func(addr string, b map[string]any) *resp {
		t.Helper()
		b["form"] = e.formAt(keluhan, addr, base)
		return e.at(addr).do("POST", keluhan+"/submit", b)
	}
	ok := func(uploads ...any) map[string]any {
		return map[string]any{"visitor": map[string]any{"name": "Sari"}, "fields": map[string]any{"pesan": "Gelas retak", "alamat": "Jl. Mawar 3"},
			"consent": true, "uploads": uploads}
	}
	u1, u2 := upload("10.4.0.1", pngBytes), upload("10.4.0.1", jpegBytes)

	// refusals before anything is written
	refuse := func(name, addr string, b map[string]any, c, key string) {
		t.Helper()
		r := submit(addr, b)
		if r.Status != 400 || code(r) != c || get(r.JSON, "error", "key") != key {
			t.Fatalf("%s = %d %s, want 400 %s %s", name, r.Status, r.Body, c, key)
		}
	}
	noConsent := ok(u1)
	delete(noConsent, "consent")
	refuse("no consent", "10.4.1.1", noConsent, "portal_consent", "consent")
	refuse("no file", "10.4.1.2", ok(), "portal_required", "attachments")
	refuse("unknown upload", "10.4.1.3", ok("pu_00000000000000000000000000000000"), "portal_upload", "attachments")
	refuse("too many", "10.4.1.4", ok(u1, u2, "pu_x"), "portal_upload", "attachments")
	refuse("repeated", "10.4.1.5", ok(u1, u1), "portal_upload", "attachments")
	refuse("not strings", "10.4.1.6", ok(7), "portal_upload", "attachments")
	if n := len(e.prospek()); n != 0 {
		t.Fatalf("records after refusals = %d", n)
	}

	// sent with an Idempotency-Key, as the page does: the notice and the timeline are writes of their own
	sb := ok(u1, u2)
	sb["form"] = e.formAt(keluhan, "10.4.2.1", base)
	vis := e.at("10.4.2.1")
	vis.hdr.Set("Idempotency-Key", "in-0129-test")
	r := vis.do("POST", keluhan+"/submit", sb)
	if r.Status != 201 || r.JSON["thanks"] != "Keluhan kamu sudah kami terima." {
		t.Fatalf("submit = %d %s", r.Status, r.Body)
	}
	recs := e.prospek()
	if len(recs) != 1 {
		t.Fatalf("records = %v", recs)
	}
	name := get(recs[0], "name").(string)
	if get(recs[0], "alamat") != "Jl. Mawar 3" || !strings.HasPrefix(fmt.Sprint(get(recs[0], "created_by")), "portal:open:") {
		t.Fatalf("record = %v", recs[0])
	}
	atts := e.must(200, "GET", "/api/v1/r/prospek/"+name+"/attachments", nil).JSON["data"].([]any)
	if len(atts) != 2 || !strings.HasPrefix(fmt.Sprint(get(atts[0], "created_by")), "portal:open:") {
		t.Fatalf("attachments = %v", atts)
	}
	types := map[string]bool{}
	for _, a := range atts {
		types[get(a, "content_type").(string)] = true
	}
	if !types["image/png"] || !types["image/jpeg"] {
		t.Fatalf("attachment types = %v", types)
	}
	if n := e.scalar(`select count(*) from rk_portal_uploads`); n != int64(0) {
		t.Fatalf("pending after submit = %v", n)
	}
	// a claimed upload cannot be sent again (another tab)
	refuse("claimed", "10.4.3.1", ok(u1), "portal_upload", "attachments")

	// audit: file count and consent hash, no visitor data
	res, err := e.s.DB.Query(ctx, `select data::text from rk_audit where kind = 'portal.open.create'`)
	if err != nil || len(res.Rows) != 1 {
		t.Fatalf("audit = %v %v", res, err)
	}
	ad := fmt.Sprint(res.Rows[0][0])
	if !strings.Contains(ad, `"files": 2`) || !strings.Contains(ad, `"consent": "`) || strings.Contains(ad, "Sari") || strings.Contains(ad, "Mawar") {
		t.Fatalf("audit data = %s", ad)
	}

	// the notice reaches the notify role's member, not another role's, not the owner (not listed)
	n, err := e.s.DB.Query(ctx, `select user_id, title, text, link from rk_notices where kind = 'kernel.portal.submitted'`)
	if err != nil || len(n.Rows) != 1 {
		t.Fatalf("notices = %v %v", n, err)
	}
	row := n.Rows[0]
	if row[0] != kantor || row[1] != "Formulir masuk: Keluhan" || row[2] != name+" dari halaman publik" || row[3] != "/app/#/r/prospek/"+name {
		t.Fatalf("notice = %v (kantor %d, kasir %d)", row, kantor, kasir)
	}
	if strings.Contains(fmt.Sprint(row), "Sari") {
		t.Fatalf("notice carries visitor data: %v", row)
	}
	// the kind is offered in Pengaturan › Notifikasi
	if kinds := e.must(200, "GET", "/api/v1/notices/prefs", nil); !strings.Contains(string(kinds.Body), "kernel.portal.submitted") {
		t.Fatalf("kinds = %s", kinds.Body)
	}
}

// Expired uploads are swept with their blobs; a blob an attachment holds stays (contract 0129 §2).
func TestPortalUploadSweep(t *testing.T) {
	e := formsEnv(t, nil)
	base := fixedNow()
	e.later(base, 3*time.Second)
	r := e.visitorUpload(keluhan, "10.5.0.1", e.formAt(keluhan, "10.5.0.1", base), "", "f.png", pngBytes)
	r2 := e.visitorUpload(keluhan, "10.5.0.2", e.formAt(keluhan, "10.5.0.2", base), "", "g.jpg", jpegBytes)
	if r.Status != 201 || r2.Status != 201 {
		t.Fatalf("uploads = %d %d", r.Status, r2.Status)
	}
	// a member attaches the same JPEG bytes to a record: that blob must survive the sweep
	rec := e.must(201, "POST", "/api/v1/r/prospek", map[string]any{"nama": "Budi", "pesan": "x"}).JSON["name"].(string)
	if up := e.upload("/api/v1/r/prospek/"+rec+"/attachments", "g.jpg", jpegBytes); up.Status != 201 {
		t.Fatalf("member upload = %d %s", up.Status, up.Body)
	}
	if n, err := e.s.API.SweepPortalUploads(context.Background()); err != nil || n != 0 {
		t.Fatalf("early sweep = %d %v", n, err)
	}
	e.later(base, 2*time.Hour)
	if n, err := e.s.API.SweepPortalUploads(context.Background()); err != nil || n != 2 {
		t.Fatalf("sweep = %d %v", n, err)
	}
	if exists(e.blobPath("kopi-senja", pngBytes)) || !exists(e.blobPath("kopi-senja", jpegBytes)) {
		t.Fatalf("blobs after sweep: png %v jpeg %v", exists(e.blobPath("kopi-senja", pngBytes)), exists(e.blobPath("kopi-senja", jpegBytes)))
	}
	// a submit that names a swept upload is refused
	b := map[string]any{"visitor": map[string]any{"name": "Sari"}, "fields": map[string]any{"pesan": "x"}, "consent": true,
		"uploads": []any{r.JSON["upload"]}, "form": e.formAt(keluhan, "10.5.1.1", base.Add(2*time.Hour-5*time.Second))}
	if s := e.at("10.5.1.1").do("POST", keluhan+"/submit", b); s.Status != 400 || code(s) != "portal_upload" {
		t.Fatalf("submit with swept upload = %d %s", s.Status, s.Body)
	}
}

// A form the app's builder proposes (contract 0129 §1, §6): a create of portal/<name>.rk then a patch, low risk on
// layer 4, applied, listed and opened like any page; an edit is medium; a site catalogue is invalid.
func TestPortalSiteFormChangeset(t *testing.T) {
	e := formsEnv(t, nil)
	header := "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/portal.json\n"
	run := func(title string, ops []any) map[string]any {
		t.Helper()
		cs := e.must(201, "POST", "/api/v1/changesets", map[string]any{"title": title, "ops": ops}).JSON
		id := cs["id"].(string)
		e.must(200, "POST", "/api/v1/changesets/"+id+"/validate", nil)
		return e.must(200, "GET", "/api/v1/changesets/"+id, nil).JSON
	}
	add := func(path string, v any) map[string]any { return map[string]any{"op": "add", "path": path, "value": v} }
	cs := run("Formulir pendaftaran", []any{
		map[string]any{"op": "create", "path": "portal/daftar.rk", "content": header + "type: 'intake'\n"},
		map[string]any{"op": "patch", "path": "portal/daftar.rk", "patch": []any{
			add("/model", "prospek"), add("/label", map[string]any{"id": "Pendaftaran"}),
			add("/visitor", map[string]any{"name": map[string]any{"field": "nama", "required": true}}),
			add("/fields", []any{map[string]any{"field": "pesan", "required": true}, map[string]any{"field": "alamat"}}),
			add("/thanks", map[string]any{"id": "Terima kasih."}), add("/consent", map[string]any{"id": "Saya setuju."}),
			add("/notify", []any{"owner"}),
		}},
	})
	id := cs["id"].(string)
	if cs["status"] != "validated" || cs["risk"] != "low" || get(cs, "layers", 0) != 4.0 {
		t.Fatalf("site form change set: %v", cs)
	}
	e.must(200, "POST", "/api/v1/changesets/"+id+"/preview", nil)
	e.must(200, "POST", "/api/v1/changesets/"+id+"/approve", map[string]any{})
	if ap := e.must(200, "POST", "/api/v1/changesets/"+id+"/apply", nil).JSON; ap["status"] != "applied" {
		t.Fatalf("apply: %v", ap)
	}
	if !strings.Contains(string(e.must(200, "GET", "/api/v1/portal", nil).Body), `"name":"daftar"`) {
		t.Fatal("new form not listed")
	}
	e.at("10.6.0.1").must(404, "GET", "/p/kopi-senja/daftar/data", nil) // closed until the owner opens it
	e.must(201, "POST", "/api/v1/portal/daftar/open", map[string]any{})
	if d := e.at("10.6.0.1").must(200, "GET", "/p/kopi-senja/daftar/data", nil).JSON; get(d, "page", "label") != "Pendaftaran" || d["consent"] != "Saya setuju." {
		t.Fatalf("data = %v", d)
	}
	// an edit of a form whose address may be printed is medium
	ed := run("Ubah formulir", []any{map[string]any{"op": "patch", "path": "portal/daftar.rk", "patch": []any{
		map[string]any{"op": "replace", "path": "/label", "value": map[string]any{"id": "Daftar"}}}}})
	if ed["risk"] != "medium" {
		t.Fatalf("edit risk = %v", ed["risk"])
	}
	// a site catalogue is refused by the validator
	bad := run("Toko", []any{map[string]any{"op": "create", "path": "portal/toko.rk", "content": header + "type: catalogue\nmodel: pesanan_web\nlabel: {id: Toko}\n"}})
	if bad["status"] != "invalid" || !strings.Contains(fmt.Sprint(bad["validation"]), "portal_site_type") {
		t.Fatalf("site catalogue = %v", bad)
	}
}
