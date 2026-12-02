package backup_test

import (
	"errors"
	"os"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/backup"
)

// Contract 0004 §7 step 3: a purge reads its backup back before it drops anything.
func TestBackupVerify(t *testing.T) {
	s := newSource(t)
	path := s.backup(t, "")
	m, err := backup.Verify(path)
	if err != nil {
		t.Fatalf("a fresh archive does not verify: %v", err)
	}
	if len(m.Tables) == 0 || len(m.Files) == 0 {
		t.Fatalf("manifest = %+v", m)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cut := path + ".cut"
	if err := os.WriteFile(cut, b[:len(b)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.Verify(cut); !errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("a truncated archive verified: %v", err)
	}
	if _, err := backup.Verify(path + ".missing"); err == nil {
		t.Fatal("a missing archive verified")
	}
}
