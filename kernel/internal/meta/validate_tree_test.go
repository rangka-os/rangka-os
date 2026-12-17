package meta

import (
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Contract 0112: a valid tree and single model parse into Model.Tree and Model.Single and raise no problem.
func TestTreeSingleValid(t *testing.T) {
	reg, rep := ValidateOpts(Options{AppsDir: "../../testdata/tree-single/apps", SiteDir: "../../testdata/tree-single/site"}, nil, schema.Embedded())
	if all := rep.All(); len(all) != 0 {
		t.Fatalf("expected no problems, got %v", all)
	}
	k := reg.Model("kategori")
	if k == nil || k.Tree == nil || k.Tree.Parent != "induk" || k.Tree.LeafField != "is_group" {
		t.Fatalf("kategori tree = %+v", k.Tree)
	}
	if k.Single {
		t.Error("kategori is not single")
	}
	if !k.Tree.IsGroup(map[string]any{"is_group": true}) || k.Tree.IsGroup(map[string]any{"is_group": false}) || k.Tree.IsGroup(map[string]any{}) {
		t.Error("IsGroup reads the leaf field")
	}
	if (&Tree{Parent: "induk"}).IsGroup(map[string]any{"is_group": true}) {
		t.Error("a tree without leaf_field has no groups")
	}
	s := reg.Model("pengaturan_toko")
	if s == nil || !s.Single || s.Tree != nil {
		t.Fatalf("pengaturan_toko = %+v", s)
	}
	if b := reg.Model("barang"); b.Tree != nil || b.Single {
		t.Error("barang is neither")
	}
}

// The broken fixture raises every tree, single and settings code and Python prints the same.
func TestTreeSingleBroken(t *testing.T) {
	golden(t, "testdata/broken-tree-single.expected.txt", Options{AppsDir: "testdata/broken-tree-single/apps", SiteDir: "testdata/broken-tree-single/site"})
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/broken-tree-single/apps", SiteDir: "../../testdata/broken-tree-single/site"}, nil, schema.Embedded())
	seen := map[string]int{}
	for _, is := range rep.All() {
		seen[is.Code]++
	}
	for code, n := range map[string]int{"tree_child": 1, "tree_parent": 2, "tree_leaf_field": 1, "single_conflict": 3, "tree_allow_group": 2,
		"unknown_settings": 4, "unknown_field": 2, "no_value_field": 4, "device_server_only": 3} {
		if seen[code] != n {
			t.Errorf("%s raised %d times, want %d", code, seen[code], n)
		}
	}
}
