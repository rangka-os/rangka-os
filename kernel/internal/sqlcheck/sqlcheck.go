// Package sqlcheck reads the one statement a database connector action may send (contract 0094 §1.1, §1.2): a single
// SELECT (or WITH ... SELECT) with no comment, no second statement, no write, lock, INTO or session change, and with
// its values as :name parameters that are bound, never joined into the text. The validator and the kernel use the same
// reader; tools/rangka_validate.py has its twin (check_db_query), which must give the same first error.
package sqlcheck

import (
	"fmt"
	"strconv"
	"strings"
)

// MaxLen is the longest statement allowed, in bytes.
const MaxLen = 16384

// deniedWords may not appear outside strings and quoted names (contract 0094 §1.2).
var deniedWords = map[string]bool{}

// deniedFuncs are functions with effects outside the read (sleeping, reading files, ending sessions, sequences).
var deniedFuncs = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`INSERT UPDATE DELETE MERGE TRUNCATE CREATE DROP ALTER RENAME GRANT REVOKE COPY CALL
		DO EXEC EXECUTE PREPARE DEALLOCATE LOCK UNLOCK SET RESET VACUUM REINDEX CLUSTER REFRESH LOAD HANDLER INTO OUTFILE
		DUMPFILE LISTEN NOTIFY UNLISTEN SHARE COMMIT ROLLBACK SAVEPOINT KILL SHUTDOWN`) {
		deniedWords[w] = true
	}
	for _, w := range strings.Fields(`PG_SLEEP SLEEP BENCHMARK SET_CONFIG NEXTVAL SETVAL PG_TERMINATE_BACKEND
		PG_CANCEL_BACKEND PG_READ_FILE PG_READ_BINARY_FILE PG_LS_DIR LO_IMPORT LO_EXPORT LOAD_FILE DBLINK DBLINK_EXEC`) {
		deniedFuncs[w] = true
	}
}

// Error is a statement that is not allowed; Reason is the text the validators print.
type Error struct{ Reason string }

func (e *Error) Error() string { return e.Reason }

// Param is one :name in the statement, with its byte span (the colon included).
type Param struct {
	Name       string
	Start, End int
}

// Statement is an allowed statement and its parameters in order of appearance (a name may repeat).
type Statement struct {
	Text   string
	Params []Param
}

// Names lists the distinct parameter names in order of first appearance.
func (s *Statement) Names() []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range s.Params {
		if !seen[p.Name] {
			seen[p.Name] = true
			out = append(out, p.Name)
		}
	}
	return out
}

// Postgres rewrites the parameters as $1, $2 ... (a repeated name reuses its number) and gives the names in number
// order.
func (s *Statement) Postgres() (string, []string) {
	num := map[string]int{}
	var names []string
	var b strings.Builder
	last := 0
	for _, p := range s.Params {
		n, ok := num[p.Name]
		if !ok {
			names = append(names, p.Name)
			n = len(names)
			num[p.Name] = n
		}
		b.WriteString(s.Text[last:p.Start])
		b.WriteString("$" + strconv.Itoa(n))
		last = p.End
	}
	b.WriteString(s.Text[last:])
	return b.String(), names
}

// MySQL rewrites every parameter as ? and gives one name per marker (a repeated name is bound again).
func (s *Statement) MySQL() (string, []string) {
	var names []string
	var b strings.Builder
	last := 0
	for _, p := range s.Params {
		names = append(names, p.Name)
		b.WriteString(s.Text[last:p.Start])
		b.WriteString("?")
		last = p.End
	}
	b.WriteString(s.Text[last:])
	return b.String(), names
}

func isWordStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0x80
}

func isWordChar(c byte) bool { return isWordStart(c) || (c >= '0' && c <= '9') }

// asciiUpper upper-cases ASCII letters only: strings.ToUpper would read "ſelect" (long s) as SELECT, which no
// database does, and the Python twin must agree byte for byte.
func asciiUpper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 32
		}
	}
	return string(b)
}

func fail(format string, args ...any) error { return &Error{Reason: fmt.Sprintf(format, args...)} }

