package backup_test

import (
	"context"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// comments writes a comment with a mention and a tombstone on a record of org, by an author who is no longer a member
// (rk_comments has no user_id column, so an org archive keeps them).
func (s *source) comments(t *testing.T, org string) {
	t.Helper()
	ctx := pg.WithOrg(context.Background(), org)
	for _, c := range []*store.Comment{
		{ID: "cmt_" + org + "_a", Org: org, Model: "deal", Record: "DEAL-00011", Author: "pergi@" + org + ".test", AuthorKind: "user",
			Body: "@[Budi](user:7) cek **stok**", Mentions: []int64{7}, CreatedAt: fixedNow()},
		{ID: "cmt_" + org + "_b", Org: org, Model: "deal", Record: "DEAL-00011", Author: "ceo@saga.co.id", AuthorKind: "assistant",
			Body: "dihapus", CreatedAt: fixedNow()},
	} {
		if err := store.InsertComment(ctx, s.db, c); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetCommentNotified(ctx, s.db, org, "cmt_"+org+"_a", []int64{7}); err != nil {
		t.Fatal(err)
	}
	if err := store.TombstoneComment(ctx, s.db, org, "cmt_"+org+"_b", "ceo@saga.co.id", fixedNow()); err != nil {
		t.Fatal(err)
	}
}

// Comments are org data (contract 0103 §6): a whole archive carries every org's, an org archive its own, with
// authors, mentions and tombstones as they were, and the sequence continues after a restore.
func TestCommentsRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := newSource(t)
	s.seed(t, "toko-lain", "pemilik@toko-lain.test")
	s.comments(t, "kopi-senja")
	s.comments(t, "toko-lain")

	// the record's uid in the restored database: the comments list by it (contract 0103 §7)
	ridOf := func(dst *pg.Pool, org string) string {
		t.Helper()
		rid, err := store.RecordRID(pg.WithOrg(ctx, org), dst, org, "deal", "DEAL-00011")
		if err != nil || rid == "" {
			t.Fatalf("%s: record uid %q, %v", org, rid, err)
		}
		return rid
	}
	check := func(dst *pg.Pool, org string) {
		t.Helper()
		rid := ridOf(dst, org)
		cs, next, err := store.ListComments(pg.WithOrg(ctx, org), dst, org, "deal", "DEAL-00011", rid, 50, "")
		if err != nil || len(cs) != 2 || next != "" {
			t.Fatalf("%s: restored comments %+v, %v", org, cs, err)
		}
		a, b := cs[1], cs[0] // newest first
		if a.RID != rid || b.RID != rid {
			t.Errorf("%s: restored comments carry uids %q %q, record %q", org, a.RID, b.RID, rid)
		}
		if a.ID != "cmt_"+org+"_a" || a.Author != "pergi@"+org+".test" || a.Body != "@[Budi](user:7) cek **stok**" || len(a.Mentions) != 1 ||
			a.Mentions[0] != 7 || len(a.Notified) != 1 || a.Deleted || !a.CreatedAt.Equal(fixedNow()) {
			t.Errorf("%s: restored comment %+v", org, a)
		}
		if b.AuthorKind != "assistant" || !b.Deleted || b.Body != "" || b.DeletedBy != "ceo@saga.co.id" {
			t.Errorf("%s: restored tombstone %+v", org, b)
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
	if n := count(t, one, "select count(*) from rk_comments where org_id <> 'kopi-senja'"); n != 0 {
		t.Errorf("org archive restored %d comments of another org", n)
	}
	// a restored kernel writes comments again, after the restored ones
	c := &store.Comment{Org: "kopi-senja", Model: "deal", Record: "DEAL-00011", Author: "ceo@saga.co.id", AuthorKind: "user", Body: "lagi", CreatedAt: fixedNow()}
	if err := store.InsertComment(pg.WithOrg(ctx, "kopi-senja"), one, c); err != nil {
		t.Fatal(err)
	}
	cs, _, err := store.ListComments(pg.WithOrg(ctx, "kopi-senja"), one, "kopi-senja", "deal", "DEAL-00011", ridOf(one, "kopi-senja"), 50, "")
	if err != nil || len(cs) != 3 || cs[0].ID != c.ID {
		t.Fatalf("after restore, a new comment lists first: %+v, %v", cs, err)
	}
}
