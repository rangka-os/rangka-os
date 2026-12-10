package meta

import (
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Contract 0126 §3: what locks a field against loosening overrides.
func TestLockReason(t *testing.T) {
	fields := map[string]map[string]any{
		"plain":   {"name": "plain", "type": "data"},
		"flagged": {"name": "flagged", "type": "data", "locked": true},
		"amount":  {"name": "amount", "type": "currency"},
		"free":    {"name": "free", "type": "currency", "money": false},
		"cost":    {"name": "cost", "type": "int", "money": true},
		"qty":     {"name": "qty", "type": "float", "stock": true},
		"price":   {"name": "price", "type": "money", "currency_field": "cur"},
		"cur":     {"name": "cur", "type": "data"},
		"rate":    {"name": "rate", "type": "float"},
		"fee":     {"name": "fee", "type": "money", "currency_field": "cur", "rate_field": "fx"},
		"fx":      {"name": "fx", "type": "float"},
	}
	want := map[string]string{
		"plain": "", "free": "", "missing": "",
		"flagged": "locked: true", "amount": "a money field", "cost": "a money field", "qty": "a stock field",
		"price": "a money field", "cur": "the currency of money field fee", "rate": "the rate of money field price",
		"fx": "the rate of money field fee",
	}
	for n, w := range want {
		if got := LockReason(n, fields); got != w {
			t.Errorf("LockReason(%s) = %q, want %q", n, got, w)
		}
	}
	app := map[string]any{"required": true, "hidden": false}
	for _, c := range []struct {
		k    string
		x    any
		want bool
	}{{"required", false, true}, {"required", true, false}, {"hidden", false, false}, {"read_only", false, false},
		{"default", "1", true}, {"label", map[string]any{"id": "X"}, false}, {"in_list", false, false}, {"help", nil, false}} {
		if got := OverrideLoosens(c.k, c.x, app); got != c.want {
			t.Errorf("OverrideLoosens(%s, %v) = %v, want %v", c.k, c.x, got, c.want)
		}
	}
}

// The valid fixture's overrides are what the kernel and the meta endpoint see (contract 0126 §2).
func TestOverridesMerged(t *testing.T) {
	reg, rep := ValidateOpts(Options{AppsDir: "../../testdata/field-types/apps", SiteDir: "../../testdata/field-types/site"}, nil, schema.Embedded())
	if all := rep.All(); len(all) != 0 {
		t.Fatalf("expected no problems, got %v", all)
	}
	m := reg.Models["pesanan"]
	if m == nil || m.Overlay != "custom/pesanan.rk" {
		t.Fatalf("pesanan not merged: %+v", m)
	}
	f := func(n string) *Field {
		x := m.Field(n)
		if x == nil {
			t.Fatalf("no field %s", n)
		}
		return x
	}
	if p := f("pembeli"); p.Required || p.Label["id"] != "Nama pembeli" || asMap(p.Raw["help"])["id"] != "Boleh kosong untuk pembeli umum" {
		t.Errorf("pembeli: %+v", p.Raw)
	}
	if c := f("catatan"); c.ReadOnly || c.Default != "'-'" || c.Raw["in_list"] != true {
		t.Errorf("catatan: %+v", c.Raw)
	}
	if s := f("status_kirim"); s.Raw["hidden"] != false || s.Label["id"] != "Status pengiriman" {
		t.Errorf("status_kirim: %+v", s.Raw)
	}
	if k := f("kode_promo"); !k.Required || !k.ReadOnly || k.Raw["hidden"] != true || k.Raw["locked"] != true {
		t.Errorf("kode_promo: %+v", k.Raw)
	}
	if tot := f("total"); !tot.Required || tot.Label["id"] != "Total belanja" {
		t.Errorf("total: %+v", tot.Raw)
	}
	// the IDR twin follows the money field's new word (contract 0013), as with labels
	if tw := f("total_idr"); tw.Label["id"] != "Total belanja (IDR)" || tw.Raw["in_list"] != true || !tw.ReadOnly {
		t.Errorf("total_idr: %+v", tw.Raw)
	}
	if h := m.Raw["fields"].([]any)[0].(map[string]any); h["name"] != "h_info" || h["hidden"] != true || asMap(h["label"])["id"] != "Info pesanan" {
		t.Errorf("h_info: %v", h)
	}
	// the app's file is never changed
	for _, x := range asList(asMap(m.Doc.Data)["fields"]) {
		if fm := asMap(x); fm["name"] == "pembeli" && fm["required"] != true {
			t.Errorf("the app's file changed: %v", fm)
		}
	}
}

// A site loaded despite its errors still never loosens a locked field nor gives a computed field a default.
func TestOverridesNeverLoosenAtRuntime(t *testing.T) {
	fields := []any{
		map[string]any{"name": "amount", "type": "currency", "required": true},
		map[string]any{"name": "code", "type": "data", "locked": true, "read_only": true, "hidden": true},
		map[string]any{"name": "total", "type": "int", "compute": "1 + 1"},
		map[string]any{"name": "note", "type": "data", "label": map[string]any{"id": "Catatan"}},
	}
	overrides := map[string]any{
		"amount": map[string]any{"required": false, "default": "5", "help": map[string]any{"id": "Bantuan"}},
		"code":   map[string]any{"read_only": false, "hidden": false, "required": true},
		"total":  map[string]any{"default": "3", "in_list": true},
		"note":   map[string]any{"label": map[string]any{"id": "Lain"}, "unknown": true},
	}
	labels := applyOverrides(fields, overrides, map[string]any{"note": map[string]any{"id": "Catatan perusahaan"}})
	amount, code, total, note := fields[0].(map[string]any), fields[1].(map[string]any), fields[2].(map[string]any), fields[3].(map[string]any)
	if amount["required"] != true || amount["default"] != nil || asMap(amount["help"])["id"] != "Bantuan" {
		t.Errorf("amount: %v", amount)
	}
	if code["read_only"] != true || code["hidden"] != true || code["required"] != true {
		t.Errorf("code: %v", code)
	}
	if total["default"] != nil || total["in_list"] != true {
		t.Errorf("total: %v", total)
	}
	if asMap(note["label"])["id"] != "Catatan" || note["unknown"] != nil || asMap(labels["note"])["id"] != "Catatan perusahaan" {
		t.Errorf("note: %v, labels %v", note, labels)
	}
}

// The broken fixture carries every validator code of contract 0126 §4.
func TestFieldOverridesBroken(t *testing.T) {
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/broken-apps", SiteDir: "../../testdata/broken-site", ConnectorsDir: "../../testdata/broken-connectors"}, nil, schema.Embedded())
	got := map[string]bool{}
	for _, it := range rep.All() {
		if strings.HasSuffix(it.File, "crm/models/field_overrides.rk") {
			t.Errorf("the app model has a problem: %v", it)
		}
		if strings.Contains(it.File, "custom/field_overrides.rk") {
			got[it.Code+" "+it.Where] = true
		}
	}
	for _, want := range []string{"unknown_field overrides/ghost", "field_locked overrides/amount/required", "field_locked overrides/amount/default",
		"field_locked overrides/code/required", "field_locked overrides/code/read_only", "field_locked overrides/code/hidden",
		"override_conflict overrides/note/label", "unknown_field overrides/note/default", "override_key overrides/total/default",
		"heading_key overrides/h_top/required", "password_key overrides/pin/default", "password_key overrides/pin/in_list",
		"on_delete_required overrides/customer/required", "field_locked overrides/cur/default", "field_locked overrides/rate/default",
		"field_locked overrides/price_idr/read_only",
		// contract 0128 x 0126
		"personal_type overrides/visits/personal", "personal_required overrides/phone_no/personal",
		"personal_required overrides/mobile/required", "schema overrides/nick/personal"} {
		if !got[want] {
			t.Errorf("broken-site/custom/field_overrides.rk raises no %s", want)
		}
	}
	for _, clean := range []string{"overrides/code/label", "overrides/code/in_list", "overrides/h_top/label", "overrides/price_idr/label", "overrides/title/required", "overrides/title/help",
		"overrides/email_addr/personal", "overrides/email_addr/required"} {
		for k := range got {
			if strings.HasSuffix(k, " "+clean) {
				t.Errorf("%s is refused: %s", clean, k)
			}
		}
	}
	if len(got) != 20 {
		t.Errorf("got %d problems, want 20: %v", len(got), got)
	}
}

// Contract 0128 x 0126: an overlay may mark a field personal, never unmark one, and only on a type an erasure clears.
func TestOverridePersonalOnlyTurnsOn(t *testing.T) {
	fields := []any{
		map[string]any{"name": "phone", "type": "phone"},
		map[string]any{"name": "nick", "type": "data", "personal": true},
		map[string]any{"name": "visits", "type": "int"},
	}
	applyOverrides(fields, map[string]any{
		"phone":  map[string]any{"personal": true},
		"nick":   map[string]any{"personal": false},
		"visits": map[string]any{"personal": true},
	}, nil)
	got := map[string]any{}
	for _, f := range fields {
		fm := f.(map[string]any)
		got[fm["name"].(string)] = fm["personal"]
	}
	if got["phone"] != true || got["nick"] != true || got["visits"] != nil {
		t.Fatalf("personal after the overrides: %v", got)
	}
}
