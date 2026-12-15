package meta

import (
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Contract 0143 §1: mask_for and mask on the types that take them parse and raise no problem.
func TestFieldMaskingValid(t *testing.T) {
	reg, rep := ValidateOpts(Options{AppsDir: "../../testdata/field-masking/apps", SiteDir: "../../testdata/field-masking/site"}, nil, schema.Embedded())
	if all := rep.All(); len(all) != 0 {
		t.Fatalf("expected no problems, got %v", all)
	}
	p := reg.Model("pegawai")
	if p == nil {
		t.Fatal("pegawai not loaded")
	}
	if got := StrList(p.Field("telepon").Raw["mask_for"]); len(got) != 1 || got[0] != "kasir" {
		t.Errorf("telepon mask_for = %v", got)
	}
	if got := AsMap(p.Field("nik").Raw["mask"]); got == nil {
		t.Error("nik keeps its mask")
	}
}

// The broken fixture raises every field masking code and Python prints the same.
func TestFieldMaskingBroken(t *testing.T) {
	golden(t, "testdata/broken-field-masking.expected.txt", Options{AppsDir: "testdata/broken-field-masking/apps", SiteDir: "testdata/broken-field-masking/site"})
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/broken-field-masking/apps", SiteDir: "../../testdata/broken-field-masking/site"}, nil, schema.Embedded())
	seen := map[string]int{}
	for _, is := range rep.All() {
		seen[is.Code]++
	}
	for code, n := range map[string]int{"mask_type": 2, "mask_without_roles": 1, "mask_hidden_overlap": 1, "naming_field": 2, "schema": 1, "portal_field_hidden": 1} {
		if seen[code] != n {
			t.Errorf("%s raised %d times, want %d", code, seen[code], n)
		}
	}
	if len(rep.All()) != 8 {
		t.Errorf("want 8 problems, got %v", rep.All())
	}
}
