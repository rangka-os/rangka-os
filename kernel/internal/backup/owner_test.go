package backup_test

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/files"
	"github.com/rangka-os/rangka-os/kernel/internal/s3/s3test"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

func ownerOf(t *testing.T, srv *s3test.Server, bucket string) string {
	t.Helper()
	o, ok := srv.Object(bucket, "files/"+files.OwnerKey)
	if !ok {
		t.Fatalf("no owner marker in %s", bucket)
	}
	var m files.Marker
	if err := json.Unmarshal(o.Data, &m); err != nil {
		t.Fatal(err)
	}
	return m.Installation
}

func writeArchive(t *testing.T, s *source, org string, blobs files.Store) (string, *backup.Manifest) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "a.tar.gz")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	m, err := backup.Write(context.Background(), s.db, f, backup.Options{Org: org, SiteDir: s.site, AppsDir: s.apps, Blobs: blobs, Version: version, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path, m
}

// TestRestoreOwnerMarker (review 18.14a N1): the database's identity (rk_installation) is in no archive; restore
// refuses a prefix another database claimed, claims a new prefix for the restored database (a new identity), and
// --into-live-bucket rewrites the marker, after which the old database's kernel is refused.
func TestRestoreOwnerMarker(t *testing.T) {
	ctx := context.Background()
	srv := s3test.New(t, "files", "files2", "files3")
	s := newSource(t)
	prodID, err := store.InstallationID(ctx, s.db)
	if err != nil {
		t.Fatal(err)
	}
	prod := s3store(t, srv)
	prod.SetOwner(files.Owner{ID: prodID, Database: "prod"})
	a := s.attachS3(t, prod, "kopi-senja", "DEAL-00011", []byte("bast"))
	if ownerOf(t, srv, "files") != prodID {
		t.Fatal("production's first write did not claim the prefix")
	}
	// neither archive scope carries the identity
	for _, org := range []string{"", "kopi-senja"} {
		path, m := writeArchive(t, s, org, prod)
		if !slices.Contains(m.Excluded, "rk_installation") || slices.ContainsFunc(m.Tables, func(ts backup.TableSum) bool { return ts.Name == "rk_installation" }) {
			t.Fatalf("org %q: rk_installation archived (excluded %v)", org, m.Excluded)
		}
		rewrite(t, path, func(name string, data []byte) []byte {
			if strings.Contains(name, "rk_installation") || strings.Contains(string(data), prodID) {
				t.Fatalf("org %q: %s holds the installation id", org, name)
			}
			return data
		})
	}
	archive, _ := writeArchive(t, s, "", prod)
	// a copy into production's prefix: refused by the marker, before the database is written
	cp := pool(t, testdb.New(t))
	o := restoreOpts(t)
	o.FilesDir, o.Blobs = "", s3store(t, srv)
	_, err = backup.Restore(ctx, cp, archive, o)
	if !errors.Is(err, files.ErrForeignPrefix) || !strings.Contains(err.Error(), prodID) || !strings.Contains(err.Error(), "--into-live-bucket") {
		t.Fatalf("production's prefix: %v", err)
	}
	if n := tableCount(t, cp); n != 0 {
		t.Fatalf("the refused restore wrote %d tables", n)
	}
	// a prefix holding only another database's marker: refused too
	srv.SetObject("files3", "files/"+files.OwnerKey, []byte(`{"installation":"someone-else"}`))
	o3 := restoreOpts(t)
	o3.FilesDir, o3.Blobs = "", s3store(t, srv, "RANGKA_S3_BUCKET", "files3")
	if _, err := backup.Restore(ctx, cp, archive, o3); !errors.Is(err, files.ErrForeignPrefix) || !strings.Contains(err.Error(), "someone-else") {
		t.Fatalf("marker-only prefix: %v", err)
	}
	// a new prefix: claimed for the restored database, whose identity is its own
	o2 := restoreOpts(t)
	o2.FilesDir, o2.Blobs = "", s3store(t, srv, "RANGKA_S3_BUCKET", "files2")
	if _, err := backup.Restore(ctx, cp, archive, o2); err != nil {
		t.Fatal(err)
	}
	cpID, err := store.InstallationID(ctx, cp)
	if err != nil || cpID == prodID {
		t.Fatalf("the copy's identity %q (%v) is production's", cpID, err)
	}
	if ownerOf(t, srv, "files2") != cpID {
		t.Fatal("the new prefix is not the copy's")
	}
	// the disaster case: the database is rebuilt, the bucket survived; the marker now names the rebuilt database
	rebuilt := pool(t, testdb.New(t))
	ol := restoreOpts(t)
	ol.FilesDir, ol.Blobs, ol.IntoLiveBucket = "", s3store(t, srv), true
	if _, err := backup.Restore(ctx, rebuilt, archive, ol); err != nil {
		t.Fatal(err)
	}
	rebuiltID, _ := store.InstallationID(ctx, rebuilt)
	if ownerOf(t, srv, "files") != rebuiltID || rebuiltID == prodID {
		t.Fatal("--into-live-bucket did not rewrite the marker")
	}
	old := s3store(t, srv)
	old.SetOwner(files.Owner{ID: prodID})
	if err := old.Delete(a.Org, a.SHA256); !errors.Is(err, files.ErrForeignPrefix) {
		t.Fatalf("the replaced database still deletes: %v", err)
	}
	// an archive from before rk_installation was left out: its row is never loaded
	withID := rewriteExtra(t, archive, func(name string, data []byte) []byte {
		if name != "manifest.json" {
			return data
		}
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte("x"))
		m["tables"] = append(m["tables"].([]any), map[string]any{"name": "rk_installation", "rows": 1, "sha256": hex.EncodeToString(sum[:]),
			"columns": []map[string]string{{"name": "id", "type": "text"}}})
		b, _ := json.Marshal(m)
		return b
	}, &tar.Header{Name: "data/rk_installation.copy", Typeflag: tar.TypeReg, Mode: 0o644})
	old4 := pool(t, testdb.New(t))
	if _, err := backup.Restore(ctx, old4, withID, restoreOpts(t)); err != nil {
		t.Fatal(err)
	}
	if n := count(t, old4, "select count(*) from rk_installation where id = 'x'"); n != 0 {
		t.Fatal("the archived identity was loaded")
	}
}
