package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// The insert check (contract 0130 §4) runs inside the create's transaction, right before the insert: what it writes
// commits with the record, and its refusal rolls the whole unit back. Only Engine.Create of the named model calls it.
func TestInsertCheck(t *testing.T) {
	e, a := setup(t)
	ctx := context.Background()
	if _, err := e.DB.Exec(ctx, `create table rk_test_insert_check (note text)`); err != nil {
		t.Fatal(err)
	}
	count := func(q string) int {
		t.Helper()
		res, err := e.DB.Query(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		n, _ := res.Rows[0][0].(int64)
		return int(n)
	}
	deals := func() int { return count(`select count(*) from r_deal where org_id = 'kopi-senja'`) }
	before := deals()
	deal := map[string]any{"deal_name": "Cek", "customer": "CUST-0012", "stage": "qualified", "value": 1000}

	calls := 0
	ok := func(ctx context.Context, tx *pg.Tx) error {
		calls++
		_, err := tx.Exec(ctx, `insert into rk_test_insert_check values ('in the create')`)
		return err
	}
	if _, err := e.Create(WithInsertCheck(ctx, "deal", ok), a, "deal", deal); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || deals() != before+1 || count(`select count(*) from rk_test_insert_check`) != 1 {
		t.Fatalf("calls %d, deals %d (was %d)", calls, deals(), before)
	}

	refused := errors.New("taken")
	no := func(ctx context.Context, tx *pg.Tx) error {
		tx.Exec(ctx, `insert into rk_test_insert_check values ('rolled back')`)
		return refused
	}
	if _, err := e.Create(WithInsertCheck(ctx, "deal", no), a, "deal", deal); !errors.Is(err, refused) {
		t.Fatalf("err = %v, want the check's refusal", err)
	}
	if deals() != before+1 || count(`select count(*) from rk_test_insert_check`) != 1 {
		t.Fatal("a refused check left rows behind")
	}

	// another model's create does not run it
	if _, err := e.Create(WithInsertCheck(ctx, "lead", no), a, "deal", deal); err != nil {
		t.Fatalf("a check for lead ran on deal: %v", err)
	}
}
