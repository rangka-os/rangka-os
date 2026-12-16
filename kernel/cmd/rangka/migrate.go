package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/server"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

func cmdMigrate(args []string) int {
	fs := flag.NewFlagSet("migrate", flag.ExitOnError)
	var c common
	c.flags(fs)
	dry := fs.Bool("dry-run", false, "print the statements and their risk without running them")
	destructive := fs.Bool("allow-destructive", false, "allow retypes that may lose data, soft deletes of removed columns/tables and drops of soft-deleted ones older than 30 days")
	rollback := fs.Int("rollback", 0, "undo the last n migrations instead of migrating")
	filesDir := fs.String("files-dir", envOr("RANGKA_FILES_DIR", ""), "attachments directory the production pre-migrate backup archives, as serve (default: system.rk files.path, else ./data/files)")
	fs.Parse(args)
	ctx := context.Background()
	rollbackSet := false
	fs.Visit(func(f *flag.Flag) { rollbackSet = rollbackSet || f.Name == "rollback" })
	if rollbackSet {
		if *rollback < 1 {
			return fail(fmt.Errorf("--rollback needs a number of migrations of at least 1"))
		}
		return migrateRollback(ctx, &c, *filesDir, store.RollbackOpts{N: *rollback, DryRun: *dry, AllowDestructive: *destructive})
	}
	reg, err := c.registry()
	if err != nil {
		return fail(err)
	}
	db, err := c.pool(ctx)
	if err != nil {
		return fail(err)
	}
	defer db.Close()
	iso, err := store.RequestedIsolation(server.SiteString(reg, "db.isolation"))
	if err != nil {
		return fail(err)
	}
	res, err := server.Migrate(ctx, db, reg, store.MigrateOpts{DryRun: *dry, AllowDestructive: *destructive, Source: "migrate", SubmittedNotes: true, Before: preBackup(db, &c, reg, *filesDir), Isolation: iso}, nil)
	if err != nil && !errors.Is(err, store.ErrDestructive) {
		return fail(err)
	}
	if !*dry && err == nil {
		if err := server.SyncOrgs(ctx, db, reg); err != nil {
			return fail(err)
		}
		if err := store.ReconcileIsolation(ctx, db, reg); err != nil { // contract 0160 §5
			return fail(fmt.Errorf("isolation: %w", err))
		}
		if err := server.SeedDefaultsAll(ctx, db, reg, func(f string, a ...any) { fmt.Printf("-- "+f+"\n", a...) }); err != nil {
			return fail(err)
		}
		// the record uids of rows from before contract 0101, in batches with the tables online (serve does it too)
		done, n, err := store.BackfillRIDsFor(pg.WithOrg(ctx, ""), db, time.Hour)
		if err != nil {
			return fail(err)
		}
		if n > 0 {
			fmt.Printf("-- %d record uids filled\n", n)
		}
		if !done {
			fmt.Println("-- some record uids are still empty (rows held, or a large table): rangka serve finishes them")
		}
	}
	printSteps(res.Steps, res.Refused)
	printPatches(res.Patches)
	for _, n := range res.Notes {
		fmt.Println("-- note:", n)
	}
	verb := "applied"
	if *dry || err != nil {
		verb = "would apply"
	}
	fmt.Printf("-- risk %s: %s %d statement(s); %d metadata file(s), %d changed since the last migrate\n", res.Risk, verb, len(res.Statements), res.Files, len(res.Changed))
	if err != nil {
		return fail(err)
	}
	return 0
}

// printSteps prints each step with its risk, then the refused ones.
func printSteps(steps, refused []store.Step) {
	for _, s := range steps {
		if s.Destructive && len(refused) > 0 {
			continue // listed as refused below
		}
		mark := s.Risk
		if s.Destructive {
			mark += ", destructive"
		}
		fmt.Printf("%s;  -- %s\n", strings.TrimSpace(s.SQL), mark)
	}
	for _, s := range refused {
		fmt.Printf("-- refused (needs --allow-destructive): %s\n", strings.TrimSpace(s.SQL))
	}
}

// printPatches prints the data patches of a migration (contract 0134 §2): pending ones in a dry run, grouped by
// patch with the number of orgs, and what each run wrote otherwise.
func printPatches(runs []store.PatchRun) {
	type key struct{ unit, name, since string }
	var order []key
	orgs := map[key]int{}
	for _, r := range runs {
		k := key{r.Unit, r.Name, r.Since}
		if r.Ran {
			fmt.Printf("-- data patch %s/%s (since %s) in %s: %d created, %d updated, %d deleted\n", r.Unit, r.Name, r.Since, r.Org, r.Created, r.Updated, r.Deleted)
			continue
		}
		if orgs[k] == 0 {
			order = append(order, k)
		}
		orgs[k]++
	}
	for _, k := range order {
		fmt.Printf("-- data patch %s/%s (since %s): %d org(s)\n", k.unit, k.name, k.since, orgs[k])
	}
}

