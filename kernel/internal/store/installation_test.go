package store

import (
	"context"
	"sync"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// TestInstallationID: made once, the same on every call, and the same for first uses at once.
func TestInstallationID(t *testing.T) {
	ctx := context.Background()
	db, err := pg.NewPool(ctx, testdb.New(t), 8)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := InstallationID(ctx, db); err == nil {
		t.Fatal("no rk_installation table, no error")
	}
	if _, err := db.Exec(ctx, systemSQL); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 8)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, err := InstallationID(ctx, db)
			if err != nil {
				t.Error(err)
			}
			ids[i] = id
		}()
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] || len(id) != 32 {
			t.Fatalf("ids differ or malformed: %v", ids)
		}
	}
	r, err := db.Query(ctx, "select count(*) from rk_installation")
	if err != nil || r.Rows[0][0].(int64) != 1 {
		t.Fatalf("rows: %v %v", r, err)
	}
}
