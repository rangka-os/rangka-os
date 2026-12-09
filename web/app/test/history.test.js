"use strict";
const test = require("node:test");
const assert = require("node:assert");

global.window = global;
require("../api.js");
require("../history.js");
const A = global.RangkaApp;
const plain = (x) => JSON.parse(JSON.stringify(x));

const MODELS = {
  penjualan: {
    fields: [
      { name: "buyer", type: "data", label: { id: "Pembeli" } },
      { name: "order_type", type: "select", label: { id: "Jenis pesanan" }, options: [{ value: "takeaway", label: { id: "Bawa pulang" } }, { value: "dine_in", label: { id: "Makan di sini" } }] },
      { name: "member", type: "check", label: { id: "Member" } },
      { name: "date", type: "date", label: { id: "Tanggal" } },
      { name: "secret_flag", type: "data", label: { id: "Penanda" }, hidden: true },
      { name: "items", type: "table", of: "penjualan_baris", label: { id: "Barang" } }
    ]
  },
  penjualan_baris: {
    fields: [
      { name: "menu", type: "link", to: "menu", label: { id: "Menu" } },
      { name: "qty", type: "int", label: { id: "Jml" } },
      { name: "price", type: "currency", label: { id: "Harga" } }
    ]
  }
};

test("historyAction names each op in Indonesian", () => {
  assert.deepStrictEqual(["created", "updated", "submitted", "cancelled", "deleted"].map(A.historyAction),
    ["membuat", "mengubah", "mengajukan", "membatalkan", "menghapus"]);
});

test("historyWho: the member, or Sistem for kernel work, Tamu for an order page", () => {
  assert.strictEqual(A.historyWho({ actor: "kasir@kopi.id", actor_kind: "person" }), "kasir@kopi.id");
  assert.strictEqual(A.historyWho({ actor: "flow:catat", actor_kind: "system" }), "Sistem");
  assert.strictEqual(A.historyWho({ actor: "system", actor_kind: "system" }), "Sistem");
  assert.strictEqual(A.historyWho({ actor: "portal:pl_1", actor_kind: "guest" }), "Tamu (halaman pesan)");
});

test("historyVia: a person in the app says nothing; tokens, imports, devices, schedules and flows do", () => {
  assert.deepStrictEqual(A.historyVia({ via: "api", actor_kind: "person" }), []);
  assert.deepStrictEqual(A.historyVia({ via: "api", actor_kind: "token" }), ["lewat token API"]);
  assert.deepStrictEqual(A.historyVia({ via: "api", actor_kind: "assistant" }), ["lewat asisten"]);
  assert.deepStrictEqual(A.historyVia({ via: "import" }), ["lewat impor"]);
  assert.deepStrictEqual(A.historyVia({ via: "device", device: "K1" }), ["dari perangkat K1"]);
  assert.deepStrictEqual(A.historyVia({ via: "schedule", flow: "tagih", actor_kind: "system" }, { tagih: { label: { id: "Tagihan bulanan" } } }),
    ["terjadwal", "oleh alur Tagihan bulanan"]);
  assert.deepStrictEqual(A.historyVia({ via: "api", flow: "tanpa_label" }), ["oleh alur tanpa_label"]);
  assert.deepStrictEqual(A.historyVia({ via: "", hook: "stock.post_moves" }), ["otomatis (stock.post_moves)"]);
  assert.deepStrictEqual(A.historyVia({ via: "mcp" }), ["lewat MCP"]);
});

test("historyTime: day month year and hours.minutes; raw text when not a date", () => {
  assert.match(A.historyTime("2026-11-29T03:12:09Z"), /^\d{1,2} (Nov|Des) 2026 \d{2}\.\d{2}$/);
  assert.strictEqual(A.historyTime("kemarin"), "kemarin");
  assert.strictEqual(A.historyTime(""), "");
});

test("historyText formats values by field type; empty reads kosong", () => {
  const f = (n, m = "penjualan") => MODELS[m].fields.find((x) => x.name === n);
  assert.strictEqual(A.historyText(f("order_type"), "dine_in"), "Makan di sini");
  assert.strictEqual(A.historyText(f("member"), true), "Ya");
  assert.strictEqual(A.historyText(f("member"), false), "Tidak");
  assert.strictEqual(A.historyText(f("buyer"), ""), "kosong");
  assert.strictEqual(A.historyText(f("price", "penjualan_baris"), 18000), "Rp 18.000");
  assert.strictEqual(A.historyText(f("qty", "penjualan_baris"), 1200), "1.200");
  assert.strictEqual(A.historyText(f("date"), "2026-11-29"), "29 Nov 2026");
  assert.strictEqual(A.historyText(null, { a: 1 }), '{"a":1}');
});

