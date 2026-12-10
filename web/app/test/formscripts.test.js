// Form scripts (contract 0108, #365): the browser host of rkqjs.wasm, run here against the real .wasm the kernel
// embeds, and the page's runner, watchdog and form helpers.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const APP = path.join(__dirname, "..");
const JSRT = path.join(APP, "..", "..", "kernel", "internal", "jsrt");
const CORE_SRC = fs.readFileSync(path.join(APP, "formscripts-core.js"), "utf8");
const PAGE_SRC = fs.readFileSync(path.join(APP, "formscripts.js"), "utf8");

function loadCore() {
  const g = { TextEncoder, TextDecoder, WebAssembly, BigInt, performance, Date, JSON, Math, Object, Array, Uint8Array, DataView, Error, String, Number };
  g.self = g;
  vm.runInNewContext(CORE_SRC, g, { filename: "formscripts-core.js" });
  return g.RangkaFormScripts;
}
const FS = loadCore();
const MODULE = new WebAssembly.Module(fs.readFileSync(path.join(JSRT, "rkqjs.wasm")));
const plain = (x) => JSON.parse(JSON.stringify(x));

function loadPage(extra) {
  const w = Object.assign({ RangkaFormScripts: FS, setTimeout, clearTimeout, Promise, console }, extra || {});
  vm.runInNewContext(PAGE_SRC, { window: w, setTimeout, clearTimeout, Promise, console }, { filename: "formscripts.js" });
  return w.RangkaApp.formScripts;
}

// The corpus case's outcome in the server test's own shape (parity_test.go caseOut).
function caseOut(id, r) {
  const o = { id, ok: false, result: null, logs: r.logs, error: null };
  if (r.ok) {
    o.ok = true;
    o.result = r.result;
  } else {
    const e = r.error;
    if (e.kind === "limit" && (e.message === "cpu" || e.message === "memory")) o.error = { kind: "limit", message: e.message, line: 0 };
    else if (e.kind === "limit") o.error = { kind: "other", message: "script_limit " + e.message, line: 0 };
    else o.error = { kind: e.kind, message: e.message, line: e.kind === "script" ? e.line : 0 };
  }
  return o;
}

test("the shared corpus gives the server's answers, field for field (validate parity, contract 0108 §3)", () => {
  const corpus = JSON.parse(fs.readFileSync(path.join(JSRT, "testdata", "validate_corpus.json"), "utf8"));
  const want = JSON.parse(fs.readFileSync(path.join(JSRT, "testdata", "validate_server_out.json"), "utf8"));
  assert.ok(corpus.cases.length >= 39);
  const got = corpus.cases.map((c) => caseOut(c.id, FS.run(MODULE, {
    src: c.src, fn: c.fn, argJSON: JSON.stringify(c.doc), ctxJSON: "{}", mode: FS.MODE_SERVER, nowMs: corpus.nowMs,
    cpuMs: 200, memoryMB: 16, calls: 50, rows: 1e9, fixtures: true, data: corpus.fixtures
  })));
  assert.strictEqual(got.length, want.length);
  for (let i = 0; i < want.length; i++) assert.deepStrictEqual(plain(got[i]), want[i], want[i].id);
});

function req(src, fn, o) {
  return Object.assign({ src, fn, argJSON: "{}", ctxJSON: "{}", mode: FS.MODE_FORM, nowMs: Date.UTC(2026, 11, 10), cpuMs: 100, memoryMB: 16,
    calls: 20, rows: 1000, data: { get: {}, find: {} }, env: { user: { id: "a@b.c", name: "A", roles: ["sales_rep"], outlets: [] }, org: "kopi-senja",
      tz: { name: "Asia/Jakarta", offset_minutes: 420 } }, shape: { fields: {} } }, o || {});
}

