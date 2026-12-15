package meta

import (
	"reflect"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Contract 0142 §1: an attachment whose select lists a sales invoice and a purchase order validates clean, and
// DynamicTargets reads the models from the select.
func TestDynamicLinkValid(t *testing.T) {
	reg, rep := ValidateOpts(Options{AppsDir: "../../testdata/dynamic-link/apps", SiteDir: "../../testdata/dynamic-link/site"}, nil, schema.Embedded())
	if all := rep.All(); len(all) != 0 {
		t.Fatalf("expected no problems, got %v", all)
	}
	m := reg.Model("lampiran")
	if got := m.DynamicTargets(m.Field("dokumen")); !reflect.DeepEqual(got, []string{"faktur_jual", "pesanan_beli"}) {
		t.Errorf("targets = %v", got)
	}
	if got := m.DynamicTargets(m.Field("judul")); got != nil {
		t.Errorf("a data field has no targets: %v", got)
	}
}

// A data model field names any model (contract 0124): no targets to list; a select's options are its targets.
func TestDynamicTargetsDataField(t *testing.T) {
	reg, _ := ValidateOpts(Options{AppsDir: "../../testdata/rename/apps", SiteDir: "../../testdata/rename/site"}, nil, schema.Embedded())
	c := reg.Model("catatan")
	if got := c.DynamicTargets(c.Field("rujukan")); got != nil {
		t.Errorf("rujukan (data model field) targets = %v", got)
	}
	if got := c.DynamicTargets(c.Field("bebas")); got != nil {
		t.Errorf("bebas (no model field) targets = %v", got)
	}
	if got := c.DynamicTargets(c.Field("tentang")); !reflect.DeepEqual(got, []string{"pemasok", "kategori"}) {
		t.Errorf("tentang targets = %v", got)
	}
}

// The broken fixture raises every dynamic link code, Python prints the same, and a data model field raises nothing.
func TestDynamicLinkBroken(t *testing.T) {
	golden(t, "testdata/broken-dynamic-link.expected.txt", Options{AppsDir: "testdata/broken-dynamic-link/apps", SiteDir: "testdata/broken-dynamic-link/site"})
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/broken-dynamic-link/apps", SiteDir: "../../testdata/broken-dynamic-link/site"}, nil, schema.Embedded())
	seen := map[string]int{}
	for _, is := range rep.All() {
		seen[is.Code]++
		if strings.Contains(is.File, "lampiran_data") {
			t.Errorf("a data model field raised %v", is)
		}
	}
	for code, n := range map[string]int{"dynamic_model_option": 2, "unknown_field": 1, "no_value_field": 1} {
		if seen[code] != n {
			t.Errorf("%s raised %d times, want %d", code, seen[code], n)
		}
	}
	if len(rep.All()) != 4 {
		t.Errorf("want 4 problems, got %v", rep.All())
	}
}
