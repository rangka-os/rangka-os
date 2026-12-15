"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const w = {};
vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "bulkedit.js"), "utf8"), { window: w }, { filename: "bulkedit.js" });
const B = w.RangkaApp.bulkedit;
const plain = (x) => JSON.parse(JSON.stringify(x));

const item = {
  can: { write: true },
  fields: [
    { name: "item_name", type: "data" }, { name: "rate", type: "currency" }, { name: "nilai", type: "currency", compute: "rate * stock" },
    { name: "paid", type: "currency", read_only: true }, { name: "items", type: "table" }, { name: "foto", type: "image" },
    { name: "pin", type: "password" }, { name: "catatan", type: "richtext" }, { name: "aktif", type: "check" }, { name: "pelanggan", type: "link" },
    { name: "tahap", type: "select" }, { name: "tanggal", type: "date" }, { name: "jam", type: "time" }, { name: "tag", type: "multiselect" },
  ],
  workflow: { field: "tahap" },
};

test("Ubah kolom also sets a multilink; password, richtext, markdown and heading are in neither list (0119 x 0111, 0115)", () => {
  const mm = { can: { write: true }, fields: [{ name: "judul", type: "data" }, { name: "tags", type: "multilink", to: "tag" }, { name: "pin", type: "password" },
    { name: "isi", type: "richtext" }, { name: "catatan", type: "markdown" }, { name: "bagian", type: "heading" }, { name: "label", type: "multilink", to: "tag", read_only: true }] };
  assert.deepStrictEqual(B.listEditableFields(mm).map((f) => f.name), ["judul"], "a multilink is never edited in a cell");
  assert.deepStrictEqual(B.bulkEditableFields(mm).map((f) => f.name), ["judul", "tags"]);
  assert.strictEqual(B.isBulkEditable({ ...mm, can: { write: false } }, mm.fields[1]), false);
});

test("list-editable fields follow the kernel's rule (contract 0119 §1)", () => {
  assert.deepStrictEqual(B.listEditableFields(item).map((f) => f.name), ["item_name", "rate", "aktif", "pelanggan", "tanggal", "jam"]);
  assert.strictEqual(B.isListEditable(item, { name: "name", type: "data" }), false);
  assert.strictEqual(B.isListEditable(item, null), false);
  // no write grant, a child model, a single model, a ledger: nothing
  for (const mm of [{ ...item, can: { write: false } }, { ...item, is_child: true }, { ...item, single: true }, { ...item, append_only: true }]) {
    assert.deepStrictEqual(B.listEditableFields(mm), []);
    assert.strictEqual(B.canWrite(mm), false);
  }
  assert.strictEqual(B.canWrite(item), true);
  assert.strictEqual(B.canWrite({ fields: [] }), true); // can left out: the kernel decides
  assert.deepStrictEqual(Object.keys(B.EDIT_TYPES).sort(), ["barcode", "check", "color", "currency", "data", "date", "datetime", "email", "float", "int",
    "link", "npwp", "percent", "phone", "rating", "select", "text", "time", "url"]);
});

test("only drafts are edited from a list", () => {
  const inv = { is_submittable: true };
  assert.strictEqual(B.rowEditable(inv, { name: "DRAFT-1", docstatus: 0 }), true);
  assert.strictEqual(B.rowEditable(inv, { name: "DRAFT-1" }), true);
  assert.strictEqual(B.rowEditable(inv, { name: "INV-1", docstatus: 1 }), false);
  assert.strictEqual(B.rowEditable(inv, { name: "INV-1", docstatus: 2 }), false);
  assert.strictEqual(B.rowEditable({}, { name: "BRG-1", docstatus: 1 }), true);
  assert.strictEqual(B.rowEditable(inv, null), false);
});

test("a refused inline save shows the kernel's words for that column", () => {
  const e = { status: 422, body: { errors: [{ field: "uom", code: "required", message: "Satuan wajib diisi" }, { field: "rate", code: "read_only", message: "Harga jual tidak bisa diubah saat ini" }] } };
  assert.strictEqual(B.saveErrorText(e, "rate"), "Harga jual tidak bisa diubah saat ini");
  assert.strictEqual(B.saveErrorText(e, "stock"), "Satuan wajib diisi");
  assert.strictEqual(B.saveErrorText({ status: 403, code: "state_locked", message: "Tahap ini terkunci" }, "rate"), "Tahap ini terkunci");
  assert.strictEqual(B.saveErrorText({ status: 403, code: "permission_denied", message: "x" }, "rate"), "Kamu tidak punya akses untuk mengubah data ini.");
  assert.strictEqual(B.saveErrorText({ status: 0 }, "rate"), "Server tidak terjangkau. Coba lagi.");
  assert.strictEqual(B.saveErrorText(null, "rate"), "");
});

