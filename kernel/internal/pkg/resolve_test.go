package pkg_test

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
)

func fakeTree(s string) string {
	sum := sha256.Sum256([]byte(s))
	return "sha256:" + hex.EncodeToString(sum[:])
}

type ver struct {
	v, rangka string
	requires  map[string]string
	yanked    bool
}

// testIndex builds an index: name → kind and versions.
func testIndex(units map[string][]ver) *pkg.Index {
	idx := &pkg.Index{Serial: 1, Units: map[string]pkg.IndexUnit{}}
	for name, vs := range units {
		kind := "module"
		if name == "crm" {
			kind = "app"
		}
		u := pkg.IndexUnit{Kind: kind}
		for _, v := range vs {
			u.Versions = append(u.Versions, pkg.IndexVersion{Version: v.v, Rangka: v.rangka, Requires: v.requires,
				Yanked: v.yanked, Tree: fakeTree(name + v.v), URL: "https://example.test/" + name + "-" + v.v + ".rkpkg"})
		}
		idx.Units[name] = u
	}
	return idx
}

func baseIndex() *pkg.Index {
	return testIndex(map[string][]ver{
		"crm": {{v: "0.1.0", requires: map[string]string{"contacts": "^1.0"}},
			{v: "0.2.0", rangka: "^0.5", requires: map[string]string{"contacts": "^1.3"}}},
		"contacts": {{v: "1.2.0"}, {v: "1.3.0"}},
	})
}

func picked(t *testing.T, r *pkg.Resolution, name, version string) pkg.LockUnit {
	t.Helper()
	u, ok := r.Units[name]
	if !ok || u.Version != version {
		t.Fatalf("%s = %q (present %v), want %s; all %+v", name, u.Version, ok, version, r.Units)
	}
	return u
}

func TestResolveClosure(t *testing.T) {
	r, err := pkg.Resolve(baseIndex(), nil, []pkg.Want{{Name: "crm"}}, "0.5.0")
	if err != nil {
		t.Fatal(err)
	}
	crm := picked(t, r, "crm", "0.2.0")
	if crm.Kind != "app" || crm.Tree != fakeTree("crm0.2.0") || crm.Source != pkg.SourceIndex {
		t.Fatalf("crm entry %+v", crm)
	}
	if c := picked(t, r, "contacts", "1.3.0"); c.Kind != "module" {
		t.Fatalf("contacts entry %+v", c)
	}
	if len(r.Units) != 2 || len(r.Yanked) != 0 {
		t.Fatalf("units %+v yanked %v", r.Units, r.Yanked)
	}
	// An exact version pins the pick (^0.1 would also take 0.2.0: major 0 is not special, as in meta.Satisfies).
	r, err = pkg.Resolve(baseIndex(), nil, []pkg.Want{{Name: "crm", Range: "0.1.0"}, {Name: "contacts", Range: ">=1.0"}}, "0.5.0")
	if err != nil {
		t.Fatal(err)
	}
	picked(t, r, "crm", "0.1.0")
	picked(t, r, "contacts", "1.3.0")
	// A unit the index does not list is package_missing.
	_, err = pkg.Resolve(baseIndex(), nil, []pkg.Want{{Name: "nope"}}, "0.5.0")
	wantCode(t, err, pkg.CodeMissing)
}

