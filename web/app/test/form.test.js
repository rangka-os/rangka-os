const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const SRC = fs.readFileSync(path.join(__dirname, "..", "form.js"), "utf8");
function load() {
  const w = {};
  vm.runInNewContext(SRC, { window: w }, { filename: "form.js" });
  return w.RangkaApp;
}
const plain = (x) => JSON.parse(JSON.stringify(x));

const MODELS = {
  sales_invoice: {
    fields: [
      { name: "customer", type: "link", to: "customer", required: true },
      { name: "posting_date", type: "date" },
      { name: "due_date", type: "date" },
      { name: "items", type: "table", of: "sales_invoice_item" },
      { name: "subtotal", type: "currency", compute: "items.map(i, i.amount).sum()" },
      { name: "paid_amount", type: "currency", read_only: true },
      { name: "notes", type: "text" }
    ],
    rules: [
      { name: "due_after_posting", on: "save", check: "due_date >= posting_date", message: { id: "Jatuh tempo tidak boleh sebelum tanggal faktur" } },
      { name: "credit_limit", on: "submit", level: "warn", check: "customer.outstanding + subtotal <= customer.credit_limit" },
      { name: "computed_only", on: "save", check: "subtotal > 0" },
      { name: "quoted", on: "save", check: "'notes' != notes || customer != ''" }
    ]
  },
  sales_invoice_item: {
    fields: [
      { name: "item", type: "link", to: "item" },
      { name: "qty", type: "float" },
      { name: "amount", type: "currency", compute: "round(qty * rate)" }
    ]
  }
};

test("writableBody keeps stored writable fields, drops compute, read_only and system keys; rows keep their name", () => {
  const A = load();
  const rec = {
    __new: true, name: "DRAFT-ABCDE", docstatus: 0, status: "draft", customer: "CUST-0031", posting_date: "2026-11-03",
    subtotal: 77000, paid_amount: 5, _warnings: [],
    items: [{ name: "row-1", parent: "DRAFT-ABCDE", idx: 1, item: "BRG-0101", qty: 2, amount: 77000 }, { item: "BRG-0305", qty: 1, amount: 65000 }]
  };
  assert.deepStrictEqual(plain(A.writableBody(MODELS, "sales_invoice", rec)), {
    customer: "CUST-0031", posting_date: "2026-11-03",
    items: [{ name: "row-1", item: "BRG-0101", qty: 2 }, { item: "BRG-0305", qty: 1 }]
  });
  assert.deepStrictEqual(plain(A.writableBody(MODELS, "sales_invoice", { notes: null, due_date: undefined })), { notes: null }, "null is sent, undefined is not");
});

test("ruleField: the first stored field a rule's check reads", () => {
  const A = load();
  const mm = MODELS.sales_invoice;
  assert.strictEqual(A.ruleField(mm, "due_after_posting"), "due_date");
  assert.strictEqual(A.ruleField(mm, "credit_limit"), "customer", "customer.outstanding reads the customer link");
  assert.strictEqual(A.ruleField(mm, "computed_only"), null, "computed fields are not where the user fixes it");
  assert.strictEqual(A.ruleField(mm, "quoted"), "notes", "words inside quotes are not fields");
  assert.strictEqual(A.ruleField(mm, "nope"), null);
});

test("mapServerErrors puts errors under fields (rule errors via ruleField, rows under their table) and lists the rest", () => {
  const A = load();
  const out = A.mapServerErrors(MODELS.sales_invoice, [
    { field: "customer", code: "required", message: "Pelanggan wajib diisi" },
    { rule: "due_after_posting", code: "rule", message: "Jatuh tempo tidak boleh sebelum tanggal faktur" },
    { field: "items.0.item", code: "required", message: "Barang baris 1: Barang wajib diisi" },
    { field: "items.1.item", code: "link_not_found", message: "Barang baris 2: tidak ditemukan" },
    { rule: "computed_only", code: "rule", message: "Total harus lebih dari nol" },
    { field: "x_unknown", code: "bad_value", message: "Nilai aneh" },
    { code: "unique", message: "Nilai ini sudah dipakai" }
  ]);
  assert.deepStrictEqual(plain(out), {
    fields: {
      customer: "Pelanggan wajib diisi",
      due_date: "Jatuh tempo tidak boleh sebelum tanggal faktur",
      items: "Barang baris 1: Barang wajib diisi · Barang baris 2: tidak ditemukan"
    },
    rest: ["Total harus lebih dari nol", "Nilai aneh", "Nilai ini sudah dipakai"]
  });
  assert.deepStrictEqual(plain(A.mapServerErrors(MODELS.sales_invoice, undefined)), { fields: {}, rest: [] });
});