test("the form realm has the shared calls and form.*; the script realm reaches no fetch, storage, token or Worker", () => {
  const r = FS.run(MODULE, req(`function form_load() {
    const g = {};
    for (const n of ["fetch", "XMLHttpRequest", "WebSocket", "indexedDB", "caches", "localStorage", "sessionStorage", "document", "self",
      "postMessage", "importScripts", "navigator", "WebAssembly", "eval", "Function", "setTimeout"]) g[n] = typeof globalThis[n];
    return [Object.getOwnPropertyNames(rk).sort().join(","), Object.getOwnPropertyNames(form).sort().join(","), g];
  }`, "form_load"));
  assert.ok(r.ok, JSON.stringify(r.error));
  const [rk, form, g] = JSON.parse(r.result);
  assert.strictEqual(rk, "find,get,log,now,org,tz,user");
  assert.strictEqual(form, "hide,message,options,readonly,require,set");
  for (const k of Object.keys(g)) assert.strictEqual(g[k], "undefined", k);
});

test("rk.now, rk.user, rk.org and rk.tz answer from the run's env; records go in with sorted keys", () => {
  const r = FS.run(MODULE, req(`function validate(doc, ctx) { return [rk.now(), rk.user().id, rk.org().id, rk.tz().offset_minutes, Object.keys(doc).join(","), Object.keys(ctx.before).join(","), Object.keys(rk.get("customer", "C1")).join(",")]; }`,
    "validate", { mode: FS.MODE_SERVER, argJSON: FS.canonicalJSON({ z: 1, a: 2, m: { y: 1, b: 2 } }), ctxJSON: FS.canonicalJSON({ before: { q: 1, c: 2 } }),
      data: { get: { "customer/C1": { vip: true, name: "C1", city: "X" } }, find: {} } }));
  assert.ok(r.ok, JSON.stringify(r.error));
  assert.deepStrictEqual(JSON.parse(r.result), ["2026-12-10T00:00:00.000Z", "a@b.c", "kopi-senja", 420, "a,m,z", "c,q", "city,name,vip"]);
});

test("a read the run was not handed ends it uncatchably and says what to load; with it the same script answers", () => {
  const src = `function validate(doc) { try { const c = rk.get("customer", doc.customer); return c && c.vip ? undefined : {error: "Bukan VIP", field: "customer"}; } catch (e) { return {error: "caught " + e.message}; } }`;
  let r = FS.run(MODULE, req(src, "validate", { mode: FS.MODE_SERVER, argJSON: '{"customer":"C9"}' }));
  assert.strictEqual(r.ok, false);
  assert.strictEqual(r.error, null);
  assert.deepStrictEqual(plain(r.need), [{ op: "get", model: "customer", name: "C9", key: "customer/C9" }]);
  r = FS.run(MODULE, req(src, "validate", { mode: FS.MODE_SERVER, argJSON: '{"customer":"C9"}', data: { get: { "customer/C9": null }, find: {} } }));
  assert.ok(r.ok);
  assert.deepStrictEqual(plain(FS.validateOutcome(r, "validate")), { fields: { customer: "Bukan VIP" }, rest: [] });
  // rk.find: the key carries the options that change the rows
  const f = `function validate() { return rk.find("deal", "stage == 'won'", {limit: 500, fields: ["amount"]}).length; }`;
  r = FS.run(MODULE, req(f, "validate", { mode: FS.MODE_SERVER }));
  assert.strictEqual(r.need[0].op, "find");
  assert.strictEqual(r.need[0].key, `deal|stage == 'won'|{"fields":["amount"],"limit":200,"order":""}`);
  r = FS.run(MODULE, req(f, "validate", { mode: FS.MODE_SERVER, data: { get: {}, find: { [r.need[0].key]: [{ amount: 1 }, { amount: 2 }] } } }));
  assert.strictEqual(r.result, "2");
});

