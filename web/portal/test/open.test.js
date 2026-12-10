"use strict";
const test = require("node:test");
const assert = require("node:assert");
global.window = global;
require("../open.js");
const O = global.RKOpen;

function res(status, body, headers) {
  return { status, ok: status < 400, headers: { get: (k) => (headers || {})[k] ?? null }, json: () => Promise.resolve(body) };
}
// a scripted fetch: answers in order, records calls; clock is manual
function rig(answers) {
  const calls = [], clock = { t: 1000 }, sleeps = [];
  const fetch = (url, init) => { calls.push({ url, init, body: init && init.body ? JSON.parse(init.body) : null }); return Promise.resolve(answers.shift()); };
  return { calls, sleeps, clock, opts: (extra) => Object.assign({ fetch, now: () => clock.t, sleep: (ms) => { sleeps.push(ms); clock.t += ms; return Promise.resolve(); } }, extra) };
}
const stale = () => res(400, { error: { code: "portal_form_stale", message: "x" } });

test("stale form token is refreshed once", async () => {
  const r = rig([res(200, { form: "f1" }), stale(), res(200, { form: "f2" }), res(201, { order: 1 })]);
  const out = await O.post("/p/a", "/order", { x: 1 }, r.opts({ key: "k1" }));
  assert.strictEqual(out.status, 201);
  assert.deepStrictEqual(r.calls.map((c) => c.url), ["/p/a/data", "/p/a/order", "/p/a/data", "/p/a/order"]);
  assert.strictEqual(r.calls[1].body.form, "f1");
  assert.strictEqual(r.calls[3].body.form, "f2");
  assert.strictEqual(r.calls[3].init.headers["Idempotency-Key"], "k1");
});
test("a second stale answer resolves with the 400, no further post", async () => {
  const r = rig([res(200, { form: "f1" }), stale(), res(200, { form: "f2" }), stale(), res(201, {})]);
  const out = await O.post("/p/b", "/order", {}, r.opts());
  assert.strictEqual(out.status, 400);
  assert.strictEqual(out.json.error.code, "portal_form_stale");
  assert.strictEqual(r.calls.filter((c) => c.init.method === "POST").length, 2);
});
test("the resend waits until the fresh token is 2 s old", async () => {
  O.use("/p/c", { form: "old" }, 0);
  const r = rig([stale(), res(200, { form: "new" }), res(201, {})]);
  r.clock.t = 50000; // the old token is long past its minimum age: no wait before the first post
  const out = await O.post("/p/c", "/order", {}, r.opts());
  assert.strictEqual(out.status, 201);
  assert.deepStrictEqual(r.sleeps, [2000]);
  assert.strictEqual(r.calls[2].body.form, "new");
});
test("time already passed since the token arrived counts toward the 2 s", async () => {
  O.use("/p/d", { form: "tok" }, 48500);
  const r = rig([res(201, {})]);
  r.clock.t = 50000;
  await O.post("/p/d", "/order", {}, r.opts());
  assert.deepStrictEqual(r.sleeps, [500]);
});
test("a first post with no token fetches /data and waits out the minimum age", async () => {
  const r = rig([res(200, { form: "f" }), res(201, {})]);
  const out = await O.post("/p/e", "/order", {}, r.opts());
  assert.strictEqual(out.status, 201);
  assert.deepStrictEqual(r.sleeps, [2000]);
});
test("429 shows the wait", async () => {
  O.use("/p/f", { form: "f" }, 0);
  const r = rig([res(429, { error: { code: "rate_limited" } }, { "Retry-After": "25" })]);
  r.clock.t = 50000;
  const out = await O.post("/p/f", "/order", {}, r.opts());
  assert.strictEqual(out.status, 429);
  assert.strictEqual(out.retryAfter, 25);
  assert.match(O.refusal(out), /25 detik/);
  assert.match(O.refusal({ status: 429, json: { error: { code: "portal_daily_max", message: "Penuh." } } }), /Penuh/);
});
test("website carries the honeypot's value (empty when untouched); body keys never win", async () => {
  O.use("/p/g", { form: "tok" }, 0);
  const hp = { value: "" };
  const r = rig([res(201, {}), res(201, {})]);
  r.clock.t = 50000;
  await O.post("/p/g", "/order", { website: "spam", form: "mine", a: 1 }, r.opts({ honeypot: hp }));
  assert.strictEqual(r.calls[0].body.website, "");
  assert.strictEqual(r.calls[0].body.form, "tok");
  assert.strictEqual(r.calls[0].body.a, 1);
  hp.value = "http://spam.example";
  await O.post("/p/g", "/order", {}, r.opts({ honeypot: hp }));
  assert.strictEqual(r.calls[1].body.website, "http://spam.example");
});
test("a network failure resolves with status 0, never rejects", async () => {
  O.use("/p/h", { form: "tok" }, 0);
  const out = await O.post("/p/h", "/order", {}, { fetch: () => Promise.reject(new Error("offline")), now: () => 50000, sleep: () => Promise.resolve() });
  assert.deepStrictEqual(out, { status: 0, json: {} });
  assert.match(O.refusal(out), /Koneksi terputus/);
});

