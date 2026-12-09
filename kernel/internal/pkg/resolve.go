package pkg

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Want is a unit the caller asks for.
type Want struct {
	Name  string
	Range string // "" = the highest version that fits every requirer; a bare version (1.2.0) pins exactly
}

// Resolution is a resolved closure.
type Resolution struct {
	Units  map[string]LockUnit // the closure, with versions picked
	Yanked []string            // already-locked yanked versions kept (warning), sorted
}

// maxRounds bounds the fixpoint: each round re-picks every unit under the ranges the previous round's picks require.
const maxRounds = 64

type pick struct {
	u        LockUnit
	requires map[string]string
	yanked   bool // a locked yanked version kept
}

type need struct {
	rng, by string // by "" = the caller's want
}

// Resolve picks versions for wants plus their requires closure (from the index's per-version requires, so no
// package is unpacked).
//
//   - Locked versions are kept: a unit in cur keeps its locked version as long as it fits every range and the
//     kernel, wanted units included. This is the upgrade contract: to upgrade a locked unit, the caller drops it from
//     cur (or asks for a range the locked version does not meet).
//   - A fresh pick is the highest version that fits every requirer, covers kernel with its rangka range, and is not
//     yanked. A fresh pick of a yanked version is package_yanked; a range no version meets is package_missing
//     ("butuh kernel" when only the kernel range rules versions out).
//   - Ranges are strict (MatchRange): an unsupported range in a want is package_missing, and in the signed index
//     (requires, rangka) package_tampered. Kernel "dev" satisfies every rangka range.
//   - There is no backtracking: each round re-picks every unit under the ranges the previous round's picks require,
//     until nothing changes. A choice that a later requirement rules out is re-picked, but an earlier pick is never
//     revisited to make room; such a conflict ends as package_missing.
//
// The result holds only the closure of wants: the caller merges it into its lock. Picked entries carry source
// index and no key or manifest; Sources.Ensure fills in the real source, signer and manifest digest.
func Resolve(idx *Index, cur *Lock, wants []Want, kernel string) (*Resolution, error) {
	picks := map[string]pick{}
	for round := 0; round < maxRounds; round++ {
		needs := map[string][]need{}
		var order []string
		var bad error
		add := func(name, rng, by string) {
			if _, ok := needs[name]; !ok {
				order = append(order, name)
				needs[name] = nil
			}
			if rng == "" {
				return
			}
			if err := CheckRange(rng); err != nil && bad == nil {
				if by == "" {
					bad = errf(CodeMissing, name, "rentang versi %q tidak didukung (pakai x.y.z, =x.y.z, ^x.y atau >=x.y)", rng)
				} else {
					bad = errf(CodeTampered, by, "indeks: %s meminta %s dengan rentang %q yang tidak didukung", by, name, rng)
				}
			}
			needs[name] = append(needs[name], need{rng, by})
		}
		for _, w := range wants {
			add(w.Name, w.Range, "")
		}
		for i := 0; i < len(order); i++ {
			p, ok := picks[order[i]]
			if !ok {
				continue
			}
			for _, dep := range sortedKeys(p.requires) {
				if dep != "rangka" {
					add(dep, p.requires[dep], order[i])
				}
			}
		}
		if bad != nil {
			return nil, bad
		}
		next := make(map[string]pick, len(order))
		changed := len(order) != len(picks)
		for _, name := range order {
			p, err := choose(idx, cur, name, needs[name], kernel)
			if err != nil {
				return nil, err
			}
			next[name] = p
			if old, ok := picks[name]; !ok || old.u != p.u {
				changed = true
			}
		}
		picks = next
		if !changed {
			r := &Resolution{Units: make(map[string]LockUnit, len(picks))}
			for name, p := range picks {
				r.Units[name] = p.u
				if p.yanked {
					r.Yanked = append(r.Yanked, name)
				}
			}
			sort.Strings(r.Yanked)
			return r, nil
		}
	}
	return nil, errf(CodeMissing, "", "tidak ada kombinasi versi paket yang memenuhi semua kebutuhan")
}

// choose picks name's version under needs: the locked one when it still fits, else the highest fresh one.
func choose(idx *Index, cur *Lock, name string, needs []need, kernel string) (pick, error) {
	fitsAll := func(v string) bool {
		for _, n := range needs {
			if !fits(v, n.rng) {
				return false
			}
		}
		return true
	}
	var unit IndexUnit
	inIndex := false
	if idx != nil {
		unit, inIndex = idx.Units[name]
	}
	if cur != nil {
		if lu, ok := cur.Units[name]; ok && fitsAll(lu.Version) {
			if !inIndex {
				return pick{u: lu}, nil // not in the index (local, or dropped): kept as locked, its closure as it was
			}
			if _, e := idx.Find(name, lu.Version); e == nil {
				return pick{u: lu}, nil
			} else if ok, err := KernelFits(kernel, e.Rangka); err != nil {
				return pick{}, errf(CodeTampered, name, "indeks: rangka %q pada %s %s tidak didukung", e.Rangka, name, e.Version)
			} else if ok {
				return pick{u: lu, requires: e.Requires, yanked: e.Yanked}, nil
			}
		}
	}
	if !inIndex {
		return pick{}, errf(CodeMissing, name, "paket %s tidak ada di indeks", name)
	}
	var best *IndexVersion
	var anyRange, anyKernel bool
	for i := range unit.Versions {
		v := &unit.Versions[i]
		if !fitsAll(v.Version) {
			continue
		}
		anyRange = true
		ok, err := KernelFits(kernel, v.Rangka)
		if err != nil {
			return pick{}, errf(CodeTampered, name, "indeks: rangka %q pada %s %s tidak didukung", v.Rangka, name, v.Version)
		}
		if !ok {
			continue
		}
		anyKernel = true
		if v.Yanked {
			continue
		}
		if best == nil || compareVersions(v.Version, best.Version) > 0 {
			best = v
		}
	}
	switch {
	case best != nil:
		return pick{u: LockUnit{Kind: unit.Kind, Version: best.Version, Tree: best.Tree, Source: SourceIndex},
			requires: best.Requires}, nil
	case !anyRange:
		return pick{}, errf(CodeMissing, name, "tidak ada versi %s yang memenuhi %s", name, describe(needs))
	case !anyKernel:
		return pick{}, errf(CodeMissing, name, "versi %s yang memenuhi %s butuh kernel lain (kernel ini %s)", name, describe(needs), kernel)
	}
	return pick{}, errf(CodeYanked, name, "versi %s yang memenuhi %s sudah ditarik (yanked)", name, describe(needs))
}

