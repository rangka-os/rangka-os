package engine

import "testing"

// A rename moves a record's repeat and reminders to its new name; a merge moves them to the target, except a repeat
// when the target has one (one per record): the source's is deleted with its runs (contracts 0144 §7, 0145 §7).
func TestRenameMovesRepeatsAndReminders(t *testing.T) {
	f := rnSetup(t)
	org := f.owner.Org
	a := f.create("rn_cust", map[string]any{"nama": "Sinar"})
	b := f.create("rn_cust", map[string]any{"nama": "Terang"})
	c := f.create("rn_cust", map[string]any{"nama": "Terang (dobel)"})
	f.exec(`insert into rk_repeats (id, org_id, model, record, owner, frequency, start_on) values
		('rpt_a', $1, 'rn_cust', $2, 7, 'monthly', '2027-01-31'), ('rpt_b', $1, 'rn_cust', $3, 7, 'monthly', '2027-01-31'),
		('rpt_c', $1, 'rn_cust', $4, 7, 'monthly', '2027-01-31')`, org, a, b, c)
	f.exec(`insert into rk_repeat_runs (org_id, repeat, seq, model, run_on, state) values ($1, 'rpt_c', 1, 'rn_cust', '2027-02-28', 'made')`, org)
	f.exec(`insert into rk_reminders (id, org_id, model, record, member, remind_at, timezone) values
		('rem_a', $1, 'rn_cust', $2, 7, now(), 'Asia/Jakarta'), ('rem_c', $1, 'rn_cust', $3, 7, now(), 'Asia/Jakarta')`, org, a, c)

	if _, err := f.e.Rename(f.ctx, f.owner, "rn_cust", a, "PT-SINAR", false); err != nil {
		t.Fatal(err)
	}
	if got := str(f.one("select record from rk_repeats where id = 'rpt_a'")); got != "PT-SINAR" {
		t.Fatalf("renamed repeat on %s", got)
	}
	if got := str(f.one("select record from rk_reminders where id = 'rem_a'")); got != "PT-SINAR" {
		t.Fatalf("renamed reminder on %s", got)
	}
	if _, err := f.e.Rename(f.ctx, f.owner, "rn_cust", c, b, true); err != nil {
		t.Fatal(err)
	}
	if n := toInt(f.one("select count(*) from rk_repeats where org_id = $1 and id in ('rpt_c')", org)); n != 0 {
		t.Fatal("the source's repeat survived a merge into a record with one")
	}
	if n := toInt(f.one("select count(*) from rk_repeat_runs where org_id = $1 and repeat = 'rpt_c'", org)); n != 0 {
		t.Fatal("the source's runs survived")
	}
	if got := str(f.one("select record from rk_repeats where id = 'rpt_b'")); got != b {
		t.Fatalf("the target's repeat moved to %s", got)
	}
	if got := str(f.one("select record from rk_reminders where id = 'rem_c'")); got != b {
		t.Fatalf("merged reminder on %s", got)
	}
}
