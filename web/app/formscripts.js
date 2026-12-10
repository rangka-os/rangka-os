/* Rangka end-user app: form scripts, the page side (contract 0108, as built for #365).
 *
 * Scripts never run on the page thread. One dedicated Worker (formscripts-worker.js) per page compiles
 * /app/rkqjs.wasm once, when the first form with scripts opens, outside any script's budget, and runs each script in
 * a fresh instance (formscripts-core.js). The page holds the session; the Worker never does: it gets the record, the
 * records the page loaded for the run, the person's id, name, roles and outlets, the org's id and zone, and the
 * form's shape. It has no fetch, storage or token (it removes them at start, and its CSP allows no connection).
 *
 * Stack: the Worker's warm-up run checks that its thread has the stack the engine's own recursion limit needs; when it
 * has not, the page starts another Worker (up to STACK_TRIES). A run that still meets the browser's stack limit fails,
 * and the form shows nothing for it: the server decides on save.
 *
 * Watchdog (A5): the page gives every run its budget plus WATCHDOG_GRACE_MS of wall time. The build's interrupt handler
 * normally cuts inside the Worker at the budget; when the Worker does not answer in time the page terminates it,
 * reports script_limit {kind: cpu} and starts a new Worker for the next run.
 *
 * Budget per event (contract 0108 §5, form per event: 100 ms, 16 MB, 20 calls, 1,000 rows; a manifest may lower CPU
 * and memory): one script's runs for one event share one CPU budget. A run that reads a record or a list the page has
 * not loaded ends at that read; runEvent loads it through the person's session (the record cache, or GET
 * /api/v1/r/<model>?filter=… for rk.find, both answered from the device's copy offline) and runs the script again from
 * the start with it, at most MAX_ROUNDS times. What cannot be loaded (offline, never seen on this device) leaves the
 * event undecided: the form shows nothing, and the server decides on save.
 *
 *   RangkaApp.formScripts.runner() → the page's runner: run(req) → Promise<result>
 *   RangkaApp.formScripts.runEvent(runner, script, {doc, ctx, env, shape, nowMs, load: {get, find}}) → Promise<result>
 *   RangkaApp.formScripts.formShape(model, {readOnly, locked(name)}), scriptDoc(model, record, models), tzOf(zone, ms)
 */
