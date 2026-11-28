const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const w = { atob: (s) => Buffer.from(s, "base64").toString("binary") };
vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "pwa.js"), "utf8"), { window: w, URL }, { filename: "pwa.js" });
const P = w.RangkaApp.pwaHelpers;

test("canRegister: secure, not framed, a worker API, no ?sw=0", () => {
  const ok = { sw: true, framed: false, secure: true, search: "" };
  assert.strictEqual(P.canRegister(ok), true);
  assert.strictEqual(P.canRegister(Object.assign({}, ok, { search: "?mode=ubah" })), true);
  assert.strictEqual(P.canRegister(Object.assign({}, ok, { framed: true })), false, "inside Rangka Cloud's frame");
  assert.strictEqual(P.canRegister(Object.assign({}, ok, { secure: false })), false, "plain HTTP on a LAN address");
  assert.strictEqual(P.canRegister(Object.assign({}, ok, { sw: false })), false);
  assert.strictEqual(P.canRegister(Object.assign({}, ok, { search: "?sw=0" })), false);
  assert.strictEqual(P.canRegister(Object.assign({}, ok, { search: "?a=1&sw=0" })), false);
  assert.strictEqual(P.canRegister(Object.assign({}, ok, { search: "?sw=01" })), true);
  assert.strictEqual(P.canRegister(null), false);
});

test("isIOS: iPhone, iPad, iPadOS reporting a Mac with touch", () => {
  assert.strictEqual(P.isIOS("Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X)", "iPhone", 5), true);
  assert.strictEqual(P.isIOS("Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)", "MacIntel", 5), true);
  assert.strictEqual(P.isIOS("Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)", "MacIntel", 0), false);
  assert.strictEqual(P.isIOS("Mozilla/5.0 (Linux; Android 15)", "Linux armv8l", 5), false);
});

test("isStandalone: iOS navigator.standalone or display-mode standalone", () => {
  assert.strictEqual(P.isStandalone(null, true), true);
  assert.strictEqual(P.isStandalone(() => ({ matches: true }), undefined), true);
  assert.strictEqual(P.isStandalone(() => ({ matches: false }), false), false);
  assert.strictEqual(P.isStandalone(() => { throw new Error("no"); }, undefined), false);
});

test("relayOrigin: the frame's parent origin, else the referrer's, else no relay", () => {
  assert.strictEqual(P.relayOrigin(["https://app.juragan.example"], ""), "https://app.juragan.example");
  assert.strictEqual(P.relayOrigin([], "https://app.juragan.example/bisnis/x?y=1"), "https://app.juragan.example");
  assert.strictEqual(P.relayOrigin(undefined, ""), "");
  assert.strictEqual(P.relayOrigin(["null"], ""), "");
  assert.strictEqual(P.relayOrigin(["javascript:alert(1)"], ""), "");
});

test("pushAnswer: only the parent's answer to this ask, with a known state", () => {
  const o = "https://app.juragan.example";
  const ok = { type: "rangka:push-state", id: "p1", state: "off" };
  assert.strictEqual(P.pushAnswer(ok, "p1", o, o), "off");
  for (const st of ["on", "blocked", "unsupported"]) assert.strictEqual(P.pushAnswer(Object.assign({}, ok, { state: st }), "p1", o, o), st);
  assert.strictEqual(P.pushAnswer(ok, "p2", o, o), null, "another ask");
  assert.strictEqual(P.pushAnswer(ok, "p1", "https://evil.example", o), null, "another origin");
  assert.strictEqual(P.pushAnswer(Object.assign({}, ok, { state: "maybe" }), "p1", o, o), null, "unknown state");
  assert.strictEqual(P.pushAnswer({ type: "other", id: "p1", state: "on" }, "p1", o, o), null);
  assert.strictEqual(P.pushAnswer(null, "p1", o, o), null);
  assert.strictEqual(P.pushAnswer(ok, "p1", o, ""), null, "no relay origin");
});

test("appName: short_name, else name, else Rangka", () => {
  assert.strictEqual(P.appName({ name: "Zafdoz Usaha", short_name: "Zafdoz" }), "Zafdoz");
  assert.strictEqual(P.appName({ name: "Zafdoz" }), "Zafdoz");
  assert.strictEqual(P.appName({ name: "  ", short_name: "" }), "Rangka");
  assert.strictEqual(P.appName({ short_name: 7, name: "Zafdoz" }), "Zafdoz");
  assert.strictEqual(P.appName(null), "Rangka");
  assert.strictEqual(P.appName("x"), "Rangka");
});

test("vapidKey: a base64url P-256 point to applicationServerKey bytes, else null", () => {
  const raw = Buffer.alloc(65, 7); raw[0] = 4;
  const k = P.vapidKey(raw.toString("base64url"));
  assert.ok(k instanceof Uint8Array || (k && k.length === 65), "bytes");
  assert.strictEqual(k.length, 65);
  assert.strictEqual(k[0], 4);
  assert.strictEqual(P.vapidKey(raw.subarray(0, 33).toString("base64url")), null, "a compressed or short key");
  assert.strictEqual(P.vapidKey(""), null);
  assert.strictEqual(P.vapidKey(null), null);
  assert.strictEqual(P.vapidKey("!!!"), null);
});

test("subscriptionBody: what the kernel stores from PushSubscription.toJSON()", () => {
  const json = { endpoint: "https://fcm.googleapis.com/fcm/send/abc", expirationTime: null, keys: { p256dh: "BPk", auth: "c2Vj" } };
  assert.deepStrictEqual(JSON.parse(JSON.stringify(P.subscriptionBody(json, "Chrome di Android"))),
    { kind: "webpush", endpoint: json.endpoint, keys: { p256dh: "BPk", auth: "c2Vj" }, label: "Chrome di Android" });
  assert.strictEqual(P.subscriptionBody({ endpoint: "https://x" }, ""), null, "no keys");
  assert.strictEqual(P.subscriptionBody(null, ""), null);
});

test("checkBody: endpoint and keys.auth from PushSubscription.toJSON() for the check route", () => {
  const json = { endpoint: "https://fcm.googleapis.com/fcm/send/abc", expirationTime: null, keys: { p256dh: "BPk", auth: "c2Vj" } };
  assert.deepStrictEqual(JSON.parse(JSON.stringify(P.checkBody(json))), { endpoint: json.endpoint, auth: "c2Vj" });
  assert.deepStrictEqual(JSON.parse(JSON.stringify(P.checkBody({ endpoint: "https://x" }))), { endpoint: "https://x", auth: "" }, "no keys: no proof");
  assert.strictEqual(P.checkBody({ keys: { auth: "c2Vj" } }), null, "no endpoint");
  assert.strictEqual(P.checkBody(null), null);
});

test("deviceLabel: browser and system in plain words", () => {
  assert.strictEqual(P.deviceLabel("Mozilla/5.0 (Linux; Android 15; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Mobile Safari/537.36"), "Chrome di Android");
  assert.strictEqual(P.deviceLabel("Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1"), "Safari di iPhone");
  assert.strictEqual(P.deviceLabel("Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36 Edg/131.0"), "Edge di Windows");
  assert.strictEqual(P.deviceLabel("Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0"), "Firefox di Linux");
  assert.strictEqual(P.deviceLabel(""), "Browser");
});
