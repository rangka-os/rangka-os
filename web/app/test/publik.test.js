"use strict";
const test = require("node:test");
const assert = require("node:assert");

global.window = global;
require("../publik.js");
const A = global.RangkaApp;
const plain = (x) => JSON.parse(JSON.stringify(x));

test("openPages keeps catalogue, intake and booking pages, by label", () => {
  const list = [{ name: "c", type: "booking", label: "Reservasi" }, { name: "b", type: "intake", label: "Kontak" }, { name: "o", type: "order_page", label: "Pesan" }, { name: "a", type: "catalogue", label: "Katalog" }, { name: "r", type: "receipt", label: "Struk" }];
  assert.deepStrictEqual(A.openPages(list).map((p) => p.name), ["a", "b", "c"]);
  assert.deepStrictEqual(A.openPages(null), []);
});

test("publicRows: an unanchored page has one row, off when it has no link or a closed one", () => {
  const page = { name: "kontak", type: "intake", anchor: null };
  assert.deepStrictEqual(plain(A.publicRows(page, [])), [{ link: null, on: false }]);
  assert.deepStrictEqual(plain(A.publicRows(page, [{ id: "1", closed_at: "2026-12-01T00:00:00Z" }])), [{ link: { id: "1", closed_at: "2026-12-01T00:00:00Z" }, on: false }]);
  assert.deepStrictEqual(plain(A.publicRows(page, [{ id: "1", closed_at: null }])), [{ link: { id: "1", closed_at: null }, on: true }]);
});

test("publicRows: anchored rows sorted by title", () => {
  const page = { name: "katalog", type: "catalogue", anchor: { model: "outlet", title: "Outlet" } };
  const rows = A.publicRows(page, [{ id: "1", title: "Toko Zeta" }, { id: "2", title: "alfa", closed_at: "2026-12-01T00:00:00Z" }, { id: "3", title: "Beta" }]);
  assert.deepStrictEqual(rows.map((r) => [r.link.id, r.on]), [["2", false], ["3", true], ["1", true]]);
  assert.deepStrictEqual(A.publicRows(page, []), []);
});

test("qrFileName and viewsText", () => {
  assert.strictEqual(A.qrFileName({ name: "kontak" }, { slug: "" }), "qr-kontak.png");
  assert.strictEqual(A.qrFileName({ name: "katalog" }, { slug: "toko-a" }), "qr-katalog-toko-a.png");
  assert.strictEqual(A.viewsText({ views: 0 }), "Belum pernah dibuka");
  assert.strictEqual(A.viewsText({ views: 12, last_view_at: new Date(2026, 11, 2, 10, 5).toISOString() }), "12 kali dibuka · terakhir 2 Des 10.05");
  assert.strictEqual(A.viewsText({ views: 3, last_view_at: null }), "3 kali dibuka");
});

// ---- Buat formulir (contract 0129 §6)
const META = {
  models: {
    lead: { label: { id: "Prospek" }, fields: [
      { name: "lead_name", type: "data", label: { id: "Nama" }, personal: true },
      { name: "phone", type: "phone", label: { id: "Telepon" }, personal: true },
      { name: "email", type: "email", label: { id: "Email" } },
      { name: "message", type: "text", label: { id: "Pesan" }, required: true },
      { name: "budget", type: "currency", label: { id: "Anggaran" } },
      { name: "owner", type: "link", to: "user", label: { id: "Pemilik" } },
      { name: "score", type: "int", label: { id: "Skor" }, hidden_for: ["sales_rep"] },
      { name: "total", type: "currency", label: { id: "Total" }, compute: "budget * 2" },
    ] },
    lead_line: { is_child: true, fields: [{ name: "x", type: "data" }] },
    settings: { single: true, fields: [{ name: "y", type: "data" }] },
    log: { label: { id: "Log" }, fields: [{ name: "data", type: "json" }] },
  },
  roles: { sales_manager: { label: { id: "Manajer penjualan" } } },
};

