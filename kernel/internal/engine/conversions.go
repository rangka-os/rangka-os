package engine

import (
	"math"

	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Document conversions (S8c): actions that make the next document as a draft and return
// {"open": {"model", "name"}, "message"}. Each reuses an existing draft for the same source instead of
// making a second one.

func registerConversionHooks(e *Engine) {
	e.Hooks["quotation.revise"] = reviseQuotation
	e.Hooks["quotation.mark_outcome"] = markOutcome
	e.Hooks["orders.from_quotation"] = orderFromQuotation
	e.Hooks["invoicing.from_order"] = invoiceFromOrder
	e.Hooks["procurement.make_po"] = makePO
	e.Hooks["procurement.receive"] = receivePO
}

const qtyEps = 1e-9

func openResult(model, name, msg string) map[string]any {
	return map[string]any{"message": msg, "open": map[string]any{"model": model, "name": name}}
}

// createDraft creates a draft in the hook's transaction (no permission or scope checks: the action was allowed).
func (h *HookCtx) createDraft(model string, input map[string]any) (store.Record, error) {
	r, err := h.op.create(model, input, CreateOpts{})
	if err != nil {
		return nil, err
	}
	return r.Record, nil
}

// draftFor returns the first draft of model whose field names the source, or nil. It takes an advisory lock
// on (org, model, source) first, held until the transaction ends, so two concurrent calls cannot both find
// no draft and each make one.
func draftFor(h *HookCtx, model, field, source string) (store.Record, error) {
	if m := h.op.e.Reg().Model(model); !has(m, field) && !(field == "amended_from" && m != nil && m.IsSubmittable) {
		return nil, nil
	}
	if err := h.LockKey("draft|" + model + "|" + source); err != nil {
		return nil, err
	}
	found, err := h.Find(model, map[string]any{field: source, "docstatus": 0})
	if err != nil || len(found) == 0 {
		return nil, err
	}
	return found[0], nil
}

// needOpen refuses a quotation whose outcome is decided (” left by amend counts as open).
func needOpen(q map[string]any) error {
	switch str(q["outcome"]) {
	case "accepted", "lost":
		return refuse("not_open", "Penawaran "+str(q["name"])+" sudah "+str(q["outcome"]))
	}
	return nil
}

func needSubmitted(rec map[string]any, what string) error {
	if toInt(rec["docstatus"]) != 1 {
		return refuse("not_submitted", what+" "+str(rec["name"])+" harus sudah diajukan")
	}
	return nil
}

// reviseQuotation is quotation.revise: cancel the submitted quotation and amend it into a draft with
// revision + 1 and outcome open (Amend zeroes read-only fields, so both are set explicitly).
func reviseQuotation(h *HookCtx) (map[string]any, error) {
	q := h.Record
	name := str(q["name"])
	if err := needOpen(q); err != nil {
		return nil, err
	}
	switch toInt(q["docstatus"]) {
	case 1:
		res, err := h.op.cancel(h.Model.Name, name)
		if err != nil {
			return nil, err
		}
		if res.Held {
			// the cancel waits for approval: the request is kept (this transaction commits) and nothing is
			// amended; once the cancel is approved, revise on the cancelled quotation makes the revision
			return map[string]any{"held": true, "approvals": res.Approvals,
				"message": "Pembatalan penawaran " + name + " menunggu persetujuan; jalankan revisi lagi setelah disetujui"}, nil
		}
	case 2: // cancelled (an approved held cancel): amend once
		done, err := h.Find(h.Model.Name, map[string]any{"amended_from": name, "docstatus": 1})
		if err != nil {
			return nil, err
		}
		if len(done) > 0 {
			return nil, refuse("already_revised", "Penawaran "+name+" sudah direvisi menjadi "+str(done[0]["name"]))
		}
		if d, err := draftFor(h, h.Model.Name, "amended_from", name); err != nil || d != nil {
			if err != nil {
				return nil, err
			}
			return openResult(h.Model.Name, str(d["name"]), "Draf revisi "+str(d["name"])+" sudah ada"), nil
		}
	default:
		return nil, refuse("not_submitted", "Penawaran "+name+" harus sudah diajukan")
	}
	am, err := h.op.amend(h.Model.Name, name)
	if err != nil {
		return nil, err
	}
	patch := map[string]any{"revision": toInt(q["revision"]) + 1}
	if has(h.Model, "outcome") {
		patch["outcome"] = "open"
	}
	if has(h.Model, "lost_reason") {
		patch["lost_reason"] = ""
	}
	draft, err := h.Update(h.Model.Name, str(am.Record["name"]), patch)
	if err != nil {
		return nil, err
	}
	return openResult(h.Model.Name, str(draft["name"]), "Penawaran "+name+" dibatalkan; revisi "+formatInt(toInt(patch["revision"]))+" dibuat sebagai draf"), nil
}

// markOutcome is quotation.mark_outcome: sets outcome (open|accepted|lost) and lost_reason on a submitted
// quotation from the action's args.
func markOutcome(h *HookCtx) (map[string]any, error) {
	q := h.Record
	if err := needSubmitted(q, "Penawaran"); err != nil {
		return nil, err
	}
	if err := needOpen(q); err != nil {
		return nil, err
	}
	outcome := str(h.Args["outcome"])
	switch outcome {
	case "open", "accepted", "lost":
	default:
		return nil, refuse("bad_outcome", "Hasil penawaran harus open, accepted atau lost")
	}
	reason := str(h.Args["lost_reason"])
	if outcome == "lost" && reason == "" {
		return nil, refuse("lost_reason_required", "Isi alasan kalah")
	}
	if outcome != "lost" {
		reason = ""
	}
	fields := map[string]any{"outcome": outcome}
	if has(h.Model, "lost_reason") {
		fields["lost_reason"] = reason
	}
	rec, err := h.setSubmitted(h.Model.Name, str(q["name"]), fields, []string{"outcome", "lost_reason"})
	if err != nil {
		return nil, err
	}
	return map[string]any{"record": rec, "message": "Hasil penawaran " + str(q["name"]) + ": " + outcome}, nil
}

// orderFromQuotation is orders.from_quotation: a draft customer_order with the quotation's customer and lines
// and the customer's PO number and date from the args.
func orderFromQuotation(h *HookCtx) (map[string]any, error) {
	q := h.Record
	name := str(q["name"])
	poNumber, poDate := str(h.Args["po_number"]), str(h.Args["po_date"])
	if poNumber == "" || poDate == "" {
		return nil, &StatusError{Status: 422, Code: "po_required", Msg: "Nomor dan tanggal PO pelanggan wajib diisi"}
	}
	if h.op.e.Reg().Model("customer_order") == nil {
		return map[string]any{"message": "orders is not installed"}, nil
	}
	if err := needSubmitted(q, "Penawaran"); err != nil {
		return nil, err
	}
	if has(h.Model, "outcome") && str(q["outcome"]) != "accepted" {
		return nil, refuse("not_accepted", "Penawaran "+name+" belum diterima pelanggan")
	}
	if d, err := draftFor(h, "customer_order", "quotation", name); err != nil || d != nil {
		if err != nil {
			return nil, err
		}
		return openResult("customer_order", str(d["name"]), "Draf pesanan "+str(d["name"])+" sudah ada untuk penawaran ini"), nil
	}
	var items []any
	for _, l := range rows(q["items"]) {
		rate := moneyIn(l["rate"])
		if d := num(l["discount"]); d != 0 { // the order line has no discount: carry the net rate
			rate = percentOff(rate, d)
		}
		line := map[string]any{"item": l["item"], "description": l["description"], "qty": l["qty"], "uom": l["uom"], "rate": moneyOut(rate)}
		carryLineFlags(h, "customer_order", line, l)
		items = append(items, line)
	}
	o, err := h.createDraft("customer_order", map[string]any{"customer": q["customer"], "quotation": name, "po_number": poNumber, "po_date": poDate, "items": items})
	if err != nil {
		return nil, err
	}
	return openResult("customer_order", str(o["name"]), "Draf pesanan "+str(o["name"])+" dibuat dari penawaran "+name), nil
}

// lineFlags are the line marks a conversion carries when both line models have them (rangka-apps): the workers'
// wages line stays outside the PPh 23 base and, with tax.ppn_fee_only, outside the PPN base on the next document.
var lineFlags = []string{"pph23_exclude", "ppn_exclude"}

// carryLineFlags copies lineFlags from the source line src into line, the new line of model's items table, when
// that line model has the field and src carries a value. A catalogue without the fields converts as before.
func carryLineFlags(h *HookCtx, model string, line, src map[string]any) {
	reg := h.op.e.Reg()
	m := reg.Model(model)
	if m == nil || m.Field("items") == nil {
		return
	}
	child := reg.Model(m.Field("items").Of)
	for _, k := range lineFlags {
		if v, ok := src[k]; ok && v != nil && has(child, k) {
			line[k] = v
		}
	}
}

// lineKey matches an invoice line to the order line it billed: the item and the line marks, so two lines of the same
// item (the workers' wages and the fee on one service item) are counted apart (audit lanjutan 2 N1).
func lineKey(l map[string]any) string {
	k := str(l["item"])
	for _, f := range lineFlags {
		if b, _ := l[f].(bool); b {
			k += "|" + f
		}
	}
	return k
}

// invoiceFromOrder is invoicing.from_order: a draft sales_invoice for what the order has not invoiced yet,
// per item (quantities of submitted invoices of the order are taken from the order lines in order).
func invoiceFromOrder(h *HookCtx) (map[string]any, error) {
	so := h.Record
	name := str(so["name"])
	if h.op.e.Reg().Model("sales_invoice") == nil {
		return map[string]any{"message": "invoicing is not installed"}, nil
	}
	if toInt(so["docstatus"]) != 1 {
		return nil, refuse("order_not_submitted", "Pesanan "+name+" harus sudah diajukan")
	}
	if d, err := draftFor(h, "sales_invoice", "customer_order", name); err != nil || d != nil {
		if err != nil {
			return nil, err
		}
		return openResult("sales_invoice", str(d["name"]), "Draf faktur "+str(d["name"])+" sudah ada untuk pesanan ini"), nil
	}
	exact, byItem := map[string]float64{}, map[string]float64{}
	done, err := h.Find("sales_invoice", map[string]any{"customer_order": name, "docstatus": 1})
	if err != nil {
		return nil, err
	}
	for _, inv := range done {
		for _, l := range rows(inv["items"]) {
			exact[lineKey(l)] += qtyOf(l["qty"])
			byItem[str(l["item"])] += qtyOf(l["qty"])
		}
	}
	// billed quantities go first to the order lines with the same item and marks (the wages and the fee of one item
	// stay apart), then what is left of an item to its other lines whatever their marks: a mark changed on the draft
	// invoice never bills an order line twice (audit lanjutan 2 N1, D1)
	lines := rows(so["items"])
	rests := make([]float64, len(lines))
	for i, l := range lines {
		qty := qtyOf(l["qty"])
		used := math.Min(qty, exact[lineKey(l)])
		exact[lineKey(l)] -= used
		byItem[str(l["item"])] -= used
		rests[i] = qty - used
	}
	var items []any
	for i, l := range lines {
		item := str(l["item"])
		used := math.Max(0, math.Min(rests[i], byItem[item]))
		byItem[item] -= used
		if rest := rests[i] - used; rest > qtyEps {
			line := map[string]any{"item": item, "description": l["description"], "qty": rest, "uom": l["uom"], "rate": l["rate"]}
			carryLineFlags(h, "sales_invoice", line, l)
			items = append(items, line)
		}
	}
	if len(items) == 0 {
		return nil, refuse("nothing_to_invoice", "Semua baris pesanan "+name+" sudah ditagih")
	}
	in := map[string]any{"customer": so["customer"], "customer_order": name, "kind": "regular", "items": items}
	if has(h.op.e.Reg().Model("sales_invoice"), "po_number") {
		in["po_number"] = so["po_number"]
	}
	inv, err := h.createDraft("sales_invoice", in)
	if err != nil {
		return nil, err
	}
	return openResult("sales_invoice", str(inv["name"]), "Draf faktur "+str(inv["name"])+" dibuat dari pesanan "+name), nil
}

// makePO is procurement.make_po: a draft purchase_order for the vendor in the args (422 vendor_required
// without one) with the request's lines. The request's state becomes ordered.
func makePO(h *HookCtx) (map[string]any, error) {
	pr := h.Record
	name := str(pr["name"])
	vendor := str(h.Args["vendor"])
	if vendor == "" {
		return nil, &StatusError{Status: 422, Code: "vendor_required", Msg: "Vendor wajib diisi"}
	}
	if h.op.e.Reg().Model("purchase_order") == nil {
		return map[string]any{"message": "purchase_order is not installed"}, nil
	}
	if err := needSubmitted(pr, "Permintaan pembelian"); err != nil {
		return nil, err
	}
	if d, err := draftFor(h, "purchase_order", "purchase_request", name); err != nil || d != nil {
		if err != nil {
			return nil, err
		}
		return openResult("purchase_order", str(d["name"]), "Draf PO "+str(d["name"])+" sudah ada untuk permintaan ini"), nil
	}
	var items []any
	for _, l := range rows(pr["items"]) {
		items = append(items, map[string]any{"item": l["item"], "qty": l["qty"], "uom": l["uom"], "packing": l["packing"], "rate": l["est_rate"]})
	}
	po, err := h.createDraft("purchase_order", map[string]any{"vendor": vendor, "purchase_request": name, "outlet": pr["outlet"], "items": items})
	if err != nil {
		return nil, err
	}
	if has(h.Model, "state") {
		if _, err := h.SetSubmitted(h.Model.Name, name, map[string]any{"state": "ordered"}); err != nil {
			return nil, err
		}
	}
	return openResult("purchase_order", str(po["name"]), "Draf PO "+str(po["name"])+" dibuat dari permintaan "+name), nil
}

// receivePO is procurement.receive: a draft goods_receipt for what the purchase order has not received yet.
func receivePO(h *HookCtx) (map[string]any, error) {
	po := h.Record
	name := str(po["name"])
	if h.op.e.Reg().Model("goods_receipt") == nil {
		return map[string]any{"message": "goods_receipt is not installed"}, nil
	}
	if err := needSubmitted(po, "PO"); err != nil {
		return nil, err
	}
	if str(po["outlet"]) == "" {
		return nil, &StatusError{Status: 422, Code: "outlet_required", Msg: "Outlet tujuan wajib diisi di PO sebelum barang diterima"}
	}
	if d, err := draftFor(h, "goods_receipt", "purchase_order", name); err != nil || d != nil {
		if err != nil {
			return nil, err
		}
		return openResult("goods_receipt", str(d["name"]), "Draf penerimaan "+str(d["name"])+" sudah ada untuk PO ini"), nil
	}
	var items []any
	for _, l := range rows(po["items"]) {
		if rest := qtyOf(l["qty"]) - qtyOf(l["received_qty"]); rest > qtyEps {
			items = append(items, map[string]any{"item": l["item"], "qty": rest, "uom": l["uom"], "packing": l["packing"], "rate": l["rate"]})
		}
	}
	if len(items) == 0 {
		return nil, refuse("nothing_to_receive", "Semua barang PO "+name+" sudah diterima")
	}
	gr, err := h.createDraft("goods_receipt", map[string]any{"purchase_order": name, "vendor": po["vendor"], "outlet": po["outlet"], "items": items})
	if err != nil {
		return nil, err
	}
	return openResult("goods_receipt", str(gr["name"]), "Draf penerimaan "+str(gr["name"])+" dibuat dari PO "+name), nil
}
