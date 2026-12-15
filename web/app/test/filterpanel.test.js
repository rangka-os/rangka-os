const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

// filterpanel.js with list.js and views.js (contract 0147 §1)
function load() {
  const w = {};
  for (const f of ["filterpanel.js", "list.js", "views.js"]) vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", f), "utf8"), { window: w }, { filename: f });
  return w.RangkaApp;
}
const plain = (x) => JSON.parse(JSON.stringify(x));

const META = { models: {
  sales_invoice: { label: { id: "Faktur" }, is_submittable: true, fields: [
    { name: "customer", type: "link", to: "customer", label: { id: "Pelanggan" } },
    { name: "outlet", type: "link", to: "outlet_hidden", label: { id: "Outlet" } },
    { name: "kind", type: "select", label: { id: "Jenis" }, options: [{ value: "retail", label: { id: "Eceran" } }, { value: "grosir", label: { id: "Grosir" } }] },
    { name: "empty_sel", type: "select", options: [] },
    { name: "secret", type: "select", hidden: true, options: [{ value: "x" }] },
    { name: "tags", type: "multilink", to: "customer" },
    { name: "labels", type: "multiselect", options: [{ value: "a" }] },
    { name: "paid", type: "check" },
    { name: "a", type: "select", options: [{ value: "1" }] },
    { name: "b", type: "select", options: [{ value: "1" }] },
    { name: "c", type: "select", options: [{ value: "1" }] },
    { name: "d", type: "select", options: [{ value: "1" }] }
  ] },
  customer: { label: { id: "Pelanggan" }, fields: [{ name: "customer_name", type: "data" }] }
} };

test("panelFields: status, then select and readable link fields in field order, at most six", () => {
  const A = load();
  const pf = plain(A.panelFields(META, "sales_invoice"));
  assert.deepStrictEqual(pf.map((f) => f.key), ["__status", "customer", "kind", "a", "b", "c"]);
  assert.deepStrictEqual(pf[0], { key: "__status", field: "status", type: "status", label: "Status" });
  assert.deepStrictEqual(pf[1], { key: "customer", field: "customer", type: "link", label: "Pelanggan", to: "customer" });
  // a link to a model outside the viewer's meta, hidden fields, multilinks, multiselects and checks are left out
  assert.ok(!pf.some((f) => ["outlet", "secret", "tags", "labels", "paid", "empty_sel"].includes(f.key)));
  assert.deepStrictEqual(plain(A.panelFields(META, "customer")), []);
  assert.strictEqual(A.PANEL_FIELDS, 6);
});

test("panelFilters: the quick filters first, the panel's other fields added once; buildFilter and saved views see them", () => {
  const A = load();
  const quick = [{ key: "__status", field: "status", label: "Status", options: [] }, { key: "kind", label: "Jenis", options: [] }];
  const all = A.panelFilters(quick, A.panelFields(META, "sales_invoice"));
  assert.deepStrictEqual(all.map((f) => f.key), ["__status", "kind", "customer", "a", "b", "c"]);
  assert.strictEqual(all[0], quick[0], "a quick filter is kept as it is");
  assert.strictEqual(A.buildFilter({ __status: ["paid"], customer: ["CUST-1", "CUST-2"] }, all), "status in ['paid'] && customer in ['CUST-1', 'CUST-2']");
  // the panel's selections go into a saved view as in rows and come back as the selection
  const body = A.viewBody({ view: "list", columns: ["name"] }, { customer: ["CUST-1"] }, all, null);
  assert.deepStrictEqual(plain(body.filter_rows), [{ field: "customer", op: "in", value: ["CUST-1"] }]);
  assert.deepStrictEqual(plain(A.viewState({ filter_rows: body.filter_rows, columns: [] }, all, {}).fval), { customer: ["CUST-1"] });
});

test("withoutKey: a field's counts leave out its own selection only", () => {
  const A = load();
  const sel = { __status: ["paid"], customer: ["CUST-1"] };
  assert.deepStrictEqual(plain(A.withoutKey(sel, "customer")), { __status: ["paid"] });
  assert.deepStrictEqual(plain(sel), { __status: ["paid"], customer: ["CUST-1"] }, "the selection itself is untouched");
  const all = A.panelFilters([], A.panelFields(META, "sales_invoice"));
  assert.strictEqual(A.buildFilter(A.withoutKey(sel, "customer"), all), "status in ['paid']");
  assert.deepStrictEqual(plain(A.withoutKey(null, "x")), {});
});

test("topValues: five largest, selected ones always, empty and Lainnya counted apart", () => {
  const A = load();
  const groups = [7, 6, 5, 4, 3, 2, 1].map((n, i) => ({ key: "v" + i, label: "V" + i, count: n }));
  const agg = { count: 30, groups: groups.concat([{ key: null, label: "(kosong)", count: 2 }]), other: { count: 9 } };
  const tv = plain(A.topValues(agg, false, []));
  assert.deepStrictEqual(tv.values.map((v) => v.key), ["v0", "v1", "v2", "v3", "v4"]);
  assert.deepStrictEqual(tv.values[0], { key: "v0", label: "V0", count: 7 });
  assert.strictEqual(tv.hidden, 2);
  assert.strictEqual(tv.empty, 2);
  assert.strictEqual(tv.other, 9);
  assert.deepStrictEqual(plain(A.topValues(agg, false, ["v6"])).values.map((v) => v.key), ["v0", "v1", "v2", "v3", "v4", "v6"], "a picked value stays on screen");
  assert.strictEqual(plain(A.topValues(agg, true, [])).values.length, 7);
  assert.deepStrictEqual(plain(A.topValues({ groups: [{ key: false, count: 1 }] }, false, [])).values, [{ key: "false", count: 1 }]);
  assert.deepStrictEqual(plain(A.topValues(null, false, [])), { values: [], hidden: 0, empty: 0, other: null });
});

test("facetLabel: option labels, status words, the aggregate's link title or code", () => {
  const A = load();
  const mm = META.models.sales_invoice, pf = A.panelFields(META, "sales_invoice");
  const by = (k) => pf.find((f) => f.key === k);
  assert.strictEqual(A.facetLabel(mm, by("kind"), { key: "grosir" }), "Grosir");
  assert.strictEqual(A.facetLabel(mm, by("kind"), { key: "gone" }), "gone");
  assert.strictEqual(A.facetLabel(mm, by("__status"), { key: "paid" }), "Lunas");
  assert.strictEqual(A.facetLabel(mm, by("customer"), { key: "CUST-1", label: "Toko Maju" }), "Toko Maju");
  assert.strictEqual(A.facetLabel(mm, by("customer"), { key: "CUST-9" }), "CUST-9");
});

test("the panel is remembered per person and model (side), closed by default", () => {
  const A = load();
  const data = {}, st = { getItem: (k) => (k in data ? data[k] : null), setItem: (k, v) => { data[k] = v; } };
  assert.strictEqual(A.loadListPrefs(st, "kopi", "sales_invoice", META).side, false);
  A.saveListPrefs(st, "kopi", "sales_invoice", Object.assign(A.loadListPrefs(st, "kopi", "sales_invoice", META), { side: true }));
  assert.strictEqual(A.loadListPrefs(st, "kopi", "sales_invoice", META).side, true);
});
