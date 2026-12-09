package backup_test

import (
	"context"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Re-review 18.14b N1: a push device whose session switched org (here: into the ruang coba) is in no archive, so
// both an org archive and a whole-database archive restore; restored databases hold no push devices.
func TestPushDevicesInNoArchive(t *testing.T) {
	ctx := context.Background()
	s := newSource(t)
	s.seed(t, "toko-lain", "pemilik@toko-lain.test")
	uid := count(t, s.db, "select id from rk_users where email = 'ceo@saga.co.id'")
	for _, q := range []string{
		"insert into rk_members (org_id, user_id, role) values ('toko-lain', $1, 'owner') on conflict do nothing",
		// the session that registered the device, then switched org (SwitchOrg updates org_id)
		"insert into rk_sessions (id, user_id, org_id, expires_at) values ('sess-push', $1, 'kopi-senja', now() + interval '1 day')",
		`insert into rk_push_subscriptions (id, org_id, user_id, kind, endpoint, key_hash, platform, session_id)
			values ('psh_1', 'kopi-senja', $1, 'fcm', 'tok-1', 'h1', 'android', 'sess-push')`,
		"update rk_sessions set org_id = 'toko-lain' where id = 'sess-push'",
	} {
		var args []any
		if strings.Contains(q, "$1") {
			args = append(args, uid)
		}
		if _, err := s.db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(ctx, "update rk_orgs set sandbox = true where id = 'toko-lain'"); err != nil {
		t.Fatal(err)
	}
	for _, org := range []string{"kopi-senja", ""} {
		archive := s.backup(t, org)
		dst := pool(t, testdb.New(t))
		m, err := backup.Restore(ctx, dst, archive, restoreOpts(t))
		if err != nil {
			t.Fatalf("restore of %q archive: %v", org, err)
		}
		for _, ts := range m.Tables {
			if ts.Name == "rk_push_subscriptions" {
				t.Fatalf("%q archive holds push devices", org)
			}
		}
		found := false
		for _, x := range m.Excluded {
			found = found || x == "rk_push_subscriptions"
		}
		if !found {
			t.Fatalf("%q archive: excluded %v", org, m.Excluded)
		}
		if n := count(t, dst, "select count(*) from rk_push_subscriptions"); n != 0 {
			t.Fatalf("%q restore: %d push devices", org, n)
		}
	}
}

// Re-review 18.14b N1: an archive written before push devices were left out holds them, here one whose session
// switched org and so is not in the archive; the restore skips the table instead of failing on its foreign key.
func TestOlderArchiveWithPushDevicesRestores(t *testing.T) {
	ctx := context.Background()
	s := newSource(t)
	s.seed(t, "toko-lain", "pemilik@toko-lain.test")
	uid := count(t, s.db, "select id from rk_users where email = 'ceo@saga.co.id'")
	for _, q := range []string{
		"insert into rk_members (org_id, user_id, role) values ('toko-lain', $1, 'owner') on conflict do nothing",
		"insert into rk_sessions (id, user_id, org_id, expires_at) values ('sess-old', $1, 'kopi-senja', now() + interval '1 day')",
		`insert into rk_push_subscriptions (id, org_id, user_id, kind, endpoint, key_hash, platform, session_id)
			values ('psh_old', 'kopi-senja', $1, 'fcm', 'tok-old', 'h-old', 'android', 'sess-old')`,
		"update rk_sessions set org_id = 'toko-lain' where id = 'sess-old'",
	} {
		var args []any
		if strings.Contains(q, "$1") {
			args = append(args, uid)
		}
		if _, err := s.db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	// the older binary: push devices in the archive
	delete(backup.NeverTables, "rk_push_subscriptions")
	archive := s.backup(t, "kopi-senja")
	backup.NeverTables["rk_push_subscriptions"] = true
	dst := pool(t, testdb.New(t))
	if _, err := backup.Restore(ctx, dst, archive, restoreOpts(t)); err != nil {
		t.Fatalf("restore of an older archive with push devices: %v", err)
	}
	if n := count(t, dst, "select count(*) from rk_push_subscriptions"); n != 0 {
		t.Fatalf("restored push devices: %d", n)
	}
}
