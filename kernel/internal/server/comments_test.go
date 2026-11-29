package server

import (
	"context"
	"fmt"
	"io"
	"mime/quotedprintable"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/notices"
)

// Comments and @mentions on records (contract 0103). DEAL-00011 belongs to USR-003 (rep, "Sari"): sales reps read only
// their own deals, so rep2 ("Budi") may not read it, the sales manager and the owner may.

const dealPath = "/api/v1/r/deal/DEAL-00011/comments"

func userID(t *testing.T, e *env, email string) int64 {
	t.Helper()
	res, err := e.s.DB.Query(context.Background(), "select id from rk_users where email = $1", email)
	if err != nil || len(res.Rows) != 1 {
		t.Fatalf("user %s: %v", email, err)
	}
	return res.Rows[0][0].(int64)
}

func mention(id int64, label string) string { return fmt.Sprintf("@[%s](user:%d)", label, id) }

// clock makes the engine's clock settable for the 15-minute window and the mention rate.
func clock(e *env) func(d time.Duration) {
	at := fixedNow()
	e.s.Engine.Now = func() time.Time { return at }
	return func(d time.Duration) { at = at.Add(d) }
}

func auditKinds(t *testing.T, e *env, kind string) []map[string]any {
	t.Helper()
	res, err := e.s.DB.Query(context.Background(), "select actor, target, data from rk_audit where kind = $1 order by id", kind)
	if err != nil {
		t.Fatal(err)
	}
	out := []map[string]any{}
	for _, r := range res.Rows {
		d, _ := r[2].(map[string]any)
		out = append(out, map[string]any{"actor": r[0], "target": r[1], "data": d})
	}
	return out
}

