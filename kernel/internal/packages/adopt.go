package packages

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Adopting forked projects (contract 0004 §10): a directory unit whose tree equals an official version moves into
// the lock, and its copy is deleted in the same change set, so the result never holds both (package_shadowed). An
// edited copy stays a directory unit; the report lists its edits against the nearest official version so the owner
// can move them into custom/ overlays and adopt again.

// AdoptReport is what Adopt found.
type AdoptReport struct {
	Adopted []AdoptedUnit `json:"adopted"` // tree equals an official version
	Edited  []EditedUnit  `json:"edited"`  // stays a directory unit
}

// AdoptedUnit is a copy the change set replaces with the official package. Leftovers are the copy's files a change
// set cannot delete (change sets write .rk unit files only: README.md, print templates, imports, data_steps.rk): they
// stay on disk, inert once the unit file is gone, until the operator runs `rangka install --adopt --clean`.
type AdoptedUnit struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	Version   string   `json:"version"`
	Tree      string   `json:"tree"`
	Leftovers []string `json:"leftovers,omitempty"`
}

// EditedUnit is a copy whose tree matches no official version. Nearest is the official version sharing the most
// file hashes (the highest on a tie); "" when no official version could be read, with Note saying why.
type EditedUnit struct {
	Name    string     `json:"name"`
	Nearest string     `json:"nearest"`
	Files   []FileDiff `json:"files"`
	Note    string     `json:"note,omitempty"`
}

// FileDiff is one file of an edited copy against Nearest: added, removed or changed. Diff is a unified diff for a
// changed .rk file. Suggest names the overlay that carries the edit, or says it needs a change set by hand.
type FileDiff struct {
	Path    string `json:"path"`
	Change  string `json:"change"` // added | removed | changed
	Diff    string `json:"diff,omitempty"`
	Suggest string `json:"suggest"`
}

const manualSuggest = "perlu change set manual"

// maxNearestFetch caps the versions an edited copy's nearest-version search downloads (after the cached and bundled
// ones); the report's Note says when the cap cut the search short.
const maxNearestFetch = 5

// TreeOfDir is the tree a package built from dir would pin, with its files: the same path, type and size rules,
// archive paths (unit/…) and TreeHash as pkg.Build.
func TreeOfDir(dir string) (string, []pkg.File, error) {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", nil, err
	}
	files, _, err := pkg.UnitFiles(real)
	if err != nil {
		return "", nil, err
	}
	return pkg.TreeHash(files), files, nil
}

