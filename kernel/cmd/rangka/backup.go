package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
)

// cmdBackup writes one verified archive: rangka backup [--out file | --to s3 [--keep N] [--keep-days D]] [--org id]
// [--files dir]; rangka backup list lists the archives in the backup bucket.
func cmdBackup(args []string) int {
	if len(args) > 0 && args[0] == "list" {
		return cmdBackupList(args[1:])
	}
	fs := flag.NewFlagSet("backup", flag.ExitOnError)
	var c common
	c.flags(fs)
	out := fs.String("out", "", "archive path (default rangka-<org|all>-<YYYYMMDD-HHMMSS>.tar.gz)")
	org := fs.String("org", "", "back up one organisation (default: the whole database)")
	files := fs.String("files", envOr("RANGKA_FILES_DIR", ""), "uploads directory (default: $RANGKA_FILES_DIR, else system.rk files.path, else ./data/files; relative to the working directory, like serve)")
	fs.StringVar(files, "files-dir", envOr("RANGKA_FILES_DIR", ""), "same as --files (the flag name serve and migrate use)")
	to := fs.String("to", "", "s3: stream the archive into the backup bucket (RANGKA_S3_*, RANGKA_S3_BACKUP_BUCKET, RANGKA_S3_BACKUP_PREFIX) instead of a file")
	keep := fs.Int("keep", 0, "with --to s3: keep the newest N archives of this scope (0 = no count limit)")
	keepDays := fs.Int("keep-days", 0, "with --to s3: delete archives of this scope older than D days that are not among the newest --keep (0 = no age limit)")
	partMB := fs.Int("part-mb", backup.DefaultPartMB, "with --to s3: multipart part size in MiB (5 to 5120; one part is in memory at a time)")
	fs.Parse(reorder(args))
	ctx := context.Background()
	now := time.Now()
	switch {
	case *to != "" && *to != "s3":
		return fail(fmt.Errorf("--to %q: only s3", *to))
	case *to == "s3" && *out != "":
		return fail(fmt.Errorf("--out and --to s3 exclude each other"))
	case *to == "" && (*keep != 0 || *keepDays != 0):
		return fail(fmt.Errorf("--keep and --keep-days need --to s3"))
	}
	var reg *meta.Registry
	if c.site != "" {
		var err error
		if reg, err = c.registry(); err != nil {
			fmt.Fprintln(os.Stderr, "rangka: warning: metadata did not load, using the default files dir:", err)
		}
	}
	blobs, err := blobStore(reg, c.db)
	if err != nil {
		return fail(err)
	}
	if *to == "s3" {
		return backupToS3(ctx, &c, backup.Options{Org: *org, SiteDir: c.site, AppsDir: c.apps, ModulesDir: c.modulesDir(),
			ConnectorsDir: c.connectorsDir(), FilesDir: backup.FilesDir(reg, *files), Blobs: blobs, Version: Version,
			Now: func() time.Time { return now }}, *keep, *keepDays, *partMB)
	}
	if *out == "" {
		who := *org
		if who == "" {
			who = "all"
		}
		*out = fmt.Sprintf("rangka-%s-%s.tar.gz", who, now.Format("20060102-150405"))
	}
	if *files == "" {
		*files = backup.FilesDir(reg, "")
	}
	db, err := c.pool(ctx)
	if err != nil {
		return fail(err)
	}
	defer db.Close()
	// write next to the target and rename, so a failed run never leaves a complete-looking archive
	// 0600: the archive holds password, token and session hashes and the OIDC signing key
	tmp := *out + ".partial"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err == nil {
		err = f.Chmod(0o600) // also when a stale .partial with wider permissions was there
	}
	if err != nil {
		if f != nil {
			f.Close()
			os.Remove(tmp)
		}
		return fail(err)
	}
	m, err := backup.Write(ctx, db, f, backup.Options{Org: *org, SiteDir: c.site, AppsDir: c.apps, ModulesDir: c.modulesDir(), ConnectorsDir: c.connectorsDir(),
		FilesDir: *files, Blobs: blobs, Version: Version,
		Now: func() time.Time { return now }})
	if err == nil {
		err = f.Sync() // on disk before the rename makes it look complete
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, *out)
	}
	if err != nil {
		os.Remove(tmp)
		return fail(err)
	}
	var rows int64
	for _, t := range m.Tables {
		rows += t.Rows
	}
	fmt.Printf("backup %s: %d table(s), %d row(s), %d file(s)\n", *out, len(m.Tables), rows, len(m.Files))
	if m.UnsealedTwoFactor > 0 { // contract 0100 §9
		fmt.Fprintf(os.Stderr, "WARNING: this archive holds %d two-factor secret(s) UNENCRYPTED (the kernel has no RANGKA_MASTER_KEY): "+
			"whoever reads the archive can make those people's sign-in codes. Keep it as safe as the database, or set RANGKA_MASTER_KEY "+
			"(rangka keygen) and let each secret be sealed at its next use before backing up.\n", m.UnsealedTwoFactor)
	}
	if len(m.KEKIDs) > 0 {
		fmt.Printf("connector secrets are encrypted: keep RANGKA_MASTER_KEY (id %s) apart from this archive\n", strings.Join(m.KEKIDs, ", "))
	}
	return 0
}

