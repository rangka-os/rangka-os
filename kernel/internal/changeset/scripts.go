package changeset

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Sandboxed scripts in change sets (contract 0108 §2): a script is two files, scripts/<name>.rk and
// scripts/<name>.js, in the site or a unit. Adding, changing or removing either is high risk; the preview asks the
// kernel's own QuickJS build whether each changed script compiles; an applied change set that touches a script turns
// it on again where the owner had switched it off.

// scriptPathRe matches a script file of the site, a module or an app.
var scriptPathRe = regexp.MustCompile(`^(?:(?:apps|modules)/[a-z0-9_]+/)?scripts/([a-z0-9_]+)\.(rk|js)$`)

// ScriptPath reports whether p is a script's manifest or code, and the script's name.
func ScriptPath(p string) (name string, ok bool) {
	m := scriptPathRe.FindStringSubmatch(p)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// isScriptCode reports a script's .js: its text is code, not .rk, so a patch op cannot apply to it.
func isScriptCode(p string) bool {
	m := scriptPathRe.FindStringSubmatch(p)
	return m != nil && m[2] == "js"
}

// touchedScripts lists the names of the scripts whose files the ops write, sorted.
func touchedScripts(ops []Op) []string {
	seen := map[string]bool{}
	var out []string
	for _, op := range ops {
		if n, ok := ScriptPath(op.Path); ok && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// scriptItems compiles every script of reg whose files the change set writes with the kernel's QuickJS build
// (contract 0108 §2): the validators' lexical check finds what a reviewer sees at a glance, this one the rest of
// the grammar. A script that does not compile is a script_compile error.
func (s *Service) scriptItems(reg *meta.Registry, files map[string]*string) []meta.Item {
	if s.ScriptCheck == nil || reg == nil {
		return nil
	}
	var out []meta.Item
	for _, sc := range reg.Scripts() {
		_, rk := files[sc.Key]
		_, js := files[sc.JSKey]
		if !rk && !js || !sc.HasSource {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		line, msg, err := s.ScriptCheck(ctx, sc.Source)
		cancel()
		if err != nil {
			out = append(out, meta.Item{Level: "error", File: sc.JSKey, Pos: "1:1", Where: "(code)", Code: "script_compile",
				Message: "the kernel could not compile the script: " + err.Error()})
			continue
		}
		if msg != "" {
			out = append(out, meta.Item{Level: "error", File: sc.JSKey, Pos: fmt.Sprintf("%d:1", max(line, 1)), Where: "(code)", Code: "script_compile",
				Message: "QuickJS: " + msg + " (contract 0108 §2)"})
		}
	}
	return out
}

// enableTouchedScripts turns on again, in the change set's org (every org for an installation-wide one), the scripts
// whose files an applied change set wrote: switching a script back on takes a reviewed change set (contract 0108 §6).
func (s *Service) enableTouchedScripts(ctx context.Context, cs *ChangeSet, a Actor) error {
	names := touchedScripts(cs.Ops)
	if len(names) == 0 || s.DB == nil {
		return nil
	}
	ctx = pg.WithOrg(ctx, cs.Org)
	on, err := store.EnableScripts(ctx, s.DB, cs.Org, names)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range on {
		errs = append(errs, store.Audit(pg.WithOrg(ctx, p[0]), s.DB, p[0], a.ID, "script.enabled", "script/"+p[1],
			"script "+p[1]+" turned on again by change set "+cs.ID, map[string]any{"changeset": cs.ID}))
	}
	return errors.Join(errs...)
}
