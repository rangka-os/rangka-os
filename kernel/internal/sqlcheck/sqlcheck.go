// Package sqlcheck reads the one statement a database connector action may send (contract 0094 §1.1, §1.2): a single
// SELECT (or WITH ... SELECT) with no comment, no second statement, no write, lock, INTO or session change, and with
// its values as :name parameters that are bound, never joined into the text. The validator and the kernel use the same
// reader; tools/rangka_validate.py has its twin (check_db_query), which must give the same first error.
package sqlcheck

import (
	"fmt"
	"regexp"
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
	for _, w := range strings.Fields(`SLEEP BENCHMARK SET_CONFIG NEXTVAL SETVAL LOAD_FILE TS_STAT GET_LOCK RELEASE_LOCK
		RELEASE_ALL_LOCKS MASTER_POS_WAIT SOURCE_POS_WAIT WAIT_FOR_EXECUTED_GTID_SET WAIT_UNTIL_SQL_THREAD_AFTER_GTIDS
		SYS_EXEC SYS_EVAL`) {
		deniedFuncs[w] = true
	}
}

// deniedPrefixes name families of functions that are refused whole: the Postgres administration functions (pg_*:
// sleeping, advisory locks that outlive the transaction, WAL messages, files), dblink (a second session that is not
// read-only), large objects, the *_to_xml functions that run SQL from a string, and transaction ids.
var deniedPrefixes = []string{"PG_", "DBLINK", "LO_", "QUERY_TO_XML", "CURSOR_TO_XML", "TABLE_TO_XML", "SCHEMA_TO_XML",
	"DATABASE_TO_XML", "TXID_"}

// deniedFunc reports whether a function called by this (upper-case) name is refused.
func deniedFunc(u string) bool {
	if deniedFuncs[u] {
		return true
	}
	for _, p := range deniedPrefixes {
		if strings.HasPrefix(u, p) {
			return true
		}
	}
	return false
}

// numberOK accepts the number forms of both dialects; anything else glued to a number (1INTO) is refused.
var numberOK = regexp.MustCompile(`^(0[xX][0-9a-fA-F_]+|0[bB][01_]+|0[oO][0-7_]+|[0-9][0-9_]*(\.[0-9_]*)?([eE][0-9_]*)?)$`)

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}

// callFollows reports whether the next token after position j is an opening parenthesis (a call).
func callFollows(sql string, j int) bool {
	for j < len(sql) && isSpace(sql[j]) {
		j++
	}
	return j < len(sql) && sql[j] == '('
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
	first, sawSelect, prevWord := "", false, ""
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
		case isSpace(c):
			i++
			continue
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
			if callFollows(sql, j+1) {
				return nil, fail("a quoted name before ( calls a function: write the function's name unquoted")
			}
			prevWord = ""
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
				if i > 0 && (isWordChar(sql[i-1]) || sql[i-1] == '"' || sql[i-1] == '`' || sql[i-1] == '\'') {
					return nil, fail("a :name parameter must not touch the word before it (b:c): put a space before it")
				}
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
			if callFollows(sql, j) && deniedFunc(u) {
				return nil, fail("the function %s is not allowed", u)
			}
			if prevWord == "NEXT" && u == "VALUE" {
				return nil, fail("NEXT VALUE FOR (a sequence) is not allowed")
			}
			if u == "SELECT" {
				sawSelect = true
			}
			prevWord = u
			i = j
			continue
		case c >= '0' && c <= '9':
			j := i
			for j < n && (isWordChar(sql[j]) || sql[j] == '.') {
				j++
			}
			if err := start(""); err != nil {
				return nil, err
			}
			if !numberOK.MatchString(sql[i:j]) {
				return nil, fail("a number glued to a word (1INTO): put a space between them")
			}
			i = j
		default:
			if err := start(""); err != nil {
				return nil, err
			}
			i++
		}
		prevWord = ""
	}
	if tokens == 0 {
		return nil, fail("it is empty")
	}
	if first == "WITH" && !sawSelect {
		return nil, fail("a WITH must end in a SELECT")
	}
	return st, nil
}
