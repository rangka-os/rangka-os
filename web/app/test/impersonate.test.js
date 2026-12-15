"use strict";
const test = require("node:test");
const assert = require("node:assert");

// Contract 0152: Lihat sebagai (impersonation for support) in the web app.
global.window = global;
require("../impersonate.js");
const A = global.RangkaApp;
const plain = (x) => JSON.parse(JSON.stringify(x));

const now = Date.parse("2026-12-16T07:00:00Z");
const im = (o) => Object.assign({ id: "imp_1", by_email: "ceo@toko.id", by_kind: "owner", user_email: "rani@toko.id", user_name: "Rani", writes: false,
  expires_at: "2026-12-16T07:30:00Z" }, o);

test("impReadOnly: only while viewing as a member without writes", () => {
  assert.strictEqual(A.impReadOnly({ impersonation: im() }), true);
  assert.strictEqual(A.impReadOnly({ impersonation: im({ writes: true }) }), false);
  assert.strictEqual(A.impReadOnly({ impersonation: null }), false);
  assert.strictEqual(A.impReadOnly(null), false);
});

test("impMinutesLeft rounds up and stops at zero", () => {
  assert.strictEqual(A.impMinutesLeft(im(), now), 30);
  assert.strictEqual(A.impMinutesLeft(im(), now + 29.5 * 60000), 1);
  assert.strictEqual(A.impMinutesLeft(im(), now + 31 * 60000), 0);
  assert.strictEqual(A.impMinutesLeft(im({ expires_at: "nonsense" }), now), 0);
  assert.strictEqual(A.impMinutesLeft(null, now), 0);
});

test("impBannerText names the member, the mode and the end", () => {
  const t = A.impBannerText({ name: "Rani", email: "rani@toko.id", impersonation: im() }, now);
  assert.match(t, /^Kamu melihat sebagai Rani · hanya baca · berakhir \d\d\.\d\d \(30 menit lagi\)$/);
  assert.match(A.impBannerText({ name: "rani@toko.id", email: "rani@toko.id", impersonation: im({ writes: true }) }, now), /^Kamu melihat sebagai Rani · perubahan disimpan atas namanya/);
  assert.match(A.impBannerText({ email: "x@toko.id", impersonation: im() }, now + 3600000), /waktunya habis$/);
  assert.strictEqual(A.impBannerText({ email: "x@toko.id" }, now), "");
});

test("impStartBody: trimmed reason, 30 minutes unless picked, writes only when ticked", () => {
  assert.deepStrictEqual(plain(A.impStartBody({ user_id: 7 }, { reason: "  cek  ", minutes: "60", writes: true })), { user_id: 7, reason: "cek", minutes: 60, writes: true });
  assert.deepStrictEqual(plain(A.impStartBody({ user_id: 7 }, { reason: "x", minutes: "", writes: "on" })), { user_id: 7, reason: "x", minutes: 30, writes: false });
});

test("impCanStart: never an owner, never yourself, never while already viewing as someone", () => {
  const me = { id: 1 };
  assert.strictEqual(A.impCanStart({ user_id: 2, role: "cashier", access: "active" }, me), true);
  assert.strictEqual(A.impCanStart({ user_id: 2, role: "cashier", access: "pending" }, me), true);
  assert.strictEqual(A.impCanStart({ user_id: 2, role: "owner", access: "active" }, me), false);
  assert.strictEqual(A.impCanStart({ user_id: 1, role: "cashier", access: "active" }, me), false);
  assert.strictEqual(A.impCanStart({ user_id: 2, role: "cashier", access: "removed" }, me), false);
  assert.strictEqual(A.impCanStart({ user_id: 2, role: "cashier", access: "none" }, me), false);
  assert.strictEqual(A.impCanStart({ user_id: 2, role: "cashier", access: "active" }, { id: 1, impersonation: im() }), false);
});

test("supportCode reads k= from the support link", () => {
  assert.strictEqual(A.supportCode("#/masuk/dukungan?k=abc%2Bdef"), "abc+def");
  assert.strictEqual(A.supportCode("#/masuk/dukungan?x=1&k=zz"), "zz");
  assert.strictEqual(A.supportCode("#/masuk/dukungan"), "");
});

test("grantBody: a day unless picked, read only unless ticked", () => {
  assert.deepStrictEqual(plain(A.grantBody({ hours: "72", writes: true, note: " tiket #4 " })), { hours: 72, writes: true, note: "tiket #4" });
  assert.deepStrictEqual(plain(A.grantBody({})), { hours: 24, writes: false, note: "" });
});

test("impEndLabel names each end", () => {
  assert.strictEqual(A.impEndLabel("expired"), "Waktunya habis");
  assert.strictEqual(A.impEndLabel("grant_revoked"), "Akses dicabut");
  assert.strictEqual(A.impEndLabel("other"), "other");
});
