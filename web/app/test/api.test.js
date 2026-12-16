const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const SRC = fs.readFileSync(path.join(__dirname, "..", "api.js"), "utf8");
function load() {
  const w = {};
  vm.runInNewContext(SRC, { window: w, FormData, Blob, encodeURIComponent, Promise, Object, JSON, Error, Array, RegExp, Math, String, Number }, { filename: "api.js" });
  return w.RangkaAppAPI;
}
const RA = load();

function json(status, body) {
  return { status, body };
}
/** Stub fetch: `routes` is a function (url, init) → {status, body, blob?} or an array of canned answers. */
function stub(answer) {
  const calls = [];
  const fn = (url, init) => {
    calls.push({ url, init: init || {} });
    const a = typeof answer === "function" ? answer(url, init || {}) : answer.shift();
    if (a instanceof Error) return Promise.reject(a);
    const text = a.body === undefined ? "" : JSON.stringify(a.body);
    return Promise.resolve(new Response(a.status === 204 ? null : text, { status: a.status, headers: { "content-type": "application/json" } }));
  };
  fn.calls = calls;
  return fn;
}
const rejected = (p) => p.then(() => assert.fail("expected rejection"), (e) => e);
const plain = (x) => JSON.parse(JSON.stringify(x));

test("parseRupiah", () => {
  assert.strictEqual(RA.parseRupiah("1.250.000"), 1250000);
  assert.strictEqual(RA.parseRupiah("Rp 1.250.000"), 1250000);
  assert.strictEqual(RA.parseRupiah("1250000"), 1250000);
  assert.strictEqual(RA.parseRupiah(""), 0);
  assert.strictEqual(RA.parseRupiah("12,5"), 13);
});

test("parseRupiah: a comma or dot before 3-digit groups groups thousands, otherwise it is a decimal mark (half-up)", () => {
  assert.strictEqual(RA.parseRupiah("1,250,000"), 1250000);
  assert.strictEqual(RA.parseRupiah("1,500"), 1500);
  assert.strictEqual(RA.parseRupiah("12.5"), 13);
  assert.strictEqual(RA.parseRupiah("12,4"), 12);
  assert.strictEqual(RA.parseRupiah("1.250.000,50"), 1250001);
  assert.strictEqual(RA.parseRupiah("1,250,000.49"), 1250000);
  assert.strictEqual(RA.parseRupiah("Rp 1.250.000"), 1250000);
  assert.strictEqual(RA.parseRupiah("-1.500"), -1500);
  assert.strictEqual(RA.parseRupiah("-12,5"), -13, "half-up away from zero for negatives");
  assert.strictEqual(RA.parseRupiah(1250000.4), 1250000);
  assert.strictEqual(RA.parseRupiah("0,500"), 1, "a leading 0: the separator is a decimal mark (0,5 rounds half-up to 1)");
  assert.strictEqual(RA.parseRupiah("0.400"), 0);
  assert.strictEqual(RA.parseRupiah(",5"), 1);
});

test("money: rupiah for IDR, the ISO code and 2 decimals rounded on the decimal text otherwise", () => {
  assert.strictEqual(RA.money(2500000, "IDR"), "Rp 2.500.000");
  assert.strictEqual(RA.money(-5000), "-Rp 5.000");
  assert.strictEqual(RA.money(10.005, "eur"), "EUR 10,01");
  assert.strictEqual(RA.money("999.995", "USD"), "USD 1.000,00");
  assert.strictEqual(RA.money("1234567.8912", "SGD"), "SGD 1.234.567,89");
  assert.strictEqual(RA.money("-0.004", "USD"), "USD 0,00");
  assert.strictEqual(RA.money(1e-7, "USD"), "USD 0,00");
  assert.strictEqual(RA.money("abc", "USD"), "");
  assert.strictEqual(RA.money(null, "USD"), "");
});

test("rupiah and tanggal", () => {
  assert.strictEqual(RA.rupiah(1250000), "Rp 1.250.000");
  assert.strictEqual(RA.rupiah(-5000), "-Rp 5.000");
  assert.strictEqual(RA.rupiah(0), "Rp 0");
  assert.strictEqual(RA.tanggal("2026-10-27"), "27 Okt 2026");
  assert.strictEqual(RA.tanggal("2026-08-01"), "1 Agu 2026");
});

test("list builds the query string and sends credentials", async () => {
  const f = stub([json(200, { data: [], total: 0 })]);
  const api = RA({ fetch: f });
  const r = await api.list("sales_invoice", { q: "kopi", filter: "docstatus == 1", limit: 10, offset: 20 });
  assert.deepStrictEqual(JSON.parse(JSON.stringify(r)), { data: [], total: 0 });
  assert.strictEqual(f.calls[0].url, "/api/v1/r/sales_invoice?q=kopi&filter=docstatus+%3D%3D+1&limit=10&offset=20");
  assert.strictEqual(f.calls[0].init.credentials, "include");
});

test("422 script_failed maps the script's field errors (contract 0108 §6)", async () => {
  const f = stub([json(422, { error: { code: "script_failed", message: "Nama ditolak.", script: "cek", field: "customer_name", errors: [{ field: "customer_name", code: "script_failed", message: "Nama ditolak." }] } })]);
  const e = await rejected(RA({ fetch: f }).create("customer", {}));
  assert.strictEqual(e.status, 422);
  assert.strictEqual(e.code, "script_failed");
  assert.strictEqual(e.fieldErrors.customer_name, "Nama ditolak.");
});

test("baseUrl is prefixed", async () => {
  const f = stub([json(200, { data: [], total: 0 })]);
  await RA({ baseUrl: "http://k:8080", fetch: f }).list("lead");
  assert.strictEqual(f.calls[0].url, "http://k:8080/api/v1/r/lead");
});

test("422 maps field errors", async () => {
  const f = stub([json(422, { errors: [{ field: "due_date", code: "rule", message: "X" }, { code: "rule", message: "global" }], warnings: ["w"], needs_force: false })]);
  const e = await rejected(RA({ fetch: f }).create("sales_invoice", {}));
  assert.strictEqual(e.name, "ApiError");
  assert.strictEqual(e.status, 422);
  assert.strictEqual(e.fieldErrors.due_date, "X");
  assert.strictEqual(e.warnings.length, 1);
  assert.strictEqual(e.needsForce, false);
});

test("409 with needs_force", async () => {
  const f = stub([json(409, { errors: [{ code: "stock", message: "stok kurang" }], warnings: [], needs_force: true })]);
  const e = await rejected(RA({ fetch: f }).submit("sales_invoice", "INV-1"));
  assert.strictEqual(e.status, 409);
  assert.strictEqual(e.needsForce, true);
});

test("plain error body and network error", async () => {
  const e = await rejected(RA({ fetch: stub([json(403, { error: { code: "permission_denied", message: "tidak boleh" } })]) }).get("lead", "L1"));
  assert.strictEqual(e.status, 403);
  assert.strictEqual(e.code, "permission_denied");
  assert.strictEqual(e.message, "tidak boleh");
  const n = await rejected(RA({ fetch: stub([new TypeError("failed")]) }).get("lead", "L1"));
  assert.strictEqual(n.status, 0);
  assert.strictEqual(n.code, "network");
});