func TestCommentsCRUDAndWindow(t *testing.T) {
	e, owner, mgr, rep, rep2 := approvalEnv(t, nil)
	advance := clock(e)

	c := rep.must(201, "POST", dealPath, map[string]any{"body": "  Cek **stok** dulu\r\nya  "}).JSON
	id := c["id"].(string)
	if !strings.HasPrefix(id, "cmt_") || c["body"] != "Cek **stok** dulu\nya" || get(c, "author", "name") != "Sari" || get(c, "author", "kind") != "user" ||
		get(c, "author", "id") != "rep@kopisenja.id" || c["record"] != "DEAL-00011" || c["edited"] != false || c["can_edit"] != true || c["can_delete"] != true {
		t.Fatalf("created: %v", c)
	}
	// read permission on the record decides, as GET /r/deal/DEAL-00011 does
	assertDenied(t, rep2.do("GET", dealPath, nil), "deal", "read")
	assertDenied(t, rep2.do("POST", dealPath, map[string]any{"body": "boleh lihat?"}), "deal", "read")
	assertDenied(t, rep2.do("GET", dealPath+"/mentionable", nil), "deal", "read")
	if l := mgr.must(200, "GET", dealPath, nil).JSON; len(rowsOf(&resp{JSON: l})) != 1 || get(l, "data", 0, "can_edit") != false || get(l, "data", 0, "can_delete") != false || l["next"] != nil {
		t.Fatalf("manager's list: %v", l)
	}
	if l := owner.must(200, "GET", dealPath, nil).JSON; get(l, "data", 0, "can_edit") != false || get(l, "data", 0, "can_delete") != true {
		t.Fatalf("owner's list: %v", l)
	}
	// edit: the author, within 15 minutes
	if r := mgr.do("PATCH", dealPath+"/"+id, map[string]any{"body": "bukan punyaku"}); r.Status != 403 || get(r.JSON, "error", "code") != "not_author" {
		t.Fatalf("manager edits: %d %s", r.Status, r.Body)
	}
	advance(14 * time.Minute)
	ed := rep.must(200, "PATCH", dealPath+"/"+id, map[string]any{"body": "Cek **stok** besok"}).JSON
	if ed["body"] != "Cek **stok** besok" || ed["edited"] != true || ed["edited_at"] == nil {
		t.Fatalf("edited: %v", ed)
	}
	advance(2 * time.Minute)
	if r := rep.do("PATCH", dealPath+"/"+id, map[string]any{"body": "terlambat"}); r.Status != 409 || get(r.JSON, "error", "code") != "edit_window_passed" {
		t.Fatalf("edit after 15 minutes: %d %s", r.Status, r.Body)
	}
	if r := rep.do("DELETE", dealPath+"/"+id, nil); r.Status != 409 || get(r.JSON, "error", "code") != "edit_window_passed" {
		t.Fatalf("delete after 15 minutes: %d %s", r.Status, r.Body)
	}
	if l := rep.must(200, "GET", dealPath, nil).JSON; get(l, "data", 0, "can_edit") != false || get(l, "data", 0, "can_delete") != false {
		t.Fatalf("after the window: %v", l)
	}
	if r := mgr.do("DELETE", dealPath+"/"+id, nil); r.Status != 403 || get(r.JSON, "error", "code") != "not_author" {
		t.Fatalf("manager deletes: %d %s", r.Status, r.Body)
	}
	// the owner deletes any comment, audited as such
	owner.must(204, "DELETE", dealPath+"/"+id, nil)
	owner.must(204, "DELETE", dealPath+"/"+id, nil) // again: nothing to do
	l := rep.must(200, "GET", dealPath, nil).JSON
	if get(l, "data", 0, "deleted") != true || get(l, "data", 0, "body") != "" || get(l, "data", 0, "can_delete") != false {
		t.Fatalf("tombstone: %v", l)
	}
	if r := rep.do("PATCH", dealPath+"/"+id, map[string]any{"body": "x"}); r.Status != 409 || get(r.JSON, "error", "code") != "deleted" {
		t.Fatalf("edit a tombstone: %d %s", r.Status, r.Body)
	}
	// the author deletes their own within the window, audited without by_owner
	own := rep.must(201, "POST", dealPath, map[string]any{"body": "salah ketik"}).JSON["id"].(string)
	rep.must(204, "DELETE", dealPath+"/"+own, nil)
	dels := auditKinds(t, e, "comment.deleted")
	if len(dels) != 2 || dels[0]["actor"] != "ceo@saga.co.id" || dels[0]["target"] != "deal/DEAL-00011" || get(dels[0], "data", "by_owner") != true ||
		get(dels[0], "data", "author") != "rep@kopisenja.id" || get(dels[1], "data", "by_owner") != nil {
		t.Fatalf("delete audits: %v", dels)
	}
	for _, a := range append(auditKinds(t, e, "comment.added"), auditKinds(t, e, "comment.edited")...) {
		if _, has := a["data"].(map[string]any)["body"]; has {
			t.Fatalf("an audit entry holds the body: %v", a)
		}
	}
	// body rules
	for body, code := range map[string]string{"   \n ": "required", strings.Repeat("a", 4001): "too_long"} {
		if r := rep.do("POST", dealPath, map[string]any{"body": body}); r.Status != 422 || get(r.JSON, "errors", 0, "code") != code {
			t.Fatalf("body %q…: %d %s", body[:3], r.Status, r.Body)
		}
	}
	rep.must(201, "POST", dealPath, map[string]any{"body": strings.Repeat("é", 4000)})
	if r := rep.do("POST", dealPath, map[string]any{"text": "x"}); r.Status != 400 {
		t.Fatalf("no body: %d", r.Status)
	}
	// unknown record, unknown comment, a child model
	owner.must(404, "GET", "/api/v1/r/deal/DEAL-99999/comments", nil)
	owner.must(404, "PATCH", dealPath+"/cmt_nope", map[string]any{"body": "x"})
	owner.must(404, "GET", "/api/v1/r/sales_invoice_item/x/comments", nil)
	// pages: newest first, next is the cursor
	for i := 0; i < 3; i++ {
		owner.must(201, "POST", dealPath, map[string]any{"body": fmt.Sprintf("halaman %d", i)})
	}
	p1 := owner.must(200, "GET", dealPath+"?limit=2", nil).JSON
	if get(p1, "data", 0, "body") != "halaman 2" || get(p1, "data", 1, "body") != "halaman 1" || p1["next"] == nil {
		t.Fatalf("page 1: %v", p1)
	}
	p2 := owner.must(200, "GET", dealPath+"?limit=2&before="+p1["next"].(string), nil).JSON
	if get(p2, "data", 0, "body") != "halaman 0" || p2["next"] == nil {
		t.Fatalf("page 2: %v", p2)
	}
	// a token minted for the member API is not a person commenting
	tok := owner.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "tim", "scopes": []any{auth.ScopeMembersWrite}}).JSON["token"].(string)
	if r := (&env{t: t, ts: e.ts, token: tok}).do("GET", dealPath, nil); r.Status != 403 || get(r.JSON, "error", "code") != "scope_limited" {
		t.Fatalf("members:write token: %d %s", r.Status, r.Body)
	}
}

