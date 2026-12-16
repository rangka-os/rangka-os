package engine

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0162 §2: every find-or-create behind a lock creates once, in every isolation mode, also when the racing
// units of work read records before they take the lock (in database mode that first read fixes the snapshot of the
// organisation's records, contract 0160 §4). make test-isolation runs these in shared, schema and database mode.

// raceSetup is setup with the organisation provisioned (contract 0160 §5): in schema and database mode its records then
// live in its own schema or database, so database mode reads them through postgres_fdw as in production.
func raceSetup(t *testing.T) (*Engine, Actor) {
	t.Helper()
	e, a := setup(t)
	ctx := context.Background()
	if err := auth.EnsureOrg(ctx, e.DB, a.Org, "Kopi Senja"); err != nil {
		t.Fatal(err)
	}
	if err := store.ReconcileIsolation(ctx, e.DB, e.Reg()); err != nil {
		t.Fatal(err)
	}
	if testdb.Isolation() != store.IsolationShared {
		orgs, err := store.IsolatedOrgs(ctx, e.DB)
		if err != nil || len(orgs) == 0 {
			t.Fatalf("organisation not provisioned in %s mode: %v %v", testdb.Isolation(), orgs, err)
		}
	}
	return e, a
}

func countCustomers(t *testing.T, e *Engine, org, name string) int64 {
	t.Helper()
	res, err := e.DB.Query(context.Background(), "select count(*) from r_customer where org_id = $1 and customer_name = $2", org, name)
	if err != nil {
		t.Fatal(err)
	}
	return res.Rows[0][0].(int64)
}

// findOrCreateCustomer is the shape of the stock, lot, serial and draft hooks: lock the key, find, create when none.
func findOrCreateCustomer(o *op, name string) (created bool, err error) {
	h := &HookCtx{op: o}
	if err := h.LockKey("customer|" + name); err != nil {
		return false, err
	}
	found, err := h.Find("customer", map[string]any{"customer_name": name})
	if err != nil || len(found) > 0 {
		return false, err
	}
	_, _, err = h.Create("customer", map[string]any{"customer_name": name})
	return err == nil, err
}

// readSomeRecords reads records of the organisation, as every hook's unit of work has before its lock (the record
// being saved, its links).
func readSomeRecords(o *op) error {
	_, err := (&HookCtx{op: o}).Find("customer", map[string]any{"customer_name": "CUST-none"})
	return err
}

