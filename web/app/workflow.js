/* Rangka end-user app: workflow helpers for the form (contract 0107 §7). Pure; no DOM.
 *
 * meta.models[m].workflow is {field, initial, states: [{name, label, docstatus, editable_by?, editable?}], transitions}
 * with the CEL stripped. The server stays the authority on every refusal; lockedFields only mirrors its narrowing so the
 * form does not offer what a save would refuse.
 *
 * RangkaApp.stateOf, stateLabel, lockText, lockedFields, transitionButtons, transitionDialog, transitionRequest,
 * transitionFailure (unit-tested in test/workflow.test.js).
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};

  function text(v) { return v && typeof v === "object" ? v.id || v.en || "" : v == null ? "" : String(v); }
  function lower(s) { return String(s || "").toLowerCase(); }
  function wfOf(m) { return m && m.workflow && m.workflow.field ? m.workflow : null; }

  /** The workflow state the record is in (an empty value counts as the initial state); null without a workflow or when
   *  the value is no state of it. */
  function stateOf(m, rec) {
    var w = wfOf(m);
    if (!w) return null;
    var v = rec && rec[w.field] ? rec[w.field] : w.initial;
    return (w.states || []).filter(function (s) { return s.name === v; })[0] || null;
  }

  /** The label of a state by name, the name itself when the workflow does not know it. */
  function stateLabel(m, name) {
    var w = wfOf(m), s = w && (w.states || []).filter(function (x) { return x.name === name; })[0];
    return s ? text(s.label) || s.name : name;
  }

  /** "Terkunci di tahap Diperiksa" for the record's state. */
  function lockText(m, rec) {
    var s = stateOf(m, rec);
    return "Terkunci di tahap " + (s ? text(s.label) || s.name : rec && wfOf(m) ? rec[wfOf(m).field] || "" : "");
  }

  /** Whether one of `roles` (or the creator, for "creator") is named by editable_by. who: the caller's id or email (or
   *  several); creator is compared with created_by without case, as the server does. */
  function holdsStateRole(by, rec, roles, who) {
    var ids = [].concat(who || []).filter(Boolean).map(lower), made = lower(rec && rec.created_by);
    return by.some(function (r) {
      if (r === "creator") return !!made && ids.indexOf(made) >= 0;
      return (roles || []).indexOf(r) >= 0;
    });
  }

  /** The fields the record's state locks for this caller, as a Set: every field when editable_by does not name the
   *  caller or the value is no state of the workflow; every field outside `editable` when the state lists them or is
   *  submitted (docstatus 1). The workflow field is always in the set (it moves only through a transition). Empty
   *  without a workflow. A hint: the server decides. */
  function lockedFields(m, rec, roles, who) {
    var w = wfOf(m), out = new Set();
    if (!w) return out;
    var names = (m.fields || []).map(function (f) { return f.name; });
    out.add(w.field);
    var st = stateOf(m, rec);
    function all() { names.forEach(function (n) { out.add(n); }); }
    if (!st) { all(); return out; }
    if (st.editable_by != null && !holdsStateRole(st.editable_by, rec, roles, who)) { all(); return out; }
    if (st.editable != null || Number(st.docstatus) === 1) {
      var open = st.editable || [];
      names.forEach(function (n) { if (open.indexOf(n) < 0) out.add(n); });
    }
    return out;
  }

  /** The buttons for the transitions the server listed: the one marked primary, else the first, and the rest. */
  function transitionButtons(ts) {
    ts = ts || [];
    var p = ts.filter(function (t) { return t.primary; })[0] || ts[0] || null;
    return { primary: p, more: ts.filter(function (t) { return t !== p; }) };
  }

  /** What a transition asks before it runs: its fields (empty: no dialog) and the ones that must be filled. */
  function transitionDialog(t) {
    var fields = ((t && t.fields) || []).slice();
    return { fields: fields, require: ((t && t.require) || []).filter(function (n) { return fields.indexOf(n) >= 0; }) };
  }

  function blank(v) { return v == null || (typeof v === "string" && !v.trim()) || (Array.isArray(v) && !v.length); }

  /** The request body for a transition from the dialog's values: {body: {transition, values}} with only the
   *  transition's fields, or {errors: {field: message}} when a required one is blank. */
  function transitionRequest(t, values) {
    var d = transitionDialog(t), vals = {}, errors = {}, bad = false;
    values = values || {};
    d.fields.forEach(function (n) {
      if (n in values) vals[n] = values[n];
      if (d.require.indexOf(n) >= 0 && blank(values[n])) { errors[n] = T("Wajib diisi"); bad = true; }
    });
    return bad ? { errors: errors } : { body: { transition: t.name, values: vals } };
  }

  var MOVED = T("Tahapnya sudah berubah, data dimuat ulang.");

  /** What the form does with a failed transition: "reload" (409 state_changed, or 404: the record moved on or is gone,
   *  leave: true on a 404 when the reload finds nothing), "show" (the server's own message), "none" (401: the shell
   *  asks to sign in). */
  function transitionFailure(e) {
    e = e || {};
    if (e.status === 401) return { kind: "none", message: "", leave: false };
    if (e.status === 404) return { kind: "reload", message: MOVED, leave: true };
    if (e.status === 409 && e.code === "state_changed") return { kind: "reload", message: MOVED, leave: false };
    return { kind: "show", message: e.message || T("Perpindahan tahap gagal"), leave: false };
  }

  RA.stateOf = stateOf;
  RA.stateLabel = stateLabel;
  RA.lockText = lockText;
  RA.lockedFields = lockedFields;
  RA.transitionButtons = transitionButtons;
  RA.transitionDialog = transitionDialog;
  RA.transitionRequest = transitionRequest;
  RA.transitionFailure = transitionFailure;
})(window);
