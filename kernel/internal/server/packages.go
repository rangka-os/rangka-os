package server

import (
	"log/slog"

	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/packages"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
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
	iu, err := pkg.SiteIndexURL(c.SiteDir)
	if err != nil {
		slog.Warn("package index URL refused for /system/status", "reason", err.Error())
		return
	}
	src := &pkg.Sources{Cache: pkg.NewCache(dir), IndexURL: iu, Offline: true, Extra: keys}
	idx, err := src.Index()
	if err != nil {
		slog.Warn("package index unreadable for /system/status", "reason", err.Error())
		return
	}
	return unsigned, pkg.Yanked(l, idx)
}

// unsignedUnits are the lock's unsigned units, installed or detached (source local, or recorded signed: false);
// sorted, installed first.
func unsignedUnits(l *pkg.Lock) []string {
	return append([]string{}, l.Unsigned()...)
}

// packagePlanner is the one Planner REST, MCP and the Console go through (contract 0004 §5). Request-only plans
// from the cache and the bundle only, and refuses refresh and fetch (§11). The index URL is read on every call
// (RANGKA_PACKAGE_INDEX, else system.rk packages.index, else the official index, normalised), so a change set that
// edits system.rk takes effect without a restart. Nil without a site.
func (c Config) packagePlanner(changes *changeset.Service, reg func() *meta.Registry) *packages.Planner {
	dir := c.PackagesDir
	if dir == "" && c.SiteDir != "" {
		dir = pkg.DefaultDir(c.SiteDir)
	}
	if dir == "" || c.SiteDir == "" {
		return nil
	}
	return &packages.Planner{Changes: changes, Sources: &pkg.Sources{Cache: pkg.NewCache(dir), Offline: c.RequestOnly, RequestOnly: c.RequestOnly},
		Schemas: c.Schemas, SiteDir: c.SiteDir, Kernel: c.Version, RequestOnly: c.RequestOnly, Reg: reg}
}
