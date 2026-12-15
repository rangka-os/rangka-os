/* Rangka end-user app: inline list editing and bulk field edit (contract 0119).
 *
 * RangkaApp.InlineCell({ctx, model, field, rec, open, onOpen, onClose, onSaved, children}) — one list cell while "Ubah
 * langsung" is on: the value as a button ("Ubah <kolom> <nomor>"); opened, the form's FieldEditor in place with Simpan and
 * Batal. Enter in a one-line input saves, Escape cancels and puts the focus back on the cell. Saving is the form's own
 * PATCH /r/<model>/<name> with one key; a refusal keeps the editor open with the kernel's words (role=alert).
 *
 * RangkaApp.BulkEditDialog({ctx, model, selection, count, onClose, onEnded}) — "Ubah kolom": pick a list-editable field,
 * its value, Terapkan (POST /api/v1/bulk-edits with names or where), then the progress (polled every second), Hentikan,
 * and the result: "<n> diubah · <m> gagal · <k> dilewati" with every refused record and why.
 *
 * RangkaApp.BulkEditPage({route}) — #/ubah-massal/<id>, the same result on a page (the notice links here).
 *
 * Pure helpers (test/bulkedit.test.js): isListEditable, listEditableFields, isBulkEditable, bulkEditableFields, rowEditable, canWrite, saveErrorText,
 * bulkBody, bulkSummary, bulkProgress, bulkEnded, bulkErrorText, bulkHash.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};
  var POLL_MS = 1000;
  // the field types a list edits in place (contract 0119 §1), as the kernel's engine.ListEditableType
  var EDIT_TYPES = { data: 1, text: 1, int: 1, float: 1, currency: 1, percent: 1, rating: 1, check: 1, select: 1, link: 1, date: 1, datetime: 1,
    time: 1, phone: 1, npwp: 1, email: 1, url: 1, barcode: 1, color: 1 };
  // set by Ubah kolom but never in a cell, as engine.BulkEditableType: a multilink (contract 0115) is picked in the
  // form's picker and replaces the whole list. password, richtext, markdown and heading are in neither.
  var BULK_ONLY_TYPES = { multilink: 1 };

  function L(v) { return RA.L ? RA.L(v) : (v && typeof v === "object" ? v.id || v.en || "" : v == null ? "" : String(v)); }
  function enc(s) { return encodeURIComponent(s); }
  function num(n) { return Math.round(Number(n) || 0).toString().replace(/\B(?=(\d{3})+(?!\d))/g, "."); }

  /* ================================================================ pure helpers */

  /** Whether the person may write records of the model at all (GET /meta's can.write; a conditional grant reads true). */
  function canWrite(mm) { return !!mm && !(mm.can && mm.can.write === false) && !mm.is_child && !mm.single && !mm.append_only; }

  /** Whether field f (as GET /meta describes it to this person) can be edited from a list (§1). /meta leaves out a field
   *  hidden from the person and marks read_only_for as read_only, so this is the kernel's rule as seen from here. */
  function isListEditable(mm, f) {
    return !!f && !!EDIT_TYPES[f.type] && editableFromList(mm, f);
  }
  /** Whether Ubah kolom may set field f: a list-editable field, or a multilink under the same rules. */
  function isBulkEditable(mm, f) {
    return !!f && !!(EDIT_TYPES[f.type] || BULK_ONLY_TYPES[f.type]) && editableFromList(mm, f);
  }
  function editableFromList(mm, f) {
    if (!canWrite(mm) || f.name === "name") return false;
    if (f.compute || f.read_only || f.masked) return false; // a masked field keeps its stored value (contract 0143)
    // a dynamic link's select model field changes with the link, in the form (contract 0142)
    if (f.type === "select" && (mm.fields || []).some(function (x) { return x.type === "dynamic_link" && x.model_field === f.name; })) return false;
    return !(mm.workflow && mm.workflow.field === f.name);
  }

  /** The list-editable fields of a model, in field order. */
  function listEditableFields(mm) {
    return ((mm && mm.fields) || []).filter(function (f) { return isListEditable(mm, f); });
  }
  /** The fields Ubah kolom offers, in field order. */
  function bulkEditableFields(mm) {
    return ((mm && mm.fields) || []).filter(function (f) { return isBulkEditable(mm, f); });
  }

  /** A record a list may edit: a draft of a submittable model, any record of another (§1). */
  function rowEditable(mm, rec) {
    return !!rec && (!(mm && mm.is_submittable) || Number(rec.docstatus || 0) === 0);
  }

  /** The kernel's words for a refused save of field: the issue on that field, else the first issue, else the message. */
  function saveErrorText(e, field) {
    if (!e) return "";
    if (e.status === 0) return T("Server tidak terjangkau. Coba lagi.");
    var errs = (e.body && Array.isArray(e.body.errors)) ? e.body.errors : [];
    var mine = errs.filter(function (x) { return x && x.field === field; })[0] || errs[0];
    if (mine && mine.message) return mine.message;
    if (e.status === 403 && e.code === "permission_denied") return T("Kamu tidak punya akses untuk mengubah data ini.");
    return e.message || T("Tidak bisa disimpan.");
  }

  /** The body of POST /bulk-edits: sel is {names: [...]} or {where: {filter, q, assignedTo}} (empty parts left out). */
  function bulkBody(model, field, value, sel) {
    var b = { model: model, field: field, value: value === undefined ? null : value };
    if (sel && sel.where) {
      var w = {};
      if (sel.where.filter) w.filter = sel.where.filter;
      if (sel.where.q) w.q = sel.where.q;
      if (sel.where.assignedTo) w.assigned_to = sel.where.assignedTo;
      b.where = w;
    } else b.names = (sel && sel.names) || [];
    return b;
  }

  function bulkEnded(b) { return !!b && (b.state === "done" || b.state === "cancelled" || b.state === "failed"); }

  /** "995 diubah · 5 gagal · 2 dilewati": the parts that are not 0, always the first. */
  function bulkSummary(b) {
    if (!b) return "";
    return [num(b.updated) + " diubah", b.failed ? num(b.failed) + " gagal" : null, b.skipped ? num(b.skipped) + " dilewati" : null]
      .filter(Boolean).join(" · ");
  }

  /** The progress bar: {now, max, text}. */
  function bulkProgress(b) {
    var max = (b && b.total) || 0, now = Math.min((b && b.done) || 0, max);
    var text = b && b.state === "queued" ? T("Menunggu giliran…") : T("{done} dari {total}", { done: num(now), total: num(max) });
    return { now: now, max: max, text: text };
  }

  /** The words for a refused start (POST /bulk-edits). */
  function bulkErrorText(e) {
    if (!e) return "";
    if (e.status === 0) return T("Server tidak terjangkau. Coba lagi.");
    var errs = (e.body && Array.isArray(e.body.errors)) ? e.body.errors : [];
    if (errs[0] && errs[0].message) return errs[0].message;
    if (e.status === 403 && e.code === "permission_denied") return T("Kamu tidak punya akses untuk mengubah data ini.");
    return e.message || T("Ubah massal tidak bisa dimulai.");
  }

  function bulkHash(id) { return "#/ubah-massal/" + enc(id); }

  RA.bulkedit = { isListEditable: isListEditable, listEditableFields: listEditableFields, isBulkEditable: isBulkEditable, bulkEditableFields: bulkEditableFields, rowEditable: rowEditable, canWrite: canWrite,
    saveErrorText: saveErrorText, bulkBody: bulkBody, bulkSummary: bulkSummary, bulkProgress: bulkProgress, bulkEnded: bulkEnded,
    bulkErrorText: bulkErrorText, bulkHash: bulkHash, EDIT_TYPES: EDIT_TYPES };

  /* ================================================================ browser only from here */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useRef = React.useRef, useContext = React.useContext;

  function stop(e) { e.stopPropagation(); }

  /* ---------------------------------------------------------------- one cell of Ubah langsung */
  function InlineCell(p) {
    var ctx = p.ctx, f = p.field, rec = p.rec, label = L(f.label) || f.name;
    var vs = useState(rec[f.name]), value = vs[0], setValue = vs[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var es = useState(""), err = es[0], setErr = es[1];
    var btn = useRef(null), box = useRef(null), was = useRef(false);
    useEffect(function () {
      if (p.open) {
        setValue(rec[f.name]);
        setErr("");
        var el = box.current && box.current.querySelector("input, select, textarea, button, [contenteditable=true]");
        if (el && el.focus) el.focus();
      } else if (was.current && btn.current) btn.current.focus(); // back on the cell after Simpan or Batal
      was.current = !!p.open;
    }, [p.open]);
    var who = (/^DRAFT-/.test(rec.name) ? T("draf baru") : rec.name);
    if (!p.open) {
      return h("button", { type: "button", ref: btn, className: "ap-ie-cell", "aria-label": T("Ubah {field} {record}", { field: label, record: who }), title: T("Ubah {field}", { field: label }),
        onClick: function (e) { stop(e); p.onOpen(); }, onKeyDown: stop },
        h("span", { className: "ap-ie-val" }, p.children == null || p.children === "" ? h("span", { className: "ap-ie-empty" }, "—") : p.children));
    }
    function save() {
      if (busy) return;
      setBusy(true);
      setErr("");
      var patch = {};
      patch[f.name] = value === undefined ? null : value;
      ctx.api.update(p.model, rec.name, patch).then(function (saved) {
        setBusy(false);
        if (saved && ctx.cache) ctx.cache.put(p.model, saved);
        p.onSaved(saved);
        p.onClose();
      }, function (e) { setBusy(false); setErr(saveErrorText(e, f.name)); });
    }
    function keys(e) {
      e.stopPropagation();
      if (e.key === "Escape" && !busy) { e.preventDefault(); p.onClose(); return; }
      var t = e.target;
      if (e.key === "Enter" && t && t.tagName === "INPUT" && t.type !== "checkbox" && !t.getAttribute("aria-expanded")) { e.preventDefault(); save(); }
    }
    var shown = Object.assign({}, rec);
    shown[f.name] = value;
    return h("div", { ref: box, className: "ap-ie-edit", role: "group", "aria-label": T("Ubah {field} {record}", { field: label, record: who }), onClick: stop, onKeyDown: keys },
      RA.FieldEditor ? h(RA.FieldEditor, { ctx: ctx, model: p.model, field: f, rec: shown, saved: true, error: err || undefined,
        onChange: function (_, v) { setValue(v); } }) : null,
      err ? h("span", { className: "rk-sr", role: "alert" }, err) : null,
      h("div", { className: "ap-ie-acts" },
        h(R.Button, { size: "sm", variant: "primary", loading: busy, disabled: busy, onClick: save }, busy ? T("Menyimpan…") : T("Simpan")),
        h(R.Button, { size: "sm", variant: "quiet", disabled: busy, onClick: function () { p.onClose(); } }, T("Batal"))));
  }

  /* ---------------------------------------------------------------- the progress and the result of a bulk edit */
  function BulkResult(p) {
    var b = p.job, ended = bulkEnded(b), pr = bulkProgress(b);
    var errs = (b && b.errors) || [];
    var pct = pr.max ? Math.round(pr.now * 100 / pr.max) : 0;
    return h("div", { className: "ap-bulk-result" },
      h("div", { className: "ap-bulk-prog", role: "progressbar", "aria-label": T("Kemajuan ubah massal"), "aria-valuemin": 0, "aria-valuemax": pr.max,
        "aria-valuenow": pr.now, "aria-valuetext": pr.text },
        h("span", { className: "ap-bulk-bar", style: { width: pct + "%" } })),
      h("p", { className: "ap-bulk-sum", "aria-live": "polite" }, ended
        ? (b.state === "cancelled" ? "Dihentikan. " : b.state === "failed" ? "Gagal di tengah jalan. " : "Selesai. ") + bulkSummary(b)
        : pr.text),
      ended && errs.length ? h("ul", { className: "ap-bulk-list", "aria-label": T("Data yang gagal diubah") }, errs.map(function (x, i) {
        return h("li", { key: i, className: "is-bad" },
          h("a", { href: "#/r/" + enc(b.model) + "/" + enc(x.name) }, x.name),
          h("span", null, x.message || x.code));
      })) : null,
      ended && !errs.length && b.updated ? h("p", { className: "ap-muted" }, T("Semua data berhasil diubah.")) : null,
      p.note && !ended ? h("p", { className: "ap-muted" }, p.note) : null);
  }

  /** Polls a bulk edit while it is queued or running; returns [job, setJob]. */
  function usePolled(api, initial) {
    var js = useState(initial), job = js[0], setJob = js[1];
    useEffect(function () {
      if (!job || bulkEnded(job)) return undefined;
      var dead = false;
      var t = setTimeout(function () {
        api.bulkEditGet(job.id).then(function (b) { if (!dead) setJob(b); }, function () { if (!dead) setJob(Object.assign({}, job)); });
      }, POLL_MS);
      return function () { dead = true; clearTimeout(t); };
    }, [job]);
    return [job, setJob];
  }

  /* ---------------------------------------------------------------- Ubah kolom */
  function BulkEditDialog(p) {
    var ctx = p.ctx, api = ctx.api, mm = ctx.meta.models[p.model] || {};
    var fields = bulkEditableFields(mm);
    var fs = useState(fields.length ? fields[0].name : ""), fname = fs[0], setFname = fs[1];
    var vs = useState(undefined), value = vs[0], setValue = vs[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var es = useState(""), err = es[0], setErr = es[1];
    var jp = usePolled(api, null), job = jp[0], setJob = jp[1];
    var told = useRef(false);
    useEffect(function () {
      if (bulkEnded(job) && !told.current) { told.current = true; if (p.onEnded) p.onEnded(job); }
    }, [job]);
    var f = fields.filter(function (x) { return x.name === fname; })[0];
    function start() {
      if (busy || !f) return;
      setBusy(true);
      setErr("");
      api.bulkEdit(bulkBody(p.model, f.name, value, p.selection)).then(function (b) { setBusy(false); setJob(b); },
        function (e) { setBusy(false); setErr(bulkErrorText(e)); });
    }
    function cancel() {
      setBusy(true);
      api.bulkEditCancel(job.id).then(function (b) { setBusy(false); setJob(b); }, function (e) {
        setBusy(false);
        if (e && e.status === 409) api.bulkEditGet(job.id).then(setJob, function () {});
        else ctx.toast("bad", T("Tidak bisa dihentikan"), (e && e.message) || "");
      });
    }
    var ended = bulkEnded(job);
    var footer;
    if (!job) {
      footer = [h(R.Button, { key: "c", variant: "quiet", disabled: busy, onClick: p.onClose }, T("Batal")),
        h(R.Button, { key: "a", variant: "primary", loading: busy, disabled: busy || !f, onClick: start }, T("Terapkan"))];
    } else if (!ended) {
      footer = [h(R.Button, { key: "s", variant: "danger", disabled: busy, onClick: cancel }, T("Hentikan")),
        h(R.Button, { key: "b", onClick: p.onClose }, T("Tutup, lanjut di latar"))];
    } else footer = [h(R.Button, { key: "t", variant: "primary", onClick: p.onClose }, T("Tutup"))];
    var body;
    if (job) body = h(BulkResult, { job: job, note: "Kamu boleh menutup jendela ini; notifikasi mengabarkan saat selesai." });
    else if (!fields.length) body = h("p", null, T("Tidak ada kolom yang bisa diubah massal di sini."));
    else {
      var rec = {};
      rec[f.name] = value;
      body = h("div", { className: "ap-bulk-form" },
        h(R.NativeSelect, { label: T("Kolom"), value: fname, options: fields.map(function (x) { return { value: x.name, label: L(x.label) || x.name }; }),
          onChange: function (e) { setFname(e.target.value); setValue(undefined); setErr(""); } }),
        RA.FieldEditor ? h(RA.FieldEditor, { key: f.name, ctx: ctx, model: p.model, field: Object.assign({}, f, { label: { id: "Nilai baru" } }), rec: rec, error: err || undefined,
          onChange: function (_, v) { setValue(v); setErr(""); } }) : null,
        err ? h("span", { className: "rk-sr", role: "alert" }, err) : null,
        h("p", { className: "ap-muted" }, T("Akan mengubah {n} data.", { n: num(p.count) }) + (mm.is_submittable ? " " + T("Data yang sudah diajukan dilewati.") : "")));
    }
    return h(R.Dialog, { title: f && job ? T("Ubah kolom: {field}", { field: L(f.label) || f.name }) : T("Ubah kolom"), onClose: busy ? undefined : p.onClose, footer: footer }, body);
  }

  /* ---------------------------------------------------------------- #/ubah-massal/<id> */
  function BulkEditPage(p) {
    var ctx = useContext(RA.Ctx), api = ctx.api, id = p.route && p.route.id;
    var jp = usePolled(api, null), job = jp[0], setJob = jp[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    useEffect(function () {
      var dead = false;
      setJob(null);
      setErr(null);
      api.bulkEditGet(id).then(function (b) { if (!dead) setJob(b); }, function (e) { if (!dead) setErr(e); });
      return function () { dead = true; };
    }, [id, ctx.me && ctx.me.org]);
    var mm = job ? (ctx.meta.models || {})[job.model] : null;
    var fd = mm ? (mm.fields || []).filter(function (x) { return x.name === job.field; })[0] : null;
    var title = mm ? T("Ubah massal {model}", { model: (L(mm.label) || job.model).toLowerCase() }) : T("Ubah massal");
    var body;
    if (err && err.status === 404) body = h(R.EmptyState, { title: T("Ubah massal ini tidak ditemukan") }, T("Hanya yang memulainya yang bisa melihat hasilnya."));
    else if (err) body = h(R.Alert, { tone: "bad", title: T("Hasil ubah massal tidak bisa dimuat") }, bulkErrorText(err));
    else if (!job) body = h(R.Skeleton, { variant: "card", height: 120 });
    else body = h(React.Fragment, null,
      h("p", null, "Kolom ", h("b", null, fd ? L(fd.label) || fd.name : job.field), " pada " + num(job.total) + " data."),
      h(BulkResult, { job: job }),
      h("div", { className: "ap-bulk-acts" },
        job.can_cancel ? h(R.Button, { variant: "danger", disabled: busy, onClick: function () {
          setBusy(true);
          api.bulkEditCancel(job.id).then(function (b) { setBusy(false); setJob(b); }, function () { setBusy(false); api.bulkEditGet(job.id).then(setJob, function () {}); });
        } }, T("Hentikan")) : null,
        mm ? h(R.Button, { onClick: function () { ctx.navigate("#/r/" + enc(job.model)); } }, T("Buka daftar {model}", { model: (L(mm.label) || job.model).toLowerCase() })) : null));
    return h(React.Fragment, null, h(R.PageHeader, { title: title }), h("div", { className: "rk-shell-content ap-bulk-page" }, body));
  }

  RA.InlineCell = InlineCell;
  RA.BulkEditDialog = BulkEditDialog;
  RA.BulkEditPage = BulkEditPage;
})(window);
