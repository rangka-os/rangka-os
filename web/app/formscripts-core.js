/* Rangka end-user app: form scripts, the part that runs a script (contract 0108, as built for #365).
 *
 * The browser host of rkqjs.wasm, the same quickjs-ng build the kernel runs (kernel/internal/jsrt, served at
 * /app/rkqjs.wasm): the same WASI stubs, the same rk_init / rk_run calls and the same host call numbers as
 * kernel/internal/jsrt/runtime.go, so a runs: [form, server] script gives the same answer in the form and on the
 * server (the parity corpus, kernel/internal/jsrt/testdata, holds both to it). No DOM here: the form scripts' Worker
 * (formscripts-worker.js) loads this file and calls run(); the page (formscripts.js, form.js) uses the pure helpers;
 * node tests run all of it against the real .wasm.
 *
 * What a run can reach is what the request hands it, and nothing else:
 *   - rk.get / rk.find answer from req.data (records the page loaded for this run, keys in alphabetical order as the
 *     server's Go maps give them). A read that is not there ends the run uncatchably and comes back in `need`; the
 *     page loads it (through the person's own session, never the Worker's) and runs the script again from the start.
 *     Corpus mode (req.fixtures) answers a missing read with the server test host's catchable errors instead.
 *   - rk.now / rk.user / rk.org / rk.tz answer from req.env, fixed for the run.
 *   - form.* (the form realm only) is checked against req.shape and only narrows (formCall); the effects are handed
 *     back and applied by the page after the run ends well.
 *   - rk.create, rk.update, rk.transition, rk.notify and rk.connector are refused, uncatchably, with the server's own
 *     words: a runs: [form, server] script runs in the server realm here too (the same realm on both sides, so even
 *     `typeof rk.create` agrees), and the server refuses those calls to it as well.
 * Limits (contract 0108 §5, form per event): the build's interrupt handler cuts at the CPU budget (script time:
 * wall time minus time inside host calls, 0108 A2); a result that comes back past budget + GRACE_MS is discarded.
 * The page's watchdog (formscripts.js) is the hard stop behind the handler (A5).
 *
 *   RangkaFormScripts.run(module, req) → {ok, result, logs, effects, need, error, scriptMs, calls}
 *   RangkaFormScripts.canonical(v), formCall(shape, name, args), applyEffects(state, effects, script), validateOutcome(res)
 */