test("a runs: [form, server] script is refused the server-only calls with the server's words, even inside try", () => {
  const r = FS.run(MODULE, req(`function validate() { try { rk.create("deal", {}); } catch (e) { return "caught"; } return "after"; }`, "validate", { mode: FS.MODE_SERVER }));
  assert.strictEqual(r.ok, false);
  assert.strictEqual(r.error.kind, "script");
  assert.strictEqual(r.error.message, "rk.create runs on the server only; a runs: [form, server] script calls only the shared calls (contract 0108 §2)");
});

test("the CPU budget is cut by the build's interrupt handler, within the grace (A5's handler cut)", () => {
  const t0 = performance.now();
  const r = FS.run(MODULE, req(`function form_load() { for (;;) {} }`, "form_load", { cpuMs: 50 }));
  const took = performance.now() - t0;
  assert.deepStrictEqual(plain(r.error), { kind: "limit", message: "cpu", line: 0 });
  assert.ok(r.scriptMs >= 50 && r.scriptMs < 50 + 40, "cut at " + r.scriptMs);
  assert.ok(took < 1000, "took " + took);
});

test("memory, call and rows limits end the run", () => {
  let r = FS.run(MODULE, req(`function form_load() { const a = []; for (;;) a.push(new Uint8Array(1 << 20)); }`, "form_load", { memoryMB: 8, cpuMs: 1000 }));
  assert.deepStrictEqual(plain(r.error), { kind: "limit", message: "memory", line: 0 });
  r = FS.run(MODULE, req(`function form_load() { for (let i = 0; i < 30; i++) { try { rk.now(); } catch (e) {} } }`, "form_load"));
  assert.deepStrictEqual(plain(r.error), { kind: "limit", message: "calls", line: 0 });
  const rows = Array.from({ length: 30 }, (_, i) => ({ i }));
  const f = `function validate() { return rk.find("x", "", {}).length; }`;
  const key = FS.findKey("x", "", {});
  r = FS.run(MODULE, req(f, "validate", { mode: FS.MODE_SERVER, rows: 10, data: { get: {}, find: { [key]: rows } } }));
  assert.deepStrictEqual(plain(r.error), { kind: "limit", message: "rows", line: 0 });
});

test("form.* only narrows: unknown and non-editable fields are refused, options only shrink", () => {
  const shape = { fields: { city: { type: "data", editable: true }, total: { type: "currency", editable: false }, stage: { type: "select", editable: true, options: ["lead", "won", "lost"] } } };
  assert.deepStrictEqual(plain(FS.formCall(shape, "set", ["city", "BANDUNG"])), { op: "set", field: "city", value: "BANDUNG" });
  assert.throws(() => FS.formCall(shape, "set", ["total", 5]), /total cannot be changed here/);
  assert.throws(() => FS.formCall(shape, "set", ["secret_margin", 5]), /"secret_margin" is not a field of this form/);
  assert.throws(() => FS.formCall(shape, "require", ["total"]), /cannot be changed here/);
  assert.deepStrictEqual(plain(FS.formCall(shape, "hide", ["total"])), { op: "hide", field: "total", on: true });
  assert.deepStrictEqual(plain(FS.formCall(shape, "readonly", ["city", false])), { op: "readonly", field: "city", on: false });
  assert.deepStrictEqual(plain(FS.formCall(shape, "options", ["stage", ["won", "bogus", "lead"]])), { op: "options", field: "stage", values: ["lead", "won"] });
  assert.deepStrictEqual(plain(FS.formCall(shape, "options", ["stage", null])), { op: "options", field: "stage", values: null });
  assert.throws(() => FS.formCall(shape, "options", ["city", ["a"]]), /has no options/);
  assert.throws(() => FS.formCall(shape, "message", ["x", "loud"]), /tone/);
  assert.strictEqual(FS.formCall(shape, "message", ["x".repeat(900)]).text.length, 500);

  // through the engine: a refused form call is an Error the script may catch; effects come back in order
  const r = FS.run(MODULE, req(`function form_change(doc) {
    form.set("city", doc.city.toUpperCase()); form.hide("total"); form.message("Kota diubah ke huruf besar", "ok");
    try { form.readonly("nope"); } catch (e) { return e.message; }
  }`, "form_change", { shape, argJSON: '{"city":"bandung"}' }));
  assert.ok(r.ok, JSON.stringify(r.error));
  assert.strictEqual(JSON.parse(r.result), 'form.readonly: "nope" is not a field of this form');
  assert.deepStrictEqual(plain(r.effects).map((e) => e.op), ["set", "hide", "message"]);
  const a = FS.applyEffects(FS.emptyState(), r.effects, "kota");
  assert.deepStrictEqual(plain(a.sets), [{ field: "city", value: "BANDUNG" }]);
  assert.deepStrictEqual(plain(a.state.hidden), { total: true });
  assert.deepStrictEqual(plain(a.state.messages), { kota: { text: "Kota diubah ke huruf besar", tone: "ok" } });
  const b = FS.applyEffects(a.state, [{ op: "hide", field: "total", on: false }, { op: "message", text: "", tone: "info" }], "kota");
  assert.deepStrictEqual(plain(b.state.hidden), {});
  assert.deepStrictEqual(plain(b.state.messages), {});
  // a run that fails hands no effects
  const bad = FS.run(MODULE, req(`function form_load() { form.hide("total"); throw new Error("no"); }`, "form_load", { shape }));
  assert.strictEqual(bad.ok, false);
  assert.deepStrictEqual(plain(bad.effects), []);
});

