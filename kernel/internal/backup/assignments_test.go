package backup_test

import (
	"context"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// assignments writes an open and a done assignment on a record of org, the open one for a user who is not a member
// (rk_assignments has no user_id column, so an org archive keeps it).
func (s *source) assignments(t *testing.T, org string) {
	t.Helper()
	ctx := pg.WithOrg(context.Background(), org)
	for _, a := range []*store.Assignment{
		{ID: "asg_" + org + "_a", Org: org, Model: "deal", Record: "DEAL-00011", Assignee: 987654, AssignedBy: "ceo@saga.co.id", DueOn: "2026-11-05",
			Note: "Cek harga", CreatedAt: fixedNow()},
		{ID: "asg_" + org + "_b", Org: org, Model: "deal", Record: "DEAL-00011", Assignee: 7, AssignedBy: "ceo@saga.co.id", ByKind: "assistant", CreatedAt: fixedNow()},
	} {
		if _, err := store.InsertAssignment(ctx, s.db, a); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.CloseAssignment(ctx, s.db, org, "asg_"+org+"_b", store.AssignmentDone, "ceo@saga.co.id", fixedNow()); err != nil {
		t.Fatal(err)
	}
}

// Assignments are org data (contract 0113 §6): a whole archive carries every org's, an org archive its own, as they
// were, and the open-per-person rule still holds after a restore.
func TestAssignmentsRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newSource(t)
	s.seed(t, "toko-lain", "pemilik@toko-lain.test")
	s.assignments(t, "kopi-senja")
	s.assignments(t, "toko-lain")

	check := func(dst *pg.Pool, org string) {
		t.Helper()
		as, err := store.RecordAssignments(pg.WithOrg(ctx, org), dst, org, "deal", "DEAL-00011", 50)
		if err != nil || len(as) != 2 {
			t.Fatalf("%s: restored assignments %+v, %v", org, as, err)
		}
		a, b := as[0], as[1] // open first
		if a.ID != "asg_"+org+"_a" || a.Assignee != 987654 || a.DueOn != "2026-11-05" || a.Note != "Cek harga" || a.State != store.AssignmentOpen ||
			!a.CreatedAt.Equal(fixedNow()) {
			t.Errorf("%s: restored open assignment %+v", org, a)
		}
		if b.State != store.AssignmentDone || b.ByKind != "assistant" || b.ClosedBy != "ceo@saga.co.id" || b.ClosedAt == nil {
			t.Errorf("%s: restored done assignment %+v", org, b)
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
	if n := count(t, one, "select count(*) from rk_assignments where org_id <> 'kopi-senja'"); n != 0 {
		t.Errorf("org archive restored %d assignments of another org", n)
	}
	again := &store.Assignment{Org: "kopi-senja", Model: "deal", Record: "DEAL-00011", Assignee: 987654, AssignedBy: "ceo@saga.co.id", CreatedAt: fixedNow()}
	created, err := store.InsertAssignment(pg.WithOrg(ctx, "kopi-senja"), one, again)
	if err != nil || created || again.ID != "asg_kopi-senja_a" {
		t.Fatalf("after restore, the open assignment is still the one: created %v, %+v, %v", created, again, err)
	}
}
