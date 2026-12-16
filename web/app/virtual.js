/* Rangka end-user app: virtual models (contract 0157 §7).
 *
 * A virtual model has no table: its records are read from a connector or computed from other data each time, and it
 * is read-only for everyone. GET /meta serves models[m].virtual = {source, connector?, connector_label?} and can with
 * every write false. The list and the form open as for any model; they show a note under the title and offer nothing
 * that writes or keeps a row about a record (comments, timeline, attachments, tasks, follow, tags, share, print).
 *
 * Pure helpers (unit-tested in test/virtual.test.js): virtualSource, virtualNote, virtualFeatures.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};

  /** The source of a virtual model as meta serves it: {source: "connector"|"query", label}; null for a stored model. */
  function virtualSource(mm) {
    var v = mm && mm.virtual;
    if (!v || typeof v !== "object" || (v.source !== "connector" && v.source !== "query")) return null;
    return { source: v.source, label: v.source === "connector" ? String(v.connector_label || v.connector || "") : "" };
  }

  /** The note under a virtual model's title: where its records come from, and that it is read-only; "" otherwise. */
  function virtualNote(mm) {
    var s = virtualSource(mm);
    if (!s) return "";
    var from = s.source === "connector" && s.label ? T("Dibaca langsung dari {sumber}", { sumber: s.label })
      : s.source === "connector" ? T("Dibaca langsung dari penghubung") : T("Dihitung dari data lain");
    return from + " · " + T("Hanya baca");
  }

  /** The record panel's features for a virtual record: everything kept per record off (the kernel answers
   *  virtual_unsupported for them). A stored model's features come back unchanged. */
  function virtualFeatures(mm, feats) {
    feats = Object.assign({}, feats || {});
    if (!virtualSource(mm)) return feats;
    ["attachments", "comments", "tasks", "repeats", "reminders", "follow", "approvals", "links"].forEach(function (k) { feats[k] = false; });
    return feats;
  }

  RA.virtualSource = virtualSource;
  RA.virtualNote = virtualNote;
  RA.virtualFeatures = virtualFeatures;
})(window);
