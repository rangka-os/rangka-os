package meta

import "testing"

func wsField(name, typ string, extra ...any) map[string]any {
	f := map[string]any{"name": name, "type": typ}
	for i := 0; i+1 < len(extra); i += 2 {
		f[extra[i].(string)] = extra[i+1]
	}
	return f
}

func wsModel() (*Model, func(string) *Model) {
	m := &Model{Name: "pembelian", Raw: map[string]any{
		"fields": []any{
			wsField("total", "currency"),
			wsField("catatan_harga", "text", "money", true),
			wsField("berat", "float", "stock", true),
			wsField("item", "link", "to", "item"),
			wsField("qty", "float"),
			wsField("warehouse", "link", "to", "outlet"),
			wsField("tujuan", "link", "to", "outlet"),
			wsField("baris", "table", "of", "pembelian_baris"),
			wsField("lampiran", "table", "of", "pembelian_lampiran"),
			wsField("diskon_rp", "float", "compute", "total * 0.1"),
			wsField("catatan", "text"),
			wsField("tgl_rencana_bayar", "date"),
			wsField("x", "text", "compute", "catatan + 'a'"),
		},
		"stock": map[string]any{"moves": []any{
			map[string]any{"item": "item", "qty": "qty", "in": "warehouse"},
			map[string]any{"lines": "baris", "out": "line.gudang", "qty": "jumlah"},
		}},
	}}
	kids := map[string]*Model{
		"pembelian_baris":    {Name: "pembelian_baris", Raw: map[string]any{"fields": []any{wsField("harga", "currency")}}},
		"pembelian_lampiran": {Name: "pembelian_lampiran", Raw: map[string]any{"fields": []any{wsField("berkas", "data")}}},
	}
	return m, func(n string) *Model { return kids[n] }
}

// Contract 0107 §4: money and stock fields, what the stock block reads, tables of them, and what computes from them.
func TestWorkflowSensitive(t *testing.T) {
	m, child := wsModel()
	got := WorkflowSensitiveIn(m, child)
	for _, n := range []string{"total", "catatan_harga", "berat", "item", "qty", "warehouse", "baris", "diskon_rp"} {
		if !got[n] {
			t.Errorf("%s should be sensitive", n)
		}
	}
	for _, n := range []string{"catatan", "tgl_rencana_bayar", "x", "lampiran", "tujuan"} {
		if got[n] {
			t.Errorf("%s should not be sensitive", n)
		}
	}
	// without a child lookup a table cannot be shown safe
	if s := WorkflowSensitive(m); !s["lampiran"] || s["catatan"] {
		t.Errorf("no lookup: lampiran=%v catatan=%v", s["lampiran"], s["catatan"])
	}
	// a field marked money after the registry was built shows up on the next call
	m.Raw["fields"].([]any)[11].(map[string]any)["money"] = true
	if !WorkflowSensitiveIn(m, child)["tgl_rencana_bayar"] {
		t.Error("tgl_rencana_bayar with money: true should be sensitive")
	}
}

// Final review fix 2: a plain field a money or stock compute reads is in the set too (the reverse closure), so a
// submitted state cannot leave it editable and move the money through the recompute. The workflow field is left
// out: a transition changes it, and the 1 → 1 write refuses the money it would move (transitionNarrow).
func TestWorkflowSensitiveReadByMoneyCompute(t *testing.T) {
	m := &Model{Name: "faktur", Raw: map[string]any{
		"fields": []any{
			wsField("total", "currency"),
			wsField("diskon_pct", "float"),
			wsField("pajak_pct", "float"),
			wsField("bersih", "float", "compute", "total - total * diskon_pct / 100.0"),
			wsField("grand_total", "currency", "compute", "bersih + bersih * pajak_pct / 100.0 + (state == 'lunas' ? 0.0 : 0.0)"),
			wsField("catatan", "text"),
			wsField("ringkas", "text", "compute", "catatan + 'x'"),
			wsField("state", "select"),
		},
		"workflow": map[string]any{"field": "state"},
	}}
	got := WorkflowSensitive(m)
	for _, n := range []string{"total", "bersih", "grand_total", "diskon_pct", "pajak_pct"} {
		if !got[n] {
			t.Errorf("%s should be sensitive", n)
		}
	}
	for _, n := range []string{"catatan", "ringkas", "state"} {
		if got[n] {
			t.Errorf("%s should not be sensitive", n)
		}
	}
}
