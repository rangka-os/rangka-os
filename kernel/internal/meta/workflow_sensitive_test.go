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
