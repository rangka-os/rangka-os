/* Rangka end-user app: the form view and the document lifecycle on the kernel API (field editors live in fields.js).
 *
 * RangkaApp.FormView({route: {model, name, isNew}}) — #/r/<model>/new starts from eng.blank + defaults; #/r/<model>/<name>
 * loads GET /api/v1/r/<model>/<name>. Every edit runs eng.compute for the preview only; the browser's rule check shows as
 * a hint under the field the user touched and never blocks a save. Every server answer replaces the local record.
 * Checks on a field (contract 0111 §5, §6): pattern, lengths and bounds show their message under a touched field
 * (RangkaApp.fieldIssues); a true required_if adds the required mark and, once touched or after a save was tried,
 * "<label> wajib diisi"; read_only_if is evaluated on the record as the kernel last answered it (nothing for a new
 * record) and shows the field read only with "Tidak bisa diubah saat ini". All hints: the kernel decides.
 *
 * Page (Frappe document page): the header has the breadcrumb (app / model), the document number as title (a draft or
 * a non-submittable record: its title), the status pill and the actions; the form layout's tabs (a section's `tab`
 * holds for the sections after it) sit under it; a saved record of a tracked model adds Riwayat last (history.js, contract
 * 0101 §9), with "Rincian" first when the form has no tabs of its own. Sections are titled groups divided by a line, fields in two columns
 * from 900px, child tables inline. Rangka.DocPanel on the right (below the form at <= 1100px) holds the sections of
 * docPanelSections: Info (lifecycle steps, number, amended from, created by/at, modified at), Lampiran (docs.js),
 * Komentar (comments.js), Persetujuan (approvals.js), Terkait (what links to the record, GET …/links, each count opening
 * the filtered list; contract 0106 §9) and Cetak (docs.js DocTools). A delete refused with 409 linked opens "Belum bisa
 * dihapus", listing what blocks it with links to those lists.
 *
 * Buttons: one primary verb is a button, the other steps and the model's actions are in the ⋯ menu ("Tindakan lain").
 * A draft has Simpan draf and Ajukan (saves first when there are unsaved edits); a submitted document Batalkan in the
 * menu (confirm dialog); a cancelled one Amandemen. Non-submittable models have Simpan and their actions in the menu
 * (api.action; disabled while there are unsaved edits; a queued action toasts "Diproses di latar belakang"). Submit,
 * cancel and actions may each be held for approval (202). meta.models[m].can.{create,write,submit,cancel,amend} === false
 * hides a button. One request at a time: every button is disabled while one is in flight, and a second click is ignored.
 *
 * Server answers: 422 errors show under their field (a rule error without `field` goes to the first field its check
 * reads) and a summary Alert lists the rest; needs_force opens "Tetap ajukan?" listing the warnings and resubmits with
 * {force: true}; a 202 {approval} shows "Menunggu persetujuan". With approvals.js loaded (and the kernel serving approvals),
 * RangkaApp.ApprovalBanner loads the record's pending requests for the verb that applies now (waitingVerbs) itself, so a
 * reload shows them too; a draft stays editable (an edit voids the request server-side, contract 0007), the held button
 * (Ajukan until the draft changes, Batalkan, the action) is hidden while its request waits, and after
 * a decision the record is reloaded (or opened at its new number). Without approvals.js a 202 keeps the form read-only
 * with an info Alert. 401 is the shell's sign-in dialog, the draft stays. A new record moves to #/r/<model>/<name>;
 * the record the server answered is handed to the next view, so it shows exactly that answer.
 *
 * Form scripts (contract 0108, #365; formscripts.js): meta.models[m].scripts lists what the form runs. form_load runs once
 * the record is on screen, form_change after the person changes a field (one of its fields:, else any), and a
 * form_button script is a button in the header: it runs, then calls its api script (POST /api/v1/m/<call>, with the
 * handler's answer as the body) or the model's action, and runs again with ctx.reply or ctx.error. Their form.* calls
 * only narrow: hide, read only, required, fewer options, values the person could type, and a message per script above
 * the form. Values a script sets do not run form_change again. A runs: [form, server] validate or before_save runs
 * 250 ms after the last edit and its {error, field} shows under the field (once something changed or a save was
 * tried), elsewhere in the script notes; like every hint it never blocks a save, and the server's refusal on save
 * says the same. A run that fails, hits a limit or needs data the device cannot load shows nothing (a button says why).
 *
 * Pure helpers (unit-tested in test/form.test.js): writableBody, ruleField, mapServerErrors, lifecycleSteps, docPanelSections,
 * formTabs, withHistoryTab, linkHref, linkCount, blockerLines, scriptHints.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};
  // contract 0123 §4.2: the line a sensitive model's form shows
  RA.SENSITIVE_NOTE = T("Data sensitif: membuka, mencetak, dan mengekspor data ini tercatat di log audit.");

  /* ================================================================ pure helpers */

  function fieldsOf(models, m) { return ((models[m] || {}).fields) || []; }

  /** The body for POST/PATCH: stored, writable fields only (no compute, read_only or system keys); child rows keep `name`.
   *  A heading has no value and is never sent; a password only when something was typed (the kernel reads "" back, and
   *  a missing key keeps the stored hash: contract 0111 §2). */
  function writableBody(models, m, rec) {
    var out = {};
    fieldsOf(models, m).forEach(function (f) {
      if (f.compute || f.read_only || f.type === "heading" || !(f.name in rec) || rec[f.name] === undefined) return;
      var v = rec[f.name];
      if (f.type === "password" && (v == null || v === "")) return;
      if (f.masked && typeof v === "string" && v.indexOf("****") >= 0) return; // a masked form is never sent back (contract 0143)
      if (f.type === "table") {
        v = (v || []).map(function (row) {
          var r = writableBody(models, f.of, row);
          if (row.name) r.name = row.name;
          return r;
        });
      }
      out[f.name] = v;
    });
    return out;
  }

  /** The field a rule is about: the first stored field its check reads (due_date >= posting_date → due_date). */
  function ruleField(mm, ruleName) {
    var rule = ((mm && mm.rules) || []).filter(function (r) { return r.name === ruleName; })[0];
    if (!rule || !rule.check) return null;
    var src = String(rule.check).replace(/'[^']*'/g, "''"), re = /(^|[^.\w])([A-Za-z_]\w*)/g, m;
    while ((m = re.exec(src))) {
      var f = (mm.fields || []).filter(function (x) { return x.name === m[2]; })[0];
      if (f && !f.compute) return f.name;
    }
    return null;
  }

  /** 422 errors → {fields: {name: message}, rest: [message]}. "items.0.item" belongs to "items"; a rule error without a
   *  field goes to ruleField; anything else is listed in the summary. */
  /** The field errors of a 422: a validation's errors, or a script's (script_failed keeps them inside error, with the
   *  failing field beside its message, contract 0108 §6). */
  function serverErrors(body) {
    if (!body) return [];
    if (Array.isArray(body.errors)) return body.errors;
    var er = body.error || {};
    if (Array.isArray(er.errors) && er.errors.length) return er.errors;
    if (er.code === "script_failed" && er.message) return [{ field: er.field || "", code: er.code, message: er.message }];
    return [];
  }

  function mapServerErrors(mm, errors) {
    var out = { fields: {}, rest: [] };
    (errors || []).forEach(function (e) {
      if (!e) return;
      var name = e.field ? String(e.field).split(".")[0] : e.rule ? ruleField(mm, e.rule) : null;
      var known = name && (mm.fields || []).some(function (f) { return f.name === name; });
      if (!known) { out.rest.push(e.message); return; }
      out.fields[name] = out.fields[name] ? out.fields[name] + " · " + e.message : e.message;
    });
    return out;
  }

  /** The lifecycle bar for a status: Draf → Diajukan → Lunas / Dibatalkan. */
  function lifecycleSteps(status) {
    var cancelled = status === "cancelled", paid = status === "paid";
    return {
      current: !status || status === "draft" ? 0 : paid || cancelled ? 2 : 1,
      status: cancelled ? "error" : undefined,
      items: [{ title: T("Draf") }, { title: T("Diajukan") }, cancelled ? { title: T("Dibatalkan") } : paid ? { title: T("Lunas"), status: "finish" } : { title: T("Lunas") }]
    };
  }

  /** The side panel's sections for a record, in order: info always; on a saved record attachments (on unless the kernel
   *  said files are off: features.attachments === false), comments (contract 0103; off with features.comments === false),
   *  tasks (contract 0113; on with features.tasks === true, the kernel answered Tugas saya), share (contract 0151; on with
   *  features.follow === true),
   *  approvals (features.approvals), Terkait (features.links: what links to the record, contract 0106 §9) and print
   *  (model.prints, the formats RangkaAppAPI.printFormats resolved, unless can.print === false). */
  function docPanelSections(record, features, model) {
    record = record || {};
    features = features || {};
    model = model || {};
    var saved = !!record.name, out = [{ id: "info", title: T("Info") }];
    if (saved && features.attachments !== false) out.push({ id: "attachments", title: T("Lampiran") });
    if (saved && features.comments !== false) out.push({ id: "comments", title: T("Komentar") });
    if (saved && features.tasks === true) out.push({ id: "tasks", title: T("Tugas") }); // contract 0113 §8
    if (saved && features.repeats === true && model.is_submittable) out.push({ id: "repeat", title: T("Pengulangan") }); // contract 0144 §10
    if (saved && features.reminders === true) out.push({ id: "reminders", title: T("Pengingat") }); // contract 0145 §10
    if (saved && features.follow === true) out.push({ id: "share", title: T("Bagikan") }); // contract 0151 §6
    if (saved && features.approvals) out.push({ id: "approvals", title: T("Persetujuan") });
    if (saved && features.links) out.push({ id: "links", title: T("Terkait") });
    if (saved && (model.prints || []).length && !(model.can && model.can.print === false)) out.push({ id: "print", title: model.prints.every(function (f) { return f.output === "xml"; }) ? T("Unduh") : T("Cetak") });
    return out;
  }

  function labelText(v) {
    if (v && typeof v === "object") return v.id || v.en || "";
    return v == null ? "" : String(v);
  }

  var HISTORY_TAB = "__riwayat", TIMELINE_TAB = "__linimasa";

  /** The form's tabs plus Linimasa (contract 0105 §7) and then Riwayat (0101 §9) when on; a form without tabs gets
   *  "Rincian" (every section) first. */
  function withRecordTabs(tabs, layout, on) {
    on = on || {};
    if (!on.timeline && !on.history) return tabs;
    var base = tabs && tabs.length ? tabs.slice() : [{ value: "Rincian", label: T("Rincian"), sections: (layout || []).map(function (s, i) { return i; }) }];
    if (on.timeline) base.push({ value: TIMELINE_TAB, label: T("Linimasa"), sections: [] });
    if (on.history) base.push({ value: HISTORY_TAB, label: T("Riwayat"), sections: [] });
    return base;
  }

  /** The form's tabs plus Riwayat last (contract 0101 §9); a form without tabs gets "Rincian" (every section) first. */
  function withHistoryTab(tabs, layout) {
    var base = tabs && tabs.length ? tabs.slice() : [{ value: "Rincian", label: T("Rincian"), sections: (layout || []).map(function (s, i) { return i; }) }];
    return base.concat([{ value: HISTORY_TAB, label: T("Riwayat"), sections: [] }]);
  }

  /** The form layout's tabs: [{value, label, sections: [index]}], [] when no section names a tab. A section's `tab` holds
   *  for the sections after it until another tab is named; sections before the first tab go to "Rincian". */
  function formTabs(layout) {
    if (!(layout || []).some(function (s) { return s && s.tab; })) return [];
    var tabs = [], byName = {}, cur = T("Rincian");
    layout.forEach(function (s, i) {
      if (s.tab) cur = labelText(s.tab) || cur;
      if (!byName[cur]) { byName[cur] = { value: cur, label: cur, sections: [] }; tabs.push(byName[cur]); }
      byName[cur].sections.push(i);
    });
    return tabs;
  }

  var NUMERIC = { currency: 1, money: 1, float: 1, int: 1 };
  // the summary prints its amounts with API.rupiah, so it takes only rupiah (currency) fields: a money field (an amount
  // in its own currency, contract 0013) or a count (an int/float "total") never shows as Rp (audit 2026-11-07 F1, F2)
  // currency: rupiah; money (contract 0013): an amount in the currency its currency_field names (audit F7)
  var SUM_TYPES = { currency: 1, money: 1 };
  var SUM_OPEN = ["outstanding", "outstanding_amount"];
  var SUM_TOTAL = ["amount_due", "grand_total", "net_total", "total_amount", "total"];

  /** Whole days from ISO date a to ISO date b (b - a), null when either is missing. */
  function daysBetween(a, b) {
    if (!a || !b) return null;
    var x = Date.parse(String(a).slice(0, 10) + "T00:00:00Z"), y = Date.parse(String(b).slice(0, 10) + "T00:00:00Z");
    return isFinite(x) && isFinite(y) ? Math.round((y - x) / 864e5) : null;
  }

  /** The summary on top of a saved money document (arah E: the amount that matters first, the state in words).
   *  big: the open amount of a submitted document (outstanding) else its total; facts: total and paid next to an open
   *  amount; progress: paid share of the total (0..1) or null; line: {kind, days, due, tone} for the state sentence
   *  (overdue, due, paid, partly, cancelled, draft). null when the model has none of the amount fields. */
  function docSummary(mm, rec, status, today) {
    mm = mm || {};
    rec = rec || {};
    var fields = mm.fields || [];
    function fd(n) { return fields.filter(function (f) { return f.name === n && !f.hidden && SUM_TYPES[f.type]; })[0] || null; }
    function first(list) { for (var i = 0; i < list.length; i++) { var f = fd(list[i]); if (f && rec[f.name] != null) return f; } return null; }
    var ds = Number(rec.docstatus || 0);
    var open = ds === 1 ? first(SUM_OPEN) : null, total = first(SUM_TOTAL), big = open || total;
    if (!big) return null;
    var facts = [], paid = open ? fd("paid_amount") : null, progress = null;
    // the currency code of an amount: the organisation's base currency (IDR unless set, contract 0159) for currency
    // fields, the record's currency_field value for money fields (the base when empty)
    var baseCode = (global.RangkaAppAPI && global.RangkaAppAPI.base) ? global.RangkaAppAPI.base().code : "IDR";
    function cur(f) { return f.type === "money" ? String(rec[f.currency_field] || baseCode).toUpperCase() : baseCode; }
    if (open && total) facts.push({ name: total.name, label: labelText(total.label), value: rec[total.name], currency: cur(total) });
    if (paid) facts.push({ name: paid.name, label: labelText(paid.label), value: rec[paid.name] || 0, currency: cur(paid) });
    // a share only between amounts of one currency
    if (open && total && cur(open) === cur(total) && Number(rec[total.name]) > 0) {
      var share = 1 - Number(rec[open.name] || 0) / Number(rec[total.name]);
      progress = Math.max(0, Math.min(1, share));
    }
    var due = rec.due_date || null, left = daysBetween(today, due), line;
    if (status === "paid") line = { kind: "paid", tone: "ok" };
    else if (status === "cancelled" || ds === 2) line = { kind: "cancelled", tone: "" };
    else if (ds === 0) line = { kind: "draft", tone: "" };
    else if (status === "overdue" || (left != null && left < 0 && Number(rec[big.name]) > 0)) line = { kind: "overdue", tone: "bad", days: left == null ? null : -left, due: due,
      partly: status === "partly" || !!(paid && Number(rec[paid.name]) > 0) };   // audit F8: a part paid stays said
    else if (status === "partly") line = { kind: "partly", tone: "warn", days: left, due: due };
    else line = { kind: "due", tone: "", days: left, due: due };
    return { big: { name: big.name, label: labelText(big.label), value: rec[big.name], currency: cur(big) }, facts: facts, progress: progress, line: line };
  }

  /** The sentence for docSummary's line; fmt formats an ISO date ("7 Des 2026"). */
  function summaryLine(line, fmt) {
    fmt = fmt || function (x) { return String(x || "").slice(0, 10); };
    if (!line) return "";
    if (line.kind === "paid") return T("Lunas");
    if (line.kind === "cancelled") return T("Dibatalkan");
    if (line.kind === "draft") return T("Draf, belum diajukan");
    if (line.kind === "overdue") {
      var late = line.days ? T("lewat jatuh tempo {n} hari", { n: line.days }) : T("lewat jatuh tempo");
      return line.partly ? T("Dibayar sebagian, {late}", { late: late }) : late.charAt(0).toUpperCase() + late.slice(1);
    }
    var when = line.due ? T("jatuh tempo {date}", { date: fmt(line.due) }) + (line.days === 0 ? T(" (hari ini)") : line.days > 0 ? T(" ({n} hari lagi)", { n: line.days }) : "") : "";
    if (line.kind === "partly") return T("Dibayar sebagian") + (when ? ", " + when : "");
    return when ? when.charAt(0).toUpperCase() + when.slice(1) : T("Belum dibayar");
  }

  /** A read-only value that says nothing: empty, an empty table, or a zero number (a "Tidak" check still says something). */
  function blankValue(f, v) {
    if (f && f.type === "password") return false; // never read back: "Disimpan tersembunyi" is what there is to say
    if (f && f.type === "heading") return true;
    if (v == null || v === "") return true;
    if (Array.isArray(v)) return !v.length;
    if (f && NUMERIC[f.type]) return Number(v) === 0;
    if (f && f.type === "percent") return Number(v) === 0;
    return false;
  }

  /** Whether a form section may fold and whether it starts open (desain v3). A long form (more than three sections) keeps
   *  its optional sections folded while they are empty; a section may not fold when it is one of the first two, the form
   *  is read only, or it holds a required field or a child table. It starts open when it carries an error, a value the
   *  person typed, or a company-layer field (x_, an overlay): the owner asked for that field in a change set, so it
   *  shows on the form right after the change is applied instead of waiting behind "Tampilkan" (rangka-cloud#222).
   *  `fields` are the section's visible fields; err(f) and typed(f) answer for one field. */
  function sectionFold(fields, index, sections, readOnly, err, typed) {
    var must = fields.some(function (f) { return f.required || f.type === "table"; });
    var company = fields.some(function (f) { return /^x_/.test(f.name || ""); });
    return { foldable: !readOnly && sections > 3 && index > 1 && !must,
      keepOpen: company || fields.some(function (f) { return !!err(f); }) || fields.some(function (f) { return !!typed(f); }) };
  }

  /** Who wrote a record, in owner words: system writers (flows, connectors, the system itself) read "Otomatis". */
  function writerText(by) {
    var b = String(by || "");
    return /^(flow:|connector:|system)/.test(b) ? T("Otomatis") : b;
  }
  /** The form's script outcomes ({script: {fields, rest}}) as the form shows them: under a field it shows now
   *  (shown[name]) when no other hint is there, else in the script notes. → {hints: {name: message}, rest: [message]} */
  function scriptHints(outcomes, shown, taken) {
    var out = { hints: {}, rest: [] };
    Object.keys(outcomes || {}).sort().forEach(function (k) {
      var o = outcomes[k];
      if (!o) return;
      Object.keys(o.fields || {}).forEach(function (f) {
        if (shown[f] && !(taken && taken[f]) && !out.hints[f]) out.hints[f] = o.fields[f];
        else out.rest.push(o.fields[f]);
      });
      (o.rest || []).forEach(function (x) { out.rest.push(x); });
    });
    return out;
  }
  RA.scriptHints = scriptHints;
  RA.writerText = writerText;
  RA.sectionFold = sectionFold;
  RA.docSummary = docSummary;
  RA.summaryLine = summaryLine;
  RA.blankValue = blankValue;
  RA.writableBody = writableBody;
  RA.ruleField = ruleField;
  RA.newValues = newValues; // contract 0076 §4 (pure: exported before the React parts)
  RA.mapServerErrors = mapServerErrors;
  RA.serverErrors = serverErrors;
  RA.lifecycleSteps = lifecycleSteps;
  RA.docPanelSections = docPanelSections;

  /** Terkait and the refused delete (contract 0106 §9): a group's list route (#/r/<model>?filter=…&ket=…), its count
   *  ("200+" when the kernel stopped counting) and a blocker's line. */
  function linkHref(g, note) {
    return "#/r/" + encodeURIComponent(g.model) + "?filter=" + encodeURIComponent(g.filter || "") + (note ? "&ket=" + encodeURIComponent(note) : "");
  }
  function linkCount(g) { return String((g && g.count) || 0) + (g && g.more ? "+" : ""); }
  function blockerText(g) {
    var what = linkCount(g) + " " + (g.model_label || g.model) + " · " + (g.field_label || g.field);
    if (g.reason === "submitted") return what + ": sudah diajukan, batalkan dulu";
    if (g.reason === "denied") return what + ": tidak boleh kamu ubah atau hapus";
    return what;
  }
  /** The refused delete's lines from a 409 linked body ({blockers, hidden}): [{text, href}], and the hidden note last. */
  function blockerLines(err, name) {
    var out = ((err && err.blockers) || []).map(function (g) {
      var via = g.record && g.record !== name ? " (lewat " + g.record + ")" : "";
      return { text: blockerText(g) + via, href: linkHref(g, "menautkan " + (g.record || name)) };
    });
    if (err && err.hidden) out.push({ text: "Ada juga record lain yang tidak bisa kamu lihat; minta pemilik memeriksanya.", href: null });
    return out;
  }
  /** Ganti nama (contract 0124 §7). renameOffered: a saved record of a model with allow_rename, for who may rename;
   *  renameNameError: what the kernel would refuse in the new name ("" when nothing); renameNote: what the dialog says
   *  will happen; renameFailure: an error as {message, merge} (merge true when a taken name can be merged instead). */
  function renameOffered(mm, can, isNew, readOnly) {
    return !readOnly && !isNew && !!(mm && mm.allow_rename) && !(can && can.rename === false);
  }
  function renameNameError(v, cur) {
    if (!v) return T("Nama baru wajib diisi.");
    if (v.length > 140) return T("Nama paling panjang 140 karakter.");
    if (v.trim() !== v) return T("Nama tidak boleh diawali atau diakhiri spasi.");
    if (v.indexOf("/") >= 0) return T("Nama tidak boleh memuat garis miring (/).");
    if (/^DRAFT-/.test(v)) return T("Awalan DRAFT- dipakai untuk draf yang belum diajukan.");
    if (/[\u0000-\u001f\u007f]/.test(v)) return T("Nama tidak boleh memuat karakter kendali.");
    if (v === cur) return T("Nama baru sama dengan nama sekarang.");
    return "";
  }
  function renameNote(cur, to, merge, trash) {
    if (!merge) return T("Semua tautan, komentar, tugas, dan lampiran ikut pindah ke nama baru.");
    var v = { from: cur, to: to || T("record tujuan") };
    return trash ? T("Semua tautan, komentar, tugas, dan lampiran {from} pindah ke {to}, lalu {from} dipindahkan ke Sampah.", v)
      : T("Semua tautan, komentar, tugas, dan lampiran {from} pindah ke {to}, lalu {from} dihapus permanen.", v);
  }
  function renameFailure(e, canMerge) {
    if (!e) return { message: "", merge: false };
    if (e.status === 0) return { message: T("Tidak bisa terhubung ke server. Coba lagi."), merge: false };
    if (e.status === 409 && e.code === "name_taken") {
      return canMerge ? { message: T("Nama ini sudah dipakai record lain. Centang Gabungkan untuk menyatukan keduanya."), merge: true } : { message: e.message, merge: false };
    }
    if (e.status === 403) return { message: T("Kamu tidak punya akses untuk ini.") + " " + (e.message || ""), merge: false };
    return { message: e.message || T("Nama belum bisa diganti."), merge: false };
  }
  RA.renameOffered = renameOffered;
  RA.renameNameError = renameNameError;
  RA.renameNote = renameNote;
  RA.renameFailure = renameFailure;
  RA.linkHref = linkHref;
  RA.linkCount = linkCount;
  RA.blockerLines = blockerLines;
  RA.formTabs = formTabs;
  RA.withHistoryTab = withHistoryTab;
  RA.withRecordTabs = withRecordTabs;

  /* ================================================================ browser only from here */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useRef = React.useRef, useContext = React.useContext;
  var NO_ERRORS = { fields: {}, rest: [] };
  var EMPTY_FX = global.RangkaFormScripts ? global.RangkaFormScripts.emptyState() : { hidden: {}, readonly: {}, required: {}, options: {}, messages: {} };
  var WIDE_RO = { text: 1, richtext: 1, markdown: 1, barcode: 1 }; // read-only values across both columns
  var SPAN = { table: 1, text: 1, heading: 1, richtext: 1, markdown: 1 }; // fields that take the whole row of the grid

  function L(v) { return RA.L ? RA.L(v) : (v && (v.id || v.en)) || (typeof v === "string" ? v : ""); }
  function cx() { return Array.prototype.filter.call(arguments, Boolean).join(" "); }
  function clone(x) { return JSON.parse(JSON.stringify(x)); }
  function enc(s) { return encodeURIComponent(s); }
  function lower(s) { return String(s || "").toLowerCase(); }
  function isDraftName(n) { return /^DRAFT-/.test(String(n || "")); }

  /** The server's record without response decorations. */
  function todayISO() { var d = new Date(); return d.getFullYear() + "-" + ("0" + (d.getMonth() + 1)).slice(-2) + "-" + ("0" + d.getDate()).slice(-2); }

  function clean(rec) {
    var r = Object.assign({}, rec || {});
    delete r._warnings;
    return r;
  }

  /* A record the server just answered, handed from one view to the next one (after a create, submit or amend the route
     changes and the view remounts): the new view shows that answer instead of asking again. */
  var handoff = null;
  function handOff(m, rec, extra) { handoff = Object.assign({ key: m + "/" + rec.name, rec: rec }, extra || {}); }
  // the tab to open on the next form of m/name: the Linimasa tab follows a draft that a submit elsewhere numbered (the
  // shell mounts a new form for the new address)
  var nextTab = null;
  function takeNextTab(m, name) {
    if (!nextTab || nextTab.key !== m + "/" + name) return null;
    var t = nextTab.tab;
    nextTab = null;
    return t;
  }
  function takeHandoff(m, name) {
    if (!handoff || handoff.key !== m + "/" + name) return null;
    var x = handoff;
    handoff = null;
    return x;
  }

  /** Values a new record starts with besides the model's defaults (contract 0076 §4): the prefill a caller passed
   *  (Mulai di sini's "Dari ceritamu"), else one left for this model by a page-level opener in the last minute. Only
   *  fields of the model; plain values, never a name. */
  function newValues(m, mm, prefill) {
    var src = prefill;
    var pend = RA.pendingPrefill;
    if (!src && pend && pend.model === m && Date.now() - pend.at < 60000) { src = pend.values; }
    if (pend && pend.model === m) RA.pendingPrefill = null;
    var fields = (mm && mm.fields) || null, out = {};
    Object.keys(src || {}).forEach(function (k) {
      if (k === "name") return;
      if (fields && !fields.some(function (f) { return f.name === k; })) return;
      out[k] = src[k];
    });
    return out;
  }

  function FormView(p) {
    var ctx = useContext(RA.Ctx);
    var route = p.route || {};
    var m = p.model || route.model, name = p.name !== undefined ? p.name : route.isNew ? null : route.name;
    // a single (settings) model opens straight to its one record, named after the model (contract 0112 §5)
    var mm = ctx.meta.models[m];
    if (mm && mm.single) return h(FormBody, { key: m + "/single", ctx: ctx, model: m, name: m, single: true });
    return h(FormBody, { key: m + "/" + (name || "new"), ctx: ctx, model: m, name: name || null, prefill: p.prefill || null });
  }

  function FormBody(p) {
    var ctx = p.ctx, m = p.model, routeName = p.name, eng = ctx.eng, mm = ctx.meta.models[m], label = L(mm.label);
    var can = mm.can || {};
    var wf = mm.workflow && mm.workflow.field && RA.lockedFields ? mm.workflow : null;
    // a write share of this record lets its person change it whom the role refuses (contract 0151 §4.2): told by Bagikan
    var shs = useState(null), shareMine = shs[0], setShareMine = shs[1];
    function allowed(k) { return can[k] !== false || (k === "write" && shareMine === "write"); }
    useEffect(function () { // only a person whose role may not write asks: the panel need not be open
      var dead = false;
      setShareMine(null);
      if (!routeName || p.single || mm.virtual || can.write !== false || !ctx.features || !ctx.features.follow || !ctx.api.shares) return undefined;
      ctx.api.shares(m, routeName).then(function (r) { if (!dead) setShareMine((r && r.mine) || null); }, function () {});
      return function () { dead = true; };
    }, [m, routeName]);

    var rs = useState(null), rec = rs[0], setRecState = rs[1];
    var les = useState(null), loadErr = les[0], setLoadErr = les[1];
    var rts = useState(0), retry = rts[0], setRetry = rts[1];
    var ds = useState(false), dirty = ds[0], setDirty = ds[1];
    var tos = useState({}), touched = tos[0], setTouched = tos[1];
    var bs = useState(null), busy = bs[0], setBusy = bs[1];
    var ses = useState(NO_ERRORS), srvErr = ses[0], setSrvErr = ses[1];
    var ws = useState(null), warn = ws[0], setWarn = ws[1];
    var ccs = useState(false), confirmCancel = ccs[0], setConfirmCancel = ccs[1];
    var cds = useState(false), confirmDel = cds[0], setConfirmDel = cds[1];
    // Ganti nama (contract 0124 §7): {value, merge, error} while the dialog is open
    var rns = useState(null), rdlg = rns[0], setRdlg = rns[1];
    // Ulangi / Ingatkan saya (contracts 0144, 0145): the open dialog ("repeat" | "remind"), and a counter its save bumps so
    // the panel section reads again
    var sds = useState(null), schedDlg = sds[0], setSchedDlg = sds[1];
    var srs = useState(0), schedRev = srs[0], setSchedRev = srs[1];
    var aps = useState(null), approval = aps[0], setApproval = aps[1];
    var pps = useState(null), pend = pps[0], setPend = pps[1]; // pending requests the banner found (null: not asked yet)
    var ars = useState(0), apRev = ars[0], setApRev = ars[1]; // bumped by every server answer: the banner asks again
    var recRef = useRef(null), busyRef = useRef(null), dirtyRef = useRef(false), recStored = useRef(null);
    var genRef = useRef(0); // bumped by every server answer: late browser-side work started before it must not touch the record
    var u = RA.useUbah ? RA.useUbah() : { on: false };
    var dls = useState(null), ubahDialog = dls[0], setUbahDialog = dls[1]; // "field" | "approval" | "automation" | "message" | "print"
    var tbs = useState(function () { return takeNextTab(m, routeName); }), tab = tbs[0], setTab = tbs[1]; // the form layout's tab on show (null: the first)
    // keyboard shortcuts (contract 0147 §2): Ctrl/⌘+S and Ctrl/⌘+Enter press Simpan and Ajukan when the form shows them
    // (keysRef, set with the buttons below), n a new record, j/k the next and previous record of the list
    var keysRef = useRef({});
    if (RA.useShortcuts) RA.useShortcuts(function () {
      var k = keysRef.current || {};
      return { save: k.save || null, submit: k.submit || null,
        "new": !p.single && allowed("create") && !ctx.readOnly ? function () {
          if (dirtyRef.current) { ctx.toast("warn", T("Simpan dulu perubahanmu")); return; } // never drop unsaved edits
          ctx.navigate("#/r/" + m + "/new");
        } : null,
        next: p.single ? null : function () { stepRecord(1); }, prev: p.single ? null : function () { stepRecord(-1); } };
    });
    var sos = useState({}), secOpen = sos[0], setSecOpen = sos[1]; // sections the person opened (true) or folded (false) by hand
    var fos = useState(false), filesOff = fos[0], setFilesOff = fos[1]; // Attachments found files off: drop "Lampiran"
    var lks = useState(false), linksOff = lks[0], setLinksOff = lks[1]; // nothing visible links to the record: drop "Terkait"
    var bls = useState(null), blocked = bls[0], setBlocked = bls[1]; // a delete refused with 409 linked (contract 0106 §9)
    var trs = useState([]), transitions = trs[0], setTransitions = trs[1]; // GET …/transitions: what the caller may run now
    var tds = useState(null), tdlg = tds[0], setTdlg = tds[1]; // the dialog of a transition with fields: {t, values, errors}
    var ses2 = useState(false), showEmpty = ses2[0], setShowEmpty = ses2[1]; // read only: empty and zero fields shown too
    var sts = useState(null), stored = sts[0], setStored = sts[1]; // the record as the kernel last answered it (read_only_if)
    var tys = useState(false), tried = tys[0], setTried = tys[1]; // a save was tried: required_if says "wajib diisi" everywhere
    var single = !!p.single; // a single (settings) model (contract 0112 §5): GET and PUT /r/<model>
    var uss = useState(false), unsaved = uss[0], setUnsaved = uss[1]; // its record is not saved yet: the form shows the defaults
    // form scripts (contract 0108, #365): the narrowing their form.* calls left, and what their validate runs said
    var FSA = RA.formScripts, FSC = global.RangkaFormScripts;
    var scripts = FSA && FSC && FSA.available() && Array.isArray(mm.scripts) ? mm.scripts : [];
    var fxs = useState(null), fx = fxs[0] || EMPTY_FX, setFxState = fxs[1];
    var sos2 = useState({}), scriptOut = sos2[0], setScriptOut = sos2[1];
    var fxRef = useRef(EMPTY_FX), shapeRef = useRef(null), checkTimer = useRef(null), editSeq = useRef(0), loadRan = useRef(false);

    function put(n) { recRef.current = n; setRecState(n); }
    function markDirty(v) { dirtyRef.current = v; setDirty(v); }

    /* ---------------------------------------------------------------- form scripts (contract 0108, #365) */
    function setFx(n) { fxRef.current = n; setFxState(n); }
    function scriptsOn(on) { return scripts.filter(function (s) { return s.on === on; }); }
    /** Reads a run needs, through the person's session: a record from the cache (null when it does not exist or the
     *  person may not read it, as on the server), a list from GET /r/<model>?filter=…; undefined when neither the
     *  kernel nor the device's copy can answer. */
    var scriptLoad = {
      get: function (model, name) {
        var gone = function (e) { return e && (e.status === 404 || e.status === 403) ? null : undefined; };
        var sm = ctx.meta.models[model];
        if (sm && sm.single && (!name || name === model) && ctx.api.single) { // a settings model (0112 §5): its defaults before the first save, as rk.get answers on the server
          return ctx.api.single(model).then(function (r) { if (!r) return null; var x = clean(r); if (r._unsaved) x._unsaved = true; return x; }, gone);
        }
        return ctx.cache.fetch(model, name).then(function (r) { return r ? clean(r) : null; }, gone);
      },
      find: function (model, filter, o) {
        return ctx.api.list(model, { filter: filter || undefined, limit: o.limit, sort: o.order || undefined }).then(function (b) {
          var rows = (b && b.data) || [];
          return rows.slice(0, o.limit).map(function (r) {
            var x = clean(r);
            if (!o.fields.length) return x;
            var pr = { name: x.name };
            o.fields.forEach(function (f) { if (f in x) pr[f] = x[f]; });
            return pr;
          });
        }, function (e) { return e && e.status === 403 ? [] : undefined; });
      }
    };
    function runFormScript(s, doc, extra) {
      var c = Object.assign({ script: s.name, on: s.on, model: m }, extra || {});
      return FSA.runEvent(FSA.runner(), s, { doc: FSA.scriptDoc(mm, doc, ctx.meta.models), ctx: c, env: ctx.meta.scripts_env || {}, shape: shapeRef.current, load: scriptLoad })
        .then(function (res) {
          // rk.log and console.log go to the developer console only (contract 0108 §3)
          (res.logs || []).forEach(function (l) { if (global.console) global.console.log("[skrip " + s.name + "]", l); });
          if (!res.ok && global.console) global.console.warn("[skrip " + s.name + "]", res.undecided ? "butuh data yang belum termuat" : res.error ? res.error.kind + ": " + res.error.message : "");
          return res;
        });
    }
    /** A value a script set: as if typed (defaults and computed fields follow), without running form_change again. */
    function scriptSet(name, v) {
      var cur = recRef.current;
      if (!cur || !shapeRef.current || !(shapeRef.current.fields[name] || {}).editable) return;
      var n = clone(cur), dep = RA.defaultsTouching(mm, name);
      n[name] = v;
      if (dep.length) eng.applyDefaults(m, n, dep);
      eng.compute(m, n);
      put(n);
      markDirty(true);
    }
    /** A run's effects on the form, unless a server answer replaced the record since it started (gen). */
    function applyRun(s, res, gen) {
      if (!res.ok) return;
      var a = FSC.applyEffects(fxRef.current, res.effects, s.name);
      setFx(a.state);
      if (gen !== undefined && gen !== genRef.current) return;
      a.sets.forEach(function (x) { scriptSet(x.field, x.value); });
      if (a.sets.length) scheduleChecks(); // the checks see what the script set
    }
    function runChain(list, doc, extra) {
      var gen = genRef.current;
      return list.reduce(function (p, s) {
        return p.then(function () { return runFormScript(s, recRef.current || doc, extra).then(function (res) { applyRun(s, res, gen); }); });
      }, Promise.resolve());
    }
    /** The runs: [form, server] checks, 250 ms after the last edit: their errors as hints, the server decides on save. */
    function scheduleChecks() {
      var list = scripts.filter(function (s) { return s.on === "validate" || s.on === "before_save"; });
      if (!list.length) return;
      if (checkTimer.current) clearTimeout(checkTimer.current);
      checkTimer.current = setTimeout(function () {
        var seq = ++editSeq.current, doc = recRef.current, before = recStored.current ? FSA.scriptDoc(mm, recStored.current, ctx.meta.models) : null;
        list.reduce(function (p, s) {
          return p.then(function () {
            return runFormScript(s, doc, { before: before }).then(function (res) {
              if (seq !== editSeq.current) return;
              var o = FSC.validateOutcome(res, s.on);
              setScriptOut(function (prev) { var n = Object.assign({}, prev); if (o) n[s.name] = o; else delete n[s.name]; return n; });
            });
          });
        }, Promise.resolve());
      }, 250);
    }
    function afterEdit(name, v) {
      if (!scripts.length) return;
      var list = scriptsOn("form_change").filter(function (s) { return !s.fields || !s.fields.length || s.fields.indexOf(name) >= 0; });
      runChain(list, recRef.current, { field: name, value: v === undefined ? null : v }).then(scheduleChecks);
    }
    useEffect(function () { return function () { if (checkTimer.current) clearTimeout(checkTimer.current); }; }, []);

    /** Take a server answer as the record. */
    function accept(saved) {
      var r = clean(saved);
      genRef.current++;
      if (r.name != null) ctx.cache.put(m, r);
      put(r);
      setStored(r.name != null ? r : null);
      recStored.current = r.name != null ? r : null;
      editSeq.current++;
      setScriptOut({}); // the server took the record: its checks passed
      setApRev(function (x) { return x + 1; });
      markDirty(false);
      setTouched({});
      setTried(false);
      return r;
    }

    useEffect(function () {
      var dead = false;
      setLoadErr(null);
      if (!routeName) {
        var nb = Object.assign(eng.blank(m), newValues(m, mm, p.prefill));
        if (wf && !nb[wf.field] && wf.initial) nb[wf.field] = wf.initial;
        put(nb);
        return undefined;
      }
      var ho = takeHandoff(m, routeName);
      if (ho) {
        accept(ho.rec);
        if (ho.approval) setApproval(ho.approval);
        if (ho.warn) setWarn(ho.warn);
        return undefined;
      }
      if (single) {
        ctx.api.single(m).then(function (r) {
          if (dead) return;
          setUnsaved(!!(r && r._unsaved));
          var x = Object.assign({}, r);
          delete x._unsaved;
          accept(x);
        }, function (e) { if (!dead) setLoadErr(e); });
        return function () { dead = true; };
      }
      ctx.api.get(m, routeName).then(function (r) { if (!dead) accept(r); }, function (e) { if (!dead) setLoadErr(e); });
      return function () { dead = true; };
    }, [m, routeName, retry]);

    // The transitions the caller may run now; asked again after every server answer (apRev) and every stage change.
    var recName = rec && rec.name, recState = rec && wf ? rec[wf.field] : null;
    useEffect(function () {
      if (!wf || !recName || ctx.readOnly || !ctx.api.transitions) { setTransitions([]); return undefined; }
      var dead = false;
      ctx.api.transitions(m, recName).then(function (r) { if (!dead) setTransitions(r || []); }, function () { if (!dead) setTransitions([]); });
      return function () { dead = true; };
    }, [m, recName, recState, apRev]);

    // form_load (contract 0108, #365): once per form, when the record is first on screen
    var recReady = !!rec;
    useEffect(function () {
      if (!recReady || loadRan.current || !scripts.length) return;
      loadRan.current = true;
      runChain(scriptsOn("form_load"), recRef.current, {}).then(function () { if (dirtyRef.current) scheduleChecks(); });
    }, [recReady]);

    // A load refused with 401 runs again once the user has signed in (the shell refreshes ctx.me).
    useEffect(function () { if (loadErr && loadErr.status === 401) setRetry(function (x) { return x + 1; }); }, [ctx.me]);

    /* ---------------------------------------------------------------- editing (preview only) */
    function change(name, v) {
      var cur = recRef.current;
      if (!cur) return;
      var n = clone(cur), fd = eng.field(m, name), dep = RA.defaultsTouching(mm, name);
      if (RA.dynStale && cur[name] !== v) RA.dynStale(mm, name, cur).forEach(function (d) { n[d] = ""; }); // another model: the old pick is void (0142)
      n[name] = v;
      if (dep.length) eng.applyDefaults(m, n, dep);
      eng.compute(m, n);
      put(n);
      markDirty(true);
      setTouched(function (t) { var x = Object.assign({}, t); x[name] = true; return x; });
      if (srvErr.fields[name]) setSrvErr(function (s) { var f = Object.assign({}, s.fields); delete f[name]; return { fields: f, rest: s.rest }; });
      afterEdit(name, v);
      // Defaults like posting_date + duration(customer.payment_days) read the linked record: fetch it fresh (a search hit
      // may be stale) and derive again — only on the same draft the user is editing. Once a server answer has replaced
      // the record (genRef moved), the answer stands: no client-computed due date or total over a saved record.
      if (fd && fd.type === "link" && v) {
        var gen = genRef.current;
        ctx.cache.fetch(fd.to, v).then(function () {
          var now = recRef.current;
          if (genRef.current !== gen || busyRef.current || !now || now[name] !== v) return;
          if (mm.is_submittable && Number(now.docstatus || 0) !== 0) return;
          var n2 = clone(now);
          if (dep.length) eng.applyDefaults(m, n2, dep);
          eng.compute(m, n2);
          put(n2);
          markDirty(true);
        }, function () {});
      }
    }

    /* ---------------------------------------------------------------- server calls, one at a time */
    function run(kind, fn) {
      if (busyRef.current) return;
      busyRef.current = kind;
      setBusy(kind);
      setSrvErr(NO_ERRORS);
      if (kind === "save" || kind === "submit" || /^transition:/.test(kind)) setTried(true);
      function done() { busyRef.current = null; setBusy(null); }
      Promise.resolve().then(fn).then(done, function (e) { done(); fail(e, kind); });
    }

    function fail(e, kind) {
      if (!e) return;
      if (e.status === 401) return; // the shell shows the sign-in dialog; the draft stays, the user presses the button again
      if (/^transition:/.test(kind || "") && RA.transitionFailure) {
        var tf = RA.transitionFailure(e);
        if (tf.kind === "reload") { setTdlg(null); reloadAfterMove(tf); return; }
      }
      if (e.needsForce) { setWarn(e.warnings && e.warnings.length ? e.warnings : [{ message: e.message }]); return; }
      if (e.status === 409 && e.code === "linked" && e.body && e.body.error) { setBlocked(e.body.error); return; }
      if (e.status === 422) {
        var mapped = mapServerErrors(mm, serverErrors(e.body));
        if (!Object.keys(mapped.fields).length && !mapped.rest.length) mapped.rest.push(e.message);
        setSrvErr(mapped);
        return;
      }
      var msg = e.status === 0 ? T("Tidak bisa terhubung ke server. Coba lagi.") : e.status === 403 ? "Kamu tidak punya akses untuk ini. " + e.message : e.message;
      setSrvErr({ fields: {}, rest: [msg] });
    }

    /** The stage moved under us (or the record is gone): say so, load the record again; on a 404 go back to the list. */
    function reloadAfterMove(tf) {
      ctx.toast("warn", tf.message);
      setSrvErr({ fields: {}, rest: [tf.message] });
      if (!routeName) return;
      ctx.api.get(m, routeName).then(function (r) { accept(r); }, function (e) {
        if (e && e.status === 404) ctx.navigate("#/r/" + m);
      });
    }

    function persist() {
      var cur = recRef.current, body = writableBody(ctx.meta.models, m, cur);
      var send = single ? ctx.api.putSingle(m, body) : cur.name ? ctx.api.update(m, cur.name, body) : ctx.api.create(m, body);
      return send.then(function (saved) {
        if (single) setUnsaved(false);
        var w = (saved && saved._warnings) || [];
        var r = accept(saved);
        return { rec: r, warnings: w };
      });
    }

    /** Show `r` at its own route: move there (handing the answer over) or stay when we are already on it. */
    function settle(r, extra) {
      if (r.name !== routeName) {
        handOff(m, r, extra);
        ctx.navigate("#/r/" + m + "/" + enc(r.name));
        return;
      }
      if (extra && extra.approval) { setApproval(extra.approval); setApRev(function (x) { return x + 1; }); }
    }

    /** After an approve or reject (or a request that turned void): show the record as it is now. */
    function afterDecision(res) {
      setApproval(null);
      var r = res && res.record ? clean(res.record) : null;
      if (r && r.name) {
        if (r.name !== routeName) { handOff(m, r); ctx.navigate("#/r/" + m + "/" + enc(r.name)); return; }
        accept(r);
        return;
      }
      if (!routeName) return;
      ctx.api.get(m, routeName).then(accept, function () {});
    }

    /** j/k: the next or previous record of the list last seen for this model (contract 0147 §2); never over unsaved edits. */
    function stepRecord(dir) {
      if (dirtyRef.current) { ctx.toast("warn", T("Simpan dulu perubahanmu")); return; }
      var cur = recRef.current, r = RA.neighbour(RA.rememberedOrder ? RA.rememberedOrder(ctx, m) : [], (cur && cur.name) || routeName, dir);
      if (r.name) ctx.navigate("#/r/" + m + "/" + enc(r.name));
      else if (r.end) ctx.toast("info", r.end === "last" ? T("Ini data terakhir di daftar") : T("Ini data pertama di daftar"));
      else ctx.toast("info", T("Buka dari daftar dulu"), T("Data berikutnya mengikuti urutan daftar yang terakhir kamu buka."));
    }

    function save() {
      run("save", function () {
        return persist().then(function (res) {
          if (res.warnings.length) ctx.toast("warn", (mm.is_submittable ? T("Draf disimpan") : label + " disimpan") + " dengan catatan", res.warnings.map(function (w) { return w.message; }).join(" · "));
          else ctx.toast("ok", mm.is_submittable ? T("Draf disimpan") : label + " disimpan");
          settle(res.rec);
        });
      });
    }

    function submit(force) {
      run("submit", function () {
        var cur = recRef.current;
        var first = !cur.name || dirtyRef.current ? persist().then(function (res) { return res.rec; }) : Promise.resolve(cur);
        return first.then(function (s) {
          return ctx.api.submit(m, s.name, { force: !!force });
        }).then(function (res) {
          setWarn(null);
          var r = res.record ? accept(res.record) : recRef.current;
          if (res.approval) {
            ctx.toast("info", T("Menunggu persetujuan"), label + " " + (isDraftName(r.name) ? "ini" : r.name) + " diajukan dan menunggu persetujuan.");
            settle(r, { approval: res.approval });
            return;
          }
          ctx.toast("ok", label + " " + r.name + " diajukan", T("Nomor final sudah dipakai."));
          settle(r);
        });
      });
    }

    /** "Kembali" on the warning dialog: a draft created on the way stays and opens at its own route. */
    function closeWarn() {
      setWarn(null);
      var cur = recRef.current;
      if (cur && cur.name && cur.name !== routeName) settle(cur);
    }

    function cancelDoc() {
      setConfirmCancel(false);
      run("cancel", function () {
        var cur = recRef.current;
        return ctx.api.cancel(m, cur.name).then(function (res) {
          var r = res.record ? accept(res.record) : recRef.current;
          if (res.approval) {
            ctx.toast("info", T("Menunggu persetujuan"), "Pembatalan " + r.name + " menunggu persetujuan.");
            settle(r, { approval: res.approval });
            return;
          }
          ctx.toast("info", r.name + " dibatalkan", T("Datanya tetap tersimpan. Buat amandemen untuk mengoreksi."));
        });
      });
    }

    /** Ganti nama: rename the record, or merge it into another record of the model (contract 0124 §7). The dialog keeps
     *  its errors; a rename or merge opens the record under its new name, a held merge says it waits for the owner. */
    function sendRename() {
      var cur = recRef.current, d = rdlg;
      if (!cur || !d || busyRef.current) return;
      var bad = renameNameError(d.value, cur.name);
      if (bad) { setRdlg(Object.assign({}, d, { error: bad })); return; }
      busyRef.current = "rename";
      setBusy("rename");
      ctx.api.rename(m, cur.name, d.value, d.merge).then(function (res) {
        busyRef.current = null;
        setBusy(null);
        setRdlg(null);
        if (res.approval) {
          ctx.toast("info", T("Menunggu persetujuan pemilik"), "Penggabungan " + cur.name + " ke " + d.value + " menunggu persetujuan pemilik.");
          setApproval(res.approval);
          setApRev(function (x) { return x + 1; });
          return;
        }
        var r = clean(res.record);
        markDirty(false);
        ctx.toast("info", d.merge ? T("{from} digabung ke {to}", { from: cur.name, to: r.name }) : T("Nama diganti menjadi {name}", { name: r.name }), d.merge ? T("Tautan, komentar, tugas, dan lampirannya kini ada di {name}.", { name: r.name }) : "");
        settle(r);
      }, function (e) {
        busyRef.current = null;
        setBusy(null);
        if (e && e.status === 401) return;
        var f = renameFailure(e, !sub);
        setRdlg(Object.assign({}, d, { error: f.message, merge: d.merge || f.merge }));
      });
    }

    function renameDialogEl() {
      var d = rdlg, working = busy === "rename";
      var cancelB = h(R.Button, { key: "c", variant: "quiet", disabled: working, onClick: function () { setRdlg(null); } }, T("Batal"));
      var okB = h(R.Button, { key: "o", variant: "primary", disabled: working, loading: working, onClick: sendRename }, d.merge ? T("Gabungkan") : T("Ganti nama"));
      return h(R.Dialog, { title: T("Ganti nama {name}", { name: rec.name }), onClose: function () { if (!busyRef.current) setRdlg(null); }, footer: [cancelB, okB] },
        h("div", { className: "ap-rename" },
          h(R.Field, { id: "ap-rename-name", label: T("Nama baru"), required: true, value: d.value, autoFocus: true, autoComplete: "off", maxLength: 140,
            error: d.error || undefined, disabled: working,
            onFocus: function (e) { if (e.target && e.target.select) e.target.select(); },
            onKeyDown: function (e) { if (e.key === "Enter") { e.preventDefault(); sendRename(); } },
            onChange: function (e) { setRdlg(Object.assign({}, d, { value: e.target.value, error: "" })); } }),
          !sub ? h(R.Checkbox, { label: T("Gabungkan ke record yang sudah ada dengan nama ini"), checked: !!d.merge, disabled: working,
            onChange: function (e) { setRdlg(Object.assign({}, d, { merge: !!e.target.checked, error: "" })); } }) : null,
          h("p", { className: "ap-muted" }, renameNote(rec.name, d.value, d.merge, mm.trash))));
    }

    /** Hapus: a model with a bin moves the record to Sampah (contract 0104 §10), one without deletes it for good. */
    function removeDoc() {
      setConfirmDel(false);
      run("delete", function () {
        var cur = recRef.current;
        return ctx.api.remove(m, cur.name).then(function () {
          markDirty(false);
          if (mm.trash) ctx.toast("info", label + " " + cur.name + " dipindahkan ke Sampah", T("Bisa dipulihkan dari menu Sampah sebelum terhapus permanen."));
          else ctx.toast("info", label + " " + cur.name + " dihapus");
          back();
        });
      });
    }

    function amend() {
      run("amend", function () {
        var cur = recRef.current;
        return ctx.api.amend(m, cur.name).then(function (r) {
          r = clean(r);
          ctx.toast("info", T("Draf amandemen dibuat"), "Merujuk ke " + cur.name);
          settle(r);
        });
      });
    }

    /** Run a transition; unsaved edits are saved first, as Ajukan does. values: what its dialog collected. */
    function runTransition(t, values) {
      run("transition:" + t.name, function () {
        var cur = recRef.current;
        var first = !cur.name || dirtyRef.current ? persist().then(function (res) { return res.rec; }) : Promise.resolve(cur);
        return first.then(function (s) {
          return ctx.api.transition(m, s.name, t.name, values || {});
        }).then(function (res) {
          setTdlg(null);
          var r = res.record ? accept(res.record) : recRef.current;
          if (res.approval) {
            ctx.toast("info", T("Menunggu persetujuan"), L(t.label) + " " + (isDraftName(r.name) ? "ini" : r.name) + " menunggu persetujuan.");
            settle(r, { approval: res.approval });
            return;
          }
          ctx.toast("ok", L(t.label) + " berhasil", label + " " + (isDraftName(r.name) ? "ini" : r.name) + " sekarang di tahap " + RA.stateLabel(mm, r[wf.field]) + ".");
          settle(r);
        });
      });
    }

    /** A transition button: with fields it opens the dialog, else it runs at once. */
    function startTransition(t) {
      if (busyRef.current) return;
      var d = RA.transitionDialog(t);
      if (!d.fields.length) { runTransition(t, {}); return; }
      var vals = {};
      d.fields.forEach(function (n) { if (recRef.current && recRef.current[n] != null) vals[n] = recRef.current[n]; });
      setTdlg({ t: t, values: vals, errors: {} });
    }

    function sendTransitionDialog() {
      if (busyRef.current || !tdlg) return;
      var req = RA.transitionRequest(tdlg.t, tdlg.values);
      if (req.errors) { setTdlg(Object.assign({}, tdlg, { errors: req.errors })); return; }
      runTransition(tdlg.t, req.body.values);
    }

    function runAction(a) {
      run("action:" + a.name, function () {
        var cur = recRef.current;
        return ctx.api.action(m, cur.name, a.name).then(function (res) {
          res = res || {};
          if (res.approval) {
            if (res.record && res.record.name === cur.name) accept(res.record);
            ctx.toast("info", T("Menunggu persetujuan"), L(a.label) + " menunggu persetujuan.");
            settle(recRef.current, { approval: res.approval });
            return;
          }
          if (res.queued) { ctx.toast("info", T("Diproses di latar belakang"), L(a.label) + " berjalan; hasilnya muncul di data ini setelah selesai."); return; }
          if (res.waiting_call) { // a flow action whose call has not answered in time (contract 0139 §5)
            if (res.record && res.record.name === cur.name) accept(res.record);
            ctx.toast("info", T("Masih menunggu jawaban"), T("{label} masih menunggu jawaban layanan luar. Hasilnya muncul di data ini setelah datang.", { label: L(a.label) }));
            return;
          }
          ctx.toast("ok", res.message || L(a.label) + " selesai");
          if (res.record && res.record.name === cur.name) accept(res.record);
          if (res.open && res.open.model && res.open.name) ctx.navigate("#/r/" + res.open.model + "/" + enc(res.open.name));
        });
      });
    }

    /** A form_button script's button (contract 0108, #365): run it; with call or action, call that with its answer
     *  (the person's session, never the Worker's) and run it again with ctx.reply, or ctx.error when refused. */
    function pressButton(s) {
      var b = s.button || {};
      function failed(res) {
        var why = res.undecided ? T("Skrip butuh data yang belum ada di perangkat ini. Coba lagi saat online.")
          : res.error && res.error.kind === "limit" ? T("Skrip berhenti karena melewati batas ({kind}).", { kind: res.error.message })
            : res.error ? res.error.message : "";
        ctx.toast("warn", T("{name} tidak bisa dijalankan", { name: L(b.label) || s.name }), why);
      }
      run("script:" + s.name, function () {
        var gen = genRef.current;
        return runFormScript(s, recRef.current, { phase: "press" }).then(function (res) {
          if (!res.ok) { failed(res); return null; }
          applyRun(s, res, gen);
          if (!b.call && !b.action) return null;
          var body = res.result == null ? {} : JSON.parse(res.result);
          if (body === false) return null; // the handler said no
          var cur = recRef.current;
          var send = b.call ? ctx.api.callScript(b.call, body) : ctx.api.action(m, cur.name, b.action);
          return send.then(function (reply) { return { reply: reply === undefined ? null : reply }; }, function (e) {
            if (e && e.status === 401) throw e;
            return { error: { status: e ? e.status : 0, code: e ? e.code : "network", message: e ? e.message : "" } };
          }).then(function (r) {
            if (b.action && r.reply && r.reply.record && r.reply.record.name === cur.name) accept(r.reply.record);
            var gen2 = genRef.current;
            return runFormScript(s, recRef.current, Object.assign({ phase: "reply" }, r)).then(function (res2) {
              if (res2.ok) applyRun(s, res2, gen2); else failed(res2);
            });
          });
        });
      });
    }

    /* ---------------------------------------------------------------- states before the record */
    function back() { ctx.navigate("#/r/" + m); }
    if (loadErr) {
      if (loadErr.status === 403) return h(RA.ForbiddenState, { what: label });
      if (loadErr.status === 401) return h("div", { className: "ap-splash" }, h(R.Spinner, { size: "lg", label: T("Menunggu masuk") }));
      if (loadErr.status === 404) {
        var toTrash = mm.trash && ctx.features && ctx.features.trash ? h(R.Button, { key: "t", variant: "quiet", onClick: function () { ctx.navigate("#/sampah"); } }, T("Cari di Sampah")) : null;
        return h("div", { className: "rk-shell-content" }, h(R.EmptyState, { title: label + " " + routeName + " tidak ditemukan",
          actions: toTrash ? [h(R.Button, { key: "l", onClick: back }, "Ke daftar " + lower(label)), toTrash] : h(R.Button, { onClick: back }, "Ke daftar " + lower(label)) },
          mm.trash ? T("Mungkin sudah dihapus (lihat Sampah), atau alamatnya salah.") : T("Mungkin sudah dihapus, atau alamatnya salah.")));
      }
      return h("div", { className: "rk-shell-content" }, h(R.Alert, { tone: "bad", title: label + " tidak bisa dimuat",
        actions: h(R.Button, { onClick: function () { setRetry(retry + 1); } }, T("Coba lagi")) }, loadErr.status === 0 ? T("Server tidak terjangkau.") : loadErr.message));
    }
    if (!rec) {
      return h(React.Fragment, null, h(R.PageHeader, { title: label }),
        h("div", { className: "rk-shell-content" }, h(R.Skeleton, { variant: "card", height: 220 }), h("span", { className: "rk-sr", role: "status" }, T("Memuat…"))));
    }

    /* ---------------------------------------------------------------- the form */
    var isNew = !rec.name || (single && unsaved);
    var sub = !!mm.is_submittable;
    var status = sub ? rec.status || eng.status(m, rec) : null;
    var docstatus = Number(rec.docstatus || 0);
    var bannerOn = !isNew && typeof RA.ApprovalBanner === "function" && !!((ctx.features && ctx.features.approvals) || approval);
    var verbs = RA.waitingVerbs ? RA.waitingVerbs(mm, rec) : ["submit"];
    // a transition held for approval waits under the verb "transition:<name>" (contract 0107 §5)
    if (wf) verbs = verbs.concat(transitions.map(function (t) { return "transition:" + t.name; }));
    var own = approval && verbs.indexOf(approval.verb || "submit") >= 0 ? approval : null; // the 202 we just had, if it still applies
    var held = bannerOn && pend ? RA.pendingFor(pend, verbs) : own ? [own] : [];
    var heldVerbs = held.map(function (x) { return x.verb || "submit"; });
    var waiting = held.length > 0;
    // Workflow (contract 0107 §7): the fields the stage locks for this caller. A hint only: the server refuses what the
    // state does not allow and its message shows. A new record locks just the state field.
    var lockSet = null, wfState = null;
    if (wf) {
      wfState = RA.stateOf(mm, rec);
      lockSet = isNew ? new Set([wf.field]) : RA.lockedFields(mm, rec, ctx.me && ctx.me.roles, ctx.me ? [ctx.me.email, ctx.me.id] : []);
    }
    // a submitted stage may leave fields open (editable): then the form is not read only as a whole
    var wfEdit = !!lockSet && sub && docstatus === 1 && !isNew && allowed("write") && !ctx.readOnly && !(!bannerOn && !!own) &&
      mm.fields.some(function (f) { return !lockSet.has(f.name) && !f.compute && !f.read_only; });
    var locked = (sub && docstatus !== 0 && !wfEdit) || (!bannerOn && !!own);
    var ro = locked || !allowed(isNew ? "create" : "write") || !!ctx.readOnly;
    var lockText = own && !bannerOn ? T("Menunggu persetujuan, isi tidak bisa diubah.") : docstatus === 2 ? T("Dibatalkan. Buat amandemen untuk mengoreksi.") : T("Sudah diajukan, baris tidak bisa diubah.");

    function visible(f) {
      if (fx.hidden[f.name]) return false; // form.hide (contract 0108): a script may only hide
      if (!f.depends_on) return true;
      try { return !!eng.evaluate(f.depends_on, eng.scopeFor(m, rec)); } catch (e) { return true; }
    }
    // required_if and read_only_if (contract 0111 §5, §6) in the browser: a hint, the kernel decides. An expression the
    // browser's evaluator cannot read shows nothing here (the kernel fails closed and says so on the save).
    function holds(expr, r) {
      try { return !!eng.evaluate(expr, eng.scopeFor(m, r)); } catch (e) { return false; }
    }
    function requiredNow(f) { return !!f.required || !!fx.required[f.name] || (!!f.required_if && holds(f.required_if, rec)); }
    // read_only_if reads the record as the kernel last answered it, so it locks exactly what the kernel would refuse
    function lockedNow(f) { return !isNew && !!stored && !!f.read_only_if && f.type !== "table" && holds(f.read_only_if, stored); }

    // The browser's preview of the checks on a field (pattern, lengths, bounds, required_if) and of the save rules,
    // shown under fields the user changed (required_if also after a save was tried).
    var hints = {};
    if (!ro) {
      mm.fields.forEach(function (f) {
        if (f.type === "table" || f.type === "heading" || f.compute || f.read_only || lockedNow(f)) return;
        var v = rec[f.name];
        if ((f.required_if || fx.required[f.name]) && !f.required && (touched[f.name] || tried) && RA.valueMissing(v) && requiredNow(f)) { hints[f.name] = RA.checkMessage(f, "required"); return; }
        if (!touched[f.name] || !RA.fieldIssues) return;
        var iss = RA.fieldIssues(f, v);
        if (iss.length) hints[f.name] = iss[0].message;
      });
    }
    if (dirty && !ro) {
      eng.runRules(m, rec, "save").forEach(function (x) {
        if (x.level !== "error") return;
        var fname = eng.field(m, x.name) ? x.name : ruleField(mm, x.name);
        if (fname && touched[fname] && !hints[fname]) hints[fname] = x.message;
      });
    }

    var layout = (mm.views && mm.views.form && mm.views.form.layout) || [{ section: null, fields: mm.fields.filter(function (f) { return !f.compute && !(f.hidden && !(f.required && f["default"] == null)); }).map(function (f) { return f.name; }) }];
    var placed = {};
    layout.forEach(function (s) { (s.columns ? [].concat.apply([], s.columns) : s.fields || []).forEach(function (n) { placed[n] = 1; }); });
    // hidden: true fields are kept out of the form, so they do not land in "Lainnya" either (mobile P7, M8), except a
    // required one with no default: nobody could fill it otherwise and the save would be refused
    var extra = mm.fields.filter(function (f) { return !placed[f.name] && !f.compute && !f.read_only && !(f.hidden && !(f.required && f["default"] == null)) && f.type !== "percent"; }).map(function (f) { return f.name; });
    if (extra.length) layout = layout.concat([{ section: { id: "Lainnya" }, fields: extra }]);

    var tabs = formTabs(layout);
    // Riwayat (contract 0101 §9): a saved record of a tracked model gets the tab after the form's own ("Rincian" alone
    // when the form has none)
    var histOn = !isNew && mm.track_changes !== false && !mm.virtual && !!RA.RecordHistory && !!(ctx.api && ctx.api.versions);
    // Linimasa (contract 0105 §7): every saved record, tracked or not (comments, approvals, files, notices)
    var tlOn = !isNew && !mm.virtual && !!RA.RecordTimeline && !!(ctx.api && ctx.api.timeline); // a virtual record keeps nothing (0157)
    tabs = withRecordTabs(tabs, layout, { timeline: tlOn, history: histOn });
    var activeTab = tabs.filter(function (t) { return t.value === tab; })[0] || tabs[0] || null;
    var onTimeline = !!activeTab && activeTab.value === TIMELINE_TAB;
    var onHistory = (!!activeTab && activeTab.value === HISTORY_TAB) || onTimeline;
    function onTab(i) { return !activeTab || activeTab.sections.indexOf(i) >= 0; }
    function namesOf(s) { return s.columns ? [].concat.apply([], s.columns) : s.fields || []; }
    function srvErrIn(i) { return namesOf(layout[i]).some(function (n) { return srvErr.fields[n]; }); }

    // Fields the user can see and fix now: an error on a field elsewhere (another tab, read only) goes to the summary.
    var shown = {};
    layout.forEach(function (s, i) {
      if (!onTab(i)) return;
      namesOf(s).forEach(function (n) {
        var f = eng.field(m, n);
        if (f && visible(f) && !ro && !f.compute && !f.read_only && !lockedNow(f)) shown[n] = 1;
      });
    });
    var summary = srvErr.rest.slice();
    Object.keys(srvErr.fields).forEach(function (n) { if (!shown[n]) summary.push(srvErr.fields[n]); });
    // form scripts (contract 0108, #365): what form.* may touch, and their checks' errors once something changed
    var scriptNotes = [];
    if (scripts.length) {
      shapeRef.current = FSA.formShape(mm, { readOnly: ro, locked: function (n) {
        var f = eng.field(m, n);
        return (!!lockSet && lockSet.has(n)) || (!!f && lockedNow(f)) || !!fx.readonly[n];
      } });
      if ((dirty || tried) && !ro) {
        var sh = scriptHints(scriptOut, shown, hints);
        Object.keys(sh.hints).forEach(function (k) { hints[k] = sh.hints[k]; });
        scriptNotes = sh.rest;
      }
    }

    function fieldEl(n) {
      var f = eng.field(m, n);
      if (!f || !visible(f)) return null;
      var wfLocked = !!lockSet && lockSet.has(n) && !f.compute && !f.read_only;
      var condLocked = !ro && !wfLocked && (lockedNow(f) || !!fx.readonly[n]); // form.readonly narrows like read_only_if
      var fd = !f.required && (f.required_if || fx.required[n]) && requiredNow(f) ? Object.assign({}, f, { required: true }) : f;
      if (fx.options[n] && (f.type === "select" || f.type === "multiselect")) { // form.options: only fewer of the field's own options
        var keep = fx.options[n];
        fd = Object.assign({}, fd, { options: (f.options || []).filter(function (o) { return keep.indexOf(o && typeof o === "object" ? o.value : o) >= 0; }) });
      }
      return h(RA.FieldEditor, { key: n, ctx: ctx, model: m, field: fd, rec: rec, saved: !isNew, readOnly: ro || wfLocked || condLocked, lockText: wfLocked ? RA.lockText(mm, rec) : lockText,
        lockNote: condLocked ? T("Tidak bisa diubah saat ini") : wfLocked && !isNew && n !== wf.field ? RA.lockText(mm, rec) : undefined,
        error: srvErr.fields[n], hint: hints[n], onChange: change });
    }
    /** One cell of the two-column grid: child tables and long text take the whole row. */
    function cell(n) {
      var el = fieldEl(n), f = eng.field(m, n);
      if (!el) return null;
      return h("div", { key: n, className: SPAN[f.type] ? "ap-span" : undefined }, el);
    }

    var hiddenBlank = 0;
    /* A long form (more than three sections) keeps its optional sections folded while they are empty (desain v3): the
     * title, what the section holds in a few words, and "Tampilkan". When a section folds: sectionFold above. */
    function foldInfo(i) {
      var fs = namesOf(layout[i]).map(function (n) { return eng.field(m, n); }).filter(function (f) { return f && visible(f); });
      if (!fs.length) return null;
      var fold = sectionFold(fs, i, layout.length, ro, function (f) { return srvErr.fields[f.name]; },
        function (f) { return !f.compute && !f.read_only && !blankValue(f, rec[f.name]) && (touched[f.name] || !isNew); });
      var filled = fs.filter(function (f) { return f.type !== "table" && !blankValue(f, rec[f.name]); });
      var text = filled.length ? filled.slice(0, 2).map(function (f) { return L(f.label) + " " + RA.fieldPlain(ctx, RA.dynLink ? RA.dynLink((ctx.meta && ctx.meta.models) || {}, mm, f, rec) : f, rec[f.name]); }).join(", ") : T("Belum diisi");
      return { foldable: fold.foldable, keepOpen: fold.keepOpen, text: text };
    }
    function section(i) {
      var s = layout[i], title = L(s.section) || T("Rincian"), body;
      var fi = foldInfo(i);
      if (fi && fi.foldable) {
        // the person's own choice first; without one, folded while the section is empty (an error always opens it)
        var folded = secOpen[i] === true ? false : secOpen[i] === false ? !srvErrIn(i) : !fi.keepOpen;
        var head = h("div", { className: "ap-docsec-fold" }, h("h2", { className: "ap-docsec-t" }, title),
          h("span", { className: "ap-docsec-sum" }, folded ? fi.text : ""),
          h(R.Button, { "aria-expanded": folded ? "false" : "true", "aria-label": (folded ? "Tampilkan " : "Sembunyikan ") + lower(title),
            onClick: function () { var n = Object.assign({}, secOpen); n[i] = folded; setSecOpen(n); } }, folded ? T("Tampilkan") : T("Sembunyikan")));
        if (folded) return h("section", { key: i, className: "ap-docsec folded" }, head);
        return h("section", { key: i, className: "ap-docsec" }, head, h("div", { className: "ap-docgrid" }, s.columns
          ? s.columns.map(function (col, j) { return h("div", { key: j, className: "pv-col" }, col.map(fieldEl)); })
          : (s.fields || []).map(cell)));
      }
      if (ro) {
        var fs = namesOf(s).map(function (n) { return eng.field(m, n); }).filter(function (f) { return f && visible(f); });
        // a read-only document says what it holds: empty and zero fields wait behind "Tampilkan kolom kosong"
        if (!showEmpty && !isNew) {
          var kept = fs.filter(function (f) { return !blankValue(f, rec[f.name]); });
          hiddenBlank += fs.length - kept.length;
          fs = kept;
        }
        if (!fs.length) return null;
        var flat = fs.filter(function (f) { return f.type !== "table"; }), grids = fs.filter(function (f) { return f.type === "table"; });
        // a heading (contract 0111 §4) splits the list: an h3, then its own description list
        var chunks = [{ head: null, fields: [] }];
        namesOf(s).forEach(function (n) {
          var f = eng.field(m, n);
          if (f && f.type === "heading" && visible(f)) chunks.push({ head: f, fields: [] });
          else if (f && flat.indexOf(f) >= 0) chunks[chunks.length - 1].fields.push(f);
        });
        chunks = chunks.filter(function (c) { return c.fields.length; });
        body = h(React.Fragment, null,
          // a valid description list (dl > div > dt + dd): two columns from 900px, long text across both
          chunks.map(function (c, ci) {
            return h(React.Fragment, { key: ci }, c.head ? h(RA.FieldEditor, { ctx: ctx, model: m, field: c.head, rec: rec, readOnly: true, onChange: change }) : null,
              h("dl", { className: "ap-ro-list" }, c.fields.map(function (f) {
                return h("div", { key: f.name, className: WIDE_RO[f.type] ? "wide" : undefined }, h("dt", null, L(f.label)),
                  h("dd", null, f.type === "select" && f.chip && rec[f.name] ? RA.cellFor(m, f.name, rec, ctx) : RA.fieldText(ctx, RA.dynLink ? RA.dynLink((ctx.meta && ctx.meta.models) || {}, mm, f, rec) : f, rec[f.name])));
              })));
          }),
          grids.map(function (f) { return h("div", { key: f.name, className: flat.length ? "ap-ro-grid" : undefined }, fieldEl(f.name)); }));
      } else {
        body = h("div", { className: "ap-docgrid" }, s.columns
          ? s.columns.map(function (col, j) { return h("div", { key: j, className: "pv-col" }, col.map(fieldEl)); })
          : (s.fields || []).map(cell));
      }
      return h("section", { key: i, className: "ap-docsec" }, h("h2", { className: "ap-docsec-t" }, title), body);
    }

    /* header: app / model, the document number, status pill, actions */
    var titleText = eng.title(m, rec);
    var title = single ? label : isNew ? (rec.amended_from ? "Amandemen " + rec.amended_from : label + " baru") : sub ? (isDraftName(rec.name) ? titleText || "Draf " + lower(label) : rec.name) : titleText || rec.name;
    var crumbs = [], appName = appLabel(ctx.meta, mm);
    if (appName) crumbs.push({ label: appName });
    crumbs.push({ label: label, onClick: back });
    var pills = [
      wfState ? h(R.Lozenge, { key: "wf", tone: Number(wfState.docstatus) === 1 ? "ok" : Number(wfState.docstatus) === 2 ? "bad" : "info", title: T("Tahap") }, L(wfState.label) || wfState.name) : null,
      waiting ? h(R.Lozenge, { key: "s", tone: "warn" }, T("Menunggu persetujuan")) : status ? h(R.StatusChip, { key: "s", status: status }) : null,
      dirty ? h("span", { key: "d", className: "pv-unsaved" }, T("Belum disimpan")) : null
    ];

    function btn(key, text, o) {
      return h(R.Button, Object.assign({ key: key, disabled: !!busy, loading: busy === key }, o), text);
    }
    // The one primary verb is a button; the other lifecycle steps and the model's actions sit in the ⋯ menu.
    var acts = [], more = [];
    // the model's actions that pick keeps, allowed on the record and not held, in the ⋯ menu (saved changes first)
    function offerActions(pick) {
      var offered = (mm.actions || []).filter(function (a) { return pick(a) && eng.actionAllowed(m, rec, a) && heldVerbs.indexOf(a.name) < 0; });
      if (offered.length && dirty) more.push({ heading: T("Simpan dulu perubahanmu") });
      offered.forEach(function (a) {
        more.push({ label: L(a.label), icon: a.icon, disabled: dirty, onSelect: function () { runAction(a); } });
      });
    }
    var shownTransitions = !wf || isNew || ctx.readOnly || (own && !bannerOn) || docstatus === 2 ? [] :
      transitions.filter(function (t) { return heldVerbs.indexOf("transition:" + t.name) < 0; });
    if (ctx.readOnly) {
      // preview: nothing is written. Offline (a device copy, or no connection): say why there is nothing to press.
      if (ctx.offline && !isNew) acts.push(btn("offline", T("Simpan saat online"), { icon: "offline", onClick: function () {
        ctx.toast("info", T("Belum ada koneksi"), T("Data ini dari salinan di perangkatmu. Mengubah dan mengajukan bisa lagi begitu tersambung."));
      } }));
    }
    else if (sub) {
      if (own && !bannerOn) { /* waiting, read-only: no buttons */ }
      else if (docstatus === 0) {
        // While a request is pending, submitting the unchanged draft again would only ask again: Ajukan returns once it changes.
        var canSubmit = allowed("submit") && (heldVerbs.indexOf("submit") < 0 || dirty);
        // a workflow moves the document on by its own transitions: no plain Ajukan
        if (wf) canSubmit = false;
        // a draft offers the model's flow actions (contract 0139 §5): a flow that asks a connector before the submit
        if (!isNew) offerActions(function (a) { return !!a.flow; });
        if (allowed(isNew ? "create" : "write")) acts.push(btn("save", T("Simpan draf"), { variant: canSubmit || (wf && shownTransitions.length) ? undefined : "primary", onClick: save }));
        if (canSubmit) acts.push(btn("submit", T("Ajukan"), { variant: "primary", icon: "check", onClick: function () { submit(false); } }));
      } else if (docstatus === 1) {
        if (wfEdit) acts.push(btn("save", T("Simpan"), { variant: shownTransitions.length ? undefined : "primary", icon: "check", onClick: save }));
        if (!wf && allowed("cancel") && heldVerbs.indexOf("cancel") < 0) more.push({ label: T("Batalkan"), icon: "close", danger: true, onSelect: function () { if (!busyRef.current) setConfirmCancel(true); } });
      } else if (allowed("amend")) {
        acts.push(btn("amend", T("Amandemen"), { variant: "primary", icon: "amend", onClick: amend }));
      }
    } else {
      if (!isNew) offerActions(function () { return true; });
      if (allowed(isNew ? "create" : "write")) acts.push(btn("save", T("Simpan"), { variant: shownTransitions.length ? undefined : "primary", icon: "check", onClick: save }));
    }
    // the workflow's transitions, one button each: the primary one beside the save button, the rest in the ⋯ menu
    if (shownTransitions.length) {
      var tb = RA.transitionButtons(shownTransitions);
      var tkey = function (t) { return "transition:" + t.name; };
      acts.push(btn(tkey(tb.primary), L(tb.primary.label), { variant: "primary", title: tb.primary.held ? T("Perlu persetujuan") : undefined,
        onClick: function () { startTransition(tb.primary); } }));
      tb.more.forEach(function (t) {
        more.push({ label: L(t.label), disabled: !!busy, onSelect: function () { startTransition(t); } });
      });
    }
    // Ganti nama: a model with allow_rename, for who may rename (contract 0124 §7); not with unsaved edits
    if (renameOffered(mm, can, isNew, ctx.readOnly) && ctx.api.rename && !(sub && own && !bannerOn)) {
      more.push({ label: T("Ganti nama"), icon: "edit", disabled: dirty || !!busy, onSelect: function () { if (!busyRef.current) setRdlg({ value: rec.name, merge: false, error: "" }); } });
    }
    // Ulangi (contract 0144 §10): a saved submittable record that is not cancelled; Ingatkan saya (contract 0145 §10): any
    // saved record. Not while previewing or offline.
    if (!ctx.readOnly && !isNew && !single && ctx.features && ctx.features.repeats && RA.RepeatDialog && sub && docstatus !== 2 && allowed("create")) {
      more.push({ label: T("Ulangi…"), icon: "repeat", onSelect: function () { setSchedDlg("repeat"); } });
    }
    if (!ctx.readOnly && !isNew && !single && ctx.features && ctx.features.reminders && RA.ReminderDialog) {
      more.push({ label: T("Ingatkan saya…"), icon: "bell", onSelect: function () { setSchedDlg("remind"); } });
    }
    // Catat permintaan data pribadi (contract 0128 §9): the owner, on a record of a model with personal fields
    if (!ctx.readOnly && !isNew && ctx.features && ctx.features.dataRequests && RA.dataRequestSubject && RA.dataRequestSubject(ctx.meta, m)) {
      more.push({ label: T("Catat permintaan data pribadi"), icon: "shield", onSelect: function () { ctx.navigate("#/permintaan-data/baru/" + enc(m) + "/" + enc(rec.name)); } });
    }
    // Hapus: a saved record that is not submitted, for who may delete it; never while its request waits
    if (!ctx.readOnly && !isNew && allowed("delete") && ctx.api.remove && !(sub && docstatus === 1) && !(sub && own && !bannerOn)) {
      more.push({ label: T("Hapus"), icon: "delete", danger: true, onSelect: function () { if (!busyRef.current) setConfirmDel(true); } });
    }
    // form_button scripts (contract 0108, #365): one button each, left of the form's own; a call or an action needs a
    // connection, an action a saved record without unsaved edits
    var scriptBtns = scripts.filter(function (s) {
      return s.on === "form_button" && s.button && !(ctx.readOnly && (s.button.call || s.button.action)) && !(s.button.action && isNew);
    }).map(function (s) {
      var held = !!s.button.action && dirty;
      return btn("script:" + s.name, L(s.button.label) || s.name, { icon: s.button.icon || undefined, disabled: !!busy || held,
        title: held ? T("Simpan dulu perubahanmu") : undefined, onClick: function () { pressButton(s); } });
    });
    acts = scriptBtns.concat(acts);
    // the chords press exactly these buttons, and say so to assistive technology (contract 0147 §2)
    var hasAct = function (k) { return acts.some(function (a) { return a && a.key === k; }); };
    keysRef.current = { save: hasAct("save") && !busy ? save : null, submit: hasAct("submit") && !busy ? function () { submit(false); } : null };
    acts = acts.map(function (a) {
      if (a && a.key === "save") return React.cloneElement(a, { "aria-keyshortcuts": "Control+S Meta+S" });
      if (a && a.key === "submit") return React.cloneElement(a, { "aria-keyshortcuts": "Control+Enter Meta+Enter" });
      return a;
    });
    if (more.length) acts.unshift(h(MoreMenu, { key: "more", items: more, disabled: !!busy }));

    var lockNote = locked && !(own && !bannerOn) ? h("div", { className: "rk-doc-lock" }, h(R.Icon, { name: "lock" }),
      // cancel and amend are only offered to who may do them; anyone else (an employee reading their own slip,
      // contract 0074) is told whom to ask
      docstatus === 1 ? (allowed("cancel") ? T("Sudah diajukan, isi tidak bisa diubah. Batalkan lalu buat amandemen untuk mengoreksi.") : T("Sudah final. Ada yang salah? Hubungi yang mengurusnya."))
        : allowed("amend") ? "Dibatalkan. Datanya tetap tersimpan; buat amandemen untuk mengoreksi." : T("Dibatalkan. Datanya tetap tersimpan.")) : null;

    /* the side panel: info, attachments, approvals, print */
    var API = global.RangkaAppAPI;
    function infoBody() {
      var day = API ? API.tanggal : function (x) { return String(x || "").slice(0, 10); };
      var rows = [];
      if (!isNew && title !== rec.name && !isDraftName(rec.name)) rows.push([T("Nomor"), rec.name]);
      if (rec.amended_from) rows.push([T("Amandemen dari"), h("a", { href: "#/r/" + m + "/" + enc(rec.amended_from) }, rec.amended_from)]);
      if (rec.created_by || rec.created_at) rows.push([T("Dibuat"), [writerText(rec.created_by), day(rec.created_at)].filter(Boolean).join(" · ")]);
      if (rec.modified_at) rows.push([T("Diubah"), day(rec.modified_at)]);
      if (isNew) rows.push([T("Status"), T("Belum disimpan")]);
      var ls = sub ? lifecycleSteps(status) : null;
      return h(React.Fragment, null,
        ls ? h(R.Steps, { size: "small", label: T("Tahapan dokumen"), current: ls.current, status: ls.status, items: ls.items }) : null,
        rows.length ? h("dl", { className: "ap-docinfo" }, rows.map(function (r) { return h("div", { key: r[0] }, h("dt", null, r[0]), h("dd", null, r[1])); })) : null);
    }
    var feats = Object.assign({}, ctx.features || {}, { approvals: bannerOn });
    if (!RA.Attachments || filesOff) feats.attachments = false;
    feats.links = !linksOff && !isNew && !!ctx.api.links && !ctx.readOnly;
    if (!RA.Comments) feats.comments = false;
    if (!RA.Assignments) feats.tasks = false;
    if (!RA.RepeatSection || ctx.readOnly) feats.repeats = false;
    if (!RA.ReminderSection || ctx.readOnly) feats.reminders = false;
    if (!RA.RecordShares) feats.follow = false;
    if (RA.virtualFeatures) feats = RA.virtualFeatures(mm, feats); // contract 0157 §7: nothing kept per virtual record
    var prints = RA.DocTools && API ? API.printFormats(ctx.meta, m) : [];
    // a settings record not saved yet has no files, comments or print-outs: the panel sees it as unsaved (contract 0112 §5)
    var panel = docPanelSections(single && unsaved ? Object.assign({}, rec, { name: "" }) : rec, feats, Object.assign({}, mm, { prints: prints })).map(function (s) {
      var content = s.id === "info" ? infoBody()
        // Files belong to a saved record: never on /new.
        : s.id === "attachments" ? h(RA.Attachments, { key: "att:" + rec.name, model: m, name: rec.name, record: rec, panel: true,
            onOff: function () { setFilesOff(true); } })
        : s.id === "links" ? h(RelatedLinks, { key: "lk:" + rec.name + ":" + apRev, ctx: ctx, model: m, name: rec.name, onNone: function () { setLinksOff(true); } })
        : s.id === "comments" ? h(RA.Comments, { key: "cm:" + rec.name, model: m, name: rec.name })
        : s.id === "tasks" ? h(RA.Assignments, { key: "tk:" + rec.name, model: m, name: rec.name })
        : s.id === "repeat" ? h(RA.RepeatSection, { key: "rp:" + rec.name + ":" + schedRev, model: m, name: rec.name, onOpen: function () { setSchedDlg("repeat"); } })
        : s.id === "reminders" ? h(RA.ReminderSection, { key: "rm:" + rec.name + ":" + schedRev, model: m, name: rec.name, onOpen: function () { setSchedDlg("remind"); } })
        : s.id === "share" ? h(RA.RecordShares, { key: "sh:" + rec.name, model: m, name: rec.name, onMine: setShareMine })
        : s.id === "approvals" ? h(RA.ApprovalBanner, { model: m, name: rec.name, rev: apRev, verbs: verbs, editable: !ro, panel: true, onPending: setPend, onDecided: afterDecision })
        : h("div", { className: "ap-docprint" }, h(RA.DocTools, { model: m, name: rec.name, record: rec }));
      return { id: s.id, title: s.title, content: content };
    });
    // While the document is being filled (desain v3): its total leads the side panel, with how many lines it counts
    if (!ro) {
      var totalF = ["grand_total", "net_total"].map(function (n) { return eng.field(m, n); }).filter(function (f) { return f && f.compute && f.type === "currency" && visible(f); })[0];
      var linesF = totalF ? mm.fields.filter(function (f) { return f.type === "table" && visible(f); })[0] : null;
      if (totalF) {
        var nRows = linesF ? (rec[linesF.name] || []).length : 0;
        panel.unshift({ id: "total", title: L(totalF.label), content: h("div", { className: "ap-doctotal" },
          h("b", null, API ? API.rupiah(Number(rec[totalF.name]) || 0) : String(rec[totalF.name] || 0)),
          linesF ? h("small", null, nRows ? nRows + " baris " + lower(L(linesF.label)) : "Belum ada " + lower(L(linesF.label))) : null) });
      }
    }
    var sectionEls = layout.map(function (s, i) { return onTab(i) ? section(i) : null; });

    /* the summary on top of a saved document: the amount that matters first, the state in words, print at hand */
    var sum = !isNew && sub ? docSummary(mm, rec, status, todayISO()) : null, sumEl = null;
    if (sum) {
      var day2 = API ? API.tanggal : function (x) { return String(x || "").slice(0, 10); };
      // a currency field is whole minor units of the base (API.rupiah); a money field is a decimal in its currency, also when
      // that is the base (contract 0159): in an IDR organisation both print as rupiah, exactly as before
      var baseC = API && API.base ? API.base().code : "IDR";
      var money = function (v, c, name) {
        if (!API) return String(v);
        var fd0 = name && eng.field(m, name), isMoney = fd0 && fd0.type === "money";
        return c && (c !== baseC || isMoney) && API.money ? API.money(v, c) : API.rupiah(Number(v) || 0);
      };
      var tf = mm.title_field && eng.field(m, mm.title_field), party = tf && rec[tf.name] ? RA.fieldText(ctx, tf, rec[tf.name]) : null;
      var lineText = summaryLine(sum.line, day2);
      var showTools = RA.DocTools && prints.length && docstatus === 1 && !(can.print === false);
      sumEl = h("section", { className: cx("ap-docsum", sum.line && sum.line.tone && "is-" + sum.line.tone), "aria-label": "Ringkasan " + lower(label) },
        h("div", { className: "ap-docsum-top" },
          h("div", { className: "ap-docsum-main" },
            party ? h("span", { className: "ap-docsum-party" }, party) : null,
            h("span", { className: "ap-docsum-l" }, sum.big.label),
            h("b", { className: "ap-docsum-big" }, money(sum.big.value, sum.big.currency, sum.big.name)),
            lineText ? h("span", { className: cx("ap-docsum-line", sum.line.tone && "t-" + sum.line.tone) },
              sum.line.tone === "bad" ? h(R.Icon, { name: "warning" }) : null, lineText) : null),
          sum.facts.length ? h("dl", { className: "ap-docsum-kv" }, sum.facts.map(function (f) {
            return h("div", { key: f.name }, h("dt", null, f.label), h("dd", null, money(f.value, f.currency, f.name)));
          })) : null),
        sum.progress ? h("div", { className: "ap-docsum-bar", role: "img", "aria-label": Math.round(sum.progress * 100) + "% sudah dibayar" },
          h("i", { style: { width: (sum.progress * 100).toFixed(1) + "%" } })) : null,
        showTools ? h("div", { className: "ap-docsum-acts" }, h(RA.DocTools, { model: m, name: rec.name, record: rec, primary: true })) : null);
      if (showTools) panel = panel.filter(function (x) { return x.id !== "print"; });
    }

    var heldNote = own && !bannerOn ? h(R.Alert, { tone: "info", title: T("Menunggu persetujuan") }, label + " ini menunggu persetujuan. Isinya tidak bisa diubah sampai disetujui atau ditolak.") : null;

    var tabBar = tabs.length ? h(R.Tabs, { tabs: tabs.map(function (t) {
      var errs = 0;
      t.sections.forEach(function (i) { namesOf(layout[i]).forEach(function (n) { if (srvErr.fields[n]) errs++; }); });
      return { value: t.value, label: t.label, count: errs || undefined };
    }), value: activeTab.value, onChange: setTab }) : null;

    if (u.on) {
      var ubahActs = [
        h(R.Button, { key: "uf", icon: "add", disabled: u.busy, onClick: function () { setUbahDialog("field"); } }, T("Tambah kolom isian")),
        h(R.Button, { key: "up", icon: "edit", disabled: u.busy, onClick: function () { setUbahDialog("overrides"); } }, T("Atur kolom")), // contract 0126
        sub ? h(R.Button, { key: "ua", icon: "check", disabled: u.busy, onClick: function () { setUbahDialog("approval"); } }, T("Tambah persetujuan")) : null,
        h(R.Button, { key: "uo", icon: "spark", disabled: u.busy, onClick: function () { setUbahDialog("automation"); } }, T("Tambah otomasi")),
        (ctx.meta.messages || []).some(function (x) { return x.model === m; }) // contract 0116 §8
          ? h(R.Button, { key: "um", icon: "edit", disabled: u.busy, onClick: function () { setUbahDialog("message"); } }, T("Ubah pesan")) : null,
        RA.PrintDesigner && !mm.is_child // contract 0135 §6
          ? h(R.Button, { key: "upd", icon: "print", disabled: u.busy, onClick: function () { setUbahDialog("print"); } }, T("Desain cetakan")) : null].filter(Boolean);
      var dlgProps = { model: m, meta: ctx.meta, u: u, onClose: function () { setUbahDialog(null); } };
      return h(React.Fragment, null,
        h(R.PageHeader, { breadcrumbs: crumbs, onBack: back, title: title, status: pills, actions: ubahActs }),
        h("div", { className: "rk-shell-content" }, h(UbahFormLayout, { ctx: ctx, model: m, u: u })),
        ubahDialog === "field" ? h(RA.AddFieldDialog, dlgProps) : null,
        ubahDialog === "overrides" ? h(RA.FieldOverridesDialog, Object.assign({ api: ctx.api }, dlgProps)) : null,
        ubahDialog === "approval" ? h(RA.AddApprovalDialog, dlgProps) : null,
        ubahDialog === "automation" ? h(RA.AddAutomationDialog, dlgProps) : null,
        ubahDialog === "message" ? h(RA.MessageDialog, Object.assign({ api: ctx.api, record: routeName || "" }, dlgProps)) : null,
        ubahDialog === "print" ? h(RA.PrintDesigner, Object.assign({ api: ctx.api, record: routeName || "" }, dlgProps)) : null);
    }

    /** The dialog of a transition with fields: `require` ones are required, the rest are optional. */
    function transitionDialogEl() {
      var t = tdlg.t, d = RA.transitionDialog(t);
      var cancelB = h(R.Button, { key: "c", variant: "quiet", disabled: !!busy, onClick: function () { setTdlg(null); } }, T("Batal"));
      var okB = h(R.Button, { key: "o", variant: "primary", disabled: !!busy, loading: busy === "transition:" + t.name, onClick: sendTransitionDialog }, L(t.label));
      var dv = Object.assign({}, rec, tdlg.values);
      return h(R.Dialog, { title: L(t.label) + " " + (isDraftName(rec.name) ? lower(label) + " ini" : rec.name) + "?", onClose: function () { if (!busyRef.current) setTdlg(null); }, footer: [cancelB, okB] },
        h("div", { className: "ap-tdlg" },
          summary.length ? h(R.Alert, { tone: "bad", title: summary[0] }) : null,
          d.fields.map(function (n) {
            var f = eng.field(m, n);
            if (!f) return null;
            var fd = d.require.indexOf(n) >= 0 ? Object.assign({}, f, { required: true }) : f;
            return h(RA.FieldEditor, { key: n, ctx: ctx, model: m, field: fd, rec: dv, readOnly: false, error: tdlg.errors[n] || srvErr.fields[n],
              onChange: function (name, v) {
                var vals = Object.assign({}, tdlg.values), errs = Object.assign({}, tdlg.errors);
                vals[name] = v;
                delete errs[name];
                setTdlg(Object.assign({}, tdlg, { values: vals, errors: errs }));
              } });
          })));
    }

    return h(React.Fragment, null,
      h(R.PageHeader, { breadcrumbs: crumbs, onBack: back, title: title, status: pills, actions: acts, tabs: tabBar,
        subtitle: RA.virtualNote ? RA.virtualNote(mm) || undefined : undefined }), // contract 0157 §7
      h("div", { className: "rk-shell-content" },
        summary.length ? h(R.Alert, { tone: "bad", title: summary.length === 1 ? summary[0] : summary.length + " hal perlu diperbaiki" },
          summary.length > 1 ? h("ul", { className: "ap-errlist" }, summary.map(function (s, i) { return h("li", { key: i }, s); })) : null) : null,
        heldNote,
        // form scripts' messages (form.message) and the notes of their checks that have no field on screen
        Object.keys(fx.messages).length || scriptNotes.length ? h("div", { className: "ap-scriptmsgs", role: "status", "aria-live": "polite" },
          Object.keys(fx.messages).sort().map(function (k) { return h(R.Alert, { key: k, tone: fx.messages[k].tone, title: fx.messages[k].text }); }),
          scriptNotes.length ? h(R.Alert, { key: "__checks", tone: "bad", title: scriptNotes.length === 1 ? scriptNotes[0] : T("{n} hal perlu diperbaiki", { n: scriptNotes.length }) },
            scriptNotes.length > 1 ? h("ul", { className: "ap-errlist" }, scriptNotes.map(function (x, i) { return h("li", { key: i }, x); })) : null) : null) : null,
        // contract 0123 §4.2: reads of this model are recorded in the owner's audit log
        mm.sensitive === true && !isNew ? h("p", { className: "ap-muted ap-sensitive-note" }, h(R.Icon, { name: "shield" }), " " + RA.SENSITIVE_NOTE) : null,
        h("div", { className: "rk-docpage" },
          h("div", { className: "ap-docmain" },
            // follow and tags (contract 0151 §6) on a saved record
            feats.follow && RA.RecordBar && rec.name && !isNew && !(single && unsaved) ? h(RA.RecordBar, { key: "rb:" + rec.name, model: m, name: rec.name }) : null,
            sumEl,
            lockNote,
            // While a request is in flight every editor is disabled: an edit typed now would be replaced by the answer.
            onTimeline ? h(RA.RecordTimeline, { ctx: ctx, model: m, name: rec.name, rev: apRev,
              // a submit elsewhere numbered the draft: follow it to its number (the draft name is gone)
              onRenamed: function (to) { nextTab = { key: m + "/" + to, tab: TIMELINE_TAB }; ctx.navigate("#/r/" + m + "/" + enc(to)); } }) :
            onHistory ? h(RA.RecordHistory, { ctx: ctx, model: m, name: rec.name, rev: apRev }) :
            h("fieldset", { className: "ap-form-fields", disabled: !!busy, "aria-busy": busy ? "true" : undefined },
              sectionEls),
            !onHistory && (hiddenBlank || (ro && showEmpty)) ? h("div", { className: "ap-docempty" },
              h(R.Button, { variant: "quiet", size: "sm", onClick: function () { setShowEmpty(!showEmpty); } },
                showEmpty ? T("Sembunyikan kolom kosong") : "Tampilkan " + hiddenBlank + " kolom kosong")) : null),
          h(R.DocPanel, { sections: panel }))),
      warn ? h(R.Dialog, { variant: "confirm", icon: "warning", title: T("Tetap ajukan?"), confirmLabel: T("Tetap ajukan"), cancelLabel: T("Kembali"),
        onClose: closeWarn, onConfirm: function () { submit(true); } },
        h("ul", { className: "ap-errlist" }, warn.map(function (w, i) { return h("li", { key: i }, w.message); })),
        h("p", { className: "ap-muted" }, T("Persetujuanmu dicatat di riwayat dokumen."))) : null,
      tdlg ? transitionDialogEl() : null,
      rdlg ? renameDialogEl() : null,
      schedDlg === "repeat" && RA.RepeatDialog ? h(RA.RepeatDialog, { model: m, name: rec.name, record: rec, onClose: function () { setSchedDlg(null); },
        onSaved: function () { setSchedRev(function (x) { return x + 1; }); } }) : null,
      schedDlg === "remind" && RA.ReminderDialog ? h(RA.ReminderDialog, { model: m, name: rec.name, onClose: function () { setSchedDlg(null); },
        onSaved: function () { setSchedRev(function (x) { return x + 1; }); } }) : null,
      confirmCancel ? h(R.Dialog, { variant: "danger", icon: "warning", title: "Batalkan " + rec.name + "?", confirmLabel: T("Ya, batalkan"), cancelLabel: T("Kembali"),
        onClose: function () { setConfirmCancel(false); }, onConfirm: cancelDoc },
        T("Dokumen yang dibatalkan tetap tersimpan tapi tidak berlaku lagi. Untuk mengoreksi isinya, buat amandemen setelah ini.")) : null,
      confirmDel ? h(R.Dialog, { variant: "danger", icon: "warning", title: "Hapus " + (titleText || rec.name) + "?", confirmLabel: T("Ya, hapus"), cancelLabel: T("Kembali"),
        onClose: function () { setConfirmDel(false); }, onConfirm: removeDoc },
        mm.trash ? T("Data ini dipindahkan ke Sampah bersama baris dan lampirannya, dan bisa dipulihkan dari sana sebelum terhapus permanen.")
          : T("Data ini dihapus permanen dan tidak bisa dikembalikan.")) : null,
      blocked ? h(R.Dialog, { title: T("Belum bisa dihapus"), onClose: function () { setBlocked(null); },
        footer: [h(R.Button, { key: "c", variant: "primary", onClick: function () { setBlocked(null); } }, T("Mengerti"))] },
        h("p", { className: "ap-blocked-lead" }, (titleText || rec.name) + " masih ditautkan record lain. Lepaskan tautannya, batalkan dokumennya, atau biarkan data ini tetap ada."),
        h("ul", { className: "ap-blocked" }, blockerLines(blocked, rec.name).map(function (x, i) {
          return h("li", { key: i }, x.href ? h("a", { href: x.href, onClick: function () { setBlocked(null); } }, x.text) : h("span", { className: "ap-muted" }, x.text));
        }))) : null);
  }

  /** Terkait (contract 0106 §9): per linking model and field, how many records the person can see link this one, each
   *  opening that model's list filtered to them. onNone hides the section when nothing visible links it, or the kernel
   *  has no links route. */
  function RelatedLinks(p) {
    var ctx = p.ctx;
    var gs = useState(null), groups = gs[0], setGroups = gs[1];
    useEffect(function () {
      var dead = false;
      ctx.api.links(p.model, p.name).then(function (r) {
        if (dead) return;
        var d = (r && r.data) || [];
        setGroups(d);
        if (!d.length) p.onNone();
      }, function () { if (!dead) p.onNone(); });
      return function () { dead = true; };
    }, [p.model, p.name]);
    if (!groups) return h(R.Spinner, { size: "sm", label: T("Memuat yang terkait") });
    return h("ul", { className: "ap-links" }, groups.map(function (g) {
      return h("li", { key: g.model + "/" + g.field },
        h("a", { href: linkHref(g, "menautkan " + p.name) },
          h("span", { className: "ap-links-t" }, h("b", null, g.model_label || g.model), h("small", null, g.field_label || g.field)),
          h("span", { className: "ap-links-n" }, linkCount(g))));
    }));
  }

  /** The ⋯ button of the header and its menu of secondary steps and actions. */
  function MoreMenu(p) {
    var os = useState(false), open = os[0], setOpen = os[1];
    var wrap = useRef(null);
    useEffect(function () {
      if (!open) return undefined;
      function away(e) { if (wrap.current && !wrap.current.contains(e.target)) setOpen(false); }
      function esc(e) { if (e.key === "Escape") setOpen(false); }
      document.addEventListener("mousedown", away);
      document.addEventListener("keydown", esc);
      return function () { document.removeEventListener("mousedown", away); document.removeEventListener("keydown", esc); };
    }, [open]);
    useEffect(function () { if (p.disabled) setOpen(false); }, [p.disabled]);
    return h("span", { className: "ap-toolmenu", ref: wrap },
      h(R.IconButton, { icon: "more", label: T("Tindakan lain"), className: "ap-morebtn", disabled: p.disabled, "aria-haspopup": "menu",
        "aria-expanded": open ? "true" : "false", onClick: function () { setOpen(!open); } }),
      // the menu hangs from the button's right edge; when the button sits near the left (the header wraps on tablets
      // and phones) it opens to the right instead of running off the screen
      open ? h("div", { className: "ap-toolmenu-pop" + (wrap.current && wrap.current.getBoundingClientRect().right < 260 ? " left" : "") },
        h(R.Menu, { items: p.items, onClose: function () { setOpen(false); } })) : null);
  }

  /** The label of the app (or module) a model belongs to, for the breadcrumb; "" when meta does not say. */
  function appLabel(meta, mm) {
    var a = (mm && mm.app) || "";
    if (!a) return "";
    var unit = (meta.apps || []).concat(meta.modules || []).filter(function (x) { return x && x.name === a; })[0];
    return unit ? L(unit.title) || unit.name : "";
  }

  /* ---------------------------------------------------------------- Ubah: the form's layout as rows to reorder */
  /** The model's form layout (views.form.layout, else one section of every stored field). */
  function baseLayout(mm) {
    var l = mm.views && mm.views.form && mm.views.form.layout, seen = {};
    function once(names) { return names.filter(function (n) { if (seen[n]) return false; seen[n] = 1; return true; }); }
    // a field listed twice (an overlay's add on top of a layout that already has it) is edited once
    if (l && l.length) return l.map(function (sec) { return sec.columns ? Object.assign({}, sec, { columns: sec.columns.map(once) }) : Object.assign({}, sec, { fields: once(sec.fields || []) }); });
    return [{ section: { id: "Rincian" }, fields: (mm.fields || []).filter(function (f) { return !f.compute; }).map(function (f) { return f.name; }) }];
  }

  function UbahFormLayout(p) {
    var ctx = p.ctx, m = p.model, u = p.u, mm = ctx.meta.models[m], eng = ctx.eng;
    var layout = baseLayout(mm);
    var ds = useState(null), drag = ds[0], setDrag = ds[1];
    var os = useState(null), over = os[0], setOver = os[1];
    function save(next) { u.quiet(u.edit("custom/" + m + ".rk", function (ex) { return RA.opsFormLayout(m, next, ex); })); }
    function move(from, to) {
      if (from.s === to.s && (from.c || 0) === (to.c || 0) && from.i === to.i) return;
      save(RA.moveInLayout(layout, from, to));
    }
    function key(at) { return at.s + ":" + (at.c || 0) + ":" + at.i; }
    function rows(names, s, c) {
      return h("ol", { className: "ap-ubah-rows" }, names.map(function (n, i) {
        var at = { s: s, c: c, i: i }, f = eng.field(m, n);
        return h("li", { key: n, className: cx("ap-ubah-row", drag && key(drag) === key(at) && "dragging", over === key(at) && drag && key(drag) !== key(at) && "over"),
            "data-field": n, draggable: !u.busy,
            onDragStart: function (e) { try { e.dataTransfer.setData("text/plain", n); e.dataTransfer.effectAllowed = "move"; } catch (x) { /* some browsers refuse */ } setDrag(at); },
            onDragEnd: function () { setDrag(null); setOver(null); },
            onDragOver: function (e) { e.preventDefault(); setOver(key(at)); },
            onDrop: function (e) { e.preventDefault(); var from = drag; setDrag(null); setOver(null); if (from) move(from, at); } },
          h("span", { className: "ap-ubah-handle", "aria-hidden": "true" }, h(R.Icon, { name: "drag" })),
          h("span", { className: "ap-ubah-row-t" }, f ? L(f.label) || n : n, h("small", null, n)),
          h("span", { className: "ap-ubah-tools" },
            h(R.IconButton, { icon: "arrowup", label: T("Naik"), disabled: u.busy || i === 0, onClick: function () { move(at, { s: s, c: c, i: i - 1 }); } }),
            h(R.IconButton, { icon: "arrowdown", label: T("Turun"), disabled: u.busy || i === names.length - 1, onClick: function () { move(at, { s: s, c: c, i: i + 1 }); } })));
      }));
    }
    return h(React.Fragment, null,
      h(R.Alert, { tone: "info", title: T("Geser kolom isian untuk mengubah urutan formulir") }, T("Perubahan jadi change set dan langsung berlaku untuk semua orang.")),
      layout.map(function (sec, s) {
        return h(R.Card, { key: s, title: L(sec.section) || T("Rincian") },
          sec.columns ? h("div", { className: "rk-form-grid" }, sec.columns.map(function (col, c) { return h("div", { key: c, className: "pv-col" }, rows(col, s, c)); }))
            : rows(sec.fields || [], s, undefined));
      }));
  }

  RA.FormView = FormView;
})(window);