// Adopt computes each directory unit's tree, matches it against the official versions (the index and the bundle;
// offline or request-only, only what the cache and the bundle hold) and proposes one change set: a replace of
// rangka.lock adding every matching unit, plus a delete op, pinned to the file's text, for each unit file of each
// adopted copy. config.rk does not change. The change set stops at previewed. Without a match the report comes back
// with no change set.
func (p *Planner) Adopt(ctx context.Context, a changeset.Actor) (*AdoptReport, *changeset.ChangeSet, error) {
	if err := p.canPropose(ctx, a); err != nil {
		return nil, nil, err
	}
	src, err := p.sources()
	if err != nil {
		return nil, nil, err
	}
	cur, base, err := p.liveLock()
	if err != nil {
		return nil, nil, err
	}
	reg := p.reg()
	if reg == nil {
		return nil, nil, errors.New("packages: no registry")
	}
	idx, err := src.Index()
	if err != nil {
		return nil, nil, p.fail(err)
	}
	deletable, err := p.opPathRule()
	if err != nil {
		return nil, nil, err
	}
	next := cur.Clone()
	if next.Units == nil {
		next.Units = map[string]pkg.LockUnit{}
	}
	if next.Detached == nil {
		next.Detached = map[string]pkg.DetachedUnit{}
	}
	rep := &AdoptReport{Adopted: []AdoptedUnit{}, Edited: []EditedUnit{}}
	var deletes []any
	var titles []string
	apps := append([]*meta.App(nil), reg.Apps...)
	sort.Slice(apps, func(i, j int) bool { return apps[i].Name < apps[j].Name })
	for _, ap := range apps {
		if ap.Source != meta.SourceDirectory {
			continue
		}
		if _, ok := cur.Units[ap.Name]; ok {
			continue
		}
		if _, ok := cur.Detached[ap.Name]; ok {
			continue
		}
		_, versions, err := src.Versions(ap.Name)
		if err != nil {
			return nil, nil, p.fail(err)
		}
		if len(versions) == 0 { // the company's own unit: nothing official to adopt
			continue
		}
		tree, files, terr := TreeOfDir(ap.Dir)
		if terr != nil {
			rep.Edited = append(rep.Edited, EditedUnit{Name: ap.Name, Files: []FileDiff{},
				Note: fmt.Sprintf("Folder %s tidak bisa dibandingkan dengan paket resmi: %v", ap.Prefix, terr)})
			continue
		}
		m, lu, stepsDiff, err := p.matchTree(ctx, src, ap, tree, versions)
		if err != nil {
			return nil, nil, err
		}
		if m == nil {
			rep.Edited = append(rep.Edited, p.edited(ctx, src, ap, files, versions))
			continue
		}
		if stepsDiff != nil {
			rep.Edited = append(rep.Edited, EditedUnit{Name: ap.Name, Nearest: m.Version, Files: []FileDiff{*stepsDiff}})
			continue
		}
		ops, left, err := copyDeletes(ap, deletable)
		if err != nil {
			return nil, nil, err
		}
		deletes = append(deletes, ops...)
		next.Units[ap.Name] = lu
		rep.Adopted = append(rep.Adopted, AdoptedUnit{Name: ap.Name, Kind: m.Kind, Version: m.Version, Tree: m.Tree, Leftovers: left})
		title := ap.Name
		if t := ap.Title.Text(); t != "" {
			title = t
		}
		titles = append(titles, fmt.Sprintf("Pindahkan %s ke paket %s", title, m.Version))
	}
	if len(rep.Adopted) == 0 {
		return rep, nil, nil
	}
	if idx != nil {
		next.Index = pkg.LockIndex{URL: src.IndexURL, Serial: idx.Serial}
	}
	if err := next.Validate(); err != nil {
		return nil, nil, refuse(422, "bad_lock", "%v", err)
	}
	ops := append([]any{lockOp(next, base)}, deletes...)
	cs, err := p.propose(ctx, a, strings.Join(titles, "; "), "Dari rangka install --adopt", ops)
	if err != nil {
		return nil, nil, err
	}
	return rep, cs, nil
}

// matchTree picks the official version a copy with this tree becomes: among the versions whose tree is the copy's,
// the newest whose data steps match the copy's data_steps.rk and whose rangka range fits this kernel; else the newest
// whose data steps match (the preview then reports kernel_too_old); else, with stepsDiff set, the newest, so the copy
// is reported as edited. m is nil when no version has the tree.
func (p *Planner) matchTree(ctx context.Context, src *pkg.Sources, ap *meta.App, tree string, versions []pkg.IndexVersion) (m *pkg.Manifest, lu pkg.LockUnit, stepsDiff *FileDiff, err error) {
	type cand struct {
		m  *pkg.Manifest
		lu pkg.LockUnit
	}
	var stepsOK []cand
	var first *cand
	for _, v := range versions { // newest first
		if v.Tree != tree {
			continue
		}
		vm, vlu, err := src.Ensure(ctx, ap.Name, v.Version)
		if err != nil {
			return nil, pkg.LockUnit{}, nil, p.fail(err)
		}
		if vm.Tree != tree {
			return nil, pkg.LockUnit{}, nil, refuse(422, pkg.CodeMismatch, "%s %s: tree paket %s, salinan %s", ap.Name, v.Version, vm.Tree, tree)
		}
		c := cand{vm, vlu}
		if first == nil {
			first = &c
		}
		if dataStepsDiff(ap.Dir, vm) != nil {
			continue
		}
		if fits, ferr := pkg.KernelFits(p.Kernel, vm.Rangka); ferr == nil && fits {
			return vm, vlu, nil, nil
		}
		stepsOK = append(stepsOK, c)
	}
	switch {
	case len(stepsOK) > 0:
		return stepsOK[0].m, stepsOK[0].lu, nil, nil
	case first != nil:
		return first.m, first.lu, dataStepsDiff(ap.Dir, first.m), nil
	}
	return nil, pkg.LockUnit{}, nil, nil
}

