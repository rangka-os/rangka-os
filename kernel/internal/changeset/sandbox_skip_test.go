package changeset

import (
	"os"
	"path/filepath"
	"testing"
)

// TestSandboxSkipsSiteDataAndBackups: the sandbox copies the site the way backup.Write archives it, without its
// top-level data/ and backups/ folders (uploads and archives can be large and are never metadata); a nested folder
// of either name is copied.
func TestSandboxSkipsSiteDataAndBackups(t *testing.T) {
	tmp := t.TempDir()
	apps, site := filepath.Join(tmp, "apps"), filepath.Join(tmp, "toko")
	for rel, body := range map[string]string{
		"config.rk":             "locale: id-ID\n",
		"data/files/a.bin":      "blob",
		"backups/x.tar.gz":      "archive",
		"custom/data/keep.rk":   "name: keep\n",
		"custom/backups/old.rk": "name: old\n",
	} {
		p := filepath.Join(site, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(apps, 0o755)
	s := &Service{AppsDir: apps, SiteDir: site}
	r, cleanup, _, err := s.sandbox(nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	for _, rel := range []string{"data", "backups"} {
		if _, err := os.Stat(filepath.Join(r.site, rel)); !os.IsNotExist(err) {
			t.Errorf("%s/ was copied into the sandbox (%v)", rel, err)
		}
	}
	for _, rel := range []string{"config.rk", "custom/data/keep.rk", "custom/backups/old.rk"} {
		if _, err := os.Stat(filepath.Join(r.site, filepath.FromSlash(rel))); err != nil {
			t.Errorf("%s not copied: %v", rel, err)
		}
	}
}
