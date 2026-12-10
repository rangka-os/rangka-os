"use strict";
const test = require("node:test");
const assert = require("node:assert");

global.window = global;
require("../api.js");
require("../import.js");
const A = global.RangkaApp;
const plain = (x) => JSON.parse(JSON.stringify(x));

test("importList sorts by label and falls back to the name", () => {
  const meta = { imports: { b: { label: { id: "Zebra" } }, a: { label: { id: "Alfa" } }, c: {} } };
  assert.deepStrictEqual(A.importList(meta).map((i) => [i.name, i.label]), [["a", "Alfa"], ["c", "C"], ["b", "Zebra"]]);
  assert.deepStrictEqual(A.importList({}), []);
});

test("accept puts the import's source first", () => {
  assert.strictEqual(A.importAccept({ source: "csv" }), ".csv,.xlsx");
  assert.strictEqual(A.importAccept({ source: "xlsx" }), ".xlsx,.csv");
});

test("checkImportFile refuses over 20 MB and empty files", () => {
  assert.strictEqual(A.checkImportFile({ size: 20 * 1024 * 1024 }), null);
  assert.strictEqual(A.checkImportFile({ size: 20 * 1024 * 1024 + 1 }), "Ukuran file maksimal 20 MB");
  assert.strictEqual(A.checkImportFile({ size: 0 }), "File kosong tidak bisa diimpor");
  assert.strictEqual(A.checkImportFile(null), "Pilih file yang mau diimpor");
});

test("importError maps the server's codes", () => {
  assert.strictEqual(A.importError({ status: 413, code: "too_large" }), "Ukuran file maksimal 20 MB");
  assert.match(A.importError({ status: 403, code: "permission_denied" }), /^Kamu tidak punya akses/);
  assert.strictEqual(A.importError({ status: 409, code: "already_imported", message: "Sebagian baris sudah diimpor, unggah ulang file" }), "Sebagian baris sudah diimpor, unggah ulang file");
  assert.strictEqual(A.importError({ status: 422, code: "import_empty" }), "File ini tidak punya baris data");
  assert.strictEqual(A.importError({ status: 422, code: "unknown_outlet", message: "outlet tidak dikenal" }), "outlet tidak dikenal");
  assert.strictEqual(A.importError({ status: 0, code: "network" }), "Tidak bisa terhubung ke server. Coba lagi.");
});

test("previewColumns labels keys from the model's fields", () => {
  const model = { fields: [{ name: "item_name", label: { id: "Nama barang" }, type: "data" }, { name: "rate", label: { id: "Harga jual" }, type: "currency" }] };
  const cols = A.previewColumns(model, [{ item_name: "A", rate: 1000, extra: 1 }]);
  assert.deepStrictEqual(cols.map((c) => [c.key, c.label]), [["item_name", "Nama barang"], ["rate", "Harga jual"], ["extra", "extra"]]);
  // the kernel sends keys sorted (item_name, rate, uom); columns follow the model's field order
  const m3 = { fields: [{ name: "item_name" }, { name: "uom", label: { id: "Satuan" } }, { name: "rate", label: { id: "Harga jual" } }] };
  assert.deepStrictEqual(A.previewColumns(m3, [{ extra: 1, item_name: "A", rate: 1, uom: "Pcs" }]).map((c) => c.key), ["item_name", "uom", "rate", "extra"]);
  assert.deepStrictEqual(plain(A.previewColumns(null, [])), []);
});

test("formatCell: rupiah, dates, options, child lines", () => {
  assert.strictEqual(A.formatCell({ type: "currency" }, 1250000), "Rp 1.250.000");
  assert.strictEqual(A.formatCell({ type: "date" }, "2026-10-27"), "27 Okt 2026");
  assert.strictEqual(A.formatCell({ type: "select", options: [{ value: "new", label: { id: "Baru" } }] }, "new"), "Baru");
  assert.strictEqual(A.formatCell({ type: "check" }, true), "Ya");
  assert.strictEqual(A.formatCell(null, [1, 2, 3]), "3 baris");
  assert.strictEqual(A.formatCell(null, null), "");
});

test("createdText and skippedText come from the server's answer", () => {
  assert.strictEqual(A.createdText({ records: ["A", "B", "C"] }), "3 data dibuat");
  assert.strictEqual(A.createdText({}), "0 data dibuat");
  assert.strictEqual(A.skippedText({ skipped: 2 }), "2 baris dilewati (sudah diimpor)");
  assert.strictEqual(A.skippedText({ skipped: 0 }), "");
});

test("importError: outlet_required and unknown_outlet (the server's message, else a plain one)", () => {
  assert.strictEqual(A.importError({ status: 400, code: "outlet_required", message: "outlet wajib" }), "Pilih outlet dulu");
  assert.strictEqual(A.importError({ status: 422, code: "unknown_outlet", message: "Outlet OUT-09 tidak dikenal" }), "Outlet OUT-09 tidak dikenal");
  assert.strictEqual(A.importError({ status: 422, code: "unknown_outlet" }), "Outlet ini tidak dikenal untuk impor ini. Pilih outlet lain.");
});

