"use strict";
// The order page (contract 0073 §9, 0109 §2): a page without a visitor phone or email renders and posts exactly as
// before; a page that declares them shows the visitor block inside #portal and posts `visitor` beside `guest`.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const SRC = (f) => fs.readFileSync(path.join(__dirname, "..", f), "utf8");

// ---- a small DOM: enough for order.js, menu.js and visitor.js ----
class Node {
  constructor(tag) {
    this.tagName = tag.toUpperCase(); this.childNodes = []; this.parentNode = null; this.attrs = {}; this.listeners = {};
    this._text = ""; this.className = ""; this.id = ""; this.value = ""; this.hidden = false; this.disabled = false;
    const self = this;
    this.classList = {
      add(c) { if (!self.className.split(" ").includes(c)) self.className = (self.className + " " + c).trim(); },
      remove(c) { self.className = self.className.split(" ").filter((x) => x && x !== c).join(" "); },
      contains(c) { return self.className.split(" ").includes(c); },
    };
  }
  get textContent() { return this._text + this.childNodes.map((c) => c.textContent).join(""); }
  set textContent(v) { this.childNodes.forEach((c) => { c.parentNode = null; }); this.childNodes = []; this._text = String(v); }
  appendChild(c) { if (c.parentNode) c.parentNode.removeChild(c); c.parentNode = this; this.childNodes.push(c); return c; }
  removeChild(c) { this.childNodes = this.childNodes.filter((x) => x !== c); c.parentNode = null; return c; }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  removeAttribute(k) { delete this.attrs[k]; }
  addEventListener(t, f) { (this.listeners[t] = this.listeners[t] || []).push(f); }
  dispatch(t) { (this.listeners[t] || []).forEach((f) => f({ target: this, preventDefault() {} })); }
  focus() { doc.activeElement = this; }
  scrollIntoView() {}
  all() { return this.childNodes.reduce((a, c) => a.concat([c], c.all()), []); }
  querySelector(sel) {
    const m = /^\.([\w-]+) (\w+)\[([\w-]+)\]$/.exec(sel);
    if (m) return this.all().find((n) => n.tagName === m[2].toUpperCase() && n.getAttribute(m[3]) !== null && hasAncestorClass(n, m[1], this)) || null;
    return this.all().find((n) => n.tagName === sel.toUpperCase()) || null;
  }
}
function hasAncestorClass(n, cls, stop) {
  for (let p = n.parentNode; p && p !== stop; p = p.parentNode) if (p.classList.contains(cls)) return true;
  return false;
}
let doc;

function boot(data) {
  const portal = new Node("main"); portal.id = "portal";
  const body = new Node("body"); body.appendChild(portal);
  doc = {
    body, activeElement: null, hidden: false, title: "",
    createElement: (t) => new Node(t),
    getElementById: (id) => body.all().find((n) => n.id === id) || null,
  };
  const store = {};
  const posts = [];
  const w = {
    document: doc, location: { pathname: "/p/kopi-senja/pesan/tok123", hash: "" }, scrollY: 0, scrollTo() {},
    localStorage: { getItem: (k) => (k in store ? store[k] : null), setItem: (k, v) => { store[k] = String(v); } },
    setInterval: () => 1, clearInterval() {}, setTimeout: () => 1,
    crypto: { getRandomValues: (a) => a },
    fetch: (url, opt) => {
      posts.push({ url, body: JSON.parse(opt.body) });
      return Promise.resolve({ ok: false, status: 409, json: () => Promise.resolve({ error: { code: "x", message: "m" } }) });
    },
    Promise, JSON, Math, Date, Number, String, Array, Object, Uint8Array, isNaN, isFinite, encodeURIComponent, Intl,
  };
  w.window = w;
  store["rk-basket:/p/kopi-senja/pesan/tok123"] = JSON.stringify([{ item: "MN-1", title: "Kopi", qty: 1, options: [], note: "", later: false }]);
  const ctx = vm.createContext(w);
  for (const f of ["menu.js", "visitor.js", "order.js"]) vm.runInContext(SRC(f), ctx, { filename: f });
  w.RKOrderPage(data);
  return { w, portal, posts, store };
}
function pageData(fields) {
  return {
    org: { name: "Kopi Senja" }, page: { name: "pesan", type: "order_page" }, anchor: { title: "A3" },
    menu: [{ name: "MN-1", title: "Kopi", price: 18000, group: "Minuman" }], limits: { lines: 30, qty: 50, note: 140, guest: 60 },
    fields: Object.assign({ guest: true, note: true, line_note: false, later: false, estimate: false }, fields), requests: [], currency: "IDR", orders: [],
  };
}
function toBasket(b) {
  const bar = b.w.document.getElementById("order-bar");
  bar.querySelector("button").dispatch("click");
}
const sendButton = (b) => b.w.document.getElementById("order-bar").querySelector("button");
const inputs = (n) => n.all().filter((x) => x.tagName === "INPUT");
const flush = () => new Promise((r) => setImmediate(r));