test("submit 200 and 202", async () => {
  const f = stub([json(200, { name: "INV-1", docstatus: 1 }), json(202, { approval: { id: "A1" }, record: { name: "INV-2" } })]);
  const api = RA({ fetch: f });
  const a = await api.submit("sales_invoice", "INV-1", { force: true });
  assert.strictEqual(a.record.name, "INV-1");
  assert.strictEqual(a.approval, null);
  assert.strictEqual(f.calls[0].init.method, "POST");
  assert.strictEqual(f.calls[0].url, "/api/v1/r/sales_invoice/INV-1/submit");
  assert.deepStrictEqual(JSON.parse(f.calls[0].init.body), { force: true });
  const b = await api.submit("sales_invoice", "INV-2");
  assert.strictEqual(b.approval.id, "A1");
  assert.strictEqual(b.record.name, "INV-2");
});

test("action queued vs result, amend", async () => {
  const f = stub([json(202, { job_id: "J1", status: "queued" }), json(200, { ok: 1 }), json(201, { name: "INV-1-1" })]);
  const api = RA({ fetch: f });
  const q = await api.action("deal", "D1", "mark_won", { a: 1 });
  assert.strictEqual(q.queued, true);
  assert.strictEqual(q.jobId, "J1");
  assert.strictEqual(f.calls[0].url, "/api/v1/r/deal/D1/actions/mark_won");
  assert.strictEqual(JSON.parse(f.calls[0].init.body).a, 1);
  assert.strictEqual((await api.action("deal", "D1", "x")).ok, 1);
  assert.strictEqual((await api.amend("sales_invoice", "INV-1")).name, "INV-1-1");
});

test("cancel 200 and held 202; a held action is not a queued job", async () => {
  const held = (verb, rec) => json(202, { approval: { id: "A9", verb }, approvals: [{ id: "A9", verb }], record: rec });
  const f = stub([
    json(200, { name: "INV-1", docstatus: 2 }),
    held("cancel", { name: "INV-1", docstatus: 1 }),
    held("convert", { name: "LEAD-1" }),
    json(202, { job_id: 7, status: "queued" })
  ]);
  const api = RA({ fetch: f });
  const a = await api.cancel("sales_invoice", "INV-1");
  assert.strictEqual(a.record.docstatus, 2);
  assert.strictEqual(a.approval, null);
  const b = await api.cancel("sales_invoice", "INV-1");
  assert.strictEqual(b.record.name, "INV-1", "the held record keeps its name");
  assert.strictEqual(b.approval.id, "A9");
  const c = await api.action("lead", "LEAD-1", "convert");
  assert.ok(!c.queued, "an approval-held action is not queued");
  assert.strictEqual(c.approval.verb, "convert");
  assert.strictEqual(c.record.name, "LEAD-1");
  const d = await api.action("deal", "D1", "mark_won");
  assert.strictEqual(d.queued, true);
  assert.strictEqual(d.jobId, 7);
});

// Contract 0139 §5: a flow action answers {record, flow, message}; 202 with waiting_call while a call it waits on has not
// answered: the record and the run come back as they are, not as a queued job.
test("flow action: answered 200, still waiting 202", async () => {
  const f = stub([
    json(200, { record: { name: "KRM-1", rates: [{ courier_company: "jne" }] }, flow: { flow: "shipment_rates" }, message: "Ada 1 pilihan kurir" }),
    json(202, { record: { name: "KRM-1", rates: [] }, flow: { flow: "shipment_rates", waiting_call: 9 }, waiting_call: 9 })
  ]);
  const api = RA({ fetch: f });
  const a = await api.action("shipment", "KRM-1", "cek_ongkir");
  assert.strictEqual(a.message, "Ada 1 pilihan kurir");
  assert.strictEqual(a.record.rates.length, 1);
  const b = await api.action("shipment", "KRM-1", "cek_ongkir");
  assert.ok(!b.queued, "a waiting flow action is not a queued job");
  assert.strictEqual(b.waiting_call, 9);
  assert.strictEqual(b.record.name, "KRM-1");
});

// Contract 0124 §2: POST …/rename {name, merge}; 200 the record under its new name, 202 a merge held for the owner.
test("rename 200 and held merge 202", async () => {
  const f = stub([json(200, { name: "PT-SINAR" }), json(202, { approval: { id: "A3", verb: "merge" }, record: { name: "C-2" } })]);
  const api = RA({ fetch: f });
  const a = await api.rename("customer", "C-1", "PT-SINAR");
  assert.strictEqual(f.calls[0].url, "/api/v1/r/customer/C-1/rename");
  assert.strictEqual(f.calls[0].init.method, "POST");
  assert.deepStrictEqual(JSON.parse(f.calls[0].init.body), { name: "PT-SINAR", merge: false });
  assert.strictEqual(a.record.name, "PT-SINAR");
  assert.strictEqual(a.approval, null);
  const b = await api.rename("customer", "C-2", "PT-SINAR", true);
  assert.deepStrictEqual(JSON.parse(f.calls[1].init.body), { name: "PT-SINAR", merge: true });
  assert.strictEqual(b.approval.verb, "merge");
  assert.strictEqual(b.record.name, "C-2");
});

test("me normalises and defaults orgs", async () => {
  const f = stub([json(200, { user: { email: "a@b.id", full_name: "Ani", roles: ["sales_rep"] }, org: "kopi" }), json(200, { user: { email: "c@d.id", org: "o1" } })]);
  const api = RA({ fetch: f });
  const m = await api.me();
  assert.strictEqual(m.name, "Ani");
  assert.strictEqual(m.org, "kopi");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(m.orgs)), [{ id: "kopi", name: "kopi", roles: ["sales_rep"] }]);
  const m2 = await api.me();
  assert.strictEqual(m2.name, "c@d.id");
  assert.strictEqual(m2.org, "o1");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(m2.roles)), []);
});

test("login, logout, switchOrg", async () => {
  const f = stub([json(200, { user: { email: "a@b.id" } }), json(204), json(200, {})]);
  const api = RA({ fetch: f });
  await api.login("a@b.id", "pw");
  assert.strictEqual(f.calls[0].url, "/auth/login");
  assert.deepStrictEqual(JSON.parse(f.calls[0].init.body), { email: "a@b.id", password: "pw" });
  await api.logout();
  assert.strictEqual(f.calls[1].url, "/auth/logout");
  await api.switchOrg("o2");
  assert.strictEqual(f.calls[2].url, "/auth/org");
  assert.deepStrictEqual(JSON.parse(f.calls[2].init.body), { org: "o2" });
});

test("meta defaults prints and imports", async () => {
  const api = RA({ fetch: stub([json(200, { apps: [] })]) });
  const m = await api.meta();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(m.prints)), {});
  assert.deepStrictEqual(JSON.parse(JSON.stringify(m.imports)), {});
});

test("features: approvals probe", async () => {
  const meta = { prints: {}, imports: {} }, me = { orgs: [{ id: "a" }] };
  const missing = json(404, { error: { code: "not_found", message: "no such endpoint /api/v1/approvals" } });
  const f1 = stub([missing]);
  const a = await RA({ fetch: f1 }).features(meta, me);
  assert.strictEqual(a.approvals, false);
  assert.strictEqual(f1.calls[0].url, "/api/v1/approvals?state=pending&limit=1");
  const b = await RA({ fetch: stub([json(200, { data: [], total: 0 })]) }).features(meta, me);
  assert.strictEqual(b.approvals, true);
  const c = await RA({ fetch: stub([json(403, { error: { code: "permission_denied", message: "x" } })]) }).features(meta, me);
  assert.strictEqual(c.approvals, true);
});

