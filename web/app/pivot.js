/* Rangka end-user app: pivots and reports (contract 0120).
 *
 * RangkaApp.PivotView({ctx, model, pivot, q, filter, assignedTo, reload, onChange}) is the list's pivot (Laporan · Pivot): Baris (up
 * to 3 fields), Kolom (up to 2), Nilai (count, or sum/avg/min/max of a number field) and the grain of a date axis, over
 * the rows the list matches (GET /api/v1/pivot/{model}), with row, column and grand totals and "Unduh" (Excel, CSV,
 * PDF). The pivot it shows is kept with the list's settings and saved as a pivot view from the view picker (views.js).
 *
 * RangkaApp.ReportsPage({route}) is #/laporan, the reports the person may open (GET /api/v1/reports), and #/laporan/<name>
 * opens one: a pivot report shows its pivot; a query report its parameters as a form ("Tampilkan") and then its rows in
 * the column formats, its totals line and "Unduh".
 *
 * Pure helpers (unit-tested in test/pivot.test.js): pivotAxisFields, pivotValueOptions, pivotDefaults, cleanPivot,
 * pivotValueLabel, pivotValueText, pivotHeaders, reportCellText, reportParamValues, reportHash.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};

  function L(v) { return RA.L ? RA.L(v) : (v && typeof v === "object" ? v.id || v.en || "" : v == null ? "" : String(v)); }

  /* ================================================================ pure helpers */

  var AXIS_TYPES = { data: 1, int: 1, check: 1, select: 1, link: 1, date: 1, datetime: 1, rating: 1, email: 1, phone: 1, npwp: 1, barcode: 1, time: 1 };
  var NUMBER_TYPES = { currency: 1, int: 1, float: 1, percent: 1 };
  var GRAINS = [{ value: "day", label: T("Per hari") }, { value: "week", label: T("Per minggu") }, { value: "month", label: T("Per bulan") },
    { value: "quarter", label: T("Per kuartal") }, { value: "year", label: T("Per tahun") }];
  var KIND_LABEL = { sum: T("Jumlah"), avg: T("Rata-rata"), min: T("Terkecil"), max: T("Terbesar") };
  var LIMITS = { rows: 3, cols: 2, values: 6 };

  function fieldOf(mm, n) { return ((mm && mm.fields) || []).filter(function (f) { return f.name === n; })[0]; }
  function splitAxis(a) { var i = String(a).indexOf(":"); return i < 0 ? [String(a), ""] : [a.slice(0, i), a.slice(i + 1)]; }

  /** Fields a pivot of model mm can group by: [{name, label, type, date}] (fields hidden from the person are not in meta),
   *  the derived status of a submittable model first, created_at last. */
  function pivotAxisFields(mm) {
    var out = [];
    if (mm && mm.is_submittable) out.push({ name: "status", label: T("Status"), type: "data", date: false });
    ((mm && mm.fields) || []).forEach(function (f) {
      if (!AXIS_TYPES[f.type] || f.type === "password") return;
      out.push({ name: f.name, label: L(f.label) || f.name, type: f.type, date: f.type === "date" || f.type === "datetime" });
    });
    out.push({ name: "created_at", label: T("Dibuat"), type: "datetime", date: true });
    return out;
  }

  /** The values a pivot of mm can compute: count, then sum/avg/min/max of every number field. */
  function pivotValueOptions(mm) {
    var out = [{ value: "count", label: T("Jumlah data") }];
    ((mm && mm.fields) || []).forEach(function (f) {
      if (!NUMBER_TYPES[f.type]) return;
      ["sum", "avg", "min", "max"].forEach(function (k) { out.push({ value: k + ":" + f.name, label: KIND_LABEL[k] + " " + (L(f.label) || f.name) }); });
    });
    return out;
  }

  /** A first pivot for mm: rows by its first link or select field, columns by its first date field per month, values
   *  count and the sum of its first rupiah field shown in the list (else its first rupiah field). */
  function pivotDefaults(mm) {
    var fields = (mm && mm.fields) || [];
    var row = fields.filter(function (f) { return f.type === "link" || f.type === "select"; })[0];
    var date = fields.filter(function (f) { return f.type === "date"; })[0];
    var money = fields.filter(function (f) { return f.type === "currency" && f.in_list; })[0] || fields.filter(function (f) { return f.type === "currency"; })[0];
    return { rows: row ? [row.name] : mm && mm.is_submittable ? ["status"] : [], cols: date ? [date.name + ":month"] : [],
      values: ["count"].concat(money ? ["sum:" + money.name] : []) };
  }

  /** p with every axis and value mm cannot use dropped, each field once, within the limits; values never empty. */
  function cleanPivot(mm, p) {
    p = p || {};
    var axes = {}, seen = {};
    pivotAxisFields(mm).forEach(function (f) { axes[f.name] = f; });
    function keep(list, max) {
      var out = [];
      (Array.isArray(list) ? list : []).forEach(function (a) {
        var s = splitAxis(a), f = axes[s[0]];
        if (!f || seen[s[0]] || out.length >= max) return;
        if (s[1] && (!f.date || !GRAINS.some(function (g) { return g.value === s[1]; }))) return;
        seen[s[0]] = 1;
        out.push(f.date && !s[1] ? s[0] + ":month" : a);
      });
      return out;
    }
    var vals = {};
    pivotValueOptions(mm).forEach(function (o) { vals[o.value] = 1; });
    var values = (Array.isArray(p.values) ? p.values : []).filter(function (v, i, a) { return vals[v] && a.indexOf(v) === i; }).slice(0, LIMITS.values);
    return { rows: keep(p.rows, LIMITS.rows), cols: keep(p.cols, LIMITS.cols), values: values.length ? values : ["count"] };
  }

  /** "Jumlah data", "Jumlah Total", "Rata-rata Total", … */
  function pivotValueLabel(mm, v) {
    if (v === "count") return T("Jumlah data");
    var s = splitAxis(v), f = fieldOf(mm, s[1]);
    return (KIND_LABEL[s[0]] || s[0]) + " " + ((f && L(f.label)) || s[1]);
  }

  function tanggal(s) {
    var api = global.RangkaAppAPI;
    return api && api.tanggal ? api.tanggal(s) : s;
  }

  function group(n, frac) {
    var neg = n < 0, a = Math.abs(n), whole = Math.floor(a), rest = a - whole;
    var s = String(whole).replace(/\B(?=(\d{3})+(?!\d))/g, ".");
    if (frac && rest > 0.0001) s += "," + rest.toFixed(2).slice(2).replace(/0$/, "");
    return (neg ? "-" : "") + s;
  }

  /** A value of the pivot as text: Rp for a rupiah field (count never), a percent sign, grouped digits. */
  function pivotValueText(mm, v, x) {
    if (x == null || x === "") return "";
    var n = Number(x);
    if (isNaN(n)) return String(x);
    if (v === "count") return group(n, false);
    var f = fieldOf(mm, splitAxis(v)[1]);
    if (f && f.type === "currency") return "Rp " + group(Math.round(n), false);
    if (f && f.type === "percent") return group(n, true) + "%";
    return group(n, true);
  }

  /** The words of one key of a pivot axis in the person's language (contract 0125 §6): the kernel groups dates in the
   *  business's zone and names buckets in Indonesian; a date bucket (2026-12-03, 2026-12, 2026-Q4) and a yes/no key are
   *  written again here, anything else keeps the kernel's label. axis is "field" or "field:grain". */
  function pivotKeyLabel(axis, key, label) {
    var I = global.RangkaI18n, grain = splitAxis(axis || "")[1] || "", k = key == null ? "" : String(key), m;
    if (key === true || key === false) return key ? T("Ya") : T("Tidak");
    if (!I || !grain || key == null) return label;
    if (grain === "month" && (m = /^(\d{4})-(\d{2})$/.exec(k))) return I.months(false)[Number(m[2]) - 1] + " " + m[1];
    if (grain === "quarter" && (m = /^(\d{4})-Q([1-4])$/.exec(k))) return T("K{q} {year}", { q: m[2], year: m[1] });
    if ((grain === "day" || grain === "week") && /^\d{4}-\d{2}-\d{2}$/.test(k)) return I.date(k);
    return label;
  }

  /** The labels of a row or column key, each through pivotKeyLabel. */
  function keyLabels(axes, k) {
    return (k.labels || []).map(function (l, i) { return pivotKeyLabel((axes || [])[i], (k.keys || [])[i], l); });
  }

  /** The header rows of a pivot result: [[{label, colSpan, rowSpan, scope}]], the row axes' labels on the left. */
  function pivotHeaders(mm, res) {
    var rows = res.rows || [], cols = res.cols || [], vals = res.values || [], multi = vals.length > 1;
    var lead = (rows.length ? rows : [""]).map(function (a) {
      var f = pivotAxisFields(mm).filter(function (x) { return x.name === splitAxis(a)[0]; })[0];
      return { label: f ? f.label : "", rowSpan: multi && cols.length ? 2 : 1, scope: "col" };
    });
    var top = lead.slice(), sub = [];
    if (!cols.length) {
      vals.forEach(function (v) { top.push({ label: pivotValueLabel(mm, v), colSpan: 1, numeric: true, scope: "col" }); });
      return [top];
    }
    (res.col_keys || []).forEach(function (k) {
      top.push({ label: keyLabels(cols, k).join(" / "), colSpan: vals.length, numeric: true, scope: multi ? "colgroup" : "col" });
      if (multi) vals.forEach(function (v) { sub.push({ label: pivotValueLabel(mm, v), numeric: true, scope: "col" }); });
    });
    top.push({ label: T("Total"), colSpan: vals.length, numeric: true, scope: multi ? "colgroup" : "col" });
    if (multi) vals.forEach(function (v) { sub.push({ label: pivotValueLabel(mm, v), numeric: true, scope: "col" }); });
    return multi ? [top, sub] : [top];
  }

  /** A query report cell as text by its column's format; a link as the title the kernel resolved (labels[code]). */
  function reportCellText(col, v, labels) {
    if (v == null || v === "") return "";
    switch (col.format) {
      case "currency": return isNaN(Number(v)) ? String(v) : "Rp " + group(Math.round(Number(v)), false);
      case "int": return isNaN(Number(v)) ? String(v) : group(Math.round(Number(v)), false);
      case "number": return isNaN(Number(v)) ? String(v) : group(Number(v), true);
      case "percent": return isNaN(Number(v)) ? String(v) : group(Number(v), true) + "%";
      case "check": return v === true || v === "true" ? T("Ya") : T("Tidak");
      case "date": return tanggal(String(v));
      case "datetime": return global.RangkaI18n && /T|\d \d/.test(String(v)) ? global.RangkaI18n.dateTime(v) : tanggal(String(v)); // the person's zone (contract 0125 §6)
      case "link": return (labels && labels[String(v)]) || String(v);
    }
    return String(v);
  }

  /** The form's first values: each parameter's default (dates already resolved by the kernel), else "". */
  function reportParamValues(report, given) {
    var out = {};
    ((report && report.params) || []).forEach(function (p) {
      var g = given && given[p.name];
      out[p.name] = g != null && g !== "" ? String(g) : p.default != null ? String(p.default) : "";
    });
    return out;
  }

  /** #/laporan/<name>?p.<param>=… for a report and its values (empty values left out). */
  function reportHash(name, values) {
    var q = Object.keys(values || {}).filter(function (k) { return values[k] !== "" && values[k] != null; })
      .map(function (k) { return "p." + encodeURIComponent(k) + "=" + encodeURIComponent(values[k]); });
    return "#/laporan/" + encodeURIComponent(name) + (q.length ? "?" + q.join("&") : "");
  }

  RA.pivotAxisFields = pivotAxisFields;
  RA.pivotValueOptions = pivotValueOptions;
  RA.pivotDefaults = pivotDefaults;
  RA.cleanPivot = cleanPivot;
  RA.pivotValueLabel = pivotValueLabel;
  RA.pivotValueText = pivotValueText;
  RA.pivotHeaders = pivotHeaders;
  RA.pivotKeyLabel = pivotKeyLabel;
  RA.reportCellText = reportCellText;
  RA.reportParamValues = reportParamValues;
  RA.reportHash = reportHash;
  RA.PIVOT_GRAINS = GRAINS;

  if (!global.React || !global.Rangka) return; // node tests load the helpers alone
  var React = global.React, R = global.Rangka, h = React.createElement;
  var useState = React.useState, useEffect = React.useEffect, useRef = React.useRef, useContext = React.useContext;

  function errText(e) { return (e && (e.message || (e.body && e.body.error && e.body.error.message))) || T("Coba lagi sebentar lagi."); }

  /** Save a downloaded {blob, filename}. */
  function save(r) {
    var href = URL.createObjectURL(r.blob), a = document.createElement("a");
    a.href = href;
    a.download = r.filename;
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(function () { URL.revokeObjectURL(href); }, 1000);
  }

  /** "Unduh": Excel (; for an Indonesian Excel is not needed: a workbook), CSV and PDF; PDF without Chromium opens the
   *  printable page instead. fetch(format, sep) → Promise<{blob, filename}>; page: the printable page's URL. */
  function DownloadMenu(p) {
    var bs = useState(""), busy = bs[0], setBusy = bs[1];
    function run(format, sep) {
      setBusy(format);
      p.fetch(format, sep).then(save, function (e) {
        // no Chromium (501) or a Chromium that failed (500 pdf_failed): the printed page, for the browser's print
        if (e && (e.status === 501 || e.code === "pdf_failed") && p.page) { global.open(p.page, "_blank", "noopener"); return; }
        p.toast("bad", T("Gagal mengunduh"), errText(e));
      }).then(function () { setBusy(""); });
    }
    if (!RA.ToolMenu) return null;
    return h(RA.ToolMenu, { icon: "download", label: busy ? T("Mengunduh…") : T("Unduh"), items: function () {
      return [{ heading: T("Unduh sebagai") },
        { label: T("Excel (.xlsx)"), disabled: !!busy, onSelect: function () { run("xlsx"); } },
        { label: "CSV", disabled: !!busy, onSelect: function () { run("csv"); } },
        { label: "CSV untuk Excel Indonesia (;)", disabled: !!busy, onSelect: function () { run("csv", "semicolon"); } },
        { label: "PDF", disabled: !!busy, onSelect: function () { run("pdf"); } }];
    } });
  }

  RA.DownloadMenu = DownloadMenu; // the list's "Unduh" too (contract 0148)

  /** The pivot table: headers, row labels, cells, row totals, the totals line. */
  function PivotTable(p) {
    var mm = p.mm, res = p.result, vals = res.values || [], cols = res.cols || [];
    var heads = pivotHeaders(mm, res);
    function cells(mv, key, cls) {
      return vals.map(function (v) { return h("td", { key: key + v, className: "is-num" + (cls ? " " + cls : "") }, mv ? pivotValueText(mm, v, mv[v]) : ""); });
    }
    var body = (res.row_keys || []).map(function (rk, i) {
      var labels = (res.rows || []).length ? keyLabels(res.rows, rk) : [T("Total")];
      var tds = labels.map(function (l, j) { return h("th", { key: "l" + j, scope: "row" }, l); });
      (res.col_keys || []).forEach(function (_, j) { tds = tds.concat(cells(res.cells[i][j], "c" + j + ":")); });
      if (cols.length) tds = tds.concat(cells(res.row_totals[i], "t:", "is-total"));
      return h("tr", { key: "r" + i }, tds);
    });
    var foot = null;
    if ((res.rows || []).length) {
      var ftd = [h("th", { key: "f", scope: "row", colSpan: res.rows.length }, T("Total"))];
      (res.col_keys || []).forEach(function (_, j) { ftd = ftd.concat(cells(res.col_totals[j], "f" + j + ":")); });
      if (cols.length) ftd = ftd.concat(cells(res.total, "ft:", "is-total"));
      foot = h("tfoot", null, h("tr", null, ftd));
    }
    return h("div", { className: "ap-pivot-wrap", role: "region", "aria-label": p.label || T("Tabel pivot"), tabIndex: 0 },
      h("table", { className: "ap-pivot" },
        h("thead", null, heads.map(function (row, i) {
          return h("tr", { key: i }, row.map(function (c, j) {
            return h("th", { key: j, scope: c.scope, colSpan: c.colSpan > 1 ? c.colSpan : undefined, rowSpan: c.rowSpan > 1 ? c.rowSpan : undefined, className: c.numeric ? "is-num" : undefined }, c.label);
          }));
        })),
        h("tbody", null, body), foot));
  }

  /** Baris, Kolom and Nilai pickers. */
  function PivotControls(p) {
    var mm = p.mm, pv = p.pivot, axes = pivotAxisFields(mm), id = p.idPrefix || "ap-pivot";
    function set(patch) { p.onChange(cleanPivot(mm, Object.assign({}, pv, patch))); }
    function axisSelect(key, i, label) {
      var list = pv[key] || [], cur = list[i] || "", s = splitAxis(cur), used = {};
      (pv.rows || []).concat(pv.cols || []).forEach(function (a, k) { if (a !== cur) used[splitAxis(a)[0]] = 1; });
      var opts = [{ value: "", label: i === 0 && key === "rows" ? T("Tanpa baris") : i === 0 ? T("Tanpa kolom") : "—" }].concat(axes.filter(function (f) { return !used[f.name]; }).map(function (f) { return { value: f.name, label: f.label }; }));
      function change(e) {
        var v = e.target.value, next = list.slice();
        if (!v) next.splice(i); else { var f = axes.filter(function (x) { return x.name === v; })[0]; next[i] = f && f.date ? v + ":month" : v; }
        var patch = {};
        patch[key] = next;
        set(patch);
      }
      var f = axes.filter(function (x) { return x.name === s[0]; })[0];
      return h("div", { key: key + i, className: "ap-pivot-axis" },
        h(R.NativeSelect, { id: id + "-" + key + i, label: label, options: opts, value: s[0], onChange: change }),
        f && f.date ? h(R.NativeSelect, { id: id + "-" + key + i + "-g", label: T("Rentang {field}", { field: f.label.toLowerCase() }), options: GRAINS, value: s[1] || "month", onChange: function (e) {
          var next = list.slice();
          next[i] = s[0] + ":" + e.target.value;
          var patch = {};
          patch[key] = next;
          set(patch);
        } }) : null);
    }
    var rowSel = [], colSel = [];
    for (var i = 0; i < Math.min(LIMITS.rows, (pv.rows || []).length + 1); i++) rowSel.push(axisSelect("rows", i, i ? T("Baris {n}", { n: i + 1 }) : T("Baris")));
    for (var j = 0; j < Math.min(LIMITS.cols, (pv.cols || []).length + 1); j++) colSel.push(axisSelect("cols", j, j ? T("Kolom {n}", { n: j + 1 }) : T("Kolom")));
    return h("div", { className: "ap-pivot-controls" }, rowSel, colSel,
      h("div", { className: "ap-pivot-axis ap-pivot-values" }, h(R.MultiSelect, { label: T("Nilai"), options: pivotValueOptions(mm), value: pv.values || [],
        hint: T("Paling banyak {n}", { n: LIMITS.values }), onChange: function (v) { set({ values: v.slice(0, LIMITS.values) }); } })),
      p.extra || null);
  }

  /** The list's Pivot view. */
  function PivotView(p) {
    var ctx = p.ctx, m = p.model, mm = (ctx.meta.models || {})[m] || {};
    var pv = cleanPivot(mm, p.pivot || pivotDefaults(mm));
    var rs = useState(null), res = rs[0], setRes = rs[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var seq = useRef(0);
    var key = JSON.stringify([m, pv, p.q || "", p.filter || "", p.assignedTo || "", p.tag || "", p.reload || 0]);
    var opts = { rows: pv.rows, cols: pv.cols, values: pv.values, q: p.q || undefined, filter: p.filter || undefined, assignedTo: p.assignedTo, tag: p.tag };
    useEffect(function () {
      var mine = ++seq.current;
      setErr(null);
      if (!ctx.api.pivot) return;
      ctx.api.pivot(m, opts).then(function (r) { if (mine === seq.current) setRes(r); }, function (e) { if (mine === seq.current) { setErr(e); setRes(null); } });
    }, [key, ctx.me && ctx.me.org]);
    var controls = h(PivotControls, { mm: mm, pivot: pv, onChange: p.onChange, idPrefix: "ap-pivot-" + m,
      extra: ctx.api.exportPivot && !ctx.readOnly ? h("div", { className: "ap-pivot-dl" }, h(DownloadMenu, { toast: ctx.toast,
        fetch: function (format, sep) { return ctx.api.exportPivot(m, opts, format, sep); }, page: ctx.api.pivotPageUrl(m, opts) })) : null });
    var body;
    if (ctx.readOnly) body = h(R.Alert, { tone: "info", title: T("Pivot tidak tersedia saat pratinjau") }, "Pivot membaca data yang tersimpan; terapkan perubahan dulu.");
    else if (err) body = h(R.Alert, { tone: "bad", title: T("Pivot tidak bisa dihitung") }, errText(err));
    else if (!res) body = h(R.Skeleton, { variant: "text", lines: 6 });
    else if (!res.count) body = h(R.EmptyState, { title: T("Tidak ada data yang cocok dengan filter") });
    else body = h(React.Fragment, null,
      h("p", { className: "ap-pivot-note", role: "status" }, T("Dari {n} data.", { n: group(res.count, false) }) + (res.truncated ? " " + T("Sebagian baris atau kolom tidak ditampilkan; totalnya tetap menghitung semua data.") : "")),
      h(PivotTable, { mm: mm, result: res, label: T("Pivot {model}", { model: L(mm.label) || m }) }));
    return h("div", { className: "ap-pivot-view" }, controls, body);
  }

  /** A query report's parameter as a form field. */
  function ParamField(p) {
    var prm = p.param, id = "ap-rp-" + prm.name, v = p.value;
    function on(e) { p.onChange(e.target.value); }
    if (prm.type === "select") {
      return h(R.NativeSelect, { id: id, label: prm.label, value: v, onChange: on, required: prm.required,
        options: (prm.required ? [] : [{ value: "", label: T("Semua") }]).concat((prm.options || []).map(function (o) { return { value: o.value, label: o.label || o.value }; })) });
    }
    if (prm.type === "check") {
      return h(R.NativeSelect, { id: id, label: prm.label, value: v, onChange: on,
        options: (prm.required ? [] : [{ value: "", label: T("Semua") }]).concat([{ value: "true", label: T("Ya") }, { value: "false", label: T("Tidak") }]) });
    }
    if (prm.type === "link") return h(LinkParam, p);
    var type = prm.type === "date" ? "date" : prm.type === "int" || prm.type === "number" || prm.type === "currency" ? "number" : "text";
    return h(R.Field, { id: id, label: prm.label, type: type, value: v, required: prm.required, inputMode: type === "number" ? "decimal" : undefined,
      placeholder: prm.required ? undefined : T("Semua"), onChange: on });
  }

  /** A link parameter: the first 200 records of its model the person may read, by title. */
  function LinkParam(p) {
    var prm = p.param, ctx = p.ctx;
    var rs = useState(null), recs = rs[0], setRecs = rs[1];
    useEffect(function () {
      ctx.api.list(prm.to, { limit: 200 }).then(function (r) { setRecs(r.data || []); }, function () { setRecs([]); });
    }, [prm.to]);
    var opts = (prm.required ? [] : [{ value: "", label: T("Semua") }]).concat((recs || []).map(function (rec) {
      return { value: rec.name, label: ((ctx.eng && ctx.eng.title(prm.to, rec)) || rec.name) + (ctx.eng && ctx.eng.title(prm.to, rec) && ctx.eng.title(prm.to, rec) !== rec.name ? " (" + rec.name + ")" : "") };
    }));
    if (p.value && !(recs || []).some(function (r) { return r.name === p.value; })) opts.push({ value: p.value, label: p.value });
    return h(R.NativeSelect, { id: "ap-rp-" + prm.name, label: prm.label, value: p.value, required: prm.required, disabled: !recs, options: opts,
      onChange: function (e) { p.onChange(e.target.value); } });
  }

  /** A query report's rows. */
  function QueryTable(p) {
    var res = p.result, cols = res.columns || [], hasTotal = cols.some(function (c) { return c.total; });
    var numeric = function (c) { return c.format === "currency" || c.format === "int" || c.format === "number" || c.format === "percent"; };
    function cell(c, j, v) {
      var t = reportCellText(c, v, (res.labels || {})[String(j)]);
      if (c.format === "link" && c.to && v) return h("a", { href: "#/r/" + encodeURIComponent(c.to) + "/" + encodeURIComponent(v) }, t);
      return t;
    }
    return h("div", { className: "ap-pivot-wrap", role: "region", "aria-label": p.label, tabIndex: 0 },
      h("table", { className: "ap-pivot ap-report-table" },
        h("thead", null, h("tr", null, cols.map(function (c) { return h("th", { key: c.name, scope: "col", className: numeric(c) ? "is-num" : undefined }, c.label); }))),
        h("tbody", null, (res.rows || []).map(function (row, i) {
          return h("tr", { key: i }, cols.map(function (c, j) { return h("td", { key: c.name, className: numeric(c) ? "is-num" : undefined }, cell(c, j, row[j])); }));
        })),
        hasTotal ? h("tfoot", null, h("tr", null, cols.map(function (c, j) {
          return h("td", { key: c.name, className: numeric(c) ? "is-num" : undefined }, c.total ? reportCellText(c, res.totals[c.name]) : j === 0 ? T("Total") : "");
        }))) : null));
  }

  /** #/laporan/<name> */
  function ReportPage(p) {
    var ctx = p.ctx, info = p.report, isQuery = info.type === "query";
    var vs = useState(function () { return reportParamValues(info, p.given); }), values = vs[0], setValues = vs[1];
    var rs = useState(null), res = rs[0], setRes = rs[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var ran = useRef(null);
    function run(vals) {
      setBusy(true);
      setErr(null);
      ran.current = vals;
      ctx.api.report(info.name, { params: vals }).then(function (r) { setRes(r); }, function (e) { setErr(e); setRes(null); }).then(function () { setBusy(false); });
    }
    useEffect(function () {
      var ready = !isQuery || (info.params || []).every(function (x) { return !x.required || values[x.name]; });
      if (ready) run(values);
    }, [info.name]);
    function submit(e) {
      e.preventDefault();
      if (RA.navigate && global.history && global.history.replaceState) global.history.replaceState(null, "", reportHash(info.name, values));
      run(values);
    }
    var o = { params: ran.current || values };
    var dl = h(DownloadMenu, { toast: ctx.toast, fetch: function (format, sep) { return ctx.api.exportReport(info.name, o, format, sep); }, page: ctx.api.reportPageUrl(info.name, o) });
    var form = isQuery && (info.params || []).length ? h("form", { className: "ap-report-form", onSubmit: submit, "aria-label": T("Parameter laporan") },
      (info.params || []).map(function (prm) {
        return h(ParamField, { key: prm.name, ctx: ctx, param: prm, value: values[prm.name] || "", onChange: function (v) {
          setValues(function (cur) { var n = Object.assign({}, cur); n[prm.name] = v; return n; });
        } });
      }),
      h("div", { className: "ap-report-go" }, h(R.Button, { type: "submit", variant: "primary", loading: busy, disabled: busy }, T("Tampilkan")))) : null;
    var body;
    if (err) body = h(R.Alert, { tone: "bad", title: T("Laporan tidak bisa ditampilkan") }, errText(err));
    else if (busy && !res) body = h(R.Skeleton, { variant: "text", lines: 6 });
    else if (!res) body = isQuery ? h(R.EmptyState, { title: T("Isi parameternya lalu pilih Tampilkan") }) : null;
    else if (res.type === "pivot") {
      var pr = res.pivot, mm = (ctx.meta.models || {})[info.model] || {};
      body = !pr.count ? h(R.EmptyState, { title: T("Belum ada data untuk laporan ini") }) : h(React.Fragment, null,
        h("p", { className: "ap-pivot-note", role: "status" }, T("Dari {n} data.", { n: group(pr.count, false) }) + (pr.truncated ? " " + T("Sebagian baris atau kolom tidak ditampilkan.") : "")),
        h(PivotTable, { mm: mm, result: pr, label: info.label }));
    } else {
      body = !(res.rows || []).length ? h(R.EmptyState, { title: T("Tidak ada baris untuk parameter ini") }) : h(React.Fragment, null,
        h("p", { className: "ap-pivot-note", role: "status" }, group(res.rows.length, false) + " baris" + (res.truncated ? T(", hanya 10.000 yang pertama.") : ".")),
        h(QueryTable, { result: res, label: info.label }));
    }
    // a background run (contract 0154 §8): offered when the request path cut the rows or ran out of time
    var ready = !isQuery || (info.params || []).every(function (x) { return !x.required || o.params[x.name]; });
    var bg = RA.BackgroundRun ? h(RA.BackgroundRun, { ctx: ctx, report: info.name, params: o.params, ready: ready, offer: RA.runOffer ? RA.runOffer(res, err) : "" }) : null;
    return h(React.Fragment, null,
      h(R.PageHeader, { title: info.label, breadcrumbs: [{ label: T("Laporan"), onClick: function () { ctx.navigate("#/laporan"); } }], onBack: function () { ctx.navigate("#/laporan"); }, actions: res ? h(React.Fragment, null, dl, RA.DeliveryButton ? h(RA.DeliveryButton, { source: isQuery ? { kind: "report", name: info.name, params: RA.kiriman.sourceParams(o.params) } : { kind: "report", name: info.name }, defaultName: info.label }) : null) : null }),
      h("div", { className: "rk-shell-content ap-report-page" }, info.description ? h("p", { className: "ap-report-desc" }, info.description) : null, form, bg, body));
  }

  /** #/laporan and #/laporan/<name>. */
  function ReportsPage(p) {
    var ctx = useContext(RA.Ctx), route = p.route || {};
    var ls = useState(null), list = ls[0], setList = ls[1];
    var es = useState(null), err = es[0], setErr = es[1];
    useEffect(function () {
      ctx.api.reports().then(function (r) { setList((r && r.data) || []); }, setErr);
    }, [ctx.me && ctx.me.org]);
    if (err) return h("div", { className: "rk-shell-content" }, h(R.Alert, { tone: "bad", title: T("Laporan tidak bisa dimuat") }, errText(err)));
    if (!list) return h("div", { className: "rk-shell-content" }, h(R.Skeleton, { variant: "text", lines: 4 }));
    if (route.report) {
      var info = list.filter(function (r) { return r.name === route.report; })[0];
      if (!info) return h("div", { className: "rk-shell-content" }, h(R.EmptyState, { title: T("Laporan tidak ditemukan"), actions: h(R.Button, { onClick: function () { ctx.navigate("#/laporan"); } }, T("Ke daftar laporan")) },
        T("Mungkin laporan ini bukan untuk peranmu.")));
      return h(ReportPage, { key: info.name, ctx: ctx, report: info, given: route.params });
    }
    return h(React.Fragment, null, h(R.PageHeader, { title: T("Laporan") }),
      h("div", { className: "rk-shell-content" }, !list.length ? h(R.EmptyState, { title: T("Belum ada laporan untukmu") }, T("Laporan datang dari modul yang terpasang.")) :
        h("ul", { className: "ap-report-list" }, list.map(function (r) {
          return h("li", { key: r.name }, h("a", { href: "#/laporan/" + encodeURIComponent(r.name), className: "ap-report-item" },
            h(R.Icon, { name: r.type === "pivot" ? "table" : "chart" }),
            h("span", null, h("b", null, r.label), r.description ? h("span", { className: "ap-report-item-d" }, r.description) : null)));
        })), RA.ReportRunsList ? h(RA.ReportRunsList, { ctx: ctx }) : null));
  }

  RA.PivotView = PivotView;
  RA.PivotTable = PivotTable;
  RA.QueryTable = QueryTable; // a background run's result page (laporanlatar.js, contract 0154)
  RA.ReportsPage = ReportsPage;
})(window);
