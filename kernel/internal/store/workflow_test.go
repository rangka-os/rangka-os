package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0107 §8: StatesInUse counts every org's rows, even for a role that row-level security limits and a
// caller whose context names one org; an absent table counts nothing.
func TestStatesInUseAllOrgs(t *testing.T) {
	dbURL := testdb.New(t)
	ctx := context.Background()
	admin, err := pg.NewPool(ctx, dbURL, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	reg, rep := meta.ValidateOpts(meta.Options{AppsDir: testdb.Catalogue("apps"), SiteDir: testdb.Catalogue("sites/kopi-senja")}, nil, schema.Embedded())
	if rep.Errors() > 0 {
		t.Fatalf("metadata errors: %v", rep.All())
	}
	if _, err := Migrate(ctx, admin, reg, false, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "insert into r_customer (org_id, name) values ('a', 'x'), ('b', 'x'), ('b', 'y')"); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 4)
	rand.Read(b)
	role, pass := "rk_wf_"+hex.EncodeToString(b), "pw"+hex.EncodeToString(b)
	for _, s := range []string{"create role " + role + " login password '" + pass + "'", "grant usage on schema public to " + role,
		"grant all on all tables in schema public to " + role, "grant all on all sequences in schema public to " + role} {
		if _, err := admin.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	u, _ := url.Parse(dbURL)
	u.User = url.UserPassword(role, pass)
	plain, err := pg.NewPool(ctx, u.String(), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		plain.Close()
		admin.Exec(context.Background(), "drop owned by "+role)
		admin.Exec(context.Background(), "drop role if exists "+role)
	})
	got, err := StatesInUse(pg.WithOrg(ctx, "a"), plain, "customer", "name")
	if err != nil || got["x"] != 2 || got["y"] != 1 {
		t.Fatalf("counts = %v, %v; want x 2, y 1", got, err)
	}
	if got, err := StatesInUse(ctx, plain, "customer", "no_such_column"); err != nil || got[""] != 3 {
		t.Fatalf("absent column = %v, %v; want all under \"\"", got, err)
	}
	if got, err := StatesInUse(ctx, plain, "no_such_model", "x"); err != nil || len(got) != 0 {
		t.Fatalf("absent table = %v, %v", got, err)
	}
}
