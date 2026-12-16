/* Rangka end-user app: field editors and the child-table grid for the form view (form.js loads after this file).
 *
 * RangkaApp.FieldEditor({ctx, model, field, rec, readOnly, lockNote, error, hint, onChange(name, value)}) renders one field by type:
 *   link      LinkInput: R.LinkField fed by a debounced GET /api/v1/r/<to>?q=…&limit=20; picked records go into ctx.cache
 *   date      R.DatePicker (presets relative to `relative_to`)
 *   select    R.Select; check: R.Checkbox; text: R.Textarea
 *   currency  "Rp 1.250.000" text, stored as the integer parseRupiah(text)
 *   int/float/percent  "1.250,5" text ("," is the decimal mark), stored as a number
 *   table     Grid: editable rows (link cells are GridLink comboboxes: a debounced GET /api/v1/r/<to>?q=…&limit=20,
 *             arrow keys + Enter to pick, Escape to close), totals from the parent's computed currency fields; under
 *             490px (K-A8) each row is a card with its fields stacked under their labels
 *   time / email / url / password  typed inputs (contract 0111 §9): the clock picker, the e-mail and URL keyboards (a URL
 *             without a scheme gets https:// on blur), a password that starts empty ("Kosongkan agar tidak berubah" on a
 *             saved record); richtext, markdown and barcode are fieldtypes.js's editors; heading is an h3 across the row
 *   else      a text input (npwp keeps digits only)
 * Inputs carry the browser's attributes for a field's checks (minLength/maxLength, min/max on time: checkAttrs).
 * `error` is the server's word (red, aria-invalid); `hint` is the browser's preview of a rule or a check (never blocks a save).
 * Read-only fields render RangkaApp.fieldText (links open the record; e-mail and URL are links, a password "••••••"
 * with "Disimpan tersembunyi", richtext sanitised again, markdown through RichText, a barcode drawn).
 *
 * Pure helpers (unit-tested in test/fields.test.js): parseNumber, formatNumber, defaultsTouching, fieldIssues (the
 * checks of contract 0111 §5 with the kernel's messages), checkMessage, valueMissing, checkAttrs, passwordHint,
 * timeSeconds, plainValue, and dynSelect, dynLink, dynStale (a dynamic_link with a select model field, contract 0142:
 * it is edited, shown and peeked as a link into the model the record picks; with no model picked its input waits).
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};

  /* ================================================================ pure helpers */

  /** "1.250,5" → 1250.5, "1.5" → 1.5, "-3,25" → -3.25. A comma is always the decimal mark. A dot groups thousands only
   *  when every group after it has exactly 3 digits ("1.500", "1.250.000") and the part before the first dot is not "0"
   *  or empty ("0.125" = 0.125, ".5" = 0.5); otherwise the last dot is the decimal mark. */
  function parseNumber(text) {
    if (typeof text === "number") return isFinite(text) ? text : 0;
    var s = String(text == null ? "" : text).replace(/[^0-9,.\-]/g, "");
    var neg = /^-/.test(s);
    s = s.replace(/-/g, "");
    var i = s.indexOf(",");
    if (i >= 0) {
      s = s.slice(0, i).replace(/\./g, "") + "." + s.slice(i + 1).replace(/[,.]/g, "");
    } else if (s.indexOf(".") >= 0) {
      var g = s.split(".");
      if (g[0] === "" || g[0] === "0") s = g[0] + "." + g.slice(1).join(""); // "0.125", ".5": a decimal, never thousands
      else if (g.slice(1).every(function (x) { return x.length === 3; })) s = g.join("");
      else s = g.slice(0, -1).join("") + "." + g[g.length - 1];
    }
    if (s === "" || s === ".") return 0;
    var n = parseFloat(s);
    if (isNaN(n)) return 0;
    return neg ? -n : n;
  }

  /** 1250.5 → "1.250,5"; at most `maxDec` decimals (default 3), trailing zeros dropped. */
  function formatNumber(n, maxDec) {
    n = Number(n) || 0;
    var neg = n < 0;
    var parts = Math.abs(n).toFixed(maxDec == null ? 3 : maxDec).split(".");
    var whole = parts[0].replace(/\B(?=(\d{3})+(?!\d))/g, ".");
    var frac = (parts[1] || "").replace(/0+$/, "");
    return (neg ? "-" : "") + whole + (frac ? "," + frac : "");
  }

  /** Fields of mm whose default reads `name` (posting_date, or customer.payment_days for `customer`): re-derived on change. */
  function defaultsTouching(mm, name) {
    var re = new RegExp("(^|[^.\\w])" + name + "(?!\\w)");
    return ((mm && mm.fields) || []).filter(function (f) {
      return f.default != null && !f.compute && f.name !== name && re.test(String(f.default));
    }).map(function (f) { return f.name; });
  }

  RA.parseNumber = parseNumber;
  RA.formatNumber = formatNumber;
  RA.defaultsTouching = defaultsTouching;

  /* ---------------------------------------------------------------- checks on a field (contract 0111 §5) */
  var TEXT_TYPES = { data: 1, text: 1, phone: 1, npwp: 1, email: 1, url: 1, password: 1, barcode: 1, markdown: 1 };
  var NUM_BOUND = { int: 1, float: 1, currency: 1, percent: 1, rating: 1, money: 1 };
  var MONTHS = ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"];
  var patternCache = {};

  function labelOf(x) {
    if (RA.L) return RA.L(x);
    return x && typeof x === "object" ? x.id || x.en || "" : x == null ? "" : String(x);
  }
  function dateText(iso) {
    if (global.RangkaI18n && /^\d{4}-\d{2}-\d{2}$/.test(String(iso))) return global.RangkaI18n.date(iso); // contract 0125 §6
    var m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(String(iso));
    return m ? parseInt(m[3], 10) + " " + MONTHS[parseInt(m[2], 10) - 1] + " " + m[1] : String(iso);
  }
  /** "08:30", "8.30", "08:30:15" → seconds of the day; null when it is no time. */
  function timeSeconds(s) {
    var m = /^(\d{1,2})[:.](\d{2})(?:[:.](\d{2}))?$/.exec(String(s == null ? "" : s).trim());
    if (!m || +m[1] > 23 || +m[2] > 59 || (m[3] && +m[3] > 59)) return null;
    return +m[1] * 3600 + +m[2] * 60 + (m[3] ? +m[3] : 0);
  }
  /** The browser's reading of a field's pattern, as the kernel tests it (the whole value: ^(?:p)$); null when the
   *  browser cannot compile it (then no hint: the kernel still decides). */
  function patternRegExp(p) {
    var k = "\u0000" + p;
    if (k in patternCache) return patternCache[k];
    var re = null;
    try { re = new RegExp("^(?:" + p + ")$", "u"); } catch (e) {
      try { re = new RegExp("^(?:" + p + ")$"); } catch (e2) { re = null; }
    }
    patternCache[k] = re;
    return re;
  }

  /** The message of a failed check: the field's own `message`, else the kernel's default (§5) with its label. */
  function checkMessage(f, code, arg) {
    var own = f.message ? labelOf(f.message) : "";
    if (own) return own;
    var label = labelOf(f.label) || f.name;
    switch (code) {
      case "pattern": return label + " tidak sesuai format";
      case "min_length": return label + " minimal " + arg + " karakter";
      case "max_length": return label + " maksimal " + arg + " karakter";
      case "required": return label + " wajib diisi";
      default: // min, max
        var b = NUM_BOUND[f.type] ? formatNumber(Number(arg)) : f.type === "date" ? dateText(arg) : String(arg);
        return label + (code === "min" ? " minimal " : " maksimal ") + b;
    }
  }

  /** The checks of contract 0111 §5 a value fails, as the kernel would judge it: [{code, message}] in the order pattern,
   *  min_length, max_length, min, max. Text types count code points and test the whole value against the pattern; an
   *  empty text, date or time is not checked; a number always is (empty counts as 0, as the kernel stores it). */
  function fieldIssues(f, v) {
    var out = [];
    if (!f) return out;
    function add(code, arg) { out.push({ code: code, message: checkMessage(f, code, arg) }); }
    if (TEXT_TYPES[f.type]) {
      if (v == null || v === "") return out;
      var s = String(v);
      if (f.pattern != null && f.pattern !== "") {
        var re = patternRegExp(String(f.pattern));
        if (re && !re.test(s)) add("pattern");
      }
      var n = Array.from(s).length;
      if (f.min_length != null && n < Number(f.min_length)) add("min_length", f.min_length);
      if (f.max_length != null && n > Number(f.max_length)) add("max_length", f.max_length);
      return out;
    }
    if (NUM_BOUND[f.type]) {
      var x = v == null || v === "" ? 0 : Number(v);
      if (!isFinite(x)) return out;
      if (f.min != null && x < Number(f.min)) add("min", f.min);
      if (f.max != null && x > Number(f.max)) add("max", f.max);
      return out;
    }
    if (f.type === "date") {
      if (v == null || v === "") return out;
      var d = String(v).slice(0, 10);
      if (f.min != null && d < String(f.min)) add("min", f.min);
      if (f.max != null && d > String(f.max)) add("max", f.max);
      return out;
    }
    if (f.type === "time") {
      var t = timeSeconds(v);
      if (t == null) return out;
      var lo = f.min != null ? timeSeconds(f.min) : null, hi = f.max != null ? timeSeconds(f.max) : null;
      if (lo != null && t < lo) add("min", f.min);
      if (hi != null && t > hi) add("max", f.max);
    }
    return out;
  }

  /** A value `required` (or a true `required_if`) counts as missing: empty, or an empty list. */
  function valueMissing(v) { return v == null || v === "" || (Array.isArray(v) && !v.length); }

  /** The attributes the browser has for a field's checks: minLength/maxLength on text types, min/max on time. */
  function checkAttrs(f) {
    var a = {};
    if (!f) return a;
    if (TEXT_TYPES[f.type]) {
      if (f.min_length != null) a.minLength = Number(f.min_length);
      if (f.max_length != null) a.maxLength = Number(f.max_length);
    }
    if (f.type === "time") {
      if (f.min != null) a.min = String(f.min);
      if (f.max != null) a.max = String(f.max);
    }
    return a;
  }

  /** The hint under a password input: "Kosongkan agar tidak berubah" only when a hash is stored to keep. saved is the
   *  form's word for that (a single model's record before its first save has its name but nothing stored, contracts
   *  0111 §2, 0112 §5); without it, a record with a name counts as saved. */
  function passwordHint(rec, saved) {
    return (saved === undefined ? !!(rec && rec.name) : !!saved) ? T("Kosongkan agar tidak berubah") : undefined;
  }

  RA.fieldIssues = fieldIssues;
  RA.passwordHint = passwordHint;
  RA.checkMessage = checkMessage;
  RA.valueMissing = valueMissing;
  RA.checkAttrs = checkAttrs;
  RA.timeSeconds = timeSeconds;

  /** The columns of a table a form may tuck behind "Tampilkan n kolom valas": the foreign-currency twin of a Rupiah
   *  column (a `money` field named <x>_fx beside a plain `currency` field <x>) and that twin's own Rupiah companion
   *  (money_of). A money field that is the price itself (no Rupiah column of the same name) and a required column are
   *  never tucked away. */
  function gridFxCols(fields) {
    fields = fields || [];
    function plain(name) { return fields.some(function (c) { return c.name === name && c.type === "currency" && !c.money_of; }); }
    var extra = fields.filter(function (c) { return c.type === "money" && !c.required && /_fx$/.test(c.name) && plain(c.name.replace(/_fx$/, "")); });
    var names = extra.map(function (c) { return c.name; });
    return fields.filter(function (c) { return extra.indexOf(c) >= 0 || (!!c.money_of && !c.required && names.indexOf(c.money_of) >= 0); });
  }
  RA.gridFxCols = gridFxCols;

  /** The columns a table shows. A `hidden: true` column stays out (internal fields), except a required one without a
   *  default, which the person must be able to fill (the same rule as the main form). Foreign-currency columns drop
   *  unless fxShown. */
  function gridCols(fields, fxCols, fxShown) {
    return (fields || []).filter(function (c) {
      if (c.type === "heading") return false; // layout only: no value in a row
      if (c.hidden && !(c.required && c["default"] == null)) return false;
      return fxShown || (fxCols || []).indexOf(c) < 0;
    });
  }
  RA.gridCols = gridCols;

  /** A value as plain text (never a React element), for summaries that join strings. */
  function fieldPlain(ctx, f, v) {
    var pv = plainValue(f, v);
    if (pv != null) return pv;
    if (f && f.type === "link" && v != null && v !== "") return String(ctx.cache.title(f.to, v) || v);
    if (f && f.type === "multilink") return multilinkNames(v).map(function (n) { return String(ctx.cache.title(f.to, n) || n); }).join(", ");
    if (f && f.type === "select" && v != null && v !== "") {
      var o = (f.options || []).filter(function (x) { return x.value === v; })[0];
      return o ? String(L(o.label)) : String(v);
    }
    var t = RA.fieldText ? RA.fieldText(ctx, f, v) : v;
    return typeof t === "string" || typeof t === "number" ? String(t) : String(v);
  }
  RA.fieldPlain = fieldPlain;

  /** The contract 0111 types as plain text on one line (list cells, summaries, grid cells): richtext and markdown
   *  without their markup, a password as dots, a time as HH:MM; null for every other type. */
  function plainValue(f, v) {
    if (!f) return null;
    if (f.type === "password") return "••••••";
    if (f.type === "heading") return "";
    if (v == null || v === "") return f.type in PLAIN_TYPES ? "" : null;
    if (f.type === "richtext") return RA.htmlText ? RA.htmlText(v) : String(v).replace(/<[^>]*>/g, " ").replace(/\s+/g, " ").trim();
    if (f.type === "markdown") return RA.markdownPlain ? RA.markdownPlain(v) : String(v);
    if (f.type === "time") return RA.timeText ? RA.timeText(v) : String(v);
    if (f.type === "datetime" && global.RangkaI18n) return global.RangkaI18n.dateTime(v); // the person's zone (contract 0125 §6)
    if (f.type in PLAIN_TYPES) return String(v);
    return null;
  }
  var PLAIN_TYPES = { richtext: 1, markdown: 1, time: 1, email: 1, url: 1, barcode: 1 };
  RA.plainValue = plainValue;
  /** A multilink value (contract 0115) as its record names: a list, or one text of names separated by commas. */
  function multilinkNames(v) {
    if (v == null || v === "") return [];
    var l = Array.isArray(v) ? v : String(v).split(",");
    var seen = {}, out = [];
    l.forEach(function (x) {
      var n = String(x && typeof x === "object" ? x.name || "" : x).trim();
      if (n && !seen[n]) { seen[n] = true; out.push(n); }
    });
    return out;
  }
  RA.multilinkNames = multilinkNames;

  /** A dynamic_link whose model_field is a select of mm (contract 0142): the select field, else null (no model field, a
   *  data model field, which is never followed, or any other field). */
  function dynSelect(mm, f) {
    if (!mm || !f || f.type !== "dynamic_link" || !f.model_field) return null;
    var s = (mm.fields || []).filter(function (x) { return x.name === f.model_field; })[0];
    return s && s.type === "select" ? s : null;
  }
  RA.dynSelect = dynSelect;

  /** Field f of model mm as the link it is in record rec (contract 0142): a dynamic_link whose select model field picks
   *  a model the select lists and the person's meta knows (models holds GET /meta's models) reads as {type: "link",
   *  to: <that model>, dynamic: true}, so pickers, peeks, titles and link chips treat it as one. Any other field, or
   *  a dynamic link with no model picked, comes back as it is. */
  function dynLink(models, mm, f, rec) {
    var sel = dynSelect(mm, f);
    var to = sel && rec ? rec[f.model_field] : null;
    if (!to || !(sel.options || []).some(function (o) { return o.value === to; })) return f;
    var tm = (models || {})[to];
    if (!tm || tm.is_child) return f;
    return Object.assign({}, f, { type: "link", to: to, dynamic: true });
  }
  RA.dynLink = dynLink;

  /** The dynamic links of mm that a change of field name leaves pointing into the wrong model (contract 0142): the
   *  names of those whose select model field is name and that hold a value in rec. The form empties them. */
  function dynStale(mm, name, rec) {
    return ((mm && mm.fields) || []).filter(function (f) {
      return f.model_field === name && dynSelect(mm, f) && rec && rec[f.name] != null && rec[f.name] !== "";
    }).map(function (f) { return f.name; });
  }
  RA.dynStale = dynStale;
  /** Whether v is the masked form the kernel sends for field f (contract 0143: GET /meta marks the field masked for
   *  this person and the value holds ****). It is shown as it is and never sent back. */
  function maskedValue(f, v) { return !!f && !!f.masked && typeof v === "string" && v.indexOf("****") >= 0; }
  RA.maskedValue = maskedValue;

  /* ================================================================ browser only from here */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect;
  var API = global.RangkaAppAPI;
  var SEARCH_MS = 250, HITS_LIMIT = 20, gridLinkSeq = 0;

  function L(v) { return RA.L ? RA.L(v) : (v && (v.id || v.en)) || (typeof v === "string" ? v : ""); }
  function cx() { return Array.prototype.filter.call(arguments, Boolean).join(" "); }
  function fid(m, n) { return "f-" + m + "-" + n; }
  function numeric(f) { return ["int", "float", "currency", "percent"].indexOf(f.type) >= 0; }
  function enc(s) { return encodeURIComponent(s); }

  /** A masked value as text: the stars are not read out; a screen reader hears "disamarkan" and the readable part. */
  function maskedText(v) {
    var shown = v.replace(/\*+/g, " ").trim();
    return h("span", { className: "ap-masked", title: T("Disamarkan untuk peranmu") },
      h("span", { "aria-hidden": "true" }, v),
      h("span", { className: "rk-sr" }, shown ? T("Disamarkan, terlihat {part}", { part: shown }) : T("Disamarkan")));
  }
  RA.maskedText = maskedText;

  /** A value as text for read-only places (Descriptions, peek cards). Links become anchors to the record. */
  function fieldText(ctx, f, v) {
    if (!f) return v == null || v === "" ? "—" : String(v);
    if (maskedValue(f, v)) return maskedText(v);
    if (f.type === "check") return v ? T("Ya") : T("Tidak");
    // a password is never read back (contract 0111 §2): the form only says one is kept
    if (f.type === "password") return h("span", { className: "ap-pw" }, h("span", { "aria-hidden": "true" }, "••••••"), h("small", { className: "ap-pw-note" }, T("Disimpan tersembunyi")));
    if (f.type === "heading") return "";
    if (f.type === "multilink") return multilinkChips(ctx, f, v, true);
    if (v == null || v === "") return f.type === "currency" ? API.rupiah(0) : "—";
    switch (f.type) {
      case "email": return h("a", { href: "mailto:" + String(v), className: "ap-work-link" }, String(v));
      case "url":
        var safe = RA.rtHref ? RA.rtHref(v) : "";
        return safe ? h("a", { href: safe, target: "_blank", rel: "noopener", className: "ap-work-link" }, String(v)) : String(v);
      case "time": return RA.timeText ? RA.timeText(v) : String(v);
      case "richtext": return RA.RichTextView ? h(RA.RichTextView, { html: v }) : plainValue(f, v);
      case "markdown": return R.RichText ? h("div", { className: "ap-md-view" }, h(R.RichText, { text: String(v) })) : String(v);
      case "barcode": return RA.BarcodeView ? h(RA.BarcodeView, { value: v, symbology: f.symbology }) : String(v);
      case "select":
        var o = (f.options || []).filter(function (x) { return x.value === v; })[0];
        return o ? L(o.label) : String(v);
      case "link":
        var t = ctx.cache.title(f.to, v);
        // a link the caller may not open (can.read false) is plain text, not a dead link (contract 0074 §4)
        var to = (ctx.meta.models || {})[f.to];
        return to && !(to.can && to.can.read === false) ? h("a", { href: "#/r/" + f.to + "/" + enc(v) }, t) : t;
      case "date": return API.tanggal(v);
      case "currency": return API.rupiah(v);
      case "percent": return formatNumber(v) + "%";
      case "int": case "float": return f.grouping === false ? String(v) : formatNumber(v); // a year: 2026, not 2.026
      case "geo": return RA.geoText ? RA.geoText(v) || "—" : "—";
      case "image": return T("Ada foto");
      case "signature": return T("Sudah tanda tangan");
      default: return typeof v === "object" ? JSON.stringify(v) : String(v);
    }
  }
  RA.fieldText = fieldText;

  /** A multilink's records as chips (titles), "—" when it holds none. With links, each chip opens its record when the
   *  caller may read the model (as a link field's text does). */
  function multilinkChips(ctx, f, v, links) {
    var names = multilinkNames(v);
    if (!names.length) return "—";
    var to = (ctx.meta.models || {})[f.to], open = links && to && !(to.can && to.can.read === false);
    return h("span", { className: "ap-ml-chips" }, names.map(function (n) {
      var t = String(ctx.cache.title(f.to, n) || n);
      return open ? h("a", { key: n, className: "rk-tag ap-ml-tag", href: "#/r/" + f.to + "/" + enc(n) }, t) : h("span", { key: n, className: "rk-tag ap-ml-tag" }, t);
    }));
  }
  RA.multilinkChips = multilinkChips;

  /* ---------------------------------------------------------------- multilink field (contract 0115): pick several records */
  var MULTI_LIMIT = 200;
  function MultiLinkInput(p) {
    var ctx = p.ctx, f = p.field, to = f.to, tm = (ctx.meta.models || {})[to];
    var rs = useState(null), recs = rs[0], setRecs = rs[1]; // null until the first page of the target model answers
    useEffect(function () {
      var dead = false;
      ctx.api.list(to, { filter: pickFilter(ctx, to), limit: MULTI_LIMIT }).then(function (r) {
        if (dead) return;
        (r.data || []).forEach(function (x) { ctx.cache.put(to, x); });
        setRecs(r.data || []);
      }, function () { if (!dead) setRecs([]); });
      return function () { dead = true; };
    }, [to]);
    var names = multilinkNames(p.value);
    var opts = (recs || []).map(function (x) { return { value: x.name, label: ctx.eng.title(to, x) || String(x.name), hint: ctx.eng.title(to, x) && ctx.eng.title(to, x) !== x.name ? x.name : undefined }; });
    names.forEach(function (n) { // a value outside the first page (or switched off) keeps showing
      if (!opts.some(function (o) { return o.value === n; })) opts.push({ value: n, label: String(ctx.cache.title(to, n) || n) });
    });
    var noun = tm ? L(tm.label).toLowerCase() : to;
    return h("div", { className: cx("ap-fw ap-ml", p.error && "rk-field-error"), id: p.id, "data-field": f.name },
      h(R.MultiSelect, { key: recs ? "ok" : "wait", label: p.label, value: names, options: opts,
        placeholder: recs ? "Pilih " + noun + "…" : "Memuat " + noun + "…",
        onChange: function (v) { p.onChange(v); } }),
      p.error || p.hint ? h("span", { className: "rk-field-hint", role: p.error ? "alert" : undefined }, p.error || p.hint) : null);
  }


  /* ---------------------------------------------------------------- inputs that keep the typed text while focused */
  function useEditText(value, format) {
    var ts = useState(null), text = ts[0], setText = ts[1]; // null: not editing, show the formatted value
    return {
      value: text != null ? text : format(value),
      onFocus: function () { setText(format(value)); },
      onBlur: function () { setText(null); },
      set: setText
    };
  }

  function moneyText(v) { return v == null || v === "" ? "" : API.rupiah(v); }

  function CurrencyInput(p) {
    var t = useEditText(p.value, moneyText);
    return h(R.Field, { id: p.id, label: p.label, required: p.required, numeric: true, error: p.error, hint: p.error ? undefined : p.hint,
      value: t.value, onFocus: t.onFocus, onBlur: t.onBlur, autoComplete: "off",
      onChange: function (e) { t.set(e.target.value); p.onChange(API.parseRupiah(e.target.value)); } });
  }

  function NumberInput(p) {
    var isInt = p.field.type === "int";
    var t = useEditText(p.value, function (v) { return v == null || v === "" ? "" : p.field.grouping === false ? String(v) : formatNumber(v); });
    return h(R.Field, { id: p.id, label: p.label, required: p.required, numeric: true, error: p.error, hint: p.error ? undefined : p.hint,
      value: t.value, onFocus: t.onFocus, onBlur: t.onBlur, autoComplete: "off", inputMode: isInt ? "numeric" : "decimal",
      onChange: function (e) { t.set(e.target.value); var n = parseNumber(e.target.value); p.onChange(isInt ? Math.round(n) : n); } });
  }

  /* ---------------------------------------------------------------- link field with server search */
  function linkRecord(ctx, to, rec, peek, dynamic) {
    var eng = ctx.eng;
    return {
      id: rec.name,
      title: (to === "user" ? rec.full_name : eng.title(to, rec)) || String(rec.name),
      sub: rec.city || rec.uom || "",
      // a dynamic link's peek names fields of several models (contract 0142): each target shows the ones it has
      fields: (peek || []).filter(function (pf) { return !dynamic || !!eng.field(to, pf) || pf === "name" || pf === "status"; }).map(function (pf) {
        var fd = eng.field(to, pf);
        var v = rec[pf];
        return [fd ? L(fd.label) : pf, fd && fd.type === "int" && /days$/.test(pf) ? formatNumber(v) + " hari" : fd && fd.type === "link" ? ctx.cache.title(fd.to, v) || "—" : fieldText(ctx, fd, v)];
      })
    };
  }

  /** The list filter a link picker searches with: a model with a check field named active hides records set to
   *  false (a master the owner switched off, since a record still in use cannot be deleted); empty or unset counts
   *  as active, and a value already in the field keeps showing (rangka-os card t_45f9c276). */
  function pickFilter(ctx, to) {
    var tm = (ctx.meta.models || {})[to];
    var fd = tm && (tm.fields || []).filter(function (x) { return x.name === "active"; })[0];
    return fd && fd.type === "check" ? "active != false" : undefined;
  }

  function LinkInput(p) {
    var ctx = p.ctx, f = p.field, to = f.to;
    var qs = useState(null), q = qs[0], setQ = qs[1]; // null until the field is first opened
    var hs = useState([]), hits = hs[0], setHits = hs[1];

    useEffect(function () {
      if (q === null) return undefined;
      var dead = false;
      var t = setTimeout(function () {
        var pf = pickFilter(ctx, to), filter = p.filter ? (pf ? "(" + p.filter + ") && " + pf : p.filter) : pf; // a screen slot may narrow it (0069)
        ctx.api.list(to, { q: q || undefined, filter: filter, limit: 20 }).then(function (r) {
          if (dead) return;
          (r.data || []).forEach(function (x) { ctx.cache.put(to, x); });
          setHits(r.data || []);
        }, function () { /* the shell handles 401; an empty list is enough otherwise */ });
      }, q ? SEARCH_MS : 0);
      return function () { dead = true; clearTimeout(t); };
    }, [q]);

    var cur = p.value ? ctx.cache.lookup(to, p.value) : null;
    if (p.value && !cur) ctx.cache.title(to, p.value); // fetched in the background, the next render has it
    var recs = hits.map(function (x) { return linkRecord(ctx, to, x, f.peek, f.dynamic); });
    if (p.value && !recs.some(function (r) { return r.id === p.value; })) recs.unshift(cur ? linkRecord(ctx, to, cur, f.peek, f.dynamic) : { id: p.value, title: String(p.value) });
    var tm = (ctx.meta.models || {})[to];

    function open() { if (q === null) setQ(""); }
    return h("div", { className: "ap-link", onFocus: open,
        onClick: function (e) {
          open();
          var b = e.target && e.target.closest && e.target.closest("button");
          if (b && b.getAttribute("aria-label") === "Kosongkan") p.onChange("");
        },
        onChange: function (e) { if (e.target && e.target.getAttribute && e.target.getAttribute("role") === "combobox") setQ(e.target.value); } },
      h(R.LinkField, { key: (p.value || "") + (cur ? "+" : ""), id: p.id, label: p.label, doctype: tm ? L(tm.label) : to, records: recs,
        value: p.value || undefined, required: p.required, error: p.error, hint: p.error ? undefined : p.hint, avatar: to === "customer" || to === "user",
        onChange: function (r) { p.onChange(r.id); },
        // only someone who may create the linked record is offered "Buat ... baru" (a cashier never makes a promo)
        onCreate: tm && tm.can && tm.can.create === false ? undefined : function () { global.open(global.location.pathname + "#/r/" + to + "/new", "_blank"); },
        onOpenRecord: function () { if (p.value && tm) ctx.navigate("#/r/" + to + "/" + enc(p.value)); } }));
  }

  /* ---------------------------------------------------------------- child table */
  /** A link cell: a compact combobox searching the server as the user types (any record, not only the first page).
   *  The list opens inline under the input (the grid scrolls sideways, so a floating list would be clipped). */
  function GridLink(p) {
    var ctx = p.ctx, c = p.field, to = c.to, eng = ctx.eng;
    var qs = useState(null), q = qs[0], setQ = qs[1]; // null: closed, showing the picked record's title
    var hs = useState(null), hits = hs[0], setHits = hs[1]; // null: not answered yet for this q
    var as = useState(-1), active = as[0], setActive = as[1];
    var idRef = React.useRef(null);
    if (idRef.current === null) idRef.current = "ap-gl-" + (++gridLinkSeq);
    var listId = idRef.current;

    useEffect(function () {
      if (q === null) return undefined;
      var dead = false;
      var t = setTimeout(function () {
        ctx.api.list(to, { q: q.trim() || undefined, filter: pickFilter(ctx, to), limit: HITS_LIMIT }).then(function (r) {
          if (dead) return;
          (r.data || []).forEach(function (x) { ctx.cache.put(to, x); });
          setHits(r.data || []);
          setActive(-1);
        }, function () { if (!dead) setHits([]); });
      }, q ? SEARCH_MS : 0);
      return function () { dead = true; clearTimeout(t); };
    }, [q]);

    var open = q !== null;
    var list = hits || [];
    function close() { setQ(null); setHits(null); setActive(-1); }
    function pick(r) { ctx.cache.put(to, r); close(); p.onChange(r.name); }
    function key(e) {
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault();
        if (!open) { setQ(""); return; }
        if (!list.length) return;
        var d = e.key === "ArrowDown" ? 1 : -1;
        setActive((active + d + list.length) % list.length);
      } else if (e.key === "Enter") {
        if (open && active >= 0 && list[active]) { e.preventDefault(); pick(list[active]); }
      } else if (e.key === "Escape") {
        if (open) { e.preventDefault(); e.stopPropagation(); close(); }
      }
    }
    var shown = p.value ? ctx.cache.title(to, p.value) || p.value : "";
    var noun = L(c.label).toLowerCase();
    return h("div", { className: "ap-gl" },
      h("input", { className: "rk-cell", role: "combobox", "aria-label": p.label, "aria-expanded": open ? "true" : "false",
        "aria-controls": listId, "aria-autocomplete": "list", "data-value": p.value || "",
        "aria-activedescendant": open && active >= 0 ? listId + "-" + active : undefined,
        value: open ? q : shown, placeholder: "Cari " + noun + "…", autoComplete: "off",
        onFocus: function () { if (!open) setQ(""); },
        onBlur: close,
        onChange: function (e) { setQ(e.target.value); },
        onKeyDown: key }),
      open ? h("ul", { id: listId, role: "listbox", className: "ap-gl-pop", "aria-label": "Pilihan " + noun },
        hits === null ? h("li", { className: "ap-gl-note", role: "presentation" }, T("Mencari…"))
          : !list.length ? h("li", { className: "ap-gl-note", role: "presentation" }, q ? "Tidak ada " + noun + " untuk “" + q + "”" : "Belum ada " + noun)
          : list.map(function (r, i) {
            return h("li", { key: r.name, id: listId + "-" + i, role: "option", "aria-selected": i === active ? "true" : "false", "data-value": r.name,
              className: cx("ap-gl-opt", i === active && "on"),
              // mousedown, not click: the input's blur would close the list first
              onMouseDown: function (e) { e.preventDefault(); pick(r); } },
              h("span", null, eng.title(to, r) || r.name), h("small", null, r.name));
          })) : null);
  }

  var GRID_INPUT = { time: { type: "time" }, email: { type: "email", inputMode: "email", autoComplete: "email" }, url: { type: "url", inputMode: "url" },
    password: { type: "password", autoComplete: "new-password" }, phone: { type: "tel" } };
  function escHtml(s) { return String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;"); }
  /** A richtext value a grid cell can edit as plain text: empty, or one paragraph with no markup inside. */
  function plainRich(v) { return v == null || v === "" || /^<p>[^<]*<\/p>$/.test(String(v)); }

  function GridNum(p) {
    var money = p.field.type === "currency";
    var t = useEditText(p.value, function (v) { return v == null || v === "" ? "" : formatNumber(v, money ? 0 : 3); });
    return h("input", { className: "rk-cell n", value: t.value, inputMode: money || p.field.type === "int" ? "numeric" : "decimal", "aria-label": p.label,
      onFocus: t.onFocus, onBlur: t.onBlur, autoComplete: "off",
      onChange: function (e) { t.set(e.target.value); p.onChange(money ? API.parseRupiah(e.target.value) : parseNumber(e.target.value)); } });
  }

  function Grid(p) {
    var ctx = p.ctx, eng = ctx.eng, f = p.field, cm = ctx.meta.models[f.of], rows = p.rec[f.name] || [], ro = p.readOnly;
    var narrow = RA.useNarrow ? RA.useNarrow() : false;
    // Foreign-currency columns (money fields and their IDR companions) stay out of the way until they are used: hidden
    // while every row leaves them empty and the document's currency is the base one, behind "Tampilkan n kolom valas".
    var fxCols = gridFxCols(cm.fields);
    var fxUsed = rows.some(function (r) { return fxCols.some(function (c) { return Number(r[c.name]) || 0; }); }) ||
      fxCols.some(function (c) { // a foreign currency on the document or on a line puts them on show
        var base = (ctx.meta.currency && ctx.meta.currency.code) || (ctx.meta.config || {}).currency || "IDR", cf = c.currency_field; // contract 0159
        return !!cf && ((!!p.rec[cf] && p.rec[cf] !== base) || rows.some(function (r) { return !!r[cf] && r[cf] !== base; }));
      });
    var fxs = useState(null), fxPick = fxs[0], setFxPick = fxs[1];
    var fxShown = !fxCols.length || ro || fxUsed || !!fxPick; // in use: always on show, and no way to hide them
    var cols = gridCols(cm.fields, fxCols, fxShown);

    function set(i, k, v) {
      var n = rows.map(function (r) { return Object.assign({}, r); });
      if (n[i][k] !== v) dynStale(cm, k, n[i]).forEach(function (d) { n[i][d] = ""; }); // a new model: the old pick is void (0142)
      n[i][k] = v;
      var dep = defaultsTouching(cm, k);
      if (dep.length) eng.applyDefaults(f.of, n[i], dep);
      p.onChange(f.name, n);
    }
    function add() { p.onChange(f.name, rows.concat([eng.applyDefaults(f.of, {})])); }
    function del(i) { p.onChange(f.name, rows.filter(function (_, j) { return j !== i; })); }
    // Totals under the lines: computed currency fields of the parent, minus hidden ones and zero lines (riset desain K-A4:
    // eleven tax lines at Rp 0 buried the total). The bold line is the document's total (grand_total, net_total), not the last one.
    var allTotals = ctx.meta.models[p.model].fields.filter(function (x) { return x.compute && x.type === "currency" && !x.hidden; });
    var grandName = ["grand_total", "net_total"].filter(function (n) { return allTotals.some(function (x) { return x.name === n; }); })[0]
      || (allTotals.length ? allTotals[allTotals.length - 1].name : null);
    var totals = allTotals.filter(function (x) { return x.name === grandName || Number(p.rec[x.name] || 0) !== 0; });

    /** One cell's editor or text, and the class its table cell takes ("n" right-aligns numbers). */
    function body(r, i, c) {
      var v = r[c.name], lbl = L(c.label) + " baris " + (i + 1), num = numeric(c);
      var dsel = dynSelect(cm, c);
      if (dsel) { // contract 0142: a link into the model the row picks; none picked yet, the cell waits
        c = dynLink((ctx.meta && ctx.meta.models) || {}, cm, c, r);
        if (c.type !== "link" && !ro && !c.read_only) return { el: h("input", { className: "rk-cell", value: v == null ? "" : String(v), disabled: true, "aria-label": lbl,
          placeholder: T("Pilih {field} dulu", { field: String(L(dsel.label) || dsel.name).toLowerCase() }) }) };
      }
      if (c.type === "link") {
        if (ro || c.read_only) return { el: h("div", { className: "rk-cell-item" }, h("b", null, v ? ctx.cache.title(c.to, v) : "—"), v ? h("small", null, v) : null) };
        return { cls: "ap-grid-link", el: h(GridLink, { key: c.dynamic ? "dyn-" + c.to : undefined, ctx: ctx, field: c, value: v, label: lbl, onChange: function (x) { set(i, c.name, x); } }) };
      }
      if (c.type === "select" && (ro || c.compute || c.read_only)) {
        var st = fieldPlain(ctx, c, v);
        return { ro: true, el: h("div", { className: "rk-cell-item" }, st) };
      }
      var pv = plainValue(c, v);
      if (ro || c.compute || c.read_only || (c.type === "richtext" && !plainRich(v))) {
        var txt = num ? formatNumber(v, c.type === "currency" ? 0 : 3) : c.type === "check" ? (v ? T("Ya") : T("Tidak")) : pv != null ? pv : v == null ? "" : String(v);
        return { cls: num ? "n" : undefined, ro: true, el: h("div", { className: num ? "rk-cell-ro" : "rk-cell-item" }, txt) };
      }
      if (num) return { cls: "n", el: h(GridNum, { field: c, value: v, label: lbl, onChange: function (x) { set(i, c.name, x); } }) };
      if (c.type === "richtext") {
        // a cell edits a richtext value as one paragraph of plain text; a formatted value stays read only above
        return { el: h("input", { className: "rk-cell", value: pv || "", "aria-label": lbl,
          onChange: function (e) { set(i, c.name, e.target.value.trim() ? "<p>" + escHtml(e.target.value) + "</p>" : ""); } }) };
      }
      var it = GRID_INPUT[c.type] || {}, ga = checkAttrs(c);
      return { el: h("input", { className: "rk-cell", value: v == null ? "" : String(v), "aria-label": lbl, type: it.type, inputMode: it.inputMode,
        autoComplete: it.autoComplete || "off", minLength: ga.minLength, maxLength: ga.maxLength, min: ga.min, max: ga.max,
        placeholder: c.type === "password" && rows[i] && rows[i].name ? T("Kosongkan agar tidak berubah") : undefined,
        onBlur: c.type === "url" && RA.withScheme ? function (e) { var w = RA.withScheme(e.target.value); if (w !== e.target.value) set(i, c.name, w); } : undefined,
        onChange: function (e) { set(i, c.name, e.target.value); } }) };
    }
    function cell(r, i, c) { var b = body(r, i, c); return h("td", { key: c.name, className: b.cls }, b.el); }

    var foot = h("div", { className: "rk-grid-foot" },
      ro ? h("span", { className: "rk-grid-lock" }, h(R.Icon, { name: "lock" }), p.lockText || T("Baris tidak bisa diubah."))
        : h(R.Button, { size: "sm", icon: "add", onClick: add }, T("Tambah baris")),
      fxCols.length && !ro && !fxUsed ? h(R.Button, { size: "sm", variant: "quiet", className: "ap-grid-fx",
        onClick: function () { setFxPick(!fxShown); } }, (fxShown ? "Sembunyikan " : "Tampilkan ") + fxCols.length + " kolom valas") : null,
      h("div", { className: "rk-totals" }, totals.map(function (t, i) {
        var g = t.name === grandName;
        return [h("span", { key: t.name + "l", className: g ? "grand" : undefined }, L(t.label)), h("b", { key: t.name + "v", className: g ? "grand" : undefined }, API.rupiah(p.rec[t.name] || 0))];
      })));
    var hint = p.error ? h("span", { className: "rk-field-hint", role: "alert" }, p.error) : p.hint ? h("span", { className: "rk-field-hint" }, p.hint) : null;

    /* phone (under 490px, K-A8): one card per row, the fields stacked with their labels, so a row is filled without
       scrolling sideways; the item spans the card, the numbers sit two by two */
    if (narrow) {
      return h("div", { className: cx("rk-field", p.error && "rk-field-error") }, h("span", { className: "ap-grid-label" }, L(f.label)),
        h("div", { className: "rk-grid-wrap ap-gc" },
          rows.length ? h("ol", { className: "ap-gc-list", "aria-label": L(f.label) }, rows.map(function (r, i) {
            return h("li", { key: i, className: "ap-gc-row" },
              h("div", { className: "ap-gc-head" }, h("span", null, "Baris " + (i + 1)),
                ro ? null : h(R.IconButton, { icon: "delete", label: "Hapus baris " + (i + 1), onClick: function () { del(i); } })),
              // a locked row shows what it holds: empty, zero and unticked cells stay out of the card
              h("div", { className: "ap-gc-fields" }, cols.filter(function (c) {
                if (!ro) return true;
                var v = r[c.name];
                return !(v == null || v === "" || v === false || (numeric(c) && Number(v) === 0));
              }).map(function (c) {
                var b = body(r, i, c), wide = c.type === "link" || c.type === "text" || c.type === "richtext" || c.type === "markdown";
                return h("div", { key: c.name, className: cx("ap-gc-f", wide && "wide", b.ro && "ro", b.cls === "n" && "n") },
                  h("span", { className: "ap-gc-l", "aria-hidden": "true" }, L(c.label)), b.el);
              })));
          })) : h("p", { className: "ap-grid-empty ap-gc-empty" }, T("Belum ada baris")),
          foot),
        hint);
    }

    return h("div", { className: cx("rk-field", p.error && "rk-field-error") }, h("label", null, L(f.label)),
      h("div", { className: "rk-grid-wrap" },
        h("div", { className: "rk-grid-scroll", tabIndex: 0, role: "region", "aria-label": L(f.label) }, h("table", { className: "rk-grid" },
          h("thead", null, h("tr", null, h("th", { className: "idx" }, T("No")),
            cols.map(function (c) { return h("th", { key: c.name, className: numeric(c) ? "n" : undefined }, L(c.label)); }),
            ro ? null : h("th", { className: "act" }, T("Aksi")))),
          h("tbody", null, rows.length ? rows.map(function (r, i) {
            return h("tr", { key: i }, h("td", { className: "idx" }, i + 1), cols.map(function (c) { return cell(r, i, c); }),
              ro ? null : h("td", { className: "act" }, h(R.IconButton, { icon: "delete", label: "Hapus baris " + (i + 1), onClick: function () { del(i); } })));
          }) : h("tr", null, h("td", { colSpan: cols.length + (ro ? 1 : 2), className: "ap-grid-empty" }, T("Belum ada baris")))))),
        foot),
      hint);
  }

  /* ---------------------------------------------------------------- one field */
  function FieldEditor(p) {
    var ctx = p.ctx, m = p.model, f = p.field, rec = p.rec, v = rec[f.name], label = L(f.label) || f.name, id = fid(m, f.name);
    function set(x) { p.onChange(f.name, x); }
    // contract 0142: a dynamic link with a select model field is a link into the model the record picks
    var metaModels = (ctx.meta && ctx.meta.models) || {}; // a form outside the app shell (sign-in, onboarding) has no meta
    var dsel = dynSelect(metaModels[m], f);
    if (dsel) f = dynLink(metaModels, metaModels[m], f, rec);
    if (f.type === "heading") {
      // layout only (contract 0111 §4): a sub-heading across the row, its help under it
      return h("div", { className: "ap-fhead" }, h("h3", { className: "ap-fhead-t" }, label), f.help ? h("p", { className: "ap-fhead-help" }, L(f.help)) : null);
    }
    if (f.type === "table") return h(Grid, { ctx: ctx, model: m, field: f, rec: rec, readOnly: p.readOnly, lockText: p.lockText, error: p.error, hint: p.hint, onChange: p.onChange });
    // a masked value (contract 0143) is shown, not edited: the kernel keeps the stored value; an empty one may be filled
    if (p.readOnly || f.read_only || f.compute || maskedValue(f, v)) {
      if (f.type === "geo" && RA.MapThumb && RA.mapsUrl && v && typeof v.lat === "number" && typeof v.lng === "number") {
        // a saved point shows where it is (rangka-os#248): a one-tile preview, the coordinates, and the full map outside
        return h("div", { className: "rk-field" }, h("label", null, label),
          h("div", { className: "pv-ro ap-geo-ro" },
            h(RA.MapThumb, { lat: v.lat, lng: v.lng, fluid: true, maxWidth: 960, height: 180, label: "Peta " + label }),
            h("div", { className: "ap-geo-line" },
              h("a", { className: "ap-work-link", href: RA.mapsUrl(v), target: "_blank", rel: "noopener" }, T("Buka di peta")),
              h("span", { className: "ap-geo" }, fieldText(ctx, f, v)))));
      }
      return h("div", { className: "rk-field" }, h("label", null, label), h("div", { className: cx("pv-ro", numeric(f) && "num") }, fieldText(ctx, f, v)),
        p.lockNote ? h("span", { className: "rk-field-hint ap-lock-note" }, h(R.Icon, { name: "lock" }), p.lockNote) : null);
    }
    var hint = p.error ? undefined : p.hint;
    var ca = checkAttrs(f);
    if (dsel && f.type === "dynamic_link") {
      // no model picked yet, or one this person cannot open: the input waits, saying why
      var picked = rec[dsel.name], po = picked && (dsel.options || []).filter(function (o) { return o.value === picked; })[0];
      return h(R.Field, { id: id, label: label, required: f.required, value: v == null ? "" : String(v), disabled: true, error: p.error,
        hint: p.error ? undefined : picked ? T("Kamu tidak punya akses ke {model}", { model: po ? L(po.label) : picked }) : T("Pilih {field} dulu", { field: String(L(dsel.label) || dsel.name).toLowerCase() }) });
    }
    switch (f.type) {
      case "time":
        return h(R.Field, { id: id, label: label, required: f.required, type: "time", value: v == null ? "" : String(v), error: p.error, hint: hint,
          min: ca.min, max: ca.max, step: /:\d\d:\d\d$/.test(String(v || "") + String(f.min || "") + String(f.max || "")) ? 1 : undefined,
          onChange: function (e) { set(e.target.value); } });
      case "email":
        return h(R.Field, { id: id, label: label, required: f.required, type: "email", inputMode: "email", autoComplete: "email", value: v == null ? "" : String(v),
          error: p.error, hint: hint, minLength: ca.minLength, maxLength: ca.maxLength, onChange: function (e) { set(e.target.value); } });
      case "url":
        return h(R.Field, { id: id, label: label, required: f.required, type: "url", inputMode: "url", autoComplete: "url", value: v == null ? "" : String(v),
          error: p.error, hint: hint, minLength: ca.minLength, maxLength: ca.maxLength, placeholder: "https://",
          onChange: function (e) { set(e.target.value); },
          onBlur: function (e) { var w = RA.withScheme ? RA.withScheme(e.target.value) : e.target.value; if (w !== e.target.value) set(w); } });
      case "password":
        // never read back (§2): the field starts empty, and only a typed value is sent (writableBody)
        return h(R.Field, { id: id, label: label, required: f.required, type: "password", autoComplete: "new-password", value: v == null ? "" : String(v),
          error: p.error, hint: hint || passwordHint(rec, p.saved), minLength: ca.minLength, maxLength: ca.maxLength,
          onChange: function (e) { set(e.target.value); } });
      case "richtext":
        if (RA.RichTextInput) return h(RA.RichTextInput, { id: id, label: label, required: f.required, value: v, error: p.error, hint: hint, onChange: set });
        break;
      case "markdown":
        if (RA.MarkdownInput) return h(RA.MarkdownInput, { id: id, label: label, required: f.required, value: v, error: p.error, hint: hint,
          minLength: ca.minLength, maxLength: ca.maxLength, onChange: set });
        break;
      case "barcode":
        if (RA.BarcodeInput) return h(RA.BarcodeInput, { id: id, label: label, required: f.required, value: v, error: p.error, hint: hint, symbology: f.symbology,
          minLength: ca.minLength, maxLength: ca.maxLength, onChange: set });
        break;
      case "link":
        return h(LinkInput, { key: f.dynamic ? "dyn-" + f.to : undefined, ctx: ctx, field: f, id: id, label: label, required: f.required, value: v, error: p.error, hint: hint, filter: p.linkFilter, onChange: set });
      case "multilink":
        return h(MultiLinkInput, { ctx: ctx, field: f, id: id, label: label, required: f.required, value: v, error: p.error, hint: hint, onChange: set });
      case "date":
        return h(R.DatePicker, { key: id + "|" + (v || ""), id: id, label: label, value: v || undefined, today: ctx.meta.today, error: p.error, hint: hint,
          relativeTo: f.relative_to ? rec[f.relative_to] : undefined,
          presets: f.relative_to ? [[T("Hari ini"), 0], ["7 hari", 7], ["14 hari", 14], ["30 hari", 30]] : undefined, onChange: set });
      case "select":
        return h("div", { className: cx("ap-fw", p.error && "rk-field-error") },
          h(R.Select, { key: id + "|" + (v || ""), label: label, value: v || undefined, searchable: (f.options || []).length > 7,
            options: (f.options || []).map(function (o) { return { value: o.value, label: L(o.label), hint: o.probability != null ? "Peluang menang " + o.probability + "%" : undefined }; }),
            onChange: set }),
          p.error || hint ? h("span", { className: "rk-field-hint" }, p.error || hint) : null);
      case "check":
        return h("div", { className: "rk-field ap-check" }, h(R.Checkbox, { id: id, label: label, checked: !!v, onChange: function (e) { set(e.target.checked); } }));
      case "text":
        return h(R.Textarea, { id: id, label: label, value: v == null ? "" : String(v), hint: p.error || hint, className: p.error ? "rk-field-error" : undefined,
          minLength: ca.minLength, maxLength: ca.maxLength, "aria-required": f.required ? "true" : undefined,
          onChange: function (e) { set(e.target.value); } });
      case "currency":
        return h(CurrencyInput, { id: id, label: label, required: f.required, value: v, error: p.error, hint: hint, onChange: set });
      case "geo":
        if (RA.GeoInput) return h(RA.GeoInput, { id: id, label: label, value: v, error: p.error, hint: hint, onChange: set });
        break;
      case "image": case "signature":
        if (RA.AttachmentInput) return h(RA.AttachmentInput, { id: id, label: label, kind: f.type, model: m, recordName: rec.name, value: v, error: p.error, hint: hint, onChange: set });
        break;
      case "int": case "float": case "percent":
        return h(NumberInput, { id: id, field: f, label: label, required: f.required, value: v, error: p.error, hint: hint, onChange: set });
    }
    return h(R.Field, { id: id, label: label, required: f.required, value: v == null ? "" : String(v), error: p.error, hint: hint, autoComplete: "off",
      type: f.type === "phone" ? "tel" : undefined, numeric: f.type === "npwp", minLength: ca.minLength, maxLength: ca.maxLength,
      onChange: function (e) { set(f.type === "npwp" ? e.target.value.replace(/\D/g, "") : e.target.value); } });
  }

  RA.FieldEditor = FieldEditor;
  RA.Grid = Grid;
})(window);