// fits reports whether version meets rng; ranges are checked (CheckRange) before choose runs.
func fits(version, rng string) bool {
	ok, _ := MatchRange(version, rng)
	return ok
}

var (
	plainVersionRe = regexp.MustCompile(`^([0-9]+)\.([0-9]+)\.([0-9]+)$`)
	rangeBaseRe    = regexp.MustCompile(`^([0-9]+)\.([0-9]+)(?:\.([0-9]+))?$`)
	// exactRe is a full semver version: x.y.z, an optional -pre-release, an optional +build.
	exactRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
)

// CheckRange refuses a range MatchRange does not understand.
func CheckRange(rng string) error {
	_, err := MatchRange("0.0.0", rng)
	return err
}

// MatchRange reports whether version meets rng. Only these forms are understood; anything else (1.2, ~1.2, <1.0,
// 1.x, a || b, *) is an error, never read as "any version":
//
//   - x.y.z (a pre-release such as 1.0.0-beta allowed) or =x.y.z: exactly that version;
//   - ^x.y[.z]: the same major, at least x.y.z (major 0 is not special, as in meta.Satisfies);
//   - >=x.y[.z]: at least x.y.z.
//
// A pre-release or unreadable version never meets ^ or >=; it is only picked when pinned exactly. Build metadata
// (1.0.0+b1) is not a pre-release: it is ignored, as in semver, both here and when ordering versions.
func MatchRange(version, rng string) (bool, error) {
	r := strings.TrimSpace(rng)
	version = stripBuild(version)
	if exact := strings.TrimPrefix(r, "="); exactRe.MatchString(exact) {
		return version == stripBuild(exact), nil
	}
	var op string
	switch {
	case strings.HasPrefix(r, "^"):
		op, r = "^", r[1:]
	case strings.HasPrefix(r, ">="):
		op, r = ">=", r[2:]
	default:
		return false, fmt.Errorf("rentang versi %q tidak didukung", rng)
	}
	bm := rangeBaseRe.FindStringSubmatch(r)
	if bm == nil {
		return false, fmt.Errorf("rentang versi %q tidak didukung", rng)
	}
	vm := plainVersionRe.FindStringSubmatch(version)
	if vm == nil {
		return false, nil
	}
	var v, b [3]int
	for i := 0; i < 3; i++ {
		v[i], _ = strconv.Atoi(vm[i+1])
		b[i], _ = strconv.Atoi(bm[i+1]) // a missing patch is "" → 0
	}
	if op == "^" && v[0] != b[0] {
		return false, nil
	}
	for i := 0; i < 3; i++ {
		if v[i] != b[i] {
			return v[i] > b[i], nil
		}
	}
	return true, nil
}

// stripBuild drops semver build metadata: 1.0.0+b1 → 1.0.0, 1.0.0-beta+b1 → 1.0.0-beta.
func stripBuild(v string) string {
	if i := strings.IndexByte(v, '+'); i >= 0 {
		return v[:i]
	}
	return v
}

// compareVersions is meta.CompareVersions with build metadata ignored.
func compareVersions(a, b string) int {
	return meta.CompareVersions(stripBuild(a), stripBuild(b))
}

// KernelFits reports whether the kernel version meets a unit's rangka range ("" = any). Kernel "dev" (and "", a
// build without a version) satisfies every range. A pre-release kernel (0.5.0-alpha.1) is judged by its release
// version (0.5.0), so pre-release kernels can install the packages built for that release.
func KernelFits(kernel, rangka string) (bool, error) {
	if strings.TrimSpace(rangka) == "" {
		return true, nil
	}
	if err := CheckRange(rangka); err != nil {
		return false, err
	}
	if kernel == "" || kernel == "dev" {
		return true, nil
	}
	core := strings.TrimPrefix(kernel, "v")
	if i := strings.IndexAny(core, "-+"); i >= 0 {
		core = core[:i]
	}
	if !plainVersionRe.MatchString(core) && rangeBaseRe.MatchString(core) {
		core += ".0"
	}
	return MatchRange(core, rangka)
}

func describe(needs []need) string {
	if len(needs) == 0 {
		return "permintaan"
	}
	parts := make([]string, len(needs))
	for i, n := range needs {
		if n.by == "" {
			parts[i] = n.rng
		} else {
			parts[i] = fmt.Sprintf("%s (dari %s)", n.rng, n.by)
		}
	}
	return strings.Join(parts, ", ")
}
