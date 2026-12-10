package pkg_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg/pkgtest"
)

func TestTreeHashStable(t *testing.T) {
	a := pkg.File{Path: "unit/module.rk", SHA256: strings.Repeat("a", 64), Size: 1}
	b := pkg.File{Path: "unit/models/lead.rk", SHA256: strings.Repeat("b", 64), Size: 2}
	h1 := pkg.TreeHash([]pkg.File{a, b})
	h2 := pkg.TreeHash([]pkg.File{b, a})
	if h1 != h2 {
		t.Fatalf("order changes tree: %s vs %s", h1, h2)
	}
	// The contract's definition: sha256 over the sorted "path\0sha256\n" lines.
	sum := sha256.Sum256([]byte("unit/models/lead.rk\x00" + b.SHA256 + "\nunit/module.rk\x00" + a.SHA256 + "\n"))
	if want := "sha256:" + hex.EncodeToString(sum[:]); h1 != want {
		t.Fatalf("tree = %s, want %s", h1, want)
	}
	b.SHA256 = strings.Repeat("b", 63) + "c"
	if pkg.TreeHash([]pkg.File{a, b}) == h1 {
		t.Fatal("changing a byte kept the tree")
	}
}

func TestBuildPackRead(t *testing.T) {
	s := pkgtest.Keys(t)
	dir := srcUnit(t)
	f := buildFixture(t, s, dir)
	var packed bytes.Buffer
	if err := pkg.Pack(&packed, f.mb, f.sigs, f.files); err != nil {
		t.Fatalf("pack: %v", err)
	}
	p, err := f.read(t, packed.Bytes())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if p.KeyID != s.KeyID || !p.Signed {
		t.Fatalf("KeyID = %q, Signed = %v", p.KeyID, p.Signed)
	}
	want := map[string][]byte{}
	filepath.WalkDir(dir, func(fn string, d os.DirEntry, err error) error {
		if d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(dir, fn)
		if rel == "data_steps.rk" {
			return nil
		}
		b, _ := os.ReadFile(fn)
		want["unit/"+filepath.ToSlash(rel)] = b
		return nil
	})
	if !reflect.DeepEqual(p.Files, want) {
		t.Fatalf("files differ:\n got %v\nwant %v", keys(p.Files), keys(want))
	}
	if p.Manifest.Tree != pkg.TreeHash(p.Manifest.Files) {
		t.Fatal("tree does not hash the files")
	}
	if !bytes.Equal(p.ManifestBytes, f.mb) || len(p.SHA256) != 64 {
		t.Fatalf("manifest bytes or archive sha256 wrong: %q", p.SHA256)
	}
	m := p.Manifest
	if m.Format != 1 || m.Name != "pipeline" || m.Kind != meta.KindModule || m.Version != "1.0.0" || m.Rangka != ">=0.5" || m.Schema != "0.5" {
		t.Fatalf("manifest head: %+v", m)
	}
	if !reflect.DeepEqual(m.Requires, map[string]string{"contacts": "^1.0"}) || !reflect.DeepEqual(m.Hooks, []string{"stock.post_moves"}) ||
		!reflect.DeepEqual(m.Models, []string{"deal", "lead"}) {
		t.Fatalf("requires/hooks/models: %v %v %v", m.Requires, m.Hooks, m.Models)
	}
	wantStep := meta.DataStep{ID: "lead_title", Since: "1.0.0", RenameField: &meta.FieldMove{Model: "lead", From: "subject", To: "title"}}
	if len(m.DataSteps) != 1 || !reflect.DeepEqual(m.DataSteps[0], wantStep) {
		t.Fatalf("data steps: %+v", m.DataSteps)
	}
	if !m.Built.At.Equal(built.At) || m.Built.Tag != built.Tag {
		t.Fatalf("built: %+v", m.Built)
	}

	// Canonical: building again gives the same bytes, and parsing gives them back.
	m2, _, err := pkg.Build(dir, built)
	if err != nil || !bytes.Equal(m2.Bytes(), m.Bytes()) {
		t.Fatalf("rebuild differs: %v", err)
	}
	back, err := pkg.ParseManifest(m.Bytes())
	if err != nil || !bytes.Equal(back.Bytes(), m.Bytes()) {
		t.Fatalf("parse round trip: %v", err)
	}
	if err := p.Expect(pkg.Expect{Name: "pipeline", Kind: "module", Version: "1.0.0", Tree: m.Tree}); err != nil {
		t.Fatalf("expect: %v", err)
	}
}

