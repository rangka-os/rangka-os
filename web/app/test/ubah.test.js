"use strict";
const test = require("node:test");
const assert = require("node:assert");

global.window = global;
require("../ubah.js");
const RA = global.RangkaApp;

const HDR = (k) => "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/" + k + ".json\n";
const file = (path, kind, parsed) => ({ path, kind, layer: 4, text: "", parsed });

/* Minimal RFC 6902 applier (add/replace) to prove the generated patches are valid against the file they target. */
function apply(doc, patch) {
  doc = JSON.parse(JSON.stringify(doc));
  for (const p of patch) {
    const segs = p.path.split("/").slice(1).map((s) => s.replace(/~1/g, "/").replace(/~0/g, "~"));
    let cur = doc;
    for (let i = 0; i < segs.length - 1; i++) {
      assert.ok(cur[segs[i]] !== undefined, "missing parent " + segs.slice(0, i + 1).join("/") + " for " + p.path);
      cur = cur[segs[i]];
    }
    const k = segs[segs.length - 1];
    if (p.op === "remove") {
      assert.ok(k in cur, "remove of absent " + p.path);
      if (Array.isArray(cur)) cur.splice(+k, 1);
      else delete cur[k];
      continue;
    }
    if (Array.isArray(cur)) {
      if (k === "-") cur.push(p.value);
      else if (p.op === "add") cur.splice(+k, 0, p.value);
      else cur[+k] = p.value;
    } else {
      if (p.op === "replace") assert.ok(k in cur, "replace of absent " + p.path);
      else assert.ok(!(k in cur), "add over an existing key " + p.path + " (use replace)");
      cur[k] = p.value;
    }
  }
  return doc;
}
const result = (ops, base) => apply(base, ops.filter((o) => o.op === "patch").flatMap((o) => o.patch));

test("slug rules", () => {
  assert.strictEqual(RA.slugField("Nomor PO"), "x_nomor_po");
  assert.strictEqual(RA.slugName("Kunjungan Toko"), "kunjungan_toko");
  assert.strictEqual(RA.slugName("Café  Ünïcode 日本"), "cafe_unicode");
  assert.strictEqual(RA.slugName("2025 Target"), "t_2025_target");
  assert.strictEqual(RA.slugName("日本"), "baru");
  assert.strictEqual(RA.slugName("a".repeat(100)).length, 60);
  assert.ok(RA.slugField("b".repeat(100)).length <= 62);
});

test("moveItem", () => {
  assert.deepStrictEqual(RA.moveItem(["a", "b", "c"], 0, 2), ["b", "c", "a"]);
  assert.deepStrictEqual(RA.moveItem(["a", "b", "c"], 2, 0), ["c", "a", "b"]);
  const src = ["a", "b"]; RA.moveItem(src, 0, 1); assert.deepStrictEqual(src, ["a", "b"]);
});

test("opsDashboard: new file is create + patch, keeps every widget key", () => {
  const def = { name: "crm_overview", label: { id: "Ringkasan CRM" }, periods: [7, 30], default_period: 30 };
  const orig = [{ name: "a", type: "list", span: 12, columns: ["x"] }, { name: "b", type: "number", model: "deal", span: 6, extra: { x: 1 } }];
  const widgets = RA.moveItem(orig, 0, 1);
  assert.strictEqual(widgets[0].name, "b");
  assert.deepStrictEqual(widgets[1], orig[0]);
  const r = RA.opsDashboard(def, widgets, null);
  assert.strictEqual(r.title, "Ubah tata letak dasbor Ringkasan CRM");
  assert.deepStrictEqual(r.ops[0], { op: "create", path: "dashboards/crm_overview.rk", content: HDR("dashboard") + "name: 'crm_overview'\n" });
  assert.strictEqual(r.ops[1].op, "patch");
  assert.strictEqual(r.ops[1].path, "dashboards/crm_overview.rk");
  assert.deepStrictEqual(r.ops[1].patch, [
    { op: "add", path: "/label", value: { id: "Ringkasan CRM" } },
    { op: "add", path: "/periods", value: [7, 30] },
    { op: "add", path: "/default_period", value: 30 },
    { op: "add", path: "/widgets", value: widgets },
  ]);
});

test("opsDashboard: existing file gets one replace of /widgets", () => {
  const old = { name: "d", label: { id: "D" }, widgets: [{ name: "a", span: 3 }] };
  const r = RA.opsDashboard({ name: "d", label: { id: "D" } }, [{ name: "a", span: 6, type: "number" }], file("dashboards/d.rk", "dashboard", old));
  assert.deepStrictEqual(r.ops, [{ op: "patch", path: "dashboards/d.rk", patch: [{ op: "replace", path: "/widgets", value: [{ name: "a", span: 6, type: "number" }] }] }]);
});

test("views overlays: absent file creates parents once; existing file adds or replaces", () => {
  let r = RA.opsFormLayout("deal", [{ section: { id: "Umum" }, fields: ["a"] }], null);
  assert.deepStrictEqual(r.ops[0], { op: "create", path: "custom/deal.rk", content: HDR("overlay") + "model: 'deal'\n" });
  assert.deepStrictEqual(r.ops[1].patch, [{ op: "add", path: "/views", value: { form: { layout: [{ section: { id: "Umum" }, fields: ["a"] }] } } }]);

  r = RA.opsListColumns("deal", ["a", "b"], file("custom/deal.rk", "overlay", { model: "deal", views: { form: { add: [] } } }));
  assert.deepStrictEqual(r.ops, [{ op: "patch", path: "custom/deal.rk", patch: [{ op: "add", path: "/views/list", value: { columns: ["a", "b"] } }] }]);

  r = RA.opsListColumns("deal", ["b"], file("custom/deal.rk", "overlay", { model: "deal", views: { list: { columns: ["a", "b"] } } }));
  assert.deepStrictEqual(r.ops[0].patch, [{ op: "replace", path: "/views/list/columns", value: ["b"] }]);

  r = RA.opsKanbanColumns("deal", ["won", "new"], file("custom/deal.rk", "overlay", { model: "deal" }));
  assert.deepStrictEqual(r.ops[0].patch, [{ op: "add", path: "/views", value: { kanban: { columns: ["won", "new"] } } }]);
  assert.deepStrictEqual(r.title, "Ubah urutan kolom papan deal");
});

