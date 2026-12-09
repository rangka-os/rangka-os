package changeset

import "testing"

// Contract 0116 §8: the company's words for a message are low risk unless they read more of the record; a company
// message is medium; a unit's message file is an app file.
func TestAssessMessages(t *testing.T) {
	unit := map[string]any{"name": "deal_won", "model": "deal", "channel": "email", "subject": "Peluang {record.deal_name}",
		"body": map[string]any{"id": "Nilai {record.value}"}}
	files := map[string]map[string]any{
		"custom/message.deal_note.rk":           {"message": "deal_note", "body": "Hai {record.customer}"},
		"modules/pipeline/messages/deal_won.rk": unit,
		"messages/site_note.rk":                 {"name": "site_note", "model": "customer", "channel": "push", "body": "x"},
	}
	installed := map[string]map[string]any{"deal_won": unit, "deal_note": {"name": "deal_note", "model": "deal", "body": "Halo"}}
	before := func(p string) (map[string]any, bool) { m, ok := files[p]; return m, ok }
	with := func(p string, m map[string]any) func(string) (map[string]any, bool) {
		return func(q string) (map[string]any, bool) {
			if q == p {
				return m, true
			}
			return before(q)
		}
	}
	env := Env{Message: func(n string) map[string]any { return installed[n] }}
	cases := []struct {
		name  string
		ops   []Op
		after func(string) (map[string]any, bool)
		risk  string
		layer int
	}{
		{"overlay with words only", []Op{{Op: "create", Path: "custom/message.deal_won.rk"}},
			with("custom/message.deal_won.rk", map[string]any{"message": "deal_won", "body": "Selamat, {record.deal_name} senilai {record.value}!"}), "low", 4},
		{"overlay reads a new field", []Op{{Op: "create", Path: "custom/message.deal_won.rk"}},
			with("custom/message.deal_won.rk", map[string]any{"message": "deal_won", "body": "Kontak {record.contact_person}"}), "medium", 4},
		{"overlay keeps a field its current words read", []Op{{Op: "patch", Path: "custom/message.deal_note.rk"}},
			with("custom/message.deal_note.rk", map[string]any{"message": "deal_note", "body": map[string]any{"id": "Halo {record.customer}!"}}), "low", 4},
		{"site message", []Op{{Op: "patch", Path: "messages/site_note.rk"}},
			with("messages/site_note.rk", map[string]any{"name": "site_note", "model": "customer", "channel": "push", "body": "y"}), "medium", 4},
		{"unit message file", []Op{{Op: "patch", Path: "modules/pipeline/messages/deal_won.rk"}},
			with("modules/pipeline/messages/deal_won.rk", unit), "high", 5},
	}
	for _, c := range cases {
		a := AssessWith(c.ops, before, c.after, env)
		if a.Risk != c.risk || len(a.Layers) != 1 || a.Layers[0] != c.layer {
			t.Errorf("%s: risk %s layers %v (%v), want %s %d", c.name, a.Risk, a.Layers, a.Reasons, c.risk, c.layer)
		}
	}
	if !isMessageOverlay("custom/message.deal_won.rk") || isMessageOverlay("custom/message.rk") || isMessageOverlay("custom/deal.rk") || isAppOverlay("custom/message.deal_won.rk") {
		t.Error("message overlay paths")
	}
}
