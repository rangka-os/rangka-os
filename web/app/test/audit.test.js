"use strict";
const test = require("node:test");
const assert = require("node:assert");

global.window = global;
require("../api.js");
require("../history.js");
require("../form.js");
require("../audit.js");
require("../shell.js");
const A = global.RangkaApp;
const plain = (x) => JSON.parse(JSON.stringify(x));

const META = {
  models: {
    payslip: { label: { id: "Slip gaji" }, sensitive: true, fields: [] },
    lead: { label: { id: "Lead" }, sensitive: false, fields: [] }
  },
  dashboards: { crm_overview: { label: { id: "Ringkasan CRM" } } }
};

test("auditActionText words the kinds of the log (contract 0123 §4.1)", () => {
  assert.strictEqual(A.auditActionText("access.view"), "Membuka data");
  assert.strictEqual(A.auditActionText("access.list"), "Melihat daftar");
  assert.strictEqual(A.auditActionText("access.export"), "Mengekspor");
  assert.strictEqual(A.auditActionText("access.print"), "Mencetak");
  assert.strictEqual(A.auditActionText("record.print"), "Mencetak");
  assert.strictEqual(A.auditActionText("access.report"), "Menjalankan laporan");
  assert.strictEqual(A.auditActionText("audit.exported"), "Mengunduh log audit");
  assert.strictEqual(A.auditActionText("auth.session_ended"), "Keamanan akun (session ended)");
  assert.strictEqual(A.auditActionText("changeset.applied"), "changeset.applied");
});

test("auditQuery sends only the filters given, the action as its kinds", () => {
  assert.deepStrictEqual(plain(A.auditQuery({ actor: "  ", model: "", action: "", from: "", to: "" })), {});
  assert.deepStrictEqual(plain(A.auditQuery({ actor: " manajer@saga.co.id ", model: "payslip", action: "print", from: "2026-12-01", to: "2026-12-10" })),
    { actor: "manajer@saga.co.id", model: "payslip", kind: "access.print,record.print", from: "2026-12-01", to: "2026-12-10" });
  assert.strictEqual(A.auditQuery({ action: "change" }).kind.split(",").length, 6);
  assert.strictEqual(A.auditQuery({ action: "auth" }).kind, "auth.");
  assert.strictEqual(A.auditQuery({ action: "nope" }).kind, undefined);
  // every option but the first asks for something
  assert.ok(A.AUDIT_ACTIONS.slice(1).every((a) => a.kind && a.label));
});

test("auditTarget links what still exists", () => {
  assert.deepStrictEqual(A.auditTarget({ target: "payslip/SLIP-0007", model: "payslip", kind: "access.view" }, META),
    { label: "Slip gaji SLIP-0007", href: "#/r/payslip/SLIP-0007" });
  assert.deepStrictEqual(A.auditTarget({ target: "payslip", model: "payslip", kind: "access.list" }, META), { label: "Slip gaji", href: "#/r/payslip" });
  assert.strictEqual(A.auditTarget({ target: "payslip/SLIP-0007", model: "payslip", kind: "record.deleted" }, META).href, null);
  assert.strictEqual(A.auditTarget({ target: "payslip/SLIP-0007", model: "payslip", kind: "access.view", data: { what: "trash" } }, META).href, null);
  assert.deepStrictEqual(A.auditTarget({ target: "dashboard/crm_overview", model: "" }, META), { label: "Dasbor Ringkasan CRM", href: "#/d/crm_overview" });
  assert.deepStrictEqual(A.auditTarget({ target: "user/budi@x.id", model: "" }, META), { label: "user/budi@x.id", href: null });
  assert.strictEqual(A.auditTarget({ target: "a b/c d", model: "payslip" }, META).href, "#/r/payslip/c%20d");
});

test("auditHow says the channel and the address", () => {
  assert.strictEqual(A.auditHow({ data: { via: "api", actor_kind: "person", ip: "203.0.113.7" } }), "lewat aplikasi · dari 203.0.113.7");
  assert.strictEqual(A.auditHow({ data: { via: "api", actor_kind: "token" } }), "lewat token API");
  assert.strictEqual(A.auditHow({ data: { via: "mcp", actor_kind: "token" } }), "lewat MCP");
  assert.strictEqual(A.auditHow({ data: { via: "api", actor_kind: "assistant" } }), "lewat asisten");
  assert.strictEqual(A.auditHow({ data: { via: "notify_email" } }), "terlampir di e-mail");
  assert.strictEqual(A.auditHow({ data: { via: "api", actor_kind: "person", device: "K1" } }), "lewat aplikasi · di perangkat K1");
  assert.strictEqual(A.auditHow({ data: { via: "device", actor_kind: "device", device: "K1", ip: "10.0.0.5" } }), "salinan ke perangkat K1 · dari 10.0.0.5");
  assert.strictEqual(A.auditHow({}), "");
});

