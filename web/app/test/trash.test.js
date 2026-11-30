"use strict";
const test = require("node:test");
const assert = require("node:assert");

global.window = global;
require("../api.js");
require("../history.js");
require("../trash.js");
require("../shell.js");
const A = global.RangkaApp;
const plain = (x) => JSON.parse(JSON.stringify(x));

const MODELS = {
  produk: {
    trash: true,
    fields: [
      { name: "produk_name", type: "data", label: { id: "Nama" } },
      { name: "kind", type: "select", label: { id: "Jenis" }, options: [{ value: "minum", label: { id: "Minuman" } }] },
      { name: "aktif", type: "check", label: { id: "Aktif" } },
      { name: "note", type: "text", label: { id: "Catatan" } },
      { name: "secret", type: "data", label: { id: "Rahasia" }, hidden: true },
      { name: "parts", type: "table", of: "produk_part", label: { id: "Bahan" } }
    ]
  },
  produk_part: { fields: [{ name: "part", type: "data", label: { id: "Bahan" } }, { name: "qty", type: "int", label: { id: "Jml" } }] },
  catatan: { trash: false, fields: [] }
};

const DAY = 86400000;

test("trashDaysLeft and trashPurgeText count whole days, never below today", () => {
  const now = Date.parse("2026-11-30T10:00:00Z");
  assert.strictEqual(A.trashDaysLeft("2026-12-12T11:00:00Z", now), 12);
  assert.strictEqual(A.trashPurgeText("2026-12-12T11:00:00Z", now), "Terhapus permanen dalam 12 hari");
  assert.strictEqual(A.trashPurgeText(new Date(now + DAY + 60000).toISOString(), now), "Terhapus permanen besok");
  assert.strictEqual(A.trashPurgeText(new Date(now + 3600000).toISOString(), now), "Terhapus permanen hari ini");
  assert.strictEqual(A.trashDaysLeft("2026-11-01T00:00:00Z", now), 0);
  assert.strictEqual(A.trashDaysLeft("bukan tanggal", now), null);
  assert.strictEqual(A.trashPurgeText("", now), "");
});

test("trashError keeps the kernel's words for a reused name and a gone link, lists a save's checks", () => {
  assert.strictEqual(A.trashError({ status: 409, code: "name_taken", message: "Nama PRD-0001 sudah dipakai produk lain sejak dihapus" }), "Nama PRD-0001 sudah dipakai produk lain sejak dihapus");
  assert.strictEqual(A.trashError({ status: 409, code: "link_gone", message: "Tidak bisa dipulihkan karena …" }), "Tidak bisa dipulihkan karena …");
  assert.strictEqual(A.trashError({ status: 422, body: { errors: [{ message: "Nama wajib diisi" }, { message: "Harga harus positif" }] } }),
    "Tidak bisa dipulihkan: Nama wajib diisi · Harga harus positif");
  assert.strictEqual(A.trashError({ status: 403, code: "human_required", message: "x" }), "Menghapus permanen hanya bisa dilakukan pemilik lewat aplikasi.");
  assert.strictEqual(A.trashError({ status: 403, code: "permission_denied", message: "x" }), "Kamu tidak punya akses untuk ini.");
  assert.strictEqual(A.trashError({ status: 404 }), "Data ini sudah tidak ada di Sampah.");
  assert.strictEqual(A.trashError({ status: 0 }), "Tidak bisa terhubung ke server. Coba lagi.");
});

test("trashFields: the model's order, labels and texts; empty, hidden and system keys left out; child rows", () => {
  const v = plain(A.trashFields({ name: "PRD-0001", created_by: "a@b", produk_name: "Kopi", kind: "minum", aktif: true, note: "", secret: "x",
    parts: [{ name: "ROW-1", part: "Susu", qty: 2 }, { name: "ROW-2", part: "Gula", qty: 1000 }] }, MODELS, "produk"));
  assert.deepStrictEqual(v.fields, [{ label: "Nama", value: "Kopi" }, { label: "Jenis", value: "Minuman" }, { label: "Aktif", value: "Ya" }]);
  assert.deepStrictEqual(v.tables, [{ label: "Bahan", rows: [[{ label: "Bahan", value: "Susu" }, { label: "Jml", value: "2" }], [{ label: "Bahan", value: "Gula" }, { label: "Jml", value: "1.000" }]] }]);
  // a model the site no longer has (the owner's view): its keys as they are
  const gone = plain(A.trashFields({ name: "X-1", judul: "Lama" }, MODELS, "hilang"));
  assert.deepStrictEqual(gone.fields, [{ label: "judul", value: "Lama" }]);
});

test("trashTitle and trashHash", () => {
  assert.strictEqual(A.trashTitle({ name: "PRD-0001", title: "Kopi" }), "Kopi");
  assert.strictEqual(A.trashTitle({ name: "PRD-0001", title: "" }), "PRD-0001");
  assert.strictEqual(A.trashHash({ model: "produk", uid: "6f1c2b8e-1d2a-4c3b-9e4f-5a6b7c8d9e0f" }), "#/sampah/produk/6f1c2b8e-1d2a-4c3b-9e4f-5a6b7c8d9e0f");
});

test("Sampah routes, the pinned entry and the restored verb", () => {
  assert.deepStrictEqual(plain(A.parseRoute("#/sampah")), { kind: "trash" });
  assert.deepStrictEqual(plain(A.parseRoute("#/sampah/produk/6f1c")), { kind: "trash", model: "produk", uid: "6f1c" });
  assert.strictEqual(A.navId({ kind: "trash", model: "produk", uid: "x" }), "sampah");
  const meta = { models: MODELS, apps: [] };
  assert.ok(plain(A.sideNav(meta, { trash: true })).pinned.some((i) => i.id === "sampah" && i.label === "Sampah"));
  assert.ok(!plain(A.sideNav(meta, {})).pinned.some((i) => i.id === "sampah"));
  assert.strictEqual(A.historyAction("restored"), "memulihkan dari Sampah");
});

test("features: Sampah is on when /meta says a model keeps a bin", async () => {
  const RA = global.RangkaAppAPI;
  const ok = (body) => () => Promise.resolve({ ok: true, status: 200, headers: { get: () => "application/json" }, text: () => Promise.resolve(JSON.stringify(body)), json: () => Promise.resolve(body) });
  const on = await RA({ fetch: ok({ data: [] }) }).features({ models: MODELS }, { orgs: [] });
  assert.strictEqual(on.trash, true);
  const off = await RA({ fetch: ok({ data: [] }) }).features({ models: { catatan: { trash: false } } }, { orgs: [] });
  assert.strictEqual(off.trash, false);
});