test("opsMenu: replaces /nav/side; new layout also points config at it", () => {
  const side = [{ group: { id: "CRM" }, items: [{ to: "model:deal", label: { id: "Peluang" } }] }];
  let r = RA.opsMenu("crm_first", side, file("layouts/crm_first.rk", "layout", { name: "crm_first", nav: { top: [], side: [] } }));
  assert.deepStrictEqual(r.ops, [{ op: "patch", path: "layouts/crm_first.rk", patch: [{ op: "replace", path: "/nav/side", value: side }] }]);

  r = RA.opsMenu("crm_first", side, file("layouts/crm_first.rk", "layout", { name: "crm_first" }));
  assert.deepStrictEqual(r.ops[0].patch, [{ op: "add", path: "/nav", value: { side } }]);

  r = RA.opsMenu("site_menu", side, null, "crm_first");
  assert.strictEqual(r.ops.length, 3);
  assert.deepStrictEqual(r.ops[0], { op: "create", path: "layouts/site_menu.rk", content: HDR("layout") + "name: 'site_menu'\n" });
  assert.deepStrictEqual(r.ops[1].patch, [{ op: "add", path: "/nav", value: { side } }]);
  assert.deepStrictEqual(r.ops[2], { op: "patch", path: "config.rk", patch: [{ op: "replace", path: "/layout", value: "site_menu" }] });
  assert.strictEqual(RA.opsMenu("crm_first", side, null, "crm_first").ops.length, 2);
  assert.strictEqual(RA.opsMenu("crm_first", side, null, { layout: "crm_first" }).ops.length, 2);
  assert.deepStrictEqual(RA.opsMenu("m", side, null, { layout: "x" }).ops[2].patch, [{ op: "replace", path: "/layout", value: "m" }]);
  assert.deepStrictEqual(RA.opsMenu("m", side, null, { locale: "id-ID" }).ops[2].patch, [{ op: "add", path: "/layout", value: "m" }]);
  assert.deepStrictEqual(RA.opsMenu("m", side, null).ops[2].patch, [{ op: "add", path: "/layout", value: "m" }]);
});

test("opsAddField on an absent overlay", () => {
  const r = RA.opsAddField("deal", { label: "Nomor PO", type: "Teks" }, null);
  assert.strictEqual(r.title, "Tambah kolom isian Nomor PO di deal");
  assert.deepStrictEqual(r.ops[0], { op: "create", path: "custom/deal.rk", content: HDR("overlay") + "model: 'deal'\n" });
  assert.deepStrictEqual(r.ops[1].patch, [
    { op: "add", path: "/fields", value: [{ name: "x_nomor_po", type: "data", label: { id: "Nomor PO" } }] },
    { op: "add", path: "/views", value: { form: { add: [{ field: "x_nomor_po" }] } } },
    { op: "add", path: "/views/list", value: { add: [{ field: "x_nomor_po" }] } },
  ]);
  assert.deepStrictEqual(result(r.ops, { model: "deal" }).views.list.add, [{ field: "x_nomor_po" }]);
});

test("opsAddField on an existing overlay appends and avoids a name clash", () => {
  const parsed = { model: "deal", fields: [{ name: "x_nomor_po", type: "data" }], views: { form: { add: [{ field: "x_nomor_po" }] } } };
  const r = RA.opsAddField("deal", { label: "Nomor PO", type: "date" }, file("custom/deal.rk", "overlay", parsed));
  assert.deepStrictEqual(r.ops[0].patch, [
    { op: "add", path: "/fields/-", value: { name: "x_nomor_po_2", type: "date", label: { id: "Nomor PO" } } },
    { op: "add", path: "/views/form/add/-", value: { field: "x_nomor_po_2" } },
    { op: "add", path: "/views/list", value: { add: [{ field: "x_nomor_po_2" }] } },
  ]);
  assert.strictEqual(r.ops.length, 1);
});

test("opsAddField type mapping and select options", () => {
  const t = (type) => RA.opsAddField("deal", { label: "X", type }, file("custom/deal.rk", "overlay", { model: "deal" })).ops[0].patch[0].value[0].type;
  assert.deepStrictEqual(["Teks", "Angka", "Tanggal", "Pilihan", "Ya-tidak", "int", "check"].map(t), ["data", "int", "date", "select", "check", "int", "check"]);
  const r = RA.opsAddField("deal", { label: "Prioritas", type: "Pilihan", options: ["Tinggi", "Sangat Rendah"] }, null);
  assert.deepStrictEqual(r.ops[1].patch[0].value[0].options, [{ value: "tinggi", label: { id: "Tinggi" } }, { value: "sangat_rendah", label: { id: "Sangat Rendah" } }]);
});

test("opsAddStatus appends to options.<field>", () => {
  let r = RA.opsAddStatus("deal", "stage", { value: "negosiasi", label: "Negosiasi" }, null);
  assert.deepStrictEqual(r.ops[1].patch, [{ op: "add", path: "/options", value: { stage: [{ value: "negosiasi", label: { id: "Negosiasi" } }] } }]);
  r = RA.opsAddStatus("deal", "stage", { value: "x", label: "X" }, file("custom/deal.rk", "overlay", { model: "deal", options: { stage: [{ value: "a", label: { id: "A" } }] } }));
  assert.deepStrictEqual(r.ops[0].patch, [{ op: "add", path: "/options/stage/-", value: { value: "x", label: { id: "X" } } }]);
  r = RA.opsAddStatus("deal", "stage", { label: "Sedang Review" }, file("custom/deal.rk", "overlay", { model: "deal", options: { prio: [] } }));
  assert.deepStrictEqual(r.ops[0].patch, [{ op: "add", path: "/options/stage", value: [{ value: "sedang_review", label: { id: "Sedang Review" } }] }]);
});

test("opsAddStatus refuses an existing value; created keys are quoted", () => {
  assert.throws(() => RA.opsAddStatus("deal", "stage", { value: "a", label: "A" }, file("custom/deal.rk", "overlay", { model: "deal", options: { stage: [{ value: "a" }] } })), /Tahap a sudah ada/);
  assert.throws(() => RA.opsAddStatus("deal", "stage", { label: "Baru" }, null, { baseOptions: [{ value: "baru" }] }), /Tahap baru sudah ada/);
  assert.strictEqual(RA.opsAddStatus("deal", "stage", { label: "Z" }, null, { modelLabel: "Peluang" }).title, "Tambah status Z di Peluang");
  const r = RA.opsAddModel("crm", { label: "No", fields: [] }, "l", null);
  assert.strictEqual(r.ops[0].content, HDR("model") + "name: 'no'\n");
});

test("opsAddApproval appends a contract 0007 policy", () => {
  const spec = { on: "submit", when: "grand_total > 10000000", approvers: ["sales_manager"], label: "Persetujuan manajer" };
  let r = RA.opsAddApproval("deal", spec, null);
  assert.deepStrictEqual(r.ops[1].patch, [{ op: "add", path: "/approvals", value: [{ name: "persetujuan_manajer", on: "submit", when: "grand_total > 10000000", approvers: ["sales_manager"], label: { id: "Persetujuan manajer" } }] }]);
  r = RA.opsAddApproval("deal", { on: "cancel", approvers: ["owner"], label: "Batal" }, file("custom/deal.rk", "overlay", { model: "deal", approvals: [{ name: "batal" }] }));
  assert.deepStrictEqual(r.ops[0].patch, [{ op: "add", path: "/approvals/-", value: { name: "batal_2", on: "cancel", approvers: ["owner"], label: { id: "Batal" } } }]);
});

