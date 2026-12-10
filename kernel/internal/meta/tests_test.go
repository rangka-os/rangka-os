package meta

import (
	"reflect"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Contract 0137: the valid site's test files have no problems; the registry keeps every unit's tests and the site's,
// with display paths, and never puts them in Docs (the running kernel does not read them).
func TestAppTestsValid(t *testing.T) {
	reg, rep := ValidateOpts(Options{AppsDir: "../../testdata/app-tests/apps", SiteDir: "../../testdata/app-tests/site"}, nil, schema.Embedded())
	if items := rep.All(); len(items) != 0 {
		t.Fatalf("problems: %+v", items)
	}
	var files []string
	for _, x := range reg.Tests {
		files = append(files, x.File)
		if reg.Docs[x.File] != nil {
			t.Errorf("%s is in Docs", x.File)
		}
	}
	want := []string{"modules/buku/tests/notifikasi.rk", "modules/buku/tests/posting_faktur.rk", "modules/gaji/tests/slip.rk",
		"modules/jual/tests/biaya.rk", "modules/jual/tests/penawaran.rk", "tests/izin.rk"}
	if !reflect.DeepEqual(files, want) {
		t.Fatalf("tests %v, want %v", files, want)
	}
	for _, x := range reg.Tests {
		if x.File == "tests/izin.rk" && (x.App != "" || x.Label() != "Izin per peran") {
			t.Errorf("site test: %+v", x)
		}
		if x.File == "modules/gaji/tests/slip.rk" && (x.App != "gaji" || reg.IsInstalled("gaji")) {
			t.Errorf("gaji test: app %q installed %v", x.App, reg.IsInstalled("gaji"))
		}
	}
}

func TestBrokenAppTestsMatchPython(t *testing.T) {
	golden(t, "testdata/broken-app-tests.expected.txt", Options{AppsDir: "testdata/broken-app-tests/apps", SiteDir: "testdata/broken-app-tests/site"})
}

func TestStepVerb(t *testing.T) {
	for _, c := range []struct {
		step  map[string]any
		verb  string
		found []string
	}{
		{map[string]any{"create": "x", "submit": true}, "create", []string{"create"}},
		{map[string]any{"submit": "inv"}, "submit", []string{"submit"}},
		{map[string]any{"submit": false}, "", nil},
		{map[string]any{"check": "a", "count": "b"}, "", []string{"check", "count"}},
		{map[string]any{"run_jobs": true}, "run_jobs", []string{"run_jobs"}},
	} {
		v, f := StepVerb(c.step)
		if v != c.verb || !reflect.DeepEqual(f, c.found) {
			t.Errorf("StepVerb(%v) = %q %v, want %q %v", c.step, v, f, c.verb, c.found)
		}
	}
}