func TestResolveKeepsLocked(t *testing.T) {
	idx := baseIndex()
	u := idx.Units["contacts"]
	u.Versions = append(u.Versions, pkg.IndexVersion{Version: "1.4.0", Tree: fakeTree("contacts1.4.0")})
	idx.Units["contacts"] = u
	cur := &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{
		"contacts": {Kind: "module", Version: "1.3.0", Tree: fakeTree("contacts1.3.0"), Source: pkg.SourceBundled, Key: "rk-2026-1"},
	}}
	r, err := pkg.Resolve(idx, cur, []pkg.Want{{Name: "crm"}}, "0.5.0")
	if err != nil {
		t.Fatal(err)
	}
	picked(t, r, "crm", "0.2.0")
	if c := picked(t, r, "contacts", "1.3.0"); c != cur.Units["contacts"] {
		t.Fatalf("kept entry changed: %+v", c)
	}
	// Without the lock, the highest fitting version is picked.
	r, err = pkg.Resolve(idx, nil, []pkg.Want{{Name: "crm"}}, "0.5.0")
	if err != nil {
		t.Fatal(err)
	}
	picked(t, r, "contacts", "1.4.0")
	// A locked version a new requirement no longer fits is picked again.
	cur.Units["contacts"] = pkg.LockUnit{Kind: "module", Version: "1.2.0", Tree: fakeTree("contacts1.2.0"), Source: pkg.SourceIndex}
	r, err = pkg.Resolve(idx, cur, []pkg.Want{{Name: "crm"}}, "0.5.0")
	if err != nil {
		t.Fatal(err)
	}
	picked(t, r, "contacts", "1.4.0")
}

func TestResolveYanked(t *testing.T) {
	idx := testIndex(map[string][]ver{
		"crm":      {{v: "0.2.0", requires: map[string]string{"contacts": "^1.3"}}},
		"contacts": {{v: "1.2.0"}, {v: "1.3.0", yanked: true}},
	})
	_, err := pkg.Resolve(idx, nil, []pkg.Want{{Name: "crm"}}, "0.5.0")
	pe := wantCode(t, err, pkg.CodeYanked)
	if pe.Path != "contacts" {
		t.Fatalf("path %q", pe.Path)
	}
	cur := &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{
		"contacts": {Kind: "module", Version: "1.3.0", Tree: fakeTree("contacts1.3.0"), Source: pkg.SourceIndex},
	}}
	r, err := pkg.Resolve(idx, cur, []pkg.Want{{Name: "crm"}}, "0.5.0")
	if err != nil {
		t.Fatalf("locked yanked: %v", err)
	}
	picked(t, r, "contacts", "1.3.0")
	if len(r.Yanked) != 1 || r.Yanked[0] != "contacts" {
		t.Fatalf("Yanked = %v", r.Yanked)
	}
	// A higher yanked version is skipped for a fresh pick.
	idx = testIndex(map[string][]ver{"contacts": {{v: "1.3.0"}, {v: "1.4.0", yanked: true}}})
	r, err = pkg.Resolve(idx, nil, []pkg.Want{{Name: "contacts"}}, "0.5.0")
	if err != nil {
		t.Fatal(err)
	}
	picked(t, r, "contacts", "1.3.0")
}

func TestResolveKernelRange(t *testing.T) {
	idx := testIndex(map[string][]ver{
		"contacts": {{v: "1.3.0", rangka: "^0.5"}, {v: "1.4.0", rangka: "^0.6"}},
		"notes":    {{v: "2.0.0", rangka: ">=0.7"}},
	})
	r, err := pkg.Resolve(idx, nil, []pkg.Want{{Name: "contacts"}}, "0.5.2")
	if err != nil {
		t.Fatal(err)
	}
	picked(t, r, "contacts", "1.3.0")
	_, err = pkg.Resolve(idx, nil, []pkg.Want{{Name: "notes"}}, "0.5.2")
	pe := wantCode(t, err, pkg.CodeMissing)
	if !strings.Contains(pe.Msg, "butuh kernel") {
		t.Fatalf("message %q", pe.Msg)
	}
}