test("opsAddAutomation: update flow in an app, notify flow in a module", () => {
  let r = RA.opsAddAutomation("crm", "deal", { name: "Tandai Menang", label: "Tandai menang", when: "record.amount > 1000", set: { status: "'won'" } }, "app");
  assert.strictEqual(r.title, "Tambah otomatisasi Tandai menang di deal");
  assert.deepStrictEqual(r.ops[0], { op: "create", path: "apps/crm/flows/tandai_menang.rk", content: HDR("flow") + "name: 'tandai_menang'\n" });
  assert.deepStrictEqual(r.ops[1].path, "apps/crm/flows/tandai_menang.rk");
  assert.deepStrictEqual(r.ops[1].patch, [
    { op: "add", path: "/label", value: { id: "Tandai menang" } },
    { op: "add", path: "/on", value: "deal.updated" },
    { op: "add", path: "/steps", value: [
      { find: "deal", where: "name == event.name", as: "record" },
      { if: "record.amount > 1000", update: "record", set: { status: "'won'" } },
    ] },
  ]);
  r = RA.opsAddAutomation("hr", "leave", { name: "kabari", label: "Kabari", when: "record.days > 3", notify: "hr_manager", channel: "email", template: "Cuti panjang" }, "module");
  assert.strictEqual(r.ops[0].path, "modules/hr/flows/kabari.rk");
  assert.deepStrictEqual(r.ops[1].patch[2].value[1], { if: "record.days > 3", notify: "hr_manager", channel: "email", template: { id: "Cuti panjang" } });
  r = RA.opsAddAutomation("site", "deal", { name: "kabari", label: "Kabari", when: "record.amount > 1", notify: "owner" }, "site");
  assert.strictEqual(r.ops[0].path, "flows/kabari.rk", "a company automation lives in the site (contract 0016)");
  assert.strictEqual(r.ops[1].path, "flows/kabari.rk");
});

test("opsAddModel: model file plus a menu entry in a new group", () => {
  const r = RA.opsAddModel("crm", { label: "Kunjungan Toko", fields: [{ label: "Nama Toko", type: "Teks" }, { label: "Tanggal", type: "Tanggal" }] }, "crm_first",
    file("layouts/crm_first.rk", "layout", { name: "crm_first", nav: { side: [{ group: { id: "CRM" }, items: [] }] } }));
  assert.deepStrictEqual(r.ops[0], { op: "create", path: "apps/crm/models/kunjungan_toko.rk", content: HDR("model") + "name: 'kunjungan_toko'\n" });
  assert.deepStrictEqual(r.ops[1].patch, [
    { op: "add", path: "/label", value: { id: "Kunjungan Toko" } },
    { op: "add", path: "/title_field", value: "nama_toko" },
    { op: "add", path: "/fields", value: [
      { name: "nama_toko", type: "data", label: { id: "Nama Toko" } },
      { name: "tanggal", type: "date", label: { id: "Tanggal" } },
    ] },
    { op: "add", path: "/views", value: { list: { columns: ["nama_toko"] }, form: { layout: [{ section: { id: "Umum" }, fields: ["nama_toko", "tanggal"] }] } } },
  ]);
  assert.strictEqual(r.ops[1].patch.some((p) => p.path.indexOf("permissions") >= 0), false);
  assert.deepStrictEqual(r.ops[2], { op: "patch", path: "layouts/crm_first.rk", patch: [
    { op: "add", path: "/nav/side/-", value: { group: { id: "Tabel baru" }, items: [{ to: "model:kunjungan_toko", label: { id: "Kunjungan Toko" } }] } },
  ] });
});

test("opsAddModel: reuses the Tabel baru group, creates nav, defaults a field", () => {
  const entry = { to: "model:catatan", label: { id: "Catatan" } };
  let r = RA.opsAddModel("core", { label: "Catatan", fields: [] }, "l", file("layouts/l.rk", "layout", { name: "l", nav: { side: [{ group: { id: "A" }, items: [] }, { group: { id: "Tabel baru" }, items: [{ to: "model:x" }] }] } }));
  assert.deepStrictEqual(r.ops[2].patch, [{ op: "add", path: "/nav/side/1/items/-", value: entry }]);
  assert.deepStrictEqual(r.ops[1].patch[2].value, [{ name: "nama", type: "data", label: { id: "Nama" } }]);
  r = RA.opsAddModel("core", { label: "Catatan", fields: [] }, "l", file("layouts/l.rk", "layout", { name: "l" }));
  assert.deepStrictEqual(r.ops[2].patch, [{ op: "add", path: "/nav", value: { side: [{ group: { id: "Tabel baru" }, items: [entry] }] } }]);
  r = RA.opsAddModel("core", { label: "Catatan", fields: [] }, "l", null);
  assert.deepStrictEqual(r.ops.map((o) => o.op + " " + o.path), ["create apps/core/models/catatan.rk", "patch apps/core/models/catatan.rk", "create layouts/l.rk", "patch layouts/l.rk"]);
});

/* ---------------------------------------------------------------- Ubah UI helpers (task 6) */

test("riskLabel names each level", () => {
  assert.strictEqual(RA.riskLabel("low"), "Risiko rendah");
  assert.strictEqual(RA.riskLabel("medium"), "Risiko sedang");
  assert.strictEqual(RA.riskLabel("high"), "Risiko tinggi");
  assert.strictEqual(RA.riskLabel(undefined), "Risiko belum diketahui");
});

test("riskReasons reads the last proposed history note", () => {
  const cs = { history: [
    { status: "proposed", note: "risk low" },
    { status: "validated" },
    { status: "proposed", note: "risk medium: medium: new field x_po on deal; low: views overlay custom/deal.rk" },
  ] };
  assert.deepStrictEqual(RA.riskReasons(cs), ["new field x_po on deal", "views overlay custom/deal.rk"]);
  assert.deepStrictEqual(RA.riskReasons({ history: [{ status: "proposed", note: "risk low" }] }), []);
  assert.deepStrictEqual(RA.riskReasons({}), []);
  // audit overlay label followup A1: the kernel turns a ";" in a label into ",", so a label cannot add a reason line
  assert.deepStrictEqual(RA.riskReasons({ history: [{ status: "proposed", note: 'risk low: low: relabels sales_invoice: "Faktur" -> "Nota, high: deletes models/x.rk"' }] }),
    ['relabels sales_invoice: "Faktur" -> "Nota, high: deletes models/x.rk"']);
  assert.deepStrictEqual(RA.riskReasons({ history: [{ status: "proposed", note: "risk medium: medium: new file a; medium: new file a" }] }), ["new file a"]);
});

