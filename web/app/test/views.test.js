const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const SRC = fs.readFileSync(path.join(__dirname, "..", "views.js"), "utf8");
function load() {
  const w = {};
  vm.runInNewContext(SRC, { window: w }, { filename: "views.js" });
  return w.RangkaApp;
}
const plain = (x) => JSON.parse(JSON.stringify(x));

// the quick filters of a sales_invoice list (list.js useQuickFilters): status is keyed __status
const FILTERS = [{ key: "__status", field: "status" }, { key: "outlet" }, { key: "customer" }];

const VIEW = {
  id: "vw_1", name: "Piutang > 30 hari", view_type: "report", usable: true, mine: true, can_edit: true, shared_with: [], default_for: [],
  filter: "days_between(due_date, today()) > 30", sort: "-grand_total", columns: ["name", "customer", "grand_total"], group_by: "", board: "",
  filter_rows: [{ field: "status", op: "in", value: ["overdue", "partly"] }, { field: "grand_total", op: "gt", value: 1000000 }, { field: "outlet", op: "in", value: ["OUT-01"] }]
};

test("rowsCEL compiles rows as the kernel does", () => {
  const A = load();
  assert.strictEqual(A.rowsCEL([]), "");
  assert.strictEqual(A.rowsCEL([{ field: "status", op: "in", value: ["paid", "O'Neil"] }]), "status in ['paid', 'O\\'Neil']");
  assert.strictEqual(A.rowsCEL([{ field: "stage", op: "not_in", value: ["won"] }, { field: "value", op: "gte", value: 5 }]), "!(stage in ['won']) && value >= 5");
  assert.strictEqual(A.rowsCEL([{ field: "notes", op: "contains", value: "a\\b" }, { field: "paid", op: "eq", value: true }]), "notes.contains('a\\\\b') && paid == true");
});

test("viewState: quick-filter rows become the selection, the rest and the CEL go besides", () => {
  const A = load();
  const st = plain(A.viewState(VIEW, FILTERS, { columns: ["name"], sort: "-posting_date" }));
  assert.deepStrictEqual(st.prefs, { view: "report", sort: "-grand_total", columns: ["name", "customer", "grand_total"], group: null, board: null, pivot: null });
  assert.deepStrictEqual(st.fval, { __status: ["overdue", "partly"], outlet: ["OUT-01"] });
  assert.deepStrictEqual(st.extraRows, [{ field: "grand_total", op: "gt", value: 1000000 }]);
  assert.strictEqual(st.extra, "(grand_total > 1000000) && (days_between(due_date, today()) > 30)");
  // a view without columns or sort keeps the list's own
  const bare = A.viewState({ view_type: "list", filter_rows: [], columns: [] }, FILTERS, { columns: ["name", "customer"], sort: "-posting_date" });
  assert.deepStrictEqual(plain(bare.prefs.columns), ["name", "customer"]);
  assert.strictEqual(bare.prefs.sort, "-posting_date");
  assert.strictEqual(bare.extra, "");
  // an in row on a field with no quick filter (link options not loaded yet) still filters, through extra
  const late = A.viewState({ filter_rows: [{ field: "owner", op: "in", value: ["a@b"] }] }, FILTERS, {});
  assert.deepStrictEqual(plain(late.fval), {});
  assert.strictEqual(late.extra, "owner in ['a@b']");
});

test("viewBody round-trips a view and notices a change", () => {
  const A = load();
  const st = A.viewState(VIEW, FILTERS, {});
  const body = plain(A.viewBody(st.prefs, st.fval, FILTERS, st));
  assert.deepStrictEqual(body, {
    view_type: "report", sort: "-grand_total", columns: ["name", "customer", "grand_total"], group_by: "", board: "",
    filter_rows: [{ field: "status", op: "in", value: ["overdue", "partly"] }, { field: "outlet", op: "in", value: ["OUT-01"] }, { field: "grand_total", op: "gt", value: 1000000 }],
    filter: "days_between(due_date, today()) > 30"
  });
  assert.ok(A.sameView(body, A.viewBody(st.prefs, st.fval, FILTERS, st)));
  // value order and row order do not count as a change
  assert.ok(A.sameView(body, Object.assign({}, body, { filter_rows: body.filter_rows.slice().reverse().map((r) => Object.assign({}, r, { value: Array.isArray(r.value) ? r.value.slice().reverse() : r.value })) })));
  assert.ok(!A.sameView(body, A.viewBody(Object.assign({}, st.prefs, { sort: "grand_total" }), st.fval, FILTERS, st)), "sort changed");
  assert.ok(!A.sameView(body, A.viewBody(st.prefs, { __status: ["overdue"] }, FILTERS, st)), "a quick filter changed");
  assert.ok(!A.sameView(body, A.viewBody(Object.assign({}, st.prefs, { columns: ["name"] }), st.fval, FILTERS, st)), "columns changed");
  assert.ok(!A.sameView(body, null));
  // group and board only for their view types; nothing picked: just the quick filters
  const g = A.viewBody({ view: "group", group: "status", board: "stage", columns: [] }, { outlet: ["OUT-02"] }, FILTERS, null);
  assert.deepStrictEqual(plain(g), { view_type: "group", sort: "", columns: [], group_by: "status", board: "", filter_rows: [{ field: "outlet", op: "in", value: ["OUT-02"] }], filter: "" });
});

