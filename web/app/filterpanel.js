/* Rangka end-user app: the list's filter panel, "Saring" (contract 0147 §1).
 *
 * RangkaApp.FilterPanel({ctx, model, id, fields, sel, q, assignedTo, filterFor, onToggle, onClear}) is an <aside> with a
 * section per field: the derived status of a submittable model, then select fields and links to a model in the
 * viewer's meta (panelFields, at most six). Each section counts the records per value with the list aggregate
 * (GET /api/v1/aggregate/<model>?group=<field>&fn=count, contract 0018), sent with the list's q, assigned_to and
 * filterFor(key): the list's filter without that field's own selection, so the other values keep their counts. Row
 * scope, the read grant's if: and field visibility apply as on the list, and a link reads as its title only when the
 * viewer may read the linked record. A value is a toggle button (aria-pressed); picking one edits the same selection
 * the quick filter chips edit (onToggle(key, value)). The five largest values show, "Tampilkan semua" the rest of the
 * aggregate's 50; the empty group and "Lainnya" are counted and cannot be picked.
 *
 * Pure helpers (unit-tested in test/filterpanel.test.js): panelFields, panelFilters, withoutKey, topValues, facetLabel,
 * PANEL_FIELDS, PANEL_TOP.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};
  var PANEL_FIELDS = 6, PANEL_TOP = 5, DEBOUNCE_MS = 300;
  var STATUS_WORDS = { draft: T("Draf"), submitted: T("Diajukan"), paid: T("Lunas"), partly: T("Dibayar sebagian"), overdue: T("Jatuh tempo"), cancelled: T("Dibatalkan") };

  function L(v) { return RA.L ? RA.L(v) : (v && (v.id || v.en)) || (typeof v === "string" ? v : ""); }

  /* ================================================================ pure helpers */

  /** The panel's fields for this viewer (contract 0147 §1): the derived status of a submittable model (key __status, as
   *  the status quick filter), then select fields with options and link fields to a model in their meta, in field
   *  order, at most six. Hidden fields, multiselect and multilink are left out. [{key, field, type, label, to}]. */
  function panelFields(meta, model) {
    var mm = ((meta && meta.models) || {})[model] || {}, models = (meta && meta.models) || {}, out = [];
    if (mm.is_submittable) out.push({ key: "__status", field: "status", type: "status", label: T("Status") });
    (mm.fields || []).forEach(function (f) {
      if (out.length >= PANEL_FIELDS || f.hidden) return;
      if (f.type === "select" && (f.options || []).length) out.push({ key: f.name, field: f.name, type: "select", label: L(f.label) || f.name });
      else if (f.type === "link" && f.to && models[f.to]) out.push({ key: f.name, field: f.name, type: "link", label: L(f.label) || f.name, to: f.to });
    });
    return out.slice(0, PANEL_FIELDS);
  }

  /** The list's filter descriptors with the panel's: the quick filters as they are, then a {key, field} for each panel
   *  field that is not one of them, so buildFilter and saved views (viewState, viewBody) see the panel's selections. */
  function panelFilters(quick, fields) {
    var have = {}, out = (quick || []).slice();
    out.forEach(function (f) { have[f.key] = true; });
    (fields || []).forEach(function (f) { if (!have[f.key]) { have[f.key] = true; out.push({ key: f.key, field: f.field, label: f.label, options: [], panel: true }); } });
    return out;
  }

  /** sel without key: the selection a field's counts are computed under (decision 2). */
  function withoutKey(sel, key) {
    var out = {};
    Object.keys(sel || {}).forEach(function (k) { if (k !== key) out[k] = sel[k]; });
    return out;
  }

  /** An aggregate answer as the panel shows it: {values: [{key, label, count}] (the largest first, all when expanded,
   *  else PANEL_TOP), hidden: how many more "Tampilkan semua" opens, empty: the count of the empty group (0 when none),
   *  other: the count of "Lainnya" (null when the aggregate did not overflow)}. Selected values always show. */
  function topValues(agg, expanded, selected) {
    var groups = ((agg && agg.groups) || []).filter(function (g) { return g.key != null && g.key !== ""; });
    var emptyG = ((agg && agg.groups) || []).filter(function (g) { return g.key == null || g.key === ""; })[0];
    var sel = (selected || []).map(String);
    var shown = expanded ? groups : groups.filter(function (g, i) { return i < PANEL_TOP || sel.indexOf(String(g.key)) >= 0; });
    return { values: shown.map(function (g) { return { key: String(g.key), label: g.label, count: g.count || 0 }; }),
      hidden: groups.length - shown.length, empty: emptyG ? emptyG.count || 0 : 0, other: agg && agg.other ? agg.other.count || 0 : null };
  }

  /** The words for a value: a select option's label, the status words, a link's title from the aggregate (its code
   *  when the viewer may not read the record). */
  function facetLabel(mm, pf, v) {
    if (pf.type === "status") return STATUS_WORDS[v.key] || v.key;
    if (pf.type === "select") {
      var fd = (mm.fields || []).filter(function (f) { return f.name === pf.field; })[0];
      var o = fd && (fd.options || []).filter(function (x) { return String(x.value) === v.key; })[0];
      return o ? L(o.label) || String(o.value) : v.key;
    }
    return v.label || v.key;
  }

  RA.PANEL_FIELDS = PANEL_FIELDS;
  RA.PANEL_TOP = PANEL_TOP;
  RA.panelFields = panelFields;
  RA.panelFilters = panelFilters;
  RA.withoutKey = withoutKey;
  RA.topValues = topValues;
  RA.facetLabel = facetLabel;

  /* ================================================================ browser only from here */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useRef = React.useRef;

  function fmt(n) { return Number(n || 0).toLocaleString("id-ID"); }

  function FilterPanel(p) {
    var ctx = p.ctx, m = p.model, mm = ctx.meta.models[m] || {};
    var as = useState({}), aggs = as[0], setAggs = as[1]; // key → {data} | {error} | {loading}
    var xs = useState({}), open = xs[0], setOpen = xs[1]; // key → true: "Tampilkan semua"
    var rs = useState(0), retry = rs[0], setRetry = rs[1];
    var seq = useRef(0);
    var reqs = p.fields.map(function (f) { return [f.key, f.field, p.filterFor(f.key)]; });
    var reqKey = JSON.stringify([m, p.q || "", p.assignedTo || "", reqs, retry]);

    useEffect(function () {
      var mine = ++seq.current;
      setAggs(function (cur) { var n = {}; reqs.forEach(function (r) { n[r[0]] = Object.assign({}, cur[r[0]], { loading: true }); }); return n; });
      var t = setTimeout(function () {
        reqs.forEach(function (r) {
          ctx.api.aggregate(m, { q: p.q || undefined, filter: r[2] || undefined, group: r[1], assignedTo: p.assignedTo, fns: ["count"] }).then(function (a) {
            if (mine !== seq.current) return;
            setAggs(function (cur) { var n = Object.assign({}, cur); n[r[0]] = a ? { data: a } : { error: true }; return n; });
          }, function (e) {
            if (mine !== seq.current) return;
            setAggs(function (cur) { var n = Object.assign({}, cur); n[r[0]] = { error: e || true }; return n; });
          });
        });
      }, DEBOUNCE_MS);
      return function () { clearTimeout(t); };
    }, [reqKey]);

    function section(pf) {
      var st = aggs[pf.key] || { loading: true }, sel = ((p.sel || {})[pf.key] || []).map(String);
      var head = h("div", { className: "ap-fp-head" }, h("h3", { id: p.id + "-" + pf.key }, pf.label),
        sel.length ? h("button", { type: "button", className: "ap-fp-clear", "aria-label": T("Hapus pilihan {field}", { field: pf.label }), onClick: function () { p.onClear(pf.key); } }, T("Hapus")) : null);
      var body;
      if (st.error) {
        body = h("p", { className: "ap-fp-err" }, T("Gagal memuat jumlah"), " ",
          h("button", { type: "button", className: "ap-fp-more", onClick: function () { setRetry(retry + 1); } }, T("Coba lagi")));
      } else if (!st.data) {
        body = h("div", { className: "ap-fp-loading", "aria-hidden": "true" }, [0, 1, 2].map(function (i) { return h(R.Skeleton, { key: i, variant: "text" }); }));
      } else {
        var tv = topValues(st.data, !!open[pf.key], sel);
        body = h(React.Fragment, null,
          h("ul", { className: "ap-fp-list", "aria-labelledby": p.id + "-" + pf.key, "aria-busy": st.loading ? "true" : undefined },
            tv.values.map(function (v) {
              var on = sel.indexOf(v.key) >= 0, words = facetLabel(mm, pf, v);
              return h("li", { key: v.key }, h("button", { type: "button", className: "ap-fp-val" + (on ? " on" : ""), "aria-pressed": on ? "true" : "false",
                onClick: function () { p.onToggle(pf.key, v.key); } },
                h("span", { className: "ap-fp-l" }, words), h("span", { className: "ap-fp-n" }, fmt(v.count))));
            }),
            tv.empty ? h("li", { key: "__empty", className: "ap-fp-fixed" }, h("span", { className: "ap-fp-l" }, T("Kosong")), h("span", { className: "ap-fp-n" }, fmt(tv.empty))) : null,
            open[pf.key] && tv.other != null ? h("li", { key: "__other", className: "ap-fp-fixed" }, h("span", { className: "ap-fp-l" }, T("Lainnya")), h("span", { className: "ap-fp-n" }, fmt(tv.other))) : null,
            !tv.values.length && !tv.empty ? h("li", { key: "__none", className: "ap-fp-fixed" }, h("span", { className: "ap-fp-l" }, T("Tidak ada data"))) : null),
          tv.hidden > 0 || open[pf.key] ? h("button", { type: "button", className: "ap-fp-more", "aria-expanded": open[pf.key] ? "true" : "false",
            onClick: function () { var n = Object.assign({}, open); n[pf.key] = !open[pf.key]; setOpen(n); } },
          open[pf.key] ? T("Tampilkan lebih sedikit") : T("Tampilkan semua ({n})", { n: tv.hidden + tv.values.length })) : null);
      }
      return h("section", { key: pf.key, className: "ap-fp-sec" }, head, body);
    }

    return h("aside", { id: p.id, className: "ap-fp", "aria-label": T("Saring {model}", { model: L(mm.label) || m }) },
      p.fields.length ? p.fields.map(section) : h("p", { className: "ap-muted" }, T("Tidak ada kolom pilihan untuk disaring.")));
  }

  RA.FilterPanel = FilterPanel;
})(window);
