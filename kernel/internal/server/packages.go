package server

import (
	"log/slog"
	"maps"
	"slices"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// packageWarnings reads <site>/rangka.lock for /system/status (contract 0004 §2, §8): the units recorded
// signed: false, and the units whose pinned version the cached or bundled index marks yanked. It never uses the
// network; without a lock both are empty.
func (c Config) packageWarnings() (unsigned, yanked []string) {
	unsigned, yanked = []string{}, []string{}
	if c.SiteDir == "" {
		return
	}
	l, err := pkg.ReadLock(c.SiteDir, c.Schemas)
	if err != nil || (len(l.Units) == 0 && len(l.Detached) == 0) {
		return
	}
	unsigned = unsignedUnits(l)
	dir := c.PackagesDir
	if dir == "" {
		dir = pkg.DefaultDir(c.SiteDir)
	}
	keys, err := pkg.SiteKeys(c.SiteDir)
	if err != nil {
		return
	}
	src := &pkg.Sources{Cache: pkg.NewCache(dir), IndexURL: pkg.IndexURLFor(systemIndex(c.SiteDir)), Offline: true, Extra: keys}
	idx, err := src.Index()
	if err != nil {
		slog.Warn("package index unreadable for /system/status", "reason", err.Error())
		return
	}
	return unsigned, pkg.Yanked(l, idx)
}

// unsignedUnits are the lock's units, installed or detached, recorded signed: false; sorted, installed first.
func unsignedUnits(l *pkg.Lock) []string {
	out := []string{}
	add := func(name string, u pkg.LockUnit) {
		if u.Signed != nil && !*u.Signed {
			out = append(out, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(l.Units)) {
		add(name, l.Units[name])
	}
	for _, name := range slices.Sorted(maps.Keys(l.Detached)) {
		add(name, l.Detached[name].LockUnit)
	}
	return out
}

// systemIndex is system.rk packages.index, or "".
func systemIndex(site string) string {
	fn := rk.Find(site, "system")
	if fn == "" {
		return ""
	}
	d, err := rk.Load(fn)
	if err != nil {
		return ""
	}
	return meta.Str(meta.AsMap(meta.AsMap(d.Data)["packages"]), "index")
}
