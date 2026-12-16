package meta

import (
	"sort"
	"strings"
)

// Money-touching connectors (contract 0033 §4). One rule, three callers: Registry.MoneyTouching, the validator's
// money_unflagged warning and the change-set risk table (changeset.AssessWith). rangka_validate.py money_touching
// is the Python twin.

// SensitiveField is a money field (money: true; currency and money typed fields unless money: false) or a stock
// field (stock: true).
func SensitiveField(f map[string]any) bool {
	if b, ok := f["money"].(bool); ok {
		if b {
			return true
		}
	} else if t, _ := f["type"].(string); t == "currency" || t == "money" {
		return true
	}
	return f["stock"] == true
}

// SensitiveModel reports whether the model's field list (raw `fields:`) holds a money or stock field.
func SensitiveModel(fields any) bool {
	for _, f := range AsList(fields) {
		if SensitiveField(AsMap(f)) {
			return true
		}
	}
	return false
}

// moneyPorts are the `provides` port prefixes that make a connector money-touching (contract 0002 §B).
var moneyPorts = []string{"payment.", "bank.", "tax."}

// MoneyDeclared is the part of the rule that needs no flows: `money: true`, or a provided port under payment.,
// bank. or tax.
func MoneyDeclared(c map[string]any) bool {
	if c["money"] == true {
		return true
	}
	ports := make([]string, 0)
	for k := range AsMap(c["provides"]) {
		ports = append(ports, k)
	}
	sort.Strings(ports)
	for _, p := range ports {
		for _, pre := range moneyPorts {
			if strings.HasPrefix(p, pre) {
				return true
			}
		}
	}
	return false
}

// MoneyByFlow is the flow part of the rule: a flow with `on: <connector>.<trigger>` or a `call: <connector>.<action>`
// step that creates or updates a model for which sensitive returns true. An update (or a delete, contract 0117 §2)
// names a variable; it counts when the variable was bound (find, find_all, create, for_each over such a variable, or a
// set: from such a variable) to such a model earlier in the same flow. One of a variable the flow does not bind to a
// model fails closed: it counts (a draft cannot lose the label, contract 0033 §4). So does a run_flow step: the other
// flow's writes are not followed.
// A map: step (contract 0081) writes its mapping's target, which mappingTarget resolves by name ("" when unknown: it
// fails closed like an unbound update); mappingTarget may be nil.
func MoneyByFlow(connector string, flows []map[string]any, sensitive func(model string) bool, mappingTarget func(name string) string) bool {
	prefix := connector + "."
	for _, f := range flows {
		on, _ := f["on"].(string)
		touches := strings.HasPrefix(on, prefix)
		w := &flowMoney{prefix: prefix, vars: map[string]map[string]bool{}, mappingTarget: mappingTarget}
		if head, _, ok := strings.Cut(on, "."); ok && !touches {
			w.bind("doc", head) // a record event: doc is that record (a non-model head is no sensitive model)
		}
		w.walk(AsList(f["steps"]))
		if !touches && !w.calls {
			continue
		}
		if w.unresolved { // fails closed: a write to a record the flow cannot resolve may hit a money or stock model
			return true
		}
		for _, m := range w.written {
			if sensitive(m) {
				return true
			}
		}
	}
	return false
}

type flowMoney struct {
	prefix  string
	calls   bool
	vars    map[string]map[string]bool
	written []string
	// unresolved: an update: whose variable the flow never bound to a model, or a map: of an unknown mapping
	unresolved    bool
	mappingTarget func(name string) string
}

func (w *flowMoney) bind(v, model string) {
	if v == "" || model == "" {
		return
	}
	if w.vars[v] == nil {
		w.vars[v] = map[string]bool{}
	}
	w.vars[v][model] = true
}

