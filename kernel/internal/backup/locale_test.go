package backup_test

import (
	"context"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0125 §2: a member's language and time zone travel with the people of an organisation archive and with a
// whole-database archive, as their appearance does.
func TestPersonLocaleInArchives(t *testing.T) {
	ctx := context.Background()
	s := newSource(t)
	uid := count(t, s.db, "select id from rk_users where email = 'ceo@saga.co.id'")
	if err := store.SaveUserLocale(ctx, s.db, uid, store.UserLocale{Language: "en", Timezone: "Asia/Makassar"}); err != nil {
		t.Fatal(err)
	}
	for _, org := range []string{"", "kopi-senja"} {
		dst := pool(t, testdb.New(t))
		if _, err := backup.Restore(ctx, dst, s.backup(t, org), restoreOpts(t)); err != nil {
			t.Fatal(err)
		}
		if n := count(t, dst, "select count(*) from rk_user_locale l join rk_users u on u.id = l.user_id where u.email = 'ceo@saga.co.id' and l.language = 'en' and l.timezone = 'Asia/Makassar'"); n != 1 {
			t.Errorf("archive %q: locale rows %d", org, n)
		}
	}
}