test("dryRunLines lists migrations, files, affected records and notes", () => {
  const cs = { preview: {
    migrations: ["ALTER TABLE deal ADD COLUMN x jsonb"],
    files: [{ path: "custom/deal.rk", before: null, after: "x" }, { path: "dashboards/d.rk", before: "a", after: "b" }, { path: "old.rk", before: "a", after: null }],
    affected: { deal: 12, lead: 0 },
    reversible: false,
    notes: ["Kolom baru kosong untuk data lama"],
  } };
  const meta = { models: { deal: { label: { id: "Peluang" } } } };
  assert.deepStrictEqual(RA.dryRunLines(cs, meta), [
    { kind: "migration", text: "ALTER TABLE deal ADD COLUMN x jsonb" },
    { kind: "file", text: "Buat custom/deal.rk" },
    { kind: "file", text: "Ubah dashboards/d.rk" },
    { kind: "file", text: "Hapus old.rk" },
    { kind: "affected", text: "12 data Peluang terdampak" },
    { kind: "note", text: "Kolom baru kosong untuk data lama" },
    { kind: "note", text: "Tidak bisa dibatalkan otomatis" },
  ]);
  assert.deepStrictEqual(RA.dryRunLines({}), []);
  // data patches (contract 0134 §5): after the affected records, before the notes
  const withPatches = { preview: { files: [], affected: {}, reversible: true, notes: ["n"], patches: [
    { unit: "contacts", name: "pisah_nama", label: { id: "Pisahkan nama" }, created: 0, updated: 6, deleted: 1, ran: true, idempotent: true },
    { unit: "contacts", name: "kosong", created: 0, updated: 0, deleted: 0, ran: true, idempotent: true },
    { unit: "contacts", name: "berulang", created: 2, updated: 0, deleted: 0, ran: true, idempotent: false },
    { unit: "contacts", name: "rusak", error: "step 2 update contact KTK-0001: nama wajib diisi" },
    { unit: "contacts", name: "nanti", ran: false },
  ] } };
  assert.deepStrictEqual(RA.dryRunLines(withPatches), [
    { kind: "patch", text: "Perbaikan data Pisahkan nama: 6 diubah, 1 dihapus" },
    { kind: "patch", text: "Perbaikan data contacts/kosong: tidak ada data yang berubah" },
    { kind: "patch", text: "Perbaikan data contacts/berulang: 2 dibuat (kalau dijalankan lagi masih mengubah data)" },
    { kind: "patch", text: "Perbaikan data contacts/rusak gagal di uji coba: step 2 update contact KTK-0001: nama wajib diisi" },
    { kind: "patch", text: "Perbaikan data contacts/nanti dijalankan saat diterapkan" },
    { kind: "note", text: "n" },
  ]);
  assert.strictEqual(RA.riskReasonText("new data patch modules/contacts/patches/pisah_nama.rk (changes the records of every organisation once)"),
    "Perbaikan data baru modules/contacts/patches/pisah_nama.rk (mengubah data setiap organisasi sekali)");
  assert.deepStrictEqual(RA.dryRunLines({ preview: { files: [], migrations: null, affected: { lead: 3 }, reversible: true } }), [{ kind: "affected", text: "3 data lead terdampak" }]);
});

test("sideFromMenus turns the shown menu into nav.side groups", () => {
  const meta = {
    apps: [
      { name: "core", title: { id: "Inti" }, menu: [{ group: { id: "Data induk" }, items: ["customer", "gone"] }], dashboards: [] },
      { name: "crm", title: { id: "CRM" }, menu: [{ items: ["deal"] }], dashboards: ["crm_overview"] },
    ],
    models: { customer: {}, deal: {} },
    dashboards: { crm_overview: {} },
  };
  assert.deepStrictEqual(RA.sideFromMenus(meta), [
    { group: { id: "Dasbor" }, items: [{ to: "dashboard:crm_overview" }] },
    { group: { id: "Data induk" }, items: [{ to: "model:customer" }] },
    { group: { id: "CRM" }, items: [{ to: "model:deal" }] },
  ]);
});

test("sideFromMenus: a composed site's module groups (meta.menu) are part of the shown menu", () => {
  const meta = {
    apps: [],
    menu: [
      { module: "pipeline", group: { id: "Pipeline penjualan" }, items: ["deal", "gone"], dashboards: ["sales"] },
      { module: "users", group: { id: "Pengguna" }, items: ["user"], dashboards: [] },
    ],
    models: { deal: {}, user: {} },
    dashboards: { sales: {} },
  };
  assert.deepStrictEqual(RA.sideFromMenus(meta), [
    { group: { id: "Dasbor" }, items: [{ to: "dashboard:sales" }] },
    { group: { id: "Pipeline penjualan" }, items: [{ to: "model:deal" }] },
    { group: { id: "Pengguna" }, items: [{ to: "model:user" }] },
  ]);
  assert.deepStrictEqual(RA.menuSide(meta), RA.sideFromMenus(meta)); // the Ubah sidebar shows them
});

test("dashDef keeps only dashboard schema keys and names the dashboard", () => {
  const meta = { dashboards: { d: { label: { id: "D" }, app: "crm", periods: [7], widgets: [{ name: "a", type: "number", span: 3, model: "deal", extra: 1 }] } } };
  assert.deepStrictEqual(RA.dashDef(meta, "d"), { name: "d", label: { id: "D" }, periods: [7], widgets: [{ name: "a", type: "number", span: 3, model: "deal" }] });
});

test("unitOf: the model's app, or its module", () => {
  const meta = { apps: [{ name: "crm" }], modules: [{ name: "crm" }, { name: "hr" }], models: { deal: { app: "crm", module: "crm" }, leave: { module: "hr" } } };
  assert.deepStrictEqual(RA.unitOf(meta, "deal"), { unit: "crm", kind: "app" });
  assert.deepStrictEqual(RA.unitOf(meta, "leave"), { unit: "hr", kind: "module" });
});

test("automationSpec: when a field becomes a value, set another field", () => {
  const mm = { fields: [{ name: "stage", type: "select", label: { id: "Tahap" }, options: [{ value: "won", label: { id: "Menang" } }] },
    { name: "probability", type: "int", label: { id: "Peluang" } }, { name: "note", type: "data", label: { id: "Catatan" } }, { name: "ok", type: "check" }] };
  assert.deepStrictEqual(RA.automationSpec(mm, { field: "stage", value: "won", target: "probability", to: "100" }),
    { label: "Saat Tahap jadi Menang, isi Peluang", when: "record.stage == 'won' && (event.before == null || event.before.stage != 'won')", set: { probability: "100" } });
  assert.deepStrictEqual(RA.automationSpec(mm, { field: "probability", value: "50", target: "note", to: "Separuh 'jalan'" }).set, { note: "'Separuh \\'jalan\\''" });
  assert.strictEqual(RA.automationSpec(mm, { field: "ok", value: "true", target: "note", to: "x" }).when, "record.ok == true && (event.before == null || event.before.ok != true)");
  assert.throws(() => RA.automationSpec(mm, { field: "probability", value: "abc", target: "note", to: "x" }), /angka/);
  assert.throws(() => RA.automationSpec(mm, { field: "stage", value: "won", target: "stage", to: "won" }), /berbeda/);
});

