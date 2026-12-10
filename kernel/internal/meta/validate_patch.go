package meta

import "fmt"

// Contract 0134: data patches. Mirrors rangka_validate.py check_patches.

// validatePatches checks every patch file of a module or an app: its schema, its name against the file name, its
// since against the unit's version, the steps a patch may not use and the models it may create, then the flow step
// checks every flow gets.
func (v *validator) validatePatches() {
	all := v.allModels()
	for _, pt := range v.reg.patchFiles {
		if v.skip(pt.Unit) {
			continue
		}
		p := pt.Doc.Path
		v.schemaErr("patch", pt.Doc)
		d, ok := pt.Doc.Data.(map[string]any)
		if !ok {
			continue
		}
		if got, ok := d["name"].(string); !ok || got != pt.Name {
			v.rep.extra("error", p, "name", "name_mismatch", fmt.Sprintf(`patch name "%s" must match the file name "%s"`, pyStr(d["name"]), pt.Name))
		}
		if a := v.reg.App[pt.Unit]; a != nil {
			since, sok := parseVersion(d["since"])
			ver, vok := parseVersion(a.Raw["version"])
			if sok && vok && lessVersion(ver, since) {
				v.rep.extra("error", p, "since", "patch_since", fmt.Sprintf(`since %s is above %s's version %s; a patch names the version that ships it (contract 0134 §1)`,
					pyStr(d["since"]), pt.Unit, pyStr(a.Raw["version"])))
			}
		}
		v.patchSteps(p, pt.Unit, "steps", d["steps"], all)
		v.conditionalAs(p, d["steps"])
		v.steps(p, "steps", d["steps"], all)
	}
}

// patchSteps reports the steps a patch may not use (patch_step) and a create of a model the unit does not own
// (patch_model), at any depth.
func (v *validator) patchSteps(p, unit, at string, steps any, all map[string]vis) {
	for i, sv := range asList(steps) {
		st, ok := sv.(map[string]any)
		if !ok {
			continue
		}
		w := fmt.Sprintf("%s/%d", at, i)
		for _, k := range PatchRefusedSteps {
			if _, has := st[k]; has {
				v.rep.extra("error", p, w+"/"+k, "patch_step", fmt.Sprintf("a patch cannot use %s: it runs inside the migration, once per organisation, and writes only records (contract 0134 §3)", k))
			}
		}
		if mn, ok := st["create"].(string); ok {
			if x, exists := all[mn]; exists && !v.patchOwns(unit, x.app) {
				v.rep.extra("error", p, w+"/create", "patch_model", fmt.Sprintf(`"%s" is a model of %s; a patch of %s writes only its own unit's models (contract 0134 §3)`, mn, x.app, unit))
			}
		}
		for _, k := range []string{"then", "else", "do", "on_fail"} {
			v.patchSteps(p, unit, w+"/"+k, st[k], all)
		}
	}
}

// patchOwns reports whether a patch of unit may write the models of unit owner: its own, or for an app its modules'.
func (v *validator) patchOwns(unit, owner string) bool {
	if owner == unit {
		return true
	}
	a := v.reg.App[unit]
	if a == nil {
		return false
	}
	_, ok := a.Modules[owner]
	return ok
}
