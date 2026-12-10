"use strict";
const test = require("node:test");
const assert = require("node:assert");

global.window = global;
require("../api.js");
require("../history.js");
require("../datarequests.js");
require("../shell.js");
const A = global.RangkaApp;

// Permintaan data pribadi (contract 0128 §9): the pure helpers of the page.

const META = {
  user: { roles: ["owner"] },
  models: {
    customer: { label: { id: "Pelanggan" }, fields: [{ name: "customer_name", type: "data", personal: true }, { name: "credit_limit", type: "currency" }] },
    outlet: { label: { id: "Outlet" }, fields: [{ name: "outlet_name", type: "data" }] },
    order: { label: { id: "Pesanan" }, fields: [{ name: "lines", type: "table", of: "order_line" }] },
    order_line: { is_child: true, fields: [{ name: "recipient", type: "data", personal: true }] }
  }
};

test("subject models: a personal field of its own or in its child rows, never a child model", () => {
  assert.strictEqual(A.dataRequestSubject(META, "customer"), true);
  assert.strictEqual(A.dataRequestSubject(META, "order"), true);
  assert.strictEqual(A.dataRequestSubject(META, "outlet"), false);
  assert.strictEqual(A.dataRequestSubject(META, "order_line"), false);
  assert.strictEqual(A.dataRequestSubject(META, "nope"), false);
  assert.deepStrictEqual(A.pdrSubjectModels(META).map((o) => o.value), ["customer", "order"]);
});

test("labels in Bahasa Indonesia", () => {
  assert.strictEqual(A.pdrKindLabel("access"), "Minta salinan");
  assert.strictEqual(A.pdrKindLabel("correction"), "Perbaiki data");
  assert.strictEqual(A.pdrKindLabel("erasure"), "Hapus data");
  assert.strictEqual(A.pdrStateLabel("rejected"), "Ditolak");
});

test("deadline: hours left, overdue, the erasure's target, closed", () => {
  assert.deepStrictEqual(A.pdrDeadline({ state: "open", due_in_hours: 41, due_basis: "uu_pdp_32_2" }), { text: "Sisa 41 jam", tone: "default" });
  assert.deepStrictEqual(A.pdrDeadline({ state: "open", due_in_hours: 12, due_basis: "uu_pdp_30_1" }), { text: "Sisa 12 jam", tone: "warn" });
  assert.deepStrictEqual(A.pdrDeadline({ state: "open", due_in_hours: -5, overdue: true, due_basis: "uu_pdp_32_2" }), { text: "Lewat 5 jam", tone: "bad" });
  assert.deepStrictEqual(A.pdrDeadline({ state: "open", due_in_hours: 70, due_basis: "target" }), { text: "Sisa 70 jam (target)", tone: "default" });
  assert.deepStrictEqual(A.pdrDeadline({ state: "open", due_in_hours: 0 }), { text: "Kurang dari 1 jam lagi", tone: "bad" });
  assert.strictEqual(A.pdrDeadline({ state: "done" }).text, "Selesai");
  assert.strictEqual(A.pdrDeadline({ state: "rejected" }).text, "Ditolak");
});

test("basis names the article, and says the law sets no hour limit for erasure", () => {
  assert.match(A.pdrBasisText("uu_pdp_32_2"), /Pasal 32 ayat \(2\)/);
  assert.match(A.pdrBasisText("uu_pdp_30_1"), /Pasal 30 ayat \(1\)/);
  assert.match(A.pdrBasisText("target"), /tidak menetapkan batas jam/);
  assert.strictEqual(A.pdrBasisText("x"), "");
});

test("errors: the kernel's words, issues of a 422, plain words otherwise", () => {
  assert.strictEqual(A.pdrError({ status: 0 }), "Tidak bisa terhubung ke server. Coba lagi.");
  assert.strictEqual(A.pdrError({ status: 422, body: { errors: [{ message: "a" }, { message: "b" }] } }), "a · b");
  assert.strictEqual(A.pdrError({ status: 422, code: "not_personal", message: "Outlet tidak punya isian data pribadi." }), "Outlet tidak punya isian data pribadi.");
  assert.match(A.pdrError({ status: 403, code: "human_required" }), /lewat aplikasi/);
  assert.match(A.pdrError({ status: 403, code: "permission_denied" }), /pemilik/);
  assert.strictEqual(A.pdrError({ status: 409, code: "not_exported", message: "Unduh salinannya dulu." }), "Unduh salinannya dulu.");
});

