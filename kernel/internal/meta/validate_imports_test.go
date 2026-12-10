package meta

import (
	"os"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

func TestValidateImports(t *testing.T) {
	wd, _ := os.Getwd()
	os.Chdir("../..")
	defer os.Chdir(wd)
	_, rep := ValidateOpts(Options{AppsDir: "testdata/broken-apps"}, nil, schema.Embedded())
	got := map[string]bool{}
	for _, it := range rep.All() {
		if strings.Contains(it.File, "/imports/") {
			got[strings.TrimPrefix(it.File, "broken-apps/")+" "+it.Code+" "+it.Where] = true
		}
	}
	for _, w := range []string{
		"sales/imports/bad_import.rk not_a_table lines/field",
		"sales/imports/bad_import.rk unknown_field map/nope",
		"sales/imports/bad_import.rk cel_syntax map/customer",
		"sales/imports/bad_import.rk unknown_field map/customer/match",
		"sales/imports/bad_import.rk not_a_link map/notes/match",
		"sales/imports/bad_lines.rk unknown_field lines/field",
		"sales/imports/bad_lines_map.rk unknown_field lines/map/ghost",
		"sales/imports/bad_lines_map.rk unknown_field lines/map/item/match",
		"sales/imports/bad_lines_map.rk cel_syntax lines/map/qty",
		"sales/imports/bad_model.rk unknown_model model",
		"sales/imports/bad_per.rk import_per_outlet per",
		"sales/imports/bad_per.rk import_no_key per",
		"sales/imports/wrong_name.rk name_mismatch name",
		"sales/imports/bad_lines.rk schema (root)",
		"sales/imports/not_a_map.rk schema (root)",
		// contract 0132 §7
		"sales/imports/bad_update_no_match.rk import_match mode",
		"sales/imports/bad_update_create_match.rk import_match match",
		"sales/imports/bad_update_unknown_match.rk unknown_field match",
		"sales/imports/bad_update_match_type.rk import_match match",
		"sales/imports/bad_update_unmapped.rk import_match match",
		"sales/imports/bad_update_unmapped.rk import_lines_mode lines/key",
		"sales/imports/bad_update_formula.rk import_match match",
		"sales/imports/bad_update_formula.rk import_lines_mode lines/mode",
		"sales/imports/bad_update_lines.rk import_lines_mode lines/mode",
		"sales/imports/bad_update_lines.rk unknown_field lines/key",
		"sales/imports/bad_update_lines_key.rk import_lines_mode lines/key",
		"sales/imports/bad_update_link_create.rk import_link_create map/notes/create",
		"sales/imports/bad_update_link_create.rk import_link_create map/customer/create",
	} {
		if !got[w] {
			t.Errorf("missing %q", w)
		}
	}
	// a file that is not a mapping only gets schema errors
	for k := range got {
		if strings.HasPrefix(k, "sales/imports/not_a_map.rk ") && !strings.Contains(k, " schema ") {
			t.Errorf("unexpected %q", k)
		}
	}
}

// A valid update import (contract 0132) reports nothing: match by name, lines updated by key, a created link with values.
func TestValidateUpdateImportClean(t *testing.T) {
	wd, _ := os.Getwd()
	os.Chdir("../..")
	defer os.Chdir(wd)
	_, rep := ValidateOpts(Options{AppsDir: "testdata/broken-apps"}, nil, schema.Embedded())
	for _, it := range rep.All() {
		if strings.Contains(it.File, "bad_update_lines_key.rk") && it.Code != "import_lines_mode" {
			t.Errorf("unexpected %s %s %s", it.Code, it.Where, it.Message)
		}
		if strings.Contains(it.File, "bad_update_link_create.rk") && strings.Contains(it.Where, "map/outlet") {
			t.Errorf("a link with match and create: %s %s", it.Code, it.Message)
		}
		if strings.Contains(it.File, "bad_update_link_create.rk") && strings.Contains(it.Where, "map/currency") {
			t.Errorf("values on a plain column: %s %s", it.Code, it.Message)
		}
	}
}
