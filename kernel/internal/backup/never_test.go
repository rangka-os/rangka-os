package backup

import "testing"

// An archive written before push devices were left out still restores: their table is neither loaded nor verified.
func TestWithoutNever(t *testing.T) {
	in := []TableSum{{Name: "rk_orgs"}, {Name: "rk_push_subscriptions", Rows: 3}, {Name: "rk_users"}}
	out := withoutNever(in)
	if len(out) != 2 || out[0].Name != "rk_orgs" || out[1].Name != "rk_users" || len(in) != 3 {
		t.Fatalf("%v / %v", out, in)
	}
	kept, ex := scope([]table{{name: "rk_orgs"}, {name: "rk_push_subscriptions", cols: []Column{{Name: "org_id"}}}}, "")
	if len(kept) != 1 || len(ex) != 1 || ex[0] != "rk_push_subscriptions" {
		t.Fatalf("whole scope: %v %v", kept, ex)
	}
}
