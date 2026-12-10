package engine

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Personal data requests (contract 0128 §6.2): the pure parts of an erasure.

func pdpModels() (*meta.Registry, *meta.Model) {
	f := func(name, typ string, personal, required bool) *meta.Field {
		raw := map[string]any{"name": name, "type": typ}
		if personal {
			raw["personal"] = true
		}
		return &meta.Field{Name: name, Type: typ, Required: required, Raw: raw}
	}
	row := &meta.Model{Name: "pdp_row", IsChild: true, Fields: []*meta.Field{f("recipient", "data", true, false), f("qty", "int", false, false)}}
	doc := &meta.Model{Name: "pdp_doc", Fields: []*meta.Field{f("buyer", "data", true, true), f("email", "email", true, true),
		f("phone", "phone", true, false), f("note", "text", false, false), f("total", "currency", false, false),
		{Name: "lines", Type: "table", Of: "pdp_row", Raw: map[string]any{"name": "lines", "type": "table", "of": "pdp_row"}}}}
	reg := &meta.Registry{Models: map[string]*meta.Model{"pdp_doc": doc, "pdp_row": row}, Installed: map[string]bool{"": true}}
	return reg, doc
}

func TestErasedValue(t *testing.T) {
	_, doc := pdpModels()
	buyer, email, phone := doc.Field("buyer"), doc.Field("email"), doc.Field("phone")
	a := erasedValue(buyer, "pdr_1", "pdp_doc", "PD-1", "")
	if s, _ := a.(string); !strings.HasPrefix(s, "Dihapus-") || len(s) != 16 {
		t.Fatalf("text marker: %v", a)
	}
	if a != erasedValue(buyer, "pdr_1", "pdp_doc", "PD-1", "") {
		t.Fatal("a retry must write the same marker")
	}
	if a == erasedValue(buyer, "pdr_1", "pdp_doc", "PD-2", "") {
		t.Fatal("two records share a marker: a unique field would collide")
	}
	if e, _ := erasedValue(email, "pdr_1", "pdp_doc", "PD-1", "").(string); !strings.HasSuffix(e, "@dihapus.invalid") || !strings.HasPrefix(e, "dihapus-") {
		t.Fatalf("required e-mail: %v", e)
	}
	if v := erasedValue(phone, "pdr_1", "pdp_doc", "PD-1", ""); v != nil {
		t.Fatalf("a phone becomes empty: %v", v)
	}
}

func TestEraserRecord(t *testing.T) {
	reg, doc := pdpModels()
	rec := map[string]any{"name": "PD-1", "buyer": "Bu Sari Wulandari", "email": "sari@contoh.id", "phone": "0812", "note": "antar ke Bu Sari Wulandari",
		"total": 1000, "lines": []any{map[string]any{"name": "R1", "idx": 1, "recipient": "Ani", "qty": 2}, map[string]any{"name": "R2", "idx": 2, "recipient": "", "qty": 1}}}
	er := &eraser{req: "pdr_1", values: map[string]bool{}}
	er.collect(reg, doc, rec)
	er.finish()
	// longest first; "Ani" is shorter than 4 characters and is not cleaned from free text
	if strings.Join(er.list, "|") != "Bu Sari Wulandari|sari@contoh.id|0812" {
		t.Fatalf("collected values: %v", er.list)
	}
	top, rowsOut := er.record(reg, doc, rec)
	if !strings.HasPrefix(str(top["buyer"]), "Dihapus-") || top["phone"] != nil || rec["phone"] != "" || rec["total"] != 1000 {
		t.Fatalf("document: %v / %v", top, rec)
	}
	if top["note"] != "antar ke [dihapus]" {
		t.Fatalf("free text: %v", top["note"])
	}
	if len(rowsOut) != 1 || rowsOut[0].row != "R1" || !strings.HasPrefix(str(rowsOut[0].vals["recipient"]), "Dihapus-") {
		t.Fatalf("rows: %+v (an empty row field stays empty)", rowsOut)
	}
	// again: nothing left to replace
	top2, rows2 := er.record(reg, doc, rec)
	if len(top2) != 0 || len(rows2) != 0 {
		t.Fatalf("a second pass changed %v %v", top2, rows2)
	}
}

