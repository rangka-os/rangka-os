package meta

import (
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Contract 0146: valid gallery views (an image field with every key and a default, a url field alone) raise nothing.
func TestGalleryValid(t *testing.T) {
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/gallery/apps", SiteDir: "../../testdata/gallery/site"}, nil, schema.Embedded())
	if all := rep.All(); len(all) != 0 {
		t.Fatalf("expected no problems, got %v", all)
	}
}

// The broken fixture raises every gallery code and Python prints the same.
func TestGalleryBroken(t *testing.T) {
	golden(t, "testdata/broken-gallery.expected.txt", Options{AppsDir: "testdata/broken-gallery/apps", SiteDir: "testdata/broken-gallery/site"})
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/broken-gallery/apps", SiteDir: "../../testdata/broken-gallery/site"}, nil, schema.Embedded())
	seen := map[string]int{}
	for _, is := range rep.All() {
		seen[is.Code]++
	}
	for code, n := range map[string]int{"not_image": 1, "unknown_field": 2, "bad_card_field": 1, "no_value_field": 2, "no_view": 1} {
		if seen[code] != n {
			t.Errorf("%s raised %d times, want %d", code, seen[code], n)
		}
	}
	if len(rep.All()) != 7 {
		t.Errorf("want 7 problems, got %v", rep.All())
	}
}
