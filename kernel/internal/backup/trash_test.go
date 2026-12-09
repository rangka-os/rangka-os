package backup_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/files"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

const trashRID = "0b7c2d4e-5f60-4a71-8b92-a3b4c5d6e7f8"

// bin moves deal DEAL-00012 of org into Sampah as the engine does (contract 0104 §2, §3): its attachment row goes into
// the entry, its blob stays in the files dir.
func (s *source) bin(t *testing.T, org string) *store.Attachment {
	t.Helper()
	att := s.attach(t, org, "DEAL-00012", []byte("%PDF-1.4 sampah "+org+"\n"))
	ctx := pg.WithOrg(context.Background(), org)
	atts, err := store.DeleteRecordAttachments(ctx, s.db, org, "deal", "DEAL-00012")
	if err != nil || len(atts) != 1 {
		t.Fatalf("move attachments: %v %v", atts, err)
	}
	rec, _ := json.Marshal(map[string]any{"name": "DEAL-00012", "deal_name": "Pindah ke Sampah", "created_by": "ceo@saga.co.id"})
	if err := store.PutTrash(ctx, s.db, org, &store.TrashEntry{Model: "deal", RID: trashRID, Name: "DEAL-00012", Title: "Pindah ke Sampah",
		Record: rec, Attachments: atts, Size: int64(len(rec)), DeletedBy: "ceo@saga.co.id", ActorKind: "person", Via: "api"}); err != nil {
		t.Fatal(err)
	}
	return att
}

// Sampah is in whole and org archives with the blobs its entries keep, and restores (contract 0104 §11).
func TestBackupKeepsTrash(t *testing.T) {
	ctx := context.Background()
	s := newSource(t)
	s.seed(t, "toko-lain", "pemilik@toko-lain.test")
	att := s.bin(t, "kopi-senja")
	s.bin(t, "toko-lain")
	if n := count(t, s.db, "select count(*) from rk_attachments where record = 'DEAL-00012'"); n != 0 {
		t.Fatalf("attachment rows left on the deleted record: %d", n)
	}
	for _, org := range []string{"", "kopi-senja"} {
		archive := s.backup(t, org)
		dst := pool(t, testdb.New(t))
		o := restoreOpts(t)
		if _, err := backup.Restore(ctx, dst, archive, o); err != nil {
			t.Fatalf("restore %q: %v", org, err)
		}
		e, err := store.GetTrash(pg.WithOrg(ctx, "kopi-senja"), dst, "kopi-senja", "deal", trashRID, false)
		if err != nil || e.Name != "DEAL-00012" || len(e.Attachments) != 1 || e.Attachments[0].ID != att.ID {
			t.Fatalf("restored %q bin entry: %+v %v", org, e, err)
		}
		rel, _ := files.BlobRel("kopi-senja", att.SHA256)
		if _, err := os.Stat(filepath.Join(o.FilesDir, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("restored %q: the bin entry's blob is missing: %v", org, err)
		}
		want := int64(2)
		if org != "" {
			want = 1
		}
		if n := count(t, dst, "select count(*) from rk_deleted_records"); n != want {
			t.Fatalf("restored %q: %d bin entries, want %d", org, n, want)
		}
		// the id sequence continues after the restored ids
		if err := store.PutTrash(pg.WithOrg(ctx, "kopi-senja"), dst, "kopi-senja", &store.TrashEntry{Model: "deal", RID: "1b7c2d4e-5f60-4a71-8b92-a3b4c5d6e7f8",
			Name: "DEAL-00013", Record: json.RawMessage(`{}`)}); err != nil {
			t.Fatalf("restored %q: new bin entry: %v", org, err)
		}
	}
	// a bin entry's blob counts for the archive's check: without it the backup fails
	fs, _ := files.NewLocal(s.files)
	if err := fs.Delete("kopi-senja", att.SHA256); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.Write(ctx, s.db, io.Discard, backup.Options{SiteDir: s.site, AppsDir: s.apps, FilesDir: s.files, Version: version, Now: fixedNow}); !errors.Is(err, backup.ErrMissingBlobs) {
		t.Fatalf("backup without a bin entry's blob: %v", err)
	}
}
