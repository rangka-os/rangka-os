/* Rangka end-user app: server-backed list views (list, tree, kanban, calendar, Gantt, group-by, report).
 *
 * RangkaApp.ListView({model | route.model}) pages through GET /api/v1/r/<model> (q, filter, sort, limit, offset). A route
 * filter (#/r/<model>?filter=<cel>&ket=<text>, from Terkait, contract 0106 §9) is added to every query and shown with
 * "Hapus saringan". Search is
 * debounced 300 ms, the quick filters become one CEL clause per filter (`field in ['a','b']`, joined with ` && `), and
 * the page size is 20. The toolbar has search and quick filters, Urutkan, Kolom and the view switcher (Daftar, Papan
 * when the model has views.kanban or a writable select field with options, Kelompok, Laporan). The view, sort, columns,
 * group field and board field are kept per person in localStorage (rk.list.<org>.<model>, "terakhir dipakai", with the
 * id of the saved view picked last); in Ubah, Kolom also offers "Jadikan bawaan untuk semua" (a change set on
 * views.list.columns). The "Tampilan" picker before the view tabs is RangkaApp.ViewPicker (views.js, contract 0102):
 * saved views, personal and shared, loaded from GET /api/v1/views/<model>.
 * - Papan: views.kanban as written; without it (or when the person picks another field in "Papan: …", shown when there
 *   is more than one) a board on that select field, cards with the record title and two list columns.
 * - Kalender (calendar.js, contract 0118): when the model has views.calendar, or a visible date field and is no
 *   submittable document; the rows of the visible range (rangeClause and'ed with the list's filter, at most 500), mode
 *   Bulan/Minggu/Hari kept as prefs.cal.
 * - Gantt (gantt.js, contract 0118): when the model has views.gantt; every matching row (at most 500), lanes on
 *   prefs.lane (null: views.gantt.group_by, "": none) and the scale kept as prefs.scale. A saved Gantt view keeps the
 *   lane in group_by.
 * - Galeri (gallery.js, contract 0146): when the model has views.gallery and its image field is in the viewer's meta;
 *   the first 48 cards with the list's request, the next pages appended by the gallery itself. Urutkan, no Kolom.
 * - Saring (filterpanel.js, contract 0147 §1): the panel of top values and counts (prefs.side), its selections in the same
 *   fval as the quick filters, described by panelFilters so buildFilter and saved views carry them.
 * - Shortcuts (shortcuts.js, contract 0147 §2): n a new record, / the search box; every loaded page is remembered as the
 *   order j/k walk on the form.
 * - Daftar: a checkbox column; selected rows show the bulk bar (count, "Ajukan", "Ubah kolom", "Pilih semua n yang cocok"
 *   once the whole page is picked, and "Hapus pilihan"). "Ubah kolom" is RangkaApp.BulkEditDialog (bulkedit.js, contract 0119).
 * - "Ubah langsung" (Daftar and Laporan, kept in the list's preferences): list-editable cells of draft rows become
 *   RangkaApp.InlineCell, saved with the form's PATCH; the number links to the record and rows no longer open on click.
 * - Kelompok: group headers (count and the sums of the views.list number columns) from GET /api/v1/aggregate; opening
 *   a group lists its rows (`field == 'v'` added to the filter), 20 at a time with "Muat lagi". The "Lainnya" bucket
 *   past the 50 largest groups cannot be opened. Not offered while a change set is previewed (no preview aggregate).
 * - Laporan: the chosen columns for the current page and a footer "Total semua n baris" with the sums of every
 *   matching row (hidden in preview).
 * RangkaApp.Kanban({model, rows, onMoved}) PATCHes {<group_by>: value} when a card is dropped on another column (or picked
 * in the card's "Pindah ke…" select, for touch and keyboard); the card
 * moves at once and goes back when the kernel refuses (a 422 also toasts the first error and opens the record).
 * Under 490px (K-A8) Daftar and Kelompok rows are cards (RangkaApp.useNarrow): the counterparty and amount on top, the
 * number, date and status below (cardSlots picks them from the person's columns), no horizontal scroll.
 * RangkaApp.cellFor(model, field, rec) renders one list cell; RangkaApp.ForbiddenState({what}) is the "no access" screen
 * every view shows on a 403 permission_denied.
 *
 * Pure helpers (unit-tested in test/list.test.js): celQuote, inClause, buildFilter, sortParam, nextSort, parseSort,
 * listColumns, kanbanColumns, availableViews, boardFields, boardSpec, groupFields, laneFields, sumFields, mergeCheckGroups, groupFilter,
 * loadListPrefs, saveListPrefs, routePrefs, routeSaveable, cardSlots.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};
  var PAGE_SIZE = 20, BOARD_LIMIT = 200, CAL_LIMIT = 500, DEBOUNCE_MS = 300, OPEN_DELAY_MS = 1200;

  /* ================================================================ pure helpers */

  function L(v) { return RA.L ? RA.L(v) : (v && (v.id || v.en)) || (typeof v === "string" ? v : ""); }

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

  /** inClause("status", ["paid","draft"]) → "status in ['paid','draft']". */
  function inClause(field, values) { return field + " in [" + values.map(celQuote).join(", ") + "]"; }

  /** hasClause("tags", ["kopi"]) → "tags.has('kopi')", several → "tags.has_any(['kopi', 'promo'])": a multilink's filter
   *  (contract 0115 §4). */
  function hasClause(field, values) {
    return values.length === 1 ? field + ".has(" + celQuote(values[0]) + ")" : field + ".has_any([" + values.map(celQuote).join(", ") + "])";
  }

  /** Quick-filter selection → one CEL string. filters: [{key, field, multi}] (field defaults to key; multi: a multilink,
   *  matched with has/has_any); sel: {key: [values]}. */
  function buildFilter(sel, filters) {
    var parts = [];
    (filters || []).forEach(function (f) {
      var v = (sel || {})[f.key] || [];
      if (v.length) parts.push(f.multi ? hasClause(f.field || f.key, v) : inClause(f.field || f.key, v));
    });
    return parts.join(" && ");
  }

  /** {key, dir} → "key" or "-key" for the API. */
  function sortParam(s) { return s && s.key ? (s.dir === "desc" ? "-" : "") + s.key : undefined; }
  function parseSort(str) { return str ? { key: String(str).replace(/^-/, ""), dir: /^-/.test(str) ? "desc" : "asc" } : null; }
  /** Clicking a header: a new column starts ascending, the same column flips. */
  function nextSort(cur, key) { return cur && cur.key === key ? { key: key, dir: cur.dir === "asc" ? "desc" : "asc" } : { key: key, dir: "asc" }; }

  /** The kanban's columns in order: views.kanban.columns (an overlay's order; values left out are hidden), else every
   *  option of group_by. */
  function kanbanColumns(kb, gf) {
    var opts = (gf && gf.options) || [];
    if (!kb || !Array.isArray(kb.columns) || !kb.columns.length) return opts;
    return kb.columns.map(function (v) { return opts.filter(function (o) { return o.value === v; })[0]; }).filter(Boolean);
  }

  /** views.list.columns, else name + the in_list fields. */
  function listColumns(mm) {
    var v = (mm.views || {}).list || {};
    return v.columns && v.columns.length ? v.columns : ["name"].concat((mm.fields || []).filter(function (f) { return f.in_list; }).map(function (f) { return f.name; }));
  }

  /* ---------------------------------------------------------------- list views and per-person settings */
  var VIEWS = ["list", "tree", "kanban", "calendar", "gantt", "gallery", "group", "report", "pivot"];
  var CAL_MODES = ["month", "week", "day"], GANTT_SCALES = ["day", "week", "month"];
  var TREE_LIMIT = 1000; // the tree view loads every record at once (contract 0112 §7), up to this many
  var NUMBER_TYPES = { currency: 1, int: 1, float: 1, percent: 1 }; // money (Decimal) is not summable (contract 0018)
  var GROUP_TYPES = { select: 1, link: 1, check: 1 };

  function modelOf(meta, model) { return ((meta && meta.models) || {})[model] || {}; }
  function fieldOf(mm, f) { return (mm.fields || []).filter(function (x) { return x.name === f; })[0]; }
  function colName(c) { return c && typeof c === "object" ? c.field : c; }
  /** A column the list can show: name, the derived status of a submittable model, or any field that is not a table. */
  function knownColumn(mm, f) {
    if (f === "name") return true;
    if (f === "status" && mm.is_submittable) return true;
    var fd = fieldOf(mm, f);
    return !!fd && fd.type !== "table";
  }

  /** Fields a board can have columns for: views.kanban.group_by first, then every writable, visible select field with
   *  options (moving a card PATCHes the field, so the derived status, compute, read_only and hidden fields are out). */
  function boardFields(meta, model) {
    var mm = modelOf(meta, model), kb = (mm.views || {}).kanban, out = [];
    if (kb && kb.group_by) out.push(kb.group_by);
    // a workflow's state field is read only by nature (it moves by transition) and still makes a board's columns
    if (isWorkflowField(mm, mm.workflow && mm.workflow.field)) out.push(mm.workflow.field);
    (mm.fields || []).forEach(function (f) {
      if (f.type !== "select" || f.compute || f.read_only || f.hidden || !(f.options || []).length) return;
      if (out.indexOf(f.name) < 0) out.push(f.name);
    });
    return out;
  }

  /** Whether `name` is the model's workflow field (a visible select with options). */
  function isWorkflowField(mm, name) {
    var f = name && fieldOf(mm, name);
    return !!f && !!mm.workflow && mm.workflow.field === name && f.type === "select" && !f.hidden && (f.options || []).length > 0;
  }

  /** Whether cards of the board on `field` may be dragged to another column: not on the workflow field, whose value
   *  changes only through a transition (the server answers 422 state_field_locked to a save). */
  function movableBoard(meta, model, field) {
    var mm = modelOf(meta, model);
    if (mm.virtual) return false; // read-only for everyone (contract 0157 §5)
    return !(mm.workflow && mm.workflow.field === field);
  }

  /** Whether a select field is a quick-filter chip on the list: chip or in_list, and always the workflow field. */
  function isQuickSelect(mm, f) {
    return f.type === "select" && (!!f.chip || !!f.in_list || isWorkflowField(mm, f.name));
  }

  /** The board the person sees: views.kanban as written when it groups on `field` (or no field is asked for), else a
   *  board on `field` (default: the first of boardFields) with the record title and the first two other list columns
   *  on the card. fromView says whether the board is views.kanban itself: only then can Ubah reorder its columns
   *  (views.kanban.columns). null when the model has no field a board can use. */
  function boardSpec(meta, model, field) {
    var mm = modelOf(meta, model), kb = (mm.views || {}).kanban, bf = boardFields(meta, model);
    if (kb && kb.group_by && (!field || field === kb.group_by)) return Object.assign({}, kb, { fromView: true });
    var g = bf.indexOf(field) >= 0 ? field : bf[0];
    if (!g) return null;
    if (kb && g === kb.group_by) return Object.assign({}, kb, { fromView: true });
    var card = listColumns(mm).map(colName).filter(function (c) {
      var fd = fieldOf(mm, c);
      return c !== "name" && c !== g && c !== mm.title_field && !!fd && fd.type !== "table";
    }).slice(0, 2);
    return { group_by: g, card: card, fromView: false };
  }

  function calSpec(meta, model) { return RA.calendarSpec ? RA.calendarSpec(modelOf(meta, model)) : null; }
  function ganttOf(meta, model) { return RA.ganttSpec ? RA.ganttSpec(modelOf(meta, model), model) : null; }
  function galleryOf(meta, model) { return RA.gallerySpec ? RA.gallerySpec(modelOf(meta, model)) : null; }

  /** list, group and report always; kanban when the model has views.kanban or a select field a board can use; the
   *  tree on a tree model; the calendar with views.calendar or an implicit one (calendar.js calendarSpec), the Gantt
   *  with views.gantt (contract 0118), the gallery with views.gallery whose image field the viewer sees (contract 0146). */
  function availableViews(meta, model) {
    var has = boardFields(meta, model).length > 0, tree = !!(RA.treeSpec && RA.treeSpec(modelOf(meta, model)));
    var cal = !!calSpec(meta, model), gantt = !!ganttOf(meta, model), gallery = !!galleryOf(meta, model);
    return VIEWS.filter(function (x) { return (x !== "kanban" || has) && (x !== "tree" || tree) && (x !== "calendar" || cal) && (x !== "gantt" || gantt) && (x !== "gallery" || gallery) && (x !== "pivot" || !!RA.PivotView); });
  }

  /** Fields the Gantt can make lanes of: select, link and check fields (contract 0118 §2). */
  function laneFields(meta, model) {
    return (modelOf(meta, model).fields || []).filter(function (f) { return f.type === "select" || f.type === "link" || f.type === "check"; }).map(function (f) { return f.name; });
  }

  /** The tree model a group field links to (contract 0112 §4): its groups are rolled up the tree. null otherwise. */
  function rollupTree(meta, model, field) {
    var fd = fieldOf(modelOf(meta, model), field);
    if (!fd || fd.type !== "link" || !RA.treeSpec) return null;
    return RA.treeSpec(modelOf(meta, fd.to)) ? fd.to : null;
  }

  /** Fields the group-by view can group on: the derived status of a submittable model, then select, link and check fields. */
  function groupFields(meta, model) {
    var mm = modelOf(meta, model);
    return (mm.is_submittable ? ["status"] : []).concat((mm.fields || []).filter(function (f) { return GROUP_TYPES[f.type]; }).map(function (f) { return f.name; }));
  }

  /** Columns the aggregate can sum: currency, int, float and percent. `columns` are the person's columns (list prefs);
   *  without them, the model's views.list columns. The group-by headers and the report footer both use this. */
  function sumFields(meta, model, columns) {
    var mm = modelOf(meta, model);
    return (columns || listColumns(mm)).map(colName).filter(function (c) { var fd = fieldOf(mm, c); return !!fd && !!NUMBER_TYPES[fd.type]; });
  }

  function isFalseKey(k) { return k === false || k === "false"; }

  /** A check field's groups with the unset (null) group folded into "Tidak" (key false): counts and values added. */
  function mergeCheckGroups(groups) {
    var no = null, out = [];
    (groups || []).forEach(function (g) {
      if (g.key == null || isFalseKey(g.key)) {
        if (!no) { no = { key: false, label: g.label, count: 0, values: {} }; out.push(no); }
        no.count += g.count || 0;
        Object.keys(g.values || {}).forEach(function (k) { no.values[k] = (no.values[k] || 0) + (Number(g.values[k]) || 0); });
      } else out.push(g);
    });
    return out;
  }

  /** The CEL clause that opens one group: `field == 'v'` (quoted), `field == true` / `== 3`, or `field == null`. For a
   *  check field (type "check") the "Tidak" group (key false) holds the unset rows too: `field != true`. */
  function groupFilter(field, key, type, rollup) {
    if (rollup && key != null) return "(" + field + " == " + celQuote(key) + " || descendant_of(" + field + ", " + celQuote(key) + "))";
    if (type === "check" && isFalseKey(key)) return field + " != true";
    if (key === null || key === undefined) return field + " == null";
    if (typeof key === "boolean" || typeof key === "number") return field + " == " + String(key);
    return field + " == " + celQuote(key);
  }

  function prefsKey(org, model) { return "rk.list." + (org || "default") + "." + model; }

  function defaultView(mm) {
    var v = mm.views || {};
    var ok = { kanban: !!v.kanban, tree: !!mm.tree, calendar: !!(RA.calendarSpec && RA.calendarSpec(mm)), gantt: !!(RA.ganttSpec && RA.ganttSpec(mm)),
      gallery: !!(RA.gallerySpec && RA.gallerySpec(mm)) };
    if (v.default && VIEWS.indexOf(v.default) >= 0 && (!(v.default in ok) || ok[v.default])) return v.default;
    if (RA.treeSpec && RA.treeSpec(mm)) return "tree"; // a tree model opens as its tree (contract 0112 §7)
    return v.kanban && v.default !== "list" ? "kanban" : "list";
  }

  /** The person's list settings for a model, read from storage key rk.list.<org>.<model>: {view, sort, columns, group}.
   *  Anything the model no longer has (a field, a view, a group) is dropped and replaced by the default from
   *  views.default / views.list; unreadable storage gives the defaults. */
  function loadListPrefs(storage, org, model, meta) {
    var mm = modelOf(meta, model), lv = (mm.views || {}).list || {};
    var saved = null;
    try { saved = storage ? JSON.parse(storage.getItem(prefsKey(org, model)) || "null") : null; } catch (e) { saved = null; }
    if (!saved || typeof saved !== "object") saved = {};
    var cols = Array.isArray(saved.columns) ? saved.columns.filter(function (c) { return typeof c === "string" && knownColumn(mm, c); }) : [];
    var sort = typeof saved.sort === "string" && saved.sort && knownColumn(mm, saved.sort.replace(/^-/, "")) ? saved.sort : (lv.sort || null);
    var out = {
      view: availableViews(meta, model).indexOf(saved.view) >= 0 ? saved.view : defaultView(mm),
      sort: sort,
      columns: cols.length ? cols : listColumns(mm).map(colName),
      group: groupFields(meta, model).indexOf(saved.group) >= 0 ? saved.group : null,
      board: boardFields(meta, model).indexOf(saved.board) >= 0 ? saved.board : null,
      saved: typeof saved.saved === "string" ? saved.saved : null, // the picked saved view; "" = Semua data (views.js)
      mine: saved.mine === true, // "Ditugaskan ke saya" (contract 0113 §8)
      cal: CAL_MODES.indexOf(saved.cal) >= 0 ? saved.cal : "month", // the calendar's mode (contract 0118 §6)
      scale: GANTT_SCALES.indexOf(saved.scale) >= 0 ? saved.scale : "week", // the Gantt's scale
      lane: saved.lane === "" || laneFields(meta, model).indexOf(saved.lane) >= 0 ? saved.lane : null, // null: views.gantt.group_by
      inline: saved.inline === true, // "Ubah langsung" (contract 0119 §2)
      side: saved.side === true, // the filter panel "Saring" is open (contract 0147 §1)
      pivot: saved.pivot && typeof saved.pivot === "object" && RA.cleanPivot ? RA.cleanPivot(mm, saved.pivot) : null // contract 0120 §10
    };
    if (typeof saved.tag === "string" && saved.tag) out.tag = saved.tag; // the Label filter (contract 0151 §6), only when picked
    return out;
  }

  /** A list opened from a dashboard drill or Terkait (#/r/<model>?filter=…, contracts 0122 §3, 0106 §9) shows exactly
   *  the records the filter names: the remembered saved view, "Ditugaskan ke saya" and the calendar's month or the
   *  Gantt's window would each narrow it further, so the visit starts on Semua data in the list. Only the screen
   *  changes; routeSaveable keeps the remembered settings in storage until the person picks again. */
  function routePrefs(prefs) {
    return Object.assign({}, prefs, { saved: "", mine: false, view: prefs.view === "calendar" || prefs.view === "gantt" ? "list" : prefs.view });
  }

  /** What a route-filtered list saves: next, with the settings routePrefs set aside (saved, mine, view) taken back from
   *  remembered unless the patch changed them. */
  function routeSaveable(next, patch, remembered) {
    if (!remembered) return next;
    var out = Object.assign({}, next);
    ["saved", "mine", "view"].forEach(function (k) { if (!patch || !(k in patch)) out[k] = remembered[k]; });
    return out;
  }

  function saveListPrefs(storage, org, model, prefs) {
    try {
      var out = { view: prefs.view, sort: prefs.sort || null, columns: prefs.columns || [], group: prefs.group || null, board: prefs.board || null,
        saved: typeof prefs.saved === "string" ? prefs.saved : null, mine: prefs.mine === true, cal: prefs.cal || "month", scale: prefs.scale || "week",
        lane: typeof prefs.lane === "string" ? prefs.lane : null, inline: prefs.inline === true, pivot: prefs.pivot || null, side: prefs.side === true };
      if (prefs.tag) out.tag = prefs.tag; // contract 0151 §6: only when a label is picked
      if (storage) storage.setItem(prefsKey(org, model), JSON.stringify(out));
    } catch (e) { /* private window or full storage: the settings last for this visit only */ }
  }

  /** What a phone card (under 490px, K-A8) shows from the person's columns: of the first four, the counterparty as the
   *  title (the first text column; the number only when nothing else), the first money/number column (the first four
   *  first, then the rest) as the amount,
   *  the derived status (from any position) or else the first chip select as the status, and up to two of the rest as a
   *  muted line. Returns {title, amount, status, meta}. */
  function cardSlots(meta, model, columns) {
    var mm = modelOf(meta, model), cols = (columns || listColumns(mm)).map(colName);
    var first = cols.slice(0, 4), out = { title: null, amount: null, status: null, meta: [] };
    if (mm.is_submittable && cols.indexOf("status") >= 0) out.status = "status";
    var rest = [];
    // the rupiah belongs on the card (K-A8: name, status, rupiah) even when the person put it past the first four
    // a rupiah (currency) column first, so a quantity among the first four does not take the amount's place (audit F3)
    var ordered = first.concat(cols.slice(4));
    var money = ordered.filter(function (c) { var fd = fieldOf(mm, c); return !!fd && fd.type === "currency"; })[0] ||
      ordered.filter(function (c) { var fd = fieldOf(mm, c); return !!fd && !!NUMBER_TYPES[fd.type]; })[0];
    if (money) out.amount = money;
    first.forEach(function (c) {
      if (c === out.amount) return;
      if (c === out.status) return;
      var fd = fieldOf(mm, c);
      if (fd && fd.type === "select" && fd.chip) { if (!out.status) out.status = c; return; } // a second chip (a kind) is noise on a phone card
      rest.push(c);
    });
    // the muted line takes the next plain columns when a chip left a gap among the first four
    cols.slice(4).forEach(function (c) {
      var fd = fieldOf(mm, c);
      if (c === out.amount || c === out.status || !fd || NUMBER_TYPES[fd.type] || (fd.type === "select" && fd.chip)) return;
      if (rest.length < 3) rest.push(c);
    });
    var t = rest.filter(function (c) { var fd = fieldOf(mm, c); return c !== "name" && !!fd && !NUMBER_TYPES[fd.type]; })[0];
    out.title = t || (rest.indexOf("name") >= 0 || !rest.length ? "name" : rest[0]);
    out.meta = rest.filter(function (c) { return c !== out.title; }).slice(0, 2);
    return out;
  }

  var STATUSES = [["draft", T("Draf"), ""], ["submitted", T("Diajukan"), "info"], ["paid", T("Lunas"), "ok"], ["partly", T("Dibayar sebagian"), "warn"], ["overdue", T("Jatuh tempo"), "bad"], ["cancelled", T("Dibatalkan"), ""]];

  /** The answer of POST /r/{model}/submit as rows for the result dialog: {ok, held, failed}; a failed row says why
   *  (the rule's words) and whether only warnings stopped it (force: "Ajukan tetap" may resend it with force). */
  function bulkSubmitSummary(res) {
    var out = { ok: [], held: [], failed: [] };
    ((res && res.results) || []).forEach(function (r) {
      if (r.status === 200) out.ok.push({ name: r.name, number: r.new_name || r.name });
      else if (r.status === 202) out.held.push({ name: r.name });
      else {
        var e = r.error || {}, errs = e.errors || [], warns = e.warnings || [];
        var words = (errs.length ? errs : warns).map(function (x) { return x.message; }).filter(Boolean).join(" · ") || e.message || T("Ditolak");
        out.failed.push({ name: r.name, message: words, force: !!e.needs_force && !errs.length });
      }
    });
    return out;
  }
  RA.bulkSubmitSummary = bulkSubmitSummary;
  RA.celQuote = celQuote;
  RA.inClause = inClause;
  RA.buildFilter = buildFilter;
  RA.hasClause = hasClause;
  RA.sortParam = sortParam;
  RA.parseSort = parseSort;
  RA.nextSort = nextSort;
  RA.listColumns = listColumns;
  RA.kanbanColumns = kanbanColumns;
  RA.availableViews = availableViews;
  RA.boardFields = boardFields;
  RA.isQuickSelect = isQuickSelect;
  RA.movableBoard = movableBoard;
  RA.boardSpec = boardSpec;
  RA.groupFields = groupFields;
  RA.laneFields = laneFields;
  RA.sumFields = sumFields;
  RA.groupFilter = groupFilter;
  RA.rollupTree = rollupTree;
  RA.mergeCheckGroups = mergeCheckGroups;
  RA.loadListPrefs = loadListPrefs;
  RA.saveListPrefs = saveListPrefs;
  RA.routePrefs = routePrefs;
  RA.routeSaveable = routeSaveable;
  RA.cardSlots = cardSlots;

  /* ================================================================ browser only from here */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useRef = React.useRef, useContext = React.useContext;

  function cx() { return Array.prototype.filter.call(arguments, Boolean).join(" "); }
  function fmtNum(n) { return Math.round(Number(n) || 0).toString().replace(/\B(?=(\d{3})+(?!\d))/g, "."); }
  function colLabel(eng, m, f) { if (f === "name") return T("Nomor"); if (f === "status") return T("Status"); var fd = eng.field(m, f); return fd ? L(fd.label) : f; }
  function opt(fd, v) { return (fd.options || []).filter(function (o) { return o.value === v; })[0]; }
  function lower(s) { return String(s || "").toLowerCase(); }

  var live = null; // the Ctx of the view that rendered last; cellFor falls back to it

  /* ---------------------------------------------------------------- cells */
  function optChip(fd, v) {
    var o = opt(fd, v);
    if (!o) return v ? String(v) : "";
    if (!fd.chip) return L(o.label);
    var tone = { info: "rk-chip-info", ok: "rk-chip-ok", warn: "rk-chip-warn", bad: "rk-chip-bad", muted: "rk-chip-draft" }[o.tone] || "";
    return h("span", { className: cx("rk-chip", tone) }, L(o.label));
  }

  function cellFor(m, f, rec, ctx) {
    ctx = ctx || live;
    var eng = ctx.eng, mm = ctx.meta.models[m], v = rec[f];
    if (f === "name") return h("span", { className: "rk-doc-no" }, /^DRAFT-/.test(rec.name) ? T("Draf baru") : rec.name);
    if (f === "status" && mm.is_submittable) return h(R.StatusChip, { status: rec.status || eng.status(m, rec) });
    var fd = eng.field(m, f);
    if (!fd) return v == null ? "" : String(v);
    if (RA.dynLink) fd = RA.dynLink((ctx.meta && ctx.meta.models) || {}, mm, fd, rec); // contract 0142: a link into the model the row picks
    if (fd.type === "password") return "••••••";
    if (RA.maskedValue && RA.maskedValue(fd, v)) return RA.maskedText(v); // contract 0143
    if (v == null || v === "") return fd.type === "check" ? h("span", { style: { color: "var(--faint)" } }, "—") : "";
    if (fd.type === "select") return optChip(fd, v);
    if (fd.type === "check") return v ? h(R.Icon, { name: "check", label: T("Ya") }) : h("span", { style: { color: "var(--faint)" } }, "—");
    if (fd.type === "link" && fd.to === "user") { var t = ctx.cache.title("user", v); return h("span", { className: "pv-user" }, h(R.Avatar, { name: t, size: 20 }), t); }
    if (fd.type === "link") return ctx.cache.title(fd.to, v);
    if (fd.type === "multilink") return !RA.multilinkNames(v).length ? "" : RA.multilinkChips ? RA.multilinkChips(ctx, fd, v, false) : RA.multilinkNames(v).join(", ");
    if (fd.type === "currency") return h(R.Amount, { value: v });
    if (fd.type === "date") return global.RangkaAppAPI.tanggal(v);
    if (fd.type === "datetime" && global.RangkaI18n) return global.RangkaI18n.dateTime(v); // the person's zone (contract 0125 §6)
    if (fd.type === "percent") return fmtNum(v) + "%";
    // contract 0111: richtext and markdown as plain text on one line, a time as HH:MM, a password as dots
    var pv = RA.plainValue ? RA.plainValue(fd, v) : null;
    if (pv != null) return h("span", { className: "ap-cell-line" }, pv);
    if (eng.numeric(fd)) return fd.grouping === false ? String(v) : fmtNum(v); // grouping: false, a year
    return String(v);
  }

  /* ---------------------------------------------------------------- "no access" state, shared by every view */
  function ForbiddenState(p) {
    return h("div", { className: "rk-shell-content" }, h(R.EmptyState, { title: "Kamu tidak punya akses ke " + p.what },
      T("Minta pemilik usaha atau admin untuk membuka aksesnya, atau pilih halaman lain dari menu.")));
  }

  function errorMessage(e) {
    var first = e && e.body && Array.isArray(e.body.errors) && e.body.errors[0];
    return (first && first.message) || (e && e.message) || T("Permintaan gagal");
  }

  /* ---------------------------------------------------------------- quick filters (options come from the server) */
  function useQuickFilters(ctx, m, mm) {
    var st = useState({}), extra = st[0], setExtra = st[1];
    useEffect(function () {
      var dead = false;
      setExtra({});
      var links = [];
      (mm.fields || []).forEach(function (f) {
        if (links.length >= 3 || (f.type !== "link" && f.type !== "multilink") || !(ctx.meta.models || {})[f.to]) return;
        if (f.to === "user" || f.in_list || f.in_filter) links.push(f);
      });
      links.forEach(function (f) {
        ctx.api.list(f.to, { limit: 100 }).then(function (r) {
          if (dead) return;
          var opts = (r.data || []).map(function (rec) {
            ctx.cache.put(f.to, rec);
            return { value: rec.name, label: f.to === "user" ? (rec.full_name || rec.name) : (ctx.eng.title(f.to, rec) || rec.name), avatar: f.to === "user" };
          });
          setExtra(function (cur) { var n = Object.assign({}, cur); n[f.name] = opts; return n; });
        }, function () {});
      });
      return function () { dead = true; };
    }, [m]);

    var out = [];
    (mm.fields || []).forEach(function (f) {
      if (out.length >= 3) return;
      if (isQuickSelect(mm, f)) {
        out.push({ key: f.name, label: L(f.label), options: (f.options || []).map(function (o) {
          return { value: o.value, label: L(o.label), tone: f.chip ? { ok: "ok", bad: "bad", warn: "warn", info: "info" }[o.tone] : undefined };
        }) });
      } else if (f.type === "link" && extra[f.name] && extra[f.name].length) {
        out.push({ key: f.name, label: L(f.label), options: extra[f.name] });
      } else if (f.type === "multilink" && extra[f.name] && extra[f.name].length) {
        out.push({ key: f.name, label: L(f.label), options: extra[f.name], multi: true });
      }
    });
    if (mm.is_submittable) {
      out.unshift({ key: "__status", field: "status", label: T("Status"), options: STATUSES.map(function (s) { return { value: s[0], label: s[1], tone: s[2] || undefined }; }) });
    }
    return out;
  }

  /* ---------------------------------------------------------------- kanban */
  function Kanban(p) {
    var ctx = useContext(RA.Ctx);
    live = ctx;
    var m = p.model, mm = ctx.meta.models[m], kb = p.spec || boardSpec(ctx.meta, m), eng = ctx.eng;
    var gf = eng.field(m, kb.group_by), sumF = kb.sum && eng.field(m, kb.sum);
    var ds = useState(null), drag = ds[0], setDrag = ds[1];
    var os = useState(null), over = os[0], setOver = os[1];
    var ms = useState({}), moved = ms[0], setMoved = ms[1]; // optimistic: name → column value while the PATCH is in flight
    var inflight = useRef({});
    var u = RA.useUbah ? RA.useUbah() : { on: false };
    var ads = useState(false), addingStage = ads[0], setAddingStage = ads[1];
    var cols = kanbanColumns(kb, gf), ro = !!ctx.readOnly || !movableBoard(ctx.meta, m, kb.group_by);

    function stop(e) { e.stopPropagation(); }
    function moveCol(i, d) {
      var order = RA.moveItem(cols.map(function (o) { return o.value; }), i, i + d);
      u.quiet(u.edit("custom/" + m + ".rk", function (ex) { return RA.opsKanbanColumns(m, order, ex); }));
    }
    function cardTitle(r) { return (kb.title ? r[kb.title] : eng.title(m, r)) || r.name; }
    function groupOf(r) { return Object.prototype.hasOwnProperty.call(moved, r.name) ? moved[r.name] : r[kb.group_by]; }
    function setOne(name, val) { setMoved(function (cur) { var n = Object.assign({}, cur); if (val === undefined) delete n[name]; else n[name] = val; return n; }); }

    function move(name, to) {
      var rec = p.rows.filter(function (r) { return r.name === name; })[0];
      if (!rec || groupOf(rec) === to || inflight.current[name]) return;
      var patch = {}; patch[kb.group_by] = to;
      inflight.current[name] = true;
      setOne(name, to);
      ctx.api.update(m, name, patch).then(function (saved) {
        delete inflight.current[name];
        setOne(name, undefined);
        if (saved && saved.name != null) ctx.cache.put(m, saved);
        if (p.onMoved) p.onMoved(saved || Object.assign({}, rec, patch));
        ctx.toast("ok", ctx.eng.title(m, saved || rec) + " pindah ke " + (opt(gf, to) ? L(opt(gf, to).label) : to));
      }, function (e) {
        delete inflight.current[name];
        setOne(name, undefined);
        if (e && e.status === 403) { ctx.toast("bad", T("Kamu tidak boleh memindahkan ini"), errorMessage(e)); return; }
        ctx.toast(e && e.status === 422 ? "warn" : "bad", errorMessage(e), e && e.status === 422 ? "Buka " + (eng.title(m, rec) || name) + " untuk melengkapinya." : undefined);
        // Leave the card back in its column and the message on screen for a moment before the record opens.
        if (e && e.status === 422) setTimeout(function () { ctx.navigate("#/r/" + m + "/" + encodeURIComponent(name)); }, OPEN_DELAY_MS);
      });
    }

    return h("div", { className: "pv-board", role: "list", "aria-label": "Papan " + L(mm.label) },
      cols.map(function (o, ci) {
        var items = p.rows.filter(function (r) { return groupOf(r) === o.value; });
        var total = sumF ? items.reduce(function (s, r) { return s + (Number(r[kb.sum]) || 0); }, 0) : null;
        return h("section", { key: o.value, className: cx("pv-col-k", over === o.value && "over", o.closed && "closed"), role: "listitem", "aria-label": L(o.label),
            onDragOver: function (e) { e.preventDefault(); setOver(o.value); }, onDragLeave: function () { setOver(null); },
            onDrop: function (e) { e.preventDefault(); setOver(null); var n = drag || (e.dataTransfer && e.dataTransfer.getData("text/plain")); if (n && !ro) move(n, o.value); setDrag(null); } },
          h("header", null, h("b", null, L(o.label)), h("span", { className: "n" }, items.length),
            o.probability != null ? h("span", { className: "pv-prob" }, o.probability + "%") : null,
            // the order is views.kanban.columns: a board the person picked on another field has none to save
            u.on && kb.fromView ? h("span", { className: "ap-ubah-tools ap-ubah-coltools" },
              h(R.Button, { size: "sm", "aria-label": "Geser " + L(o.label) + " ke kiri", title: T("Geser ke kiri"), disabled: u.busy || ci === 0, onClick: function () { moveCol(ci, -1); } }, "←"),
              h(R.Button, { size: "sm", "aria-label": "Geser " + L(o.label) + " ke kanan", title: T("Geser ke kanan"), disabled: u.busy || ci === cols.length - 1, onClick: function () { moveCol(ci, 1); } }, "→")) : null),
          total != null ? h("div", { className: "pv-sum" }, R.formatRupiah(total)) : null,
          h("div", { className: "pv-cards" }, items.map(function (r) {
            var open = function () { ctx.navigate("#/r/" + m + "/" + encodeURIComponent(r.name)); };
            return h("article", { key: r.name, className: cx("pv-card", drag === r.name && "dragging"), draggable: !ro, tabIndex: 0,
                onDragStart: function (e) { setDrag(r.name); try { e.dataTransfer.setData("text/plain", r.name); } catch (x) { /* some browsers refuse */ } },
                onDragEnd: function () { setDrag(null); setOver(null); },
                onClick: open, onKeyDown: function (e) { if (e.key === "Enter") open(); } },
              h("b", null, cardTitle(r)),
              (kb.card || []).map(function (c) {
                var v = r[c]; if (v == null || v === "") return null;
                var fd = eng.field(m, c);
                return h("div", { key: c, className: "pv-card-row" }, fd && fd.type === "currency" ? h("span", { className: "rk-amount" }, R.formatRupiah(v)) : cellFor(m, c, r, ctx));
              }),
              // Touch screens and keyboards cannot drag: the same move as a drop, from a select on the card.
              ro ? null : h("select", { className: "pv-card-move", value: "", "aria-label": "Pindah " + cardTitle(r) + " ke",
                  onClick: stop, onKeyDown: stop, onChange: function (e) { var to = e.target.value; if (to) move(r.name, to); } },
                h("option", { value: "" }, T("Pindah ke…")),
                cols.filter(function (x) { return x.value !== o.value; }).map(function (x) { return h("option", { key: x.value, value: x.value }, L(x.label)); })));
          })));
      }),
      u.on ? h("section", { key: "__add", className: "pv-col-k ap-ubah-addcol" },
        h(R.Button, { icon: "add", disabled: u.busy, onClick: function () { setAddingStage(true); } }, T("Tambah tahap"))) : null,
      addingStage ? h(RA.AddStatusDialog, { key: "__dlg", model: m, field: kb.group_by, baseOptions: gf.options || [], kanbanColumns: kb.columns, meta: ctx.meta, u: u, onClose: function () { setAddingStage(false); } }) : null);
  }

  /* ---------------------------------------------------------------- toolbar menus (Urutkan, Kolom, Kelompok) */
  function ToolMenu(p) {
    var os = useState(false), open = os[0], setOpen = os[1], wrap = useRef(null);
    useEffect(function () {
      if (!open) return undefined;
      function away(e) { if (wrap.current && !wrap.current.contains(e.target)) setOpen(false); }
      function esc(e) { if (e.key === "Escape") setOpen(false); }
      document.addEventListener("mousedown", away);
      document.addEventListener("keydown", esc);
      return function () { document.removeEventListener("mousedown", away); document.removeEventListener("keydown", esc); };
    }, [open]);
    return h("span", { className: "ap-toolmenu", ref: wrap },
      h(R.Button, { icon: p.icon, title: p.title, "aria-haspopup": "menu", "aria-expanded": open ? "true" : "false", onClick: function () { setOpen(!open); } }, p.label),
      open ? h("div", { className: "ap-toolmenu-pop" }, h(R.Menu, { items: p.items(), onClose: function () { setOpen(false); } })) : null);
  }

  /* ---------------------------------------------------------------- list table (own markup: sort, search and paging are the server's) */
  function tableCols(ctx, m, columns, sort) {
    var eng = ctx.eng;
    return columns.map(function (c) {
      var fd = eng.field(m, c);
      return { key: c, numeric: !!fd && (fd.type === "currency" || eng.numeric(fd)), on: !!sort && sort.key === c, label: colLabel(eng, m, c) };
    });
  }

  /* ---------------------------------------------------------------- phone: rows as cards (K-A8, under 768px) */
  var NARROW = "(max-width: 767px)";
  /** True under 768px (tokens.json breakpoint), kept up to date (the list and the form's grid switch to cards). */
  function useNarrow() {
    var mq = global.matchMedia ? global.matchMedia(NARROW) : null;
    var ns = useState(!!(mq && mq.matches)), narrow = ns[0], setNarrow = ns[1];
    useEffect(function () {
      if (!mq) return undefined;
      var on = function () { setNarrow(mq.matches); };
      on();
      if (mq.addEventListener) mq.addEventListener("change", on); else mq.addListener(on);
      return function () { if (mq.removeEventListener) mq.removeEventListener("change", on); else mq.removeListener(on); };
    }, []);
    return narrow;
  }

  /** The list as a card per record: the counterparty and the amount on top, the rest (number, date) and the status
   *  below. A card is a link to the record; no checkbox (bulk actions are laptop work, P7). */
  function ListCards(p) {
    var ctx = p.ctx, m = p.model, s = cardSlots(ctx.meta, m, p.columns);
    var label = L((ctx.meta.models[m] || {}).label) || T("Daftar");
    function cell(c, r) { return c ? cellFor(m, c, r, ctx) : null; }
    var items = p.loading
      ? Array.apply(null, Array(p.skeleton || 4)).map(function (_, i) {
        return h("li", { key: "sk" + i, className: "ap-lc-item", "aria-hidden": "true" }, h("div", { className: "ap-lc-link" },
          h("span", { className: "ap-lc-top" }, h("span", { className: "rk-skel", style: { width: (120 + (i * 37) % 60) + "px" } }), h("span", { className: "rk-skel", style: { width: "72px" } })),
          h("span", { className: "ap-lc-sub" }, h("span", { className: "rk-skel", style: { width: "96px" } }))));
      })
      : p.rows.map(function (r) {
        var metaCells = s.meta.map(function (c) { return cell(c, r); }).filter(function (x) { return x !== "" && x != null; });
        return h("li", { key: r.name, className: "ap-lc-item" },
          h("a", { className: "ap-lc-link", href: "#/r/" + m + "/" + encodeURIComponent(r.name) },
            h("span", { className: "ap-lc-top" },
              h("span", { className: "ap-lc-title" }, cell(s.title, r), p.tags && p.tags[r.name] && RA.TagChips ? h(RA.TagChips, { tags: p.tags[r.name] }) : null),
              s.amount ? h("span", { className: "ap-lc-amt" }, h("span", { className: "rk-sr" }, colLabel(ctx.eng, m, s.amount) + " "), cell(s.amount, r)) : null),
            metaCells.length || s.status ? h("span", { className: "ap-lc-sub" },
              h("span", { className: "ap-lc-meta" }, metaCells.map(function (x, i) { return h("span", { key: i }, x); })),
              s.status ? cell(s.status, r) : null) : null));
      });
    return h("div", { className: "rk-table-card ap-list ap-lc" },
      h("ul", { className: "ap-lc-list", "aria-label": label, "aria-busy": p.loading ? "true" : undefined }, items),
      p.loading ? h("span", { className: "rk-sr", role: "status" }, T("Memuat data…"))
        : p.rows.length ? null : h("div", { className: "rk-cmd-empty" }, p.emptyText || T("Tidak ada data yang cocok dengan filter")),
      p.footer ? h("div", { className: "ap-pager" }, p.footer) : null);
  }

  function ListTable(p) {
    var narrow = useNarrow();
    if (narrow) return h(ListCards, p); // phone cards never edit inline (contract 0119 §2, P7)
    return h(WideTable, p);
  }

  /** A list cell while "Ubah langsung" is on (contract 0119 §2): a list-editable column of an editable row is an
   *  InlineCell; the number is a link to the record (the row itself no longer opens it). */
  function inlineCell(ie, ctx, m, c, r) {
    var mm = ctx.meta.models[m], fd = ctx.eng.field(m, c), BE = RA.bulkedit;
    if (c === "name") return h("a", { className: "rk-doc-no", href: "#/r/" + m + "/" + encodeURIComponent(r.name) }, /^DRAFT-/.test(r.name) ? T("Draf baru") : r.name);
    if (!fd || !RA.InlineCell || !BE.isListEditable(mm, fd) || !BE.rowEditable(mm, r)) return cellFor(m, c, r, ctx);
    var key = r.name + "|" + c;
    return h(RA.InlineCell, { key: key, ctx: ctx, model: m, field: fd, rec: r, open: ie.open === key,
      onOpen: function () { ie.setOpen(key); }, onClose: function () { ie.setOpen(null); }, onSaved: ie.onSaved }, cellFor(m, c, r, ctx));
  }

  function WideTable(p) {
    var ctx = p.ctx, m = p.model, ie = p.inline;
    var cols = tableCols(ctx, m, p.columns, p.sort), sel = p.selected, pick = !!p.onSelect;
    var names = p.rows.map(function (r) { return r.name; });
    var all = pick && names.length > 0 && names.every(function (n) { return sel[n]; }), some = pick && !all && names.some(function (n) { return sel[n]; });
    function open(r) { ctx.navigate("#/r/" + m + "/" + encodeURIComponent(r.name)); }
    function stop(e) { e.stopPropagation(); }
    return h("div", { className: "rk-table-card ap-list" },
      h("div", { className: "rk-tw" }, h("table", { className: "rk-table", "aria-busy": p.loading ? "true" : undefined },
        h("thead", null, h("tr", null,
          pick ? h("th", { className: "rk-cb-cell" }, h(R.Checkbox, { checked: all, indeterminate: some, "aria-label": T("Pilih semua"), disabled: p.loading || !names.length,
            onChange: function () { p.onSelect(names, !all); } })) : null,
          cols.map(function (c) {
            return h("th", { key: c.key, className: c.numeric ? "rk-num" : undefined, "aria-sort": c.on ? (p.sort.dir === "asc" ? "ascending" : "descending") : undefined },
              p.onSort ? h("button", { type: "button", className: cx("rk-th-sort", c.on && "on"), onClick: function () { p.onSort(c.key); } },
                c.label, h(R.Icon, { name: c.on ? (p.sort.dir === "asc" ? "send" : "down") : "sort" })) : c.label);
          }))),
        h("tbody", null, p.loading
          ? Array.apply(null, Array(p.skeleton || 6)).map(function (_, i) {
            return h("tr", { key: "sk" + i, "aria-hidden": "true" }, pick ? h("td", { className: "rk-cb-cell" }) : null, cols.map(function (c, j) {
              return h("td", { key: c.key, className: c.numeric ? "rk-num" : undefined }, h("span", { className: "rk-skel", style: { width: (c.numeric ? 64 : 60 + ((i * 7 + j * 13) % 5) * 16) + "px" } }));
            }));
          })
          : p.rows.map(function (r) {
            var on = pick && !!sel[r.name];
            if (ie) { // Ubah langsung: cells edit, the number opens the record
              return h("tr", { key: r.name, className: cx("ap-ie-row", on && "rk-checked") },
                pick ? h("td", { className: "rk-cb-cell" }, h(R.Checkbox, { checked: on, "aria-label": "Pilih " + r.name, onChange: function () { p.onSelect([r.name], !on); } })) : null,
                cols.map(function (c) { return h("td", { key: c.key, className: c.numeric ? "rk-num" : undefined }, inlineCell(ie, ctx, m, c.key, r)); }));
            }
            return h("tr", { key: r.name, tabIndex: 0, className: on ? "rk-checked" : undefined, onClick: function () { open(r); }, onKeyDown: function (e) { if (e.key === "Enter" && e.target === e.currentTarget) open(r); } },
              pick ? h("td", { className: "rk-cb-cell", onClick: stop }, h(R.Checkbox, { checked: on, "aria-label": "Pilih " + r.name, onChange: function () { p.onSelect([r.name], !on); } })) : null,
              cols.map(function (c, ci) {
                return h("td", { key: c.key, className: c.numeric ? "rk-num" : undefined }, cellFor(m, c.key, r, ctx),
                  ci === 0 && p.tags && p.tags[r.name] && RA.TagChips ? h(RA.TagChips, { tags: p.tags[r.name] }) : null); // contract 0151 §6
              }));
          })))),
      p.loading ? h("span", { className: "rk-sr", role: "status" }, T("Memuat data…"))
        : p.rows.length ? null : h("div", { className: "rk-cmd-empty" }, p.emptyText || T("Tidak ada data yang cocok dengan filter")),
      p.footer ? h("div", { className: "ap-pager" }, p.footer) : null);
  }

  /* ---------------------------------------------------------------- group-by: headers from the aggregate, rows on demand */
  function groupLabel(ctx, m, field, g) {
    if (g.key == null) return "";
    if (field === "status" && ctx.meta.models[m].is_submittable) {
      var s = STATUSES.filter(function (x) { return x[0] === g.key; })[0];
      return s ? s[1] : String(g.key);
    }
    var fd = ctx.eng.field(m, field);
    if (fd && fd.type === "select") { var o = opt(fd, g.key); return o ? L(o.label) : String(g.key); }
    if (fd && fd.type === "check") return g.key === true || g.key === "true" ? T("Ya") : T("Tidak");
    return g.label || String(g.key);
  }

  function valueText(ctx, m, key, v) {
    var f = String(key).replace(/^\w+:/, ""), fd = ctx.eng.field(m, f);
    var text = fd && fd.type === "currency" ? global.RangkaAppAPI.rupiah(v) : fd && fd.type === "percent" ? fmtNum(v) + "%" : fmtNum(v);
    return (fd ? L(fd.label) : f) + " " + text;
  }

  function GroupView(p) {
    var ctx = p.ctx, m = p.model, field = p.field, agg = p.agg;
    if (p.error) {
      return h(R.Alert, { tone: "bad", title: T("Ringkasan per kelompok tidak bisa dimuat"), actions: h(R.Button, { onClick: p.onRetry }, T("Coba lagi")) }, errorMessage(p.error));
    }
    if (!agg) return h("div", { className: "ap-groups-loading" }, [0, 1, 2].map(function (i) { return h(R.Skeleton, { key: i, variant: "text" }); }));
    if (!agg.count) return h("div", { className: "rk-cmd-empty" }, T("Tidak ada data yang cocok dengan filter"));
    var gfd = ctx.eng.field(m, field);
    var raw = gfd && gfd.type === "check" ? mergeCheckGroups(agg.groups) : agg.groups || [];
    var groups = raw.map(function (g) {
      var k = JSON.stringify(g.key), st = p.opened[k];
      return { key: g.key, label: groupLabel(ctx, m, field, g), count: g.count, values: g.values, open: !!st, depth: g.depth || 0,
        rows: st ? h(GroupRows, { ctx: ctx, model: m, columns: p.columns, state: st, onMore: function () { p.onMore(g.key); } }) : null };
    });
    if (agg.other && agg.other.count) groups.push({ key: "__other", label: T("Lainnya"), count: agg.other.count, values: agg.other.values, disabled: true });
    return h("div", { className: "ap-groupview" }, h(R.GroupList, { groups: groups,
      valueFormat: function (k, v) { return valueText(ctx, m, k, v); },
      onToggle: function (key) { if (key !== "__other") p.onToggle(key); } }));
  }

  function GroupRows(p) {
    var st = p.state;
    if (st.error) return h(R.Alert, { tone: "bad", title: T("Baris kelompok ini tidak bisa dimuat") }, errorMessage(st.error));
    return h(React.Fragment, null,
      h(ListTable, { ctx: p.ctx, model: p.model, columns: p.columns, rows: st.rows, loading: st.loading && !st.rows.length, skeleton: 3 }),
      st.rows.length < st.total ? h("div", { className: "ap-group-more" },
        h(R.Button, { size: "sm", loading: st.loading, disabled: st.loading, onClick: p.onMore }, T("Muat lagi"))) : null);
  }

  /* ---------------------------------------------------------------- report: chosen columns, the page's rows, totals of every row */
  function ReportView(p) {
    var ctx = p.ctx, m = p.model, eng = ctx.eng;
    var cols = p.columns.map(function (c) {
      var fd = eng.field(m, c), numeric = !!fd && (fd.type === "currency" || eng.numeric(fd));
      return { field: c, label: colLabel(eng, m, c), align: numeric ? "right" : undefined, render: function (v, r) {
        if (c === "name") return h("a", { className: "rk-doc-no", href: "#/r/" + m + "/" + encodeURIComponent(r.name) }, /^DRAFT-/.test(r.name) ? T("Draf baru") : r.name);
        return p.inline ? inlineCell(p.inline, ctx, m, c, r) : cellFor(m, c, r, ctx);
      } };
    });
    var totals;
    if (p.agg) {
      var vals = {};
      sumFields(ctx.meta, m, p.columns).forEach(function (f) {
        var v = (p.agg.values || {})["sum:" + f], fd = eng.field(m, f);
        if (v != null) vals[f] = h("span", { className: "rk-amount" }, fd.type === "currency" ? global.RangkaAppAPI.rupiah(v) : fd.type === "percent" ? fmtNum(v) + "%" : fmtNum(v));
      });
      totals = { label: "Total semua " + fmtNum(p.agg.count) + " baris", values: vals };
    }
    if (p.loading) return h("div", { className: "rk-report ap-report-loading" }, h(R.Skeleton, { variant: "text", lines: 6 }));
    return h(React.Fragment, null,
      h(R.ReportTable, { columns: cols, rows: p.rows, totals: totals, emptyText: T("Tidak ada data yang cocok dengan filter"),
        onColumnsChange: function (next) { p.onColumns(next.map(function (c) { return c.field; })); } }),
      p.footer ? h("div", { className: "ap-pager" }, p.footer) : null);
  }

  /* ---------------------------------------------------------------- the list view */
  function ListView(p) {
    var ctx = useContext(RA.Ctx);
    var m = p.model || (p.route && p.route.model), rf = (p.route && p.route.filter) || "";
    var mm = ctx.meta.models[m];
    if (mm && mm.single && RA.FormView) return h(RA.FormView, { model: m, name: m }); // settings open straight to the form (contract 0112 §5)
    return h(ListBody, { key: m + "|" + rf, ctx: ctx, model: m, routeFilter: rf, routeNote: (p.route && p.route.ket) || "" });
  }

  var VIEW_LABEL = { list: T("Daftar"), tree: T("Pohon"), kanban: T("Papan"), calendar: T("Kalender"), gantt: T("Gantt"), gallery: T("Galeri"), group: T("Kelompok"), report: T("Laporan"), pivot: T("Pivot") };
  var VIEW_ICON = { calendar: "calendar", gantt: "time", gallery: "image" };
  function localStore() { try { return global.localStorage; } catch (e) { return null; } }
  function andFilter(a, b) { return a && b ? "(" + a + ") && " + b : a || b; }

  function ListBody(p) {
    var ctx = p.ctx, m = p.model, eng = ctx.eng;
    live = ctx;
    var mm = ctx.meta.models[m], views = mm.views || {}, label = L(mm.label);
    var canCreate = !(mm.can && mm.can.create === false) && !ctx.readOnly;
    var u = RA.useUbah ? RA.useUbah() : { on: false };
    var org = (ctx.me && ctx.me.org) || "default";
    // a route filter starts the visit on Semua data in the list (routePrefs), the remembered settings kept aside
    var remembered = useRef(p.routeFilter ? loadListPrefs(localStore(), org, m, ctx.meta) : null);
    var ps = useState(function () { var lp = loadListPrefs(localStore(), org, m, ctx.meta); return p.routeFilter ? routePrefs(lp) : lp; }), prefs = ps[0], setPrefsState = ps[1];
    // the aggregate has no preview variant (contract 0018): group-by needs it, so it is not offered while previewing
    var viewIds = availableViews(ctx.meta, m).filter(function (v) { return v !== "group" || !ctx.readOnly; });
    var view = viewIds.indexOf(prefs.view) >= 0 ? prefs.view : "list";
    var gfields = groupFields(ctx.meta, m), gfield = prefs.group || gfields[0] || null;
    var bfields = boardFields(ctx.meta, m), spec = boardSpec(ctx.meta, m, prefs.board);
    if (view === "kanban" && !spec) view = "list";
    if (view === "group" && !gfield) view = "list";
    // the calendar and the Gantt (contract 0118): their specs as this viewer's meta has them
    var cspec = calSpec(ctx.meta, m), gspec = ganttOf(ctx.meta, m);
    if (view === "calendar" && !cspec) view = "list";
    if (view === "gantt" && !gspec) view = "list";
    var galSpec = galleryOf(ctx.meta, m); // contract 0146
    if (view === "gallery" && !galSpec) view = "list";
    var gallery = view === "gallery", GPAGE = RA.GALLERY_PAGE || 48;
    var lane = typeof prefs.lane === "string" ? prefs.lane : gspec ? gspec.groupBy : "";
    var cas = useState(function () { return RA.nowWall ? RA.nowWall() : new Date(); }), calAt = cas[0], setCalAt = cas[1];
    var crange = view === "calendar" ? RA.calendarRange(prefs.cal, calAt) : null;
    var calClause = crange ? RA.rangeClause(cspec, crange.from, crange.to) : "";
    var sort = parseSort(prefs.sort), columns = prefs.columns;
    var qs = useState(""), query = qs[0], setQuery = qs[1];
    var dqs = useState(""), dq = dqs[0], setDq = dqs[1];
    var fs = useState({}), fval = fs[0], setFval = fs[1];
    var pgs = useState(1), page = pgs[0], setPage = pgs[1];
    var ds = useState({ rows: [], total: 0 }), data = ds[0], setData = ds[1];
    var ls = useState(true), loading = ls[0], setLoading = ls[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var rs = useState(0), reload = rs[0], setReload = rs[1];
    var as = useState(null), agg = as[0], setAgg = as[1];
    var aes = useState(null), aggErr = aes[0], setAggErr = aes[1];
    var gos = useState({}), opened = gos[0], setOpened = gos[1];
    var sls = useState({}), selected = sls[0], setSelected = sls[1];
    var bbs = useState(false), bulkBusy = bbs[0], setBulkBusy = bbs[1];
    var brs = useState(null), bulkResult = brs[0], setBulkResult = brs[1]; // the last "Ajukan" answer, shown in a dialog
    var ios = useState(null), inlineOpen = ios[0], setInlineOpen = ios[1]; // the open cell of Ubah langsung, "<name>|<field>"
    var ams = useState(false), allMatching = ams[0], setAllMatching = ams[1]; // "Pilih semua n yang cocok" (contract 0119 §6)
    var bes = useState(false), bulkEditing = bes[0], setBulkEditing = bes[1];
    var seq = useRef(0), aseq = useRef(0), gseq = useRef({});
    var filters = useQuickFilters(ctx, m, mm);
    // the filter panel (contract 0147 §1): its fields, and the quick filters with the panel's fields, so the list filter
    // and saved views carry the panel's selections too
    var pfields = RA.panelFields ? RA.panelFields(ctx.meta, m) : [];
    var allFilters = RA.panelFilters ? RA.panelFilters(filters, pfields) : filters;
    var searchRef = useRef(null);
    var narrowList = useNarrow(); // phone cards never edit inline (contract 0119 §2, P7)
    // saved views (views.js, contract 0102): the list the kernel answers, the view on screen and what it adds besides
    // the quick filters (its other rows and its CEL filter)
    var vls = useState(null), vlist = vls[0], setVlist = vls[1];
    var pks = useState(null), picked = pks[0], setPicked = pks[1];
    var vbs = useState(null), vbase = vbs[0], setVbase = vbs[1];
    // a list opened from Terkait (contract 0106 §9) keeps the route's filter under the quick filters and the view
    var filter = andFilter(andFilter(vbase ? vbase.extra : "", buildFilter(fval, allFilters)), p.routeFilter || "");
    // "Ditugaskan ke saya" (contract 0113 §8): assigned_to=me, kept with the list's preferences
    var tasksOn = !!(ctx.features && ctx.features.tasks) && !mm.virtual; // a virtual record is never assigned (contract 0157 §5)
    var mine = !!(prefs.mine && tasksOn);
    var assignedTo = mine ? "me" : undefined;
    // the Label filter (contract 0151 §6): tag=, kept with the list's preferences; rows show their tags as chips
    var follow = !!(ctx.features && ctx.features.follow) && !mm.virtual; // nor tagged
    var tag = follow && prefs.tag ? prefs.tag : undefined;
    var ots = useState([]), orgTags = ots[0], setOrgTags = ots[1];
    useEffect(function () {
      var dead = false;
      setOrgTags([]);
      if (follow && ctx.api.orgTags) ctx.api.orgTags({ model: m }).then(function (r) { if (!dead) setOrgTags((r && r.data) || []); }, function () {});
      return function () { dead = true; };
    }, [m, follow, ctx.me && ctx.me.org]);
    var board = view === "kanban";

    function setPrefs(patch) {
      var next = Object.assign({}, prefs, patch);
      setPrefsState(next);
      var keep = routeSaveable(next, patch, remembered.current);
      if (remembered.current) remembered.current = keep;
      saveListPrefs(localStore(), org, m, keep);
    }

    /* ---- saved views */
    function applyView(v) {
      if (!RA.viewState) return;
      if (!v) {
        setPicked(null); setVbase(null); setFval({}); setPage(1);
        setPrefs({ saved: "" });
        return;
      }
      var st = RA.viewState(v, allFilters, { columns: listColumns(mm).map(colName), sort: (views.list || {}).sort || null });
      var np = Object.assign({}, prefs, st.prefs, { saved: v.id });
      np.columns = np.columns.filter(function (c) { return knownColumn(mm, c); });
      if (!np.columns.length) np.columns = listColumns(mm).map(colName);
      if (availableViews(ctx.meta, m).indexOf(np.view) < 0) np.view = "list";
      st.body = RA.viewBody(np, st.fval, allFilters, st);
      setPrefsState(np);
      var keep = routeSaveable(np, { saved: 1, view: 1, columns: 1, sort: 1 }, remembered.current);
      if (remembered.current) remembered.current = keep;
      saveListPrefs(localStore(), org, m, keep);
      setFval(st.fval);
      setVbase(st);
      setPicked(v);
      setPage(1);
    }
    /** Reload the views; pick: a view id to apply, null for none, undefined to keep the screen (the picked view's
     *  name, sharing and defaults are refreshed). */
    function loadViews(pick) {
      if (!ctx.api.views) return;
      ctx.api.views(m).then(function (l) {
        setVlist(l);
        var find = function (id) { return id && (l.data || []).filter(function (x) { return x.id === id; })[0]; };
        if (pick === undefined) { if (picked) { if (find(picked.id)) setPicked(find(picked.id)); else applyView(null); } return; }
        var v = find(pick);
        if (v) applyView(v);
        else applyView(null);
      }, function () { setVlist({ data: [], default: null, can_share: false }); });
    }
    useEffect(function () {
      var dead = false;
      if (!ctx.api.views || !RA.initialView) return undefined;
      ctx.api.views(m).then(function (l) {
        if (dead) return;
        setVlist(l);
        var id = RA.initialView(l, prefs.saved);
        var v = id && (l.data || []).filter(function (x) { return x.id === id; })[0];
        if (v) applyView(v);
      }, function () { if (!dead) setVlist({ data: [], default: null, can_share: false }); });
      return function () { dead = true; };
    }, [m, ctx.me && ctx.me.org]);
    // the pivot on screen (contract 0120 §10): the person's, else a first one for the model
    var pivotNow = RA.cleanPivot ? RA.cleanPivot(mm, prefs.pivot || RA.pivotDefaults(mm)) : null;
    // a view saved from a drilled list keeps the drill's filter (RA.withRouteFilter)
    function currentView() { return RA.viewBody(Object.assign({}, prefs, { pivot: pivotNow }), fval, allFilters, RA.withRouteFilter ? RA.withRouteFilter(vbase, p.routeFilter) : vbase); }
    var viewDirty = !!(picked && vbase && RA.sameView && !RA.sameView(currentView(), vbase.body));

    useEffect(function () {
      var t = setTimeout(function () { setDq(query.trim()); setPage(1); }, DEBOUNCE_MS);
      return function () { clearTimeout(t); };
    }, [query]);

    // keyboard shortcuts (contract 0147 §2): n a new record, / the search box
    if (RA.useShortcuts) RA.useShortcuts(function () {
      return { "new": canCreate ? function () { ctx.navigate("#/r/" + m + "/new"); } : null,
        search: function () { if (searchRef.current) { searchRef.current.focus(); searchRef.current.select(); } } };
    });

    // rows: the page of the list and report, every card of the board; the group-by view loads rows per group
    useEffect(function () {
      var mine = ++seq.current;
      setSelected({});
      setAllMatching(false);
      setInlineOpen(null);
      if (view === "group" || view === "pivot") { setLoading(false); return; }
      setLoading(true);
      var timeline = view === "calendar" || view === "gantt", whole = board || view === "tree" || timeline;
      // the gallery's first page; it appends the next ones itself (gallery.js, contract 0146 §3)
      ctx.api.list(m, { q: dq || undefined, filter: andFilter(filter, calClause) || undefined, sort: whole ? (view === "calendar" ? cspec.start : undefined) : sortParam(sort),
        assignedTo: assignedTo, tag: tag, withTags: follow || undefined,
        limit: view === "tree" ? TREE_LIMIT : board ? BOARD_LIMIT : timeline ? CAL_LIMIT : gallery ? GPAGE : PAGE_SIZE, offset: whole || gallery ? 0 : (page - 1) * PAGE_SIZE }).then(function (r) {
        if (mine !== seq.current) return;
        (r.data || []).forEach(function (rec) { ctx.cache.put(m, rec); });
        // the order j/k walk on the form (contract 0147 §2); the gallery remembers its appended pages itself
        if (!gallery && RA.rememberOrder) RA.rememberOrder(ctx, m, (r.data || []).map(function (rec) { return rec.name; }));
        setData({ rows: r.data || [], total: r.total != null ? r.total : (r.data || []).length, tags: r.tags || null });
        setErr(null);
        setLoading(false);
      }, function (e) {
        if (mine !== seq.current) return;
        setErr(e);
        setLoading(false);
      });
      // refetch for another org, or once the user has signed in again after this list was refused with 401
    }, [m, dq, filter, calClause, sortParam(sort), page, view, reload, mine, tag, ctx.me && ctx.me.org, err && err.status === 401 ? ctx.me : null]);

    // totals over every matching row: the report's footer and the group-by headers (none in preview)
    var sums = view === "group" || view === "report" ? sumFields(ctx.meta, m, columns) : [];
    var aggKey = view === "group" || view === "report" ? [view, dq, filter, view === "group" ? gfield : "", sums.join(","), reload, mine, tag || ""].join("|") : "";
    useEffect(function () {
      var mine = ++aseq.current;
      setAgg(null);
      setAggErr(null);
      setOpened({});
      gseq.current = {};
      if (!aggKey) return;
      ctx.api.aggregate(m, { q: dq || undefined, filter: filter || undefined, group: view === "group" ? gfield : undefined, assignedTo: assignedTo, tag: tag,
        rollup: view === "group" && !!rollupTree(ctx.meta, m, gfield),
        fns: ["count"].concat(sums.map(function (f) { return "sum:" + f; })) }).then(function (r) {
        if (mine === aseq.current) setAgg(r);
      }, function (e) {
        if (mine === aseq.current) setAggErr(e);
      });
    }, [m, aggKey, ctx.me && ctx.me.org]);

    var groupSort = sortParam(sort);
    useEffect(function () { setOpened({}); gseq.current = {}; }, [groupSort]);

    function loadGroup(key, offset) {
      var k = JSON.stringify(key), mine = (gseq.current[k] || 0) + 1;
      gseq.current[k] = mine;
      setOpened(function (cur) { var n = Object.assign({}, cur); n[k] = Object.assign({ rows: [], total: 0 }, cur[k], { loading: true, error: null }); return n; });
      var gf = groupFilter(gfield, key, (ctx.eng.field(m, gfield) || {}).type, !!rollupTree(ctx.meta, m, gfield));
      ctx.api.list(m, { q: dq || undefined, filter: andFilter(filter, gf), sort: groupSort, assignedTo: assignedTo, tag: tag,
        limit: PAGE_SIZE, offset: offset }).then(function (r) {
        if (gseq.current[k] !== mine) return;
        (r.data || []).forEach(function (rec) { ctx.cache.put(m, rec); });
        setOpened(function (cur) {
          if (!cur[k]) return cur;
          var n = Object.assign({}, cur);
          n[k] = { rows: (offset ? cur[k].rows : []).concat(r.data || []), total: r.total != null ? r.total : (r.data || []).length, loading: false };
          return n;
        });
      }, function (e) {
        if (gseq.current[k] !== mine) return;
        setOpened(function (cur) { if (!cur[k]) return cur; var n = Object.assign({}, cur); n[k] = Object.assign({}, cur[k], { loading: false, error: e }); return n; });
      });
    }
    function toggleGroup(key) {
      var k = JSON.stringify(key);
      if (opened[k]) { delete gseq.current[k]; setOpened(function (cur) { var n = Object.assign({}, cur); delete n[k]; return n; }); return; }
      loadGroup(key, 0);
    }

    if (err && err.status === 403) return h(ForbiddenState, { what: label });
    if (err && err.status === 401) return h("div", { className: "ap-splash" }, h(R.Spinner, { size: "lg", label: T("Menunggu masuk") })); // the shell shows the sign-in dialog; signing in reloads
    if (err && !loading) {
      return h("div", { className: "rk-shell-content" }, h(R.Alert, { tone: "bad", title: "Daftar " + lower(label) + " tidak bisa dimuat",
        actions: h(R.Button, { onClick: function () { setReload(reload + 1); } }, T("Coba lagi")) }, errorMessage(err)));
    }

    function create() { ctx.navigate("#/r/" + m + "/new"); }
    function onFilter(v) { setFval(v); setPage(1); }
    function setSortTo(s) { setPrefs({ sort: sortParam(s) || null }); setPage(1); }
    var filtered = !!(dq || filter || mine || tag);
    var newBtn = canCreate ? h(R.Button, { key: "n", variant: "primary", icon: "add", className: "ap-create", "aria-keyshortcuts": "N", onClick: create }, "Buat " + lower(label)) : null;
    var chips = u.on && view === "list" ? h(ColumnChips, { ctx: ctx, model: m, columns: listColumns(mm), u: u }) : null;

    /* ---- toolbar: search and quick filters, then Urutkan, Kolom, Kelompok and the view switcher */
    var allCols = ["name"].concat(mm.is_submittable ? ["status"] : [], (mm.fields || []).filter(function (f) { return f.type !== "table"; }).map(function (f) { return f.name; }));
    function sortItems() {
      // a masked field (contract 0143) is not offered: the kernel ignores a sort by it
      var items = [{ heading: T("Urutkan menurut") }].concat(columns.filter(function (c) { var fd = eng.field(m, c); return !(fd && fd.masked); }).map(function (c) {
        return { label: colLabel(eng, m, c), checked: !!sort && sort.key === c, onSelect: function () { setSortTo({ key: c, dir: sort && sort.key === c ? sort.dir : "asc" }); } };
      }));
      return items.concat(["-",
        { label: T("Naik"), icon: "arrowup", checked: !!sort && sort.dir === "asc", disabled: !sort, onSelect: function () { setSortTo({ key: sort.key, dir: "asc" }); } },
        { label: T("Turun"), icon: "arrowdown", checked: !!sort && sort.dir === "desc", disabled: !sort, onSelect: function () { setSortTo({ key: sort.key, dir: "desc" }); } }]);
    }
    function columnItems() {
      var items = [{ heading: T("Tampilkan kolom") }].concat(allCols.map(function (c) {
        var on = columns.indexOf(c) >= 0;
        return { label: colLabel(eng, m, c), checked: on, disabled: on && columns.length < 2, onSelect: function () {
          setPrefs({ columns: on ? columns.filter(function (x) { return x !== c; }) : columns.concat([c]) });
        } };
      }));
      if (u.on) {
        items.push("-", { label: T("Jadikan bawaan untuk semua"), icon: "team", disabled: u.busy, onSelect: function () {
          u.quiet(u.edit("custom/" + m + ".rk", function (ex) { return RA.opsListColumns(m, columns, ex); }));
        } });
      }
      return items;
    }
    function boardItems() {
      return [{ heading: T("Kolom papan menurut") }].concat(bfields.map(function (f) {
        return { label: colLabel(eng, m, f), checked: f === spec.group_by, onSelect: function () { setPrefs({ board: f }); } };
      }));
    }
    function laneItems() {
      return [{ heading: T("Kelompokkan menurut") }, { label: T("Tanpa kelompok"), checked: !lane, onSelect: function () { setPrefs({ lane: "" }); } }].concat(laneFields(ctx.meta, m).map(function (f) {
        return { label: colLabel(eng, m, f), checked: f === lane, onSelect: function () { setPrefs({ lane: f }); } };
      }));
    }
    function groupItems() {
      return [{ heading: T("Kelompokkan menurut") }].concat(gfields.map(function (f) {
        return { label: colLabel(eng, m, f), checked: f === gfield, onSelect: function () { setPrefs({ group: f }); } };
      }));
    }
    // rangka.pen: search and "Buat …" in the header; under it the views as tabs, the filters and tools on the right
    var search = h("label", { key: "q", className: "rk-search ap-head-search" }, h(R.Icon, { name: "search" }),
      h("input", { ref: searchRef, placeholder: "Cari " + lower(label) + "…", value: query, onChange: function (e) { setQuery(e.target.value); }, "aria-label": T("Cari"), "aria-keyshortcuts": "/" }));
    // "Ubah langsung" (contract 0119 §2): Daftar and Laporan, when a shown column is list-editable and the person may write
    var BE = RA.bulkedit;
    var editCols = BE && !ctx.readOnly && BE.canWrite(mm) ? columns.filter(function (c) { var fd = eng.field(m, c); return !!fd && BE.isListEditable(mm, fd); }) : [];
    var inlineOn = !!(prefs.inline && editCols.length && (view === "list" || view === "report") && !narrowList);
    var inline = inlineOn ? { open: inlineOpen, setOpen: setInlineOpen, onSaved: function (rec) {
      if (rec) setData(function (cur) { return { rows: cur.rows.map(function (r) { return r.name === rec.name ? rec : r; }), total: cur.total }; });
    } } : null;
    // "Saring" (contract 0147 §1), in the header beside search so the view row keeps one line: not in a change-set
    // preview or offline, where the aggregate is not there
    var panelOn = !!(RA.FilterPanel && !ctx.readOnly && prefs.side && pfields.length);
    var panelId = "ap-fp-" + m;
    var sideBtn = RA.FilterPanel && !ctx.readOnly && pfields.length ? h(R.Button, { key: "side", icon: "filter", className: "ap-side-btn",
      variant: panelOn ? "primary" : undefined, "aria-expanded": panelOn ? "true" : "false", "aria-controls": panelOn ? panelId : undefined,
      onClick: function () { setPrefs({ side: !panelOn }); } }, T("Saring")) : null;
    var canExport = !!(mm.can && mm.can.export) && !ctx.readOnly && !!RA.DownloadMenu && !!ctx.api.exportList;
    var listFile = { q: dq || undefined, filter: filter || undefined, sort: sortParam(sort), columns: (columns || []).map(colName), assignedTo: assignedTo, tag: tag || undefined };
    var tools = h("div", { className: "ap-list-tools" },
      tasksOn ? h(R.Button, { key: "mine", size: "sm", icon: "user", variant: mine ? "primary" : undefined, className: "ap-list-mine",
        "aria-pressed": mine ? "true" : "false", onClick: function () { setPrefs({ mine: !mine }); setPage(1); } }, T("Ditugaskan ke saya")) : null,
      follow && (orgTags.length || tag) ? h(ToolMenu, { key: "tag", icon: "tag", label: RA.follow ? RA.follow.tagFilterText(tag) : T("Label"), items: function () {
        return [{ heading: T("Saring menurut label") }, { label: T("Semua label"), checked: !tag, onSelect: function () { setPrefs({ tag: null }); setPage(1); } }]
          .concat(orgTags.map(function (t) { return { label: t, checked: t === tag, onSelect: function () { setPrefs({ tag: t }); setPage(1); } }; }));
      } }) : null,
      view === "group" && gfields.length ? h(ToolMenu, { key: "g", icon: "group", label: "Kelompok: " + colLabel(eng, m, gfield), items: groupItems }) : null,
      board && bfields.length > 1 ? h(ToolMenu, { key: "b", icon: "group", label: "Papan: " + colLabel(eng, m, spec.group_by), items: boardItems }) : null,
      view === "gantt" ? h(ToolMenu, { key: "l", icon: "group", label: T("Kelompok: {field}", { field: lane ? colLabel(eng, m, lane) : T("tidak ada") }), items: laneItems }) : null,
      board || view === "tree" || view === "calendar" || view === "gantt" || view === "pivot" ? null : h(ToolMenu, { key: "s", icon: "sort", label: T("Urutkan"), title: sort ? "Diurutkan menurut " + colLabel(eng, m, sort.key) : undefined, items: sortItems }),
      board || view === "tree" || view === "calendar" || view === "gantt" || view === "pivot" || gallery ? null : h(ToolMenu, { key: "c", icon: "table", label: T("Kolom"), items: columnItems }));
    // "Unduh" (contract 0024 §7, PDF with the letterhead: contract 0148): the rows on screen, every page of them. In the
    // header beside "Saring" and search, so the view toolbar keeps one row on a laptop
    var dlBtn = canExport && (view === "list" || view === "report") ? h("span", { key: "dl", className: "ap-list-dl" }, h(RA.DownloadMenu, { toast: ctx.toast,
      fetch: function (format, sep) { return ctx.api.exportList(m, listFile, format, sep); }, page: ctx.api.listPageUrl(m, listFile) })) : null;
    // the pivot sits under the Laporan tab as its second form (contract 0120 §10), so the bar keeps one row
    var viewTabs = h(R.ViewSwitcher, { value: view === "pivot" ? "report" : view, label: T("Tampilan"),
      options: viewIds.filter(function (v) { return v !== "pivot"; }).map(function (v) { return { id: v, label: VIEW_LABEL[v], icon: VIEW_ICON[v] }; }),
      onChange: function (v) { setPrefs({ view: v }); setPage(1); } });
    var reportForm = (view === "report" || view === "pivot") && viewIds.indexOf("pivot") >= 0 && R.Segmented
      ? h("div", { className: "ap-report-form-switch" }, h(R.Segmented, { key: view, label: T("Bentuk laporan"), value: view,
        options: [{ value: "report", label: T("Rincian") }, { value: "pivot", label: T("Pivot") }], onChange: function (v) { setPrefs({ view: v }); setPage(1); } }))
      : null;
    var filterBar = h(R.FilterBar, { key: "f", search: false, filters: filters, value: fval, onChange: onFilter });
    var picker = RA.ViewPicker && vlist ? h(RA.ViewPicker, { key: "vp", ctx: ctx, model: m, list: vlist, picked: picked, dirty: viewDirty, readOnly: ctx.readOnly,
      current: currentView, onPick: applyView,
      onSaved: function (v) { loadViews(v.id); }, onRefresh: function () { loadViews(); },
      onDeleted: function () { loadViews(null); } }) : null;
    var toolbar = h("div", { className: "rk-tbar ap-list-bar ap-views" }, picker, viewTabs, filterBar, tools);
    if (p.routeFilter) {
      toolbar = h(React.Fragment, null, toolbar, h("div", { className: "ap-routefilter", role: "status" },
        h(R.Icon, { name: "filter" }),
        h("span", null, p.routeNote ? "Menampilkan " + lower(label) + " yang " + p.routeNote : "Menampilkan " + lower(label) + " yang tersaring"),
        h(R.Button, { size: "sm", variant: "quiet", onClick: function () { ctx.navigate("#/r/" + m); } }, T("Hapus saringan"))));
    }

    var total = view === "group" ? (agg ? agg.count : 0) : data.total;
    var busy = view === "group" ? !agg && !aggErr : loading;
    // "Ubah langsung" sits in the header beside search, so the view toolbar keeps one row on a laptop
    var inlineBtn = editCols.length && (view === "list" || view === "report") && !narrowList ? h(R.Button, { key: "ie", icon: "edit", variant: inlineOn ? "primary" : undefined,
      className: "ap-list-inline", "aria-pressed": inlineOn ? "true" : "false",
      onClick: function () { setInlineOpen(null); setPrefs({ inline: !inlineOn }); } }, T("Ubah langsung")) : null;
    var header = h(R.PageHeader, { title: label, tags: !busy && total ? h("span", { className: "ap-headcount" }, total.toLocaleString("id-ID") + " data") : null,
      subtitle: RA.virtualNote ? RA.virtualNote(mm) || undefined : undefined, // contract 0157 §7: where a virtual model's rows come from
      extra: [sideBtn, inlineBtn, dlBtn, search, newBtn].filter(Boolean) });
    // in Ubah an empty board still shows its columns, so stages can be added and ordered before the first record;
    // a failed aggregate is not an empty list: the group view shows its error and "Coba lagi"
    // the calendar shows its empty period (the range is a filter of its own), never "Belum ada"
    if (!busy && !total && !filtered && !(u.on && board) && !(view === "group" && aggErr) && view !== "calendar") {
      return h(React.Fragment, null, header, h("div", { className: "rk-shell-content" }, chips, toolbar,
        h(R.EmptyState, { title: "Belum ada " + lower(label), actions: canCreate ? h(R.Button, { variant: "primary", icon: "add", className: "ap-create", onClick: create }, T("Buat yang pertama")) : null })));
    }

    var pager = !board && !gallery && view !== "group" && view !== "tree" && view !== "calendar" && view !== "gantt" && data.total > PAGE_SIZE
      ? h(R.Pagination, { key: "pg:" + dq + "|" + filter + "|" + sortParam(sort), total: data.total, page: page, pageSize: PAGE_SIZE, jumper: false, onChange: setPage }) : null;

    /* ---- selection: the bulk bar shows the count and clears it (bulk actions need their own design) */
    var picked = data.rows.filter(function (r) { return selected[r.name]; });
    function onSelect(names, on) {
      setSelected(function (cur) { var n = Object.assign({}, cur); names.forEach(function (x) { if (on) n[x] = true; else delete n[x]; }); return n; });
    }
    // "Ajukan": drafts among the picked rows, one request (POST /r/{model}/submit), a result per row; warn-only refusals
    // can be sent again with force after the user confirms them in the dialog
    var drafts = picked.filter(function (r) { return Number(r.docstatus || 0) === 0; });
    var canSubmit = mm.is_submittable && !(mm.can && mm.can.submit === false) && !ctx.readOnly;
    function submitPicked(names, force) {
      if (bulkBusy || !names.length) return;
      setBulkBusy(true);
      var titles = {}; // the row's title as the list shows it (a draft's DRAFT-xxxxx code means nothing to the user)
      data.rows.forEach(function (r) { if (names.indexOf(r.name) >= 0) titles[r.name] = ctx.eng.title(m, r) || r.name; });
      if (bulkResult && bulkResult.titles) Object.keys(bulkResult.titles).forEach(function (k) { if (!titles[k]) titles[k] = bulkResult.titles[k]; });
      ctx.api.submitMany(m, names, force).then(function (res) {
        var sum = bulkSubmitSummary(res);
        sum.titles = titles;
        setBulkResult(sum);
        setSelected({});
        setReload(function (x) { return x + 1; });
      }, function (e) { ctx.toast("bad", T("Gagal mengajukan"), (e && e.message) || ""); }).then(function () { setBulkBusy(false); });
    }
    // "Ubah kolom" (contract 0119 §6): the picked rows, or every record the list matches once the whole page is picked
    var canBulkEdit = !!(BE && !ctx.readOnly && BE.canWrite(mm) && BE.bulkEditableFields(mm).length && RA.BulkEditDialog);
    var pageAll = data.rows.length > 0 && picked.length === data.rows.length;
    var matchAll = allMatching && pageAll && data.total > data.rows.length;
    var bulkCount = matchAll ? data.total : picked.length;
    var bulkSel = matchAll ? { where: { filter: filter || "", q: dq || "", assignedTo: assignedTo || "" } } : { names: picked.map(function (r) { return r.name; }) };
    var bulk = view === "list" ? h(R.BulkBar, { count: bulkCount },
      canSubmit && !matchAll ? h(R.Button, { size: "sm", variant: "primary", disabled: !drafts.length || bulkBusy, loading: bulkBusy,
        title: drafts.length ? undefined : T("Yang dipilih sudah diajukan semua"),
        onClick: function () { submitPicked(drafts.map(function (r) { return r.name; }), false); } }, drafts.length ? "Ajukan " + drafts.length + " draf" : T("Ajukan")) : null,
      canBulkEdit ? h(R.Button, { size: "sm", icon: "edit", className: "ap-bulk-edit", onClick: function () { setBulkEditing(true); } }, T("Ubah kolom")) : null,
      canBulkEdit && pageAll && data.total > data.rows.length ? (matchAll
        ? h(R.Button, { size: "sm", variant: "quiet", onClick: function () { setAllMatching(false); } }, T("Pilih halaman ini saja"))
        : h(R.Button, { size: "sm", variant: "quiet", onClick: function () { setAllMatching(true); } }, T("Pilih semua {n} yang cocok", { n: data.total.toLocaleString("id-ID") }))) : null,
      h(R.Button, { size: "sm", variant: "quiet", onClick: function () { setSelected({}); setAllMatching(false); } }, T("Hapus pilihan"))) : null;
    var bulkEditDialog = bulkEditing && canBulkEdit ? h(RA.BulkEditDialog, { ctx: ctx, model: m, selection: bulkSel, count: bulkCount,
      onClose: function () { setBulkEditing(false); },
      onEnded: function () { setSelected({}); setAllMatching(false); setReload(function (x) { return x + 1; }); } }) : null;
    var forceable = bulkResult ? bulkResult.failed.filter(function (f) { return f.force; }) : [];
    var bulkDialog = bulkResult ? h(R.Dialog, { title: T("Hasil pengajuan"), onClose: function () { if (!bulkBusy) setBulkResult(null); },
      footer: [
        forceable.length ? h(R.Button, { key: "f", disabled: bulkBusy, loading: bulkBusy, onClick: function () { submitPicked(forceable.map(function (f) { return f.name; }), true); } },
          "Ajukan tetap " + forceable.length) : null,
        h(R.Button, { key: "c", variant: "primary", disabled: bulkBusy, onClick: function () { setBulkResult(null); } }, T("Tutup"))
      ].filter(Boolean) },
      h("p", { className: "ap-bulk-sum" }, [bulkResult.ok.length + " diajukan", bulkResult.held.length ? bulkResult.held.length + " menunggu persetujuan" : null,
        bulkResult.failed.length ? bulkResult.failed.length + " ditolak" : null].filter(Boolean).join(" · ")),
      h("ul", { className: "ap-bulk-list" },
        bulkResult.failed.map(function (f) { return h("li", { key: "f" + f.name, className: f.force ? "is-held" : "is-bad" }, h("b", null, bulkResult.titles[f.name] || f.name), h("span", null, f.message + (f.force ? " (peringatan; bisa diajukan tetap)" : ""))); }),
        bulkResult.held.map(function (f) { return h("li", { key: "h" + f.name, className: "is-held" }, h("b", null, bulkResult.titles[f.name] || f.name), h("span", null, T("Menunggu persetujuan"))); }),
        bulkResult.ok.map(function (f) { return h("li", { key: "o" + f.name, className: "is-ok" }, h("b", null, f.number), h("span", null, T("Diajukan"))); }))) : null;

    /* ---- calendar and Gantt: moved records replace their row; read only per contract 0118 §4 */
    function movedRow(rec) { setData(function (cur) { return { rows: cur.rows.map(function (r) { return r.name === rec.name ? rec : r; }), total: cur.total }; }); }
    function fixedField(f) { var fd = f && eng.field(m, f); return !!fd && (!!fd.read_only || !!fd.compute); }
    function scheduleReadOnly(sp) { return !!ctx.readOnly || !!(mm.can && mm.can.write === false) || fixedField(sp.start) || fixedField(sp.end); }

    var body;
    if (board) {
      body = loading ? h("div", { className: "pv-board" }, [0, 1, 2, 3].map(function (i) { return h(R.Skeleton, { key: i, variant: "card", height: 180 }); }))
        : h(Kanban, { key: spec.group_by, model: m, spec: spec, rows: data.rows, onMoved: function (rec) {
          setData(function (cur) { return { rows: cur.rows.map(function (r) { return r.name === rec.name ? rec : r; }), total: cur.total }; });
        } });
    } else if (view === "calendar" && RA.CalendarView) {
      body = h(RA.CalendarView, { ctx: ctx, model: m, spec: cspec, rows: data.rows, total: data.total, loading: loading, mode: prefs.cal, at: calAt,
        readOnly: scheduleReadOnly(cspec), onMode: function (x) { setPrefs({ cal: x }); }, onAt: setCalAt, onMoved: movedRow });
    } else if (view === "gantt" && RA.GanttView) {
      body = h(RA.GanttView, { ctx: ctx, model: m, spec: gspec, rows: data.rows, total: data.total, loading: loading, lane: lane, scale: prefs.scale,
        readOnly: scheduleReadOnly(gspec), onScale: function (x) { setPrefs({ scale: x }); }, onMoved: movedRow });
    } else if (gallery && RA.GalleryView) {
      body = h(RA.GalleryView, { ctx: ctx, model: m, spec: galSpec, rows: data.rows, total: data.total, loading: loading,
        query: { q: dq, filter: filter, sort: sortParam(sort), assignedTo: assignedTo } });
    } else if (view === "tree" && RA.TreeView) {
      body = h(RA.TreeView, { ctx: ctx, model: m, rows: data.rows, total: data.total, loading: loading, onChanged: function () { setReload(function (x) { return x + 1; }); } });
    } else if (view === "group") {
      body = h(GroupView, { ctx: ctx, model: m, field: gfield, agg: agg, error: aggErr, columns: columns, opened: opened,
        onToggle: toggleGroup, onMore: function (key) { var st = opened[JSON.stringify(key)]; loadGroup(key, st ? st.rows.length : 0); },
        onRetry: function () { setReload(reload + 1); } });
    } else if (view === "pivot" && RA.PivotView) {
      body = h(RA.PivotView, { ctx: ctx, model: m, pivot: pivotNow, q: dq, filter: filter, assignedTo: assignedTo, tag: tag, reload: reload,
        onChange: function (next) { setPrefs({ pivot: next }); } });
    } else if (view === "report") {
      body = h(ReportView, { ctx: ctx, model: m, columns: columns, rows: data.rows, loading: loading, agg: agg, footer: pager, inline: inline,
        onColumns: function (next) { setPrefs({ columns: next }); } });
    } else {
      body = h(ListTable, { ctx: ctx, model: m, columns: columns, rows: data.rows, tags: data.tags, loading: loading, sort: sort, selected: selected, onSelect: onSelect,
        onSort: function (key) { setSortTo(nextSort(sort, key)); }, footer: pager, inline: inline });
    }
    if (panelOn) {
      var panel = h(RA.FilterPanel, { key: "fp", ctx: ctx, model: m, id: panelId, fields: pfields, sel: fval, q: dq, assignedTo: assignedTo,
        filterFor: function (key) { return andFilter(andFilter(vbase ? vbase.extra : "", buildFilter(RA.withoutKey(fval, key), allFilters)), p.routeFilter || ""); },
        onToggle: function (key, v) {
          var cur = (fval[key] || []).slice(), i = cur.indexOf(v);
          if (i >= 0) cur.splice(i, 1); else cur.push(v);
          var n = Object.assign({}, fval); n[key] = cur; onFilter(n);
        },
        onClear: function (key) { var n = Object.assign({}, fval); n[key] = []; onFilter(n); } });
      return h(React.Fragment, null, header, h("div", { className: "rk-shell-content" }, chips, toolbar,
        h("div", { className: "ap-side-wrap" }, panel, h("div", { className: "ap-side-main" }, reportForm, bulk, body))), bulkDialog, bulkEditDialog);
    }
    return h(React.Fragment, null, header, h("div", { className: "rk-shell-content" }, chips, toolbar, reportForm, bulk, body), bulkDialog, bulkEditDialog);
  }

  /* ---------------------------------------------------------------- Ubah: list columns as chips (order, hide) */
  function ColumnChips(p) {
    var ctx = p.ctx, m = p.model, u = p.u, seen = {};
    function key(c) { return typeof c === "string" ? c : c && c.field; }
    var cols = p.columns.filter(function (c) { if (seen[key(c)]) return false; seen[key(c)] = 1; return true; });
    function save(next) { u.quiet(u.edit("custom/" + m + ".rk", function (ex) { return RA.opsListColumns(m, next, ex); })); }
    return h("div", { className: "ap-ubah-chips", role: "list", "aria-label": T("Kolom daftar") }, cols.map(function (c, i) {
      var lab = colLabel(ctx.eng, m, key(c));
      return h("div", { key: key(c), className: "ap-ubah-chip", role: "listitem" },
        h("span", { className: "ap-ubah-chip-t" }, lab),
        h(R.Button, { size: "sm", "aria-label": "Geser " + lab + " ke kiri", title: T("Geser ke kiri"), disabled: u.busy || i === 0, onClick: function () { save(RA.moveItem(cols, i, i - 1)); } }, "←"),
        h(R.Button, { size: "sm", "aria-label": "Geser " + lab + " ke kanan", title: T("Geser ke kanan"), disabled: u.busy || i === cols.length - 1, onClick: function () { save(RA.moveItem(cols, i, i + 1)); } }, "→"),
        h(R.Button, { size: "sm", variant: "quiet", "aria-label": "Sembunyikan " + lab, disabled: u.busy || cols.length < 2, onClick: function () { save(cols.filter(function (_, j) { return j !== i; })); } }, T("Sembunyikan")));
    }));
  }

  RA.ListView = ListView;
  RA.ToolMenu = ToolMenu;
  RA.Kanban = Kanban;
  RA.cellFor = cellFor;
  RA.useNarrow = useNarrow;
  RA.ForbiddenState = ForbiddenState;
})(window);
