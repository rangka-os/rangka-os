package engine

import "testing"

// valuationFiles is a model declaring valuation: (contract 0141) and the stock_move.created flow that writes its
// records: an outgoing delivery or sale is valued 30.000 below the kernel's value, every other move gets no record.
var valuationFiles = map[string]string{
	"declared/models/biaya_mutasi.rk": `name: biaya_mutasi
naming: BM-{#####}
valuation: {move: move, value: doc_value}
fields:
  - {name: move, type: link, to: stock_move, required: true, unique: true}
  - {name: doc_value, type: currency}
`,
	"declared/flows/biaya_mutasi_move.rk": `name: biaya_mutasi_move
on: stock_move.created
steps:
  - create: biaya_mutasi
    if: "event.qty < 0.0 && event.reason in ['delivery', 'sale']"
    set: {move: event.name, doc_value: "event.value + 30000"}
`,
}

// TestDocumentCostFromValuation: with a valuation model, a delivery note's line cogs and cogs_total and an outlet
// sales' (the Go rule) take each move's valuation record; the moves, balances and averages keep the kernel's
// moving average, a move without a record counts at its own value, and a cancel reverses the moves as before.
func TestDocumentCostFromValuation(t *testing.T) {
	p := setupDeclared(t, valuationFiles)
	m := p.masters()
	p.receipt(m, m.outA, 100, 12000)
	p.receipt(m, m.outA, 100, 14000) // average 13.000
	dn := p.doc("delivery_note", map[string]any{"outlet": m.outA, "delivery_date": "2026-10-10", "items": []any{
		map[string]any{"item": m.beras, "qty": 10}, map[string]any{"item": m.beras, "qty": 5}}})
	d := p.get("delivery_note", dn)
	lines := rows(d["items"])
	if rp(lines[0]["cogs"]) != 100000 || rp(lines[1]["cogs"]) != 35000 || rp(d["cogs_total"]) != 135000 {
		t.Fatalf("delivery cogs = %v, %v / %v, want 100000, 35000 / 135000", lines[0]["cogs"], lines[1]["cogs"], d["cogs_total"])
	}
	mv := p.moves(dn)
	if len(mv) != 2 || rp(mv[0]["value"])+rp(mv[1]["value"]) != -195000 {
		t.Fatalf("delivery moves = %v, want the kernel's -130000 and -65000", mv)
	}
	sale := p.doc("outlet_sales", map[string]any{"outlet": m.outA, "date": "2026-10-11", "lines": []any{map[string]any{"item": m.beras, "qty": 4}}})
	if c := rp(p.get("outlet_sales", sale)["cogs_total"]); c != 22000 { // 4 x 13.000 - 30.000
		t.Fatalf("outlet sales cogs_total = %d, want 22000", c)
	}
	adj := p.doc("adj_declared", map[string]any{"outlet": m.outA, "reason": "waste", "items": []any{map[string]any{"item": m.beras, "qty": 1}}})
	if am := p.moves(adj); len(am) != 1 || rp(am[0]["value"]) != -13000 {
		t.Fatalf("adjustment moves = %v, want one at -13000 (no valuation record, no cogs)", am)
	}
	if err := p.cancel("delivery_note", dn); err != nil {
		t.Fatal(err)
	}
	// the kernel's books: 200 in for 2.600.000, the sale 52.000 and the waste 13.000 out at 13.000, the delivery
	// reversed at its own value
	res, err := p.e.DB.Query(p.ctx, `select qty, value, avg_cost from r_stock_balance where org_id = $1`, p.a.Org)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 1 || qtyOf(res.Rows[0][0]) != 195 || rp(res.Rows[0][1]) != 2535000 || rp(res.Rows[0][2]) != 13000 {
		t.Fatalf("balance after cancel = %v, want 195, 2535000, 13000", res.Rows)
	}
}
