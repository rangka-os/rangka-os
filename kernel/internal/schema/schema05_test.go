package schema

import (
	"strings"
	"testing"
)

func TestSchema05Kinds(t *testing.T) {
	s := Embedded()
	for _, k := range []string{"print", "letterhead", "model"} {
		if !s.Has(k) {
			t.Errorf("Has(%q) = false", k)
		}
	}
	if s.Raw("print") == nil || s.Raw("letterhead") == nil {
		t.Error("Raw returns nil for a 0.5 kind")
	}

	ok := map[string]any{"name": "sales_invoice", "model": "sales_invoice", "template": "x.html", "paper": "A4"}
	if errs := s.Validate("print", FromData(ok)); len(errs) != 0 {
		t.Errorf("valid print: %v", errs)
	}

	bad := map[string]any{"name": "sales_invoice", "model": "sales_invoice", "template": "x.html", "paper": "Letter"}
	errs := s.Validate("print", FromData(bad))
	if len(errs) != 1 || !strings.Contains(errs[0].Message, "Letter") {
		t.Errorf("paper Letter: %v", errs)
	}

	noTpl := map[string]any{"name": "sales_invoice", "model": "sales_invoice"}
	errs = s.Validate("print", FromData(noTpl))
	if len(errs) != 1 || !strings.Contains(errs[0].Message, "'template' is a required property") {
		t.Errorf("missing template: %v", errs)
	}

	lh := map[string]any{"bank": []any{map[string]any{"bank": "B"}}}
	errs = s.Validate("letterhead", FromData(lh))
	if len(errs) != 1 || !strings.Contains(errs[0].Message, "'account' is a required property") {
		t.Errorf("bank without account: %v", errs)
	}
}

// The contract's example documents (0008 §1, §2) must validate.
func TestSchema05ContractExamples(t *testing.T) {
	s := Embedded()
	pr := map[string]any{
		"name": "sales_invoice", "model": "sales_invoice",
		"label": map[string]any{"id": "Faktur", "en": "Invoice"},
		"paper": "A4", "template": "sales_invoice.html", "default": true,
		"related": map[string]any{"invoices": map[string]any{
			"model": "sales_invoice", "match": map[string]any{"customer": "name"},
			"filter": "docstatus == 1", "sort": "posting_date", "limit": int64(500),
		}},
	}
	if errs := s.Validate("print", FromData(pr)); len(errs) != 0 {
		t.Errorf("print example: %v", errs)
	}
	lh := map[string]any{
		"legal_name": "PT Contoh Jasa Teknik", "tagline": "Inspeksi dan pengujian", "logo": "brand/logo.png",
		"address": "Jl. Contoh No. 1\nJakarta 10110", "phone": "+62 21 000 0000", "email": "halo@contoh.test",
		"website": "contoh.test", "npwp": "00.000.000.0-000.000",
		"bank":      []any{map[string]any{"bank": "Bank Contoh", "account": "000 000 0000", "holder": "PT Contoh Jasa Teknik", "branch": "Jakarta"}},
		"signatory": map[string]any{"name": "Nama Penandatangan", "title": "Direktur"},
		"footer":    map[string]any{"id": "Terima kasih atas kepercayaan Anda"},
	}
	if errs := s.Validate("letterhead", FromData(lh)); len(errs) != 0 {
		t.Errorf("letterhead example: %v", errs)
	}
	// strictness
	pr["extra"] = true
	if errs := s.Validate("print", FromData(pr)); len(errs) != 1 {
		t.Errorf("additional property: %v", errs)
	}
}

func TestSchema05LoadDir(t *testing.T) {
	s, err := LoadDir("../../../schema/0.5")
	if err != nil {
		t.Skip("schema source dir not found")
	}
	if !s.Has("print") || !s.Has("letterhead") || !s.Has("model") {
		t.Error("LoadDir(schema/0.5) should load print, letterhead and model")
	}
}