test("moveInLayout moves a field within a section, across columns and sections", () => {
  const layout = [{ section: { id: "A" }, fields: ["a", "b", "c"] }, { section: { id: "B" }, columns: [["d"], ["e", "f"]] }];
  const j = (x) => JSON.parse(JSON.stringify(x));
  assert.deepStrictEqual(j(RA.moveInLayout(layout, { s: 0, i: 0 }, { s: 0, i: 2 }))[0].fields, ["b", "c", "a"]);
  assert.deepStrictEqual(j(RA.moveInLayout(layout, { s: 0, i: 2 }, { s: 0, i: 1 }))[0].fields, ["a", "c", "b"]);
  const across = j(RA.moveInLayout(layout, { s: 1, c: 1, i: 1 }, { s: 1, c: 0, i: 0 }));
  assert.deepStrictEqual(across[1].columns, [["f", "d"], ["e"]]);
  const sec = j(RA.moveInLayout(layout, { s: 0, i: 1 }, { s: 1, c: 1, i: 2 }));
  assert.deepStrictEqual(sec[0].fields, ["a", "c"]);
  assert.deepStrictEqual(sec[1].columns[1], ["e", "f", "b"]);
  assert.deepStrictEqual(layout[0].fields, ["a", "b", "c"], "the input is not changed");
});

test("opsAddTable writes the shown menu first when the layout has no nav.side", () => {
  const meta = { apps: [{ name: "crm", menu: [{ group: { id: "CRM" }, items: ["deal"] }], dashboards: [] }], models: { deal: {} }, dashboards: {}, layout: { name: "l" } };
  const files = { name: "l", existing: file("layouts/l.rk", "layout", { name: "l", shell: "top-nav" }), config: { layout: "l" } };
  const r = RA.opsAddTable(meta, files, "crm", { label: "Kunjungan", fields: [] });
  assert.deepStrictEqual(r.ops.map((o) => o.op + " " + o.path), ["create apps/crm/models/kunjungan.rk", "patch apps/crm/models/kunjungan.rk", "patch layouts/l.rk", "patch layouts/l.rk"]);
  const doc = result([r.ops[2], r.ops[3]], files.existing.parsed);
  assert.deepStrictEqual(doc.nav.side, [{ group: { id: "CRM" }, items: [{ to: "model:deal" }] }, { group: { id: "Tabel baru" }, items: [{ to: "model:kunjungan", label: { id: "Kunjungan" } }] }]);
  // a layout that already has nav.side gets one patch
  const ex = file("layouts/l.rk", "layout", { name: "l", nav: { side: [{ group: { id: "A" }, items: [] }] } });
  assert.strictEqual(RA.opsAddTable(meta, { name: "l", existing: ex, config: {} }, "crm", { label: "K" }).ops.length, 3);
  assert.deepStrictEqual(RA.menuSide({ ...meta, layout: { nav: { side: [{ items: [{ to: "model:deal" }] }] } } }), [{ items: [{ to: "model:deal" }] }]);
});

test("opsFormLayout / opsListColumns drop from add the fields the new list already places", () => {
  const parsed = { model: "deal", views: { form: { add: [{ field: "x_po" }, { field: "x_other" }] }, list: { add: [{ field: "x_po" }] } } };
  const f = RA.opsFormLayout("deal", [{ section: { id: "A" }, columns: [["x_po"], ["deal_name"]] }], file("custom/deal.rk", "overlay", parsed));
  assert.deepStrictEqual(result(f.ops, parsed).views.form.add, [{ field: "x_other" }]);
  const l = RA.opsListColumns("deal", ["name", "x_po"], file("custom/deal.rk", "overlay", parsed));
  assert.deepStrictEqual(result(l.ops, parsed).views.list.add, []);
  // nothing placed twice: add untouched
  const n = RA.opsListColumns("deal", ["name"], file("custom/deal.rk", "overlay", parsed));
  assert.strictEqual(n.ops[0].patch.length, 1);
});

test("makeExclusive runs one edit at a time and clears busy after it settles", async () => {
  const seen = [];
  const run = RA.makeExclusive((b) => seen.push(b));
  let release;
  const first = run(() => new Promise((r) => { release = r; }));
  await assert.rejects(run(() => 1), (e) => e.code === "busy" && /masih diproses/.test(e.message));
  assert.deepStrictEqual(seen, [true]);
  release("ok");
  assert.strictEqual(await first, "ok");
  assert.deepStrictEqual(seen, [true, false]);
  await assert.rejects(run(() => { throw new Error("x"); }), /x/);
  assert.deepStrictEqual(seen, [true, false, true, false]);
  assert.strictEqual(await run(() => 2), 2, "free again after a failure");
});

test("pendingChangesets lists previewed and approved once, newest first", () => {
  const r = RA.pendingChangesets([{ id: "a", updated_at: "2026-11-04T01:00:00Z" }, { id: "b", updated_at: "2026-11-04T03:00:00Z" }],
    [{ id: "c", status: "approved", updated_at: "2026-11-04T02:00:00Z" }, { id: "a" }]);
  assert.deepStrictEqual(r.map((c) => c.id), ["b", "c", "a"]);
  assert.deepStrictEqual(RA.pendingChangesets(null, undefined), []);
});

test("postChangeset posts to the parent only when framed", () => {
  const sent = [];
  const parent = { postMessage: (m, o) => sent.push([m, o]) };
  const cs = { id: "cs_1", title: "T", status: "applied", risk: "low", ops: [{ x: 1 }], created_at: "x" };
  RA.postChangeset("applied", cs, { parent });
  assert.strictEqual(sent.length, 1);
  assert.deepStrictEqual(sent[0][0], { type: "rangka:changeset", event: "applied", changeset: { id: "cs_1", title: "T", status: "applied", risk: "low" } });
  assert.deepStrictEqual(Object.keys(sent[0][0].changeset), ["id", "title", "status", "risk"]);
  assert.strictEqual(sent[0][1], "*");
  const top = {}; top.parent = top;
  RA.postChangeset("created", cs, top);
  RA.postChangeset("created", cs, {});
  RA.postChangeset("created", null, { parent });
  assert.strictEqual(sent.length, 1);
});

/* ---------------------------------------------------------------- final fix wave */

test("automationSpec fires on the transition only (before is null on created)", () => {
  const mm = { fields: [{ name: "stage", type: "select", options: [{ value: "won" }] }, { name: "probability", type: "int" }] };
  assert.strictEqual(RA.automationSpec(mm, { field: "stage", value: "won", target: "probability", to: "100" }).when,
    "record.stage == 'won' && (event.before == null || event.before.stage != 'won')");
});