func TestFindOrCreateAfterReadSeesLastHolder(t *testing.T) {
	e, a := raceSetup(t)
	ctx := context.Background()
	const name = "Pelanggan Balapan"
	read, committed := make(chan struct{}), make(chan struct{})
	var attempts atomic.Int32
	var lateCreated bool
	done := make(chan error, 1)
	go func() {
		done <- e.run(ctx, a, func(o *op) error {
			if err := readSomeRecords(o); err != nil {
				return err
			}
			if attempts.Add(1) == 1 { // the first attempt holds its snapshot while the other one creates and commits
				close(read)
				<-committed
			}
			var err error
			lateCreated, err = findOrCreateCustomer(o, name)
			return err
		})
	}()
	<-read
	var firstCreated bool
	if err := e.run(ctx, a, func(o *op) error {
		var err error
		firstCreated, err = findOrCreateCustomer(o, name)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	close(committed)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !firstCreated || lateCreated {
		t.Fatalf("first created %v, late created %v: want only the first", firstCreated, lateCreated)
	}
	if n := countCustomers(t, e, a.Org, name); n != 1 {
		t.Fatalf("%d customers %q, want 1", n, name)
	}
	db, err := e.databaseMode(ctx, e.DB)
	if err != nil {
		t.Fatal(err)
	}
	// database mode: the late unit's first attempt found the lock released after its snapshot and ran again, once
	// (the retry takes the lock before its snapshot); elsewhere its first read after the lock saw the commit
	if want := map[bool]int32{true: 2, false: 1}[db]; attempts.Load() != want {
		t.Fatalf("database mode %v: %d attempts, want %d", db, attempts.Load(), want)
	}
	if db {
		res, err := e.DB.Query(ctx, "select count(*) from rk_lock_marks")
		if err != nil || res.Rows[0][0].(int64) == 0 {
			t.Fatalf("lock marks after database-mode locks: %v %v", res, err)
		}
		if _, err := store.PruneLockMarks(ctx, e.DB); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFindOrCreateConcurrentCreatesOnce(t *testing.T) {
	e, a := raceSetup(t)
	ctx := context.Background()
	for round := 0; round < 3; round++ {
		name := fmt.Sprintf("Pelanggan Serentak %d", round)
		var wg sync.WaitGroup
		start := make(chan struct{})
		errs := make(chan error, 6)
		for i := 0; i < 6; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs <- e.run(ctx, a, func(o *op) error {
					if err := readSomeRecords(o); err != nil {
						return err
					}
					_, err := findOrCreateCustomer(o, name)
					return err
				})
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		if n := countCustomers(t, e, a.Org, name); n != 1 {
			t.Fatalf("round %d: %d customers, want 1", round, n)
		}
	}
}

// A hook that locks a record and then reads the rows that point at it (the down payment an invoice deducts, ledger.go)
// sees the rows the lock's last holder wrote.
func TestLockedRowThenFindSeesLastHolder(t *testing.T) {
	e, a := raceSetup(t)
	ctx := context.Background()
	res, err := e.Create(ctx, a, "customer", map[string]any{"customer_name": "Induk Kunci"})
	if err != nil {
		t.Fatal(err)
	}
	parent := str(res.Record["name"])
	read, committed := make(chan struct{}), make(chan struct{})
	var attempts atomic.Int32
	var seen int
	lockThenCount := func(o *op, create bool) error {
		h := &HookCtx{op: o}
		if _, err := h.Lock("customer", parent); err != nil {
			return err
		}
		found, err := h.Find("deal", map[string]any{"customer": parent})
		if err != nil {
			return err
		}
		seen = len(found)
		if create {
			_, _, err = h.Create("deal", map[string]any{"deal_name": "Anak Kunci", "customer": parent, "value": 1000, "expected_close": "2026-12-01"})
		}
		return err
	}
	done := make(chan error, 1)
	go func() {
		done <- e.run(ctx, a, func(o *op) error {
			if err := readSomeRecords(o); err != nil {
				return err
			}
			if attempts.Add(1) == 1 {
				close(read)
				<-committed
			}
			return lockThenCount(o, false)
		})
	}()
	<-read
	if err := e.run(ctx, a, func(o *op) error { return lockThenCount(o, true) }); err != nil {
		t.Fatal(err)
	}
	close(committed)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if seen != 1 {
		t.Fatalf("after the lock the late unit saw %d deals of %s, want 1", seen, parent)
	}
}

func TestMemberRecordConcurrentSyncCreatesOnce(t *testing.T) {
	e, _ := memberRecordSetup(t)
	if err := store.ReconcileIsolation(context.Background(), e.DB, e.Reg()); err != nil {
		t.Fatal(err)
	}
	id := addMember(t, e, "serentak@example.test", "Sari Serentak", "cashier", []string{"OUT-01"})
	before := countUsers(t, e)
	var wg sync.WaitGroup
	start := make(chan struct{})
	names := make(chan string, 6)
	errs := make(chan error, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			n, err := e.SyncMemberRecord(context.Background(), mrOrg, id)
			names <- n
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	close(names)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := countUsers(t, e); got != before+1 {
		t.Fatalf("%d user records after six concurrent syncs, want %d", got, before+1)
	}
	first := ""
	for n := range names {
		if first == "" {
			first = n
		}
		if n != first {
			t.Fatalf("syncs answered %q and %q", first, n)
		}
	}
}

// The stock hook's first balance of an outlet and item (stock.go, LockKey then find or create) is one row when the
// first receipts of a new outlet are submitted at once; every submit read its receipt before it took the lock.
func TestFirstStockBalanceConcurrentCreatesOnce(t *testing.T) {
	p := setupPilot(t)
	if err := auth.EnsureOrg(p.ctx, p.e.DB, p.a.Org, "Pilot"); err != nil {
		t.Fatal(err)
	}
	if err := store.ReconcileIsolation(p.ctx, p.e.DB, p.e.Reg()); err != nil {
		t.Fatal(err)
	}
	m := p.masters()
	var drafts []string
	for i := 0; i < 4; i++ {
		drafts = append(drafts, p.create("goods_receipt", map[string]any{"vendor": m.vend, "outlet": m.outB,
			"items": []any{map[string]any{"item": m.beras, "qty": 5, "rate": 10000}}}))
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, len(drafts))
	for _, n := range drafts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := p.e.Submit(p.ctx, p.a, "goods_receipt", n, true)
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	res, err := p.e.DB.Query(p.ctx, `select count(*), sum(qty) from r_stock_balance where org_id = $1 and outlet = $2 and item = $3`, p.a.Org, m.outB, m.beras)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.Rows[0][0].(int64); n != 1 {
		t.Fatalf("%d stock balances of %s at %s, want 1 (sum %v)", n, m.beras, m.outB, res.Rows[0][1])
	}
	p.wantBalance(m.outB, m.beras, 20, 200000, 10000)
}