test("lifecycleSteps: Draf → Diajukan → Lunas / Dibatalkan", () => {
  const A = load();
  const titles = (s) => s.items.map((i) => i.title).join(" → ");
  assert.strictEqual(A.lifecycleSteps("draft").current, 0);
  assert.strictEqual(titles(A.lifecycleSteps("draft")), "Draf → Diajukan → Lunas");
  for (const st of ["submitted", "overdue", "partly"]) assert.strictEqual(A.lifecycleSteps(st).current, 1, st);
  const paid = A.lifecycleSteps("paid");
  assert.strictEqual(paid.current, 2);
  assert.strictEqual(paid.items[2].status, "finish");
  const cancelled = A.lifecycleSteps("cancelled");
  assert.strictEqual(titles(cancelled), "Draf → Diajukan → Dibatalkan");
  assert.strictEqual(cancelled.current, 2);
  assert.strictEqual(cancelled.status, "error");
});

test("docPanelSections: info, attachments, comments, approvals, print in that order, each gated", () => {
  const A = load();
  const ids = (r, f, m) => A.docPanelSections(r, f, m).map((s) => s.id).join(",");
  const saved = { name: "INV-2026-00001", docstatus: 1 };
  const printable = { prints: [{ name: "faktur", default: true }] };
  assert.strictEqual(ids(saved, { attachments: true, approvals: true }, printable), "info,attachments,comments,approvals,print");
  assert.ok(A.docPanelSections(saved, {}, {}).every((s) => s.title), "every section has a title");
  assert.strictEqual(ids({}, { attachments: true, approvals: true }, printable), "info", "a new record has only info");
  assert.strictEqual(ids(saved, { attachments: false, comments: false, approvals: false }, printable), "info,print", "features off → no section");
  assert.strictEqual(ids(saved, {}, {}), "info,attachments,comments", "attachments and comments are on until turned off; approvals only when detected");
  assert.strictEqual(ids(saved, undefined, undefined), "info,attachments,comments");
  assert.strictEqual(ids(saved, { approvals: true, comments: false }, { prints: [] }), "info,attachments,approvals", "no print formats → no print");
  assert.strictEqual(ids(saved, { comments: false }, { prints: printable.prints, can: { print: false } }), "info,attachments", "can.print false → no print");
  assert.strictEqual(ids(saved, { approvals: true, links: true }, printable), "info,attachments,comments,approvals,links,print", "Terkait before print (contract 0106 §9)");
  assert.strictEqual(ids({}, { links: true }, {}), "info", "a new record has no Terkait");
  assert.strictEqual(ids(saved, { tasks: true, approvals: true }, {}), "info,attachments,comments,tasks,approvals", "Tugas after Komentar (contract 0113 §8)");
  assert.strictEqual(ids({}, { tasks: true }, {}), "info", "a new record has no Tugas");
  assert.strictEqual(ids(saved, { tasks: true, follow: true, approvals: true }, {}), "info,attachments,comments,tasks,share,approvals", "Bagikan after Tugas (contract 0151 §6)");
  assert.strictEqual(ids({}, { follow: true }, {}), "info", "a new record has no Bagikan");
});

test("withHistoryTab: Riwayat comes last; a form without tabs gets Rincian with every section first (contract 0101 §9)", () => {
  const A = load();
  const layout = [{ section: "A", fields: ["a"] }, { section: "B", fields: ["b"] }];
  assert.deepStrictEqual(plain(A.withHistoryTab([], layout)), [
    { value: "Rincian", label: "Rincian", sections: [0, 1] },
    { value: "__riwayat", label: "Riwayat", sections: [] }
  ]);
  const own = [{ value: "Rincian", label: "Rincian", sections: [0] }, { value: "Barang", label: "Barang", sections: [1] }];
  assert.deepStrictEqual(plain(A.withHistoryTab(own, layout)).map((t) => t.label), ["Rincian", "Barang", "Riwayat"]);
  assert.strictEqual(own.length, 2, "the form's own tabs are not changed");
});

