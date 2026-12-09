package sqlcheck

import (
	"encoding/json"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestReportAllowed(t *testing.T) {
	for _, sql := range []string{
		"select c.customer_name, sum(i.grand_total) from sales_invoice i join customer c on c.name = i.customer group by 1",
		"with o as (select * from sales_invoice where posting_date <= :per_tanggal) select count(*) from o",
		`select "customer".name from customer where city = 'public.x' and note = 'pg_sleep(1)'`,
		"select i.posting_date::date, :d::date - i.due_date as days from sales_invoice i",
		"select coalesce(sum(x.amount), 0) from sales_invoice_item x",
		"select version_no, settings from item", // refused only as calls
	} {
		if _, err := CheckReport(sql, nil); err != nil {
			t.Errorf("%q: %v", sql, err)
		}
	}
}

func TestReportRefused(t *testing.T) {
	for _, tc := range []struct{ sql, reason string }{
		{"select * from r_customer", "the name r_customer is a model's table"},
		{"select * from public.customer", "a schema-qualified name (public.customer)"},
		{`select * from "PUBLIC"."customer"`, "a schema-qualified name (PUBLIC.customer)"},
		{"select * from rk_users", "the name rk_users is a kernel table"},
		{`select * from "rk_sessions"`, "the name rk_sessions is a kernel table"},
		{"select * from pg_catalog.pg_class", "the name pg_catalog is the database's own"},
		{"select * from pg_stat_activity", "the name pg_stat_activity is the database's own"},
		{"select * from information_schema.tables", "the name information_schema is the database's own"},
		{"select * from a.b.c", "a three-part name (a.b.c)"},
		{"select current_setting('rangka.org')", "the function CURRENT_SETTING is not allowed in a report"},
		{"select lastval()", "the function LASTVAL is not allowed in a report"},
		{"select version ()", "the function VERSION is not allowed in a report"},
		{"update customer set city = 'x'", "it must start with SELECT or WITH"},
		{"with x as (delete from customer returning *) select * from x", "the word DELETE is not allowed"},
		{"select 1; select 2", "a ; ends the statement"},
		{"select set_config('rangka.org', 'other', true)", "the function SET_CONFIG is not allowed"},
	} {
		_, err := CheckReport(tc.sql, nil)
		if err == nil || !strings.HasPrefix(err.Error(), tc.reason) {
			t.Errorf("%q: %v, want %q", tc.sql, err, tc.reason)
		}
	}
	if _, err := CheckReport("select * from rangka.customer", map[string]bool{"rangka": true}); err == nil || !strings.Contains(err.Error(), "schema-qualified") {
		t.Errorf("a live schema: %v", err)
	}
}

// CheckReport and check_report_query in tools/rangka_validate.py agree on every statement (as TestParityWithPython).
func TestReportParityWithPython(t *testing.T) {
	py := os.Getenv("RANGKA_PYTHON")
	if py == "" {
		py = "python3"
	}
	tools, _ := filepath.Abs("../../../tools")
	if err := exec.Command(py, "-c", "import sys; sys.path.insert(0, sys.argv[1]); import rangka_validate", tools).Run(); err != nil {
		t.Skipf("python validator not importable: %v", err)
	}
	atoms := []string{"SELECT", "select", " ", "\n", "x", "t.a", "a.b.c", "public", "PUBLIC", `"public"`, ".", "customer",
		"r_customer", "rk_users", `"rk_x"`, "pg_class", "information_schema", "current_setting", "CurrVal", "version", "(", ")",
		"'s'", "'public.x'", `"q"`, "`b`", "::", ":p", "1", "1.5", "é", "rangka", "from", "join", ",", "*", "r_", "R_X", "ſ"}
	r := rand.New(rand.NewSource(120))
	var cases []string
	for i := 0; i < 5000; i++ {
		var b strings.Builder
		b.WriteString("select ")
		for k := r.Intn(10); k >= 0; k-- {
			b.WriteString(atoms[r.Intn(len(atoms))])
			if r.Intn(2) == 0 {
				b.WriteByte(' ')
			}
		}
		cases = append(cases, b.String())
	}
	in := filepath.Join(t.TempDir(), "cases.json")
	data, _ := json.Marshal(cases)
	os.WriteFile(in, data, 0o644)
	script := `import json, sys
sys.path.insert(0, sys.argv[1])
import rangka_validate as rv
out = []
for c in json.load(open(sys.argv[2], encoding="utf-8")):
    reason, names = rv.check_report_query(c)
    out.append([reason or "", names or []])
print(json.dumps(out))`
	raw, err := exec.Command(py, "-c", script, tools, in).Output()
	if err != nil {
		t.Fatalf("python: %v", err)
	}
	var got [][]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	for i, c := range cases {
		reason, names := "", []any{}
		if st, err := CheckReport(c, nil); err != nil {
			reason = err.Error()
		} else {
			for _, n := range st.Names() {
				names = append(names, n)
			}
		}
		if got[i][0] != reason || !reflect.DeepEqual(got[i][1], names) {
			t.Errorf("%q: go (%q %v), python (%q %v)", c, reason, names, got[i][0], got[i][1])
		}
	}
}
