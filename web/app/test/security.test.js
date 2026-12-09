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

test("sessionDeviceText names what a session runs on (contract 0114 §1)", () => {
  assert.strictEqual(A.sessionDeviceText({ browser: "Chrome", os: "Android" }), "Chrome di Android");
  assert.strictEqual(A.sessionDeviceText({ browser: "Firefox", os: "" }), "Firefox");
  assert.strictEqual(A.sessionDeviceText({ browser: "", os: "iPhone" }), "iPhone");
  assert.strictEqual(A.sessionDeviceText({}), "Perangkat tidak dikenal");
  assert.strictEqual(A.sessionDeviceText({ device: { id: "dev_1", name: "Kasir depan" }, browser: "Chrome" }), "Perangkat kasir Kasir depan");
  assert.strictEqual(A.sessionDeviceText({ system: true }), "Sesi sistem");
  assert.strictEqual(A.sessionDeviceText(null), "");
});

test("sessionSeenText says when a session was last used", () => {
  const now = new Date("2026-12-09T10:00:00Z");
  assert.strictEqual(A.sessionSeenText({ current: true, last_seen_at: "2026-01-01T00:00:00Z" }, now), "Sedang dipakai");
  assert.strictEqual(A.sessionSeenText({ pending: true }, now), "Belum selesai masuk");
  assert.strictEqual(A.sessionSeenText({ last_seen_at: "2026-12-09T09:59:30Z" }, now), "Aktif baru saja");
  assert.strictEqual(A.sessionSeenText({ last_seen_at: "2026-12-09T09:55:00Z" }, now), "Aktif 5 menit lalu");
  assert.strictEqual(A.sessionSeenText({ last_seen_at: null, created_at: "2026-12-09T07:00:00Z" }, now), "Aktif 3 jam lalu");
  assert.match(A.sessionSeenText({ last_seen_at: "2026-10-27T12:00:00Z" }, now), /^Aktif 27 Okt 2026$/);
});

test("sessionMetaText joins address, last use, method and, across organisations, the organisation", () => {
  const now = new Date("2026-12-09T10:00:00Z");
  const si = { ip: "203.0.113.7", last_seen_at: "2026-12-09T09:55:00Z", method: "password", org: { id: "kopi", name: "Kopi Senja" } };
  assert.strictEqual(A.sessionMetaText(si, now, false), "203.0.113.7 · Aktif 5 menit lalu · lewat kata sandi");
  assert.strictEqual(A.sessionMetaText(si, now, true), "203.0.113.7 · Aktif 5 menit lalu · lewat kata sandi · Kopi Senja");
  assert.strictEqual(A.sessionMetaText({ method: "pin", current: true }, now, false), "Sedang dipakai · lewat PIN kasir");
  assert.strictEqual(A.sessionsManyOrgs([{ org: { id: "a" } }, { org: { id: "a" } }]), false);
  assert.strictEqual(A.sessionsManyOrgs([{ org: { id: "a" } }, { org: { id: "b" } }]), true);
  assert.strictEqual(A.sessionsManyOrgs(null), false);
});

test("the IP allowlist form: entries per line, commas and spaces too; the body and the draft (contract 0114 §5.1)", () => {
  assert.deepStrictEqual(Array.from(A.parseRanges(" 10.0.0.0/8\n203.0.113.7, 198.51.100.7 \n\n2001:db8::/32 ")), ["10.0.0.0/8", "203.0.113.7", "198.51.100.7", "2001:db8::/32"]);
  assert.deepStrictEqual(Array.from(A.parseRanges("")), []);
  assert.deepStrictEqual(JSON.parse(JSON.stringify(A.allowlistBody({ owner: "10.0.0.0/8\n", kasir: "" }))), { roles: { owner: ["10.0.0.0/8"], kasir: [] } });
  assert.deepStrictEqual(JSON.parse(JSON.stringify(A.allowlistDraft({ roles: [{ role: "owner", ranges: ["10.0.0.0/8", "198.51.100.7"] }], address: "x" }))),
    { owner: "10.0.0.0/8\n198.51.100.7" });
  assert.deepStrictEqual(JSON.parse(JSON.stringify(A.allowlistDraft(null))), {});
  assert.strictEqual(A.allowlistErrorText({ status: 409, code: "ip_allowlist_locks_out", message: "Alamatmu sekarang (1.2.3.4) tidak ada" }), "Alamatmu sekarang (1.2.3.4) tidak ada");
  assert.strictEqual(A.allowlistErrorText({ status: 0 }), "Tidak bisa terhubung ke server. Coba lagi.");
});