test("withRecordTabs: Linimasa then Riwayat after the form's tabs, each only when on (contracts 0105 §7, 0101 §9)", () => {
  const A = load();
  const layout = [{ section: "A", fields: ["a"] }, { section: "B", fields: ["b"] }];
  assert.deepStrictEqual(plain(A.withRecordTabs([], layout, { timeline: true, history: true })), [
    { value: "Rincian", label: "Rincian", sections: [0, 1] },
    { value: "__linimasa", label: "Linimasa", sections: [] },
    { value: "__riwayat", label: "Riwayat", sections: [] }
  ]);
  const own = [{ value: "Rincian", label: "Rincian", sections: [0] }, { value: "Barang", label: "Barang", sections: [1] }];
  assert.deepStrictEqual(plain(A.withRecordTabs(own, layout, { timeline: true })).map((t) => t.label), ["Rincian", "Barang", "Linimasa"], "an untracked model: Linimasa alone");
  assert.deepStrictEqual(plain(A.withRecordTabs([], layout, {})), [], "a new record: no tabs added");
  assert.strictEqual(own.length, 2, "the form's own tabs are not changed");
});

test("formTabs: a section's tab carries to the sections after it; untabbed sections before any tab go to Rincian", () => {
  const A = load();
  assert.deepStrictEqual(plain(A.formTabs([{ section: "A", fields: [] }, { section: "B", fields: [] }])), [], "no tab → no tabs");
  const t = A.formTabs([
    { section: "Pelanggan", fields: ["customer"] },
    { section: "Barang", tab: "Barang", fields: ["items"] },
    { section: "Total", fields: ["total"] },
    { section: "Catatan", tab: { id: "Lainnya", en: "More" }, fields: ["notes"] }
  ]);
  assert.deepStrictEqual(plain(t), [
    { value: "Rincian", label: "Rincian", sections: [0] },
    { value: "Barang", label: "Barang", sections: [1, 2] },
    { value: "Lainnya", label: "Lainnya", sections: [3] }
  ]);
  assert.deepStrictEqual(plain(A.formTabs([{ section: "X", tab: "Satu", fields: [] }, { section: "Y", tab: "Satu", fields: [] }])),
    [{ value: "Satu", label: "Satu", sections: [0, 1] }], "same tab twice is one tab");
});

test("docSummary: open amount first on a submitted invoice, total and paid beside it, the state in words", () => {
  const A = load();
  const mm = { fields: [{ name: "grand_total", type: "currency", label: { id: "Total" } }, { name: "amount_due", type: "currency", label: { id: "Tagihan bersih" } },
    { name: "paid_amount", type: "currency", label: { id: "Sudah dibayar" } }, { name: "outstanding", type: "currency", label: { id: "Sisa tagihan" } }, { name: "due_date", type: "date" }] };
  const rec = { docstatus: 1, grand_total: 1000, amount_due: 1000, paid_amount: 400, outstanding: 600, due_date: "2026-11-10" };
  const s = plain(A.docSummary(mm, rec, "partly", "2026-11-07"));
  assert.deepStrictEqual(s.big, { name: "outstanding", label: "Sisa tagihan", value: 600, currency: "IDR" });
  assert.deepStrictEqual(s.facts.map((f) => f.name), ["amount_due", "paid_amount"]);
  assert.strictEqual(s.progress, 0.4);
  assert.strictEqual(A.summaryLine(s.line), "Dibayar sebagian, jatuh tempo 2026-11-10 (3 hari lagi)");
  const late = plain(A.docSummary(mm, Object.assign({}, rec, { paid_amount: 0, outstanding: 1000 }), "overdue", "2026-11-22"));
  assert.strictEqual(A.summaryLine(late.line), "Lewat jatuh tempo 12 hari");
  assert.strictEqual(late.line.tone, "bad");
  // a part paid and past due: both said (audit F8)
  const partLate = plain(A.docSummary(mm, rec, "partly", "2026-11-22"));
  assert.strictEqual(A.summaryLine(partLate.line), "Dibayar sebagian, lewat jatuh tempo 12 hari");
  assert.strictEqual(partLate.line.tone, "bad");
  assert.strictEqual(A.summaryLine(plain(A.docSummary(mm, Object.assign({}, rec, { outstanding: 0 }), "paid", "2026-11-22")).line), "Lunas");
  // a draft shows its total, not an open amount
  const d = plain(A.docSummary(mm, { docstatus: 0, grand_total: 500, amount_due: 500 }, "draft", "2026-11-07"));
  assert.strictEqual(d.big.name, "amount_due");
  assert.strictEqual(A.summaryLine(d.line), "Draf, belum diajukan");
  assert.strictEqual(A.docSummary({ fields: [{ name: "subject", type: "data" }] }, { docstatus: 1 }, "submitted"), null);
});