func (w *flowMoney) walk(steps []any) {
	for _, s := range steps {
		st := AsMap(s)
		as, _ := st["as"].(string)
		if call, _ := st["call"].(string); strings.HasPrefix(call, w.prefix) {
			w.calls = true
		}
		for _, k := range []string{"find", "find_all"} {
			if m, _ := st[k].(string); m != "" {
				w.bind(as, m)
			}
		}
		// for_each over a bare variable bound to models: as: holds records of those models. Any other list
		// expression leaves as: unbound, so an update of it fails closed.
		if src, _ := st["for_each"].(string); bareIdent(src) {
			for m := range w.vars[src] {
				w.bind(as, m)
			}
		}
		if m, _ := st["create"].(string); m != "" {
			w.written = append(w.written, m)
			w.bind(as, m)
		}
		if name, _ := st["map"].(string); name != "" {
			target := ""
			if w.mappingTarget != nil {
				target = w.mappingTarget(name)
			}
			if target == "" {
				w.unresolved = true
			} else {
				w.written = append(w.written, target)
				w.bind(as, target)
			}
		}
		// a delete (contract 0117 §2) writes the record its variable holds, as an update does
		for _, k := range []string{"update", "delete"} {
			v, _ := st[k].(string)
			if v == "" {
				continue
			}
			if len(w.vars[v]) == 0 {
				w.unresolved = true
			}
			ms := make([]string, 0, len(w.vars[v]))
			for m := range w.vars[v] {
				ms = append(ms, m)
			}
			sort.Strings(ms)
			w.written = append(w.written, ms...)
		}
		// set: {v: w} with a bare variable w: v holds what w holds (contract 0117 §3)
		if set, ok := st["set"].(map[string]any); ok && st["create"] == nil && st["update"] == nil {
			for _, v := range sortedKeys(set) {
				if src, _ := set[v].(string); bareIdent(src) {
					for m := range w.vars[src] {
						w.bind(v, m)
					}
				}
			}
		}
		// run_flow (contract 0117 §4): the other flow's writes are not followed here, so it fails closed
		if rf, _ := st["run_flow"].(string); rf != "" {
			w.unresolved = true
		}
		// an exchange rate (contract 0159 §4) changes the base amount of every foreign document saved after it
		if st["fx_rate"] != nil {
			w.unresolved = true
		}
		for _, k := range []string{"then", "else", "do", "on_fail"} {
			w.walk(AsList(st[k]))
		}
	}
}

// bareIdent reports a plain variable name (letters, digits, underscore; not starting with a digit).
func bareIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || i > 0 && r >= '0' && r <= '9' {
			continue
		}
		return false
	}
	return true
}

// MoneyTouchingOf is the whole rule over plain maps: connector name, its file, the flows (raw files) and a
// sensitive-model lookup.
func MoneyTouchingOf(name string, c map[string]any, flows []map[string]any, sensitive func(model string) bool, mappingTarget func(string) string) bool {
	return MoneyDeclared(c) || MoneyByFlow(name, flows, sensitive, mappingTarget)
}

// MappingTarget is the target model of a loaded mapping by name ("" when there is none).
func (r *Registry) MappingTarget(name string) string {
	if m := r.Mappings[name]; m != nil {
		return m.Target
	}
	return ""
}

// MoneyTouching reports whether a loaded connector is money-touching (contract 0033 §4).
func (r *Registry) MoneyTouching(connector string) bool {
	d := r.Connectors[connector]
	if d == nil {
		return false
	}
	return MoneyTouchingOf(connector, AsMap(d.Data), r.flowRaws(), r.sensitiveModel, r.MappingTarget)
}

func (r *Registry) flowRaws() []map[string]any {
	names := make([]string, 0, len(r.Flows))
	for n := range r.Flows {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]map[string]any, 0, len(names))
	for _, n := range names {
		out = append(out, r.Flows[n].Raw)
	}
	return out
}

func (r *Registry) sensitiveModel(name string) bool {
	m := r.Models[name]
	return m != nil && SensitiveModel(m.Raw["fields"])
}