test("the bulk edit request: the picked names, or the list's query for every matching record", () => {
  assert.deepStrictEqual(plain(B.bulkBody("item", "rate", 27500, { names: ["BRG-1", "BRG-2"] })), { model: "item", field: "rate", value: 27500, names: ["BRG-1", "BRG-2"] });
  assert.deepStrictEqual(plain(B.bulkBody("item", "uom", undefined, { names: ["BRG-1"] })), { model: "item", field: "uom", value: null, names: ["BRG-1"] });
  assert.deepStrictEqual(plain(B.bulkBody("deal", "source", "Pameran", { where: { filter: "stage == 'won'", q: "kopi", assignedTo: "me" } })),
    { model: "deal", field: "source", value: "Pameran", where: { filter: "stage == 'won'", q: "kopi", assigned_to: "me" } });
  assert.deepStrictEqual(plain(B.bulkBody("deal", "source", "x", { where: { filter: "", q: "", assignedTo: "" } })), { model: "deal", field: "source", value: "x", where: {} });
  assert.strictEqual(B.bulkErrorText({ status: 422, body: { errors: [{ code: "too_many_records", message: "Paling banyak 1.000 data sekali ubah. Saring dulu daftarnya." }] } }),
    "Paling banyak 1.000 data sekali ubah. Saring dulu daftarnya.");
  assert.strictEqual(B.bulkErrorText({ status: 409, code: "bulk_edit_busy", message: "Ubah massal sebelumnya masih berjalan." }), "Ubah massal sebelumnya masih berjalan.");
});

test("progress and result texts", () => {
  assert.strictEqual(B.bulkSummary({ updated: 995, failed: 5, skipped: 0 }), "995 diubah · 5 gagal");
  assert.strictEqual(B.bulkSummary({ updated: 1000, failed: 0, skipped: 0 }), "1.000 diubah");
  assert.strictEqual(B.bulkSummary({ updated: 0, failed: 0, skipped: 2 }), "0 diubah · 2 dilewati");
  assert.deepStrictEqual(plain(B.bulkProgress({ state: "running", done: 250, total: 1000 })), { now: 250, max: 1000, text: "250 dari 1.000" });
  assert.deepStrictEqual(plain(B.bulkProgress({ state: "queued", done: 0, total: 40 })), { now: 0, max: 40, text: "Menunggu giliran…" });
  assert.strictEqual(B.bulkEnded({ state: "running" }), false);
  for (const s of ["done", "cancelled", "failed"]) assert.strictEqual(B.bulkEnded({ state: s }), true);
  assert.strictEqual(B.bulkHash("blk_1 2"), "#/ubah-massal/blk_1%202");
});

test("a dynamic link's select model field is edited in the form only (contract 0142)", () => {
  const mm = { can: { write: true }, fields: [{ name: "jenis", type: "select" }, { name: "dokumen", type: "dynamic_link", model_field: "jenis" },
    { name: "tahap", type: "select" }, { name: "model_lain", type: "data" }, { name: "rujukan", type: "dynamic_link", model_field: "model_lain" }] };
  assert.deepStrictEqual(B.listEditableFields(mm).map((f) => f.name), ["tahap", "model_lain"]);
  assert.deepStrictEqual(B.bulkEditableFields(mm).map((f) => f.name), ["tahap", "model_lain"]);
});

test("a masked field (contract 0143) is edited neither in the list nor by Ubah kolom", () => {
  const mm = { can: { write: true }, fields: [{ name: "telepon", type: "data", masked: true }, { name: "nama", type: "data" }] };
  assert.strictEqual(B.isListEditable(mm, mm.fields[0]), false);
  assert.strictEqual(B.isBulkEditable(mm, mm.fields[0]), false);
  assert.strictEqual(B.isListEditable(mm, mm.fields[1]), true);
});
