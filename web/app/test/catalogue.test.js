"use strict";
const test = require("node:test");
const assert = require("node:assert");

global.window = global;
require("../catalogue.js");
const A = global.RangkaApp;

// Contract 0063 §2: host connectors in "Modul dan sambungan".
test("a host connector waiting for its keys says Menunggu Rangka Cloud, never Perlu kunci", () => {
  assert.deepStrictEqual(A.catalogueConnStatus({ state: "needs_auth", provided_by: "host" }), ["warn", "Menunggu Rangka Cloud"]);
  assert.deepStrictEqual(A.catalogueConnStatus({ state: "needs_auth", provided_by: null }), ["warn", "Perlu kunci"]);
  assert.deepStrictEqual(A.catalogueConnStatus({ state: "ready", provided_by: "host" }), ["ok", "Siap"]);
  assert.deepStrictEqual(A.catalogueConnStatus({ state: "host_unavailable", provided_by: "host" }), ["default", "Tidak tersedia di sini"]);
});

test("a host connector this kernel does not serve shows only under Semua", () => {
  const off = { state: "host_unavailable", provided_by: "host", installed: false };
  assert.strictEqual(A.catalogueShownBy(off, "all"), true);
  assert.strictEqual(A.catalogueShownBy(off, "off"), false);
  assert.strictEqual(A.catalogueShownBy(off, "on"), false);
  const served = { state: "available", provided_by: "host", installed: false };
  assert.strictEqual(A.catalogueShownBy(served, "off"), true);
  assert.strictEqual(A.catalogueShownBy({ state: "ready", installed: true }, "on"), true);
  assert.strictEqual(A.catalogueShownBy({ state: "ready", installed: true }, "off"), false);
});

test("the host marker", () => {
  assert.strictEqual(A.catalogueIsHost({ provided_by: "host" }), true);
  assert.strictEqual(A.catalogueIsHost({ provided_by: null }), false);
  assert.strictEqual(A.CATALOGUE_HOST_MARK, "◆ Disediakan Rangka Cloud");
});

// Contract 0079: the tier marker, the tier in plain words and the active environment.
test("the tier marker shows verified and unofficial only", () => {
  assert.deepStrictEqual(A.catalogueTierMark({ tier: "verified" }), ["ok", "Diuji tim Rangka"]);
  assert.deepStrictEqual(A.catalogueTierMark({ tier: "unofficial" }), ["warn", "Tidak resmi"]);
  assert.strictEqual(A.catalogueTierMark({ tier: "community" }), null);
  assert.strictEqual(A.catalogueTierMark({}), null);
});

test("the tier in plain words", () => {
  assert.strictEqual(A.catalogueTierText({ tier: "verified", verified_at: "2026-11-20" }), "Diuji langsung oleh tim Rangka pada 20 November 2026");
  assert.strictEqual(A.catalogueTierText({ tier: "verified" }), "Diuji langsung oleh tim Rangka");
  assert.strictEqual(A.catalogueTierText({ tier: "unofficial" }), "Memakai API tidak resmi");
  assert.strictEqual(A.catalogueTierText({ tier: "community" }), "Belum diuji langsung oleh tim Rangka");
});

test("the active environment", () => {
  const L = (v) => (v && (v.id || v.en)) || "";
  const c = { environment: "sandbox", environments: [{ name: "sandbox", label: { id: "Uji coba" }, test: true }, { name: "production", test: false }] };
  assert.strictEqual(A.catalogueEnvText(c, L), "Uji coba (tanpa transaksi nyata)");
  assert.strictEqual(A.catalogueEnvText(Object.assign({}, c, { environment: "production" }), L), "production");
  assert.strictEqual(A.catalogueEnvText({ environment: null }, L), null);
});

// Review L11: the ban sentence once, whether the reason says it or not.
test("the unofficial warning says the ban once", () => {
  const L = (v) => (v && (v.id || v.en)) || "";
  assert.strictEqual(A.catalogueUnofficialText({ risk: { reason: { id: "API tidak resmi; nomor bisa diblokir." } } }, L),
    "API tidak resmi; nomor bisa diblokir. Pemasangannya perlu persetujuan pemilik usaha.");
  assert.strictEqual(A.catalogueUnofficialText({ risk: { reason: { id: "Memakai sesi WhatsApp Web" } } }, L),
    "Memakai sesi WhatsApp Web. Nomor atau akun usaha bisa diblokir oleh penyedianya. Pemasangannya perlu persetujuan pemilik usaha.");
  assert.strictEqual(A.catalogueUnofficialText({}, L),
    "Penyedianya tidak mengizinkan cara ini. Nomor atau akun usaha bisa diblokir oleh penyedianya. Pemasangannya perlu persetujuan pemilik usaha.");
});

// Contract 0156 §6: what a unit extends and who extends it, in plain words.
test("extends and extended_by in plain words", () => {
  const L = (v) => (v && (v.id || v.en)) || "";
  const pajak = { extends: [
    { kind: "flow", name: "ppn", model: "faktur", model_label: { id: "Faktur" }, event: "submitted" },
    { kind: "flow", name: "ppn2", model: "faktur", model_label: { id: "Faktur" }, event: "submitted" },
    { kind: "script", name: "cek", model: "faktur", model_label: null, event: "validate" }] };
  assert.strictEqual(A.catalogueExtendsText(pajak, L), "Faktur (saat diajukan), faktur (saat diperiksa sebelum disimpan)");
  const byName = { pajak: { name: "pajak", title: { id: "Pajak" } } };
  const jual = { extended_by: [{ unit: "pajak", event: "submitted" }, { unit: "pajak", event: "validate" }, { unit: "x_lain", event: "created" }] };
  assert.strictEqual(A.catalogueExtendedByText(jual, byName, L), "Pajak, x_lain");
  assert.strictEqual(A.catalogueExtendsText({}, L), "");
});
