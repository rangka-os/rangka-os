const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");
const { spawnSync } = require("child_process");

// Contract 0125: i18n.js (language, zone, formats), the English catalogue, bahasa.js and the shell's L().

function load(files, w) {
  w = w || {};
  const ctx = { window: w, Intl, Date };
  for (const f of files) vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", f), "utf8"), ctx, { filename: f });
  return w;
}
const plain = (x) => JSON.parse(JSON.stringify(x));
function store() {
  const m = {};
  return { getItem: (k) => (k in m ? m[k] : null), setItem: (k, v) => { m[k] = String(v); }, removeItem: (k) => { delete m[k]; }, m };
}

test("Indonesian is the source: t() returns the text and fills placeholders", () => {
  const I = load(["i18n.js", "i18n/en.js"]).RangkaI18n;
  assert.strictEqual(I.language(), "id");
  assert.strictEqual(I.t("Simpan"), "Simpan");
  assert.strictEqual(I.t("{n} mnt lalu", { n: 5 }), "5 mnt lalu");
  assert.strictEqual(I.t("Tidak ada di katalog {x}", { x: 1 }), "Tidak ada di katalog 1");
});

test("English: the catalogue's words, a missing entry stays Indonesian and is reported", () => {
  const I = load(["i18n.js", "i18n/en.js"]).RangkaI18n;
  I.set({ language: "en", timezone: "Asia/Makassar" }, { Pelanggan: "Customer" });
  assert.strictEqual(I.t("Simpan"), "Save");
  assert.strictEqual(I.t("{n} mnt lalu", { n: 5 }), "5 min ago");
  assert.strictEqual(I.t("Belum ada di katalog"), "Belum ada di katalog");
  assert.deepStrictEqual(plain(I.missing()), ["Belum ada di katalog"]);
});

test("L(): the label's own en, else the translation files, else Indonesian", () => {
  const I = load(["i18n.js"]).RangkaI18n;
  assert.strictEqual(I.L({ id: "Pelanggan", en: "Client" }), "Pelanggan");
  I.set({ language: "en" }, { Pelanggan: "Customer", Kota: "City" });
  assert.strictEqual(I.L({ id: "Pelanggan", en: "Client" }), "Client");
  assert.strictEqual(I.L({ id: "Kota" }), "City");
  assert.strictEqual(I.L({ id: "Belum" }), "Belum");
  assert.strictEqual(I.L({ en: "Only" }), "Only");
  assert.strictEqual(I.L("teks"), "teks");
  assert.strictEqual(I.L(null), "");
  assert.strictEqual(I.text("Kota"), "City");
});

test("dates follow the language; instants show in the person's zone", () => {
  const I = load(["i18n.js"]).RangkaI18n;
  I.set({ language: "id", timezone: "Asia/Jakarta" });
  assert.strictEqual(I.date("2026-12-10"), "10 Des 2026");
  assert.strictEqual(I.date("2026-12-10", true), "10 Desember 2026");
  assert.strictEqual(I.dateTime("2026-12-10T07:05:00Z"), "10 Des 2026 14.05");
  assert.strictEqual(I.time("2026-12-10T07:05:00Z"), "14.05");
  assert.strictEqual(I.date("bukan tanggal"), "bukan tanggal");
  I.set({ language: "en", timezone: "Asia/Makassar" });
  assert.strictEqual(I.date("2026-12-10"), "10 Dec 2026");
  assert.strictEqual(I.date("2026-12-10T23:30:00Z"), "10 Dec 2026"); // a day is never moved between zones
  assert.strictEqual(I.dateTime("2026-12-10T07:05:00Z"), "10 Dec 2026 15:05");
  assert.strictEqual(I.dateTime("2026-12-10T20:00:00Z"), "11 Dec 2026 04:00"); // the next day in Makassar
  assert.strictEqual(I.dayOf("2026-12-10T20:00:00Z"), "2026-12-11");
  assert.strictEqual(I.day("2026-12-10T07:05:00Z", { year: false }), "10 Dec");
  assert.strictEqual(I.dateTime("2026-12-10 07:05:00"), "10 Dec 2026 15:05"); // stored without a zone: UTC
  assert.strictEqual(I.dateTime("2026-12-10T07:05:00Z", { year: false }, "Asia/Jayapura"), "10 Dec 16:05");
  assert.deepStrictEqual(plain(I.months(false, "id").slice(4, 5)), ["Mei"]);
  assert.strictEqual(I.timeZone(), "Asia/Makassar");
});

