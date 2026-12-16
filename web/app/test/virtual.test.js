const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

// virtual.js with form.js, as index.html loads them (contract 0157 §7)
function load() {
  const w = {};
  for (const f of ["virtual.js", "form.js"]) {
    vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", f), "utf8"), { window: w }, { filename: f });
  }
  return w.RangkaApp;
}
const plain = (x) => JSON.parse(JSON.stringify(x));

const STOK = { label: { id: "Stok marketplace" }, virtual: { source: "connector", connector: "shop_mock", connector_label: "Toko uji" },
  can: { read: true, create: false, write: false, delete: false, print: false }, prints: [{ name: "x" }] };
const SALDO = { label: { id: "Saldo pelanggan" }, virtual: { source: "query" }, can: { read: true, create: false, write: false } };

test("virtualSource: the source as meta serves it; a stored model or a strange value has none", () => {
  const RA = load();
  assert.deepStrictEqual(plain(RA.virtualSource(STOK)), { source: "connector", label: "Toko uji" });
  assert.deepStrictEqual(plain(RA.virtualSource({ virtual: { source: "connector", connector: "shop_mock" } })), { source: "connector", label: "shop_mock" });
  assert.deepStrictEqual(plain(RA.virtualSource(SALDO)), { source: "query", label: "" });
  assert.strictEqual(RA.virtualSource({ label: { id: "Pelanggan" } }), null);
  assert.strictEqual(RA.virtualSource({ virtual: { source: "table" } }), null);
  assert.strictEqual(RA.virtualSource(null), null);
});

test("virtualNote: where the rows come from and that they are read only; nothing on a stored model", () => {
  const RA = load();
  assert.strictEqual(RA.virtualNote(STOK), "Dibaca langsung dari Toko uji · Hanya baca");
  assert.strictEqual(RA.virtualNote({ virtual: { source: "connector" } }), "Dibaca langsung dari penghubung · Hanya baca");
  assert.strictEqual(RA.virtualNote(SALDO), "Dihitung dari data lain · Hanya baca");
  assert.strictEqual(RA.virtualNote({}), "");
});

test("a virtual record's panel: info only, no files, comments, tasks, share, approvals, links or print", () => {
  const RA = load();
  const all = { attachments: true, comments: true, tasks: true, repeats: true, reminders: true, follow: true, approvals: true, links: true };
  const feats = RA.virtualFeatures(STOK, all);
  assert.deepStrictEqual(plain(RA.docPanelSections({ name: "SKU-1" }, feats, STOK).map((s) => s.id)), ["info"]);
  assert.strictEqual(all.comments, true, "the features passed in are not changed");
  // a stored model keeps them
  const stored = { label: { id: "Faktur" }, can: {} };
  assert.deepStrictEqual(plain(RA.docPanelSections({ name: "F-1" }, RA.virtualFeatures(stored, all), stored).map((s) => s.id)),
    ["info", "attachments", "comments", "tasks", "reminders", "share", "approvals", "links"]);
});

test("a virtual model's board never moves a card: the drop would be a write", () => {
  const w = {};
  for (const f of ["tree.js", "calendar.js", "gantt.js", "gallery.js", "virtual.js", "filterpanel.js", "shortcuts.js", "list.js"]) {
    vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", f), "utf8"), { window: w, Date }, { filename: f });
  }
  const meta = { models: { stok: Object.assign({}, STOK, { fields: [{ name: "status", type: "select" }] }), lead: { fields: [{ name: "status", type: "select" }] } } };
  assert.strictEqual(w.RangkaApp.movableBoard(meta, "stok", "status"), false);
  assert.strictEqual(w.RangkaApp.movableBoard(meta, "lead", "status"), true);
});
