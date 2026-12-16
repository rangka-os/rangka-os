// Package server wires the kernel together: metadata, database, engine, cache, queue and scheduler,
// realtime, Rangka ID, change sets, MCP and the HTTP API. It also reloads metadata live after a change set.
package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/api"
	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/connectors"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/errlog"
	"github.com/rangka-os/rangka-os/kernel/internal/files"
	"github.com/rangka-os/rangka-os/kernel/internal/imports"
	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/logx"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/notices"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/plan"
	"github.com/rangka-os/rangka-os/kernel/internal/push"
	"github.com/rangka-os/rangka-os/kernel/internal/realtime"
	"github.com/rangka-os/rangka-os/kernel/internal/s3"
	"github.com/rangka-os/rangka-os/kernel/internal/sandbox"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/secrets"
	"github.com/rangka-os/rangka-os/kernel/internal/sso"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/telemetry"
	"github.com/rangka-os/rangka-os/kernel/internal/valkey"
)

// Config of a kernel instance.
type Config struct {
	AppsDir, SiteDir, ConnectorsDir string
	ModulesDir                      string // default: modules next to AppsDir (contract 0001)
	WebDir, TemplatesDir            string
	BrandDir                        string // installable-app brand files over web/app (--brand-dir, $RANGKA_BRAND_DIR)
	DatabaseURL                     string
	Addr                            string
	Org                             string
	OrgName                         string // the org's display name (--org-name, $RANGKA_ORG_NAME); set on every start when given
	DevOpen                         bool
	Schemas                         *schema.Set
	Version                         string
	DeployTarget                    string           // dev, docker, helm, desktop, cloud, partner
	FilesDir                        string           // attachments root (--files-dir); "" = system.rk files.path, else data/files
	AI                              *api.AIConfig    // rangka-ai sidecar (--ai-url); nil = assistant off
	Now                             func() time.Time // fixed clocks in tests
	Logf                            func(format string, args ...any)
	// Logger is the structured logger (rangka serve --log-format=json, docs/logging.md). With Logf unset, each
	// subsystem logs through it with its own component; nil keeps the plain log.Printf text.
	Logger *slog.Logger
	// LogLevel is Logger's level, which system.rk observability.log_level sets at start and at each reload
	// (contract 0131 §5); nil leaves the level alone.
	LogLevel *slog.LevelVar
	// RequestOnly runs the kernel for platforms that freeze the process between requests (contract 0040 §1): no
	// migrate or writes at start, no background loops; the scheduler and queue run on POST /_rangka/tick.
	RequestOnly bool
	// InternalToken guards /_rangka/ (contract 0040 §1); "" = those endpoints do not exist.
	InternalToken string
	// PackagesDir is the package cache (contract 0004 §4): --packages, $RANGKA_PACKAGES, else
	// <parent of the site>/.rangka/packages. The units of <site>/rangka.lock are loaded from it.
	PackagesDir string
	// AllowUnsignedPackages loads source local, signed: false lock entries (contract 0004 §8 dev mode); honoured
	// only on deploy target dev or desktop and never with RequestOnly (§11).
	AllowUnsignedPackages bool
	// Registry is metadata the caller already loaded and validated (`rangka test` builds one kernel per test file,
	// contract 0137): New uses it instead of loading the directories again. nil = LoadRegistry.
	Registry *meta.Registry
	// HoldPatches keeps the boot migration from running data patches (contract 0134): `rangka test` runs them itself
	// once a file's fixtures are in, so a test sees a patch fix the data it was written for (contract 0137).
	HoldPatches bool
	// Watch is rangka serve --watch (contract 0149): reload the metadata when its files change. Dev mode only
	// (WatchAllowed); cmd/rangka starts it with Server.Watch.
	Watch bool
}

// allowUnsigned reports whether unsigned dev packages may load: the flag, on deploy target dev (the default) or
// desktop, and never request-only (contract 0004 §11).
func (c Config) allowUnsigned() bool {
	return c.AllowUnsignedPackages && !c.RequestOnly && (c.DeployTarget == "" || c.DeployTarget == "dev" || c.DeployTarget == "desktop")
}

// Server is a running kernel.
type Server struct {
	migrated migratedState // request-only: does the database match the metadata (requestonly.go)
	Cfg      Config
	DB       *pg.Pool
	Engine   *engine.Engine
	Hub      *realtime.Hub
	Queue    *jobs.Queue
	Sched    *jobs.Scheduler
	Auth     *auth.Service
	Changes  *changeset.Service
	API      *api.Server
	// Connectors runs connector actions and webhooks (contract 0002 §A).
	Connectors *connectors.Runtime
	// webhookClients dial outbound webhooks through the owner egress policy (contract 0092 §7); webhookPolicy holds
	// the attempts, the automatic disable and the waits (tests shorten them).
	webhookClients *connectors.OwnerClients
	webhookPolicy  WebhookPolicy
	// Push sends notices to people's devices (contract 0098); never nil after New, off without configuration.
	Push *push.Service
	// mailControl is the egress policy's dial hook for notify.email SMTP connections (nil: open).
	mailControl func(network, address string, c syscall.RawConn) error
	// NoticeHost posts notices to the host that runs this kernel (contract 0066 §3); nil without
	// RANGKA_HOST_NOTICES_URL and RANGKA_HOST_NOTICES_SECRET.
	NoticeHost *notices.Host
	// noticeSMTP mails notices on a kernel without a host (system.rk notify.email driver smtp, contract 0066 §4.2);
	// swapped when a change set reloads system.rk.
	noticeSMTP atomic.Pointer[notices.SMTP]
	// historyPurged is when the record history was last purged (Unix seconds; contract 0101 §10)
	historyPurged atomic.Int64
	// ridsFilled is set once no document table has rows without a record uid (contract 0101 §1a)
	ridsFilled atomic.Bool
	reload     sync.Mutex
	wg         sync.WaitGroup
	// Errors is the error log (contract 0131 §1); Tel the metrics and the OTLP exporter (§3, §4). Never nil after New.
	Errors *errlog.Recorder
	Tel    *telemetry.Telemetry
	// valkey is the operator's Valkey (contract 0136), nil unless RANGKA_CACHE_DRIVER or RANGKA_REALTIME_DRIVER is
	// valkey; valkeySetup says which capabilities use it.
	valkey      *valkey.Client
	valkeySetup ValkeySetup
}

// sitePackages loads the units a site's rangka.lock names from this server's package cache, trusting that site's
// system.rk packages.keys, exactly as LoadRegistry does. The cache is resolved against the configured site, so a
// change-set sandbox (a copy of the site elsewhere) reads the same read-only cache.
func (cfg Config) sitePackages(site string) ([]meta.PackageUnit, error) {
	cache := cfg.PackagesDir
	if cache == "" && cfg.SiteDir != "" {
		cache = pkg.DefaultDir(cfg.SiteDir)
	}
	units, _, err := pkg.SitePackages(site, cache, cfg.Schemas, pkg.UnitsOpts{AllowUnsigned: cfg.allowUnsigned()})
	return units, err
}

// LoadRegistry validates the metadata directories and refuses to continue on errors.
// Every locked unit is re-verified in the package cache first; a tampered or missing one refuses the start or reload
// (contract 0004 §4).
func LoadRegistry(cfg Config) (*meta.Registry, error) {
	units, _, err := pkg.SitePackages(cfg.SiteDir, cfg.PackagesDir, cfg.Schemas, pkg.UnitsOpts{AllowUnsigned: cfg.allowUnsigned()})
	if err != nil {
		return nil, fmt.Errorf("packages: %w", err)
	}
	reg, rep := meta.ValidateOpts(meta.Options{AppsDir: cfg.AppsDir, SiteDir: cfg.SiteDir, ConnectorsDir: cfg.ConnectorsDir, ModulesDir: cfg.ModulesDir, Packages: units}, nil, cfg.Schemas)
	if rep.Errors() > 0 {
		var b []byte
		for _, it := range rep.All() {
			if it.Level == "error" {
				b = append(b, fmt.Sprintf("\n  %s:%s %s %s %s", it.File, it.Pos, it.Code, it.Where, it.Message)...)
			}
		}
		return nil, fmt.Errorf("metadata has %d error(s):%s", rep.Errors(), b)
	}
	return reg, nil
}

