package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/files"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/s3"
	"github.com/rangka-os/rangka-os/kernel/internal/server"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// s3Options guard the CLI's S3 connections like serve's: never the database, never the listen address serve uses
// (RANGKA_ADDR, default :8080), contract 0097 §2.
func s3Options(dbURL string) (s3.Options, error) {
	g, err := s3.NewGuard(dbURL, envOr("RANGKA_ADDR", ":8080"))
	if err != nil {
		return s3.Options{}, err
	}
	return s3.Options{Guard: g}, nil
}

// blobStore is the attachments store when the operator chose the s3 driver (contract 0097 §1), else nil (the files
// dir is used). reg may be nil; only RANGKA_FILES_DRIVER decides.
func blobStore(reg *meta.Registry, dbURL string) (files.Store, error) {
	if reg != nil && reg.SystemConfig("files.enabled") == false {
		return nil, nil
	}
	// the operator's environment decides; system.rk leftovers only warn, so a backup never fails on them (review
	// 18.14a L1)
	if reg != nil {
		for _, k := range server.UnreadFilesKeys(reg.SystemConfig("files")) {
			fmt.Fprintf(os.Stderr, "rangka: warning: system.rk files.%s is not read (contract 0097 §1); remove it\n", k)
		}
	}
	d, _, err := server.FilesDriver(nil, os.Getenv)
	if err != nil {
		return nil, err
	}
	if d != "s3" {
		if reg != nil && reg.SystemConfig("files.driver") == "s3" {
			fmt.Fprintln(os.Stderr, "rangka: warning: system.rk says files.driver: s3 but RANGKA_FILES_DRIVER is not s3: the uploads directory is used; set RANGKA_FILES_DRIVER=s3 and RANGKA_S3_* as for serve")
		}
		return nil, nil
	}
	o, err := s3Options(dbURL)
	if err != nil {
		return nil, err
	}
	return files.S3FromEnv(os.Getenv, o)
}

// backupTarget is the backup bucket (RANGKA_S3_* with RANGKA_S3_BACKUP_BUCKET and _PREFIX).
func backupTarget(dbURL string) (*backup.S3Target, error) {
	o, err := s3Options(dbURL)
	if err != nil {
		return nil, err
	}
	return backup.S3TargetFromEnv(os.Getenv, o)
}