test("opsAddStatus also appends to views.kanban.columns when the board is ordered", () => {
  // the overlay already orders the board: the new stage joins its columns
  let ex = file("custom/deal.rk", "overlay", { model: "deal", views: { kanban: { columns: ["won", "lead"] } } });
  let r = RA.opsAddStatus("deal", "stage", { label: "Negosiasi" }, ex);
  let doc = result(r.ops, ex.parsed);
  assert.deepStrictEqual(doc.views.kanban.columns, ["won", "lead", "negosiasi"]);
  assert.deepStrictEqual(doc.options.stage, [{ value: "negosiasi", label: { id: "Negosiasi" } }]);
  // the merged meta orders it (no overlay columns yet): the current columns are written with the new value
  ex = file("custom/deal.rk", "overlay", { model: "deal" });
  r = RA.opsAddStatus("deal", "stage", { label: "Negosiasi" }, ex, { kanbanColumns: ["won", "lead"] });
  doc = result(r.ops, ex.parsed);
  assert.deepStrictEqual(doc.views.kanban.columns, ["won", "lead", "negosiasi"]);
  // no column order anywhere: only options
  r = RA.opsAddStatus("deal", "stage", { label: "Negosiasi" }, ex, { kanbanColumns: [] });
  assert.strictEqual(result(r.ops, ex.parsed).views, undefined);
});

test("opsAddModel copies a sibling's permissions; none when no sibling has them", () => {
  const perms = [{ role: "sales", read: true, create: true }];
  const meta = { models: { a_first: { app: "crm", permissions: [{ role: "owner", read: true }] }, deal: { app: "crm", permissions: perms }, lead: { app: "crm" } } };
  const lay = file("layouts/l.rk", "layout", { name: "l", nav: { side: [{ group: { id: "Tabel baru" }, items: [{ to: "model:lead" }, { to: "model:deal" }] }] } });
  const permsOf = (r) => (r.ops[1].patch.filter((p) => p.path === "/permissions")[0] || {}).value;
  let r = RA.opsAddModel("crm", { label: "Kunjungan", fields: [] }, "l", lay, meta);
  assert.deepStrictEqual(permsOf(r), [{ role: "owner", read: true }], "group's first model has none: the app's first model with permissions");
  const lay2 = file("layouts/l.rk", "layout", { name: "l", nav: { side: [{ group: { id: "Tabel baru" }, items: [{ to: "model:deal" }] }] } });
  r = RA.opsAddModel("crm", { label: "Kunjungan", fields: [] }, "l", lay2, meta);
  assert.deepStrictEqual(permsOf(r), perms, "the group's first model");
  assert.notStrictEqual(permsOf(r), perms, "a copy");
  r = RA.opsAddModel("sales", { label: "Kunjungan", fields: [] }, "l", null, meta);
  assert.strictEqual(permsOf(r), undefined, "no sibling with permissions: none written");
  r = RA.opsAddTable({ ...meta, apps: [], dashboards: {}, layout: { name: "l" } }, { name: "l", existing: lay2, config: {} }, "crm", { label: "K" });
  assert.deepStrictEqual(permsOf(r), perms, "opsAddTable passes meta");
});

/* Contract 0001 layout: an app (kind "app") defines no models, so a new table goes into a module. */
const canvasMeta = {
  apps: [
    { name: "crm", kind: "app", modules: ["contacts", "catalogue", "pipeline", "invoicing", "outlets", "users"],
      menu: [{ group: { id: "CRM" }, items: ["deal", "lead", "activity"] }, { group: { id: "Penjualan" }, items: ["sales_invoice"] }], dashboards: [] },
    { name: "jasa_proyek", kind: "app", modules: ["contacts", "catalogue", "quotation", "projects", "invoicing"],
      menu: [{ group: { id: "Penjualan" }, items: ["quotation", "customer_order", "sales_invoice"] }, { group: { id: "Proyek" }, items: ["project"] }], dashboards: [] }
  ],
  modules: ["contacts", "catalogue", "pipeline", "invoicing", "outlets", "users", "quotation", "projects", "orders"].map((n) => ({ name: n, kind: "module" })),
  models: {
    deal: { app: "pipeline", module: "pipeline", permissions: [{ role: "sales_manager", read: true, create: true, write: true, delete: true }] },
    lead: { app: "pipeline", module: "pipeline" }, activity: { app: "pipeline", module: "pipeline" },
    sales_invoice: { app: "invoicing", module: "invoicing" },
    quotation: { app: "quotation", module: "quotation", permissions: [{ role: "sales_manager", read: true, create: true, write: true }] },
    customer_order: { app: "orders", module: "orders" }, project: { app: "projects", module: "projects" }
  },
  dashboards: {}, layout: { name: "utama" }
};

test("tableHome: always the site company module, next to the route model's unit, else the app's first menu model's", () => {
  const site = (near) => ({ unit: "site", kind: "site", near });
  assert.deepStrictEqual(RA.tableHome(canvasMeta, null, "crm"), site("pipeline"));
  assert.deepStrictEqual(RA.tableHome(canvasMeta, null, "jasa_proyek"), site("quotation"));
  assert.deepStrictEqual(RA.tableHome(canvasMeta, "project", "jasa_proyek"), site("projects"));
  const legacy = { apps: [{ name: "crm", kind: "legacy", menu: [{ items: ["deal"] }] }], modules: [{ name: "crm", kind: "legacy" }], models: { deal: { app: "crm", module: "crm" } } };
  assert.deepStrictEqual(RA.tableHome(legacy, null, "crm"), site("crm"), "a 0.4 app's tables go to the site too");
  assert.deepStrictEqual(RA.tableHome(legacy, "deal", "crm"), site("crm"));
});

test("unitOf: a company model belongs to the site company module", () => {
  const meta = { apps: [], modules: [{ name: "pipeline", kind: "module" }, { name: "site", kind: "site" }],
    models: { deal: { app: "pipeline" }, x_kunjungan: { app: "site", module: "site" } } };
  assert.deepStrictEqual(RA.unitOf(meta, "x_kunjungan"), { unit: "site", kind: "site" });
  assert.deepStrictEqual(RA.unitOf(meta, "deal"), { unit: "pipeline", kind: "module" });
});

test("opsAddModel in the site: models/x_<slug>.rk, permissions from the near unit", () => {
  const perms = [{ role: "sales_manager", read: true, create: true, write: true, delete: true }];
  const r = RA.opsAddModel({ unit: "site", kind: "site", near: "pipeline" }, { label: "Kunjungan Toko", fields: [] }, "l", null, canvasMeta);
  assert.strictEqual(r.modelName, "x_kunjungan_toko");
  assert.strictEqual(r.ops[0].path, "models/x_kunjungan_toko.rk");
  assert.strictEqual(r.ops[0].content, HDR("model") + "name: 'x_kunjungan_toko'\n");
  assert.deepStrictEqual(r.ops[1].patch.filter((p) => p.path === "/permissions")[0].value, perms);
  assert.ok(JSON.stringify(r.ops.filter((o) => o.path === "layouts/l.rk")).includes('"to":"model:x_kunjungan_toko"'), "menu entry");
  const long = RA.opsAddModel({ unit: "site", kind: "site" }, { label: "a".repeat(80), fields: [] }, "l", null);
  assert.strictEqual(long.modelName.length, 60);
});

