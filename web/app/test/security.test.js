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

/* ----- passkeys (contract 0127) */

test("base64url round-trips bytes the way the kernel writes them (no padding, - and _)", () => {
  const b = A.b64urlToBytes("AQID_-8");
  assert.deepStrictEqual(Array.from(b), [1, 2, 3, 255, 239]);
  assert.strictEqual(A.bytesToB64url(b), "AQID_-8");
  assert.strictEqual(A.bytesToB64url(b.buffer), "AQID_-8");
  assert.strictEqual(A.bytesToB64url(new Uint8Array([251, 255])), "-_8");
  assert.deepStrictEqual(Array.from(A.b64urlToBytes("-_8=")), [251, 255]); // padded too
  assert.strictEqual(A.bytesToB64url(null), "");
});

test("passkeyCreateOptions and passkeyGetOptions turn the kernel's strings into bytes, and keep the rest", () => {
  const kernel = { challenge_id: "tok", options: { publicKey: { challenge: "AAEC", rp: { id: "toko.id", name: "Rangka" },
    user: { id: "BAUG", name: "own@toko.id", displayName: "Pemilik" }, pubKeyCredParams: [{ type: "public-key", alg: -7 }],
    excludeCredentials: [{ type: "public-key", id: "CQo" }], authenticatorSelection: { residentKey: "required", userVerification: "required" }, attestation: "none" } } };
  const c = A.passkeyCreateOptions(kernel);
  assert.deepStrictEqual(Array.from(c.challenge), [0, 1, 2]);
  assert.deepStrictEqual(Array.from(c.user.id), [4, 5, 6]);
  assert.strictEqual(c.user.name, "own@toko.id");
  assert.deepStrictEqual(Array.from(c.excludeCredentials[0].id), [9, 10]);
  assert.strictEqual(c.excludeCredentials[0].type, "public-key");
  assert.strictEqual(c.rp.id, "toko.id");
  assert.strictEqual(c.attestation, "none");
  assert.strictEqual(kernel.options.publicKey.challenge, "AAEC", "the kernel's answer is left as it was");
  const g = A.passkeyGetOptions({ options: { publicKey: { challenge: "AAEC", rpId: "toko.id", userVerification: "required", allowCredentials: [{ type: "public-key", id: "CQo" }] } } });
  assert.deepStrictEqual(Array.from(g.challenge), [0, 1, 2]);
  assert.deepStrictEqual(Array.from(g.allowCredentials[0].id), [9, 10]);
  assert.strictEqual(g.userVerification, "required");
  assert.strictEqual(A.passkeyGetOptions({ publicKey: { challenge: "AAEC" } }).allowCredentials, undefined); // discoverable
});

test("passkeyCredentialJSON writes a registration and an assertion as WebAuthn JSON", () => {
  const u8 = (a) => new Uint8Array(a).buffer;
  const reg = A.passkeyCredentialJSON({ id: "CQo", rawId: u8([9, 10]), type: "public-key", authenticatorAttachment: "platform",
    response: { clientDataJSON: u8([1]), attestationObject: u8([2]), getTransports: () => ["internal", "hybrid"] }, getClientExtensionResults: () => ({ credProps: { rk: true } }) });
  assert.deepStrictEqual(JSON.parse(JSON.stringify(reg)), { id: "CQo", rawId: "CQo", type: "public-key", authenticatorAttachment: "platform",
    response: { clientDataJSON: "AQ", attestationObject: "Ag", transports: ["internal", "hybrid"] }, clientExtensionResults: { credProps: { rk: true } } });
  const get = A.passkeyCredentialJSON({ id: "CQo", rawId: u8([9, 10]), response: { clientDataJSON: u8([1]), authenticatorData: u8([3]), signature: u8([4]), userHandle: u8([5]) } });
  assert.deepStrictEqual(JSON.parse(JSON.stringify(get.response)), { clientDataJSON: "AQ", authenticatorData: "Aw", signature: "BA", userHandle: "BQ" });
  assert.strictEqual(get.type, "public-key");
  const noHandle = A.passkeyCredentialJSON({ id: "x", rawId: u8([1]), response: { clientDataJSON: u8([1]), authenticatorData: u8([3]), signature: u8([4]), userHandle: null } });
  assert.strictEqual(noHandle.response.userHandle, undefined);
  assert.strictEqual(A.passkeyCredentialJSON(null), null);
});

test("passkeySupported needs WebAuthn on a secure page", () => {
  const nav = { credentials: { create() {}, get() {} } };
  assert.strictEqual(A.passkeySupported({ PublicKeyCredential: function () {}, navigator: nav, isSecureContext: true }), true);
  assert.strictEqual(A.passkeySupported({ PublicKeyCredential: function () {}, navigator: nav, isSecureContext: false }), false);
  assert.strictEqual(A.passkeySupported({ navigator: nav }), false);
  assert.strictEqual(A.passkeySupported({ PublicKeyCredential: function () {}, navigator: {} }), false);
});

