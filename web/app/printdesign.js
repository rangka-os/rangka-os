/* Rangka end-user app: Ubah › Desain cetakan, the visual print format designer (contract 0135 §6).
 *
 * A design is {version: 1, blocks: [...]}; the kernel validates it, generates the template and renders the live
 * preview (POST /print-designer/render), so this file never writes template text. Saving proposes one change set:
 * print/<name>.html (create, or replace with its base) and print/<name>.rk (create + patch for a new site file, a
 * patch with its base otherwise).
 *
 * Pure helpers first (unit-tested in test/printdesign.test.js): pdPapers, pdPalette, pdFieldChoices, pdColumnChoices,
 * pdFormats, pdNewBlock, pdDefaultDesign, pdBlockTitle, pdMove, pdName, pdOps. Then the React component PrintDesigner.
 */
(function (global) {
  "use strict";

  var RA = global.RangkaApp = global.RangkaApp || {};
  var SCHEMA = "https://rangka-os.github.io/rangka-os/schema/0.5/print.json";

  // L: the words that go into a print (the business's language, contract 0125 §7); UL: a label shown in the designer,
  // in the person's language; T: the designer's own words in the person's language (contract 0125 §5)
  function L(v) {
    if (v == null) return "";
    if (typeof v === "object") return v.id || v.en || "";
    return String(v);
  }
  function UL(v) { return RA.L ? RA.L(v) : L(v); }
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); }
  function clone(v) { return v === undefined ? undefined : JSON.parse(JSON.stringify(v)); }

  RA.pdPapers = [{ value: "A4", label: "A4" }, { value: "A5", label: "A5" }, { value: "80mm", label: "Struk 80 mm" }, { value: "58mm", label: "Struk 58 mm" }];
  /** Paper widths for the preview frame. */
  RA.pdPaperWidth = { A4: "210mm", A5: "148mm", "80mm": "80mm", "58mm": "58mm" };

  /** The palette, in the order of contract 0135 §6. */
  RA.pdPalette = [
    { type: "letterhead", label: "Kop surat", icon: "building" },
    { type: "heading", label: "Judul", icon: "edit" },
    { type: "text", label: "Teks", icon: "list" },
    { type: "field", label: "Kolom", icon: "tag" },
    { type: "table", label: "Tabel", icon: "table" },
    { type: "image", label: "Gambar", icon: "image" },
    { type: "bank_accounts", label: "Rekening bank", icon: "bank" },
    { type: "signature", label: "Tanda tangan", icon: "user" },
    { type: "divider", label: "Garis", icon: "minus" },
    { type: "spacer", label: "Jarak", icon: "updown" }
  ];
  /** The palette's words in the person's language. */
  function paletteLabel(type) {
    return { letterhead: T("Kop surat"), heading: T("Judul"), text: T("Teks"), field: T("Kolom"), table: T("Tabel"), image: T("Gambar"),
      bank_accounts: T("Rekening bank"), signature: T("Tanda tangan"), divider: T("Garis"), spacer: T("Jarak") }[type] || "";
  }
  function paperLabel(v) { return { "80mm": T("Struk 80 mm"), "58mm": T("Struk 58 mm") }[v] || v; }

  /* Field types the kernel cannot print as a value (docprint unprintable) and the numeric ones. */
  var UNPRINTABLE = { table: 1, password: 1, heading: 1, json: 1, attach: 1, image: 1, signature: 1, geo: 1 };
  var NUMERIC = { currency: 1, int: 1, float: 1, percent: 1, rating: 1, money: 1 };
  function systemFields() { return [{ name: "name", type: "data", label: T("Nomor") }, { name: "created_at", type: "datetime", label: T("Dibuat") }, { name: "modified_at", type: "datetime", label: T("Diubah") }]; }

  function modelOf(meta, name) { return ((meta && meta.models) || {})[name] || null; }
  function fieldsOf(meta, name) {
    var mm = modelOf(meta, name);
    return ((mm && mm.fields) || []).filter(function (f) { return f && f.name; });
  }
  function printable(f) { return f && !UNPRINTABLE[f.type] && !f.money_of; }
  function withSystem(fields) {
    var have = {};
    fields.forEach(function (f) { have[f.name] = 1; });
    return systemFields().filter(function (s) { return !have[s.name]; }).concat(fields);
  }
  function fieldLabel(f) { return UL(f.label) || f.name; }

  /** Fields a field block may print: the model's printable fields (with the record number first), then, per link field,
   *  the linked model's fields as "<link>.<field>". → [{value, label, type}] */
  RA.pdFieldChoices = function (meta, model, values) {
    var out = [], own = withSystem(fieldsOf(meta, model));
    own.forEach(function (f) {
      if (printable(f)) out.push({ value: f.name, label: fieldLabel(f), type: f.type });
      // a heading field (contract 0111) prints as a section title with its label; it has no value for an image
      else if (f.type === "heading" && !values) out.push({ value: f.name, label: fieldLabel(f) + " (" + T("judul bagian") + ")", type: f.type });
    });
    own.forEach(function (f) {
      if (f.type !== "link" || !f.to || !modelOf(meta, f.to)) return;
      fieldsOf(meta, f.to).forEach(function (g) {
        if (printable(g)) out.push({ value: f.name + "." + g.name, label: fieldLabel(f) + " › " + fieldLabel(g), type: g.type });
      });
    });
    return out;
  };

  /** Table fields of the model → [{value, label, of}]. */
  RA.pdTables = function (meta, model) {
    return fieldsOf(meta, model).filter(function (f) { return f.type === "table" && f.of; }).map(function (f) { return { value: f.name, label: fieldLabel(f), of: f.of }; });
  };

  /** Columns a table block may show: the child model's printable fields → [{value, label, type}]. */
  RA.pdColumnChoices = function (meta, model, table) {
    var t = RA.pdTables(meta, model).filter(function (x) { return x.value === table; })[0];
    if (!t) return [];
    return fieldsOf(meta, t.of).filter(printable).map(function (f) { return { value: f.name, label: fieldLabel(f), type: f.type }; });
  };

  function formatLabel(v) {
    return { auto: T("Otomatis"), text: T("Teks apa adanya"), rupiah: T("Rupiah"), money: T("Uang (mata uang dokumen)"), number: T("Angka"),
      date: T("Tanggal (27 Okt 2026)"), date_long: T("Tanggal panjang (27 Oktober 2026)"), terbilang: T("Terbilang"), upper: T("HURUF BESAR"),
      option: T("Nama pilihan"), check: T("Ya / Tidak") }[v];
  }
  /** The formats a field of type t takes (docprint formatFits) → [{value, label}]. */
  RA.pdFormats = function (t) {
    if (t === "heading") return [{ value: "auto", label: formatLabel("auto") }];
    var out = ["auto", "text", "upper"];
    if (NUMERIC[t]) out.push("rupiah", "number", "terbilang");
    if (t === "money" || t === "currency") out.push("money");
    if (t === "date" || t === "datetime") out.push("date", "date_long");
    if (t === "select") out.push("option");
    if (t === "check") out.push("check");
    return out.map(function (v) { return { value: v, label: formatLabel(v) }; });
  };

  /** A new block of type with sensible defaults for the model. */
  RA.pdNewBlock = function (type, meta, model) {
    switch (type) {
      case "heading": return { type: "heading", text: L((modelOf(meta, model) || {}).label) || "Judul" };
      case "text": return { type: "text", text: "Teks baru" };
      case "field": {
        var f = RA.pdFieldChoices(meta, model, true)[0];
        return { type: "field", field: f ? f.value : "name", span: 6 };
      }
      case "table": {
        var t = RA.pdTables(meta, model)[0];
        if (!t) return null;
        return { type: "table", field: t.value, row_numbers: true, columns: RA.pdColumnChoices(meta, model, t.value).slice(0, 5).map(function (c) { return { field: c.value }; }) };
      }
      case "image": return { type: "image", source: "logo" };
      case "spacer": return { type: "spacer", height: 5 };
      default: return { type: type };
    }
  };

  /** The starting design of a new format: letterhead, the model's name as title, number and party, dates, the first
   *  table, the totals, a signature. */
  RA.pdDefaultDesign = function (meta, model) {
    var mm = modelOf(meta, model) || {}, fields = fieldsOf(meta, model), blocks = [{ type: "letterhead" }];
    blocks.push({ type: "heading", text: L(mm.label) || model });
    blocks.push({ type: "field", field: "name", span: 6 });
    var party = fields.filter(function (f) { return f.name === mm.title_field && printable(f); })[0] || fields.filter(function (f) { return f.type === "link" && printable(f); })[0];
    if (party) blocks.push({ type: "field", field: party.name, span: 6, align: "right" });
    fields.filter(function (f) { return f.type === "date"; }).slice(0, 2).forEach(function (f) { blocks.push({ type: "field", field: f.name, span: 6 }); });
    var table = RA.pdNewBlock("table", meta, model);
    if (table) blocks.push(table);
    fields.filter(function (f) { return (f.type === "currency" || f.type === "money") && !f.money_of && /total/.test(f.name); }).slice(0, 2).forEach(function (f) {
      blocks.push({ type: "field", field: f.name, align: "right" });
    });
    blocks.push({ type: "signature" });
    return { version: 1, blocks: blocks };
  };

  /** A block's line on the canvas: "Kolom · Pelanggan", "Tabel · Barang (4 kolom)". */
  RA.pdBlockTitle = function (b, meta, model) {
    var kind = paletteLabel(b.type) || b.type, what = "";
    if (b.type === "heading" || b.type === "text") what = String(b.text || "").split("\n")[0].slice(0, 40);
    else if (b.type === "field") {
      var c = RA.pdFieldChoices(meta, model).filter(function (x) { return x.value === b.field; })[0];
      what = c ? c.label : b.field;
    } else if (b.type === "table") {
      var t = RA.pdTables(meta, model).filter(function (x) { return x.value === b.field; })[0];
      what = (t ? t.label : b.field) + " (" + T("{n} kolom", { n: (b.columns || []).length }) + ")";
    } else if (b.type === "image") what = { logo: T("logo kop surat"), upload: T("gambar unggahan"), qr: T("kode QR"), barcode: T("barcode") }[b.source] || "";
    else if (b.type === "spacer") what = (b.height || 5) + " mm";
    return what ? kind + " · " + what : kind;
  };

  /** A copy of blocks with the one at from moved to to. */
  RA.pdMove = function (blocks, from, to) { return RA.moveItem ? RA.moveItem(blocks, from, to) : blocks.slice(); };

  /** A new format's file name from its label, not taken by another format (prints of meta). */
  RA.pdName = function (label, taken) {
    var base = RA.slugName ? RA.slugName(label || "format_cetak") : "format_cetak", name = base, i = 2;
    while (taken && taken[name]) name = base.slice(0, 56) + "_" + i++;
    return name;
  };

  function esc(seg) { return String(seg).replace(/~/g, "~0").replace(/\//g, "~1"); }

  /** The change set of a save. info is GET /print-designer/{format} (null for a new format); want is {name, model,
   *  label, paper, template}. A unit format becomes a site override that keeps its keys (default, related). */
  RA.pdOps = function (info, want) {
    var name = want.name, rkPath = "print/" + name + ".rk", htmlPath = "print/" + name + ".html";
    var files = (info && info.files) || {}, ops = [];
    ops.push(files.html ? { op: "replace", path: htmlPath, base: files.html.base, content: want.template } : { op: "create", path: htmlPath, content: want.template });
    var label = { id: want.label || name };
    if (files.rk) {
      var raw = info.raw || {}, patch = [];
      function put(k, v) { if (JSON.stringify(raw[k]) !== JSON.stringify(v)) patch.push({ op: k in raw ? "replace" : "add", path: "/" + esc(k), value: v }); }
      put("paper", want.paper);
      put("template", name + ".html");
      if (L(raw.label) !== want.label) put("label", Object.assign({}, raw.label || {}, label));
      if (patch.length) ops.push({ op: "patch", path: rkPath, base: files.rk.base, patch: patch });
    } else {
      ops.push({ op: "create", path: rkPath, content: "# yaml-language-server: $schema=" + SCHEMA + "\nname: '" + name + "'\n" });
      var keep = info && info.raw ? clone(info.raw) : {};
      var add = [{ k: "model", v: want.model }, { k: "label", v: info && info.raw && L(info.raw.label) === want.label ? info.raw.label : label },
        { k: "paper", v: want.paper }, { k: "template", v: name + ".html" }];
      Object.keys(keep).forEach(function (k) {
        if (k !== "name" && k !== "$schema" && k !== "model" && k !== "label" && k !== "paper" && k !== "template" && k !== "output") add.push({ k: k, v: keep[k] });
      });
      ops.push({ op: "patch", path: rkPath, patch: add.map(function (x) { return { op: "add", path: "/" + esc(x.k), value: x.v }; }) });
    }
    return { title: "Desain format cetak " + (want.label || name), ops: ops };
  };

  /* ================================================================ browser only from here */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useRef = React.useRef;

  function errText(e) { return RA.ubahError ? RA.ubahError(e) : (e && e.message) || T("Permintaan gagal"); }
  var SPANS = [12, 9, 8, 6, 4, 3].map(function (n) { return { value: String(n), label: n === 12 ? T("Penuh") : n + "/12" }; });
  function aligns() { return [{ value: "left", label: T("Kiri") }, { value: "center", label: T("Tengah") }, { value: "right", label: T("Kanan") }]; }
  var NEW = "__baru";

  /** Ubah › Desain cetakan: p.model, p.meta, p.api, p.u, p.record (the open record, optional), p.onClose. */
  RA.PrintDesigner = function (p) {
    var meta = p.meta, model = p.model, mm = modelOf(meta, model) || {};
    var formats = (global.RangkaAppAPI && global.RangkaAppAPI.printFormats ? global.RangkaAppAPI.printFormats(meta, model) : (mm.prints || []))
      .filter(function (f) { return f.output !== "xml"; });
    var taken = {};
    Object.keys(meta.models || {}).forEach(function (m) { ((meta.models[m] || {}).prints || []).forEach(function (f) { taken[f.name] = 1; }); });

    var fs = useState(formats.length ? formats[0].name : NEW), fmt = fs[0], setFmt = fs[1];
    var is = useState(null), info = is[0], setInfo = is[1];             // GET /print-designer/{format}, null for a new one
    var ls = useState(true), loading = ls[0], setLoading = ls[1];
    var ds = useState(null), design = ds[0], setDesign = ds[1];
    var stored = useRef(null);                                          // the design to go back to from HTML mode
    var htmlBase = useRef(null);                                        // the HTML as it was when HTML mode opened
    var handEdited = useRef(false);                                     // the file was opened as hand-edited HTML
    var titleRef = useRef(null);
    var aks = useState(false), ask = aks[0], setAsk = aks[1];          // asking before blocks replace hand-edited HTML
    var ms = useState("design"), mode = ms[0], setMode = ms[1];
    var ts = useState(""), template = ts[0], setTemplate = ts[1];
    var ps = useState("A4"), paper = ps[0], setPaper = ps[1];
    var lbs = useState(""), label = lbs[0], setLabel = lbs[1];
    var ss = useState(0), sel = ss[0], setSel = ss[1];
    var rs = useState(p.record || ""), record = rs[0], setRecord = rs[1];
    var rds = useState(p.record || ""), recordDraft = rds[0], setRecordDraft = rds[1];
    var pvs = useState(null), preview = pvs[0], setPreview = pvs[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var as = useState(""), announce = as[0], setAnnounce = as[1];
    var drs = useState(null), drag = drs[0], setDrag = drs[1];      // {from: index} or {type}
    var ovs = useState(null), over = ovs[0], setOver = ovs[1];
    var blockRefs = useRef([]);
    var focusAfter = useRef(null);

    // open a format: blocks when the file is exactly its design, else HTML (contract 0135 §4)
    useEffect(function () {
      var dead = false;
      setErr(null); setPreview(null); setSel(0);
      if (fmt === NEW) {
        setInfo(null); setDesign(RA.pdDefaultDesign(meta, model)); stored.current = null; handEdited.current = false; setMode("design"); setTemplate("");
        setPaper("A4"); setLabel(""); setLoading(false);
        return undefined;
      }
      setLoading(true);
      p.api.printDesign(fmt).then(function (r) {
        if (dead) return;
        setInfo(r); setPaper(r.paper || "A4"); setLabel(L(r.label) || r.name); setTemplate(r.template || "");
        stored.current = r.design || null;
        htmlBase.current = r.template || "";
        handEdited.current = !!r.manual;
        if (r.design && !r.manual) { setDesign(r.design); setMode("design"); } else { setDesign(null); setMode("html"); }
        setLoading(false);
      }, function (e) { if (!dead) { setErr(errText(e)); setLoading(false); } });
      return function () { dead = true; };
    }, [fmt]);

    // the live preview, 400 ms after the last edit
    useEffect(function () {
      if (loading || (mode === "design" && !design)) return undefined;
      var dead = false;
      var t = setTimeout(function () {
        var body = { model: model, paper: paper, label: label || undefined };
        if (record) body.record = record;
        if (fmt !== NEW) body.format = fmt;
        if (mode === "design") body.design = design; else body.template = template;
        p.api.printDesignRender(body).then(function (r) { if (!dead) setPreview(r); }, function (e) {
          if (dead) return;
          var be = e && e.body && e.body.error;
          setPreview({ error: errText(e), block: be && typeof be.block === "number" ? be.block : null });
        });
      }, 400);
      return function () { dead = true; clearTimeout(t); };
    }, [design, template, mode, paper, label, record, loading]);

    useEffect(function () { if (titleRef.current) titleRef.current.focus(); }, []);
    useEffect(function () {
      if (focusAfter.current == null) return;
      var el = blockRefs.current[focusAfter.current];
      focusAfter.current = null;
      if (el && el.focus) el.focus();
    });

    var blocks = (design && design.blocks) || [];
    function setBlocks(next) { setDesign({ version: 1, blocks: next }); }
    function patchBlock(i, change) {
      setBlocks(blocks.map(function (b, j) {
        if (j !== i) return b;
        var n = Object.assign({}, b, change);
        Object.keys(n).forEach(function (k) { if (n[k] === undefined) delete n[k]; });
        return n;
      }));
    }
    function title(b) { return RA.pdBlockTitle(b, meta, model); }
    function move(from, to, focus) {
      if (to < 0 || to >= blocks.length || from === to) return;
      var b = blocks[from];
      setBlocks(RA.pdMove(blocks, from, to));
      setSel(to);
      setAnnounce(T("{block} dipindah ke posisi {at} dari {n}", { block: title(b), at: to + 1, n: blocks.length }));
      if (focus) focusAfter.current = to;
    }
    function add(type, at) {
      var b = RA.pdNewBlock(type, meta, model);
      if (!b) { setAnnounce(T("Tabel ini tidak punya baris untuk dicetak")); return; }
      var i = at == null ? (blocks.length ? Math.min(sel + 1, blocks.length) : 0) : at;
      var next = blocks.slice();
      next.splice(i, 0, b);
      setBlocks(next);
      setSel(i);
      setAnnounce(T("{block} ditambahkan di posisi {at}", { block: title(b), at: i + 1 }));
    }
    function remove(i) {
      var b = blocks[i];
      var next = blocks.slice();
      next.splice(i, 1);
      setBlocks(next);
      var to = Math.max(0, Math.min(i, next.length - 1));
      setSel(to);
      setAnnounce(T("{block} dihapus", { block: title(b) }));
      if (next.length) focusAfter.current = to;
    }
    function toDesign(confirmed) {
      if (!confirmed && (handEdited.current || template !== htmlBase.current)) { setAsk(true); return; }
      setAsk(false);
      handEdited.current = false;
      setDesign(stored.current || RA.pdDefaultDesign(meta, model));
      setMode("design");
      setSel(0);
    }
    function toHTML() {
      stored.current = design;
      var t = preview && !preview.error && preview.template ? preview.template : template;
      htmlBase.current = t;
      setTemplate(t);
      setMode("html");
    }
    function save() {
      if (busy) return;
      setErr(null);
      if (mode === "html" && !template.trim()) { setErr(T("Template masih kosong.")); return; }
      var name = fmt === NEW ? RA.pdName(label, taken) : fmt;
      setBusy(true);
      // the template of the design as it is now (the preview may still be waiting for its 400 ms)
      var body = { model: model, paper: paper, label: label || undefined, design: design, record: record || undefined, format: fmt !== NEW ? fmt : undefined };
      var tpl = mode === "design" ? p.api.printDesignRender(body).then(function (r) { return r.template; }) : Promise.resolve(template);
      tpl.then(function (t) {
        return p.u.run(RA.pdOps(info, { name: name, model: model, label: label.trim() || name, paper: paper, template: t }));
      }).then(function () { setBusy(false); p.onClose(); }, function (e) {
        setBusy(false);
        if (e && e.code === "busy") return;
        setErr(errText(e));
      });
    }

    /* ---------------------------------------------------------------- the three columns */
    var palette = h("section", { className: "ap-pd-palette", "aria-labelledby": "ap-pd-palette-t" },
      h("h3", { id: "ap-pd-palette-t" }, T("Tambah")),
      h("p", { className: "ap-muted" }, T("Klik untuk menambah setelah blok terpilih, atau seret ke halaman.")),
      h("ul", null, RA.pdPalette.map(function (x) {
        var off = mode !== "design" || (x.type === "table" && !RA.pdTables(meta, model).length);
        return h("li", { key: x.type },
          h("button", { type: "button", className: "ap-pd-pal", disabled: off, draggable: !off,
            onDragStart: function (e) { try { e.dataTransfer.setData("text/plain", x.type); e.dataTransfer.effectAllowed = "copy"; } catch (z) { /* some browsers refuse */ } setDrag({ type: x.type }); },
            onDragEnd: function () { setDrag(null); setOver(null); },
            onClick: function () { add(x.type); } }, h(R.Icon, { name: x.icon }), paletteLabel(x.type)));
      })));

    function onDrop(i) {
      var d = drag;
      setDrag(null); setOver(null);
      if (!d) return;
      if (d.type) add(d.type, i);
      else if (typeof d.from === "number") move(d.from, i >= blocks.length ? blocks.length - 1 : i, false);
    }
    var canvas = h("section", { className: "ap-pd-canvas", "aria-labelledby": "ap-pd-canvas-t" },
      h("h3", { id: "ap-pd-canvas-t" }, T("Halaman")),
      mode !== "design" ? h(R.Alert, { tone: "info", title: info && info.design ? T("HTML format ini diubah manual") : T("Format ini ditulis sebagai HTML") },
        T("Ubah HTML di bawah, atau pilih Desain untuk menyusun ulang dengan blok.") + " " + (info && info.design ? T("Desain tersimpan akan dibuka lagi, dan perubahan HTML manual diganti.") : T("Desain baru akan mengganti HTML ini.")))
        : h("p", { className: "ap-muted", id: "ap-pd-keys" }, T("Pilih blok lalu tekan Alt + panah atas/bawah untuk memindah, Delete untuk menghapus.")),
      mode === "design" ? h("ol", { className: "ap-pd-blocks", "aria-describedby": "ap-pd-keys",
          onDragOver: function (e) { e.preventDefault(); },
          onDrop: function (e) { e.preventDefault(); onDrop(blocks.length); } },
        blocks.map(function (b, i) {
          var bad = preview && preview.block === i;
          return h("li", { key: i, className: "ap-pd-block" + (sel === i ? " is-sel" : "") + (bad ? " is-bad" : "") + (over === i && drag ? " over" : ""),
              style: { gridColumn: "span " + (b.span || 12) }, draggable: true,
              onDragStart: function (e) { try { e.dataTransfer.setData("text/plain", String(i)); e.dataTransfer.effectAllowed = "move"; } catch (z) { /* some browsers refuse */ } setDrag({ from: i }); },
              onDragEnd: function () { setDrag(null); setOver(null); },
              onDragOver: function (e) { e.preventDefault(); e.stopPropagation(); setOver(i); },
              onDrop: function (e) { e.preventDefault(); e.stopPropagation(); onDrop(i); } },
            h("button", { type: "button", className: "ap-pd-block-b", "aria-pressed": sel === i ? "true" : "false",
                ref: function (el) { blockRefs.current[i] = el; },
                onClick: function () { setSel(i); },
                onKeyDown: function (e) {
                  if (e.altKey && (e.key === "ArrowUp" || e.key === "ArrowDown")) { e.preventDefault(); move(i, i + (e.key === "ArrowUp" ? -1 : 1), true); }
                  else if (e.key === "Delete" || e.key === "Backspace") { e.preventDefault(); remove(i); }
                } },
              h("span", { className: "ap-pd-handle", "aria-hidden": "true" }, h(R.Icon, { name: "drag" })),
              h("span", { className: "ap-pd-block-t" }, title(b)),
              bad ? h("span", { className: "rk-sr" }, " (" + T("perlu diperbaiki") + ")") : null));
        }),
        !blocks.length ? h("li", { className: "ap-pd-empty" }, T("Halaman kosong. Tambah blok dari daftar di kiri.")) : null)
        : h(R.Textarea, { id: "ap-pd-html", label: T("HTML (Go template)"), rows: 22, value: template, spellCheck: false, className: "ap-pd-code",
          onChange: function (e) { setTemplate(e.target.value); } }));

    var props = mode === "design" && blocks[sel] ? h(BlockProps, { key: sel, b: blocks[sel], i: sel, n: blocks.length, meta: meta, model: model,
      onChange: function (c) { patchBlock(sel, c); }, onMove: function (to) { move(sel, to, true); }, onRemove: function () { remove(sel); }, setErr: setErr }) : null;

    var pv = !preview ? h(R.Spinner, { label: T("Memuat pratinjau") })
      : preview.error ? h(R.Alert, { tone: "bad", title: T("Pratinjau gagal") }, preview.error)
        : h(React.Fragment, null,
          h("p", { className: "ap-muted" }, preview.sample ? T("Contoh kosong: belum ada dokumen yang bisa kamu cetak.") : T("Dengan data {record}", { record: preview.record })),
          h("div", { className: "ap-pd-paper" },
            h("iframe", { title: T("Pratinjau cetak"), sandbox: "", srcDoc: preview.html, className: "ap-pd-frame", style: { width: RA.pdPaperWidth[paper] || "210mm" } })));

    var side = h("section", { className: "ap-pd-side", "aria-label": T("Pengaturan dan pratinjau") },
      props ? h("div", { className: "ap-pd-props" }, h("h3", null, T("Blok terpilih")), props) : null,
      h("div", { className: "ap-pd-preview", "aria-live": "polite" },
        h("h3", null, T("Pratinjau")),
        h("form", { className: "ap-pd-record", onSubmit: function (e) { e.preventDefault(); setRecord(recordDraft.trim()); } },
          h(R.Field, { id: "ap-pd-record", label: T("Dokumen contoh"), hint: T("Nomor dokumen; kosongkan untuk dokumen terakhir"), value: recordDraft,
            onChange: function (e) { setRecordDraft(e.target.value); }, onBlur: function () { setRecord(recordDraft.trim()); } })),
        pv));

    var name = fmt === NEW ? RA.pdName(label, taken) : fmt;
    return h("div", { className: "ap-pd", role: "dialog", "aria-modal": "true", "aria-labelledby": "ap-pd-t",
        onKeyDown: function (e) { if (e.key === "Escape" && !busy && !ask) { e.stopPropagation(); p.onClose(); } } },
      h("header", { className: "ap-pd-head" },
        h("h2", { id: "ap-pd-t", tabIndex: -1, ref: titleRef }, T("Desain cetakan") + " · " + (UL(mm.label) || model)),
        h("div", { className: "ap-pd-headf" },
          h(R.NativeSelect, { id: "ap-pd-format", label: T("Format"), value: fmt, onChange: function (e) { setFmt(e.target.value); },
            options: formats.map(function (f) { return { value: f.name, label: UL(f.label) || f.name }; }).concat([{ value: NEW, label: T("Format baru…") }]) }),
          h(R.Field, { id: "ap-pd-label", label: T("Nama format"), value: label, placeholder: L(mm.label) || T("Format cetak"), onChange: function (e) { setLabel(e.target.value); },
            hint: fmt === NEW ? T("Berkas: {file}", { file: "print/" + name + ".html" }) : info && !info.site ? T("Disimpan sebagai salinan perusahaan; format app tetap utuh") : undefined }),
          h(R.NativeSelect, { id: "ap-pd-paper", label: T("Kertas"), value: paper, options: RA.pdPapers.map(function (x) { return { value: x.value, label: paperLabel(x.value) }; }), onChange: function (e) { setPaper(e.target.value); } }),
          h("div", { className: "ap-pd-mode", role: "group", "aria-label": T("Cara mengubah") },
            h("button", { type: "button", "aria-pressed": mode === "design" ? "true" : "false", onClick: function () { if (mode !== "design") toDesign(false); } }, T("Desain")),
            h("button", { type: "button", "aria-pressed": mode === "html" ? "true" : "false", onClick: function () { if (mode !== "html") toHTML(); } }, "HTML"))),
        h("div", { className: "ap-pd-acts" },
          h(R.Button, { variant: "quiet", onClick: p.onClose, disabled: busy }, T("Batal")),
          h(R.Button, { variant: "primary", icon: "check", loading: busy, disabled: busy || loading, onClick: save }, T("Simpan")))),
      err ? h(R.Alert, { tone: "bad", title: err }) : null,
      h("span", { className: "rk-sr", role: "status", "aria-live": "polite" }, announce),
      loading ? h(R.Spinner, { label: T("Memuat format") }) : h("div", { className: "ap-pd-body" }, palette, canvas, side),
      ask ? h(R.Dialog, { title: T("Ganti HTML dengan desain?"), variant: "confirm", confirmLabel: T("Ganti dengan desain"), cancelLabel: T("Tetap di HTML"),
        onConfirm: function () { toDesign(true); }, onClose: function () { setAsk(false); } },
        h("p", null, T("HTML yang diubah manual akan diganti oleh desain blok. Perubahan baru tersimpan setelah kamu menekan Simpan."))) : null);
  };

  /** The selected block's settings. */
  function BlockProps(p) {
    var b = p.b, meta = p.meta, model = p.model, id = "ap-pd-b-";
    function set(k) { return function (e) { var c = {}; c[k] = e.target.value; p.onChange(c); }; }
    var out = [];
    if (b.type === "heading") {
      out.push(h(R.Field, { key: "t", id: id + "text", label: T("Teks"), value: b.text || "", onChange: set("text") }));
      out.push(h(R.NativeSelect, { key: "l", id: id + "level", label: T("Ukuran"), value: String(b.level || 1),
        options: [{ value: "1", label: T("Besar") }, { value: "2", label: T("Sedang") }, { value: "3", label: T("Kecil") }],
        onChange: function (e) { p.onChange({ level: e.target.value === "1" ? undefined : Number(e.target.value) }); } }));
    }
    if (b.type === "text") {
      out.push(h(R.Textarea, { key: "t", id: id + "text", label: T("Teks"), rows: 4, value: b.text || "", onChange: set("text") }));
      out.push(h(R.NativeSelect, { key: "s", id: id + "style", label: T("Gaya"), value: b.style || "normal",
        options: [{ value: "normal", label: T("Biasa") }, { value: "muted", label: T("Redup") }, { value: "small", label: T("Kecil") }, { value: "bold", label: T("Tebal") }, { value: "large", label: T("Besar") }],
        onChange: function (e) { p.onChange({ style: e.target.value === "normal" ? undefined : e.target.value }); } }));
    }
    if (b.type === "field") {
      var choices = RA.pdFieldChoices(meta, model), cur = choices.filter(function (c) { return c.value === b.field; })[0];
      out.push(h(R.NativeSelect, { key: "f", id: id + "field", label: T("Kolom"), value: b.field, options: choices,
        onChange: function (e) { p.onChange({ field: e.target.value, format: undefined }); } }));
      out.push(h(R.Checkbox, { key: "sl", id: id + "showlabel", label: T("Tampilkan label"), checked: b.label !== "",
        onChange: function (e) { p.onChange({ label: e.target.checked ? undefined : "" }); } }));
      if (b.label !== "") out.push(h(R.Field, { key: "lb", id: id + "label", label: T("Label"), value: b.label || "", placeholder: cur ? cur.label.split(" › ").pop() : "",
        hint: T("Kosongkan untuk memakai nama kolom"), onChange: function (e) { p.onChange({ label: e.target.value || undefined }); } }));
      out.push(h(R.NativeSelect, { key: "fm", id: id + "format", label: T("Format"), value: b.format || "auto", options: RA.pdFormats(cur && cur.type),
        onChange: function (e) { p.onChange({ format: e.target.value === "auto" ? undefined : e.target.value }); } }));
    }
    if (b.type === "table") out.push(h(TableProps, { key: "tb", b: b, meta: meta, model: model, onChange: p.onChange }));
    if (b.type === "image") {
      out.push(h(R.NativeSelect, { key: "s", id: id + "source", label: T("Sumber"), value: b.source,
        options: [{ value: "logo", label: T("Logo kop surat") }, { value: "upload", label: T("Unggah gambar") }, { value: "qr", label: T("Kode QR dari kolom") }, { value: "barcode", label: T("Barcode dari kolom") }],
        onChange: function (e) {
          var s = e.target.value, f = RA.pdFieldChoices(meta, model, true)[0];
          p.onChange({ source: s, field: s === "qr" || s === "barcode" ? (b.field || (f && f.value)) : undefined, data: undefined });
        } }));
      if (b.source === "qr" || b.source === "barcode") out.push(h(R.NativeSelect, { key: "f", id: id + "field", label: T("Kolom"), value: b.field, options: RA.pdFieldChoices(meta, model, true), onChange: set("field") }));
      if (b.source === "upload") {
        out.push(h("div", { key: "u", className: "rk-field" },
          h("label", { htmlFor: id + "file" }, T("Berkas PNG atau JPEG, paling besar 200 KB")),
          h("input", { id: id + "file", type: "file", accept: "image/png,image/jpeg", onChange: function (e) {
            var file = e.target.files && e.target.files[0];
            if (!file) return;
            if (!/^image\/(png|jpeg)$/.test(file.type) || file.size > 200 * 1024) { p.setErr(T("Gambar harus PNG atau JPEG dan paling besar 200 KB.")); return; }
            var rd = new global.FileReader();
            rd.onload = function () { p.setErr(null); p.onChange({ data: String(rd.result) }); };
            rd.readAsDataURL(file);
          } }),
          b.data ? h("p", { className: "ap-muted" }, T("Gambar sudah dipilih.")) : null));
      }
      out.push(h(R.Field, { key: "w", id: id + "width", label: T("Lebar gambar (mm)"), type: "number", min: 5, max: 190, value: b.width || "",
        onChange: function (e) { p.onChange({ width: e.target.value ? Number(e.target.value) : undefined }); } }));
    }
    if (b.type === "spacer") out.push(h(R.Field, { key: "h", id: id + "height", label: T("Tinggi (mm)"), type: "number", min: 1, max: 100, value: b.height || 5,
      onChange: function (e) { p.onChange({ height: e.target.value ? Number(e.target.value) : undefined }); } }));
    out.push(h(R.NativeSelect, { key: "sp", id: id + "span", label: T("Lebar"), value: String(b.span || 12), options: SPANS,
      onChange: function (e) { p.onChange({ span: e.target.value === "12" ? undefined : Number(e.target.value) }); } }));
    if (b.type !== "letterhead" && b.type !== "divider" && b.type !== "spacer" && b.type !== "table") {
      out.push(h(R.NativeSelect, { key: "al", id: id + "align", label: T("Rata"), value: b.align || "left", options: aligns(),
        onChange: function (e) { p.onChange({ align: e.target.value === "left" ? undefined : e.target.value }); } }));
    }
    out.push(h("div", { key: "acts", className: "ap-pd-bacts" },
      h(R.Button, { size: "sm", icon: "arrowup", disabled: p.i === 0, onClick: function () { p.onMove(p.i - 1); } }, T("Naik")),
      h(R.Button, { size: "sm", icon: "arrowdown", disabled: p.i === p.n - 1, onClick: function () { p.onMove(p.i + 1); } }, T("Turun")),
      h(R.Button, { size: "sm", variant: "danger", icon: "delete", onClick: p.onRemove }, T("Hapus blok"))));
    return h("div", { className: "ap-pd-form" }, h("p", { className: "ap-pd-kind" }, RA.pdBlockTitle(b, meta, model)), out);
  }

  /** A table block: which table, its columns (add, remove, reorder, label, format, total) and the row numbers. */
  function TableProps(p) {
    var b = p.b, meta = p.meta, model = p.model, cols = b.columns || [];
    var choices = RA.pdColumnChoices(meta, model, b.field);
    function setCols(next) { p.onChange({ columns: next }); }
    function setCol(i, c) {
      setCols(cols.map(function (x, j) {
        if (j !== i) return x;
        var n = Object.assign({}, x, c);
        Object.keys(n).forEach(function (k) { if (n[k] === undefined) delete n[k]; });
        return n;
      }));
    }
    return h(React.Fragment, null,
      h(R.NativeSelect, { id: "ap-pd-b-table", label: T("Tabel"), value: b.field, options: RA.pdTables(meta, model), onChange: function (e) {
        var t = e.target.value;
        p.onChange({ field: t, columns: RA.pdColumnChoices(meta, model, t).slice(0, 5).map(function (c) { return { field: c.value }; }) });
      } }),
      h(R.Checkbox, { id: "ap-pd-b-rownum", label: T("Nomor baris"), checked: !!b.row_numbers, onChange: function (e) { p.onChange({ row_numbers: e.target.checked || undefined }); } }),
      h("fieldset", { className: "ap-pd-cols" }, h("legend", null, T("Kolom tabel")),
        h("ol", null, cols.map(function (c, i) {
          var cur = choices.filter(function (x) { return x.value === c.field; })[0], n = i + 1;
          return h("li", { key: i, className: "ap-pd-col" },
            h(R.NativeSelect, { id: "ap-pd-c" + i + "-f", label: T("Kolom {n}", { n: n }), value: c.field, options: choices,
              onChange: function (e) { setCol(i, { field: e.target.value, format: undefined, total: undefined }); } }),
            h(R.Field, { id: "ap-pd-c" + i + "-l", label: T("Judul kolom {n}", { n: n }), value: c.label || "", placeholder: cur ? cur.label : "",
              onChange: function (e) { setCol(i, { label: e.target.value || undefined }); } }),
            h(R.NativeSelect, { id: "ap-pd-c" + i + "-fm", label: T("Format kolom {n}", { n: n }), value: c.format || "auto", options: RA.pdFormats(cur && cur.type),
              onChange: function (e) { setCol(i, { format: e.target.value === "auto" ? undefined : e.target.value }); } }),
            cur && NUMERIC[cur.type] ? h(R.Checkbox, { id: "ap-pd-c" + i + "-t", label: T("Jumlahkan di bawah"), checked: !!c.total,
              onChange: function (e) { setCol(i, { total: e.target.checked || undefined }); } }) : null,
            h("span", { className: "ap-pd-coltools" },
              h(R.IconButton, { icon: "arrowup", label: T("Naikkan kolom {n}", { n: n }), disabled: i === 0, onClick: function () { setCols(RA.pdMove(cols, i, i - 1)); } }),
              h(R.IconButton, { icon: "arrowdown", label: T("Turunkan kolom {n}", { n: n }), disabled: i === cols.length - 1, onClick: function () { setCols(RA.pdMove(cols, i, i + 1)); } }),
              h(R.IconButton, { icon: "delete", label: T("Hapus kolom {n}", { n: n }), disabled: cols.length <= 1, onClick: function () { setCols(cols.filter(function (_, j) { return j !== i; })); } })));
        })),
        cols.length < 12 && choices.length ? h(R.Button, { size: "sm", icon: "add", variant: "quiet", onClick: function () { setCols(cols.concat([{ field: choices[0].value }])); } }, T("Tambah kolom")) : null));
  }
})(typeof window !== "undefined" ? window : globalThis);
