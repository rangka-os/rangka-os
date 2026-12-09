package meta

import (
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Contract 0124 §1: allow_rename, the rename grant and a dynamic_link's model_field parse and raise no problem.
func TestRenameValid(t *testing.T) {
	reg, rep := ValidateOpts(Options{AppsDir: "../../testdata/rename/apps", SiteDir: "../../testdata/rename/site"}, nil, schema.Embedded())
	if all := rep.All(); len(all) != 0 {
		t.Fatalf("expected no problems, got %v", all)
	}
	if p := reg.Model("pemasok"); p == nil || !p.AllowRename() {
		t.Fatal("pemasok allows rename")
	}
	if k := reg.Model("kategori"); !k.AllowRename() || k.Tree == nil {
		t.Fatal("a numbered tree model allows rename with allow_rename")
	}
	c := reg.Model("catatan")
	if c.AllowRename() {
		t.Error("catatan has no allow_rename")
	}
	if got := c.Field("tentang").ModelField(); got != "jenis" {
		t.Errorf("tentang model_field = %q", got)
	}
	if got := c.Field("bebas").ModelField(); got != "" {
		t.Errorf("bebas model_field = %q", got)
	}
	if got := c.Field("judul").ModelField(); got != "" {
		t.Errorf("a data field has no model_field: %q", got)
	}
}

// AllowRename is false whatever the key says on the models a rename cannot touch.
func TestAllowRenameRefused(t *testing.T) {
	for _, m := range []*Model{
		{Raw: map[string]any{"allow_rename": true}, IsChild: true},
		{Raw: map[string]any{"allow_rename": true}, Single: true},
		{Raw: map[string]any{"allow_rename": true}, AppendOnly: true},
		{Raw: map[string]any{"allow_rename": true}, NamingOn: "device"},
		{Raw: map[string]any{"allow_rename": "yes"}},
		{Raw: map[string]any{}},
	} {
		if m.AllowRename() {
			t.Errorf("%+v allows rename", m)
		}
	}
	if !(&Model{Raw: map[string]any{"allow_rename": true}}).AllowRename() {
		t.Error("allow_rename: true on a document model allows rename")
	}
}

// The broken fixture raises every rename code and Python prints the same.
func TestRenameBroken(t *testing.T) {
	golden(t, "testdata/broken-rename.expected.txt", Options{AppsDir: "testdata/broken-rename/apps", SiteDir: "testdata/broken-rename/site"})
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/broken-rename/apps", SiteDir: "../../testdata/broken-rename/site"}, nil, schema.Embedded())
	seen := map[string]int{}
	for _, is := range rep.All() {
		seen[is.Code]++
	}
	for code, n := range map[string]int{"rename_not_allowed": 4, "dynamic_model_field": 3, "member_grant_action": 1} {
		if seen[code] != n {
			t.Errorf("%s raised %d times, want %d", code, seen[code], n)
		}
	}
	if len(rep.All()) != 8 {
		t.Errorf("want 8 problems, got %v", rep.All())
	}
}
