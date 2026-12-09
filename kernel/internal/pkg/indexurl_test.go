package pkg_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg/pkgtest"
)

// The index URL is normalised once where it is configured, so a case or port variant of the official URL is the
// official URL (its serial floor and state folder), and a query or fragment is refused rather than giving the same
// index a second, floor-free state folder.
func TestNormalizeIndexURL(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{pkg.DefaultIndexURL, pkg.DefaultIndexURL},
		{"  " + pkg.DefaultIndexURL + "\n", pkg.DefaultIndexURL},
		{"HTTPS://GitHub.COM/rangka-os/rangka-apps/releases/download/index/index.json", pkg.DefaultIndexURL},
		{"https://github.com:443/rangka-os/rangka-apps/releases/download/index/index.json", pkg.DefaultIndexURL},
		{"https://Toko.Test:8443/Katalog/index.json", "https://toko.test:8443/Katalog/index.json"},
		{"http://toko.test:80/index.json", "http://toko.test/index.json"},
		{"https://github.com./rangka-os/rangka-apps/releases/download/index/index.json", pkg.DefaultIndexURL},
		{"https://github.com/rangka-os//rangka-apps/releases/download/index/index.json", pkg.DefaultIndexURL},
		{"https://toko.test/katalog/", "https://toko.test/katalog"},
	} {
		got, err := pkg.NormalizeIndexURL(c.in)
		if err != nil || got != c.want {
			t.Errorf("%q = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	for _, bad := range []string{
		pkg.DefaultIndexURL + "?x",
		pkg.DefaultIndexURL + "?",
		pkg.DefaultIndexURL + "#a",
		pkg.DefaultIndexURL + "#",
		"ftp://toko.test/index.json",
		"https:///index.json",
		"https://user:pw@toko.test/index.json",
		"toko.test/index.json",
		"",
		"https://github.com/rangka-os/rangka-apps/releases/download/index/%69ndex.json",
		"https://github.com/rangka-os/x/../rangka-apps/releases/download/index/index.json",
		"https://github.com/./rangka-os/rangka-apps/releases/download/index/index.json",
		"https://toko.test/katalog/..",
		"https://./index.json",
	} {
		if got, err := pkg.NormalizeIndexURL(bad); err == nil {
			t.Errorf("%q accepted as %q", bad, got)
		}
	}
}

func TestIndexURLForNormalises(t *testing.T) {
	t.Setenv("RANGKA_PACKAGE_INDEX", "")
	if got, err := pkg.IndexURLFor("HTTPS://GITHUB.COM:443/rangka-os/rangka-apps/releases/download/index/index.json"); err != nil || got != pkg.DefaultIndexURL {
		t.Fatalf("system.rk variant = %q, %v", got, err)
	}
	if _, err := pkg.IndexURLFor(pkg.DefaultIndexURL + "?x"); err == nil {
		t.Fatal("a query in system.rk packages.index was accepted")
	}
	t.Setenv("RANGKA_PACKAGE_INDEX", pkg.DefaultIndexURL+"#x")
	if _, err := pkg.IndexURLFor(""); err == nil {
		t.Fatal("a fragment in RANGKA_PACKAGE_INDEX was accepted")
	}
}

// A variant of the official URL given straight to Sources still meets the official floor and shares its folder.
func TestOfficialVariantKeepsFloor(t *testing.T) {
	s := pkgtest.Keys(t)
	bundleIndex(t, s, pkg.Index{Serial: 500, Units: map[string]pkg.IndexUnit{}}, nil)
	cache := newCache(t)
	official := &pkg.Sources{Cache: cache, IndexURL: pkg.DefaultIndexURL}
	for _, v := range []string{
		"HTTPS://GITHUB.COM/rangka-os/rangka-apps/releases/download/index/index.json",
		"https://github.com:443/rangka-os/rangka-apps/releases/download/index/index.json",
	} {
		src := &pkg.Sources{Cache: cache, IndexURL: v}
		if n, err := pkg.Floor(src); err != nil || n != 500 {
			t.Errorf("%s: floor %d, %v; want 500", v, n, err)
		}
		if src.IndexDir() != official.IndexDir() {
			t.Errorf("%s: its own state folder", v)
		}
	}
	src := &pkg.Sources{Cache: cache, IndexURL: pkg.DefaultIndexURL + "?x"}
	if _, err := src.Refresh(context.Background()); pkg.CodeOf(err) != pkg.CodeFetch {
		t.Fatalf("refresh with a query: %v", err)
	}
}

// crmVariant is crm@version with a different print file, so the tree differs from crmPackage's.
func crmVariant(t *testing.T, s *pkgtest.Signer, version string) (*pkg.Package, []byte) {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "module.rk", "name: crm\nversion: "+version+"\ntitle: {id: CRM, en: CRM}\n")
	write(t, dir, "models/lead.rk", "name: lead\nfields:\n  title: {type: data}\n")
	write(t, dir, "models/deal.rk", "name: deal\nfields:\n  amount: {type: currency}\n")
	write(t, dir, "print/deal.html", "<p>private "+version+"</p>\n")
	f := buildFixture(t, s, dir)
	var b bytes.Buffer
	if err := pkg.Pack(&b, f.mb, f.sigs, f.files); err != nil {
		t.Fatal(err)
	}
	p, err := f.read(t, b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return p, b.Bytes()
}

// Under a private catalogue, a bundled name@version is used only when its tree equals the private entry's tree;
// otherwise the private catalogue's own archive is fetched.
func TestEnsurePrivateCatalogueBundle(t *testing.T) {
	s := pkgtest.Keys(t)
	bp, ba := crmPackage(t, s, "0.2.0") // the official build, bundled
	bidx := pkg.Index{Serial: 500, Units: map[string]pkg.IndexUnit{"crm": {Kind: "module",
		Versions: []pkg.IndexVersion{indexVersion(bp, ba, "https://official.test/crm-0.2.0.rkpkg")}}}}
	bundleIndex(t, s, bidx, map[string][]byte{"crm-0.2.0.rkpkg": ba})

	// A private catalogue publishes its own crm 0.2.0 with another tree.
	pp, pa := crmVariant(t, s, "0.2.0")
	priv := newCatalog(t, s)
	priv.add(pp, pa)
	priv.publish()
	cache := newCache(t)
	src := priv.sources(cache)
	if _, err := src.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	priv.reset()
	_, u, err := src.Ensure(context.Background(), "crm", "0.2.0")
	if err != nil || u.Tree != pp.Manifest.Tree || u.Source != pkg.SourceIndex {
		t.Fatalf("private 0.2.0: %+v, %v; want the private tree from the catalogue", u, err)
	}
	if priv.hit("/crm-0.2.0.rkpkg") != 1 {
		t.Fatalf("private archive fetched %d times, want 1", priv.hit("/crm-0.2.0.rkpkg"))
	}

	// A private catalogue whose entry has the bundled tree: the bundle serves it, no request.
	same := newCatalog(t, s)
	same.add(bp, ba)
	same.publish()
	src2 := same.sources(newCache(t))
	if _, err := src2.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	same.reset()
	_, u, err = src2.Ensure(context.Background(), "crm", "0.2.0")
	if err != nil || u.Tree != bp.Manifest.Tree || u.Source != pkg.SourceBundled {
		t.Fatalf("same-tree 0.2.0: %+v, %v; want the bundled archive", u, err)
	}
	if n := same.requests(); n != 0 {
		t.Fatalf("same-tree Ensure made %d requests", n)
	}

	// Offline under the private catalogue with a different tree: not cached, the bundle is not a stand-in.
	src3 := priv.sources(newCache(t))
	if _, err := src3.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	src3.Offline = true
	_, _, err = src3.Ensure(context.Background(), "crm", "0.2.0")
	wantCode(t, err, pkg.CodeNotCached)
}

// SiteIndexURL reads system.rk packages.index and normalises it; a site without one uses the official index.
func TestSiteIndexURL(t *testing.T) {
	t.Setenv("RANGKA_PACKAGE_INDEX", "")
	site := t.TempDir()
	if got, err := pkg.SiteIndexURL(site); err != nil || got != pkg.DefaultIndexURL {
		t.Fatalf("no system.rk: %q, %v", got, err)
	}
	write(t, site, "system.rk", "db: {driver: postgres}\npackages:\n  index: ' HTTPS://Katalog.Toko.Test:443/index.json '\n")
	if got, err := pkg.SiteIndexURL(site); err != nil || got != "https://katalog.toko.test/index.json" {
		t.Fatalf("system.rk: %q, %v", got, err)
	}
	write(t, site, "system.rk", "db: {driver: postgres}\npackages:\n  index: 'https://katalog.toko.test/index.json?v=2'\n")
	if _, err := pkg.SiteIndexURL(site); pkg.CodeOf(err) != pkg.CodeFetch {
		t.Fatalf("system.rk with a query: %v", err)
	}
}
