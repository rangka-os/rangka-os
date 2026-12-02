package pkg_test

import (
	"bytes"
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
	p, err := f.read(t, f.pack(t))
	if err != nil {
		t.Fatal(err)
	}
	full := f.opts().Expect
	if err := p.Expect(full); err != nil {
		t.Fatalf("matching request: %v", err)
	}
	other := "sha256:" + strings.Repeat("0", 64)
	for _, e := range []pkg.Expect{
		{Name: "crm", Kind: "module", Version: "1.0.0", Tree: full.Tree},
		{Name: "pipeline", Kind: "app", Version: "1.0.0", Tree: full.Tree},
		{Name: "pipeline", Kind: "module", Version: "1.0.1", Tree: full.Tree},
		{Name: "pipeline", Kind: "module", Version: "1.0.0", Tree: other},
		{Name: "", Kind: "module", Version: "1.0.0", Tree: full.Tree},
		{Name: "pipeline", Kind: "module", Version: "1.0.0"},
	} {
		wantCode(t, p.Expect(e), pkg.CodeMismatch)
		// Read refuses the same request.
		_, err := pkg.Read(bytes.NewReader(f.pack(t)), pkg.ReadOpts{Expect: e})
		wantCode(t, err, pkg.CodeMismatch)
	}

	// unitFile rewrites unit/module.rk (or adds a file) and returns a package that verifies but must not Expect.
	unitCase := func(t *testing.T, edit func(f *fixture)) {
		t.Helper()
		f := newFixture(t)
		edit(f)
		_, err := f.read(t, f.pack(t))
		e := wantCode(t, err, pkg.CodeMismatch)
		if !strings.HasPrefix(e.Path, "unit/") {
			t.Fatalf("Path = %q", e.Path)
		}
	}
	replaceUnit := func(from, to string) func(f *fixture) {
		return func(f *fixture) {
			body := strings.Replace(string(f.files["unit/module.rk"]), from, to, 1)
			f.m.Files = without(f.m.Files, "unit/module.rk")
			f.add("unit/module.rk", []byte(body))
		}
	}
	t.Run("unit file name", func(t *testing.T) { unitCase(t, replaceUnit("name: pipeline", "name: other")) })
	t.Run("unit file version", func(t *testing.T) { unitCase(t, replaceUnit("version: 1.0.0", "version: 1.0.9")) })
	t.Run("unit file of the other kind", func(t *testing.T) {
		unitCase(t, func(f *fixture) { f.add("unit/app.rk", []byte("name: pipeline\nversion: 1.0.0\nmodules: {}\n")) })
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
	p, err := f.read(t, f.pack(t))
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
	t.Run("ghost folder", func(t *testing.T) {
		dir := extract(t, p)
		if err := os.Mkdir(filepath.Join(dir, "unit", "models", "ghost.rk"), 0o755); err != nil {
			t.Fatal(err)
		}
		if e := wantCode(t, pkg.VerifyDir(dir, p.Manifest), pkg.CodeTampered); e.Path != "unit/models/ghost.rk" {
			t.Fatalf("Path = %q", e.Path)
		}
	})
}

func TestSetKeysForTestPanicsOutsideTests(t *testing.T) {
	// SetKeysForTest panics unless testing.Testing() reports true; inside go test it swaps and restores.
	before, beforeRevoked := pkg.Trusted(), pkg.Revoked()
	k, _ := newKey(t, "rk-test")
	restore := pkg.SetKeysForTest([]pkg.Key{k}, []string{"rk-2026-1"})
	if tr, rv := pkg.Trusted(), pkg.Revoked(); len(tr) != 1 || tr[0].ID != "rk-test" || len(rv) != 1 {
		t.Fatalf("not swapped: %v %v", tr, rv)
	}
	// Nested swaps restore in order (t.Cleanup is last in, first out).
	k2, _ := newKey(t, "rk-test-2")
	restore2 := pkg.SetKeysForTest([]pkg.Key{k2}, nil)
	restore2()
	if pkg.Trusted()[0].ID != "rk-test" {
		t.Fatal("inner restore did not return to the outer swap")
	}
	restore()
	if !reflect.DeepEqual(pkg.Trusted(), before) || !slices.Equal(pkg.Revoked(), beforeRevoked) {
		t.Fatalf("not restored: %v %v", pkg.Trusted(), pkg.Revoked())
	}
	restore() // a second call is a no-op
	if len(before) != 2 || before[0].ID != "rk-2026-1" || before[1].ID != "rk-2026-2" {
		t.Fatalf("compiled keys: %v", before)
	}
	for _, k := range before {
		if len(k.Pub) != 32 {
			t.Fatalf("%s: public key is %d bytes", k.ID, len(k.Pub))
		}
	}
	// The accessor hands out a copy.
	tr := pkg.Trusted()
	tr[0].ID = "changed"
	if pkg.Trusted()[0].ID != "rk-2026-1" {
		t.Fatal("Trusted() exposes the compiled slice")
	}
}

func TestSetKeysForTestOutOfOrderPanics(t *testing.T) {
	// Interleaved swaps (what parallel tests would do) are caught instead of silently mixing key sets.
	k, _ := newKey(t, "rk-a")
	outer := pkg.SetKeysForTest([]pkg.Key{k}, nil)
	inner := pkg.SetKeysForTest(nil, nil)
	defer func() {
		if recover() == nil {
			t.Fatal("restoring out of order did not panic")
		}
		inner()
		outer()
	}()
	outer()
}

func TestKeysConcurrentReads(t *testing.T) {
	// Reads of the key set race with nothing: run under -race.
	f := newFixture(t)
	b := f.pack(t)
	done := make(chan struct{})
	for i := 0; i < 4; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for j := 0; j < 20; j++ {
				if _, err := pkg.Read(bytes.NewReader(b), f.opts()); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	for j := 0; j < 20; j++ {
		k, _ := newKey(t, "rk-noise")
		restore := pkg.SetKeysForTest(append(pkg.Trusted(), k), nil)
		restore()
	}
	for i := 0; i < 4; i++ {
		<-done
	}
}
