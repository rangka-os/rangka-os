package engine

import (
	"context"
	"errors"
	"testing"
)

// dynLinkFiles (contract 0142): an attachment (dl_att) whose select jenis picks a sales invoice (dl_inv) or a purchase
// order (dl_po), and dokumen names the record. sales_rep reads invoices and attachments but no purchase order;
// sales_manager reads everything.
var dynLinkFiles = map[string]string{
	"crm/models/dl_inv.rk": memoHeader + `name: dl_inv
label: {id: Faktur uji}
naming: DI-{###}
title_field: pelanggan
fields:
  - {name: pelanggan, type: data, label: {id: Pelanggan}, required: true}
  - {name: total, type: currency, label: {id: Total}}
permissions:
  - {role: sales_rep, read: true}
  - {role: sales_manager, read: true, delete: true}
`,
	"crm/models/dl_po.rk": memoHeader + `name: dl_po
label: {id: Pesanan beli uji}
naming: DP-{###}
title_field: pemasok
fields:
  - {name: pemasok, type: data, label: {id: Pemasok}, required: true}
permissions:
  - {role: sales_manager, read: true}
`,
	"crm/models/dl_att.rk": memoHeader + `name: dl_att
label: {id: Lampiran uji}
naming: DA-{###}
title_field: judul
fields:
  - {name: judul, type: data, label: {id: Judul}, required: true}
  - {name: jenis, type: select, label: {id: Untuk}, options: [{value: dl_inv, label: {id: Faktur}}, {value: dl_po, label: {id: Pesanan beli}}]}
  - {name: dokumen, type: dynamic_link, label: {id: Dokumen}, model_field: jenis, peek: [total, pemasok]}
permissions:
  - {role: sales_rep, read: true, create: true, write: true}
  - {role: sales_manager, read: true}
`,
}

func dlIssue(t *testing.T, err error) Issue {
	t.Helper()
	var ve *ValidationError
	if !errors.As(err, &ve) || len(ve.Errors) == 0 {
		t.Fatalf("want a validation error, got %v", err)
	}
	return ve.Errors[0]
}

// An attachment points at an invoice or a purchase order; the record must exist in the model the row picks, a value
// needs a model picked, and changing the model alone leaves a link that does not exist there.
func TestDynamicLinkWrite(t *testing.T) {
	e, owner := approvalSetupFiles(t, dynLinkFiles, "")
	ctx := context.Background()
	f := &rnFix{t: t, e: e, ctx: ctx, owner: owner}
	inv := f.create("dl_inv", map[string]any{"pelanggan": "Toko Sinar", "total": 150000})
	po := f.create("dl_po", map[string]any{"pemasok": "CV Sumber Makmur"})

	a1 := f.create("dl_att", map[string]any{"judul": "Bukti transfer", "jenis": "dl_inv", "dokumen": inv})
	a2 := f.create("dl_att", map[string]any{"judul": "Surat jalan", "jenis": "dl_po", "dokumen": po})
	if got := f.get("dl_att", a2); got["dokumen"] != po || got["jenis"] != "dl_po" {
		t.Fatalf("attachment on the PO: %v", got)
	}
	f.create("dl_att", map[string]any{"judul": "Kosong"}) // no link, no model: nothing to check

	_, err := e.Create(ctx, owner, "dl_att", map[string]any{"judul": "Salah", "jenis": "dl_po", "dokumen": inv})
	if is := dlIssue(t, err); is.Code != "link_not_found" || is.Field != "dokumen" {
		t.Errorf("an invoice name under the PO model: %+v", is)
	}
	_, err = e.Create(ctx, owner, "dl_att", map[string]any{"judul": "Tanpa jenis", "dokumen": inv})
	if is := dlIssue(t, err); is.Code != "dynamic_model_missing" || is.Message != "Dokumen: pilih untuk dulu" {
		t.Errorf("no model picked: %+v", is)
	}
	_, err = e.Create(ctx, owner, "dl_att", map[string]any{"judul": "Model lain", "jenis": "customer", "dokumen": inv})
	if is := dlIssue(t, err); is.Code != "bad_option" {
		t.Errorf("a model the select does not list: %+v", is)
	}
	_, err = e.Update(ctx, owner, "dl_att", a1, map[string]any{"jenis": "dl_po"})
	if is := dlIssue(t, err); is.Code != "link_not_found" {
		t.Errorf("the model changed alone: %+v", is)
	}
	if _, err := e.Update(ctx, owner, "dl_att", a1, map[string]any{"jenis": "dl_po", "dokumen": po}); err != nil {
		t.Fatalf("both changed together: %v", err)
	}

	// the select model field is not edited from a list or a bulk edit; the other fields are
	att := e.Reg().Model("dl_att")
	if e.ListEditable(owner, att, att.Field("jenis")) || e.BulkEditable(owner, att, att.Field("jenis")) {
		t.Error("jenis is editable from a list")
	}
	if !e.ListEditable(owner, att, att.Field("judul")) {
		t.Error("judul is editable from a list")
	}
}

