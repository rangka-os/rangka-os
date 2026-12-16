package profiler

import (
	"strings"
	"testing"
)

func TestRedactSQL(t *testing.T) {
	cases := map[string]string{
		"select * from t where a = $1 and b = $2":                             "select * from t where a = $1 and b = $2",
		"select * from t where email = 'rani@toko.id'":                        "select * from t where email = '?'",
		"select 'it''s', E'a\\'b', e'\\\\'":                                   "select '?', '?', '?'",
		"select $$rahasia$$, $tag$x $$ y$tag$, $1":                            "select '?', '?', $1",
		"select 42, -3.5, 1e10, .5, 0x1F from rk_tag2 where x2 > 7":           "select ?, -?, ?, ?, ? from rk_tag2 where x2 > ?",
		"select a -- 'secret'\n from t /* 123 /* nested */ 'x' */ where b":    "select a from t where b",
		"select \"Weird 'col' 12\" from \"t\"\"x\"":                           "select \"Weird 'col' 12\" from \"t\"\"x\"",
		"insert into t (a,b)\n\tvalues ($1,   $2)":                            "insert into t (a,b) values ($1, $2)",
		"select '08123456789'::text, 'unterminated":                           "select '?'::text, '?'",
		"select x from t limit 50 offset 100":                                 "select x from t limit ? offset ?",
		"update t set n = n + 1 where id = 7":                                 "update t set n = n + ? where id = ?",
		"select coalesce(nullif(current_setting('rangka.org', true), ''), o)": "select coalesce(nullif(current_setting('?', true), '?'), o)",
		"select data->>'nik' from t":                                          "select data->>'?' from t",
		"select $1::int8 as i, now()":                                         "select $1::int8 as i, now()",
		"select ünïcode from t where v = 'Ñ'":                                 "select ünïcode from t where v = '?'",
	}
	for in, want := range cases {
		if got := RedactSQL(in); got != want {
			t.Errorf("RedactSQL(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

// No literal survives: a statement built with every kind of literal holding a secret keeps none of it.
func TestRedactSQLNeverKeepsValues(t *testing.T) {
	secret := "S3cr3tValue"
	for _, q := range []string{
		"select '" + secret + "'", "select E'" + secret + "\\n'", "select $$" + secret + "$$", "select $a$" + secret + "$a$",
		"select U&'" + secret + "'", "select B'1010', X'" + secret + "'",
	} {
		if got := RedactSQL(q); strings.Contains(got, secret) || strings.Contains(got, "1010") {
			t.Errorf("RedactSQL(%q) = %q keeps the value", q, got)
		}
	}
	if got := RedactSQL("select 123456789"); strings.Contains(got, "123") {
		t.Errorf("a number survives: %q", got)
	}
}

func TestRedactSQLCut(t *testing.T) {
	q := "select " + strings.Repeat("a_column, ", 500) + "x from t"
	got := RedactSQL(q)
	if len(got) > MaxSQL+len("…") || !strings.HasSuffix(got, "…") {
		t.Fatalf("len %d, suffix %q", len(got), got[len(got)-5:])
	}
}