test("validateOutcome: nothing, one error, a list; before_save patches are the server's; failures say nothing", () => {
  assert.deepStrictEqual(plain(FS.validateOutcome({ ok: true, result: null }, "validate")), { fields: {}, rest: [] });
  assert.deepStrictEqual(plain(FS.validateOutcome({ ok: true, result: '{"error":"A","field":"x"}' }, "validate")), { fields: { x: "A" }, rest: [] });
  assert.deepStrictEqual(plain(FS.validateOutcome({ ok: true, result: '[{"error":"A","field":"x"},{"error":"B","field":"x"},{"error":"C"}]' }, "validate")),
    { fields: { x: "A · B" }, rest: ["C"] });
  assert.deepStrictEqual(plain(FS.validateOutcome({ ok: true, result: '{"city":"X"}' }, "before_save")), { fields: {}, rest: [] });
  assert.deepStrictEqual(plain(FS.validateOutcome({ ok: true, result: '{"error":"B","field":"y"}' }, "before_save")), { fields: { y: "B" }, rest: [] });
  assert.strictEqual(FS.validateOutcome({ ok: false, error: { kind: "limit", message: "cpu" } }, "validate"), null);
});

test("canonical sorts keys at every depth and keeps arrays in order", () => {
  assert.strictEqual(FS.canonicalJSON({ b: 1, a: [{ d: 1, c: 2 }], C: null }), '{"C":null,"a":[{"c":2,"d":1}],"b":1}');
});

/* ---------------------------------------------------------------- the page runner (formscripts.js) */

// A Worker stand-in: runs the core in-process, or never answers (hang) to exercise the watchdog.
function fakeWorkers(log, behaviour, stackOK) {
  return function () {
    const w = { terminated: false, onmessage: null, onerror: null };
    log.push(w);
    w.postMessage = (m) => {
      if (w.terminated) return;
      const reply = (d) => setTimeout(() => { if (!w.terminated && w.onmessage) w.onmessage({ data: d }); }, 1);
      if (m.type === "load") return reply({ type: "loaded", stackOK: stackOK ? stackOK(log.length) : true });
      if (m.type === "run") {
        if (behaviour(m.req) === "hang") return;
        return reply(Object.assign({ type: "ran", id: m.id }, FS.run(MODULE, m.req)));
      }
    };
    w.terminate = () => { w.terminated = true; };
    return w;
  };
}

