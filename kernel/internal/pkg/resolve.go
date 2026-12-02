package pkg

import (
	"fmt"
	"sort"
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
// package is unpacked), keeping each locked version that still fits every range and the kernel. A fresh pick is the
// highest version that fits every requirer, covers kernel with its rangka range, and is not yanked. A fresh pick of
// a yanked version is package_yanked; a range no version meets is package_missing ("butuh kernel" when only the
// kernel range rules versions out).
//
// The result holds only the closure of wants: the caller merges it into its lock. To upgrade a locked unit, the
// caller leaves it out of cur (or asks for a range the locked version does not meet). Picked entries carry
// source index and no key; Sources.Ensure fills in the real source and signer.
func Resolve(idx *Index, cur *Lock, wants []Want, kernel string) (*Resolution, error) {
	picks := map[string]pick{}
	for round := 0; round < maxRounds; round++ {
		needs := map[string][]need{}
		var order []string
		add := func(name, rng, by string) {
			if _, ok := needs[name]; !ok {
				order = append(order, name)
				needs[name] = nil
			}
			if rng != "" {
				needs[name] = append(needs[name], need{rng, by})
			}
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
			} else if meta.Satisfies(kernel, orAny(e.Rangka)) {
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
		if !meta.Satisfies(kernel, orAny(v.Rangka)) {
			continue
		}
		anyKernel = true
		if v.Yanked {
			continue
		}
		if best == nil || meta.CompareVersions(v.Version, best.Version) > 0 {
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

// fits is meta.Satisfies, except that a bare version (1.2.0, or =1.2.0) must be equal.
func fits(version, rng string) bool {
	r := strings.TrimPrefix(strings.TrimSpace(rng), "=")
	if r != "" && versionRe.MatchString(r) {
		return meta.CompareVersions(version, r) == 0
	}
	return meta.Satisfies(version, rng)
}

func orAny(r string) string {
	if r == "" {
		return ">=0"
	}
	return r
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
