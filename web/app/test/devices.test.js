const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

// Scanners and scales through rangka-edge (contract 0138 §5): devices.js.
function load(storage) {
  const w = { localStorage: { m: storage || {}, getItem(k) { return this.m[k] || null; }, setItem(k, v) { this.m[k] = v; } } };
  const ctx = { window: w, Promise, setTimeout, clearTimeout, Date, JSON, Math, Uint8Array, Array, Buffer };
  for (const f of ["printer-escpos.js", "deviceoutbox.js", "printer.js", "devices.js"]) vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", f), "utf8"), ctx, { filename: f });
  return w.RangkaApp;
}
const plain = (x) => JSON.parse(JSON.stringify(x));
const CONN = { edgeUrl: "http://127.0.0.1:9180", edgeToken: "tok" };

test("settings: off by default, the scale name trimmed; the edge address and token are the printer's", () => {
  const A = load({ "rangka-printer": JSON.stringify({ transport: "edge", edgeUrl: "http://127.0.0.1:9333", edgeToken: "abc" }) });
  assert.deepStrictEqual(plain(A.edgeDevices.settings()), { on: false, scale: "" });
  assert.deepStrictEqual(plain(A.edgeDevices.save({ on: 1, scale: "  timbangan " })), { on: true, scale: "timbangan" });
  assert.deepStrictEqual(plain(A.edgeDevices.settings()), { on: true, scale: "timbangan" });
  assert.deepStrictEqual(plain(A.edgeDevices.connection()), { edgeUrl: "http://127.0.0.1:9333", edgeToken: "abc" });
});

test("sold by weight: the item's sales_uom, else stock_uom, is Kg, Gram or Ons (as rangka-edge reads it)", () => {
  const P = load().devicesPure;
  assert.strictEqual(P.uomOf({ sales_uom: { name: "Kg", title: "Kilogram" }, stock_uom: "Pcs" }), "Kg");
  assert.strictEqual(P.uomOf({ stock_uom: "Gram" }), "Gram");
  assert.strictEqual(P.uomOf({}), "");
  assert.deepStrictEqual(["Kg", "kilo", "gram", "Ons", "Pcs", "", "Liter"].map((u) => P.soldByWeight({ uom: u })), [true, true, true, true, false, false, false]);
});

test("lineQty: whole grams half up, Kg 3 decimals, Ons 2, Gram whole (rangka-edge's rounding)", () => {
  const P = load().devicesPure;
  assert.deepStrictEqual([P.lineQty(1234400, "Kg"), P.lineQty(1234500, "Kg"), P.lineQty(250400, "Gram"), P.lineQty(125000, "Ons"), P.lineQty(400, "Kg"), P.lineQty(1000, "Pcs")],
    [1.234, 1.235, 250, 1.25, 0, 0]);
  assert.strictEqual(P.qtyText(1.234, "Kg"), "1,234 Kg");
});

test("requests: the long poll asks the newest seq first, then waits; read sends item and set; every request carries the token", () => {
  const P = load().devicesPure;
  assert.deepStrictEqual(plain(P.eventsRequest(CONN, null)), { url: "http://127.0.0.1:9180/v1/devices/events", init: { method: "GET", headers: { Authorization: "Bearer tok" } } });
  assert.strictEqual(P.eventsRequest(CONN, 7).url, "http://127.0.0.1:9180/v1/devices/events?after=7&wait=20");
  const r = P.readRequest(CONN, "timbangan 1", "TAHU", "menu");
  assert.strictEqual(r.url, "http://127.0.0.1:9180/v1/devices/timbangan%201/read");
  assert.deepStrictEqual(JSON.parse(r.init.body), { item: "TAHU", set: "menu" });
  assert.strictEqual(r.init.headers.Authorization, "Bearer tok");
  assert.deepStrictEqual([1000, 2000, 4000, 8000, 15000, 15000].map((d, i, a) => P.nextDelay(i ? a[i - 1] : 0)), [1000, 2000, 4000, 8000, 15000, 15000]);
});

