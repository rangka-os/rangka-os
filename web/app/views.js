/* Rangka end-user app: saved views in lists (contract 0102).
 *
 * RangkaApp.ViewPicker({ctx, model, list, picked, dirty, readOnly, current, onPick, onSaved, onRefresh, onDeleted}) is the "Tampilan"
 * menu of a list's toolbar: the person's own views ("Tampilan saya"), the team's ("Tampilan tim"), "Semua data" (no
 * view), and the actions "Simpan tampilan…", "Simpan perubahan", "Ganti nama…", "Hapus tampilan" and, for a view
 * manager (owner, head office), sharing with roles and "Jadikan bawaan untuk peran…". A view the person cannot use
 * (it filters on a field they cannot see, or on a field that is gone) is listed disabled with its reason.
 *
 * A view is applied in the browser: its view type, columns, sort, group (a Gantt view's lane, contract 0118) and board
 * become the list's settings, its `in` rows on quick-filter fields become the quick filters, and its other rows and its
 * CEL filter are sent as the list's filter. The kernel evaluates that filter as the viewer (row scope, hidden fields), as
 * for any typed filter.
 *
 * The list's localStorage entry (rk.list.<org>.<model>) stays as "terakhir dipakai" and keeps the id of the picked view
 * (`saved`; "" = the person chose "Semua data"): a list opens with that view when it is still listed and usable, else
 * the role default the kernel names, else the stored settings.
 *
 * Pure helpers (test/views.test.js): rowsCEL, viewState, viewBody, sameView, initialView, pickerSections, shareRoles, withRouteFilter,
 * viewReason.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};

  /* ================================================================ pure helpers */

  function celQuote(v) {
    // the kernel's one quoting rule (engine/views.go celQuote): \\ and ' escaped, \n \r \t, every other control
    // character and U+2028/2029 as \uXXXX, so a value never ends the literal or the line
    return "'" + String(v == null ? "" : v).replace(/[\\'\u0000-\u001f\u007f-\u009f\u2028\u2029]/g, function (c) {
      if (c === "\\") return "\\\\";
      if (c === "'") return "\\'";
      if (c === "\n") return "\\n";
      if (c === "\r") return "\\r";
      if (c === "\t") return "\\t";
      return "\\u" + ("000" + c.charCodeAt(0).toString(16)).slice(-4);
    }) + "'";
  }
  function lit(v) { return typeof v === "string" ? celQuote(v) : typeof v === "boolean" || typeof v === "number" ? String(v) : "''"; }
  function andFilter(a, b) { return a && b ? "(" + a + ") && (" + b + ")" : a || b || ""; }
  var OPS = { eq: "==", ne: "!=", gt: ">", gte: ">=", lt: "<", lte: "<=" };

  /** Filter rows → one CEL string, as the kernel compiles them (engine/views.go rowsCEL). */
  function rowsCEL(rows) {
    return (rows || []).map(function (r) {
      if (r.op === "in" || r.op === "not_in") {
        var c = r.field + " in [" + (r.value || []).map(lit).join(", ") + "]";
        return r.op === "not_in" ? "!(" + c + ")" : c;
      }
      if (r.op === "has_any") return r.field + ".has_any([" + (r.value || []).map(lit).join(", ") + "])"; // a multilink (contract 0115)
      if (r.op === "contains") return r.field + ".contains(" + lit(r.value) + ")";
      return r.field + " " + (OPS[r.op] || "==") + " " + lit(r.value);
    }).join(" && ");
  }

  function quickKeyOf(filters, field, op) {
    var f = (filters || []).filter(function (x) { return (x.field || x.key) === field && !!x.multi === (op === "has_any"); })[0];
    return f ? f.key : null;
  }

  /** A saved view (as GET /views answers it) → what the list screen holds: prefs {view, sort, columns, group, board,
   *  and lane on a Gantt view}, the quick-filter selection fval, the rows that are not quick filters (extraRows) and the
   *  CEL sent besides the quick filters (extra). Empty columns, sort, group or board keep the list's own (base, from loadListPrefs). */
  function viewState(v, filters, base) {
    base = base || {};
    var fval = {}, extraRows = [];
    (v.filter_rows || []).forEach(function (r) {
      var k = (r.op === "in" || r.op === "has_any") && Array.isArray(r.value) ? quickKeyOf(filters, r.field, r.op) : null;
      if (k && !fval[k]) fval[k] = r.value.slice();
      else extraRows.push(r);
    });
    return {
      prefs: Object.assign({ view: v.view_type || "list", sort: v.sort || base.sort || null, columns: v.columns && v.columns.length ? v.columns.slice() : (base.columns || []),
        group: v.view_type === "gantt" ? null : v.group_by || null, board: v.board || null, pivot: v.view_type === "pivot" && v.pivot ? v.pivot : null },
        // a Gantt view keeps its lane in group_by; empty means the model's views.gantt.group_by (contract 0118 §7)
        v.view_type === "gantt" ? { lane: v.group_by || null } : {}),
      fval: fval, extraRows: extraRows, filter: v.filter || "", extra: andFilter(rowsCEL(extraRows), v.filter || "")
    };
  }

  /** What is on screen → the body of POST/PATCH /views: the quick filters as `in` rows (`has_any` for a multilink) in the
   *  order of `filters`, then
   *  the rows and filter the picked view had that are not quick filters (base: a viewState). */
  function viewBody(prefs, fval, filters, base) {
    var rows = [];
    (filters || []).forEach(function (f) {
      var v = (fval || {})[f.key] || [];
      if (v.length) rows.push({ field: f.field || f.key, op: f.multi ? "has_any" : "in", value: v.slice() });
    });
    var group = prefs.view === "group" ? prefs.group || "" : prefs.view === "gantt" ? prefs.lane || "" : "";
    var body = { view_type: prefs.view || "list", sort: prefs.sort || "", columns: (prefs.columns || []).slice(), group_by: group,
      board: prefs.view === "kanban" ? prefs.board || "" : "", filter_rows: rows.concat(base ? base.extraRows || [] : []), filter: base ? base.filter || "" : "" };
    if (prefs.view === "pivot") body.pivot = pivotOf(prefs.pivot); // contract 0120 §4
    return body;
  }

  /** The base a view is saved from on a list opened with a route filter (a dashboard drill, Terkait: contracts 0122 §3,
   *  0106 §9): "Simpan tampilan…" keeps the records on screen, so the route's filter joins the base's CEL filter. */
  function withRouteFilter(base, routeFilter) {
    if (!routeFilter) return base;
    return Object.assign({}, base || {}, { filter: andFilter((base && base.filter) || "", routeFilter) });
  }

  /** The pivot a view keeps (contract 0120 §4): rows, cols and values as lists. */
  function pivotOf(p) {
    p = p || {};
    return { rows: (p.rows || []).slice(), cols: (p.cols || []).slice(), values: (p.values && p.values.length ? p.values : ["count"]).slice() };
  }

  function norm(b) {
    var rows = (b.filter_rows || []).map(function (r) { return JSON.stringify([r.field, r.op, Array.isArray(r.value) ? r.value.slice().sort() : r.value]); }).sort();
    var pv = b.view_type === "pivot" && b.pivot ? [b.pivot.rows || [], b.pivot.cols || [], b.pivot.values || []] : null;
    return JSON.stringify([b.view_type, b.sort || "", b.columns || [], b.group_by || "", b.board || "", rows, b.filter || "", pv]);
  }
  /** True when two view bodies show the same list (row order and value order ignored). */
  function sameView(a, b) { return !!a && !!b && norm(a) === norm(b); }

  /** The view a list opens with: the stored pick when it is still listed and usable ("" = the person chose "Semua
   *  data"), else the default the kernel names for the person's roles, else none. */
  function initialView(list, stored) {
    if (!list) return null;
    var data = list.data || [];
    if (stored === "") return null;
    var mine = stored && data.filter(function (v) { return v.id === stored && v.usable; })[0];
    if (mine) return mine.id;
    var d = list.default && data.filter(function (v) { return v.id === list.default && v.usable; })[0];
    return d ? d.id : null;
  }

  /** Why a view cannot be used, in the person's words ("" when it can). */
  function viewReason(v) {
    if (!v || v.usable) return "";
    var p = (v.problems || []).filter(function (x) { return x.code !== "field_missing" || !v.usable; })[0];
    return p ? p.message : T("Tampilan ini tidak bisa dipakai.");
  }

  /** The picker's two sections: [{heading, views}] for "Tampilan saya" and "Tampilan tim", empty ones left out. */
  function pickerSections(list) {
    var data = (list && list.data) || [];
    var mine = data.filter(function (v) { return v.mine && !(v.shared_with || []).length; });
    var team = data.filter(function (v) { return (v.shared_with || []).length; });
    var out = [];
    if (mine.length) out.push({ heading: T("Tampilan saya"), views: mine });
    if (team.length) out.push({ heading: T("Tampilan tim"), views: team });
    return out;
  }

  /** Roles a view can be shared with or be the default of: meta.roles but owner, by label. */
  function shareRoles(meta) {
    var roles = (meta && meta.roles) || {};
    return Object.keys(roles).filter(function (r) { return r !== "owner"; }).map(function (r) {
      var l = roles[r] && roles[r].label;
      return { value: r, label: (l && (l.id || l.en)) || (typeof l === "string" ? l : "") || r };
    }).sort(function (a, b) { return a.label.toLowerCase() < b.label.toLowerCase() ? -1 : a.label.toLowerCase() > b.label.toLowerCase() ? 1 : 0; });
  }

  RA.rowsCEL = rowsCEL;
  RA.viewState = viewState;
  RA.viewBody = viewBody;
  RA.sameView = sameView;
  RA.initialView = initialView;
  RA.viewReason = viewReason;
  RA.pickerSections = pickerSections;
  RA.shareRoles = shareRoles;
  RA.andViewFilter = andFilter;
  RA.withRouteFilter = withRouteFilter;

  /* ================================================================ browser only from here */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState;

  function errorMessage(e) {
    var first = e && e.body && Array.isArray(e.body.errors) && e.body.errors[0];
    return (first && first.message) || (e && e.message) || T("Permintaan gagal");
  }

  /** Sharing: "Semua anggota" or some roles. value: shared_with. */
  function ShareField(p) {
    var all = p.value.indexOf("*") >= 0;
    function toggle(r) { p.onChange(p.value.indexOf(r) >= 0 ? p.value.filter(function (x) { return x !== r; }) : p.value.filter(function (x) { return x !== "*"; }).concat([r])); }
    return h("fieldset", { className: "ap-view-share" }, h("legend", null, T("Bagikan ke")),
      h(R.Checkbox, { id: "ap-view-share-all", label: T("Semua anggota"), checked: all, disabled: p.disabled, onChange: function () { p.onChange(all ? [] : ["*"]); } }),
      p.roles.map(function (r) {
        return h(R.Checkbox, { key: r.value, id: "ap-view-share-" + r.value, label: r.label, checked: all || p.value.indexOf(r.value) >= 0, disabled: p.disabled || all,
          onChange: function () { toggle(r.value); } });
      }),
      h("p", { className: "ap-view-hint" }, p.value.length ? T("Setiap orang tetap hanya melihat data yang boleh dia lihat.") : T("Tidak dibagikan: hanya kamu yang melihatnya.")));
  }

  /** "Simpan tampilan" and "Ganti nama": a name, and for a view manager the roles it is shared with. */
  function NameDialog(p) {
    var ns = useState(p.name || ""), name = ns[0], setName = ns[1];
    var ss = useState(p.shared || []), shared = ss[0], setShared = ss[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var es = useState(""), err = es[0], setErr = es[1];
    function go(e) {
      if (e && e.preventDefault) e.preventDefault();
      if (busy) return;
      if (!name.trim()) { setErr(T("Beri nama tampilan ini.")); return; }
      setBusy(true);
      setErr("");
      p.onSave(name.trim(), shared).then(function () { setBusy(false); }, function (x) { setBusy(false); setErr(errorMessage(x)); });
    }
    return h(R.Dialog, { title: p.title, className: "ap-view-dialog", onClose: function () { if (!busy) p.onClose(); }, footer: [
      h(R.Button, { key: "c", variant: "quiet", disabled: busy, onClick: p.onClose }, T("Batal")),
      h(R.Button, { key: "o", variant: "primary", loading: busy, disabled: busy, onClick: go }, p.confirmLabel)] },
      h("form", { className: "ap-view-form", onSubmit: go, noValidate: true },
        err ? h(R.Alert, { tone: "bad", title: err }) : null,
        h(R.Field, { id: "ap-view-name", label: T("Nama tampilan"), value: name, maxLength: 80, autoComplete: "off", autoFocus: true, required: true,
          placeholder: "mis. Piutang > 30 hari", onChange: function (e) { setName(e.target.value); } }),
        p.canShare ? h(ShareField, { roles: p.roles, value: shared, disabled: busy, onChange: setShared }) : null));
  }

  /** "Jadikan bawaan untuk peran": one checkbox per role the view is shared with. */
  function DefaultDialog(p) {
    var v = p.view, roles = p.roles.filter(function (r) { return (v.shared_with || []).indexOf("*") >= 0 || (v.shared_with || []).indexOf(r.value) >= 0; });
    var ds = useState((v.default_for || []).slice()), on = ds[0], setOn = ds[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var es = useState(""), err = es[0], setErr = es[1];
    function go() {
      if (busy) return;
      setBusy(true);
      setErr("");
      var was = v.default_for || [], calls = [];
      roles.forEach(function (r) {
        var now = on.indexOf(r.value) >= 0, before = was.indexOf(r.value) >= 0;
        if (now && !before) calls.push(p.ctx.api.setViewDefault(p.model, r.value, v.id));
        if (!now && before) calls.push(p.ctx.api.clearViewDefault(p.model, r.value));
      });
      Promise.all(calls).then(function () { setBusy(false); p.onDone(); }, function (x) { setBusy(false); setErr(errorMessage(x)); });
    }
    return h(R.Dialog, { title: T("Jadikan bawaan untuk peran"), className: "ap-view-dialog", onClose: function () { if (!busy) p.onClose(); }, footer: [
      h(R.Button, { key: "c", variant: "quiet", disabled: busy, onClick: p.onClose }, T("Batal")),
      h(R.Button, { key: "o", variant: "primary", loading: busy, disabled: busy || !roles.length, onClick: go }, T("Simpan"))] },
      err ? h(R.Alert, { tone: "bad", title: err }) : null,
      roles.length ? h("fieldset", { className: "ap-view-share" }, h("legend", null, "“" + v.name + "” terbuka lebih dulu untuk"),
        roles.map(function (r) {
          return h(R.Checkbox, { key: r.value, id: "ap-view-def-" + r.value, label: r.label, checked: on.indexOf(r.value) >= 0, disabled: busy,
            onChange: function () { setOn(on.indexOf(r.value) >= 0 ? on.filter(function (x) { return x !== r.value; }) : on.concat([r.value])); } });
        })) : h("p", null, T("Bagikan tampilan ini ke sebuah peran dulu.")));
  }

  function ViewPicker(p) {
    var ctx = p.ctx, list = p.list, picked = p.picked, ro = !!p.readOnly;
    var ds = useState(null), dlg = ds[0], setDlg = ds[1];
    var roles = shareRoles(ctx.meta), canShare = !!(list && list.can_share);
    var label = picked ? picked.name + (p.dirty ? " (diubah)" : "") : T("Semua data");

    function items() {
      var out = [];
      pickerSections(list).forEach(function (s) {
        out.push({ heading: s.heading });
        s.views.forEach(function (v) {
          var why = viewReason(v);
          out.push({ label: v.name + (why ? " — tidak bisa dipakai" : (v.default_for || []).length && canShare ? " · bawaan" : ""), checked: !!picked && picked.id === v.id,
            disabled: !!why, onSelect: function () { p.onPick(v); } });
        });
      });
      if (out.length) out.push("-");
      out.push({ label: T("Semua data"), checked: !picked, onSelect: function () { p.onPick(null); } });
      if (ro || !list) return out;
      out.push("-", { label: T("Simpan tampilan…"), icon: "add", onSelect: function () { setDlg({ kind: "new" }); } });
      // Jadwalkan kiriman (contract 0121 §9): the picked view, sent as each recipient sees it
      if (picked && !viewReason(picked) && RA.DeliveryDialog && ctx.features && ctx.features.schedules) out.push({ label: T("Jadwalkan kiriman…"), icon: "send", onSelect: function () { setDlg({ kind: "schedule" }); } });
      if (picked && picked.can_edit) {
        out.push({ label: T("Simpan perubahan"), icon: "check", disabled: !p.dirty, onSelect: function () { saveChanges(); } },
          { label: canShare ? T("Ganti nama dan bagikan…") : T("Ganti nama…"), icon: "edit", onSelect: function () { setDlg({ kind: "rename" }); } });
        if (canShare && (picked.shared_with || []).length) out.push({ label: T("Jadikan bawaan untuk peran…"), icon: "team", onSelect: function () { setDlg({ kind: "default" }); } });
        out.push({ label: T("Hapus tampilan"), icon: "delete", danger: true, onSelect: function () { setDlg({ kind: "delete" }); } });
      }
      return out;
    }
    function warn(v) { (v && v.warnings || []).forEach(function (w) { ctx.toast("warn", w.message); }); }
    function saveChanges() {
      ctx.api.updateView(p.model, picked.id, p.current()).then(function (v) { warn(v); ctx.toast("ok", "Tampilan “" + v.name + "” disimpan"); p.onSaved(v); },
        function (e) { ctx.toast("bad", T("Tampilan tidak bisa disimpan"), errorMessage(e)); });
    }

    var dialog = null;
    if (dlg && dlg.kind === "new") {
      dialog = h(NameDialog, { title: T("Simpan tampilan"), confirmLabel: T("Simpan"), roles: roles, canShare: canShare, shared: [], onClose: function () { setDlg(null); },
        onSave: function (name, shared) {
          return ctx.api.createView(p.model, Object.assign({ name: name, shared_with: shared }, p.current())).then(function (v) {
            warn(v); setDlg(null); ctx.toast("ok", "Tampilan “" + v.name + "” disimpan"); p.onSaved(v);
          });
        } });
    } else if (dlg && dlg.kind === "rename" && picked) {
      dialog = h(NameDialog, { title: T("Ganti nama tampilan"), confirmLabel: T("Simpan"), name: picked.name, roles: roles, canShare: canShare, shared: (picked.shared_with || []).slice(),
        onClose: function () { setDlg(null); },
        onSave: function (name, shared) {
          var body = { name: name };
          if (canShare) body.shared_with = shared;
          return ctx.api.updateView(p.model, picked.id, body).then(function (v) { warn(v); setDlg(null); p.onRefresh(); });
        } });
    } else if (dlg && dlg.kind === "default" && picked) {
      dialog = h(DefaultDialog, { ctx: ctx, model: p.model, view: picked, roles: roles, onClose: function () { setDlg(null); },
        onDone: function () { setDlg(null); ctx.toast("ok", T("Tampilan bawaan disimpan")); p.onRefresh(); } });
    } else if (dlg && dlg.kind === "schedule" && picked) {
      dialog = h(RA.DeliveryDialog, { source: { kind: "view", model: p.model, view: picked.id }, defaultName: picked.name, onClose: function () { setDlg(null); } });
    } else if (dlg && dlg.kind === "delete" && picked) {
      dialog = h(R.Dialog, { variant: "danger", icon: "warning", title: "Hapus tampilan “" + picked.name + "”?", confirmLabel: T("Ya, hapus"), cancelLabel: T("Kembali"),
        onClose: function () { setDlg(null); },
        onConfirm: function () {
          ctx.api.deleteView(p.model, picked.id).then(function () { setDlg(null); ctx.toast("ok", T("Tampilan dihapus")); p.onDeleted(picked); },
            function (e) { setDlg(null); ctx.toast("bad", T("Tampilan tidak bisa dihapus"), errorMessage(e)); });
        } }, (picked.shared_with || []).length ? T("Tampilan ini juga hilang untuk tim yang memakainya.") : T("Datanya tidak ikut terhapus."));
    }
    var Menu = RA.ToolMenu;
    return h(React.Fragment, null,
      h("span", { className: "ap-view-picker" }, h(Menu, { icon: "star", label: "Tampilan: " + label, title: picked ? viewReason(picked) || undefined : undefined, items: items })),
      dialog);
  }

  RA.ViewPicker = ViewPicker;
})(window);