test("passkeyErrorText: the browser's refusals in words, else the kernel's message", () => {
  assert.strictEqual(A.passkeyErrorText({ name: "NotAllowedError" }), "Passkey dibatalkan atau waktunya habis. Coba lagi.");
  assert.strictEqual(A.passkeyErrorText({ name: "InvalidStateError" }), "Perangkat ini sudah menyimpan passkey untuk akunmu.");
  assert.strictEqual(A.passkeyErrorText({ name: "SecurityError" }), "Passkey tidak bisa dipakai di alamat ini.");
  assert.strictEqual(A.passkeyErrorText({ status: 401, code: "passkey_invalid", message: "Passkey tidak dikenali" }), "Passkey tidak dikenali");
  assert.strictEqual(A.passkeyErrorText({ status: 401, code: "bad_login" }), "Email atau kata sandi salah");
  assert.strictEqual(A.passkeyErrorText(null), "");
});

test("passkeyDefaultName names the device from the user agent", () => {
  assert.strictEqual(A.passkeyDefaultName("Mozilla/5.0 (Linux; Android 14; SM-A546E) AppleWebKit/537.36 Chrome/131.0 Mobile Safari/537.36"), "HP Android");
  assert.strictEqual(A.passkeyDefaultName("Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 Version/18.1 Mobile/15E148 Safari/604.1"), "iPhone");
  assert.strictEqual(A.passkeyDefaultName("Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 Version/18.1 Safari/605.1.15"), "Mac");
  assert.strictEqual(A.passkeyDefaultName("Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/131.0"), "Windows");
  assert.strictEqual(A.passkeyDefaultName(""), "Passkey");
});

test("passkeyMetaText: made, last used, synced", () => {
  const now = new Date("2026-12-10T03:04:00Z");
  assert.strictEqual(A.passkeyMetaText({ created_at: "2026-10-27T03:00:00Z", last_used_at: "2026-12-10T03:00:00Z", synced: true }, now),
    "Dibuat 27 Okt 2026 · Terakhir dipakai 4 menit lalu · Tersinkron");
  assert.strictEqual(A.passkeyMetaText({ created_at: "2026-10-27T03:00:00Z", last_used_at: null }, now), "Dibuat 27 Okt 2026 · Belum pernah dipakai");
  assert.strictEqual(A.passkeyMetaText(null), "");
});

test("stepMethods reads what a second step can be answered with, from a sign-in answer or a 401", () => {
  assert.deepStrictEqual(A.stepMethods({ step: "two_factor", methods: ["passkey"] }), ["passkey"]);
  assert.deepStrictEqual(A.stepMethods({ error: { code: "two_factor_required", step: "two_factor", methods: ["totp", "recovery", "passkey"] } }), ["totp", "recovery", "passkey"]);
  assert.strictEqual(A.stepMethods({ step: "two_factor" }), null);
  assert.strictEqual(A.stepMethods(null), null);
});

test("twoFactorLabel: a passkey is the second factor of a person without TOTP", () => {
  assert.deepStrictEqual({ ...A.twoFactorLabel({ available: true, required: true, passkey: true }) }, { text: "Aktif lewat passkey", tone: "ok" });
  assert.deepStrictEqual({ ...A.twoFactorLabel({ available: true, enabled: true, passkey: true }) }, { text: "Aktif", tone: "ok" });
});

test("sessionMetaText names a passkey session", () => {
  assert.strictEqual(A.sessionMetaText({ ip: "10.0.0.1", current: true, method: "passkey" }), "10.0.0.1 · Sedang dipakai · lewat passkey");
});

test("passkeyHostOk: the relying party's host or one below it, never an IP address or another name", () => {
  assert.strictEqual(A.passkeyHostOk("toko.id", "toko.id"), true);
  assert.strictEqual(A.passkeyHostOk("toko.id", "app.toko.id"), true);
  assert.strictEqual(A.passkeyHostOk("toko.id", "eviltoko.id"), false);
  assert.strictEqual(A.passkeyHostOk("localhost", "127.0.0.1"), false);
  assert.strictEqual(A.passkeyHostOk("localhost", "LOCALHOST"), true);
  assert.strictEqual(A.passkeyHostOk("", "toko.id"), false);
});

test("the passkey words follow the person's language (contract 0127 x 0125)", () => {
  const fs = require("fs"), path = require("path"), vm = require("vm");
  const w = {};
  const ctx = { window: w, Date, Intl };
  for (const f of ["i18n.js", "i18n/en.js"]) vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", f), "utf8"), ctx, { filename: f });
  w.RangkaI18n.set({ language: "en", timezone: "Asia/Jakarta" });
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "security.js"), "utf8"), ctx, { filename: "security.js" });
  const S = w.RangkaApp;
  const now = new Date("2026-12-10T10:00:00Z");
  assert.strictEqual(S.passkeyMetaText({ created_at: "2026-12-01T03:00:00Z", last_used_at: "2026-12-10T09:55:00Z", synced: true }, now),
    "Created 1 Dec 2026 · Last used 5 minutes ago · Synced");
  assert.strictEqual(S.passkeyMetaText({ last_used_at: "" }, now), "Never used");
  assert.strictEqual(S.passkeyErrorText({ name: "NotAllowedError" }), "The passkey was cancelled or timed out. Try again.");
  assert.strictEqual(S.sessionMetaText({ ip: "10.20.30.40", current: true, method: "passkey" }, now), "10.20.30.40 · In use · via passkey");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(S.twoFactorLabel({ passkey: true }))), { text: "On through a passkey", tone: "ok" });
});