// Check reads a statement and returns it with its parameters, or the first rule it breaks.
func Check(sql string) (*Statement, error) {
	if len(sql) > MaxLen {
		return nil, fail("it is longer than %d bytes", MaxLen)
	}
	st := &Statement{Text: sql}
	first, sawSelect := "", false
	tokens := 0
	start := func(word string) error { // the first token must be the word SELECT or WITH
		tokens++
		if tokens > 1 {
			return nil
		}
		first = asciiUpper(word)
		if first != "SELECT" && first != "WITH" {
			return fail("it must start with SELECT or WITH")
		}
		return nil
	}
	n := len(sql)
	for i := 0; i < n; {
		c := sql[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
			i++
		case c == '\'':
			j := i + 1
			for {
				if j >= n {
					return nil, fail("an unterminated string or quoted name")
				}
				if sql[j] == '\\' {
					return nil, fail("a backslash in a string is read differently by MySQL and Postgres")
				}
				if sql[j] == '\'' {
					if j+1 < n && sql[j+1] == '\'' {
						j += 2
						continue
					}
					break
				}
				j++
			}
			if err := start(""); err != nil {
				return nil, err
			}
			i = j + 1
		case c == '"' || c == '`':
			j := i + 1
			for {
				if j >= n {
					return nil, fail("an unterminated string or quoted name")
				}
				if sql[j] == '\\' { // MySQL reads "..." as a string with backslash escapes
					return nil, fail("a backslash in a string is read differently by MySQL and Postgres")
				}
				if sql[j] == c {
					if j+1 < n && sql[j+1] == c {
						j += 2
						continue
					}
					break
				}
				j++
			}
			if err := start(""); err != nil {
				return nil, err
			}
			i = j + 1
		case c == '-' && i+1 < n && sql[i+1] == '-', c == '/' && i+1 < n && sql[i+1] == '*', c == '#':
			return nil, fail("comments are not allowed")
		case c == ';':
			return nil, fail("a ; ends the statement: one statement only")
		case c == '$':
			return nil, fail("$ is not allowed (dollar quotes, $1 parameters): use :name parameters")
		case c == '?':
			return nil, fail("? is not allowed (a MySQL parameter marker): use :name parameters")
		case c == '{' || c == '}':
			return nil, fail("{ or } is not allowed: the statement is fixed, use :name parameters")
		case c == '\\':
			return nil, fail("a backslash is not allowed")
		case c == ':':
			if i+1 < n && sql[i+1] == ':' { // a Postgres cast
				if err := start(""); err != nil {
					return nil, err
				}
				i += 2
				continue
			}
			if i+1 < n && isWordStart(sql[i+1]) && sql[i+1] < 0x80 {
				j := i + 1
				for j < n && isWordChar(sql[j]) && sql[j] < 0x80 {
					j++
				}
				if err := start(""); err != nil {
					return nil, err
				}
				st.Params = append(st.Params, Param{Name: sql[i+1 : j], Start: i, End: j})
				i = j
				continue
			}
			if err := start(""); err != nil {
				return nil, err
			}
			i++
		case isWordStart(c):
			j := i
			for j < n && isWordChar(sql[j]) {
				j++
			}
			w := sql[i:j]
			if err := start(w); err != nil {
				return nil, err
			}
			u := asciiUpper(w)
			if deniedWords[u] {
				return nil, fail("the word %s is not allowed (writes, locks, INTO and session changes): quote a column with that name", u)
			}
			if deniedFuncs[u] {
				return nil, fail("the function %s is not allowed", u)
			}
			if u == "SELECT" {
				sawSelect = true
			}
			i = j
		case c >= '0' && c <= '9':
			j := i
			for j < n && (isWordChar(sql[j]) || sql[j] == '.') {
				j++
			}
			if err := start(""); err != nil {
				return nil, err
			}
			i = j
		default:
			if err := start(""); err != nil {
				return nil, err
			}
			i++
		}
	}
	if tokens == 0 {
		return nil, fail("it is empty")
	}
	if first == "WITH" && !sawSelect {
		return nil, fail("a WITH must end in a SELECT")
	}
	return st, nil
}