test("auditError", () => {
  assert.strictEqual(A.auditError({ status: 403 }), "Log audit hanya bisa dibuka pemilik usaha.");
  assert.strictEqual(A.auditError({ status: 0 }), "Tidak bisa terhubung ke server. Coba lagi.");
  assert.strictEqual(A.auditError({ status: 500, message: "Akses ke data sensitif tidak bisa dicatat" }), "Akses ke data sensitif tidak bisa dicatat");
});

test("Log audit: the route, the owner's menu entry, the API calls", async () => {
  assert.deepStrictEqual(plain(A.parseRoute("#/pengaturan/audit")), { kind: "audit" });
  assert.strictEqual(A.navId({ kind: "audit" }), "pengaturan/audit");
  const owner = { ...META, user: { roles: ["owner"] } };
  assert.ok(plain(A.sideNav(owner, {})).pinned.some((i) => i.id === "pengaturan/audit" && i.label === "Log audit"));
  assert.ok(!plain(A.sideNav({ ...META, user: { roles: ["sales_manager"] } }, {})).pinned.some((i) => i.id === "pengaturan/audit"));
  assert.ok(A.SENSITIVE_NOTE.startsWith("Data sensitif"));

  const calls = [];
  const api = global.RangkaAppAPI({ fetch: (url) => {
    calls.push(url);
    if (url.indexOf("/export") >= 0) {
      return Promise.resolve(new Response("csv", { status: 200, headers: { "content-type": "text/csv", "content-disposition": 'attachment; filename="log-audit-2026-12-10.csv"' } }));
    }
    return Promise.resolve(new Response('{"data":[],"next":null}', { status: 200, headers: { "content-type": "application/json" } }));
  } });
  await api.audit({ actor: "a@b.id", kind: "access.view", before: "41", limit: 50 });
  const r = await api.auditExport({ model: "payslip", from: "2026-12-01" });
  assert.strictEqual(r.filename, "log-audit-2026-12-10.csv");
  assert.strictEqual(calls[0], "/api/v1/audit?actor=a%40b.id&kind=access.view&before=41&limit=50");
  assert.strictEqual(calls[1], "/api/v1/audit/export?model=payslip&from=2026-12-01&format=csv");
});

test("auditTarget: a report entry links its page (contract 0123 x 0120)", () => {
  const meta = Object.assign({ reports: { umur_piutang: { label: { id: "Umur piutang" }, type: "query" } } }, META);
  assert.deepStrictEqual(A.auditTarget({ target: "report/umur_piutang", model: "" }, meta), { label: "Laporan Umur piutang", href: "#/laporan/umur_piutang" });
  assert.deepStrictEqual(A.auditTarget({ target: "report/gone", model: "" }, meta), { label: "Laporan gone", href: null });
});

test("the Log audit screen's words follow the person's language (contract 0123 x 0125)", () => {
  const fs = require("fs"), path = require("path"), vm = require("vm");
  const w = {};
  const ctx = { window: w, Date, Intl };
  for (const f of ["i18n.js", "i18n/en.js", "form.js", "audit.js"]) vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", f), "utf8"), ctx, { filename: f });
  w.RangkaI18n.set({ language: "en" });
  // the tables are built at load; reload audit.js now that the language is English
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "audit.js"), "utf8"), ctx, { filename: "audit.js" });
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "form.js"), "utf8"), ctx, { filename: "form.js" });
  const RA = w.RangkaApp;
  assert.strictEqual(RA.auditActionText("access.view"), "Opened a record");
  assert.strictEqual(RA.auditActionText("auth.session_ended"), "Account security (session ended)");
  assert.strictEqual(RA.AUDIT_ACTIONS[0].label, "All actions");
  assert.strictEqual(RA.auditHow({ data: { via: "api", actor_kind: "person", ip: "203.0.113.7" } }), "in the app · from 203.0.113.7");
  assert.strictEqual(RA.auditError({ status: 403 }), "Only the business owner can open the audit log.");
  assert.strictEqual(RA.auditTarget({ target: "dashboard/crm_overview", model: "" }, META).label, "Dashboard Ringkasan CRM");
  assert.ok(RA.SENSITIVE_NOTE.startsWith("Sensitive data:"));
});
