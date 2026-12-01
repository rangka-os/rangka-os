// Spike for contract 0108: the Go harness's QuickJS .wasm, run in a Web Worker.
// A port of kernel/internal/scriptspike/runtime.go (same stubs, same prelude, same driver).
// Classic worker. Messages in: {type:"load", url} and {type:"run", id, src, fn, doc, nowMs, fixtures}.
"use strict";

const enc = new TextEncoder();
const dec = new TextDecoder();

// Same text as `prelude` in runtime.go (parity_test.go checks this file contains it verbatim).
const PRELUDE = `(function () {
  "use strict";
  const host = globalThis.__rk_host;
  const parse = JSON.parse, stringify = JSON.stringify;
  const Err = Error, TypeErr = TypeError, freeze = Object.freeze, defProp = Object.defineProperty;
  function hc(op, args) {
    const r = parse(host(op, stringify(args)));
    if (r.e !== undefined) throw new Err(r.e);
    return r.v;
  }
  const log = (...a) => { hc("log", [a.map(x => typeof x === "string" ? x : stringify(x)).join(" ")]); };
  const rk = freeze({
    get: (model, name) => hc("get", [model, name]),
    find: (model, filter, opts) => hc("find", [model, filter, (opts && opts.limit) || 0]),
    log: log,
  });
  const thrower = function () { throw new TypeErr("code generation from strings is disabled"); };
  for (const f of [function () {}, async function () {}, function* () {}, async function* () {}]) {
    defProp(Object.getPrototypeOf(f), "constructor", { value: thrower, writable: false, configurable: false });
  }
  for (const k of ["eval", "Function", "std", "os", "bjson", "setTimeout", "setInterval", "clearTimeout",
                   "clearInterval", "print", "scriptArgs", "console", "navigator", "gc", "QJS_PROXY_VALUE",
                   "__rk_host"]) {
    delete globalThis[k];
  }
  defProp(globalThis, "rk", { value: rk, writable: false, configurable: false });
  defProp(globalThis, "console", { value: freeze({ log: log }), writable: false, configurable: false });
})();`;

// Same rule as importRe in runtime.go: import() reaches the qjs:std/os/bjson modules linked into this build.
const IMPORT_RE = /\bimport\b/;
const IDENT_RE = /^[A-Za-z_$][A-Za-z0-9_$]*$/;
const LINE_RE = /script\.js:(\d+)/;

const WASI_ESUCCESS = 0, WASI_EBADF = 8, WASI_ENOSYS = 52;

class ScriptError extends Error {
  constructor(message, line) { super(message); this.line = line || 0; }
}

let compiled = null;

async function load(url) {
  const t0 = performance.now();
  const resp = await fetch(url);
  const buf = await resp.arrayBuffer();
  const t1 = performance.now();
  compiled = await WebAssembly.compile(buf);
  const t2 = performance.now();
  return { bytes: buf.byteLength, fetchMs: t1 - t0, compileMs: t2 - t1 };
}

// Built from the module's own import list, like the Go stubs. A WASI name not listed below is not rejected: it gets
// ENOSYS. No random_get is imported by this build, so there is none to stub.
// WASI: no preopens (EBADF), empty args/env, frozen host clock, output discarded, no random_get.
function wasiStub(name, st) {
  switch (name) {
    case "clock_time_get":
      return (id, prec, out) => { new DataView(st.mem.buffer).setBigUint64(out, st.nowNs, true); return WASI_ESUCCESS; };
    case "fd_write":
      return (fd, iovs, n, out) => {
        const dv = new DataView(st.mem.buffer);
        let total = 0;
        for (let i = 0; i < n; i++) total += dv.getUint32(iovs + i * 8 + 4, true);
        dv.setUint32(out, total, true);
        return WASI_ESUCCESS;
      };
    case "args_sizes_get": case "environ_sizes_get":
      return (a, b) => { const dv = new DataView(st.mem.buffer); dv.setUint32(a, 0, true); dv.setUint32(b, 0, true); return WASI_ESUCCESS; };
    case "args_get": case "environ_get":
      return () => WASI_ESUCCESS;
    case "fd_prestat_get": case "fd_fdstat_get": case "fd_close": case "fd_read": case "fd_seek": case "fd_readdir":
    case "fd_fdstat_set_flags": case "fd_prestat_dir_name":
      return () => WASI_EBADF;
    case "proc_exit":
      return (code) => { throw new Error("proc_exit " + code); };
    default:
      return () => WASI_ENOSYS;
  }
}