// opPathRule is the change-set op path pattern (schema changeset.json, ops[].path): which files of a copy a change
// set may delete. Read from the schema so the two never drift apart.
func (p *Planner) opPathRule() (*regexp.Regexp, error) {
	set := p.Schemas
	if set == nil {
		set = schema.Embedded()
	}
	raw := meta.AsMap(set.Raw("changeset"))
	path := meta.AsMap(meta.AsMap(meta.AsMap(meta.AsMap(meta.AsMap(raw["properties"])["ops"])["items"])["properties"])["path"])
	pat, _ := path["pattern"].(string)
	if pat == "" {
		return nil, errors.New("packages: changeset schema has no ops path pattern")
	}
	return regexp.Compile(pat)
}

// copyDeletes is a delete op (with base) for every file of the copy a change set may write, and the copy's other
// files, relative to its folder.
func copyDeletes(ap *meta.App, deletable *regexp.Regexp) (ops []any, leftovers []string, err error) {
	root, err := filepath.EvalSymlinks(ap.Dir)
	if err != nil {
		return nil, nil, err
	}
	err = filepath.WalkDir(root, func(fn string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, fn)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		path := ap.Prefix + "/" + rel
		if !d.Type().IsRegular() || !deletable.MatchString(path) {
			leftovers = append(leftovers, rel)
			return nil
		}
		b, err := os.ReadFile(fn)
		if err != nil {
			return err
		}
		ops = append(ops, map[string]any{"op": "delete", "path": path, "base": store.FileHash(string(b))})
		return nil
	})
	sort.Strings(leftovers)
	return ops, leftovers, err
}

// dataSteps reads a unit source's data_steps.rk as pkg.Build does; nil, nil without one.
func dataSteps(dir string) ([]meta.DataStep, bool, error) {
	fn := filepath.Join(dir, "data_steps.rk")
	if _, err := os.Lstat(fn); errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	d, err := rk.Load(fn)
	if err != nil {
		return nil, true, err
	}
	b, err := json.Marshal(meta.AsMap(d.Data)["data_steps"])
	if err != nil {
		return nil, true, err
	}
	var steps []meta.DataStep
	if err := json.Unmarshal(b, &steps); err != nil {
		return nil, true, err
	}
	return steps, true, nil
}

// dataStepsDiff compares a copy's data_steps.rk (which is not part of the tree; Build moves it into the manifest)
// with the official manifest's data steps. A copy without one does not differ: the package's unit/ folder has none.
func dataStepsDiff(dir string, m *pkg.Manifest) *FileDiff {
	steps, ok, err := dataSteps(dir)
	if !ok {
		return nil
	}
	if err == nil {
		a, _ := json.Marshal(steps)
		b, _ := json.Marshal(m.DataSteps)
		if len(steps) == 0 && len(m.DataSteps) == 0 || string(a) == string(b) {
			return nil
		}
	}
	return &FileDiff{Path: "data_steps.rk", Change: "changed", Suggest: manualSuggest + ": langkah data salinan berbeda dari paket resmi"}
}

