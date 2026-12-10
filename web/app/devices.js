/* Rangka end-user app: barcode scanners and weighing scales through rangka-edge on this computer (contract 0138 §5,
 * rangka-edge#10).
 *
 * rangka-edge serve runs the outlet's scanners and scales and answers, behind the print endpoint's origin and token
 * check (the same address and print token as Perangkat › Printer, one rangka-edge per computer):
 *   GET  /v1/devices                         {devices: [{name, driver, status, error, last_read_at, weight?}]}
 *   GET  /v1/devices/events?after=N&wait=S   {events: [{seq, device, kind, scan?, weight?}], next}: a long poll; without
 *                                            after it answers the newest seq at once, so old scans never replay
 *   POST /v1/devices/<scale>/read {item, set} {device, weight, line: {item, qty, uom, weight_mg}}: a fresh, settled
 *                                            weight and the sale line's qty in the item's selling unit; errors carry
 *                                            rangka-edge's own Indonesian message (weight_unstable, device_offline, ...)
 *
 * RangkaApp.edgeDevices: settings() / save(s) ({on, scale} in localStorage "rangka-devices"), connection() (the printer
 * settings' edgeUrl and edgeToken), list(), weigh(scale, item, set), watch(onEvent, {onStatus}) → stop().
 *
 * Pure helpers (test/devices.test.js): normalizeSettings, weightUnit, uomOf, soldByWeight, eventsRequest,
 * readRequest, listRequest, edgeError, nextDelay, qtyText, lineQty.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};
  var KEY = "rangka-devices";
  var WAIT = 20; // seconds of one long poll (rangka-edge waits at most 25)
  var MAX_DELAY = 15000;

  /* ================================================================ pure helpers */

  function normalizeSettings(s) {
    s = s && typeof s === "object" ? s : {};
    return { on: !!s.on, scale: typeof s.scale === "string" ? s.scale.trim().slice(0, 64) : "" };
  }

  /** Grams per unit of a selling unit that is a weight (as rangka-edge reads it: Kg, Gram, Ons), else 0. */
  function weightUnit(uom) {
    var g = { kg: 1000, kilogram: 1000, kilo: 1000, g: 1, gr: 1, gram: 1, ons: 100, hg: 100 }[String(uom || "").trim().toLowerCase()];
    return g || 0;
  }

  /** A link value as the kernel sends it: the name, or {name, title}. */
  function linkName(v) {
    if (typeof v === "string") return v;
    if (v && typeof v === "object" && typeof v.name === "string") return v.name;
    return "";
  }

  /** The item's selling unit: sales_uom, else stock_uom (the fields rangka-edge reads). */
  function uomOf(rec) {
    rec = rec || {};
    return linkName(rec.sales_uom) || linkName(rec.stock_uom);
  }

  /** Whether a catalogue item is sold by weight: its unit is Kg, Gram or Ons. */
  function soldByWeight(it) { return !!(it && weightUnit(it.uom)); }

  function auth(conn) { return { Authorization: "Bearer " + conn.edgeToken }; }

  /** The long poll: after null asks for the newest seq at once. */
  function eventsRequest(conn, after, wait) {
    var q = after === null || after === undefined ? "" : "?after=" + encodeURIComponent(after) + "&wait=" + (wait == null ? WAIT : wait);
    return { url: conn.edgeUrl + "/v1/devices/events" + q, init: { method: "GET", headers: auth(conn) } };
  }

  function listRequest(conn) {
    return { url: conn.edgeUrl + "/v1/devices", init: { method: "GET", headers: auth(conn) } };
  }

  /** The weight of one item for a sale line: set is the data set rangka-edge looks the item up in (the catalogue model). */
  function readRequest(conn, scale, item, set) {
    var body = { item: item };
    if (set) body.set = set;
    return { url: conn.edgeUrl + "/v1/devices/" + encodeURIComponent(scale) + "/read",
      init: { method: "POST", headers: Object.assign({ "Content-Type": "application/json" }, auth(conn)), body: JSON.stringify(body) } };
  }

  /** An Error from rangka-edge's answer: its own message (Indonesian) and code, or a plain one for its status. */
  function edgeError(status, body) {
    var e = body && body.error, msg = e && (e.message || e.code);
    if (!msg) msg = status === 401 ? T("Token cetak rangka-edge salah. Salin lagi dari file print-token.") :
      status === 403 ? T("rangka-edge belum mengizinkan alamat ini. Tambahkan alamat aplikasi ke origins di printers.json.") :
        T("rangka-edge menjawab {status}", { status: status });
    var err = new Error(msg);
    err.status = status; err.code = (e && e.code) || "";
    return err;
  }

  /** The wait before the next try after a failure: 1 s, doubling to 15 s. */
  function nextDelay(d) { return Math.min(MAX_DELAY, d ? d * 2 : 1000); }

  /** The qty of mg milligrams in a weight unit, as rangka-edge computes it: whole grams (half up), then Kg with 3
   *  decimals, Ons with 2, Gram whole; 0 for a unit that is not a weight. */
  function lineQty(mg, uom) {
    var per = weightUnit(uom), g = Math.floor((Number(mg) + 500) / 1000);
    if (!per || !(g > 0)) return 0;
    var dec = String(per).length - 1, whole = Math.floor(g / per), frac = g % per;
    return dec ? Number(whole + "." + String(frac + per).slice(1)) : whole;
  }

  /** A weighed qty as the cashier reads it: 1,234 Kg. */
  function qtyText(qty, uom) {
    var n = String(qty).replace(".", ",");
    return uom ? n + " " + uom : n;
  }

  RA.devicesPure = { normalizeSettings: normalizeSettings, weightUnit: weightUnit, uomOf: uomOf, soldByWeight: soldByWeight, eventsRequest: eventsRequest,
    readRequest: readRequest, listRequest: listRequest, edgeError: edgeError, nextDelay: nextDelay, qtyText: qtyText, lineQty: lineQty };

  /* ================================================================ the edge, from the browser */

  function load() {
    try { return normalizeSettings(JSON.parse(global.localStorage.getItem(KEY) || "null")); } catch (e) { return normalizeSettings(null); }
  }
  function save(s) {
    var n = normalizeSettings(s);
    try { global.localStorage.setItem(KEY, JSON.stringify(n)); } catch (e) { /* private window: this page only */ }
    return n;
  }
  function connection() {
    var p = RA.printer ? RA.printer.settings() : (RA.printerPure ? RA.printerPure.normalizeSettings(null) : { edgeUrl: "http://127.0.0.1:9180", edgeToken: "" });
    return { edgeUrl: p.edgeUrl, edgeToken: p.edgeToken };
  }

  function call(fetchFn, r) {
    var conn = connection();
    if (!conn.edgeToken) return Promise.reject(new Error(T("Token cetak rangka-edge belum diisi")));
    return fetchFn(r.url, r.init).then(function (res) {
      return res.text().then(function (t) {
        var b = null;
        try { b = t ? JSON.parse(t) : null; } catch (e) { b = null; }
        if (!res.ok) throw edgeError(res.status, b);
        return b || {};
      });
    }, function (e) {
      if (e && e.name === "AbortError") throw e;
      var err = new Error(T("rangka-edge tidak menjawab di {url}", { url: conn.edgeUrl }));
      err.status = 0; err.code = "network";
      throw err;
    });
  }
  function fetcher(opts) { return (opts && opts.fetch) || (global.fetch && global.fetch.bind(global)); }

  RA.edgeDevices = {
    settings: load,
    save: save,
    connection: connection,
    /** The devices rangka-edge runs: [{name, driver, status, error, last_read_at, weight?}]. */
    list: function (opts) {
      return call(fetcher(opts), listRequest(connection())).then(function (b) { return b.devices || []; });
    },
    /**
     * A settled weight of item on scale, as the sale line: {item, qty (a number), uom, weight_mg}. rangka-edge reads the
     * item's unit from its pulled data (set); when it has not pulled the item yet (data_not_pulled, item_not_found)
     * and opts.uom is a weight unit, the weight alone is read and the qty computed here the same way.
     */
    weigh: function (scale, item, set, opts) {
      opts = opts || {};
      if (!scale) return Promise.reject(new Error(T("Pilih timbangan dulu di Pengaturan perangkat.")));
      var f = fetcher(opts);
      function line(b) {
        var l = b.line || {}, qty = Number(l.qty);
        if (!(qty > 0)) throw new Error(T("Timbangan tidak memberi jumlah untuk barang ini."));
        return { item: l.item || item, qty: qty, uom: l.uom || "", weight_mg: l.weight_mg };
      }
      return call(f, readRequest(connection(), scale, item, set)).then(line, function (e) {
        if (!(e && (e.code === "data_not_pulled" || e.code === "item_not_found") && weightUnit(opts.uom))) throw e;
        var r = readRequest(connection(), scale, "", "");
        r.init.body = "{}";
        return call(f, r).then(function (b) {
          var mg = b.weight && b.weight.mg, qty = lineQty(mg, opts.uom);
          if (!qty) throw new Error(T("Berat terlalu kecil untuk satuan {uom}.", { uom: opts.uom }));
          return { item: item, qty: qty, uom: opts.uom, weight_mg: mg };
        });
      });
    },
    /**
     * Follows rangka-edge's scans and weights: onEvent(event) for each event after the moment it starts. A failure
     * waits (1 s doubling to 15 s) and tries again; onStatus("ok" | "error", err) says how it goes. Returns stop().
     */
    watch: function (onEvent, opts) {
      opts = opts || {};
      var f = fetcher(opts), stopped = false, after = null, delay = 0, timer = null, ctrl = null, state = "";
      function status(s, err) { if (s !== state || err) { state = s; if (opts.onStatus) opts.onStatus(s, err); } }
      function loop() {
        if (stopped) return;
        ctrl = global.AbortController ? new global.AbortController() : null;
        var r = eventsRequest(connection(), after, opts.wait);
        if (ctrl) r.init.signal = ctrl.signal;
        call(f, r).then(function (b) {
          if (stopped) return;
          delay = 0; status("ok");
          if (after !== null) (b.events || []).forEach(function (ev) { try { onEvent(ev); } catch (e) { /* a screen's fault stays there */ } });
          if (typeof b.next === "number") after = b.next;
          loop();
        }, function (e) {
          if (stopped) return;
          delay = nextDelay(delay); status("error", e);
          timer = setTimeout(loop, delay);
        });
      }
      loop();
      return function () { stopped = true; if (ctrl) ctrl.abort(); if (timer) clearTimeout(timer); };
    }
  };
})(typeof window !== "undefined" ? window : self);