// backupToS3 streams one archive into the backup bucket, then applies the retention flags to its scope.
func backupToS3(ctx context.Context, c *common, o backup.Options, keep, keepDays, partMB int) int {
	t, err := backupTarget(c.db)
	if err != nil {
		return fail(err)
	}
	db, err := c.pool(ctx)
	if err != nil {
		return fail(err)
	}
	defer db.Close()
	now := o.Now()
	name := backup.ArchiveName(o.Org, now)
	m, size, err := t.Write(ctx, db, name, o, partMB)
	if err != nil {
		return fail(err)
	}
	var rows int64
	for _, tb := range m.Tables {
		rows += tb.Rows
	}
	fmt.Printf("backup s3://%s/%s%s: %d bytes, %d table(s), %d row(s), %d file(s)\n", t.C.Bucket(), t.Prefix, name, size, len(m.Tables), rows, len(m.Files))
	if len(m.KEKIDs) > 0 {
		fmt.Printf("connector secrets are encrypted: keep RANGKA_MASTER_KEY (id %s) apart from this archive\n", strings.Join(m.KEKIDs, ", "))
	}
	deleted, err := t.Retain(ctx, o.Org, keep, keepDays, now, name)
	for _, d := range deleted {
		fmt.Printf("retention: deleted %s\n", d)
	}
	if err != nil {
		return fail(fmt.Errorf("retention (the new archive is stored): %w", err))
	}
	return 0
}