// edited compares a copy with the official versions it can read and reports the files that differ from the nearest
// one. Every version the cache or the bundle holds is scored; then, unless offline or request-only, at most
// maxNearestFetch of the newest others are downloaded (Note says when that cap cut the search short). A version it
// cannot read is skipped.
func (p *Planner) edited(ctx context.Context, src *pkg.Sources, ap *meta.App, files []pkg.File, versions []pkg.IndexVersion) EditedUnit {
	local := map[string]string{}
	for _, f := range files {
		local[f.Path] = f.SHA256
	}
	// what the cache and the bundle hold first; then at most maxNearestFetch of the newest others from the network
	// (never offline or request-only)
	offline := *src
	offline.Offline = true
	var read []*pkg.Manifest
	var pending []pkg.IndexVersion
	for _, v := range versions { // newest first
		if m, _, err := offline.Ensure(ctx, ap.Name, v.Version); err == nil {
			read = append(read, m)
		} else {
			pending = append(pending, v)
		}
	}
	capped := false
	if !src.Offline && !src.RequestOnly {
		if len(pending) > maxNearestFetch {
			pending, capped = pending[:maxNearestFetch], true
		}
		for _, v := range pending {
			if m, _, err := src.Ensure(ctx, ap.Name, v.Version); err == nil {
				read = append(read, m)
			}
		}
	}
	var best *pkg.Manifest
	bestShared := -1
	for _, m := range read {
		shared := 0
		for _, f := range m.Files {
			if local[f.Path] == f.SHA256 {
				shared++
			}
		}
		if shared > bestShared || shared == bestShared && meta.CompareVersions(m.Version, best.Version) > 0 {
			best, bestShared = m, shared
		}
	}
	eu := EditedUnit{Name: ap.Name, Files: []FileDiff{}}
	if capped {
		eu.Note = fmt.Sprintf("Pencarian dibatasi: selain yang ada di cache dan bundel, hanya %d versi terbaru yang diunduh untuk dibandingkan", maxNearestFetch)
	}
	if best == nil {
		eu.Note = strings.TrimSpace(eu.Note + " " + fmt.Sprintf("Tidak ada versi resmi %s yang bisa dibaca (cache, bundel atau indeks) untuk dibandingkan", ap.Name))
		return eu
	}
	eu.Nearest = best.Version
	offDir := src.Cache.UnitDir(ap.Name, best.Version, best.Tree)
	official := map[string]string{}
	for _, f := range best.Files {
		official[f.Path] = f.SHA256
	}
	paths := map[string]bool{}
	for k := range local {
		paths[k] = true
	}
	for k := range official {
		paths[k] = true
	}
	for _, ap2 := range sortedKeys(paths) {
		rel := strings.TrimPrefix(ap2, "unit/")
		lsum, inLocal := local[ap2]
		osum, inOff := official[ap2]
		var fd FileDiff
		switch {
		case inLocal && !inOff:
			fd = FileDiff{Path: rel, Change: "added", Suggest: manualSuggest}
		case !inLocal && inOff:
			fd = FileDiff{Path: rel, Change: "removed", Suggest: manualSuggest}
		case lsum != osum:
			fd = FileDiff{Path: rel, Change: "changed", Suggest: manualSuggest}
			if strings.HasSuffix(rel, ".rk") {
				before, _ := os.ReadFile(filepath.Join(offDir, filepath.FromSlash(ap2)))
				after, _ := os.ReadFile(filepath.Join(ap.Dir, filepath.FromSlash(rel)))
				fd.Diff = unifiedDiff(ap.Name+" "+best.Version+"/"+rel, ap.Prefix+"/"+rel, string(before), string(after))
				fd.Suggest = suggest(rel, before, after)
			}
		default:
			continue
		}
		eu.Files = append(eu.Files, fd)
	}
	if d := dataStepsDiff(ap.Dir, best); d != nil {
		eu.Files = append(eu.Files, *d)
	}
	return eu
}

// suggest names the overlay (custom/<model>.rk, contract 0015) that carries a model file's edits: the model's label,
// field labels, added fields, added select options, views (form layout, list and kanban columns) and added rules or
// approvals. Any other edit needs a change set by hand.
func suggest(rel string, before, after []byte) string {
	dir, file := filepath.Split(rel)
	if dir != "models/" {
		return manualSuggest
	}
	model := strings.TrimSuffix(file, ".rk")
	od, err1 := rk.LoadBytes(rel, before)
	ld, err2 := rk.LoadBytes(rel, after)
	if err1 != nil || err2 != nil {
		return manualSuggest
	}
	keys, why := overlayKeys(meta.AsMap(od.Data), meta.AsMap(ld.Data))
	if why != "" {
		return manualSuggest + ": " + why
	}
	if len(keys) == 0 {
		return manualSuggest
	}
	return fmt.Sprintf("pindahkan ke overlay custom/%s.rk (model: %s): %s", model, model, strings.Join(keys, ", "))
}