// Contract 0103 §5: mentions resolve to members who may read the record; anyone else is refused without saying whether
// the user exists; a mention tells the member once through 0066, with the comment as plain text and nothing of the
// record but its name.
func TestCommentMentions(t *testing.T) {
	e, owner, mgr, rep, rep2 := approvalEnv(t, nil)
	advance := clock(e)
	ctx := context.Background()
	mgrID, repID, rep2ID, ownerID := userID(t, e, "manager@kopisenja.id"), userID(t, e, "rep@kopisenja.id"), userID(t, e, "rep2@kopisenja.id"), userID(t, e, "ceo@saga.co.id")
	if err := auth.EnsureOrgCode(ctx, e.s.DB, "pt_beta", "PT Beta", "BETA"); err != nil {
		t.Fatal(err)
	}
	betaID, err := auth.EnsureUser(ctx, e.s.DB, "beta@example.test", "Beta", "rangka-demo", "pt_beta", "owner", "")
	if err != nil {
		t.Fatal(err)
	}

	// a member who cannot read the record is refused, by name; the comment is not saved
	r := rep.do("POST", dealPath, map[string]any{"body": mention(rep2ID, "Budi") + " lihat ini"})
	if r.Status != 422 || get(r.JSON, "errors", 0, "code") != "mention_no_access" || !strings.Contains(get(r.JSON, "errors", 0, "message").(string), "Budi") {
		t.Fatalf("mention without access: %d %s", r.Status, r.Body)
	}
	// no such user and a user of another org: the same answer
	var msgs []any
	for _, id := range []int64{987654, betaID} {
		r := rep.do("POST", dealPath, map[string]any{"body": mention(id, "Siapa")})
		if r.Status != 422 || get(r.JSON, "errors", 0, "code") != "mention_unknown" {
			t.Fatalf("mention %d: %d %s", id, r.Status, r.Body)
		}
		msgs = append(msgs, get(r.JSON, "errors", 0, "message"))
	}
	if msgs[0] != msgs[1] {
		t.Fatalf("the answers differ: %v", msgs)
	}
	if l := rep.must(200, "GET", dealPath, nil).JSON; len(rowsOf(&resp{JSON: l})) != 0 {
		t.Fatalf("a refused comment was saved: %v", l)
	}
	// the mentionable list: who may read the record, names only
	ms := rep.must(200, "GET", dealPath+"/mentionable", nil).JSON
	names := []string{}
	for _, m := range rowsOf(&resp{JSON: ms}) {
		names = append(names, get(m, "name").(string))
		if _, has := m.(map[string]any)["email"]; has {
			t.Fatalf("mentionable shows e-mails: %v", ms)
		}
	}
	if strings.Join(names, ",") != "Dede Kurniawan,Manajer,Sari" && strings.Join(names, ",") != "ceo,Manajer,Sari" {
		t.Fatalf("mentionable: %v", names)
	}
	if q := rep.must(200, "GET", dealPath+"/mentionable?q=man", nil).JSON; len(rowsOf(&resp{JSON: q})) != 1 || get(q, "data", 0, "id") != float64(mgrID) {
		t.Fatalf("mentionable ?q=man: %v", q)
	}

	// a spoofed label is replaced by the member's name; the manager is told; the author mentioning themselves is not
	body := mention(mgrID, "Pemilik") + " tolong cek **stok** [di sini](https://contoh.id/stok) " + mention(repID, "aku") + " <b>ya</b>"
	c := rep.must(201, "POST", dealPath, map[string]any{"body": body}).JSON
	if c["body"] != mention(mgrID, "Manajer")+" tolong cek **stok** [di sini](https://contoh.id/stok) "+mention(repID, "Sari")+" <b>ya</b>" ||
		len(c["mentions"].([]any)) != 2 {
		t.Fatalf("stored body: %v", c)
	}
	items, _ := inbox(t, mgr, "")
	if len(items) != 1 {
		t.Fatalf("manager's inbox: %v", items)
	}
	n := items[0].(map[string]any)
	if n["kind"] != "kernel.comment.mentioned" || n["title"] != "Sari menyebutmu di DEAL-00011" || n["text"] != "@Manajer tolong cek stok di sini @Sari <b>ya</b>" ||
		n["link"] != "/app/#/r/deal/DEAL-00011" || n["severity"] != "info" {
		t.Fatalf("mention notice: %v", n)
	}
	if items, _ := inbox(t, rep, ""); len(items) != 0 {
		t.Fatalf("the author was told of their own mention: %v", items)
	}
	// nothing of the record beyond its name: data holds ids only, and the deal's value is nowhere
	res, err := e.s.DB.Query(ctx, "select title, text, data from rk_notices where kind = 'kernel.comment.mentioned'")
	if err != nil || len(res.Rows) != 1 {
		t.Fatalf("notice rows: %v %v", res, err)
	}
	data := res.Rows[0][2].(map[string]any)
	if len(data) != 3 || data["model"] != "deal" || data["name"] != "DEAL-00011" || data["comment"] != c["id"] {
		t.Fatalf("notice data: %v", data)
	}
	for _, v := range []any{res.Rows[0][0], res.Rows[0][1]} {
		if s := v.(string); strings.Contains(s, "28000000") || strings.Contains(s, "28.000.000") || strings.Contains(s, "Paket catering") {
			t.Fatalf("a record value in the notice: %q", s)
		}
	}
	// an edit tells only the members it adds; the manager is not told twice
	rep.must(200, "PATCH", dealPath+"/"+c["id"].(string), map[string]any{"body": mention(mgrID, "x") + " " + mention(ownerID, "y") + " cek"})
	if items, _ := inbox(t, mgr, ""); len(items) != 1 {
		t.Fatalf("manager told again: %v", items)
	}
	if items, _ := inbox(t, owner, ""); len(items) != 1 || get(items[0], "kind") != "kernel.comment.mentioned" {
		t.Fatalf("owner after the edit: %v", items)
	}
	// rep2 never hears of a deal they cannot read
	if items, _ := inbox(t, rep2, ""); len(items) != 0 {
		t.Fatalf("rep2's inbox: %v", items)
	}

	// at most 10 members per comment
	many := ""
	for i := 0; i < 11; i++ {
		many += mention(int64(1000+i), "x") + " "
	}
	if r := rep.do("POST", dealPath, map[string]any{"body": many}); r.Status != 422 || get(r.JSON, "errors", 0, "code") != "too_many_mentions" {
		t.Fatalf("11 mentions: %d %s", r.Status, r.Body)
	}
	// at most 50 mentions an hour per author, tombstones included
	if _, err := e.s.DB.Exec(ctx, `insert into rk_comments (id, org_id, model, record, author, body, mentions, created_at, deleted)
		values ('cmt_rate', 'kopi-senja', 'deal', 'DEAL-00011', 'rep@kopisenja.id', '', array_fill(1::bigint, array[47]), $1, true)`, fixedNow()); err != nil {
		t.Fatal(err)
	}
	// 47 + the 2 of the edited comment = 49: one more fits, two do not
	if r := rep.do("POST", dealPath, map[string]any{"body": mention(mgrID, "a") + " " + mention(ownerID, "b")}); r.Status != 429 || get(r.JSON, "error", "code") != "mention_rate" {
		t.Fatalf("over the mention rate: %d %s", r.Status, r.Body)
	}
	rep.must(201, "POST", dealPath, map[string]any{"body": mention(mgrID, "a") + " sekali lagi"})
	if r := rep.do("POST", dealPath, map[string]any{"body": mention(mgrID, "a")}); r.Status != 429 {
		t.Fatalf("at the mention rate: %d %s", r.Status, r.Body)
	}
	rep.must(201, "POST", dealPath, map[string]any{"body": "tanpa sebutan tetap boleh"})
	advance(61 * time.Minute)
	rep.must(201, "POST", dealPath, map[string]any{"body": mention(mgrID, "a") + " sejam kemudian"})
}

