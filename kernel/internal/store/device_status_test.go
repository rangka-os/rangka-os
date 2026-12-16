package store

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0162 §1: heartbeats of one device at once each read the status the one before them stored, so exactly one
// of them sees the change (a printer's paper running out is told once).
func TestSwapDeviceStatusSeesEachChangeOnce(t *testing.T) {
	ctx := context.Background()
	db, err := pg.NewPool(ctx, testdb.New(t), 8)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(ctx, systemSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `insert into rk_devices (id, org_id, outlet, code, name, kind, token_hash) values ('dev_1', 'o1', 'OUT-01', 'K1', 'Kasir 1', 'edge', 'h1')`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 16, 3, 0, 0, 0, time.UTC)
	b, err := SwapDeviceStatus(ctx, db, "o1", "dev_1", map[string]any{"paper": "ok"}, now)
	if err != nil || !b.Found || b.Status != nil || b.Outlet != "OUT-01" || b.Name != "Kasir 1" || b.Code != "K1" {
		t.Fatalf("first heartbeat: %+v %v", b, err)
	}
	var mu sync.Mutex
	sawOK := 0
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, err := SwapDeviceStatus(ctx, db, "o1", "dev_1", map[string]any{"paper": "out"}, now)
			if err != nil {
				t.Error(err)
				return
			}
			if b.Status["paper"] == "ok" {
				mu.Lock()
				sawOK++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if sawOK != 1 {
		t.Fatalf("%d heartbeats saw the status before the change, want 1", sawOK)
	}
	if b, err := SwapDeviceStatus(ctx, db, "o1", "dev_none", map[string]any{}, now); err != nil || b.Found {
		t.Fatalf("unknown device: %+v %v", b, err)
	}
}
