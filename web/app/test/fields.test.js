const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const SRC = fs.readFileSync(path.join(__dirname, "..", "fields.js"), "utf8");
function load() {
  const w = {};
  vm.runInNewContext(SRC, { window: w }, { filename: "fields.js" });
  return w.RangkaApp;
}

test("parseNumber reads the Indonesian way: dots group thousands, a comma is the decimal mark", () => {
  const A = load();
  assert.strictEqual(A.parseNumber("2"), 2);
  assert.strictEqual(A.parseNumber("1.250"), 1250);
  assert.strictEqual(A.parseNumber("1.250,5"), 1250.5);
  assert.strictEqual(A.parseNumber("2,25"), 2.25);
  assert.strictEqual(A.parseNumber("-3,5"), -3.5);
  assert.strictEqual(A.parseNumber(" 12 kg"), 12);
  assert.strictEqual(A.parseNumber(""), 0);
  assert.strictEqual(A.parseNumber(","), 0);
  assert.strictEqual(A.parseNumber(null), 0);
  assert.strictEqual(A.parseNumber(7.5), 7.5);
});

test("parseNumber: a dot groups thousands only before 3-digit groups, otherwise it is the decimal mark", () => {
  const A = load();
  assert.strictEqual(A.parseNumber("1.5"), 1.5);
  assert.strictEqual(A.parseNumber("2.75"), 2.75);
  assert.strictEqual(A.parseNumber("0.125"), 0.125, "a leading 0 before the dot: always a decimal (kg in recipes)");
  assert.strictEqual(A.parseNumber(".5"), 0.5);
  assert.strictEqual(A.parseNumber("0.500"), 0.5);
  assert.strictEqual(A.parseNumber("-0.250"), -0.25);
  assert.strictEqual(A.parseNumber("1.500"), 1500);
  assert.strictEqual(A.parseNumber("1.250.000"), 1250000);
  assert.strictEqual(A.parseNumber("1.250.5"), 1250.5);
  assert.strictEqual(A.parseNumber("-2.5"), -2.5);
  assert.strictEqual(A.parseNumber("1.250.000,75"), 1250000.75);
});

test("formatNumber groups with dots, uses a comma for decimals and drops trailing zeros", () => {
  const A = load();
  assert.strictEqual(A.formatNumber(1250), "1.250");
  assert.strictEqual(A.formatNumber(100), "100");
  assert.strictEqual(A.formatNumber(1250.5), "1.250,5");
  assert.strictEqual(A.formatNumber(0.125), "0,125");
  assert.strictEqual(A.formatNumber(2.3333333), "2,333");
  assert.strictEqual(A.formatNumber(1250000, 0), "1.250.000");
  assert.strictEqual(A.formatNumber(-1500), "-1.500");
  assert.strictEqual(A.formatNumber(undefined), "0");
  assert.strictEqual(A.parseNumber(A.formatNumber(98765.25)), 98765.25);
});

test("defaultsTouching finds the defaults that read a field (plain or through a link), not lookalikes", () => {
  const A = load();
  const inv = { fields: [
    { name: "customer", type: "link" },
    { name: "posting_date", default: "today()" },
    { name: "due_date", default: "posting_date + duration(customer.payment_days)" },
    { name: "tax_rate", default: "'12'" },
    { name: "subtotal", compute: "items.map(i, i.amount).sum()", default: "0" }
  ] };
  assert.deepStrictEqual([...A.defaultsTouching(inv, "customer")], ["due_date"]);
  assert.deepStrictEqual([...A.defaultsTouching(inv, "posting_date")], ["due_date"]);
  assert.deepStrictEqual([...A.defaultsTouching(inv, "payment_days")], [], "customer.payment_days is not the parent's payment_days");
  assert.deepStrictEqual([...A.defaultsTouching(inv, "posting")], [], "whole names only");
  const line = { fields: [{ name: "item", type: "link" }, { name: "uom", default: "item.uom" }, { name: "rate", default: "item.rate" }, { name: "qty", default: "'1'" }] };
  assert.deepStrictEqual([...A.defaultsTouching(line, "item")], ["uom", "rate"]);
});

