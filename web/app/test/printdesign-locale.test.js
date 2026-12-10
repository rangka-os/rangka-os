"use strict";
// Contract 0135 beside waves 1-8: the designer speaks the person's language (0125 §5) while what it puts into a print
// stays in the business's words (0125 §7); a heading field (0111) is a section title, a password never a choice.
const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

function load(lang) {
  const w = {};
  const ctx = { window: w, Date, Intl };
  for (const f of ["i18n.js", "i18n/en.js", "ubah.js", "printdesign.js"]) vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", f), "utf8"), ctx, { filename: f });
  w.RangkaI18n.set({ language: lang, timezone: "Asia/Jakarta" });
  // the shell's label of a .rk label in the person's language
  w.RangkaApp.L = (v) => (v && typeof v === "object" ? (lang === "en" && v.en) || v.id || v.en || "" : v == null ? "" : String(v));
  return w.RangkaApp;
}
const meta = { models: { sales_invoice: { label: { id: "Faktur", en: "Invoice" }, fields: [
  { name: "customer", type: "data", label: { id: "Pelanggan", en: "Customer" } },
  { name: "bagian_bayar", type: "heading", label: { id: "Pembayaran", en: "Payment" } },
  { name: "kode", type: "barcode", label: { id: "Kode" } },
  { name: "pin", type: "password", label: { id: "PIN" } }] } } };

test("the designer's words and the field labels in English; the print's words stay the business's", () => {
  const RA = load("en");
  assert.strictEqual(RA.pdBlockTitle({ type: "table", field: "x", columns: [{}, {}] }, meta, "sales_invoice"), "Table · x (2 columns)");
  assert.strictEqual(RA.pdBlockTitle({ type: "image", source: "qr" }, meta, "sales_invoice"), "Image · QR code");
  assert.deepStrictEqual([...RA.pdFormats("date").map((x) => x.label).slice(-2)], ["Date (27 Oct 2026)", "Long date (27 October 2026)"]);
  const c = RA.pdFieldChoices(meta, "sales_invoice");
  assert.strictEqual(c.find((x) => x.value === "customer").label, "Customer");
  assert.strictEqual(c.find((x) => x.value === "name").label, "Number");
  // what goes into the template: the model's Indonesian label as the default title
  assert.strictEqual(RA.pdDefaultDesign(meta, "sales_invoice").blocks[1].text, "Faktur");
  assert.strictEqual(RA.pdNewBlock("heading", meta, "sales_invoice").text, "Faktur");
});

test("a heading field is a section title with only the auto format; a password is never offered", () => {
  const RA = load("id");
  const c = RA.pdFieldChoices(meta, "sales_invoice");
  const h = c.find((x) => x.value === "bagian_bayar");
  assert.strictEqual(h.label, "Pembayaran (judul bagian)");
  assert.deepStrictEqual([...RA.pdFormats("heading").map((x) => x.value)], ["auto"]);
  assert.ok(!c.some((x) => x.value === "pin"), "password");
  assert.ok(c.some((x) => x.value === "kode"), "barcode");
  // an image's field holds a value: no heading there
  assert.ok(!RA.pdFieldChoices(meta, "sales_invoice", true).some((x) => x.value === "bagian_bayar"));
});
