package sqlcheck

import (
	"reflect"
	"strings"
	"testing"
)

func TestAllowed(t *testing.T) {
	for _, tc := range []struct {
		sql    string
		params []string
	}{
		{"SELECT 1", nil},
		{"select id, name from items where updated_at > :since order by updated_at, id", []string{"since"}},
		{"SELECT id FROM items WHERE a = :a OR b = :a AND c = :c_2", []string{"a", "c_2"}},
		{"SELECT price::text, created_at::date FROM items WHERE id = :id::int", []string{"id"}},
		{"WITH recent AS (SELECT * FROM orders WHERE created_at > :since) SELECT count(*) FROM recent", []string{"since"}},
		{`SELECT "update", "set", ` + "`start`" + ` FROM t WHERE note = 'drop table x; -- not code' AND x = 'it''s'`, nil},
		{"SELECT REPLACE(name, 'a', 'b') FROM t", nil},
		{"SELECT a[1:2] FROM t", nil},
		{"SELECT @x := 1", nil},
		{"SELECT 0x1F, 1e5, 1.5e3, 0b101, 1_000, 5. FROM t", nil},
		{"SELECT pg_flag, sleep, lo_mark FROM t", nil}, // refused only as calls
		{"SELECT a[lo : hi] FROM t", nil},
		{"SELECT 1.5e3, 'é' AS ünïcode FROM dual", nil},
	} {
		st, err := Check(tc.sql)
		if err != nil {
			t.Errorf("%q: %v", tc.sql, err)
			continue
		}
		if got := st.Names(); !reflect.DeepEqual(got, tc.params) {
			t.Errorf("%q: params %v, want %v", tc.sql, got, tc.params)
		}
	}
}

