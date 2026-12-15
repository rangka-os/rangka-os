package server

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Personal reminders on records (contract 0145). DEAL-00011 belongs to the rep ("Sari"); the manager may read it,
// rep2 ("Budi") may not. The business is on WIB (Asia/Jakarta); fixedNow is 30 Oct 2026.

const dealReminders = "/api/v1/r/deal/DEAL-00011/reminders"

// reminderEnv is approvalEnv with WhatsApp through the mock connector (notify.whatsapp.call, contract 0116 §10).
func reminderEnv(t *testing.T) (e, owner, mgr, rep, rep2 *env, v *vendor) {
	t.Helper()
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	e, owner, mgr, rep, rep2 = approvalEnv(t, func(apps, site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		txt := strings.Replace(string(b), "secrets: {driver: env}", "secrets: {driver: db}", 1)
		txt = strings.Replace(txt, "  whatsapp: {enabled: true, connector: whatsapp_business}", "  whatsapp: {enabled: true, call: wa_mock.send_text, to: to, text: text}", 1)
		os.WriteFile(p, []byte(txt), 0o644)
		dir := filepath.Join(filepath.Dir(apps), "rangka-connectors", "wa_mock")
		os.MkdirAll(dir, 0o755)
		if err := os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(waConnector), 0o644); err != nil {
			t.Fatal(err)
		}
	})
	v = &vendor{status: 200, answer: `{"status":true,"id":["m1"]}`}
	e.s.Connectors.HTTP = &http.Client{Transport: v, Timeout: 5 * time.Second}
	owner.must(204, "PUT", "/api/v1/connectors/wa_mock/auth/api_key", map[string]any{"value": "wa-mock-key-0145"})
	return e, owner, mgr, rep, rep2, v
}