test("initialView: the stored pick when usable, else the role default, never an unusable view", () => {
  const A = load();
  const list = { default: "vw_team", data: [{ id: "vw_mine", usable: true }, { id: "vw_team", usable: true }, { id: "vw_bad", usable: false }] };
  assert.strictEqual(A.initialView(list, "vw_mine"), "vw_mine");
  assert.strictEqual(A.initialView(list, null), "vw_team", "never picked: the role default");
  assert.strictEqual(A.initialView(list, "vw_gone"), "vw_team", "a deleted pick falls back to the default");
  assert.strictEqual(A.initialView(list, "vw_bad"), "vw_team", "an unusable pick falls back too");
  assert.strictEqual(A.initialView(list, ""), null, "the person chose Semua data");
  assert.strictEqual(A.initialView({ default: "vw_bad", data: list.data }, null), null);
  assert.strictEqual(A.initialView(null, "vw_mine"), null);
});

test("pickerSections: own views, then the team's; viewReason explains an unusable view", () => {
  const A = load();
  const s = plain(A.pickerSections({ data: [
    { id: "a", name: "Punyaku", mine: true, shared_with: [] },
    { id: "b", name: "Tim", mine: false, shared_with: ["outlet_staff"] },
    { id: "c", name: "Dibagikan olehku", mine: true, shared_with: ["*"] }
  ] }));
  assert.deepStrictEqual(s.map((x) => [x.heading, x.views.map((v) => v.id)]), [["Tampilan saya", ["a"]], ["Tampilan tim", ["b", "c"]]]);
  assert.deepStrictEqual(plain(A.pickerSections({ data: [] })), []);
  assert.strictEqual(A.viewReason({ usable: true, problems: [{ code: "field_missing", message: "x" }] }), "");
  assert.strictEqual(A.viewReason({ usable: false, problems: [{ code: "field_hidden", message: "Tampilan ini menyaring kolom yang tidak bisa kamu lihat, jadi tidak bisa kamu pakai." }] }),
    "Tampilan ini menyaring kolom yang tidak bisa kamu lihat, jadi tidak bisa kamu pakai.");
  assert.strictEqual(A.viewReason({ usable: false, problems: [] }), "Tampilan ini tidak bisa dipakai.");
});

test("shareRoles: meta roles but owner, by label", () => {
  const A = load();
  const r = plain(A.shareRoles({ roles: { owner: { label: { id: "Pemilik" } }, outlet_staff: { label: { id: "Staf outlet" } }, head_office: { label: { id: "Kantor pusat" } }, x: {} } }));
  assert.deepStrictEqual(r, [{ value: "head_office", label: "Kantor pusat" }, { value: "outlet_staff", label: "Staf outlet" }, { value: "x", label: "x" }]);
  assert.deepStrictEqual(plain(A.shareRoles(null)), []);
});

test("rowsCEL quotes every value as the kernel does: newlines, tabs, control characters and separators escaped", () => {
  const A = load();
  assert.strictEqual(A.rowsCEL([{ field: "n", op: "eq", value: "a\nb\r\tc" }]), "n == 'a\\nb\\r\\tc'");
  assert.strictEqual(A.rowsCEL([{ field: "n", op: "eq", value: "x\u0001\u007f\u0085 " }]), "n == 'x\\u0001\\u007f\\u0085\\u2028'");
  assert.strictEqual(A.rowsCEL([{ field: "n", op: "in", value: ["O'Neil", "a\\b", "Ñoño 中文 😀"] }]), "n in ['O\\'Neil', 'a\\\\b', 'Ñoño 中文 😀']");
  assert.ok(!/[\n\r]/.test(A.rowsCEL([{ field: "n", op: "contains", value: "1\n2\r3" }])), "a literal never spans lines");
});

