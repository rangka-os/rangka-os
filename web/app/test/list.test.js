const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const SRC = fs.readFileSync(path.join(__dirname, "..", "list.js"), "utf8");
function load() {
  const w = {};
  vm.runInNewContext(SRC, { window: w }, { filename: "list.js" });
  return w.RangkaApp;
}

test("inClause quotes values and escapes quotes and backslashes", () => {
  const A = load();
  assert.strictEqual(A.inClause("status", ["paid"]), "status in ['paid']");
  assert.strictEqual(A.inClause("stage", ["a", "b"]), "stage in ['a', 'b']");
  assert.strictEqual(A.inClause("customer", ["Toko O'Neil"]), "customer in ['Toko O\\'Neil']");
  assert.strictEqual(A.celQuote("a\\b"), "'a\\\\b'");
});

test("buildFilter joins one clause per filter with &&, skips empty selections, maps status to the derived field", () => {
  const A = load();
  const filters = [{ key: "__status", field: "status" }, { key: "owner" }, { key: "stage" }];
  assert.strictEqual(A.buildFilter({}, filters), "");
  assert.strictEqual(A.buildFilter({ __status: ["paid"] }, filters), "status in ['paid']");
  assert.strictEqual(A.buildFilter({ __status: ["paid", "overdue"], owner: [], stage: ["won"] }, filters),
    "status in ['paid', 'overdue'] && stage in ['won']");
});

test("a multilink quick filter matches with has / has_any (contract 0115 §4)", () => {
  const A = load();
  assert.strictEqual(A.hasClause("tags", ["kopi"]), "tags.has('kopi')");
  assert.strictEqual(A.hasClause("tags", ["kopi", "O'Neil"]), "tags.has_any(['kopi', 'O\\'Neil'])");
  const filters = [{ key: "stage" }, { key: "tags", multi: true }];
  assert.strictEqual(A.buildFilter({ stage: ["won"], tags: ["kopi"] }, filters), "stage in ['won'] && tags.has('kopi')");
  assert.strictEqual(A.buildFilter({ tags: ["kopi", "promo"] }, filters), "tags.has_any(['kopi', 'promo'])");
  assert.strictEqual(A.buildFilter({ tags: [] }, filters), "");
});

test("sort helpers: parse, format, toggle", () => {
  const A = load();
  assert.strictEqual(A.parseSort(undefined), null);
  assert.deepStrictEqual({ ...A.parseSort("-posting_date") }, { key: "posting_date", dir: "desc" });
  assert.strictEqual(A.sortParam({ key: "posting_date", dir: "desc" }), "-posting_date");
  assert.strictEqual(A.sortParam({ key: "total", dir: "asc" }), "total");
  assert.strictEqual(A.sortParam(null), undefined);
  assert.deepStrictEqual({ ...A.nextSort(null, "a") }, { key: "a", dir: "asc" });
  assert.deepStrictEqual({ ...A.nextSort({ key: "a", dir: "asc" }, "a") }, { key: "a", dir: "desc" });
  assert.deepStrictEqual({ ...A.nextSort({ key: "a", dir: "desc" }, "b") }, { key: "b", dir: "asc" });
});

test("listColumns uses views.list.columns, else name + in_list fields", () => {
  const A = load();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(A.listColumns({ views: { list: { columns: ["name", "x"] } }, fields: [] }))), ["name", "x"]);
  assert.deepStrictEqual(JSON.parse(JSON.stringify(A.listColumns({ fields: [{ name: "a", in_list: true }, { name: "b" }] }))), ["name", "a"]);
});

test("kanbanColumns: views.kanban.columns order, values left out hidden; else every option", () => {
  const A = load();
  const plain = (x) => JSON.parse(JSON.stringify(x));
  const gf = { options: [{ value: "a" }, { value: "b" }, { value: "c" }] };
  assert.deepStrictEqual(plain(A.kanbanColumns({ group_by: "s" }, gf)).map((o) => o.value), ["a", "b", "c"]);
  assert.deepStrictEqual(plain(A.kanbanColumns({ group_by: "s", columns: ["c", "a", "zz"] }, gf)).map((o) => o.value), ["c", "a"]);
});