test("gridFxCols: only the *_fx twin of a Rupiah column and its companion are extras; a money price and a required column stay", () => {
  const A = load();
  const names = (cols) => cols.map((c) => c.name).join(",");
  // the pilot's invoice lines as the kernel serves them (twins *_idr last)
  const pilot = [{ name: "item", type: "link" }, { name: "rate", type: "currency" }, { name: "amount", type: "currency" },
    { name: "rate_fx", type: "money", currency_field: "currency" }, { name: "amount_fx", type: "money", currency_field: "currency" },
    { name: "rate_fx_idr", type: "currency", money_of: "rate_fx" }, { name: "amount_fx_idr", type: "currency", money_of: "amount_fx" }];
  assert.strictEqual(names(A.gridFxCols(pilot)), "rate_fx,amount_fx,rate_fx_idr,amount_fx_idr");
  // contract 0013 also allows the price itself to be a money field: nothing is tucked away, even beside another Rupiah column
  const bill = [{ name: "qty", type: "float" }, { name: "price", type: "money", currency_field: "currency" }, { name: "amount", type: "money", currency_field: "currency" },
    { name: "tax", type: "currency" }, { name: "price_idr", type: "currency", money_of: "price" }, { name: "amount_idr", type: "currency", money_of: "amount" }];
  assert.strictEqual(names(A.gridFxCols(bill)), "");
  // a required foreign column stays on show, and so does its companion
  assert.strictEqual(names(A.gridFxCols(pilot.map((c) => (c.name === "rate_fx" ? Object.assign({ required: true }, c) : c)))), "amount_fx,amount_fx_idr");
  // an *_fx money field without a Rupiah column of that name is not a twin
  assert.strictEqual(names(A.gridFxCols([{ name: "fee_fx", type: "money" }, { name: "amount", type: "currency" }])), "");
  assert.strictEqual(names(A.gridFxCols([{ name: "qty", type: "float" }])), "");
  assert.strictEqual(names(A.gridFxCols(undefined)), "");
});

test("gridCols: a hidden child field stays out of a table, unless it is required with no default", () => {
  const A = load();
  const fields = [
    { name: "text", type: "string" },
    { name: "match", type: "select", hidden: true },
    { name: "quoted_rate", type: "currency", hidden: true },
    { name: "must", type: "string", hidden: true, required: true },
    { name: "must_def", type: "string", hidden: true, required: true, default: "x" },
    { name: "qty", type: "float" }
  ];
  assert.strictEqual(A.gridCols(fields, [], true).map((c) => c.name).join(","), "text,must,qty");
  const fx = [{ name: "rate_fx", type: "money" }];
  assert.strictEqual(A.gridCols(fx.concat(fields), fx, false).map((c) => c.name).join(","), "text,must,qty");
  assert.strictEqual(A.gridCols(fx.concat(fields), fx, true).map((c) => c.name).join(","), "rate_fx,text,must,qty");
});

test("fieldPlain: a read-only select shows its option label, a link its title, never an object", () => {
  const A = load();
  const ctx = { cache: { title: (to, v) => "Title of " + v }, meta: { models: { customer: {} } } };
  const sel = { name: "match", type: "select", options: [{ value: "sama", label: { id: "Sama" } }] };
  assert.strictEqual(A.fieldPlain(ctx, sel, "sama"), "Sama");
  assert.strictEqual(A.fieldPlain(ctx, { name: "c", type: "link", to: "customer" }, "C-1"), "Title of C-1");
  assert.strictEqual(typeof A.fieldPlain(ctx, { name: "d", type: "int" }, 3), "string");
});

/* ---------------------------------------------------------------- contract 0111 §5: checks on a field */
const lbl = (id) => ({ id });
const issues = (A, f, v) => JSON.parse(JSON.stringify(A.fieldIssues(f, v)));