test("features: orgs, print, imports from meta/me", async () => {
  const f = stub([json(200, { data: [], total: 0 })]);
  const r = await RA({ fetch: f }).features({ prints: { inv: {} }, imports: { i: {} } }, { orgs: [{ id: "a" }, { id: "b" }] });
  assert.strictEqual(r.orgs, true);
  assert.strictEqual(r.print, true);
  assert.strictEqual(r.imports, true);
  assert.strictEqual(r.attachments, true);
  const r2 = await RA({ fetch: stub([json(200, {})]) }).features({ prints: {}, imports: {} }, { orgs: [{ id: "a" }] });
  assert.strictEqual(r2.orgs, false);
  assert.strictEqual(r2.print, false);
  assert.strictEqual(r2.imports, false);
});

test("features: attachments off only on the missing-route 404", async () => {
  const meta = { prints: {}, imports: {} }, me = { orgs: [] };
  const f = stub((url) => {
    if (url.indexOf("/approvals") >= 0) return json(200, {});
    if (url.indexOf("/r/gone/") >= 0) return json(404, { error: { code: "not_found", message: "no such record" } });
    return json(404, { error: { code: "not_found", message: "no such endpoint /api/v1/r/x/y/attachments" } });
  });
  const api = RA({ fetch: f });
  await rejected(api.attachments("gone", "G1"));
  assert.strictEqual((await api.features(meta, me)).attachments, true);
  await rejected(api.attachments("x", "y"));
  assert.strictEqual((await api.features(meta, me)).attachments, false);
});

test("features: processes on only when GET /api/v1/processes answers 200 with data", async () => {
  const meta = { prints: {}, imports: {} }, me = { orgs: [] };
  const run = async (answer) => {
    const f = stub((url) => (url.indexOf("/api/v1/processes") === 0 ? answer : json(200, {})));
    const r = await RA({ fetch: f }).features(meta, me);
    return [r.processes, f.calls.filter((c) => c.url === "/api/v1/processes").length];
  };
  assert.deepStrictEqual(await run(json(200, { data: [{ name: "lead_to_cash", stages: 4 }] })), [true, 1]);
  assert.deepStrictEqual(await run(json(200, { data: [] })), [false, 1], "empty list: off");
  assert.deepStrictEqual(await run(json(404, { error: { code: "not_found", message: "no such endpoint /api/v1/processes" } })), [false, 1]);
  assert.deepStrictEqual(await run(json(403, { error: { code: "permission_denied", message: "x" } })), [false, 1]);
  assert.deepStrictEqual(await run(json(500, { error: { code: "internal", message: "x" } })), [false, 1]);
});

test("isMissingRoute", () => {
  assert.strictEqual(RA.isMissingRoute({ status: 404, code: "not_found", message: "no such endpoint /api/v1/x" }), true);
  assert.strictEqual(RA.isMissingRoute({ status: 404, code: "not_found", message: "no such record" }), false);
  assert.strictEqual(RA.isMissingRoute({ status: 500, code: "not_found", message: "no such endpoint" }), false);
});

test("upload and importUpload send multipart", async () => {
  const f = stub([json(201, { id: "F1" }), json(200, { id: "I1", rows: 1, preview: [], errors: [], duplicate: false })]);
  const api = RA({ fetch: f });
  const file = new Blob(["hi"], { type: "text/plain" });
  await api.upload("sales_invoice", "INV-1", file);
  assert.strictEqual(f.calls[0].url, "/api/v1/r/sales_invoice/INV-1/attachments");
  assert.ok(f.calls[0].init.body instanceof FormData);
  assert.ok(f.calls[0].init.body.get("file"));
  assert.strictEqual(f.calls[0].init.headers && f.calls[0].init.headers["Content-Type"], undefined);
  await api.importUpload("customers", file, { outlet: "OUT-1" });
  assert.strictEqual(f.calls[1].url, "/api/v1/imports/customers");
  assert.ok(f.calls[1].init.body.get("file"));
  assert.strictEqual(f.calls[1].init.body.get("outlet"), "OUT-1");
});

test("printUrl", () => {
  const api = RA({ fetch: stub([]) });
  assert.strictEqual(api.printUrl("sales_invoice", "INV-2026-00001", { as: "html" }), "/api/v1/r/sales_invoice/INV-2026-00001/print?as=html");
  assert.strictEqual(api.printUrl("sales_invoice", "INV-1", { format: "a5", as: "pdf" }), "/api/v1/r/sales_invoice/INV-1/print?format=a5&as=pdf");
});

test("printPdf 501 maps to pdf_unavailable; success gives a Blob", async () => {
  const e = await rejected(RA({ fetch: stub([json(501, { error: { code: "pdf_unavailable", message: "no renderer" } })]) }).printPdf("m", "n"));
  assert.strictEqual(e.code, "pdf_unavailable");
  const f = stub(() => ({ status: 200, body: { x: 1 } }));
  const b = await RA({ fetch: f }).printPdf("m", "n", "a4");
  assert.ok(typeof b.size === "number");
  assert.match(f.calls[0].url, /print\?format=a4&as=pdf$/);
});

test("printCheck sends HEAD for the HTML print and maps 403/404", async () => {
  const f = stub([json(200), json(403), json(404)]);
  const api = RA({ fetch: f });
  assert.strictEqual(await api.printCheck("sales_invoice", "INV/1", "ringkas"), true);
  assert.strictEqual(f.calls[0].init.method, "HEAD");
  assert.strictEqual(f.calls[0].url, "/api/v1/r/sales_invoice/INV%2F1/print?format=ringkas&as=html");
  const e403 = await rejected(api.printCheck("sales_invoice", "INV-1"));
  assert.deepStrictEqual([e403.status, e403.code], [403, "permission_denied"]);
  assert.match(f.calls[1].url, /\/print\?as=html$/);
  const e404 = await rejected(api.printCheck("sales_invoice", "INV-1"));
  assert.deepStrictEqual([e404.status, e404.code], [404, "not_found"]);
});

test("approvals, approve, reject, dashboard, attachments urls", async () => {
  const f = stub(() => ({ status: 200, body: { data: [], total: 0 } }));
  const api = RA({ fetch: f });
  await api.approvals({ state: "pending", model: "sales_invoice", name: "INV-1" });
  assert.strictEqual(f.calls[0].url, "/api/v1/approvals?state=pending&model=sales_invoice&name=INV-1");
  await api.approve("A1");
  assert.strictEqual(f.calls[1].url, "/api/v1/approvals/A1/approve");
  await api.reject("A1", "salah");
  assert.deepStrictEqual(JSON.parse(f.calls[2].init.body), { reason: "salah" });
  await api.dashboard("crm_overview", 30);
  assert.strictEqual(f.calls[3].url, "/api/v1/dashboards/crm_overview?period=30");
  assert.strictEqual(api.attachmentUrl("F1"), "/api/v1/attachments/F1");
  await api.removeAttachment("F1");
  assert.strictEqual(f.calls[4].init.method, "DELETE");
  assert.strictEqual(f.calls[4].url, "/api/v1/attachments/F1");
  await api.importCommit("customers", "I1");
  assert.strictEqual(f.calls[5].url, "/api/v1/imports/customers/I1/commit");
  await api.importGet("customers", "I1");
  assert.strictEqual(f.calls[6].url, "/api/v1/imports/customers/I1");
  await api.importList("customers");
  assert.strictEqual(f.calls[7].url, "/api/v1/imports/customers");
  assert.strictEqual(f.calls[7].init.method, "GET");
  await api.dashboard("sales_overview", 30, { from: "2026-10-01", to: "2026-10-28", outlet: "OUT-02" }); // contract 0122
  assert.strictEqual(f.calls[f.calls.length - 1].url, "/api/v1/dashboards/sales_overview?period=30&from=2026-10-01&to=2026-10-28&outlet=OUT-02");
});