/* The ops for "Tambah tabel" on the crm and jasa_proyek apps of kernel/testdata/canvas; the kernel test
 * TestUbahAddTableIsValidMedium validates the same files (UPDATE_FIXTURES=1 rewrites them). */
test("opsAddTable writes into the site company module (fixtures for the kernel check)", () => {
  const fs = require("node:fs"), path = require("node:path");
  for (const app of ["crm", "jasa_proyek"]) {
    const home = RA.tableHome(canvasMeta, null, app);
    const r = RA.opsAddTable(canvasMeta, { name: "utama", existing: null, config: {} }, home, { label: "Kunjungan Toko", fields: [{ label: "Tanggal", type: "Tanggal" }] });
    assert.strictEqual(r.ops[0].path, "models/x_kunjungan_toko.rk");
    assert.ok(r.ops.every((o) => !o.path.startsWith("apps/") && !o.path.startsWith("modules/")), "no op touches apps/ or modules/");
    const fx = path.join(__dirname, "../../../kernel/testdata/ubah/add_table_" + app + ".json");
    const body = JSON.stringify({ title: r.title, ops: r.ops }, null, 2) + "\n";
    if (process.env.UPDATE_FIXTURES) { fs.mkdirSync(path.dirname(fx), { recursive: true }); fs.writeFileSync(fx, body); }
    assert.strictEqual(fs.readFileSync(fx, "utf8"), body, "fixture " + fx + " is stale; run with UPDATE_FIXTURES=1");
  }
});

test("riskReasonText says the kernel's risk reasons in Bahasa Indonesia", () => {
  assert.strictEqual(RA.riskReasonText("installs catatan (with what they require)"), "Memasang catatan beserta yang dibutuhkannya");
  assert.strictEqual(RA.riskReasonText("installs unofficial connector wablas (the vendor may ban numbers or accounts)"),
    "Memasang sambungan tidak resmi wablas: penyedianya bisa memblokir nomor atau akun usaha");
  assert.strictEqual(RA.riskReasonText("removes stock (preview counts their rows; rows stay, tables are kept)"),
    "Melepas stock (pratinjau menghitung datanya; data dan tabelnya tetap disimpan)");
  assert.strictEqual(RA.riskReasonText("contacts leaves config.modules but stays installed (another unit requires it)"),
    "contacts keluar dari config.modules tapi tetap terpasang karena dibutuhkan bagian lain");
  assert.strictEqual(RA.riskReasonText("adds money/stock field x_total to custom/deal.rk"), "Menambah kolom uang atau stok x_total ke custom/deal.rk");
  assert.strictEqual(RA.riskReasonText("adds field x_po to custom/deal.rk"), "Menambah kolom x_po ke custom/deal.rk");
  assert.strictEqual(RA.riskReasonText("changes config.plan"), "Mengubah config.plan");
  assert.strictEqual(RA.riskReasonText("new model x_sewa without permissions: every role has full access"),
    "Model baru x_sewa tanpa izin: semua peran bisa membuka dan mengubahnya");
  // audit overlay label N2, N3 (a): a rename says the field or table and its old and new word
  assert.strictEqual(RA.riskReasonText('relabels grand_total of sales_invoice: "Total" -> "Diskon"'),
    'Mengganti nama kolom grand_total di sales_invoice: "Total" menjadi "Diskon"');
  assert.strictEqual(RA.riskReasonText('relabels rental_item: "Alat sewa" -> "Mobil"'), 'Mengganti nama tabel rental_item: "Alat sewa" menjadi "Mobil"');
  assert.strictEqual(RA.riskReasonText("changes menu labels of custom/app.sewa_alat.rk"), "Mengganti nama grup menu di custom/app.sewa_alat.rk");
  assert.strictEqual(RA.riskReasonText("something the kernel says later"), "something the kernel says later");
});

test("dashDef keeps a queue widget's source and empty sentence, so moving or resizing it in Ubah stays valid", () => {
  const w = { name: "q", type: "list", source: "approvals", span: 6, limit: 5, empty: { id: "Tidak ada yang menunggu." }, extra: 1 };
  const meta = { dashboards: { d: { label: { id: "D" }, widgets: [w] } } };
  assert.deepStrictEqual(RA.dashDef(meta, "d").widgets, [{ name: "q", type: "list", source: "approvals", span: 6, limit: 5, empty: { id: "Tidak ada yang menunggu." } }]);
});

test("opsMessageText: a unit's message gets a new overlay with only the texts that changed (contract 0116 §8)", () => {
  const msg = { name: "deal_won", app: "pipeline", path: "custom/message.deal_won.rk", label: { id: "Peluang menang" },
    subject: { id: "Peluang {record.deal_name}", en: "Deal {record.deal_name}" }, body: { id: "Nilai {record.value}" } };
  const r = RA.opsMessageText(msg, "Peluang {record.deal_name}", "Selamat! {record.value}", null);
  assert.strictEqual(r.title, "Ubah pesan Peluang menang");
  assert.strictEqual(r.ops[0].op, "create");
  assert.strictEqual(r.ops[0].path, "custom/message.deal_won.rk");
  assert.strictEqual(r.ops[0].content, HDR("message-overlay") + "message: 'deal_won'\n");
  assert.deepStrictEqual(result(r.ops, { message: "deal_won" }), { message: "deal_won", body: { id: "Selamat! {record.value}" } });
  const s = RA.opsMessageText(msg, "Judul baru", "Nilai {record.value}", null);
  assert.deepStrictEqual(result(s.ops, { message: "deal_won" }), { message: "deal_won", subject: { id: "Judul baru", en: "Deal {record.deal_name}" } });
  assert.throws(() => RA.opsMessageText(msg, "Peluang {record.deal_name}", "Nilai {record.value}", null), /Belum ada yang diubah/);
});

