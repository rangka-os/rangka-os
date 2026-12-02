package pkg_test

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
)

func TestExpectMismatch(t *testing.T) {
	f := newFixture(t)
	p, err := read(t, f.pack(t))
	if err != nil {
		t.Fatal(err)
	}
	tree := f.m.Tree
	if err := p.Expect("pipeline", "module", "1.0.0", tree); err != nil {
		t.Fatalf("matching request: %v", err)
	}
	other := "sha256:" + strings.Repeat("0", 64)
	for _, c := range [][4]string{
		{"crm", "module", "1.0.0", tree},
		{"pipeline", "app", "1.0.0", tree},
		{"pipeline", "module", "1.0.1", tree},
		{"pipeline", "module", "1.0.0", other},
		{"", "module", "1.0.0", tree},
	} {
		wantCode(t, p.Expect(c[0], c[1], c[2], c[3]), pkg.CodeMismatch)
	}

	t.Run("unit file name", func(t *testing.T) {
		f := newFixture(t)
		body := strings.Replace(string(f.files["unit/module.rk"]), "name: pipeline", "name: other", 1)
		delete(f.files, "unit/module.rk")
		f.m.Files = without(f.m.Files, "unit/module.rk")
		f.add("unit/module.rk", []byte(body))
		p, err := read(t, f.pack(t))
		if err != nil {
			t.Fatal(err)
		}
		e := wantCode(t, p.Expect("pipeline", "module", "1.0.0", ""), pkg.CodeMismatch)
		if e.Path != "unit/module.rk" {
			t.Fatalf("Path = %q", e.Path)
		}
	})
	t.Run("unit file version", func(t *testing.T) {
		f := newFixture(t)
		body := strings.Replace(string(f.files["unit/module.rk"]), "version: 1.0.0", "version: 1.0.9", 1)
		f.m.Files = without(f.m.Files, "unit/module.rk")
		f.add("unit/module.rk", []byte(body))
		p, err := read(t, f.pack(t))
		if err != nil {
			t.Fatal(err)
		}
		wantCode(t, p.Expect("pipeline", "module", "1.0.0", ""), pkg.CodeMismatch)
	})
	t.Run("unit file of the other kind", func(t *testing.T) {
		f := newFixture(t)
		f.add("unit/app.rk", []byte("name: pipeline\nversion: 1.0.0\nmodules: {}\n"))
		p, err := read(t, f.pack(t))
		if err != nil {
			t.Fatal(err)
		}
		wantCode(t, p.Expect("pipeline", "module", "1.0.0", ""), pkg.CodeMismatch)
	})
}

func without(files []pkg.File, path string) []pkg.File {
	var out []pkg.File
	for _, f := range files {
		if f.Path != path {
			out = append(out, f)
		}
	}
	return out
}

func extract(t *testing.T, p *pkg.Package) string {
	t.Helper()
	dir := t.TempDir()
	for name, b := range p.Files {
		write(t, dir, name, string(b))
	}
	return dir
}

func TestVerifyDir(t *testing.T) {
	f := newFixture(t)
	p, err := read(t, f.pack(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := pkg.VerifyDir(extract(t, p), p.Manifest); err != nil {
		t.Fatalf("clean dir: %v", err)
	}

	t.Run("changed byte", func(t *testing.T) {
		dir := extract(t, p)
		fn := filepath.Join(dir, "unit", "models", "lead.rk")
		b, _ := os.ReadFile(fn)
		b[0] ^= 1
		os.WriteFile(fn, b, 0o644)
		if e := wantCode(t, pkg.VerifyDir(dir, p.Manifest), pkg.CodeTampered); e.Path != "unit/models/lead.rk" {
			t.Fatalf("Path = %q", e.Path)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		dir := extract(t, p)
		fn := filepath.Join(dir, "unit", "models", "lead.rk")
		real := filepath.Join(t.TempDir(), "lead.rk")
		b, _ := os.ReadFile(fn)
		os.WriteFile(real, b, 0o644)
		os.Remove(fn)
		if err := os.Symlink(real, fn); err != nil {
			t.Fatal(err)
		}
		wantCode(t, pkg.VerifyDir(dir, p.Manifest), pkg.CodeTampered)
	})
	t.Run("symlinked folder", func(t *testing.T) {
		dir := extract(t, p)
		models := filepath.Join(dir, "unit", "models")
		moved := filepath.Join(t.TempDir(), "models")
		if err := os.Rename(models, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(moved, models); err != nil {
			t.Fatal(err)
		}
		wantCode(t, pkg.VerifyDir(dir, p.Manifest), pkg.CodeTampered)
	})
	t.Run("missing file", func(t *testing.T) {
		dir := extract(t, p)
		os.Remove(filepath.Join(dir, "unit", "flows", "notify.rk"))
		wantCode(t, pkg.VerifyDir(dir, p.Manifest), pkg.CodeTampered)
	})
	t.Run("extra file", func(t *testing.T) {
		dir := extract(t, p)
		write(t, dir, "unit/models/extra.rk", "name: extra\n")
		wantCode(t, pkg.VerifyDir(dir, p.Manifest), pkg.CodeTampered)
	})
}

func TestSetKeysForTestPanicsOutsideTests(t *testing.T) {
	// SetKeysForTest panics unless testing.Testing() reports true; inside go test it swaps and restores.
	before := append([]pkg.Key(nil), pkg.Trusted...)
	beforeRevoked := append([]string(nil), pkg.Revoked...)
	k, _ := newKey(t, "rk-test")
	restore := pkg.SetKeysForTest([]pkg.Key{k}, []string{"rk-2026-1"})
	if len(pkg.Trusted) != 1 || pkg.Trusted[0].ID != "rk-test" || len(pkg.Revoked) != 1 {
		t.Fatalf("not swapped: %v %v", pkg.Trusted, pkg.Revoked)
	}
	restore()
	if !reflect.DeepEqual(pkg.Trusted, before) || !slices.Equal(pkg.Revoked, beforeRevoked) {
		t.Fatalf("not restored: %v %v", pkg.Trusted, pkg.Revoked)
	}
	if len(before) != 2 || before[0].ID != "rk-2026-1" || before[1].ID != "rk-2026-2" {
		t.Fatalf("compiled keys: %v", before)
	}
	for _, k := range before {
		if len(k.Pub) != 32 {
			t.Fatalf("%s: public key is %d bytes", k.ID, len(k.Pub))
		}
	}
}
