package engine

import (
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// rangka-os#418: an org's config.rk audit.retention_days (its own, then the site's) wins over system.rk's, which
// wins over the 365-day default; nothing goes below 30; installation-wide entries follow system.rk only.
func TestAuditRetentionDays(t *testing.T) {
	site := func(system, config map[string]any, orgs map[string]*meta.OrgDoc) *meta.Registry {
		return &meta.Registry{Site: &meta.Site{System: system, Config: config}, Orgs: orgs}
	}
	audit := func(days any) map[string]any { return map[string]any{"audit": map[string]any{"retention_days": days}} }
	orgs := map[string]*meta.OrgDoc{
		"custom":  {ID: "custom", Name: "Custom", Config: audit(int64(90))},
		"tooLow":  {ID: "tooLow", Name: "Too low", Config: audit(int64(7))},
		"plain":   {ID: "plain", Name: "Plain", Config: map[string]any{"theme": "a"}},
		"floaty":  {ID: "floaty", Name: "Floaty", Config: audit(float64(120))},
		"garbage": {ID: "garbage", Name: "Garbage", Config: audit("lots")},
	}
	cases := []struct {
		name string
		reg  *meta.Registry
		org  string
		want int
	}{
		{"no registry", nil, "x", 365},
		{"nothing set", site(nil, nil, nil), "x", 365},
		{"system.rk", site(audit(int64(200)), nil, nil), "x", 200},
		{"system.rk below the floor", site(audit(int64(10)), nil, nil), "x", 30},
		{"org's own value", site(audit(int64(365)), nil, orgs), "custom", 90},
		{"org's own value below the floor", site(audit(int64(365)), nil, orgs), "tooLow", 30},
		{"org without a value takes system.rk", site(audit(int64(400)), nil, orgs), "plain", 400},
		{"org without a value takes the site's config.rk", site(audit(int64(400)), audit(int64(180)), orgs), "plain", 180},
		{"an org's value wins over the site's config.rk", site(nil, audit(int64(180)), orgs), "custom", 90},
		{"a float from JSON", site(nil, nil, orgs), "floaty", 120},
		{"a value that is not a number is unset", site(audit(int64(500)), nil, orgs), "garbage", 500},
		{"an org not in orgs: takes the site's config.rk", site(audit(int64(400)), audit(int64(180)), orgs), "default", 180},
		{"installation-wide entries follow system.rk only", site(audit(int64(400)), audit(int64(180)), orgs), "", 400},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := AuditRetentionDays(c.reg, c.org); got != c.want {
				t.Fatalf("AuditRetentionDays(%q) = %d, want %d", c.org, got, c.want)
			}
		})
	}
}
