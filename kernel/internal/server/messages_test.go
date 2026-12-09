package server

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
)

// Message files over REST (contract 0116 §9): the list, the preview with a named record, the newest record, a
// made-up record, replacement texts and a failing placeholder; read permission on the model; bad input.

const dealNoteMessage = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/message.json\n" +
	"name: deal_note\nlabel: {id: Kabar peluang}\nmodel: deal\nchannel: email\n" +
	"subject: 'Peluang {record.deal_name}'\nbody: 'Nilai {record.value}, tahap {record.stage}'\n"

func messagesEnv(t *testing.T) (owner, staff *env) {
	t.Helper()
	return scopedEnv(t, []string{"OUT-01"}, func(apps, site string) {
		dir := filepath.Join(apps, "crm", "messages")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for n, c := range map[string]string{"deal_note.rk": dealNoteMessage} {
			if err := os.WriteFile(filepath.Join(dir, n), []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestMessagePreviewREST(t *testing.T) {
	owner, staff := messagesEnv(t)
	list := rowsOf(owner.must(200, "GET", "/api/v1/messages", nil))
	var note map[string]any
	for _, m := range list {
		if get(m, "name") == "deal_note" {
			note = m.(map[string]any)
		}
	}
	if note == nil || note["path"] != "custom/message.deal_note.rk" || note["channel"] != "email" || note["overridden"] != false || get(note, "body", "id") != "Nilai {record.value}, tahap {record.stage}" {
		t.Fatalf("list %v", list)
	}
	if ms, _ := owner.must(200, "GET", "/api/v1/meta", nil).JSON["messages"].([]any); len(ms) != len(list) {
		t.Fatalf("meta messages %v", ms)
	}

	r := owner.must(200, "POST", "/api/v1/messages/deal_note/preview", map[string]any{"record": "DEAL-00012"})
	if r.JSON["record"] != "DEAL-00012" || r.JSON["sample"] != false || !strings.HasPrefix(r.JSON["subject"].(string), "Peluang ") ||
		!strings.HasPrefix(r.JSON["body"].(string), "Nilai Rp ") || len(r.JSON["problems"].([]any)) != 0 {
		t.Fatalf("named record %v", r.JSON)
	}
	r = owner.must(200, "POST", "/api/v1/messages/deal_note/preview", map[string]any{})
	if r.JSON["record"] == nil || r.JSON["sample"] != false {
		t.Fatalf("newest record %v", r.JSON)
	}
	r = owner.must(200, "POST", "/api/v1/messages/deal_note/preview", map[string]any{"record": "DEAL-00012", "subject": "Hai", "body": map[string]any{"id": "Tahap {record.stage}; {record.nope.size()}"}})
	if r.JSON["subject"] != "Hai" || !strings.HasSuffix(r.JSON["body"].(string), "; {record.nope.size()}") || len(r.JSON["problems"].([]any)) != 1 ||
		get(r.JSON, "problems", 0, "part") != "body" {
		t.Fatalf("replacement texts %v", r.JSON)
	}
	// a sales rep reads only the deals it owns: none, so the preview makes one up
	if _, err := auth.EnsureUser(context.Background(), owner.s.DB, "rep9@example.test", "Rep", "rangka-demo", "kopi-senja", "sales_rep", ""); err != nil {
		t.Fatal(err)
	}
	rep := loginAs(owner, "rep9@example.test", "rangka-demo")
	r = rep.must(200, "POST", "/api/v1/messages/deal_note/preview", nil)
	if r.JSON["sample"] != true || r.JSON["record"] != nil || r.JSON["subject"] != "Peluang Contoh judul peluang" || r.JSON["body"] != "Nilai Rp 1.500.000, tahap Prospek" {
		t.Fatalf("made-up record %v", r.JSON)
	}

	// the same over MCP (rangka_message_preview)
	tok := owner.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "mcp"}).JSON["token"].(string)
	m := &env{t: t, ts: owner.ts, token: tok}
	rpc(m, 1, "initialize", map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "1"}})
	if out := call(m, "rangka_message_preview", map[string]any{"name": "deal_note", "record": "DEAL-00012", "body": "Tahap {record.stage}"}); out["body"] != "Tahap Penawaran" || out["record"] != "DEAL-00012" {
		t.Fatalf("mcp preview %v", out)
	}
	staff.must(403, "POST", "/api/v1/messages/deal_note/preview", map[string]any{})
	for _, m := range rowsOf(staff.must(200, "GET", "/api/v1/messages", nil)) {
		if get(m, "name") == "deal_note" {
			t.Fatal("staff sees a message of a model it cannot read")
		}
	}
	owner.must(400, "POST", "/api/v1/messages/deal_note/preview", map[string]any{"to": "x"})
	owner.must(400, "POST", "/api/v1/messages/deal_note/preview", map[string]any{"body": 3})
	owner.must(400, "POST", "/api/v1/messages/deal_note/preview", map[string]any{"body": strings.Repeat("a", 4001)})
	owner.must(404, "POST", "/api/v1/messages/nope/preview", map[string]any{})
	owner.must(404, "POST", "/api/v1/messages/deal_note/preview", map[string]any{"record": "DEAL-99999"})
}

// Ubah's change set for a unit's message (contract 0116 §8): custom/message.<name>.rk, low risk for words only; once
// applied the list shows the company's words and the preview renders them.
func TestMessageOverlayChangeSet(t *testing.T) {
	owner, _ := messagesEnv(t)
	text := "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/message-overlay.json\n" +
		"message: deal_note\nbody: {id: 'Kabar: tahap {record.stage}, nilai {record.value}'}\n"
	cs := owner.must(201, "POST", "/api/v1/changesets", map[string]any{"title": "Ubah pesan Kabar peluang",
		"ops": []any{map[string]any{"op": "create", "path": "custom/message.deal_note.rk", "content": text}}}).JSON
	if cs["risk"] != "low" {
		t.Fatalf("risk %v (%v)", cs["risk"], cs["reasons"])
	}
	id := cs["id"].(string)
	owner.must(200, "POST", "/api/v1/changesets/"+id+"/validate", nil)
	owner.must(200, "POST", "/api/v1/changesets/"+id+"/preview", nil)
	owner.must(200, "POST", "/api/v1/changesets/"+id+"/approve", map[string]any{"note": "uji"})
	if st := get(owner.must(200, "GET", "/api/v1/changesets/"+id, nil).JSON, "status"); st != "applied" {
		owner.must(200, "POST", "/api/v1/changesets/"+id+"/apply", nil)
	}
	for _, m := range rowsOf(owner.must(200, "GET", "/api/v1/messages", nil)) {
		if get(m, "name") == "deal_note" && (get(m, "overridden") != true || get(m, "body", "id") != "Kabar: tahap {record.stage}, nilai {record.value}" ||
			get(m, "base_body", "id") != "Nilai {record.value}, tahap {record.stage}") {
			t.Fatalf("after apply %v", m)
		}
	}
	r := owner.must(200, "POST", "/api/v1/messages/deal_note/preview", map[string]any{"record": "DEAL-00012"})
	if !strings.HasPrefix(r.JSON["body"].(string), "Kabar: tahap ") {
		t.Fatalf("preview %v", r.JSON)
	}
	// a placeholder that reads more of the record is medium
	more := strings.Replace(text, "{record.value}", "{record.contact_person}", 1)
	cs = owner.must(201, "POST", "/api/v1/changesets", map[string]any{"title": "Ubah pesan lagi",
		"ops": []any{map[string]any{"op": "replace", "path": "custom/message.deal_note.rk", "content": more}}}).JSON
	if cs["risk"] != "medium" {
		t.Fatalf("risk %v (%v)", cs["risk"], cs["reasons"])
	}
}

// The message routes and the MCP preview sit behind the IP allowlist (contract 0114 §5) like every other route: a
// sales rep whose role is limited to the office network previews from there and is refused from home.
func TestIPAllowlistCoversMessages(t *testing.T) {
	t.Setenv("RANGKA_TRUSTED_PROXIES", "127.0.0.1/32, ::1")
	e, owner, _, rep, _ := approvalEnv(t, func(apps, site string) {
		dir := filepath.Join(apps, "crm", "messages")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "deal_note.rk"), []byte(dealNoteMessage), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	office := http.Header{"X-Forwarded-For": {"10.20.30.40"}}
	home := http.Header{"X-Forwarded-For": {"203.0.113.7"}}
	owner.must(200, "PUT", "/api/v1/ip-allowlist", map[string]any{"roles": map[string]any{"sales_rep": []any{"10.20.0.0/16"}}})
	preview := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "rangka_message_preview", "arguments": map[string]any{"name": "deal_note"}}}

	rep.hdr = office
	rep.must(200, "GET", "/api/v1/messages", nil)
	rep.must(200, "POST", "/api/v1/messages/deal_note/preview", map[string]any{})
	tok := rep.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "agen"}).JSON["token"].(string)
	repTok := &env{t: t, s: e.s, ts: e.ts, jar: newJar(), token: tok, hdr: office}
	if r := repTok.must(200, "POST", "/mcp", preview); get(r.JSON, "result", "isError") == true {
		t.Fatalf("MCP preview at the office: %s", r.Body)
	}

	rep.hdr = home
	for _, rt := range [][2]string{{"GET", "/api/v1/messages"}, {"POST", "/api/v1/messages/deal_note/preview"}} {
		var body any
		if rt[0] == "POST" {
			body = map[string]any{"body": "Coba {record.deal_name}"}
		}
		if r := rep.do(rt[0], rt[1], body); r.Status != 403 || get(r.JSON, "error", "code") != "ip_not_allowed" {
			t.Fatalf("%s %s at home: %d %s", rt[0], rt[1], r.Status, r.Body)
		}
	}
	repTok.hdr = home
	if r := repTok.do("POST", "/mcp", preview); r.Status != 403 || r.JSON["error"] != "ip_not_allowed" {
		t.Fatalf("MCP rangka_message_preview at home: %d %s", r.Status, r.Body)
	}
}
