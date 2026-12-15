package engine

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Declared stock moves (contract 0021): a submittable model with on_submit stock.post_moves and a stock: block
// moves stock by its declaration instead of a Go case. The six built-in documents keep their Go rules.

// LegacyStockModels are the documents stock.post_moves has a Go rule for.
var LegacyStockModels = map[string]bool{"goods_receipt": true, "stock_transfer": true, "stock_count": true,
	"stock_adjustment": true, "stock_transfer_receipt": true, "outlet_sales": true}

// DeclarableLegacy are the Go-rule documents that may declare stock: instead (contract 0070 §7, equivalence proven
// in 0021 decision 6); their Go rule stays the fallback for an app that does not. The other four are state
// machines and may not declare stock:.
var DeclarableLegacy = map[string]bool{"goods_receipt": true, "stock_adjustment": true}

// declaredSpec is the stock: block stock.post_moves follows for m, nil when m posts through a Go rule or not at all.
func declaredSpec(m *meta.Model) *stockSpec {
	sp := stockSpecOf(m)
	if sp == nil || (LegacyStockModels[m.Name] && !DeclarableLegacy[m.Name]) {
		return nil
	}
	return sp
}

type stockRule struct {
	lines, outlet, item, qty, cond, reason, cogs string
	in, explode, lineOutlet                      bool
	cost, costField                              string // average | unit | amount | source | consumed
	// contract 0070: lot fields of the line (no, expiry, made on in; pick on out), the serial field, the expired mode
	lotNo, lotExpiry, lotMade, lotPick, serials, expired string
	hasLot                                               bool
}

type stockSpec struct {
	date, cogsTotal string
	refuseNegative  bool
	rules           []stockRule
}

// stockSpecOf reads a model's stock: block (nil when it has none).
func stockSpecOf(m *meta.Model) *stockSpec {
	raw := meta.AsMap(m.Raw["stock"])
	if raw == nil {
		return nil
	}
	sp := &stockSpec{date: str(raw["date"]), cogsTotal: str(raw["cogs_total"]), refuseNegative: str(raw["negative"]) == "refuse"}
	if sp.date == "" {
		for _, f := range m.Fields {
			if f.Type == "date" && (f.Required || sp.date == "") {
				if sp.date == "" || f.Required {
					sp.date = f.Name
				}
				if f.Required {
					break
				}
			}
		}
	}
	for _, rv := range meta.AsList(raw["moves"]) {
		r := meta.AsMap(rv)
		ru := stockRule{lines: str(r["lines"]), item: str(r["item"]), qty: str(r["qty"]), cond: str(r["if"]), reason: str(r["reason"]),
			cogs: str(r["cogs"]), explode: str(r["explode"]) == "recipe", cost: "average"}
		if ru.item == "" {
			ru.item = "item"
		}
		if lot := meta.AsMap(r["lot"]); lot != nil {
			ru.hasLot = true
			ru.lotNo, ru.lotExpiry, ru.lotMade, ru.lotPick = str(lot["no"]), str(lot["expiry"]), str(lot["made"]), str(lot["pick"])
		}
		ru.serials, ru.expired = str(r["serials"]), str(r["expired"])
		if ru.expired == "" {
			ru.expired = expiredSkip
		}
		ru.outlet, ru.in = str(r["out"]), false
		if v := str(r["in"]); v != "" {
			ru.outlet, ru.in = v, true
		}
		if f, ok := strings.CutPrefix(ru.outlet, "line."); ok {
			ru.outlet, ru.lineOutlet = f, true
		}
		switch c := r["cost"].(type) {
		case string:
			ru.cost = c
		case map[string]any:
			for _, k := range []string{"unit", "amount", "source"} {
				if v := str(c[k]); v != "" {
					ru.cost, ru.costField = k, v
				}
			}
			if c["consumed"] == true {
				ru.cost, ru.costField = "consumed", str(c["split"])
			}
		}
		sp.rules = append(sp.rules, ru)
	}
	return sp
}

// declaredLine is one row of a rule that moves stock.
type declaredLine struct {
	rule   int
	row    map[string]any
	outlet string
	item   string
	qty    float64
	uses   []materialUse // explode: recipe (out: consumed, in: brought back)
}

