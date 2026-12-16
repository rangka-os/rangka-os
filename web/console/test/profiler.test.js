"use strict";
// The Console's request profiler helpers (contract 0155): durations, grouping a request's statements, the database share.
const test = require("node:test");
const assert = require("node:assert");

global.window = global;
require("../profiler.js");
const P = global.RangkaConsoleProfiler;

test("durations read the Indonesian way", () => {
  assert.strictEqual(P.fmtMs(0.4123), "0,41 ms");
  assert.strictEqual(P.fmtMs(4.2), "4,20 ms");
  assert.strictEqual(P.fmtMs(12), "12 ms");
  assert.strictEqual(P.fmtMs(12.34), "12,3 ms");
  assert.strictEqual(P.fmtMs(412.5), "413 ms");
  assert.strictEqual(P.fmtMs(1234), "1,23 dtk");
  assert.strictEqual(P.fmtMs(null), "—");
});

test("statements group by text, most total time first: the N+1 sign", () => {
  const stmts = [
    { seq: 1, sql: "select session", ms: 0.4 },
    { seq: 2, sql: "select list", ms: 10 },
    { seq: 3, sql: "select item where id = $1", ms: 1.5 },
    { seq: 4, sql: "select item where id = $1", ms: 2.5 },
    { seq: 5, sql: "select item where id = $1", ms: 8 },
  ];
  const g = P.groupStatements(stmts);
  assert.deepStrictEqual(g.map((x) => [x.sql, x.count, x.total, x.max]), [
    ["select item where id = $1", 3, 12, 8], ["select list", 1, 10, 10], ["select session", 1, 0.4, 0.4]]);
  assert.deepStrictEqual(g[0].seqs, [3, 4, 5]);
  assert.deepStrictEqual(P.groupStatements(null), []);
});

test("the slowest statements and the database share", () => {
  const s = P.slowestSeqs([{ seq: 1, ms: 0.2 }, { seq: 2, ms: 5 }, { seq: 3, ms: 9 }, { seq: 4, ms: 1 }, { seq: 5, ms: 0.9 }], 2);
  assert.deepStrictEqual(Object.keys(s).sort(), ["2", "3"]);
  assert.deepStrictEqual(P.slowestSeqs([{ seq: 1, ms: 0.5 }], 3), {}); // under a millisecond is not worth a mark
  assert.strictEqual(P.dbShare({ duration_ms: 80, sql_ms: 60 }), 75);
  assert.strictEqual(P.dbShare({ duration_ms: 0, sql_ms: 1 }), 0);
  assert.strictEqual(P.dbShare({ duration_ms: 10, sql_ms: 12 }), 100);
});

test("a running recording says when it ends", () => {
  const end = new Date(2026, 11, 16, 14, 30);
  assert.strictEqual(P.endsText(end.toISOString(), end.getTime() - 8 * 60000), "berakhir 14.30 (8 menit lagi)");
  assert.strictEqual(P.endsText(end.toISOString(), end.getTime() - 10000), "berakhir 14.30 (kurang dari 1 menit lagi)");
});