test("update uses PATCH and remove uses DELETE", async () => {
  const f = stub(() => ({ status: 200, body: {} }));
  const api = RA({ fetch: f });
  await api.update("lead", "L 1", { a: 1 });
  assert.strictEqual(f.calls[0].init.method, "PATCH");
  assert.strictEqual(f.calls[0].url, "/api/v1/r/lead/L%201");
  await api.remove("lead", "L1");
  assert.strictEqual(f.calls[1].init.method, "DELETE");
});

test("me accepts the S5 shape: org as an object, orgs with code and roles", async () => {
  const body = {
    user: { email: "ceo@saga.co.id", full_name: "Dede", org: "kopi-senja", roles: ["owner"] },
    org: { id: "kopi-senja", name: "Kopi Senja", code: "KS", roles: ["owner"] },
    orgs: [{ id: "kopi-senja", name: "Kopi Senja", code: "KS", roles: ["owner"] }, { id: "contoh-kedua", name: "Contoh Kedua", code: "CK", roles: ["sales_rep"] }],
  };
  const f = stub([json(200, body), json(200, Object.assign({}, body, { org: null, user: { email: "x@y.id", roles: [] } }))]);
  const api = RA({ fetch: f });
  const m = await api.me();
  assert.strictEqual(m.org, "kopi-senja");
  assert.strictEqual(m.orgName, "Kopi Senja");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(m.roles)), ["owner"]);
  assert.deepStrictEqual(m.orgs.map((o) => o.id), ["kopi-senja", "contoh-kedua"]);
  assert.strictEqual(m.orgs[1].code, "CK");
  // org null (not a member of the cookie's org): no current org, roles from the user
  const m2 = await api.me();
  assert.strictEqual(m2.org, undefined);
  assert.strictEqual(m2.orgName, undefined);
});

test("me with org as a string keeps orgName from the matching orgs item", async () => {
  const f = stub([json(200, { user: { email: "a@b.id", roles: ["owner"] }, org: "o2", orgs: [{ id: "o1", name: "Satu" }, { id: "o2", name: "Dua" }] })]);
  const m = await RA({ fetch: f }).me();
  assert.strictEqual(m.org, "o2");
  assert.strictEqual(m.orgName, "Dua");
});

test("switchOrg answers the normalised /auth/me body", async () => {
  const f = stub([json(200, { user: { email: "a@b.id", roles: ["sales_rep"] }, org: { id: "o2", name: "Dua", code: "D", roles: ["sales_rep"] }, orgs: [{ id: "o1", name: "Satu" }, { id: "o2", name: "Dua" }] })]);
  const m = await RA({ fetch: f }).switchOrg("o2");
  assert.strictEqual(m.org, "o2");
  assert.strictEqual(m.orgName, "Dua");
  assert.strictEqual(m.email, "a@b.id");
});

test("printFormats: per-model prints, default first; legacy top-level prints", () => {
  const meta = { models: { sales_invoice: { prints: [{ name: "a5", label: { id: "Struk A5" }, paper: "a5" }, { name: "a4", label: { id: "Faktur A4" }, paper: "a4", default: true }] }, customer: {} } };
  const pf = (m, x) => JSON.parse(JSON.stringify(RA.printFormats(m, x)));
  const f = pf(meta, "sales_invoice");
  assert.deepStrictEqual(f.map((x) => x.name), ["a4", "a5"]);
  assert.deepStrictEqual(pf(meta, "customer"), []);
  assert.deepStrictEqual(pf(meta, "nothing"), []);
  const legacy = { prints: { inv: { name: "inv", model: "sales_invoice", label: "Faktur", paper: "a4" }, other: { name: "other", model: "customer" } } };
  assert.deepStrictEqual(pf(legacy, "sales_invoice").map((x) => x.name), ["inv"]);
  assert.deepStrictEqual(pf({}, "x"), []);
});

test("features.print is on when any model has a print format", async () => {
  const f = () => stub([json(200, { data: [], total: 0 })]);
  const me = { orgs: [{ id: "a" }] };
  assert.strictEqual((await RA({ fetch: f() }).features({ models: { m: { prints: [{ name: "a4", default: true }] } }, imports: {} }, me)).print, true);
  assert.strictEqual((await RA({ fetch: f() }).features({ models: { m: { prints: [] } }, prints: {}, imports: {} }, me)).print, false);
  assert.strictEqual((await RA({ fetch: f() }).features({ models: {}, prints: { x: { name: "x", model: "m" } }, imports: {} }, me)).print, true);
});

test("attachments are off on 501 files_disabled too", async () => {
  const f = stub((url) => url.indexOf("/approvals") >= 0 ? json(200, {}) : json(501, { error: { code: "files_disabled", message: "Lampiran tidak aktif" } }));
  const api = RA({ fetch: f });
  const e = await rejected(api.attachments("sales_invoice", "INV-1"));
  assert.strictEqual(RA.isFilesOff(e), true);
  assert.strictEqual((await api.features({ prints: {}, imports: {} }, { orgs: [] })).attachments, false);
  assert.strictEqual(RA.isFilesOff({ status: 404, code: "not_found", message: "lampiran tidak ditemukan" }), false);
  assert.strictEqual(RA.isFilesOff({ status: 404, code: "not_found", message: "no such endpoint /x" }), true);
});

test("formatSize: Indonesian decimals", () => {
  assert.strictEqual(RA.formatSize(512 * 1024), "512 KB");
  assert.strictEqual(RA.formatSize(1.2 * 1024 * 1024), "1,2 MB");
  assert.strictEqual(RA.formatSize(1024 * 1024), "1 MB");
  assert.strictEqual(RA.formatSize(900), "900 B");
  assert.strictEqual(RA.formatSize(0), "0 B");
  assert.strictEqual(RA.formatSize(20 * 1024 * 1024), "20 MB");
});

/* ----- S11: change sets and preview */
function csAnswer(risk, opts) {
  opts = opts || {};
  return (url, init) => {
    const verb = url.split("/").pop();
    if (url === "/api/v1/changesets" && init.method === "POST") return json(201, { id: "cs1", status: "proposed", risk });
    if (verb === "validate") return json(200, { id: "cs1", status: opts.invalid ? "invalid" : "validated", risk });
    if (verb === "preview") return opts.previewInvalid ? json(409, { error: { code: "invalid", message: "tidak valid" }, changeset: { id: "cs1", status: "invalid", risk } }) : json(200, { id: "cs1", status: "previewed", risk, preview: { reversible: true } });
    if (verb === "approve") return json(200, { id: "cs1", status: "approved", risk });
    if (verb === "apply") return json(200, { id: "cs1", status: "applied", risk });
    return json(404, { error: { code: "not_found", message: "x" } });
  };
}
const steps = (f) => f.calls.map((c) => c.init.method + " " + c.url.replace("/api/v1/changesets", "").replace(/^\/cs1/, "") || "/");

test("runChange: low risk with an approver goes propose, validate, preview, approve, apply", async () => {
  const f = stub(csAnswer("low"));
  const r = await RA({ fetch: f }).runChange({ title: "t", reason: "r", ops: [] }, { canApprove: true });
  assert.strictEqual(r.applied, true);
  assert.strictEqual(r.cs.status, "applied");
  assert.deepStrictEqual(steps(f), ["POST ", "POST /validate", "POST /preview", "POST /approve", "POST /apply"]);
});