// overlayKeys lists the overlay keys that turn off into loc, or why no overlay can.
func overlayKeys(off, loc map[string]any) ([]string, string) {
	var keys []string
	all := map[string]bool{}
	for k := range off {
		all[k] = true
	}
	for k := range loc {
		all[k] = true
	}
	for _, k := range sortedKeys(all) {
		if reflect.DeepEqual(off[k], loc[k]) {
			continue
		}
		switch k {
		case "label":
			keys = append(keys, "label")
		case "fields":
			fk, why := fieldKeys(meta.AsList(off[k]), meta.AsList(loc[k]))
			if why != "" {
				return nil, why
			}
			keys = append(keys, fk...)
		case "views":
			if why := viewsOverlayable(meta.AsMap(off[k]), meta.AsMap(loc[k])); why != "" {
				return nil, why
			}
			keys = append(keys, "views")
		case "rules", "approvals":
			o, l := meta.AsList(off[k]), meta.AsList(loc[k])
			if len(l) < len(o) || !reflect.DeepEqual(o, l[:len(o)]) {
				return nil, k + " diubah atau dihapus (overlay hanya menambah)"
			}
			keys = append(keys, k)
		default:
			return nil, "kunci " + k + " berubah"
		}
	}
	return keys, ""
}

func fieldKeys(off, loc []any) ([]string, string) {
	byName := func(l []any) (map[string]map[string]any, []string) {
		m := map[string]map[string]any{}
		var order []string
		for _, f := range l {
			fm := meta.AsMap(f)
			n, _ := fm["name"].(string)
			m[n] = fm
			order = append(order, n)
		}
		return m, order
	}
	om, oorder := byName(off)
	lm, lorder := byName(loc)
	var keys []string
	var kept []string
	for _, n := range lorder {
		if _, ok := om[n]; ok {
			kept = append(kept, n)
		}
	}
	for _, n := range oorder {
		if _, ok := lm[n]; !ok {
			return nil, "field " + n + " dihapus"
		}
	}
	if !reflect.DeepEqual(kept, oorder) {
		return nil, "urutan field berubah"
	}
	for _, n := range lorder {
		of, ok := om[n]
		lf := lm[n]
		if !ok {
			keys = append(keys, "fields."+n)
			continue
		}
		for _, attr := range sortedKeys(unionKeys(of, lf)) {
			if reflect.DeepEqual(of[attr], lf[attr]) {
				continue
			}
			switch attr {
			case "label":
				keys = append(keys, "labels."+n)
			case "options":
				o, l := meta.AsList(of[attr]), meta.AsList(lf[attr])
				if of["type"] != "select" || len(l) < len(o) || !reflect.DeepEqual(o, l[:len(o)]) {
					return nil, "pilihan field " + n + " diubah atau dihapus (overlay hanya menambah)"
				}
				keys = append(keys, "options."+n)
			default:
				return nil, "field " + n + ": " + attr + " berubah"
			}
		}
	}
	return keys, ""
}

// viewsOverlayable: an overlay replaces the form layout and the list and kanban columns; nothing else of views.
func viewsOverlayable(off, loc map[string]any) string {
	replaceable := map[string]string{"form": "layout", "list": "columns", "kanban": "columns"}
	for _, v := range sortedKeys(unionKeys(off, loc)) {
		o, l := meta.AsMap(off[v]), meta.AsMap(loc[v])
		key, ok := replaceable[v]
		if !ok {
			if !reflect.DeepEqual(off[v], loc[v]) {
				return "tampilan " + v + " berubah"
			}
			continue
		}
		if (o == nil) != (l == nil) && v != "form" {
			return "tampilan " + v + " ditambah atau dihapus"
		}
		for _, k := range sortedKeys(unionKeys(o, l)) {
			if k != key && !reflect.DeepEqual(o[k], l[k]) {
				return "tampilan " + v + "." + k + " berubah"
			}
		}
	}
	return ""
}

