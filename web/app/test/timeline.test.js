"use strict";
const test = require("node:test");
const assert = require("node:assert");

global.window = global;
require("../api.js");
require("../history.js");
require("../timeline.js");
const A = global.RangkaApp;

const e = (id, kind, extra) => Object.assign({ id: id, kind: kind, at: "2026-11-30T10:00:00Z" }, extra || {});

test("timelineMerge: the newest page first, then the loaded entries it does not hold; fresh names the new ones", () => {
  const cur = { items: [e("c:2", "comment"), e("v:1", "version")], next: "CUR" };
  const m = A.timelineMerge(cur, { data: [e("ad:apr_X", "approval"), e("c:2", "comment")], next: null });
  assert.deepStrictEqual(m.items.map((x) => x.id), ["ad:apr_X", "c:2", "v:1"]);
  assert.deepStrictEqual(m.fresh, ["ad:apr_X"]);
  assert.strictEqual(m.next, "CUR", "the loaded list's next stays: older pages are not loaded yet");
  // the page replaces an entry it holds (a comment edited, a request decided)
  const edited = A.timelineMerge(cur, { data: [e("c:2", "comment", { comment: { body: "baru" } })], next: "N" });
  assert.strictEqual(edited.items[0].comment.body, "baru");
  assert.strictEqual(edited.items.length, 2);
  // too far behind (a full page with next that shares nothing): the page replaces the list
  const far = A.timelineMerge(cur, { data: [e("n:9", "notice")], next: "P2" });
  assert.deepStrictEqual(far.items.map((x) => x.id), ["n:9"]);
  assert.strictEqual(far.next, "P2");
  // the first load: nothing is "new"
  const first = A.timelineMerge({ items: null }, { data: [e("v:1", "version")], next: null });
  assert.deepStrictEqual(first.fresh, []);
  assert.strictEqual(first.items.length, 1);
});

test("timelineHead says who did what in Indonesian", () => {
  assert.deepStrictEqual(A.timelineHead(e("v:3", "status", { status: { op: "submitted" }, version: { actor: "sari@kopi.id", actor_kind: "person", op: "submitted" } })),
    { icon: "success", tone: "good", who: "sari@kopi.id", action: "mengajukan dokumen ini" });
  assert.strictEqual(A.timelineHead(e("v:4", "status", { status: { op: "cancelled" }, version: { actor: "system", actor_kind: "system" } })).who, "Sistem");
  const ap = A.timelineHead(e("ad:apr_1", "approval", { approval: { event: "approved", by: "manajer@kopi.id", label: "Persetujuan manajer" } }));
  assert.strictEqual(ap.action + " · " + ap.extra, "menyetujui · Persetujuan manajer");
  assert.strictEqual(A.timelineHead(e("ad:apr_2", "approval", { approval: { event: "rejected", by: "m" } })).action, "menolak");
  const req = A.timelineHead(e("ar:apr_3", "approval", { approval: { event: "requested", by: "s", state: "void", policy: "manager" } }));
  assert.ok(req.void && req.action === "meminta persetujuan" && req.extra === "manager");
  assert.strictEqual(A.timelineHead(e("c:1", "comment", { comment: { author: { name: "Sari", kind: "assistant" } } })).assistant, true);
  assert.strictEqual(A.timelineHead(e("c:1", "comment", { comment: { author: { name: "Sari" }, deleted: true } })).action, "berkomentar (dihapus)");
  assert.strictEqual(A.timelineHead(e("a:att_1", "attachment", { attachment: { by: "sari@kopi.id" } })).action, "melampirkan file");
  assert.deepStrictEqual(A.timelineHead(e("n:ntc_1", "notice", { notice: {} })).action, "Notifikasi untukmu");
  const v = A.timelineHead(e("v:5", "version", { version: { actor: "x@y", op: "updated", via: "import" } }));
  assert.strictEqual(v.action, "mengubah");
  assert.deepStrictEqual(v.via, ["lewat impor"]);
});

test("timelineMatch: this record's events reload, a submit's was follows the number, other records are ignored", () => {
  assert.strictEqual(A.timelineMatch("timeline", { model: "deal", name: "D-1" }, "deal", "D-1"), "reload");
  assert.strictEqual(A.timelineMatch("approval", { model: "deal", name: "D-1", state: "approved" }, "deal", "D-1"), "reload");
  assert.strictEqual(A.timelineMatch("record", { model: "deal", name: "D-2" }, "deal", "D-1"), "");
  assert.strictEqual(A.timelineMatch("timeline", { model: "lead", name: "D-1" }, "deal", "D-1"), "");
  assert.deepStrictEqual(A.timelineMatch("record", { model: "sales_invoice", name: "INV-1", was: "DRAFT-AB", op: "submitted" }, "sales_invoice", "DRAFT-AB"), { renamed: "INV-1" });
  assert.strictEqual(A.timelineMatch("notice", { id: "ntc_1" }, "deal", "D-1"), "reload", "the viewer's own notice may be about this record");
});

test("timelineSize and timelineView", () => {
  assert.deepStrictEqual([0, 820, 12 * 1024, 3.4 * 1024 * 1024].map(A.timelineSize), ["0 B", "820 B", "12 KB", "3,4 MB"]);
  assert.strictEqual(A.timelineView(null, null), "loading");
  assert.strictEqual(A.timelineView([], null), "empty");
  assert.strictEqual(A.timelineView([], "N"), "more");
  assert.strictEqual(A.timelineView([e("v:1", "version")], null), "list");
});