test("docSummary: a money amount carries its own currency code, a count is not an amount (audit F1, F2, F7)", () => {
  const A = load();
  // a USD bill (contract 0013 money field): the amount with the code from its currency_field, never as rupiah
  const bill = { fields: [{ name: "currency", type: "data" }, { name: "grand_total", type: "money", currency_field: "currency", label: { id: "Total" } },
    { name: "paid_amount", type: "money", currency_field: "currency", label: { id: "Dibayar" } },
    { name: "outstanding", type: "money", currency_field: "currency", label: { id: "Sisa" } }] };
  const u = plain(A.docSummary(bill, { docstatus: 1, currency: "usd", grand_total: "1250.55", paid_amount: "250.55", outstanding: "1000" }, "partly", "2026-11-07"));
  assert.deepStrictEqual(u.big, { name: "outstanding", label: "Sisa", value: "1000", currency: "USD" });
  assert.deepStrictEqual(u.facts.map((f) => [f.name, f.currency]), [["grand_total", "USD"], ["paid_amount", "USD"]]);
  assert.ok(Math.abs(u.progress - 250.55 / 1250.55) < 1e-9);
  // no currency on the record: IDR
  assert.strictEqual(plain(A.docSummary(bill, { docstatus: 0, grand_total: "10" }, "draft", "2026-11-07")).big.currency, "IDR");
  // an open amount in rupiah over a total in dollars: no progress bar between two currencies
  const mixed = { fields: [{ name: "currency", type: "data" }, { name: "grand_total", type: "money", currency_field: "currency" },
    { name: "outstanding", type: "currency" }] };
  assert.strictEqual(plain(A.docSummary(mixed, { docstatus: 1, currency: "EUR", grand_total: "10", outstanding: 165000 }, "submitted", "2026-11-07")).progress, null);
  // a count named total is not an amount
  assert.strictEqual(A.docSummary({ fields: [{ name: "total", type: "int" }] }, { docstatus: 1, total: 12 }, "submitted", "2026-11-07"), null);
  assert.strictEqual(A.docSummary({ fields: [{ name: "total", type: "float" }] }, { docstatus: 0, total: 2.5 }, "draft", "2026-11-07"), null);
  // a money twin next to the rupiah total: the rupiah one is the summary's amount
  const fx = { fields: [{ name: "total", type: "money", currency_field: "currency" }, { name: "grand_total", type: "currency", label: { id: "Total" } }] };
  assert.strictEqual(plain(A.docSummary(fx, { docstatus: 0, total: "99.5", grand_total: 1500000 }, "draft", "2026-11-07")).big.name, "grand_total");
});

test("blankValue: empty, zero and empty tables say nothing; a false check still does", () => {
  const A = load();
  assert.strictEqual(A.blankValue({ type: "currency" }, 0), true);
  assert.strictEqual(A.blankValue({ type: "data" }, ""), true);
  assert.strictEqual(A.blankValue({ type: "table" }, []), true);
  assert.strictEqual(A.blankValue({ type: "check" }, false), false);
  assert.strictEqual(A.blankValue({ type: "currency" }, 5), false);
});