// postDeclaredMoves is stock.post_moves for a model with a stock: block: every rule's rows are evaluated and
// their (outlet, item) balances locked in sorted order; then all out rules post (at the outlet average), then
// all in rules (at their cost), so a consumed cost sees what the document took out; line cogs and cogs_total are
// written with one SetSubmitted.
func postDeclaredMoves(h *HookCtx, sp *stockSpec) (map[string]any, error) {
	rec := h.Record
	date := dateOnly(rec[sp.date])
	if f := h.Model.Field(sp.date); f != nil && f.Type == "datetime" {
		date = localDate(h.op.e, rec[sp.date])
	}
	if date == "" {
		date = h.op.e.todayIn(h.op.ctx)
	}
	s := newStockPost(h, date)
	sc := h.op.scope(h.Model, rec)
	var lines []declaredLine
	var keys [][2]string
	recipes := map[string][]materialUse{}
	for i, ru := range sp.rules {
		lm := h.op.e.Reg().Models[h.Model.Field(ru.lines).Of]
		for _, row := range rows(rec[ru.lines]) {
			q := qtyOf(row[ru.qty])
			if ru.qty == "" {
				if has(lm, "stock_qty") {
					q = qtyOf(row["stock_qty"])
				} else {
					q = qtyOf(row["qty"])
				}
			}
			if q <= qtyEps {
				continue
			}
			if ru.cond != "" {
				sc.extra = map[string]any{"doc": map[string]any(rec), "line": row}
				v, err := sc.eval(ru.cond)
				if err != nil {
					return nil, &StatusError{Status: 422, Code: "stock_if", Msg: fmt.Sprintf("stock.moves[%d].if of %s: %v", i, h.Model.Name, err)}
				}
				b, ok := v.(bool)
				if !ok {
					return nil, &StatusError{Status: 422, Code: "stock_if", Msg: fmt.Sprintf("stock.moves[%d].if of %s must be true or false, got %v", i, h.Model.Name, v)}
				}
				if !b {
					continue
				}
			}
			dl := declaredLine{rule: i, row: row, item: str(row[ru.item]), qty: q, outlet: str(rec[ru.outlet])}
			if ru.lineOutlet {
				dl.outlet = str(row[ru.outlet])
			}
			if dl.item == "" {
				return nil, refuse("stock_item_missing", fmt.Sprintf("Baris %v %s belum diisi barangnya", row["idx"], ru.lines))
			}
			if dl.outlet == "" {
				return nil, refuse("stock_outlet_missing", fmt.Sprintf("Outlet %s untuk baris %v %s belum diisi", ru.outlet, row["idx"], ru.lines))
			}
			if ru.explode {
				uses, ok := recipes[dl.item]
				if !ok {
					var err error
					if uses, err = s.consumption(dl.item); err != nil {
						return nil, err
					}
					recipes[dl.item] = uses
				}
				dl.uses = uses
				for _, u := range uses {
					if roundQty(q*u.per) > qtyEps {
						keys = append(keys, [2]string{dl.outlet, u.material})
					}
				}
			} else {
				keys = append(keys, [2]string{dl.outlet, dl.item})
				s.wantLotLock(dl.item, ru.lotIn(row).no)
				s.wantSerialLocks(dl.item, ru.serialSpec(row).list)
			}
			lines = append(lines, dl)
		}
	}
	sc.extra = nil
	if err := s.lockAll(keys); err != nil {
		return nil, err
	}
	cogs := map[string]int64{}
	hasCogs := map[string]bool{}
	var consumed, total int64
	// out returns the value taken (the kernel's, what a consumed rule shares) and the document's cost of it (contract
	// 0141: a move's valuation record when it has one), which goes to the line's cogs and cogs_total.
	out := func(dl declaredLine, outlet, item string, q float64, reason string, lo lotOut, ss serialSpec) (int64, int64, error) {
		v, _, mvs, err := s.outLine(outlet, item, q, reason, lo, ss)
		if err != nil {
			return 0, 0, err
		}
		// a device write is never refused for stock: move records negative_stock instead (contract 0058)
		if mv := mvs[len(mvs)-1]; sp.refuseNegative && mv["negative"] == true && deviceWriteOf(h.op.ctx) == nil {
			return 0, 0, refuse("negative_stock", fmt.Sprintf("Stok %s di %s tidak cukup: sisa %s", item, outlet, formatQty(qtyOf(mv["balance_qty"]))))
		}
		c, err := s.docCost(v, mvs)
		return v, c, err
	}
	for _, dl := range lines {
		ru := sp.rules[dl.rule]
		if ru.in {
			continue
		}
		var v, c int64
		if ru.explode {
			for _, u := range dl.uses {
				q := roundQty(dl.qty * u.per)
				if q <= qtyEps {
					continue
				}
				x, xc, err := out(dl, dl.outlet, u.material, q, ru.reason, lotOut{expired: ru.expired}, serialSpec{})
				if err != nil {
					return nil, err
				}
				v += x
				c += xc
			}
		} else {
			x, xc, err := out(dl, dl.outlet, dl.item, dl.qty, ru.reason, ru.lotOut(dl.row), ru.serialSpec(dl.row))
			if err != nil {
				return nil, err
			}
			v, c = x, xc
		}
		consumed += v
		if ru.cogs != "" {
			k := ru.lines + "|" + ru.cogs + "|" + str(dl.row["name"])
			cogs[k] += c
			hasCogs[k] = true
			total += c
		}
	}
	// consumed: the out value split once over the lines of every consumed rule (outputs and by-products share one
	// pool), by qty or a share field, the last of those lines taking the remainder so the values add up to the
	// rupiah. A document that took value out for a consumed rule with no line to put it on is refused.
	shares := map[int]int64{}
	var pool []int
	var weight float64
	hasConsumed := false
	for j, dl := range lines {
		if ru := sp.rules[dl.rule]; ru.in && ru.cost == "consumed" {
			pool = append(pool, j)
			weight += splitWeight(dl, ru)
		}
	}
	for _, ru := range sp.rules {
		hasConsumed = hasConsumed || (ru.in && ru.cost == "consumed")
	}
	if hasConsumed && len(pool) == 0 && consumed != 0 {
		return nil, refuse("consumed_nowhere", "Bahan senilai "+rupiah(consumed)+" keluar, tetapi tidak ada baris hasil untuk menampung nilainya")
	}
	rest := consumed
	for k, j := range pool {
		v := rest
		if k < len(pool)-1 {
			v = 0
			if weight > 0 {
				v = mulRound(splitWeight(lines[j], sp.rules[lines[j].rule])/weight, consumed)
			}
		}
		shares[j] = v
		rest -= v
	}
	for j, dl := range lines {
		ru := sp.rules[dl.rule]
		if !ru.in {
			continue
		}
		var err error
		if ru.explode { // contract 0022: the materials of the returned item come back, each at its own cost
			for _, u := range dl.uses {
				q := roundQty(dl.qty * u.per)
				if q <= qtyEps {
					continue
				}
				if err = inAtCost(h, s, ru, dl.outlet, u.material, q); err != nil {
					return nil, err
				}
			}
			continue
		}
		li, ss := ru.lotIn(dl.row), ru.serialSpec(dl.row)
		if ru.cost == "source" && strings.TrimSpace(li.no) == "" {
			// a return with no lot number goes back into the lot its source took, when it took exactly one
			if li.no, err = sourceLot(h, ru.costField, dl.item); err != nil {
				return nil, err
			}
			li.declared = false
		}
		switch ru.cost {
		case "unit":
			_, err = s.inLine(dl.outlet, dl.item, dl.qty, moneyIn(dl.row[ru.costField]), nil, ru.reason, li, ss)
		case "amount":
			v := moneyIn(dl.row[ru.costField])
			unit := moneyIn(dl.row["unit_cost"])
			if _, ok := dl.row["unit_cost"]; !ok {
				unit = divRound(v, dl.qty)
			}
			_, err = s.inLine(dl.outlet, dl.item, dl.qty, unit, &v, ru.reason, li, ss)
		case "consumed":
			v := shares[j]
			_, err = s.inLine(dl.outlet, dl.item, dl.qty, divRound(v, dl.qty), &v, ru.reason, li, ss)
		default: // source, average
			err = inAtCostLot(h, s, ru, dl.outlet, dl.item, dl.qty, li, ss)
		}
		if err != nil {
			return nil, err
		}
	}
	fields := map[string]any{}
	for _, ru := range sp.rules {
		if ru.cogs == "" {
			continue
		}
		tbl, _ := fields[ru.lines].(map[string]map[string]any)
		if tbl == nil {
			tbl = map[string]map[string]any{}
			fields[ru.lines] = tbl
		}
		for _, row := range rows(rec[ru.lines]) {
			k := ru.lines + "|" + ru.cogs + "|" + str(row["name"])
			if hasCogs[k] {
				if tbl[str(row["name"])] == nil {
					tbl[str(row["name"])] = map[string]any{}
				}
				tbl[str(row["name"])][ru.cogs] = moneyOut(cogs[k])
			}
		}
	}
	if sp.cogsTotal != "" {
		fields[sp.cogsTotal] = moneyOut(total)
	}
	if len(fields) > 0 {
		if _, err := h.SetSubmitted(h.Model.Name, s.voucher, fields); err != nil {
			return nil, err
		}
	}
	msg := "Stok diperbarui dari " + str(rec["name"])
	if sp.cogsTotal != "" {
		msg += "; HPP " + rupiah(total)
	}
	return map[string]any{"message": msg}, nil
}