test("runChange: low risk without approve rights, and medium or high, stop after preview", async () => {
  for (const [risk, caps] of [["low", { canApprove: false }], ["medium", { canApprove: true }], ["high", { canApprove: true, canApproveHigh: true }]]) {
    const f = stub(csAnswer(risk));
    const r = await RA({ fetch: f }).runChange({ title: "t", ops: [] }, caps);
    assert.strictEqual(r.applied, false, risk);
    assert.strictEqual(r.cs.status, "previewed");
    assert.strictEqual(f.calls.length, 3);
  }
});

test("runChange: an invalid validate stops before preview; an invalid preview (409) resolves with the change set", async () => {
  const f = stub(csAnswer("low", { invalid: true }));
  const r = await RA({ fetch: f }).runChange({ title: "t", ops: [] }, { canApprove: true });
  assert.strictEqual(r.cs.status, "invalid");
  assert.strictEqual(r.applied, false);
  assert.strictEqual(f.calls.length, 2);
  const g = stub(csAnswer("low", { previewInvalid: true }));
  const r2 = await RA({ fetch: g }).runChange({ title: "t", ops: [] }, { canApprove: true });
  assert.strictEqual(r2.cs.status, "invalid");
  assert.strictEqual(r2.applied, false);
  assert.strictEqual(g.calls.length, 3);
});

test("runChange rejects with the ApiError of a failing step", async () => {
  const f = stub(() => json(403, { error: { code: "permission_denied", message: "tidak boleh" } }));
  const e = await rejected(RA({ fetch: f }).runChange({ title: "t", ops: [] }, { canApprove: true }));
  assert.strictEqual(e.status, 403);
  assert.strictEqual(e.code, "permission_denied");
});

test("changesets, changeset, propose, csVerb and file", async () => {
  const f = stub((url, init) => {
    if (url.indexOf("/files/") >= 0) return url.indexOf("missing") >= 0 ? json(404, { error: { code: "not_found", message: "x" } }) : json(200, { path: "custom/lead.rk", text: "a: 1", parsed: { a: 1 } });
    return json(200, { ok: true });
  });
  const api = RA({ fetch: f });
  await api.changesets({ status: "previewed" });
  await api.changeset("cs 1");
  await api.csVerb("cs1", "reject", "salah");
  assert.strictEqual(f.calls[0].url, "/api/v1/changesets?status=previewed");
  assert.strictEqual(f.calls[1].url, "/api/v1/changesets/cs%201");
  assert.strictEqual(f.calls[2].url, "/api/v1/changesets/cs1/reject");
  assert.deepStrictEqual(JSON.parse(f.calls[2].init.body), { note: "salah" });
  assert.strictEqual((await api.file("custom/lead.rk")).parsed.a, 1);
  assert.strictEqual(f.calls[3].url, "/api/v1/files/custom/lead.rk");
  assert.strictEqual(await api.file("custom/missing.rk"), null);
});

test("meta fills changesets capabilities when absent", async () => {
  const api = RA({ fetch: stub([json(200, { models: {} }), json(200, { models: {}, changesets: { propose: true, approve: true, approve_high: false } })]) });
  assert.deepStrictEqual(JSON.parse(JSON.stringify((await api.meta()).changesets)), { propose: false, approve: false, approve_high: false });
  assert.strictEqual((await api.meta()).changesets.propose, true);
});

test("preview mode prefixes the four reads and refuses every write without a request", async () => {
  const f = stub(() => json(200, { data: [], total: 0 }));
  const api = RA({ fetch: f });
  assert.strictEqual(api.previewId(), null);
  api.setPreview("cs1");
  assert.strictEqual(api.previewId(), "cs1");
  await api.meta(); await api.list("lead", { q: "a" }); await api.get("lead", "L 1"); await api.dashboard("sales", 30);
  assert.deepStrictEqual(f.calls.map((c) => c.url), [
    "/api/v1/preview/cs1/meta", "/api/v1/preview/cs1/r/lead?q=a", "/api/v1/preview/cs1/r/lead/L%201", "/api/v1/preview/cs1/dashboards/sales?period=30"]);
  const n = f.calls.length;
  const writes = [
    () => api.create("lead", {}), () => api.update("lead", "a", {}), () => api.remove("lead", "a"), () => api.submit("lead", "a"),
    () => api.cancel("lead", "a"), () => api.amend("lead", "a"), () => api.action("lead", "a", "x"), () => api.upload("lead", "a", new Blob(["x"])),
    () => api.removeAttachment("1"), () => api.importUpload("i", new Blob(["x"])), () => api.importCommit("i", "1"), () => api.approve("1"),
    () => api.reject("1", "x"), () => api.propose({ title: "t", ops: [] }), () => api.csVerb("cs1", "apply"), () => api.runChange({ title: "t", ops: [] }, {})];
  for (const w of writes) {
    const e = await rejected(w());
    assert.strictEqual(e.status, 405);
    assert.strictEqual(e.code, "preview_read_only");
    assert.strictEqual(e.message, "Pratinjau hanya untuk dilihat");
  }
  assert.strictEqual(f.calls.length, n, "no request was made");
  api.setPreview(null);
  await api.get("lead", "a");
  assert.strictEqual(f.calls[n].url, "/api/v1/r/lead/a");
});

test("aggregate builds the query string", async () => {
  const body = { count: 3, values: { count: 3, "sum:grand_total": 900 }, groups: [] };
  const f = stub([json(200, body)]);
  const api = RA({ fetch: f });
  const r = await api.aggregate("sales_invoice", { q: "kopi", group: "status", fns: ["count", "sum:grand_total"] });
  assert.strictEqual(f.calls[0].url, "/api/v1/aggregate/sales_invoice?q=kopi&group=status&fn=count%2Csum%3Agrand_total");
  assert.strictEqual(f.calls[0].init.method, "GET");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(r)), body);
});

test("aggregate sends the filter and defaults fn to count", async () => {
  const f = stub(() => json(200, { count: 0, values: { count: 0 }, groups: [] }));
  const api = RA({ fetch: f });
  await api.aggregate("lead", { filter: "city == null" });
  assert.strictEqual(f.calls[0].url, "/api/v1/aggregate/lead?filter=city+%3D%3D+null&fn=count");
});

test("aggregate rolls up a tree and lists filter a subtree (contract 0112 §4)", async () => {
  const f = stub(() => json(200, { count: 0, values: { count: 0 }, groups: [], data: [], total: 0 }));
  const api = RA({ fetch: f });
  await api.aggregate("barang", { group: "kategori", rollup: true, fns: ["count", "sum:nilai_stok"] });
  assert.strictEqual(f.calls[0].url, "/api/v1/aggregate/barang?group=kategori&fn=count%2Csum%3Anilai_stok&rollup=1");
  await api.list("kategori", { descendantsOf: "K1" });
  assert.strictEqual(f.calls[1].url, "/api/v1/r/kategori?descendants_of=K1");
  await api.list("kategori", { ancestorsOf: "K3", limit: 10 });
  assert.strictEqual(f.calls[2].url, "/api/v1/r/kategori?limit=10&ancestors_of=K3");
});

test("single reads and putSingle saves a settings record (contract 0112 §5)", async () => {
  const f = stub([json(200, { name: "pengaturan_toko", _unsaved: true }), json(201, { name: "pengaturan_toko", batas: 5 })]);
  const api = RA({ fetch: f });
  const r = await api.single("pengaturan_toko");
  assert.strictEqual(f.calls[0].url, "/api/v1/r/pengaturan_toko");
  assert.strictEqual(f.calls[0].init.method, "GET");
  assert.strictEqual(r._unsaved, true);
  const s = await api.putSingle("pengaturan_toko", { batas: 5 });
  assert.strictEqual(f.calls[1].url, "/api/v1/r/pengaturan_toko");
  assert.strictEqual(f.calls[1].init.method, "PUT");
  assert.strictEqual(JSON.parse(f.calls[1].init.body).batas, 5);
  assert.strictEqual(s.batas, 5);
});

