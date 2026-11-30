"use strict";
const test = require("node:test");
const assert = require("node:assert");

global.window = global;
require("../security.js");
const A = global.RangkaApp;

test("secretGroups splits the base32 secret in fours", () => {
  assert.strictEqual(A.secretGroups("JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"), "JBSW Y3DP EHPK 3PXP JBSW Y3DP EHPK 3PXP");
  assert.strictEqual(A.secretGroups("ABCDE"), "ABCD E");
  assert.strictEqual(A.secretGroups(""), "");
  assert.strictEqual(A.secretGroups(null), "");
});

test("codeKind tells a TOTP code from a recovery code, whatever the spacing and case", () => {
  assert.strictEqual(A.codeKind("123456"), "totp");
  assert.strictEqual(A.codeKind(" 123 456 "), "totp");
  assert.strictEqual(A.codeKind("12345"), "");
  assert.strictEqual(A.codeKind("1234567"), "");
  assert.strictEqual(A.codeKind("abcd-efgh-jkmn-pqrs"), "recovery");
  assert.strictEqual(A.codeKind("ABCD EFGH JKMN PQRS"), "recovery");
  assert.strictEqual(A.codeKind("abcd-efgh"), "");
  assert.strictEqual(A.normaliseTwoFactorCode(" AbCd-EfGh "), "abcdefgh");
});

test("signInStep reads the step of a sign-in answer", () => {
  assert.strictEqual(A.signInStep({ step: "two_factor" }), "two_factor");
  assert.strictEqual(A.signInStep({ step: "two_factor_enrol", expires_in: 600 }), "two_factor_enrol");
  assert.strictEqual(A.signInStep({ user: { id: 1 } }), "");
  assert.strictEqual(A.signInStep({ step: "other" }), "");
  assert.strictEqual(A.signInStep(null), "");
});

test("recoveryText names the account and the date, one code per line", () => {
  const t = A.recoveryText(["aaaa-bbbb-cccc-dddd", "eeee-ffff-gggg-hhhh"], "own@toko.id", new Date(2026, 10, 29));
  assert.strictEqual(t, "Kode pemulihan Rangka untuk own@toko.id\nDibuat 2026-11-29. Setiap kode hanya bisa dipakai sekali.\n\naaaa-bbbb-cccc-dddd\neeee-ffff-gggg-hhhh\n");
  assert.ok(A.recoveryText([], "").startsWith("Kode pemulihan Rangka\n"));
});

test("twoFactorLabel says the state in a word", () => {
  assert.deepStrictEqual({ ...A.twoFactorLabel({ available: true, enabled: true }) }, { text: "Aktif", tone: "ok" });
  assert.deepStrictEqual({ ...A.twoFactorLabel({ available: true, required: true }) }, { text: "Wajib, belum aktif", tone: "bad" });
  assert.deepStrictEqual({ ...A.twoFactorLabel({ available: true }) }, { text: "Belum aktif", tone: "default" });
  assert.strictEqual(A.twoFactorLabel({ available: false, enabled: true }).text, "Tidak dipakai di usaha ini");
  assert.strictEqual(A.twoFactorLabel(null).text, "Tidak dipakai di usaha ini");
});

test("loginErrorText: the kernel's message, one wording for a wrong password, the network", () => {
  assert.strictEqual(A.loginErrorText({ status: 401, code: "bad_login", message: "email atau kata sandi salah" }), "Email atau kata sandi salah");
  assert.strictEqual(A.loginErrorText({ status: 429, code: "too_many_attempts", message: "Terlalu banyak percobaan masuk. Coba lagi dalam beberapa menit." }),
    "Terlalu banyak percobaan masuk. Coba lagi dalam beberapa menit.");
  assert.strictEqual(A.loginErrorText({ status: 401, code: "two_factor_invalid", message: "Kode salah atau sudah dipakai. Coba kode yang baru." }),
    "Kode salah atau sudah dipakai. Coba kode yang baru.");
  assert.strictEqual(A.loginErrorText({ status: 0 }), "Tidak bisa terhubung ke server. Coba lagi.");
  assert.strictEqual(A.loginErrorText(null), "");
});

test("passwordProblem: length in characters, then the two copies", () => {
  assert.strictEqual(A.passwordProblem("pendek", "pendek", 12), "Kata sandi minimal 12 karakter.");
  assert.strictEqual(A.passwordProblem("ééééééééééé", undefined, 12), "Kata sandi minimal 12 karakter."); // 11 characters
  assert.strictEqual(A.passwordProblem("kata-sandi-panjang", "kata-sandi-panjanG", 12), "Kedua kata sandi tidak sama.");
  assert.strictEqual(A.passwordProblem("kata-sandi-panjang", "kata-sandi-panjang", 12), "");
  assert.strictEqual(A.passwordProblem("dua-belas-12", undefined), "");
});

test("secondStepOf reads the step of a 401 two_factor_required (a session held for its second step)", () => {
  assert.strictEqual(A.secondStepOf({ error: { code: "two_factor_required", step: "two_factor_enrol" } }), "two_factor_enrol");
  assert.strictEqual(A.secondStepOf({ error: { code: "two_factor_required", step: "two_factor" } }), "two_factor");
  assert.strictEqual(A.secondStepOf({ error: { code: "unauthenticated" } }), "");
  assert.strictEqual(A.secondStepOf({ error: { code: "two_factor_required", step: "nope" } }), "");
  assert.strictEqual(A.secondStepOf(null), "");
});

test("nextExpired keeps the second-step dialog when a plain 401 arrives alongside", () => {
  assert.strictEqual(A.nextExpired(false, "two_factor_enrol"), "two_factor_enrol");
  assert.strictEqual(A.nextExpired("two_factor_enrol", ""), "two_factor_enrol");
  assert.strictEqual(A.nextExpired("two_factor", undefined), "two_factor");
  assert.strictEqual(A.nextExpired(true, "two_factor"), "two_factor");
  assert.strictEqual(A.nextExpired(false, ""), true);
  assert.strictEqual(A.nextExpired(true, ""), true);
});