// Contract 0103 §2 with row scope (0010 §5): staff of OUT-01 comment on OUT-01's invoices only, and cannot be mentioned
// on OUT-02's; the owner sees both.
func TestCommentsRowScope(t *testing.T) {
	owner, staff := scopedEnv(t, []string{"OUT-01"})
	staffID := userID(t, owner, "staff@example.test")
	mk := func(outlet string) string {
		return owner.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0012", "outlet": outlet,
			"items": []any{map[string]any{"item": "BRG-0044", "qty": 1}}}).JSON["name"].(string)
	}
	one, two := mk("OUT-01"), mk("OUT-02")
	p1, p2 := "/api/v1/r/sales_invoice/"+one+"/comments", "/api/v1/r/sales_invoice/"+two+"/comments"

	staff.must(201, "POST", p1, map[string]any{"body": "stok OUT-01 aman"})
	assertDenied(t, staff.do("POST", p2, map[string]any{"body": "stok OUT-02?"}), "sales_invoice", "read")
	owner.must(201, "POST", p2, map[string]any{"body": "catatan OUT-02"})
	assertDenied(t, staff.do("GET", p2, nil), "sales_invoice", "read")
	if l := owner.must(200, "GET", p1, nil).JSON; len(rowsOf(&resp{JSON: l})) != 1 {
		t.Fatalf("owner reads OUT-01's comments: %v", l)
	}
	// the picker and the mention follow the row scope
	has := func(path string) bool {
		for _, m := range rowsOf(owner.must(200, "GET", path+"/mentionable", nil)) {
			if get(m, "id") == float64(staffID) {
				return true
			}
		}
		return false
	}
	if !has(p1) || has(p2) {
		t.Fatalf("mentionable: OUT-01 %v, OUT-02 %v", has(p1), has(p2))
	}
	if r := owner.do("POST", p2, map[string]any{"body": mention(staffID, "Staf") + " cek"}); r.Status != 422 || get(r.JSON, "errors", 0, "code") != "mention_no_access" {
		t.Fatalf("mention staff on OUT-02: %d %s", r.Status, r.Body)
	}
	owner.must(201, "POST", p1, map[string]any{"body": mention(staffID, "Staf") + " cek"})
	if items, _ := inbox(t, staff, ""); len(items) != 1 || get(items[0], "link") != "/app/#/r/sales_invoice/"+one {
		t.Fatalf("staff's inbox: %v", items)
	}
}