test("aggregate resolves null in preview", async () => {
  const f = stub(() => json(200, { count: 1, values: {}, groups: [] }));
  const api = RA({ fetch: f });
  api.setPreview("cs1");
  assert.strictEqual(await api.aggregate("sales_invoice", { fns: ["count"] }), null);
  assert.strictEqual(f.calls.length, 0, "no request in preview (contract 0018 §5: no preview variant)");
  api.setPreview(null);
  await api.aggregate("sales_invoice", { fns: ["count"] });
  assert.strictEqual(f.calls[0].url, "/api/v1/aggregate/sales_invoice?fn=count");
});

test("create, submit and action send Idempotency-Key and _occurred_at when asked (contract 0030 §6, §7)", async () => {
  const f = stub([json(201, { name: "DRAFT-1" }), json(200, { name: "JAM-1" }), json(200, { ok: true }), json(201, { name: "DRAFT-2" })]);
  const api = RA({ fetch: f });
  await api.create("jam", { hours: 8 }, { key: "k1", occurredAt: "2026-11-08T01:00:00Z" });
  await api.submit("jam", "DRAFT-1", { key: "k2" });
  await api.action("jam", "JAM-1", "approve", { note: "x" }, { key: "k3" });
  await api.create("jam", { hours: 1 });
  assert.strictEqual(f.calls[0].init.headers["Idempotency-Key"], "k1");
  assert.deepStrictEqual(JSON.parse(f.calls[0].init.body), { hours: 8, _occurred_at: "2026-11-08T01:00:00Z" });
  assert.strictEqual(f.calls[1].init.headers["Idempotency-Key"], "k2");
  assert.deepStrictEqual(JSON.parse(f.calls[1].init.body), {});
  assert.strictEqual(f.calls[2].init.headers["Idempotency-Key"], "k3");
  assert.deepStrictEqual(JSON.parse(f.calls[2].init.body), { note: "x" });
  assert.strictEqual(f.calls[3].init.headers["Idempotency-Key"], undefined, "no key unless asked");
  assert.deepStrictEqual(JSON.parse(f.calls[3].init.body), { hours: 1 });
});

test("read-through cache: a kept GET is stored, served from the device copy without a connection, never for writes", async () => {
  const store = {};
  const rc = {
    cacheable: (p) => p === "/api/v1/meta" || p.startsWith("/api/v1/r/"),
    put: (p, b) => { store[p] = { body: b, at: "2026-11-08T07:05:00.000Z" }; return Promise.resolve(); },
    get: (p) => Promise.resolve(store[p] || null),
  };
  let online = true;
  const stale = [], fresh = [];
  const f = stub((url) => online ? json(200, url.endsWith("/meta") ? { apps: ["crm"] } : { name: "L-1" }) : new TypeError("Failed to fetch"));
  const api = RA({ fetch: f, readCache: rc, onStale: (at, p) => stale.push([at, p]), onFresh: (p) => fresh.push(p) });

  await api.meta();
  await api.get("lead", "L-1");
  assert.deepStrictEqual(Object.keys(store).sort(), ["/api/v1/meta", "/api/v1/r/lead/L-1"]);
  assert.deepStrictEqual(fresh, ["/api/v1/meta", "/api/v1/r/lead/L-1"]);

  online = false;
  const m = await api.meta();
  assert.deepStrictEqual(m.apps, ["crm"], "meta from the device copy, defaults still applied");
  assert.deepStrictEqual(stale[0], ["2026-11-08T07:05:00.000Z", "/api/v1/meta"]);
  assert.strictEqual((await api.get("lead", "L-1")).name, "L-1");

  const miss = await rejected(api.get("lead", "L-2"));
  assert.strictEqual(miss.status, 0);
  assert.match(miss.message, /belum pernah dibuka di perangkat ini/);

  const w = await rejected(api.update("lead", "L-1", { title: "x" }));
  assert.strictEqual(w.status, 0, "writes are never answered from the copy");
  assert.match(w.message, /Tidak bisa terhubung/);

  // a refusal from the server is not hidden behind the copy
  online = true;
  const f2 = stub(() => json(403, { error: { code: "forbidden", message: "Tidak boleh" } }));
  const api2 = RA({ fetch: f2, readCache: rc });
  assert.strictEqual((await rejected(api2.meta())).status, 403);
});

test("providers: saml buttons keep only this kernel's /auth/saml/<org>/login (contract 0096 §7)", async () => {
  const body = { password: true, upstream: [], saml: [
    { org: "kopi-senja", label: "SSO Kopi Senja", href: "/auth/saml/kopi-senja/login" },
    { org: "evil", label: "Evil", href: "https://evil.example/auth/saml/x/login" },
    { org: "sneaky", label: "Sneaky", href: "//evil.example/auth/saml/x/login" },
    { org: "", href: "/auth/saml/x/login" }] };
  const p = await RA({ fetch: stub([json(200, body)]) }).providers();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(p.saml)), [{ org: "kopi-senja", label: "SSO Kopi Senja", href: "/auth/saml/kopi-senja/login" }]);
  assert.strictEqual((await RA({ fetch: stub([json(200, { password: true, upstream: [] })]) }).providers()).saml.length, 0);
  assert.strictEqual((await RA({ fetch: stub([new Error("offline")]) }).providers()).saml.length, 0);
});

test("providers: ldap forms keep only this kernel's /auth/ldap/<org>/login; ldapLogin posts JSON (contract 0153 §8)", async () => {
  const body = { password: true, upstream: [], saml: [], ldap: [
    { org: "kopi-senja", label: "Akun kantor", href: "/auth/ldap/kopi-senja/login" },
    { org: "x", href: "/auth/ldap/x/login" },
    { org: "evil", label: "Evil", href: "https://evil.example/auth/ldap/x/login" },
    { org: "path", label: "Path", href: "/auth/ldap/x/login/../../logout" }] };
  const p = await RA({ fetch: stub([json(200, body)]) }).providers();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(p.ldap)), [
    { org: "kopi-senja", label: "Akun kantor", href: "/auth/ldap/kopi-senja/login" }, { org: "x", label: "LDAP", href: "/auth/ldap/x/login" }]);
  assert.strictEqual((await RA({ fetch: stub([json(200, { password: true, upstream: [] })]) }).providers()).ldap.length, 0);
  assert.strictEqual((await RA({ fetch: stub([new Error("offline")]) }).providers()).ldap.length, 0);
  let seen;
  const f = stub((url, init) => { seen = { url, init }; return json(200, { user: { email: "sari@corp.example" }, location: "/app/" }); });
  const r = await RA({ fetch: f }).ldapLogin("/auth/ldap/kopi-senja/login", "sari", "rahasia", "/app/#/deal");
  assert.strictEqual(r.location, "/app/");
  assert.match(String(seen.url), /\/auth\/ldap\/kopi-senja\/login$/);
  assert.strictEqual(seen.init.method, "POST");
  assert.deepStrictEqual(JSON.parse(seen.init.body), { username: "sari", password: "rahasia", to: "/app/#/deal" });
});

