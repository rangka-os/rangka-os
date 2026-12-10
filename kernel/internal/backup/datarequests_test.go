package backup_test

import (
	"context"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// The register of personal data requests is org data (contract 0128 §8): an org archive carries its own requests, with
// their deadline and what was done, and the sequence continues after a restore.
func TestDataRequestsRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newSource(t)
	s.seed(t, "toko-lain", "pemilik@toko-lain.test")
	for _, org := range []string{"kopi-senja", "toko-lain"} {
		now := fixedNow().UTC()
		d := &store.DataRequest{ID: "pdr_" + org, Org: org, Kind: "erasure", Model: "deal", Record: "DEAL-00011", Requester: "Dihapus",
			ReceivedAt: now, DueAt: now.Add(72 * time.Hour), DueBasis: "target", CreatedBy: "ceo@saga.co.id"}
		if err := store.InsertDataRequest(pg.WithOrg(ctx, org), s.db, d); err != nil {
			t.Fatal(err)
		}
		d.State, d.ClosedBy, d.ClosedAt, d.Outcome = "done", "ceo@saga.co.id", &now, map[string]any{"records": 3}
		if err := store.SaveDataRequest(pg.WithOrg(ctx, org), s.db, d); err != nil {
			t.Fatal(err)
		}
	}
	one := pool(t, testdb.New(t))
	if _, err := backup.Restore(ctx, one, s.backup(t, "kopi-senja"), restoreOpts(t)); err != nil {
		t.Fatal(err)
	}
	kctx := pg.WithOrg(ctx, "kopi-senja")
	d, err := store.GetDataRequest(kctx, one, "kopi-senja", "pdr_kopi-senja", false)
	if err != nil || d.State != "done" || d.Kind != "erasure" || d.Outcome["records"] != 3.0 && d.Outcome["records"] != int64(3) ||
		!d.DueAt.Equal(fixedNow().Add(72*time.Hour)) || d.ClosedAt == nil {
		t.Fatalf("restored request: %+v %v", d, err)
	}
	if n := count(t, one, "select count(*) from rk_data_requests where org_id <> 'kopi-senja'"); n != 0 {
		t.Errorf("org archive restored %d requests of another org", n)
	}
	n := &store.DataRequest{ID: "pdr_baru", Org: "kopi-senja", Kind: "access", Model: "deal", Record: "DEAL-00011", Requester: "x",
		ReceivedAt: fixedNow(), DueAt: fixedNow().Add(72 * time.Hour), DueBasis: "uu_pdp_32_2"}
	if err := store.InsertDataRequest(kctx, one, n); err != nil || n.Seq <= d.Seq {
		t.Fatalf("after restore, a new request: seq %d after %d, %v", n.Seq, d.Seq, err)
	}
}
