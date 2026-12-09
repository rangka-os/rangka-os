package backup_test

import (
	"context"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Bulk edits are org data (contract 0119 §4): a whole archive carries every org's, an org archive its own, with their
// value, records and result.
func TestBulkEditsRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newSource(t)
	s.seed(t, "toko-lain", "pemilik@toko-lain.test")
	for _, org := range []string{"kopi-senja", "toko-lain"} {
		b := &store.BulkEdit{ID: "blk_" + org, Org: org, Model: "item", Field: "rate", Value: int64(27500), Names: []string{"BRG-0001", "BRG-0002"},
			Actor: map[string]any{"id": "ceo@saga.co.id"}, CreatedBy: "ceo@saga.co.id", CreatedAt: fixedNow()}
		octx := pg.WithOrg(ctx, org)
		if err := store.InsertBulkEdit(octx, s.db, b); err != nil {
			t.Fatal(err)
		}
		b.Done, b.Updated, b.Failed = 2, 1, 1
		b.Errors = []any{map[string]any{"name": "BRG-0002", "status": 409, "code": "not_draft", "message": "Data ini sudah bukan draf"}}
		if _, err := store.FinishBulkEdit(octx, s.db, b, store.BulkDone, fixedNow()); err != nil {
			t.Fatal(err)
		}
	}
	check := func(dst *pg.Pool, org string) {
		t.Helper()
		b, err := store.GetBulkEdit(pg.WithOrg(ctx, org), dst, org, "blk_"+org)
		if err != nil || b == nil {
			t.Fatalf("%s: restored bulk edit %+v, %v", org, b, err)
		}
		if b.State != store.BulkDone || b.Value != int64(27500) || len(b.Names) != 2 || b.Updated != 1 || b.Failed != 1 || len(b.Errors) != 1 ||
			b.FinishedAt == nil || !b.CreatedAt.Equal(fixedNow()) {
			t.Errorf("%s: restored bulk edit %+v", org, b)
		}
	}
	whole := pool(t, testdb.New(t))
	if _, err := backup.Restore(ctx, whole, s.backup(t, ""), restoreOpts(t)); err != nil {
		t.Fatal(err)
	}
	check(whole, "kopi-senja")
	check(whole, "toko-lain")
	one := pool(t, testdb.New(t))
	if _, err := backup.Restore(ctx, one, s.backup(t, "kopi-senja"), restoreOpts(t)); err != nil {
		t.Fatal(err)
	}
	check(one, "kopi-senja")
	if n := count(t, one, "select count(*) from rk_bulk_edits where org_id <> 'kopi-senja'"); n != 0 {
		t.Errorf("org archive restored %d bulk edits of another org", n)
	}
}
