package backup_test

import (
	"context"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// leadsOf is org's leads as name/phone, in name order.
func leadsOf(t *testing.T, q pg.Querier, from, org string) string {
	t.Helper()
	r, err := q.Query(context.Background(), "select coalesce(string_agg(name || '/' || coalesce(phone, ''), ' ' order by name), '') from "+from+" where org_id = $1", org)
	if err != nil {
		t.Fatalf("%s: %v", from, err)
	}
	return r.Rows[0][0].(string)
}

// Contract 0160 §8: archives are the same in every mode. A whole and an organisation archive of a schema-mode
// installation restore into a database-mode and a shared-mode database with the same rows; in database mode each
// restored organisation's records end up in its own database.
func TestIsolationArchivesAcrossModes(t *testing.T) {
	ctx := context.Background()
	t.Setenv(store.IsolationEnv, store.IsolationSchema)
	s := newSource(t)
	t.Setenv(store.IsolationEnv, store.IsolationSchema) // newSource's testdb.New may export RANGKA_TEST_ISOLATION
	s.seed(t, "toko-lain", "pemilik@toko-lain.test")
	if st, _ := store.IsolationOf(ctx, s.db); st.Mode != store.IsolationSchema {
		t.Fatalf("source mode %+v", st)
	}
	kopi, lain := leadsOf(t, s.db, "r_lead", "kopi-senja"), leadsOf(t, s.db, "r_lead", "toko-lain")
	if kopi == "" || lain == "" {
		t.Fatal("no leads to archive")
	}
	if got := leadsOf(t, s.db, store.OrgSchema("toko-lain")+".r_lead", "toko-lain"); got != lain {
		t.Fatalf("toko-lain's schema: %q, want %q", got, lain)
	}
	whole, one := s.backup(t, ""), s.backup(t, "toko-lain")
	for _, c := range []struct {
		mode, archive string
		orgs          []string
	}{{store.IsolationDatabase, whole, []string{"kopi-senja", "toko-lain"}}, {store.IsolationShared, whole, []string{"kopi-senja", "toko-lain"}}, {store.IsolationDatabase, one, []string{"toko-lain"}}} {
		dst := pool(t, testdb.New(t))
		t.Setenv(store.IsolationEnv, c.mode)
		if _, err := backup.Restore(ctx, dst, c.archive, restoreOpts(t)); err != nil {
			t.Fatalf("%s: %v", c.mode, err)
		}
		if st, _ := store.IsolationOf(ctx, dst); st.Mode != c.mode {
			t.Fatalf("restored mode %+v, want %s", st, c.mode)
		}
		want := map[string]string{"kopi-senja": kopi, "toko-lain": lain}
		for _, org := range c.orgs {
			if got := leadsOf(t, dst, "r_lead", org); got != want[org] {
				t.Fatalf("%s %s: %q, want %q", c.mode, org, got, want[org])
			}
		}
		if c.mode == store.IsolationDatabase {
			name, _ := store.DatabaseName(ctx, dst)
			odb, err := dst.OpenSibling(ctx, store.OrgDatabase(name, "toko-lain"), 1)
			if err != nil {
				t.Fatal(err)
			}
			got := leadsOf(t, odb, "r_lead", "toko-lain")
			odb.Close()
			if got != lain {
				t.Fatalf("toko-lain's database: %q, want %q", got, lain)
			}
			if n := count(t, dst, "select count(*) from rk_control.r_lead where org_id <> ''"); n != 0 {
				t.Fatalf("%d leads left in the holding partition", n)
			}
			// the org databases go with the test database
			t.Cleanup(func() {
				orgs, _ := store.IsolatedOrgs(context.Background(), dst)
				for _, o := range orgs {
					dst.Exec(context.Background(), "drop database if exists "+pg.QuoteIdent(o.Location)+" with (force)")
				}
			})
		}
	}
}

// oldSource is newSource for a test that changes the source's tables by hand to look like an older installation's
// (raw DDL, rows without a record uid). In database mode such DDL on a parent does not reach the org databases
// (contract 0160 §6: schema changes go through the migrator), so the source is a shared-mode database there; the
// restore still goes into a database-mode one.
func oldSource(t *testing.T) *source {
	t.Helper()
	if testdb.Isolation() != store.IsolationDatabase {
		return newSource(t)
	}
	t.Setenv(store.IsolationEnv, store.IsolationShared)
	s := newSource(t)
	t.Setenv(store.IsolationEnv, store.IsolationDatabase)
	return s
}
