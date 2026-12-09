package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

func TestPortalSlugify(t *testing.T) {
	for in, want := range map[string]string{
		"Kopi Senja — Blok M":     "kopi-senja-blok-m",
		"  ":                      "alamat",
		strings.Repeat("ab ", 30): "ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-a",
		"--Pusat!!":               "pusat",
	} {
		if got := portalSlugify(in); got != want {
			t.Errorf("portalSlugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPortalShellHTML(t *testing.T) {
	page, err := os.ReadFile(filepath.Join(testdb.RepoRoot(), "web", "portal", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if got := portalShellHTML(page, nil); string(got) != string(page) {
		t.Fatalf("nil meta changed the page")
	}
	m := &portalShellMeta{Title: "Katalog \u00b7 Kopi <Senja>", Description: `Katalog dari Kopi "Senja" & <co>.`}
	out := string(portalShellHTML(page, m))
	for _, want := range []string{
		"<title>Katalog \u00b7 Kopi &lt;Senja&gt;</title>",
		`<meta name="robots" content="index, follow">`,
		`<meta name="description" content="Katalog dari Kopi &#34;Senja&#34; &amp; &lt;co&gt;.">`,
		`<meta property="og:title" content="Katalog · Kopi &lt;Senja&gt;">`,
		`<meta property="og:description" content=`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}
	if strings.Contains(out, "noindex") || strings.Contains(out, "<title>Tagihan") || strings.Contains(out, "<Senja>") || strings.Contains(out, "og:image") {
		t.Errorf("unexpected content:\n%s", out)
	}
	m.Image = "https://x.test/p/o/p/logo?a=1&b=\"2\""
	out = string(portalShellHTML(page, m))
	if !strings.Contains(out, `<meta property="og:image" content="https://x.test/p/o/p/logo?a=1&amp;b=&#34;2&#34;">`) {
		t.Errorf("og:image missing or unescaped:\n%s", out)
	}
}

func TestPortalShellText(t *testing.T) {
	if ti, d := portalShellText("Katalog", "Kopi Senja"); ti != "Katalog \u00b7 Kopi Senja" || d != "Katalog dari Kopi Senja. Pesan langsung dari halaman ini." {
		t.Errorf("%q %q", ti, d)
	}
	ti, d := portalShellText("Katalog", "")
	if ti != "Katalog" || d != "Katalog. Pesan langsung dari halaman ini." {
		t.Errorf("empty org: %q %q", ti, d)
	}
}
