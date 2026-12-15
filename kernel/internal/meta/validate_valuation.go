package meta

import (
	"fmt"
	"sort"
)

// valuation checks a model's valuation: block (contract 0141 §1); ports check_valuation, in the same order.
func (v *validator) valuation(p string, m *Model, fields map[string]map[string]any, visible map[string]vis) {
	val := asMap(m.Raw["valuation"])
	mv, okM := val["move"].(string)
	vv, okV := val["value"].(string)
	if val == nil || !okM || !okV {
		v.rep.add("error", p, "valuation", "valuation_shape", "valuation: needs move: (a field name) and value: (a field name)")
		return
	}
	if boolean(m.Raw, "is_child") {
		v.rep.add("error", p, "valuation", "valuation_child", "a child model cannot value stock moves: declare valuation: on a model of its own (contract 0141)")
	}
	if f, ok := fields[mv]; !ok {
		v.rep.add("error", p, "valuation/move", "unknown_field", fmt.Sprintf(`"%s" is not a field`, mv))
	} else if str(f, "type") != "link" || str(f, "to") != "stock_move" || !boolean(f, "unique") {
		v.rep.add("error", p, "valuation/move", "valuation_move", fmt.Sprintf(`"%s" must be a unique link to stock_move: one record values one move (contract 0141)`, mv))
	}
	if f, ok := fields[vv]; !ok {
		v.rep.add("error", p, "valuation/value", "unknown_field", fmt.Sprintf(`"%s" is not a field`, vv))
	} else if t := str(f, "type"); t != "currency" && t != "money" {
		v.rep.add("error", p, "valuation/value", "valuation_value", fmt.Sprintf(`"%s" must be a currency field, signed as stock_move.value (contract 0141)`, vv))
	}
	names := make([]string, 0, len(visible))
	for n := range visible {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if n >= m.Name {
			break
		}
		if o := visible[n].m; !boolean(o.Raw, "is_child") && str(asMap(o.Raw["valuation"]), "move") != "" && str(asMap(o.Raw["valuation"]), "value") != "" {
			v.rep.add("error", p, "valuation", "valuation_twice", fmt.Sprintf("only one model may value stock moves: %s already declares valuation: (contract 0141)", n))
			break
		}
	}
}