func TestScrubChanges(t *testing.T) {
	reg, doc := pdpModels()
	in := `{"fields":{"buyer":{"old":"Budi","new":"Bu Sari Wulandari"},"note":{"new":"untuk Bu Sari Wulandari"},"total":{"old":1,"new":2}},
		"tables":{"lines":{"added":[{"row":"R1","idx":1,"values":{"recipient":"Ani","qty":2}}],"changed":[{"row":"R2","idx":2,"fields":{"recipient":{"old":"a","new":"b"},"qty":{"old":1,"new":3}}}]}}}`
	out, changed := scrubChanges(reg, doc, []byte(in), []string{"Bu Sari Wulandari"})
	if !changed {
		t.Fatal("nothing scrubbed")
	}
	var cs map[string]any
	json.Unmarshal(out, &cs)
	s := string(out)
	if strings.Contains(s, "Sari") || strings.Contains(s, "Budi") || strings.Contains(s, "Ani") {
		t.Fatalf("values left: %s", s)
	}
	f := cs["fields"].(map[string]any)
	if b := f["buyer"].(map[string]any); len(b) != 1 || b["changed"] != true {
		t.Fatalf("buyer: %v", b)
	}
	if f["note"].(map[string]any)["new"] != "untuk [dihapus]" || f["total"].(map[string]any)["new"] != 2.0 {
		t.Fatalf("other fields: %v", f)
	}
	lines := cs["tables"].(map[string]any)["lines"].(map[string]any)
	added := lines["added"].([]any)[0].(map[string]any)["values"].(map[string]any)
	if _, has := added["recipient"]; has || added["qty"] != 2.0 {
		t.Fatalf("added row: %v", added)
	}
	ch := lines["changed"].([]any)[0].(map[string]any)["fields"].(map[string]any)
	if ch["recipient"].(map[string]any)["changed"] != true || ch["qty"].(map[string]any)["new"] != 3.0 {
		t.Fatalf("changed row: %v", ch)
	}
	if _, again := scrubChanges(reg, doc, out, []string{"Bu Sari Wulandari"}); again {
		t.Fatal("a scrubbed version changed again")
	}
}

func TestAnonymisedVersion(t *testing.T) {
	_, doc := pdpModels()
	b := anonymisedVersion(map[string]any{"buyer": "x"}, []rowChange2{{table: doc.Field("lines"), row: "R1", idx: 1, vals: map[string]any{"recipient": nil}}})
	if string(b) != `{"fields":{"buyer":{"changed":true}},"tables":{"lines":{"changed":[{"fields":{"recipient":{"changed":true}},"idx":1,"row":"R1"}]}}}` {
		t.Fatalf("version: %s", b)
	}
}

func TestLinksSubject(t *testing.T) {
	_, doc := pdpModels()
	link := &meta.Field{Name: "customer", Type: "link", To: "customer"}
	rowLink := &meta.Field{Name: "who", Type: "link", To: "customer"}
	multi := &meta.Field{Name: "tags", Type: "multilink", To: "customer"}
	if !linksSubject(store.LinkRef{Model: doc, Field: link}, map[string]any{"customer": "C-1"}, "C-1") ||
		linksSubject(store.LinkRef{Model: doc, Field: link}, map[string]any{"customer": "C-2"}, "C-1") {
		t.Fatal("link field")
	}
	if !linksSubject(store.LinkRef{Model: doc, Table: doc.Field("lines"), Field: rowLink}, map[string]any{"lines": []any{map[string]any{"who": "C-1"}}}, "C-1") {
		t.Fatal("child row link")
	}
	if !linksSubject(store.LinkRef{Model: doc, Field: multi}, map[string]any{"tags": []any{"C-3", "C-1"}}, "C-1") {
		t.Fatal("multilink")
	}
}

func TestScrubValues(t *testing.T) {
	out, ok := store.ScrubValues("Bu Sari Wulandari dan Sari", []string{"Bu Sari Wulandari", "Sari"}, "[dihapus]")
	if !ok || out != "[dihapus] dan [dihapus]" {
		t.Fatalf("scrub: %q", out)
	}
	if _, ok := store.ScrubValues("tidak ada", []string{"Sari"}, "x"); ok {
		t.Fatal("changed text without a value")
	}
}