// inAtCost posts q of item into outlet at the source document's unit cost for item (cost source; the outlet
// average when the source took none) or at the outlet average.
func inAtCost(h *HookCtx, s *stockPost, ru stockRule, outlet, item string, q float64) error {
	return inAtCostLot(h, s, ru, outlet, item, q, lotIn{}, serialSpec{})
}

// inAtCostLot is inAtCost into the line's lot, with its serials.
func inAtCostLot(h *HookCtx, s *stockPost, ru stockRule, outlet, item string, q float64, li lotIn, ss serialSpec) error {
	var unit int64
	ok := false
	var err error
	if ru.cost == "source" {
		if unit, ok, err = sourceUnitCost(h, ru.costField, item); err != nil {
			return err
		}
	}
	if !ok {
		if unit, err = s.averageIn(outlet, item); err != nil {
			return err
		}
	}
	_, err = s.inLine(outlet, item, q, unit, nil, ru.reason, li, ss)
	return err
}

// lotIn is the lot of an incoming row under the rule's lot: {no, expiry, made}.
func (ru stockRule) lotIn(row map[string]any) lotIn {
	if !ru.hasLot || ru.lotNo == "" {
		return lotIn{}
	}
	li := lotIn{no: str(row[ru.lotNo]), declared: true}
	if ru.lotExpiry != "" {
		li.expiry = dateOnly(row[ru.lotExpiry])
	}
	if ru.lotMade != "" {
		li.made = dateOnly(row[ru.lotMade])
	}
	return li
}

