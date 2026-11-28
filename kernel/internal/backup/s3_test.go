package backup_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/files"
	"github.com/rangka-os/rangka-os/kernel/internal/s3"
	"github.com/rangka-os/rangka-os/kernel/internal/s3/s3test"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

func s3env(srv *s3test.Server, extra ...string) func(string) string {
	env := map[string]string{
		"RANGKA_S3_ENDPOINT": srv.Endpoint(), "RANGKA_S3_ALLOW_HTTP": "true", "RANGKA_S3_BUCKET": "files",
		"RANGKA_S3_BACKUP_BUCKET": "backups", "RANGKA_S3_ACCESS_KEY_ID": srv.AccessKey,
		"RANGKA_S3_SECRET_ACCESS_KEY": srv.SecretKey, "RANGKA_S3_SSE": "AES256",
	}
	for i := 0; i+1 < len(extra); i += 2 {
		env[extra[i]] = extra[i+1]
	}
	return func(k string) string { return env[k] }
}

func s3store(t *testing.T, srv *s3test.Server, extra ...string) *files.S3 {
	t.Helper()
	st, err := files.S3FromEnv(s3env(srv, extra...), s3.Options{Dial: srv.Dial})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func s3target(t *testing.T, srv *s3test.Server) *backup.S3Target {
	t.Helper()
	tg, err := backup.S3TargetFromEnv(s3env(srv), s3.Options{Dial: srv.Dial})
	if err != nil {
		t.Fatal(err)
	}
	return tg
}

// attachS3 stores a blob in st and adds its rk_attachments row.
func (s *source) attachS3(t *testing.T, st files.Store, org, record string, blob []byte) *store.Attachment {
	t.Helper()
	sum, size, err := st.Put(org, bytes.NewReader(blob))
	if err != nil {
		t.Fatal(err)
	}
	att := &store.Attachment{Org: org, Model: "deal", Record: record, Filename: "bast.pdf",
		ContentType: "application/pdf", Size: size, SHA256: sum, CreatedBy: "ceo@saga.co.id"}
	if err := store.InsertAttachment(context.Background(), s.db, att); err != nil {
		t.Fatal(err)
	}
	return att
}

// TestS3BackupRoundTrip: with the s3 files driver, an archive streamed into the backup bucket (multipart, SSE)
// carries the blobs read from the files bucket, lists, downloads and restores into another bucket and into a
// files dir: the archive format is the same for both drivers.
func TestS3BackupRoundTrip(t *testing.T) {
	ctx := context.Background()
	srv := s3test.New(t, "files", "backups", "files2")
	s := newSource(t)
	st := s3store(t, srv)
	big := make([]byte, 7<<20) // incompressible: the archive needs two parts of 5 MiB
	rand.Read(big)
	a1 := s.attachS3(t, st, "kopi-senja", "DEAL-00011", big)
	a2 := s.attachS3(t, st, "kopi-senja", "DEAL-00012", []byte("<svg onload=alert(1)>"))
	// a site .env is never archived
	if err := os.WriteFile(filepath.Join(s.site, ".env"), []byte("RANGKA_S3_SECRET_ACCESS_KEY=never-archived\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tg := s3target(t, srv)
	name := backup.ArchiveName("", fixedNow())
	m, size, err := tg.Write(ctx, s.db, name, backup.Options{SiteDir: s.site, AppsDir: s.apps, FilesDir: filepath.Join(t.TempDir(), "unused"),
		Blobs: st, Version: version, Now: fixedNow}, 5)
	if err != nil {
		t.Fatal(err)
	}
	obj, ok := srv.Object("backups", "backups/"+name)
	if !ok || int64(len(obj.Data)) != size || obj.Parts < 2 || obj.Header.Get("X-Amz-Server-Side-Encryption") != "AES256" {
		t.Fatalf("archive object: ok %v, %d bytes (%d), %d parts, %v", ok, len(obj.Data), size, obj.Parts, obj.Header)
	}
	if srv.Uploads() != 0 {
		t.Fatal("an upload was left open")
	}
	var paths []string
	for _, f := range m.Files {
		paths = append(paths, f.Path)
		if strings.HasSuffix(f.Path, ".env") {
			t.Fatalf("archived %s", f.Path)
		}
	}
	for _, a := range []*store.Attachment{a1, a2} {
		rel, _ := files.BlobRel(a.Org, a.SHA256)
		if !contains(paths, "files/"+rel) {
			t.Fatalf("blob %s not archived: %v", rel, paths)
		}
	}
	if bytes.Contains(obj.Data, []byte("never-archived")) {
		t.Fatal("the .env reached the archive")
	}
	list, err := tg.List(ctx)
	if err != nil || len(list) != 1 || list[0].Name != name || !list[0].Whole || list[0].Org != "" || list[0].Size != size {
		t.Fatalf("list: %+v %v", list, err)
	}
	local := filepath.Join(t.TempDir(), name)
	if n, err := tg.Download(ctx, name, local); err != nil || n != size {
		t.Fatalf("download: %d %v", n, err)
	}
	if fi, _ := os.Stat(local); fi.Mode().Perm() != 0o600 {
		t.Fatalf("download mode %v", fi.Mode())
	}
	if _, err := tg.Download(ctx, name, local); err == nil {
		t.Fatal("download overwrote a file")
	}
	if _, err := tg.Download(ctx, "../etc/passwd", local+"x"); err == nil {
		t.Fatal("download of a non-archive name")
	}
	// into the live prefix: refused, the copy would delete production's blobs (review 18.14a M2)
	live := pool(t, testdb.New(t))
	ol := restoreOpts(t)
	ol.FilesDir, ol.Blobs = "", st
	if _, err := backup.Restore(ctx, live, local, ol); err == nil || !strings.Contains(err.Error(), "already holds attachments") {
		t.Fatalf("live prefix: %v", err)
	}
	if n := count(t, live, "select count(*) from pg_class where relnamespace = 'public'::regnamespace and relkind = 'r'"); n != 0 {
		t.Fatalf("the refused restore wrote %d tables", n)
	}
	// a files dir next to the s3 driver is an error, not silently ignored
	of := restoreOpts(t)
	of.Blobs = s3store(t, srv, "RANGKA_S3_BUCKET", "files2")
	if _, err := backup.Restore(ctx, live, local, of); err == nil || !strings.Contains(err.Error(), "is not used") {
		t.Fatalf("files dir with s3: %v", err)
	}
	// the disaster case, said explicitly: the bucket survived, the database is rebuilt
	ol.IntoLiveBucket = true
	if _, err := backup.Restore(ctx, live, local, ol); err != nil {
		t.Fatalf("into the live bucket: %v", err)
	}
	// into another bucket
	dst := pool(t, testdb.New(t))
	o := restoreOpts(t)
	o.FilesDir = ""
	o.Blobs = s3store(t, srv, "RANGKA_S3_BUCKET", "files2")
	if _, err := backup.Restore(ctx, dst, local, o); err != nil {
		t.Fatal(err)
	}
	for _, a := range []*store.Attachment{a1, a2} {
		rel, _ := files.BlobRel(a.Org, a.SHA256)
		got, ok := srv.Object("files2", "files/"+rel)
		want, _ := srv.Object("files", "files/"+rel)
		if !ok || !bytes.Equal(got.Data, want.Data) {
			t.Fatalf("restored blob %s", rel)
		}
	}
	// a second restore into the now used prefix is refused as well
	if _, err := backup.Restore(ctx, pool(t, testdb.New(t)), local, o); err == nil {
		t.Fatal("restore into a used prefix")
	}
	// and into a files dir (local driver)
	dst2 := pool(t, testdb.New(t))
	o2 := restoreOpts(t)
	if _, err := backup.Restore(ctx, dst2, local, o2); err != nil {
		t.Fatal(err)
	}
	rel, _ := files.BlobRel(a1.Org, a1.SHA256)
	if b, err := os.ReadFile(filepath.Join(o2.FilesDir, filepath.FromSlash(rel))); err != nil || !bytes.Equal(b, big) {
		t.Fatalf("local restore: %v", err)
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

// TestS3BackupFailures: a failing archive leaves nothing in the bucket; a missing or damaged blob fails the backup.
func TestS3BackupFailures(t *testing.T) {
	ctx := context.Background()
	srv := s3test.New(t, "files", "backups")
	s := newSource(t)
	st := s3store(t, srv)
	tg := s3target(t, srv)
	name := backup.ArchiveName("kopi-senja", fixedNow())
	// an unknown org: Write fails before the first byte
	if _, _, err := tg.Write(ctx, s.db, backup.ArchiveName("nope", fixedNow()), backup.Options{Org: "nope", SiteDir: s.site, AppsDir: s.apps, Blobs: st, Version: version}, 5); err == nil {
		t.Fatal("no error")
	}
	big := make([]byte, 12<<20)
	rand.Read(big)
	att := s.attachS3(t, st, "kopi-senja", "DEAL-00011", big)
	rel, _ := files.BlobRel(att.Org, att.SHA256)
	// a damaged blob of the same size: found while streaming, after parts were sent, so the upload is aborted
	obj, _ := srv.Object("files", "files/"+rel)
	obj.Data[len(obj.Data)-1] ^= 1
	srv.SetObject("files", "files/"+rel, obj.Data)
	_, _, err := tg.Write(ctx, s.db, name, backup.Options{Org: "kopi-senja", SiteDir: s.site, AppsDir: s.apps, Blobs: st, Version: version}, 5)
	if err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Fatalf("damaged: %v", err)
	}
	if keys := srv.Keys("backups"); len(keys) != 0 || srv.Uploads() != 0 {
		t.Fatalf("left behind: %v, %d open uploads", keys, srv.Uploads())
	}
	// a missing blob
	st.Delete(att.Org, att.SHA256)
	_, _, err = tg.Write(ctx, s.db, name, backup.Options{Org: "kopi-senja", SiteDir: s.site, AppsDir: s.apps, Blobs: st, Version: version}, 5)
	if !errors.Is(err, backup.ErrMissingBlobs) || !strings.Contains(err.Error(), "s3://files/files/") {
		t.Fatalf("missing: %v", err)
	}
	if len(srv.Keys("backups")) != 0 {
		t.Fatal("left an archive")
	}
	// a bad key pair for the backup bucket
	bad, err := backup.S3TargetFromEnv(s3env(srv, "RANGKA_S3_SECRET_ACCESS_KEY", "wrong-secret-value"), s3.Options{Dial: srv.Dial})
	if err != nil {
		t.Fatal(err)
	}
	s.db.Exec(ctx, "delete from rk_attachments")
	_, _, err = bad.Write(ctx, s.db, name, backup.Options{Org: "kopi-senja", SiteDir: s.site, AppsDir: s.apps, Version: version, FilesDir: s.files}, 5)
	var se *s3.Error
	if !errors.As(err, &se) || !se.Auth() || strings.Contains(err.Error(), "wrong-secret-value") {
		t.Fatalf("bad key: %v", err)
	}
}

func TestS3Retention(t *testing.T) {
	ctx := context.Background()
	srv := s3test.New(t, "files", "backups")
	tg := s3target(t, srv)
	now := time.Date(2026, 11, 28, 2, 0, 0, 0, time.UTC)
	var names []string
	for d := 0; d < 10; d++ { // one a day, newest first
		names = append(names, backup.ArchiveName("", now.Add(-time.Duration(d)*24*time.Hour)))
		srv.SetObject("backups", "backups/"+names[d], []byte("x"))
	}
	other := []string{
		"backups/" + backup.ArchiveName("kopi-senja", now.Add(-60*24*time.Hour)), // another scope
		"backups/rangka-_all-20200101-000000-pre-migrate.tar.gz",                 // not an archive name
		"backups/rangka-_x-20200101-000000.tar.gz",                               // a reserved marker
		"backups/notes.txt",
		"elsewhere/" + backup.ArchiveName("", now.Add(-90*24*time.Hour)), // outside the prefix
	}
	for _, k := range other {
		srv.SetObject("backups", k, []byte("x"))
	}
	left := func() []string {
		var out []string
		for _, n := range names {
			if _, ok := srv.Object("backups", "backups/"+n); ok {
				out = append(out, n)
			}
		}
		return out
	}
	if del, err := tg.Retain(ctx, "", 0, 0, now, names[0]); err != nil || len(del) != 0 {
		t.Fatalf("no flags: %v %v", del, err)
	}
	// keep 7 and 5 days: the 8th..10th are older than 5 days, so they go
	del, err := tg.Retain(ctx, "", 7, 5, now, names[0])
	if err != nil || !reflect.DeepEqual(del, names[7:]) || !reflect.DeepEqual(left(), names[:7]) {
		t.Fatalf("keep 7, 5 days: deleted %v, left %v, %v", del, left(), err)
	}
	// keep 2 but nothing younger than 5 days goes
	if del, err = tg.Retain(ctx, "", 2, 5, now, names[0]); err != nil || !reflect.DeepEqual(del, names[6:7]) {
		t.Fatalf("keep 2, 5 days: %v %v", del, err)
	}
	// keep 1 only, but the current one (not the newest here) is never deleted
	if del, err = tg.Retain(ctx, "", 1, 0, now, names[3]); err != nil || !reflect.DeepEqual(left(), []string{names[0], names[3]}) {
		t.Fatalf("keep 1: deleted %v left %v %v", del, left(), err)
	}
	for _, k := range other {
		if _, ok := srv.Object("backups", k); !ok {
			t.Fatalf("retention removed %s", k)
		}
	}
	if _, _, err := tg.Write(ctx, nil, backup.ArchiveName("a/b", now), backup.Options{}, 5); err == nil {
		t.Fatal("an org id with a slash made a nested key")
	}
	if _, err := tg.Retain(ctx, "", -1, 0, now, ""); err == nil {
		t.Fatal("negative keep accepted")
	}
	n := 0
	list, _ := tg.List(ctx)
	for _, a := range list {
		if a.Org == "kopi-senja" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("org list %+v", list)
	}
}

// TestS3PreMigrateSourceIsStore: Write with a local store as Blobs walks the files dir as before.
func TestBlobsLocalStoreWalksDir(t *testing.T) {
	s := newSource(t)
	att := s.attach(t, "kopi-senja", "DEAL-00011", []byte("%PDF-1.4 bast\n"))
	l, err := files.NewLocal(s.files)
	if err != nil {
		t.Fatal(err)
	}
	m, err := backup.Write(context.Background(), s.db, io.Discard, backup.Options{SiteDir: s.site, AppsDir: s.apps, FilesDir: s.files, Blobs: l, Version: version, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	rel, _ := files.BlobRel(att.Org, att.SHA256)
	found := false
	for _, f := range m.Files {
		found = found || f.Path == "files/"+rel
	}
	if !found {
		t.Fatal("blob not archived")
	}
}

// TestS3RetentionAllCollision (review 18.14a M1, the reviewer's probe): an org whose id is "all" and the whole
// database never share archive names, and retention of one never deletes the other's.
func TestS3RetentionAllCollision(t *testing.T) {
	ctx := context.Background()
	srv := s3test.New(t, "files", "backups")
	tg := s3target(t, srv)
	now := time.Date(2026, 11, 28, 2, 0, 0, 0, time.UTC)
	var whole []string
	for i := 0; i < 3; i++ {
		n := backup.ArchiveName("", now.Add(-time.Duration(i+1)*time.Hour))
		if !strings.HasPrefix(n, "rangka-_all-") {
			t.Fatalf("whole-database name %s", n)
		}
		whole = append(whole, n)
		srv.SetObject("backups", "backups/"+n, []byte("db"))
	}
	org := backup.ArchiveName("all", now)
	if org == whole[0] || strings.HasPrefix(org, "rangka-_all-") {
		t.Fatalf("org all name %s", org)
	}
	srv.SetObject("backups", "backups/"+org, []byte("org"))
	srv.SetObject("backups", "backups/"+backup.ArchiveName("all", now.Add(-time.Hour)), []byte("org"))
	del, err := tg.Retain(ctx, "all", 1, 0, now, org)
	if err != nil || len(del) != 1 || strings.HasPrefix(del[0], "rangka-_all-") {
		t.Fatalf("org retention deleted %v %v", del, err)
	}
	for _, n := range whole {
		if _, ok := srv.Object("backups", "backups/"+n); !ok {
			t.Fatalf("org retention deleted the whole-database archive %s", n)
		}
	}
	// and the other way round
	del, err = tg.Retain(ctx, "", 1, 0, now, whole[0])
	if err != nil || len(del) != 2 {
		t.Fatalf("whole retention deleted %v %v", del, err)
	}
	if _, ok := srv.Object("backups", "backups/"+org); !ok {
		t.Fatal("whole retention deleted the org's archive")
	}
	// a name for another scope is refused
	if _, _, err := tg.Write(ctx, nil, backup.ArchiveName("", now), backup.Options{Org: "kopi-senja"}, 5); err == nil {
		t.Fatal("an org backup under the whole-database name")
	}
}

// an existing org whose id starts with "_" can still back up to the bucket, in its own scope (review 18.14a N4)
func TestS3UnderscoreOrgScope(t *testing.T) {
	ctx := context.Background()
	srv := s3test.New(t, "files", "backups")
	tg := s3target(t, srv)
	now := time.Date(2026, 11, 28, 2, 0, 0, 0, time.UTC)
	for _, org := range []string{"_x", "_all", "_o.x"} {
		n := backup.ArchiveName(org, now)
		if n == backup.ArchiveName("", now) {
			t.Fatalf("%s collides with the whole database", org)
		}
		srv.SetObject("backups", "backups/"+n, []byte("org"))
		srv.SetObject("backups", "backups/"+backup.ArchiveName(org, now.Add(-time.Hour)), []byte("old"))
	}
	srv.SetObject("backups", "backups/"+backup.ArchiveName("", now), []byte("db"))
	srv.SetObject("backups", "backups/rangka-_o.plain-20261128-020000.tar.gz", []byte("?")) // never written
	list, err := tg.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, a := range list {
		if a.Whole {
			seen[""]++
		} else {
			seen[a.Org]++
		}
	}
	if seen["_x"] != 2 || seen["_all"] != 2 || seen["_o.x"] != 2 || seen[""] != 1 || seen["plain"] != 0 {
		t.Fatalf("scopes %v", seen)
	}
	del, err := tg.Retain(ctx, "_all", 1, 0, now, backup.ArchiveName("_all", now))
	if err != nil || len(del) != 1 {
		t.Fatalf("retain _all: %v %v", del, err)
	}
	if _, ok := srv.Object("backups", "backups/"+backup.ArchiveName("", now)); !ok {
		t.Fatal("org _all's retention deleted the whole-database archive")
	}
	if _, _, err := tg.Write(ctx, nil, backup.ArchiveName("_x", now), backup.Options{Org: "_y"}, 5); err == nil {
		t.Fatal("a name of another scope")
	}
}