test("fieldIssues: pattern is a whole-value match, empty text is not checked, a bad pattern gives no hint", () => {
  const A = load();
  const f = { name: "kode", type: "data", label: lbl("Kode"), pattern: "[A-Z]{3}" };
  assert.deepStrictEqual(issues(A, f, "ABC"), []);
  assert.deepStrictEqual(issues(A, f, "ABCD").map((x) => x.code), ["pattern"], "anchored: ABCD does not match [A-Z]{3}");
  assert.deepStrictEqual(issues(A, f, "xABC")[0].message, "Kode tidak sesuai format");
  assert.deepStrictEqual(issues(A, f, ""), []);
  assert.deepStrictEqual(issues(A, f, null), []);
  assert.deepStrictEqual(issues(A, { name: "a", type: "data", pattern: "a|b" }, "ab").map((x) => x.code), ["pattern"], "alternation is grouped: ^(?:a|b)$");
  assert.deepStrictEqual(issues(A, { name: "a", type: "data", pattern: "([" }, "x"), [], "a pattern the browser cannot compile: no hint");
  assert.deepStrictEqual(issues(A, { name: "hp", type: "phone", pattern: "08[0-9]{8,11}" }, "0812345678"), []);
  for (const t of ["text", "npwp", "email", "url", "password", "barcode", "markdown"]) {
    assert.strictEqual(issues(A, { name: "x", type: t, pattern: "a+" }, "b").length, 1, t + " is a text type");
  }
  assert.deepStrictEqual(issues(A, { name: "x", type: "richtext", pattern: "a+", min_length: 5 }, "<p>b</p>"), [], "richtext is not a text type");
});

test("fieldIssues: min_length and max_length count code points, with the kernel's messages", () => {
  const A = load();
  const f = { name: "nama", type: "data", label: lbl("Nama"), min_length: 3, max_length: 5 };
  assert.deepStrictEqual(issues(A, f, "ab"), [{ code: "min_length", message: "Nama minimal 3 karakter" }]);
  assert.deepStrictEqual(issues(A, f, "abcdef"), [{ code: "max_length", message: "Nama maksimal 5 karakter" }]);
  assert.deepStrictEqual(issues(A, f, "😀😀😀"), [], "three emoji are three characters, not six UTF-16 units");
  assert.deepStrictEqual(issues(A, f, "é😀"), [{ code: "min_length", message: "Nama minimal 3 karakter" }]);
  assert.deepStrictEqual(issues(A, f, ""), [], "an empty value is left to required");
});

test("fieldIssues: min and max on numbers always run (0 is a value), formatted as the form writes them", () => {
  const A = load();
  const f = { name: "qty", type: "float", label: lbl("Jumlah"), min: 1, max: 1250.5 };
  assert.deepStrictEqual(issues(A, f, 0), [{ code: "min", message: "Jumlah minimal 1" }]);
  assert.deepStrictEqual(issues(A, f, null), [{ code: "min", message: "Jumlah minimal 1" }], "an empty number is stored as 0");
  assert.deepStrictEqual(issues(A, f, 1300), [{ code: "max", message: "Jumlah maksimal 1.250,5" }]);
  assert.deepStrictEqual(issues(A, f, 1250.5), []);
  for (const t of ["int", "currency", "percent", "rating", "money"]) assert.strictEqual(issues(A, { name: "x", type: t, min: 2 }, 1).length, 1, t + " has bounds");
  assert.deepStrictEqual(issues(A, { name: "x", type: "int", label: lbl("Stok"), min: -5 }, -10)[0].message, "Stok minimal -5");
});

test("fieldIssues: min and max on dates (27 Okt 2026) and times (as written); empty is not checked", () => {
  const A = load();
  const d = { name: "tgl", type: "date", label: lbl("Tanggal"), min: "2026-10-27", max: "2026-12-31" };
  assert.deepStrictEqual(issues(A, d, "2026-10-26"), [{ code: "min", message: "Tanggal minimal 27 Okt 2026" }]);
  assert.deepStrictEqual(issues(A, d, "2027-01-01"), [{ code: "max", message: "Tanggal maksimal 31 Des 2026" }]);
  assert.deepStrictEqual(issues(A, d, "2026-11-01"), []);
  assert.deepStrictEqual(issues(A, d, ""), []);
  const t = { name: "jam", type: "time", label: lbl("Jam buka"), min: "08:00", max: "17:30:00" };
  assert.deepStrictEqual(issues(A, t, "07:59"), [{ code: "min", message: "Jam buka minimal 08:00" }]);
  assert.deepStrictEqual(issues(A, t, "17:30:01"), [{ code: "max", message: "Jam buka maksimal 17:30:00" }]);
  assert.deepStrictEqual(issues(A, t, "17:30"), [], "17:30 equals 17:30:00");
  assert.deepStrictEqual(issues(A, t, "8:30"), [], "the kernel reads 8:30 as 08:30");
  assert.deepStrictEqual(issues(A, t, ""), []);
});

