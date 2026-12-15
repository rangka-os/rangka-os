package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// scaffoldProject copies testdata/modules-apps (apps, modules, site) into a temp dir.
func scaffoldProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := exec.Command("cp", "-r", "../../testdata/modules-apps/.", dir).Run(); err != nil {
		t.Fatal(err)
	}
	return dir
}

func runNew(t *testing.T, dir string, args ...string) (int, string) {
	t.Helper()
	var buf bytes.Buffer
	cmdOut = &buf
	defer func() { cmdOut = nil }()
	full := append(append([]string{}, args...), "--apps", filepath.Join(dir, "apps"), "--site", filepath.Join(dir, "site"))
	code := cmdNew(full)
	return code, buf.String()
}

// scaffoldAll runs every generator of contract 0149 with each of its shapes: a module that requires another, models in
// the module and in the site, flows on every event they offer and on a schedule, pivot and query reports.
var scaffoldAll = [][]string{
	{"module", "servis", "--requires", "contacts", "--title", "Servis pelanggan", "--category", "operations"},
	{"model", "tiket", "--module", "servis", "--submittable", "--label", "Tiket servis"},
	{"model", "kunjungan_teknisi", "--module", "servis"},
	{"model", "x_kunjungan"},
	{"flow", "tiket_baru", "--module", "servis", "--on", "tiket.created"},
	{"flow", "tiket_diubah", "--module", "servis", "--on", "tiket.updated"},
	{"flow", "tiket_berubah", "--module", "servis", "--on", "tiket.changed"},
	{"flow", "tiket_dikirim", "--module", "servis", "--on", "tiket.submitted"},
	{"flow", "tiket_batal", "--module", "servis", "--on", "tiket.cancelled"},
	{"flow", "tiket_dihapus", "--module", "servis", "--on", "tiket.deleted"},
	{"flow", "tiket_jatuh_tempo", "--module", "servis", "--on", "tiket.date"},
	{"flow", "kunjungan_pagi", "--module", "servis", "--schedule", "0 8 * * 1-5", "--model", "kunjungan_teknisi"},
	{"flow", "x_pengingat", "--schedule", "0 7 * * *"},
	{"flow", "x_kunjungan_baru", "--on", "x_kunjungan.created"},
	{"flow", "x_peluang_berubah", "--on", "deal.updated"},
	{"report", "tiket_bulanan", "--module", "servis", "--model", "tiket"},
	{"report", "tiket_daftar", "--module", "servis", "--model", "tiket", "--type", "query"},
	{"report", "kunjungan_daftar", "--module", "servis", "--model", "kunjungan_teknisi", "--type", "query"},
	{"report", "x_kunjungan_bulanan", "--model", "x_kunjungan"},
	{"report", "x_pelanggan", "--model", "customer"},
	{"report", "x_pelanggan_daftar", "--model", "customer", "--type", "query"},
}

// installServis adds the new module to the site's config.rk and its plan, so every check runs on it.
func installServis(t *testing.T, dir string) {
	t.Helper()
	edit := func(rel, old, new string) {
		p := filepath.Join(dir, rel)
		b, err := os.ReadFile(p)
		if err != nil || !strings.Contains(string(b), old) {
			t.Fatalf("%s: %q not found (%v)", rel, old, err)
		}
		os.WriteFile(p, []byte(strings.Replace(string(b), old, new, 1)), 0o644)
	}
	edit("site/config.rk", "apps: [crm]\n", "apps: [crm]\nmodules: {servis: ^0.1}\n")
	edit("site/features.rk", "    apps: [crm]\n", "    apps: [crm]\n    modules: [servis]\n")
}

// TestNewGeneratesValidFiles (contract 0149, acceptance of rangka-os#400): every generated file validates with 0 errors
// and 0 warnings, each one as it is written and the whole project once the module is installed, and the Python
// validator prints the same report as the Go one.
func TestNewGeneratesValidFiles(t *testing.T) {
	dir := scaffoldProject(t)
	for _, args := range scaffoldAll {
		code, out := runNew(t, dir, args...)
		if code != 0 || !strings.Contains(out, "checked: 0 error(s), 0 warning(s)") {
			t.Fatalf("rangka new %s: exit %d\n%s", strings.Join(args, " "), code, out)
		}
	}
	installServis(t, dir)
	apps, site := filepath.Join(dir, "apps"), filepath.Join(dir, "site")
	reg, rep := meta.ValidateOpts(meta.Options{AppsDir: apps, SiteDir: site}, nil, schema.Embedded())
	var buf bytes.Buffer
	if rep.Print(&buf); len(rep.All()) != 0 {
		t.Fatalf("the project with every scaffold has issues:\n%s", buf.String())
	}
	if !reg.IsInstalled("servis") || reg.Model("tiket") == nil || reg.Model("x_kunjungan") == nil || reg.Reports["tiket_daftar"] == nil {
		t.Fatalf("the scaffolds are not all loaded: installed %v", reg.Installed)
	}
	for _, f := range []string{"modules/servis/module.rk", "modules/servis/models/tiket.rk", "site/flows/x_pengingat.rk", "site/reports/x_pelanggan.rk"} {
		b, _ := os.ReadFile(filepath.Join(dir, f))
		if !strings.Contains(string(b), "# yaml-language-server: $schema=") || strings.Count(string(b), "\n#") < 2 {
			t.Errorf("%s has no schema line or comments:\n%s", f, b)
		}
	}

	// the Python validator agrees byte for byte (as make compare-python)
	py := os.Getenv("RANGKA_PYTHON")
	if py == "" {
		py = "python3"
	}
	tools, _ := filepath.Abs("../../../tools")
	if err := exec.Command(py, "-c", "import sys; sys.path.insert(0, sys.argv[1]); import rangka_validate", tools).Run(); err != nil {
		t.Skipf("python validator not importable: %v", err)
	}
	pyOut, err := exec.Command(py, filepath.Join(tools, "rangka_validate.py"), apps, "--site", site).Output()
	if err != nil {
		t.Fatalf("python validator: %v\n%s", err, pyOut)
	}
	if got := buf.String(); string(pyOut) != got {
		t.Fatalf("python and go differ:\npython:\n%s\ngo:\n%s", pyOut, got)
	}
}

