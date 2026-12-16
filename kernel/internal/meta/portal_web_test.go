package meta

import (
	"os"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

func TestWebPagesValid(t *testing.T) { // contract 0158: the valid fixture has no finding
	wd, _ := os.Getwd()
	os.Chdir("../..")
	defer os.Chdir(wd)
	reg, rep := ValidateOpts(Options{AppsDir: "testdata/web-pages/apps", SiteDir: "testdata/web-pages/site"}, nil, schema.Embedded())
	if items := withoutDeprecations(rep); len(items) != 0 {
		t.Fatalf("%v", items)
	}
	// the site's tentang replaces the module's; pages have no model and still resolve
	for _, n := range []string{"beranda", "kabar", "tentang"} {
		p := reg.Portal(n)
		if p == nil || p.Type != "page" || p.App != "" {
			t.Fatalf("Portal(%s) = %+v", n, p)
		}
	}
	b := reg.Portal("beranda").Web
	if !b.Home || b.Nav != 1 || len(b.Blocks) != 6 || b.SEOTitle.Text() == "" || b.Blog {
		t.Fatalf("beranda = %+v", b)
	}
	k := reg.Portal("kabar").Web
	if !k.Blog || k.PerPage != 2 || len(k.Categories) != 2 || k.Category("promo") == nil || k.Category("x") != nil {
		t.Fatalf("kabar = %+v", k)
	}
	if !reg.Portal("kabar").Open() || reg.Portal("kabar").Receipts() || reg.Portal("kabar").LinkModel() != "" {
		t.Fatal("a page is an open, unanchored page without receipts")
	}
}

func TestBrokenWebPagesMatchPython(t *testing.T) { // contract 0158 "Validation": every code
	golden(t, "testdata/broken-web-pages.expected.txt", Options{AppsDir: "testdata/broken-web-pages/apps", SiteDir: "testdata/broken-web-pages/site"})
}

func TestWebLinks(t *testing.T) {
	for _, s := range []string{"https://wa.me/6281234567890", "http://kopi.example", "mailto:halo@kopi.test", "tel:+622200000", "HTTPS://X.example/a?b=c"} {
		if !WebHrefOK(s) {
			t.Errorf("WebHrefOK(%q) = false", s)
		}
	}
	for _, s := range []string{"javascript:alert(1)", "data:text/html,x", "//evil.example", "https://", "https://@x", "mailto:", "tel:12", "https://a b",
		"https://x\"onmouseover=1", "/p/kopi/beranda", "vbscript:x", "tel:+62<1>"} {
		if WebHrefOK(s) {
			t.Errorf("WebHrefOK(%q) = true", s)
		}
	}
	for _, s := range []string{"wm_0123456789abcdef0123456789abcdef", "https://img.example/a.jpg"} {
		if !WebImageOK(s) {
			t.Errorf("WebImageOK(%q) = false", s)
		}
	}
	for _, s := range []string{"wm_123", "http://img.example/a.jpg", "https://a\"b", "javascript:x", ""} {
		if WebImageOK(s) {
			t.Errorf("WebImageOK(%q) = true", s)
		}
	}
	for in, want := range map[string]string{"0812-3456-7890": "6281234567890", "+62 0812 3456 7890": "6281234567890", "62 22 000 0000": "62220000000",
		"0044 20 7946 0000": "442079460000", "12345": "", "0812 abc": "", "+0812345678": "", "": ""} {
		if got := WebPhoneDigits(in); got != want {
			t.Errorf("WebPhoneDigits(%q) = %q, want %q", in, got, want)
		}
	}
}
