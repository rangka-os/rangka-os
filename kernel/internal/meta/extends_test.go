package meta

import (
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

func extNames(list []*Extension) []string {
	var out []string
	for _, x := range list {
		out = append(out, x.Unit+"/"+x.Name)
	}
	return out
}

func sameList(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Contract 0156: valid extensions (modules that require or optionally require the model's module, an app's glue flow,
// the site company module, a validate script) raise no problem, parse as on: flows and model scripts, and order by
// after: and before:.
func TestExtendsValid(t *testing.T) {
	reg, rep := ValidateOpts(Options{AppsDir: "../../testdata/extends/apps", SiteDir: "../../testdata/extends/site"}, nil, schema.Embedded())
	if all := rep.All(); len(all) != 0 {
		t.Fatalf("expected no problems, got %v", all)
	}
	f := reg.Flows["pajak_faktur"]
	if f.Extends != "faktur.submitted" || f.On != "faktur.submitted" {
		t.Errorf("pajak_faktur: extends %q, on %q", f.Extends, f.On)
	}
	if m, ev := f.Trigger(reg); m != "faktur" || ev != "submitted" {
		t.Errorf("trigger %s.%s", m, ev)
	}
	if got := reg.Flows["faktur_dicatat"].Extends; got != "" {
		t.Errorf("an on: flow extends %q", got)
	}
	// akuntansi says before: [pajak], pajak after: [akuntansi], the site after: [pajak]
	if got := extNames(reg.ExtensionsOf("faktur", "submitted")); !sameList(got, []string{"akuntansi/jurnal_faktur", "pajak/pajak_faktur", "site/catat_faktur"}) {
		t.Errorf("faktur.submitted order: %v", got)
	}
	if got := reg.ExtensionFlows("faktur", "submitted"); !sameList(got, []string{"jurnal_faktur", "pajak_faktur", "catat_faktur"}) {
		t.Errorf("extension flows: %v", got)
	}
	s := reg.Script("cek_npwp")
	if s == nil || s.Extends != "faktur.validate" || s.Model != "faktur" || s.On != ScriptValidate || !s.RunsInForm() {
		t.Fatalf("cek_npwp: %+v", s)
	}
	if got := reg.ScriptsOn("faktur", ScriptValidate); len(got) != 1 || got[0] != s {
		t.Errorf("validate scripts: %v", got)
	}
	if got := reg.FormScripts("faktur"); len(got) != 1 || got[0] != s {
		t.Errorf("form scripts: %v", got)
	}
	if got := extNames(reg.ExtensionsOf("faktur", "updated")); !sameList(got, []string{"toko/sapa_faktur"}) {
		t.Errorf("faktur.updated: %v", got)
	}
	// only when installed: an extension of a unit that is not installed, or onto a model whose unit is not, never runs
	reg.Installed["loyalti"] = false
	if got := reg.ExtensionsOf("faktur", "created"); len(got) != 0 {
		t.Errorf("an uninstalled unit's extension runs: %v", extNames(got))
	}
	reg.Installed["loyalti"] = true
	if got := extNames(reg.ExtensionsOf("faktur", "created")); !sameList(got, []string{"loyalti/poin_faktur"}) {
		t.Errorf("faktur.created: %v", got)
	}
	reg.Installed["penjualan"] = false
	if got := reg.Extensions(); len(got) != 0 {
		t.Errorf("extensions of a model whose module is not installed: %v", extNames(got))
	}
}

func TestOrderExtensions(t *testing.T) {
	x := func(unit, name string, after, before []string) *Extension {
		return &Extension{Unit: unit, Name: name, After: after, Before: before}
	}
	cases := []struct {
		name         string
		list         []*Extension
		want, cyclic []string
	}{
		{"by unit then name", []*Extension{x("b", "z", nil, nil), x("a", "y", nil, nil), x("a", "x", nil, nil)}, []string{"a/x", "a/y", "b/z"}, nil},
		{"after", []*Extension{x("a", "x", []string{"b"}, nil), x("b", "y", nil, nil)}, []string{"b/y", "a/x"}, nil},
		{"before", []*Extension{x("a", "x", nil, nil), x("b", "y", nil, []string{"a"})}, []string{"b/y", "a/x"}, nil},
		{"every extension of the unit", []*Extension{x("a", "x", []string{"b"}, nil), x("b", "y", nil, nil), x("b", "z", nil, nil)}, []string{"b/y", "b/z", "a/x"}, nil},
		{"absent or own unit adds nothing", []*Extension{x("a", "x", []string{"zz", "a"}, nil), x("b", "y", nil, nil)}, []string{"a/x", "b/y"}, nil},
		{"chain", []*Extension{x("a", "x", []string{"c"}, nil), x("b", "y", nil, []string{"c"}), x("c", "z", nil, nil)}, []string{"b/y", "c/z", "a/x"}, nil},
		{"cycle", []*Extension{x("a", "x", []string{"b"}, nil), x("b", "y", []string{"a"}, nil), x("c", "z", nil, nil)}, []string{"c/z"}, []string{"a/x", "b/y"}},
	}
	for _, c := range cases {
		got, cyc := OrderExtensions(c.list)
		if !sameList(extNames(got), c.want) || !sameList(extNames(cyc), c.cyclic) {
			t.Errorf("%s: got %v cyclic %v, want %v cyclic %v", c.name, extNames(got), extNames(cyc), c.want, c.cyclic)
		}
	}
	if a, e, ok := SplitExtends("faktur.submitted"); !ok || a != "faktur" || e != "submitted" {
		t.Errorf("split: %s %s %v", a, e, ok)
	}
	for _, bad := range []string{"faktur", ".x", "x.", "a.b.c"} {
		if _, _, ok := SplitExtends(bad); ok {
			t.Errorf("split %q ok", bad)
		}
	}
}

// The broken fixture raises every extends code and Python prints the same.
func TestExtendsBroken(t *testing.T) {
	golden(t, "testdata/broken-extends.expected.txt", Options{AppsDir: "testdata/broken-extends/apps", SiteDir: "testdata/broken-extends/site"})
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/broken-extends/apps", SiteDir: "../../testdata/broken-extends/site"}, nil, schema.Embedded())
	seen := map[string]int{}
	for _, is := range rep.All() {
		seen[is.Code]++
	}
	for code, n := range map[string]int{"extends_on": 2, "extends_target": 3, "extends_event": 4, "extends_own": 1, "extends_requires": 1,
		"extends_order": 4, "extends_cycle": 2, "extends_called": 1, "schema": 2, "script_on": 1, "script_handler": 1, "trigger_key_misplaced": 1} {
		if seen[code] != n {
			t.Errorf("%s raised %d times, want %d", code, seen[code], n)
		}
	}
}