/* ---------------------------------------------------------------- list views (Task 8) */
const META = {
  models: {
    sales_invoice: {
      is_submittable: true,
      fields: [
        { name: "customer", type: "link", to: "customer" }, { name: "posting_date", type: "date" },
        { name: "grand_total", type: "currency" }, { name: "paid_amount", type: "money" }, { name: "notes", type: "text" },
        { name: "discount", type: "percent" }, { name: "qty", type: "int" }, { name: "items", type: "table", of: "x" },
        { name: "is_return", type: "check" }, { name: "channel", type: "select", options: [{ value: "a" }] }],
      views: { list: { columns: ["name", "customer", "posting_date", "status", "grand_total", "paid_amount", "notes"], sort: "-posting_date" } }
    },
    deal: {
      fields: [{ name: "stage", type: "select", options: [] }, { name: "value", type: "currency" }],
      views: { default: "kanban", kanban: { group_by: "stage" }, list: { columns: ["name", "stage", "value"] } }
    },
    lead: { fields: [{ name: "lead_name", type: "data", in_list: true }], views: { default: "list" } }
  }
};
function memStorage(init) {
  const data = Object.assign({}, init);
  return { data, getItem: (k) => (k in data ? data[k] : null), setItem: (k, v) => { data[k] = String(v); } };
}
const plain = (x) => JSON.parse(JSON.stringify(x));

test("loadListPrefs drops unknown fields", () => {
  const A = load();
  const st = memStorage({ "rk.list.kopi.sales_invoice": JSON.stringify({ view: "report", sort: "-gone", columns: ["name", "gone", "grand_total", "items"], group: "nope" }) });
  const p = plain(A.loadListPrefs(st, "kopi", "sales_invoice", META));
  assert.strictEqual(p.view, "report");
  assert.deepStrictEqual(p.columns, ["name", "grand_total"], "unknown fields and table fields are dropped");
  assert.strictEqual(p.sort, "-posting_date", "an unknown sort falls back to views.list.sort");
  assert.strictEqual(p.group, null, "an unknown group is dropped");
  const ok = memStorage({ "rk.list.kopi.sales_invoice": JSON.stringify({ view: "group", sort: "grand_total", columns: ["customer"], group: "status" }) });
  assert.deepStrictEqual(plain(A.loadListPrefs(ok, "kopi", "sales_invoice", META)), { view: "group", sort: "grand_total", columns: ["customer"], group: "status", board: null, saved: null, mine: false, cal: "month", scale: "week", lane: null, inline: false, pivot: null, side: false });
  // kanban is not a view of a model without views.kanban and without a select field
  const kb = memStorage({ "rk.list.kopi.lead": JSON.stringify({ view: "kanban" }) });
  assert.strictEqual(A.loadListPrefs(kb, "kopi", "lead", META).view, "list");
});

test("loadListPrefs keeps Ditugaskan ke saya (contract 0113 §8)", () => {
  const A = load();
  const mem = {};
  const st = { getItem: (k) => mem[k] || null, setItem: (k, v) => { mem[k] = v; } };
  A.saveListPrefs(st, "kopi", "deal", { view: "list", columns: ["name"], mine: true });
  assert.strictEqual(A.loadListPrefs(st, "kopi", "deal", META).mine, true);
  A.saveListPrefs(st, "kopi", "deal", { view: "list", columns: ["name"], mine: "yes" });
  assert.strictEqual(A.loadListPrefs(st, "kopi", "deal", META).mine, false);
});

