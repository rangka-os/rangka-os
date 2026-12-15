package backup_test

import (
	"context"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// followShare writes a follow, a tag, a live and a revoked share and a rule turn on a record of org: the follow and
// the live share for the org's member, the revoked share for a user who is no member (user_id: an org archive keeps
// the rows of current members only).
func (s *source) followShare(t *testing.T, org, email string) {
	t.Helper()
	ctx := pg.WithOrg(context.Background(), org)
	member := count(t, s.db, "select id from rk_users where email = '"+email+"'")
	if _, err := store.Follow(ctx, s.db, org, "deal", "DEAL-00011", member, fixedNow()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.SetRecordTags(ctx, s.db, org, "deal", "DEAL-00011", []string{"vip"}, email, fixedNow()); err != nil {
		t.Fatal(err)
	}
	for _, sh := range []*store.Share{
		{ID: "shr_" + org + "_a", Org: org, Model: "deal", Record: "DEAL-00011", User: member, Access: "write", SharedBy: email, CreatedAt: fixedNow()},
		{ID: "shr_" + org + "_b", Org: org, Model: "deal", Record: "DEAL-00011", User: 987654, Access: "read", SharedBy: email, CreatedAt: fixedNow()},
	} {
		if _, _, err := store.PutShare(ctx, s.db, sh); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.RevokeShare(ctx, s.db, org, "shr_"+org+"_b", email, fixedNow()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(ctx, "insert into rk_assign_turns (org_id, model, rule, last_user) values ($1, 'deal', 'r', $2)", org, member); err != nil {
		t.Fatal(err)
	}
}

// Follows, tags, shares (contract 0151 §1) and rule turns (contract 0150 §3) are org data: a whole archive carries every
// org's, an org archive its own, the member's rows only for the per-member tables.
func TestFollowShareRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newSource(t)
	s.seed(t, "toko-lain", "pemilik@toko-lain.test")
	s.followShare(t, "kopi-senja", "ceo@saga.co.id")
	s.followShare(t, "toko-lain", "pemilik@toko-lain.test")

	check := func(dst *pg.Pool, org string, shares int) {
		t.Helper()
		octx := pg.WithOrg(ctx, org)
		if f, err := store.Followers(octx, dst, org, "deal", "DEAL-00011"); err != nil || len(f) != 1 {
			t.Errorf("%s: followers %v %v", org, f, err)
		}
		if tg, err := store.RecordTags(octx, dst, org, "deal", "DEAL-00011"); err != nil || len(tg) != 1 || tg[0] != "vip" {
			t.Errorf("%s: tags %v %v", org, tg, err)
		}
		if l, err := store.LiveShares(octx, dst, org, "deal", "DEAL-00011"); err != nil || len(l) != 1 || l[0].Access != "write" {
			t.Errorf("%s: live shares %+v %v", org, l, err)
		}
		if n := count(t, dst, "select count(*) from rk_shares where org_id = '"+org+"'"); n != int64(shares) {
			t.Errorf("%s: %d share rows, want %d", org, n, shares)
		}
		if n := count(t, dst, "select count(*) from rk_assign_turns where org_id = '"+org+"'"); n != 1 {
			t.Errorf("%s: %d turn rows", org, n)
		}
	}

	whole := pool(t, testdb.New(t))
	if _, err := backup.Restore(ctx, whole, s.backup(t, ""), restoreOpts(t)); err != nil {
		t.Fatal(err)
	}
	check(whole, "kopi-senja", 2)
	check(whole, "toko-lain", 2)

	one := pool(t, testdb.New(t))
	if _, err := backup.Restore(ctx, one, s.backup(t, "kopi-senja"), restoreOpts(t)); err != nil {
		t.Fatal(err)
	}
	check(one, "kopi-senja", 1) // the revoked share of a user who is no member stays out
	for _, tbl := range []string{"rk_follows", "rk_record_tags", "rk_shares", "rk_assign_turns"} {
		if n := count(t, one, "select count(*) from "+tbl+" where org_id <> 'kopi-senja'"); n != 0 {
			t.Errorf("org archive restored %d %s rows of another org", n, tbl)
		}
	}
}