// Acceptance (rangka-os#362): a reminder fires once in the member's time zone. The manager lives in Jayapura (WIT,
// UTC+9) on a WIB business and sets "2026-10-31T09:00": nothing fires at 23:59 UTC, it fires at 00:00 UTC (07:00 WIB)
// once, with WhatsApp to their member record's phone; ticks again, the job run again, five workers at once and a
// failure after the notice was written all leave one notice and one message.
func TestReminderFiresOnceInMemberZone(t *testing.T) {
	e, owner, mgr, _, rep2, v := reminderEnv(t)
	ctx := context.Background()
	mgr.must(200, "PUT", "/api/v1/me/locale", map[string]any{"timezone": "Asia/Jayapura"})
	owner.must(200, "PATCH", "/api/v1/r/user/USR-002", map[string]any{"phone": "0813-1111-2222"})

	page := mgr.must(200, "GET", "/api/v1/reminders", nil).JSON
	if page["timezone"] != "Asia/Jayapura" || page["whatsapp_available"] != true || page["has_phone"] != true || page["now"] == nil {
		t.Fatalf("reminders page: %v", page)
	}
	r := mgr.must(201, "POST", dealReminders, map[string]any{"at": "2026-10-31T09:00", "note": "  Telepon\r\nPak Andi  ", "whatsapp": true}).JSON
	if r["at"] != "2026-10-31T00:00:00Z" || r["local"] != "2026-10-31T09:00" || r["timezone"] != "Asia/Jayapura" || r["note"] != "Telepon\nPak Andi" ||
		r["state"] != "pending" || r["whatsapp"] != true || !strings.HasPrefix(r["id"].(string), "rem_") {
		t.Fatalf("reminder: %v", r)
	}
	id := r["id"].(string)
	// nobody else sees it
	if l := rowsOf(owner.must(200, "GET", dealReminders, nil)); len(l) != 0 {
		t.Fatalf("the owner sees the manager's reminder: %v", l)
	}
	assertDenied(t, rep2.do("GET", dealReminders, nil), "deal", "read")
	assertDenied(t, rep2.do("POST", dealReminders, map[string]any{"at": "2026-10-31T09:00"}), "deal", "read")
	if r := owner.do("DELETE", "/api/v1/reminders/"+id, nil); r.Status != 404 {
		t.Fatalf("the owner cancels it: %d", r.Status)
	}

	tick := func(at time.Time) {
		setClocks(e, at)
		schedTick(e)
		waitKind(t, e, engine.ReminderJob)
	}
	tick(time.Date(2026, 10, 30, 23, 59, 59, 0, time.UTC)) // 08:59:59 WIT
	if n := len(jobByKind(t, e, engine.ReminderJob)); n != 0 {
		t.Fatalf("fired before 09:00 WIT: %d", n)
	}
	tick(time.Date(2026, 10, 31, 0, 0, 3, 0, time.UTC)) // 09:00 WIT, 07:00 WIB
	tick(time.Date(2026, 10, 31, 0, 0, 8, 0, time.UTC))
	if n := len(jobByKind(t, e, engine.ReminderJob)); n != 1 {
		t.Fatalf("reminder jobs: %d", n)
	}
	ns := noticesOfKind(t, mgr, engine.ReminderDueKind)
	if len(ns) != 1 || ns[0]["title"] != "Pengingat: DEAL-00011" || ns[0]["text"] != "Telepon Pak Andi" || ns[0]["link"] != "/app/#/r/deal/DEAL-00011" {
		t.Fatalf("notice: %v", ns)
	}
	calls := waitKind(t, e, "call")
	if len(calls) != 1 {
		t.Fatalf("call jobs: %d", len(calls))
	}
	if st, errs := waitJob(t, e, calls[0]); st != "completed" {
		t.Fatalf("call: %s %s", st, errs)
	}
	v.mu.Lock()
	body := strings.Join(v.bodies, "\n")
	v.mu.Unlock()
	if !strings.Contains(body, `"target":"081311112222"`) || !strings.Contains(body, "Pengingat Rangka: DEAL-00011") || !strings.Contains(body, "/app/#/r/deal/DEAL-00011") {
		t.Fatalf("whatsapp body %s", body)
	}
	done := rowsOf(mgr.must(200, "GET", "/api/v1/reminders?state=done", nil))
	if len(done) != 1 || get(done[0], "state") != "sent" || get(done[0], "sent_at") == nil {
		t.Fatalf("done: %v", done)
	}
	// the job again, and five workers at once: nothing twice
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.s.Engine.FireReminder(ctx, "kopi-senja", id, false); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := len(noticesOfKind(t, mgr, engine.ReminderDueKind)); n != 1 {
		t.Fatalf("notices after reruns: %d", n)
	}
	if n := len(jobByKind(t, e, "call")); n != 1 {
		t.Fatalf("calls after reruns: %d", n)
	}

	// a failure after the notice was written (queueing the WhatsApp call fails): all of it rolls back, and the retry
	// tells once; five workers race on the retry
	setClocks(e, time.Date(2026, 10, 31, 1, 0, 0, 0, time.UTC))
	second := mgr.must(201, "POST", dealReminders, map[string]any{"at": "2026-10-31T10:30", "whatsapp": true}).JSON["id"].(string)
	orig := e.s.Engine.CallTarget
	e.s.Engine.CallTarget = func(reg *meta.Registry, call string, input map[string]any) (string, string, engine.EnqueueOpts, error) {
		return "", "", engine.EnqueueOpts{}, errors.New("the connector is being reloaded")
	}
	setClocks(e, time.Date(2026, 10, 31, 1, 30, 1, 0, time.UTC))
	sqlOne(t, e, "update rk_reminders set state = 'queued' where id = $1 returning 1", second) // as the tick claims it
	if _, err := e.s.Engine.FireReminder(ctx, "kopi-senja", second, false); err == nil {
		t.Fatal("the failing call did not fail the reminder")
	}
	if n := countQ(t, e, "select count(*) from rk_notices where event_id = $1", engine.ReminderDueKind+":"+second); n != 0 {
		t.Fatalf("a notice survived the rollback: %d", n)
	}
	if st := sqlOne(t, e, "select state from rk_reminders where id = $1", second); st != "queued" {
		t.Fatalf("state after the failure: %v", st)
	}
	e.s.Engine.CallTarget = orig
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.s.Engine.FireReminder(ctx, "kopi-senja", second, false); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := countQ(t, e, "select count(*) from rk_notices where event_id = $1", engine.ReminderDueKind+":"+second); n != 1 {
		t.Fatalf("notices after the retry: %d", n)
	}
	if n := countQ(t, e, "select count(*) from rk_jobs where kind = 'call' and args->>'reminder' = $1", second); n != 1 {
		t.Fatalf("calls after the retry: %d", n)
	}
}