test("sectionFold: optional empty sections of a long form fold; a company-layer field keeps its section open", () => {
  const A = load();
  const no = () => false;
  const notes = [{ name: "notes", type: "text" }];
  // the CRM deal form: four sections, Catatan last
  assert.deepStrictEqual(plain(A.sectionFold(notes, 3, 4, false, no, no)), { foldable: true, keepOpen: false });
  // an overlay's x_ field added to that section (Nomor PO from a change set): still foldable, but open from the start
  const withPO = notes.concat([{ name: "x_nomor_po", type: "data" }]);
  assert.deepStrictEqual(plain(A.sectionFold(withPO, 3, 4, false, no, no)), { foldable: true, keepOpen: true });
  // never folds: the first two sections, a short form, read only, a required field or a child table
  assert.strictEqual(A.sectionFold(notes, 1, 4, false, no, no).foldable, false);
  assert.strictEqual(A.sectionFold(notes, 2, 3, false, no, no).foldable, false);
  assert.strictEqual(A.sectionFold(notes, 3, 4, true, no, no).foldable, false);
  assert.strictEqual(A.sectionFold([{ name: "po", type: "data", required: true }], 3, 4, false, no, no).foldable, false);
  assert.strictEqual(A.sectionFold([{ name: "items", type: "table" }], 3, 4, false, no, no).foldable, false);
  // an error or a typed value opens it
  assert.strictEqual(A.sectionFold(notes, 3, 4, false, (f) => f.name === "notes", no).keepOpen, true);
  assert.strictEqual(A.sectionFold(notes, 3, 4, false, no, (f) => f.name === "notes").keepOpen, true);
});

test("writerText: system writers read Otomatis, people keep their name", () => {
  const A = load();
  assert.strictEqual(A.writerText("flow:whatsapp_order_intake"), "Otomatis");
  assert.strictEqual(A.writerText("connector:shopee"), "Otomatis");
  assert.strictEqual(A.writerText("system"), "Otomatis");
  assert.strictEqual(A.writerText("siti@example.com"), "siti@example.com");
  assert.strictEqual(A.writerText(undefined), "");
});

test("newValues: a new form starts from a prefill, model fields only, never a name (contract 0076 §4)", () => {
  const RA = load();
  const mm = { fields: [{ name: "item_name", type: "data" }, { name: "sku", type: "data" }] };
  assert.deepStrictEqual(plain(RA.newValues("item", mm, { item_name: "Tenda", name: "BRG-9", nope: "x" })), { item_name: "Tenda" });
  // a page-level opener leaves one for this model; it is used once
  RA.pendingPrefill = { model: "item", values: { sku: "TND" }, at: Date.now() };
  assert.deepStrictEqual(plain(RA.newValues("item", mm, null)), { sku: "TND" });
  assert.deepStrictEqual(plain(RA.newValues("item", mm, null)), {});
  // another model's, or a stale one, is not used
  RA.pendingPrefill = { model: "customer", values: { customer_name: "A" }, at: Date.now() };
  assert.deepStrictEqual(plain(RA.newValues("item", mm, null)), {});
  RA.pendingPrefill = { model: "item", values: { sku: "OLD" }, at: Date.now() - 120000 };
  assert.deepStrictEqual(plain(RA.newValues("item", mm, null)), {});
});

test("Terkait and the refused delete: list routes, counts, blocker lines (contract 0106 §9)", () => {
  const A = load();
  const g = { model: "sales_invoice", model_label: "Faktur", field: "customer", field_label: "Pelanggan", count: 3, more: false, reason: "linked", record: "CUST-0012", filter: "customer == 'CUST-0012'" };
  assert.strictEqual(A.linkHref(g, "menautkan CUST-0012"), "#/r/sales_invoice?filter=customer%20%3D%3D%20'CUST-0012'&ket=menautkan%20CUST-0012");
  assert.strictEqual(A.linkCount(g), "3");
  assert.strictEqual(A.linkCount({ count: 200, more: true }), "200+");
  const lines = A.blockerLines({ blockers: [g, { model: "alamat", model_label: "Alamat", field: "pelanggan", field_label: "Pelanggan", count: 1, reason: "denied", record: "CUST-0012", filter: "x" },
    { model: "pesanan", model_label: "Pesanan", field: "pelanggan", field_label: "Pelanggan", count: 2, reason: "submitted", record: "ALM-1", filter: "y" }], hidden: true }, "CUST-0012");
  assert.deepStrictEqual(plain(lines.map((l) => l.text)), [
    "3 Faktur · Pelanggan",
    "1 Alamat · Pelanggan: tidak boleh kamu ubah atau hapus",
    "2 Pesanan · Pelanggan: sudah diajukan, batalkan dulu (lewat ALM-1)",
    "Ada juga record lain yang tidak bisa kamu lihat; minta pemilik memeriksanya."]);
  assert.ok(lines[0].href.startsWith("#/r/sales_invoice?filter="));
  assert.strictEqual(lines[3].href, null, "the hidden note links nowhere");
  assert.deepStrictEqual(plain(A.blockerLines({ blockers: [], hidden: true }, "X")).length, 1);
});