test("the page's watchdog terminates a Worker that does not answer within budget + grace, and the next run gets a new one", async () => {
  const workers = [];
  const PS = loadPage();
  const runner = PS.createRunner({ makeWorker: fakeWorkers(workers, (r) => (r.fn === "hang" ? "hang" : "ok")), loadBytes: () => Promise.resolve(new ArrayBuffer(8)) });
  const t0 = Date.now();
  const r1 = await runner.run(req("function hang() {}", "hang", { cpuMs: 30 }));
  const took = Date.now() - t0;
  assert.deepStrictEqual(plain(r1.error), { kind: "limit", message: "cpu", line: 0 });
  assert.strictEqual(r1.watchdog, true);
  assert.ok(took >= 30 && took < 30 + PS.WATCHDOG_GRACE_MS + 200, "watchdog after " + took);
  assert.strictEqual(workers[0].terminated, true);
  const r2 = await runner.run(req("function form_load() { return 1; }", "form_load"));
  assert.strictEqual(r2.result, "1");
  assert.strictEqual(workers.length, 2, "a fresh Worker after the watchdog");
});

test("a Worker whose thread fails the stack probe is replaced before any script runs on it", async () => {
  const workers = [];
  const PS = loadPage();
  const runner = PS.createRunner({ makeWorker: fakeWorkers(workers, () => "ok", (n) => n >= 3), loadBytes: () => Promise.resolve(new ArrayBuffer(8)) });
  const r = await runner.run(req("function form_load() { return 2; }", "form_load"));
  assert.strictEqual(r.result, "2");
  assert.strictEqual(workers.length, 3);
  assert.deepStrictEqual(workers.map((w) => w.terminated), [true, true, false]);
  // never more than STACK_TRIES Workers: the last one is kept
  const many = [];
  const r2 = await PS.createRunner({ makeWorker: fakeWorkers(many, () => "ok", () => false), loadBytes: () => Promise.resolve(new ArrayBuffer(8)) })
    .run(req("function form_load() { return 3; }", "form_load"));
  assert.strictEqual(r2.result, "3");
  assert.strictEqual(many.length, 4);
});

test("runEvent loads what a run needs through the page and runs again, within one budget per event", async () => {
  const workers = [];
  const PS = loadPage();
  const runner = PS.createRunner({ makeWorker: fakeWorkers(workers, () => "ok"), loadBytes: () => Promise.resolve(new ArrayBuffer(8)) });
  const asked = [];
  const script = { name: "cek_vip", on: "validate", runs: ["form", "server"], code: `function validate(doc) { const c = rk.get("customer", doc.customer); const n = rk.find("deal", "customer == '" + doc.customer + "'", {}).length; return c && c.vip ? undefined : {error: "Bukan VIP (" + n + ")", field: "customer"}; }`,
    limits: { cpu_ms: 100, memory_mb: 16, calls: 20, rows: 1000 } };
  const env = req("", "x").env;
  const res = await PS.runEvent(runner, script, { doc: { customer: "C1" }, ctx: { script: "cek_vip" }, env, shape: { fields: {} }, nowMs: Date.UTC(2026, 11, 10),
    load: {
      get: (m, n) => { asked.push("get " + m + "/" + n); return Promise.resolve({ vip: false, name: n }); },
      find: (m, f, o) => { asked.push("find " + m + " " + f + " " + o.limit); return Promise.resolve([{ name: "D1" }, { name: "D2" }]); }
    } });
  assert.deepStrictEqual(asked, ["get customer/C1", "find deal customer == 'C1' 50"]);
  assert.deepStrictEqual(plain(FS.validateOutcome(res, "validate")), { fields: { customer: "Bukan VIP (2)" }, rest: [] });
  // offline with nothing on the device: the event is undecided (the server decides on save)
  const off = await PS.runEvent(runner, script, { doc: { customer: "C2" }, ctx: {}, env, shape: { fields: {} },
    load: { get: () => Promise.resolve(undefined), find: () => Promise.resolve(undefined) } });
  assert.strictEqual(off.ok, false);
  assert.strictEqual(off.undecided, true);
  assert.strictEqual(FS.validateOutcome(off, "validate"), null);
});

