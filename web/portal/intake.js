// Intake pages of contract 0109 §4: a contact form whose fields the page declares. Select fields are choices, text fields
// are text areas, e-mail, web address and time fields get their own inputs (contract 0111 §10), a query string may
// prefill the names the page lists. Contract 0129 adds files (uploaded one by one before the submit, sent as ids), a
// consent checkbox and the "Data pribadi" mark. Text only goes through textContent.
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

  // values: {name: string | boolean}; empties are left out; numbers go as numbers when they read as one. extra may
  // carry uploads (ids of finished uploads) and consent (true when the box is ticked) for a page that asks for them.
  function body(fields, values, visitor, extra) {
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
    var b = { visitor: visitor || {}, fields: out };
    if (extra && extra.uploads) b.uploads = extra.uploads.slice();
    if (extra && extra.consent !== undefined) b.consent = extra.consent === true;
    return b;
  }
  // the page's own look at a chosen file before it is sent (the kernel sniffs the bytes and has the last word):
  // "" when it may go, else the words to show
  function fileProblem(file, spec) {
    spec = spec || {};
    var accept = spec.accept || [];
    var type = String((file && file.type) || "").toLowerCase();
    if (type && accept.length && accept.indexOf(type) < 0) return acceptText(accept);
    var mb = spec.max_mb || 5;
    if (file && file.size > mb * 1024 * 1024) return "Ukuran file paling besar " + mb + " MB.";
    if (file && file.size === 0) return "File kosong. Pilih file lain.";
    return "";
  }
  function acceptText(accept) {
    var img = (accept || []).some(function (t) { return /^image\//.test(t); }), pdf = (accept || []).indexOf("application/pdf") >= 0;
    if (img && !pdf) return "Hanya foto (JPG, PNG, WebP).";
    if (pdf && !img) return "Hanya PDF.";
    return "Hanya foto (JPG, PNG, WebP) atau PDF.";
  }
  // the line under the file picker: how many files, how big, which kinds
  function filesHint(spec) {
    spec = spec || {};
    var kinds = acceptText(spec.accept).replace(/^Hanya /, "").replace(/\.$/, "");
    return "Paling banyak " + (spec.max_files || 3) + " file, masing-masing sampai " + (spec.max_mb || 5) + " MB. " + kinds.charAt(0).toUpperCase() + kinds.slice(1) + ".";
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
    if (e.code === "portal_consent") return { where: "consent", message: e.message || "Centang persetujuan dulu ya." };
    if ((e.code === "portal_upload" || e.code === "portal_required") && e.key === "attachments") return { where: "attachments", message: e.message || "" };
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

  root.RKIntake = { number: number, prefill: prefill, body: body, errorTarget: errorTarget, missing: missing, inputSpec: inputSpec,
    fileProblem: fileProblem, filesHint: filesHint };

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
      function mark(n) { if (f.personal) n.appendChild(RKVisitor.personalTag()); return n; } // contract 0129 §3
      if (f.type === "select") {
        wrap = el("fieldset", "choice");
        wrap.appendChild(mark(el("legend", "field-label", label)));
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
        add(row2, cb, mark(el("span", null, f.label)));
        add(wrap, row2, errEl);
        ctl = { get: function () { return cb.checked; }, focus: function () { cb.focus(); }, mark: cb };
      } else {
        wrap = el("div", "field");
        var lab = mark(el("label", "field-label", label)); lab.htmlFor = id;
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

    var files = d.attachments ? fileBlock(d.attachments) : null;
    if (files) card.appendChild(files.el);
    var consent = d.consent ? consentBlock(d.consent) : null;
    if (consent) card.appendChild(consent.el);

    var hp = RKOpen.honeypot();
    card.appendChild(hp);

    // the file picker: each chosen file is uploaded at once; the list shows its state and a way to remove it
    function fileBlock(spec) {
      var id = uid();
      var box = el("fieldset", "choice files");
      var leg = el("legend", "field-label", (spec.label || "Lampiran") + (spec.required ? "" : " (boleh kosong)"));
      var hint = el("p", "hint", filesHint(spec)); hint.id = id + "-hint";
      var list = el("ul", "file-list"); list.setAttribute("aria-live", "polite");
      var err = el("p", "error"); err.id = id + "-err"; err.hidden = true;
      var pick = el("input"); pick.type = "file"; pick.id = id; pick.className = "file-input";
      pick.accept = (spec.accept || []).join(",");
      pick.multiple = (spec.max_files || 1) > 1;
      pick.setAttribute("aria-describedby", hint.id + " " + err.id);
      var btn = el("label", "button soft file-pick", "Tambah file"); btn.htmlFor = id;
      add(box, leg, hint, pick, btn, list, err);
      var items = []; // {file, row, state: "sending"|"done"|"bad", upload}
      function show(msg) { err.textContent = msg || ""; err.hidden = !msg; }
      function refresh() {
        var n = items.filter(function (it) { return it.state !== "bad"; }).length;
        btn.hidden = pick.disabled = n >= (spec.max_files || 1);
      }
      function addFile(file) {
        var it = { file: file, state: "sending", upload: "" };
        var row = el("li", "file-row");
        var name = el("span", "file-name", file.name || "file");
        var state = el("span", "tag", "Mengunggah…");
        var rm = el("button", "link small", "Hapus"); rm.type = "button";
        rm.setAttribute("aria-label", "Hapus " + (file.name || "file"));
        rm.addEventListener("click", function () {
          items = items.filter(function (x) { return x !== it; });
          list.removeChild(row); refresh(); show(""); pick.focus();
        });
        add(row, name, state, rm);
        list.appendChild(row);
        it.row = row;
        items.push(it);
        refresh();
        var bad = fileProblem(file, spec);
        function fail(msg) { it.state = "bad"; state.className = "tag bad"; state.textContent = "Gagal"; show(msg); refresh(); }
        if (bad) { fail(bad); return Promise.resolve(); }
        return RKOpen.upload(base, file, { honeypot: hp.querySelector("input") }).then(function (r) {
          if (items.indexOf(it) < 0) return;
          if (r.status === 201 && r.json && r.json.upload) {
            it.state = "done"; it.upload = r.json.upload; state.className = "tag ok"; state.textContent = "Siap";
            return;
          }
          fail(RKOpen.refusal(r));
        });
      }
      var queue = Promise.resolve();
      pick.addEventListener("change", function () {
        show("");
        var room = (spec.max_files || 1) - items.filter(function (it) { return it.state !== "bad"; }).length;
        var chosen = Array.prototype.slice.call(pick.files || []);
        if (chosen.length > room) show("Paling banyak " + (spec.max_files || 1) + " file.");
        chosen.slice(0, Math.max(0, room)).forEach(function (f) { queue = queue.then(function () { return addFile(f); }); });
        pick.value = "";
      });
      return {
        el: box,
        busy: function () { return items.some(function (it) { return it.state === "sending"; }); },
        ids: function () { return items.filter(function (it) { return it.state === "done"; }).map(function (it) { return it.upload; }); },
        show: show,
        focus: function () { if (!pick.disabled) pick.focus(); else btn.focus(); },
        clear: function () { items = []; list.textContent = ""; refresh(); },
        spec: spec
      };
    }
    // the consent the page asks for (contract 0129 §3): one box the visitor ticks
    function consentBlock(text) {
      var id = uid();
      var wrap = el("div", "field consent");
      var row = el("label", "choice-row");
      var cb = el("input"); cb.type = "checkbox"; cb.id = id; cb.setAttribute("aria-required", "true");
      var err = el("p", "error"); err.id = id + "-err"; err.hidden = true;
      cb.setAttribute("aria-describedby", err.id);
      cb.addEventListener("change", function () { show(""); });
      add(row, cb, el("span", null, text));
      add(wrap, row, err);
      function show(msg) { err.textContent = msg || ""; err.hidden = !msg; if (msg) cb.setAttribute("aria-invalid", "true"); else cb.removeAttribute("aria-invalid"); }
      return { el: wrap, get: function () { return cb.checked; }, show: show, focus: function () { cb.focus(); } };
    }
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
      if (files) files.show("");
      if (consent) consent.show("");
      var bad = vb.problems();
      if (bad) return;
      var vals = values();
      var miss = missing(fields, vals);
      if (miss) { inputs[miss.key].show(miss.message); inputs[miss.key].focus(); return; }
      if (files && files.busy()) { files.show("Tunggu sampai file selesai diunggah."); return; }
      if (files && files.spec.required && !files.ids().length) { files.show("Tambahkan lampiran dulu ya."); files.focus(); return; }
      if (consent && !consent.get()) { consent.show("Centang persetujuan dulu ya."); consent.focus(); return; }
      var extra = {};
      if (files) extra.uploads = files.ids();
      if (consent) extra.consent = consent.get();
      var b = body(fields, vals, vb.values(), extra);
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
        if (t.where === "consent" && consent) { consent.show(t.message); consent.focus(); return; }
        if (t.where === "attachments" && files) {
          if (r.json && r.json.error && r.json.error.code === "portal_upload") files.clear(); // expired or claimed: pick again
          files.show(t.message); files.focus(); return;
        }
        say(RKOpen.refusal(r));
      });
    });
  };
})(typeof window !== "undefined" ? window : globalThis);
