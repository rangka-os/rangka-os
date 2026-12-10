package engine

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Contract 0136 §4: SMS through a connector action, as WhatsApp (0116 §10).

func smsCalls(q *fakeQueue) []map[string]any {
	q.mu.Lock()
	defer q.mu.Unlock()
	var out []map[string]any
	for _, j := range q.jobs {
		if j["kind"] == "call" {
			out = append(out, meta.AsMap(j["args"]))
		}
	}
	return out
}

// With notify.sms.call, an sms step queues one call job per phone number (a message file's text or a template),
// values that are no phone number are dropped and counted, and the ref input carries a message id: the same for a
// rerun of a step with the same id:, another for another number or another run.
func TestSMSQueuesCalls(t *testing.T) {
	e, a := approvalSetupFiles(t, map[string]string{
		"crm/messages/deal_sms.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/message.json
name: deal_sms
model: deal
channel: sms
body: 'Peluang {record.deal_name} kini {record.stage}, nilai {record.value}'
`,
		"crm/flows/deal_sms.rk": flowHead + `name: deal_sms
on: deal.changed
fields: [stage]
steps:
  - {notify: customer.phone, message: deal_sms}
  - {notify: contact_person, message: deal_sms}
  - {notify: customer.phone, channel: sms, template: 'Kode {event.name}', id: "'kode-' + event.name"}
`}, "")
	q := &fakeQueue{}
	e.Queue = q
	e.CallTarget = func(reg *meta.Registry, call string, input map[string]any) (string, string, EnqueueOpts, error) {
		c, act, _ := strings.Cut(call, ".")
		return c, act, EnqueueOpts{MaxAttempts: 3, UniqueKey: fmt.Sprint(input["message_ref"])}, nil
	}
	sys := e.Reg().Site.System
	sys["notify"] = map[string]any{"sms": map[string]any{"call": "zenziva.send_sms", "ref": "message_ref"}}
	ctx := context.Background()
	if _, err := e.Update(ctx, a, "customer", "CUST-0012", map[string]any{"phone": "0812 3456 7890"}); err != nil {
		t.Fatal(err)
	}
	name := newDeal(t, e, a, map[string]any{"contact_person": "Ibu Rina", "value": 12500000})
	if _, err := e.Update(ctx, a, "deal", name, map[string]any{"stage": "negotiation"}); err != nil {
		t.Fatal(err)
	}
	calls := smsCalls(q)
	if len(calls) != 2 {
		t.Fatalf("calls %+v", calls)
	}
	in0, in1 := meta.AsMap(calls[0]["input"]), meta.AsMap(calls[1]["input"])
	if calls[0]["connector"] != "zenziva" || calls[0]["action"] != "send_sms" || calls[0]["flow"] != "deal_sms" ||
		in0["to"] != "081234567890" || in0["text"] != "Peluang Uji kini Negosiasi, nilai Rp 12.500.000" {
		t.Fatalf("message call %+v", calls[0])
	}
	if in1["to"] != "081234567890" || in1["text"] != "Kode "+name {
		t.Fatalf("template call %+v", calls[1])
	}
	ref0, ref1 := fmt.Sprint(in0["message_ref"]), fmt.Sprint(in1["message_ref"])
	if len(ref0) != 32 || len(ref1) != 32 || ref0 == ref1 {
		t.Fatalf("refs %q %q", ref0, ref1)
	}
	if q.jobs[0]["unique"] != "call:"+a.Org+":zenziva.send_sms:"+ref0 {
		t.Fatalf("unique key %v", q.jobs[0]["unique"])
	}
	audits := notifyAudits(t, e, a, "notify.sms")
	drivers := map[string]any{}
	for _, x := range audits {
		d := auditData(t, x)
		drivers[fmt.Sprint(d["to"], "/", d["message"])] = fmt.Sprint(d["driver"], "/", d["dropped"])
	}
	if drivers["customer.phone/deal_sms"] != "connector/<nil>" || drivers["contact_person/deal_sms"] != "connector/1" || drivers["customer.phone/<nil>"] != "connector/<nil>" {
		t.Fatalf("audits %v", drivers)
	}
	// the next change runs the flow again: the step with id: gives the same message id (another stage, another id:
	// value would not), the message step another one
	if _, err := e.Update(ctx, a, "deal", name, map[string]any{"stage": "proposal"}); err != nil {
		t.Fatal(err)
	}
	calls = smsCalls(q)
	if len(calls) != 4 {
		t.Fatalf("second run calls %d", len(calls))
	}
	if r := fmt.Sprint(meta.AsMap(calls[3]["input"])["message_ref"]); r != ref1 {
		t.Fatalf("id: step ref %q, want %q", r, ref1)
	}
	if r := fmt.Sprint(meta.AsMap(calls[2]["input"])["message_ref"]); r == ref0 {
		t.Fatal("a new run of a step without id: reused the message id")
	}
	// enabled: false, or no call: the log driver, nothing queued
	sys["notify"] = map[string]any{"sms": map[string]any{"call": "zenziva.send_sms", "enabled": false}}
	if _, err := e.Update(ctx, a, "deal", name, map[string]any{"stage": "negotiation"}); err != nil {
		t.Fatal(err)
	}
	sys["notify"] = map[string]any{"sms": map[string]any{"driver": "zenziva", "api_key": "${ZENZIVA_KEY}"}} // never read
	if _, err := e.Update(ctx, a, "deal", name, map[string]any{"stage": "proposal"}); err != nil {
		t.Fatal(err)
	}
	if n := len(smsCalls(q)); n != 4 {
		t.Fatalf("calls with sms off: %d", n)
	}
	audits = notifyAudits(t, e, a, "notify.sms")
	logs := 0
	for _, x := range audits {
		if auditData(t, x)["driver"] == "log" {
			logs++
		}
	}
	if logs != 6 {
		t.Fatalf("log-driver audits %d of %d", logs, len(audits))
	}
}

func TestMessageRef(t *testing.T) {
	a := messageRef("kopi", "f", "sms", "id:x", "0812")
	if a != messageRef("kopi", "f", "sms", "id:x", "0812") || len(a) != 32 {
		t.Fatal("not stable")
	}
	for _, b := range []string{messageRef("toko", "f", "sms", "id:x", "0812"), messageRef("kopi", "g", "sms", "id:x", "0812"),
		messageRef("kopi", "f", "whatsapp", "id:x", "0812"), messageRef("kopi", "f", "sms", "id:y", "0812"), messageRef("kopi", "f", "sms", "id:x", "0813")} {
		if b == a {
			t.Fatal("collision")
		}
	}
	if !reflect.DeepEqual(phoneDigits("+62 (812) 3456-7890"), "+6281234567890") {
		t.Fatal(phoneDigits("+62 (812) 3456-7890"))
	}
}