test("historyEntries: old → new per field, a created version without old, rows added, removed and changed", () => {
  const upd = {
    op: "updated",
    fields: [
      { field: "buyer", label: "Pembeli", old: "Budi", new: "Bu Sari" },
      { field: "secret_flag", label: "Penanda", old: "a", new: "b" },
      { field: "pin", label: "PIN", changed: true },
      { field: "order_type", label: "Jenis pesanan", old: "takeaway", new: "dine_in", truncated: false }
    ],
    tables: [{ field: "items", label: "Barang", rows: [
      { op: "changed", row: "r1", idx: 1, fields: [{ field: "qty", label: "Jml", old: 1, new: 2 }] },
      { op: "added", row: "r3", idx: 3, values: { qty: 1, menu: "MNU-0004" } },
      { op: "removed", row: "r2", idx: 2, values: { menu: "MNU-0002" } }
    ] }]
  };
  assert.deepStrictEqual(plain(A.historyEntries(upd, MODELS, "penjualan")), {
    fields: [
      { label: "Pembeli", to: "Bu Sari", truncated: false, from: "Budi" },
      { label: "PIN", changed: true },
      { label: "Jenis pesanan", to: "Makan di sini", truncated: false, from: "Bawa pulang" }
    ],
    rows: [
      { title: "Barang · baris 1 diubah", op: "changed", fields: [{ label: "Jml", to: "2", truncated: false, from: "1" }] },
      { title: "Barang · baris 3 ditambah", op: "added", values: [{ label: "Menu", to: "MNU-0004" }, { label: "Jml", to: "1" }] },
      { title: "Barang · baris 2 dihapus", op: "removed", values: [{ label: "Menu", to: "MNU-0002" }] }
    ]
  }, "a hidden: true field is left out as on the form; values follow the child model's field order");
  const created = A.historyEntries({ op: "created", fields: [{ field: "buyer", label: "Pembeli", new: "Budi" }], tables: [] }, MODELS, "penjualan");
  assert.deepStrictEqual(plain(created.fields), [{ label: "Pembeli", to: "Budi", truncated: false }]);
  const cut = A.historyEntries({ op: "updated", fields: [{ field: "buyer", old: "a", new: "bbbb", truncated: true }] }, MODELS, "penjualan");
  assert.strictEqual(cut.fields[0].truncated, true);
  assert.strictEqual(cut.fields[0].label, "Pembeli", "the meta label when the answer carries none");
});

test("historyEntries: a changed row with nothing left to show is dropped", () => {
  const v = { op: "updated", fields: [], tables: [{ field: "items", label: "Barang", rows: [{ op: "changed", row: "r", idx: 1, fields: [] }] }] };
  assert.deepStrictEqual(plain(A.historyEntries(v, MODELS, "penjualan").rows), []);
});

test("historyEntries: a version too large to keep its rows says how many changed", () => {
  const v = { op: "created", fields: [], tables: [{ field: "items", label: "Barang", rows: [], counts: { added: 10000, removed: 0 } }] };
  assert.deepStrictEqual(plain(A.historyEntries(v, MODELS, "penjualan").rows),
    [{ title: "Barang · 10000 baris ditambah (rinciannya terlalu besar untuk disimpan)", op: "counts" }]);
});

test("historyView: an empty page with next offers more, never the empty state", () => {
  assert.strictEqual(A.historyView(null, null), "loading");
  assert.strictEqual(A.historyView([], null), "empty");
  assert.strictEqual(A.historyView([], "17613"), "more");
  assert.strictEqual(A.historyView([{ id: "1" }], "1"), "list");
});

const WF_MODELS = {
  bayar: {
    fields: [{ name: "state", type: "select", options: [] }],
    workflow: {
      field: "state", initial: "draft",
      states: [{ name: "draft", label: { id: "Draf" } }, { name: "diperiksa", label: { id: "Diperiksa" } }],
      transitions: [{ name: "ajukan", label: { id: "Ajukan" }, from: ["draft"], to: "diperiksa" }]
    }
  }
};

test("transitioned: the verb, and the entry reads <transisi>: <dari> → <ke> with labels from meta", () => {
  assert.strictEqual(A.historyAction("transitioned"), "memindahkan tahap");
  const v = { op: "transitioned", transition: { name: "ajukan", label: "ajukan", from: "draft", from_label: "draft", to: "diperiksa", to_label: "diperiksa" }, fields: [] };
  assert.strictEqual(A.historyEntries(v, WF_MODELS, "bayar").transition, "Ajukan: Draf → Diperiksa");
});

test("transitioned: without meta for a state the server's labels, then the names, stand in", () => {
  const v = { op: "transitioned", transition: { name: "lunas", label: "Lunas", from: "a", from_label: "Tahap A", to: "b", to_label: "b" } };
  assert.strictEqual(A.historyEntries(v, WF_MODELS, "bayar").transition, "Lunas: Tahap A → b");
  assert.strictEqual(A.historyEntries({ op: "transitioned", fields: [] }, WF_MODELS, "bayar").transition, undefined, "hidden: no entry");
  assert.strictEqual(A.historyEntries({ op: "updated", fields: [] }, WF_MODELS, "bayar").transition, undefined);
});

// Contract 0124 §7: a rename and both sides of a merge in Riwayat.
test("historyAction reads renamed and merged", () => {
  assert.strictEqual(A.historyAction("renamed"), "mengganti nama");
  assert.strictEqual(A.historyAction("merged", { merge: { from: "C-2" } }), "menggabungkan C-2 ke record ini");
  assert.strictEqual(A.historyAction("merged", { merge: { into: "C-1" } }), "menggabungkan record ini ke C-1");
  assert.strictEqual(A.historyAction("merged", 3), "menggabungkan");
});