// lotOut is how an outgoing row picks lots under the rule's lot: {pick} and expired.
func (ru stockRule) lotOut(row map[string]any) lotOut {
	lo := lotOut{expired: ru.expired}
	if ru.hasLot && ru.lotPick != "" {
		lo.pick = str(row[ru.lotPick])
	}
	return lo
}

func (ru stockRule) serialSpec(row map[string]any) serialSpec {
	if ru.serials == "" {
		return serialSpec{}
	}
	return serialSpec{list: parseSerials(row[ru.serials]), declared: true}
}

// sourceLot is the lot number the document linked by field took item out of, when its moves of item took exactly
// one real lot and nothing from the no-lot bucket; "" otherwise (the return goes to the bucket).
func sourceLot(h *HookCtx, field, item string) (string, error) {
	f := h.Model.Field(field)
	name := str(h.Record[field])
	if f == nil || name == "" || !has(h.op.e.Reg().Model("stock_move"), "lot") || h.op.e.Reg().Model("stock_lot") == nil {
		return "", nil
	}
	moves, err := h.Find("stock_move", map[string]any{"voucher_type": f.To, "voucher": name, "item": item})
	if err != nil {
		return "", err
	}
	lot := ""
	for _, mv := range moves {
		if str(mv["reason"]) == "reversal" {
			continue
		}
		l := str(mv["lot"])
		if l == "" || (lot != "" && l != lot) {
			return "", nil
		}
		lot = l
	}
	if lot == "" {
		return "", nil
	}
	r, err := h.op.load(h.op.e.Reg().Model("stock_lot"), lot)
	if err != nil {
		return "", err
	}
	return str(r["lot_no"]), nil
}