// Only exact, =x.y.z, ^x.y[.z] and >=x.y[.z] are understood; anything else is refused, never read as "any".
func TestResolveStrictRanges(t *testing.T) {
	idx := testIndex(map[string][]ver{"contacts": {{v: "1.0.0"}, {v: "3.0.0"}}})
	for _, r := range []string{"1.2", "~1.2", "<1.0", "1.x", "^2.0 || ^1.0", "^1", "*"} {
		_, err := pkg.Resolve(idx, nil, []pkg.Want{{Name: "contacts", Range: r}}, "0.5.0")
		wantCode(t, err, pkg.CodeMissing)
	}
	for r, want := range map[string]string{"1.0.0": "1.0.0", "=1.0.0": "1.0.0", "^1.0": "1.0.0", ">=1.0.0": "3.0.0", "^3.0.0": "3.0.0"} {
		r2, err := pkg.Resolve(idx, nil, []pkg.Want{{Name: "contacts", Range: r}}, "0.5.0")
		if err != nil {
			t.Fatalf("%s: %v", r, err)
		}
		picked(t, r2, "contacts", want)
	}
	// A pre-release never satisfies a range; pinned exactly, it is picked.
	pre := testIndex(map[string][]ver{"contacts": {{v: "2.0.0-beta"}}})
	_, err := pkg.Resolve(pre, nil, []pkg.Want{{Name: "contacts", Range: "^2.0"}}, "0.5.0")
	wantCode(t, err, pkg.CodeMissing)
	r2, err := pkg.Resolve(pre, nil, []pkg.Want{{Name: "contacts", Range: "2.0.0-beta"}}, "0.5.0")
	if err != nil {
		t.Fatal(err)
	}
	picked(t, r2, "contacts", "2.0.0-beta")
	// A range the signed index carries that this kernel cannot read is tampered.
	bad := testIndex(map[string][]ver{"crm": {{v: "0.2.0", requires: map[string]string{"contacts": "~1.2"}}}, "contacts": {{v: "1.2.0"}}})
	_, err = pkg.Resolve(bad, nil, []pkg.Want{{Name: "crm"}}, "0.5.0")
	wantCode(t, err, pkg.CodeTampered)
	bad = testIndex(map[string][]ver{"contacts": {{v: "1.2.0", rangka: "0.5.x"}}})
	_, err = pkg.Resolve(bad, nil, []pkg.Want{{Name: "contacts"}}, "0.5.0")
	wantCode(t, err, pkg.CodeTampered)
	// Kernel dev satisfies every rangka range; a pre-release kernel is judged by its release version.
	k := testIndex(map[string][]ver{"contacts": {{v: "1.2.0", rangka: ">=9.0"}, {v: "1.1.0", rangka: "^0.5"}}})
	r2, err = pkg.Resolve(k, nil, []pkg.Want{{Name: "contacts"}}, "dev")
	if err != nil {
		t.Fatal(err)
	}
	picked(t, r2, "contacts", "1.2.0")
	r2, err = pkg.Resolve(k, nil, []pkg.Want{{Name: "contacts"}}, "0.5.0-alpha.1")
	if err != nil {
		t.Fatal(err)
	}
	picked(t, r2, "contacts", "1.1.0")
}

// Build metadata is not a pre-release: 1.0.0+b1 is 1.0.0 for ranges and ordering.
func TestResolveBuildMetadata(t *testing.T) {
	for _, c := range []struct {
		v, r string
		ok   bool
	}{{"1.0.0+b1", "^1.0", true}, {"1.0.0+b1", ">=1.0.0", true}, {"1.0.0+b1", "1.0.0", true},
		{"1.0.0-beta+b1", "^1.0", false}, {"1.0.0-beta+b1", "1.0.0-beta+b1", true}} {
		if got, err := pkg.MatchRange(c.v, c.r); err != nil || got != c.ok {
			t.Errorf("MatchRange(%s, %s) = %v, %v", c.v, c.r, got, err)
		}
	}
	idx := testIndex(map[string][]ver{"contacts": {{v: "1.0.0"}, {v: "1.1.0+b7"}}})
	r, err := pkg.Resolve(idx, nil, []pkg.Want{{Name: "contacts", Range: "^1.0"}}, "0.5.0+build.3")
	if err != nil {
		t.Fatal(err)
	}
	picked(t, r, "contacts", "1.1.0+b7")
}
