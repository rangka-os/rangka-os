/* Rangka Console data adapter (CONTRACTS.md v0.1).
 *
 *   var api = RangkaConsoleAPI({ baseUrl: "" });
 *   api.connect().then(function (info) { info.mode === "kernel" | "demo" });
 *
 * Speaks the kernel's REST contract (/api/v1). When the page has ?demo=1, or the kernel cannot be reached (network
 * error, timeout, 404, or a non-JSON answer from a static file server), it switches to an in-memory demo backend
 * built from window.RANGKA_CONSOLE_DEMO (demo-data.js) that serves the same shapes, runs change-set transitions with
 * the same rules (approve only from previewed, high risk owner-only → 403 owner_required) and emits SSE-like events.
 *
 * Every method returns a Promise. Errors reject with ApiError {status, code, message, body, errors, warnings}:
 * non-422 bodies are {error:{code,message}}; 422 bodies are {errors:[{field?,rule?,code,message}], warnings, needs_force?}.
 */
(function (global) {
  "use strict";

  var TRANSITIONS = {
    // action: [allowed from-statuses, resulting status]
    validate: [["draft", "proposed", "invalid", "validated"], "validated"],
    preview: [["validated", "previewed"], "previewed"],
    approve: [["previewed"], "approved"],
    reject: [["draft", "proposed", "validated", "invalid", "previewed", "approved"], "rejected"],
    apply: [["approved"], "applied"],
    revert: [["applied"], "reverted"]
  };

  function ApiError(status, code, message, body) {
    var e = new Error(message || code || "Permintaan gagal");
    e.name = "ApiError"; e.status = status; e.code = code; e.body = body;
    if (body && body.errors) { e.errors = body.errors; e.warnings = body.warnings || []; e.needsForce = !!body.needs_force; }
    return e;
  }

  function clone(x) { return x == null ? x : JSON.parse(JSON.stringify(x)); }
  function list(x) { return Array.isArray(x) ? x : x && Array.isArray(x.data) ? x.data : []; }

  /* ---------- shared helpers (also used by the Console) */

  /** Layer of a change-set path (CONTRACTS.md: Layers; overlays are layer 4). */
  function layerOf(path) {
    if (path === "system.rk") return 2;
    if (/^connectors\//.test(path)) return 3;
    if (/^(features|config)\.rk$/.test(path) || /^(custom|mappings|scripts)\//.test(path)) return 4;
    if (/^(apps|modules)\//.test(path) || path === "rangka.lock") return 5;
    return 6;
  }

  /** Normalise /auth/me ({user:{…}, approver, human}) and older flat shapes to {id,email,name,org,roles,approver}. */
  function normMe(m) {
    if (!m) return { roles: [] };
    var u = m.user || m;
    return { id: u.id, email: u.email, name: u.full_name || u.name || u.email, org: u.org, roles: u.roles || [], approver: m.approver, via: m.via, human: m.human !== false };
  }

  /** Risk per decision 3 and the v0.1 implementation notes. `files` maps path → current parsed (to tell new from existing). */
  function computeRisk(ops, meta, exists) {
    var order = { low: 0, medium: 1, high: 2 }, risk = "low";
    function up(r) { if (order[r] > order[risk]) risk = r; }
    function has(p) { return typeof exists === "function" ? exists(p) : !!(exists && exists[p]); }
    function moneyField(f) { return f && (f.money === true || f.stock === true || (f.type === "currency" && f.money !== false)); }
    (ops || []).forEach(function (op) {
      var p = op.path || "", m;
      if (op.op === "delete") return up("high");
      if (p === "system.rk" || /\/roles\//.test(p)) return up("high");
      if (/^((apps|modules)\/[a-z0-9_]+\/)?scripts\/[a-z0-9_]+\.(rk|js)$/.test(p)) return up("high"); // contract 0108 §2: every script change
      if (p === "features.rk") return up("medium");
      if (/^connectors\//.test(p)) return up("medium");
      if (/^mappings\//.test(p)) { // contract 0081 §4: medium, high when a money or stock field is mapped
        var mm = /^target:\s*(\w+)/m.exec(op.content || ""), tm = mm && meta && meta.models && meta.models[mm[1]];
        return up(tm && (tm.fields || []).some(function (f) { return moneyField(f) && new RegExp("^  " + f.name + ":", "m").test(op.content || ""); }) ? "high" : "medium");
      }
      // a flow with an emit step sends its values out through the outbound webhooks (contract 0092 §11)
      if (/(^|\/)flows\//.test(p) && (/(^|\n)\s*-?\s*emit:/.test(op.content || "") || /"emit"/.test(JSON.stringify(op.patch || [])))) return up("high");
      if (p === "config.rk") {
        var c = op.content || "", pt = JSON.stringify(op.patch || []);
        if (/^(tax|ai):/m.test(c) || /"\/(tax|ai)/.test(pt)) return up("high");
        if (op.patch && (op.patch || []).every(function (x) { return /^\/(theme|layout|locale)\b/.test(x.path); })) return up("low");
        return up(op.op === "replace" ? "high" : "medium");
      }
      if ((m = /^custom\/([a-z0-9_]+)\.rk$/.exec(p))) {
        var model = meta && meta.models && meta.models[m[1]], body = op.content || JSON.stringify(op.patch || []);
        if (/type:\s*currency|money:\s*true|stock:\s*true|"type":"currency"|"money":true|"stock":true/.test(body)) return up("high");
        if (op.op === "patch" && (op.patch || []).some(function (x) { return x.op === "remove" && /^\/fields/.test(x.path); })) return up("high");
        if (model && model.is_submittable && has(p) && op.op !== "create" && /fields/.test(body)) return up("high");
        if (!/fields:|rules:|"\/fields|"\/rules/.test(body)) return up("low"); // views only
        return up("medium");
      }
      if (/^apps\//.test(p)) {
        if (has(p)) return up("high");                          // editing an existing app file
        if (/\/dashboards\//.test(p)) return up("low");
        if (/\/models\//.test(p) && /type:\s*currency|money:\s*true|stock:\s*true/.test(op.content || "")) return up("high");
        return up("medium");
      }
      up("low"); // themes, layouts
    });
    return risk;
  }

  /** Line diff (LCS). Returns [{t: " "|"+"|"-", a, b, text}] with 1-based line numbers on each side. */
  function diffLines(before, after) {
    var A = before ? before.replace(/\n$/, "").split("\n") : [], B = after ? after.replace(/\n$/, "").split("\n") : [];
    var n = A.length, m = B.length, i, j, L = new Array(n + 1);
    for (i = 0; i <= n; i++) L[i] = new Int32Array(m + 1);
    for (i = n - 1; i >= 0; i--) for (j = m - 1; j >= 0; j--) L[i][j] = A[i] === B[j] ? L[i + 1][j + 1] + 1 : Math.max(L[i + 1][j], L[i][j + 1]);
    var out = []; i = 0; j = 0;
    while (i < n && j < m) {
      if (A[i] === B[j]) { out.push({ t: " ", a: i + 1, b: j + 1, text: A[i] }); i++; j++; }
      else if (L[i + 1][j] >= L[i][j + 1]) { out.push({ t: "-", a: i + 1, b: null, text: A[i] }); i++; }
      else { out.push({ t: "+", a: null, b: j + 1, text: B[j] }); j++; }
    }
    while (i < n) { out.push({ t: "-", a: i + 1, b: null, text: A[i] }); i++; }
    while (j < m) { out.push({ t: "+", a: null, b: j + 1, text: B[j] }); j++; }
    return out;
  }

  /* ---------- decision 12: dark derivation (port of rangka_validate.derive_dark; same floors as the kernel) */
  var CONTRAST_PAIRS = [["ink", "surface", 4.5], ["ink-2", "surface", 4.5], ["muted", "surface", 4.5], ["link", "surface", 4.5], ["selected-ink", "selected", 4.5], ["primary-ink", "primary", 4.5]]
    .concat(["ok", "warn", "bad", "info", "discovery"].map(function (s) { return [s, s + "-tint", 4.5]; }))
    .concat([["primary", "surface", 3], ["brand", "surface", 3], ["focus", "surface", 3]])
    .concat([1, 2, 3, 4, 5, 6].map(function (i) { return ["chart-" + i, "surface", 3]; }));
  function pmod(a, b) { return a - Math.floor(a / b) * b; } // Python float %
  function rgbToHls(r, g, b) {
    var mx = Math.max(r, g, b), mn = Math.min(r, g, b), sum = mx + mn, rng = mx - mn, l = sum / 2, s, h;
    if (mx === mn) return [0, l, 0];
    s = l <= 0.5 ? rng / sum : rng / (2 - mx - mn);
    var rc = (mx - r) / rng, gc = (mx - g) / rng, bc = (mx - b) / rng;
    h = r === mx ? bc - gc : g === mx ? 2 + rc - bc : 4 + gc - rc;
    return [pmod(h / 6, 1), l, s];
  }
  function _v(m1, m2, hue) { hue = pmod(hue, 1); if (hue < 1 / 6) return m1 + (m2 - m1) * hue * 6; if (hue < 0.5) return m2; if (hue < 2 / 3) return m1 + (m2 - m1) * (2 / 3 - hue) * 6; return m1; }
  function hlsToRgb(h, l, s) { if (s === 0) return [l, l, l]; var m2 = l <= 0.5 ? l * (1 + s) : l + s - l * s, m1 = 2 * l - m2; return [_v(m1, m2, h + 1 / 3), _v(m1, m2, h), _v(m1, m2, h - 1 / 3)]; }
  function isHex(v) { return typeof v === "string" && /^#[0-9a-fA-F]{6}$/.test(v); }
  function toRgb(x) { return [1, 3, 5].map(function (i) { return parseInt(x.substr(i, 2), 16) / 255; }); }
  function toHex(rgb) { return "#" + rgb.map(function (x) { var v = Math.floor(Math.min(Math.max(x, 0), 1) * 255 + 0.5); return (v < 16 ? "0" : "") + v.toString(16); }).join(""); }
  function lum(x) { return toRgb(x).reduce(function (s, c, i) { return s + [0.2126, 0.7152, 0.0722][i] * (c <= 0.03928 ? c / 12.92 : Math.pow((c + 0.055) / 1.055, 2.4)); }, 0); }
  function contrast(a, b) { var la = lum(a), lb = lum(b); return (Math.max(la, lb) + 0.05) / (Math.min(la, lb) + 0.05); }
  function deriveDark(name, light, darkTokens) {
    var hls = rgbToHls.apply(null, toRgb(light)), h = hls[0], l = hls[1], s = hls[2];
    var bg = name === "selected" || /-tint$/.test(name), base = bg ? (100 - l * 100 * 0.6) / 100 : Math.min(l + 0.15, 1);
    var out = toHex(hlsToRgb(h, base, s));
    CONTRAST_PAIRS.forEach(function (pr) {
      var k = 0;
      if (name === pr[0] && isHex(darkTokens[pr[1]])) { while (contrast(out, darkTokens[pr[1]]) < pr[2] && base + k / 100 <= 1) { out = toHex(hlsToRgb(h, Math.min(base + k / 100, 1), s)); k++; } }
      else if (name === pr[1] && isHex(darkTokens[pr[0]])) { while (contrast(out, darkTokens[pr[0]]) < pr[2] && base - k / 100 >= 0) { out = toHex(hlsToRgb(h, Math.max(base - k / 100, 0), s)); k++; } }
    });
    return out;
  }
  /** {light, dark, overrides} for a theme's `color` map over base tokens (rangka_validate.theme_colours). */
  function themeColours(color, base) {
    var light = clone(base.light), dark = clone(base.dark), over = {};
    Object.keys(color || {}).forEach(function (k) { var v = color[k]; if (typeof v === "string") light[k] = v; else if (v && v.light) { light[k] = v.light; if (v.dark) dark[k] = v.dark; } });
    Object.keys(color || {}).forEach(function (k) {
      var v = color[k], lv = typeof v === "string" ? v : v && v.light, dv = v && typeof v === "object" ? v.dark : null;
      if (!isHex(lv)) return;
      var derived = !dv; if (derived) { dv = deriveDark(k, lv, dark); dark[k] = dv; }
      over[k] = { light: lv, dark: dv, dark_derived: derived };
    });
    return { light: light, dark: dark, overrides: over };
  }

  /** Merge a company overlay onto an app model, as the kernel does (fields, rules, views.form/list add). */
  function mergeOverlay(model, ov, path) {
    var m = clone(model), names = {};
    (m.fields || []).forEach(function (f) { names[f.name] = 1; });
    m.fields = (m.fields || []).concat((ov.fields || []).filter(function (f) { return !names[f.name]; }));
    m.rules = (m.rules || []).concat(ov.rules || []);
    var views = m.views = m.views || {};
    (((ov.views || {}).form || {}).add || []).forEach(function (ad) {
      var lay = ((views.form = views.form || {}).layout = views.form.layout || []), placed = false;
      lay.some(function (sec) { return (sec.columns || []).concat(sec.fields ? [sec.fields] : []).some(function (col) { var i = col.indexOf(ad.after); if (i >= 0) { col.splice(i + 1, 0, ad.field); placed = true; } return placed; }); });
      if (!placed && lay.length) { var last = lay[lay.length - 1]; (last.columns ? last.columns[last.columns.length - 1] : (last.fields = last.fields || [])).push(ad.field); }
    });
    (((ov.views || {}).list || {}).add || []).forEach(function (ad) {
      var cols = (views.list || {}).columns; if (!cols) return;
      var i = cols.indexOf(ad.after); cols.splice(i >= 0 ? i + 1 : cols.length, 0, ad.field);
    });
    m.overlay = path;
    return m;
  }

  /* ---------- demo backend: the same shapes, in memory */

  var TIME_KEYS = /(^at$|_at$|^next_run$|^last_run$)/;
  var NO_REBASE = { parsed: 1, parsed_before: 1, parsed_after: 1, meta: 1 };
  function rebase(obj, shift) {
    if (Array.isArray(obj)) { obj.forEach(function (x) { rebase(x, shift); }); return obj; }
    if (obj && typeof obj === "object") Object.keys(obj).forEach(function (k) {
      var v = obj[k];
      if (typeof v === "string" && TIME_KEYS.test(k) && /^\d{4}-\d\d-\d\dT/.test(v)) obj[k] = new Date(Date.parse(v) + shift).toISOString().replace(/\.\d{3}Z$/, "Z");
      else if (v && typeof v === "object" && !NO_REBASE[k]) rebase(v, shift);
    });
    return obj;
  }

  /* ---------- connector field mappings (contract 0081) */

  /** A YAML scalar for a .rk file (strict YAML: plain only when it cannot be read as anything but text). */
  function yamlScalar(v) {
    if (typeof v === "number" || typeof v === "boolean") return String(v);
    var t = v == null ? "" : String(v);
    if (/^[A-Za-z_][A-Za-z0-9_.]*$/.test(t) && !/^(true|false|null|yes|no|on|off|y|n)$/i.test(t)) return t;
    if (t.indexOf("'") < 0 && !/[\n\\]/.test(t)) return "'" + t + "'";
    return JSON.stringify(t);
  }
  function yamlLabel(l) {
    var keys = Object.keys(l || {}).filter(function (k) { return l[k] != null && l[k] !== ""; });
    return "{" + keys.map(function (k) { return k + ": " + yamlScalar(l[k]); }).join(", ") + "}";
  }
  /** The comment lines at the top of a .rk text (after the $schema line, before the first key): kept on a rewrite. */
  function leadingComments(text) {
    var out = [], lines = String(text || "").split("\n");
    for (var i = 0; i < lines.length; i++) {
      var l = lines[i];
      if (/^#\s*yaml-language-server:/.test(l)) continue;
      if (/^#/.test(l) || (l.trim() === "" && out.length)) { out.push(l); continue; }
      break;
    }
    while (out.length && out[out.length - 1].trim() === "") out.pop();
    return out;
  }
  /** The text of mappings/<name>.rk for a mapping object {name, label, description, source, target, key, fields}.
   *  opts.comments: comment lines to keep under the $schema line (the file's own header). */
  function mappingText(m, opts) {
    var out = ["# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/mapping.json"].concat((opts && opts.comments) || []).concat(["name: " + m.name]);
    if (m.label && Object.keys(m.label).length) out.push("label: " + yamlLabel(typeof m.label === "string" ? { id: m.label } : m.label));
    if (m.description && Object.keys(m.description).length) out.push("description: " + yamlLabel(typeof m.description === "string" ? { id: m.description } : m.description));
    var src = m.source || {};
    out.push("source: {connector: " + src.connector + (src.trigger ? ", trigger: " + src.trigger : ", action: " + src.action) + "}");
    out.push("target: " + m.target);
    if (m.key) out.push("key: " + m.key);
    out.push("fields:");
    Object.keys(m.fields || {}).forEach(function (k) {
      var v = m.fields[k];
      if (v && typeof v === "object") {
        out.push("  " + k + ":", "    from: " + yamlScalar(v.from));
        out.push("    values: {" + Object.keys(v.values || {}).map(function (x) { return yamlScalar(x) + ": " + yamlScalar(v.values[x]); }).join(", ") + "}");
        if (v["default"] != null && v["default"] !== "") out.push("    default: " + yamlScalar(v["default"]));
      } else out.push("  " + k + ": " + yamlScalar(v));
    });
    return out.join("\n") + "\n";
  }

  /* Demo mappings: the real kernel serves GET /api/v1/mappings from mappings/*.rk files. */
  var DEMO_MAPPINGS = [
    { name: "hubspot_deal", label: { id: "Deal HubSpot jadi peluang" }, description: { id: "Deal yang berubah di HubSpot masuk sebagai peluang; tahapnya diterjemahkan." }, app: "pipeline",
      header: ["# HubSpot deal_modified ke peluang (modul pipeline). Tahap HubSpot per pipeline: cek di Settings > Objects > Deals."], file: "modules/pipeline/mappings/hubspot_deal.rk",
      source: { connector: "hubspot", trigger: "deal_modified" }, connector_label: { id: "HubSpot CRM" }, target: "deal", key: "contact_person",
      source_fields: ["deal_ref", "hubspot_id", "modified_at", "archived", "deal_name", "amount", "stage", "pipeline", "close_date", "probability", "lost_reason", "owner_id"],
      fields: { contact_person: "source.hubspot_id", customer: "'CUST-0012'", deal_name: "source.deal_name", value: "source.amount", expected_close: "source.close_date", lost_reason: "source.lost_reason",
        stage: { from: "source.stage", values: { appointmentscheduled: "qualified", presentationscheduled: "proposal", contractsent: "negotiation", closedwon: "won", closedlost: "lost" }, "default": "prospect" } },
      used_by: [], sample: { at: "2026-10-30T01:40:00Z", event: { deal_ref: "1902:2026-10-30T01:40:00Z", hubspot_id: "1902", modified_at: "2026-10-30T01:40:00Z", archived: false,
        deal_name: "Kopi susu untuk kantor Sudirman", amount: "4500000", stage: "contractsent", pipeline: "default", close_date: "2026-11-20", probability: "0.8", lost_reason: null, owner_id: "77" } } },
    { name: "whatsapp_lead", label: { id: "Chat WhatsApp jadi lead" }, app: "pipeline", file: "modules/pipeline/mappings/whatsapp_lead.rk",
      source: { connector: "whatsapp_business", trigger: "message_received" }, target: "lead", key: "phone",
      source_fields: ["message_id", "from", "text", "profile_name", "at"],
      fields: { phone: "source.from", lead_name: "source.profile_name", notes: "source.text", source: "'whatsapp'" },
      used_by: [], sample: null }
  ];
  function demoEval(expr, src) {
    var e = String(expr).trim(), m;
    if ((m = /^source\.([A-Za-z_]\w*)$/.exec(e))) return { v: src[m[1]] == null ? null : src[m[1]] };
    if ((m = /^'([^'\\]*)'$/.exec(e) || /^"([^"\\]*)"$/.exec(e))) return { v: m[1] };
    if (/^-?\d+(\.\d+)?$/.test(e)) return { v: Number(e) };
    if (e === "true" || e === "false") return { v: e === "true" };
    return { err: "Mode demo hanya menghitung source.<kolom> dan nilai tetap; ekspresi ini dihitung kernel" };
  }

  function DemoBackend(seed, opts) {
    if (!seed) throw ApiError(0, "no_demo_data", "demo-data.js belum dimuat. Jalankan python3 build_demo.py.");
    var db = clone(seed), shift = Date.now() - Date.parse(seed.now), started = Date.now(), listeners = [], timer = null, tick = 0, seq = 0;
    var latency = opts && opts.latency != null ? opts.latency : 140;
    ["status", "jobs", "audit", "changesets", "orgs", "members", "packages"].forEach(function (k) { rebase(db[k], shift); });
    db.role = "owner";

    var SECRETS_FORBIDDEN = "Kunci penghubung hanya bisa diatur oleh pemilik atau peran yang diberi izin connector_auth";
    var HEALTH_FORBIDDEN = "Kesehatan penghubung hanya bisa dilihat oleh pemilik atau peran yang diberi izin connector_auth";
    /** A health answer shaped like GET /connectors/{c}/health (contract 0080 §2), from the simulated status counts. */
    function demoHealth(name, detail) {
      var st = (db.status.connectors || []).filter(function (x) { return x.name === name; })[0], cat = demoConnector(name), m = (db.meta.connectors || {})[name] || {};
      var installed = !!st || !!(cat && cat.installed), calls = st ? st.calls_24h : 0, errs = st ? st.errors_24h : 0;
      var missing = !!cat && (cat.auth || []).some(function (f) { return f.required && !f.set; });
      var state = "healthy", reason = calls || errs ? "ok" : "idle";
      if (!installed) { state = "disabled"; reason = "not_installed"; }
      else if (missing && !calls) { state = "not_configured"; reason = "keys_missing"; } // the demo site binds its keys in system.rk
      else if (st && st.ok === false) { state = "failing"; reason = "errors"; }
      else if (errs) { state = "degraded"; reason = "rate_limited"; }
      var at = st && st.last_event_at, errAt = at && new Date(Date.parse(at) - 40 * 60000).toISOString().replace(/\.\d{3}Z$/, "Z");
      var err = errs ? { at: errAt, code: "call_failed", action: "send_template", status: 429, message: "send_template: HTTP 429: too many requests" } : null;
      function win(n, e) { return { calls: n, errors: e, error_rate: n + e ? e / (n + e) : null, rate_limited: e, p50_ms: n ? 240 : null, p95_ms: n ? 910 : null }; }
      var h = { connector: name, label: m.label || (cat && cat.label) || null, installed: installed, state: state, reason: reason,
        last_success_at: at || null, last_error: err, window_24h: win(calls, errs), window_7d: win(calls * 7, errs * 3),
        webhooks: (m.triggers || []).length ? { received_24h: st ? st.events_24h : 0, refused_24h: errs ? 1 : 0, last_at: at || null } : null,
        polls: [], quota: name === "whatsapp_business" ? { rate: "80/s per phone number", note: { id: "Pesan template di luar jendela 24 jam dikenai biaya oleh Meta" },
          limit: { count: 80, per: "second" }, used_peak_24h: 3, near: false } : null,
        queue: { pending: installed ? 1 : 0, failed_7d: errs } };
      if (detail) h.recent_errors = err ? [err, { at: errAt, code: "webhook_refused", trigger: "message_received", message: "message_received: webhook refused (signature mismatch)" }] : [];
      return h;
    }
    function demoConnector(name) { return ((db.catalogue || {}).connectors || []).filter(function (c) { return c.name === name; })[0] || null; }
    function demoConnectorState(c) {
      if (!c.installed || c.state === "error") return;
      c.state = (c.auth || []).some(function (f) { return f.required && !f.set; }) || (c.consent && !c.consent.connected) ? "needs_auth" : "ready"; // contract 0090 §2
    }
    var SSO_FORBIDDEN = "Hanya pemilik usaha yang bisa mengatur SSO, lewat browser.";
    var DEMO_CERT = "-----BEGIN CERTIFICATE-----\nMIIC (contoh sertifikat penyedia, mode demo)\n-----END CERTIFICATE-----\n";
    function newSSOState() {
      return { saved: false, tokens: [], settings: { org: "kopi-senja", enabled: false, label: "", idp_entity_id: "", idp_sso_url: "", idp_certs: [], metadata_url: "", attr_email: "", attr_name: "", attr_groups: "",
        role_map: [], jit: false, jit_role: "", domains: [], sso_required: false, scim_role: "" } };
    }
    var ssoState = newSSOState();
    function newLDAPState() {
      return { saved: false, settings: { org: "kopi-senja", enabled: false, label: "", url: "", start_tls: false, ca_cert: "", bind_dn: "", user_base: "", user_attr: "uid",
        user_filter: "", attr_id: "", attr_email: "mail", attr_name: "", attr_groups: "memberOf", group_base: "", nested: false, role_map: [], require_group: false,
        jit: false, jit_role: "", domains: [], required: false, bind_password_set: false } };
    }
    var ldapState = newLDAPState();
    function ldapView() {
      return { saved: ldapState.saved, settings: ldapState.settings, plaintext_allowed: false, login_url: "/auth/ldap/kopi-senja/login",
        roles: [{ name: "sales_manager", label: "Manajer sales" }, { name: "sales_rep", label: "Sales" }] };
    }
    function ssoView() {
      var b = "https://kopisenja.contoh.example", o = "kopi-senja";
      return { saved: ssoState.saved, settings: ssoState.settings,
        sp: { entity_id: b + "/auth/saml/" + o + "/metadata", acs_url: b + "/auth/saml/" + o + "/acs", metadata_url: b + "/auth/saml/" + o + "/metadata", login_url: b + "/auth/saml/" + o + "/login",
          certificate: ssoState.saved ? "-----BEGIN CERTIFICATE-----\nMIIC (sertifikat SP usaha ini, mode demo)\n-----END CERTIFICATE-----\n" : "", certificate_regenerated_at: null },
        scim: { url: b + "/scim/v2", tokens: ssoState.tokens },
        roles: [{ name: "sales_manager", label: "Manajer sales" }, { name: "sales_rep", label: "Sales" }] };
    }
    function nowIso() { return new Date().toISOString().replace(/\.\d{3}Z$/, "Z"); }
    function reply(v) { return new Promise(function (res) { setTimeout(function () { res(clone(v)); }, latency + Math.random() * latency * 0.6); }); }
    function fail(status, code, message, extra) { var body = Object.assign({ error: { code: code, message: message } }, extra || {}); return new Promise(function (_, rej) { setTimeout(function () { rej(ApiError(status, code, message, body)); }, latency); }); }
    /** The demo site's scripts (contract 0108): one validate shared with the form, one api and one schedule, with runs. */
    function demoScripts() {
      if (db.scripts) return db.scripts;
      var t0 = Date.now(), at = function (min) { return new Date(t0 - min * 60000).toISOString().replace(/\.\d{3}Z$/, "Z"); };
      db.scripts = [
        { name: "cek_tanggal_kirim", label: { id: "Tanggal kirim sesudah tanggal pesan" }, unit: "site", model: "deal", on: "validate", runs: ["form", "server"],
          limits: { CPUMs: 200, MemoryMB: 16, Calls: 50, Rows: 2000 }, version: "9f2c4b7e1a0d3c5e8b6a4f2d1c0e9b8a7f6e5d4c3b2a1f0e9d8c7b6a5f4e3d2c", file: "scripts/cek_tanggal_kirim.rk",
          disabled: null, stats: { last_run_at: at(4), last_outcome: "ok", runs: 128, failures: 2 },
          manifest: { script: "cek_tanggal_kirim", model: "deal", on: "validate", runs: ["form", "server"] },
          code: "function validate(doc, ctx) {\n  if (doc.close_date && doc.close_date < rk.now().slice(0, 10) && !rk.get(\"customer\", doc.customer).vip) {\n    return { error: \"Perkiraan closing harus sesudah hari ini.\", field: \"close_date\" };\n  }\n}\n",
          runs_log: [
            { id: 903, script: "cek_tanggal_kirim", trigger: "event", event: "validate", model: "deal", record: "DEAL-00042", actor: "rina@kopisenja.id", run_id: "run_4f1a9c2b7d3e5a60", started_at: at(4), cpu_us: 1840, memory_bytes: 1048576, calls: 2, outcome: "ok" },
            { id: 902, script: "cek_tanggal_kirim", trigger: "event", event: "validate", model: "deal", record: "DEAL-00041", actor: "budi@kopisenja.id", run_id: "run_0c7e2a9b4f1d6e83", started_at: at(31), cpu_us: 201400, memory_bytes: 1048576, calls: 1, outcome: "limit", error: "script_limit cpu" },
            { id: 899, script: "cek_tanggal_kirim", trigger: "event", event: "validate", model: "deal", record: "DEAL-00039", actor: "rina@kopisenja.id", run_id: "run_7b3d9e1f5a2c8b40", started_at: at(95), cpu_us: 2120, memory_bytes: 1048576, calls: 3, outcome: "failed", error: "Cannot read properties of null (reading 'vip')", line: 2, log: "pelanggan CUST-0099 tidak terbaca" }] },
        { name: "rekap_penjualan", label: { id: "Rekap penjualan untuk kasir" }, unit: "site", on: "api", runs: ["server"], run_as: "sales_manager", path: "/api/v1/m/rekap_penjualan", callers: ["owner", "sales_manager"],
          limits: { CPUMs: 2000, MemoryMB: 32, Calls: 200, Rows: 10000 }, version: "1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90a", file: "scripts/rekap_penjualan.rk",
          disabled: null, stats: { last_run_at: at(12), last_outcome: "ok", runs: 40, failures: 0 },
          manifest: { script: "rekap_penjualan", on: "api", run_as: "sales_manager" },
          code: "function api(body, ctx) {\n  const rows = rk.find(\"sales_invoice\", \"docstatus == 1\", { fields: [\"grand_total\"], limit: 200 });\n  rk.log(\"faktur \" + rows.length);\n  return { total: rows.reduce((s, r) => s + r.grand_total, 0) };\n}\n",
          runs_log: [{ id: 901, script: "rekap_penjualan", trigger: "api", event: "api", caller: "ceo@saga.co.id", actor: "script:rekap_penjualan (run_as sales_manager)", run_id: "run_2d8f0b6a3c9e1f47", started_at: at(12), cpu_us: 9300, memory_bytes: 2097152, calls: 2, outcome: "ok", log: "faktur 37" }] },
        { name: "pengingat_tempo", label: { id: "Pengingat faktur jatuh tempo" }, unit: "site", on: "schedule", runs: ["server"], run_as: "sales_manager", schedule: "0 7 * * *",
          limits: { CPUMs: 10000, MemoryMB: 64, Calls: 1000, Rows: 50000 }, version: "aa11bb22cc33dd44ee55ff66aa77bb88cc99dd00ee11ff22aa33bb44cc55dd66", file: "scripts/pengingat_tempo.rk",
          disabled: { disabled_at: at(600), disabled_by: "ceo@saga.co.id", version: "aa11bb22cc33dd44ee55ff66aa77bb88cc99dd00ee11ff22aa33bb44cc55dd66" }, stats: { last_run_at: at(1500), last_outcome: "failed", runs: 9, failures: 6 },
          manifest: { script: "pengingat_tempo", on: "schedule", run_as: "sales_manager", schedule: "0 7 * * *" },
          code: "function schedule(_, ctx) {\n  for (const inv of rk.find(\"sales_invoice\", \"docstatus == 1 && paid_amount < grand_total\", { limit: 200 })) {\n    rk.notify(\"sales_manager\", \"Jatuh tempo\", inv.name);\n  }\n}\n",
          runs_log: [{ id: 700, script: "pengingat_tempo", trigger: "schedule", event: "schedule", actor: "script:pengingat_tempo (run_as sales_manager)", run_id: "job_1201", started_at: at(1500), cpu_us: 3100, memory_bytes: 4194304, calls: 21, outcome: "failed", error: "rk.notify: at most 20 notices per run" }] }];
      return db.scripts;
    }
    function emit(event, data) { listeners.forEach(function (l) { if (!l.models || event !== "record" || l.models.indexOf(data.model) >= 0) l.fn({ event: event, data: data, at: nowIso() }); }); }
    function me() {
      var u = clone(db.me.user), owner = db.role === "owner";
      if (!owner) { u.email = "rina@kopisenja.id"; u.full_name = "Rina Wulandari"; u.id = 2; u.record = "USR-002"; }
      u.roles = [db.role];
      return { user: u, via: "session", approver: owner || approvers().indexOf(db.role) >= 0, human: true };
    }
    function approvers() { return ((((db.meta.site || {}).config || {}).ai || {}).approvers) || ["owner"]; }
    function audit(actor, kind, target, summary, org) { db.audit.unshift({ at: nowIso(), actor: actor, kind: kind, target: target, summary: summary, org: org || null }); }
    function publicCs(cs) { var c = clone(cs); delete c._sim; return c; }
    function findCs(id) { return db.changesets.filter(function (c) { return c.id === id; })[0]; }

    function remergeModel(name) {
      var base = (db.app_models || {})[name]; if (!base) return;
      var ovPath = "custom/" + name + ".rk", ov = db.files[ovPath];
      db.meta.models[name] = ov && ov.parsed ? mergeOverlay(base, ov.parsed, ovPath) : clone(base);
    }
    function setMetaFromFile(path, parsed) {
      var meta = db.meta, m;
      if ((m = /^custom\/([a-z0-9_]+)\.rk$/.exec(path))) return remergeModel((parsed && parsed.model) || m[1]);
      if (!parsed) return;
      var item = clone(parsed); delete item.$schema;
      if ((m = /^apps\/([a-z0-9_]+)\/models\/([a-z0-9_]+)\.rk$/.exec(path))) { item.app = m[1]; db.app_models[m[2]] = item; remergeModel(m[2]); }
      else if ((m = /^apps\/([a-z0-9_]+)\/dashboards\/([a-z0-9_]+)\.rk$/.exec(path))) { item.app = m[1]; meta.dashboards[m[2]] = item; }
      else if ((m = /^apps\/([a-z0-9_]+)\/flows\/([a-z0-9_]+)\.rk$/.exec(path))) { item.app = m[1]; meta.flows[m[2]] = item; }
      else if ((m = /^themes\/([a-z0-9_]+)\.rk$/.exec(path)) && meta.theme && meta.theme.name === m[1]) {
        var tc = themeColours(item.color, db.base_tokens);
        Object.assign(meta.theme, { tokens: { light: tc.light, dark: tc.dark }, overrides: tc.overrides, mode: item.mode || meta.theme.mode, radius: item.radius || meta.theme.radius, density: item.density || meta.theme.density });
      }
      else if (path === "system.rk") {
        var caps = db.status.capabilities;
        meta.site.system = item;
        ["cache", "realtime", "queue", "db", "files", "search"].forEach(function (k) { if (item[k] && item[k].driver && caps[k]) caps[k].driver = item[k].driver; });
        if (item.realtime && item.realtime.transports) caps.realtime.transports = item.realtime.transports;
      }
      else if (path === "config.rk") meta.site.config = item;
      else if (path === "features.rk") meta.site.features = item;
    }
    function writeFile(path, text, parsed) {
      if (text == null) { delete db.files[path]; setMetaFromFile(path, null); return; }
      var f = db.files[path];
      if (!f) f = db.files[path] = { path: path, kind: (/\$schema=\S*\/([a-z_]+)\.json/.exec(text) || [])[1] || "rk", layer: layerOf(path) };
      f.text = text; f.parsed = parsed; f.lines = text.replace(/\n$/, "").split("\n").length; f.sha = "demo" + (++seq);
      setMetaFromFile(path, parsed);
    }

    /* syntax checks for change sets proposed in the demo (the kernel runs the full validator) */
    function quickValidate(cs) {
      var errors = [], warnings = [];
      function it(level, file, pos, path, code, message) { (level === "error" ? errors : warnings).push({ level: level, file: file, pos: pos, path: path, code: code, message: message }); }
      cs.ops.forEach(function (op) {
        if (!/^(apps\/[a-z0-9_]+\/(app|models\/[a-z0-9_]+|dashboards\/[a-z0-9_]+|flows\/[a-z0-9_]+|roles\/[a-z0-9_]+)|system|themes\/[a-z0-9_]+|layouts\/[a-z0-9_]+|features|config|custom\/[a-z0-9_]+|connectors\/[a-z0-9_]+)\.rk$/.test(op.path))
          it("error", op.path, "1:1", "(root)", "bad_path", "Path tidak dikenal untuk change set");
        if ((op.op === "create" || op.op === "replace") && !op.content) it("error", op.path, "1:1", "(root)", "missing_content", "create/replace butuh content");
        (op.content || "").split("\n").forEach(function (l, i) {
          if (/^\t/.test(l)) it("error", op.path, (i + 1) + ":1", "(syntax)", "tab_indent", "Indentasi pakai spasi, bukan tab");
          var amb = /^\s*(?:- )?[\w$-]+:\s+(y|n|yes|no|on|off|0\d+)\s*(?:#.*)?$/i.exec(l);
          if (amb) it("error", op.path, (i + 1) + ":1", "(syntax)", "ambiguous_value", amb[1] + " dibaca berbeda oleh tiap alat YAML; pakai tanda kutip atau true/false");
        });
        var cm = /^custom\/([a-z0-9_]+)\.rk$/.exec(op.path);
        if (cm && op.content) {
          if (!db.app_models[cm[1]]) it("error", op.path, "1:1", "model", "unknown_model", "\"" + cm[1] + "\" bukan model");
          (op.content.match(/^\s*- name:\s*([a-z0-9_]+)/gm) || []).forEach(function (l) { var n = l.replace(/.*name:\s*/, ""); if (/^fields:/m.test(op.content) && !/^x_/.test(n) && /type:/.test(op.content)) it("error", op.path, "1:1", "fields", "bad_field_name", "Field lapisan perusahaan harus diawali x_ (" + n + ")"); });
        }
        if (op.content && !/^# yaml-language-server: \$schema=/.test(op.content)) it("warn", op.path, "1:1", "(root)", "no_schema_line", "Baris pertama sebaiknya menyebut $schema supaya editor bisa memeriksa");
      });
      it("warn", "-", "", "", "demo_only", "Mode demo: hanya pemeriksaan sintaksis. Kernel menjalankan validator lengkap (rangka_validate).");
      return { errors: errors, warnings: warnings };
    }
    function quickPreview(cs) {
      var files = cs.ops.map(function (op) {
        var cur = db.files[op.path], before = cur ? cur.text : null, after = op.op === "delete" ? null : op.content != null ? op.content : before;
        return { path: op.path, before: before, after: after, parsed_before: cur ? cur.parsed : null, parsed_after: null };
      });
      return { migrations: [], affected: {}, reversible: true, notes: ["Mode demo: migrasi dan jumlah data dihitung kernel saat pratinjau"], files: files };
    }

    function requestOnly() { return !!(global.location && /[?&]request_only=(1|true)\b/.test(global.location.search || "")); }
    /** A package change set built in memory: a replace of rangka.lock, validated and previewed (an overlay conflict leaves it invalid). */
    function packageCs(title, d, valid, source) {
      var at = nowIso(), id = "cs_" + Math.random().toString(36).slice(2, 10), who = me().user.email;
      var after = "lock: 1\nunits:\n" + d.units.map(function (u) { return "  " + u.name + ": {version: " + (u.to || u.from) + ", source: " + (u.source || "index") + "}\n"; }).join("");
      var before = "lock: 1\nunits:\n" + d.units.map(function (u) { return u.from ? "  " + u.name + ": {version: " + u.from + ", source: " + (u.source || "index") + "}\n" : ""; }).join("");
      var errors = d.conflicts.map(function (x) { return clone(x); });
      var patches = d.patches; // preview.patches beside preview.packages (contract 0134 §5)
      delete d.patches;
      var cs = { id: id, title: title, reason: source === "package-purge" ? "Menghapus permanen data paket yang sudah dilepas" : "Dari layar Paket", author: { kind: "user", id: who }, org: null,
        ops: [{ op: "replace", path: "rangka.lock", content: after }], layers: [5], risk: "high", status: valid ? "previewed" : "invalid", created_at: at, updated_at: at, source: source,
        validation: { errors: errors, warnings: d.changed.concat(d.dormant) },
        preview: { migrations: d.steps.map(function (x) { return x.sql; }), affected: d.rows, reversible: source !== "package-purge", notes: [], files: [{ path: "rangka.lock", before: before, after: after, parsed_before: null, parsed_after: null }], packages: d, patches: patches },
        history: [{ status: "proposed", at: at, by: who }, { status: valid ? "validated" : "invalid", at: at, by: "kernel" }].concat(valid ? [{ status: "previewed", at: at, by: "kernel" }] : []) };
      db.changesets.unshift(cs);
      audit(who, "changeset.proposed", cs.id, cs.title + " · proposed", cs.org);
      emit("changeset", { id: cs.id, status: cs.status });
      return reply(publicCs(cs));
    }

    function transition(id, action, body) {
      var cs = findCs(id);
      if (!cs) return fail(404, "not_found", "Change set " + id + " tidak ada");
      var t = TRANSITIONS[action];
      if (!t) return fail(404, "unknown_action", "Aksi " + action + " tidak dikenal");
      if (t[0].indexOf(cs.status) < 0) return fail(409, "bad_status", "Tidak bisa " + action + " dari status " + cs.status);
      var who = me(), roles = who.user.roles, note = body && body.note, to = t[1], by = who.user.email, isOwner = roles.indexOf("owner") >= 0;
      if (action === "approve" || action === "reject" || action === "revert" || action === "apply") {
        if (!isOwner && !roles.some(function (r) { return approvers().indexOf(r) >= 0; })) return fail(403, "not_approver", "Peran kamu tidak termasuk penyetuju (config.ai.approvers)");
      }
      if (action === "approve" && cs.risk === "high" && !isOwner) return fail(403, "owner_required", "Risiko tinggi hanya bisa disetujui pemilik (owner)");
      if (action === "validate") {
        cs.validation = cs._sim && cs._sim.validation ? clone(cs._sim.validation) : quickValidate(cs);
        to = cs.validation.errors.length ? "invalid" : "validated"; by = "kernel";
        note = cs.validation.errors.length + " galat, " + cs.validation.warnings.length + " peringatan";
      }
      if (action === "preview") {
        cs.preview = cs._sim && cs._sim.preview ? clone(cs._sim.preview) : quickPreview(cs);
        by = "kernel"; note = (cs.preview.migrations.length ? cs.preview.migrations.length + " migrasi" : "Tanpa migrasi") + " · dry run di salinan";
      }
      if (action === "apply" && cs.source === "package-purge") return fail(409, "purge_needs_operator", "Penghapusan data dijalankan operator di host: rangka purge --changeset " + cs.id);
      if (action === "apply") (cs.preview && cs.preview.files || quickPreview(cs).files).forEach(function (f) { writeFile(f.path, f.after, f.parsed_after || (db.files[f.path] || {}).parsed); });
      if (action === "revert") ((cs.preview && cs.preview.files) || []).forEach(function (f) { writeFile(f.path, f.before, f.parsed_before); });
      cs.status = to; cs.updated_at = nowIso();
      cs.history = (cs.history || []).concat([{ status: to, at: nowIso(), by: by, note: note || undefined }]);
      audit(by, "changeset." + to, cs.id, cs.title + " · " + to + (note ? " · " + note : ""), cs.org);
      emit("changeset", { id: cs.id, status: to });
      return reply(publicCs(cs));
    }

    function startStream() {
      if (timer) return;
      timer = setInterval(function () {
        var evs = db.live_events || [], ev = clone(evs[tick % evs.length]); tick++;
        if (!ev) return;
        var caps = db.status.capabilities;
        caps.cache.hits += 37 + (tick % 5) * 9; caps.cache.misses += 3 + (tick % 3);
        caps.realtime.connections = Math.max(12, caps.realtime.connections + [1, -1, 0, 2, -2, 0][tick % 6]);
        if (ev.event === "job") {
          ev.data.id = 1291 + seq++;
          if (ev.data.state === "completed") caps.queue.counts.completed++;
          db.jobs.unshift({ id: ev.data.id, kind: ev.data.kind, queue: ev.data.kind.split(".")[0], state: ev.data.state, attempt: 1, max_attempts: 4, created_at: nowIso(), scheduled_at: nowIso(),
            finished_at: ev.data.state === "completed" ? nowIso() : null, error: null, org: "kopi-senja", args: {} });
          if (db.jobs.length > 80) db.jobs.pop();
        }
        emit(ev.event, ev.data);
      }, 3500);
    }

    db.mappings = clone(DEMO_MAPPINGS);
    function demoMapping(name) {
      var m = db.mappings.filter(function (x) { return x.name === name; })[0], site = db.files["mappings/" + name + ".rk"];
      if (m && site && site.parsed) { m = Object.assign(clone(m), site.parsed, { app: "site", file: site.path }); }
      return m;
    }
    function demoMappingEntry(m) { var e = clone(demoMapping(m.name)); delete e.source_fields; delete e.sample; delete e.connector_label; delete e.header; return e; }
    function demoTargetFields(model) {
      return (((db.meta.models || {})[model] || {}).fields || []).filter(function (f) { return f.type !== "table" && !f.compute; }).map(function (f) {
        var o = { name: f.name, label: f.label, type: f.type, required: !!f.required && !f["default"], unique: !!f.unique, money: f.type === "currency" || f.money === true || f.stock === true };
        if (f.to) o.to = f.to;
        if ((f.options || []).length) o.options = f.options.map(function (x) { return { value: x.value, label: x.label }; });
        return o;
      });
    }
    function demoMappingDetail(m) {
      var d = clone(m), site = db.files["mappings/" + m.name + ".rk"];
      d.source_declared = true; d.target_fields = demoTargetFields(m.target);
      d.target_label = ((db.meta.models || {})[m.target] || {}).label;
      if (!d.connector_label) d.connector_label = ((db.meta.connectors || {})[m.source.connector] || {}).label || m.source.connector;
      d.site_path = "mappings/" + m.name + ".rk"; d.site_file = !!site;
      d.text = site ? site.text : mappingText(m, { comments: m.header }); d.sha = site ? site.sha : "demo-" + m.name;
      delete d.header;
      return d;
    }
    function demoMappingPreview(body) {
      var base = body.name ? demoMapping(body.name) : null, m = body.mapping || base;
      if (!m) return fail(404, "not_found", "no mapping " + body.name);
      var info = base || demoMapping(m.name) || m, tf = demoTargetFields(m.target), byName = {}, problems = [];
      tf.forEach(function (f) { byName[f.name] = f; });
      function opts(f) { return (f.options || []).map(function (o) { return o.value; }); }
      Object.keys(m.fields || {}).forEach(function (k) {
        var f = byName[k], v = m.fields[k];
        if (!f) return problems.push({ level: "error", file: "mappings/" + m.name + ".rk", path: "fields/" + k, code: "unknown_field", message: "\"" + k + "\" is not a field of " + m.target });
        if (v && typeof v === "object" && f.type === "select") {
          Object.keys(v.values || {}).concat(v["default"] != null && v["default"] !== "" ? ["(default)"] : []).forEach(function (x) {
            var to = x === "(default)" ? v["default"] : v.values[x];
            if (opts(f).indexOf(to) < 0) problems.push({ level: "error", file: "mappings/" + m.name + ".rk", path: "fields/" + k + (x === "(default)" ? "/default" : "/values/" + x), code: "mapping_option", message: "\"" + to + "\" is not an option of " + k + " (" + opts(f).join(", ") + ")" });
          });
        }
      });
      var out = { problems: problems };
      if (problems.length) return reply(out);
      var sample = body.sample, from = "body";
      if (!sample) { sample = info.sample ? info.sample.event : {}; from = info.sample ? "last_event" : "none"; }
      var values = {}, unmapped = [], errors = [];
      Object.keys(m.fields || {}).sort().forEach(function (k) {
        var v = m.fields[k], r;
        if (v && typeof v === "object") {
          r = demoEval(v.from, sample);
          if (r.err) return errors.push({ field: k, code: "mapping_eval", message: r.err });
          if (r.v == null) return;
          var key = String(r.v);
          if (Object.prototype.hasOwnProperty.call(v.values || {}, key)) values[k] = v.values[key];
          else if (v["default"] != null && v["default"] !== "") values[k] = v["default"];
          else unmapped.push({ field: k, value: r.v });
          return;
        }
        r = typeof v === "string" ? demoEval(v, sample) : { v: v };
        if (r.err) return errors.push({ field: k, code: "mapping_eval", message: r.err });
        if (r.v != null) values[k] = r.v;
      });
      tf.forEach(function (f) { if (f.required && (values[f.name] == null || values[f.name] === "")) errors.push({ field: f.name, code: "required", message: L(f.label) + " wajib diisi" }); });
      Object.assign(out, { sample: sample, sample_from: from, values: values, unmapped: unmapped, action: "create", match: null, errors: errors, warnings: [],
        record: errors.length ? null : Object.assign({ name: "DRAFT-DEMO" }, values) });
      return reply(out);
    }
    function L(x) { return x == null ? "" : typeof x === "string" ? x : (x.id || x.en || ""); }

    /* Webhook keluar (contract 0092), simulated: two subscriptions, a short delivery log, secrets shown once. */
    var HOOK_OK = { "msg_demo0003": 1 };
    function hookCatalogue() {
      var models = Object.keys(db.meta.models || {}).sort().filter(function (n) { return !(db.meta.models[n] || {}).is_child; }).map(function (n) {
        var m = db.meta.models[n];
        return { name: n, label: (m.label && (m.label.id || m.label.en)) || n, ops: m.is_submittable ? ["created", "updated", "submitted", "cancelled", "deleted"] : ["created", "updated", "deleted"] };
      });
      return { models: models, custom: [] };
    }
    function demoSecret() { var a = "", c = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"; for (var i = 0; i < 43; i++) a += c[Math.floor(Math.random() * 64)]; return "whsec_" + a + "="; }
    function minsAgo(n) { return new Date(Date.now() - n * 60000).toISOString().replace(/\.\d{3}Z$/, "Z"); }
    function hookDelivery(id, type, record, status, attempts, code, mins, log) {
      return { id: id, type: type, model: type.split(".")[0], record: record, status: status, attempts: attempts, last_code: code, last_error: status === "failed" ? "HTTP " + code + " from wms.contoh.id" : "",
        test: false, event_at: minsAgo(mins), created_at: minsAgo(mins), next_at: null, finished_at: minsAgo(mins - 1), attempt_log: log,
        last_response: status === "delivered" ? "{\"ok\":true}" : "<html>502 Bad Gateway</html>",
        body: { id: id, type: type, timestamp: minsAgo(mins), org: "kopi-senja", webhook: "wh_3b1f0a9c2d4e", data: { model: type.split(".")[0], name: record, op: type.split(".")[1], record: { name: record, customer: "CUST-0001", grand_total: 125000, docstatus: 1 } } } };
    }
    if (!db.webhooks) db.webhooks = {
      list: [
        { id: "wh_3b1f0a9c2d4e", source: "api", name: "", label: "Gudang pusat", url: "https://wms.contoh.id/rangka/events?token=***", events: ["sales_invoice.submitted", "sales_invoice.cancelled"],
          filter: "outlet == 'OUT-01'", role: "sales_manager", rate_per_minute: 60, enabled: true, active: true, disabled_reason: "", consecutive_failures: 0,
          secret: { set: true, created_at: minsAgo(60 * 24 * 9), previous_valid_until: null }, created_by: "ceo@saga.co.id", created_at: minsAgo(60 * 24 * 9) },
        { id: "site.data_harian", source: "site", name: "data_harian", declared: true, declaration_hash: "5d1f0c9a7e3b2a4c6d8e0f1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e", label: "Gudang data harian", url: "https://data.contoh.id/masuk", events: ["deal.*"],
          filter: "", role: "owner", rate_per_minute: 120, enabled: true, active: false, disabled_reason: "", consecutive_failures: 0,
          secret: { set: false, created_at: null, previous_valid_until: null }, created_by: "", created_at: null },
        { id: "site.laporan_harian", source: "site", name: "laporan_harian", declared: true, declaration_changed: true, declaration_hash: "9a8b7c6d5e4f30211a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f7081", label: "Laporan harian", url: "https://laporan.contoh.id/masuk", events: ["sales_invoice.submitted"],
          filter: "", role: "owner", rate_per_minute: 60, enabled: true, active: false, disabled_reason: "", consecutive_failures: 0,
          secret: { set: true, created_at: minsAgo(60 * 24 * 30), previous_valid_until: null }, created_by: "ceo@saga.co.id", created_at: minsAgo(60 * 24 * 30) }],
      deliveries: { "wh_3b1f0a9c2d4e": [
        hookDelivery("msg_demo0003", "sales_invoice.submitted", "SI-2026-00012", "delivered", 1, 200, 12, [{ at: minsAgo(12), status: "delivered", code: 200, ms: 184, error: "" }]),
        hookDelivery("msg_demo0002", "sales_invoice.cancelled", "SI-2026-00009", "failed", 8, 502, 60 * 14, [{ at: minsAgo(60 * 14), status: "retrying", code: 502, ms: 1020, error: "HTTP 502 from wms.contoh.id" }, { at: minsAgo(60 * 3), status: "failed", code: 502, ms: 998, error: "HTTP 502 from wms.contoh.id" }]),
        hookDelivery("msg_demo0001", "sales_invoice.submitted", "SI-2026-00008", "delivered", 2, 200, 60 * 26, [{ at: minsAgo(60 * 26), status: "retrying", code: 503, ms: 640, error: "HTTP 503 from wms.contoh.id" }, { at: minsAgo(60 * 26 - 1), status: "delivered", code: 200, ms: 201, error: "" }])] }
    };
    function hookOf(id) { return db.webhooks.list.filter(function (w) { return w.id === id; })[0]; }
    function hookPublic(w) {
      var c = clone(w), ds = db.webhooks.deliveries[w.id] || [];
      c.active = c.enabled && c.secret.set && (c.source !== "site" || (c.declared !== false && !c.declaration_changed));
      c.last_delivery = ds.length ? { id: ds[0].id, status: ds[0].status, at: ds[0].created_at } : null;
      return c;
    }
    function hookOwner() { return db.role === "owner" ? null : fail(403, "forbidden", "Webhook keluar hanya bisa diatur oleh pemilik usaha."); }
    function hookDeliveryPublic(d, full) {
      var c = clone(d);
      if (!full) { delete c.body; delete c.attempt_log; delete c.last_response; }
      return c;
    }
    function hookSend(w, d) { // the simulated receiver answers after a moment
      setTimeout(function () {
        d.attempts += 1; d.status = "delivered"; d.last_code = 200; d.finished_at = nowIso();
        d.attempt_log = (d.attempt_log || []).concat([{ at: nowIso(), status: "delivered", code: 200, ms: 120 + Math.round(Math.random() * 90), error: "" }]);
        d.last_response = "{\"ok\":true}"; d.last_error = "";
      }, 1200);
    }
    var hooks = {
      list: function () { return hookOwner() || reply({ data: db.webhooks.list.map(hookPublic), catalogue: hookCatalogue(), roles: ["owner"].concat(Object.keys(db.meta.roles || {})).sort(), secrets_ready: true }); },
      create: function (b) {
        var no = hookOwner(); if (no) return no;
        var errs = [];
        if (!/^https:\/\/[a-z0-9.-]+\.[a-z]{2,}(:[0-9]+)?(\/|$|\?)/i.test(b.url || "")) errs.push({ field: "url", code: "webhook_url_invalid", message: "webhook url must start with https:// and name a DNS host (contract 0092 §1)" });
        if (!(b.events || []).length) errs.push({ field: "events", code: "webhook_event_unknown", message: "pilih paling sedikit satu kejadian" });
        if (b.filter && /[A-Za-z_][A-Za-z0-9_]*\s*\(/.test(b.filter.replace(/'[^']*'/g, "''")) && !/^\s*has\(/.test(b.filter)) errs.push({ field: "filter", code: "webhook_filter_invalid", message: "webhook filters allow no function or method calls (contract 0092 §5)" });
        if (errs.length) return fail(422, "invalid", "invalid webhook", { errors: errs });
        var id = "wh_" + Math.random().toString(16).slice(2, 14), secret = demoSecret(), host = b.url.replace(/^https:\/\//, "").replace(/[/?:].*$/, "");
        var w = { id: id, source: "api", name: "", label: b.label || host, url: b.url.replace(/=([^&]*)/g, "=***"), events: b.events, filter: b.filter || "", role: b.role || "owner", rate_per_minute: b.rate_per_minute || 60,
          enabled: true, disabled_reason: "", consecutive_failures: 0, secret: { set: true, created_at: nowIso(), previous_valid_until: null }, created_by: me().user.email, created_at: nowIso() };
        db.webhooks.list.push(w); db.webhooks.deliveries[id] = [];
        audit(me().user.email, "webhook.created", "webhook/" + id, "webhook " + w.label + " → " + host);
        var out = hookPublic(w); out.secret_value = secret; return reply(out);
      },
      patch: function (id, b) {
        var no = hookOwner(); if (no) return no;
        var w = hookOf(id); if (!w) return fail(404, "not_found", "no webhook " + id);
        if (w.source === "site" && Object.keys(b).some(function (k) { return k !== "enabled"; })) return fail(409, "webhook_declared", "Webhook ini dideklarasikan di system.rk: ubah lewat change set.");
        if (b.enabled === true && !w.enabled) { w.disabled_reason = ""; w.consecutive_failures = 0; }
        if (b.enabled === false && w.enabled) w.disabled_reason = "owner";
        Object.keys(b).forEach(function (k) { w[k] = b[k]; });
        audit(me().user.email, b.enabled === false ? "webhook.disabled" : b.enabled === true ? "webhook.enabled" : "webhook.updated", "webhook/" + id, "webhook " + w.label);
        return reply(hookPublic(w));
      },
      remove: function (id) {
        var no = hookOwner(); if (no) return no;
        var w = hookOf(id); if (!w) return fail(404, "not_found", "no webhook " + id);
        if (w.source === "site") return fail(409, "webhook_declared", "Webhook ini dideklarasikan di system.rk: hapus lewat change set.");
        db.webhooks.list = db.webhooks.list.filter(function (x) { return x.id !== id; }); delete db.webhooks.deliveries[id];
        audit(me().user.email, "webhook.deleted", "webhook/" + id, "webhook " + w.label + " dihapus");
        return reply({});
      },
      rotate: function (id, expect) {
        var no = hookOwner(); if (no) return no;
        var w = hookOf(id); if (!w) return fail(404, "not_found", "no webhook " + id);
        if (w.source === "site" && !w.secret.set && expect !== w.declaration_hash) return fail(409, "declaration_changed", "Deklarasi webhook ini berubah sejak halaman ini dimuat.", { declaration_hash: w.declaration_hash });
        var had = w.secret.set, until = had ? new Date(Date.now() + 86400000).toISOString().replace(/\.\d{3}Z$/, "Z") : null;
        w.secret = { set: true, created_at: nowIso(), previous_valid_until: until };
        audit(me().user.email, "webhook.secret_rotated", "webhook/" + id, had ? "rahasia webhook " + w.label + " diganti" : "rahasia webhook " + w.label + " dibuat");
        return reply({ id: id, secret_value: demoSecret(), previous_valid_until: until });
      },
      confirm: function (id, expect) {
        var no = hookOwner(); if (no) return no;
        var w = hookOf(id); if (!w || w.source !== "site") return fail(404, "not_found", "no webhook " + id);
        if (expect !== w.declaration_hash) return fail(409, "declaration_changed", "Deklarasi webhook ini berubah sejak halaman ini dimuat.", { declaration_hash: w.declaration_hash });
        w.declaration_changed = false;
        audit(me().user.email, "webhook.confirmed", "webhook/" + id, "deklarasi webhook " + w.label + " dikonfirmasi ulang");
        return reply(hookPublic(w));
      },
      test: function (id) {
        var no = hookOwner(); if (no) return no;
        var w = hookOf(id); if (!w) return fail(404, "not_found", "no webhook " + id);
        if (!w.secret.set) return fail(409, "webhook_no_secret", "Buat rahasia webhook ini dulu, baru kirim uji.");
        var mid = "msg_" + Math.random().toString(16).slice(2, 14);
        var d = { id: mid, type: "webhook:test", model: "", record: "", status: "pending", attempts: 0, last_code: null, last_error: "", test: true, event_at: nowIso(), created_at: nowIso(), next_at: null, finished_at: null,
          attempt_log: [], last_response: "", body: { id: mid, type: "webhook:test", timestamp: nowIso(), org: "kopi-senja", webhook: id, data: { test: true } } };
        (db.webhooks.deliveries[id] = db.webhooks.deliveries[id] || []).unshift(d); hookSend(w, d);
        return reply({ delivery: hookDeliveryPublic(d) });
      },
      deliveries: function (id) { var no = hookOwner(); return no || reply({ data: (db.webhooks.deliveries[id] || []).map(function (d) { return hookDeliveryPublic(d); }) }); },
      delivery: function (id, mid) {
        var no = hookOwner(); if (no) return no;
        var d = (db.webhooks.deliveries[id] || []).filter(function (x) { return x.id === mid; })[0];
        return d ? reply(hookDeliveryPublic(d, true)) : fail(404, "not_found", "no delivery " + mid);
      },
      redeliver: function (id, mid) {
        var no = hookOwner(); if (no) return no;
        var w = hookOf(id), d = (db.webhooks.deliveries[id] || []).filter(function (x) { return x.id === mid; })[0];
        if (!w || !d) return fail(404, "not_found", "no delivery " + mid);
        if (d.status === "pending" || d.status === "retrying") return fail(409, "webhook_delivery_pending", "Pengiriman ini masih berjalan.");
        if (!(w.enabled && w.secret.set)) return fail(409, "webhook_inactive", "Nyalakan webhook ini sebelum mengirim ulang.");
        d.status = "pending"; d.attempts = 0; d.finished_at = null; hookSend(w, d);
        audit(me().user.email, "webhook.redelivered", "webhook/" + id, "pengiriman " + mid + " dikirim ulang");
        return reply({ delivery: hookDeliveryPublic(d) });
      }
    };

    /* ---------- error log and job monitor (contract 0131): groups seeded from the demo jobs, owner only */
    var JOB_STATES = ["available", "running", "retryable", "completed", "discarded", "cancelled"];
    /** A request id for demo rows: 32 hex characters from n (a small LCG, so different n give different ids). */
    function demoRid(n) { var x = (n * 2654435761) >>> 0, h = ""; for (var i = 0; i < 32; i++) { x = (Math.imul(x, 1103515245) + 12345) >>> 0; h += "0123456789abcdef".charAt(x >>> 28); } return h; }
    db.jobs.forEach(function (j, i) {
      if (j.request_id == null) j.request_id = j.kind === "flow" || /^action\./.test(j.kind) ? demoRid(j.id) : "";
      if (j.attempted_at === undefined) j.attempted_at = j.attempt ? j.scheduled_at : null;
      if (j.error && !j.errors) j.errors = [{ at: j.finished_at || j.scheduled_at, attempt: j.attempt || 1, error: j.error }];
      if (j.state === "retryable" && !j.error) { j.error = "connector answered 503 Service Unavailable"; j.errors = [{ at: j.scheduled_at, attempt: j.attempt || 1, error: j.error }]; }
    });
    var errGroups = (function () {
      var ago = function (min) { return new Date(Date.now() - min * 60000).toISOString().replace(/\.\d{3}Z$/, "Z"); }, out = [], seq = 0;
      function g(source, kind, level, code, message, count, firstMin, lastMin, occ) {
        var id = ++seq, rid = demoRid(id * 31);
        out.push({ id: id, source: source, kind: kind, level: level, code: code, message: message, count: count, first_seen: ago(firstMin), last_seen: ago(lastMin),
          last_request_id: rid, state: "open", resolved_at: null, resolved_by: "", occurrences: (occ || []).map(function (o, i) {
            return Object.assign({ id: id * 100 + i, at: ago(lastMin + i * 7), level: level, message: message, request_id: i ? demoRid(id * 31 + i) : rid, trace_id: "", job_id: null, attempt: null, flow: "", model: "", record: "", actor: "", status: null }, o);
          }) });
        var last = out[out.length - 1];
        if (last.occurrences.length) last.last_request_id = last.occurrences[0].request_id; // the newest occurrence's
      }
      g("flow", "whatsapp_to_lead", "error", "validation_failed", "flow whatsapp_to_lead: Nomor WhatsApp wajib diisi", 3, 600, 12,
        [{ flow: "whatsapp_to_lead", job_id: 1287, actor: "flow:whatsapp_to_lead" }, { flow: "whatsapp_to_lead", job_id: 1281, actor: "flow:whatsapp_to_lead" }, { flow: "whatsapp_to_lead", job_id: 1270, actor: "flow:whatsapp_to_lead" }]);
      db.jobs.filter(function (j) { return j.state === "discarded" || j.state === "retryable"; }).forEach(function (j, i) {
        g("job", j.kind, j.state === "discarded" ? "error" : "warn", "", j.error || "job failed", j.attempt || 1, 300 + i * 30, 40 + i * 5, [{ job_id: j.id, attempt: j.attempt || 1, request_id: j.request_id || demoRid(j.id + 5) }]);
      });
      g("http", "POST /api/v1/r/{model}/{name}/{verb}", "error", "internal", "database: connection reset by peer", 1, 1440, 1440,
        [{ status: 500, model: "sales_invoice", actor: "kasir@kopisenja.id" }]);
      out[out.length - 1].state = "resolved"; out[out.length - 1].resolved_at = ago(1300); out[out.length - 1].resolved_by = "ceo@saga.co.id";
      return out;
    })();
    function errPublic(g, full) { var c = clone(g); if (!full) delete c.occurrences; return c; }
    function openErrors() { var o = { http: 0, flow: 0, job: 0 }; errGroups.forEach(function (g) { if (g.state === "open") o[g.source]++; }); return o; }
    function syncObservability() {
      var caps = (db.status.capabilities = db.status.capabilities || {}), o = openErrors();
      caps.observability = Object.assign({}, caps.observability || {}, { ok: true, log_level: (caps.observability || {}).log_level || "info", metrics: false,
        otlp: { enabled: false, traces: false, metrics: false }, errors_open: o.http + o.flow + o.job });
    }
    syncObservability();
    var ERRORS_FORBIDDEN = "Log galat hanya bisa dibuka pemilik usaha.";
    var demoErrors = {
      list: function (q) {
        q = q || {};
        if (db.role !== "owner") return fail(403, "forbidden", ERRORS_FORBIDDEN);
        var text = String(q.q || "").toLowerCase();
        var rows = errGroups.filter(function (g) {
          return (!q.source || g.source === q.source) && (!q.state || g.state === q.state) && (!q.level || g.level === q.level) &&
            (!text || (g.message + " " + g.kind + " " + g.code).toLowerCase().indexOf(text) >= 0) &&
            (!q.request_id || g.occurrences.some(function (o) { return o.request_id === q.request_id; }));
        }).sort(function (a, b) { return a.last_seen < b.last_seen ? 1 : -1; });
        return reply({ data: rows.slice(0, q.limit || 50).map(function (g) { return errPublic(g); }), open: openErrors() });
      },
      get: function (id) {
        if (db.role !== "owner") return fail(403, "forbidden", ERRORS_FORBIDDEN);
        var g = errGroups.filter(function (x) { return String(x.id) === String(id); })[0];
        return g ? reply(errPublic(g, true)) : fail(404, "not_found", "error group not found");
      },
      resolve: function (id, resolved) {
        if (db.role !== "owner") return fail(403, "forbidden", ERRORS_FORBIDDEN);
        var g = errGroups.filter(function (x) { return String(x.id) === String(id); })[0];
        if (!g) return fail(404, "not_found", "error group not found");
        g.state = resolved ? "resolved" : "open"; g.resolved_at = resolved ? nowIso() : null; g.resolved_by = resolved ? me().user.email : "";
        audit(me().user.email, resolved ? "error.resolved" : "error.reopened", "error/" + id, resolved ? "galat ditandai selesai" : "galat dibuka lagi", "kopi-senja");
        syncObservability();
        return reply(errPublic(g, true));
      }
    };
    var demoJobs = {
      page: function (q) {
        q = q || {};
        if (q.state && JOB_STATES.indexOf(q.state) < 0) return fail(400, "bad_filter", "state must be one of " + JOB_STATES.join(", "));
        var text = String(q.q || "").toLowerCase(), limit = Math.min(+q.limit || 50, 500);
        var rows = db.jobs.filter(function (j) {
          return (!q.state || j.state === q.state) && (!q.kind || j.kind === q.kind) && (!q.queue || j.queue === q.queue) && (!q.request_id || j.request_id === q.request_id) &&
            (!q.before || j.id < +q.before) && (!text || (String(j.id) + " " + j.kind + " " + (j.error || "")).toLowerCase().indexOf(text) >= 0);
        }).sort(function (a, b) { return b.id - a.id; });
        var out = { data: rows.slice(0, limit).map(function (j) { var c = clone(j); delete c.errors; return c; }), next: rows.length > limit ? rows[limit - 1].id : null };
        if (q.facets) {
          var counts = {}, kinds = [], queues = [];
          JOB_STATES.forEach(function (s) { counts[s] = 0; });
          db.jobs.forEach(function (j) { counts[j.state] = (counts[j.state] || 0) + 1; if (kinds.indexOf(j.kind) < 0) kinds.push(j.kind); if (queues.indexOf(j.queue) < 0) queues.push(j.queue); });
          out.counts = counts; out.kinds = kinds.sort(); out.queues = queues.sort();
        }
        return reply(out);
      },
      get: function (id) {
        var j = db.jobs.filter(function (x) { return String(x.id) === String(id); })[0];
        if (!j) return fail(404, "not_found", "job not found");
        var c = clone(j); c.errors = c.errors || []; return reply(c);
      },
      replay: function (id) {
        if (db.role !== "owner") return fail(403, "forbidden", "Tugas yang gagal hanya bisa diulang oleh pemilik atau peran yang diberi izin connector_auth");
        var j = db.jobs.filter(function (x) { return String(x.id) === String(id); })[0];
        if (!j) return fail(404, "not_found", "job not found");
        if (j.state !== "discarded") return fail(409, "job_not_dead", "Hanya tugas yang gagal permanen (dead letter) yang bisa diulang");
        var dup = db.jobs.filter(function (x) { return x.replay_of === j.id; })[0];
        if (dup) return reply({ id: dup.id, replay_of: j.id });
        var nid = Math.max.apply(null, db.jobs.map(function (x) { return x.id; })) + 1, args = Object.assign({}, j.args, { replay_of: j.id });
        db.jobs.unshift({ id: nid, kind: j.kind, queue: j.queue, state: "available", attempt: 0, max_attempts: j.max_attempts, created_at: nowIso(), scheduled_at: nowIso(),
          attempted_at: null, finished_at: null, error: null, errors: [], org: j.org, args: args, result: null, request_id: demoRid(nid), replay_of: j.id });
        audit(me().user.email, "job.replay", "job/" + j.id, "job " + j.id + " diulang sebagai job " + nid, j.org);
        emit("job", { id: nid, kind: j.kind, state: "available" });
        return reply({ id: nid, replay_of: j.id });
      }
    };

    /* ---------- request profiler (contract 0155): an owner's recording of the organisation's requests */
    var PROFILE_FORBIDDEN = "Profil permintaan hanya bisa dibuka pemilik usaha.";
    var PROFILE_LIMITS = { min_minutes: 1, max_minutes: 30, default_minutes: 10, max_requests: 2000, max_statements: 200, keep_days: 7, keep: 10 };
    var profDb = (function () {
      var t0 = Date.now() - 3 * 3600e3, reqs = [], seqId = 0;
      var SQL = {
        session: "select s.user_id, s.expires_at, s.impersonation_id from rk_sessions s where s.id = $1",
        list: "select name, customer, outlet, grand_total, docstatus from m_sales_invoice where org_id = $1 and docstatus = $2 order by modified desc limit ? offset ?",
        count: "select count(*) from m_sales_invoice where org_id = $1 and docstatus = $2",
        customer: "select name, customer_name from m_customer where org_id = $1 and name = $2",
        item: "select * from m_item where org_id = $1 and name = $2",
        insert: "insert into m_sales_invoice (org_id, name, customer, outlet, buyer_name, grand_total) values ($1, $2, $3, $4, $5, $6)",
        audit: "insert into rk_audit (org_id, actor, kind, target, summary, data) values ($1, $2, $3, $4, $5, $6)",
        report: "select outlet, date_trunc('?', posting_date), sum(grand_total) from m_sales_invoice where org_id = $1 and posting_date >= $2 group by ?, ?"
      };
      function st(seq, sql, ms, rows, params, err) { var o = { seq: seq, sql: sql, ms: ms, rows: rows, params: params }; if (err) o.error = err; return o; }
      function add(minute, route, actor, status, stmts, extra) {
        var sqlMs = stmts.reduce(function (a, x) { return a + x.ms; }, 0), dur = Math.round((sqlMs + (extra || 4)) * 1000) / 1000;
        reqs.push({ id: ++seqId, profile: 1, at: new Date(t0 + minute * 60e3 + seqId * 1700).toISOString(), request_id: "7f3c" + (1000 + seqId) + "a9b2e4d1", actor: actor,
          method: route.split(" ")[0], route: route, status: status, duration_ms: dur, sql_count: stmts.length, sql_ms: Math.round(sqlMs * 1000) / 1000, trimmed: 0, statements: stmts });
      }
      for (var i = 0; i < 6; i++) { // the slow list: one customer and one item lookup per row (an N+1)
        var s = [st(1, SQL.session, 0.41, 1, 1), st(2, SQL.list, 9.8 + i, 50, 4), st(3, SQL.count, 3.2, 1, 2)], n = 4;
        for (var k = 0; k < 24; k++) { s.push(st(n++, SQL.customer, 1.1 + (k % 5) * 0.2, 1, 2)); s.push(st(n++, SQL.item, 0.9 + (k % 3) * 0.3, 1, 2)); }
        add(i, "GET /api/v1/r/{model}", i % 2 ? "kasir@kopisenja.id" : "ceo@saga.co.id", 200, s, 18);
      }
      add(2, "POST /api/v1/r/{model}", "kasir@kopisenja.id", 201, [st(1, SQL.session, 0.38, 1, 1), st(2, "begin", 0.12, 0, 0), st(3, SQL.customer, 0.9, 1, 2),
        st(4, SQL.insert, 2.4, 1, 6), st(5, SQL.audit, 0.8, 1, 6), st(6, "commit", 1.6, 0, 0)], 6);
      add(3, "POST /api/v1/r/{model}", "kasir@kopisenja.id", 500, [st(1, SQL.session, 0.4, 1, 1), st(2, "begin", 0.1, 0, 0), st(3, SQL.insert, 0.7, 0, 6, "23505")], 3);
      add(4, "GET /api/v1/reports/{name}", "ceo@saga.co.id", 200, [st(1, SQL.session, 0.4, 1, 1), st(2, SQL.report, 412.5, 31, 2)], 9);
      for (var j = 0; j < 5; j++) add(5 + j, "GET /api/v1/meta", "kasir@kopisenja.id", 200, [st(1, SQL.session, 0.35 + j * 0.02, 1, 1)], 2.1);
      return { reqs: reqs, nextId: seqId, list: [{ id: 1, started_by: "ceo@saga.co.id", started_at: new Date(t0).toISOString(), ends_at: new Date(t0 + 10 * 60e3).toISOString(),
        stopped_at: new Date(t0 + 9 * 60e3).toISOString(), stopped_by: "ceo@saga.co.id", stop_reason: "stopped", state: "ended", requests: reqs.length, dropped: 0 }] };
    })();
    function profState(p) { // a running recording whose time is up reads ended (expired)
      if (p.state === "running" && Date.parse(p.ends_at) <= Date.now()) { p.state = "ended"; p.stop_reason = "expired"; }
      p.requests = profDb.reqs.filter(function (r) { return r.profile === p.id; }).length;
      return p;
    }
    function profOf(id) { return profDb.list.filter(function (p) { return String(p.id) === String(id); })[0]; }
    function r3(x) { return Math.round(x * 1000) / 1000; }
    var demoProfiles = {
      list: function () {
        if (db.role !== "owner") return fail(403, "forbidden", PROFILE_FORBIDDEN);
        var l = profDb.list.map(profState).sort(function (a, b) { return b.id - a.id; });
        return reply({ data: l, running: l.filter(function (p) { return p.state === "running"; })[0] || null, limits: PROFILE_LIMITS });
      },
      start: function (minutes) {
        if (db.role !== "owner") return fail(403, "forbidden", PROFILE_FORBIDDEN);
        minutes = minutes == null ? 10 : minutes;
        if (!(minutes >= 1 && minutes <= 30) || minutes % 1) return fail(400, "invalid", "minutes is a whole number from 1 to 30");
        if (profDb.list.map(profState).some(function (p) { return p.state === "running"; })) return fail(409, "profile_running", "Rekaman sedang berjalan. Hentikan dulu.");
        var id = Math.max.apply(null, profDb.list.map(function (p) { return p.id; }).concat([0])) + 1, now = Date.now();
        var p = { id: id, started_by: me().user.email, started_at: new Date(now).toISOString(), ends_at: new Date(now + minutes * 60e3).toISOString(), stopped_at: null, stopped_by: "", stop_reason: "", state: "running", requests: 0, dropped: 0 };
        profDb.list.push(p);
        // the demo's members keep working: copies of the sample requests land in the new recording
        profDb.reqs.filter(function (r) { return r.profile === 1; }).slice(0, 8).forEach(function (r) {
          var c = clone(r); c.id = ++profDb.nextId; c.profile = id; c.at = new Date(now + (c.id % 50) * 900).toISOString(); profDb.reqs.push(c);
        });
        audit(me().user.email, "profile.started", "profile/" + id, "rekaman profil permintaan dimulai (" + minutes + " menit)", "kopi-senja");
        return reply(profState(p));
      },
      stop: function (id) {
        if (db.role !== "owner") return fail(403, "forbidden", PROFILE_FORBIDDEN);
        var p = profOf(id); if (!p) return fail(404, "not_found", "Rekaman tidak ditemukan.");
        profState(p);
        if (p.state === "running") { p.state = "ended"; p.stopped_at = nowIso(); p.stopped_by = me().user.email; p.stop_reason = "stopped"; audit(me().user.email, "profile.stopped", "profile/" + id, "rekaman profil permintaan dihentikan", "kopi-senja"); }
        return reply(p);
      },
      remove: function (id) {
        if (db.role !== "owner") return fail(403, "forbidden", PROFILE_FORBIDDEN);
        var p = profOf(id); if (!p) return fail(404, "not_found", "Rekaman tidak ditemukan.");
        if (profState(p).state === "running") return fail(409, "profile_running", "Rekaman sedang berjalan. Hentikan dulu.");
        profDb.list = profDb.list.filter(function (x) { return x !== p; });
        profDb.reqs = profDb.reqs.filter(function (r) { return r.profile !== p.id; });
        audit(me().user.email, "profile.deleted", "profile/" + id, "rekaman profil permintaan dihapus", "kopi-senja");
        return reply(null);
      },
      get: function (id) {
        if (db.role !== "owner") return fail(403, "forbidden", PROFILE_FORBIDDEN);
        var p = profOf(id); if (!p) return fail(404, "not_found", "Rekaman tidak ditemukan.");
        var rs = profDb.reqs.filter(function (r) { return r.profile === p.id; }), routes = {}, stm = {};
        rs.forEach(function (r) {
          var k = r.method + " " + r.route, x = routes[k] || (routes[k] = { method: r.method, route: r.route, d: [], sc: 0, sm: 0, errors: 0 });
          x.d.push(r.duration_ms); x.sc += r.sql_count; x.sm += r.sql_ms; if (r.status >= 500) x.errors++;
          r.statements.forEach(function (s) { var y = stm[s.sql] || (stm[s.sql] = { sql: s.sql, count: 0, reqs: {}, total_ms: 0, max_ms: 0 }); y.count++; y.reqs[r.id] = 1; y.total_ms += s.ms; y.max_ms = Math.max(y.max_ms, s.ms); });
        });
        var out = clone(profState(p));
        out.routes = Object.keys(routes).map(function (k) {
          var x = routes[k], d = x.d.slice().sort(function (a, b) { return a - b; }), sum = d.reduce(function (a, b) { return a + b; }, 0);
          return { method: x.method, route: x.route, count: d.length, avg_ms: r3(sum / d.length), p95_ms: r3(d[Math.min(d.length - 1, Math.ceil(d.length * 0.95) - 1)]), max_ms: d[d.length - 1],
            avg_sql_count: Math.round(x.sc / d.length * 10) / 10, avg_sql_ms: r3(x.sm / d.length), errors: x.errors, _sum: sum };
        }).sort(function (a, b) { return b._sum - a._sum; }).map(function (x) { delete x._sum; return x; });
        out.statements = Object.keys(stm).map(function (k) { var y = stm[k]; return { sql: y.sql, count: y.count, requests: Object.keys(y.reqs).length, total_ms: r3(y.total_ms), avg_ms: r3(y.total_ms / y.count), max_ms: y.max_ms }; })
          .sort(function (a, b) { return b.total_ms - a.total_ms; }).slice(0, 20);
        return reply(out);
      },
      requests: function (id, q) {
        if (db.role !== "owner") return fail(403, "forbidden", PROFILE_FORBIDDEN);
        q = q || {};
        if (!profOf(id)) return fail(404, "not_found", "Rekaman tidak ditemukan.");
        if (q.sort && ["slowest", "newest", "sql"].indexOf(q.sort) < 0) return fail(400, "bad_filter", "sort is slowest, newest or sql");
        var rs = profDb.reqs.filter(function (r) { return String(r.profile) === String(id) && (!q.route || r.route === q.route) && (!q.min_ms || r.duration_ms >= +q.min_ms); });
        var key = q.sort === "newest" ? function (r) { return Date.parse(r.at); } : q.sort === "sql" ? function (r) { return r.sql_ms; } : function (r) { return r.duration_ms; };
        rs.sort(function (a, b) { return key(b) - key(a); });
        var off = +q.offset || 0, lim = +q.limit || 50;
        return reply({ data: rs.slice(off, off + lim).map(function (r) { var c = clone(r); delete c.statements; delete c.profile; return c; }), total: rs.length });
      },
      request: function (id, rid) {
        if (db.role !== "owner") return fail(403, "forbidden", PROFILE_FORBIDDEN);
        var r = profDb.reqs.filter(function (x) { return String(x.profile) === String(id) && String(x.id) === String(rid); })[0];
        if (!r) return fail(404, "not_found", "Rekaman tidak ditemukan.");
        var c = clone(r); delete c.profile; return reply(c);
      }
    };

    function fileList() { return Object.keys(db.files).sort().map(function (k) { var f = db.files[k], o = { path: f.path, kind: f.kind, layer: f.layer, lines: f.lines, sha: f.sha }; if (f.app) o.app = f.app; return o; }); }
    function prefixMatch(kind, q) { return !q || kind === q || kind.indexOf(q + ".") === 0 || kind.indexOf(q) === 0; }

    return {
      me: function () { return reply(me()); },
      meta: function () { var m = clone(db.meta), u = me().user; m.user = { email: u.email, name: u.full_name, roles: u.roles }; return reply(m); },
      status: function () { var s = db.status; s.uptime_s = Math.round(seed.status.uptime_s + (Date.now() - started) / 1000); return reply(s); },
      jobs: function (q) { return reply({ data: db.jobs.filter(function (j) { return !q.state || j.state === q.state; }) }); },
      jobsPage: demoJobs.page, job: demoJobs.get, replayJob: demoJobs.replay,
      errors: demoErrors.list, errorGroup: demoErrors.get, resolveError: demoErrors.resolve,
      profiles: demoProfiles.list, startProfile: demoProfiles.start, stopProfile: demoProfiles.stop, deleteProfile: demoProfiles.remove,
      profile: demoProfiles.get, profileRequests: demoProfiles.requests, profileRequest: demoProfiles.request,
      audit: function (q) {
        if (q.org && ["kopi-senja", "cv-maju-jaya"].indexOf(q.org) < 0) return fail(403, "forbidden", "you are not a member of " + q.org);
        return reply({ data: db.audit.filter(function (a) { return prefixMatch(a.kind, q.kind) && (!q.actor || a.actor === q.actor) && (!q.org || a.org === q.org); }).slice(0, q.limit || 50) });
      },
      changesets: function () { return reply({ data: db.changesets.map(publicCs) }); },
      /** Sampah (contract 0104): two deleted records of kopi-senja; restoring and purging happen in the app. */
      trash: function () {
        var day = 86400000, now = Date.now();
        return reply({ retention_days: 30, next: null, data: [
          { id: "12", uid: "6f1c2b8e-1d2a-4c3b-9e4f-5a6b7c8d9e0f", model: "customer", model_label: "Pelanggan", name: "CUST-0031", title: "Warung Bu Sari",
            deleted_at: new Date(now - 2 * day).toISOString(), deleted_by: "kasir@kopisenja.id", actor_kind: "person", via: "api",
            purge_at: new Date(now + 28 * day).toISOString(), attachments: 1, can_restore: true, can_purge: true },
          { id: "9", uid: "0b7c2d4e-5f60-4a71-8b92-a3b4c5d6e7f8", model: "sales_invoice", model_label: "Faktur penjualan", name: "DRAFT-K7Q2M", title: "CV Maju Jaya",
            deleted_at: new Date(now - 26 * day).toISOString(), deleted_by: "ceo@saga.co.id", actor_kind: "person", via: "api",
            purge_at: new Date(now + 4 * day).toISOString(), attachments: 0, can_restore: true, can_purge: true }] });
      },
      catalogue: function () { return reply(clone(db.catalogue || { modules: [], apps: [], connectors: [] })); },
      /** Connector health in demo mode (contract 0080), made from the simulated /system/status counts. */
      connectorsHealth: function () {
        if (db.role !== "owner") return fail(403, "forbidden", HEALTH_FORBIDDEN);
        return reply({ org: "kopi-senja", at: nowIso(), connectors: (db.status.connectors || []).map(function (c) { return demoHealth(c.name, false); }) });
      },
      connectorHealth: function (name) {
        if (db.role !== "owner") return fail(403, "forbidden", HEALTH_FORBIDDEN);
        if (!(db.meta.connectors || {})[name] && !demoConnector(name)) return fail(404, "not_found", "no connector " + name);
        return reply(demoHealth(name, true));
      },
      /** Connector secrets in demo mode (contract 0017 §3): the db driver, write-only. Only set/hint/version are kept,
       *  never the value. */
      connectorAuth: function (name) {
        var c = demoConnector(name);
        if (db.role !== "owner") return fail(403, "forbidden", SECRETS_FORBIDDEN);
        if (!c) return fail(404, "not_found", "no connector " + name);
        return reply({ connector: name, org: "kopi-senja", driver: "db", writable: true, fields: (c.auth || []).map(function (f) {
          return { field: f.name, label: f.label, secret: f.secret, required: f.required, set: !!f.set, hint: f.hint || undefined, version: f.version || undefined, set_by: f.set_by || undefined, set_at: f.set_at || undefined };
        }) });
      },
      setConnectorAuth: function (name, field, value) {
        var c = demoConnector(name), f = c && (c.auth || []).filter(function (x) { return x.name === field; })[0];
        if (db.role !== "owner") return fail(403, "forbidden", SECRETS_FORBIDDEN);
        if (!c) return fail(404, "not_found", "no connector " + name);
        if (!f) return fail(404, "unknown_field", "Penghubung ini tidak punya field itu.");
        if (!value) return fail(400, "empty_value", "Nilai tidak boleh kosong; untuk menghapus pakai DELETE.");
        f.set = true; f.version = (f.version || 0) + 1; f.hint = f.secret && value.length >= 16 ? value.slice(-4) : ""; f.set_by = me().user.email; f.set_at = nowIso();
        demoConnectorState(c);
        db.audit.unshift({ at: nowIso(), org: "kopi-senja", actor: me().user.email, kind: "secret.set", target: "connector/" + name, summary: "secret " + field + " set (version " + f.version + ")" });
        return reply({});
      },
      clearConnectorAuth: function (name, field) {
        var c = demoConnector(name), f = c && (c.auth || []).filter(function (x) { return x.name === field; })[0];
        if (db.role !== "owner") return fail(403, "forbidden", SECRETS_FORBIDDEN);
        if (!f) return fail(404, "unknown_field", "Penghubung ini tidak punya field itu.");
        f.set = false; f.hint = f.version = f.set_by = f.set_at = undefined;
        demoConnectorState(c);
        db.audit.unshift({ at: nowIso(), org: "kopi-senja", actor: me().user.email, kind: "secret.delete", target: "connector/" + name, summary: "secret " + field + " deleted" });
        return reply({});
      },
      /** OAuth consent in demo mode (contract 0090 §4): Sambungkan connects at once (there is no vendor to visit) and
       *  Putuskan clears the tokens; nothing holds a token value. */
      connectorOAuth: function (name) {
        var c = demoConnector(name);
        if (db.role !== "owner") return fail(403, "forbidden", SECRETS_FORBIDDEN);
        if (!c) return fail(404, "not_found", "no connector " + name);
        var cs = c.consent, k = c.oauth || {};
        return reply({ connector: name, supported: !!cs, app: cs && cs.app ? { source: cs.app, name: name } : null, connected: !!(cs && cs.connected),
          account: cs && cs.connected ? k.account || null : null, scopes: cs && cs.connected ? k.scopes || [] : [], connected_at: cs && cs.connected ? k.at : null,
          connected_by: cs && cs.connected ? k.by : null, redirect_uri: "https://demo.rangka.local/api/v1/connectors/oauth/callback", revocable: !!cs, driver_writable: true });
      },
      startConnectorOAuth: function (name) {
        var c = demoConnector(name);
        if (db.role !== "owner") return fail(403, "forbidden", SECRETS_FORBIDDEN);
        if (!c || !c.consent) return fail(409, "consent_unsupported", "Konektor ini belum bisa disambungkan lewat tombol; isi kuncinya di bagian Kunci.");
        if (!c.consent.app) return fail(409, "oauth_app_missing", "Belum ada aplikasi OAuth untuk konektor ini. Isi Client ID (dan Client secret) aplikasimu di bagian Kunci, atau minta pengelola situs memasang aplikasi bersama.");
        c.consent.connected = true;
        c.oauth = { account: "pemilik@kopisenja.id", scopes: ["read"], at: nowIso(), by: me().user.email };
        (c.auth || []).forEach(function (f) { if (f.name === "access_token" || f.name === "refresh_token") { f.set = true; f.version = (f.version || 0) + 1; f.set_by = me().user.email; f.set_at = nowIso(); } });
        demoConnectorState(c);
        audit(me().user.email, "connector.oauth_connected", "connector/" + name, "OAuth consent connected", "kopi-senja");
        return reply({ authorize_url: null, demo: true });
      },
      disconnectConnectorOAuth: function (name) {
        var c = demoConnector(name);
        if (db.role !== "owner") return fail(403, "forbidden", SECRETS_FORBIDDEN);
        if (!c || !c.consent) return fail(409, "consent_unsupported", "Konektor ini tidak disambungkan lewat tombol; hapus kuncinya di bagian Kunci.");
        c.consent.connected = false; c.oauth = null;
        (c.auth || []).forEach(function (f) { if (f.name === "access_token" || f.name === "refresh_token") { f.set = false; f.hint = f.version = f.set_by = f.set_at = undefined; } });
        demoConnectorState(c);
        audit(me().user.email, "connector.oauth_disconnected", "connector/" + name, "OAuth consent disconnected", "kopi-senja");
        return reply({ revoked: true });
      },
      changeset: function (id) { var c = findCs(id); return c ? reply(publicCs(c)) : fail(404, "not_found", "Change set " + id + " tidak ada"); },
      propose: function (body) {
        var cs = clone(body) || {}, errs = [];
        if (!cs.title || cs.title.length < 3) errs.push({ field: "title", code: "required", message: "Judul minimal 3 huruf" });
        if (!cs.ops || !cs.ops.length) errs.push({ field: "ops", code: "required", message: "Minimal satu op" });
        if (errs.length) return fail(422, "invalid", errs[0].message, { errors: errs, warnings: [] });
        cs.id = "cs_" + Math.random().toString(36).slice(2, 10);
        cs.layers = cs.ops.map(function (o) { return layerOf(o.path); }).filter(function (x, i, a) { return a.indexOf(x) === i; }).sort();
        cs.risk = computeRisk(cs.ops, db.meta, function (p) { return !!db.files[p]; }); cs.status = "proposed"; cs.created_at = cs.updated_at = nowIso();
        cs.author = { kind: "user", id: me().user.email };
        cs.history = [{ status: "proposed", at: nowIso(), by: cs.author.id }];
        db.changesets.unshift(cs);
        audit(cs.author.id, "changeset.proposed", cs.id, cs.title + " · proposed", cs.org);
        emit("changeset", { id: cs.id, status: "proposed" });
        return reply(publicCs(cs));
      },
      transition: transition,
      /** POST /api/v1/catalogue/propose in demo mode: the same config.rk patch and refusals as the kernel (contract 0036 §4). */
      catalogueChange: function (body) {
        body = body || {};
        var self = this, cat = db.catalogue || {}, units = (cat.modules || []).concat(cat.apps || []);
        var add = body.add || [], rm = body.remove || [];
        if ((body.connect || []).length) return fail(422, "catalogue_connect_unavailable", "Menyambungkan konektor dari katalog belum tersedia");
        if (!add.length && !rm.length) return fail(422, "catalogue_nothing_to_do", "Pilih modul atau app yang mau dipasang atau dilepas");
        var cfg = (db.files["config.rk"] || {}).parsed || {}, apps = (cfg.apps || []).slice(), mods = cfg.modules || null, patch = [], appsChanged = false, addT = [], rmT = [];
        function unit(n) { return units.filter(function (u) { return u.name === n; })[0]; }
        function title(u) { return (u.title && (u.title.id || u.title.en)) || u.name; }
        for (var i = 0; i < add.length; i++) {
          var u = unit(add[i]);
          if (!u) return fail(422, "catalogue_unknown", "\"" + add[i] + "\" tidak ada di katalog");
          if (u.installed) return fail(422, "catalogue_nothing_to_do", title(u) + " sudah terpasang");
          if (u.in_plan === false) return fail(422, u.kind === "module" ? "module_not_in_plan" : "app_not_in_plan", title(u) + " tidak termasuk paket " + (u.plan || ""));
          if (u.kind === "app") { apps.push(u.name); appsChanged = true; }
          else patch.push(mods ? { op: "add", path: "/modules/" + u.name, value: "^" + String(u.version || "1.0").split(".").slice(0, 2).join(".") }
            : { op: "add", path: "/modules", value: (function () { var m = {}; m[u.name] = "^" + String(u.version || "1.0").split(".").slice(0, 2).join("."); return m; })() });
          addT.push(title(u));
        }
        for (var j = 0; j < rm.length; j++) {
          var r = unit(rm[j]);
          if (!r) return fail(422, "catalogue_unknown", "\"" + rm[j] + "\" tidak ada di katalog");
          if (!r.installed) return fail(422, "catalogue_nothing_to_do", title(r) + " belum terpasang");
          if (r.kind === "app" && apps.indexOf(r.name) >= 0) { apps = apps.filter(function (a) { return a !== r.name; }); appsChanged = true; }
          else if (r.kind === "module" && mods && mods[r.name]) patch.push({ op: "remove", path: "/modules/" + r.name });
          else return fail(422, "catalogue_nothing_to_do", title(r) + " dipasang karena dibutuhkan " + ((r.required_by || []).join(", ") || "bagian lain") + "; lepas itu dulu");
          rmT.push(title(r));
        }
        if (appsChanged) patch.unshift({ op: cfg.apps ? "replace" : "add", path: "/apps", value: apps });
        var t = (addT.length ? ["Pasang " + addT.join(", ")] : []).concat(rmT.length ? [(addT.length ? "lepas " : "Lepas ") + rmT.join(", ")] : []).join("; ");
        return self.propose({ title: t, reason: "Dari katalog Modul dan sambungan", ops: [{ op: "patch", path: "config.rk", patch: patch }] }).then(function (cs) {
          findCs(cs.id).source = "catalogue";
          return transition(cs.id, "validate");
        }).then(function (v) { return v.status === "validated" ? transition(v.id, "preview") : v; });
      },
      /** GET /api/v1/packages in demo mode: installed, detached, updates and the index line (contract 0004 §5). ?request_only=1 shows the gates. */
      packages: function () {
        var st = clone((db.packages || {}).status || { installed: [], detached: [], updates: [], index: {} });
        st.index.request_only = requestOnly(); st.index.offline = st.index.offline || requestOnly();
        return reply(st);
      },
      /** GET /api/v1/scripts in demo mode (contract 0108 §7): owner and head office. */
      scripts: function () {
        if (["owner", "head_office"].indexOf(db.role) < 0) return fail(403, "forbidden", "Hanya pemilik atau kantor pusat yang bisa melihat skrip.");
        return reply({ scripts: demoScripts().map(function (x) { var c = clone(x); delete c.code; delete c.manifest; delete c.runs_log; return c; }) });
      },
      script: function (name) {
        if (["owner", "head_office"].indexOf(db.role) < 0) return fail(403, "forbidden", "Hanya pemilik atau kantor pusat yang bisa melihat skrip.");
        var x = demoScripts().filter(function (s) { return s.name === name; })[0];
        if (!x) return fail(404, "not_found", "Skrip tidak ditemukan.");
        var c = clone(x); delete c.runs_log; return reply(c);
      },
      scriptRuns: function (name) {
        var x = demoScripts().filter(function (s) { return s.name === name; })[0];
        if (!x) return fail(404, "not_found", "Skrip tidak ditemukan.");
        return reply({ runs: clone(x.runs_log || []) });
      },
      disableScript: function (name) {
        if (db.role !== "owner") return fail(403, "forbidden", "Hanya pemilik usaha yang masuk lewat browser yang bisa mematikan skrip.");
        var x = demoScripts().filter(function (s) { return s.name === name; })[0];
        if (!x) return fail(404, "not_found", "Skrip tidak ditemukan.");
        var changed = !x.disabled;
        if (changed) x.disabled = { disabled_at: nowIso(), disabled_by: "ceo@saga.co.id", version: x.version };
        return reply({ script: name, disabled: true, changed: changed, at: nowIso() });
      },
      /** GET /api/v1/patches in demo mode: the installed units' data patches and this org's record (contract 0134 §6). */
      patches: function () {
        return reply({ patches: clone((db.packages || {}).patches || []) });
      },
      packagesRefresh: function () {
        if (requestOnly()) return fail(409, "package_fetch_unavailable", "Kernel ini hanya menerima usulan (request-only): indeks paket tidak diambil dari jaringan");
        var ix = db.packages.status.index; ix.serial += 1; ix.refreshed_at = nowIso();
        return reply({ serial: ix.serial, refreshed_at: ix.refreshed_at });
      },
      packagesDetached: function (model, q) {
        if (db.role !== "owner") return fail(403, "forbidden", "Baris paket yang dilepas hanya untuk pemilik");
        var rows = ((db.packages || {}).rows || {})[model];
        if (!rows) return fail(404, "not_found", model + " bukan model paket yang dilepas");
        var off = (q && q.offset) || 0, lim = (q && q.limit) || 50;
        return reply({ data: clone(rows.slice(off, off + lim)), total: rows.length });
      },
      /** POST /api/v1/packages/plan and /purge in demo mode: one canned story (pipeline 1.0.0 to 2.0.0 breaks custom/deal.rk), the other
       *  operations are generic. The change sets carry preview.packages (changeset.PackagesDiff). */
      packagesPlan: function (body) {
        body = body || {};
        var ins = body.install || [], up = body.upgrade, un = body.uninstall || [], st = db.packages.status;
        var kinds = (ins.length ? 1 : 0) + (up ? 1 : 0) + (un.length ? 1 : 0);
        if (kinds > 1) return fail(422, "bad_request", "Pasang dan lepas tidak bisa dalam satu change set; usulkan satu per satu");
        if (!kinds) return fail(422, "bad_request", "Pilih paket yang mau dipasang, diperbarui atau dilepas");
        var d = { units: [], steps: [], data_steps: [], conflicts: [], changed: [], dormant: [], rows: {}, risks: ["high: changes installed packages"] }, title, valid = true;
        function inst(n) { return st.installed.filter(function (u) { return u.name === n; })[0]; }
        function upd(n) { return st.updates.filter(function (u) { return u.name === n; })[0]; }
        if (up) {
          var names = up.length ? up : st.updates.map(function (u) { return u.name; }), parts = [];
          for (var i = 0; i < names.length; i++) {
            var u = upd(names[i]), cur = inst(names[i]);
            if (!cur) return fail(422, "bad_request", names[i] + " belum terpasang");
            if (!u) return fail(422, "bad_request", "Tidak ada versi baru untuk " + names[i]);
            if (u.major && !body.to) return fail(422, "bad_request", names[i] + " " + u.to + " di luar rentang versi di config.rk; sebutkan rentang baru (to)");
            if (names[i] === "pipeline") { d = clone(db.packages.upgrade); valid = false; }
            else d.units.push({ name: u.name, kind: cur.kind, from: u.from, to: u.to, change: "upgrade", source: cur.source, key: cur.key, changelog: u.changelog });
            parts.push(u.name + " " + u.from + " \u2192 " + u.to);
          }
          title = "Perbarui " + parts.join(", ");
        } else if (ins.length) {
          d.units = ins.map(function (n) { return { name: n, kind: "module", to: "1.0.0", change: inst(n) ? "reattach" : "install", source: "index", key: "rangka-2026-a" }; });
          title = "Pasang " + ins.join(", ");
        } else {
          for (var j = 0; j < un.length; j++) {
            var c = inst(un[j]);
            if (!c) return fail(422, "bad_request", un[j] + " belum terpasang");
            d.units.push({ name: c.name, kind: c.kind, from: c.version, change: "uninstall", source: c.source, key: c.key });
          }
          title = "Lepas " + un.join(", ");
        }
        return packageCs(title, d, valid, "package");
      },
      packagesPurge: function (name, confirm) {
        if (db.role !== "owner") return fail(403, "forbidden", "Hapus data hanya bisa diusulkan pemilik");
        var u = db.packages.status.detached.filter(function (x) { return x.name === name; })[0];
        if (confirm !== name) return fail(422, "bad_request", "Ketik nama paket (" + name + ") untuk mengonfirmasi");
        if (!u) return fail(409, "purge_refused", name + " belum dilepas; lepas dulu");
        var d = { units: [{ name: u.name, kind: u.kind, from: u.version, change: "purge" }], steps: [], data_steps: [], conflicts: [], changed: [], dormant: [], rows: clone(u.rows),
          risks: ["high: menghapus permanen tabel " + u.name + " (" + Object.keys(u.rows).join(", ") + ") setelah cadangan seluruh instalasi; tidak bisa dikembalikan"] };
        return packageCs("Hapus data " + u.name, d, true, "package-purge");
      },
      mappings: function (q) { return reply({ data: db.mappings.filter(function (m) { return !q.connector || m.source.connector === q.connector; }).map(demoMappingEntry) }); },
      mapping: function (name) { var m = demoMapping(name); return m ? reply(demoMappingDetail(m)) : fail(404, "not_found", "no mapping " + name); },
      mappingPreview: function (body) { return demoMappingPreview(body || {}); },
      /** Identity settings in demo mode (contract 0096 §1): the same shapes as GET/PUT /api/v1/sso, kept in memory. */
      sso: function () {
        if (db.role !== "owner") return fail(403, "forbidden", SSO_FORBIDDEN);
        return reply(ssoView());
      },
      saveSSO: function (body) {
        if (db.role !== "owner") return fail(403, "forbidden", SSO_FORBIDDEN);
        if (body.enabled && (!body.idp_entity_id || !body.idp_sso_url || !(body.idp_certs || []).length)) return fail(422, "bad_request", "Entity ID, alamat SSO dan sertifikat penyedia wajib diisi.", { error: { code: "bad_request", message: "Entity ID, alamat SSO dan sertifikat penyedia wajib diisi.", field: !body.idp_entity_id ? "idp_entity_id" : !body.idp_sso_url ? "idp_sso_url" : "idp_certs" } });
        if (body.sso_required && !body.enabled) return fail(422, "bad_request", "Aktifkan masuk dengan SSO dulu sebelum mewajibkannya.", { error: { code: "bad_request", message: "Aktifkan masuk dengan SSO dulu sebelum mewajibkannya.", field: "sso_required" } });
        ssoState.settings = Object.assign({}, body, { org: "kopi-senja", updated_by: me().user.email, updated_at: nowIso() });
        ssoState.saved = true;
        db.audit.unshift({ at: nowIso(), org: "kopi-senja", actor: me().user.email, kind: "sso.updated", target: "org/kopi-senja", summary: "identity settings changed" });
        return reply(ssoView());
      },
      deleteSSO: function () {
        if (db.role !== "owner") return fail(403, "forbidden", SSO_FORBIDDEN);
        ssoState = newSSOState();
        return reply({});
      },
      ssoMetadata: function () {
        return reply({ idp_entity_id: "https://sts.contoh.example/adfs/services/trust", idp_sso_url: "https://sts.contoh.example/adfs/ls/", idp_certs: [DEMO_CERT] });
      },
      createSCIMToken: function (body) {
        if (!ssoState.saved) return fail(409, "sso_not_configured", "Simpan pengaturan SSO dulu sebelum membuat token SCIM.");
        var t = { id: ++seq, name: body.name || "", created_by: me().user.email, created_at: nowIso(), last_used_at: null, expires_at: null };
        ssoState.tokens.push(t);
        return reply(Object.assign({ token: "rks_demo" + Math.random().toString(36).slice(2, 12) + "xxxxxxxxxxxxxxxxxxxxxxxxxxxx" }, t));
      },
      revokeSCIMToken: function (id) {
        ssoState.tokens = ssoState.tokens.filter(function (t) { return t.id !== id; });
        return reply({});
      },
      linkSSO: function () { return fail(409, "demo_only", "Mode demo: hubungkan akun SSO hanya di kernel sungguhan."); },
      ackSPKey: function () { return reply({}); },
      /** Directory settings in demo mode (contract 0153 §1): the shapes of GET/PUT /api/v1/sso/ldap, in memory. */
      ldap: function () {
        if (db.role !== "owner") return fail(403, "forbidden", SSO_FORBIDDEN);
        return reply(ldapView());
      },
      saveLDAP: function (body) {
        if (db.role !== "owner") return fail(403, "forbidden", SSO_FORBIDDEN);
        var bad = function (field, message) { return fail(422, "bad_request", message, { error: { code: "bad_request", message: message, field: field } }); };
        var pwSet = body.bind_password !== undefined ? !!body.bind_password : ldapState.settings.bind_password_set;
        if (body.url && !/^ldaps?:\/\/[^/?#@]+$/.test(body.url)) return bad("url", "Alamat server harus ldaps://host[:port] atau ldap://host[:port].");
        if (/^ldap:/.test(body.url || "") && !body.start_tls) return bad("url", "Pakai ldaps:// atau StartTLS.");
        if (body.enabled && !body.url) return bad("url", "Alamat server wajib diisi.");
        if (body.enabled && !body.bind_dn) return bad("bind_dn", "Akun layanan wajib diisi.");
        if (body.enabled && !pwSet) return bad("bind_password", "Kata sandi akun layanan wajib diisi.");
        if (body.enabled && !body.user_base) return bad("user_base", "Base pengguna wajib diisi.");
        if (body.require_group && !(body.role_map || []).length) return bad("require_group", "Isi minimal satu baris grup → peran dulu.");
        if (body.required && !body.enabled) return bad("required", "Aktifkan masuk dengan LDAP dulu sebelum mewajibkannya.");
        var st = Object.assign({}, body, { org: "kopi-senja", bind_password_set: pwSet, updated_by: me().user.email, updated_at: nowIso() });
        delete st.bind_password;
        ldapState.settings = st;
        ldapState.saved = true;
        db.audit.unshift({ at: nowIso(), org: "kopi-senja", actor: me().user.email, kind: "ldap.updated", target: "org/kopi-senja", summary: "directory settings changed" });
        return reply(ldapView());
      },
      deleteLDAP: function () {
        if (db.role !== "owner") return fail(403, "forbidden", SSO_FORBIDDEN);
        ldapState = newLDAPState();
        return reply({});
      },
      testLDAP: function (body) {
        if (!ldapState.saved) return fail(404, "not_found", "Simpan pengaturan LDAP dulu.");
        if (!body || !body.username) return reply({ ok: true });
        return reply({ ok: true, found: true, user: { dn: "uid=" + body.username + "," + (ldapState.settings.user_base || "ou=people,dc=contoh,dc=co,dc=id"),
          email: body.username + "@contoh.co.id", name: "Contoh Pengguna", disabled: false, role: "sales_rep",
          groups: [{ dn: "cn=kasir,ou=groups,dc=contoh,dc=co,dc=id", name: "kasir" }] } });
      },
      orgs: function () { return reply({ data: db.orgs }); },
      members: function (id) { return db.members[id] ? reply({ data: db.members[id] }) : fail(404, "not_found", "Organisasi tidak ada"); },
      unlockMember: function (userId) {
        Object.keys(db.members).forEach(function (org) { db.members[org].forEach(function (m) { if (String(m.id) === String(userId)) m.locked = false; }); });
        return reply(null);
      },
      file: function (path) { var f = db.files[path]; return f ? reply({ path: f.path, kind: f.kind, layer: f.layer, text: f.text, parsed: f.parsed, sha: f.sha, source: f.source }) : fail(404, "not_found", "no metadata file " + path); },
      files: function () { return reply({ data: fileList() }); },
      subscribe: function (fn, models) { var l = { fn: fn, models: models }; listeners.push(l); startStream(); return function () { listeners = listeners.filter(function (x) { return x !== l; }); if (!listeners.length && timer) { clearInterval(timer); timer = null; } }; },
      webhooks: hooks,
      setRole: function (r) { db.role = r; emit("session", { role: r }); }
    };
  }

  /* ---------- kernel client */

  var DEMO_PROCESSES = ["lead_to_cash", "quote_to_cash"];
  function demoProcess(name) {
    if (DEMO_PROCESSES.indexOf(name) < 0) return Promise.reject(ApiError(404, "not_found", "Proses " + name + " tidak ada"));
    return fetch("../canvas/testdata/" + name + ".json").then(function (r) { if (!r.ok) throw ApiError(404, "not_found", "Contoh proses " + name + " tidak bisa dimuat"); return r.json(); });
  }
  function demoProcesses() {
    return Promise.all(DEMO_PROCESSES.map(function (n) { return demoProcess(n); })).then(function (all) {
      return all.map(function (g) { return { name: g.name, label: g.label, inferred: !!g.inferred, stages: (g.groups || []).length, source: g.source }; });
    });
  }

  function RangkaConsoleAPI(opts) {
    opts = opts || {};
    var base = (opts.baseUrl || "").replace(/\/$/, ""), timeout = opts.timeout || 2500;
    var search = opts.search != null ? opts.search : (global.location ? global.location.search : "");
    var forceDemo = opts.demo === true || /[?&]demo=(1|true)\b/.test(search);
    var demo = null, mode = null, modeReason = "";

    function http(method, path, body) {
      var ctl = typeof AbortController !== "undefined" ? new AbortController() : null;
      var t = ctl ? setTimeout(function () { ctl.abort(); }, opts.requestTimeout || 15000) : null;
      return fetch(base + path, { method: method, credentials: "include", signal: ctl ? ctl.signal : undefined,
        headers: Object.assign({ Accept: "application/json" }, body ? { "Content-Type": "application/json" } : {}, opts.token ? { Authorization: "Bearer " + opts.token } : {}),
        body: body ? JSON.stringify(body) : undefined })
        .then(function (r) {
          if (t) clearTimeout(t);
          var ct = r.headers.get("content-type") || "";
          var parse = ct.indexOf("json") >= 0 ? r.json() : r.text().then(function (x) { return { text: x }; });
          return parse.then(function (data) {
            if (!r.ok) {
              var e = (data && data.error) || {};
              var msg = e.message || (data && data.errors && data.errors[0] && data.errors[0].message) || r.statusText;
              throw ApiError(r.status, e.code || (r.status === 422 ? "invalid" : "http_" + r.status), msg, data);
            }
            return data;
          });
        }, function (err) { if (t) clearTimeout(t); throw ApiError(0, "network", err && err.name === "AbortError" ? "Kernel tidak menjawab" : "Kernel tidak bisa dihubungi", null); });
    }
    /** GET as a Blob with the same credentials and error mapping as http (cookie or Authorization: Bearer). */
    function httpBlob(path) {
      return fetch(base + path, { credentials: "include", headers: Object.assign({ Accept: "text/csv" }, opts.token ? { Authorization: "Bearer " + opts.token } : {}) }).then(function (r) {
        if (r.ok) return r.blob();
        return r.text().then(function (t) { var e = {}; try { e = (JSON.parse(t) || {}).error || {}; } catch (x) {} throw ApiError(r.status, e.code || "http_" + r.status, e.message || r.statusText, null); });
      }, function () { throw ApiError(0, "network", "Kernel tidak bisa dihubungi", null); });
    }
    function get(p) { return http("GET", p); }
    function post(p, b) { return http("POST", p, b || {}); }
    function qs(o) { var s = Object.keys(o || {}).filter(function (k) { return o[k] != null && o[k] !== ""; }).map(function (k) { return encodeURIComponent(k) + "=" + encodeURIComponent(o[k]); }).join("&"); return s ? "?" + s : ""; }
    function enc(path) { return path.split("/").map(encodeURIComponent).join("/"); }
    /** Try the v0.1 path, then the v0 alias when the kernel answers 404/405. */
    function getAlt(p1, p2) { return get(p1).catch(function (e) { if (e.status === 404 || e.status === 405) return get(p2); throw e; }); }

    function useDemo(reason) { demo = demo || DemoBackend(global.RANGKA_CONSOLE_DEMO, opts); mode = "demo"; modeReason = reason; return { mode: mode, reason: reason }; }

    function connect() {
      if (forceDemo) return Promise.resolve(useDemo("?demo=1"));
      var probe = new Promise(function (res, rej) {
        var done = false, timer = setTimeout(function () { if (!done) { done = true; rej(ApiError(0, "timeout", "Kernel tidak menjawab dalam " + timeout / 1000 + " detik")); } }, timeout);
        fetch(base + "/api/v1/system/status", { credentials: "include", headers: Object.assign({ Accept: "application/json" }, opts.token ? { Authorization: "Bearer " + opts.token } : {}) }).then(function (r) {
          if (done) return; done = true; clearTimeout(timer);
          var ct = r.headers.get("content-type") || "";
          if (r.status === 401 || r.status === 403) return res({ mode: "kernel", auth: false });
          if (!r.ok || ct.indexOf("json") < 0) return rej(ApiError(r.status, "not_kernel", "Tidak ada kernel di " + (base || global.location.origin) + " (HTTP " + r.status + ")"));
          res({ mode: "kernel", auth: true });
        }, function () { if (done) return; done = true; clearTimeout(timer); rej(ApiError(0, "network", "Kernel tidak bisa dihubungi")); });
      });
      return probe.then(function (info) { mode = "kernel"; modeReason = base || (global.location ? global.location.host : "same origin"); info.reason = modeReason; return info; },
        function (e) { return useDemo(e.message); });
    }

    function pick(kernel, demoFn) { return function () { var a = arguments; return mode === "demo" ? demoFn.apply(null, a) : kernel.apply(null, a); }; }

    return {
      connect: connect,
      get mode() { return mode; },
      get modeReason() { return modeReason; },
      baseUrl: base,

      /* session: me() is normalised to {id,email,name,org,roles,approver} */
      me: pick(function () { return get("/auth/me").then(normMe); }, function () { return demo.me().then(normMe); }),
      login: pick(function (email, password) { return post("/auth/login", { email: email, password: password }); }, function () { return demo.me(); }),
      logout: pick(function () { return post("/auth/logout"); }, function () { return Promise.resolve({}); }),

      /* metadata */
      meta: pick(function () { return get("/api/v1/meta"); }, function () { return demo.meta(); }),
      /** GET /api/v1/files/{path} → {path, kind, layer, text, parsed}; falls back to the v0 /files/meta/{path} alias. */
      file: pick(function (path) { return getAlt("/api/v1/files/" + enc(path), "/api/v1/files/meta/" + enc(path)); }, function (p) { return demo.file(p); }),
      /** GET /api/v1/files → [{path, kind, layer, app?, lines, sha}]; falls back to /files/meta. */
      files: pick(function () { return getAlt("/api/v1/files", "/api/v1/files/meta").then(function (r) { return list(r).map(function (f) { return typeof f === "string" ? { path: f, layer: layerOf(f) } : f; }); }); },
        function () { return demo.files().then(list); }),

      /* system */
      status: pick(function () { return get("/api/v1/system/status"); }, function () { return demo.status(); }),
      /** GET /api/v1/catalogue → {modules, apps, connectors}: everything installable, installed or not (contract 0036). */
      catalogue: pick(function () { return get("/api/v1/catalogue"); }, function () { return demo.catalogue(); }),
      /** POST /api/v1/catalogue/propose {add, remove} → the change set, validated and previewed (contract 0036 §4). */
      catalogueChange: pick(function (body) { return post("/api/v1/catalogue/propose", body); }, function (body) { return demo.catalogueChange(body); }),
      /** GET /api/v1/packages → {installed, detached, updates, index} (contract 0004 §5). Needs the right to propose changes. */
      packages: pick(function () { return get("/api/v1/packages"); }, function () { return demo.packages(); }),
      /** POST /api/v1/packages/plan {install|upgrade|uninstall: [names], to?} → the change set, validated and previewed with preview.packages.
       *  Install mixed with uninstall is 422. */
      packagesPlan: pick(function (body) { return post("/api/v1/packages/plan", body); }, function (body) { return demo.packagesPlan(body); }),
      /** GET /api/v1/scripts → {scripts: [{name, label, unit, model, on, runs, async, run_as, schedule, path, callers, limits, version, file,
       *  disabled, stats}]} (contract 0108 §7). Owner and head office. */
      scripts: pick(function () { return get("/api/v1/scripts"); }, function () { return demo.scripts(); }),
      /** GET /api/v1/scripts/{name} → the script with its code and manifest. */
      script: pick(function (name) { return get("/api/v1/scripts/" + encodeURIComponent(name)); }, function (name) { return demo.script(name); }),
      /** GET /api/v1/scripts/{name}/runs → {runs}: the run log, newest first, kept 14 days. */
      scriptRuns: pick(function (name, q) { return get("/api/v1/scripts/" + encodeURIComponent(name) + "/runs" + qs(q)); }, function (name) { return demo.scriptRuns(name); }),
      /** POST /api/v1/scripts/{name}/disable → {script, disabled, changed}: the owner's switch, without a change set (contract 0108 §6). */
      disableScript: pick(function (name) { return post("/api/v1/scripts/" + encodeURIComponent(name) + "/disable"); }, function (name) { return demo.disableScript(name); }),
      /** GET /api/v1/patches → {patches: [{unit, name, since, label, file, applied_at, baseline, created, updated, deleted}]} (contract 0134 §6). */
      patches: pick(function () { return get("/api/v1/patches"); }, function () { return demo.patches(); }),
      /** POST /api/v1/packages/refresh → {serial, refreshed_at}. 409 package_fetch_unavailable on a request-only kernel. */
      packagesRefresh: pick(function () { return post("/api/v1/packages/refresh"); }, function () { return demo.packagesRefresh(); }),
      /** POST /api/v1/packages/purge {name, confirm} → the purge change set (owner only). Apply stays with the operator: 409 purge_needs_operator. */
      packagesPurge: pick(function (name, confirm) { return post("/api/v1/packages/purge", { name: name, confirm: confirm }); }, function (name, confirm) { return demo.packagesPurge(name, confirm); }),
      /** GET /api/v1/packages/detached/{model}?limit=&offset= → {data, total}: the owner's read-only rows of a detached model. */
      packagesDetached: pick(function (model, q) { return get("/api/v1/packages/detached/" + encodeURIComponent(model) + qs({ limit: q && q.limit, offset: q && q.offset })); },
        function (model, q) { return demo.packagesDetached(model, q); }),
      /** The same rows as a CSV file, fetched through the adapter (cookie or bearer token) and saved from a blob. Resolves to false in demo mode. */
      packagesDetachedCsv: function (model) {
        if (mode === "demo") return Promise.resolve(false);
        return httpBlob("/api/v1/packages/detached/" + encodeURIComponent(model) + "?format=csv").then(function (blob) {
          var url = URL.createObjectURL(blob), a = document.createElement("a");
          a.href = url; a.download = model + ".csv"; document.body.appendChild(a); a.click(); document.body.removeChild(a);
          setTimeout(function () { URL.revokeObjectURL(url); }, 1000);
          return true;
        });
      },
      /** GET /api/v1/connectors/{c}/auth → {driver, writable, fields: [{field, label, secret, required, set, hint, version, set_by, set_at}]}.
       *  Write-only API (contract 0017 §3): no answer ever carries a secret value. */
      connectorAuth: pick(function (name) { return get("/api/v1/connectors/" + encodeURIComponent(name) + "/auth"); }, function (name) { return demo.connectorAuth(name); }),
      /** GET /api/v1/connectors/health → {org, at, connectors: [health]} (contract 0080 §6); owner or connector_auth roles. */
      connectorsHealth: pick(function () { return get("/api/v1/connectors/health"); }, function () { return demo.connectorsHealth(); }),
      /** GET /api/v1/connectors/{c}/health → one health with recent_errors (scrubbed). */
      connectorHealth: pick(function (name) { return get("/api/v1/connectors/" + encodeURIComponent(name) + "/health"); }, function (name) { return demo.connectorHealth(name); }),
      /** PUT /api/v1/connectors/{c}/auth/{field} {value} → 204. The value goes to the kernel and is never read back. */
      /** expectAccount: the account GET …/auth answered, sent with a secret of a connector with account hosts
       *  (contract 0082 §5): the kernel stores the key only while the connector still points at that account. */
      setConnectorAuth: pick(function (name, field, value, expectAccount) {
        var body = { value: value };
        if (expectAccount) body.expect_account = expectAccount;
        return http("PUT", "/api/v1/connectors/" + encodeURIComponent(name) + "/auth/" + encodeURIComponent(field), body); },
        function (name, field, value) { return demo.setConnectorAuth(name, field, value); }),
      /** DELETE /api/v1/connectors/{c}/auth/{field} → 204. */
      clearConnectorAuth: pick(function (name, field) { return http("DELETE", "/api/v1/connectors/" + encodeURIComponent(name) + "/auth/" + encodeURIComponent(field)); },
        function (name, field) { return demo.clearConnectorAuth(name, field); }),
      /** GET /api/v1/connectors/{c}/oauth → {supported, app: {source, name} | null, connected, account, scopes, connected_at,
       *  connected_by, redirect_uri, revocable, driver_writable} (contract 0090 §4). No credential in it. */
      connectorOAuth: pick(function (name) { return get("/api/v1/connectors/" + encodeURIComponent(name) + "/oauth"); }, function (name) { return demo.connectorOAuth(name); }),
      /** POST /api/v1/connectors/{c}/oauth/start {return_to} → {authorize_url, expires_at}: the Console then goes to the vendor. */
      startConnectorOAuth: pick(function (name, returnTo) { return post("/api/v1/connectors/" + encodeURIComponent(name) + "/oauth/start", { return_to: returnTo }); },
        function (name) { return demo.startConnectorOAuth(name); }),
      /** DELETE /api/v1/connectors/{c}/oauth → {revoked}: revoke at the vendor when it can, then delete the tokens. */
      disconnectConnectorOAuth: pick(function (name) { return http("DELETE", "/api/v1/connectors/" + encodeURIComponent(name) + "/oauth"); },
        function (name) { return demo.disconnectConnectorOAuth(name); }),
      jobs: pick(function (state) { return get("/api/v1/system/jobs" + qs({ state: state, limit: 200 })).then(list); }, function (state) { return demo.jobs({ state: state }).then(list); }),
      /** The job monitor (contract 0131 §2). q: {state, kind, queue, request_id, q, before, since, limit, facets: 1}
       *  → {data, next, counts?, kinds?, queues?}. */
      jobsPage: pick(function (q) { return get("/api/v1/system/jobs" + qs(q)); }, function (q) { return demo.jobsPage(q); }),
      /** GET /api/v1/system/jobs/{id} → the job with errors (every attempt, redacted). */
      job: pick(function (id) { return get("/api/v1/system/jobs/" + encodeURIComponent(id)); }, function (id) { return demo.job(id); }),
      /** POST /api/v1/system/jobs/{id}/replay → {id, replay_of}; only a discarded job (409 job_not_dead), owner or connector_auth. */
      replayJob: pick(function (id) { return post("/api/v1/system/jobs/" + encodeURIComponent(id) + "/replay"); }, function (id) { return demo.replayJob(id); }),
      /** The error log (contract 0131 §1), owner only. q: {source, state, level, q, request_id, limit} → {data: [group], open: {http, flow, job, script}}. */
      errors: pick(function (q) { return get("/api/v1/system/errors" + qs(q)); }, function (q) { return demo.errors(q); }),
      /** GET /api/v1/system/errors/{id} → the group with its newest occurrences. */
      errorGroup: pick(function (id) { return get("/api/v1/system/errors/" + encodeURIComponent(id)); }, function (id) { return demo.errorGroup(id); }),
      /** POST /api/v1/system/errors/{id}/resolve or /reopen → the group. */
      resolveError: pick(function (id, resolved) { return post("/api/v1/system/errors/" + encodeURIComponent(id) + (resolved ? "/resolve" : "/reopen")); },
        function (id, resolved) { return demo.resolveError(id, resolved); }),
      /** The request profiler (contract 0155), owner only. GET /api/v1/system/profiles → {data, running, limits}. */
      profiles: pick(function () { return get("/api/v1/system/profiles"); }, function () { return demo.profiles(); }),
      /** POST /api/v1/system/profiles {minutes} → 201 the recording (409 profile_running). */
      startProfile: pick(function (minutes) { return post("/api/v1/system/profiles", { minutes: minutes }); }, function (minutes) { return demo.startProfile(minutes); }),
      /** POST /api/v1/system/profiles/{id}/stop → the recording. */
      stopProfile: pick(function (id) { return post("/api/v1/system/profiles/" + encodeURIComponent(id) + "/stop"); }, function (id) { return demo.stopProfile(id); }),
      /** DELETE /api/v1/system/profiles/{id} → 204 (409 while it runs). */
      deleteProfile: pick(function (id) { return http("DELETE", "/api/v1/system/profiles/" + encodeURIComponent(id)); }, function (id) { return demo.deleteProfile(id); }),
      /** GET /api/v1/system/profiles/{id} → the recording with routes and statements. */
      profile: pick(function (id) { return get("/api/v1/system/profiles/" + encodeURIComponent(id)); }, function (id) { return demo.profile(id); }),
      /** GET /api/v1/system/profiles/{id}/requests q: {route, sort, min_ms, limit, offset} → {data, total}. */
      profileRequests: pick(function (id, q) { return get("/api/v1/system/profiles/" + encodeURIComponent(id) + "/requests" + qs(q)); }, function (id, q) { return demo.profileRequests(id, q); }),
      /** GET /api/v1/system/profiles/{id}/requests/{rid} → the request with its statements in order. */
      profileRequest: pick(function (id, rid) { return get("/api/v1/system/profiles/" + encodeURIComponent(id) + "/requests/" + encodeURIComponent(rid)); }, function (id, rid) { return demo.profileRequest(id, rid); }),
      /** q: {limit, kind (prefix), actor, org} */
      audit: pick(function (q) { return get("/api/v1/system/audit" + qs(q || { limit: 50 })).then(list); }, function (q) { return demo.audit(q || {}).then(list); }),

      /** GET /api/v1/trash → {data, next, retention_days}: deleted records in Sampah the caller may see (contract 0104). */
      trash: pick(function (q) { return get("/api/v1/trash" + qs(q || { limit: 100 })); }, function () { return demo.trash(); }),
      /* outbound webhooks (contract 0092): owner only; secret_value appears only in the answer that made the secret */
      webhooks: pick(function () { return get("/api/v1/webhooks"); }, function () { return demo.webhooks.list(); }),
      createWebhook: pick(function (body) { return post("/api/v1/webhooks", body); }, function (body) { return demo.webhooks.create(body); }),
      patchWebhook: pick(function (id, body) { return http("PATCH", "/api/v1/webhooks/" + encodeURIComponent(id), body); }, function (id, body) { return demo.webhooks.patch(id, body); }),
      deleteWebhook: pick(function (id) { return http("DELETE", "/api/v1/webhooks/" + encodeURIComponent(id)); }, function (id) { return demo.webhooks.remove(id); }),
      /* expect: the declaration_hash the owner was viewing; required to activate or confirm a declared webhook (409 declaration_changed when stale) */
      rotateWebhookSecret: pick(function (id, expect) { return post("/api/v1/webhooks/" + encodeURIComponent(id) + "/secret", expect ? { expect_declaration: expect } : {}); }, function (id, expect) { return demo.webhooks.rotate(id, expect); }),
      confirmWebhook: pick(function (id, expect) { return post("/api/v1/webhooks/" + encodeURIComponent(id) + "/confirm", { expect_declaration: expect }); }, function (id, expect) { return demo.webhooks.confirm(id, expect); }),
      testWebhook: pick(function (id) { return post("/api/v1/webhooks/" + encodeURIComponent(id) + "/test"); }, function (id) { return demo.webhooks.test(id); }),
      webhookDeliveries: pick(function (id) { return get("/api/v1/webhooks/" + encodeURIComponent(id) + "/deliveries?limit=100").then(list); }, function (id) { return demo.webhooks.deliveries(id).then(list); }),
      webhookDelivery: pick(function (id, msg) { return get("/api/v1/webhooks/" + encodeURIComponent(id) + "/deliveries/" + encodeURIComponent(msg)); }, function (id, msg) { return demo.webhooks.delivery(id, msg); }),
      redeliverWebhook: pick(function (id, msg) { return post("/api/v1/webhooks/" + encodeURIComponent(id) + "/deliveries/" + encodeURIComponent(msg) + "/redeliver"); }, function (id, msg) { return demo.webhooks.redeliver(id, msg); }),

      /* change sets */
      changesets: pick(function () { return get("/api/v1/changesets").then(list); }, function () { return demo.changesets().then(list); }),
      changeset: pick(function (id) { return get("/api/v1/changesets/" + encodeURIComponent(id)); }, function (id) { return demo.changeset(id); }),
      proposeChangeset: pick(function (body) { return post("/api/v1/changesets", body); }, function (body) { return demo.propose(body); }),
      changesetAction: pick(function (id, action, body) { return post("/api/v1/changesets/" + encodeURIComponent(id) + "/" + action, body); }, function (id, action, body) { return demo.transition(id, action, body); }),

      /* process canvas (contract 0014). Demo mode serves the two goldens from ../canvas/testdata/. */
      processes: pick(function () { return get("/api/v1/processes").then(list); }, function () { return demoProcesses(); }),
      process: pick(function (name) { return get("/api/v1/processes/" + encodeURIComponent(name)); }, function (name) { return demoProcess(name); }),
      processOps: pick(function (name, edits) { return post("/api/v1/processes/" + encodeURIComponent(name) + "/ops", { edits: edits }); },
        function (name, edits) { return Promise.resolve({ title: "Ubah " + edits.length + " nilai di kanvas (demo)", ops: [{ op: "demo" }] }); }),
      saveProcessLayout: pick(function (name, layout) { return http("PUT", "/api/v1/processes/" + encodeURIComponent(name) + "/layout", layout); }, function (name, layout) { return Promise.resolve(layout); }),

      /* connector field mappings (contract 0081 §5) */
      /** GET /api/v1/mappings[?connector=] → [{name, label, file, app, source, target, key, fields, used_by}] */
      mappings: pick(function (q) { return get("/api/v1/mappings" + qs(q || {})).then(list); }, function (q) { return demo.mappings(q || {}).then(list); }),
      /** GET /api/v1/mappings/{name} → the entry + source_fields, target_fields, text, sha, site_path, site_file, sample */
      mapping: pick(function (name) { return get("/api/v1/mappings/" + encodeURIComponent(name)); }, function (name) { return demo.mapping(name); }),
      /** POST /api/v1/mappings/preview {name?, mapping?, sample?} → {problems, values, unmapped, action, match, record, errors, warnings, sample, sample_from} */
      mappingPreview: pick(function (body) { return post("/api/v1/mappings/preview", body); }, function (body) { return demo.mappingPreview(body); }),

      /* identity settings and SCIM tokens of the signed-in organisation (contract 0096 §1) */
      sso: pick(function () { return get("/api/v1/sso"); }, function () { return demo.sso(); }),
      saveSSO: pick(function (body) { return http("PUT", "/api/v1/sso", body); }, function (body) { return demo.saveSSO(body); }),
      deleteSSO: pick(function () { return http("DELETE", "/api/v1/sso"); }, function () { return demo.deleteSSO(); }),
      ssoMetadata: pick(function (body) { return post("/api/v1/sso/metadata", body); }, function (body) { return demo.ssoMetadata(body); }),
      createSCIMToken: pick(function (body) { return post("/api/v1/sso/scim-tokens", body); }, function (body) { return demo.createSCIMToken(body); }),
      revokeSCIMToken: pick(function (id) { return http("DELETE", "/api/v1/sso/scim-tokens/" + encodeURIComponent(id)); }, function (id) { return demo.revokeSCIMToken(id); }),
      /** POST /auth/saml/{org}/link (contract 0096 §3.2): {location} to navigate to. */
      ackSPKey: pick(function () { return post("/api/v1/sso/sp-key/ack", {}); }, function () { return demo.ackSPKey(); }),
      linkSSO: pick(function (org, to, password) { return post("/auth/saml/" + encodeURIComponent(org) + "/link", { to: to, password: password }); }, function () { return demo.linkSSO(); }),
      /* directory sign-in of the signed-in organisation (contract 0153 §1): bind_password is write-only */
      ldap: pick(function () { return get("/api/v1/sso/ldap"); }, function () { return demo.ldap(); }),
      saveLDAP: pick(function (body) { return http("PUT", "/api/v1/sso/ldap", body); }, function (body) { return demo.saveLDAP(body); }),
      deleteLDAP: pick(function () { return http("DELETE", "/api/v1/sso/ldap"); }, function () { return demo.deleteLDAP(); }),
      /** POST /api/v1/sso/ldap/test {username?} → {ok, found?, user?: {dn, email, name, groups, role, disabled}} */
      testLDAP: pick(function (body) { return post("/api/v1/sso/ldap/test", body || {}); }, function (body) { return demo.testLDAP(body); }),
      /** POST /auth/ldap/{org}/link (contract 0153 §4.3): 204 when linked. */
      linkLDAP: pick(function (org, body) { return post("/auth/ldap/" + encodeURIComponent(org) + "/link", body); }, function () { return demo.linkSSO(); }),

      /* organisation */
      orgs: pick(function () { return get("/api/v1/orgs").then(list); }, function () { return demo.orgs().then(list); }),
      members: pick(function (id) { return get("/api/v1/orgs/" + encodeURIComponent(id) + "/members").then(list); }, function (id) { return demo.members(id).then(list); }),
      /** DELETE /api/v1/members/{user_id}/lock → 204: an owner unlocks a member's sign-in in the session's org (contract 0099 §3). */
      unlockMember: pick(function (userId) { return http("DELETE", "/api/v1/members/" + encodeURIComponent(String(userId)) + "/lock"); },
        function (userId) { return demo.unlockMember(userId); }),

      /** SSE: fn({event, data, at}). Returns an unsubscribe function. */
      subscribe: function (fn, o) {
        var models = o && o.models;
        if (mode === "demo") return demo.subscribe(fn, models);
        if (typeof EventSource === "undefined") return function () {};
        var es = new EventSource(base + "/api/v1/events" + qs({ models: models && models.join(",") }), { withCredentials: true });
        ["record", "changeset", "job"].forEach(function (name) {
          es.addEventListener(name, function (e) { var d; try { d = JSON.parse(e.data); } catch (x) { d = e.data; } fn({ event: name, data: d, at: new Date().toISOString() }); });
        });
        es.onerror = function () { fn({ event: "stream", data: { state: es.readyState === 2 ? "closed" : "reconnecting" }, at: new Date().toISOString() }); };
        return function () { es.close(); };
      },

      /** Demo only: act as another role to see approval rules (owner, sales_manager). */
      setDemoRole: function (role) { if (demo) demo.setRole(role); }
    };
  }

  RangkaConsoleAPI.layerOf = layerOf;
  RangkaConsoleAPI.mappingText = mappingText;
  RangkaConsoleAPI.leadingComments = leadingComments;
  RangkaConsoleAPI.computeRisk = computeRisk;
  RangkaConsoleAPI.diffLines = diffLines;
  RangkaConsoleAPI.deriveDark = deriveDark;
  RangkaConsoleAPI.themeColours = themeColours;
  RangkaConsoleAPI.mergeOverlay = mergeOverlay;
  RangkaConsoleAPI.normMe = normMe;
  RangkaConsoleAPI.TRANSITIONS = TRANSITIONS;
  RangkaConsoleAPI.ApiError = ApiError;
  RangkaConsoleAPI.DemoBackend = DemoBackend;
  global.RangkaConsoleAPI = RangkaConsoleAPI;
})(typeof window !== "undefined" ? window : globalThis);