test("pick chooses the page script from the data", () => {
  assert.strictEqual(O.pick({ page: { type: "catalogue" }, menu: [] }), "RKCataloguePage");
  assert.strictEqual(O.pick({ page: { type: "catalogue" }, receipt: { name: "A" } }), "RKReceiptPage");
  assert.strictEqual(O.pick({ page: { type: "intake" } }), "RKIntakePage");
  assert.strictEqual(O.pick({ page: { type: "order_page" } }), "");
  assert.strictEqual(O.pick({}), "");
});

test("keepKey keeps the key unless the refusal is final", () => {
  const r = (status, code) => ({ status, json: code ? { error: { code } } : {} });
  assert.ok(O.keepKey(r(0)));
  assert.ok(O.keepKey(r(500)));
  assert.ok(O.keepKey(r(429, "rate_limited")));
  assert.ok(O.keepKey(r(429, "portal_daily_max")));
  assert.ok(O.keepKey(r(409, "order_in_progress")));
  assert.ok(O.keepKey(r(409, "order_unknown")));
  for (const [s, c] of [[400, "portal_required"], [400, "fulfilment_value"], [409, "order_refused"], [409, "intake_refused"], [409, "idempotency_conflict"], [409, "order_too_many_open"], [404, "x"]]) {
    assert.ok(!O.keepKey(r(s, c)), s + " " + c);
  }
});
test("refusal words order_in_progress with its wait and 429 with the brief's copy", () => {
  assert.match(O.refusal({ status: 409, retryAfter: 3, json: { error: { code: "order_in_progress" } } }), /Tunggu 3 detik/);
  assert.strictEqual(O.refusal({ status: 429, retryAfter: 7, json: { error: { code: "rate_limited" } } }), "Terlalu banyak permintaan. Coba lagi dalam 7 detik.");
});
test("upload sends the form token, the honeypot and the file, and refreshes a stale token once (contract 0129)", async () => {
  const answers = [res(200, { form: "f1" }), stale(), res(200, { form: "f2" }), res(201, { upload: "pu_1" })];
  const calls = [], clock = { t: 5000 };
  const fetch = (url, init) => {
    const parts = init && init.body && typeof init.body.entries === "function" ? Array.from(init.body.entries()).map(([k, v]) => [k, typeof v === "string" ? v : "<file>"]) : null;
    calls.push({ url, init, parts });
    return Promise.resolve(answers.shift());
  };
  const file = new Blob(["x"], { type: "image/png" });
  const out = await O.upload("/p/u", file, { fetch, now: () => clock.t, sleep: (ms) => { clock.t += ms; return Promise.resolve(); }, honeypot: { value: "" } });
  assert.strictEqual(out.status, 201);
  assert.deepStrictEqual(calls.map((c) => c.url), ["/p/u/data", "/p/u/upload", "/p/u/data", "/p/u/upload"]);
  assert.deepStrictEqual(calls[1].parts, [["form", "f1"], ["website", ""], ["file", "<file>"]]);
  assert.deepStrictEqual(calls[3].parts.map((p) => p[0] + "=" + p[1]), ["form=f2", "website=", "file=<file>"]);
  assert.strictEqual(calls[3].init.credentials, "omit");
  assert.strictEqual(calls[3].init.headers, undefined, "the browser sets the multipart boundary");
});
