package secrets

import (
	"context"
	"errors"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Kernel values (TOTP secrets, contract 0100 §3) are sealed under the _kernel data key, bound to their additional
// data, and move with rangka secrets rewrap like every other data key.
func TestSealKernel(t *testing.T) {
	ctx := context.Background()
	db, err := pg.NewPool(ctx, testdb.New(t), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := db.Exec(ctx, store.SystemSQL()); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := (&Service{DB: db}).SealKernel(ctx, "x", []byte("v")); !errors.Is(err, ErrKeyMissing) {
		t.Fatalf("no KEK: %v", err)
	}
	text, _ := NewKEKText()
	k, _ := ParseKEK(text)
	s := &Service{DB: db, KEK: k}
	ct, nonce, kid, err := s.SealKernel(ctx, "rk_two_factor|7", []byte("totp-secret"))
	if err != nil || kid == "" || string(ct) == "totp-secret" {
		t.Fatalf("seal: %q %q %v", ct, kid, err)
	}
	if v, err := s.OpenKernel(ctx, kid, ct, nonce, "rk_two_factor|7"); err != nil || string(v) != "totp-secret" {
		t.Fatalf("open: %q %v", v, err)
	}
	if _, err := s.OpenKernel(ctx, kid, ct, nonce, "rk_two_factor|8"); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("another account's additional data: %v", err)
	}
	res, _ := db.Query(ctx, "select count(*) from rk_org_keys where org_id = $1", KernelScope)
	if res.Rows[0][0].(int64) != 1 {
		t.Fatal("no kernel data key")
	}
	text2, _ := NewKEKText()
	k2, _ := ParseKEK(text2)
	if n, err := Rewrap(ctx, db, k, k2); err != nil || n != 1 {
		t.Fatalf("rewrap: %d %v", n, err)
	}
	if v, err := (&Service{DB: db, KEK: k2}).OpenKernel(ctx, kid, ct, nonce, "rk_two_factor|7"); err != nil || string(v) != "totp-secret" {
		t.Fatalf("open after rewrap: %q %v", v, err)
	}
	if _, err := s.OpenKernel(ctx, kid, ct, nonce, "rk_two_factor|7"); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("the old KEK still opens: %v", err)
	}
}