test("providers: password policy and upstream list, defaults when unanswered", async () => {
  const body = { password: "owners", upstream: [{ id: "kantor", label: "Kantor" }, { id: "x" }, {}] };
  const p = await RA({ fetch: stub([json(200, body)]) }).providers();
  assert.strictEqual(p.password, "owners");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(p.upstream)), [{ id: "kantor", label: "Kantor" }, { id: "x", label: "x" }]);
  assert.strictEqual((await RA({ fetch: stub([json(200, { password: false, upstream: [] })]) }).providers()).password, false);
  assert.strictEqual((await RA({ fetch: stub([json(200, { password: "junk" })]) }).providers()).password, true);
  const old = await RA({ fetch: stub([json(404, { error: { code: "not_found", message: "no such endpoint" } })]) }).providers();
  assert.strictEqual(old.password, true);
  assert.strictEqual(old.upstream.length, 0);
  assert.strictEqual((await RA({ fetch: stub([new Error("offline")]) }).providers()).password, true);
  // the password minimum (contract 0099 §1): the kernel's, else 12
  assert.strictEqual(p.minLength, 12);
  assert.strictEqual((await RA({ fetch: stub([json(200, { password: true, upstream: [], password_min_length: 16 })]) }).providers()).minLength, 16);
  assert.strictEqual(old.minLength, 12);
  // passkeys (contract 0127): only a kernel that says so offers them
  const pk = await RA({ fetch: stub([json(200, { password: true, upstream: [], passkeys: true, passkey_rp_id: "toko.id" })]) }).providers();
  assert.deepStrictEqual([pk.passkeys, pk.passkeyRpId], [true, "toko.id"]);
  assert.strictEqual(p.passkeys, false);
  assert.strictEqual(old.passkeys, false);
});

test("passkey calls (contract 0127)", async () => {
  const f = stub((url, init) => (init.method === "DELETE" ? json(204) : json(200, { ok: true })));
  const api = RA({ fetch: f });
  const cred = { id: "abc", response: {} };
  await api.passkeySignInOptions();
  await api.passkeySignIn("ch1", cred);
  await api.passkeySecondStepOptions();
  await api.passkeySecondStep("ch2", cred);
  await api.passkeyRegisterOptions("rahasia");
  await api.passkeyRegisterOptions(undefined, { enrol_code: "abcd-efgh-jkmn" });
  await api.passkeyRegister("ch3", cred, "HP");
  await api.passkeys();
  await api.removePasskey("id/1", "rahasia");
  assert.deepStrictEqual(f.calls.map((c) => [c.init.method, c.url]), [["POST", "/auth/passkey/sign-in/options"], ["POST", "/auth/passkey/sign-in"],
    ["POST", "/auth/two-factor/passkey/options"], ["POST", "/auth/two-factor/passkey"], ["POST", "/auth/passkey/register/options"],
    ["POST", "/auth/passkey/register/options"], ["POST", "/auth/passkey/register"], ["GET", "/api/v1/me/passkeys"], ["DELETE", "/api/v1/me/passkeys/id%2F1"]]);
  assert.deepStrictEqual(JSON.parse(f.calls[1].init.body), { challenge_id: "ch1", credential: cred });
  assert.deepStrictEqual(JSON.parse(f.calls[4].init.body), { password: "rahasia" });
  assert.deepStrictEqual(JSON.parse(f.calls[5].init.body), { enrol_code: "abcd-efgh-jkmn" });
  assert.deepStrictEqual(JSON.parse(f.calls[6].init.body), { challenge_id: "ch3", credential: cred, name: "HP" });
  assert.deepStrictEqual(JSON.parse(f.calls[8].init.body), { password: "rahasia" });
});

test("two-factor and Keamanan calls (contracts 0099, 0100)", async () => {
  const f = stub((url, init) => (init.method === "DELETE" ? json(204) : json(200, { ok: true })));
  const api = RA({ fetch: f });
  await api.verifyTwoFactor(" 123456 ");
  await api.enrolTwoFactor();
  await api.enrolTwoFactor("rahasia");
  await api.confirmTwoFactor("654321");
  await api.security();
  await api.disableTwoFactor("111111");
  await api.renewRecoveryCodes("222222");
  await api.changePassword("lama", "baru-yang-panjang");
  await api.resetMemberTwoFactor(7);
  await api.unlockMember(8);
  await api.enrolTwoFactor(undefined, { email_code: "123456" });
  await api.signOutEverywhere();
  assert.deepStrictEqual(f.calls.map((c) => [c.init.method, c.url]), [["POST", "/auth/two-factor/verify"], ["POST", "/auth/two-factor/enrol"],
    ["POST", "/auth/two-factor/enrol"], ["POST", "/auth/two-factor/confirm"], ["GET", "/api/v1/me/security"], ["DELETE", "/api/v1/me/two-factor"],
    ["POST", "/api/v1/me/two-factor/recovery-codes"], ["POST", "/api/v1/me/password"], ["DELETE", "/api/v1/members/7/two-factor"], ["DELETE", "/api/v1/members/8/lock"],
    ["POST", "/auth/two-factor/enrol"], ["POST", "/api/v1/me/sign-out-everywhere"]]);
  assert.deepStrictEqual(JSON.parse(f.calls[10].init.body), { email_code: "123456" });
  assert.deepStrictEqual(JSON.parse(f.calls[0].init.body), { code: "123456" });
  assert.deepStrictEqual(JSON.parse(f.calls[1].init.body), {});
  assert.deepStrictEqual(JSON.parse(f.calls[2].init.body), { password: "rahasia" });
  assert.deepStrictEqual(JSON.parse(f.calls[7].init.body), { current: "lama", password: "baru-yang-panjang" });
  // a limited sign-in keeps its code and message
  const g = stub([json(429, { error: { code: "too_many_attempts", message: "Terlalu banyak percobaan masuk. Coba lagi dalam beberapa menit." } })]);
  const e = await rejected(RA({ fetch: g }).login("a@b.id", "x"));
  assert.deepStrictEqual([e.status, e.code], [429, "too_many_attempts"]);
});

test("Halaman publik calls", async () => {
  const f = stub((url, init) => json(init.method === "POST" ? 201 : 200, { data: [] }));
  const api = RA({ fetch: f });
  await api.portalPages();
  await api.portalOpenLinks("katalog");
  await api.portalOpen("katalog", { record: "OUT-1" });
  await api.portalClose("katalog", "L1");
  assert.deepStrictEqual(f.calls.map((c) => [c.init.method, c.url]), [["GET", "/api/v1/portal"], ["GET", "/api/v1/portal/katalog/links"],
    ["POST", "/api/v1/portal/katalog/open"], ["POST", "/api/v1/portal/katalog/open/close"]]);
  assert.deepStrictEqual(JSON.parse(f.calls[2].init.body), { record: "OUT-1" });
  assert.deepStrictEqual(JSON.parse(f.calls[3].init.body), { id: "L1" });
  api.setPreview("cs_1");
  assert.strictEqual((await rejected(api.portalOpen("katalog", {}))).code, "preview_read_only");
  assert.strictEqual((await rejected(api.portalClose("katalog", "L1"))).code, "preview_read_only");
});

