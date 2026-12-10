package changeset

import (
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// overrideDisplayKeys are the overrides that only change how a field is shown (contract 0126 §5): low risk.
var overrideDisplayKeys = map[string]bool{"label": true, "help": true, "in_list": true}

// assessOverrides rates an overlay's overrides of the app's field properties (contract 0126 §5), per field whose
// overrides change: only label, help or in_list is low; required, hidden, read_only or default is high on a money,
// stock or otherwise locked field, on a field some roles may not change or see, and on a submittable model, and
// medium elsewhere. target is the app's model file; a name it lacks is the overlay's own field.
func assessOverrides(a *Assessment, p string, old, nw, target map[string]any, submittable bool) {
	oo, no := meta.AsMap(old["overrides"]), meta.AsMap(nw["overrides"])
	if reflect.DeepEqual(normalize(oo), normalize(no)) {
		return
	}
	base, _ := fieldsByName(target)
	own, _ := fieldsByName(nw)
	all := map[string]map[string]any{}
	for n, f := range own {
		all[n] = f
	}
	for n, f := range base {
		all[n] = f
	}
	names := map[string]bool{}
	for n := range oo {
		names[n] = true
	}
	for n := range no {
		names[n] = true
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)
	model := strings.TrimSuffix(strings.TrimPrefix(p, "custom/"), ".rk")
	for _, fn := range sorted {
		was, now := meta.AsMap(oo[fn]), meta.AsMap(no[fn])
		if reflect.DeepEqual(normalize(was), normalize(now)) {
			continue
		}
		var keys []string
		display := true
		for _, k := range []string{"default", "help", "hidden", "in_list", "label", "personal", "read_only", "required"} {
			if !reflect.DeepEqual(normalize(was[k]), normalize(now[k])) {
				keys = append(keys, k)
				display = display && overrideDisplayKeys[k]
			}
		}
		if len(keys) == 0 {
			continue
		}
		what := strings.Join(keys, ", ")
		f := all[fn]
		switch {
		case display:
			a.raise("low", fmt.Sprintf("changes how field %s of %s is shown (%s)", fn, model, what))
		case f != nil && meta.LockReason(fn, all) != "":
			a.raise("high", fmt.Sprintf("overrides locked field %s of %s (%s) [%s]", fn, model, what, meta.LockReason(fn, all)))
		case f != nil && roleLimited(f):
			a.raise("high", fmt.Sprintf("overrides field %s of %s, which some roles may not change or see (%s)", fn, model, what))
		case submittable:
			a.raise("high", fmt.Sprintf("overrides field %s of a submittable model %s (%s)", fn, model, what))
		default:
			a.raise("medium", fmt.Sprintf("overrides field %s of %s (%s)", fn, model, what))
		}
	}
}

// assessOverrideCopies rates an override's default as assessCopies rates a field's (audit flow-locked F2): a default
// that reads a field hidden from some roles into a field those roles see is high.
func assessOverrideCopies(a *Assessment, p, model string, old, nw, target map[string]any, env Env) {
	if model == "" {
		return
	}
	oo, no := meta.AsMap(old["overrides"]), meta.AsMap(nw["overrides"])
	base, _ := fieldsByName(target)
	own, _ := fieldsByName(nw)
	for _, fn := range sortedKeysAny(no) {
		expr, ok := meta.AsMap(no[fn])["default"].(string)
		if !ok || reflect.DeepEqual(normalize(meta.AsMap(oo[fn])["default"]), expr) {
			continue
		}
		fd := base[fn]
		if fd == nil {
			fd = own[fn]
		}
		for _, src := range hiddenReadsIn(expr, nil, model, own, env) {
			if src.path != fn && !coversHidden(fd, src.hidden) {
				a.raise("high", fmt.Sprintf("field %s of %s copies %s (hidden from some roles) through its default override", fn, p, src.path))
			}
		}
	}
}
