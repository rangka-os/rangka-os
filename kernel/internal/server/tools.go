package server

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/packages"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/plan"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Tools is the change-set service and package planner of a kernel that serves no HTTP: what the rangka CLI's
// install, upgrade, uninstall, rollback, purge and packages commands run on (contract 0004 §5). The package wiring
// is serve's (the sandbox loads the lock from the same cache, apply re-checks hooks and the kernel range, a purge
// backs up first); there is no migrate at start, no background loop, and the registry is reloaded only after an
// apply.
type Tools struct {
	Cfg     Config
	DB      *pg.Pool
	Changes *changeset.Service
	// Planner is nil without a site.
	Planner *packages.Planner
	reg     atomic.Pointer[meta.Registry]
	reload  sync.Mutex
}

// NewTools loads the registry (every locked unit is re-verified in the cache) and connects to the database.
func NewTools(ctx context.Context, cfg Config) (*Tools, error) {
	reg, err := LoadRegistry(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.Org == "" {
		cfg.Org = "default"
		if cfg.SiteDir != "" {
			cfg.Org = filepath.Base(filepath.Clean(cfg.SiteDir))
		}
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	db, err := pg.NewPool(ctx, cfg.DatabaseURL, 4)
	if err != nil {
		return nil, fmt.Errorf("database: %w", err)
	}
	t := &Tools{Cfg: cfg, DB: db}
	t.reg.Store(reg)
	hooks := engine.New(db, reg).Hooks // registered by name; the CLI runs none
	t.Changes = &changeset.Service{DB: db, AppsDir: cfg.AppsDir, SiteDir: cfg.SiteDir, ConnectorsDir: cfg.ConnectorsDir, ModulesDir: cfg.ModulesDir,
		Schemas: cfg.Schemas, Reg: t.reg.Load, Reload: t.Reload, Now: cfg.Now,
		Packages: cfg.sitePackages, RequestOnly: cfg.RequestOnly, KernelVersion: cfg.Version,
		Hooks:  func(name string) bool { _, ok := hooks[name]; return ok },
		Backup: PurgeBackup(db, func() backup.Options { return cfg.backupOptions(t.reg.Load()) }, BackupDir(cfg.SiteDir))}
	t.Planner = cfg.packagePlanner(t.Changes, t.reg.Load)
	return t, nil
}

// Reg is the current registry.
func (t *Tools) Reg() *meta.Registry { return t.reg.Load() }

// Reload is Server.Reload without the engine: re-read the directories, migrate (installation-wide, with the
// production pre-migrate backup), sync orgs, seed module defaults and the plan, then swap the registry.
func (t *Tools) Reload(ctx context.Context) error {
	t.reload.Lock()
	defer t.reload.Unlock()
	ctx = pg.WithOrg(ctx, "")
	reg, err := LoadRegistry(t.Cfg)
	if err != nil {
		return err
	}
	if _, err := store.MigrateWith(ctx, t.DB, reg, store.MigrateOpts{Source: "changeset", Before: t.Cfg.preBackup(t.DB, reg)}); err != nil {
		return err
	}
	if err := SyncOrgs(ctx, t.DB, reg); err != nil {
		return err
	}
	if err := SeedDefaultsAll(ctx, t.DB, reg, t.Cfg.Logf); err != nil {
		return err
	}
	if err := plan.Sync(ctx, t.DB, reg); err != nil {
		return err
	}
	t.reg.Store(reg)
	return nil
}

// Close closes the database pool.
func (t *Tools) Close() { t.DB.Close() }