func splitWeight(dl declaredLine, ru stockRule) float64 {
	if ru.costField == "" || ru.costField == "qty" {
		return dl.qty
	}
	return qtyOf(dl.row[ru.costField])
}

// averageIn is the unit cost of an incoming move valued at the receiving outlet's average (the item's
// standard_cost when the outlet has none yet), as a stock count values found stock.
func (s *stockPost) averageIn(outlet, item string) (int64, error) {
	bal, err := s.balance(outlet, item)
	if err != nil {
		return 0, err
	}
	if c := moneyIn(bal["avg_cost"]); c != 0 {
		return c, nil
	}
	it, err := s.item(item)
	if err != nil {
		return 0, err
	}
	return moneyIn(it["standard_cost"]), nil
}

// sourceUnitCost is the unit cost at which the document linked by field took item out: round(Σ|value| / Σ|qty|) of
// its moves for item (reversals excluded), else, when it consumed item through a recipe, the cogs per unit of its
// lines of item. ok is false when it took none. A linked document that is not submitted (a draft, or cancelled:
// its stock went back) is refused, so a return cannot bring in stock that never left.
func sourceUnitCost(h *HookCtx, field, item string) (int64, bool, error) {
	f := h.Model.Field(field)
	name := str(h.Record[field])
	if f == nil || name == "" {
		return 0, false, nil
	}
	sm := h.op.e.Reg().Model(f.To)
	if sm == nil {
		return 0, false, nil
	}
	src, err := h.op.load(sm, name)
	if err != nil {
		return 0, false, err
	}
	if sm.IsSubmittable && toInt(src["docstatus"]) != 1 {
		return 0, false, refuse("source_not_submitted", "Dokumen sumber "+name+" belum diajukan atau sudah dibatalkan; retur tidak bisa memakai biayanya")
	}
	moves, err := h.Find("stock_move", map[string]any{"voucher_type": f.To, "voucher": name})
	if err != nil {
		return 0, false, err
	}
	var v int64
	var q float64
	moved := false
	for _, mv := range moves {
		if str(mv["reason"]) == "reversal" {
			continue
		}
		moved = true
		if str(mv["item"]) != item {
			continue
		}
		v += abs64(moneyIn(mv["value"]))
		q += math.Abs(qtyOf(mv["qty"]))
	}
	if q > qtyEps {
		return divRound(v, q), true, nil
	}
	if !moved {
		return 0, false, nil // the source moved no stock (an invoice made from a delivery note): the average
	}
	// exploded through a recipe: the source's moves are of the materials; its line cogs are per item sold
	type cogsRule struct{ lines, item, qty, cogs string }
	var rules []cogsRule
	if sp := declaredSpec(sm); sp != nil {
		for _, ru := range sp.rules {
			if !ru.in && ru.cogs != "" {
				rules = append(rules, cogsRule{ru.lines, ru.item, ru.qty, ru.cogs})
			}
		}
	} else if sm.Name == "outlet_sales" {
		rules = []cogsRule{{"lines", "item", "", "cogs"}}
	}
	for _, ru := range rules {
		lm := h.op.e.Reg().Models[sm.Field(ru.lines).Of]
		for _, row := range rows(src[ru.lines]) {
			if str(row[ru.item]) != item {
				continue
			}
			rq := qtyOf(row[ru.qty])
			if ru.qty == "" {
				rq = qtyOf(row["qty"])
				if has(lm, "stock_qty") {
					rq = qtyOf(row["stock_qty"])
				}
			}
			if rq <= qtyEps { // a refund line (qty < 0) took nothing out and has no cogs
				continue
			}
			v += moneyIn(row[ru.cogs])
			q += rq
		}
	}
	if q > qtyEps {
		return divRound(v, q), true, nil
	}
	return 0, false, nil
}

func abs64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}

// localDate is a datetime value's date in the organisation time zone (the store keeps datetimes in UTC).
func localDate(e *Engine, v any) string {
	switch d := v.(type) {
	case time.Time:
		return d.In(e.Location()).Format("2006-01-02")
	case string:
		if t, err := time.Parse(time.RFC3339, d); err == nil {
			return t.In(e.Location()).Format("2006-01-02")
		}
	}
	return dateOnly(v)
}

func formatQty(q float64) string {
	s := fmt.Sprintf("%.6f", q)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	return strings.Replace(s, ".", ",", 1)
}