function runOnce(req) {
  const st = { nowNs: BigInt(req.nowMs) * 1000000n, mem: null, logs: [], fixtures: req.fixtures, ex: null, oom: false };
  const wasi = {};
  for (const i of WebAssembly.Module.imports(compiled)) {
    if (i.module === "wasi_snapshot_preview1" && i.kind === "function") wasi[i.name] = wasiStub(i.name, st);
  }
  const tInst0 = performance.now();
  const inst = new WebAssembly.Instance(compiled, {
    wasi_snapshot_preview1: wasi,
    env: { jsFunctionProxy: (ctxp, thisv, argc, argv) => proxy(st, ctxp, argc, argv) },
  });
  const ex = inst.exports;
  st.ex = ex;
  st.mem = ex.memory;
  const u32 = (n) => n >>> 0;

  const timings = {};
  let result;
  try { result = (() => {
    const qrt = u32(ex.New_QJS(0, 0, 0, 0));
    const ctxp = u32(ex.QJS_GetContext(qrt));
    st.ctxp = ctxp;
    const proxyFn = ex.QJS_CreateFunctionProxy(ctxp, 0n, 0n, 0n);
    const global = ex.JS_GetGlobalObject(ctxp);
    ex.JS_SetPropertyStr(ctxp, global, cString(st, "__rk_host"), proxyFn);
    const pv = evalJS(st, PRELUDE, "<prelude>");
    if (ex.QJS_IsException(pv)) throw new Error("prelude threw: " + readException(st).message);
    timings.instantiateMs = performance.now() - tInst0;

    const tRun0 = performance.now();
    try {
      let v = evalJS(st, req.src, "script.js");
      checkExc(st, v);
      const argJSON = JSON.stringify(req.doc);
      const driver = "(function () {\n  const f = globalThis[" + JSON.stringify(req.fn) + "];\n" +
        "  if (typeof f !== \"function\") throw new TypeError(" + JSON.stringify(req.fn + " is not defined") + ");\n" +
        "  const r = f(JSON.parse(" + JSON.stringify(argJSON) + "), {});\n" +
        "  return r === undefined ? undefined : JSON.stringify(r);\n})()";
      v = evalJS(st, driver, "<driver>");
      checkExc(st, v);
      if (ex.QJS_IsUndefined(v)) return null;
      return goString(st, v);
    } finally {
      timings.runMs = performance.now() - tRun0;
    }
  })(); } catch (e) { e.logs = st.logs; throw e; }
  timings.memBytes = st.mem.buffer.byteLength;
  return { result, logs: st.logs, timings };
}

function evalJS(st, code, file) {
  const ex = st.ex;
  const cp = cString(st, code), fp = cString(st, file);
  const opts = ex.QJS_CreateEvalOption(cp, 0, 0, fp, 0 | (1 << 3)); // global eval, strict
  if (opts === 0) throw new Error("out of memory");
  return ex.QJS_Eval(st.ctxp, opts);
}

function checkExc(st, v) {
  if (!st.ex.QJS_IsException(v)) return;
  const se = readException(st);
  throw new ScriptError(se.message, se.line);
}

function readException(st) {
  const ex = st.ex;
  const exc = ex.JS_GetException(st.ctxp);
  const prop = (name) => {
    const v = ex.JS_GetPropertyStr(st.ctxp, exc, cString(st, name));
    if (ex.QJS_IsUndefined(v)) return "";
    return goString(st, v);
  };
  let msg = prop("message");
  if (msg === "") msg = goString(st, exc);
  let line = 0;
  const m = LINE_RE.exec(prop("stack"));
  if (m) line = parseInt(m[1], 10);
  else if (prop("lineNumber") !== "") line = parseInt(prop("lineNumber"), 10);
  return { message: msg, line };
}

function cString(st, s) {
  const bytes = enc.encode(s);
  const p = st.ex.malloc(bytes.length + 1) >>> 0;
  if (p === 0) throw new Error("out of memory");
  const mem = new Uint8Array(st.mem.buffer);
  mem.set(bytes, p);
  mem[p + bytes.length] = 0;
  return p;
}

