package server

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	kmail "github.com/rangka-os/rangka-os/kernel/internal/mail"
	"github.com/rangka-os/rangka-os/kernel/internal/mail/mailtest"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Scheduled delivery (contract 0121).

func schedBody(name string, src map[string]any, cron, channel, format string, to ...string) map[string]any {
	rs := []any{}
	for _, r := range to {
		rs = append(rs, r)
	}
	return map[string]any{"name": name, "source": src, "cron": cron, "channel": channel, "format": format, "recipients": rs}
}

// schedNames is the names of the schedules e sees, sorted: the test clock is frozen, so schedules made in one test
// share created_at and "newest first" has no order among them (the tie falls to the random id).
func schedNames(e *env) string {
	var out []string
	for _, s := range rowsOf(e.must(200, "GET", "/api/v1/schedules", nil)) {
		out = append(out, get(s, "name").(string))
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// Who may create, see, change and stop receiving a schedule (§5), the checks of §4, the next run in the scheduler's
// time zone, pause and resume, the limits and delete.
func TestDeliverySchedulesRules(t *testing.T) {
	w := viewsEnv(t)
	dash := map[string]any{"kind": "dashboard", "name": "sales_overview"}
	// Friday 30 Oct 10:00 → Monday 2 Nov 07:00 in Asia/Jakarta
	s := w.owner.must(201, "POST", "/api/v1/schedules", schedBody("Ringkasan Senin", dash, "0 7 * * 1", "email", "text",
		"ceo@saga.co.id", "Staff@Example.test", "staff2@example.test")).JSON
	id := s["id"].(string)
	if !strings.HasPrefix(id, "dlv_") || s["next_run_at"] != "2026-11-02T00:00:00Z" || s["timezone"] != "Asia/Jakarta" || s["mine"] != true ||
		s["can_edit"] != true || s["receiving"] != true || s["source_label"] == "" || len(s["recipients"].([]any)) != 3 ||
		get(s, "recipients", 2, "email") != "staff@example.test" || get(s, "recipients", 2, "member") != true {
		t.Fatalf("created %v", s)
	}

	for _, c := range []struct {
		body map[string]any
		code string
	}{
		{schedBody("x", dash, "*/15 * * * *", "email", "text", "ceo@saga.co.id"), "cron_too_often"},
		{schedBody("x", dash, "0-30 7 * * *", "email", "text", "ceo@saga.co.id"), "cron_too_often"},
		{schedBody("x", dash, "0 25 * * *", "email", "text", "ceo@saga.co.id"), "bad_cron"},
		{schedBody("x", dash, "0 7 * * *", "whatsapp", "pdf", "ceo@saga.co.id"), "format_channel"},
		{schedBody("x", dash, "0 7 * * *", "telegram", "text", "ceo@saga.co.id"), "bad_channel"}, // sms is a channel (contract 0136)
		{schedBody("x", dash, "0 7 * * *", "sms", "xlsx", "ceo@saga.co.id"), "format_channel"},
		{schedBody("x", dash, "0 7 * * *", "email", "docx", "ceo@saga.co.id"), "bad_format"},
		{schedBody("x", dash, "0 7 * * *", "email", "text", "someone@outside.test"), "recipient_not_member"},
		{schedBody("x", dash, "0 7 * * *", "email", "text"), "bad_recipients"},
		{schedBody("", dash, "0 7 * * *", "email", "text", "ceo@saga.co.id"), "bad_name"},
		{schedBody("x", map[string]any{"kind": "file", "name": "a"}, "0 7 * * *", "email", "text", "ceo@saga.co.id"), "bad_source"},
		{schedBody("x", map[string]any{"kind": "dashboard", "name": "sales_overview", "period": 400}, "0 7 * * *", "email", "text", "ceo@saga.co.id"), "bad_source"},
		{schedBody("x", map[string]any{"kind": "report", "name": "umur_piutang", "params": map[string]any{"nope": "1"}}, "0 7 * * *", "email", "text", "ceo@saga.co.id"), "report_param_unknown"},
	} {
		if r := w.owner.do("POST", "/api/v1/schedules", c.body); r.Status != 422 || errCode(r) != c.code {
			t.Fatalf("%v: %d %s, want 422 %s", c.body, r.Status, r.Body, c.code)
		}
	}
	if r := w.owner.do("POST", "/api/v1/schedules", map[string]any{"name": "x", "colour": "red"}); r.Status != 400 || errCode(r) != "bad_json" {
		t.Fatalf("unknown key: %d %s", r.Status, r.Body)
	}
	w.owner.must(404, "POST", "/api/v1/schedules", schedBody("x", map[string]any{"kind": "dashboard", "name": "nope"}, "0 7 * * *", "email", "text", "ceo@saga.co.id"))

	// outlet staff may schedule a view they see to themselves, not to others; a rep cannot open the view
	cv := w.owner.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": "Pagi", "shared_with": []any{"outlet_staff"}, "filter": "shift == 'pagi'", "sort": "crew_name"}).JSON
	view := map[string]any{"kind": "view", "model": "crew", "view": cv["id"]}
	if r := w.staff1.do("POST", "/api/v1/schedules", schedBody("Kru pagi", view, "30 6 * * *", "email", "xlsx", "staff@example.test", "staff2@example.test")); r.Status != 403 {
		t.Fatalf("staff sending to another: %d %s", r.Status, r.Body)
	}
	mine := w.staff1.must(201, "POST", "/api/v1/schedules", schedBody("Kru pagi", view, "30 6 * * *", "email", "xlsx", "staff@example.test")).JSON
	if mine["next_run_at"] != "2026-10-30T23:30:00Z" || mine["warnings"] != nil || mine["source_label"] != "Kru · Pagi" {
		t.Fatalf("staff schedule %v", mine)
	}
	if r := w.rep.do("POST", "/api/v1/schedules", schedBody("Kru", view, "30 6 * * *", "email", "text", "rep2@example.test")); r.Status != 403 {
		t.Fatalf("rep: %d %s", r.Status, r.Body)
	}
	// the owner sending the view to head office (read, no export grant) and to the rep (no read) is saved with warnings
	warned := w.owner.must(201, "POST", "/api/v1/schedules", schedBody("Kru untuk kantor", view, "0 8 * * *", "email", "xlsx",
		"office@example.test", "rep2@example.test")).JSON
	codes := map[string]string{}
	for _, x := range anyList(warned["warnings"]) {
		codes[get(x, "email").(string)] = get(x, "code").(string)
	}
	if codes["office@example.test"] != "recipient_cannot_export" || codes["rep2@example.test"] != "recipient_cannot_open" {
		t.Fatalf("warnings %v", warned["warnings"])
	}
	w.owner.must(204, "DELETE", "/api/v1/schedules/"+warned["id"].(string), nil)

	// who sees what: own and received; head office sees every schedule; a rep none
	if got := schedNames(w.staff1); got != "Kru pagi,Ringkasan Senin" {
		t.Fatalf("staff1 sees %s", got)
	}
	if got := schedNames(w.staff2); got != "Ringkasan Senin" {
		t.Fatalf("staff2 sees %s", got)
	}
	if got := schedNames(w.office); got != "Kru pagi,Ringkasan Senin" {
		t.Fatalf("head office sees %s", got)
	}
	if got := schedNames(w.rep); got != "" {
		t.Fatalf("rep sees %s", got)
	}
	w.rep.must(404, "GET", "/api/v1/schedules/"+id, nil)
	if l := w.staff1.must(200, "GET", "/api/v1/schedules", nil).JSON; l["can_send_to_others"] != false || l["timezone"] != "Asia/Jakarta" {
		t.Fatalf("staff list %v", l)
	}
	if l := w.office.must(200, "GET", "/api/v1/schedules", nil).JSON; l["can_send_to_others"] != true {
		t.Fatalf("office list %v", l)
	}

	// a recipient cannot change, run or read the sends of the owner's schedule, but may stop receiving it
	if r := w.staff2.do("PATCH", "/api/v1/schedules/"+id, map[string]any{"name": "Punyaku"}); r.Status != 403 {
		t.Fatalf("recipient patch: %d %s", r.Status, r.Body)
	}
	w.staff2.must(403, "POST", "/api/v1/schedules/"+id+"/run", nil)
	w.staff2.must(403, "GET", "/api/v1/schedules/"+id+"/sends", nil)
	w.staff2.must(204, "POST", "/api/v1/schedules/"+id+"/unsubscribe", nil)
	w.staff2.must(404, "GET", "/api/v1/schedules/"+id, nil)
	if got := len(w.owner.must(200, "GET", "/api/v1/schedules/"+id, nil).JSON["recipients"].([]any)); got != 2 {
		t.Fatalf("recipients after unsubscribe: %d", got)
	}
	w.rep.must(404, "POST", "/api/v1/schedules/"+id+"/unsubscribe", nil)
	// the last recipient leaving turns the schedule off; its owner still sees it
	mid := mine["id"].(string)
	w.staff1.must(204, "POST", "/api/v1/schedules/"+mid+"/unsubscribe", nil)
	if g := w.staff1.must(200, "GET", "/api/v1/schedules/"+mid, nil).JSON; g["enabled"] != false || g["next_run_at"] != nil || len(g["recipients"].([]any)) != 0 {
		t.Fatalf("after the last recipient left: %v", g)
	}
	w.staff1.must(409, "POST", "/api/v1/schedules/"+mid+"/unsubscribe", nil)
	if r := w.staff1.do("PATCH", "/api/v1/schedules/"+mid, map[string]any{"enabled": true}); r.Status != 422 || errCode(r) != "bad_recipients" {
		t.Fatalf("resume with nobody: %d %s", r.Status, r.Body)
	}

	// head office manages any schedule: pause, resume (a new next run), change the cron
	p := w.office.must(200, "PATCH", "/api/v1/schedules/"+id, map[string]any{"enabled": false}).JSON
	if p["enabled"] != false || p["next_run_at"] != nil || p["can_edit"] != true || p["mine"] != false {
		t.Fatalf("paused %v", p)
	}
	p = w.office.must(200, "PATCH", "/api/v1/schedules/"+id, map[string]any{"enabled": true, "cron": "15 8 1 * *"}).JSON
	if p["enabled"] != true || p["next_run_at"] != "2026-11-01T01:15:00Z" || p["cron"] != "15 8 1 * *" || p["name"] != "Ringkasan Senin" {
		t.Fatalf("resumed %v", p)
	}
	if r := w.office.do("PATCH", "/api/v1/schedules/"+id, map[string]any{"channel": "whatsapp", "format": "xlsx"}); r.Status != 422 || errCode(r) != "format_channel" {
		t.Fatalf("whatsapp xlsx: %d %s", r.Status, r.Body)
	}

	// 20 per owner
	for i := 0; i < engine.ScheduleMaxPerOwner-1; i++ {
		w.owner.must(201, "POST", "/api/v1/schedules", schedBody("Lagi", dash, "0 9 * * *", "email", "text", "ceo@saga.co.id"))
	}
	if r := w.owner.do("POST", "/api/v1/schedules", schedBody("Satu lagi", dash, "0 9 * * *", "email", "text", "ceo@saga.co.id")); r.Status != 409 || errCode(r) != "schedule_limit" {
		t.Fatalf("past the limit: %d %s", r.Status, r.Body)
	}

	w.staff1.must(403, "DELETE", "/api/v1/schedules/"+id, nil)
	w.owner.must(204, "DELETE", "/api/v1/schedules/"+id, nil)
	w.owner.must(404, "GET", "/api/v1/schedules/"+id, nil)
	// the assistant only reads over REST
	if n := countAudit(t, w.owner, "delivery.created"); n < 3 {
		t.Fatalf("delivery.created audits: %d", n)
	}
}

func anyList(v any) []any {
	l, _ := v.([]any)
	return l
}

func countAudit(t *testing.T, e *env, kind string) int64 {
	t.Helper()
	res, err := e.s.DB.Query(pg.WithOrg(context.Background(), "kopi-senja"), "select count(*) from rk_audit where org_id = 'kopi-senja' and kind = $1", kind)
	if err != nil {
		t.Fatal(err)
	}
	return res.Rows[0][0].(int64)
}

func jobByKind(t *testing.T, e *env, kind string) []int64 {
	t.Helper()
	res, err := e.s.DB.Query(context.Background(), "select id from rk_jobs where kind = $1 order by id", kind)
	if err != nil {
		t.Fatal(err)
	}
	var out []int64
	for _, r := range res.Rows {
		out = append(out, r[0].(int64))
	}
	return out
}

// mailTo parses the mails sent so far by recipient.
func mailTo(t *testing.T, srv *mailtest.SMTP) map[string]*kmail.Received {
	t.Helper()
	out := map[string]*kmail.Received{}
	for _, m := range srv.Sent() {
		r, err := kmail.Parse(m.Data, kmail.ParseLimits{}, false)
		if err != nil {
			t.Fatal(err)
		}
		out[strings.Join(m.To, ",")] = r
	}
	return out
}

func xlsxText(t *testing.T, b []byte) string {
	t.Helper()
	f, err := excelize.OpenReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := f.GetRows("Sheet1")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, r := range rows {
		lines = append(lines, strings.Join(r, "|"))
	}
	return strings.Join(lines, "\n")
}

// runDelivery runs one delivery job for slot in the test's goroutine, as the queue would.
func runDelivery(t *testing.T, e *env, id string, slot time.Time) map[string]any {
	t.Helper()
	out, err := e.s.runDeliveryJob(context.Background(), &jobs.Job{Org: "kopi-senja", Kind: engine.DeliveryJob, Attempt: 1, MaxAttempts: 3,
		Args: engine.DeliveryJobArgs(id, slot, "")})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := out.(map[string]any)
	return m
}

// One schedule, four recipients: each gets the view as they see it (row scope: their outlet's crew only), head office
// (read, no export grant) gets no file, a rep (no read) nothing; a rerun of the slot sends nothing twice; a member who
// leaves is taken off the list (contract 0121 §2, §3, §6).
func TestDeliveryEmailAsEachRecipient(t *testing.T) {
	certs := mailtest.NewTLS(t)
	srv := mailtest.StartSMTP(t, certs, true, "mailer@kopisenja.id", "s3cret", nil)
	w := viewsEnvWith(t, smtpSite(t, srv.Port))
	w.owner.s.Connectors.MailTLS = certs.Client
	cv := w.owner.must(201, "POST", "/api/v1/views/crew", map[string]any{"name": "Pagi", "shared_with": []any{"outlet_staff"},
		"filter": "shift == 'pagi'", "sort": "crew_name", "columns": []any{"crew_name", "outlet", "pay"}}).JSON
	view := map[string]any{"kind": "view", "model": "crew", "view": cv["id"]}
	s := w.owner.must(201, "POST", "/api/v1/schedules", schedBody("Kru pagi", view, "0 7 * * *", "email", "xlsx",
		"staff@example.test", "staff2@example.test", "office@example.test", "rep2@example.test")).JSON
	id := s["id"].(string)

	job := w.owner.must(202, "POST", "/api/v1/schedules/"+id+"/run", nil).JSON["job"].(float64)
	if st, errs := waitJob(t, w.owner, int64(job)); st != "completed" {
		t.Fatalf("delivery job %s: %s", st, errs)
	}
	mails := mailTo(t, srv)
	if len(mails) != 2 || mails["staff@example.test"] == nil || mails["staff2@example.test"] == nil {
		t.Fatalf("mails to %v", mails)
	}
	for to, c := range map[string][2]string{"staff@example.test": {"Ani", "Citra"}, "staff2@example.test": {"Citra", "Ani"}} {
		m := mails[to]
		if !strings.HasPrefix(m.Subject, "Kru pagi · Jumat, 30 Okt 2026") || !strings.Contains(m.Text, c[0]) || strings.Contains(m.Text, c[1]) ||
			!strings.Contains(m.Text, "/app/#/r/crew") || !strings.Contains(m.Text, "Berhenti menerima: http://localhost:8080/app/#/kiriman") {
			t.Fatalf("%s: %q\n%s", to, m.Subject, m.Text)
		}
		// outlet staff do not see pay: not in the text, not in the file
		if strings.Contains(m.Text, "Upah") || len(m.Attachments) != 1 || !strings.HasSuffix(m.Attachments[0].Filename, ".xlsx") {
			t.Fatalf("%s: %s / %+v", to, m.Text, m.Attachments)
		}
		x := xlsxText(t, m.Attachments[0].Data)
		if !strings.Contains(x, c[0]) || strings.Contains(x, c[1]) || strings.Contains(x, "Upah") || strings.Contains(x, "3000000") {
			t.Fatalf("%s workbook:\n%s", to, x)
		}
	}
	sends := rowsOf(w.owner.must(200, "GET", "/api/v1/schedules/"+id+"/sends", nil))
	got := map[string]string{}
	for _, x := range sends {
		got[get(x, "recipient").(string)] = get(x, "state").(string) + "/" + get(x, "reason").(string)
	}
	if len(got) != 4 || got["staff@example.test"] != "sent/" || got["staff2@example.test"] != "sent/" ||
		got["office@example.test"] != "skipped/cannot_export" || got["rep2@example.test"] != "skipped/cannot_open" {
		t.Fatalf("sends %v", got)
	}
	if g := w.owner.must(200, "GET", "/api/v1/schedules/"+id, nil).JSON; get(g, "last_result", "sent") != 2.0 || get(g, "last_result", "skipped") != 2.0 ||
		g["last_run_at"] == nil {
		t.Fatalf("last result %v", g)
	}
	if n := countAudit(t, w.owner, "delivery.run"); n != 1 {
		t.Fatalf("delivery.run audits: %d", n)
	}

	// the same slot again (a retried or duplicated job): nobody gets a second mail
	slot := fixedNow().UTC().Truncate(time.Minute)
	runDelivery(t, w.owner, id, slot)
	if n := len(srv.Sent()); n != 2 {
		t.Fatalf("a rerun of the slot mailed again: %d", n)
	}

	// staff2 leaves: they are taken off the list; head office as text gets the summary (read is enough)
	ctx := pg.WithOrg(context.Background(), "kopi-senja")
	res, err := w.owner.s.DB.Query(ctx, "select id from rk_users where email = 'staff2@example.test'")
	if err != nil || len(res.Rows) != 1 {
		t.Fatal(err)
	}
	uid := res.Rows[0][0].(int64)
	if err := auth.RemoveMember(ctx, w.owner.s.DB, "kopi-senja", uid); err != nil {
		t.Fatal(err)
	}
	g := w.owner.must(200, "GET", "/api/v1/schedules/"+id, nil).JSON
	if len(g["recipients"].([]any)) != 3 {
		t.Fatalf("recipients after a member left: %v", g["recipients"])
	}
	w.owner.must(200, "PATCH", "/api/v1/schedules/"+id, map[string]any{"format": "text"})
	runDelivery(t, w.owner, id, slot.Add(time.Hour))
	mails = mailTo(t, srv)
	if o := mails["office@example.test"]; o == nil || len(o.Attachments) != 0 || !strings.Contains(o.Text, "Ani") || !strings.Contains(o.Text, "Citra") {
		t.Fatalf("head office text: %+v", o)
	}

	// a PDF: the printable page as HTML without Chromium, a PDF with it
	w.owner.must(200, "PATCH", "/api/v1/schedules/"+id, map[string]any{"format": "pdf", "recipients": []any{"staff@example.test"}})
	before := len(srv.Sent())
	runDelivery(t, w.owner, id, slot.Add(2*time.Hour))
	all := srv.Sent()
	if len(all) != before+1 {
		t.Fatalf("pdf run mails: %d", len(all)-before)
	}
	m, err := kmail.Parse(all[len(all)-1].Data, kmail.ParseLimits{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Attachments) != 1 || !(strings.HasSuffix(m.Attachments[0].Filename, ".pdf") || strings.HasSuffix(m.Attachments[0].Filename, ".html")) {
		t.Fatalf("pdf attachment %+v", m.Attachments)
	}
	if strings.HasSuffix(m.Attachments[0].Filename, ".html") && !strings.Contains(string(m.Attachments[0].Data), "Ani") {
		t.Fatalf("printable page %s", m.Attachments[0].Data)
	}

	// an e-mail change follows the recipient
	if err := store.MoveScheduleMember(ctx, w.owner.s.DB, "kopi-senja", "staff@example.test", "Staf.Baru@example.test"); err != nil {
		t.Fatal(err)
	}
	if g := w.owner.must(200, "GET", "/api/v1/schedules/"+id, nil).JSON; get(g, "recipients", 0, "email") != "staf.baru@example.test" {
		t.Fatalf("after an e-mail change: %v", g["recipients"])
	}
}

// waConnector is a WhatsApp gateway stand-in: send_text posts {target, message} to api.example.com, which the test's
// fake transport answers (contract 0121 acceptance: the mock connector).
const waConnector = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/connector.json
name: wa_mock
label: {id: WhatsApp tiruan}
summary: {id: Penghubung WhatsApp tiruan untuk uji kiriman terjadwal.}
version: 1.0.0
hosts: [api.example.com]
auth:
  type: token
  fields:
    - {name: api_key, label: {id: API key}, secret: true}
actions:
  - name: send_text
    request:
      method: POST
      url: https://api.example.com/v1/send
      headers: {Authorization: 'Bearer {auth.api_key}'}
      body:
        target: '{input.to}'
        message: '{input.text}'
    input:
      - {name: to, type: phone, required: true}
      - {name: text, type: data, required: true}
`

// Acceptance (rangka-os#375): a Monday 07:00 WhatsApp summary. The tick at Monday 07:00 enqueues the run, the run
// queues a call to the mock connector with the owner's phone and the dashboard summary, and the vendor receives it; a
// second tick that Monday sends nothing more; the next Monday sends again.
func TestDeliveryWhatsAppMondaySummary(t *testing.T) {
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	e := newEnv(t, false, func(apps, site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		txt := strings.Replace(string(b), "secrets: {driver: env}", "secrets: {driver: db}", 1)
		txt = strings.Replace(txt, "  whatsapp: {enabled: true, connector: whatsapp_business}", "  whatsapp: {enabled: true, call: wa_mock.send_text, to: to, text: text}", 1)
		if !strings.Contains(txt, "wa_mock.send_text") {
			t.Fatal("system.rk has no notify.whatsapp to change")
		}
		os.WriteFile(p, []byte(txt), 0o644)
		dir := filepath.Join(filepath.Dir(apps), "rangka-connectors", "wa_mock")
		os.MkdirAll(dir, 0o755)
		if err := os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(waConnector), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	v := &vendor{status: 200, answer: `{"status":true,"id":["m1"]}`}
	e.s.Connectors.HTTP = &http.Client{Transport: v, Timeout: 5 * time.Second}
	e.login()
	e.must(204, "PUT", "/api/v1/connectors/wa_mock/auth/api_key", map[string]any{"value": "wa-mock-key-0121"})
	e.must(200, "PATCH", "/api/v1/r/user/USR-001", map[string]any{"phone": "0812-3456-7890"})

	s := e.must(201, "POST", "/api/v1/schedules", schedBody("Ringkasan penjualan", map[string]any{"kind": "dashboard", "name": "sales_overview", "period": 7},
		"0 7 * * 1", "whatsapp", "text", "ceo@saga.co.id")).JSON
	if s["warnings"] != nil || s["next_run_at"] != "2026-11-02T00:00:00Z" {
		t.Fatalf("schedule %v", s)
	}
	pre := e.must(200, "POST", "/api/v1/schedules/preview", map[string]any{"source": s["source"], "name": "Ringkasan penjualan"}).JSON
	if !strings.HasPrefix(pre["text"].(string), "Ringkasan penjualan\n") || !strings.Contains(pre["text"].(string), "Buka di aplikasi: http://localhost:8080/app/#/d/sales_overview") {
		t.Fatalf("preview %v", pre)
	}

	jkt, _ := time.LoadLocation("Asia/Jakarta")
	tick := func(at time.Time) {
		e.s.Sched.SetNow(func() time.Time { return at })
		e.s.Sched.Tick(context.Background())
	}
	waitSent := func(n int) []string {
		t.Helper()
		for i := 0; i < 400; i++ {
			v.mu.Lock()
			got := append([]string{}, v.bodies...)
			v.mu.Unlock()
			if len(got) >= n {
				return got
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("the vendor got fewer than %d messages", n)
		return nil
	}
	tick(time.Date(2026, 11, 2, 6, 59, 0, 0, jkt)) // not yet
	if j := jobByKind(t, e, engine.DeliveryJob); len(j) != 0 {
		t.Fatalf("enqueued before 07:00: %v", j)
	}
	tick(time.Date(2026, 11, 2, 7, 0, 20, 0, jkt))
	tick(time.Date(2026, 11, 2, 7, 5, 0, 0, jkt)) // the same Monday: nothing more
	if j := jobByKind(t, e, engine.DeliveryJob); len(j) != 1 {
		t.Fatalf("delivery jobs on the first Monday: %v", j)
	}
	if st, errs := waitJob(t, e, jobByKind(t, e, engine.DeliveryJob)[0]); st != "completed" {
		t.Fatalf("delivery: %s %s", st, errs)
	}
	body := waitSent(1)[0]
	if !strings.Contains(body, `"target":"081234567890"`) || !strings.Contains(body, "Ringkasan penjualan") || !strings.Contains(body, "Senin, 2 Nov 2026") ||
		!strings.Contains(body, "Periode 7 hari") || !strings.Contains(body, "Rp ") || !strings.Contains(body, "/app/#/d/sales_overview") {
		t.Fatalf("whatsapp body %s", body)
	}
	if r := v.sent()[0]; r.URL.String() != "https://api.example.com/v1/send" || r.Header.Get("Authorization") != "Bearer wa-mock-key-0121" {
		t.Fatalf("vendor request %s %v", r.URL, r.Header)
	}
	if calls := jobByKind(t, e, "call"); len(calls) != 1 {
		t.Fatalf("call jobs %v", calls)
	}
	sends := rowsOf(e.must(200, "GET", "/api/v1/schedules/"+s["id"].(string)+"/sends", nil))
	if len(sends) != 1 || get(sends[0], "state") != "sent" || get(sends[0], "job") == nil || get(sends[0], "slot") != "2026-11-02T00:00:00Z" {
		t.Fatalf("sends %v", sends)
	}

	tick(time.Date(2026, 11, 9, 7, 0, 5, 0, jkt)) // the next Monday
	if j := jobByKind(t, e, engine.DeliveryJob); len(j) != 2 {
		t.Fatalf("delivery jobs on the second Monday: %v", j)
	}
	if b := waitSent(2)[1]; !strings.Contains(b, "Senin, 9 Nov 2026") {
		t.Fatalf("second Monday body %s", b)
	}

	// a member with no phone is skipped, not sent to another number
	e.must(200, "PATCH", "/api/v1/r/user/USR-001", map[string]any{"phone": ""})
	runDelivery(t, e, s["id"].(string), time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC))
	sends = rowsOf(e.must(200, "GET", "/api/v1/schedules/"+s["id"].(string)+"/sends", nil))
	if get(sends[0], "state") != "skipped" || get(sends[0], "reason") != "no_phone" {
		t.Fatalf("no phone: %v", sends[0])
	}

	// MCP lists it, read only
	tok := e.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "agen"}).JSON["token"].(string)
	l := call(&env{t: t, ts: e.ts, token: tok}, "rangka_schedules", map[string]any{})
	if len(anyList(l["data"])) != 1 || get(l, "data", 0, "name") != "Ringkasan penjualan" || get(l, "data", 0, "channel") != "whatsapp" {
		t.Fatalf("rangka_schedules %v", l)
	}
}