// Titles, list search and what links to a record resolve the target per row, and only into a record the caller may
// read: sales_rep sees the invoice's title, never the purchase order's.
func TestDynamicLinkReadPerRow(t *testing.T) {
	e, owner := approvalSetupFiles(t, dynLinkFiles, "")
	ctx := context.Background()
	f := &rnFix{t: t, e: e, ctx: ctx, owner: owner}
	inv := f.create("dl_inv", map[string]any{"pelanggan": "Toko Sinar", "total": 150000})
	po := f.create("dl_po", map[string]any{"pemasok": "CV Sumber Makmur"})
	a1 := f.create("dl_att", map[string]any{"judul": "Bukti transfer", "jenis": "dl_inv", "dokumen": inv})
	a2 := f.create("dl_att", map[string]any{"judul": "Surat jalan", "jenis": "dl_po", "dokumen": po})
	rep := Actor{Org: owner.Org, ID: "rep@x", UserName: "USR-002", Roles: []string{"sales_rep"}, Human: true}
	mgr := Actor{Org: owner.Org, ID: "mgr@x", UserName: "USR-004", Roles: []string{"sales_manager"}, Human: true}

	att := e.Reg().Model("dl_att")
	dok := att.Field("dokumen")
	for _, c := range []struct {
		who        Actor
		rec, title string
	}{{owner, a1, "Toko Sinar"}, {owner, a2, "CV Sumber Makmur"}, {rep, a1, "Toko Sinar"}, {rep, a2, ""}, {mgr, a2, "CV Sumber Makmur"}} {
		rec := f.get("dl_att", c.rec)
		tt := e.Titles(ctx, c.who)
		if got := tt.Of(tt.DynamicTo(att, dok, rec), str(rec["dokumen"])); got != c.title {
			t.Errorf("%s: title of %s = %q, want %q", c.who.ID, c.rec, got, c.title)
		}
	}
	if got := e.DynamicTo(att, dok, map[string]any{"jenis": "customer"}); got != "" {
		t.Errorf("a model the select does not list: %q", got)
	}

	search := func(a Actor, q string) []string {
		recs, _, err := e.List(ctx, a, "dl_att", ListOpts{Q: q, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range recs {
			out = append(out, str(r["name"]))
		}
		return out
	}
	if got := search(owner, "sumber makmur"); len(got) != 1 || got[0] != a2 {
		t.Errorf("owner searching the PO's title: %v", got)
	}
	if got := search(rep, "sumber makmur"); len(got) != 0 {
		t.Errorf("sales_rep may not read the PO, so its title matches nothing: %v", got)
	}
	if got := search(rep, "toko sinar"); len(got) != 1 || got[0] != a1 {
		t.Errorf("sales_rep searching the invoice's title: %v", got)
	}

	for _, c := range []struct{ model, name, filter string }{
		{"dl_inv", inv, "jenis == 'dl_inv' && dokumen == '" + inv + "'"},
		{"dl_po", po, "jenis == 'dl_po' && dokumen == '" + po + "'"},
	} {
		gs, err := e.Links(ctx, owner, c.model, c.name)
		if err != nil {
			t.Fatal(err)
		}
		if len(gs) != 1 || gs[0].Model != "dl_att" || gs[0].Field != "dokumen" || gs[0].Count != 1 || gs[0].Filter != c.filter || gs[0].OnDelete != "" {
			t.Errorf("links to %s: %+v", c.name, gs)
		}
		recs, _, err := e.List(ctx, owner, "dl_att", ListOpts{Filter: c.filter})
		if err != nil || len(recs) != 1 {
			t.Errorf("the group's filter lists %v (%v)", recs, err)
		}
	}

	// a delete does not follow dynamic links (contract 0106's limit stands): the attachment keeps the old name
	if err := e.Delete(ctx, mgr, "dl_inv", inv); err != nil {
		t.Fatalf("delete of a record a dynamic link names: %v", err)
	}
	if got := f.get("dl_att", a1)["dokumen"]; got != inv {
		t.Errorf("the attachment's link after the delete: %v", got)
	}
}