test("set() keeps the choice for the next page load; a bad zone or language is ignored", () => {
  const st = store();
  let I = load(["i18n.js"], { localStorage: st }).RangkaI18n;
  I.set({ language: "en", timezone: "Asia/Jayapura" });
  assert.deepStrictEqual(JSON.parse(st.m["rk.app.locale"]), { language: "en", timezone: "Asia/Jayapura" });
  I = load(["i18n.js"], { localStorage: st }).RangkaI18n; // the next page load
  assert.strictEqual(I.language(), "en");
  assert.strictEqual(I.timeZone(), "Asia/Jayapura");
  I.set({ language: "fr", timezone: "Mars/Olympus" });
  assert.strictEqual(I.language(), "id");
  assert.notStrictEqual(I.timeZone(), "Mars/Olympus");
  assert.deepStrictEqual(plain(I.zones().slice(0, 3)), ["Asia/Jakarta", "Asia/Makassar", "Asia/Jayapura"]);
});

test("the English catalogue keeps every placeholder and covers every T() string (tools/i18n_report.py --strict)", () => {
  const EN = require("../i18n/en.js");
  const ph = (s) => (String(s).match(/\{[A-Za-z0-9_]+\}/g) || []).sort().join(" ");
  for (const [k, v] of Object.entries(EN)) {
    assert.ok(String(v).trim(), k + " has an empty translation");
    assert.strictEqual(ph(v), ph(k), k + " → " + v);
  }
  const r = spawnSync("python3", [path.join(__dirname, "..", "..", "..", "tools", "i18n_report.py"), "--json"], { encoding: "utf8" });
  if (r.error) return; // no Python here: CI runs the tool itself
  const rep = JSON.parse(r.stdout);
  assert.deepStrictEqual(rep.missing, [], "UI strings without English");
  assert.deepStrictEqual(rep.placeholders, []);
});

test("bahasa.js: pickers, body and the sample line", () => {
  const w = load(["i18n.js", "i18n/en.js", "bahasa.js"]);
  const RA = w.RangkaApp, I = w.RangkaI18n;
  const view = { business: { language: "id", timezone: "Asia/Jakarta" }, personal: { language: null, timezone: "Europe/Amsterdam" },
    languages: [{ code: "id", name: "Bahasa Indonesia" }, { code: "en", name: "English" }] };
  assert.deepStrictEqual(plain(RA.languageOptions(view).map((o) => o.value)), ["", "id", "en"]);
  assert.strictEqual(RA.languageOptions(view)[0].label, "Ikuti usaha (Bahasa Indonesia)");
  const zo = RA.zoneOptions(view, ["Asia/Jakarta", "Asia/Makassar"]);
  assert.deepStrictEqual(plain(zo.map((o) => o.value)), ["", "Europe/Amsterdam", "Asia/Jakarta", "Asia/Makassar"]); // a saved zone stays pickable
  assert.strictEqual(zo[0].label, "Ikuti usaha (Asia/Jakarta (WIB))");
  assert.strictEqual(RA.zoneName("Asia/Makassar"), "Asia/Makassar (WITA)");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(RA.localeBody("", "Asia/Makassar"))), { language: null, timezone: "Asia/Makassar" });
  const at = new Date("2026-12-10T07:05:00Z");
  assert.strictEqual(RA.sampleText(at, "en", "Asia/Makassar"), "10 Dec 2026 15:05");
  assert.strictEqual(RA.sampleText(at, "id", "Asia/Jakarta"), "10 Des 2026 14.05");
  I.set({ language: "en" });
  assert.strictEqual(RA.languageOptions(view)[0].label, "Follow the business (Bahasa Indonesia)");
});

test("the shell's L() and a module's T() follow RangkaI18n", () => {
  const w = load(["i18n.js", "i18n/en.js", "shell.js"]);
  w.RangkaI18n.set({ language: "en" }, { Penjualan: "Sales" });
  assert.strictEqual(w.RangkaApp.L({ id: "Penjualan" }), "Sales");
  assert.strictEqual(w.RangkaApp.L({ id: "Faktur", en: "Invoice" }), "Invoice");
  const g = w.RangkaApp.sideNav({ apps: [], models: {}, dashboards: {}, user: { roles: ["owner"] } }, { approvals: true }, {});
  assert.ok(g.pinned.some((x) => x.label === "Home"), JSON.stringify(g.pinned));
});
