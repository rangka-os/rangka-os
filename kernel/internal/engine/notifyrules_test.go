package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Contract 0116: notification rules (changed, date, recipients), message files and WhatsApp delivery.

const flowHead = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/flow.json\n"

func notifyAudits(t *testing.T, e *Engine, a Actor, kind string) []store.AuditEntry {
	t.Helper()
	got, err := store.ListAudit(context.Background(), e.DB, store.AuditFilter{Orgs: []string{a.Org}, Kind: kind})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func auditData(t *testing.T, e store.AuditEntry) map[string]any {
	t.Helper()
	switch d := e.Data.(type) {
	case map[string]any:
		return d
	case []byte:
		var m map[string]any
		if err := json.Unmarshal(d, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	return meta.AsMap(e.Data)
}

func newDeal(t *testing.T, e *Engine, a Actor, fields map[string]any) string {
	t.Helper()
	body := map[string]any{"deal_name": "Uji", "customer": "CUST-0012", "value": 1000000, "expected_close": "2026-12-24"}
	for k, v := range fields {
		body[k] = v
	}
	res, err := e.Create(context.Background(), a, "deal", body)
	if err != nil {
		t.Fatal(err)
	}
	return str(res.Record["name"])
}

// A changed flow runs when a watched field changes, sees before.<field> and event.changed, and never on create, on an
// unwatched field or on a save that changes nothing.
func TestChangedFlowWatchedField(t *testing.T) {
	e, a := approvalSetupFiles(t, map[string]string{"crm/flows/deal_stage_note.rk": flowHead + `name: deal_stage_note
on: deal.changed
fields: [stage]
steps:
  - {find: deal, where: "name == event.name", as: d}
  - update: d
    set: {notes: "before.stage + ' -> ' + event.stage + ' [' + event.changed.join(',') + '] ' + event.op"}
`}, "")
	ctx := context.Background()
	name := newDeal(t, e, a, nil)
	notes := func() string {
		rec, err := e.Get(ctx, a, "deal", name)
		if err != nil {
			t.Fatal(err)
		}
		return str(rec["notes"])
	}
	if n := notes(); n != "" {
		t.Fatalf("create fired the changed flow: %q", n)
	}
	if _, err := e.Update(ctx, a, "deal", name, map[string]any{"contact_person": "Budi"}); err != nil {
		t.Fatal(err)
	}
	if n := notes(); n != "" {
		t.Fatalf("an unwatched field fired it: %q", n)
	}
	if _, err := e.Update(ctx, a, "deal", name, map[string]any{"stage": "prospect"}); err != nil {
		t.Fatal(err)
	}
	if n := notes(); n != "" {
		t.Fatalf("a save without change fired it: %q", n)
	}
	if _, err := e.Update(ctx, a, "deal", name, map[string]any{"stage": "qualified", "contact_person": "Sari"}); err != nil {
		t.Fatal(err)
	}
	if n := notes(); n != "prospect -> qualified [stage] changed" {
		t.Fatalf("notes %q", n)
	}
}

// Without fields: every field is watched; numbers compare by value (1000000 and 1000000.0).
func TestChangedFlowEveryField(t *testing.T) {
	e, a := approvalSetupFiles(t, map[string]string{"crm/flows/deal_any.rk": flowHead + `name: deal_any
on: deal.changed
steps:
  - notify: ceo@saga.co.id
    channel: in_app
    template: "{event.changed.join(',')}"
`}, "")
	ctx := context.Background()
	name := newDeal(t, e, a, nil)
	if _, err := e.Update(ctx, a, "deal", name, map[string]any{"value": 1000000.0, "deal_name": "Uji"}); err != nil {
		t.Fatal(err)
	}
	if got := notifyAudits(t, e, a, "notify."); len(got) != 0 {
		t.Fatalf("nothing changed, yet: %+v", got)
	}
	if _, err := e.Update(ctx, a, "deal", name, map[string]any{"value": 2000000, "contact_person": "Budi"}); err != nil {
		t.Fatal(err)
	}
	got := notifyAudits(t, e, a, "notify.")
	if len(got) != 1 || got[0].Summary != "contact_person,value,weighted_value" { // weighted_value is computed from value
		t.Fatalf("audits %+v", got)
	}
}

// A unit of work fires a changed flow at most once per record (a transition that also submits writes twice).
func TestChangedFlowOncePerUnit(t *testing.T) {
	e, a := approvalSetupFiles(t, map[string]string{"crm/flows/deal_any.rk": flowHead + `name: deal_any
on: deal.changed
steps:
  - {notify: ceo@saga.co.id, channel: in_app, template: "x"}
`}, "")
	ctx := context.Background()
	name := newDeal(t, e, a, nil)
	runs := 0
	err := e.run(ctx, a, func(o *op) error {
		m := o.registry().Model("deal")
		cur, err := store.Get(o.ctx, o.tx, o.registry(), a.Org, m, name)
		if err != nil {
			return err
		}
		next := copyRecord(cur)
		next["stage"] = "won"
		for i := 0; i < 2; i++ {
			ran, err := o.changedFlows(m, cur, next)
			if err != nil {
				return err
			}
			if ran {
				runs++
			}
		}
		return nil
	})
	if err != nil || runs != 1 {
		t.Fatalf("runs %d err %v", runs, err)
	}
}

// before is a variable of every record-event flow; null on created.
func TestBeforeVariable(t *testing.T) {
	e, a := approvalSetupFiles(t, map[string]string{"crm/flows/deal_before.rk": flowHead + `name: deal_before
on: deal.updated
steps:
  - {find: deal, where: "name == event.name", as: d}
  - if: "before != null && before.value != event.value"
    update: d
    set: {notes: "'nilai ' + string(before.value) + ' jadi ' + string(event.value)"}
`}, "")
	ctx := context.Background()
	name := newDeal(t, e, a, nil)
	if _, err := e.Update(ctx, a, "deal", name, map[string]any{"value": 2500000}); err != nil {
		t.Fatal(err)
	}
	rec, _ := e.Get(ctx, a, "deal", name)
	if n := str(rec["notes"]); !strings.HasPrefix(n, "nilai 1") || !strings.Contains(n, "jadi 2") {
		t.Fatalf("notes %q", n)
	}
}

// clock is a settable engine clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func dateRuns(t *testing.T, e *Engine, flow string) []string {
	t.Helper()
	res, err := e.DB.Query(context.Background(), `select record || '@' || to_char(day, 'YYYY-MM-DD') from rk_flow_date_runs where flow = $1 order by 1`, flow)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, r := range res.Rows {
		out = append(out, r[0].(string))
	}
	return out
}

var systemActor = Actor{Org: "kopi-senja", ID: "flow:test", System: true, Roles: []string{"system"}}

// A date flow runs once per record per day: a second sweep the same day sends nothing, the next day picks the
// records due then, and old claims are pruned. offset_days -3 is three days before the date.
func TestDateFlowOncePerRecordPerDay(t *testing.T) {
	e, a := approvalSetupFiles(t, map[string]string{"crm/flows/deal_soon.rk": flowHead + `name: deal_soon
on: deal.date
field: expected_close
offset_days: -3
steps:
  - {notify: ceo@saga.co.id, channel: in_app, template: "{event.name} {event.op} {before == null}"}
`}, "")
	c := &clock{t: FixedNow()} // 2026-10-30
	e.Now = c.now
	ctx := context.Background()
	a1 := newDeal(t, e, a, map[string]any{"expected_close": "2026-11-02"})
	a2 := newDeal(t, e, a, map[string]any{"expected_close": "2026-11-02"})
	b := newDeal(t, e, a, map[string]any{"expected_close": "2026-11-03"})
	out, err := e.RunFlowFrom(ctx, systemActor, "deal_soon", nil, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, n := range out.Notifications {
		texts = append(texts, n.Text)
	}
	if want := []string{a1 + " date true", a2 + " date true"}; !reflect.DeepEqual(texts, want) {
		t.Fatalf("first sweep %v want %v (steps %v)", texts, want, out.Steps)
	}
	out, err = e.RunFlowFrom(ctx, systemActor, "deal_soon", nil, 0, nil)
	if err != nil || len(out.Notifications) != 0 {
		t.Fatalf("second sweep the same day: %+v %v", out, err)
	}
	if got := dateRuns(t, e, "deal_soon"); !reflect.DeepEqual(got, []string{a1 + "@2026-10-30", a2 + "@2026-10-30"}) {
		t.Fatalf("claims %v", got)
	}
	c.add(24 * time.Hour) // 2026-10-31: b is due (3 days before 11-03)
	out, err = e.RunFlowFrom(ctx, systemActor, "deal_soon", nil, 0, nil)
	if err != nil || len(out.Notifications) != 1 || !strings.HasPrefix(out.Notifications[0].Text, b+" ") {
		t.Fatalf("next day: %+v %v", out, err)
	}
	c.add(9 * 24 * time.Hour) // 2026-11-09: the claims of 30 and 31 Oct are more than 7 days old
	if _, err := e.RunFlowFrom(ctx, systemActor, "deal_soon", nil, 0, nil); err != nil {
		t.Fatal(err)
	}
	if got := dateRuns(t, e, "deal_soon"); len(got) != 0 {
		t.Fatalf("old claims kept: %v", got)
	}
	// a hand-started sweep is the owner's: a member without owner may not
	if _, err := e.RunFlow(ctx, Actor{Org: a.Org, ID: "rep@x", Roles: []string{"sales_rep"}, Human: true}, "deal_soon", nil); err == nil {
		t.Fatal("a sales rep ran the sweep")
	}
}

// offset_days 2 is two days after the date; a run started with an event naming a record runs once for it, unclaimed.
func TestDateFlowAfterAndManualEvent(t *testing.T) {
	e, a := approvalSetupFiles(t, map[string]string{"crm/flows/deal_late.rk": flowHead + `name: deal_late
on: deal.date
field: expected_close
offset_days: 2
steps:
  - {notify: ceo@saga.co.id, channel: in_app, template: "{event.name}"}
`}, "")
	ctx := context.Background()
	late := newDeal(t, e, a, map[string]any{"expected_close": "2026-10-28"})
	newDeal(t, e, a, map[string]any{"expected_close": "2026-10-30"})
	out, err := e.RunFlow(ctx, a, "deal_late", nil) // the owner's sweep
	if err != nil || len(out.Notifications) != 1 || out.Notifications[0].Text != late {
		t.Fatalf("sweep %+v %v", out, err)
	}
	out, err = e.RunFlow(ctx, a, "deal_late", map[string]any{"name": late, "model": "deal"})
	if err != nil || len(out.Notifications) != 1 {
		t.Fatalf("manual event %+v %v", out, err)
	}
	if got := dateRuns(t, e, "deal_late"); len(got) != 1 {
		t.Fatalf("a manual run claimed: %v", got)
	}
}

// Cancelled documents are skipped; drafts and submitted documents run.
func TestDateFlowSkipsCancelled(t *testing.T) {
	e, a := approvalSetupFiles(t, map[string]string{"sales/flows/invoice_due.rk": flowHead + `name: invoice_due
on: sales_invoice.date
field: due_date
steps:
  - {notify: ceo@saga.co.id, channel: in_app, template: "{event.name} {event.docstatus}"}
`}, "")
	ctx := context.Background()
	mk := func() string {
		res, err := e.Create(ctx, a, "sales_invoice", map[string]any{"customer": "CUST-0058", "outlet": "OUT-01", "due_date": "2026-10-30",
			"items": []any{map[string]any{"item": "BRG-0044", "qty": 1}}})
		if err != nil {
			t.Fatal(err)
		}
		return str(res.Record["name"])
	}
	draft := mk()
	live, gone := mk(), mk()
	for _, n := range []string{live, gone} {
		res, err := e.Submit(ctx, a, "sales_invoice", n, false)
		if err != nil {
			t.Fatal(err)
		}
		if n == live {
			live = str(res.Record["name"])
		} else {
			gone = str(res.Record["name"])
		}
	}
	if _, err := e.Cancel(ctx, a, "sales_invoice", gone); err != nil {
		t.Fatal(err)
	}
	out, err := e.RunFlowFrom(ctx, systemActor, "invoice_due", nil, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, n := range out.Notifications {
		got[n.Text] = true
	}
	if !got[draft+" 0"] || !got[live+" 1"] || len(got) != 2 {
		t.Fatalf("notifications %v", got)
	}
}

// One record whose run fails rolls back its own claim only: the others are done, and the retry runs it again.
func TestDateFlowFailureKeepsOthers(t *testing.T) {
	e, a := approvalSetupFiles(t, map[string]string{"crm/flows/deal_due.rk": flowHead + `name: deal_due
on: deal.date
field: expected_close
steps:
  - if: "event.deal_name == 'Gagal'"
    create: deal
    set: {deal_name: "'tanpa pelanggan'"}
  - {notify: ceo@saga.co.id, channel: in_app, template: "{event.name}"}
`}, "")
	ctx := context.Background()
	ok1 := newDeal(t, e, a, map[string]any{"expected_close": "2026-10-30", "deal_name": "Baik"})
	bad := newDeal(t, e, a, map[string]any{"expected_close": "2026-10-30", "deal_name": "Gagal"})
	ok2 := newDeal(t, e, a, map[string]any{"expected_close": "2026-10-30", "deal_name": "Baik juga"})
	out, err := e.RunFlowFrom(ctx, systemActor, "deal_due", nil, 0, nil)
	if err == nil || !strings.Contains(err.Error(), bad) {
		t.Fatalf("err %v", err)
	}
	if len(out.Notifications) != 2 {
		t.Fatalf("the good records must still run: %+v", out)
	}
	if got := dateRuns(t, e, "deal_due"); !reflect.DeepEqual(got, []string{ok1 + "@2026-10-30", ok2 + "@2026-10-30"}) {
		t.Fatalf("claims %v", got)
	}
	if got := notifyAudits(t, e, a, "flow.error"); len(got) != 1 || !strings.Contains(got[0].Summary, bad) {
		t.Fatalf("flow.error %+v", got)
	}
	out, err = e.RunFlowFrom(ctx, systemActor, "deal_due", nil, 0, nil)
	if err == nil || len(out.Notifications) != 0 {
		t.Fatalf("retry: only the failed record runs again: %+v %v", out, err)
	}
}

// Recipients: a link path reads the linked record's field; a member field names the member; a variable path reads
// the record a variable holds.
func TestLinkPathRecipients(t *testing.T) {
	e, a := approvalSetupFiles(t, map[string]string{"crm/flows/deal_tell.rk": flowHead + `name: deal_tell
on: deal.changed
fields: [stage]
steps:
  - {notify: customer.phone, channel: whatsapp, template: "Halo"}
  - {notify: owner, channel: in_app, template: "Tahap berubah"}
  - {find: customer, where: "name == event.customer", as: c}
  - {notify: c.city, channel: whatsapp, template: "Kota"}
`}, "")
	ctx := context.Background()
	if _, err := e.Update(ctx, a, "customer", "CUST-0012", map[string]any{"phone": "+62 812-3456-7890"}); err != nil {
		t.Fatal(err)
	}
	name := newDeal(t, e, a, map[string]any{"owner": "USR-002"})
	if _, err := e.Update(ctx, a, "deal", name, map[string]any{"stage": "qualified"}); err != nil {
		t.Fatal(err)
	}
	wa := notifyAudits(t, e, a, "notify.whatsapp")
	if len(wa) != 2 {
		t.Fatalf("whatsapp audits %+v", wa)
	}
	byText := map[string][]any{}
	for _, x := range wa {
		byText[x.Summary] = meta.AsList(auditData(t, x)["recipients"])
	}
	if !reflect.DeepEqual(byText["Halo"], []any{"+62 812-3456-7890"}) || !reflect.DeepEqual(byText["Kota"], []any{"Jakarta Selatan"}) {
		t.Fatalf("recipients %v", byText)
	}
	in := notifyAudits(t, e, a, "notify.in_app")
	if len(in) != 1 || !reflect.DeepEqual(meta.AsList(auditData(t, in[0])["recipients"]), []any{"USR-002"}) {
		t.Fatalf("member field %+v", in)
	}
}

type fakeQueue struct {
	mu   sync.Mutex
	jobs []map[string]any
}

func (q *fakeQueue) Enqueue(ctx context.Context, _ pg.Querier, kind, org string, args map[string]any, opts EnqueueOpts) (int64, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.jobs = append(q.jobs, map[string]any{"kind": kind, "args": args, "unique": opts.UniqueKey})
	return int64(len(q.jobs)), nil
}

// With notify.whatsapp.call, a whatsapp step queues one call job per phone number, with the message's rendered text;
// values that are not phone numbers are dropped.
func TestWhatsAppQueuesCalls(t *testing.T) {
	e, a := approvalSetupFiles(t, map[string]string{
		"crm/messages/deal_moved.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/message.json
name: deal_moved
model: deal
channel: whatsapp
body: 'Peluang {record.deal_name} kini {record.stage}, nilai {record.value}, closing {record.expected_close}'
`,
		"crm/flows/deal_wa.rk": flowHead + `name: deal_wa
on: deal.changed
fields: [stage]
steps:
  - {notify: customer.phone, message: deal_moved}
  - {notify: contact_person, message: deal_moved}
`}, "")
	q := &fakeQueue{}
	e.Queue = q
	e.CallTarget = func(reg *meta.Registry, call string, input map[string]any) (string, string, EnqueueOpts, error) {
		c, act, _ := strings.Cut(call, ".")
		return c, act, EnqueueOpts{MaxAttempts: 3}, nil
	}
	sys := e.Reg().Site.System
	sys["notify"] = map[string]any{"whatsapp": map[string]any{"call": "fonnte.send_text", "to": "target", "text": "message"}}
	ctx := context.Background()
	if _, err := e.Update(ctx, a, "customer", "CUST-0012", map[string]any{"phone": "0812 3456 7890"}); err != nil {
		t.Fatal(err)
	}
	name := newDeal(t, e, a, map[string]any{"contact_person": "Ibu Rina", "value": 12500000, "expected_close": "2026-11-20"})
	if _, err := e.Update(ctx, a, "deal", name, map[string]any{"stage": "negotiation"}); err != nil {
		t.Fatal(err)
	}
	var calls []map[string]any
	for _, j := range q.jobs {
		if j["kind"] == "call" {
			calls = append(calls, meta.AsMap(j["args"]))
		}
	}
	want := "Peluang Uji kini Negosiasi, nilai Rp 12.500.000, closing 20 November 2026"
	if len(calls) != 1 || calls[0]["connector"] != "fonnte" || calls[0]["action"] != "send_text" ||
		!reflect.DeepEqual(calls[0]["input"], map[string]any{"target": "081234567890", "message": want}) {
		t.Fatalf("calls %+v", calls)
	}
	wa := notifyAudits(t, e, a, "notify.whatsapp")
	drivers := map[string]any{}
	for _, x := range wa {
		d := auditData(t, x)
		drivers[fmt.Sprint(d["to"])] = fmt.Sprint(d["driver"], "/", d["dropped"], "/", d["message"])
	}
	if drivers["customer.phone"] != "connector/<nil>/deal_moved" || drivers["contact_person"] != "connector/1/deal_moved" {
		t.Fatalf("audits %v", drivers)
	}
}

// A step with message: renders the subject and body (field formatting); the subject is the notice's title; an e-mail
// step with attach queues the print format with the job.
func TestMessageStepNoticeAndMail(t *testing.T) {
	e, a := approvalSetupFiles(t, map[string]string{
		"crm/messages/deal_won.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/message.json
name: deal_won
model: deal
channel: in_app
subject: 'Peluang {record.deal_name} {record.stage}'
body: '{record.name}: {record.value} ({record.value * 2})'
`,
		"crm/flows/deal_won_note.rk": flowHead + `name: deal_won_note
label: {id: Peluang menang}
on: deal.changed
fields: [stage]
if: event.stage == 'won'
steps:
  - {notify: owner, message: deal_won}
`}, "")
	ctx := context.Background()
	name := newDeal(t, e, a, nil)
	if _, err := e.Update(ctx, a, "deal", name, map[string]any{"stage": "won"}); err != nil {
		t.Fatal(err)
	}
	got := notifyAudits(t, e, a, "notify.in_app")
	if len(got) != 1 {
		t.Fatalf("audits %+v", got)
	}
	if want := name + ": Rp 1.000.000 (2000000)"; got[0].Summary != want {
		t.Fatalf("body %q want %q", got[0].Summary, want)
	}
	if s := auditData(t, got[0])["subject"]; s != "Peluang Uji Menang" {
		t.Fatalf("subject %v", s)
	}
}

// RenderMessage applies the company's words (custom/message.<name>.rk) and replacement texts; a failing part is a
// problem and stays as written.
func TestRenderMessageOverlay(t *testing.T) {
	reg, rep := meta.ValidateOpts(meta.Options{AppsDir: "../../testdata/messages/apps", SiteDir: "../../testdata/messages/site"}, nil, schema.Embedded())
	if rep.Errors() > 0 {
		t.Fatal(rep.All())
	}
	e := New(nil, reg)
	e.Now = FixedNow
	msg := reg.Message("deal_won")
	rec := map[string]any{"name": "DEAL-00001", "deal_name": "Kopi", "value": int64(2500000), "stage": "won", "close_date": "2026-11-02"}
	out := e.RenderMessage(reg, systemActor, msg, rec, nil, nil)
	if out.Subject != "Peluang Kopi menang" || out.Body != "Selamat! Kopi menang dengan nilai Rp 2.500.000." || len(out.Problems) != 0 {
		t.Fatalf("%+v", out)
	}
	out = e.RenderMessage(reg, systemActor, msg, rec, nil, meta.Label{"id": "Tutup {record.close_date}, {record.oops.size()}"})
	if out.Body != "Tutup 2 November 2026, {record.oops.size()}" || len(out.Problems) != 1 || out.Problems[0].Part != "body" {
		t.Fatalf("%+v", out)
	}
}

func TestSampleRecord(t *testing.T) {
	reg, _ := meta.ValidateOpts(meta.Options{AppsDir: "../../testdata/messages/apps", SiteDir: "../../testdata/messages/site"}, nil, schema.Embedded())
	rec := sampleRecord(reg.Model("deal"), "2026-12-10")
	if rec["name"] != "DEAL-0001" || rec["value"] != int64(1500000) || rec["close_date"] != "2026-12-10" || rec["stage"] != "prospect" ||
		rec["customer"] != "CUSTOMER-0001" || rec["deal_name"] != "Contoh judul peluang" {
		t.Fatalf("%v", rec)
	}
}

func TestPhoneDigits(t *testing.T) {
	for in, want := range map[string]string{"+62 812-3456-7890": "+6281234567890", "0812.3456.789": "08123456789", "(021) 5551234": "0215551234",
		"Ibu Rina": "", "1234567": "", "62+812345678": "", "": ""} {
		if got := phoneDigits(in); got != want {
			t.Errorf("%q: %q want %q", in, got, want)
		}
	}
}

func TestDateTarget(t *testing.T) {
	for _, c := range []struct {
		day    string
		offset int
		want   string
	}{{"2026-10-30", -3, "2026-11-02"}, {"2026-10-30", 2, "2026-10-28"}, {"2026-12-31", -1, "2027-01-01"}, {"2026-03-01", 1, "2026-02-28"}} {
		if got, _ := dateTarget(c.day, c.offset); got != c.want {
			t.Errorf("%+v: %s", c, got)
		}
	}
}

// A message that attaches a print format puts it on the mail job: the format and the record rendered.
func TestMessageAttachment(t *testing.T) {
	r := &flowRun{vars: map[string]any{"event": map[string]any{"record": map[string]any{"name": "DEAL-00007"}}, "d": map[string]any{"name": "DEAL-00009"}}}
	msg := &meta.Message{Name: "deal_won", Model: "deal", Attach: "deal_quote"}
	if got := r.attachment(msg, map[string]any{}); !reflect.DeepEqual(got, map[string]any{"print": "deal_quote", "model": "deal", "name": "DEAL-00007"}) {
		t.Fatalf("%v", got)
	}
	if got := r.attachment(msg, map[string]any{"record": "d"}); got["name"] != "DEAL-00009" {
		t.Fatalf("%v", got)
	}
	if got := r.attachment(&meta.Message{Name: "x"}, map[string]any{}); got != nil {
		t.Fatalf("%v", got)
	}
}