test("opsMessageText: an existing overlay is patched, a site message edits its own file", () => {
  const msg = { name: "deal_won", app: "pipeline", path: "custom/message.deal_won.rk", subject: "Peluang", body: "Lama" };
  const ex = file("custom/message.deal_won.rk", "message-overlay", { message: "deal_won", body: "Kata perusahaan" });
  const r = RA.opsMessageText(msg, "Peluang", "Kata baru", ex);
  assert.strictEqual(r.ops.length, 1);
  assert.deepStrictEqual(result(r.ops, ex.parsed), { message: "deal_won", body: "Kata baru" });
  const site = { name: "site_note", app: "", path: "messages/site_note.rk", subject: "Hai", body: "Isi" };
  const sx = file("messages/site_note.rk", "message", { name: "site_note", model: "customer", channel: "push", subject: "Hai", body: { id: "Isi", en: "Body" } });
  const t = RA.opsMessageText(site, "Halo", "Isi baru", sx);
  assert.strictEqual(t.ops[0].path, "messages/site_note.rk");
  assert.deepStrictEqual(result(t.ops, sx.parsed), { name: "site_note", model: "customer", channel: "push", subject: "Halo", body: { id: "Isi baru", en: "Body" } });
  assert.throws(() => RA.opsMessageText(site, "Halo", "x", null), /tidak ditemukan/);
});

/* ---------------------------------------------------------------- contract 0126: overrides */

test("fieldLocked mirrors the kernel's LockReason", () => {
  const fields = [{ name: "price", type: "money", currency_field: "cur" }, { name: "cur", type: "data" }, { name: "rate", type: "float" },
    { name: "fee", type: "money", currency_field: "cur", rate_field: "fx" }, { name: "fx", type: "float" }];
  const L = (f) => RA.fieldLocked(f, fields);
  assert.strictEqual(L({ name: "a", type: "data" }), false);
  assert.strictEqual(L({ name: "a", type: "data", locked: true }), true);
  assert.strictEqual(L({ name: "a", type: "currency" }), true);
  assert.strictEqual(L({ name: "a", type: "currency", money: false }), false);
  assert.strictEqual(L({ name: "a", type: "int", money: true }), true);
  assert.strictEqual(L({ name: "a", type: "float", stock: true }), true);
  assert.strictEqual(L({ name: "cur", type: "data" }), true);
  assert.strictEqual(L({ name: "rate", type: "float" }), true);
  assert.strictEqual(L({ name: "fx", type: "float" }), true);
});

test("overrideOptions keeps a locked field from loosening, unless the overlay set the value itself", () => {
  const amount = { name: "amount", type: "currency", required: true, read_only: false };
  let o = RA.overrideOptions(amount, [amount]);
  assert.strictEqual(o.locked, true);
  assert.strictEqual(o.flags.required, false, "the app's required may not be turned off");
  assert.strictEqual(o.flags.read_only, true, "read_only may be turned on");
  assert.strictEqual(o.text["default"], false);
  o = RA.overrideOptions(amount, [amount], { required: true });
  assert.strictEqual(o.flags.required, true, "the overlay's own required can go again");
  o = RA.overrideOptions({ name: "h", type: "heading" }, []);
  assert.deepStrictEqual(o.flags, { required: false, hidden: true, read_only: false, in_list: false });
  assert.strictEqual(o.text["default"], false);
  assert.strictEqual(RA.overrideOptions({ name: "p", type: "password" }, []).flags.in_list, false);
  assert.strictEqual(RA.overrideOptions({ name: "t", type: "int", compute: "1" }, []).text["default"], false);
  assert.strictEqual(RA.overrideOptions({ name: "n", type: "data" }, []).text["default"], true);
});

test("opsFieldOverrides writes only what changes, in a new overlay", () => {
  const cur = { name: "phone", type: "data", label: { id: "Telepon" }, required: false, in_list: true };
  const r = RA.opsFieldOverrides("customer", "phone", { label: "Nomor HP", help: "Diawali 08", required: true, hidden: false, read_only: false, in_list: true, default: "" }, null, { current: cur, modelLabel: "Pelanggan" });
  assert.strictEqual(r.title, "Atur kolom Nomor HP di Pelanggan");
  assert.strictEqual(r.ops[0].op, "create");
  assert.strictEqual(r.ops[0].content, HDR("overlay") + "model: 'customer'\n");
  assert.deepStrictEqual(result(r.ops, { model: "customer" }).overrides,
    { phone: { label: { id: "Nomor HP" }, required: true, help: { id: "Diawali 08" } } });
});

test("opsFieldOverrides: turning back the overlay's own value removes it; labels keeps the word where it has it", () => {
  const existing = file("custom/customer.rk", "overlay", { model: "customer", labels: { phone: { id: "HP", en: "Phone" } },
    overrides: { phone: { required: true, default: "'08'" }, email: { hidden: true } } });
  const cur = { name: "phone", type: "data", label: { id: "HP", en: "Phone" }, required: true, default: "'08'" };
  const r = RA.opsFieldOverrides("customer", "phone", { label: "Nomor HP", required: false, default: "", hidden: false, read_only: false, in_list: false }, existing, { current: cur });
  assert.strictEqual(r.ops.length, 1);
  const out = result(r.ops, existing.parsed);
  assert.deepStrictEqual(out.labels, { phone: { id: "Nomor HP", en: "Phone" } });
  assert.deepStrictEqual(out.overrides, { email: { hidden: true } }, "an emptied field leaves overrides");
  const again = RA.opsFieldOverrides("customer", "email", { hidden: false }, file("custom/customer.rk", "overlay", { model: "customer", overrides: { email: { hidden: true } } }), { current: { name: "email", hidden: true } });
  assert.ok(!("overrides" in result(again.ops, { model: "customer", overrides: { email: { hidden: true } } })), "an empty overrides goes too");
  assert.throws(() => RA.opsFieldOverrides("customer", "phone", { label: "HP", required: true }, existing, { current: cur }), /Belum ada yang diubah/);
});

test("riskReasonText says the overrides' reasons in Bahasa Indonesia", () => {
  assert.strictEqual(RA.riskReasonText("changes how field phone of customer is shown (in_list, label)"), "Mengubah tampilan kolom phone di customer (tampil di daftar, nama)");
  assert.strictEqual(RA.riskReasonText("overrides locked field grand_total of sales_invoice (required) [a money field]"),
    "Mengubah kolom terkunci grand_total di sales_invoice (wajib diisi); kolom ini hanya boleh dibuat lebih ketat");
  assert.strictEqual(RA.riskReasonText("overrides field tax_id of customer, which some roles may not change or see (hidden)"),
    "Mengubah kolom tax_id di customer yang dibatasi untuk sebagian peran (disembunyikan)");
  assert.strictEqual(RA.riskReasonText("overrides field notes of a submittable model sales_invoice (default)"), "Mengubah kolom notes di model yang bisa diajukan sales_invoice (nilai awal)");
  assert.strictEqual(RA.riskReasonText("overrides field phone of customer (required, read_only)"), "Mengubah kolom phone di customer (wajib diisi, hanya dibaca)");
  assert.strictEqual(RA.riskReasonText("field phone of custom/customer.rk copies customer.secret (hidden from some roles) through its default override"),
    "Nilai awal kolom phone di custom/customer.rk menyalin customer.secret, yang disembunyikan dari sebagian peran");
});