// auth.password is true, false or "owners" (contract 0042 §6); anything else fails.
func TestSchema05AuthPasswordOwners(t *testing.T) {
	s := Embedded()
	sys := func(v any) []Error {
		return s.Validate("system", FromData(map[string]any{"db": map[string]any{}, "auth": map[string]any{"password": v}}))
	}
	for _, v := range []any{true, false, "owners"} {
		if errs := sys(v); len(errs) != 0 {
			t.Errorf("auth.password %v should validate: %v", v, errs)
		}
	}
	for _, v := range []any{"owner", "Owners", "true", int64(1)} {
		if errs := sys(v); len(errs) == 0 {
			t.Errorf("auth.password %v should fail", v)
		}
	}
}

func TestSchema05OpenPortalExamples(t *testing.T) {
	s := Embedded()
	katalog := map[string]any{
		"type": "catalogue", "index": true, "model": "web_order",
		"label":  map[string]any{"id": "Katalog", "en": "Catalogue"},
		"anchor": map[string]any{"model": "outlet", "field": "outlet", "title": "outlet_name"},
		"menu": map[string]any{
			"model": "item", "filter": "sell_online == true", "title": "item_name", "price": "rate",
			"group_by": "category", "sold_out": "sold_out", "description": "web_description",
		},
		"lines": map[string]any{"field": "items", "item": "item", "qty": "qty", "note": "note"},
		"visitor": map[string]any{
			"name":  map[string]any{"field": "customer_name", "required": true},
			"phone": map[string]any{"field": "customer_phone", "required": true},
		},
		"fulfilment": map[string]any{
			"field": "fulfilment", "values": []any{"pickup", "delivery"},
			"address": map[string]any{"field": "delivery_address", "when": "delivery"},
		},
		"receipt":  []any{"total"},
		"note":     "note",
		"status":   map[string]any{"field": "status", "open": []any{"new"}, "cancel": "cancelled"},
		"estimate": []any{"subtotal", "delivery_fee", "total"},
		"share":    []any{"sales_manager"},
	}
	if errs := s.Validate("portal", FromData(katalog)); len(errs) != 0 {
		t.Errorf("catalogue example: %v", errs)
	}
	kontak := map[string]any{
		"type": "intake", "model": "lead",
		"label": map[string]any{"id": "Hubungi kami", "en": "Contact us"},
		"intro": map[string]any{"id": "Ceritakan kebutuhan Anda."},
		"visitor": map[string]any{
			"name":  map[string]any{"field": "lead_name", "required": true},
			"phone": map[string]any{"field": "phone"},
			"email": map[string]any{"field": "email"},
		},
		"fields": []any{
			map[string]any{"field": "subject", "required": true},
			map[string]any{"field": "message", "required": true},
			"budget",
		},
		"prefill":   []any{"subject"},
		"thanks":    map[string]any{"id": "Terima kasih."},
		"daily_max": int64(200),
		"share":     []any{"sales_manager"},
	}
	if errs := s.Validate("portal", FromData(kontak)); len(errs) != 0 {
		t.Errorf("intake example: %v", errs)
	}
	for _, n := range []int64{0, 2001} {
		kontak["daily_max"] = n
		if errs := s.Validate("portal", FromData(kontak)); len(errs) != 1 {
			t.Errorf("daily_max %d: %v", n, errs)
		}
	}
	kontak["daily_max"] = int64(200)
	kontak["visitor"].(map[string]any)["address"] = map[string]any{"field": "x"}
	if errs := s.Validate("portal", FromData(kontak)); len(errs) != 1 {
		t.Errorf("visitor key: %v", errs)
	}
	delete(kontak["visitor"].(map[string]any), "address")
	katalog["anchor"] = map[string]any{"title": "outlet_name"}
	if errs := s.Validate("portal", FromData(katalog)); len(errs) != 0 {
		t.Errorf("anchor without model/field is the validators' to report: %v", errs)
	}
}
