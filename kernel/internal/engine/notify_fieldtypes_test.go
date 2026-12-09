package engine

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Contract 0116 with the field types of 0111: a password never reaches a changed flow's event, before, a variable, a
// link-path recipient or a message; a changed flow still learns that it changed; a message renders a time as written
// and a richtext value as plain text.

const kioskModel = `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/model.json
name: kiosk
label: {id: Kios}
naming: KIO-{####}
title_field: label
fields:
  - {name: label, type: data, label: {id: Nama}}
  - {name: access, type: heading, label: {id: Akses}}
  - {name: pin, type: password, label: {id: PIN}}
  - {name: opens, type: time, label: {id: Buka}}
  - {name: note, type: richtext, label: {id: Catatan}}
  - {name: phone, type: phone, label: {id: Telepon}}
permissions:
  - {role: owner, read: true, write: true, create: true, delete: true}
`

func TestChangedFlowPasswordAndMessageFieldTypes(t *testing.T) {
	e, a := approvalSetupFiles(t, map[string]string{
		"crm/models/kiosk.rk": kioskModel,
		"crm/messages/kiosk_info.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/message.json
name: kiosk_info
model: kiosk
channel: whatsapp
body: '{record.label} buka {record.opens}. {record.note}'
`,
		"crm/flows/kiosk_changed.rk": flowHead + `name: kiosk_changed
on: kiosk.changed
fields: [pin, opens]
steps:
  - {find: kiosk, where: "name == event.name", as: k}
  - notify: owner
    channel: in_app
    template: "{event.changed.join(',')}|{before.pin}|{event.pin}|{event.record.pin}|{event.before.pin}|{k.pin}"
  - {notify: phone, message: kiosk_info}
  - {notify: k.pin, channel: whatsapp, template: "pin"}
`}, "")
	ctx := context.Background()
	res, err := e.Create(ctx, a, "kiosk", map[string]any{"label": "Kios Senja", "pin": "123456", "opens": "8:30",
		"note": "<p>Bawa <strong>KTP</strong>.</p><ul><li>Parkir &amp; antre</li></ul>", "phone": "+62 812-3456-7890"})
	if err != nil {
		t.Fatal(err)
	}
	name := str(res.Record["name"])
	if _, err := e.Update(ctx, a, "kiosk", name, map[string]any{"pin": "654321"}); err != nil {
		t.Fatal(err)
	}
	in := notifyAudits(t, e, a, "notify.in_app")
	if len(in) != 1 || in[0].Summary != "pin|||||" {
		t.Fatalf("a password change: %+v", in)
	}
	wa := notifyAudits(t, e, a, "notify.whatsapp")
	byTo := map[string]any{}
	for _, x := range wa {
		d := auditData(t, x)
		byTo[str(d["to"])] = d
		if strings.Contains(x.Summary, "$2") || strings.Contains(str(d["recipients"]), "$2") {
			t.Fatalf("a password hash reached a message: %+v", d)
		}
	}
	msg := meta.AsMap(byTo["phone"])
	if want := "Kios Senja buka 08:30. Bawa KTP.\n- Parkir & antre"; str(msg["text"]) != want {
		t.Fatalf("message text %q want %q", msg["text"], want)
	}
	if got := meta.AsList(meta.AsMap(byTo["k.pin"])["recipients"]); len(got) != 0 {
		t.Fatalf("a password resolved to recipients: %v", got)
	}
	// a change of an unwatched field fires nothing; a change of the time fires with its name only
	if _, err := e.Update(ctx, a, "kiosk", name, map[string]any{"label": "Kios Fajar", "pin": ""}); err != nil {
		t.Fatal(err)
	}
	if got := notifyAudits(t, e, a, "notify.in_app"); len(got) != 1 {
		t.Fatalf("keeping the PIN (\"\") fired the flow: %+v", got)
	}
	if _, err := e.Update(ctx, a, "kiosk", name, map[string]any{"opens": "09:00"}); err != nil {
		t.Fatal(err)
	}
	got := notifyAudits(t, e, a, "notify.in_app")
	if len(got) != 2 || !reflect.DeepEqual([]string{got[0].Summary, got[1].Summary}, []string{"opens|||||", "pin|||||"}) &&
		!reflect.DeepEqual([]string{got[0].Summary, got[1].Summary}, []string{"pin|||||", "opens|||||"}) {
		t.Fatalf("audits %+v", got)
	}
}

// A preview's made-up record has no password or heading value, a clock time and a richtext sample shown as text.
func TestMessagePreviewFieldTypes(t *testing.T) {
	e, a := approvalSetupFiles(t, map[string]string{
		"crm/models/kiosk.rk": kioskModel,
		"crm/messages/kiosk_info.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/message.json
name: kiosk_info
model: kiosk
channel: whatsapp
body: '{record.label} buka {record.opens}. {record.note}'
`}, "")
	p, err := e.PreviewMessage(context.Background(), a, "kiosk_info", MessagePreviewInput{})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Sample || p.Body != "Contoh nama buka 09:00. Contoh catatan" {
		t.Fatalf("%+v", p)
	}
	rec := sampleRecord(e.Reg().Model("kiosk"), "2026-12-10")
	if _, ok := rec["pin"]; ok {
		t.Fatalf("sample has a password: %v", rec)
	}
	if _, ok := rec["access"]; ok {
		t.Fatalf("sample has a heading value: %v", rec)
	}
}
