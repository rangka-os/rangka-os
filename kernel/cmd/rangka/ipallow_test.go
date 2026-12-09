package main

import (
	"context"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0114 §5.3: the operator shows and clears an organisation's IP allowlist.
func TestIPAllowlistCLI(t *testing.T) {
	for _, bad := range [][]string{nil, {"nope"}, {"show"}, {"show", "--org", "o", "--db", ""}, {"clear", "--org", "o", "extra"}, {"show", "--org", "o", "--role", "x"}} {
		t.Setenv("RANGKA_ORG", "")
		t.Setenv("DATABASE_URL", "")
		if _, ok := runIPAllowlist(bad, &strings.Builder{}).(usageError); !ok {
			t.Errorf("%v: want a usage error", bad)
		}
	}
	url := testdb.New(t)
	ctx := context.Background()
	db, err := pg.NewPool(ctx, url, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(ctx, store.SystemSQL()); err != nil {
		t.Fatal(err)
	}
	a := &auth.Service{DB: db}
	if _, err := a.SetAllowlist(ctx, "toko", map[string][]string{"owner": {"10.0.0.0/8"}, "kasir": {"198.51.100.7"}}, nil, "cli", nil, ""); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := runIPAllowlist([]string{"show", "--org", "toko", "--db", url}, &out); err != nil || out.String() != "kasir: 198.51.100.7\nowner: 10.0.0.0/8\n" {
		t.Fatalf("show: %q %v", out.String(), err)
	}
	out.Reset()
	if err := runIPAllowlist([]string{"clear", "--org", "toko", "--role", "owner", "--db", url}, &out); err != nil || !strings.Contains(out.String(), "1 role(s)") {
		t.Fatalf("clear owner: %q %v", out.String(), err)
	}
	if l, _ := auth.Allowlist(ctx, db, "toko"); len(l) != 1 || l["kasir"] == nil {
		t.Fatalf("after clearing owner: %v", l)
	}
	t.Setenv("DATABASE_URL", url)
	t.Setenv("RANGKA_ORG", "toko")
	out.Reset()
	if err := runIPAllowlist([]string{"clear"}, &out); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runIPAllowlist([]string{"show"}, &out); err != nil || !strings.Contains(out.String(), "no IP allowlist") {
		t.Fatalf("show empty: %q %v", out.String(), err)
	}
	if r, _ := db.Query(ctx, "select count(*) from rk_audit where kind = 'auth.ip_allowlist_changed' and actor = 'cli'"); r.Rows[0][0].(int64) != 3 {
		t.Fatalf("audit: %v", r.Rows)
	}
}