test("writableBody (contract 0111): a heading is never sent, a password only when typed, in rows too", () => {
  const A = load();
  const models = {
    kiosk: { fields: [
      { name: "h_umum", type: "heading", label: { id: "Umum" } },
      { name: "kode", type: "data" },
      { name: "pin", type: "password" },
      { name: "baris", type: "table", of: "kiosk_row" }
    ] },
    kiosk_row: { fields: [{ name: "h_row", type: "heading" }, { name: "kunci", type: "password" }, { name: "catatan", type: "data" }] }
  };
  const rec = { name: "K-1", h_umum: "", kode: "A1", pin: "", baris: [{ name: "r1", h_row: "x", kunci: "", catatan: "a" }, { kunci: "1234", catatan: "b" }] };
  assert.deepStrictEqual(plain(A.writableBody(models, "kiosk", rec)), { kode: "A1", baris: [{ catatan: "a", name: "r1" }, { kunci: "1234", catatan: "b" }] },
    "an untyped password (\"\" from the kernel) keeps the stored hash by not being sent");
  assert.deepStrictEqual(plain(A.writableBody(models, "kiosk", { kode: "A1", pin: "4321" })), { kode: "A1", pin: "4321" });
  assert.deepStrictEqual(plain(A.writableBody(models, "kiosk", { pin: null })), {}, "null is never typed in the form: nothing is sent");
});

test("mapServerErrors puts the checks of contract 0111 under their field, a child row's under its table", () => {
  const A = load();
  const mm = { fields: [{ name: "kode", type: "data" }, { name: "jumlah", type: "int" }, { name: "items", type: "table" }] };
  const out = A.mapServerErrors(mm, [
    { field: "kode", code: "pattern", message: "Kode tidak sesuai format" },
    { field: "kode", code: "min_length", message: "Kode minimal 3 karakter" },
    { field: "jumlah", code: "max", message: "Jumlah maksimal 10" },
    { field: "items.0.kode", code: "max_length", message: "Kode maksimal 5 karakter" },
    { field: "kode2", code: "read_only", message: "Kode 2 tidak bisa diubah saat ini" }
  ]);
  assert.deepStrictEqual(plain(out.fields), { kode: "Kode tidak sesuai format · Kode minimal 3 karakter", jumlah: "Jumlah maksimal 10", items: "Kode maksimal 5 karakter" });
  assert.deepStrictEqual(plain(out.rest), ["Kode 2 tidak bisa diubah saat ini"]);
});

test("blankValue: a password always has something to say, a heading never holds a value", () => {
  const A = load();
  assert.strictEqual(A.blankValue({ type: "password" }, ""), false);
  assert.strictEqual(A.blankValue({ type: "heading" }, undefined), true);
  assert.strictEqual(A.blankValue({ type: "time" }, ""), true);
});