// TestNewRefuses: nothing is overwritten (exit 1), and wrong names, kinds, flags and targets are usage errors (exit 2).
func TestNewRefuses(t *testing.T) {
	dir := scaffoldProject(t)
	if code, out := runNew(t, dir, "model", "x_kunjungan"); code != 0 {
		t.Fatalf("first model: %d %s", code, out)
	}
	p := filepath.Join(dir, "site", "models", "x_kunjungan.rk")
	os.WriteFile(p, []byte("# mine\n"), 0o644)
	// the model exists now as a file: a flow file of the same name is fine, but the same path is refused
	if code, _ := runNew(t, dir, "flow", "x_satu", "--schedule", "0 7 * * *"); code != 0 {
		t.Fatalf("flow: %d", code)
	}
	if code, _ := runNew(t, dir, "flow", "x_satu", "--schedule", "0 7 * * *"); code != 1 {
		t.Fatalf("an existing flow file: exit %d, want 1", code)
	}
	if b, _ := os.ReadFile(p); string(b) != "# mine\n" {
		t.Fatalf("overwritten: %q", b)
	}
	if code, _ := runNew(t, dir, "module", "servis"); code != 0 {
		t.Fatal("module")
	}
	os.WriteFile(filepath.Join(dir, "modules", "servis", "module.rk"), []byte("# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/module.json\nname: servis\nversion: 0.1.0\ntitle: {id: Mine}\n"), 0o644)
	if code, _ := runNew(t, dir, "module", "servis"); code != 2 {
		t.Fatalf("an existing unit: exit %d, want 2", code)
	}
	for _, c := range [][]string{
		{"widget", "x"},        // unknown kind
		{"model"},              // no name
		{"model", "kunjungan"}, // a site model without x_
		{"model", "x_baru", "--module", "servis"},   // x_ in a module
		{"model", "Tiket", "--module", "servis"},    // not snake_case
		{"model", "customer", "--module", "servis"}, // a model of another unit
		{"model", "baru", "--module", "crm"},        // an app
		{"model", "baru", "--module", "tidak_ada"},  // no such module
		{"module", "site"},                          // the company module's name
		{"module", "con"},                           // a Windows device name
		{"module", "baru", "--requires", "crm"},     // an app is not required
		{"model", "x_baru", "--on", "deal.created"}, // a flag of another kind
		{"flow", "x_a"},                             // neither --on nor --schedule
		{"flow", "x_a", "--on", "deal.created", "--schedule", "0 7 * * *"},
		{"flow", "x_a", "--on", "deal.transitioned"},
		{"flow", "x_a", "--on", "deal.submitted"}, // deal is not a document
		{"flow", "x_a", "--on", "tidak_ada.created"},
		{"flow", "x_a", "--schedule", "every day"},
		{"report", "x_a"},                                       // no model
		{"report", "x_a", "--model", "deal", "--type", "chart"}, // unknown type
		{"model", "x_baru", "--label", "two\nlines"},
	} {
		if code, out := runNew(t, dir, c...); code != 2 {
			t.Errorf("rangka new %s: exit %d, want 2\n%s", strings.Join(c, " "), code, out)
		}
	}
	// without a site, a company file has nowhere to go
	var buf bytes.Buffer
	cmdOut = &buf
	defer func() { cmdOut = nil }()
	if code := cmdNew([]string{"model", "x_baru", "--apps", filepath.Join(dir, "apps"), "--site", ""}); code != 2 {
		t.Fatalf("no site: exit %d", code)
	}
}

// TestNewChecksTheFile: the check after writing reports the issues of the new files only, and exits 1 when they
// have errors (a file edited between generation and check, or a project that makes it invalid).
func TestNewChecksTheFile(t *testing.T) {
	dir := scaffoldProject(t)
	site := filepath.Join(dir, "site")
	bad := filepath.Join(site, "models", "x_rusak.rk")
	other := filepath.Join(site, "models", "x_lain.rk")
	os.MkdirAll(filepath.Dir(bad), 0o755)
	os.WriteFile(bad, []byte("name: x_rusak\nfields:\n  - {name: a, type: bogus}\n"), 0o644)
	os.WriteFile(other, []byte("name: x_lain\nfields:\n  - {name: b, type: bogus}\n"), 0o644)
	o := &newOpts{c: common{apps: filepath.Join(dir, "apps"), site: site}}
	var buf bytes.Buffer
	if code := o.check(&buf, "model", "x_rusak", "site", []string{bad}); code != 1 {
		t.Fatalf("exit %d\n%s", code, buf.String())
	}
	out := buf.String()
	if !strings.Contains(out, "x_rusak.rk") || strings.Contains(out, "x_lain.rk") || !strings.Contains(out, "checked: 1 error(s)") {
		t.Fatalf("the check reports other files or misses the new one:\n%s", out)
	}
}