test("Tim (contract 0056 §4): team calls and the sign-in link", async () => {
  const f = stub((url, init) => (init.method === "DELETE" ? json(204) : json(init.method === "POST" ? 201 : 200, { ok: true })));
  const api = RA({ fetch: f });
  await api.team();
  await api.teamInvite({ email: "a@b.id", full_name: "A", role: "cashier", outlets: [] });
  await api.teamUpdate(7, { role: "cashier" });
  assert.strictEqual(await api.teamRemove(7), null);
  await api.signinWithLink("tok", "rahasia123");
  assert.deepStrictEqual(f.calls.map((c) => [c.init.method, c.url]), [["GET", "/api/v1/team"], ["POST", "/api/v1/team"], ["PATCH", "/api/v1/team/7"],
    ["DELETE", "/api/v1/team/7"], ["POST", "/auth/link"]]);
  assert.deepStrictEqual(JSON.parse(f.calls[4].init.body), { token: "tok", password: "rahasia123" });
  // writes are refused while a change set is previewed
  api.setPreview("cs_1");
  assert.strictEqual((await rejected(api.teamInvite({}))).code, "preview_read_only");
  // the kernel's message comes through
  const g = stub([json(400, { error: { code: "link_invalid", message: "Tautan masuk tidak berlaku lagi." } })]);
  const e = await rejected(RA({ fetch: g }).signinWithLink("x", "rahasia123"));
  assert.deepStrictEqual([e.status, e.code, e.message], [400, "link_invalid", "Tautan masuk tidak berlaku lagi."]);
});

/* ----- latest-wins save channels (plans: instant theme) */
function loadWithAbort() {
  const w = { AbortController };
  vm.runInNewContext(SRC, { window: w, FormData, Blob, encodeURIComponent, Promise, Object, JSON, Error, Array, RegExp, Math, String, Number }, { filename: "api.js" });
  return w.RangkaAppAPI;
}
/** fetch that answers only when told: pending[i].answer(status, body); an abort rejects it with an AbortError. */
function heldFetch() {
  const pending = [];
  const fn = (url, init) => new Promise((resolve, reject) => {
    const p = { url, init, body: init.body ? JSON.parse(init.body) : null, aborted: false };
    p.answer = (status, body) => resolve(new Response(body === undefined ? "" : JSON.stringify(body), { status }));
    if (init.signal) init.signal.addEventListener("abort", () => { p.aborted = true; const e = new Error("aborted"); e.name = "AbortError"; reject(e); });
    pending.push(p);
  });
  fn.pending = pending;
  return fn;
}
const tick = () => new Promise((r) => setTimeout(r, 0));

test("setAppearance: a newer pick aborts the request in flight and only the newest resolves", async () => {
  const f = heldFetch();
  const api = loadWithAbort()({ fetch: f });
  const first = rejected(api.setAppearance({ mode: "dark" })); // handled now: it is rejected before the end
  await tick();
  const second = api.setAppearance({ mode: "light" });
  await tick();
  assert.strictEqual(f.pending.length, 2);
  assert.strictEqual(f.pending[0].aborted, true, "the older PUT is aborted");
  assert.strictEqual(f.pending[1].aborted, false);
  assert.deepStrictEqual(f.pending[1].body, { theme: null, mode: "light" });
  assert.strictEqual(api.isStale(await first), true);
  f.pending[1].answer(200, { theme: null, mode: "light" });
  assert.deepStrictEqual(plain(await second), { theme: null, mode: "light" });
});

test("latest: a late answer of a replaced call is stale even without AbortController", async () => {
  const api = RA({ fetch: stub([]) }); // this context has no AbortController
  let release;
  const slow = rejected(api.latest("k", (signal) => { assert.strictEqual(signal, null); return new Promise((r) => { release = r; }); }));
  await tick();
  const fast = api.latest("k", () => Promise.resolve("new"));
  assert.strictEqual(await fast, "new");
  release("old");
  assert.strictEqual(api.isStale(await slow), true);
});

test("latest: the newest call's own error comes through; other keys are separate channels", async () => {
  const api = loadWithAbort()({ fetch: stub([json(403, { error: { code: "forbidden", message: "no" } }), json(200, { ok: 1 })]) });
  const e = await rejected(api.latest("a", () => Promise.reject(Object.assign(new Error("boom"), { status: 500 }))));
  assert.strictEqual(api.isStale(e), false);
  assert.strictEqual(e.message, "boom");
  const put = await rejected(api.setAppearance({ mode: "dark" }));
  assert.strictEqual(put.status, 403);
  assert.strictEqual(api.isStale(put), false);
  assert.deepStrictEqual(plain(await api.latest("b", () => Promise.resolve({ ok: 1 }))), { ok: 1 });
});

test("latest: the newest call's own AbortError is not swallowed; a GET without a signal still maps an AbortError to network", async () => {
  const api = loadWithAbort()({ fetch: () => { const e = new Error("gone"); e.name = "AbortError"; return Promise.reject(e); } });
  const e = await rejected(api.latest("x", () => { const a = new Error("x"); a.name = "AbortError"; return Promise.reject(a); }));
  assert.strictEqual(api.isStale(e), false);
  const n = await rejected(api.list("lead"));
  assert.strictEqual(n.status, 0, "no signal: an AbortError reads as a lost connection (the offline cache path)");
});

test("pushCheck sends the endpoint and, when given, keys.auth", async () => {
  const f = stub(() => json(200, { mine: true, expired: false, stale: false }));
  const api = RA({ fetch: f });
  assert.deepStrictEqual(plain(await api.pushCheck("https://push.example/a", "c2Vj")), { mine: true, expired: false, stale: false });
  await api.pushCheck("https://push.example/b");
  assert.strictEqual(f.calls[0].url, "/api/v1/me/push/devices/check");
  assert.strictEqual(f.calls[0].init.method, "POST");
  assert.deepStrictEqual(JSON.parse(f.calls[0].init.body), { endpoint: "https://push.example/a", auth: "c2Vj" });
  assert.deepStrictEqual(JSON.parse(f.calls[1].init.body), { endpoint: "https://push.example/b" });
});

test("messages and messagePreview (contract 0116 §9)", async () => {
  const f = stub([json(200, { data: [{ name: "deal_won", model: "deal" }] }), json(200, { subject: "S", body: "B", record: "DEAL-1", sample: false, problems: [] })]);
  const api = RA({ fetch: f });
  const list = await api.messages();
  assert.strictEqual(list.length, 1);
  assert.strictEqual(f.calls[0].url, "/api/v1/messages");
  const p = await api.messagePreview("deal won", { record: "DEAL-1", body: "x" });
  assert.strictEqual(p.body, "B");
  assert.strictEqual(f.calls[1].url, "/api/v1/messages/deal%20won/preview");
  assert.strictEqual(f.calls[1].init.method, "POST");
  assert.deepStrictEqual(JSON.parse(f.calls[1].init.body), { record: "DEAL-1", body: "x" });
});

test("exportList: the list's query as a file; listPageUrl is the printed page (contract 0148)", async () => {
  const calls = [];
  const f = (url) => {
    calls.push(url);
    return Promise.resolve(new Response("%PDF", { status: 200, headers: { "content-type": "application/pdf", "content-disposition": 'attachment; filename="crew-2026-12-16.pdf"' } }));
  };
  const api = RA({ fetch: f });
  const o = { q: "ani", filter: "shift == 'pagi'", sort: "-pay", columns: ["name", "pay"], assignedTo: "me" };
  const r = await api.exportList("crew", o, "pdf");
  assert.strictEqual(calls[0], "/api/v1/export/r/crew?q=ani&filter=shift+%3D%3D+'pagi'&sort=-pay&columns=name%2Cpay&assigned_to=me&format=pdf");
  assert.strictEqual(r.filename, "crew-2026-12-16.pdf");
  assert.strictEqual(api.listPageUrl("crew", { columns: [] }), "/api/v1/export/r/crew?format=html");
  const no = stub([json(501, { error: { code: "pdf_unavailable", message: "PDF belum tersedia", hint: "/x" } })]);
  const e = await rejected(RA({ fetch: no }).exportList("crew", {}, "pdf"));
  assert.strictEqual(e.status, 501);
  assert.strictEqual(e.code, "pdf_unavailable");
});