function goString(st, val) {
  const p = st.ex.QJS_ToCString(st.ctxp, val) >>> 0;
  if (p === 0) throw new Error("ToCString failed");
  const packed = new DataView(st.mem.buffer).getBigUint64(p, true);
  const addr = Number(packed >> 32n), len = Number(packed & 0xffffffffn);
  return dec.decode(new Uint8Array(st.mem.buffer, addr, len));
}

// env.jsFunctionProxy: the only real import. argv = [fnId, ctxId, isAsync, promise, op, payload] (JSValues).
function proxy(st, ctxp, argc, argv) {
  const reply = (v, e) => {
    const s = e !== undefined ? JSON.stringify({ e: e }) : JSON.stringify({ v: v === undefined ? null : v });
    return st.ex.QJS_NewString(ctxp, cString(st, s));
  };
  if (argc < 6) return reply(null, "bad host call");
  const arg = (i) => goString(st, new DataView(st.mem.buffer).getBigUint64(argv + 8 * i, true));
  const op = arg(4);
  let args;
  try { args = JSON.parse(arg(5)); } catch (e) { return reply(null, "bad host call payload: " + e.message); }
  const str = (i) => (i < args.length && typeof args[i] === "string" ? args[i] : "");
  switch (op) {
    case "get": {
      const key = str(0) + "/" + str(1);
      if (Object.prototype.hasOwnProperty.call(st.fixtures.get, key)) return reply(st.fixtures.get[key]);
      return reply(null, str(0) + " \"" + str(1) + "\" not found");
    }
    case "find": {
      const key = str(0) + "|" + str(1);
      if (!Object.prototype.hasOwnProperty.call(st.fixtures.find, key)) return reply(null, "no fixture for find " + str(0) + " \"" + str(1) + "\"");
      let rows = st.fixtures.find[key];
      const limit = typeof args[2] === "number" ? args[2] : 0;
      if (limit > 0 && limit < rows.length) rows = rows.slice(0, limit);
      return reply(rows);
    }
    case "log":
      st.logs.push(str(0));
      return reply(null);
    default:
      return reply(null, "unknown host call \"" + op + "\"");
  }
}

function run(req) {
  const out = { id: req.id, ok: false, result: null, logs: [], error: null };
  const t0 = performance.now();
  try {
    if (!IDENT_RE.test(req.fn)) throw new Error("bad function name " + JSON.stringify(req.fn));
    if (req.src.indexOf("\0") >= 0) throw new ScriptError("source contains a NUL byte");
    const im = IMPORT_RE.exec(req.src);
    if (im) throw new ScriptError("import is not allowed in scripts", 1 + (req.src.slice(0, im.index).split("\n").length - 1));
    const r = runOnce(req);
    out.ok = true; out.result = r.result; out.logs = r.logs; out.timings = r.timings;
  } catch (e) {
    out.error = e instanceof ScriptError
      ? { kind: "script", message: e.message, line: e.line }
      : { kind: "other", message: String(e && e.message || e), line: 0 };
    if (e && e.logs) out.logs = e.logs;
  }
  out.totalMs = performance.now() - t0;
  return out;
}

if (typeof WorkerGlobalScope !== "undefined" && self instanceof WorkerGlobalScope) {
  self.onmessage = async (ev) => {
    const m = ev.data;
    if (m.type === "load") {
      self.postMessage({ type: "loaded", ...(await load(m.url)) });
    } else if (m.type === "run") {
      self.postMessage({ type: "ran", ...run(m) });
    } else if (m.type === "probe") {
      // Positive control: the Worker realm itself has what the script realm must not.
      const o = {};
      for (const n of ["fetch", "self", "postMessage", "importScripts", "indexedDB"]) o[n] = typeof globalThis[n];
      self.postMessage({ type: "probed", id: m.id, typeofs: o });
    } else if (m.type === "calibrate") {
      const t0 = performance.now();
      let x = 0;
      for (let i = 0; i < m.iters; i++) x += Math.sqrt(i) % 7;
      self.postMessage({ type: "calibrated", id: m.id, ms: performance.now() - t0, x });
    }
  };
  self.postMessage({ type: "ready" });
}
