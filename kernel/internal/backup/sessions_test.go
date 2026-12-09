package backup_test

import (
	"context"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0114 §5.1: an organisation's IP allowlist is its own setting and travels in both archives; the session
// columns of §1 travel with the sessions.
func TestIPAllowlistInArchives(t *testing.T) {
	ctx := context.Background()
	s := newSource(t)
	a := &auth.Service{DB: s.db}
	if _, err := a.SetAllowlist(ctx, "kopi-senja", map[string][]string{"owner": {"10.0.0.0/8", "198.51.100.7"}}, nil, "cli", nil, ""); err != nil {
		t.Fatal(err)
	}
	res, err := s.db.Query(ctx, "select id from rk_users where email = 'ceo@saga.co.id'")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Query(ctx, `insert into rk_sessions (id, user_id, org_id, expires_at, ip, user_agent, last_seen_at)
		values ('sess-where', $1, 'kopi-senja', now() + interval '1 day', '203.0.113.7', 'curl/8', now())`, res.Rows[0][0]); err != nil {
		t.Fatal(err)
	}
	for _, org := range []string{"", "kopi-senja"} {
		dst := pool(t, testdb.New(t))
		if _, err := backup.Restore(ctx, dst, s.backup(t, org), restoreOpts(t)); err != nil {
			t.Fatal(err)
		}
		l, err := auth.Allowlist(ctx, dst, "kopi-senja")
		if err != nil || len(l["owner"]) != 2 || l["owner"][1] != "198.51.100.7" {
			t.Errorf("archive %q: allowlist %v %v", org, l, err)
		}
		if n := count(t, dst, "select count(*) from rk_sessions where id = 'sess-where' and ip = '203.0.113.7' and user_agent = 'curl/8' and last_seen_at is not null"); n != 1 {
			t.Errorf("archive %q: session columns restored %d", org, n)
		}
	}
}
