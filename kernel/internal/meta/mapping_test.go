package meta

import (
	"reflect"
	"sort"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

func validateMappings(t *testing.T, dir string) (*Registry, *Report) {
	t.Helper()
	return ValidateOpts(Options{AppsDir: "../../testdata/" + dir + "/apps", SiteDir: "../../testdata/" + dir + "/site",
		ConnectorsDir: "../../testdata/" + dir + "/connectors"}, nil, schema.Embedded())
}

// A site mapping replaces the module's mapping of the same name (contract 0081 §1); source fields keep file order.
func TestMappingLoadSiteReplaces(t *testing.T) {
	reg, rep := validateMappings(t, "mappings")
	if len(rep.All()) != 0 {
		t.Fatalf("valid fixture reported: %v", rep.All())
	}
	m := reg.Mapping("hubspot_peluang")
	if m == nil || m.App != "" || m.File != "mappings/hubspot_peluang.rk" || m.Key != "hubspot_id" || !m.SourceIsTrigger {
		t.Fatalf("site mapping must win: %+v", m)
	}
	if reg.Docs["modules/jual/mappings/hubspot_peluang.rk"] == nil || reg.Docs["mappings/hubspot_peluang.rk"] == nil {
		t.Fatal("both files are registry docs")
	}
	got, ok := reg.MappingSourceFields(m)
	if want := []string{"deal_ref", "hubspot_id", "deal_name", "amount", "stage", "close_date"}; !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("source fields %v, want %v", got, want)
	}
	act := reg.Mapping("hubspot_peluang_dibaca")
	if f, ok := reg.MappingSourceFields(act); act == nil || !act.SourceIsAction || !ok || !reflect.DeepEqual(f, []string{"hubspot_id", "deal_name"}) {
		t.Fatalf("action source: %+v %v", act, f)
	}
	if names := len(reg.MappingList()); names != 2 {
		t.Fatalf("MappingList: %d", names)
	}
	vm := AsValueMap(m.Fields["tahap"])
	if vm == nil || vm.From != "source.stage" || !vm.HasDef || vm.Default != "baru" || vm.Values["onhold"] != "ditunda" {
		t.Fatalf("value map: %+v", vm)
	}
	if AsValueMap(m.Fields["judul"]) != nil {
		t.Fatal("an expression is not a value map")
	}
}

// Every code of contract 0081 §3 is reported by the broken fixture (the compare-python run checks Python reports
// the same lines).
func TestMappingValidatorCodes(t *testing.T) {
	_, rep := validateMappings(t, "broken-mappings")
	seen := map[string]bool{}
	for _, it := range rep.All() {
		seen[it.Code] = true
	}
	var missing []string
	for _, c := range []string{"schema", "name_mismatch", "duplicate_mapping", "unknown_connector", "unknown_trigger", "unknown_action",
		"unknown_model", "unknown_field", "mapping_field_type", "mapping_source_field", "mapping_option", "mapping_key",
		"mapping_key_unique", "mapping_required", "cel_syntax", "unknown_mapping", "mapping_source_mismatch"} {
		if !seen[c] {
			missing = append(missing, c)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("codes not reported: %v\n%v", missing, rep.All())
	}
}

func TestMappingLiterals(t *testing.T) {
	for _, c := range []struct{ in, kind, val string }{
		{"'won'", "text", "won"}, {`"won"`, "text", "won"}, {"''", "text", ""}, {"42", "number", "42"}, {"-1.5", "number", "-1.5"},
		{"true", "bool", "true"}, {"source.x", "", ""}, {"'a' + 'b'", "", ""}, {"'it\\'s'", "", ""},
	} {
		if k, v := celLiteral(c.in); k != c.kind || v != c.val {
			t.Errorf("celLiteral(%q) = %q %q, want %q %q", c.in, k, v, c.kind, c.val)
		}
	}
	if got := MappingSourceRefs("source.a + source.b + source.a + xsource.c"); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("refs %v", got)
	}
}
