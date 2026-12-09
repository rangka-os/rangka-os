package pkg_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

func tree(c string) string { return "sha256:" + strings.Repeat(c, 64) }

func TestLockGolden(t *testing.T) {
	golden, err := os.ReadFile(filepath.Join("testdata", "lock.golden"))
	if err != nil {
		t.Fatal(err)
	}
	l, err := pkg.ParseLock(golden, schema.Embedded())
	if err != nil {
		t.Fatalf("parse golden: %v", err)
	}
	if got := l.Bytes(); string(got) != string(golden) {
		t.Fatalf("Bytes differs from golden:\n%s\nwant:\n%s", got, golden)
	}

	// The same state built in code, units added in reverse order, gives the same bytes.
	no := false
	b := &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{}, Detached: map[string]pkg.DetachedUnit{}}
	b.Detached["pipeline"] = pkg.DetachedUnit{
		LockUnit:   pkg.LockUnit{Kind: "module", Version: "1.1.0", Tree: tree("4"), Manifest: tree("d"), Source: "index", Key: "rk-2026-1"},
		DetachedAt: time.Date(2026, 12, 2, 10, 0, 0, 0, time.FixedZone("WIB", 7*3600)),
		Models:     []string{"activity", "deal", "lead"},
	}
	b.Units["notes"] = pkg.LockUnit{Kind: "module", Version: "0.1.0-dev", Tree: tree("3"), Manifest: tree("c"), Source: "local", Signed: &no}
	b.Units["crm"] = pkg.LockUnit{Kind: "app", Version: "0.2.0", Tree: tree("2"), Manifest: tree("b"), Source: "index", Key: "rk-2026-1"}
	b.Units["contacts"] = pkg.LockUnit{Kind: "module", Version: "1.3.0", Tree: tree("1"), Manifest: tree("a"), Source: "bundled", Key: "rk-2026-1"}
	b.Index = pkg.LockIndex{URL: "https://github.com/rangka-os/rangka-apps/releases/download/index/index.json", Serial: 412}
	if got := b.Bytes(); string(got) != string(golden) {
		t.Fatalf("built lock differs from golden:\n%s", got)
	}
	d := b.Detached["pipeline"]
	d.DetachedAt = d.DetachedAt.UTC()
	b.Detached["pipeline"] = d
	if !reflect.DeepEqual(l, b.Clone()) {
		t.Fatalf("parsed and built locks differ:\n%#v\n%#v", l, b)
	}
	if got := l.Unsigned(); !reflect.DeepEqual(got, []string{"notes"}) {
		t.Fatalf("Unsigned = %v", got)
	}

	// Clone is deep: changing the copy leaves the original alone.
	c := l.Clone()
	*c.Units["notes"].Signed = true
	c.Detached["pipeline"].Models[0] = "x"
	if string(l.Bytes()) != string(golden) {
		t.Fatal("Clone shares state with the original")
	}
}

func TestLockMissingFile(t *testing.T) {
	l, err := pkg.ReadLock(t.TempDir(), schema.Embedded())
	if err != nil {
		t.Fatal(err)
	}
	if l.Lock != 1 || len(l.Units) != 0 || len(l.Detached) != 0 {
		t.Fatalf("lock = %#v", l)
	}
	// An empty lock still reads back.
	if _, err := pkg.ParseLock(l.Bytes(), schema.Embedded()); err != nil {
		t.Fatalf("empty lock bytes do not parse: %v\n%s", err, l.Bytes())
	}
}

