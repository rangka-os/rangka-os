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

// The statement checker and its Python twin (check_db_query in tools/rangka_validate.py) must agree on every
// statement: the same first reason and the same parameters. Random statements from adversarial atoms; skipped when
// python3 with the validator's modules is not available (RANGKA_PYTHON names another interpreter).
func TestParityWithPython(t *testing.T) {
	py := os.Getenv("RANGKA_PYTHON")
	if py == "" {
		py = "python3"
	}
	tools, _ := filepath.Abs("../../../tools")
	if err := exec.Command(py, "-c", "import sys; sys.path.insert(0, sys.argv[1]); import rangka_validate", tools).Run(); err != nil {
		t.Skipf("python validator not importable: %v", err)
	}
	atoms := []string{"SELECT", "select", "WITH", " ", "\n", "\t", "\v", "x", "t.a", "'s'", "'it''s'", "'a\\b'", `"q"`, "`b`",
		`"pg_sleep"`, "(", ")", ",", "::", "::int", ":p", ":q1", "b:c", ":", "$", "$$", "?", "{", "}", ";", "--", "/*", "*/", "#",
		"1", "1e5", "0x1F", "1INTO", "1.2.3", "INTO", "update", "FOR", "SHARE", "pg_sleep", "pg_flag", "dblink_exec",
		"query_to_xml", "lo_import", "NEXT", "VALUE", "sleep", "REPLACE", "ß", "ſelect", "İ", "ı", " ", "ﬁ", "\x00",
		"é", "[", "]", "@x", ":=", "\\", "'", `"`, "`"}
	r := rand.New(rand.NewSource(94))
	var cases []string
	for i := 0; i < 5000; i++ {
		var b strings.Builder
		if r.Intn(3) > 0 {
			b.WriteString([]string{"SELECT ", "WITH c AS (SELECT 1) SELECT ", "select "}[r.Intn(3)])
		}
		for k := r.Intn(12); k >= 0; k-- {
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
    reason, names = rv.check_db_query(c)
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
		if st, err := Check(c); err != nil {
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