func intCfg(reg *meta.Registry, path string, def int) int {
	switch v := reg.SystemConfig(path).(type) {
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return def
}

// breachCheck is system.rk auth.breached_passwords (contract 0099 §1): nil when neither the online check nor a list
// is on. The list must be a file inside the site directory (siteFile): on a hosted kernel system.rk is the company's,
// and it must not make the kernel read files of the host.
func breachCheck(reg *meta.Registry, siteDir string, logf func(string, ...any)) *auth.BreachCheck {
	m := meta.AsMap(reg.SystemConfig("auth.breached_passwords"))
	online, _ := m["online"].(bool)
	list, _ := m["list"].(string)
	if !online && list == "" {
		return nil
	}
	if list != "" {
		p, err := siteFile(siteDir, list)
		if err != nil {
			logf("auth.breached_passwords.list: %v; the list is not used", err)
			list = ""
		} else {
			list = p
		}
	}
	if !online && list == "" {
		return nil
	}
	return &auth.BreachCheck{Online: online, List: list, Log: logf}
}

// siteFile resolves rel inside the site directory: a relative path that stays inside after cleaning and after
// following symbolic links. Absolute paths, "..", and links leading out are refused.
func siteFile(siteDir, rel string) (string, error) {
	if filepath.IsAbs(rel) || filepath.VolumeName(rel) != "" {
		return "", fmt.Errorf("%q is not a path inside the site directory", rel)
	}
	clean := filepath.Clean(rel)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%q leaves the site directory", rel)
	}
	root, err := filepath.EvalSymlinks(siteDir)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(filepath.Join(root, clean))
	if err != nil {
		return "", fmt.Errorf("%q: %w", rel, err)
	}
	if real != root && !strings.HasPrefix(real, root+string(filepath.Separator)) {
		return "", fmt.Errorf("%q leads out of the site directory", rel)
	}
	return real, nil
}

func strCfg(reg *meta.Registry, path, def string) string {
	if v, ok := reg.SystemConfig(path).(string); ok && v != "" {
		return v
	}
	return def
}