test("payload: trimmed, received_at as UTC, corrections only for a correction and only filled", () => {
  const b = A.pdrPayload({ kind: "erasure", model: "customer", record: " CUST-0003 ", requester: " Bu Sari ", notes: "  ", receivedAt: "", corrections: { customer_name: "x" } });
  assert.deepStrictEqual(b, { kind: "erasure", model: "customer", record: "CUST-0003", requester: "Bu Sari" });
  const c = A.pdrPayload({ kind: "correction", model: "customer", record: "CUST-0003", requester: "Bu Sari", receivedAt: "2026-12-10T09:30",
    corrections: { customer_name: " Sari W ", phone: "" } });
  assert.deepStrictEqual(c.corrections, { customer_name: "Sari W" });
  assert.match(c.received_at, /^2026-12-1[01]T\d\d:30:00Z$/);
});

test("refusal suggestions: tax retention always, Pasal 33 grounds for access", () => {
  assert.ok(A.pdrReasons("erasure").some((r) => /UU KUP/.test(r)));
  assert.ok(A.pdrReasons("access").some((r) => /Pasal 33/.test(r)));
  assert.ok(!A.pdrReasons("erasure").some((r) => /Pasal 33/.test(r)));
});

test("routes and the sidebar entry", () => {
  const parse = A.parseRoute;
  assert.deepStrictEqual(parse("#/permintaan-data"), { kind: "dataRequests" });
  assert.deepStrictEqual(parse("#/permintaan-data/baru"), { kind: "dataRequests", isNew: true, model: null, record: null });
  assert.deepStrictEqual(parse("#/permintaan-data/baru/customer/CUST-0003"), { kind: "dataRequests", isNew: true, model: "customer", record: "CUST-0003" });
  assert.deepStrictEqual(parse("#/permintaan-data/pdr_abc"), { kind: "dataRequests", id: "pdr_abc" });
});

test("the sidebar entry sits under Lainnya with the due count as its badge", () => {
  const groups = A.navGroups({ models: {} }, { dataRequests: true, dataRequestCount: 2 }, {});
  const items = [].concat(...groups.map((g) => g.items));
  const e = items.find((x) => x.id === "permintaan-data");
  assert.ok(e, JSON.stringify(groups));
  assert.strictEqual(e.label, "Permintaan data pribadi");
  assert.strictEqual(e.count, 2);
  assert.strictEqual(A.navId({ kind: "dataRequests", id: "pdr_x" }), "permintaan-data");
  const none = [].concat(...A.navGroups({ models: {} }, {}, {}).map((g) => g.items));
  assert.ok(!none.some((x) => x.id === "permintaan-data"));
});

test("pdrSingleRecord: a settings model's one record is named after the model (contract 0128 x 0112)", () => {
  const meta = { models: { profil_usaha: { single: true, label: { id: "Profil usaha" }, fields: [{ name: "pemilik", type: "data", personal: true }] },
    customer: { fields: [{ name: "phone", type: "phone", personal: true }] } } };
  assert.deepStrictEqual(JSON.parse(JSON.stringify(global.RangkaApp.pdrSingleRecord(meta, "profil_usaha"))), { value: "profil_usaha", label: "Profil usaha" });
  assert.strictEqual(global.RangkaApp.pdrSingleRecord(meta, "customer"), null);
  assert.strictEqual(global.RangkaApp.dataRequestSubject(meta, "profil_usaha"), true);
});

test("the personal data words follow the person's language (contract 0128 x 0125)", () => {
  const fs = require("fs"), path = require("path"), vm = require("vm");
  const w = {};
  const ctx = { window: w, Date, Intl };
  for (const f of ["i18n.js", "i18n/en.js"]) vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", f), "utf8"), ctx, { filename: f });
  w.RangkaI18n.set({ language: "en" });
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "datarequests.js"), "utf8"), ctx, { filename: "datarequests.js" });
  const RA = w.RangkaApp;
  assert.strictEqual(RA.pdrKindLabel("erasure"), "Erase data");
  assert.strictEqual(RA.pdrStateLabel("open"), "Open");
  assert.deepStrictEqual(JSON.parse(JSON.stringify(RA.pdrDeadline({ state: "open", due_in_hours: 41, due_basis: "target" }))), { text: "41 hours left (target)", tone: "default" });
  assert.strictEqual(RA.pdrDeadline({ state: "open", due_in_hours: -5, overdue: true }).text, "5 hours overdue");
  assert.ok(RA.pdrBasisText("uu_pdp_32_2").startsWith("UU PDP Article 32(2) limit"));
  assert.strictEqual(RA.pdrError({ status: 0 }), "Couldn't connect to the server. Try again.");
});