func TestRefused(t *testing.T) {
	for _, tc := range []struct{ sql, reason string }{
		{"", "it is empty"},
		{"   \n", "it is empty"},
		{strings.Repeat("x", MaxLen+1), "longer than"},
		{"DELETE FROM items", "must start with SELECT or WITH"},
		{"UPDATE items SET x = 1", "must start with SELECT or WITH"},
		{"(SELECT 1)", "must start with SELECT or WITH"},
		{"ſelect 1", "must start with SELECT or WITH"},
		{"SELECT 1; DROP TABLE items", "one statement only"},
		{"SELECT 1;", "one statement only"},
		{"SELECT 1 -- hi", "comments"},
		{"SELECT 1 /* hi */", "comments"},
		{"SELECT /*!50000 1 INTO OUTFILE '/tmp/x' */", "comments"},
		{"SELECT 1 # mysql comment", "comments"},
		{"-- x\nSELECT 1", "comments"},
		{"SELECT 'a\\' OR 1=1", "backslash in a string"},
		// MySQL reads "..." as a string with escapes: \" would hide INTO OUTFILE from a lexer that does not know it
		{`SELECT "\" " INTO OUTFILE '/tmp/x' #"`, "backslash in a string"},
		{"SELECT 1 \\g", "backslash is not allowed"},
		{"SELECT $$a$$", "$ is not allowed"},
		{"SELECT * FROM t WHERE id = $1", "$ is not allowed"},
		{"SELECT * FROM t WHERE id = ?", "? is not allowed"},
		{"SELECT {input.id}", "{ or } is not allowed"},
		{"SELECT 'open", "unterminated"},
		{`SELECT "open`, "unterminated"},
		{"WITH d AS (DELETE FROM items RETURNING *) SELECT * FROM d", "the word DELETE"},
		{"WITH d AS (insert into t values (1) returning *) SELECT * FROM d", "the word INSERT"},
		{"SELECT * INTO backup FROM items", "the word INTO"},
		{"SELECT * FROM items INTO OUTFILE '/tmp/x'", "the word INTO"},
		{"SELECT * FROM items FOR UPDATE", "the word UPDATE"},
		{"SELECT * FROM items FOR SHARE", "the word SHARE"},
		{"SELECT * FROM items LOCK IN SHARE MODE", "the word LOCK"},
		{"SELECT set_config('x', 'y', false)", "the function SET_CONFIG"},
		{"SELECT pg_sleep(100)", "the function PG_SLEEP"},
		{"SELECT nextval('s')", "the function NEXTVAL"},
		{"SELECT load_file('/etc/passwd')", "the function LOAD_FILE"},
		{"SELECT dblink_exec('x', 'drop table t')", "the function DBLINK_EXEC"},
		{"SELECT pg_terminate_backend(1)", "the function PG_TERMINATE_BACKEND"},
		{"SELECT t.update FROM t", "the word UPDATE"},
		{"WITH x AS (VALUES (1)) TABLE x", "a WITH must end in a SELECT"},
		// review M2: quoted function names, functions that run SQL from a string, prefixes, glued numbers
		{`SELECT "pg_sleep"(5)`, "a quoted name before ( calls a function"},
		{`SELECT "set_config" ('a', 'b', false)`, "a quoted name before ( calls a function"},
		{"SELECT `sleep`(5)", "a quoted name before ( calls a function"},
		{`SELECT pg_catalog."pg_sleep"(1)`, "a quoted name before ( calls a function"},
		{"SELECT pg_sleep (1)", "the function PG_SLEEP"},
		{"SELECT query_to_xml('select pg_sleep(100)', true, true, '')", "the function QUERY_TO_XML"},
		{"SELECT cursor_to_xmlschema(c, true, true, '')", "the function CURSOR_TO_XMLSCHEMA"},
		{"SELECT * FROM ts_stat('select v from t')", "the function TS_STAT"},
		{"SELECT pg_logical_emit_message(false, 'a', 'b')", "the function PG_LOGICAL_EMIT_MESSAGE"},
		{"SELECT pg_advisory_lock(7)", "the function PG_ADVISORY_LOCK"},
		{"SELECT pg_try_advisory_lock(7)", "the function PG_TRY_ADVISORY_LOCK"},
		{"SELECT dblink_connect('host=x')", "the function DBLINK_CONNECT"},
		{"SELECT lo_from_bytea(0, 'x')", "the function LO_FROM_BYTEA"},
		{"SELECT txid_current()", "the function TXID_CURRENT"},
		{"SELECT GET_LOCK('a', 1)", "the function GET_LOCK"},
		{"SELECT MASTER_POS_WAIT('f', 1)", "the function MASTER_POS_WAIT"},
		{"SELECT NEXT VALUE FOR s", "NEXT VALUE FOR"},
		{"SELECT 1INTO t FROM x", "a number glued to a word"},
		{"SELECT 1.2.3", "a number glued to a word"},
		// review L2: a parameter glued to a name would be rewritten into the name (b$1)
		{"SELECT * FROM t WHERE a = b:c", "must not touch the word before it"},
		{"SELECT a[lo:hi] FROM t", "must not touch the word before it"},
		{`SELECT "x":c`, "must not touch the word before it"},
	} {
		_, err := Check(tc.sql)
		if err == nil || !strings.Contains(err.Error(), tc.reason) {
			t.Errorf("%q: got %v, want %q", tc.sql, err, tc.reason)
		}
	}
}

func TestRewrite(t *testing.T) {
	st, err := Check("SELECT * FROM t WHERE a = :a AND b > :b AND c = :a AND d = x::int")
	if err != nil {
		t.Fatal(err)
	}
	pg, pn := st.Postgres()
	if pg != "SELECT * FROM t WHERE a = $1 AND b > $2 AND c = $1 AND d = x::int" || !reflect.DeepEqual(pn, []string{"a", "b"}) {
		t.Errorf("postgres: %q %v", pg, pn)
	}
	my, mn := st.MySQL()
	if my != "SELECT * FROM t WHERE a = ? AND b > ? AND c = ? AND d = x::int" || !reflect.DeepEqual(mn, []string{"a", "b", "a"}) {
		t.Errorf("mysql: %q %v", my, mn)
	}
}