// Contract 0103 §8: the MCP tools apply the same rules; the assistant's comments are marked as the assistant's and its
// mentions notify like anyone's.
func TestCommentsMCP(t *testing.T) {
	e, _, mgr, rep, _ := approvalEnv(t, nil)
	ai := assistantEnv(t, e, 10*time.Minute) // the owner's assistant
	mgrID := userID(t, e, "manager@kopisenja.id")

	c := call(ai, "rangka_comment_add", map[string]any{"model": "deal", "name": "DEAL-00011", "body": mention(mgrID, "m") + " sudah saya rangkum"})
	if get(c, "author", "kind") != "assistant" || get(c, "author", "id") != "ceo@saga.co.id" {
		t.Fatalf("assistant comment: %v", c)
	}
	items, _ := inbox(t, mgr, "")
	if len(items) != 1 || !strings.HasPrefix(get(items[0], "title").(string), "Asisten untuk ") {
		t.Fatalf("manager's notice of the assistant's mention: %v", items)
	}
	l := call(ai, "rangka_comments", map[string]any{"model": "deal", "name": "DEAL-00011"})
	if len(l["data"].([]any)) != 1 || get(l, "data", 0, "id") != c["id"] {
		t.Fatalf("rangka_comments: %v", l)
	}
	// a person's token: their own read permission decides
	tok := rep.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "agen"}).JSON["token"].(string)
	pt := &env{t: t, ts: e.ts, token: tok}
	if l := call(pt, "rangka_comments", map[string]any{"model": "deal", "name": "DEAL-00011"}); len(l["data"].([]any)) != 1 {
		t.Fatalf("rep's token reads the comments: %v", l)
	}
	res := rpc(pt, 9, "tools/call", map[string]any{"name": "rangka_comments", "arguments": map[string]any{"model": "deal", "name": "DEAL-00012"}})
	if res["isError"] != true || get(res, "structuredContent", "error", "code") != "permission_denied" {
		t.Fatalf("rep's token on another rep's deal: %v", res)
	}
	added := call(pt, "rangka_comment_add", map[string]any{"model": "deal", "name": "DEAL-00011", "body": "dari agen"})
	if get(added, "author", "kind") != "user" {
		t.Fatalf("a person's token comments as the person: %v", added)
	}
}