// Contract 0124 §7: Ganti nama is offered on a saved record of a model with allow_rename; the dialog checks the name as
// the kernel does, says what happens, and turns a taken name on a mergeable model into the Gabungkan choice.
test("rename helpers", () => {
  const A = load();
  assert.strictEqual(A.renameOffered({ allow_rename: true }, {}, false, false), true);
  assert.strictEqual(A.renameOffered({ allow_rename: true }, { rename: false }, false, false), false);
  assert.strictEqual(A.renameOffered({}, {}, false, false), false);
  assert.strictEqual(A.renameOffered({ allow_rename: true }, {}, true, false), false);
  assert.strictEqual(A.renameOffered({ allow_rename: true }, {}, false, true), false);
  assert.strictEqual(A.renameNameError("PT-SINAR", "CUST-0001"), "");
  for (const bad of ["", " A", "A ", "A/B", "DRAFT-1", "a\tb", "x".repeat(141), "CUST-0001"]) {
    assert.notStrictEqual(A.renameNameError(bad, "CUST-0001"), "", JSON.stringify(bad));
  }
  assert.match(A.renameNote("C-2", "C-1", false, true), /ikut pindah ke nama baru/);
  assert.strictEqual(A.renameNote("C-2", "C-1", true, true), "Semua tautan, komentar, tugas, dan lampiran C-2 pindah ke C-1, lalu C-2 dipindahkan ke Sampah.");
  assert.match(A.renameNote("C-2", "C-1", true, false), /dihapus permanen/);
  const taken = { status: 409, code: "name_taken", message: "Nama C-1 sudah dipakai record lain" };
  assert.deepStrictEqual(plain(A.renameFailure(taken, true)), { message: "Nama ini sudah dipakai record lain. Centang Gabungkan untuk menyatukan keduanya.", merge: true });
  assert.deepStrictEqual(plain(A.renameFailure(taken, false)), { message: "Nama C-1 sudah dipakai record lain", merge: false });
  assert.strictEqual(A.renameFailure({ status: 0 }, true).message, "Tidak bisa terhubung ke server. Coba lagi.");
  assert.strictEqual(A.renameFailure({ status: 409, code: "rename_not_allowed", message: "Nama pelanggan tidak bisa diganti" }, true).message, "Nama pelanggan tidak bisa diganti");
});

test("serverErrors reads a script's refusal (422 script_failed, contract 0108 §6) as field errors", () => {
  const A = load();
  const listed = { error: { code: "script_failed", message: "Satu", script: "cek", field: "due_date", errors: [{ field: "due_date", code: "script_failed", message: "Satu" }, { field: "notes", code: "script_failed", message: "Dua" }] } };
  assert.deepStrictEqual(plain(A.mapServerErrors(MODELS.sales_invoice, A.serverErrors(listed))), { fields: { due_date: "Satu", notes: "Dua" }, rest: [] });
  const thrown = { error: { code: "script_failed", message: "Skrip cek berhenti: script_limit cpu", script: "cek", limit: "cpu" } };
  assert.deepStrictEqual(plain(A.mapServerErrors(MODELS.sales_invoice, A.serverErrors(thrown))), { fields: {}, rest: ["Skrip cek berhenti: script_limit cpu"] });
  assert.deepStrictEqual(plain(A.serverErrors({ errors: [{ field: "notes", message: "x" }] })), [{ field: "notes", message: "x" }]);
  assert.deepStrictEqual(plain(A.serverErrors({ error: { code: "forbidden", message: "no" } })), []);
  assert.deepStrictEqual(plain(A.serverErrors(null)), []);
});

test("scriptHints: a script's error under a field on screen without a hint, the rest in the notes", () => {
  const RA = load();
  const out = RA.scriptHints({ b: { fields: { kota: "Kota huruf besar", gone: "Tersembunyi" }, rest: ["Umum"] }, a: { fields: { nama: "Nama dobel" }, rest: [] }, c: null },
    { kota: 1, nama: 1 }, { nama: "Nama minimal 3 karakter" });
  assert.deepStrictEqual(plain(out), { hints: { kota: "Kota huruf besar" }, rest: ["Nama dobel", "Tersembunyi", "Umum"] });
});

test("writableBody (contract 0143): a masked form is never sent back, a typed value in a masked field is", () => {
  const A = load();
  const models = {
    staf: { fields: [
      { name: "nama", type: "data" },
      { name: "telepon", type: "phone", masked: true },
      { name: "gaji", type: "currency", masked: true },
      { name: "rekening", type: "table", of: "staf_rek" }
    ] },
    staf_rek: { fields: [{ name: "bank", type: "data" }, { name: "nomor", type: "data", masked: true }] }
  };
  const rec = { name: "S-1", nama: "Budi", telepon: "****0001", gaji: "****", rekening: [{ name: "r1", bank: "BCA", nomor: "****7890" }, { bank: "BRI", nomor: "1234" }] };
  assert.deepStrictEqual(plain(A.writableBody(models, "staf", rec)), { nama: "Budi", rekening: [{ bank: "BCA", name: "r1" }, { bank: "BRI", nomor: "1234" }] });
  assert.deepStrictEqual(plain(A.writableBody(models, "staf", { nama: "Eka", telepon: "081255556666" })), { nama: "Eka", telepon: "081255556666" },
    "an empty masked field the person fills is sent");
});