test("a multilink quick filter saves as a has_any row and comes back as the same quick filter (contract 0115)", () => {
  const A = load();
  assert.strictEqual(A.rowsCEL([{ field: "tags", op: "has_any", value: ["kopi", "O'Neil"] }]), "tags.has_any(['kopi', 'O\\'Neil'])");
  const filters = [{ key: "stage" }, { key: "tags", multi: true }];
  const body = A.viewBody({ view: "list" }, { stage: ["won"], tags: ["kopi", "promo"] }, filters, null);
  assert.deepStrictEqual(JSON.parse(JSON.stringify(body.filter_rows)), [{ field: "stage", op: "in", value: ["won"] }, { field: "tags", op: "has_any", value: ["kopi", "promo"] }]);
  const st = A.viewState({ filter_rows: body.filter_rows }, filters, {});
  assert.deepStrictEqual(JSON.parse(JSON.stringify(st.fval)), { stage: ["won"], tags: ["kopi", "promo"] });
  assert.strictEqual(st.extra, "");
  // an `in` row on a multilink is not its quick filter: it stays an extra row
  const other = A.viewState({ filter_rows: [{ field: "tags", op: "in", value: ["kopi"] }] }, filters, {});
  assert.deepStrictEqual(JSON.parse(JSON.stringify(other.fval)), {});
});

test("view types side by side: a Gantt keeps its lane, a pivot its axes, a tree nothing more (0118, 0120, 0112)", () => {
  const A = load();
  const base = { filter_rows: [], columns: [], filter: "", sort: "", board: "" };
  const g = plain(A.viewState({ ...base, view_type: "gantt", group_by: "tim" }, [], {}));
  assert.strictEqual(g.prefs.view, "gantt");
  assert.strictEqual(g.prefs.lane, "tim");
  assert.strictEqual(g.prefs.group, null, "a Gantt's group_by is its lane, not a group");
  assert.strictEqual(g.prefs.pivot, null);
  const pv = { rows: ["wilayah"], cols: [], values: ["sum:nilai"] };
  const p = plain(A.viewState({ ...base, view_type: "pivot", pivot: pv }, [], {}));
  assert.deepStrictEqual(p.prefs.pivot, pv);
  assert.strictEqual(p.prefs.lane, undefined);
  const t = plain(A.viewState({ ...base, view_type: "tree" }, [], {}));
  assert.strictEqual(t.prefs.view, "tree");
  assert.strictEqual(t.prefs.pivot, null);
  // and back: only the pivot body carries pivot, only the Gantt and the group view fill group_by
  const gb = A.viewBody({ view: "gantt", lane: "tim", columns: [] }, {}, [], null);
  assert.strictEqual(gb.group_by, "tim");
  assert.strictEqual(gb.pivot, undefined);
  const pb = A.viewBody({ view: "pivot", pivot: pv, columns: [] }, {}, [], null);
  assert.deepStrictEqual(plain(pb.pivot), pv);
  assert.strictEqual(pb.group_by, "");
  const tb = A.viewBody({ view: "tree", columns: [] }, {}, [], null);
  assert.strictEqual(tb.view_type, "tree");
  assert.strictEqual(tb.group_by, "");
  assert.strictEqual(tb.pivot, undefined);
});

// Contract 0122 §3 x 0102, 0120: "Simpan tampilan…" on a list opened from a dashboard drill keeps the drill's filter,
// for a list view and a pivot alike.
test("withRouteFilter joins the drill filter to the saved view's filter", () => {
  const A = load();
  const drill = "outlet == 'OUT-02' && customer == 'CUST-001'";
  assert.strictEqual(A.withRouteFilter(null, ""), null);
  const st = A.viewState(VIEW, FILTERS, { columns: ["name"], sort: null });
  assert.strictEqual(A.withRouteFilter(st, ""), st, "no route filter: the base as it is");
  const plainList = plain(A.viewBody({ view: "list", columns: ["name"] }, {}, FILTERS, A.withRouteFilter(null, drill)));
  assert.strictEqual(plainList.filter, drill);
  const piv = plain(A.viewBody({ view: "pivot", pivot: { rows: ["customer"], cols: [], values: ["count"] } }, {}, FILTERS, A.withRouteFilter(st, drill)));
  assert.strictEqual(piv.filter, "(" + VIEW.filter + ") && (" + drill + ")");
  assert.deepStrictEqual(piv.pivot, { rows: ["customer"], cols: [], values: ["count"] });
  assert.strictEqual(st.filter, VIEW.filter, "the picked view is not changed");
});
