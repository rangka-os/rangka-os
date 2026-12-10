/* Rangka end-user app: the form scripts' Worker (contract 0108 A5, as built for #365).
 *
 * A dedicated Worker the page (formscripts.js) starts. It loads formscripts-core.js, then takes away everything a
 * Worker could reach beyond its own messages: the network (fetch, XMLHttpRequest, WebSocket, EventSource,
 * WebTransport), storage shared with the app's other tabs (indexedDB, caches, cookieStore), importScripts, channels to
 * other tabs and workers, and navigator. The kernel serves this file with a CSP that allows no connection either
 * (default-src 'none'; script-src 'self' 'wasm-unsafe-eval'). The page never posts the session or a token here.
 * The script itself runs one level further in: inside the QuickJS realm of rkqjs.wasm, which has none of the Worker's
 * globals at all.
 *
 * Messages in:  {type: "load", bytes}         → {type: "loaded", stackOK} or {type: "loaded", error}
 *               {type: "run", id, req}         → {type: "ran", id, ...RangkaFormScripts.run(module, req)}
 *               {type: "probe", id, names}     → {type: "ran", id, typeofs: {name: typeof self[name]}}
 */
/* eslint-env worker */
"use strict";
importScripts("formscripts-core.js");

(function lockdown(g) {
  var gone = ["fetch", "XMLHttpRequest", "WebSocket", "EventSource", "WebTransport", "indexedDB", "caches", "cookieStore", "importScripts",
    "BroadcastChannel", "MessageChannel", "Worker", "SharedWorker", "navigator", "localStorage", "sessionStorage", "Request", "Response", "Headers"];
  gone.forEach(function (n) {
    try { delete g[n]; } catch (e) { /* not configurable: shadowed below */ }
    try { Object.defineProperty(g, n, { value: undefined, writable: false, configurable: false, enumerable: false }); } catch (e) { /* already undefined */ }
  });
})(self);

var compiled = null;

// The warm-up run (0108 A5's proposal, outside any budget) doubles as a check of this Worker thread's own stack. The
// engine stops deep recursion itself at a fixed depth, the same as on the server (about 255 frames through an array
// callback); but every engine frame also takes room on the browser's stack, and Chromium gives some Worker threads
// less of it than others. On such a thread recursion through map or forEach meets the browser's limit first, and the
// run aborts where the server would hand the script a RangeError. The probe recurses through both; the page starts
// another Worker when it fails (formscripts.js).
var PROBE = "function validate() { var out = []; [function (n, g) { return [n].map(function (x) { return g(x + 1, g); })[0]; }, " +
  "function (n, g) { [n].forEach(function (x) { g(x + 1, g); }); }].forEach(function (f) { var d = 0; " +
  "try { f(0, function (n, g) { d = n; return f(n, g); }); } catch (e) { out.push(e.name); } }); return out; }";
function stackProbe(mod) {
  var r = self.RangkaFormScripts.run(mod, { src: PROBE, fn: "validate", argJSON: "{}", ctxJSON: "{}", mode: 0, nowMs: 0, cpuMs: 2000, memoryMB: 16,
    calls: 1, rows: 1, fixtures: true, data: { get: {}, find: {} } });
  return !!r.ok && r.result === '["RangeError","RangeError"]';
}

self.onmessage = function (ev) {
  var m = ev.data || {};
  if (m.type === "load") {
    WebAssembly.compile(m.bytes).then(function (mod) {
      compiled = mod;
      self.postMessage({ type: "loaded", stackOK: stackProbe(mod) });
    }, function (e) {
      self.postMessage({ type: "loaded", error: String(e && e.message || e) });
    });
  } else if (m.type === "run") {
    var out;
    try {
      out = compiled ? self.RangkaFormScripts.run(compiled, m.req) : null;
    } catch (e) {
      out = { ok: false, result: null, logs: [], effects: [], need: [], error: { kind: "other", message: String(e && e.message || e), line: 0 }, scriptMs: 0, calls: 0 };
    }
    if (!out) out = { ok: false, result: null, logs: [], effects: [], need: [], error: { kind: "other", message: "rkqjs.wasm is not loaded", line: 0 }, scriptMs: 0, calls: 0 };
    out.type = "ran";
    out.id = m.id;
    self.postMessage(out);
  } else if (m.type === "probe") {
    var t = {};
    (m.names || []).forEach(function (n) { t[n] = typeof self[n]; });
    self.postMessage({ type: "ran", id: m.id, typeofs: t });
  }
};
