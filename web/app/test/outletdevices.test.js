const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

// Pengaturan › Perangkat outlet (contracts 0058 §11, 0138 §2, §4): outletdevices.js.
const w = {};
vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "outletdevices.js"), "utf8"), { window: w, Date, Math, JSON }, { filename: "outletdevices.js" });
const P = w.RangkaApp.outletDevicesPure;
const plain = (x) => JSON.parse(JSON.stringify(x));

test("outletGroups: paired devices and settings per outlet, revoked devices left out, sorted", () => {
  const g = P.outletGroups(
    [{ id: "a", outlet: "OUT-02" }, { id: "b", outlet: "OUT-01" }, { id: "c", outlet: "OUT-01", revoked_at: "2026-12-01T00:00:00Z" }],
    [{ outlet: "OUT-03", mode: "hold", version: "1.4.2" }, { outlet: "OUT-01", mode: "rollout" }]);
  assert.deepStrictEqual(plain(g).map((x) => [x.outlet, x.devices.map((d) => d.id), x.update && x.update.mode]),
    [["OUT-01", ["b"], "rollout"], ["OUT-02", ["a"], null], ["OUT-03", [], "hold"]]);
});

test("update form: draft from the setting, the body the kernel takes, refusals before sending", () => {
  assert.deepStrictEqual(plain(P.updateDraft(null)), { mode: "rollout", version: "", manifest_url: "" });
  assert.deepStrictEqual(plain(P.updateDraft({ mode: "hold", version: "v1.4.2", manifest_url: "https://rilis.contoh.id/m.json" })), { mode: "hold", version: "v1.4.2", manifest_url: "https://rilis.contoh.id/m.json" });
  assert.deepStrictEqual(plain(P.updateBody({ mode: "hold", version: " 1.4.2 ", manifest_url: "" })), { mode: "hold", version: "1.4.2" });
  assert.deepStrictEqual(plain(P.updateBody({ mode: "rollout", version: "1.4.2", manifest_url: " https://rilis.contoh.id/m.json " })), { mode: "rollout", manifest_url: "https://rilis.contoh.id/m.json" });
  assert.strictEqual(P.updateProblem({ mode: "hold", version: "terbaru" }), "Tulis versi yang ditahan seperti 1.4.2 (boleh diawali v).");
  assert.strictEqual(P.updateProblem({ mode: "hold", version: "1.5.0-rc.1" }), "");
  assert.match(P.updateProblem({ mode: "rollout", manifest_url: "http://rilis.contoh.id/m.json" }), /https/);
  assert.strictEqual(P.updateProblem({ mode: "rollout", manifest_url: "" }), "");
});

test("words: update states, device statuses and drivers; anything else reads unknown", () => {
  assert.deepStrictEqual(["committed", "rolled_back", "exploded"].map(P.updateStateText), ["Versi baru dipakai", "Dikembalikan ke versi lama", "Tidak diketahui"]);
  assert.deepStrictEqual(["ok", "error", "disabled", "x"].map(P.deviceStatusText), ["Tersambung", "Bermasalah", "Dimatikan", "Belum dibuka"]);
  assert.deepStrictEqual(["scanner", "scale", "laser"].map(P.driverText), ["Pemindai barcode", "Timbangan", "Perangkat lain"]);
});

test("printerFlags: rangka-edge's real-time printer status (contract 0162 §1); none for an older agent", () => {
  const f = (p) => plain(P.printerFlags(p)).map((x) => x.text + "/" + x.tone);
  assert.deepStrictEqual(f({ name: "Kasir", status: "ok", error: "" }), []);
  assert.deepStrictEqual(f({ status: "ok", paper: "ok", cover: "closed", online: true }), []);
  assert.deepStrictEqual(f({ status: "ok", paper: "near_end", cover: "closed", online: true }), ["Kertas hampir habis/draft"]);
  assert.deepStrictEqual(f({ status: "error", paper: "out", cover: "open", online: false }), ["Kertas habis/bad", "Tutup printer terbuka/bad", "Offline/bad"]);
  assert.deepStrictEqual(f(null), []);
});
