/* Rangka end-user app: import wizard (stream S7, contract 0012).
 *
 * RangkaApp.ImportWizard({route}) — #/import/<name>: R.Steps "Pilih file" → "Periksa" → "Selesai".
 *   1. file input (.csv/.xlsx, the import's `source` first) and, when the import is `per: outlet`, an outlet select;
 *      the file is refused in the browser over 20 MB, nothing is sent. POST /api/v1/imports/<name>.
 *   2. rows read, a preview table (first 20 records, column labels from the target model's fields), an errors table
 *      (Baris, Kolom, Pesan; Impor stays disabled while there are errors), skipped rows, and for a duplicate the server's
 *      message with no Impor button. Impor = POST …/<id>/commit; disabled while the request is in flight.
 *   3. "N data dibuat" (records.length from the server's answer), a note that they are drafts, and a link to the list.
 * Step 1 also offers "Unduh template" (Excel, with a Petunjuk sheet) and "Template CSV": GET …/template (0012 §7).
 * Imports with mode update or upsert (contract 0132 §8): step 1 says how records are found; step 2 shows the counts
 * (role=status), the changes per record (fields "Label: dari → ke", child rows added, changed or removed; unchanged
 * records behind a toggle), the link targets the commit creates, and a picker per link value no record matched with
 * "Periksa ulang", which uploads the same file again with the form value `values`. Step 3 counts created and changed.
 * Nothing is decided here: counts, errors and names all come from the server's answers.
 *
 * Pure helpers (unit-tested in test/import.test.js): importLabel, importList, accept, importError, previewColumns,
 * formatCell, createdText, skippedText, modeIntro, changeSummary, fieldChangeText, lineChangeText, changeTexts,
 * valuesBody, doneText.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};
  var MAX_BYTES = 20 * 1024 * 1024;
  var PREVIEW_ROWS = 20;

  /* ================================================================ pure helpers */

  function L(v) {
    if (v == null) return "";
    if (typeof v === "object") return v.id || v.en || Object.keys(v).map(function (k) { return v[k]; })[0] || "";
    return String(v);
  }

  function importLabel(def, name) {
    var l = L(def && def.label);
    if (l) return l;
    var s = String(name || (def && def.name) || T("Impor")).replace(/[-_]+/g, " ").trim();
    return s.charAt(0).toUpperCase() + s.slice(1);
  }

  /** meta.imports → [{name, label, def}] in label order. */
  function importList(meta) {
    var m = (meta && meta.imports) || {};
    return Object.keys(m).map(function (k) { return { name: k, label: importLabel(m[k], k), def: m[k] }; })
      .sort(function (a, b) { return a.label < b.label ? -1 : a.label > b.label ? 1 : 0; });
  }

  /** The file input's accept list: the import's source first (both readers accept either file). */
  function accept(def) { return def && def.source === "xlsx" ? ".xlsx,.csv" : ".csv,.xlsx"; }

  /** null when the file may be uploaded, else the message to show (nothing is sent). */
  function checkFile(file) {
    if (!file) return T("Pilih file yang mau diimpor");
    if (file.size > MAX_BYTES) return T("Ukuran file maksimal 20 MB");
    if (file.size === 0) return T("File kosong tidak bisa diimpor");
    return null;
  }

  /** A failed upload or commit → the text for the user (the server's own message when it has a good one). */
  function importError(e) {
    e = e || {};
    if (e.status === 0) return T("Tidak bisa terhubung ke server. Coba lagi.");
    if (e.status === 413 || e.code === "too_large") return T("Ukuran file maksimal 20 MB");
    if (e.status === 403) return T("Kamu tidak punya akses untuk mengimpor data ini.");
    if (e.code === "import_empty") return T("File ini tidak punya baris data");
    if (e.code === "import_errors") return T("Masih ada baris yang salah. Perbaiki file lalu unggah lagi.");
    if (e.code === "import_stale") return T("Sebagian data berubah sejak pratinjau. Periksa file lagi untuk melihat perubahan terbaru.");
    if (e.code === "bad_values") return T("Pilihan nilai tidak valid. Pilih ulang lalu periksa lagi.");
    if (e.status === 409 || e.code === "already_imported") return e.message || T("Sebagian baris sudah diimpor, unggah ulang file");
    if (e.code === "outlet_required") return T("Pilih outlet dulu");
    if (e.code === "unknown_outlet") return e.message || T("Outlet ini tidak dikenal untuk impor ini. Pilih outlet lain.");
    if (e.code === "file_required") return T("Pilih file yang mau diimpor");
    return e.message || T("Permintaan gagal");
  }

  /** Preview columns: the keys of the preview records in the target model's field order (the kernel's JSON objects
   *  come with sorted keys), keys the model does not know last; labelled from the model's fields. */
  function previewColumns(model, preview) {
    var fields = {}, order = {};
    ((model && model.fields) || []).forEach(function (f, i) { fields[f.name] = f; order[f.name] = i; });
    var keys = [];
    (preview || []).forEach(function (r) { Object.keys(r || {}).forEach(function (k) { if (keys.indexOf(k) < 0) keys.push(k); }); });
    var seen = keys.slice();
    keys.sort(function (a, b) {
      var oa = a in order ? order[a] : Infinity, ob = b in order ? order[b] : Infinity;
      return oa !== ob ? (oa < ob ? -1 : 1) : seen.indexOf(a) - seen.indexOf(b);
    });
    return keys.map(function (k) { return { key: k, label: L((fields[k] || {}).label) || k, field: fields[k] || null }; });
  }

  /** One preview cell as text: rupiah, dates, option labels, Ya/Tidak, "N baris" for child lines. */
  function formatCell(field, v) {
    var API = global.RangkaAppAPI;
    if (v == null || v === "") return "";
    if (Array.isArray(v)) return v.length + " baris";
    if (typeof v === "object") return v.name != null ? String(v.name) : JSON.stringify(v);
    var t = field && field.type;
    if (t === "currency") return API.rupiah(v);
    if (t === "date") return API.tanggal(v);
    if (t === "check") return v === true || v === 1 || v === "1" ? T("Ya") : T("Tidak");
    if (t === "select") {
      var o = (field.options || []).filter(function (x) { return x && x.value === v; })[0];
      if (o) return L(o.label) || String(v);
    }
    return String(v);
  }

  function createdText(entry) { return ((entry && entry.records) || []).length + " data dibuat"; }

  function updates(def) { return !!def && (def.mode === "update" || def.mode === "upsert"); }

  /** Step 1's line for an update or upsert import ("" for a create import). */
  function modeIntro(def, modelLabel) {
    if (!updates(def)) return "";
    var col = def.match_column || def.match || "";
    var first = def.mode === "update" ? T("Hanya mengubah {data} yang sudah ada, dicari lewat kolom \"{kolom}\".", { data: modelLabel, kolom: col })
      : T("Data dicocokkan lewat kolom \"{kolom}\": yang sudah ada diubah, yang belum ada dibuat.", { kolom: col });
    return first + " " + T("Sel yang kosong tidak mengubah isi.");
  }

  /** "1 baru · 2 diubah · 5 tidak berubah" (parts that are 0 left out). */
  function changeSummary(entry) {
    entry = entry || {};
    var parts = [];
    if (entry.created > 0) parts.push(T("{n} baru", { n: entry.created }));
    if (entry.updated > 0) parts.push(T("{n} diubah", { n: entry.updated }));
    if (entry.unchanged > 0) parts.push(T("{n} tidak berubah", { n: entry.unchanged }));
    return parts.length ? parts.join(" · ") : T("Tidak ada perubahan");
  }

  function fieldOf(model, name) { return (((model && model.fields) || []).filter(function (f) { return f.name === name; })[0]) || null; }

  function shown(field, v) {
    var t = formatCell(field, v);
    if (Array.isArray(v)) t = v.join(", ");
    return t === "" ? T("(kosong)") : t;
  }

  /** One changed field: "Harga: Rp 20.000 → Rp 25.000"; a new value alone for a create ("Harga: Rp 9.000"). */
  function fieldChangeText(model, fc, isNew) {
    var f = fieldOf(model, fc.field);
    var label = L(f && f.label) || fc.field;
    if (isNew) return label + ": " + shown(f, fc.to);
    return label + ": " + shown(f, fc.from) + " → " + shown(f, fc.to);
  }

  /** One child row change: "Baris 3 ditambah (Barang: BRG-0003, Qty: 3)", "Baris 2: Qty 4 → 6", "Baris 4 dihapus". */
  function lineChangeText(childModel, lc) {
    var n = T("Baris {n}", { n: lc.index });
    if (lc.action === "removed") return T("{baris} dihapus", { baris: n });
    var parts = (lc.fields || []).map(function (fc) {
      var f = fieldOf(childModel, fc.field);
      var label = L(f && f.label) || fc.field;
      return lc.action === "added" ? label + ": " + shown(f, fc.to) : label + " " + shown(f, fc.from) + " → " + shown(f, fc.to);
    });
    if (lc.action === "added") return T("{baris} ditambah", { baris: n }) + (parts.length ? " (" + parts.join(", ") + ")" : "");
    return n + ": " + parts.join(", ");
  }

  /** All lines of text for one record's change, fields first, then child rows and the rows not listed. */
  function changeTexts(meta, modelName, change) {
    var models = (meta && meta.models) || {};
    var model = models[modelName] || null;
    var isNew = change.action === "create";
    var out = (change.fields || []).map(function (fc) { return fieldChangeText(model, fc, isNew); });
    var tf = ((model && model.fields) || []).filter(function (f) { return f.type === "table"; })[0];
    var child = tf ? models[tf.of] || null : null;
    (change.lines || []).forEach(function (lc) { out.push(lineChangeText(child, lc)); });
    var c = change.lines_count;
    if (c) {
      var more = c.added + c.changed + c.removed - (change.lines || []).length;
      if (more > 0) out.push(T("…dan {n} perubahan baris lain", { n: more }));
    }
    if (!out.length && change.action === "unchanged") out.push(T("Tidak berubah"));
    return out;
  }

  /** The form value `values` from the person's picks ({field: {value: record}}); empty picks left out, "" for none. */
  function valuesBody(picks) {
    var out = {}, any = false;
    Object.keys(picks || {}).forEach(function (field) {
      Object.keys(picks[field] || {}).forEach(function (v) {
        var name = picks[field][v];
        if (!name) return;
        (out[field] = out[field] || {})[v] = name;
        any = true;
      });
    });
    return any ? JSON.stringify(out) : "";
  }

  /** Step 3: "2 data dibuat · 3 data diubah" for update and upsert imports, else createdText. */
  function doneText(entry) {
    if (!entry || (entry.mode !== "update" && entry.mode !== "upsert")) return createdText(entry);
    var parts = [];
    if (entry.created > 0) parts.push(T("{n} data dibuat", { n: entry.created }));
    parts.push(T("{n} data diubah", { n: entry.updated || 0 }));
    return parts.join(" · ");
  }
  function skippedText(entry) { return entry && entry.skipped > 0 ? entry.skipped + " baris dilewati (sudah diimpor)" : ""; }

  RA.importLabel = importLabel;
  RA.importList = importList;
  RA.importAccept = accept;
  RA.checkImportFile = checkFile;
  RA.importError = importError;
  RA.previewColumns = previewColumns;
  RA.formatCell = formatCell;
  RA.createdText = createdText;
  RA.skippedText = skippedText;
  RA.importModeIntro = modeIntro;
  RA.importChangeSummary = changeSummary;
  RA.importFieldChangeText = fieldChangeText;
  RA.importLineChangeText = lineChangeText;
  RA.importChangeTexts = changeTexts;
  RA.importValuesBody = valuesBody;
  RA.importDoneText = doneText;

  /* ================================================================ browser only from here */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useRef = React.useRef, useContext = React.useContext;

  function titleOf(ctx, model, rec) {
    var tf = ((ctx.meta.models || {})[model] || {}).title_field;
    return (tf && rec[tf]) || rec.name;
  }

  function Table(p) {
    return h("div", { className: "rk-tw ap-imp-tw" }, h("table", { className: "rk-table", "aria-label": p.label },
      h("thead", null, h("tr", null, p.columns.map(function (c) { return h("th", { key: c.key, className: c.num ? "rk-num" : undefined }, c.label); }))),
      h("tbody", null, p.rows.map(function (r, i) {
        return h("tr", { key: i }, p.columns.map(function (c) { return h("td", { key: c.key, className: c.num ? "rk-num" : undefined }, c.cell(r)); }));
      }))));
  }

  /** A titled section divided by a line, as on the document page (form.js .ap-docsec). */
  function Section(p) {
    return h("section", { className: "ap-docsec ap-imp-sec" }, h("h2", { className: "ap-docsec-t" }, p.title), p.children);
  }

  function ImportWizard(p) {
    var ctx = useContext(RA.Ctx);
    var name = p.route && p.route.import;
    var def = ((ctx.meta.imports || {})[name]) || {};
    var model = (ctx.meta.models || {})[def.model] || null;
    var modelLabel = L(model && model.label) || def.model || "data";
    var submittable = !!(model && model.is_submittable);
    var perOutlet = def.per === "outlet";
    var upd = updates(def);

    var fs = useState(null), file = fs[0], setFile = fs[1];
    var os = useState(""), outlet = os[0], setOutlet = os[1];
    var ls = useState(null), outlets = ls[0], setOutlets = ls[1];
    var es = useState(null), entry = es[0], setEntry = es[1];
    var ms = useState(null), msg = ms[0], setMsg = ms[1];
    var bs = useState(null), busy = bs[0], setBusy = bs[1];
    var ds = useState(false), done = ds[0], setDone = ds[1];
    var ps = useState({}), picks = ps[0], setPicks = ps[1];
    var ss = useState(false), showSame = ss[0], setShowSame = ss[1];
    var input = useRef(null);
    var busyRef = useRef(null);

    useEffect(function () {
      if (!perOutlet) return undefined;
      var dead = false;
      // an outlet switched off takes no new imports (it may not be deleted while records use it; rangka-os t_45f9c276)
      var oo = ((ctx.meta.models || {}).outlet || {}).fields || [];
      var off = oo.some(function (x) { return x.name === "active" && x.type === "check"; }) ? "active != false" : undefined;
      ctx.api.list("outlet", { filter: off, limit: 100 }).then(function (r) { if (!dead) setOutlets((r && r.data) || []); },
        function () { if (!dead) setOutlets([]); });
      return function () { dead = true; };
    }, [perOutlet, ctx.me && ctx.me.org]);

    var step = done ? 2 : entry ? 1 : 0;

    function begin(kind) {
      if (busyRef.current) return false;
      busyRef.current = kind;
      setBusy(kind);
      setMsg(null);
      return true;
    }
    function end() { busyRef.current = null; setBusy(null); }

    function pick(files) {
      var f = files && files[0];
      setMsg(null);
      setPicks({}); // a mapping belongs to the file it was made for
      if (!f) { setFile(null); return; }
      var bad = checkFile(f);
      if (bad) { setFile(null); setMsg({ title: bad, body: f.name }); return; }
      setFile(f);
    }

    function upload(kind) {
      if (busyRef.current) return;
      var bad = checkFile(file);
      if (bad) { setMsg({ title: bad }); return; }
      if (perOutlet && !outlet) { setMsg({ title: T("Pilih outlet dulu") }); return; }
      if (!begin(kind || "upload")) return;
      ctx.api.importUpload(name, file, { outlet: perOutlet ? outlet : undefined, values: valuesBody(picks) || undefined }).then(function (e) {
        end();
        setEntry(e || {});
      }, function (e) {
        end();
        if (e && e.status === 401) return;
        setMsg({ title: importError(e) });
      });
    }

    function commit() {
      if (!entry || busyRef.current) return;
      if (!begin("commit")) return;
      ctx.api.importCommit(name, entry.id).then(function (e) {
        end();
        setEntry(e || entry);
        setDone(true);
        ctx.toast("ok", doneText(e), submittable && !upd ? T("Data dibuat sebagai draf") : undefined);
      }, function (e) {
        end();
        if (e && e.status === 401) return;
        setMsg({ title: importError(e) });
      });
    }

    function template(format) {
      if (!begin("template:" + format)) return;
      ctx.api.importTemplate(name, format).then(function (r) {
        end();
        var href = global.URL.createObjectURL(r.blob);
        var a = global.document.createElement("a");
        a.href = href;
        a.download = r.filename;
        global.document.body.appendChild(a);
        a.click();
        global.document.body.removeChild(a);
        setTimeout(function () { global.URL.revokeObjectURL(href); }, 1000);
      }, function (e) {
        end();
        if (e && e.status === 401) return;
        setMsg({ title: e && e.status === 403 ? importError(e) : T("Template gagal diunduh. Coba lagi.") });
      });
    }

    function again() {
      if (busyRef.current) return;
      setEntry(null); setDone(false); setFile(null); setMsg(null); setPicks({}); setShowSame(false);
      if (input.current) input.current.value = "";
    }

    var head = h(R.PageHeader, { title: importLabel(def, name),
      breadcrumbs: def.model ? [{ label: modelLabel, onClick: function () { ctx.navigate("#/r/" + def.model); } }] : undefined });
    var intro = h("p", { className: "ap-muted ap-imp-intro" }, "Impor " + modelLabel.toLowerCase() + " dari file " + (def.source === "xlsx" ? T("Excel") : "CSV") + ".",
      upd ? h("span", { className: "ap-imp-mode" }, " " + modeIntro(def, modelLabel.toLowerCase())) : null);
    var steps = h(R.Steps, { label: T("Langkah impor"), current: step, items: [{ title: T("Pilih file") }, { title: T("Periksa") }, { title: T("Selesai") }] });

    var alert = msg ? h(R.Alert, { tone: "bad", title: msg.title, onClose: function () { setMsg(null); } }, msg.body) : null;
    var body;

    if (step === 0) {
      var outletOpts = [{ value: "", label: outlets ? T("Pilih outlet") : T("Memuat outlet…") }].concat((outlets || []).map(function (o) { return { value: o.name, label: titleOf(ctx, "outlet", o) }; }));
      body = h(Section, { title: T("Pilih file") },
        alert,
        perOutlet ? h(R.NativeSelect, { id: "ap-imp-outlet", label: T("Outlet"), value: outlet, options: outletOpts, disabled: !!busy,
          onChange: function (e) { setOutlet(e.target.value); } }) : null,
        h("div", { className: "ap-att-zone" },
          h("input", { ref: input, type: "file", id: "ap-imp-file", className: "ap-att-input", accept: accept(def), "aria-label": T("File impor"), tabIndex: -1,
            disabled: !!busy, onChange: function (e) { pick(e.target.files); } }),
          h(R.Button, { icon: "add", disabled: !!busy, onClick: function () { if (input.current) input.current.click(); } }, T("Pilih file")),
          h("span", { className: "ap-muted" }, file ? file.name : "Format " + accept(def).replace(/\./g, "").toUpperCase().split(",").join(" atau ") + ", maksimal 20 MB.")),
        h("div", { className: "ap-imp-tpl" },
          h("span", { className: "ap-muted" }, T("Belum punya file? Mulai dari template: judul kolom, satu baris contoh dan petunjuk.")),
          h("div", { className: "ap-imp-tpl-acts" },
            h(R.Button, { icon: "download", disabled: !!busy, loading: busy === "template:xlsx", onClick: function () { template("xlsx"); } }, T("Unduh template")),
            h(R.Button, { variant: "quiet", disabled: !!busy, loading: busy === "template:csv", onClick: function () { template("csv"); } }, T("Template CSV")))),
        h("div", { className: "ap-imp-acts" },
          h(R.Button, { variant: "primary", disabled: !file || !!busy || (perOutlet && !outlet), loading: busy === "upload", onClick: function () { upload(); } }, T("Periksa file"))));
    } else if (step === 1) {
      var errs = entry.errors || [], preview = (entry.preview || []).slice(0, PREVIEW_ROWS);
      var cols = previewColumns(model, preview).map(function (c) {
        return { key: c.key, label: c.label, num: !!(c.field && (c.field.type === "currency" || c.field.type === "int" || c.field.type === "float")),
          cell: function (r) { return formatCell(c.field, r[c.key]); } };
      });
      var dup = !!entry.duplicate;
      var nothing = upd && !((entry.created || 0) + (entry.updated || 0));
      var blocked = errs.length > 0 || dup || !(entry.rows > 0) || nothing;
      var skipped = skippedText(entry);
      var changes = (entry.changes || []).filter(function (c) { return showSame || c.action !== "unchanged"; });
      var creates = entry.creates || [], unresolved = entry.unresolved || [];
      var picked = valuesBody(picks) !== "";
      var models = ctx.meta.models || {};
      var pathField = function (path) {
        var parts = String(path).split(".");
        if (parts.length === 1) return fieldOf(model, parts[0]);
        var tf = fieldOf(model, parts[0]);
        return fieldOf(tf ? models[tf.of] : null, parts[1]);
      };
      var targetLabel = function (m) { return L((models[m] || {}).label) || m; };
      var rowsText = function (rows) { return (rows || []).length === 1 ? T("baris {n}", { n: rows[0] }) : T("baris {n}", { n: (rows || []).join(", ") }); };
      body = h(React.Fragment, null,
        alert,
        dup ? h(R.Alert, { tone: "warn", title: entry.message || T("File ini sudah diimpor") }, T("Tidak ada data baru yang bisa dibuat dari file ini.")) : null,
        h(Section, { title: T("Ringkasan") },
          h("p", { className: "ap-imp-sum" }, h("b", null, (entry.rows || 0) + " baris dibaca"), entry.file_name ? " dari " + entry.file_name : ""),
          skipped ? h("p", { className: "ap-muted" }, skipped) : null,
          upd && entry.rows > 0 && !dup ? h("p", { className: "ap-imp-counts", role: "status" }, changeSummary(entry)) : null,
          upd && !errs.length && !dup && entry.rows > 0 ? h("p", { className: "ap-muted" }, nothing ? T("Tidak ada data yang berubah.") : T("Tidak ada kesalahan. Perubahan disimpan setelah kamu menekan Impor.")) : null,
          !upd && !errs.length && !dup && entry.rows > 0 ? h("p", { className: "ap-muted" }, submittable ? T("Tidak ada kesalahan. Data dibuat sebagai draf setelah kamu menekan Impor.") : T("Tidak ada kesalahan. Data dibuat setelah kamu menekan Impor.")) : null,
          entry.rows === 0 ? h("p", { className: "ap-muted" }, T("File ini tidak punya baris data.")) : null),
        errs.length ? h(Section, { title: errs.length + " baris bermasalah" },
          h("p", { className: "ap-muted" }, T("Perbaiki file lalu unggah lagi. Impor baru bisa dilakukan kalau semua baris benar.")),
          h(Table, { label: T("Kesalahan impor"), rows: errs, columns: [
            { key: "row", label: T("Baris"), num: true, cell: function (r) { return r.row; } },
            { key: "column", label: T("Kolom"), cell: function (r) { return r.column || "-"; } },
            { key: "message", label: T("Pesan"), cell: function (r) { return r.message; } }] })) : null,
        unresolved.length ? h(Section, { title: T("Nilai yang belum dikenali") },
          h("p", { className: "ap-muted" }, T("Pilih data yang dimaksud untuk tiap nilai, lalu periksa ulang. Atau perbaiki file lalu unggah lagi.")),
          h("div", { className: "ap-imp-unres" }, unresolved.map(function (u, i) {
            var f = pathField(u.field) || {};
            var cur = (picks[u.field] || {})[u.value] || "";
            var fname = "ap_imp_unres_" + i;
            var fd = { name: fname, type: "link", to: u.model, label: { id: T("{kolom} \"{nilai}\" ({baris})", { kolom: u.column || L(f.label) || u.field, nilai: u.value, baris: rowsText(u.rows) }) } };
            var rec = {}; rec[fname] = cur;
            return h("div", { key: u.field + "\u001f" + u.value, className: "ap-imp-unres-row" },
              RA.FieldEditor ? h(RA.FieldEditor, { ctx: ctx, model: def.model, field: fd, rec: rec,
                hint: T("Pilih {model} yang sudah ada", { model: targetLabel(u.model).toLowerCase() }),
                onChange: function (_, v) {
                  setPicks(function (old) { var n = Object.assign({}, old); n[u.field] = Object.assign({}, n[u.field] || {}); n[u.field][u.value] = v || ""; return n; });
                } }) : null);
          })),
          h("div", { className: "ap-imp-acts" },
            h(R.Button, { icon: "refresh", disabled: !picked || !!busy, loading: busy === "recheck", onClick: function () { upload("recheck"); } }, T("Periksa ulang")))) : null,
        upd && creates.length ? h(Section, { title: T("Akan dibuat") },
          h("ul", { className: "ap-imp-list" }, creates.map(function (c, i) {
            return h("li", { key: i }, targetLabel(c.model) + ": " + c.value + " (" + rowsText(c.rows) + ")");
          }))) : null,
        upd && (entry.changes || []).length ? h(Section, { title: T("Perubahan") },
          entry.unchanged > 0 ? h("label", { className: "ap-imp-same" },
            h("input", { type: "checkbox", checked: showSame, onChange: function (e) { setShowSame(e.target.checked); } }),
            " " + T("Tampilkan yang tidak berubah")) : null,
          h("ul", { className: "ap-imp-chg", "aria-label": T("Perubahan per data") }, changes.map(function (c, i) {
            var who = c.action === "create" ? T("Baru") : (c.name || "");
            var key = c.match != null && c.match !== "" ? String(c.match) : "";
            return h("li", { key: i, className: "ap-imp-chg-item" + (c.action === "unchanged" ? " is-same" : "") },
              h("div", { className: "ap-imp-chg-head" },
                h("span", { className: "ap-muted" }, T("Baris {n}", { n: c.row })),
                h("b", null, key ? key + (who ? " · " + who : "") : who)),
              h("ul", { className: "ap-imp-chg-lines" }, changeTexts(ctx.meta, def.model, c).map(function (tx, j) { return h("li", { key: j }, tx); })));
          })),
          (entry.created || 0) + (entry.updated || 0) + (entry.unchanged || 0) > (entry.changes || []).length ?
            h("p", { className: "ap-muted" }, T("Hanya 200 data pertama yang ditampilkan.")) : null) : null,
        !upd && preview.length ? h(Section, { title: "Pratinjau (" + preview.length + (entry.rows > preview.length ? " dari " + entry.rows : "") + " baris pertama)" },
          h(Table, { label: T("Pratinjau impor"), rows: preview, columns: cols })) : null,
        h("div", { className: "ap-imp-acts" },
          h(R.Button, { variant: "quiet", disabled: !!busy, onClick: again }, T("Pilih file lain")),
          dup ? null : h(R.Button, { variant: "primary", icon: "check", disabled: blocked || !!busy, loading: busy === "commit", onClick: commit }, T("Impor"))));
    } else {
      body = h(Section, { title: T("Selesai") },
        h("p", { className: "ap-imp-sum" }, h("b", null, doneText(entry))),
        submittable && !upd ? h("p", { className: "ap-muted" }, T("Data dibuat sebagai draf. Periksa lalu ajukan dari daftar.")) : null,
        h("div", { className: "ap-imp-acts" },
          h(R.Button, { variant: "quiet", onClick: again }, T("Impor file lain")),
          h("a", { className: "ap-imp-link", href: "#/r/" + def.model }, "Buka daftar " + modelLabel)));
    }

    return h(React.Fragment, null, head,
      h("div", { className: "rk-shell-content ap-imp" }, intro, steps, h("div", { className: "ap-imp-body" }, body)));
  }

  RA.ImportWizard = ImportWizard;
})(window);