test("loadListPrefs keeps Ubah langsung (contract 0119 §2)", () => {
  const A = load();
  const mem = {};
  const st = { getItem: (k) => mem[k] || null, setItem: (k, v) => { mem[k] = v; } };
  A.saveListPrefs(st, "kopi", "deal", { view: "list", columns: ["name"], inline: true });
  assert.strictEqual(A.loadListPrefs(st, "kopi", "deal", META).inline, true);
  A.saveListPrefs(st, "kopi", "deal", { view: "list", columns: ["name"], inline: 1 });
  assert.strictEqual(A.loadListPrefs(st, "kopi", "deal", META).inline, false);
});

test("loadListPrefs falls back to views.default", () => {
  const A = load();
  const empty = memStorage();
  assert.deepStrictEqual(plain(A.loadListPrefs(empty, "kopi", "deal", META)), { view: "kanban", sort: null, columns: ["name", "stage", "value"], group: null, board: null, saved: null, mine: false, cal: "month", scale: "week", lane: null, inline: false, pivot: null, side: false });
  assert.strictEqual(A.loadListPrefs(empty, "kopi", "sales_invoice", META).view, "list");
  assert.deepStrictEqual(plain(A.loadListPrefs(empty, "kopi", "lead", META).columns), ["name", "lead_name"]);
  // broken JSON, a throwing storage and no storage at all give the defaults too
  const broken = memStorage({ "rk.list.kopi.deal": "{nope" });
  assert.strictEqual(A.loadListPrefs(broken, "kopi", "deal", META).view, "kanban");
  const throws = { getItem: () => { throw new Error("blocked"); }, setItem: () => { throw new Error("blocked"); } };
  assert.strictEqual(A.loadListPrefs(throws, "kopi", "deal", META).view, "kanban");
  assert.strictEqual(A.loadListPrefs(null, "kopi", "deal", META).view, "kanban");
  assert.doesNotThrow(() => A.saveListPrefs(throws, "kopi", "deal", { view: "list" }));
});

test("saveListPrefs writes rk.list.<org>.<model> and loadListPrefs reads it back", () => {
  const A = load();
  const st = memStorage();
  A.saveListPrefs(st, "kopi", "deal", { view: "report", sort: "-value", columns: ["name", "value"], group: "stage" });
  assert.deepStrictEqual(JSON.parse(st.data["rk.list.kopi.deal"]), { view: "report", sort: "-value", columns: ["name", "value"], group: "stage", board: null, saved: null, mine: false, cal: "month", scale: "week", lane: null, inline: false, pivot: null, side: false });
  assert.deepStrictEqual(plain(A.loadListPrefs(st, "kopi", "deal", META)), { view: "report", sort: "-value", columns: ["name", "value"], group: "stage", board: null, saved: null, mine: false, cal: "month", scale: "week", lane: null, inline: false, pivot: null, side: false });
  // the saved view picked last ("terakhir dipakai", contract 0102 §8); "" is Semua data
  A.saveListPrefs(st, "kopi", "deal", { view: "list", saved: "vw_1" });
  assert.strictEqual(A.loadListPrefs(st, "kopi", "deal", META).saved, "vw_1");
  A.saveListPrefs(st, "kopi", "deal", { view: "list", saved: "" });
  assert.strictEqual(A.loadListPrefs(st, "kopi", "deal", META).saved, "");
  assert.strictEqual(A.loadListPrefs(st, "other-org", "deal", META).view, "kanban", "another org has its own settings");
});

test("groupFilter quotes and escapes", () => {
  const A = load();
  assert.strictEqual(A.groupFilter("name", "O'Neil"), "name == 'O\\'Neil'");
  assert.strictEqual(A.groupFilter("status", "paid"), "status == 'paid'");
  assert.strictEqual(A.groupFilter("is_return", true), "is_return == true");
  assert.strictEqual(A.groupFilter("qty", 3), "qty == 3");
});

test("groupFilter null", () => {
  const A = load();
  assert.strictEqual(A.groupFilter("status", null), "status == null");
});