test("fieldIssues: the field's own message replaces every default; checkMessage gives required too", () => {
  const A = load();
  const f = { name: "hp", type: "phone", label: lbl("HP"), pattern: "08[0-9]+", min_length: 10, message: lbl("Nomor HP diawali 08") };
  assert.deepStrictEqual(issues(A, f, "0712"), [{ code: "pattern", message: "Nomor HP diawali 08" }, { code: "min_length", message: "Nomor HP diawali 08" }]);
  assert.strictEqual(A.checkMessage({ name: "npwp", label: lbl("NPWP") }, "required"), "NPWP wajib diisi");
  assert.strictEqual(A.checkMessage({ name: "kode_toko" }, "pattern"), "kode_toko tidak sesuai format", "no label: the name");
  assert.deepStrictEqual(issues(A, null, "x"), []);
  assert.deepStrictEqual(issues(A, { name: "c", type: "check", min: 1 }, false), [], "a type without checks");
});

test("valueMissing, checkAttrs and timeSeconds", () => {
  const A = load();
  assert.strictEqual(A.valueMissing(""), true);
  assert.strictEqual(A.valueMissing(null), true);
  assert.strictEqual(A.valueMissing([]), true);
  assert.strictEqual(A.valueMissing(0), false);
  assert.strictEqual(A.valueMissing(false), false);
  assert.deepStrictEqual({ ...A.checkAttrs({ type: "email", min_length: 5, max_length: 80 }) }, { minLength: 5, maxLength: 80 });
  assert.deepStrictEqual({ ...A.checkAttrs({ type: "time", min: "08:00", max: "17:00" }) }, { min: "08:00", max: "17:00" });
  assert.deepStrictEqual({ ...A.checkAttrs({ type: "int", min: 1 }) }, {}, "a number input is formatted text: no min attribute");
  assert.strictEqual(A.timeSeconds("08:30"), 30600);
  assert.strictEqual(A.timeSeconds("8.30.15"), 30615);
  assert.strictEqual(A.timeSeconds("24:00"), null);
  assert.strictEqual(A.timeSeconds("x"), null);
});

test("plainValue: the 0111 types on one line; gridCols drops headings", () => {
  const A = load();
  assert.strictEqual(A.plainValue({ type: "password" }, ""), "••••••");
  assert.strictEqual(A.plainValue({ type: "time" }, "08:30:15"), "08:30:15", "without fieldtypes.js the time stays as written");
  assert.strictEqual(A.plainValue({ type: "email" }, "a@b.id"), "a@b.id");
  assert.strictEqual(A.plainValue({ type: "markdown" }, ""), "");
  assert.strictEqual(A.plainValue({ type: "data" }, "x"), null, "other types: the caller decides");
  const cols = A.gridCols([{ name: "h", type: "heading" }, { name: "a", type: "data" }], [], true);
  assert.deepStrictEqual(cols.map((c) => c.name), ["a"]);
});

test("passwordHint: keep-it hint only over a stored hash, not on a single model's record before its first save", () => {
  const A = load();
  assert.strictEqual(A.passwordHint({ name: "TOKO-0001" }), "Kosongkan agar tidak berubah");
  assert.strictEqual(A.passwordHint({}), undefined);
  // a single (settings) model's record is named after the model before it is saved (contract 0112 §5)
  assert.strictEqual(A.passwordHint({ name: "kunci_toko" }, false), undefined);
  assert.strictEqual(A.passwordHint({ name: "kunci_toko" }, true), "Kosongkan agar tidak berubah");
});

