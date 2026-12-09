// Intake pages of contract 0109 §4: a contact form whose fields the page declares. Select fields are choices, text fields
// are text areas, e-mail, web address and time fields get their own inputs (contract 0111 §10), a query string may
// prefill the names the page lists. Text only goes through textContent.
(function (root) {
  "use strict";
  var NUMERIC = { currency: 1, int: 1, float: 1, percent: 1, rating: 1, duration: 1 }; // a duration is typed as a number

  // ---- pure helpers (exported for tests) ----
  function byName(fields) {
    var m = {};
    (fields || []).forEach(function (f) { m[f.name] = f; });
    return m;
  }
  // only listed names that the page shows; a select value must be one of its options; a check takes 1/true/ya
  function prefill(fields, names, search) {
    var out = {}, idx = byName(fields), q = {};
    String(search || "").replace(/^\?/, "").split("&").forEach(function (kv) {
      if (!kv) return;
      var i = kv.indexOf("=");
      try {
        var k = decodeURIComponent((i < 0 ? kv : kv.slice(0, i)).replace(/\+/g, " "));
        if (!Object.prototype.hasOwnProperty.call(q, k)) q[k] = i < 0 ? "" : decodeURIComponent(kv.slice(i + 1).replace(/\+/g, " "));
      } catch (e) { /* a broken escape is skipped */ }
    });
    (names || []).forEach(function (n) {
      var f = idx[n];
      if (!f || !Object.prototype.hasOwnProperty.call(q, n)) return;
      var v = q[n];
      if (f.type === "select") {
        if ((f.options || []).some(function (o) { return o.value === v; })) out[n] = v;
      } else if (f.type === "check") {
        if (/^(1|true|ya)$/i.test(v)) out[n] = true;
      } else if (v.trim() !== "") out[n] = v;
    });
    return out;
  }
  // Indonesian reading: "." groups thousands, "," is the decimal mark ("1.000" is 1000, "1.000,5" is 1000.5); null when it is no number
  function number(s) {
    s = String(s).trim();
    if (!/^[+-]?(\d{1,3}(\.\d{3})+|\d+)(,\d+)?$/.test(s)) {
      if (/^[+-]?\d+\.\d+$/.test(s)) { var p = Number(s); return isFinite(p) ? p : null; } // "12.5": a plain decimal point
      return null;
    }
    var n = Number(s.replace(/\./g, "").replace(",", "."));
    return isFinite(n) ? n : null;
  }

  // values: {name: string | boolean}; empties are left out; numbers go as numbers when they read as one
  function body(fields, values, visitor) {
    var out = {};
    (fields || []).forEach(function (f) {
      var v = values ? values[f.name] : undefined;
      if (f.type === "check") { if (v === true) out[f.name] = true; return; }
      if (typeof v !== "string" || v.trim() === "") return;
      v = v.trim();
      if (NUMERIC[f.type]) {
        var n = number(v);
        out[f.name] = n === null ? v : n;
      } else if (f.type === "datetime") {
        var t = new Date(v);
        out[f.name] = isNaN(t.getTime()) ? v : t.toISOString();
      } else out[f.name] = v;
    });
    return { visitor: visitor || {}, fields: out };
  }
  // the input of a text-like field: tag, type, keyboard, autocomplete and length cap (contract 0109 §4, 0111 §10:
  // e-mail, web address and time get their own input; text types are capped at the page's text limit)
  var TEXT_CAP = { text: 1, data: 1, npwp: 1, color: 1, email: 1, url: 1 };
  var INPUT = {
    date: { type: "date" }, datetime: { type: "datetime-local" }, time: { type: "time" },
    phone: { type: "tel", inputMode: "tel", autocomplete: "tel" },
    email: { type: "email", inputMode: "email", autocomplete: "email" },
    url: { type: "url", inputMode: "url", autocomplete: "url" }
  };
  function inputSpec(f, lim) {
    var t = f && f.type, i = INPUT[t] || {};
    var out = { tag: t === "text" ? "textarea" : "input", type: t === "text" ? undefined : i.type || "text",
      inputMode: i.inputMode || (NUMERIC[t] ? "decimal" : undefined), autocomplete: i.autocomplete || "off" };
    if (TEXT_CAP[t]) out.maxLength = (lim && lim.text) || 1000;
    return out;
  }
  // the field a refusal belongs to, else the general message (a failed check of contract 0111 §5 names its field too)
  function errorTarget(json, fields) {
    var e = (json && json.error) || {};
    var idx = byName(fields);
    if (/^(portal_(required|field_value|text)|pattern|min_length|max_length|min|max|bad_value)$/.test(e.code || "") && e.key && idx[e.key]) return { where: "field", key: e.key, message: e.message || "" };
    return { where: "general", message: e.message || "" };
  }
  // client-side look at required fields, same words as the kernel's portal_required
  function missing(fields, values) {
    for (var i = 0; i < (fields || []).length; i++) {
      var f = fields[i], v = values ? values[f.name] : undefined;
      if (!f.required) continue;
      if (f.type === "check" ? v !== true : (typeof v !== "string" || v.trim() === "")) return { key: f.name, message: "Isi " + String(f.label || f.name).toLowerCase() + " dulu ya." };
    }
    return null;
  }

  root.RKIntake = { number: number, prefill: prefill, body: body, errorTarget: errorTarget, missing: missing, inputSpec: inputSpec };

  if (typeof document === "undefined") return;

  // ---- DOM ----
  function el(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text !== undefined && text !== null) n.textContent = String(text);
    return n;
  }
  function add(parent) {
    for (var i = 1; i < arguments.length; i++) if (arguments[i]) parent.appendChild(arguments[i]);
    return parent;
  }
  var seq = 0;
  function uid() { return "if-" + (++seq); }

  window.RKIntakePage = function (d) {
    var portal = document.getElementById("portal");
    var base = location.pathname.replace(/\/+$/, "");
    var seg = base.split("/");
    var org = seg[2] || "", page = seg[3] || "";
    var o = d.org || {};
    var name = o.name || o.legal_name || "";
    var fields = d.fields || [];
    var lim = d.limits || {};
    RKOpen.use(base, d);
    document.title = (d.page && d.page.label) || "Kirim pesan";
    portal.textContent = "";

    var h = el("header", "seller");
    var m = el("div", "seller-mark", (name || "?").trim().charAt(0).toUpperCase());
    m.setAttribute("aria-hidden", "true");
    add(h, m, add(el("div", "grow"), el("div", "seller-name", name), d.anchor && d.anchor.title ? el("div", "seller-sub", d.anchor.title) : null));
    portal.appendChild(h);

    var card = el("form", "card intake");
    card.noValidate = true;
    card.setAttribute("autocomplete", "on");
    add(card, el("h1", null, (d.page && d.page.label) || "Kirim pesan"), d.intro ? el("p", "intro-text", d.intro) : null);

    var vb = RKVisitor.block(d.visitor || {}, RKVisitor.load(org, page));
    card.appendChild(vb);

    var pre = prefill(fields, d.prefill, location.search);
    var inputs = {}; // name -> {get(): string|boolean, show(msg), focus(), el}
    fields.forEach(function (f) {
      var id = uid();
      var errEl = el("p", "error"); errEl.id = id + "-err"; errEl.hidden = true;
      var label = f.label + (f.required ? "" : " (boleh kosong)");
      var wrap, ctl;
      if (f.type === "select") {
        wrap = el("fieldset", "choice");
        wrap.appendChild(el("legend", "field-label", label));
        var first = null, group = id;
        (f.options || []).forEach(function (op) {
          var row = el("label", "choice-row");
          var r = el("input"); r.type = "radio"; r.name = group; r.value = op.value;
          if (pre[f.name] === op.value) r.checked = true;
          r.addEventListener("change", function () { clearErr(); });
          add(row, r, el("span", null, op.label));
          wrap.appendChild(row);
          if (!first) first = r;
        });
        wrap.appendChild(errEl);
        ctl = { get: function () { var r = wrap.querySelector("input:checked"); return r ? r.value : ""; }, focus: function () { if (first) first.focus(); }, mark: wrap };
      } else if (f.type === "check") {
        wrap = el("div", "field");
        var row2 = el("label", "choice-row");
        var cb = el("input"); cb.type = "checkbox"; cb.id = id; cb.checked = pre[f.name] === true;
        cb.addEventListener("change", clearErr);
        add(row2, cb, el("span", null, f.label));
        add(wrap, row2, errEl);
        ctl = { get: function () { return cb.checked; }, focus: function () { cb.focus(); }, mark: cb };
      } else {
        wrap = el("div", "field");
        var lab = el("label", "field-label", label); lab.htmlFor = id;
        var spec = inputSpec(f, lim), inp = el(spec.tag);
        if (spec.tag === "textarea") inp.rows = 4;
        else inp.type = spec.type;
        if (spec.inputMode) inp.inputMode = spec.inputMode;
        inp.autocomplete = spec.autocomplete;
        inp.id = id;
        if (spec.maxLength) inp.maxLength = spec.maxLength;
        // a web address typed without a scheme gets https:// on leaving the field, as the kernel would store it
        if (f.type === "url") inp.addEventListener("blur", function () { var v = inp.value.trim(); if (v && !/^[a-z][a-z0-9+.-]*:(?!\d)/i.test(v)) inp.value = "https://" + v.replace(/^\/\//, ""); });
        if (typeof pre[f.name] === "string") inp.value = pre[f.name];
        inp.setAttribute("aria-describedby", errEl.id);
        if (f.required) inp.setAttribute("aria-required", "true");
        inp.addEventListener("input", clearErr);
        add(wrap, lab, inp, errEl);
        ctl = { get: function () { return inp.value; }, focus: function () { inp.focus(); }, mark: inp };
      }
      function clearErr() { errEl.hidden = true; ctl.mark.removeAttribute("aria-invalid"); }
      ctl.show = function (msg) { errEl.textContent = msg; errEl.hidden = !msg; if (msg) ctl.mark.setAttribute("aria-invalid", "true"); else ctl.mark.removeAttribute("aria-invalid"); };
      inputs[f.name] = ctl;
      card.appendChild(wrap);
    });

    var hp = RKOpen.honeypot();
    card.appendChild(hp);
    var general = el("p", "error"); general.hidden = true;
    card.appendChild(general);
    var send = el("button", "button primary", "Kirim");
    send.type = "submit";
    card.appendChild(send);
    portal.appendChild(card);

    function values() {
      var v = {};
      fields.forEach(function (f) { v[f.name] = inputs[f.name].get(); });
      return v;
    }
    function say(msg) { general.textContent = msg || ""; general.hidden = !msg; }
    var key = "", sig = "", sending = false;
    card.addEventListener("submit", function (ev) {
      ev.preventDefault();
      if (sending) return;
      say(""); vb.clearErrors();
      fields.forEach(function (f) { inputs[f.name].show(""); });
      var bad = vb.problems();
      if (bad) return;
      var vals = values();
      var miss = missing(fields, vals);
      if (miss) { inputs[miss.key].show(miss.message); inputs[miss.key].focus(); return; }
      var b = body(fields, vals, vb.values());
      var s = JSON.stringify(b);
      if (s !== sig || !key) { sig = s; key = RKOpen.newKey("in-"); }
      sending = true; send.disabled = true; send.textContent = "Mengirim…";
      RKOpen.post(base, "/submit", b, { key: key, honeypot: hp.querySelector("input") }).then(function (r) {
        sending = false; send.disabled = false; send.textContent = "Kirim";
        if (r.status === 201) {
          RKVisitor.save(org, page, vb.values());
          portal.textContent = "";
          var done = el("section", "card empty thanks");
          add(done, el("h1", null, "Pesan terkirim"), el("p", "intro-text", (r.json && r.json.thanks) || ""));
          portal.appendChild(done);
          window.scrollTo(0, 0);
          return;
        }
        if (!RKOpen.keepKey(r)) key = "";
        if (vb.apply(r.json)) return;
        var t = errorTarget(r.json, fields);
        if (t.where === "field" && t.message) { inputs[t.key].show(t.message); inputs[t.key].focus(); return; }
        say(RKOpen.refusal(r));
      });
    });
  };
})(typeof window !== "undefined" ? window : globalThis);