test("availableViews: Papan with views.kanban or a writable select field with options", () => {
  const A = load();
  assert.deepStrictEqual(plain(A.availableViews(META, "sales_invoice")), ["list", "kanban", "group", "report"], "channel is a select with options");
  assert.deepStrictEqual(plain(A.availableViews(META, "deal")), ["list", "kanban", "group", "report"]);
  assert.deepStrictEqual(plain(A.availableViews(META, "lead")), ["list", "group", "report"], "no select field: no board");
});

/* ---------------------------------------------------------------- Papan without views.kanban */
const BOARD_META = {
  models: {
    task: {
      title_field: "subject",
      fields: [
        { name: "subject", type: "data" }, { name: "owner", type: "link", to: "user" }, { name: "due", type: "date" },
        { name: "state", type: "select", options: [{ value: "todo" }, { value: "doing" }, { value: "done" }] },
        { name: "priority", type: "select", options: [{ value: "low" }, { value: "high" }] },
        { name: "empty_sel", type: "select", options: [] },
        { name: "locked", type: "select", read_only: true, options: [{ value: "x" }] },
        { name: "secret", type: "select", hidden: true, options: [{ value: "x" }] },
        { name: "derived", type: "select", compute: "a", options: [{ value: "x" }] }],
      views: { list: { columns: ["name", "subject", "state", "owner", "due"] } }
    },
    deal: {
      fields: [{ name: "stage", type: "select", options: [{ value: "new" }] }, { name: "source", type: "select", options: [{ value: "web" }] }],
      views: { kanban: { group_by: "stage", title: "name", card: ["source"], columns: ["new"] } }
    }
  }
};

test("boardFields: views.kanban.group_by first, then writable visible selects with options", () => {
  const A = load();
  assert.deepStrictEqual(plain(A.boardFields(BOARD_META, "task")), ["state", "priority"]);
  assert.deepStrictEqual(plain(A.boardFields(BOARD_META, "deal")), ["stage", "source"]);
  assert.deepStrictEqual(plain(A.boardFields(BOARD_META, "nope")), []);
});

test("boardSpec: views.kanban as written, else a board on the chosen or first select field", () => {
  const A = load();
  assert.deepStrictEqual(plain(A.boardSpec(BOARD_META, "deal")), { group_by: "stage", title: "name", card: ["source"], columns: ["new"], fromView: true });
  assert.deepStrictEqual(plain(A.boardSpec(BOARD_META, "deal", "stage")).fromView, true);
  assert.deepStrictEqual(plain(A.boardSpec(BOARD_META, "deal", "source")), { group_by: "source", card: [], fromView: false });
  // no views.kanban: the first select, cards from the list columns past name, the title field and the group field
  assert.deepStrictEqual(plain(A.boardSpec(BOARD_META, "task")), { group_by: "state", card: ["owner", "due"], fromView: false });
  assert.deepStrictEqual(plain(A.boardSpec(BOARD_META, "task", "priority")).group_by, "priority");
  assert.deepStrictEqual(plain(A.boardSpec(BOARD_META, "task", "locked")).group_by, "state", "a read-only field is not offered");
  assert.strictEqual(A.boardSpec(META, "lead"), null);
});

test("loadListPrefs keeps a board field the model still has, drops others", () => {
  const A = load();
  const st = memStorage({ "rk.list.kopi.task": JSON.stringify({ view: "kanban", board: "priority" }) });
  const p = plain(A.loadListPrefs(st, "kopi", "task", BOARD_META));
  assert.strictEqual(p.view, "kanban", "a model without views.kanban keeps the person's Papan");
  assert.strictEqual(p.board, "priority");
  const gone = memStorage({ "rk.list.kopi.task": JSON.stringify({ view: "kanban", board: "locked" }) });
  assert.strictEqual(A.loadListPrefs(gone, "kopi", "task", BOARD_META).board, null);
  assert.strictEqual(A.loadListPrefs(memStorage(), "kopi", "task", BOARD_META).view, "list", "the default view stays Daftar without views.kanban");
});