test("formModels keeps documents with a field a visitor may fill", () => {
  assert.deepStrictEqual(A.formModels(META).map((m) => m.name), ["lead"]);
});
test("formFields drops links, hidden and computed fields and marks personal ones", () => {
  assert.deepStrictEqual(A.formFields(META, "lead").map((f) => f.name + (f.personal ? "*" : "") + (f.required ? "!" : "")),
    ["lead_name*", "phone*", "email", "message!", "budget"]);
});
test("visitorOptions offers fields of a fitting type per key", () => {
  assert.deepStrictEqual(A.visitorOptions(META, "lead", "name").map((f) => f.name), ["lead_name", "message"]);
  assert.deepStrictEqual(A.visitorOptions(META, "lead", "phone").map((f) => f.name), ["lead_name", "phone"]);
  assert.deepStrictEqual(A.visitorOptions(META, "lead", "email").map((f) => f.name), ["lead_name", "email"]);
});
test("formName slugs the label and avoids taken names", () => {
  assert.strictEqual(A.formName("Keluhan Pelanggan!", []), "keluhan_pelanggan");
  assert.strictEqual(A.formName("Keluhan", ["keluhan", "keluhan_2"]), "keluhan_3");
  assert.strictEqual(A.formName("123 Daftar", []), "f_123_daftar");
  assert.strictEqual(A.formName("Ëmail café", []), "email_cafe");
  assert.strictEqual(A.formName("", []), "formulir");
});
test("formDraft guesses the visitor and starts with the required fields and consent for personal data", () => {
  const d = A.formDraft(META, "lead", "Toko Sari");
  assert.deepStrictEqual(plain(d.visitor), { name: { field: "lead_name", required: true }, phone: { field: "phone", required: false }, email: { field: "email", required: false } });
  assert.deepStrictEqual(plain(d.fields), [{ field: "message", required: true }]);
  assert.strictEqual(d.consentOn, true);
  assert.match(d.consent, /Toko Sari/);
  assert.deepStrictEqual(d.notify, ["owner"]);
});
test("formProblem names the first gap", () => {
  const d = A.formDraft(META, "lead", "");
  assert.strictEqual(A.formProblem(d), "Isi judul formulir dulu.");
  d.label = "Kontak";
  assert.strictEqual(A.formProblem(d), "");
  d.fields = [];
  assert.strictEqual(A.formProblem(d), "Pilih paling sedikit satu isian.");
  d.fields = [{ field: "message" }]; d.daily_max = 0;
  assert.strictEqual(A.formProblem(d), "Batas kiriman per hari 1 sampai 2000.");
});
test("opsIntakeForm creates a new file: type first, then the rest as one patch", () => {
  const d = A.formDraft(META, "lead", "Toko Sari");
  d.name = "kontak"; d.label = "Kontak kami"; d.attachOn = true; d.attachments = { max_files: 2, accept: ["image"], required: true };
  const c = A.opsIntakeForm(d, null);
  assert.strictEqual(c.title, "Buat formulir publik Kontak kami");
  assert.strictEqual(c.ops[0].op, "create");
  assert.strictEqual(c.ops[0].path, "portal/kontak.rk");
  assert.match(c.ops[0].content, /portal\.json\ntype: intake\n$/);
  const p = c.ops[1].patch;
  assert.deepStrictEqual(p.map((o) => o.op + " " + o.path), ["add /model", "add /label", "add /visitor", "add /fields", "add /thanks", "add /consent", "add /attachments", "add /notify"]);
  assert.deepStrictEqual(p.find((o) => o.path === "/attachments").value, { max_files: 2, accept: ["image"], required: true });
  assert.deepStrictEqual(p.find((o) => o.path === "/visitor").value, { name: { field: "lead_name", required: true }, phone: { field: "phone" }, email: { field: "email" } });
});
test("opsIntakeForm patches an existing file: replace what changed, remove what was turned off, keep the rest", () => {
  const parsed = { type: "intake", model: "lead", label: { id: "Kontak", en: "Contact" }, fields: [{ field: "message", required: true }],
    thanks: { id: "Makasih" }, consent: { id: "Setuju" }, share: ["sales_manager"], notify: ["owner"] };
  const spec = A.specFromFile("kontak", parsed);
  spec.label = "Kontak kami"; spec.consentOn = false; spec.fields.push({ field: "budget" });
  const c = A.opsIntakeForm(spec, { parsed });
  assert.strictEqual(c.ops.length, 1);
  assert.strictEqual(c.title, "Ubah formulir publik Kontak kami");
  assert.deepStrictEqual(plain(c.ops[0].patch), [
    { op: "replace", path: "/label", value: { id: "Kontak kami", en: "Contact" } },
    { op: "replace", path: "/fields", value: [{ field: "message", required: true }, { field: "budget" }] },
    { op: "remove", path: "/consent" },
  ]);
  // nothing changed: no ops
  assert.deepStrictEqual(A.opsIntakeForm(A.specFromFile("kontak", parsed), { parsed }).ops, []);
});
