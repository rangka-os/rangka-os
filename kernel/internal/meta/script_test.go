package meta

import (
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

func TestBrokenScriptsMatchPython(t *testing.T) {
	golden(t, "testdata/broken-scripts.expected.txt", Options{AppsDir: "testdata/broken-scripts/apps", SiteDir: "testdata/broken-scripts/site"})
}

// Every contract 0108 validator code is in the broken fixture.
func TestBrokenScriptsCodes(t *testing.T) {
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/broken-scripts/apps", SiteDir: "../../testdata/broken-scripts/site"}, nil, schema.Embedded())
	got := map[string]bool{}
	for _, it := range rep.All() {
		got[it.Code] = true
	}
	for _, c := range []string{"schema", "name_mismatch", "script_name", "script_on", "script_model", "script_run_as", "script_limits",
		"script_schedule", "script_source", "script_handler", "script_call", "script_grant", "script_field", "script_button"} {
		if !got[c] {
			t.Errorf("no %s", c)
		}
	}
	for _, it := range rep.All() {
		if strings.Contains(it.File, "cek_kota") && strings.Contains(it.File, "contacts") || strings.Contains(it.File, "rekap") || strings.Contains(it.File, "kota_awal") {
			t.Errorf("a valid script is reported: %+v", it)
		}
	}
}

// The registry runs only well-formed scripts of installed units; the first of a name wins; versions hash both files.
func TestScriptsRegistry(t *testing.T) {
	reg, _ := ValidateOpts(Options{AppsDir: "../../testdata/broken-scripts/apps", SiteDir: "../../testdata/broken-scripts/site"}, nil, schema.Embedded())
	s := reg.Script("cek_kota")
	if s == nil || s.Unit != "contacts" || s.Model != "customer" || !s.Shared() || !s.RunsOnServer() || !s.HasSource || len(s.Version) != 64 {
		t.Fatalf("cek_kota = %+v", s)
	}
	if reg.Script("salah_nama") != nil || reg.Script("bentuk_salah") != nil {
		t.Error("a script whose name or on: is broken runs")
	}
	r := reg.Script("rekap")
	if r == nil || r.Unit != SiteUnit || r.Limit().CPUMs != 1500 || r.Limit().MemoryMB != 32 || r.Limit().Calls != 200 {
		t.Fatalf("rekap = %+v, limit %+v", r, r.Limit())
	}
	if got := reg.ScriptCallRoles("rekap"); strings.Join(got, ",") != "kasir_hantu,sales_manager" {
		t.Errorf("call roles = %v", got)
	}
	if got := reg.ScriptsOn("customer", ScriptValidate); len(got) == 0 || got[0].Name != "batas_tinggi" {
		t.Errorf("ScriptsOn = %v", got)
	}
	if !reg.RoleInherits("kepala_cabang", "head_office") || reg.RoleInherits("sales_rep", "head_office") {
		t.Error("RoleInherits")
	}
	if l := (&Script{On: ScriptValidate, CPUMs: 900}).Limit(); l.CPUMs != 200 {
		t.Errorf("a manifest raised the limit: %+v", l)
	}
}

// Form events (contract 0108, #365): they run in the form only, with the form's limit, and the form lists them
// beside a runs: [form, server] validate.
func TestFormScriptsRegistry(t *testing.T) {
	reg, _ := ValidateOpts(Options{AppsDir: "../../testdata/broken-scripts/apps", SiteDir: "../../testdata/broken-scripts/site"}, nil, schema.Embedded())
	s := reg.Script("kota_awal")
	if s == nil || !s.IsForm() || !s.RunsInForm() || s.RunsOnServer() || strings.Join(s.Runs, ",") != "form" {
		t.Fatalf("kota_awal = %+v", s)
	}
	if l := s.Limit(); l != ScriptFormLimit {
		t.Errorf("form event limit %+v", l)
	}
	ch := reg.Script("kota_ubah")
	if ch == nil || strings.Join(ch.Fields, ",") != "city,tidak_ada" {
		t.Fatalf("kota_ubah = %+v", ch)
	}
	b := reg.Script("tombol_ganda")
	if b == nil || b.Button == nil || b.Button.Call != "cek_kota" || b.Button.Action != "hapus_semua" || b.Button.Label.Text() != "Cek" {
		t.Fatalf("tombol_ganda = %+v", b)
	}
	var names []string
	for _, x := range reg.FormScripts("customer") {
		names = append(names, x.Name)
	}
	// cek_kota (validate, runs: [form, server]) and the form events; batas_tinggi (server only) is not in the form
	for _, want := range []string{"cek_kota", "kota_awal", "kota_ubah"} {
		if !strings.Contains(strings.Join(names, ","), want) {
			t.Errorf("FormScripts(customer) = %v, want %s", names, want)
		}
	}
	if strings.Contains(strings.Join(names, ","), "batas_tinggi") {
		t.Errorf("a server-only script is in the form: %v", names)
	}
	if l := (&Script{On: ScriptValidate, CPUMs: 150}).FormLimit(); l.CPUMs != 100 || l.Calls != 20 {
		t.Errorf("FormLimit %+v", l)
	}
	if l := (&Script{On: ScriptValidate, CPUMs: 40}).FormLimit(); l.CPUMs != 40 {
		t.Errorf("FormLimit lowered %+v", l)
	}
	if got := reg.ScriptsOn("customer", ScriptValidate); len(got) == 0 {
		t.Error("ScriptsOn")
	}
}

func TestCronOK(t *testing.T) {
	for spec, want := range map[string]bool{"0 2 * * *": true, "*/15 8-17 * * 1-5": true, "@daily": true, "0 0 1,15 * *": true,
		"61 * * * *": false, "0 2 * *": false, "a b c d e": false, "0 0 * * 8": false, "*/0 * * * *": false, "5-1 * * * *": false} {
		if CronOK(spec) != want {
			t.Errorf("CronOK(%q) = %v", spec, !want)
		}
	}
}

func TestJSLex(t *testing.T) {
	ok := []string{
		"function validate(doc) { return doc.a / 2 / 3; }",
		"const re = /[/]+/g; const t = `a ${ {x: 1}.x } b ${`n${1}`}`;",
		"// comment\n/* block */ function f() { return /x/.test('y') ? \"a\\\"b\" : 'c'; }",
		"x = a\n/ b / c",
		"o = { import: 1, export: 2 }; o.import; import('x');",
	}
	for _, s := range ok {
		if _, err := jsLex(s); err != nil {
			t.Errorf("jsLex(%q) = %+v", s, err)
		} else if toks, _ := jsLex(s); jsStatic(toks) != nil {
			t.Errorf("jsStatic(%q) refused", s)
		}
	}
	bad := map[string]string{
		"'abc":                 "unterminated string",
		"a = `x ${y`":          "unterminated template literal",
		"/* x":                 "unterminated comment",
		"x = /abc":             "unterminated regular expression",
		"f(]":                  `"]" does not close "(" opened at line 1`,
		"{":                    `"{" is never closed`,
		")":                    `unexpected ")"`,
		"\"a\nb\"":             "unterminated string",
		"function f() {\n  `a": "unterminated template literal",
	}
	for s, want := range bad {
		if _, err := jsLex(s); err == nil || err.msg != want {
			t.Errorf("jsLex(%q) = %+v, want %q", s, err, want)
		}
	}
	toks, _ := jsLex("export function validate() {}")
	if e := jsStatic(toks); e == nil || e.line != 1 || e.col != 1 {
		t.Errorf("export not refused: %+v", e)
	}
	toks, _ = jsLex("function a() { function validate() {} }\nasync function before_save() {}\nfunction* api() {}\nfunction schedule (x) {}")
	for name, want := range map[string]bool{"validate": false, "before_save": false, "api": false, "schedule": true, "a": true} {
		if jsHandler(toks, name) != want {
			t.Errorf("jsHandler %s = %v", name, !want)
		}
	}
	toks, _ = jsLex("rk.get(); x.rk.create(); rk . find; form.set(); rk.get(); rk['update']")
	got := []string{}
	for _, c := range jsCalls(toks) {
		got = append(got, c.obj+"."+c.name)
	}
	if strings.Join(got, ",") != "rk.get,rk.find,form.set" {
		t.Errorf("jsCalls = %v", got)
	}
}