// WriteActions are the names of a connector's actions whose request method is not GET, in file order (contract 0033 §4).
// A mail action is a write when it sends (mail: send) and a read when it fetches (contract 0068 §1); a db: action is a
// read and an mqtt: publish a write (contract 0094).
func WriteActions(c map[string]any) []string {
	out := []string{}
	for _, a := range AsList(c["actions"]) {
		am := AsMap(a)
		if op, ok := am["mail"].(string); ok {
			if n, _ := am["name"].(string); n != "" && op != "fetch" {
				out = append(out, n)
			}
			continue
		}
		if op, ok := am["sftp"].(string); ok { // contract 0093 §6: get and list read
			if n, _ := am["name"].(string); n != "" && op != "get" && op != "list" {
				out = append(out, n)
			}
			continue
		}
		if g := AsMap(AsMap(am["request"])["graphql"]); g != nil { // contract 0093 §4: a document without a mutation reads
			q, _ := g["query"].(string)
			if GraphQLReadOnly(q) {
				continue
			}
		}
		if _, ok := am["db"].(map[string]any); ok { // a database read (contract 0094 §1.7)
			continue
		}
		if _, ok := am["mqtt"].(map[string]any); ok { // an MQTT publish (contract 0094 §2.2)
			if n, _ := am["name"].(string); n != "" {
				out = append(out, n)
			}
			continue
		}
		if m, _ := AsMap(am["request"])["method"].(string); strings.ToUpper(m) != "GET" {
			if n, _ := am["name"].(string); n != "" {
				out = append(out, n)
			}
		}
	}
	return out
}

// GraphQLOperations lists the kinds of the top-level definitions of a GraphQL document: "query" (a named query or a
// bare selection set), "mutation", "subscription", "fragment", and "unknown" for anything the scanner cannot read with
// certainty (another definition, an unterminated string, unbalanced brackets, an empty document). Comments end at LF
// or CR (GraphQL LineTerminator), strings are skipped. It fails closed: a caller treats a document as a read only when
// GraphQLReadOnly says so (contract 0093 §4). The scanner is the same as graphql_operations in rangka_validate.py.
func GraphQLOperations(doc string) map[string]bool {
	out := map[string]bool{}
	depth := 0
	start := true // at depth 0, before a definition: the next token must begin one
	isWord := func(c byte) bool {
		return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
	}
	for i := 0; i < len(doc); {
		c := doc[i]
		switch {
		case c == '#':
			for i < len(doc) && doc[i] != '\n' && doc[i] != '\r' {
				i++
			}
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ',':
			i++
		case strings.HasPrefix(doc[i:], `"""`):
			j := i + 3
			for j < len(doc) && !strings.HasPrefix(doc[j:], `"""`) {
				if strings.HasPrefix(doc[j:], `\"""`) {
					j += 4
					continue
				}
				j++
			}
			if j >= len(doc) {
				out["unknown"] = true
				return out
			}
			if depth == 0 {
				out["unknown"] = true // a description belongs to type definitions, not operations
			}
			i = j + 3
		case c == '"':
			i++
			for i < len(doc) && doc[i] != '"' {
				if doc[i] == '\n' || doc[i] == '\r' {
					break
				}
				if doc[i] == '\\' {
					i++
				}
				i++
			}
			if i >= len(doc) || doc[i] != '"' {
				out["unknown"] = true
				return out
			}
			if depth == 0 {
				out["unknown"] = true
			}
			i++
		case c == '{' || c == '(' || c == '[':
			if depth == 0 && start {
				if c == '{' {
					out["query"] = true
				} else {
					out["unknown"] = true
				}
			}
			start = false
			depth++
			i++
		case c == '}' || c == ')' || c == ']':
			depth--
			if depth < 0 {
				out["unknown"] = true
				return out
			}
			if depth == 0 && c == '}' {
				start = true
			}
			i++
		case isWord(c):
			j := i
			for j < len(doc) && isWord(doc[j]) {
				j++
			}
			if depth == 0 && start {
				switch w := doc[i:j]; w {
				case "query", "mutation", "subscription", "fragment":
					out[w] = true
				default:
					out["unknown"] = true
				}
				start = false
			}
			i = j
		default:
			if depth == 0 && start {
				out["unknown"] = true
			}
			i++
		}
	}
	if depth != 0 || len(out) == 0 {
		out["unknown"] = true
	}
	return out
}

// GraphQLReadOnly is true only when every operation of the document is clearly a query (fragments may sit beside
// them); a mutation, a subscription or anything unreadable counts as a write (contract 0093 §4).
func GraphQLReadOnly(doc string) bool {
	ops := GraphQLOperations(doc)
	return ops["query"] && !ops["mutation"] && !ops["subscription"] && !ops["unknown"]
}
