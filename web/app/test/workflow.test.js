"use strict";
const test = require("node:test");
const assert = require("node:assert");

global.window = global;
require("../workflow.js");
const A = global.RangkaApp;
const plain = (x) => JSON.parse(JSON.stringify(x));

const M = {
  is_submittable: true,
  fields: [
    { name: "supplier", type: "link", to: "supplier" },
    { name: "total", type: "currency" },
    { name: "catatan_periksa", type: "text" },
    { name: "alasan_tolak", type: "text" },
    { name: "tgl_rencana_bayar", type: "date" },
    { name: "state", type: "select", options: [] }
  ],
  workflow: {
    field: "state", initial: "draft",
    states: [
      { name: "draft", label: { id: "Draf" }, docstatus: 0, editable_by: ["creator", "staff"] },
      { name: "diperiksa", label: { id: "Diperiksa" }, docstatus: 0, editable_by: ["checker"], editable: ["catatan_periksa"] },
      { name: "disetujui", label: "Disetujui", docstatus: 1, editable: ["tgl_rencana_bayar"] },
      { name: "dibayar", label: "Dibayar", docstatus: 1 },
      { name: "bebas", label: "Bebas", docstatus: 0 }
    ],
    transitions: []
  }
};
const ALL = M.fields.map((f) => f.name);

test("stateOf finds the record's state in the workflow, null without one", () => {
  assert.strictEqual(A.stateOf(M, { state: "diperiksa" }).name, "diperiksa");
  assert.strictEqual(A.stateOf(M, { state: "hilang" }), null);
  assert.strictEqual(A.stateOf({ fields: [] }, { state: "x" }), null);
});

test("lockedFields: in diperiksa every field is locked for staff, all but catatan_periksa for checker", () => {
  const rec = { state: "diperiksa", created_by: "a@x.id" };
  assert.deepStrictEqual([...A.lockedFields(M, rec, ["staff"])].sort(), ALL.slice().sort());
  assert.deepStrictEqual([...A.lockedFields(M, rec, ["checker"])].sort(), ALL.filter((n) => n !== "catatan_periksa").sort());
});

test("lockedFields: the state field itself is always locked, nothing else in an open state", () => {
  assert.deepStrictEqual([...A.lockedFields(M, { state: "bebas" }, ["staff"])], ["state"]);
  assert.deepStrictEqual([...A.lockedFields({ fields: ALL.map((name) => ({ name })) }, {}, [])], []);
});

test("lockedFields: creator is matched against created_by without case, owner has no exemption", () => {
  const rec = { state: "draft", created_by: "Budi@Toko.id" };
  assert.strictEqual(A.lockedFields(M, rec, ["kasir"], "budi@toko.id").size, 1, "the creator may edit");
  assert.strictEqual(A.lockedFields(M, rec, ["kasir"], "lain@toko.id").size, ALL.length, "someone else is locked out");
  assert.strictEqual(A.lockedFields(M, rec, ["kasir"]).size, ALL.length, "no identity: not the creator");
  assert.strictEqual(A.lockedFields(M, rec, ["owner"], "owner@toko.id").size, ALL.length, "owner is not staff");
  assert.strictEqual(A.lockedFields(M, rec, ["staff"], "lain@toko.id").size, 1, "a named role may edit");
  assert.strictEqual(A.lockedFields(M, { state: "draft" }, ["kasir"], "x").size, ALL.length, "no created_by: nobody is the creator");
});

test("lockedFields: a submitted state leaves only its editable fields open", () => {
  assert.deepStrictEqual([...A.lockedFields(M, { state: "disetujui" }, ["manager"])].sort(), ALL.filter((n) => n !== "tgl_rencana_bayar").sort());
  assert.strictEqual(A.lockedFields(M, { state: "dibayar" }, ["manager"]).size, ALL.length);
});

test("lockedFields: an unknown state locks everything (the server refuses a person's save)", () => {
  assert.strictEqual(A.lockedFields(M, { state: "hilang" }, ["staff"]).size, ALL.length);
  assert.strictEqual(A.lockedFields({ fields: [] }, {}, []).size, 0);
});