// Contract 0103 §5: a mention mails the member when the kernel mails notices itself, by default, and not once they
// turn the kind off in their notice choices; the mail holds the plain excerpt, never the markup.
func TestCommentMentionMail(t *testing.T) {
	smtp, err := notices.StartFakeSMTP()
	if err != nil {
		t.Fatal(err)
	}
	defer smtp.Close()
	host, port, _ := strings.Cut(smtp.Addr, ":")
	e, owner, mgr, rep, _ := approvalEnv(t, func(apps, site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		s := strings.Replace(string(b), "email: {driver: log, from: Kopi Senja <halo@kopisenja.id>}",
			"email: {driver: smtp, host: '"+host+"', port: "+port+", from: Kopi Senja <halo@kopisenja.id>}", 1)
		os.WriteFile(p, []byte(s), 0o644)
	})
	var kind map[string]any
	for _, k := range mgr.must(200, "GET", "/api/v1/notices/prefs", nil).JSON["kinds"].([]any) {
		if get(k, "kind") == "kernel.comment.mentioned" {
			kind = k.(map[string]any)
		}
	}
	if kind == nil || kind["mail"] != true || kind["label"] != "Disebut di komentar" {
		t.Fatalf("the mention kind in the prefs: %v", kind)
	}
	owner.must(200, "PUT", "/api/v1/notices/prefs", map[string]any{"kinds": map[string]any{"kernel.comment.mentioned": false}})
	mgrID, ownerID := userID(t, e, "manager@kopisenja.id"), userID(t, e, "ceo@saga.co.id")
	rep.must(201, "POST", dealPath, map[string]any{"body": mention(mgrID, "m") + " " + mention(ownerID, "o") + " cek **stok** [di sini](https://contoh.id)"})
	deadline := time.Now().Add(15 * time.Second)
	for len(smtp.Mails()) == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	mails := smtp.Mails()
	if len(mails) != 1 || mails[0].To != "manager@kopisenja.id" {
		t.Fatalf("one mail, to the manager: %+v", mails)
	}
	_, enc, _ := strings.Cut(mails[0].Data, "\r\n\r\n")
	text, _ := io.ReadAll(quotedprintable.NewReader(strings.NewReader(enc)))
	if !strings.Contains(string(text), "Sari menyebutmu di DEAL-00011") || !strings.Contains(string(text), "@Manajer @Dede") ||
		strings.Contains(string(text), "**") || strings.Contains(string(text), "user:") {
		t.Fatalf("mail text:\n%s", text)
	}
	if items, _ := inbox(t, owner, ""); len(items) != 1 {
		t.Fatalf("no mail for the owner, but the inbox has it: %v", items)
	}
}
