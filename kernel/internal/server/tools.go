package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/files"
	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/notices"
	"github.com/rangka-os/rangka-os/kernel/internal/packages"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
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
	// Engine runs no flows here: it holds the registry, the hook names and the notices a proposal raises.
	Engine *engine.Engine
	// Blobs is the attachments store a purge backup reads when it is not the files directory (the s3 driver,
	// contract 0097 §6); nil = the files directory. The CLI sets it before running a command.
	Blobs  files.Store
	reload sync.Mutex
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
	e := engine.New(db, reg)
	e.Log = cfg.Logf
	issuer := strCfg(reg, "auth.issuer", "")
	if issuer == "" {
		issuer = "http://localhost:8080"
	}
	e.Notices.BaseURL = issuer
	// notices are mailed or posted to the host as serve does: the jobs land in rk_jobs and serve's workers run them
	// (this queue is never started)
	e.Queue = jobs.New(db, 1, intCfg(reg, "queue.retries", 3))
	if h, err := notices.HostFromEnv(os.Getenv); err == nil && h != nil {
		e.Notices.Host = true
	}
	if m, err := notices.SMTPFromConfig(meta.AsMap(reg.SystemConfig("notify.email")), os.Getenv); err == nil {
		e.Notices.Mail = m != nil && !e.Notices.Host
	}
	t.Engine = e
	t.Changes = &changeset.Service{DB: db, AppsDir: cfg.AppsDir, SiteDir: cfg.SiteDir, ConnectorsDir: cfg.ConnectorsDir, ModulesDir: cfg.ModulesDir,
		Schemas: cfg.Schemas, Reg: e.Reg, Reload: t.Reload, Now: cfg.Now,
		Packages: cfg.sitePackages, RequestOnly: cfg.RequestOnly, KernelVersion: cfg.Version,
		Hooks:  func(name string) bool { _, ok := e.Hooks[name]; return ok },
		Backup: PurgeBackup(db, func() backup.Options { return cfg.backupOptions(e.Reg(), t.Blobs) }, BackupDir(cfg.SiteDir))}
	// as serve: a proposed change set tells the owner and its approvers (never its author), contract 0066 as built
	t.Changes.OnProposed = func(ctx context.Context, cs *changeset.ChangeSet, a changeset.Actor) {
		e.NoticeChangesetProposed(ctx, cs.Org, engine.ChangesetNotice{ID: cs.ID, Title: cs.Title, Risk: cs.Risk, Source: cs.Source,
			Author: noticeAuthor(cs, a), Approvers: t.Changes.ApprovableBy(cs)})
	}
	t.Planner = cfg.packagePlanner(t.Changes, e.Reg)
	return t, nil
}

// Reg is the current registry.
func (t *Tools) Reg() *meta.Registry { return t.Engine.Reg() }

// Reload is Server.Reload without the scheduler: the shared reloadRegistry steps, then the registry swap. The
// connector environment seeding of contract 0079 §2 is left to serve's next load: it needs the secrets service,
// and a connector that gained environments here is still recorded as without them, so serve seeds it then.
func (t *Tools) Reload(ctx context.Context) error {
	t.reload.Lock()
	defer t.reload.Unlock()
	reg, err := t.Cfg.reloadRegistry(ctx, t.DB, t.Blobs)
	if err != nil {
		return err
	}
	t.Engine.SetRegistry(reg)
	return nil
}

// Close closes the database pool.
func (t *Tools) Close() { t.DB.Close() }
