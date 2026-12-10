package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// rangka test (contract 0137) on the kernel's example: exit 0, the report and a JUnit file; --db never falls back to
// $DATABASE_URL.
func TestCmdTest(t *testing.T) {
	url := os.Getenv("RANGKA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("RANGKA_TEST_DATABASE_URL not set (make test starts a temporary Postgres)")
	}
	var out bytes.Buffer
	testOut = &out
	defer func() { testOut = os.Stdout }()
	junit := filepath.Join(t.TempDir(), "junit.xml")
	t.Setenv("DATABASE_URL", "postgres://nobody@127.0.0.1:1/production")
	t.Setenv("RANGKA_TEST_DATABASE_URL", url)
	code := cmdTest([]string{"--apps", "../../testdata/app-tests/apps", "--site", "../../testdata/app-tests/site", "--junit", junit, "buku", "site"})
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "9 ok · 0 skipped · 0 failed") {
		t.Errorf("report:\n%s", out.String())
	}
	b, err := os.ReadFile(junit)
	if err != nil || !strings.Contains(string(b), `<testsuite name="modules/buku/tests/posting_faktur.rk" tests="5" failures="0"`) {
		t.Errorf("junit (%v):\n%s", err, b)
	}
	out.Reset()
	if code := cmdTest([]string{"--apps", "../../testdata/app-tests/apps", "--site", "../../testdata/app-tests/site", "kontak"}); code != 1 {
		t.Errorf("a unit without tests: exit %d, want 1\n%s", code, out.String())
	}
	if code := cmdTest([]string{"--apps", "../../testdata/broken-app-tests/apps", "--site", "../../testdata/broken-app-tests/site"}); code != 1 {
		t.Errorf("metadata errors: exit %d, want 1", code)
	}
}
