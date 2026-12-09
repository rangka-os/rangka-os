"use strict";
// Loads console.js with a stub React (elements are plain objects) to test helpers it exposes on window.RangkaConsole.
const test = require("node:test");
const assert = require("node:assert");

global.window = global;
global.React = { createElement: (type, props, ...children) => ({ type, props, children }), useState() {}, useEffect() {}, useRef() {}, useMemo() {} };
global.ReactDOM = { createRoot: () => ({ render() {} }) };
global.document = { getElementById: () => ({}) };
global.Rangka = new Proxy({}, { get: () => function () {} });
global.RangkaConsoleAPI = () => ({ baseUrl: "" });
require("../console.js");
const C = global.RangkaConsole;

function text(x) {
  if (x == null) return "";
  if (typeof x === "string") return x;
  if (Array.isArray(x)) return x.map(text).join("");
  return text(x.children);
}

// Contract 0079: the Console's Katalog rows for the tier and the active environment.
test("the environment row is elements, never [object Object]", () => {
  const rows = C.tierEnvRows({ tier: "verified", verified_at: "2026-11-20", environment: "sandbox",
    environments: [{ name: "sandbox", test: true }, { name: "production", test: false }] });
  assert.deepStrictEqual(rows.map((r) => r[0]), ["Tingkat", "Lingkungan"]);
  assert.strictEqual(rows[0][1], "Diuji tim Rangka (2026-11-20)");
  assert.strictEqual(typeof rows[1][1], "object");
  assert.strictEqual(text(rows[1][1]), "sandbox dari sandbox (uji), production");
  assert.ok(!JSON.stringify(rows).includes("[object Object]"));
});

test("a connector without environments and the other tiers", () => {
  const rows = C.tierEnvRows({ tier: "community" });
  assert.deepStrictEqual(rows, [["Tingkat", "Komunitas (belum diuji langsung)"], ["Lingkungan", "—"]]);
  assert.strictEqual(C.tierEnvRows({ tier: "unofficial", risk: { reason: { id: "API tidak resmi." } } })[0][1], "Tidak resmi: API tidak resmi.");
});
