// Spike for contract 0108: rangka's quickjs-ng build (rkqjs.wasm, the same bytes as the Go harness) in a Web Worker.
// A port of kernel/internal/scriptspike/runtime.go: same WASI stubs, same rk_init/rk_run calls, same host imports.
// Classic worker. Messages in: {type:"load", url} and {type:"run", id, src, fn, doc, nowMs, fixtures, cpuMs?}.
"use strict";

const enc = new TextEncoder();
const dec = new TextDecoder();

const IDENT_RE = /^[A-Za-z_$][A-Za-z0-9_$]*$/;
const LINE_RE = /script\.js:(\d+)/;
const MEMORY_BYTES = 16 * 1024 * 1024; // the form's memory limit (0108 §5); rk_init turns it into JS_SetMemoryLimit
const DEFAULT_CPU_MS = 100;            // the form's CPU limit per event (0108 §5)
const RK_OK = 0, RK_UNDEFINED = 1, RK_THREW = 2, RK_INTERRUPTED = 3, RK_OOM = 4;
const OP_GET = 1, OP_FIND = 2, OP_LOG = 3;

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
  const st = {
    nowNs: BigInt(req.nowMs) * 1000000n, mem: null, logs: [], fixtures: req.fixtures, ex: null,
    reply: null, start: 0, hostMs: 0, budgetMs: req.cpuMs || DEFAULT_CPU_MS, cut: null, polls: 0,
  };
  const wasi = {};
  for (const i of WebAssembly.Module.imports(compiled)) {
    if (i.module === "wasi_snapshot_preview1" && i.kind === "function") wasi[i.name] = wasiStub(i.name, st);
  }
  const tInst0 = performance.now();
  const inst = new WebAssembly.Instance(compiled, {
    wasi_snapshot_preview1: wasi,
    env: {
      // quickjs-ng's interrupt handler: script time = wall time minus time inside host calls (0108 A2).
      rk_interrupt: () => {
        st.polls++;
        if (!st.start) return 0;
        if (performance.now() - st.start - st.hostMs > st.budgetMs) { st.cut = "cpu"; return 1; }
        return 0;
      },
      rk_host_call: (op, p, n) => hostCall(st, op, p, n),
      rk_host_take: (dst) => {
        if (dst) new Uint8Array(st.mem.buffer).set(st.reply, dst >>> 0);
        st.reply = null;
      },
    },
  });
  const ex = inst.exports;
  st.ex = ex;
  st.mem = ex.memory;
  ex._initialize();
  const outp = ex.rk_init(MEMORY_BYTES, st.nowNs) >>> 0;
  if (outp === 0) throw new Error("rk_init failed");
  const timings = { instantiateMs: performance.now() - tInst0 };

  const src = enc.encode(req.src), fn = enc.encode(req.fn), arg = enc.encode(JSON.stringify(req.doc));
  const n = src.length + fn.length + arg.length + 3;
  const p = ex.malloc(n) >>> 0;
  if (p === 0) return { limit: "memory", logs: st.logs, timings };
  const mem = new Uint8Array(st.mem.buffer);
  mem.set(src, p); mem[p + src.length] = 0;
  mem.set(fn, p + src.length + 1); mem[p + src.length + 1 + fn.length] = 0;
  mem.set(arg, p + src.length + fn.length + 2); mem[p + n - 1] = 0;

  const tRun0 = performance.now();
  st.start = tRun0;
  let status;
  try {
    status = ex.rk_run(p, src.length, fn.length, arg.length);
  } catch (e) {
    e.logs = st.logs;
    throw e; // a trap; not expected from script code
  } finally {
    timings.runMs = performance.now() - tRun0;
    timings.polls = st.polls;
  }
  timings.memBytes = st.mem.buffer.byteLength;
  const out = (i) => {
    const dv = new DataView(st.mem.buffer);
    const a = dv.getUint32(outp + 8 * i, true), len = dv.getUint32(outp + 8 * i + 4, true);
    return len ? dec.decode(new Uint8Array(st.mem.buffer, a, len)) : "";
  };
  switch (status) {
    case RK_OK: return { result: out(0), logs: st.logs, timings };
    case RK_UNDEFINED: return { result: null, logs: st.logs, timings };
    case RK_INTERRUPTED: return { limit: st.cut || "interrupted", logs: st.logs, timings };
    case RK_OOM: return { limit: "memory", logs: st.logs, timings };
    case RK_THREW: {
      const m = LINE_RE.exec(out(1));
      const line = m ? parseInt(m[1], 10) : new DataView(st.mem.buffer).getInt32(outp + 16, true);
      const e = new ScriptError(out(0), line);
      e.logs = st.logs;
      throw e;
    }
    default: throw new Error("rk_run: internal status " + status);
  }
}

// env.rk_host_call: payload is the JSON array of the call's arguments. The reply waits in st.reply until the glue has
// allocated room and calls rk_host_take. Returns n >= 0 for a JSON reply of n bytes, -n for an error message.
function hostCall(st, op, p, n) {
  const t0 = performance.now();
  try {
    const reply = (v) => { st.reply = enc.encode(JSON.stringify(v === undefined ? null : v)); return st.reply.length; };
    const fail = (msg) => { st.reply = enc.encode(msg); return -st.reply.length; };
    let args;
    try { args = JSON.parse(dec.decode(new Uint8Array(st.mem.buffer, p >>> 0, n >>> 0))); } catch (e) { return fail("bad host call payload: " + e.message); }
    const str = (i) => (i < args.length && typeof args[i] === "string" ? args[i] : "");
    switch (op) {
      case OP_GET: {
        const key = str(0) + "/" + str(1);
        if (Object.prototype.hasOwnProperty.call(st.fixtures.get, key)) return reply(st.fixtures.get[key]);
        return fail(str(0) + " \"" + str(1) + "\" not found");
      }
      case OP_FIND: {
        const key = str(0) + "|" + str(1);
        if (!Object.prototype.hasOwnProperty.call(st.fixtures.find, key)) return fail("no fixture for find " + str(0) + " \"" + str(1) + "\"");
        let rows = st.fixtures.find[key];
        const limit = typeof args[2] === "number" ? args[2] : 0;
        if (limit > 0 && limit < rows.length) rows = rows.slice(0, limit);
        return reply(rows);
      }
      case OP_LOG:
        st.logs.push(str(0));
        return reply(null);
      default:
        return fail("unknown host call " + op);
    }
  } finally {
    st.hostMs += performance.now() - t0;
  }
}

function run(req) {
  const out = { id: req.id, ok: false, result: null, logs: [], error: null };
  const t0 = performance.now();
  try {
    if (!IDENT_RE.test(req.fn)) throw new Error("bad function name " + JSON.stringify(req.fn));
    if (req.src.indexOf("\0") >= 0) throw new ScriptError("source contains a NUL byte");
    const r = runOnce(req);
    out.logs = r.logs; out.timings = r.timings;
    if (r.limit) out.error = { kind: "limit", message: r.limit, line: 0 };
    else { out.ok = true; out.result = r.result; }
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