// cmdRestore rebuilds an archive into an empty database: rangka restore <file> --db <url> [--into dir] [--files dir].
func cmdRestore(args []string) int {
	fs := flag.NewFlagSet("restore", flag.ExitOnError)
	var c common
	c.flags(fs)
	into := fs.String("into", "", "directory for the archived site/, apps/, modules/ and connectors/ (default ./restore-<archive name>)")
	files := fs.String("files", envOr("RANGKA_FILES_DIR", ""), "uploads directory (default: $RANGKA_FILES_DIR, else the archived system.rk files.path, else ./data/files; relative to the working directory)")
	fromS3 := fs.Bool("s3", false, "the archive is a name in the backup bucket (rangka backup list), not a file")
	live := fs.Bool("into-live-bucket", false, "with RANGKA_FILES_DRIVER=s3: write blobs into a prefix that already holds some or names another database as its owner, and make it this database's; only when this database replaces the one that wrote it (contract 0097 §6)")
	fs.Parse(reorder(args))
	filesSet := false
	fs.Visit(func(f *flag.Flag) { filesSet = filesSet || f.Name == "files" })
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: rangka restore <file> | --s3 <archive name> --db <url> [--into dir] [--files dir]")
		return 2
	}
	archive := fs.Arg(0)
	// with RANGKA_FILES_DRIVER=s3 the blobs go into the attachments bucket (contract 0097 §6)
	blobs, err := blobStore(nil, c.db)
	if err != nil {
		return fail(err)
	}
	if blobs == nil && *live {
		return fail(fmt.Errorf("--into-live-bucket applies to the s3 files driver only (RANGKA_FILES_DRIVER=s3)"))
	}
	if blobs != nil {
		if filesSet {
			return fail(fmt.Errorf("--files: RANGKA_FILES_DRIVER=s3 restores the attachments into %s; unset it to restore into a directory", blobs.Root()))
		}
		*files = "" // RANGKA_FILES_DIR does not apply to the s3 driver
	}
	if *fromS3 {
		t, err := backupTarget(c.db)
		if err != nil {
			return fail(err)
		}
		tmp, err := os.MkdirTemp("", "rangka-restore-s3-")
		if err != nil {
			return fail(err)
		}
		defer os.RemoveAll(tmp)
		local := filepath.Join(tmp, filepath.Base(archive))
		n, err := t.Download(context.Background(), archive, local)
		if err != nil {
			return fail(err)
		}
		fmt.Printf("downloaded s3://%s/%s%s (%d bytes)\n", t.C.Bucket(), t.Prefix, archive, n)
		archive = local
	}
	if *into == "" {
		base := filepath.Base(archive)
		base = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(base, ".gz"), ".tgz"), ".tar")
		*into = "restore-" + base
	}
	ctx := context.Background()
	db, err := c.pool(ctx)
	if err != nil {
		return fail(err)
	}
	defer db.Close()
	// the package cache belongs to the live configuration (--packages, $RANGKA_PACKAGES, else beside --site): resolved
	// before the site is rebased to <into>/site, where no cache lives (contract 0004 §4)
	cacheDir := c.packagesDir()
	var missing []string
	m, err := backup.Restore(ctx, db, archive, backup.RestoreOptions{Version: Version, Into: *into, FilesDir: *files, Blobs: blobs, IntoLiveBucket: *live,
		Registry: func(d backup.Dirs) (*meta.Registry, error) {
			// only what the archive holds: never the host's modules or connectors next to --apps
			rc := c
			rc.apps, rc.site, rc.modules, rc.connectors = d.Apps, d.Site, d.Modules, d.Connectors
			if cacheDir != "" {
				rc.packages = cacheDir
			}
			reg, miss, err := rc.restoreRegistry()
			missing = miss
			return reg, err
		}})
	if err != nil {
		return fail(err)
	}
	var rows int64
	for _, t := range m.Tables {
		rows += t.Rows
	}
	org := m.Org
	if org == "" {
		org = "all orgs"
	}
	w := out()
	fmt.Fprintf(w, "restored %s (%s, %s, rangka %s): %d table(s), %d row(s), %d file(s) into %s; verified\n",
		archive, org, m.CreatedAt.Format(time.RFC3339), m.Version, len(m.Tables), rows, len(m.Files), *into)
	if len(m.KEKIDs) > 0 {
		fmt.Fprintf(w, "connector secrets need RANGKA_MASTER_KEY with id %s (rangka serve refuses to read them with another key)\n", strings.Join(m.KEKIDs, ", "))
	}
	if len(missing) > 0 {
		fmt.Fprintf(w, "Paket di rangka.lock yang tidak ada di cache: %s\n", strings.Join(missing, ", "))
		site := filepath.Join(*into, "site")
		cache := cacheDir
		if cache == "" {
			cache = pkg.DefaultDir(site)
		}
		fmt.Fprintf(w, "Ambil lagi dengan: rangka packages fetch --site %s --packages %s (lalu rangka migrate)\n", site, cache)
	}
	return 0
}