function answer(status, body) {
  return Promise.resolve({ ok: status >= 200 && status < 300, status, text: () => Promise.resolve(JSON.stringify(body)) });
}

test("weigh: the line rangka-edge answers; its Indonesian error as the message; without pulled data the weight alone", async () => {
  const A = load({ "rangka-printer": JSON.stringify({ transport: "edge", edgeToken: "tok" }) });
  const calls = [];
  let next = [];
  const fetch = (url, init) => { calls.push([url, init.body]); return next.shift(); };
  next = [answer(200, { device: "timbangan", weight: { mg: 1234000 }, line: { item: "TAHU", qty: 1.234, uom: "Kg", weight_mg: 1234000 } })];
  assert.deepStrictEqual(plain(await A.edgeDevices.weigh("timbangan", "TAHU", "menu", { fetch, uom: "Kg" })), { item: "TAHU", qty: 1.234, uom: "Kg", weight_mg: 1234000 });
  next = [answer(409, { error: { code: "weight_unstable", message: "Berat belum stabil. Tunggu sebentar lalu coba lagi." } })];
  await assert.rejects(A.edgeDevices.weigh("timbangan", "TAHU", "menu", { fetch, uom: "Kg" }), (e) => e.message === "Berat belum stabil. Tunggu sebentar lalu coba lagi." && e.code === "weight_unstable");
  calls.length = 0;
  next = [answer(404, { error: { code: "data_not_pulled", message: "Data barang belum pernah diterima lengkap dari pusat." } }),
    answer(200, { device: "timbangan", weight: { mg: 512600, value: "0.513", unit: "kg", stable: true } })];
  assert.deepStrictEqual(plain(await A.edgeDevices.weigh("timbangan", "TAHU", "menu", { fetch, uom: "Kg" })), { item: "TAHU", qty: 0.513, uom: "Kg", weight_mg: 512600 });
  assert.deepStrictEqual(calls.map((c) => c[1]), ['{"item":"TAHU","set":"menu"}', "{}"]);
  // no scale chosen, rangka-edge down
  await assert.rejects(A.edgeDevices.weigh("", "TAHU", "menu", { fetch }), /Pilih timbangan/);
  await assert.rejects(A.edgeDevices.weigh("timbangan", "TAHU", "menu", { fetch: () => Promise.reject(new TypeError("Failed to fetch")) }), (e) => e.code === "network" && /tidak menjawab/.test(e.message));
});

test("watch: the first poll only takes the newest seq; later scans reach onEvent; a failure retries", async () => {
  const A = load({ "rangka-printer": JSON.stringify({ transport: "edge", edgeToken: "tok" }) });
  const urls = [], seen = [], states = [];
  const answers = [answer(200, { events: [{ seq: 3, kind: "scanner.scanned", scan: { code: "OLD" } }], next: 3 }),
    answer(200, { events: [{ seq: 4, kind: "scanner.scanned", device: "pemindai", scan: { code: "899" } }], next: 4 }),
    Promise.reject(new TypeError("Failed to fetch"))];
  let done;
  const finished = new Promise((r) => { done = r; });
  const stop = A.edgeDevices.watch((ev) => seen.push(ev.scan.code), {
    fetch: (url) => { urls.push(url); const a = answers.shift(); if (!a) { done(); return new Promise(() => {}); } return a; },
    onStatus: (s) => states.push(s)
  });
  await finished;
  stop();
  assert.deepStrictEqual(seen, ["899"], "the scan from before the screen opened never replays");
  assert.deepStrictEqual(urls.slice(0, 3), ["http://127.0.0.1:9180/v1/devices/events", "http://127.0.0.1:9180/v1/devices/events?after=3&wait=20", "http://127.0.0.1:9180/v1/devices/events?after=4&wait=20"]);
  assert.deepStrictEqual(states, ["ok", "error"]);
});
