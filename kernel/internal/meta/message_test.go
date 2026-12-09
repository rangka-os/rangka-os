package meta

import (
	"reflect"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Contract 0116: a valid site with messages, an overlay and both new triggers has no problems; the registry resolves
// messages, applies the company's words and gives a date flow its default schedule.
func TestMessagesValid(t *testing.T) {
	reg, rep := ValidateOpts(Options{AppsDir: "../../testdata/messages/apps", SiteDir: "../../testdata/messages/site"}, nil, schema.Embedded())
	if items := rep.All(); len(items) != 0 {
		t.Fatalf("problems: %+v", items)
	}
	won := reg.Message("deal_won")
	if won == nil || won.App != "pipeline" || won.Model != "deal" || won.Channel != "email" || won.Attach != "deal_quote" {
		t.Fatalf("deal_won: %+v", won)
	}
	subject, body, over := reg.MessageTexts(won)
	if !over || subject.Text() != "Peluang {record.deal_name} menang" || !strings.HasPrefix(body.Text(), "Selamat!") {
		t.Errorf("texts: %q %q %v", subject.Text(), body.Text(), over)
	}
	if p := MessagePath(won); p != "custom/message.deal_won.rk" {
		t.Errorf("path %q", p)
	}
	note := reg.Message("site_note")
	if note == nil || note.App != "" || MessagePath(note) != "messages/site_note.rk" {
		t.Fatalf("site_note: %+v", note)
	}
	if _, _, over := reg.MessageTexts(note); over {
		t.Error("site_note has no overlay")
	}
	var names []string
	for _, m := range reg.MessageList() {
		names = append(names, m.Name)
	}
	if !reflect.DeepEqual(names, []string{"deal_closing", "deal_won", "site_note"}) {
		t.Errorf("list %v", names)
	}
	for _, k := range []string{"modules/pipeline/messages/deal_won.rk", "messages/site_note.rk", "custom/message.deal_won.rk"} {
		if reg.Docs[k] == nil {
			t.Errorf("no doc %s", k)
		}
	}
	soon := reg.Flows["deal_closing_soon"]
	if !soon.IsDateFlow(reg) || soon.DateField != "close_date" || soon.OffsetDays != -3 || soon.Cron(reg) != "0 8 * * *" {
		t.Errorf("date flow: %+v", soon)
	}
	soon.Schedule = ""
	if soon.Cron(reg) != DefaultDateSchedule {
		t.Errorf("default schedule %q", soon.Cron(reg))
	}
	ch := reg.Flows["deal_stage_changed"]
	if m, ev := ch.Trigger(reg); m != "deal" || ev != "changed" || !reflect.DeepEqual(ch.Fields, []string{"stage", "value"}) || ch.IsDateFlow(reg) || ch.Cron(reg) != "" {
		t.Errorf("changed flow: %s %s %+v", m, ev, ch)
	}
}

func TestBrokenMessagesMatchPython(t *testing.T) {
	golden(t, "testdata/broken-messages.expected.txt", Options{AppsDir: "testdata/broken-messages/apps", SiteDir: "testdata/broken-messages/site"})
}

// Every contract 0116 code is in the broken fixture.
func TestBrokenMessagesCodes(t *testing.T) {
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/broken-messages/apps", SiteDir: "../../testdata/broken-messages/site"}, nil, schema.Embedded())
	got := map[string]bool{}
	for _, it := range rep.All() {
		got[it.Code] = true
	}
	for _, c := range []string{"trigger_key_misplaced", "date_field_missing", "trigger_field_unknown", "trigger_field_kind", "duplicate_message",
		"message_shadowed", "unknown_message", "message_unknown_field", "message_unknown_name", "message_too_long", "message_attach_channel",
		"message_print_model", "unknown_print", "message_and_template", "message_channel_mismatch", "message_model_mismatch", "name_mismatch",
		"unknown_model", "schema", "cel_syntax", "unknown_method"} {
		if !got[c] {
			t.Errorf("no %s", c)
		}
	}
}

// The site message named like a unit's is not loaded: the unit's keeps the name.
func TestMessageShadowedKeepsUnit(t *testing.T) {
	reg, _ := ValidateOpts(Options{AppsDir: "../../testdata/broken-messages/apps", SiteDir: "../../testdata/broken-messages/site"}, nil, schema.Embedded())
	if m := reg.Messages["hello"]; m == nil || m.App != "contacts" {
		t.Fatalf("hello: %+v", m)
	}
}

func TestMessageRefs(t *testing.T) {
	cases := map[string][]MessageRef{
		"record.name":                            {{"field", "name"}},
		"record . value * 2":                     {{"field", "value"}},
		"record":                                 nil,
		"org.name + ' ' + tax.ppn_rate":          nil,
		"'record.x and y' + \"z.w\"":             nil,
		"size(record.lines) > 1e5 ? 'a' : 'b'":   {{"field", "lines"}},
		"record.lines.map(l, l.qty).size()":      {{"field", "lines"}},
		"user.email + customer":                  {{"name", "user"}, {"name", "customer"}},
		"true && null == record.x || 1 in [1,2]": {{"field", "x"}},
		"today()":                                nil,
	}
	for expr, want := range cases {
		if got := MessageRefs(expr); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v want %v", expr, got, want)
		}
	}
}
