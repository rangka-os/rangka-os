"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

// tree.js and list.js in one window, as index.html loads them (contract 0112 §7)
function load() {
  const w = {};
  for (const f of ["tree.js", "list.js"]) vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", f), "utf8"), { window: w }, { filename: f });
  return w.RangkaApp;
}
const plain = (x) => JSON.parse(JSON.stringify(x));

const MM = { tree: { parent: "induk", leaf_field: "is_group" }, fields: [{ name: "nama", type: "data" }, { name: "induk", type: "link", to: "kategori" }, { name: "is_group", type: "check" }] };
const ROWS = [
  { name: "K1", nama: "Semua", induk: "", is_group: true },
  { name: "K2", nama: "Minuman", induk: "K1", is_group: true },
  { name: "K3", nama: "Teh", induk: "K2", is_group: false },
  { name: "K4", nama: "Kopi", induk: "K2", is_group: false },
  { name: "K5", nama: "Roti", induk: "K1", is_group: false },
  { name: "K6", nama: "Yatim", induk: "HILANG", is_group: false }
];
const title = (r) => r.nama;

test("treeSpec reads tree: and isTreeGroup the leaf field", () => {
  const A = load();
  assert.deepStrictEqual(plain(A.treeSpec(MM)), { parent: "induk", leaf: "is_group" });
  assert.strictEqual(A.treeSpec({}), null);
  assert.strictEqual(A.treeSpec({ tree: {} }), null);
  const spec = A.treeSpec(MM);
  assert.strictEqual(A.isTreeGroup(spec, ROWS[0]), true);
  assert.strictEqual(A.isTreeGroup(spec, ROWS[2]), false);
  assert.strictEqual(A.isTreeGroup({ parent: "induk", leaf: "" }, ROWS[2]), true, "without a leaf field every node may have children");
});

test("treeOf builds the hierarchy, orders siblings by title and makes orphans roots", () => {
  const A = load();
  const t = A.treeOf(ROWS, A.treeSpec(MM), title);
  assert.deepStrictEqual(plain(t.roots), ["K1", "K6"]);
  assert.deepStrictEqual(plain(t.kids.K1), ["K2", "K5"]);
  assert.deepStrictEqual(plain(t.kids.K2), ["K4", "K3"], "Kopi before Teh");
  assert.strictEqual(t.parentOf.K3, "K2");
  // a loop in the data is cut where it closes
  const loop = A.treeOf([{ name: "A", induk: "B" }, { name: "B", induk: "A" }], { parent: "induk", leaf: "" });
  assert.strictEqual(loop.roots.length, 1);
});

test("visibleNodes shows only unfolded branches with depth and set positions", () => {
  const A = load();
  const t = A.treeOf(ROWS, A.treeSpec(MM), title);
  let v = A.visibleNodes(t, { K1: true });
  assert.deepStrictEqual(plain(v).map((x) => x.name), ["K1", "K2", "K5", "K6"]);
  assert.deepStrictEqual(plain(v[1]), { name: "K2", depth: 1, hasKids: true, open: false, setsize: 2, posinset: 1, parent: "K1" });
  v = A.visibleNodes(t, { K1: true, K2: true });
  assert.deepStrictEqual(plain(v).map((x) => x.name + ":" + x.depth), ["K1:0", "K2:1", "K4:2", "K3:2", "K5:1", "K6:0"]);
});

test("canParent refuses the node itself, its descendants and leaves", () => {
  const A = load();
  const spec = A.treeSpec(MM), t = A.treeOf(ROWS, spec, title);
  assert.strictEqual(A.canParent(t, spec, "K2", "K2"), false);
  assert.strictEqual(A.canParent(t, spec, "K1", "K3"), false, "a descendant (and a leaf)");
  assert.strictEqual(A.canParent(t, spec, "K1", "K2"), false, "a descendant group");
  assert.strictEqual(A.canParent(t, spec, "K3", "K5"), false, "Roti is a leaf");
  assert.strictEqual(A.canParent(t, spec, "K5", "K2"), true);
  assert.strictEqual(A.canParent(t, spec, "K5", ""), true, "a root");
});

test("moveTargets lists the groups a node may move under, indented, without its current parent", () => {
  const A = load();
  const spec = A.treeSpec(MM), t = A.treeOf(ROWS, spec, title);
  assert.deepStrictEqual(plain(A.moveTargets(t, spec, "K3", title)), [{ value: "", label: "(Paling atas)" }, { value: "K1", label: "Semua" }]);
  assert.deepStrictEqual(plain(A.moveTargets(t, spec, "K5", title)).map((o) => o.value), ["", "K2"]);
  assert.deepStrictEqual(plain(A.moveTargets(t, spec, "K1", title)), [], "a root group with every group below it");
});

test("a tree model offers and opens the Pohon view; a group link rolls up the tree", () => {
  const A = load();
  const META = { models: { kategori: MM, barang: { fields: [{ name: "kategori", type: "link", to: "kategori" }, { name: "pemasok", type: "link", to: "pemasok" }] }, pemasok: { fields: [] } } };
  assert.deepStrictEqual(plain(A.availableViews(META, "kategori")), ["list", "tree", "group", "report"]);
  assert.deepStrictEqual(plain(A.availableViews(META, "barang")), ["list", "group", "report"]);
  assert.strictEqual(A.loadListPrefs(null, "o", "kategori", META).view, "tree");
  assert.strictEqual(A.loadListPrefs(null, "o", "barang", META).view, "list");
  assert.strictEqual(A.rollupTree(META, "barang", "kategori"), "kategori");
  assert.strictEqual(A.rollupTree(META, "barang", "pemasok"), null);
  assert.strictEqual(A.groupFilter("kategori", "K2", "link", true), "(kategori == 'K2' || descendant_of(kategori, 'K2'))");
  assert.strictEqual(A.groupFilter("kategori", null, "link", true), "kategori == null");
});