test("helpers: contactSpec, nameSpec and orderBody", () => {
  global.window = global;
  require("../order.js");
  const O = global.RKOrder;
  assert.strictEqual(O.contactSpec({ guest: true, visitor: { name: { required: false } } }), null);
  assert.strictEqual(O.contactSpec({ guest: true }), null);
  assert.deepStrictEqual(O.contactSpec({ guest: true, visitor: { name: {}, phone: { required: true } } }), { phone: { required: true } });
  assert.deepStrictEqual(O.nameSpec({ guest: true, visitor: { name: { required: false } } }), { required: false });
  assert.deepStrictEqual(O.nameSpec({ guest: false, visitor: { name: { required: true } } }), { required: true });
  assert.strictEqual(O.nameSpec({ guest: false, visitor: {} }), null);
  const lines = [{ item: "MN-1", qty: 1 }];
  assert.deepStrictEqual(Object.keys(O.orderBody(lines, "Budi", "", null, { phone: "0812" })), ["lines", "guest", "note"]);
  assert.deepStrictEqual(O.orderBody(lines, "Budi", "", { phone: { required: true }, email: {} }, { phone: "0812 3456 7890" }),
    { lines, guest: "Budi", note: "", visitor: { phone: "0812 3456 7890", email: "" } });
});

test("a page without visitor phone or email renders and posts as before", async () => {
  const b = boot(pageData({ visitor: { name: { required: false } } }));
  toBasket(b);
  assert.strictEqual(b.portal.all().some((n) => n.classList.contains("visitor")), false);
  const ins = inputs(b.portal);
  assert.strictEqual(ins.length, 2); // name and note
  ins[0].value = "Budi"; ins[0].dispatch("input");
  sendButton(b).dispatch("click");
  await flush();
  const order = b.posts.find((p) => p.url.endsWith("/order"));
  assert.ok(order, "no order posted");
  assert.deepStrictEqual(Object.keys(order.body), ["lines", "guest", "note"]);
  assert.strictEqual(order.body.guest, "Budi");
});

test("a page with visitor.phone mounts the visitor block in #portal and posts visitor beside guest", async () => {
  const b = boot(pageData({ visitor: { name: { required: false }, phone: { required: true } } }));
  toBasket(b);
  const block = b.portal.all().find((n) => n.classList.contains("visitor"));
  assert.ok(block, "no visitor block inside #portal");
  const vin = inputs(block);
  assert.deepStrictEqual(vin.map((x) => x.name), ["phone"]); // one name input only: the guest field
  assert.strictEqual(inputs(b.portal).filter((x) => x.name === "name").length, 0);

  // required phone empty: refused on the page, nothing sent
  sendButton(b).dispatch("click");
  await flush();
  assert.strictEqual(b.posts.filter((p) => p.url.endsWith("/order")).length, 0);
  assert.strictEqual(vin[0].getAttribute("aria-invalid"), "true");

  const guest = inputs(b.portal)[0];
  guest.value = "Budi"; guest.dispatch("input");
  vin[0].value = "0812 3456 7890"; vin[0].dispatch("input");
  sendButton(b).dispatch("click");
  await flush();
  const order = b.posts.find((p) => p.url.endsWith("/order"));
  assert.ok(order, "no order posted");
  assert.deepStrictEqual(order.body.visitor, { phone: "0812 3456 7890" });
  assert.strictEqual(order.body.guest, "Budi");
});
