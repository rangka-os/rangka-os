"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

// Contract 0151 §6: follow.js's pure helpers.
const w = {};
vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "follow.js"), "utf8"), { window: w }, { filename: "follow.js" });
const F = w.RangkaApp.follow;
const plain = (x) => JSON.parse(JSON.stringify(x));

test("normalizeTag matches the kernel: trimmed, one space, lowercased, letters, digits, space, - and _", () => {
  assert.strictEqual(F.normalizeTag("  VIP "), "vip");
  assert.strictEqual(F.normalizeTag("Garansi   1"), "garansi 1");
  assert.strictEqual(F.normalizeTag("follow-up_senin"), "follow-up_senin");
  assert.strictEqual(F.normalizeTag("Pelanggan Lama"), "pelanggan lama");
  assert.strictEqual(F.normalizeTag("Café"), "café");
  assert.strictEqual(F.normalizeTag(""), null);
  assert.strictEqual(F.normalizeTag("   "), null);
  assert.strictEqual(F.normalizeTag("a/b"), null);
  assert.strictEqual(F.normalizeTag("<b>"), null);
  assert.strictEqual(F.normalizeTag("x".repeat(32)), "x".repeat(32));
  assert.strictEqual(F.normalizeTag("x".repeat(33)), null);
});

test("addTag adds once, sorted, and stops at ten", () => {
  assert.deepStrictEqual(plain(F.addTag(["vip"], " Garansi ")), { tags: ["garansi", "vip"], error: "" });
  assert.deepStrictEqual(plain(F.addTag(["vip"], "VIP")), { tags: ["vip"], error: "" });
  assert.ok(F.addTag([], "a/b").error.indexOf("32 karakter") >= 0);
  const ten = ["0", "1", "2", "3", "4", "5", "6", "7", "8", "9"];
  const r = F.addTag(ten, "baru");
  assert.strictEqual(r.tags.length, 10);
  assert.ok(r.error.indexOf("10 label") >= 0);
});

test("access, follow and filter texts", () => {
  assert.strictEqual(F.accessText("read"), "Bisa melihat");
  assert.strictEqual(F.accessText("write"), "Bisa mengubah");
  assert.deepStrictEqual(plain(F.followText({ following: false, followers: 0 })), { label: "Ikuti", title: "0 orang mengikuti data ini" });
  assert.deepStrictEqual(plain(F.followText({ following: true, followers: 1 })), { label: "Mengikuti", title: "Kamu mengikuti data ini" });
  assert.strictEqual(F.followText({ following: true, followers: 3 }).title, "3 orang mengikuti data ini");
  assert.strictEqual(F.followText(null).label, "Ikuti");
  assert.strictEqual(F.tagFilterText(null), "Label");
  assert.strictEqual(F.tagFilterText("vip"), "Label: vip");
});

test("shareError uses the kernel's words; sharedHash opens the record", () => {
  assert.strictEqual(F.shareError({ status: 0 }), "Server tidak terjangkau. Coba lagi.");
  assert.strictEqual(F.shareError({ status: 422, body: { errors: [{ code: "share_refused", message: "Orang ini tidak bisa diberi akses." }] } }), "Orang ini tidak bisa diberi akses.");
  assert.strictEqual(F.shareError({ status: 403, code: "not_allowed", message: "Hanya yang boleh mengubah." }), "Hanya yang boleh mengubah.");
  assert.strictEqual(F.shareError({ status: 403, code: "permission_denied", message: "x" }), "Kamu tidak punya akses untuk ini.");
  assert.strictEqual(F.shareError({ status: 404 }), "Data ini sudah tidak ada.");
  assert.strictEqual(F.shareError(null), "");
  assert.strictEqual(F.sharedHash({ model: "deal", record: "DEAL-00011" }), "#/r/deal/DEAL-00011");
  assert.strictEqual(F.sharedHash({ model: "sales_invoice", record: "INV/2026 1" }), "#/r/sales_invoice/INV%2F2026%201");
});
