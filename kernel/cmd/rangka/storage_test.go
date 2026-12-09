package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/files"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/s3/s3test"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

func setS3(t *testing.T, srv *s3test.Server) {
	t.Setenv("RANGKA_S3_ENDPOINT", "http://"+srv.Addr())
	t.Setenv("RANGKA_S3_ALLOW_HTTP", "true")
	t.Setenv("RANGKA_S3_BUCKET", "files")
	t.Setenv("RANGKA_S3_BACKUP_BUCKET", "backups")
	t.Setenv("RANGKA_S3_ACCESS_KEY_ID", srv.AccessKey)
	t.Setenv("RANGKA_S3_SECRET_ACCESS_KEY", srv.SecretKey)
	t.Setenv("RANGKA_FILES_DRIVER", "")
	t.Setenv("RANGKA_ADDR", "")
}

// TestFilesMigrateCommand: rangka files migrate moves every attachment blob to the bucket and back, and a second
// run copies nothing.
func TestFilesMigrateCommand(t *testing.T) {
	url := testdb.New(t)
	srv := s3test.New(t, "files", "backups")
	setS3(t, srv)
	ctx := context.Background()
	db, err := pg.NewPool(ctx, url, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(ctx, "create table rk_attachments (id text primary key, org_id text, sha256 text)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, installationDDL); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	local, _ := files.NewLocal(filepath.Join(dir, "files"))
	var sums []string
	for i, org := range []string{"kopi-senja", "toko-b", "toko-b"} {
		sum, _, err := local.Put(org, strings.NewReader(strings.Repeat("lampiran ", i+1)))
		if err != nil {
			t.Fatal(err)
		}
		sums = append(sums, sum)
		if _, err := db.Exec(ctx, "insert into rk_attachments values ($1, $2, $3)", "att_"+sum[:8], org, sum); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"migrate", "--quiet", "--db", url, "--files-dir", filepath.Join(dir, "files")}
	if code := cmdFiles(append(args, "--to", "s3")); code != 0 {
		t.Fatalf("to s3: exit %d", code)
	}
	if keys := srv.Keys("files"); len(keys) != 4 || keys[0] != "files/"+files.OwnerKey || !strings.HasPrefix(keys[1], "files/kopi-senja/") {
		t.Fatalf("bucket: %v", keys)
	}
	srv.Log()
	if code := cmdFiles(append(args, "--to", "s3")); code != 0 {
		t.Fatalf("again: exit %d", code)
	}
	for _, r := range srv.Log() {
		if r.Method == "PUT" {
			t.Fatal("the second run uploaded again")
		}
	}
	back := filepath.Join(dir, "back")
	if code := cmdFiles([]string{"migrate", "--db", url, "--files-dir", back, "--to", "local", "--org", "toko-b", "--quiet"}); code != 0 {
		t.Fatalf("to local: exit %d", code)
	}
	for i, s := range sums {
		org := []string{"kopi-senja", "toko-b", "toko-b"}[i]
		_, err := os.Stat(filepath.Join(back, org, s[:2], s))
		if (org == "toko-b") != (err == nil) {
			t.Fatalf("%s/%s: %v", org, s, err)
		}
	}
	// a blob lost locally comes back from the bucket
	lost := filepath.Join(dir, "files", "kopi-senja", sums[0][:2], sums[0])
	os.Remove(lost)
	if code := cmdFiles([]string{"migrate", "--db", url, "--files-dir", filepath.Join(dir, "files"), "--to", "local", "--quiet"}); code != 0 {
		t.Fatalf("back with the blob still in the bucket: exit %d", code)
	}
	if _, err := os.Stat(lost); err != nil {
		t.Fatal(err)
	}
	// a blob missing at both ends fails the run
	os.Remove(lost)
	srv.SetObject("files", "files/kopi-senja/"+sums[0][:2]+"/"+sums[0], nil)
	if code := cmdFiles([]string{"migrate", "--db", url, "--files-dir", filepath.Join(dir, "files"), "--to", "local", "--quiet"}); code != 1 {
		t.Fatalf("damaged blob: exit %d", code)
	}
	// --delete-source while a kernel listens for events on this database is refused (review 18.14a L8)
	l, err := db.Listen(ctx, "rk_events")
	if err != nil {
		t.Fatal(err)
	}
	if code := cmdFiles([]string{"migrate", "--quiet", "--delete-source", "--db", url, "--files-dir", back, "--to", "s3", "--org", "toko-b"}); code != 1 {
		t.Fatalf("delete-source with a serve: exit %d", code)
	}
	l.Close()
	if code := cmdFiles([]string{"migrate", "--quiet", "--delete-source", "--db", url, "--files-dir", back, "--to", "s3", "--org", "toko-b"}); code != 0 {
		t.Fatalf("delete-source with serve stopped: exit %d", code)
	}
	if code := cmdFiles([]string{"migrate", "--db", url, "--to", "sideways"}); code != 2 {
		t.Fatalf("bad --to: exit %d", code)
	}
}

// TestBackupToS3Command: rangka backup --to s3 streams the archive into the backup bucket, applies retention to
// its scope only, backup list shows it, and restore --s3 reads it back.
func TestBackupToS3Command(t *testing.T) {
	url := testdb.New(t)
	srv := s3test.New(t, "files", "backups")
	setS3(t, srv)
	dir := t.TempDir()
	apps := filepath.Join(dir, "apps")
	os.MkdirAll(apps, 0o755)
	old := backup.ArchiveName("", time.Now().Add(-48*time.Hour))
	otherScope := backup.ArchiveName("toko-b", time.Now().Add(-48*time.Hour))
	db, err := pg.NewPool(context.Background(), url, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(context.Background(), "create table notes (id int primary key, body text); insert into notes values (1, 'halo')"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	srv.SetObject("backups", "backups/"+old, []byte("old"))
	srv.SetObject("backups", "backups/"+otherScope, []byte("old"))
	if code := cmdBackup([]string{"--db", url, "--apps", apps, "--files", filepath.Join(dir, "files"), "--to", "s3", "--keep", "1"}); code != 0 {
		t.Fatalf("backup --to s3: exit %d", code)
	}
	keys := srv.Keys("backups")
	if len(keys) != 2 || keys[0] == "backups/"+old || !contains(keys, "backups/"+otherScope) {
		t.Fatalf("after retention: %v", keys)
	}
	var name string
	for _, k := range keys {
		if strings.HasPrefix(k, "backups/rangka-_all-") {
			name = strings.TrimPrefix(k, "backups/")
		}
	}
	obj, _ := srv.Object("backups", "backups/"+name)
	if !bytes.HasPrefix(obj.Data, []byte{0x1f, 0x8b}) {
		t.Fatal("not a gzip archive")
	}
	if code := cmdBackup([]string{"list", "--json"}); code != 0 {
		t.Fatalf("backup list: exit %d", code)
	}
	for _, bad := range [][]string{
		{"--db", url, "--apps", apps, "--to", "s3", "--out", "x.tar.gz"},
		{"--db", url, "--apps", apps, "--keep", "3"},
		{"--db", url, "--apps", apps, "--to", "ftp"},
	} {
		if code := cmdBackup(bad); code == 0 {
			t.Fatalf("%v accepted", bad)
		}
	}
	// restore --s3: downloaded, checked and restored into an empty database
	dst := testdb.New(t)
	into := filepath.Join(dir, "restored")
	if code := cmdRestore([]string{name, "--s3", "--db", dst, "--apps", apps, "--into", into, "--files", filepath.Join(dir, "rfiles")}); code != 0 {
		t.Fatalf("restore --s3: exit %d", code)
	}
	rdb, err := pg.NewPool(context.Background(), dst, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer rdb.Close()
	if r, err := rdb.Query(context.Background(), "select body from notes"); err != nil || len(r.Rows) != 1 || r.Rows[0][0] != "halo" {
		t.Fatalf("restored: %v %v", r, err)
	}
	// --into-live-bucket without the s3 driver is an error (review 18.14a N6)
	if code := cmdRestore([]string{name, "--s3", "--into-live-bucket", "--db", testdb.New(t), "--apps", apps, "--into", filepath.Join(dir, "r6")}); code != 1 {
		t.Fatalf("--into-live-bucket without s3: exit %d", code)
	}
	// with the s3 driver, --files is an error, and a used prefix is refused (review 18.14a M2)
	t.Setenv("RANGKA_FILES_DRIVER", "s3")
	srv.SetObject("files", "files/kopi-senja/ab/"+strings.Repeat("a", 64), []byte("x"))
	if code := cmdRestore([]string{name, "--s3", "--db", testdb.New(t), "--apps", apps, "--into", filepath.Join(dir, "r3"), "--files", filepath.Join(dir, "f3")}); code != 1 {
		t.Fatalf("--files with s3: exit %d", code)
	}
	if code := cmdRestore([]string{name, "--s3", "--db", testdb.New(t), "--apps", apps, "--into", filepath.Join(dir, "r4")}); code != 1 {
		t.Fatalf("used prefix: exit %d", code)
	}
	if code := cmdRestore([]string{name, "--s3", "--into-live-bucket", "--db", testdb.New(t), "--apps", apps, "--into", filepath.Join(dir, "r5")}); code != 0 {
		t.Fatalf("--into-live-bucket: exit %d", code)
	}
	// the prefix now names that restored database (review 18.14a N1), and the next restore is refused by its marker
	if _, ok := srv.Object("files", "files/"+files.OwnerKey); !ok {
		t.Fatal("restore did not claim the prefix")
	}
	if code := cmdRestore([]string{name, "--s3", "--db", testdb.New(t), "--apps", apps, "--into", filepath.Join(dir, "r7")}); code != 1 {
		t.Fatalf("claimed prefix: exit %d", code)
	}
	t.Setenv("RANGKA_FILES_DRIVER", "")
	if code := cmdRestore([]string{"rangka-all-20000101-000000.tar.gz", "--s3", "--db", dst, "--into", filepath.Join(dir, "r2")}); code == 0 {
		t.Fatal("restore of a missing archive succeeded")
	}
}

// installationDDL is rk_installation as the kernel tables create it.
const installationDDL = "create table rk_installation (id text primary key, created_at timestamptz not null default now())"

// TestFilesMigrateOwner (review 18.14a N1): files migrate claims the prefix when it writes or deletes there; a copy
// of the database (another rk_installation) is refused for --to s3 and --delete-source and leaves production's
// blobs alone, may still read them (--to local), and --adopt-bucket takes the prefix over.
func TestFilesMigrateOwner(t *testing.T) {
	srv := s3test.New(t, "files", "backups")
	setS3(t, srv)
	ctx := context.Background()
	mk := func() (string, *pg.Pool) {
		url := testdb.New(t)
		db, err := pg.NewPool(ctx, url, 2)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(db.Close)
		if _, err := db.Exec(ctx, "create table rk_attachments (id text primary key, org_id text, sha256 text); "+installationDDL); err != nil {
			t.Fatal(err)
		}
		return url, db
	}
	prodURL, prod := mk()
	copyURL, cp := mk()
	dir := t.TempDir()
	local, _ := files.NewLocal(filepath.Join(dir, "files"))
	sum, _, err := local.Put("kopi-senja", strings.NewReader("lampiran"))
	if err != nil {
		t.Fatal(err)
	}
	for _, db := range []*pg.Pool{prod, cp} {
		if _, err := db.Exec(ctx, "insert into rk_attachments values ('a1', 'kopi-senja', $1)", sum); err != nil {
			t.Fatal(err)
		}
	}
	key := "files/kopi-senja/" + sum[:2] + "/" + sum
	// an unmarked bucket that already holds the blob (from before markers): claimed by the first run
	srv.SetObject("files", key, []byte("lampiran"))
	run := func(url string, args ...string) int {
		return cmdFiles(append([]string{"migrate", "--quiet", "--db", url}, args...))
	}
	if code := run(prodURL, "--to", "s3", "--files-dir", filepath.Join(dir, "files")); code != 0 {
		t.Fatalf("production to s3: exit %d", code)
	}
	prodID, _ := store.InstallationID(ctx, prod)
	marker := func() string {
		o, ok := srv.Object("files", "files/"+files.OwnerKey)
		if !ok {
			t.Fatal("no owner marker")
		}
		var m files.Marker
		json.Unmarshal(o.Data, &m)
		return m.Installation
	}
	if marker() != prodID {
		t.Fatal("not claimed for production")
	}
	// the copy: refused where it would write or delete, production's blob kept
	if code := run(copyURL, "--to", "local", "--delete-source", "--files-dir", filepath.Join(dir, "copy")); code != 1 {
		t.Fatalf("copy --delete-source: exit %d", code)
	}
	if code := run(copyURL, "--to", "s3", "--files-dir", filepath.Join(dir, "files")); code != 1 {
		t.Fatalf("copy to s3: exit %d", code)
	}
	if _, ok := srv.Object("files", key); !ok || marker() != prodID {
		t.Fatal("the copy touched production's prefix")
	}
	// reading is not refused, and claims nothing
	if code := run(copyURL, "--to", "local", "--files-dir", filepath.Join(dir, "copy")); code != 0 {
		t.Fatalf("copy to local: exit %d", code)
	}
	if code := run(copyURL, "--to", "local", "--adopt-bucket", "--files-dir", filepath.Join(dir, "copy")); code != 2 {
		t.Fatalf("--adopt-bucket on a read: exit %d", code)
	}
	if marker() != prodID {
		t.Fatal("a read claimed the prefix")
	}
	// adopt: the copy replaces production
	if code := run(copyURL, "--to", "s3", "--adopt-bucket", "--files-dir", filepath.Join(dir, "files")); code != 0 {
		t.Fatalf("adopt: exit %d", code)
	}
	if copyID, _ := store.InstallationID(ctx, cp); marker() != copyID {
		t.Fatal("--adopt-bucket did not rewrite the marker")
	}
	if code := run(prodURL, "--to", "local", "--delete-source", "--files-dir", filepath.Join(dir, "prod")); code != 1 {
		t.Fatalf("the replaced database deletes: exit %d", code)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// TestPreMigrateBackupReadsS3: with the s3 driver the production backup before `rangka migrate` archives the
// attachment blobs from the bucket. Before, it looked only in the files dir and refused with missing blobs.
func TestPreMigrateBackupReadsS3(t *testing.T) {
	url := testdb.New(t)
	srv := s3test.New(t, "files", "backups")
	setS3(t, srv)
	ctx := context.Background()
	db, err := pg.NewPool(ctx, url, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(ctx, "create table rk_orgs (id text primary key, sandbox boolean not null default false); create table rk_attachments (id text primary key, org_id text, sha256 text)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, installationDDL); err != nil {
		t.Fatal(err)
	}
	body := []byte("lampiran di bucket")
	sum := fmt.Sprintf("%x", sha256.Sum256(body))
	srv.SetObject("files", "files/kopi-senja/"+sum[:2]+"/"+sum, body)
	if _, err := db.Exec(ctx, "insert into rk_attachments values ('att_1', 'kopi-senja', $1)", sum); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	apps := filepath.Join(dir, "apps")
	os.MkdirAll(apps, 0o755)
	t.Setenv("RANGKA_ENV", "production")
	t.Setenv("RANGKA_BACKUP_DIR", filepath.Join(dir, "backups"))
	c := &common{apps: apps, db: url}
	steps := []store.Step{{SQL: "select 1"}}
	// the files dir is empty: only the bucket has the blob
	t.Setenv("RANGKA_FILES_DRIVER", "s3")
	if err := preBackup(db, c, nil, filepath.Join(dir, "files"))(ctx, steps); err != nil {
		t.Fatalf("s3 driver: %v", err)
	}
	t.Setenv("RANGKA_FILES_DRIVER", "")
	if err := preBackup(db, c, nil, filepath.Join(dir, "files"))(ctx, steps); err == nil {
		t.Fatal("local driver with the blob only in the bucket: backup succeeded")
	}
}
