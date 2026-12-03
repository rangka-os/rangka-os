package store

import (
	"context"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// oldPortalLinks is rk_portal_links as it was before contract 0109.
const oldPortalLinks = `create table rk_portal_links (
  id text primary key, org_id text not null, page text not null, model text not null, record text not null,
  token_hash bytea not null unique, expires_at timestamptz not null, revoked_at timestamptz,
  created_by text not null, created_at timestamptz not null default now(),
  last_view_at timestamptz, views bigint not null default 0)`

func TestPortalLinksOpenColumns(t *testing.T) {
	ctx := context.Background()
	db, err := pg.NewPool(ctx, testdb.New(t), 2)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mustExec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// a pre-0109 table with a token link already in it
	mustExec(oldPortalLinks)
	mustExec(`insert into rk_portal_links (id, org_id, page, model, record, token_hash, expires_at, created_by)
		values ('pl_old', 'o', 'pg', 'm', 'r0', '\x01', now() + interval '1 day', 'u')`)
	mustExec(SystemSQL())
	mustExec(SystemSQL())

	res, err := db.Query(ctx, `select kind, slug, closed_at from rk_portal_links where id = 'pl_old'`)
	if err != nil || len(res.Rows) != 1 {
		t.Fatalf("old row: %v %v", res, err)
	}
	if r := res.Rows[0]; r[0] != "token" || r[1] != nil || r[2] != nil {
		t.Fatalf("old row: %v", r)
	}

	open := func(id, record, slug string) error {
		_, err := db.Exec(ctx, `insert into rk_portal_links (id, org_id, page, model, record, kind, slug, token_hash, expires_at, created_by)
			values ($1, 'o', 'pg', 'm', $2, 'open', $3, null, null, 'u')`, id, record, slug)
		return err
	}
	if err := open("pl_a", "r1", ""); err != nil {
		t.Fatal(err)
	}
	if err := open("pl_b", "r2", ""); err == nil || !strings.Contains(err.Error(), "rk_portal_links_open_slug") {
		t.Fatalf("same slug: %v", err)
	}
	if err := open("pl_c", "r1", "x"); err == nil || !strings.Contains(err.Error(), "rk_portal_links_open_record") {
		t.Fatalf("same record: %v", err)
	}
	mustExec(`update rk_portal_links set closed_at = now() where id = 'pl_a'`)
	if err := open("pl_d", "r3", ""); err == nil || !strings.Contains(err.Error(), "rk_portal_links_open_slug") {
		t.Fatalf("closed row must still block its slug: %v", err)
	}
	if _, err := db.Exec(ctx, `insert into rk_portal_links (id, org_id, page, model, record, kind, created_by)
		values ('pl_e', 'o', 'pg', 'm', 'r4', 'token', 'u')`); err == nil || !strings.Contains(err.Error(), "rk_portal_links_kind_check") {
		t.Fatalf("token without hash: %v", err)
	}
	if _, err := db.Exec(ctx, `insert into rk_portal_links (id, org_id, page, model, record, kind, token_hash, created_by)
		values ('pl_f', 'o', 'pg', 'm', 'r5', 'open', '\x02', 'u')`); err == nil || !strings.Contains(err.Error(), "rk_portal_links_kind_check") {
		t.Fatalf("open with hash: %v", err)
	}
	mustExec(`insert into rk_portal_links (id, org_id, page, model, record, kind, token_hash, created_by)
		values ('pl_g', 'o', 'pg', 'm', 'r6', 'receipt', '\x03', 'u')`)
}