// migrateRollback undoes the last n migrations (rangka migrate --rollback n).
func migrateRollback(ctx context.Context, c *common, filesDir string, o store.RollbackOpts) int {
	db, err := c.pool(ctx)
	if err != nil {
		return fail(err)
	}
	defer db.Close()
	reg, rerr := c.registry()
	if o.Keep == nil {
		if reg != nil {
			o.Keep = store.KeepTables(reg) // the detached units' tables are never dropped (contract 0004 §7)
		} else {
			keep, err := lockKeep(c)
			if err != nil {
				return fail(fmt.Errorf("rollback refused: %w", err))
			}
			o.Keep = keep
		}
	}
	if o.Before == nil {
		if rerr != nil && server.Production() {
			fmt.Fprintln(os.Stderr, "rangka: warning: metadata did not load, the backup uses the default files dir:", rerr)
		}
		o.Before = preBackup(db, c, reg, filesDir)
	}
	res, err := store.Rollback(ctx, db, o)
	if err != nil && (res == nil || !errors.Is(err, store.ErrDestructive)) {
		return fail(err)
	}
	printSteps(res.Steps, res.Refused)
	verb := "rolled back"
	if o.DryRun || err != nil {
		verb = "would roll back"
	}
	fmt.Printf("-- risk %s: %s %d migration(s) %v; %d statement(s)\n", store.HighestRisk(res.Steps), verb, len(res.Migrations), res.Migrations, len(res.Statements))
	if err != nil {
		return fail(err)
	}
	return 0
}

// lockKeep is the keep set of a rollback whose metadata did not load: the tables of every unit rangka.lock names,
// installed or detached, since without a registry nothing says which locked units are still installed (fail closed).
// Each unit's models come from its cached manifest, else, for a detached entry, from the lock's own models. A lock
// that cannot be read, or a locked unit whose models cannot be known, refuses the rollback.
func lockKeep(c *common) (map[string]bool, error) {
	keep := map[string]bool{}
	if c.site == "" {
		return keep, nil
	}
	set, err := loadSchemas(c.schemas)
	if err != nil {
		return nil, err
	}
	l, err := pkg.ReadLock(c.site, set)
	if err != nil {
		return nil, err
	}
	if len(l.Units) == 0 && len(l.Detached) == 0 {
		return keep, nil
	}
	cache := pkg.NewCache(c.packagesDir())
	cache.Keys, _ = pkg.SiteKeys(c.site) // a key that does not read only means a manifest falls back below
	add := func(models []string) {
		for _, m := range models {
			keep[store.TableName(m)] = true
		}
	}
	for name, u := range l.Units {
		m, _, err := cache.Check(name, u)
		if err != nil {
			return nil, fmt.Errorf("%s: models of %s %s unknown (%v)", pkg.LockFile, name, u.Version, err)
		}
		add(m.Models)
	}
	for name, d := range l.Detached {
		if m, _, err := cache.Check(name, d.LockUnit); err == nil {
			add(m.Models)
		}
		add(d.Models)
	}
	return keep, nil
}

func cmdSeed(args []string) int {
	fs := flag.NewFlagSet("seed", flag.ExitOnError)
	var c common
	c.flags(fs)
	fixtures := fs.String("fixtures", os.Getenv("RANGKA_FIXTURES"), "fixtures directory (default $RANGKA_FIXTURES, else <apps>/../fixtures)")
	org := fs.String("org", os.Getenv("RANGKA_ORG"), "organisation id (default $RANGKA_ORG, else the site directory name)")
	email := fs.String("email", envOr("RANGKA_OWNER_EMAIL", "ceo@saga.co.id"), "seed user email (default $RANGKA_OWNER_EMAIL)")
	password := fs.String("password", envOr("RANGKA_OWNER_PASSWORD", "rangka-demo"), "seed user password (default $RANGKA_OWNER_PASSWORD)")
	record := fs.String("user-record", "USR-001", "core user record of the seed user")
	fs.Parse(args)
	recordGiven := false
	fs.Visit(func(f *flag.Flag) { recordGiven = recordGiven || f.Name == "user-record" })
	ctx := context.Background()
	reg, err := c.registry()
	if err != nil {
		return fail(err)
	}
	db, err := c.pool(ctx)
	if err != nil {
		return fail(err)
	}
	defer db.Close()
	orgID := c.orgID(*org)
	dir := *fixtures
	if dir == "" {
		dir = engine.FixturesDir(c.apps)
	}
	st, err := server.Seed(ctx, db, reg, server.SeedOptions{Org: orgID, FixturesDir: dir, Email: *email, Password: *password, UserRecord: *record,
		RecordOptional: !recordGiven})
	if err != nil {
		return fail(err)
	}
	fmt.Printf("seeded org %s: created %v, already there %v; user %s (owner)\n", orgID, st.Created, st.Skipped, *email)
	return 0
}

// preBackup is the production-mode backup before a migration or rollback (see server.PreMigrateBackup).
// filesDir is --files-dir ($RANGKA_FILES_DIR), resolved like serve.
func preBackup(db *pg.Pool, c *common, reg *meta.Registry, filesDir string) func(context.Context, []store.Step) error {
	files := backup.FilesDir(reg, filesDir) // the directory serve uses
	// with the s3 driver the blobs are in the bucket, not the files dir (contract 0097 §6)
	blobs, err := blobStore(reg, c.db)
	if err != nil {
		return func(context.Context, []store.Step) error { return fmt.Errorf("backup: attachments store: %w", err) }
	}
	return server.PreMigrateBackup(db, backup.Options{SiteDir: c.site, AppsDir: c.apps, ModulesDir: c.modulesDir(), ConnectorsDir: c.connectorsDir(),
		FilesDir: files, Blobs: blobs, Version: Version},
		server.BackupDir(c.site))
}