(function (global) {
  "use strict";

  var enc = typeof TextEncoder !== "undefined" ? new TextEncoder() : null;
  var dec = typeof TextDecoder !== "undefined" ? new TextDecoder() : null;

  // rk_glue.c's numbers
  var OP = { GET: 1, FIND: 2, LOG: 3, CREATE: 4, UPDATE: 5, TRANSITION: 6, NOTIFY: 7, CONNECTOR: 8, NOW: 9, USER: 10, ORG: 11, TZ: 12,
    FORM_SET: 21, FORM_HIDE: 22, FORM_REQUIRE: 23, FORM_READONLY: 24, FORM_OPTIONS: 25, FORM_MESSAGE: 26 };
  var OP_NAMES = { 1: "rk.get", 2: "rk.find", 3: "rk.log", 4: "rk.create", 5: "rk.update", 6: "rk.transition", 7: "rk.notify", 8: "rk.connector",
    9: "rk.now", 10: "rk.user", 11: "rk.org", 12: "rk.tz", 21: "form.set", 22: "form.hide", 23: "form.require", 24: "form.readonly",
    25: "form.options", 26: "form.message" };
  var SERVER_ONLY = { 4: 1, 5: 1, 6: 1, 7: 1, 8: 1 };
  var MODE_SERVER = 0, MODE_FORM = 1;
  var RK_OK = 0, RK_UNDEFINED = 1, RK_THREW = 2, RK_INTERRUPTED = 3, RK_OOM = 4, RK_INTERNAL = 5;
  var WASI_ESUCCESS = 0, WASI_EBADF = 8, WASI_ENOSYS = 52;

  // contract 0108 §5
  var MAX_SOURCE = 256 << 10, MAX_ARG = 64 << 10, MAX_REPLY = 1 << 20, MAX_ERROR = 1 << 10, MAX_RESULT = MAX_REPLY, MAX_FIND = 200;
  var FORM_LIMIT = { cpu_ms: 100, memory_mb: 16, calls: 20, rows: 1000 };
  var GRACE_MS = 20;
  var MESSAGE_MAX = 500; // form.message text
  var TONES = { info: 1, warn: 1, bad: 1, ok: 1 };

  var IDENT_RE = /^[A-Za-z_$][A-Za-z0-9_$]*$/;
  var LINE_RE = /script\.js:(\d+)/;

  function now() { return global.performance && global.performance.now ? global.performance.now() : Date.now(); }
  function own(o, k) { return Object.prototype.hasOwnProperty.call(o, k); }

  /* ================================================================ pure helpers */

  /** v with every object's keys in alphabetical order (code-unit order, as Go's encoding/json sorts map keys), so
   *  Object.keys and JSON.stringify inside a script agree with the server. */
  function canonical(v) {
    if (Array.isArray(v)) return v.map(canonical);
    if (v && typeof v === "object") {
      var out = {};
      Object.keys(v).sort().forEach(function (k) { if (v[k] !== undefined) out[k] = canonical(v[k]); });
      return out;
    }
    return v;
  }
  function canonicalJSON(v) { return JSON.stringify(canonical(v === undefined ? null : v)); }

  /** The key of an rk.get answer in req.data.get. */
  function getKey(model, name) { return String(model) + "/" + String(name); }
  /** The key of an rk.find answer in req.data.find: model, filter and the options that change the rows. */
  function findKey(model, filter, opts) {
    var o = opts && typeof opts === "object" ? opts : {};
    var lim = typeof o.limit === "number" && o.limit > 0 ? Math.min(Math.floor(o.limit), MAX_FIND) : 50;
    var fields = Array.isArray(o.fields) ? o.fields.filter(function (f) { return typeof f === "string"; }) : [];
    return String(model) + "|" + String(filter) + "|" + JSON.stringify({ fields: fields, limit: lim, order: typeof o.order === "string" ? o.order : "" });
  }

  /** form.<name>(...args) against the form's shape ({fields: {name: {type, editable, options}}}): the effect it asks
   *  for, or an Error the script may catch. Every call can only narrow: a field the person cannot see is not there,
   *  only an editable field is set or required, options only shrink to the field's own. */
  function formCall(shape, name, args) {
    var fields = (shape && shape.fields) || {};
    args = args || [];
    function field(i) {
      var n = args[i];
      if (typeof n !== "string" || !n || !own(fields, n)) throw new Error("form." + name + ": " + JSON.stringify(n === undefined ? null : n) + " is not a field of this form");
      return n;
    }
    function flag(i) { return args.length > i ? !!args[i] : true; }
    switch (name) {
      case "set": {
        var f = field(0), fd = fields[f];
        if (!fd.editable) throw new Error("form.set: " + f + " cannot be changed here");
        var v = args.length > 1 ? args[1] : null;
        return { op: "set", field: f, value: v === undefined ? null : v };
      }
      case "hide": return { op: "hide", field: field(0), on: flag(1) };
      case "readonly": return { op: "readonly", field: field(0), on: flag(1) };
      case "require": {
        var r = field(0);
        if (!fields[r].editable) throw new Error("form.require: " + r + " cannot be changed here");
        return { op: "require", field: r, on: flag(1) };
      }
      case "options": {
        var o = field(0), decl = fields[o].options;
        if (!Array.isArray(decl)) throw new Error("form.options: " + o + " has no options");
        var list = args.length > 1 ? args[1] : null;
        if (list === null || list === undefined) return { op: "options", field: o, values: null };
        if (!Array.isArray(list)) throw new Error("form.options: the options are a list of values, or null for all of them");
        return { op: "options", field: o, values: decl.filter(function (x) { return list.indexOf(x) >= 0; }) };
      }
      case "message": {
        var text = args.length ? args[0] : null, tone = args.length > 1 ? args[1] : "info";
        if (text !== null && text !== undefined && typeof text !== "string") throw new Error("form.message: the message is a text");
        if (!TONES[tone]) throw new Error("form.message: the tone is info, warn, bad or ok");
        return { op: "message", text: text ? String(text).slice(0, MESSAGE_MAX) : "", tone: tone };
      }
    }
    throw new Error("form." + name + " is not a form call");
  }

  function emptyState() { return { hidden: {}, readonly: {}, required: {}, options: {}, messages: {} }; }

  /** The form's script state after a run's effects (a run that failed hands none): {hidden, readonly, required,
   *  options, messages: {script: {text, tone}}} and the values it set, in order ({state, sets}). The latest call wins;
   *  `false` undoes what a script narrowed, never what the form itself decided. */
  function applyEffects(state, effects, script) {
    var s = state || emptyState();
    var next = { hidden: Object.assign({}, s.hidden), readonly: Object.assign({}, s.readonly), required: Object.assign({}, s.required),
      options: Object.assign({}, s.options), messages: Object.assign({}, s.messages) };
    var sets = [];
    (effects || []).forEach(function (e) {
      if (!e) return;
      if (e.op === "set") sets.push({ field: e.field, value: e.value });
      else if (e.op === "hide" || e.op === "readonly" || e.op === "require") {
        var bag = e.op === "hide" ? next.hidden : e.op === "readonly" ? next.readonly : next.required;
        if (e.on) bag[e.field] = true; else delete bag[e.field];
      } else if (e.op === "options") {
        if (e.values) next.options[e.field] = e.values; else delete next.options[e.field];
      } else if (e.op === "message") {
        if (e.text) next.messages[script] = { text: e.text, tone: e.tone }; else delete next.messages[script];
      }
    });
    return { state: next, sets: sets };
  }

  /** What a validate or before_save run says, as the form shows it: {fields: {name: message}, rest: [message]}, or
   *  null when the form cannot tell (the run failed, hit a limit or needs data the form could not load: the server
   *  decides on save). A before_save patch is the server's to apply. */
  function validateOutcome(res, on) {
    if (!res || !res.ok) return null;
    var out = { fields: {}, rest: [] };
    if (res.result == null) return out;
    var v;
    try { v = JSON.parse(res.result); } catch (e) { return null; }
    var list = Array.isArray(v) ? v : v && typeof v === "object" ? [v] : [];
    if (on === "before_save" && !Array.isArray(v) && !(v && own(v, "error"))) return out;
    list.forEach(function (it) {
      if (!it || typeof it !== "object" || it.error == null || String(it.error) === "") return;
      var msg = String(it.error), f = it.field ? String(it.field) : "";
      if (f) out.fields[f] = out.fields[f] ? out.fields[f] + " · " + msg : msg;
      else out.rest.push(msg);
    });
    return out;
  }

  /* ================================================================ the browser host of rkqjs.wasm */

  function utf8Cut(msg, max) {
    var b = enc.encode(msg);
    if (b.length <= max) return b;
    var n = max;
    while (n > 0 && (b[n] & 0xc0) === 0x80) n--; // never split a character
    return b.subarray(0, n);
  }

  function wasiStub(name, st) {
    switch (name) {
      case "clock_time_get":
        return function (id, prec, out) { new DataView(st.mem.buffer).setBigUint64(out >>> 0, st.nowNs, true); return WASI_ESUCCESS; };
      case "fd_write":
        return function (fd, iovs, n, out) {
          var dv = new DataView(st.mem.buffer), total = 0;
          for (var i = 0; i < n; i++) total += dv.getUint32((iovs >>> 0) + i * 8 + 4, true);
          dv.setUint32(out >>> 0, total, true);
          return WASI_ESUCCESS;
        };
      case "args_sizes_get": case "environ_sizes_get":
        return function (a, b) { var dv = new DataView(st.mem.buffer); dv.setUint32(a >>> 0, 0, true); dv.setUint32(b >>> 0, 0, true); return WASI_ESUCCESS; };
      case "args_get": case "environ_get":
        return function () { return WASI_ESUCCESS; };
      case "fd_prestat_get": case "fd_fdstat_get": case "fd_close": case "fd_read": case "fd_seek": case "fd_readdir":
      case "fd_fdstat_set_flags": case "fd_prestat_dir_name":
        return function () { return WASI_EBADF; };
      case "proc_exit":
        return function (code) { throw new Error("proc_exit " + code); };
      default:
        return function () { return WASI_ENOSYS; };
    }
  }

  function scriptTime(st) { return st.start ? now() - st.start - st.hostMs : 0; }

  /** env.rk_host_call: payload is the JSON array of the call's arguments. Returns n >= 0 for a JSON reply of n bytes,
   *  -n for an error message the script may catch; a cap, a refused call or a read to load sets st.cut, and the glue's
   *  poll right after the call ends the run where it is. */
  function hostCall(st, op, p, n) {
    var req = st.req;
    function reply(json) {
      var b = enc.encode(json);
      if (b.length > MAX_REPLY) return end({ limit: "payload" });
      st.reply = b;
      return b.length;
    }
    function fail(msg) { st.reply = utf8Cut(String(msg), MAX_ERROR); return -st.reply.length; }
    function end(cut) { st.cut = cut; return fail(cut.fatal || ("script_limit " + (cut.limit || "need"))); }
    st.calls++;
    if (st.calls > st.maxCalls) return end({ limit: "calls" });
    if ((n >>> 0) > MAX_ARG) return end({ limit: "payload" });
    var args;
    try { args = JSON.parse(dec.decode(new Uint8Array(st.mem.buffer, p >>> 0, n >>> 0))); } catch (e) { return fail("bad host call payload: " + e.message); }
    if (!Array.isArray(args)) args = [];
    function str(i) { return i < args.length && typeof args[i] === "string" ? args[i] : ""; }
    var t0 = now();
    try {
      if (op === OP.LOG) { st.logs.push(str(0)); return reply("null"); }
      if (!OP_NAMES[op]) return fail("op " + op + " is not available");
      if (SERVER_ONLY[op]) {
        // the server's own refusal (engine/scripts_host.go): the run ends where it is, nothing half-done
        return end({ fatal: OP_NAMES[op] + " runs on the server only; a runs: [form, server] script calls only the shared calls (contract 0108 §2)" });
      }
      var data = req.data || {}, env = req.env || {};
      switch (op) {
        case OP.GET: {
          var gk = getKey(str(0), str(1)), gets = data.get || {};
          if (own(gets, gk)) {
            st.rows += 1;
            if (st.rows > st.maxRows) return end({ limit: "rows" });
            // corpus fixtures go in as written (the server test host hands raw JSON); the form's own data sorted
            return reply(typeof gets[gk] === "string" ? gets[gk] : req.fixtures ? JSON.stringify(gets[gk]) : canonicalJSON(gets[gk]));
          }
          if (req.fixtures) return fail(str(0) + " \"" + str(1) + "\" not found");
          st.need.push({ op: "get", model: str(0), name: str(1), key: gk });
          return end({ need: true });
        }
        case OP.FIND: {
          var finds = data.find || {};
          if (req.fixtures) { // the server test host (parity_test.go rawHost): model|filter, the rows cut to {limit}
            var fx = str(0) + "|" + str(1);
            if (!own(finds, fx)) return fail("no fixture for find " + str(0) + " \"" + str(1) + "\"");
            var rows = finds[fx], o = args[2] && typeof args[2] === "object" ? args[2] : {};
            var lim = typeof o.limit === "number" && o.limit > 0 ? Math.min(Math.floor(o.limit), MAX_FIND) : 0;
            if (lim > 0 && lim < rows.length) rows = rows.slice(0, lim);
            return reply(JSON.stringify(rows));
          }
          var fk = findKey(str(0), str(1), args[2]);
          if (own(finds, fk)) {
            var got = typeof finds[fk] === "string" ? JSON.parse(finds[fk]) : finds[fk];
            st.rows += (got || []).length;
            if (st.rows > st.maxRows) return end({ limit: "rows" });
            return reply(canonicalJSON(got || []));
          }
          st.need.push({ op: "find", model: str(0), filter: str(1), opts: args[2] && typeof args[2] === "object" ? args[2] : {}, key: fk });
          return end({ need: true });
        }
        case OP.NOW: return reply(JSON.stringify(new Date(Number(st.nowNs / 1000000n)).toISOString()));
        case OP.USER: return reply(canonicalJSON(env.user || null));
        case OP.ORG: return reply(canonicalJSON({ id: env.org || "" }));
        case OP.TZ: return reply(canonicalJSON(env.tz || { name: "UTC", offset_minutes: 0 }));
      }
      if (op >= OP.FORM_SET && op <= OP.FORM_MESSAGE) {
        if (req.mode !== MODE_FORM) return fail(OP_NAMES[op] + " is not available");
        var eff;
        try { eff = formCall(req.shape, OP_NAMES[op].slice(5), args); } catch (e) { return fail(e.message); }
        st.effects.push(eff);
        return reply("null");
      }
      return fail(OP_NAMES[op] + " is not available");
    } finally {
      st.hostMs += now() - t0;
    }
  }

  function errorOut(kind, message, line) { return { kind: kind, message: message, line: line || 0 }; }

  /** run(module, req): one script call in a fresh instance, synchronous. module is the compiled rkqjs.wasm.
   *  req: {src, fn, argJSON, ctxJSON, mode (0 server realm, 1 form realm), nowMs, seed?, cpuMs, memoryMB, calls,
   *  rows, data: {get, find}, env: {user, org, tz}, shape, fixtures?}. */
  function run(module, req) {
    var out = { ok: false, result: null, logs: [], effects: [], need: [], error: null, scriptMs: 0, calls: 0 };
    if (!IDENT_RE.test(String(req.fn))) { out.error = errorOut("other", "bad function name " + JSON.stringify(String(req.fn))); return out; }
    var src = String(req.src == null ? "" : req.src);
    var srcB = enc.encode(src);
    if (srcB.length > MAX_SOURCE) { out.error = errorOut("limit", "source"); return out; }
    if (src.indexOf("\u0000") >= 0) { out.error = errorOut("script", "source contains a NUL byte"); return out; }
    var nowNs = BigInt(Math.floor(Number(req.nowMs) || Date.now())) * 1000000n;
    var st = { req: req, nowNs: nowNs, mem: null, logs: out.logs, effects: [], need: out.need, reply: null, start: 0, hostMs: 0,
      budget: req.cpuMs > 0 ? req.cpuMs : FORM_LIMIT.cpu_ms, maxCalls: req.calls > 0 ? req.calls : FORM_LIMIT.calls,
      maxRows: req.rows > 0 ? req.rows : FORM_LIMIT.rows, calls: 0, rows: 0, cut: null };
    var wasi = {};
    WebAssembly.Module.imports(module).forEach(function (i) {
      if (i.module === "wasi_snapshot_preview1" && i.kind === "function") wasi[i.name] = wasiStub(i.name, st);
    });
    var inst = new WebAssembly.Instance(module, {
      wasi_snapshot_preview1: wasi,
      env: {
        rk_interrupt: function () {
          if (st.cut) return 1;
          if (!st.start) return 0;
          if (scriptTime(st) > st.budget) { st.cut = { limit: "cpu" }; return 1; }
          return 0;
        },
        rk_host_call: function (op, p, n) { return hostCall(st, op, p, n); },
        rk_host_take: function (dst) {
          if (dst && st.reply) new Uint8Array(st.mem.buffer).set(st.reply, dst >>> 0);
          st.reply = null;
        }
      }
    });
    var ex = inst.exports;
    st.mem = ex.memory;
    if (ex._initialize) ex._initialize();
    var mb = Math.min(Math.max(req.memoryMB > 0 ? req.memoryMB : FORM_LIMIT.memory_mb, 1), 64);
    var seed = req.seed ? BigInt.asUintN(64, BigInt(req.seed)) : nowNs;
    var outp = ex.rk_init(mb * 1024 * 1024, seed, req.mode === MODE_FORM ? MODE_FORM : MODE_SERVER) >>> 0;
    if (!outp) { out.error = errorOut("other", "rk_init failed"); return out; }
    var fnB = enc.encode(String(req.fn)), argB = enc.encode(req.argJSON == null ? "null" : String(req.argJSON)), ctxB = enc.encode(req.ctxJSON == null ? "{}" : String(req.ctxJSON));
    var total = srcB.length + fnB.length + argB.length + ctxB.length + 4;
    var p = ex.malloc(total) >>> 0;
    if (!p) { out.error = errorOut("limit", "memory"); return out; }
    var mem = new Uint8Array(st.mem.buffer), at = p;
    [srcB, fnB, argB, ctxB].forEach(function (b) { mem.set(b, at); at += b.length; mem[at++] = 0; });
    st.start = now();
    var status;
    try {
      status = ex.rk_run(p, srcB.length, fnB.length, argB.length, ctxB.length);
    } catch (e) {
      out.scriptMs = Math.max(scriptTime(st), 0);
      out.calls = st.calls;
      out.error = errorOut("script", "script aborted: " + String(e && e.message || e).split("\n")[0]);
      // the browser's own stack ran out before the engine's recursion limit: the server would have answered with a
      // RangeError the script could catch, so the form cannot tell (formscripts-worker.js checks the stack at start)
      if (e instanceof RangeError) out.undecided = true;
      return out;
    }
    out.scriptMs = Math.max(scriptTime(st), 0);
    out.calls = st.calls;
    function str(i) {
      var dv = new DataView(st.mem.buffer);
      var a = dv.getUint32(outp + 8 * i, true), len = dv.getUint32(outp + 8 * i + 4, true);
      return len ? dec.decode(new Uint8Array(st.mem.buffer, a, len)) : "";
    }
    function cutError(cut) {
      if (cut.fatal) return errorOut("script", dec.decode(utf8Cut(cut.fatal, MAX_ERROR)));
      if (cut.need) return null; // out.need says what to load
      return errorOut("limit", cut.limit || "cpu");
    }
    var late = out.scriptMs > st.budget + GRACE_MS;
    if (status === RK_OK || status === RK_UNDEFINED) {
      if (st.cut) { out.error = cutError(st.cut); return out; }
      if (late) { out.error = errorOut("limit", "cpu"); return out; }
    }
    switch (status) {
      case RK_OK: {
        var n = new DataView(st.mem.buffer).getUint32(outp + 4, true);
        if (n > MAX_RESULT) { out.error = errorOut("limit", "payload"); return out; }
        out.ok = true;
        out.result = str(0);
        out.effects = st.effects;
        return out;
      }
      case RK_UNDEFINED:
        out.ok = true;
        out.effects = st.effects;
        return out;
      case RK_INTERRUPTED:
        out.error = st.cut ? cutError(st.cut) : errorOut("other", "rk_run: interrupted without a recorded cause");
        return out;
      case RK_OOM:
        out.error = errorOut("limit", "memory");
        return out;
      case RK_INTERNAL:
        out.error = errorOut("other", "script_internal: the engine failed without an exception");
        return out;
      case RK_THREW: {
        if (late) { out.error = errorOut("limit", "cpu"); return out; }
        var m = LINE_RE.exec(str(1));
        var line = m ? parseInt(m[1], 10) : new DataView(st.mem.buffer).getInt32(outp + 16, true);
        out.error = errorOut("script", str(0), line);
        return out;
      }
    }
    out.error = errorOut("other", "rk_run: internal status " + status);
    return out;
  }

  global.RangkaFormScripts = {
    OP: OP, OP_NAMES: OP_NAMES, MODE_SERVER: MODE_SERVER, MODE_FORM: MODE_FORM, FORM_LIMIT: FORM_LIMIT, GRACE_MS: GRACE_MS, MAX_FIND: MAX_FIND,
    canonical: canonical, canonicalJSON: canonicalJSON, getKey: getKey, findKey: findKey, formCall: formCall, emptyState: emptyState,
    applyEffects: applyEffects, validateOutcome: validateOutcome, run: run
  };
})(typeof self !== "undefined" ? self : typeof window !== "undefined" ? window : globalThis);