test("sumFields picks currency columns only", () => {
  const A = load();
  // money (Decimal) is not summable by the aggregate endpoint; text and date are not numbers; qty is not a column
  assert.deepStrictEqual(plain(A.sumFields(META, "sales_invoice")), ["grand_total"]);
  assert.deepStrictEqual(plain(A.sumFields(META, "deal")), ["value"]);
  assert.deepStrictEqual(plain(A.sumFields(META, "lead")), []);
});

test("sumFields follows the person's columns when given", () => {
  const A = load();
  // the group-by headers and the report footer sum the same columns: the person's, not the metadata default
  assert.deepStrictEqual(plain(A.sumFields(META, "sales_invoice", ["name", "customer"])), []);
  assert.deepStrictEqual(plain(A.sumFields(META, "sales_invoice", ["grand_total", "customer"])), ["grand_total"]);
});

test("mergeCheckGroups folds the unset group into Tidak", () => {
  const A = load();
  const merged = plain(A.mergeCheckGroups([
    { key: true, label: "true", count: 5, values: { "sum:grand_total": 500 } },
    { key: false, label: "false", count: 3, values: { "sum:grand_total": 300 } },
    { key: null, label: "(kosong)", count: 2, values: { "sum:grand_total": 20 } },
  ]));
  assert.deepStrictEqual(merged, [
    { key: true, label: "true", count: 5, values: { "sum:grand_total": 500 } },
    { key: false, label: "false", count: 5, values: { "sum:grand_total": 320 } },
  ]);
  // only unset rows: still one "Tidak" group
  assert.deepStrictEqual(plain(A.mergeCheckGroups([{ key: null, label: "(kosong)", count: 2, values: {} }])),
    [{ key: false, label: "(kosong)", count: 2, values: {} }]);
});

test("groupFilter for a check field's Tidak group matches unset rows too", () => {
  const A = load();
  assert.strictEqual(A.groupFilter("is_return", false, "check"), "is_return != true");
  assert.strictEqual(A.groupFilter("is_return", true, "check"), "is_return == true");
  assert.strictEqual(A.groupFilter("is_return", false), "is_return == false");
});

test("groupFields: status for submittable models, then select, link and check fields", () => {
  const A = load();
  assert.deepStrictEqual(plain(A.groupFields(META, "sales_invoice")), ["status", "customer", "is_return", "channel"]);
  assert.deepStrictEqual(plain(A.groupFields(META, "lead")), []);
});

test("cardSlots: phone card shows the party as title, the first amount, the status and up to two more", () => {
  const A = load();
  const slots = (...a) => JSON.parse(JSON.stringify(A.cardSlots(...a))); // plain objects: the vm realm differs
  const meta = { models: { sales_invoice: { is_submittable: true, fields: [
    { name: "customer", type: "link", to: "customer" }, { name: "invoice_type", type: "select", options: [] },
    { name: "outstanding", type: "currency" }, { name: "grand_total", type: "currency" }, { name: "due_date", type: "date" },
    { name: "stage", type: "select", chip: true, options: [] }] },
    outlet_sales: { fields: [{ name: "outlet", type: "link", to: "outlet" }, { name: "date", type: "date" },
      { name: "net", type: "currency" }, { name: "stage", type: "select", chip: true, options: [] }] },
    note: { fields: [{ name: "subject", type: "data" }] } } };
  const s = slots(meta, "sales_invoice", ["name", "customer", "outstanding", "due_date", "status", "grand_total"]);
  assert.deepStrictEqual(s, { title: "customer", amount: "outstanding", status: "status", meta: ["name", "due_date"] });
  // status beyond the first four columns still shows; a second amount is not the card's amount
  const t = slots(meta, "sales_invoice", ["name", "customer", "invoice_type", "grand_total", "outstanding", "status"]);
  assert.deepStrictEqual(t, { title: "customer", amount: "grand_total", status: "status", meta: ["name", "invoice_type"] });
  // no derived status: the first chip select stands in
  assert.deepStrictEqual(slots(meta, "outlet_sales", ["outlet", "date", "net", "stage"]),
    { title: "outlet", amount: "net", status: "stage", meta: ["date"] });
  // only the number: it is the title
  assert.deepStrictEqual(slots(meta, "note", ["name"]), { title: "name", amount: null, status: null, meta: [] });
  assert.deepStrictEqual(slots(meta, "note", ["name", "subject"]), { title: "subject", amount: null, status: null, meta: ["name"] });
});