(function (global) {
  "use strict";
  var RA = global.RangkaApp = global.RangkaApp || {};
  var FS = global.RangkaFormScripts;
  if (!FS) return;

  var WATCHDOG_GRACE_MS = 50;
  var MAX_ROUNDS = 4;
  var STACK_TRIES = 4; // Workers started until one passes the stack probe (formscripts-worker.js)
  var SYSTEM = { name: 1, docstatus: 1, owner: 1, created_at: 1, modified_at: 1, created_by: 1, modified_by: 1, amended_from: 1, status: 1 };
  // what form.set and form.require never touch: no value (heading), rows (table), a secret (password, 0111 §2), and
  // what the person picks from a file or draws rather than types (attach, image, signature)
  var NO_EDIT = { table: 1, heading: 1, password: 1, attach: 1, image: 1, signature: 1 };
  var WITH_OPTIONS = { select: 1, multiselect: 1 };

  function errorOut(kind, message) { return { ok: false, result: null, logs: [], effects: [], need: [], error: { kind: kind, message: message, line: 0 }, scriptMs: 0, calls: 0 }; }

  /** A runner over one Worker at a time. o.makeWorker() makes the Worker; o.loadBytes() → Promise<ArrayBuffer> of
   *  rkqjs.wasm (fetched once and kept for a Worker made after the watchdog). Runs go one at a time. */
  function createRunner(o) {
    var worker = null, ready = null, bytes = null, queue = Promise.resolve(), seq = 0, pending = {}, tries = 0;
    function settleAll(res) {
      Object.keys(pending).forEach(function (k) { var p = pending[k]; delete pending[k]; p(res); });
    }
    function spawn() {
      var w = o.makeWorker(), loaded;
      worker = w;
      pending = {};
      ready = new Promise(function (resolve) { loaded = resolve; });
      w.onmessage = function (ev) {
        var d = ev.data || {};
        if (d.type === "loaded" && !d.error && d.stackOK === false && ++tries < STACK_TRIES && worker === w) {
          // this thread's stack is short of the engine's own recursion limit: try another Worker
          try { w.terminate(); } catch (e) { /* gone */ }
          worker = null;
          spawn().then(loaded);
          return;
        }
        if (d.type === "loaded") loaded(d.error ? d.error : null);
        else if (d.type === "ran" && pending[d.id]) { var p = pending[d.id]; delete pending[d.id]; p(d); }
      };
      w.onerror = function (e) {
        if (e && e.preventDefault) e.preventDefault();
        loaded("the script Worker failed to start");
        settleAll(errorOut("other", "the script Worker stopped"));
        if (worker === w) worker = null;
      };
      if (!bytes) bytes = Promise.resolve().then(o.loadBytes);
      bytes.then(function (b) { if (worker === w) w.postMessage({ type: "load", bytes: b }); }, function (e) { loaded(String(e && e.message || e)); });
      return ready;
    }
    function kill() {
      if (worker) { try { worker.terminate(); } catch (e) { /* gone */ } }
      worker = null;
    }
    function runOne(req) {
      var r = worker ? ready : spawn();
      return r.then(function (loadErr) {
        if (loadErr) { kill(); bytes = null; return errorOut("other", "rkqjs.wasm did not load: " + loadErr); }
        var w = worker, id = ++seq;
        return new Promise(function (resolve) {
          var timer = setTimeout(function () {
            if (!pending[id]) return;
            delete pending[id];
            if (worker === w) kill(); // the hard stop behind the build's handler (A5)
            var res = errorOut("limit", "cpu");
            res.watchdog = true;
            resolve(res);
          }, (req.cpuMs > 0 ? req.cpuMs : FS.FORM_LIMIT.cpu_ms) + WATCHDOG_GRACE_MS);
          pending[id] = function (d) { clearTimeout(timer); resolve(d); };
          w.postMessage({ type: "run", id: id, req: req });
        });
      });
    }
    return {
      run: function (req) {
        var p = queue.then(function () { return runOne(req); });
        queue = p.then(function () {}, function () {});
        return p;
      },
      /** The Worker realm's own globals (a check that it has no fetch, storage or token): {name: typeof}. */
      probe: function (names) {
        var r = worker ? ready : spawn();
        return r.then(function () {
          return new Promise(function (resolve) {
            var id = ++seq;
            pending[id] = resolve;
            worker.postMessage({ type: "probe", id: id, names: names });
          });
        });
      },
      close: kill
    };
  }

  var shared = null;
  /** The page's runner: one Worker for every form. */
  function runner() {
    if (!shared) {
      shared = createRunner({
        makeWorker: function () { return new global.Worker("formscripts-worker.js"); },
        loadBytes: function () {
          return global.fetch("rkqjs.wasm", { credentials: "same-origin" }).then(function (r) {
            if (!r.ok) throw new Error("HTTP " + r.status);
            return r.arrayBuffer();
          });
        }
      });
    }
    return shared;
  }
  function available() { return typeof global.Worker === "function" && typeof global.WebAssembly === "object" && typeof global.BigInt === "function"; }

  /** {name, offset_minutes} of a time zone at ms (the org's zone, as rk.tz answers on the server). */
  function tzOf(zone, ms) {
    if (!zone) return { name: "UTC", offset_minutes: 0 };
    try {
      var parts = new Intl.DateTimeFormat("en-US", { timeZone: zone, hourCycle: "h23", year: "numeric", month: "2-digit", day: "2-digit",
        hour: "2-digit", minute: "2-digit", second: "2-digit" }).formatToParts(new Date(ms));
      var o = {};
      parts.forEach(function (x) { o[x.type] = x.value; });
      var wall = Date.UTC(+o.year, +o.month - 1, +o.day, +o.hour % 24, +o.minute, +o.second);
      return { name: zone, offset_minutes: Math.round((wall - Math.floor(ms / 1000) * 1000) / 60000) };
    } catch (e) {
      return { name: "UTC", offset_minutes: 0 };
    }
  }

  /** A seed for Math.random from an id (FNV-1a, as the server seeds from its run id). */
  function seedOf(id) {
    var h = 0xcbf29ce484222325n, p = 0x100000001b3n, s = String(id);
    for (var i = 0; i < s.length; i++) { h ^= BigInt(s.charCodeAt(i) & 0xff); h = BigInt.asUintN(64, h * p); }
    return h === 0n ? "1" : h.toString();
  }

  /** One script for one event. The runs share the event's CPU budget; reads the run needs are loaded between runs. */
  function runEvent(r, script, o) {
    var lim = script.limits || FS.FORM_LIMIT;
    var budget = lim.cpu_ms > 0 ? lim.cpu_ms : FS.FORM_LIMIT.cpu_ms, used = 0;
    var data = { get: {}, find: {} };
    var nowMs = o.nowMs || Date.now();
    var env = o.env || {};
    var runId = "form_" + script.name + "_" + nowMs;
    var req = { src: script.code, fn: script.on, argJSON: FS.canonicalJSON(o.doc || {}), ctxJSON: FS.canonicalJSON(Object.assign({ run_id: runId }, o.ctx || {})),
      mode: /^form_/.test(script.on) ? FS.MODE_FORM : FS.MODE_SERVER, nowMs: nowMs, seed: o.seed || seedOf(runId),
      memoryMB: lim.memory_mb, calls: lim.calls, rows: lim.rows, data: data, shape: o.shape || { fields: {} },
      env: { user: env.user || null, org: env.org || "", tz: tzOf(env.timezone, nowMs) } };
    var load = o.load || {};
    function round(i) {
      req.cpuMs = Math.max(1, budget - used);
      return r.run(req).then(function (res) {
        used += res.scriptMs || 0;
        if (res.ok || res.error || !res.need || !res.need.length) return res;
        if (i + 1 >= MAX_ROUNDS || used >= budget) return Object.assign(res, { undecided: true });
        return Promise.all(res.need.map(function (n) {
          var p = n.op === "get" ? (load.get ? load.get(n.model, n.name) : Promise.resolve(undefined))
            : load.find ? load.find(n.model, n.filter, findOpts(n.opts)) : Promise.resolve(undefined);
          return Promise.resolve(p).then(function (v) { return { n: n, v: v }; }, function () { return { n: n, v: undefined }; });
        })).then(function (got) {
          var missing = got.some(function (g) { return g.v === undefined; });
          if (missing) return Object.assign(res, { undecided: true });
          got.forEach(function (g) {
            if (g.n.op === "get") data.get[g.n.key] = g.v === null ? null : FS.canonical(g.v);
            else data.find[g.n.key] = FS.canonical(g.v || []);
          });
          return round(i + 1);
        });
      });
    }
    return round(0);
  }

  /** rk.find's options as the list route takes them: {limit (default 50, at most 200), fields, order}. */
  function findOpts(o) {
    o = o || {};
    var lim = typeof o.limit === "number" && o.limit > 0 ? Math.min(Math.floor(o.limit), FS.MAX_FIND) : 50;
    return { limit: lim, fields: Array.isArray(o.fields) ? o.fields.filter(function (f) { return typeof f === "string"; }) : [], order: typeof o.order === "string" ? o.order : "" };
  }

  /** What form.* may touch: every field the form describes (a field permissions hide is not in meta), editable when
   *  the person may change it now. o.readOnly: the whole form is read only; o.locked(name): a field locked by the
   *  workflow stage or read_only_if. A field an overlay hides from the form (0126 hidden, unless it is required
   *  without a default and so stays on the form) is there to read and hide, not to set. */
  function formShape(mm, o) {
    o = o || {};
    var out = {};
    ((mm && mm.fields) || []).forEach(function (f) {
      if (!f || !f.name) return;
      var offForm = !!f.hidden && !(f.required && f["default"] == null);
      var d = { type: f.type || "data", editable: !o.readOnly && !f.compute && !f.read_only && !offForm && !NO_EDIT[f.type] && !SYSTEM[f.name] && !(o.locked && o.locked(f.name)) };
      if (WITH_OPTIONS[f.type]) d.options = (f.options || []).map(function (x) { return x && typeof x === "object" ? x.value : x; });
      out[f.name] = d;
    });
    return { fields: out };
  }

  /** The record a script gets in the form: as the form holds it, a password "" as the server hands it to a script
   *  (0111 §2: what the person typed never reaches a script), in child rows too (models: meta.models), without the
   *  app's own decorations, keys sorted. */
  function scriptDoc(mm, rec, models) {
    function blank(m, r) {
      var out = {};
      Object.keys(r || {}).forEach(function (k) { if (k.charAt(0) !== "_") out[k] = r[k]; });
      ((m && m.fields) || []).forEach(function (f) {
        if (!f || !(f.name in out)) return;
        if (f.type === "password") out[f.name] = "";
        else if (f.type === "table" && Array.isArray(out[f.name]) && models && models[f.of]) {
          out[f.name] = out[f.name].map(function (row) { return row && typeof row === "object" ? blank(models[f.of], row) : row; });
        }
      });
      return out;
    }
    return FS.canonical(blank(mm, rec));
  }

  RA.formScripts = { createRunner: createRunner, runner: runner, available: available, runEvent: runEvent, formShape: formShape, scriptDoc: scriptDoc,
    tzOf: tzOf, seedOf: seedOf, findOpts: findOpts, WATCHDOG_GRACE_MS: WATCHDOG_GRACE_MS, MAX_ROUNDS: MAX_ROUNDS };
})(window);
