package meta

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// rangka-os#418: audit.enabled only accepts true (the audit log cannot be turned off), and audit.retention_days below
// 30 is refused in system.rk, in config.rk and under an org's config; config.rk audit takes retention_days only; 30 and
// above, per site or org, are valid.
func TestAuditSettings(t *testing.T) {
	site := func(t *testing.T, system, config string) string {
		t.Helper()
		dir := t.TempDir()
		for _, f := range []string{"system.rk", "config.rk", "features.rk"} {
			b, err := os.ReadFile(filepath.Join("../../testdata/maps/site", f))
			if err != nil {
				t.Fatal(err)
			}
			switch f {
			case "system.rk":
				b = append(b, system...)
			case "config.rk":
				b = append(b, config...)
			}
			if err := os.WriteFile(filepath.Join(dir, f), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	problems := func(dir string) []string {
		_, rep := ValidateOpts(Options{AppsDir: "../../testdata/modules-apps/apps", SiteDir: dir}, nil, schema.Embedded())
		var out []string
		for _, it := range rep.All() {
			if it.Level == "error" { // an org without its own letterhead is a warning, not about audit
				out = append(out, filepath.Base(it.File)+" "+it.Where+" "+it.Code)
			}
		}
		return out
	}
	ok := site(t, "audit: {enabled: true, retention_days: 36500}\n",
		"audit: {retention_days: 90}\norgs:\n  kedai:\n    name: Kedai\n    config: {audit: {retention_days: 730}}\n")
	if p := problems(ok); len(p) != 0 {
		t.Fatalf("valid audit settings: %v", p)
	}
	bad := site(t, "audit: {enabled: false, retention_days: 29}\n",
		"audit: {retention_days: 7, enabled: true}\norgs:\n  kedai:\n    name: Kedai\n    config: {audit: {retention_days: 1}}\n")
	got := strings.Join(problems(bad), "\n")
	for _, want := range []string{"system.rk audit/enabled", "system.rk audit/retention_days", "config.rk audit/retention_days",
		"config.rk audit schema", "config.rk orgs/kedai/config/audit/retention_days"} {
		if !strings.Contains(got, want) {
			t.Errorf("no problem at %q in:\n%s", want, got)
		}
	}
	// at most 36500 days at every level (contract 0140 §2): a larger value would overflow the purge's cutoff
	huge := site(t, "audit: {retention_days: 36501}\n",
		"audit: {retention_days: 99999999}\norgs:\n  kedai:\n    name: Kedai\n    config: {audit: {retention_days: 3000000000}}\n")
	got = strings.Join(problems(huge), "\n")
	for _, want := range []string{"system.rk audit/retention_days", "config.rk audit/retention_days", "config.rk orgs/kedai/config/audit/retention_days"} {
		if !strings.Contains(got, want) {
			t.Errorf("no problem at %q in:\n%s", want, got)
		}
	}
}