test("stateLabel and lockText say the stage in Indonesian", () => {
  assert.strictEqual(A.stateLabel(M, "diperiksa"), "Diperiksa");
  assert.strictEqual(A.stateLabel(M, "disetujui"), "Disetujui");
  assert.strictEqual(A.stateLabel(M, "x"), "x");
  assert.strictEqual(A.lockText(M, { state: "diperiksa" }), "Terkunci di tahap Diperiksa");
});

const TS = [
  { name: "setujui", label: "Setujui", to: "disetujui", fields: [], require: [], held: false, primary: false },
  { name: "tolak", label: "Tolak", to: "draft", fields: ["alasan_tolak"], require: ["alasan_tolak"], held: false, primary: false }
];

test("transitionButtons: the first is primary unless one is marked, the rest go to the menu", () => {
  let b = A.transitionButtons(TS);
  assert.strictEqual(b.primary.name, "setujui");
  assert.deepStrictEqual(b.more.map((t) => t.name), ["tolak"]);
  b = A.transitionButtons(TS.map((t) => ({ ...t, primary: t.name === "tolak" })));
  assert.strictEqual(b.primary.name, "tolak");
  assert.deepStrictEqual(b.more.map((t) => t.name), ["setujui"]);
  assert.deepStrictEqual(plain(A.transitionButtons([])), { primary: null, more: [] });
  assert.deepStrictEqual(plain(A.transitionButtons(null)), { primary: null, more: [] });
});

test("transitionDialog: only a transition with fields opens one; require is a subset of fields", () => {
  assert.deepStrictEqual(plain(A.transitionDialog(TS[0])), { fields: [], require: [] });
  assert.deepStrictEqual(plain(A.transitionDialog(TS[1])), { fields: ["alasan_tolak"], require: ["alasan_tolak"] });
  assert.deepStrictEqual(plain(A.transitionDialog({ fields: ["a", "b"], require: ["b", "zz"] })), { fields: ["a", "b"], require: ["b"] });
  assert.deepStrictEqual(plain(A.transitionDialog({})), { fields: [], require: [] });
});

test("transitionRequest sends {transition, values} and refuses a blank required field", () => {
  assert.deepStrictEqual(plain(A.transitionRequest(TS[1], { alasan_tolak: "Nominal salah", lain: "x" })),
    { body: { transition: "tolak", values: { alasan_tolak: "Nominal salah" } } });
  assert.deepStrictEqual(plain(A.transitionRequest(TS[0], {})), { body: { transition: "setujui", values: {} } });
  const bad = A.transitionRequest(TS[1], { alasan_tolak: "   " });
  assert.deepStrictEqual(plain(bad), { errors: { alasan_tolak: "Wajib diisi" } });
  assert.ok(A.transitionRequest(TS[1], {}).errors, "missing too");
  assert.ok(!A.transitionRequest({ name: "t", fields: ["n"], require: ["n"] }, { n: 0 }).errors, "zero is a value");
});

test("transitionFailure: a moved stage or a gone record reloads, the rest keeps its own message", () => {
  const moved = A.transitionFailure({ status: 409, code: "state_changed", message: "x" });
  assert.deepStrictEqual(plain(moved), { kind: "reload", message: "Tahapnya sudah berubah, data dimuat ulang.", leave: false });
  const gone = A.transitionFailure({ status: 404, code: "not_found", message: "x" });
  assert.deepStrictEqual(plain(gone), { kind: "reload", message: "Tahapnya sudah berubah, data dimuat ulang.", leave: true });
  assert.strictEqual(A.transitionFailure({ status: 403, code: "transition_forbidden", message: "Tidak boleh" }).message, "Tidak boleh");
  assert.strictEqual(A.transitionFailure({ status: 403, code: "transition_forbidden", message: "Tidak boleh" }).kind, "show");
  assert.strictEqual(A.transitionFailure({ status: 422, code: "transition_condition", message: "Syarat belum terpenuhi" }).kind, "show");
  assert.strictEqual(A.transitionFailure({ status: 409, code: "other", message: "m" }).kind, "show");
  assert.strictEqual(A.transitionFailure({ status: 401 }).kind, "none");
});