test("cardSlots: the amount comes from past the first four when none of them is money", () => {
  const A = load();
  const meta = { models: { sales_invoice: { is_submittable: true, fields: [{ name: "customer", type: "link", to: "customer" },
    { name: "posting_date", type: "date" }, { name: "grand_total", type: "currency" }] } } };
  assert.deepStrictEqual(JSON.parse(JSON.stringify(A.cardSlots(meta, "sales_invoice", ["name", "customer", "posting_date", "status", "grand_total"]))),
    { title: "customer", amount: "grand_total", status: "status", meta: ["name", "posting_date"] });
});

test("cardSlots: a rupiah column is the amount even when a quantity comes first (audit F3)", () => {
  const A = load();
  const meta = { models: { stock_entry: { fields: [{ name: "item", type: "link", to: "item" }, { name: "qty", type: "int" },
    { name: "posting_date", type: "date" }, { name: "value", type: "currency" }] } } };
  const s = JSON.parse(JSON.stringify(A.cardSlots(meta, "stock_entry", ["item", "qty", "posting_date", "value"])));
  assert.strictEqual(s.amount, "value");
  assert.strictEqual(s.title, "item");
  // with no rupiah column a number still is the amount
  const n = JSON.parse(JSON.stringify(A.cardSlots(meta, "stock_entry", ["item", "qty", "posting_date"])));
  assert.strictEqual(n.amount, "qty");
});

test("bulkSubmitSummary: per row submitted, held, refused (warn-only can be forced)", () => {
  const A = load(), plain = (x) => JSON.parse(JSON.stringify(x));
  const s = A.bulkSubmitSummary({ results: [
    { name: "DRAFT-1", status: 200, new_name: "SLIP-0001" },
    { name: "DRAFT-2", status: 202, approval: { name: "APR-1" } },
    { name: "DRAFT-3", status: 422, error: { errors: [{ message: "Jam wajib diisi" }], warnings: [] } },
    { name: "DRAFT-4", status: 422, error: { errors: [], warnings: [{ message: "Melebihi plafon" }], needs_force: true } },
    { name: "DRAFT-5", status: 404, error: { code: "not_found", message: "not found" } }] });
  assert.deepStrictEqual(plain(s.ok), [{ name: "DRAFT-1", number: "SLIP-0001" }]);
  assert.deepStrictEqual(plain(s.held), [{ name: "DRAFT-2" }]);
  assert.deepStrictEqual(plain(s.failed), [
    { name: "DRAFT-3", message: "Jam wajib diisi", force: false },
    { name: "DRAFT-4", message: "Melebihi plafon", force: true },
    { name: "DRAFT-5", message: "not found", force: false }]);
});

const WF_META = { models: { tagihan: {
  fields: [
    { name: "supplier", type: "link", to: "supplier", in_list: true },
    { name: "state", type: "select", read_only: true, options: [{ value: "draft", label: { id: "Draf" } }, { value: "diperiksa", label: { id: "Diperiksa" } }] },
    { name: "jenis", type: "select", options: [{ value: "a", label: { id: "A" } }] }
  ],
  workflow: { field: "state", initial: "draft", states: [], transitions: [] }
} } };

