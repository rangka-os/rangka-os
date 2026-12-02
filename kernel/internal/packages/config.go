package packages

import (
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// configEdit is the config.rk selection change of a plan, written as a JSON Patch the way the catalogue writes it
// (contract 0036 §4): apps in config.apps, modules in config.modules with a caret range of major.minor.
type configEdit struct {
	hasApps, hasMods bool
	apps             []string
	mods             map[string]any
	appsChanged      bool
	modsAdded        []string
	modsRemoved      []string
	modsRanged       []string
}

func newConfigEdit(reg *meta.Registry) *configEdit {
	c := &configEdit{mods: map[string]any{}}
	var cfg map[string]any
	if reg.Site != nil {
		cfg = reg.Site.Config
	}
	curApps, hasApps := cfg["apps"].([]any)
	curMods, hasMods := cfg["modules"].(map[string]any)
	c.hasApps, c.hasMods = hasApps, hasMods
	if hasApps {
		c.apps = meta.StrList(curApps)
	} else if !hasMods {
		// neither key: the plan's apps (or every app) are installed; writing either key must keep them
		for _, u := range reg.Apps {
			if u.IsApp() && reg.IsInstalled(u.Name) {
				c.apps = append(c.apps, u.Name)
			}
		}
	}
	if c.apps == nil {
		c.apps = []string{}
	}
	for k, v := range curMods {
		c.mods[k] = v
	}
	return c
}

// names reports whether config selects n.
func (c *configEdit) names(n string) bool {
	if _, ok := c.mods[n]; ok {
		return true
	}
	for _, a := range c.apps {
		if a == n {
			return true
		}
	}
	return false
}

func (c *configEdit) add(n, kind, version string) {
	if c.names(n) {
		return
	}
	if kind == meta.KindApp {
		c.apps, c.appsChanged = append(c.apps, n), true
		return
	}
	c.mods[n] = caret(version)
	c.modsAdded = append(c.modsAdded, n)
}

func (c *configEdit) remove(n string) {
	if _, ok := c.mods[n]; ok {
		delete(c.mods, n)
		c.modsRemoved = append(c.modsRemoved, n)
		return
	}
	out := []string{}
	for _, a := range c.apps {
		if a != n {
			out = append(out, a)
		}
	}
	if len(out) != len(c.apps) {
		c.apps, c.appsChanged = out, true
	}
}

// setRange moves a module's config range (0032 §8). An app has no range in config: false, nothing to write.
func (c *configEdit) setRange(n, rng string) bool {
	if cur, ok := c.mods[n]; !ok || cur == rng {
		return false
	}
	c.mods[n] = rng
	c.modsRanged = append(c.modsRanged, n)
	return true
}

// roots are the units config selects after the edit.
func (c *configEdit) roots() []string {
	out := append([]string{}, c.apps...)
	for k := range c.mods {
		out = append(out, k)
	}
	return out
}

func (c *configEdit) patch() []any {
	var patch []any
	if c.appsChanged || (!c.hasApps && !c.hasMods && len(c.modsAdded) > 0) {
		op := "replace"
		if !c.hasApps {
			op = "add"
		}
		patch = append(patch, map[string]any{"op": op, "path": "/apps", "value": c.apps})
	}
	if c.hasMods {
		for _, n := range c.modsAdded {
			patch = append(patch, map[string]any{"op": "add", "path": "/modules/" + n, "value": c.mods[n]})
		}
		for _, n := range c.modsRemoved {
			patch = append(patch, map[string]any{"op": "remove", "path": "/modules/" + n})
		}
		for _, n := range c.modsRanged {
			if _, ok := c.mods[n]; ok {
				patch = append(patch, map[string]any{"op": "replace", "path": "/modules/" + n, "value": c.mods[n]})
			}
		}
	} else if len(c.modsAdded) > 0 {
		patch = append(patch, map[string]any{"op": "add", "path": "/modules", "value": c.mods})
	}
	return patch
}

// caret is the caret range of major.minor ("1.2.3" → "^1.2"), as config.modules writes it (0032).
func caret(v string) string {
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return ">=0.0"
	}
	return "^" + parts[0] + "." + parts[1]
}
