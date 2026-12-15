package meta

import (
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Contract 0150: valid assignment rules (role and members, both strategies, an overlay's rule appended) raise no
// problem and parse in declared order, the overlay's last.
func TestAssignRulesValid(t *testing.T) {
	reg, rep := ValidateOpts(Options{AppsDir: "../../testdata/assign-rules/apps", SiteDir: "../../testdata/assign-rules/site"}, nil, schema.Embedded())
	if all := rep.All(); len(all) != 0 {
		t.Fatalf("expected no problems, got %v", all)
	}
	rules := reg.Model("keluhan").AssignRules()
	if len(rules) != 3 {
		t.Fatalf("rules: %+v", rules)
	}
	r := rules[0]
	if r.Name != "ke_cs" || r.Role != "cs" || r.Strategy != AssignRoundRobin || r.If != "jenis == 'keluhan'" || r.UnassignIf != "status == 'selesai'" ||
		!r.HasDue || r.DueDays != 2 || r.Title() != "Keluhan ke tim CS" {
		t.Errorf("first rule: %+v", r)
	}
	if rules[1].Strategy != AssignLeastOpen || rules[1].HasDue || rules[1].Title() != "saran" {
		t.Errorf("second rule: %+v", rules[1])
	}
	if o := rules[2]; o.Name != "mendesak" || o.Role != "" || len(o.Members) != 2 || o.Members[0] != "budi@toko.id" {
		t.Errorf("overlay rule: %+v", o)
	}
	if got := reg.Model("keluhan_baris").AssignRules(); got != nil {
		t.Errorf("a child model has no rules: %+v", got)
	}
}

// The broken fixture raises every assignment rule code and Python prints the same.
func TestAssignRulesBroken(t *testing.T) {
	golden(t, "testdata/broken-assign-rules.expected.txt", Options{AppsDir: "testdata/broken-assign-rules/apps", SiteDir: "testdata/broken-assign-rules/site"})
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/broken-assign-rules/apps", SiteDir: "../../testdata/broken-assign-rules/site"}, nil, schema.Embedded())
	seen := map[string]int{}
	for _, is := range rep.All() {
		seen[is.Code]++
	}
	for code, n := range map[string]int{"assign_target": 3, "duplicate_assign_rule": 2, "assign_child": 1, "unknown_role": 1, "unknown_field": 3, "schema": 3} {
		if seen[code] != n {
			t.Errorf("%s raised %d times, want %d", code, seen[code], n)
		}
	}
}