// New connects, migrates and wires everything (nothing runs until Start).
func New(ctx context.Context, cfg Config) (*Server, error) {
	if cfg.Schemas == nil {
		cfg.Schemas = schema.Embedded()
	}
	logFor := func(string) func(string, ...any) { return cfg.Logf } // explicit Logf (tests) or plain text: one sink
	if cfg.Logf == nil {
		if cfg.Logger != nil {
			cfg.Logf = logx.Logf(cfg.Logger, logx.CompKernel)
			logFor = func(component string) func(string, ...any) { return logx.Logf(cfg.Logger, component) }
		} else {
			cfg.Logf = log.Printf
		}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	reg := cfg.Registry
	if reg == nil {
		var err error
		if reg, err = LoadRegistry(cfg); err != nil {
			return nil, err
		}
	}
	ups, err := upstreams(reg.SystemConfig("auth.upstream"), os.LookupEnv)
	if err != nil {
		return nil, err
	}
	// the platform's egress policy (contract 0017 §5) covers connectors and the OIDC upstream issuers system.rk names
	egress, err := connectors.EgressFromEnv(os.Getenv)
	if err != nil {
		return nil, err
	}
	if len(egress.Private) > 0 { // contract 0094 §3: the operator's allowance is logged at every start
		nets := make([]string, len(egress.Private))
		for i, n := range egress.Private {
			nets[i] = n.String()
		}
		cfg.Logf("connectors: company db: and mqtt: connectors with network: private may reach %s (RANGKA_CONNECTOR_PRIVATE_NETS)", strings.Join(nets, ", "))
	}
	var upstreamHTTP *http.Client
	if t := egress.Transport(); t != nil {
		upstreamHTTP = &http.Client{Transport: t}
	}
	vset, vwarns, err := ValkeyDrivers(reg, os.Getenv) // contract 0136 §1
	if err != nil {
		return nil, err
	}
	for _, w := range vwarns {
		cfg.Logf("valkey: warning: %s", w)
	}
	fstore, err := openFiles(ctx, cfg, reg, cfg.Logf)
	if err != nil {
		return nil, err
	}
	if cfg.Org == "" {
		cfg.Org = "default"
		if cfg.SiteDir != "" {
			cfg.Org = filepath.Base(filepath.Clean(cfg.SiteDir))
		}
	}
	db, err := pg.NewPool(ctx, cfg.DatabaseURL, cfg.poolSize(reg))
	if err != nil {
		return nil, fmt.Errorf("database: %w", err)
	}
	s := &Server{Cfg: cfg, DB: db}
	if cfg.RequestOnly {
		// No writes at start: the hosting side runs `rangka migrate` and `rangka seed` (contract 0040 §2).
		if err := s.checkMigrated(ctx, reg); err != nil {
			db.Close()
			return nil, err
		}
	} else {
		warnIfBypassRLS(ctx, db, cfg.Logf)
		iso, err := store.RequestedIsolation(sysString(reg, "db.isolation"))
		if err != nil {
			db.Close()
			return nil, err
		}
		mo := store.MigrateOpts{Source: "serve", SubmittedNotes: true, Before: cfg.preBackup(db, reg, fstore), Isolation: iso}
		if cfg.HoldPatches {
			mo.PatchOrgs = []string{} // no org: the caller runs them
		}
		res, err := Migrate(ctx, db, reg, mo, cfg.Logf)
		if err != nil {
			db.Close()
			return nil, fmt.Errorf("migrate: %w", err)
		}
		// once at boot: a site that removed an app with submitted documents says so in the log (audit 14 Nov N1);
		// a db.isolation the installation does not apply too (contract 0160 §2)
		for _, n := range res.Notes {
			if strings.Contains(n, "submitted document") || strings.HasPrefix(n, "db.isolation ") {
				logFor(logx.CompMigrate)("migrate: %s", n)
			}
		}
		if err := SyncOrgs(ctx, db, reg); err != nil {
			db.Close()
			return nil, err
		}
		if err := store.ReconcileIsolation(ctx, db, reg); err != nil { // contract 0160 §5
			db.Close()
			return nil, fmt.Errorf("isolation: %w", err)
		}
		if err := SeedDefaultsAll(ctx, db, reg, cfg.Logf); err != nil {
			db.Close()
			return nil, err
		}
		if err := plan.Sync(ctx, db, reg); err != nil { // contract 0028: rangka user add reads the limits from here
			db.Close()
			return nil, fmt.Errorf("plan: %w", err)
		}
		// The display name: the host's (Rangka Cloud passes the business title, which the slug only approximates:
		// "Mogu", not "Mogu S61i") wins on every start, so a rename reaches a running business at its next deploy;
		// without one a new org is named after its id and an existing name stays.
		if cfg.OrgName != "" {
			err = auth.SetOrgName(ctx, db, cfg.Org, cfg.OrgName)
		} else {
			err = auth.EnsureOrg(ctx, db, cfg.Org, titleCase(cfg.Org))
		}
		if err != nil {
			db.Close()
			return nil, err
		}
	}
	if st, ok := fstore.(*files.S3); ok {
		if err := claimFiles(ctx, db, st, cfg.Logf); err != nil {
			db.Close()
			return nil, err
		}
	}
	e := engine.New(db, reg)
	e.Now = cfg.Now
	e.Log = logFor(logx.CompFlow)
	s.valkey, s.valkeySetup = newValkeyClient(vset), vset
	e.Cache = newCache(vset, s.valkey, reg, cfg.Logf) // contract 0136 §2
	s.Engine = e
	if !cfg.RequestOnly { // contract 0107 §8: a workflow edited in the files moves its records at start (request-only: on the tick)
		if err := e.MigrateWorkflows(pg.WithOrg(ctx, "")); err != nil {
			cfg.Logf("workflow migration: %v", err)
		}
	}
	if err := e.Plan.Refresh(ctx, db, reg, e.Now()); err != nil { // the read-only check reads this snapshot (contract 0028)
		cfg.Logf("plan: %v", err)
	}
	s.Queue = jobs.New(db, intCfg(reg, "queue.workers", 2), intCfg(reg, "queue.retries", 3))
	s.Queue.Log = logFor(logx.CompQueue)
	e.Queue = s.Queue
	// notices leave the kernel for the host only when the deployment names one (contract 0066 §3)
	if h, err := notices.HostFromEnv(os.Getenv); err != nil {
		cfg.Logf("notices: %v; notices stay in the kernel's inbox", err)
	} else if h != nil {
		s.NoticeHost = h
		e.Notices.Host = true
	}
	s.Queue.Handlers["notice_host"] = s.runNoticeHostJob
	s.Queue.Handlers["exception_digest"] = s.runExceptionDigestJob
	s.Queue.Handlers[jobs.AuditPurgeKind] = s.runAuditPurgeJob
	s.Queue.Handlers["action"] = s.runActionJob
	s.Queue.Handlers["flow"] = s.runFlowJob
	s.Queue.Handlers[engine.BulkEditJob] = s.runBulkEditJob // contract 0119 §3
	// background report runs and their hourly purge (contract 0154 §6)
	s.Queue.Handlers[engine.ReportRunJob] = s.runReportRunJob
	s.Queue.Handlers[jobs.ReportRunPurgeKind] = s.runReportRunPurgeJob
	loc := time.UTC
	if l, err := time.LoadLocation(strCfg(reg, "scheduler.timezone", "UTC")); err == nil {
		loc = l
	}
	s.Sched = jobs.NewScheduler(s.Queue, loc)
	s.Sched.SetNow(cfg.Now)
	if cfg.RequestOnly {
		// A cold instance must still enqueue what came due since the last tick; the unique key per flow and minute
		// drops repeats (contract 0040 §3).
		s.Sched.CatchUp = time.Duration(intCfg(reg, "scheduler.catch_up_s", 600)) * time.Second
	}
	s.Sched.Log = logFor(logx.CompScheduler)
	// scheduled flows run for every org on the host, not only the default one (rangka-os#263 slice a)
	s.Sched.Orgs = s.listOrgs
	s.Sched.DigestDue = e.ExceptionDigestDue
	s.Sched.Deliveries = true // contract 0121 §6
	s.Sched.Repeats = true    // contract 0144 §5
	s.Sched.Reminders = true  // contract 0145 §5
	e.NextRun = jobs.NextRun(loc)
	s.Sched.AuditPurge = true // rangka-os#418
	// expired background report runs (contract 0154 §6)
	s.Sched.ReportRunPurge = true
	s.Sched.Stagger = time.Duration(intCfg(reg, "scheduler.stagger_s", 300)) * time.Second
	s.Sched.SetFlows(reg, cfg.Org)
	s.Hub = realtime.NewHub()
	s.Hub.Log = logFor(logx.CompRealtime)
	if vset.Realtime == "valkey" {
		s.Hub.SetDriver("valkey") // contract 0136 §3
	}
	issuer := strCfg(reg, "auth.issuer", "")
	if issuer == "" {
		issuer = "http://localhost" + cfg.Addr
	}
	ttl, err := time.ParseDuration(strCfg(reg, "auth.session_ttl", "24h"))
	if err != nil {
		ttl = 24 * time.Hour
	}
	e.Notices.BaseURL = issuer
	s.setNoticeMail(reg)
	s.Queue.Handlers["notice_mail"] = s.runNoticeMailJob
	s.Auth = &auth.Service{DB: db, Issuer: issuer, SessionTTL: ttl, DevOpen: cfg.DevOpen, DefaultOrg: cfg.Org, Now: cfg.Now,
		Clients: func() []auth.Client { return clients(s.Engine.Reg()) }, Upstreams: ups, UpstreamHTTP: upstreamHTTP, Log: cfg.Logf,
		Password: func() any { return s.Engine.Reg().SystemConfig("auth.password") },
		// contract 0100 §1: an absent auth.two_factor reads as owners (TwoFactorMode)
		TwoFactor:      func() any { return s.Engine.Reg().SystemConfig("auth.two_factor") },
		TwoFactorRoles: func() []string { return meta.StrList(s.Engine.Reg().SystemConfig("auth.two_factor_roles")) },
		PasswordMin:    func() int { return intCfg(s.Engine.Reg(), "auth.password_min_length", 0) },
		Breach:         func() *auth.BreachCheck { return breachCheck(s.Engine.Reg(), cfg.SiteDir, cfg.Logf) },
		// contract 0127: auth.passkeys defaults to true, as the schema says
		Passkeys:       func() bool { v, ok := s.Engine.Reg().SystemConfig("auth.passkeys").(bool); return !ok || v },
		PasskeyOrigins: strings.FieldsFunc(os.Getenv("RANGKA_PASSKEY_ORIGINS"), func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' })}
	s.Auth.Notify = func(ctx context.Context, n auth.Notice) { // contracts 0099 §5, 0100 §7
		link := n.Link
		if link == "" {
			link = "/app/#/pengaturan/keamanan"
		}
		if n.Owners {
			e.NoticeOwners(ctx, n.UserID, n.Kind, n.ID, n.Title, n.Text, link, n.Local)
			return
		}
		e.NoticeAccount(ctx, n.UserID, n.Kind, n.ID, n.Title, n.Text, link, n.Local)
	}
	// contract 0100 §3: a code mailed before a first enrolment, when the kernel mails itself (notify.email smtp)
	s.Auth.MailCode = func(ctx context.Context, to, subject, body string) error {
		m := s.noticeSMTP.Load()
		if m == nil {
			return errors.New("notify.email is not smtp")
		}
		return m.Send(ctx, to, subject, body)
	}
	s.Auth.CanMail = func() bool { return s.noticeSMTP.Load() != nil }
	s.Auth.OnFirstSignIn = func(ctx context.Context, userID int64) { // contract 0056 §2: pending → active
		ms, err := auth.Memberships(ctx, db, userID)
		if err != nil {
			cfg.Logf("member records: memberships of account %d: %v", userID, err)
			return
		}
		for _, m := range ms {
			if _, err := e.SyncMemberRecord(ctx, m.ID, userID); err != nil {
				cfg.Logf("member records: sync of account %d in %s failed (the repair retries): %v", userID, m.ID, err)
			}
		}
	}
	s.Changes = &changeset.Service{DB: db, AppsDir: cfg.AppsDir, SiteDir: cfg.SiteDir, ConnectorsDir: cfg.ConnectorsDir, ModulesDir: cfg.ModulesDir,
		Schemas: cfg.Schemas, Reg: e.Reg, Reload: s.Reload, Now: cfg.Now,
		ReadOnly: func(id string) string { // contract 0028 §4: a person past the people limit decides nothing
			if snap := e.Plan.Peek(db, e.Reg(), e.Now(), cfg.Logf); snap != nil {
				if pe := snap.ReadOnlyPerson(id); pe != nil {
					return pe.Msg
				}
			}
			return ""
		}}
	// contract 0066 as built: a proposed change set tells the owner and its approvers (never its author)
	s.Changes.OnProposed = func(ctx context.Context, cs *changeset.ChangeSet, a changeset.Actor) {
		e.NoticeChangesetProposed(ctx, cs.Org, engine.ChangesetNotice{ID: cs.ID, Title: cs.Title, Risk: cs.Risk, Source: cs.Source,
			Author: noticeAuthor(cs, a), Approvers: s.Changes.ApprovableBy(cs)})
	}
	site := ""
	if cfg.SiteDir != "" {
		site = filepath.Base(filepath.Clean(cfg.SiteDir))
	}
	s.API = &api.Server{Version: cfg.Version, Started: time.Now(), Engine: e, DB: db, Auth: s.Auth, Hub: s.Hub, RealtimePoll: cfg.RequestOnly, Queue: s.Queue,
		Sched: s.Sched, Changes: s.Changes, Imports: &imports.Service{DB: db, Engine: e}, WebDir: cfg.WebDir, BrandDir: cfg.BrandDir, TemplatesDir: cfg.TemplatesDir, Org: cfg.Org, Site: site, Log: apiLog(cfg.Logger, logFor), DeployTarget: cfg.DeployTarget,
		MaxUploadMB: intCfg(reg, "files.max_upload_mb", 20), AI: cfg.AI, PackageWarnings: cfg.packageWarnings}
	s.setupObservability(reg, cfg.Logf) // error log, metrics, OTLP (contract 0131)
	s.setupProfiler(ctx, cfg.Logf)      // request profiler (contract 0155)
	s.applyLogLevel(reg)
	if cfg.InternalToken != "" {
		budget := time.Duration(intCfg(reg, "queue.tick_budget_s", 40)) * time.Second
		s.API.Internal = &api.Internal{Token: cfg.InternalToken, Tick: func(ctx context.Context) (any, error) { return s.Tick(ctx, budget) }}
	}
	if fstore != nil {
		s.API.Files = fstore
	}
	// connector secrets (contract 0017): without a KEK the kernel starts and db-driver writes answer secrets_key_missing
	kek, err := secrets.LoadKEK(nil)
	if err != nil {
		db.Close()
		return nil, err
	}
	platformSecrets, err := secrets.PlatformFromEnv(os.Getenv)
	if err != nil {
		db.Close()
		return nil, err
	}
	// host connectors (contract 0063 §2): whoever runs the kernel names the ones it serves; their values are written
	// through the API, so a hosted kernel uses the db driver whatever system.rk says
	hostConns, err := api.ParseHostConnectors(os.Getenv(api.HostConnectorsEnv))
	if err != nil {
		db.Close()
		return nil, err
	}
	if platformSecrets, err = hostedSecretsDriver(platformSecrets, hostConns); err != nil {
		db.Close()
		return nil, err
	}
	s.API.HostConnectors = hostConns
	s.API.Secrets = &secrets.Service{DB: db, Reg: e.Reg, KEK: kek, Now: cfg.Now, Vault: secrets.VaultFromEnv(nil), Log: cfg.Logf, Platform: platformSecrets}
	if d := platformSecrets.Driver; (d == "file" || d == "vault") && platformSecrets.Path == "" {
		cfg.Logf("secrets: RANGKA_SECRETS_DRIVER=%s without RANGKA_SECRETS_PATH; connector secrets read as unset", d)
	}
	// TOTP secrets are sealed under the kernel data key (contract 0100 §3); the address of a sign-in honours
	// RANGKA_TRUSTED_PROXIES (contract 0099 §3)
	s.Auth.Sealer = s.API.Secrets
	s.Auth.ClientIP = s.API.ClientIP
	if kek == nil && s.Auth.TwoFactorMode() != auth.TwoFactorOff {
		cfg.Logf("auth: two-factor secrets are stored without encryption: set RANGKA_MASTER_KEY (run rangka keygen)")
	}
	if s.Auth.PasskeysOn() && !s.Auth.PasskeysAvailable() { // contract 0127 §1
		cfg.Logf("auth: passkeys need auth.issuer with a host name, not an IP address (%s); passkeys are unavailable", s.Auth.Issuer)
	}
	if kek == nil && s.API.Secrets.Driver() == "db" {
		cfg.Logf("secrets: driver db without RANGKA_MASTER_KEY; connector secrets cannot be set (run rangka keygen)")
	}
	if s.API.Secrets.Driver() == "vault" && s.API.Secrets.Vault == nil {
		cfg.Logf("secrets: driver vault without VAULT_ADDR; connector secrets read as unset")
	}
	// the connector runtime (contract 0002 §A): calls run as "call" jobs, webhooks start flows
	// directory sign-in dials through the connector egress policy; plaintext only for a development directory (contract 0153 §6)
	s.API.LDAP = sso.LDAPEnv{Control: egress.Control(), AllowPlaintext: os.Getenv("RANGKA_LDAP_PLAINTEXT") == "dev"}
	s.Connectors = &connectors.Runtime{Resolver: connectors.Resolver{Reg: e.Reg, Secrets: s.API.Secrets, ActiveEnv: activeEnv(db)}, DB: db, Now: cfg.Now, Log: logFor(logx.CompConnector), Egress: egress, PublicURL: strCfg(reg, "auth.issuer", ""),
		StartFlow: func(ctx context.Context, qr pg.Querier, org, flow string, event map[string]any, key string) error {
			_, err := s.Queue.Enqueue(ctx, qr, "flow", org, map[string]any{"flow": flow, "event": event}, engine.EnqueueOpts{UniqueKey: key})
			return err
		}}
	// contract 0079 §2: orgs that hold the keys of a connector that gained environments keep their environment
	if err := seedEnvironments(ctx, db, e.Reg(), s.API.Secrets); err != nil {
		cfg.Logf("connectors: environments: %v", err)
	}
	// OAuth consent (contract 0090 §3): installation apps from RANGKA_OAUTH_APP_<APP>_*, and the host's apps
	oauthHost, err := connectors.OAuthHostFromEnv(os.Getenv)
	if err != nil {
		db.Close()
		return nil, err
	}
	s.Connectors.Apps = connectors.OAuthApps{Host: oauthHost}
	// db: and mqtt: connections never reach the kernel's own database or its listening address (contract 0094 §3)
	s.Connectors.Own = connectors.OwnAddresses(cfg.DatabaseURL, cfg.Addr, func(h string) ([]string, error) {
		return net.DefaultResolver.LookupHost(ctx, h)
	})
	if fstore != nil {
		s.Connectors.Files = fstore // a mail connector keeps the attachments it receives (contract 0068 §2)
		// file inputs of form and raw request bodies send the org's attachments (contract 0083 §7)
		s.Connectors.Attachments = s.Connectors.AttachmentFile
	}
	s.Connectors.FilesFull = func() bool {
		r := e.Reg()
		return e.Plan.Peek(db, r, e.Now(), cfg.Logf).CheckUpload(r, true) != nil
	}
	// the owner hears when a connector that worked is refused for its keys (contract 0080 §8)
	s.Connectors.OnNeedsAuth = func(ctx context.Context, org, connector string) {
		if err := e.ConnectorNeedsAuth(ctx, org, connector); err != nil {
			cfg.Logf("connectors: needs_auth notice: %v", err)
		}
	}
	s.API.Connectors = s.Connectors
	s.API.MetadataHTTP = &http.Client{Transport: egress.PublicTransport()} // an owner's SAML metadata URL: public addresses only (contract 0096 §1.1)
	s.Changes.ConnectorState = func(ctx context.Context, org, connector string) (string, error) {
		if e.Reg().Connectors[connector] == nil { // added by the same change set: never tested
			return "untested", nil
		}
		st, _, _, err := s.Connectors.State(ctx, org, connector)
		return st, err
	}
	s.Queue.Handlers["call"] = s.runCallJob
	s.Queue.Handlers[engine.NotifyEmailJob] = s.runNotifyEmailJob
	s.Queue.Handlers[engine.DeliveryJob] = s.runDeliveryJob // contract 0121 §6
	s.Queue.Handlers[engine.RepeatJob] = s.runRepeatJob     // contract 0144 §5
	s.Queue.Handlers[engine.ReminderJob] = s.runReminderJob // contract 0145 §5
	s.mailControl = egress.Control()
	s.Push = newPush(cfg, reg, egress) // contract 0098
	if c := meta.AsMap(reg.SystemConfig("notify.sms")); (c["driver"] != nil && c["driver"] != "log") || c["api_key"] != nil {
		cfg.Logf("sms: system.rk notify.sms driver and api_key are never read; SMS goes through the connector action notify.sms.call names (contract 0136 §4)")
	}
	s.API.Push = s.Push
	e.Notices.Push = s.Push.Configured()
	e.Notices.PushKinds, e.Notices.PushKey = s.Push.Kinds(), s.Push.KeyID()
	s.Queue.Handlers[engine.NoticePushJob] = s.runNoticePushJob
	s.Queue.Handlers["poll"] = s.runPollJob
	// outbound webhooks (contract 0092): record events and emit steps queue "webhook" jobs
	s.webhookClients, s.webhookPolicy = egress.ForOwner(), defaultWebhookPolicy()
	s.Queue.Handlers[engine.WebhookJob] = s.runWebhookJob
	e.Webhooks = true
	s.Sched.SetPolls(cfg.Org, pollSpecs(reg))
	e.CallTarget = callTarget
	e.CallEnvironment = callEnvironment
	e.VirtualCall = s.virtualCall // contract 0157 §3: a virtual model's connector source, within the request
	// a run a person started sends its calls with answer: within the request (contract 0139 §2)
	e.RunJob = func(ctx context.Context, id int64, timeout time.Duration) (engine.JobOutcome, error) {
		o, err := s.Queue.RunNow(ctx, id, timeout)
		return engine.JobOutcome{State: o.State, Result: o.Result, Error: o.Error}, err
	}
	s.setScripts(engine.DefaultScriptCacheDir()) // contract 0108: RANGKA_SCRIPT_CACHE, else the user cache directory
	e.DropAttachments = s.API.DropUnusedBlobs    // a flow's delete step of a record without a bin (contract 0117 §2)
	s.Changes.Requires = s.API.Secrets.Requires(api.InstalledConnectors)
	s.Changes.HostUnavailable = s.API.HostUnavailable
	// contract 0004: package change sets load the sandbox's lock from this cache, re-check hooks and the kernel range
	// on apply, and back up before a purge
	s.Changes.Packages = cfg.sitePackages
	s.Changes.RequestOnly = cfg.RequestOnly
	s.Changes.KernelVersion = cfg.Version
	s.Changes.Hooks = func(name string) bool { _, ok := e.Hooks[name]; return ok }
	s.Changes.Backup = PurgeBackup(db, func() backup.Options { return cfg.backupOptions(e.Reg(), s.API.Files) }, BackupDir(cfg.SiteDir))
	s.API.Packages = cfg.packagePlanner(s.Changes, e.Reg)
	s.Changes.UsedConnectors = api.InstalledConnectors
	if len(hostConns) > 0 {
		for _, n := range s.API.HostConnectorList() {
			if c := reg.Connectors[n]; c == nil || meta.ProvidedBy(meta.AsMap(c.Data)) != "host" {
				cfg.Logf("host connectors: %s names %s, which is not a host connector here (provided_by: host); ignored", api.HostConnectorsEnv, n)
			}
		}
	}
	if !cfg.RequestOnly { // an activated declared webhook whose system.rk declaration changed while the kernel was down (contract 0092 §1)
		s.checkDeclaredWebhooks(ctx, "")
	}
	return s, nil
}

// hostedSecretsDriver is contract 0063 §2: a kernel that serves host connectors keeps connector secrets in the
// database, where the host writes them through the API. With RANGKA_HOST_CONNECTORS set, an unset
// RANGKA_SECRETS_DRIVER becomes db and any other driver is a start error.
func hostedSecretsDriver(p secrets.Platform, hostConns map[string]bool) (secrets.Platform, error) {
	if len(hostConns) == 0 {
		return p, nil
	}
	switch p.Driver {
	case "", "db":
		p.Driver = "db"
		return p, nil
	}
	return p, fmt.Errorf("%s is set, so connector secrets use the db driver: unset RANGKA_SECRETS_DRIVER=%s or set it to db (contract 0063 §2)", api.HostConnectorsEnv, p.Driver)
}

// openFiles opens the attachments store (contract 0011 §1, 0097 §1). RANGKA_FILES_DRIVER=s3 stores them in the bucket
// of the RANGKA_S3_* variables; otherwise the root is cfg.FilesDir (--files-dir, $RANGKA_FILES_DIR), then system.rk
// files.path, then data/files, relative to the working directory. nil when files.enabled is false.
func openFiles(ctx context.Context, cfg Config, reg *meta.Registry, logf func(string, ...any)) (files.Store, error) {
	if reg.SystemConfig("files.enabled") == false {
		return nil, nil
	}
	driver, warns, err := FilesDriver(reg, os.Getenv)
	if err != nil {
		return nil, err
	}
	for _, w := range warns {
		logf("files: warning: %s", w)
	}
	if driver == "s3" {
		guard, err := s3.NewGuard(cfg.DatabaseURL, cfg.Addr)
		if err != nil {
			return nil, err
		}
		st, err := files.S3FromEnv(os.Getenv, s3.Options{Guard: guard})
		if err != nil {
			return nil, fmt.Errorf("files: %w", err)
		}
		// also when the secret came from RANGKA_S3_SECRET_ACCESS_KEY_FILE: never in a log line
		logx.RegisterSecret(st.Client().Config().SecretKey.Reveal())
		logx.RegisterSecret(st.Client().Config().SessionToken.Reveal())
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := st.Check(cctx); err != nil {
			// only a refusal that will not go away by itself stops the start: credentials, the bucket, the
			// endpoint being the kernel's own; a 5xx, a 429 or a network failure is transient (review 18.14a L7)
			var se *s3.Error
			if errors.As(err, &se) && (se.Auth() || se.Code == "NoSuchBucket" || se.Status < 500 && se.Status != http.StatusTooManyRequests) || errors.Is(err, s3.ErrOwnAddress) {
				return nil, fmt.Errorf("files: the s3 store refused the start check: %w", err)
			}
			// the store is unreachable right now: start anyway, attachments fail until it answers
			logf("files: the s3 store did not answer the start check (attachments fail until it does): %v", err)
		}
		logf("files: attachments in %s (%s)", st.Root(), st.Client().Config().Endpoint)
		return st, nil
	}
	l, err := files.NewLocal(cfg.filesRoot(reg))
	if err != nil {
		return nil, fmt.Errorf("files: %w", err)
	}
	return l, nil
}

// claimFiles makes the bucket prefix this database's (contract 0097 §6, review 18.14a N1): its owner marker must
// name this database's rk_installation id, or there is none yet and it is claimed now (an install from before
// markers keeps working). A marker naming another database (a restored copy started with production's bucket)
// stops the start unless RANGKA_S3_ADOPT=1. A store that does not answer is logged: the first upload or delete
// claims it, and is refused if the prefix turns out to be another database's.
func claimFiles(ctx context.Context, db *pg.Pool, st *files.S3, logf func(string, ...any)) error {
	id, err := store.InstallationID(ctx, db)
	if err != nil {
		return fmt.Errorf("files: %w", err)
	}
	name, err := store.DatabaseName(ctx, db)
	if err != nil {
		return fmt.Errorf("files: %w", err)
	}
	adopt := files.AdoptFromEnv(os.Getenv)
	st.SetOwner(files.Owner{ID: id, Database: name, Adopt: adopt, Override: files.EnvAdopt + "=1"})
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err = st.Claim(cctx)
	switch {
	case errors.Is(err, files.ErrForeignPrefix):
		return err
	case err != nil:
		logf("files: could not check who owns %s (uploads and deletes check it first): %v", st.Root(), err)
	case adopt:
		logf("files: %s=1: %s now names this database as its owner; unset %s", files.EnvAdopt, st.Root(), files.EnvAdopt)
	}
	return nil
}

// FilesDriver is the attachments driver (contract 0097 §1): RANGKA_FILES_DRIVER, else local. system.rk files.driver:
// s3 only states that the site expects S3 (start-up fails without RANGKA_FILES_DRIVER=s3). The old system.rk bucket,
// endpoint and key settings are never read: next to files.driver: s3 they are an error (that site believes they
// work), otherwise a warning (inert leftovers that never worked, review 18.14a L1).
func FilesDriver(reg *meta.Registry, getenv func(string) string) (driver string, warnings []string, err error) {
	sysS3 := reg != nil && strCfg(reg, "files.driver", "local") == "s3"
	if reg != nil {
		for _, k := range UnreadFilesKeys(reg.SystemConfig("files")) {
			msg := fmt.Sprintf("system.rk files.%s is not read: the S3 bucket and its key pair are the operator's settings (RANGKA_FILES_DRIVER=s3, RANGKA_S3_BUCKET, RANGKA_S3_ENDPOINT, RANGKA_S3_ACCESS_KEY_ID, RANGKA_S3_SECRET_ACCESS_KEY; contract 0097 §1); remove it", k)
			if sysS3 {
				return "", nil, fmt.Errorf("files: %s", msg)
			}
			warnings = append(warnings, msg)
		}
	}
	d := strings.TrimSpace(getenv(files.EnvDriver))
	switch d {
	case "", "local", "s3":
	default:
		return "", warnings, fmt.Errorf("files: %s=%q: use local or s3", files.EnvDriver, d)
	}
	if d == "" {
		if sysS3 {
			return "", warnings, fmt.Errorf("files: system.rk says files.driver: s3, but %s is not s3: set RANGKA_FILES_DRIVER=s3 and the RANGKA_S3_* variables (contract 0097 §1)", files.EnvDriver)
		}
		d = "local"
	}
	return d, warnings, nil
}

// UnreadFilesKeys lists the system.rk files keys the kernel never reads (bucket, endpoint, access_key, secret_key)
// that are set in files, in that order.
func UnreadFilesKeys(filesCfg any) []string {
	m := meta.AsMap(filesCfg)
	var out []string
	for _, k := range []string{"bucket", "endpoint", "access_key", "secret_key"} {
		if v, ok := m[k]; ok && v != nil && v != "" {
			out = append(out, k)
		}
	}
	return out
}

// filesRoot is the attachments directory (backup.FilesDir: cfg.FilesDir, then system.rk files.path, then
// data/files, relative to the working directory). The pre-migrate backup archives the same directory.
func (cfg Config) filesRoot(reg *meta.Registry) string {
	return backup.FilesDir(reg, cfg.FilesDir)
}

func titleCase(id string) string {
	out := []rune(id)
	up := true
	for i, r := range out {
		if r == '-' || r == '_' {
			out[i] = ' '
			up = true
			continue
		}
		if up && r >= 'a' && r <= 'z' {
			out[i] = r - 32
		}
		up = false
	}
	return string(out)
}

func clients(reg *meta.Registry) []auth.Client {
	var out []auth.Client
	for _, c := range meta.AsList(reg.SystemConfig("auth.clients")) {
		cm := meta.AsMap(c)
		out = append(out, auth.Client{ID: meta.Str(cm, "id"), Label: meta.Str(cm, "label"), RedirectURIs: meta.StrList(cm["redirect_uris"]),
			Public: cm["public"] == true, Scopes: meta.StrList(cm["scopes"])})
	}
	return out
}

var (
	envRef     = regexp.MustCompile(`^\$\{([A-Z][A-Z0-9_]*)\}$`)
	upstreamID = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// upstreams reads system.rk auth.upstream (contract 0042 §1) and checks it: id required, [a-z][a-z0-9_]* and
// unique; issuer required and https (http only on a loopback host); client_id required; client_secret only as
// ${ENV}. ${ENV} values are resolved now; a missing variable stops the start with an error that names the
// variable, never a value. The list is fixed until the next start.
func upstreams(cfg any, lookup func(string) (string, bool)) ([]auth.Upstream, error) {
	var out []auth.Upstream
	seen := map[string]bool{}
	for i, u := range meta.AsList(cfg) {
		um := meta.AsMap(u)
		up := auth.Upstream{ID: meta.Str(um, "id"), Label: meta.Str(um, "label"), Issuer: meta.Str(um, "issuer")}
		where := fmt.Sprintf("auth.upstream[%d]", i)
		if !upstreamID.MatchString(up.ID) {
			return nil, fmt.Errorf("%s: id %q must match [a-z][a-z0-9_]*", where, up.ID)
		}
		where = "auth.upstream " + up.ID
		if seen[up.ID] {
			return nil, fmt.Errorf("%s: id is used twice", where)
		}
		seen[up.ID] = true
		if up.Issuer == "" {
			return nil, fmt.Errorf("%s: issuer is required", where)
		}
		if !auth.SecureURL(up.Issuer) {
			return nil, fmt.Errorf("%s: issuer must be an https URL (http only for localhost)", where)
		}
		if up.Label == "" {
			up.Label = up.ID
		}
		for _, f := range []struct {
			key    string
			dst    *string
			secret bool
		}{{"client_id", &up.ClientID, false}, {"client_secret", &up.ClientSecret, true}} {
			v := meta.Str(um, f.key)
			m := envRef.FindStringSubmatch(v)
			switch {
			case m != nil && meta.PlatformEnv(m[1]):
				return nil, fmt.Errorf("%s: %s reads ${%s}, a variable of the platform; bind a variable of your own", where, f.key, m[1])
			case m != nil:
				val, ok := lookup(m[1])
				if !ok || val == "" {
					return nil, fmt.Errorf("%s: %s reads ${%s}, which is not set", where, f.key, m[1])
				}
				v = val
			case f.secret && v != "":
				return nil, fmt.Errorf("%s: client_secret must be a ${ENV} reference, not a literal", where)
			}
			*f.dst = v
		}
		if up.ClientID == "" {
			return nil, fmt.Errorf("%s: client_id is required", where)
		}
		out = append(out, up)
	}
	return out, nil
}

// Start runs the realtime listener, queue workers and scheduler until ctx ends.
func (s *Server) Start(ctx context.Context) {
	s.API.Stop = ctx.Done()   // file clean-ups after a purge run after the answer and end at shutdown (contract 0104 §6)
	s.Tel.Exporter.Start(ctx) // OTLP export, when the environment turned it on (contract 0131 §4)
	s.wg.Add(7)
	go func() { defer s.wg.Done(); s.isolationLoop(ctx) }() // contract 0160 §5
	go func() { defer s.wg.Done(); s.noticeChoresLoop(ctx) }()
	go func() { defer s.wg.Done(); s.historyLoop(ctx) }()
	go func() {
		defer s.wg.Done()
		if s.valkeySetup.Realtime == "valkey" { // contract 0136 §3
			s.Hub.RunValkey(ctx, s.DB, s.valkey, s.valkeySetup.Config.Prefix+"events")
			return
		}
		s.Hub.Run(ctx, s.DB)
	}()
	go func() { defer s.wg.Done(); s.Sched.Run(ctx) }()
	go func() { defer s.wg.Done(); s.expireSandboxes(ctx) }()
	go func() { defer s.wg.Done(); s.repairMemberRecords(ctx) }()
	s.Queue.Start(ctx)
	// MQTT subscriptions live as long as the server (contract 0094 §2.4)
	s.Connectors.StartSubscriptions(ctx)
	s.Connectors.SetSubscriptions(s.Cfg.Org, connectors.Subscriptions(s.Engine.Reg()))
}

// expireSandboxes deletes a ruang coba unused for sandbox.IdleDays (contract 0052 §1), at start and every hour.
func (s *Server) expireSandboxes(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		gone, err := sandbox.Expire(ctx, s.Engine, s.Engine.Now())
		if err != nil && ctx.Err() == nil {
			s.Cfg.Logf("sandbox: expire: %v", err)
		}
		for _, sb := range gone {
			s.Cfg.Logf("sandbox: %s expired after %d idle days", sb, sandbox.IdleDays)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// noticeChores audits the notices the per-minute cap dropped (once per minute, contract 0066 §3), prunes the
// inbox past 90 days (§4.1), tells assignees of passed due dates (contract 0113 §5), sweeps a visitor's expired
// uploads (contract 0129 §2) and expired OAuth consent states (contract 0090 §4). rangka serve runs it every minute; request-only kernels in tick.
func (s *Server) noticeChores(ctx context.Context) {
	ctx = pg.WithOrg(ctx, "")
	now := s.Engine.Now()
	if err := store.FlushDroppedNotices(ctx, s.DB, now); err != nil && ctx.Err() == nil {
		s.Cfg.Logf("notices: %v", err)
	}
	if err := store.PruneNotices(ctx, s.DB, now); err != nil && ctx.Err() == nil {
		s.Cfg.Logf("notices: prune: %v", err)
	}
	// bulk edits that ended 90 days ago (contract 0119 §4)
	if _, err := store.PruneBulkEdits(ctx, s.DB, now); err != nil && ctx.Err() == nil {
		s.Cfg.Logf("bulk edits: prune: %v", err)
	}
	// assignments past their due date tell their assignee once (contract 0113 §5)
	if n, err := s.Engine.OverdueAssignments(ctx); err != nil && ctx.Err() == nil {
		s.Cfg.Logf("assignments: overdue notices: %v", err)
	} else if n > 0 {
		s.Cfg.Logf("assignments: %d overdue", n)
	}
	// database mode's lock marks past a day (contract 0162 §2)
	if _, err := store.PruneLockMarks(ctx, s.DB); err != nil && ctx.Err() == nil {
		s.Cfg.Logf("lock marks: prune: %v", err)
	}
	// reminders that fired or were cancelled 90 days ago (contract 0145 §2)
	if err := s.Engine.PruneReminders(ctx); err != nil && ctx.Err() == nil {
		s.Cfg.Logf("reminders: prune: %v", err)
	}
	// paired devices silent while a shift was open or events waited (contract 0058 §11)
	if n, err := store.RaiseOfflineDevices(ctx, s.DB, now); err != nil && ctx.Err() == nil {
		s.Cfg.Logf("devices: offline check: %v", err)
	} else if n > 0 {
		s.Cfg.Logf("devices: %d offline", n)
	}
	if err := auth.PruneThrottle(ctx, s.DB, now); err != nil && ctx.Err() == nil { // contract 0099 §7
		s.Cfg.Logf("auth: prune sign-in counters: %v", err)
	}
	// a visitor's uploads to an intake page that no form carried within the hour (contract 0129 §2)
	if s.API != nil {
		if _, err := s.API.SweepPortalUploads(ctx); err != nil && ctx.Err() == nil {
			s.Cfg.Logf("portal: sweep uploads: %v", err)
		}
	}
	s.pruneScriptRuns(ctx) // contract 0108 §7: 14 days
	// expired OAuth consent states hold a PKCE verifier: swept for every org (contract 0090 §4)
	if s.Connectors != nil {
		if err := s.Connectors.SweepConsentStates(ctx); err != nil && ctx.Err() == nil {
			s.Cfg.Logf("connector oauth: sweep states: %v", err)
		}
	}
}

// historyEvery is how often the record history is purged past each org's history.retention_days (contract 0101 §10).
const historyEvery = time.Hour

// historyLoop runs the history chores in rangka serve: at start, then every minute (the purge itself hourly).
func (s *Server) historyLoop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	if !s.ridsFilled.Load() { // an upgrade's record uids start filling at once
		s.historyChores(pg.WithOrg(ctx, ""), s.Engine.Now(), time.Time{})
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.historyChores(pg.WithOrg(ctx, ""), s.Engine.Now(), time.Time{})
			// contract 0107 §8: a workflow migration a load left unfinished (a run past its budget, rows another
			// transaction held); once a registry's migration is done this is one pointer compare
			if _, err := s.Engine.MigrateWorkflowsUntil(pg.WithOrg(ctx, ""), time.Now().Add(30*time.Second)); err != nil && ctx.Err() == nil {
				s.Cfg.Logf("workflow migration: %v", err)
			}
		}
	}
}

// historyChores fills the record uids an upgrade left empty (store.BackfillRIDs, every run until none is left) and
// purges the record history and Sampah (contract 0104 §7) at most once per historyEvery (rangka serve's loop, and the tick of a request-only kernel).
// Both work in batches until deadline (zero: their own bound). The hourly throttle lives in this process: each
// instance of a request-only kernel purges on its first tick, which repeats harmless work.
func (s *Server) historyChores(ctx context.Context, now, deadline time.Time) {
	if !s.ridsFilled.Load() {
		d := deadline
		if d.IsZero() {
			d = time.Now().Add(30 * time.Second)
		}
		done, n, err := store.BackfillRIDs(ctx, s.DB, d)
		if err != nil && ctx.Err() == nil {
			s.Cfg.Logf("history: record uid backfill: %v", err)
		}
		if n > 0 {
			s.Cfg.Logf("history: %d record uids filled", n)
		}
		if done {
			s.ridsFilled.Store(true)
		}
	}
	if !deadline.IsZero() && time.Now().After(deadline) {
		return
	}
	last := s.historyPurged.Load()
	if last != 0 && now.Sub(time.Unix(last, 0)) < historyEvery {
		return
	}
	if !s.historyPurged.CompareAndSwap(last, now.Unix()) {
		return // another run took this turn
	}
	n, err := s.Engine.PurgeHistory(ctx, now, deadline)
	if err != nil && ctx.Err() == nil {
		s.Cfg.Logf("history: purge: %v", err)
	}
	if n > 0 {
		s.Cfg.Logf("history: purged %d versions past retention", n)
	}
	s.expireTrash(ctx, now, deadline)
}

// expireTrash purges the Sampah entries past each org's trash.retention_days (contract 0104 §7), in the history
// purge's turn, then removes the blobs nothing points at any more.
func (s *Server) expireTrash(ctx context.Context, now, deadline time.Time) {
	if !deadline.IsZero() && time.Now().After(deadline) {
		return
	}
	gone, err := s.Engine.ExpireTrash(ctx, now, deadline)
	if err != nil && ctx.Err() == nil {
		s.Cfg.Logf("trash: purge: %v", err)
	}
	for _, p := range gone {
		s.Cfg.Logf("trash: %s: purged %d records past retention", p.Org, len(p.Names))
		if s.API != nil {
			s.API.DropUnusedBlobs(pg.WithOrg(ctx, p.Org), p.Org, p.Attachments)
		}
	}
}

func (s *Server) noticeChoresLoop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.noticeChores(ctx)
		}
	}
}

// memberRepairEvery is how often repairMemberRecords runs after its first run at start (contract 0056 §5).
const memberRepairEvery = 10 * time.Minute

// repairMemberRecords syncs the user record of every membership of every organisation (contract 0056 §5): a sync
// that failed after a member write, a backfill after upgrade, or users installed late. At start and every 10 minutes.
func (s *Server) repairMemberRecords(ctx context.Context) {
	t := time.NewTicker(memberRepairEvery)
	defer t.Stop()
	for {
		if s.Engine.HasMemberRecord() {
			var orgs [][]any
			res, err := s.DB.Query(pg.WithOrg(ctx, ""), "select id from rk_orgs order by id")
			if err == nil {
				orgs = res.Rows
			} else if ctx.Err() == nil {
				s.Cfg.Logf("member records: list organisations: %v", err)
			}
			for _, row := range orgs {
				if ctx.Err() != nil {
					return
				}
				org := row[0].(string)
				n, err := s.Engine.RepairMemberRecords(ctx, org)
				if err != nil && ctx.Err() == nil {
					s.Cfg.Logf("member records: %v", err)
				}
				if n > 0 {
					s.Cfg.Logf("member records: %s: %d synced", org, n)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// listOrgs lists the businesses on the host for the scheduler: rk_orgs without sandboxes, whose scheduled flows
// would send real mail and notices on a timer (contract 0052 §2).
func (s *Server) listOrgs(ctx context.Context) ([]string, error) {
	res, err := s.DB.Query(pg.WithOrg(ctx, ""), "select id from rk_orgs where not sandbox order by id")
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(res.Rows))
	for _, row := range res.Rows {
		if id, ok := row[0].(string); ok {
			out = append(out, id)
		}
	}
	return out, nil
}

// Wait waits for background loops after ctx ended.
func (s *Server) Wait() {
	s.wg.Wait()
	s.API.WaitCleanups()
	s.Queue.Wait()
	s.Connectors.StopSubscriptions() // before the pool closes: no dispatch runs on a closing pool (review L7)
}

// Reload re-reads the metadata directories, migrates the database and swaps the registry live.
func (s *Server) Reload(ctx context.Context) error {
	s.reload.Lock()
	defer s.reload.Unlock()
	reg, err := s.Cfg.reloadRegistry(ctx, s.DB, s.API.Files)
	if err != nil {
		return err
	}
	// contract 0079 §2: record the connectors' environments before the new registry runs, so a connector a change set
	// created with environments is known as new and never seeded later
	if err := seedEnvironments(ctx, s.DB, reg, s.API.Secrets); err != nil {
		s.Cfg.Logf("connectors: environments: %v", err)
	}
	s.Engine.SetRegistry(reg)
	s.applyLogLevel(reg) // contract 0131 §5
	// contract 0107 §8: records move to their mapped workflow states on the new registry, within the step's own budget;
	// what is left moves on the next load or tick (the step is idempotent), so a failure does not fail the reload
	if err := s.Engine.MigrateWorkflows(ctx); err != nil {
		s.Cfg.Logf("workflow migration: %v", err)
	}
	s.setNoticeMail(reg)
	s.Sched.SetStagger(time.Duration(intCfg(reg, "scheduler.stagger_s", 300)) * time.Second)
	s.Sched.SetFlows(reg, s.Cfg.Org)
	s.Sched.SetPolls(s.Cfg.Org, pollSpecs(reg))
	s.Connectors.SetSubscriptions(s.Cfg.Org, connectors.Subscriptions(reg))
	s.checkDeclaredWebhooks(ctx, "") // contract 0092 §1: a changed declaration stops and its orgs' owners are told
	s.Cfg.Logf("metadata reloaded: %d models, %d dashboards", len(reg.Models), len(reg.Dashboards))
	return nil
}

// reloadRegistry is the database side of a reload after a change set, shared by Server.Reload and Tools.Reload:
// re-read the directories, migrate (with the production pre-migrate backup), sync orgs, seed module defaults and
// the plan. The caller swaps the registry it returns.
func (c Config) reloadRegistry(ctx context.Context, db *pg.Pool, blobs files.Store) (*meta.Registry, error) {
	// migrate and its pre-migrate backup are installation-wide: not limited by the caller's org (RLS)
	ctx = pg.WithOrg(ctx, "")
	reg, err := LoadRegistry(c)
	if err != nil {
		return nil, err
	}
	if _, err := Migrate(ctx, db, reg, store.MigrateOpts{Source: "changeset", Before: c.preBackup(db, reg, blobs)}, c.Logf); err != nil {
		return nil, err
	}
	if err := SyncOrgs(ctx, db, reg); err != nil {
		return nil, err
	}
	if err := store.ReconcileIsolation(ctx, db, reg); err != nil { // contract 0160 §5
		return nil, fmt.Errorf("isolation: %w", err)
	}
	// contract 0076: a module installed by this change set brings its defaults into empty tables
	if err := SeedDefaultsAll(ctx, db, reg, c.Logf); err != nil {
		return nil, err
	}
	if err := plan.Sync(ctx, db, reg); err != nil {
		return nil, err
	}
	return reg, nil
}

// Migrate is store.MigrateWith, and a migration a data patch failed in is entered in that patch's organisation's
// error log (contract 0134 §2 x 0131 §1), written outside the rolled-back transaction. A dry run or a rehearsal enters
// nothing.
func Migrate(ctx context.Context, db *pg.Pool, reg *meta.Registry, o store.MigrateOpts, logf func(string, ...any)) (*store.MigrateResult, error) {
	res, err := store.MigrateWith(ctx, db, reg, o)
	if err != nil && !o.DryRun && !o.Rehearse {
		engine.CapturePatchFailure(ctx, &errlog.Recorder{DB: db, Log: logf}, err, o.Source)
	}
	return res, err
}

// warnIfBypassRLS logs when the database role skips row-level security (superuser or BYPASSRLS).
func warnIfBypassRLS(ctx context.Context, db *pg.Pool, logf func(string, ...any)) {
	res, err := db.Query(ctx, "select rolsuper or rolbypassrls from pg_roles where rolname = current_user")
	if err == nil && len(res.Rows) == 1 && res.Rows[0][0] == true {
		logf("warning: connected as a superuser or BYPASSRLS role; row-level security is not enforced")
	}
}

func (s *Server) runActionJob(ctx context.Context, j *jobs.Job) (any, error) {
	ctx = pg.WithOrg(ctx, j.Org)
	act := meta.AsMap(j.Args["actor"])
	// a queued action replays a person's request: same roles, same permission checks (not System). The roles
	// are the ones captured at enqueue time; a member demoted before the job runs keeps the old grants.
	a := engine.Actor{Org: j.Org, ID: meta.Str(act, "id"), UserName: meta.Str(act, "user"), Roles: meta.StrList(act["roles"]), Outlets: meta.StrList(act["outlets"])}
	if a.ID == "" {
		a.ID = "queue"
	}
	args := meta.AsMap(j.Args["args"])
	ctx = engine.WithVia(ctx, "job") // contract 0101 §5
	res, err := s.Engine.RunAction(ctx, a, meta.Str(j.Args, "model"), meta.Str(j.Args, "name"), meta.Str(j.Args, "action"), args, engine.ActionOpts{FromQueue: true})
	if err != nil {
		var se *engine.StatusError
		if errors.As(err, &se) && se.Status < 500 && se.Status != 409 {
			return nil, err
		}
		return nil, err
	}
	return res.Result, nil
}

// runBulkEditJob runs one slice of a bulk edit (contract 0119 §3 Run). A slice that ran out of time hands the job back
// to the queue without using an attempt; once the queue gives up on it, the bulk edit ends failed.
func (s *Server) runBulkEditJob(ctx context.Context, j *jobs.Job) (any, error) {
	id := meta.Str(j.Args, "bulk_edit")
	more, err := s.Engine.RunBulkEditSlice(ctx, j.Org, id, time.Now().Add(engine.BulkSlice))
	if err != nil {
		if j.Attempt >= j.MaxAttempts {
			if ferr := s.Engine.FailBulkEdit(context.WithoutCancel(ctx), j.Org, id); ferr != nil {
				s.Engine.Log("bulk edit %s: %v", id, ferr)
			}
		}
		return nil, err
	}
	if more {
		return nil, &jobs.Defer{After: time.Millisecond, Reason: "bulk edit continues"}
	}
	return map[string]any{"bulk_edit": id}, nil
}

func (s *Server) runFlowJob(ctx context.Context, j *jobs.Job) (any, error) {
	ctx = pg.WithOrg(ctx, j.Org)
	name := meta.Str(j.Args, "flow")
	// a resumed wait: runs as whoever started the flow; schedules and kernel-started flows run as System
	a := engine.JobActor(j.Org, j.Args["actor"])
	if a.System {
		a.Roles = append([]string{"system"}, a.Roles...)
		if a.ID == "" || a.ID == "system" {
			a.ID = "flow:" + name
		}
		if a.UserName == "" {
			a.UserName = "system"
		}
	}
	start := 0
	if r, ok := j.Args["resume"].(int64); ok {
		start = int(r)
	}
	ctx = engine.WithVia(ctx, s.Engine.FlowJobVia(name, j.Args)) // contract 0101 §5
	out, err := s.Engine.RunFlowResume(ctx, a, name, meta.AsMap(j.Args["event"]), start, meta.AsMap(j.Args["vars"]), j.Args["manual"] == true, meta.AsMap(j.Args["flow_key"]), engine.FlowJobResume(j.Args))
	var perm *jobs.Permanent
	if err != nil && (j.Attempt >= j.MaxAttempts || errors.As(err, &perm)) {
		// the run will never finish: its idempotency key is free again for the same event (audit flowkey-release N1);
		// a replay of this dead-lettered job is then skipped
		if rerr := s.Engine.ReleaseFlowJob(context.WithoutCancel(ctx), j.Org, j.Args); rerr != nil {
			s.Engine.Log("flow %s: release idempotency key: %v", name, rerr)
		}
	}
	return out, err
}

// runCallJob sends one connector action (a flow's call: step). Its errors are scrubbed; a call that cannot succeed
// (keys missing, a refused host, a status the action does not retry) is discarded at once. A call with answer:
// (contract 0139) then goes on with its run: with the answer, or once it failed for good (refused, or its last
// attempt), with the failure; its result names the flow job that resumes the run (resume_job).
func (s *Server) runCallJob(ctx context.Context, j *jobs.Job) (any, error) {
	ctx = pg.WithOrg(ctx, j.Org)
	ctx = connectors.WithEnvironment(ctx, meta.Str(j.Args, "environment")) // pinned when the flow queued it (contract 0079 §2)
	out, err := s.Connectors.Call(ctx, j.Org, meta.Str(j.Args, "connector"), meta.Str(j.Args, "action"), meta.AsMap(j.Args["input"]))
	if j.Args["answer"] == nil {
		return out, err
	}
	var perm *jobs.Permanent
	final := err != nil && (errors.As(err, &perm) || j.Attempt >= j.MaxAttempts)
	if err != nil && !final {
		return out, err // the queue sends it again; the run keeps waiting
	}
	var fail *engine.CallFailure
	if err != nil {
		code, msg := engine.SplitCallError(err.Error())
		fail = &engine.CallFailure{Code: code, Message: msg}
		var ce *connectors.CallError
		if errors.As(err, &ce) {
			fail.Status = ce.Status
		}
	}
	id, aerr := s.Engine.CallAnswered(ctx, j.Org, j.ID, j.Args, out, fail)
	if err != nil {
		return out, err
	}
	if aerr != nil {
		return nil, aerr // retried: the vendor's idempotency guards the resend, the unique key the resume
	}
	res := map[string]any{}
	for k, v := range out {
		res[k] = v
	}
	if id != 0 {
		res["resume_job"] = id
	}
	return res, nil
}

// virtualCall sends one action of a virtual model's connector source within the request (contract 0157 §3): the
// runtime's Call, once; a vendor's HTTP 404 is engine.ErrVirtualNotFound (the record a get asked for is gone).
func (s *Server) virtualCall(ctx context.Context, org, connector, action string, input map[string]any) (map[string]any, error) {
	ctx = pg.WithOrg(ctx, org)
	out, err := s.Connectors.Call(ctx, org, connector, action, input)
	var ce *connectors.CallError
	if errors.As(err, &ce) && ce.Status == http.StatusNotFound {
		return nil, engine.ErrVirtualNotFound
	}
	return out, err
}

// runPollJob runs one poll of a connector trigger (contract 0002 §A.1).
func (s *Server) runPollJob(ctx context.Context, j *jobs.Job) (any, error) {
	ctx = pg.WithOrg(ctx, j.Org)
	return s.Connectors.Poll(ctx, j.Org, meta.Str(j.Args, "connector"), meta.Str(j.Args, "trigger"))
}

// pollSpecs lists the scheduler's poll jobs: the via: poll triggers installed flows listen to.
func pollSpecs(reg *meta.Registry) []jobs.PollSpec {
	var out []jobs.PollSpec
	for _, p := range connectors.Polls(reg) {
		out = append(out, jobs.PollSpec{Name: p.Connector + "." + p.Trigger, Every: p.Every,
			Args: map[string]any{"connector": p.Connector, "trigger": p.Trigger}})
	}
	return out
}

// callTarget resolves a call: target and its job options: retry.max + 1 attempts, and the action's idempotency
// expression (CEL over input) as the unique key, so a retried flow never sends twice.
func callTarget(reg *meta.Registry, call string, input map[string]any) (string, string, engine.EnqueueOpts, error) {
	conn, act, err := connectors.ResolvePort(reg, call)
	if err != nil {
		return "", "", engine.EnqueueOpts{}, err
	}
	r := connectors.Resolver{Reg: func() *meta.Registry { return reg }}
	_, a, err := r.Action(conn, act)
	if err != nil {
		return "", "", engine.EnqueueOpts{}, err
	}
	opts := engine.EnqueueOpts{MaxAttempts: connectors.MaxAttempts(a)}
	if src, ok := a["idempotency"].(string); ok && src != "" {
		v, err := cel.Eval(src, &cel.Env{Vars: func(n string) (any, bool) {
			if n == "input" {
				return input, true
			}
			return nil, false
		}})
		if err == nil {
			if k := fmt.Sprint(cel.Unwrap(v)); k != "" && k != "<nil>" {
				opts.UniqueKey = k
			}
		}
	}
	return conn, act, opts, nil
}

// Handler is the HTTP handler.
func (s *Server) Handler() http.Handler { return s.API.Handler() }

// httpHandler is what ListenAndServe serves. logx.HTTP is outermost, so every response (the request-only 503 and
// /_rangka/tick included) carries X-Request-Id and failed requests log with it (docs/logging.md). Inside it the
// telemetry layer counts and traces each request and enters a 5xx in the error log (contract 0131).
func (s *Server) httpHandler() http.Handler {
	return logx.HTTP(s.Tel.HTTP(s.requestOnly(s.Handler()), s.Errors), s.Cfg.Logger)
}

// ListenAndServe serves HTTP until ctx ends, then shuts down gracefully.
func (s *Server) ListenAndServe(ctx context.Context) error {
	hs := &http.Server{Addr: s.Cfg.Addr, Handler: s.httpHandler(), ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- hs.ListenAndServe() }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return hs.Shutdown(sctx)
	}
}

// apiLog is the API's logger. With a structured logger it drops the API's own per-request access line (format
// "%s %s %d %s", api.logRequests): logx.HTTP logs only failed and slow requests, by route pattern instead of the
// raw path (docs/logging.md).
func apiLog(l *slog.Logger, logFor func(string) func(string, ...any)) func(string, ...any) {
	if l == nil {
		return logFor(logx.CompHTTP)
	}
	return logx.SkipFormats(logFor(logx.CompHTTP), "%s %s %d %s")
}

// Close flushes the OTLP exporter and releases the database.
func (s *Server) Close() {
	s.shutdownTelemetry()
	s.closeProfiler()
	if s.valkey != nil {
		s.valkey.Close()
	}
	s.DB.Close()
}

// FindDir returns the first existing directory among candidates ("" when none).
func FindDir(candidates ...string) string {
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if st, err := os.Stat(c); err == nil && st.IsDir() {
			abs, _ := filepath.Abs(c)
			return abs
		}
	}
	return ""
}

// noticeAuthor is who a proposed change set must not tell: the person who proposed it. A change set Raka proposed
// (source "ai") has the assistant as its author, though the session carries the owner's email, so nobody is skipped.
func noticeAuthor(cs *changeset.ChangeSet, a changeset.Actor) string {
	if cs.Source == "ai" {
		return ""
	}
	return a.ID
}

// callEnvironment is the environment a flow's call is pinned to when queued (contract 0079 §2): the org's active
// environment of the connector, read in the flow's transaction; "" for a connector without environments.
func callEnvironment(ctx context.Context, q pg.Querier, reg *meta.Registry, org, connector string) (string, error) {
	d := reg.Connectors[connector]
	if d == nil || len(meta.ConnectorEnvironments(meta.AsMap(d.Data))) == 0 {
		return "", nil
	}
	stored := ""
	if c, err := store.GetConnectorEnvironment(ctx, q, org, connector); err != nil {
		return "", err
	} else if c != nil {
		stored = c.Environment
	}
	return connectors.EnvironmentFor(meta.AsMap(d.Data), stored).Name, nil
}

// activeEnv reads the stored active environment of a connector (contract 0079 §2) for the connector runtime.
func activeEnv(db *pg.Pool) func(ctx context.Context, org, connector string) (string, error) {
	return func(ctx context.Context, org, connector string) (string, error) {
		c, err := store.GetConnectorEnvironment(ctx, db, org, connector)
		if err != nil || c == nil {
			return "", err
		}
		return c.Environment, nil
	}
}