func TestLockReadFile(t *testing.T) {
	site := t.TempDir()
	golden, _ := os.ReadFile(filepath.Join("testdata", "lock.golden"))
	if err := os.WriteFile(filepath.Join(site, pkg.LockFile), golden, 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := pkg.ReadLock(site, nil)
	if err != nil {
		t.Fatal(err)
	}
	if l.Units["crm"].Version != "0.2.0" || l.Index.Serial != 412 {
		t.Fatalf("lock = %#v", l)
	}
}

func TestLockSchemaError(t *testing.T) {
	golden, _ := os.ReadFile(filepath.Join("testdata", "lock.golden"))
	bad := strings.Replace(string(golden), "source: index, key: rk-2026-1}\n  notes", "source: git, key: rk-2026-1}\n  notes", 1)
	if bad == string(golden) {
		t.Fatal("test did not change the lock")
	}
	_, err := pkg.ParseLock([]byte(bad), schema.Embedded())
	if err == nil || !strings.Contains(err.Error(), "units/crm/source") {
		t.Fatalf("want an error naming units/crm/source, got %v", err)
	}
}

func TestLockRefuses(t *testing.T) {
	for name, src := range map[string]string{
		"not yaml":             "lock: [\n",
		"lock 2":               "lock: 2\n",
		"signed false, index":  "lock: 1\nunits:\n  crm: {kind: app, version: 0.2.0, tree: " + tree("2") + ", manifest: " + tree("b") + ", source: index, signed: false}\n",
		"bad detached_at":      "lock: 1\ndetached:\n  crm: {kind: app, version: 0.2.0, tree: " + tree("2") + ", manifest: " + tree("b") + ", detached_at: kemarin, models: []}\n",
		"unknown key":          "lock: 1\nextra: 1\n",
		"local, no signed":     "lock: 1\nunits:\n  notes: {kind: module, version: 0.1.0, tree: " + tree("3") + ", manifest: " + tree("c") + ", source: local}\n",
		"local, signed true":   "lock: 1\nunits:\n  notes: {kind: module, version: 0.1.0, tree: " + tree("3") + ", manifest: " + tree("c") + ", source: local, signed: true}\n",
		"signed on a detached": "lock: 1\ndetached:\n  crm: {kind: app, version: 0.2.0, tree: " + tree("2") + ", manifest: " + tree("b") + ", detached_at: 2026-12-02T03:00:00Z, models: [], signed: false}\n",
	} {
		if _, err := pkg.ParseLock([]byte(src), schema.Embedded()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A schema set without the lock schema cannot check the lock, so it refuses rather than passing it.
	if _, err := pkg.ParseLock([]byte("lock: 1\n"), &schema.Set{}); err == nil {
		t.Error("a set without the lock schema accepted the lock")
	}
}

func TestLockValidate(t *testing.T) {
	golden, _ := os.ReadFile(filepath.Join("testdata", "lock.golden"))
	l, err := pkg.ParseLock(golden, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Validate(); err != nil {
		t.Fatalf("golden lock: %v", err)
	}
	unit := pkg.LockUnit{Kind: "module", Version: "0.1.0", Tree: tree("3"), Manifest: tree("c"), Source: "local"}
	local := &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{"notes": unit}}
	// An unsigned local entry built in code is still reported unsigned, and written as signed: false.
	if got := local.Unsigned(); len(got) != 1 || got[0] != "notes" {
		t.Fatalf("Unsigned = %v", got)
	}
	if !strings.Contains(string(local.Bytes()), "source: local, signed: false}") {
		t.Fatalf("local unit written without signed: false:\n%s", local.Bytes())
	}
	yes := true
	bad := map[string]*pkg.Lock{
		"local, Signed nil":  local,
		"local, Signed true": {Lock: 1, Units: map[string]pkg.LockUnit{"notes": {Kind: "module", Version: "0.1.0", Tree: tree("3"), Manifest: tree("c"), Source: "local", Signed: &yes}}},
		"bad name":           {Lock: 1, Units: map[string]pkg.LockUnit{"crm: {}\n  x": {Kind: "app", Version: "0.2.0", Tree: tree("2"), Manifest: tree("b"), Source: "index"}}},
		"bad model":          {Lock: 1, Detached: map[string]pkg.DetachedUnit{"crm": {LockUnit: pkg.LockUnit{Kind: "app", Version: "0.2.0", Tree: tree("2"), Manifest: tree("b")}, Models: []string{"a, b"}}}},
		"lock 2":             {Lock: 2},
		"bad source":         {Lock: 1, Units: map[string]pkg.LockUnit{"crm": {Kind: "app", Version: "0.2.0", Tree: tree("2"), Manifest: tree("b"), Source: "git"}}},
	}
	for name, l := range bad {
		if err := l.Validate(); err == nil {
			t.Errorf("%s: Validate passed", name)
		}
	}
}