test("the workflow field is a quick-filter chip without chip or in_list", () => {
  const A = load(), mm = WF_META.models.tagihan;
  assert.strictEqual(A.isQuickSelect(mm, mm.fields[1]), true);
  assert.strictEqual(A.isQuickSelect(mm, mm.fields[2]), false, "an ordinary select without chip/in_list is not");
  assert.strictEqual(A.isQuickSelect(mm, { ...mm.fields[2], chip: true }), true);
});

test("the workflow field is a board column field even when read_only, and comes first", () => {
  const A = load();
  assert.deepStrictEqual([...A.boardFields(WF_META, "tagihan")], ["state", "jenis"]);
  assert.strictEqual(A.boardSpec(WF_META, "tagihan", "state").group_by, "state");
  assert.strictEqual(A.boardSpec(WF_META, "tagihan").group_by, "state");
  assert.strictEqual(A.movableBoard(WF_META, "tagihan", "state"), false, "a card moves by transition, not by dragging");
  assert.strictEqual(A.movableBoard(WF_META, "tagihan", "jenis"), true);
});

// Contract 0122 §3 x 0102, 0113, 0118, 0120: a list opened from a drill shows exactly the records the dashboard counted:
// the remembered saved view, Ditugaskan ke saya and the calendar's month do not narrow it; a pivot keeps the filter.
test("routePrefs starts a drilled list on Semua data and routeSaveable keeps the remembered settings", () => {
  const A = load();
  const prefs = { view: "calendar", sort: "-posting_date", columns: ["name"], saved: "vw_1", mine: true, pivot: { rows: ["customer"] } };
  const r = plain(A.routePrefs(prefs));
  assert.strictEqual(r.saved, "", "no saved view: Semua data");
  assert.strictEqual(r.mine, false, "not only my assignments");
  assert.strictEqual(r.view, "list", "the calendar's month window would hide records");
  assert.strictEqual(A.routePrefs(Object.assign({}, prefs, { view: "gantt" })).view, "list");
  assert.strictEqual(A.routePrefs(Object.assign({}, prefs, { view: "pivot" })).view, "pivot", "a pivot groups the filtered records");
  assert.deepStrictEqual(r.pivot, prefs.pivot);
  // a sort change during the visit is saved; the remembered view, saved view and mine stay in storage
  const next = Object.assign({}, r, { sort: "name" });
  assert.deepStrictEqual(plain(A.routeSaveable(next, { sort: "name" }, prefs)), Object.assign({}, prefs, { sort: "name" }));
  // the person picking a view or Ditugaskan ke saya again is saved
  const mine = Object.assign({}, r, { mine: true });
  assert.strictEqual(A.routeSaveable(mine, { mine: true }, prefs).mine, true);
  assert.strictEqual(A.routeSaveable(Object.assign({}, r, { saved: "" }), { saved: "" }, prefs).saved, "");
  // without a route filter nothing is held back
  assert.strictEqual(A.routeSaveable(next, { sort: "name" }, null), next);
});

test("the Label filter is kept with the list's preferences only when picked (contract 0151 §6)", () => {
  const A = load();
  const st = memStorage();
  A.saveListPrefs(st, "kopi", "deal", { view: "list", columns: ["name"], tag: "vip" });
  assert.strictEqual(JSON.parse(st.data["rk.list.kopi.deal"]).tag, "vip");
  assert.strictEqual(A.loadListPrefs(st, "kopi", "deal", META).tag, "vip");
  A.saveListPrefs(st, "kopi", "deal", { view: "list", columns: ["name"], tag: null });
  assert.strictEqual("tag" in JSON.parse(st.data["rk.list.kopi.deal"]), false);
  assert.strictEqual("tag" in A.loadListPrefs(st, "kopi", "deal", META), false);
});