func TestPackChecksFiles(t *testing.T) {
	f := newFixture(t)
	cases := map[string]func(files map[string][]byte){
		"extra":   func(files map[string][]byte) { files["unit/models/extra.rk"] = []byte("x") },
		"missing": func(files map[string][]byte) { delete(files, "unit/flows/notify.rk") },
		"changed": func(files map[string][]byte) { files["unit/flows/notify.rk"] = []byte("name: other\n") },
	}
	for name, mut := range cases {
		files := map[string][]byte{}
		for k, v := range f.files {
			files[k] = v
		}
		mut(files)
		if err := pkg.Pack(&bytes.Buffer{}, f.mb, f.sigs, files); err == nil {
			t.Errorf("%s: packed", name)
		}
	}
	if err := pkg.Pack(&bytes.Buffer{}, []byte("{}"), f.sigs, f.files); err == nil {
		t.Error("packed a bad manifest")
	}
	// Pack writes the signed bytes as given, not a re-serialisation.
	var b bytes.Buffer
	if err := pkg.Pack(&b, f.mb, f.sigs, f.files); err != nil {
		t.Fatal(err)
	}
	p, err := f.read(t, b.Bytes())
	if err != nil || !bytes.Equal(p.ManifestBytes, f.mb) {
		t.Fatalf("manifest bytes: %v", err)
	}
}

func TestBuildApp(t *testing.T) {
	pkgtest.Keys(t)
	dir := t.TempDir()
	write(t, dir, "app.rk", "name: crm\nversion: 0.2.0\nrangka: ^0.5\nmodules: {contacts: ^1.3}\n")
	write(t, dir, "dashboards/crm.rk", "name: crm\n")
	m, files, err := pkg.Build(dir, built)
	if err != nil {
		t.Fatal(err)
	}
	if m.Kind != meta.KindApp || m.Rangka != "^0.5" || m.Requires["contacts"] != "^1.3" || len(files) != 2 {
		t.Fatalf("app manifest: %+v", m)
	}
	if !bytes.Contains(m.Bytes(), []byte(`"hooks":[]`)) || !bytes.Contains(m.Bytes(), []byte(`"data_steps":[]`)) {
		t.Fatalf("empty lists must be written: %s", m.Bytes())
	}
}

// Contract 0137: a unit's tests/<name>.rk ship in its package (a package is the unit's folder), so rangka test can
// run them where the unit is installed.
func TestBuildKeepsTests(t *testing.T) {
	pkgtest.Keys(t)
	dir := srcUnit(t)
	write(t, dir, "tests/posting.rk", "name: posting\ncases:\n  - name: a\n    steps:\n      - {count: lead, equals: 0}\n")
	_, files, err := pkg.Build(dir, built)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := files["unit/tests/posting.rk"]; !ok {
		t.Fatalf("tests/ left out of the package: %v", keysOf(files))
	}
}

func keysOf(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestBuildRefuses(t *testing.T) {
	cases := map[string]func(dir string){
		"scripts folder": func(dir string) { write(t, dir, "scripts/a.rk", "x") },
		"js file":        func(dir string) { write(t, dir, "models/a.js", "x") },
		"symlink":        func(dir string) { os.Symlink("/etc/passwd", filepath.Join(dir, "models", "x.rk")) },
		"big file":       func(dir string) { write(t, dir, "print/big.txt", strings.Repeat("x", pkg.MaxFile+1)) },
		"bad data step": func(dir string) {
			write(t, dir, "data_steps.rk", "data_steps:\n  - {id: a, since: 1.0.0, sql: drop}\n")
		},
		"no unit file":   func(dir string) { os.Remove(filepath.Join(dir, "module.rk")) },
		"two unit files": func(dir string) { write(t, dir, "app.rk", "name: pipeline\nversion: 1.0.0\n") },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			dir := srcUnit(t)
			mut(dir)
			if _, _, err := pkg.Build(dir, built); err == nil {
				t.Fatal("built")
			}
		})
	}
	dir := srcUnit(t)
	write(t, dir, "scripts/a.rk", "x")
	_, _, err := pkg.Build(dir, built)
	if e := wantCode(t, err, pkg.CodeBadEntry); e.Path != "unit/scripts/a.rk" && e.Path != "unit/scripts" {
		t.Fatalf("Path = %q", e.Path)
	}
}

func TestPkgtestBuildFile(t *testing.T) {
	s := pkgtest.Keys(t)
	path, m := s.BuildFile(t, srcUnit(t), t.TempDir())
	fh, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	p, err := pkg.Read(fh, pkg.ReadOpts{Expect: pkg.Expect{Name: m.Name, Kind: m.Kind, Version: m.Version, Tree: m.Tree}})
	if err != nil || p.Manifest.Tree != m.Tree || p.KeyID != s.KeyID {
		t.Fatalf("BuildFile package: %v", err)
	}
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