// The input rules and the lifecycle of reminders (contract 0145 §4, §7).
func TestReminderRulesAndLifecycle(t *testing.T) {
	e, owner, mgr, rep, _, _ := reminderEnv(t)
	for _, c := range []struct {
		body map[string]any
		code string
	}{
		{map[string]any{}, "required"},
		{map[string]any{"at": "besok jam 9"}, "invalid"},
		{map[string]any{"at": "2026-10-29T09:00"}, "in_past"},
		{map[string]any{"at": "2027-12-01T09:00"}, "too_far"},
		{map[string]any{"at": "2026-10-31T09:00", "note": strings.Repeat("a", 501)}, "too_long"},
		{map[string]any{"at": "2026-10-31T09:00", "whatsapp": true}, "no_phone"},
	} {
		if r := rep.do("POST", dealReminders, c.body); r.Status != 422 || get(r.JSON, "errors", 0, "code") != c.code {
			t.Fatalf("%v: %d %s", c.body, r.Status, r.Body)
		}
	}
	if r := rep.do("POST", dealReminders, map[string]any{"at": "2026-10-31T09:00", "channel": "sms"}); r.Status != 400 {
		t.Fatalf("unknown key: %d", r.Status)
	}
	if r := rep.do("POST", dealReminders, map[string]any{"at": "2026-10-31T09:00", "note": strings.Repeat("a", 20000)}); r.Status != 413 {
		t.Fatalf("large request: %d", r.Status)
	}
	rep.must(404, "POST", "/api/v1/r/deal/DEAL-99999/reminders", map[string]any{"at": "2026-10-31T09:00"})

	// wall time in the business's zone when the person chose none
	r := rep.must(201, "POST", dealReminders, map[string]any{"at": "2026-10-31T09:00"}).JSON
	if r["at"] != "2026-10-31T02:00:00Z" || r["timezone"] != "Asia/Jakarta" {
		t.Fatalf("business zone: %v", r)
	}
	id := r["id"].(string)
	rep.must(204, "DELETE", "/api/v1/reminders/"+id, nil)
	if r := rep.do("DELETE", "/api/v1/reminders/"+id, nil); r.Status != 409 || errCode(r) != "not_pending" {
		t.Fatalf("cancel twice: %d %s", r.Status, r.Body)
	}
	if l := rowsOf(rep.must(200, "GET", "/api/v1/reminders?state=done", nil)); len(l) != 1 || get(l[0], "state") != "cancelled" {
		t.Fatalf("cancelled: %v", l)
	}

	// a submit moves a draft's reminders to its number; a delete removes them
	draft := newInvoice(t, rep, "2026-10-30", "2026-11-13", 1)
	rep.must(201, "POST", "/api/v1/r/sales_invoice/"+draft+"/reminders", map[string]any{"at": "2026-11-02T09:00", "note": "tagih"})
	number := rep.must(200, "POST", "/api/v1/r/sales_invoice/"+draft+"/submit", map[string]any{}).JSON["name"].(string)
	if l := rowsOf(rep.must(200, "GET", "/api/v1/r/sales_invoice/"+number+"/reminders", nil)); len(l) != 1 || get(l[0], "record") != number {
		t.Fatalf("after submit: %v", l)
	}
	d := newInvoice(t, rep, "2026-10-30", "2026-11-13", 1)
	rep.must(201, "POST", "/api/v1/r/sales_invoice/"+d+"/reminders", map[string]any{"at": "2026-11-02T09:00"})
	rep.must(204, "DELETE", "/api/v1/r/sales_invoice/"+d, nil)
	if n := countQ(t, e, "select count(*) from rk_reminders where record = $1", d); n != 0 {
		t.Fatalf("a deleted record keeps %d reminders", n)
	}

	// a member who can no longer read the record at its time is skipped, not told
	mgrRem := mgr.must(201, "POST", dealReminders, map[string]any{"at": "2026-10-30T15:00"}).JSON["id"].(string)
	sqlOne(t, e, "update rk_members set role = 'sales_rep', record = 'USR-004' where user_id = $1 returning 1", userID(t, e, "manager@kopisenja.id"))
	setClocks(e, time.Date(2026, 10, 30, 15, 0, 5, 0, wib))
	schedTick(e)
	waitKind(t, e, engine.ReminderJob)
	if st, why := sqlOne(t, e, "select state from rk_reminders where id = $1", mgrRem), sqlOne(t, e, "select reason from rk_reminders where id = $1", mgrRem); st != "skipped" || why != "cannot_open" {
		t.Fatalf("lost access: %v %v", st, why)
	}

	// MCP: the assistant sets one for the person it acts for, and lists it
	tok := owner.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "agen"}).JSON["token"].(string)
	agent := &env{t: t, ts: e.ts, token: tok}
	set := call(agent, "rangka_remind", map[string]any{"model": "deal", "name": "DEAL-00011", "at": "2026-11-01T08:00", "note": "cek"})
	if set["local"] != "2026-11-01T08:00" || set["state"] != "pending" {
		t.Fatalf("rangka_remind %v", set)
	}
	if l := call(agent, "rangka_reminders", map[string]any{}); len(anyList(l["data"])) != 1 || get(l, "data", 0, "note") != "cek" {
		t.Fatalf("rangka_reminders %v", l)
	}
	if l := call(agent, "rangka_repeats", map[string]any{}); len(anyList(l["data"])) != 0 {
		t.Fatalf("rangka_repeats %v", l)
	}

	// a member who leaves loses their reminders
	repID := userID(t, e, "rep@kopisenja.id")
	rep.must(201, "POST", dealReminders, map[string]any{"at": "2026-11-05T09:00"})
	owner.must(204, "DELETE", "/api/v1/team/"+strconv.FormatInt(repID, 10), nil)
	if n := countQ(t, e, "select count(*) from rk_reminders where member = $1", repID); n != 0 {
		t.Fatalf("reminders of a member who left: %d", n)
	}

	// both kinds are in the notice choices, reminders mailed by default
	got := map[string]bool{}
	for _, k := range owner.must(200, "GET", "/api/v1/notices/prefs", nil).JSON["kinds"].([]any) {
		got[get(k, "kind").(string)+":"+map[bool]string{true: "mail", false: "inbox"}[get(k, "mail") == true]] = true
	}
	if !got["kernel.reminder.due:mail"] || !got["kernel.repeat.failed:mail"] || !got["kernel.repeat.made:inbox"] {
		t.Fatalf("notice kinds: %v", got)
	}
}
