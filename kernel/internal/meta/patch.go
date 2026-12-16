package meta

import (
	"path/filepath"
	"sort"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// Data patches (contract 0134): patches/<name>.rk in a module or an app. A patch is a list of flow steps the kernel
// runs once per seeded org, inside the migration, to bring old records in line with the unit version that ships it
// (split a field, fill a new link). The site has no patches.

// PatchMaxSteps is the most top-level steps a patch may have (patch.json).
const PatchMaxSteps = 50

// PatchRefusedSteps are the flow steps a patch may not use (validator patch_step, contract 0134 §3): they leave the
// migration's transaction or the kernel, pause, run steps not checked as a patch, or move a workflow state.
var PatchRefusedSteps = []string{"notify", "call", "emit", "wait", "approve", "run_flow", "transition", "fx_rate"}

// Patch is one patch file of a unit.
type Patch struct {
	Unit, Name, Since string
	Label             Label
	Steps             []map[string]any
	Key               string // the registry docs key: <unit prefix>/patches/<name>.rk
	Doc               *rk.Doc
	Raw               map[string]any
}

// ID names a patch across units: <unit>/<name>.
func (p *Patch) ID() string { return p.Unit + "/" + p.Name }

func parsePatch(unit, stem, key string, doc *rk.Doc) *Patch {
	raw := asMap(doc.Data)
	if raw == nil {
		raw = map[string]any{}
	}
	p := &Patch{Unit: unit, Name: stem, Since: str(raw, "since"), Label: label(raw["label"]), Key: key, Doc: doc, Raw: raw}
	for _, s := range asList(raw["steps"]) {
		if sm := asMap(s); sm != nil {
			p.Steps = append(p.Steps, sm)
		}
	}
	return p
}

// loadPatches reads dir/patches/*.rk of a unit.
func (r *Registry) loadPatches(ld *loader, a *App) {
	for _, e := range rk.ListDir(filepath.Join(a.Dir, "patches")) {
		if d := ld.load(e.Path); d != nil {
			key := a.DocKey("patches/" + e.Stem + ".rk")
			r.patchFiles = append(r.patchFiles, parsePatch(a.Name, e.Stem, key, d))
			r.Docs[key] = d
		}
	}
}

// PatchFiles lists every loaded patch file, installed or not, in unit then file order.
func (r *Registry) PatchFiles() []*Patch { return r.patchFiles }

// Patches lists the patches the kernel runs, in run order (contract 0134 §2): the installed, attached units, each
// after the units it requires (requires, and an app's modules), ties by name; in a unit by since, then name. A patch
// whose name is not its file name, or whose since is not a version, is left out (the validator reports it).
func (r *Registry) Patches() []*Patch {
	by := map[string][]*Patch{}
	for _, p := range r.patchFiles {
		a := r.App[p.Unit]
		if a == nil || a.Kind == KindSite || a.Detached || !r.IsInstalled(p.Unit) {
			continue
		}
		if got, _ := p.Raw["name"].(string); got != p.Name {
			continue
		}
		if _, ok := parseVersion(p.Since); !ok {
			continue
		}
		by[p.Unit] = append(by[p.Unit], p)
	}
	var out []*Patch
	for _, u := range r.UnitOrder() {
		list := by[u]
		sort.SliceStable(list, func(i, j int) bool {
			if c := CompareVersions(list[i].Since, list[j].Since); c != 0 {
				return c < 0
			}
			return list[i].Name < list[j].Name
		})
		out = append(out, list...)
	}
	return out
}

// UnitOrder lists the installed units so that each comes after the units it requires (requires, an app's modules),
// ties broken by name. A cycle (the validator reports it) is broken at the first name.
func (r *Registry) UnitOrder() []string {
	var names []string
	for _, a := range r.Apps {
		if a.Kind != KindSite && r.IsInstalled(a.Name) {
			names = append(names, a.Name)
		}
	}
	sort.Strings(names)
	done, busy := map[string]bool{}, map[string]bool{}
	var out []string
	var visit func(n string)
	visit = func(n string) {
		if done[n] || busy[n] {
			return
		}
		busy[n] = true
		if a := r.App[n]; a != nil {
			var deps []string
			for _, m := range []map[string]any{a.Requires, a.Modules} {
				for d := range m {
					if r.App[d] != nil && r.IsInstalled(d) {
						deps = append(deps, d)
					}
				}
			}
			sort.Strings(deps)
			for _, d := range deps {
				visit(d)
			}
		}
		busy[n] = false
		done[n] = true
		out = append(out, n)
	}
	for _, n := range names {
		visit(n)
	}
	return out
}

// PatchOwns reports whether a patch of unit may write model: the unit's own model, or for an app one of its
// modules' (contract 0134 §3).
func (r *Registry) PatchOwns(unit, model string) bool {
	m := r.Models[model]
	a := r.App[unit]
	if m == nil || a == nil {
		return false
	}
	if m.App == unit {
		return true
	}
	_, ok := a.Modules[m.App]
	return ok
}