// cmdBackupList prints the archives in the backup bucket: rangka backup list [--org id] [--json].
func cmdBackupList(args []string) int {
	fs := flag.NewFlagSet("backup list", flag.ExitOnError)
	var c common
	c.flags(fs)
	org := fs.String("org", "", "only this organisation's archives (-: only whole-database archives)")
	asJSON := fs.Bool("json", false, "print JSON")
	fs.Parse(reorder(args))
	t, err := backupTarget(c.db)
	if err != nil {
		return fail(err)
	}
	all, err := t.List(context.Background())
	if err != nil {
		return fail(err)
	}
	var list []backup.Archive
	for _, a := range all {
		if *org == "" || (*org == "-" && a.Whole) || (!a.Whole && a.Org == *org) {
			list = append(list, a)
		}
	}
	scope := func(a backup.Archive) string {
		if a.Whole {
			return "(whole database)"
		}
		return a.Org
	}
	if *asJSON {
		out := make([]map[string]any, len(list))
		for i, a := range list {
			out[i] = map[string]any{"name": a.Name, "org": a.Org, "whole": a.Whole, "at": a.At.Format(time.RFC3339), "size": a.Size}
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
		return 0
	}
	if len(list) == 0 {
		fmt.Printf("no archives in s3://%s/%s\n", t.C.Bucket(), t.Prefix)
		return 0
	}
	for _, a := range list {
		fmt.Printf("%s\t%s\t%s\t%d\n", a.Name, scope(a), a.At.Format(time.RFC3339), a.Size)
	}
	return 0
}

// cmdFiles is rangka files migrate (contract 0097 §5).
func cmdFiles(args []string) int {
	if len(args) == 0 || args[0] != "migrate" {
		fmt.Fprintln(os.Stderr, "usage: rangka files migrate --to s3|local --db <url> [--files-dir dir] [--org id] [--verify] [--delete-source] [--adopt-bucket]")
		return 2
	}
	fs := flag.NewFlagSet("files migrate", flag.ExitOnError)
	var c common
	c.flags(fs)
	to := fs.String("to", "", "s3 or local: where the attachments go")
	dir := fs.String("files-dir", envOr("RANGKA_FILES_DIR", ""), "the local attachments directory (default: $RANGKA_FILES_DIR, else system.rk files.path, else ./data/files)")
	org := fs.String("org", "", "move one organisation's attachments only")
	verify := fs.Bool("verify", false, "read back and hash a blob already at the target instead of trusting its size")
	del := fs.Bool("delete-source", false, "remove each source blob once its copy is verified")
	adopt := fs.Bool("adopt-bucket", false, "take over an s3 prefix another database claimed: only when this database replaces the one that wrote it (contract 0097 §6)")
	quiet := fs.Bool("quiet", false, "print only the summary and failures")
	fs.Parse(reorder(args[1:]))
	if *to != "s3" && *to != "local" {
		fmt.Fprintln(os.Stderr, "rangka files migrate: --to s3 or --to local")
		return 2
	}
	// the bucket is written (--to s3) or emptied (--delete-source from it): it must be this database's prefix
	claim := *to == "s3" || *del
	if *adopt && !claim {
		fmt.Fprintln(os.Stderr, "rangka files migrate: --adopt-bucket applies only when the bucket is written: --to s3, or --to local --delete-source")
		return 2
	}
	ctx := context.Background()
	var reg *meta.Registry
	if *dir == "" && c.site != "" {
		var err error
		if reg, err = c.registry(); err != nil {
			return fail(err)
		}
	}
	local, err := files.NewLocal(backup.FilesDir(reg, *dir))
	if err != nil {
		return fail(err)
	}
	o, err := s3Options(c.db)
	if err != nil {
		return fail(err)
	}
	remote, err := files.S3FromEnv(os.Getenv, o)
	if err != nil {
		return fail(err)
	}
	if err := remote.Check(ctx); err != nil {
		return fail(err)
	}
	db, err := c.pool(ctx)
	if err != nil {
		return fail(err)
	}
	defer db.Close()
	if *del {
		// a kernel still serving from the source would 404 on every moved blob and could race its uploads against
		// the deletes (review 18.14a L8): the move's last run is with serve stopped
		if n, err := servingKernels(ctx, db); err != nil {
			return fail(err)
		} else if n > 0 {
			return fail(fmt.Errorf("--delete-source: %d kernel(s) are connected to this database (rangka serve listening for events); stop them first, or run without --delete-source", n))
		}
		fmt.Fprintln(os.Stderr, "rangka: --delete-source: run it only with every rangka serve of this database stopped")
	}
	if claim {
		// a copy of the database pointed at production's bucket must not write or delete there (review 18.14a N1):
		// the prefix's owner marker names this database, or is claimed for it now
		id, err := store.InstallationID(ctx, db)
		if err != nil {
			return fail(err)
		}
		name, err := store.DatabaseName(ctx, db)
		if err != nil {
			return fail(err)
		}
		remote.SetOwner(files.Owner{ID: id, Database: name, Adopt: *adopt, Override: "--adopt-bucket"})
		if err := remote.Claim(ctx); err != nil {
			return fail(err)
		}
	}
	sql := "select org_id, sha256 from rk_attachments"
	var qargs []any
	if *org != "" {
		sql += " where org_id = $1"
		qargs = append(qargs, *org)
	}
	r, err := db.Query(ctx, sql+` group by org_id, sha256 order by org_id collate "C", sha256 collate "C"`, qargs...)
	if err != nil {
		return fail(err)
	}
	blobs := make([]files.Blob, len(r.Rows))
	for i, row := range r.Rows {
		blobs[i] = files.Blob{Org: row[0].(string), Sum: row[1].(string)}
	}
	var from, dst files.Store = local, remote
	if *to == "local" {
		from, dst = remote, local
	}
	fmt.Printf("moving %d blob(s) from %s to %s\n", len(blobs), from.Root(), dst.Root())
	rep, err := files.Migrate(ctx, blobs, from, dst, files.MigrateOptions{Verify: *verify, DeleteSource: *del,
		Progress: func(b files.Blob, what string) {
			if !*quiet {
				fmt.Printf("%s/%s %s\n", b.Org, b.Sum, what)
			}
		}})
	if err != nil {
		return fail(err)
	}
	fmt.Printf("%d copied (%d bytes), %d already there, %d source(s) deleted, %d failed\n", rep.Copied, rep.Bytes, rep.Skipped, rep.Deleted, len(rep.Failed))
	for _, f := range rep.Failed {
		fmt.Fprintln(os.Stderr, "rangka: failed:", f)
	}
	if len(rep.Failed) > 0 {
		fmt.Fprintln(os.Stderr, "rangka: fix the failures and run the same command again; it skips what is already there")
		return 1
	}
	if *to == "s3" {
		fmt.Println("done: set RANGKA_FILES_DRIVER=s3 (and keep the RANGKA_S3_* variables) for serve, then restart it")
	} else {
		fmt.Println("done: unset RANGKA_FILES_DRIVER (or set it to local) for serve, then restart it")
	}
	return 0
}

// servingKernels counts the other connections listening for the kernel's events: each running rangka serve holds
// one (internal/realtime). A request-only kernel holds none, so this is a guard, not a proof.
func servingKernels(ctx context.Context, db *pg.Pool) (int64, error) {
	r, err := db.Query(ctx, `select count(*) from pg_stat_activity where datname = current_database()
		and pid <> pg_backend_pid() and query ilike 'listen%' and query ilike $1`, "%"+store.EventsChannel+"%")
	if err != nil {
		return 0, err
	}
	return r.Rows[0][0].(int64), nil
}
