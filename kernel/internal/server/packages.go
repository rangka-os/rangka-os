package server

import (
	"log/slog"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// yankedPackages lists the locked units whose pinned version the cached or bundled index marks yanked, for
// /system/status (contract 0004 §2). It never uses the network; without a lock or an index it is empty.
func (c Config) yankedPackages() []string {
	l, err := pkg.ReadLock(c.SiteDir, c.Schemas)
	if err != nil || c.SiteDir == "" || (len(l.Units) == 0 && len(l.Detached) == 0) {
		return []string{}
	}
	dir := c.PackagesDir
	if dir == "" {
		dir = pkg.DefaultDir(c.SiteDir)
	}
	keys, err := pkg.SiteKeys(c.SiteDir)
	if err != nil {
		return []string{}
	}
	src := &pkg.Sources{Cache: pkg.NewCache(dir), IndexURL: pkg.IndexURLFor(systemIndex(c.SiteDir)), Offline: true, Extra: keys}
	idx, err := src.Index()
	if err != nil {
		slog.Warn("package index unreadable for /system/status", "reason", err.Error())
		return []string{}
	}
	return pkg.Yanked(l, idx)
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
