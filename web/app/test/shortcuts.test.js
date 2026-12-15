const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

// shortcuts.js pure helpers (contract 0147 §2)
function load() {
  const w = {};
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "shortcuts.js"), "utf8"), { window: w }, { filename: "shortcuts.js" });
  return w.RangkaApp;
}
const plain = (x) => JSON.parse(JSON.stringify(x));
const el = (tag, attrs, extra) => Object.assign({ nodeType: 1, tagName: tag.toUpperCase(), type: (attrs || {}).type, getAttribute: (k) => ((attrs || {})[k] === undefined ? null : attrs[k]) }, extra || {});

test("isEditable: text fields, textareas, selects, contenteditable and text roles; not checkboxes or buttons", () => {
  const A = load();
  for (const e of [el("input", {}), el("input", { type: "text" }), el("input", { type: "search" }), el("input", { type: "number" }), el("input", { type: "date" }),
    el("textarea"), el("select"), el("div", { contenteditable: "true" }), el("div", {}, { isContentEditable: true }), el("div", { role: "combobox" }), el("span", { role: "textbox" })]) {
    assert.strictEqual(A.isEditable(e), true, e.tagName + " " + (e.type || ""));
  }
  for (const e of [el("input", { type: "checkbox" }), el("input", { type: "radio" }), el("input", { type: "button" }), el("button"), el("a"), el("div"), el("tr"), null, { nodeType: 3 }]) {
    assert.strictEqual(A.isEditable(e), false, e && e.tagName);
  }
});

test("shortcutFor: character keys never in an input or with a modifier; chords outside fields and in the form's own", () => {
  const A = load();
  const k = (key, o) => Object.assign({ key: key, ctrlKey: false, metaKey: false, altKey: false, shiftKey: false }, o || {});
  assert.strictEqual(A.shortcutFor(k("?", { shiftKey: true }), {}), "help");
  assert.strictEqual(A.shortcutFor(k("/"), {}), "search");
  assert.strictEqual(A.shortcutFor(k("n"), {}), "new");
  assert.strictEqual(A.shortcutFor(k("j"), {}), "next");
  assert.strictEqual(A.shortcutFor(k("k"), {}), "prev");
  assert.strictEqual(A.shortcutFor(k("x"), {}), null);
  assert.strictEqual(A.shortcutFor(k("N", { shiftKey: true }), {}), null, "Shift+N types a capital");
  for (const key of ["?", "/", "n", "j", "k"]) {
    assert.strictEqual(A.shortcutFor(k(key), { editable: true }), null, key + " in an input types the letter");
    assert.strictEqual(A.shortcutFor(k(key), { editable: true, inForm: true }), null, key + " in a form field types the letter");
    assert.strictEqual(A.shortcutFor(k(key, { ctrlKey: true }), {}), null);
    assert.strictEqual(A.shortcutFor(k(key, { altKey: true }), {}), null);
  }
  assert.strictEqual(A.shortcutFor(k("s", { ctrlKey: true }), {}), "save");
  assert.strictEqual(A.shortcutFor(k("S", { metaKey: true }), {}), "save");
  assert.strictEqual(A.shortcutFor(k("Enter", { ctrlKey: true }), {}), "submit");
  assert.strictEqual(A.shortcutFor(k("s", { ctrlKey: true }), { editable: true, inForm: true }), "save", "Ctrl+S saves what is being typed");
  assert.strictEqual(A.shortcutFor(k("Enter", { metaKey: true }), { editable: true, inForm: true }), "submit");
  assert.strictEqual(A.shortcutFor(k("s", { ctrlKey: true }), { editable: true }), null, "not in the search box or a dialog's field");
  assert.strictEqual(A.shortcutFor(k("Enter", { ctrlKey: true }), { editable: true }), null, "the comment box keeps Ctrl+Enter");
  assert.strictEqual(A.shortcutFor(k("s", { ctrlKey: true, metaKey: true }), {}), null);
  assert.strictEqual(A.shortcutFor(k("s", { ctrlKey: true, altKey: true }), {}), null);
  assert.strictEqual(A.shortcutFor(k("s", { ctrlKey: true, shiftKey: true }), {}), null);
  assert.strictEqual(A.shortcutFor(k("Enter"), {}), null, "a plain Enter opens a focused row, as before");
  // under a modal dialog, an IME composition, or a key another handler took: nothing
  assert.strictEqual(A.shortcutFor(k("n"), { modal: true }), null);
  assert.strictEqual(A.shortcutFor(k("s", { ctrlKey: true }), { modal: true }), null);
  assert.strictEqual(A.shortcutFor(k("n", { isComposing: true }), {}), null);
  assert.strictEqual(A.shortcutFor(k("Enter", { ctrlKey: true, defaultPrevented: true }), {}), null);
  assert.strictEqual(A.shortcutFor(null, {}), null);
});

test("neighbour and the remembered order", () => {
  const A = load();
  const names = ["A", "B", "C"];
  assert.deepStrictEqual(JSON.parse(JSON.stringify(A.neighbour(names, "B", 1))), { name: "C" });
  assert.deepStrictEqual(JSON.parse(JSON.stringify(A.neighbour(names, "B", -1))), { name: "A" });
  assert.deepStrictEqual(JSON.parse(JSON.stringify(A.neighbour(names, "C", 1))), { end: "last" });
  assert.deepStrictEqual(JSON.parse(JSON.stringify(A.neighbour(names, "A", -1))), { end: "first" });
  assert.deepStrictEqual(JSON.parse(JSON.stringify(A.neighbour(names, "Z", 1))), { missing: true });
  assert.deepStrictEqual(JSON.parse(JSON.stringify(A.neighbour(null, "A", 1))), { missing: true });
  const data = {}, st = { getItem: (k) => (k in data ? data[k] : null), setItem: (k, v) => { data[k] = v; } };
  assert.strictEqual(A.orderKey("kopi", "item"), "rk.order.kopi.item");
  A.saveOrder(st, "kopi", "item", Array.from({ length: 600 }, (_, i) => "I" + i));
  assert.strictEqual(A.loadOrder(st, "kopi", "item").length, 500, "at most 500 names");
  assert.deepStrictEqual(plain(A.loadOrder(st, "kopi", "other")), []);
  data["rk.order.kopi.bad"] = "{nope";
  assert.deepStrictEqual(plain(A.loadOrder(st, "kopi", "bad")), []);
  A.saveOrder({ setItem: () => { throw new Error("full"); } }, "kopi", "item", ["x"]); // a full storage is not an error
  assert.deepStrictEqual(plain(A.loadOrder(null, "kopi", "item")), []);
});

test("the map lists every shortcut with words for screen readers", () => {
  const A = load();
  assert.deepStrictEqual(plain(A.SHORTCUTS.map((s) => s.action)), ["help", "search", "new", "save", "submit", "next", "prev"]);
  for (const s of A.SHORTCUTS) assert.ok(s.spoken && s.does && s.where && s.keys.length, s.action);
});