test("multilinkNames reads a multilink value: a list or a comma text, trimmed, without blanks or repeats (contract 0115)", () => {
  const A = load();
  assert.deepStrictEqual([...A.multilinkNames(["kopi", " promo ", "kopi", ""])], ["kopi", "promo"]);
  assert.deepStrictEqual([...A.multilinkNames("kopi, promo,,teh")], ["kopi", "promo", "teh"]);
  assert.deepStrictEqual([...A.multilinkNames([{ name: "kopi" }])], ["kopi"]);
  assert.deepStrictEqual([...A.multilinkNames(null)], []);
  assert.deepStrictEqual([...A.multilinkNames("")], []);
});

test("dynLink: a dynamic link with a select model field is a link into the model the record picks (contract 0142)", () => {
  const A = load();
  const lampiran = { fields: [
    { name: "jenis", type: "select", options: [{ value: "faktur_jual" }, { value: "pesanan_beli" }, { value: "rahasia" }] },
    { name: "dokumen", type: "dynamic_link", model_field: "jenis", peek: ["tanggal"] },
    { name: "model_lain", type: "data" },
    { name: "rujukan", type: "dynamic_link", model_field: "model_lain" },
    { name: "bebas", type: "dynamic_link" },
  ] };
  const models = { lampiran, faktur_jual: { fields: [] }, pesanan_beli: { fields: [] }, faktur_baris: { is_child: true, fields: [] } };
  const [jenis, dokumen, , rujukan, bebas] = lampiran.fields;
  assert.strictEqual(A.dynSelect(lampiran, dokumen), jenis);
  assert.strictEqual(A.dynSelect(lampiran, rujukan), null, "a data model field is never followed");
  assert.strictEqual(A.dynSelect(lampiran, bebas), null);
  assert.strictEqual(A.dynSelect(lampiran, jenis), null);

  const inv = A.dynLink(models, lampiran, dokumen, { jenis: "faktur_jual", dokumen: "FJ-00001" });
  assert.deepStrictEqual({ type: inv.type, to: inv.to, dynamic: inv.dynamic, name: inv.name, peek: [...inv.peek] },
    { type: "link", to: "faktur_jual", dynamic: true, name: "dokumen", peek: ["tanggal"] });
  assert.strictEqual(dokumen.type, "dynamic_link", "the meta field is left as it is");
  assert.strictEqual(A.dynLink(models, lampiran, dokumen, { jenis: "pesanan_beli" }).to, "pesanan_beli");
  assert.strictEqual(A.dynLink(models, lampiran, dokumen, {}), dokumen, "no model picked");
  assert.strictEqual(A.dynLink(models, lampiran, dokumen, { jenis: "rahasia" }), dokumen, "a model the person's meta does not hold");
  assert.strictEqual(A.dynLink(models, lampiran, dokumen, { jenis: "faktur_baris" }), dokumen, "not an option, and a child model");
  assert.strictEqual(A.dynLink(models, lampiran, rujukan, { model_lain: "faktur_jual" }), rujukan);
  assert.strictEqual(A.dynLink(models, lampiran, jenis, { jenis: "faktur_jual" }), jenis);

  assert.deepStrictEqual([...A.dynStale(lampiran, "jenis", { jenis: "faktur_jual", dokumen: "FJ-00001" })], ["dokumen"]);
  assert.deepStrictEqual([...A.dynStale(lampiran, "jenis", { jenis: "faktur_jual", dokumen: "" })], []);
  assert.deepStrictEqual([...A.dynStale(lampiran, "model_lain", { rujukan: "X" })], [], "a data model field keeps its link");
});

test("maskedValue (contract 0143): only a value holding **** of a field GET /meta marks masked", () => {
  const A = load();
  assert.strictEqual(A.maskedValue({ name: "telepon", masked: true }, "****0001"), true);
  assert.strictEqual(A.maskedValue({ name: "gaji", masked: true }, "****"), true);
  assert.strictEqual(A.maskedValue({ name: "telepon", masked: true }, "081211110001"), false, "a value the person typed");
  assert.strictEqual(A.maskedValue({ name: "telepon", masked: true }, null), false);
  assert.strictEqual(A.maskedValue({ name: "catatan" }, "****"), false, "stars in a field that is not masked are its value");
  assert.strictEqual(A.maskedValue(null, "****"), false);
});
