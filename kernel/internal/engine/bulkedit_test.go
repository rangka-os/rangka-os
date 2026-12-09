package engine

import "testing"

// The list-editable rule of contract 0119 §1 on the catalogue's invoice, and the thousands of the end notice.
func TestListEditable(t *testing.T) {
	for typ, want := range map[string]bool{"data": true, "currency": true, "link": true, "select": true, "check": true, "date": true, "time": true,
		"table": false, "attach": false, "image": false, "json": false, "money": false, "password": false, "richtext": false, "heading": false,
		"multiselect": false, "geo": false, "signature": false} {
		if ListEditableType(typ) != want {
			t.Errorf("%s: %v", typ, !want)
		}
	}
	// a multilink is set by a bulk edit but never in a cell; password, richtext, markdown and heading by neither
	for typ, want := range map[string]bool{"multilink": true, "data": true, "password": false, "richtext": false, "markdown": false, "heading": false, "table": false} {
		if BulkEditableType(typ) != want {
			t.Errorf("bulk %s: %v", typ, !want)
		}
	}
	if ListEditableType("multilink") || ListEditableType("markdown") {
		t.Error("a multilink or markdown field is edited in a list cell")
	}
	for n, want := range map[int]string{0: "0", 999: "999", 1000: "1.000", 1234567: "1.234.567"} {
		if got := thousands(n); got != want {
			t.Errorf("thousands(%d) = %q", n, got)
		}
	}
	e, a := setup(t)
	reg := e.Reg()
	inv := reg.Model("sales_invoice")
	for f, want := range map[string]bool{"customer": true, "posting_date": true, "notes": true, "tax_rate": true,
		"items": false, "grand_total": false, "paid_amount": false} {
		if got := e.ListEditable(a, inv, inv.Field(f)); got != want {
			t.Errorf("sales_invoice.%s: %v", f, got)
		}
	}
	child := reg.Model("sales_invoice_item")
	if e.ListEditable(a, child, child.Field("qty")) {
		t.Error("a child model's field is list-editable")
	}
	if e.ListEditable(a, inv, nil) {
		t.Error("no field is list-editable")
	}
}