test("formShape: what form.* may touch is what the person sees and may edit now", () => {
  const PS = loadPage();
  const mm = { fields: [{ name: "city", type: "data" }, { name: "total", type: "currency", compute: "1" }, { name: "stage", type: "select", options: [{ value: "a" }, { value: "b" }] },
    { name: "items", type: "table", of: "x" }, { name: "note", type: "text", read_only: true }, { name: "pin", type: "password" }] };
  const sh = PS.formShape(mm, { readOnly: false, locked: (n) => n === "stage" });
  assert.deepStrictEqual(plain(sh), { fields: { city: { type: "data", editable: true }, total: { type: "currency", editable: false },
    stage: { type: "select", editable: false, options: ["a", "b"] }, items: { type: "table", editable: false }, note: { type: "text", editable: false },
    pin: { type: "password", editable: false } } });
  assert.strictEqual(PS.formShape(mm, { readOnly: true }).fields.city.editable, false);
});

test("scriptDoc blanks passwords (in child rows too), drops decorations and sorts keys", () => {
  const PS = loadPage();
  const mm = { fields: [{ name: "pin", type: "password" }, { name: "b", type: "data" }, { name: "rows", type: "table", of: "row_m" }] };
  const models = { row_m: { fields: [{ name: "kode", type: "password" }, { name: "qty", type: "int" }] } };
  // a password is "" as the server hands it to a script (contract 0108 x 0111), so a runs: [form, server] check agrees
  assert.strictEqual(FS.canonicalJSON(PS.scriptDoc(mm, { b: 1, pin: "1234", _warnings: [], a: { z: 1, y: 2 } })), '{"a":{"y":2,"z":1},"b":1,"pin":""}');
  assert.strictEqual(FS.canonicalJSON(PS.scriptDoc(mm, { rows: [{ kode: "rahasia", qty: 2, _new: true }] }, models)), '{"rows":[{"kode":"","qty":2}]}');
});

test("formShape beside field types and overrides: no form.set on files or a field the form hides; options on a multiselect", () => {
  const PS = loadPage();
  const mm = { fields: [{ name: "foto", type: "image" }, { name: "berkas", type: "attach" }, { name: "ttd", type: "signature" },
    { name: "kode", type: "data", hidden: true }, { name: "wajib", type: "data", hidden: true, required: true },
    { name: "tag", type: "multiselect", options: ["a", { value: "b" }] }, { name: "tags", type: "multilink", to: "t" }, { name: "lokasi", type: "geo" }] };
  const f = PS.formShape(mm, {}).fields;
  assert.deepStrictEqual([f.foto.editable, f.berkas.editable, f.ttd.editable, f.kode.editable, f.wajib.editable, f.tags.editable, f.lokasi.editable],
    [false, false, false, false, true, true, true]);
  assert.deepStrictEqual(plain(f.tag.options), ["a", "b"]);
  assert.deepStrictEqual(plain(FS.formCall({ fields: f }, "options", ["tag", ["b", "z"]])), { op: "options", field: "tag", values: ["b"] });
  assert.throws(() => FS.formCall({ fields: f }, "set", ["foto", "att_1"]), /cannot be changed here/);
  assert.throws(() => FS.formCall({ fields: f }, "set", ["kode", "X"]), /cannot be changed here/);
  // a hidden field is still the form's to hide or read
  assert.deepStrictEqual(plain(FS.formCall({ fields: f }, "hide", ["kode"])), { op: "hide", field: "kode", on: true });
});
