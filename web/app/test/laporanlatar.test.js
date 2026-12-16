"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

// laporanlatar.js helpers alone (no React), the API calls of background runs and their route (contract 0154 §8)
function load() {
  const w = {};
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "laporanlatar.js"), "utf8"), { window: w }, { filename: "laporanlatar.js" });
  return w.RangkaApp;
}
const plain = (x) => JSON.parse(JSON.stringify(x));
const A = load();

test("runEnded and runStateLabel", () => {
  assert.strictEqual(A.runEnded(null), false);
  assert.strictEqual(A.runEnded({ state: "queued" }), false);
  assert.strictEqual(A.runEnded({ state: "running" }), false);
  assert.strictEqual(A.runEnded({ state: "ready" }), true);
  assert.strictEqual(A.runEnded({ state: "failed" }), true);
  assert.deepStrictEqual(plain(A.runStateLabel({ state: "queued" })), { text: "Sedang disiapkan", tone: "warn" });
  assert.deepStrictEqual(plain(A.runStateLabel({ state: "running" })), { text: "Sedang disiapkan", tone: "warn" });
  assert.deepStrictEqual(plain(A.runStateLabel({ state: "ready" })), { text: "Siap", tone: "ok" });
  assert.deepStrictEqual(plain(A.runStateLabel({ state: "failed" })), { text: "Gagal", tone: "bad" });
});

test("runOffer: offered when the request path cut the rows or ran out of time, never for a pivot", () => {
  assert.strictEqual(A.runOffer({ type: "query", truncated: true }, null), "truncated");
  assert.strictEqual(A.runOffer({ type: "query", truncated: false }, null), "");
  assert.strictEqual(A.runOffer({ type: "pivot", truncated: true }, null), "");
  assert.strictEqual(A.runOffer(null, { code: "report_timeout" }), "timeout");
  assert.strictEqual(A.runOffer(null, { body: { error: { code: "report_timeout" } } }), "timeout");
  assert.strictEqual(A.runOffer(null, { code: "report_failed" }), "");
  assert.strictEqual(A.runOffer(null, null), "");
});

test("runPageInfo: the rows shown and whether there is a page before and after", () => {
  assert.deepStrictEqual(plain(A.runPageInfo(0, 200, 1000000)), { text: "Baris 1–200 dari 1.000.000", prev: false, next: true });
  assert.deepStrictEqual(plain(A.runPageInfo(200, 200, 1000000)), { text: "Baris 201–400 dari 1.000.000", prev: true, next: true });
  assert.deepStrictEqual(plain(A.runPageInfo(999800, 200, 1000000)), { text: "Baris 999.801–1.000.000 dari 1.000.000", prev: true, next: false });
  assert.deepStrictEqual(plain(A.runPageInfo(0, 3, 3)), { text: "Baris 1–3 dari 3", prev: false, next: false });
  assert.deepStrictEqual(plain(A.runPageInfo(0, 0, 0)), { text: "Baris 0–0 dari 0", prev: false, next: false });
});

test("runRestart: what Jalankan ulang starts, from the run's resolved input", () => {
  assert.deepStrictEqual(plain(A.runRestart({ source: "report", name: "umur_piutang", params: { params: { per_tanggal: "2026-12-10" } } })),
    { kind: "report", name: "umur_piutang", o: { params: { per_tanggal: "2026-12-10" }, filter: "", q: "" } });
  assert.deepStrictEqual(plain(A.runRestart({ source: "report", name: "penjualan_bulanan", params: { filter: "outlet == 'OUT-01'", q: "maju" } })),
    { kind: "report", name: "penjualan_bulanan", o: { params: {}, filter: "outlet == 'OUT-01'", q: "maju" } });
  assert.deepStrictEqual(plain(A.runRestart({ source: "pivot", name: "crew", params: { rows: ["outlet"], cols: [], values: ["count"], filter: "", q: "", assigned_to: "me" } })),
    { kind: "pivot", model: "crew", o: { rows: ["outlet"], cols: [], values: ["count"], filter: "", q: "", assignedTo: "me" } });
});

test("runHash and runKeptText", () => {
  assert.strictEqual(A.runHash("rrn_ab12"), "#/laporan-latar/rrn_ab12");
  const d = new Date(2026, 11, 17, 9, 5);
  assert.strictEqual(A.runKeptText({ expires_at: d.toISOString() }), "tersimpan sampai 17 Des 09.05");
  assert.strictEqual(A.runKeptText({}), "");
});

test("api: start, read and download a run", async () => {
  const w = {};
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "api.js"), "utf8"),
    { window: w, FormData, Blob, encodeURIComponent, Promise, Object, JSON, Error, Array, RegExp, Math, String, Number }, { filename: "api.js" });
  const calls = [];
  const f = (url, init) => {
    calls.push({ url, method: (init && init.method) || "GET" });
    return Promise.resolve(new Response(JSON.stringify({ id: "rrn_1", state: "queued" }), { status: 202, headers: { "content-type": "application/json" } }));
  };
  const api = w.RangkaAppAPI({ fetch: f });
  await api.reportRun("umur_piutang", { params: { per_tanggal: "2026-12-10", pelanggan: "" } });
  await api.reportRun("umur_piutang", { params: {} }, true);
  await api.pivotRun("crew", { rows: ["outlet"], values: ["count"] });
  await api.reportRuns({ limit: 20 });
  await api.reportRunGet("rrn_1");
  await api.reportRunResult("rrn_1", 200, 200);
  assert.deepStrictEqual(calls.map((c) => c.method + " " + c.url), [
    "POST /api/v1/reports/umur_piutang/runs?p.per_tanggal=2026-12-10",
    "POST /api/v1/reports/umur_piutang/runs?fresh=1",
    "POST /api/v1/pivot/crew/runs?rows=outlet&values=count",
    "GET /api/v1/report-runs?limit=20",
    "GET /api/v1/report-runs/rrn_1",
    "GET /api/v1/report-runs/rrn_1/result?offset=200&limit=200"
  ]);
  // a run is a write: refused while a change set is previewed
  api.setPreview("cs_1");
  await assert.rejects(api.reportRun("umur_piutang", {}), (e) => e.code === "preview_read_only");
  assert.deepStrictEqual(plain(await api.reportRuns()), { data: [] });
});

test("shell: #/laporan-latar/<id> is a known route under Laporan", () => {
  const w = { React: { createElement() {}, useState() {}, useEffect() {}, useRef() {}, useContext() {}, useLayoutEffect() {} }, Rangka: {} };
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "mulai.js"), "utf8"), { window: w }, { filename: "mulai.js" });
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "shell.js"), "utf8"), { window: w }, { filename: "shell.js" });
  const S = w.RangkaApp;
  assert.deepStrictEqual(plain(S.parseRoute("#/laporan-latar/rrn_ab12")), { kind: "reportRun", id: "rrn_ab12" });
});