// Contract 0132: imports that update records.
test("modeIntro says how an update or upsert import finds records", () => {
  assert.strictEqual(A.importModeIntro({ mode: "create" }, "barang"), "");
  assert.strictEqual(A.importModeIntro({ mode: "update", match: "sku", match_column: "SKU" }, "barang"),
    'Hanya mengubah barang yang sudah ada, dicari lewat kolom "SKU". Sel yang kosong tidak mengubah isi.');
  assert.strictEqual(A.importModeIntro({ mode: "upsert", match: "sku" }, "barang"),
    'Data dicocokkan lewat kolom "sku": yang sudah ada diubah, yang belum ada dibuat. Sel yang kosong tidak mengubah isi.');
});

test("changeSummary counts created, changed and unchanged records", () => {
  assert.strictEqual(A.importChangeSummary({ created: 1, updated: 2, unchanged: 5 }), "1 baru · 2 diubah · 5 tidak berubah");
  assert.strictEqual(A.importChangeSummary({ updated: 3 }), "3 diubah");
  assert.strictEqual(A.importChangeSummary({}), "Tidak ada perubahan");
});

const META = { models: {
  item: { fields: [{ name: "item_name", label: { id: "Nama barang" }, type: "data" }, { name: "rate", label: { id: "Harga" }, type: "currency" },
    { name: "tags", label: { id: "Label" }, type: "multilink" }] },
  stock_count: { fields: [{ name: "code", type: "data", label: { id: "Kode" } }, { name: "lines", type: "table", of: "stock_count_line" }] },
  stock_count_line: { fields: [{ name: "item", type: "link", label: { id: "Barang" } }, { name: "qty", type: "float", label: { id: "Qty" } }] },
} };

test("fieldChangeText and lineChangeText format values as the preview does", () => {
  const item = META.models.item;
  assert.strictEqual(A.importFieldChangeText(item, { field: "rate", from: 20000, to: 25000 }), "Harga: Rp 20.000 → Rp 25.000");
  assert.strictEqual(A.importFieldChangeText(item, { field: "rate", from: null, to: 9000 }, true), "Harga: Rp 9.000");
  assert.strictEqual(A.importFieldChangeText(item, { field: "item_name", from: "A", to: null }), "Nama barang: A → (kosong)");
  assert.strictEqual(A.importFieldChangeText(item, { field: "tags", from: [], to: ["GRP-01", "GRP-02"] }), "Label: (kosong) → GRP-01, GRP-02");
  const line = META.models.stock_count_line;
  assert.strictEqual(A.importLineChangeText(line, { index: 2, action: "changed", fields: [{ field: "qty", from: 4, to: 6 }] }), "Baris 2: Qty 4 → 6");
  assert.strictEqual(A.importLineChangeText(line, { index: 3, action: "added", fields: [{ field: "item", from: null, to: "BRG-0003" }, { field: "qty", from: null, to: 3 }] }),
    "Baris 3 ditambah (Barang: BRG-0003, Qty: 3)");
  assert.strictEqual(A.importLineChangeText(line, { index: 4, action: "removed" }), "Baris 4 dihapus");
});

test("changeTexts lists fields, then child rows and the rows not listed", () => {
  const c = { action: "update", fields: [{ field: "code", from: "A", to: "B" }], lines: [{ index: 1, action: "removed" }],
    lines_count: { added: 60, changed: 0, removed: 1 } };
  assert.deepStrictEqual(plain(A.importChangeTexts(META, "stock_count", c)), ["Kode: A → B", "Baris 1 dihapus", "…dan 60 perubahan baris lain"]);
  assert.deepStrictEqual(plain(A.importChangeTexts(META, "item", { action: "unchanged", fields: [] })), ["Tidak berubah"]);
  assert.deepStrictEqual(plain(A.importChangeTexts(META, "item", { action: "create", fields: [{ field: "rate", from: null, to: 1000 }] })), ["Harga: Rp 1.000"]);
});

test("valuesBody sends only the picked values", () => {
  assert.strictEqual(A.importValuesBody({}), "");
  assert.strictEqual(A.importValuesBody({ unit: { lusin: "" } }), "");
  assert.deepStrictEqual(JSON.parse(A.importValuesBody({ unit: { lusin: "UOM-02", kodi: "" }, "lines.item": { "TH-X": "BRG-0007" } })),
    { unit: { lusin: "UOM-02" }, "lines.item": { "TH-X": "BRG-0007" } });
});

test("doneText counts created and changed records for update imports", () => {
  assert.strictEqual(A.importDoneText({ mode: "upsert", created: 2, updated: 3, records: ["a", "b", "c", "d", "e"] }), "2 data dibuat · 3 data diubah");
  assert.strictEqual(A.importDoneText({ mode: "update", updated: 1 }), "1 data diubah");
  assert.strictEqual(A.importDoneText({ mode: "create", records: ["a"] }), "1 data dibuat");
});

test("importError maps import_stale and bad_values", () => {
  assert.match(A.importError({ status: 409, code: "import_stale", message: "x" }), /berubah sejak pratinjau/);
  assert.match(A.importError({ status: 400, code: "bad_values" }), /Pilihan nilai tidak valid/);
});