func unionKeys(a, b map[string]any) map[string]bool {
	out := map[string]bool{}
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

// ---------- leftovers

// Leftover is the rest of an adopted copy once its change set is applied: files a change set cannot delete. Remove
// are byte-equal to the locked package's own files; Keep are not in the package (or differ), so they are the
// company's and stay.
type Leftover struct {
	Unit   string   `json:"unit"`
	Dir    string   `json:"dir"`
	Cache  string   `json:"cache"` // the locked package's unit/ folder in the cache, where Remove can be copied back from
	Remove []string `json:"remove"`
	Keep   []string `json:"keep"`
}

// Leftovers lists, for each unit the live lock pins (installed or detached), what is left of a directory copy of the
// same name under the apps or modules directory. A copy that still has its unit file is refused: the adopt change set
// is not applied (the site would not load: package_shadowed).
func (p *Planner) Leftovers() ([]Leftover, error) {
	cur, _, err := p.liveLock()
	if err != nil {
		return nil, err
	}
	reg := p.reg()
	if reg == nil {
		return nil, errors.New("packages: no registry")
	}
	src, err := p.sources()
	if err != nil {
		return nil, err
	}
	cache := cacheOf(src)
	units := map[string]pkg.LockUnit{}
	for n, u := range cur.Units {
		units[n] = u
	}
	for n, d := range cur.Detached {
		units[n] = d.LockUnit
	}
	var out []Leftover
	for _, n := range sortedKeys(units) {
		for _, root := range []string{reg.ModulesDir, reg.AppsDir} {
			if root == "" {
				continue
			}
			dir := filepath.Join(root, n)
			if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
				continue
			}
			if rk.Find(dir, "module") != "" || rk.Find(dir, "app") != "" {
				return nil, refuse(409, "adopt_not_applied", "%s masih punya berkas unit; terapkan dulu change set adopsinya di Console", dir)
			}
			m, _, err := cache.Check(n, units[n])
			if err != nil {
				return nil, p.fail(err)
			}
			l, err := leftoverOf(n, dir, m)
			if err != nil {
				return nil, err
			}
			l.Cache = filepath.Join(cache.UnitDir(n, units[n].Version, units[n].Tree), "unit")
			out = append(out, l)
		}
	}
	return out, nil
}

func leftoverOf(name, dir string, m *pkg.Manifest) (Leftover, error) {
	l := Leftover{Unit: name, Dir: dir, Remove: []string{}, Keep: []string{}}
	sums := map[string]string{}
	for _, f := range m.Files {
		sums[f.Path] = f.SHA256
	}
	err := filepath.WalkDir(dir, func(fn string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, fn)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !d.Type().IsRegular() {
			l.Keep = append(l.Keep, rel)
			return nil
		}
		if rel == "data_steps.rk" {
			if dataStepsDiff(dir, m) == nil {
				l.Remove = append(l.Remove, rel)
			} else {
				l.Keep = append(l.Keep, rel)
			}
			return nil
		}
		b, rerr := os.ReadFile(fn)
		sum := sha256.Sum256(b)
		if rerr == nil && sums["unit/"+rel] == hex.EncodeToString(sum[:]) {
			l.Remove = append(l.Remove, rel)
		} else {
			l.Keep = append(l.Keep, rel)
		}
		return nil
	})
	sort.Strings(l.Remove)
	sort.Strings(l.Keep)
	return l, err
}

// RemoveLeftovers deletes l.Remove under l.Dir, then every directory left empty, l.Dir included. It is the operator
// step after an adopt change set is applied (`rangka install --adopt --clean`); Keep is never touched.
func RemoveLeftovers(l Leftover) error {
	for _, rel := range l.Remove {
		clean := filepath.Clean(filepath.FromSlash(rel))
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return fmt.Errorf("packages: leftover path %q escapes %s", rel, l.Dir)
		}
		if err := os.Remove(filepath.Join(l.Dir, clean)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return pruneEmpty(l.Dir)
}

// pruneEmpty removes the empty directories under dir, deepest first, and dir itself when it ends up empty.
func pruneEmpty(dir string) error {
	var dirs []string
	err := filepath.WalkDir(dir, func(fn string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			dirs = append(dirs, fn)
		}
		return nil
	})
	if err != nil {
		return err
	}
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, d := range dirs {
		if ents, err := os.ReadDir(d); err == nil && len(ents) == 0 {
			if err := os.Remove(d); err != nil {
				return err
			}
		}
	}
	return nil
}
