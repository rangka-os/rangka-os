package meta

import (
	"reflect"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

func TestBrokenPatchesMatchPython(t *testing.T) {
	golden(t, "testdata/broken-patches.expected.txt", Options{AppsDir: "testdata/broken-patches/apps", SiteDir: "testdata/broken-patches/site"})
}

// Every contract 0134 code is in the broken fixture.
func TestBrokenPatchesCodes(t *testing.T) {
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/broken-patches/apps", SiteDir: "../../testdata/broken-patches/site"}, nil, schema.Embedded())
	got := map[string]bool{}
	for _, it := range rep.All() {
		got[it.Code] = true
	}
	for _, c := range []string{"patch_step", "patch_model", "patch_since", "name_mismatch", "schema"} {
		if !got[c] {
			t.Errorf("no %s", c)
		}
	}
}

// Patches run unit by unit, each after the units it requires, then by since and name; a file whose name or since
// is broken is left out (contract 0134 §2).
func TestPatchesRunOrder(t *testing.T) {
	reg, _ := ValidateOpts(Options{AppsDir: "../../testdata/broken-patches/apps", SiteDir: "../../testdata/broken-patches/site"}, nil, schema.Embedded())
	if got := reg.UnitOrder(); !reflect.DeepEqual(got, []string{"contacts", "pipeline", "crm"}) {
		t.Fatalf("unit order %v", got)
	}
	var ids []string
	for _, p := range reg.Patches() {
		ids = append(ids, p.ID())
	}
	want := []string{"contacts/langkah_terlarang", "contacts/kota_huruf_besar", "contacts/dari_masa_depan", "crm/isi_tahap"}
	if !reflect.DeepEqual(ids, want) {
		t.Errorf("patches %v, want %v", ids, want)
	}
	if len(reg.PatchFiles()) != 6 {
		t.Errorf("patch files %d, want 6", len(reg.PatchFiles()))
	}
	if !reg.PatchOwns("crm", "deal") || reg.PatchOwns("crm", "customer") || !reg.PatchOwns("contacts", "customer") || reg.PatchOwns("contacts", "deal") {
		t.Error("PatchOwns: an app owns its modules' models, a module only its own")
	}
	if d := reg.Docs["modules/contacts/patches/kota_huruf_besar.rk"]; d == nil {
		t.Error("a patch file is a registry doc (rk_meta_files tracks it)")
	}
}
