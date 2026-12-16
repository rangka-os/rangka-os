"use strict";
const test = require("node:test");
const assert = require("node:assert");
global.window = global;
require("../ubah.js");
require("../webpages.js");
const RA = global.RangkaApp;
const plain = (x) => JSON.parse(JSON.stringify(x));

const FILE = {
  type: "page", label: { id: "Beranda" }, home: true, nav: 1,
  seo: { title: { id: "Kopi Senja" }, image: "wm_0123456789abcdef0123456789abcdef" },
  blocks: [
    { type: "hero", title: { id: "Kopi Senja" }, button: { label: { id: "Pesan" }, href: "https://wa.me/62812" } },
    { type: "text", markdown: { id: "# Tentang\nKami" } },
    { type: "map", lat: -6.9147, lng: 107.6098 },
    { type: "contact", whatsapp: "0812", hours: { mon: ["07:00-21:00"], fri: ["07:00-12:00", "13:00-22:00"] } },
  ],
  share: ["kantor"],
};

test("a file round-trips through the editor's state unchanged", () => {
  const spec = RA.webSpecFromFile("beranda", FILE);
  assert.strictEqual(spec.label, "Beranda");
  assert.strictEqual(spec.blocks[0].button.label, "Pesan");
  assert.strictEqual(spec.blocks[2].lat, "-6.9147");
  const keys = plain(RA.webPageKeys(spec));
  for (const k of ["label", "home", "nav", "seo", "blocks"]) assert.deepStrictEqual(keys[k], FILE[k], k);
  assert.strictEqual(keys.blog, undefined);
  assert.strictEqual(RA.opsWebPage(spec, { parsed: FILE }).ops.length, 0); // nothing changed, nothing proposed
});

test("a new page is a create with its type, then a patch; an edit patches only what changed and keeps share", () => {
  const spec = RA.webPageDraft("Kopi Senja");
  spec.label = "Promo akhir tahun";
  spec.name = RA.webName(spec.label, ["promo_akhir_tahun"]);
  assert.strictEqual(spec.name, "promo_akhir_tahun_2");
  const cs = RA.opsWebPage(spec, null);
  assert.strictEqual(cs.ops[0].op, "create");
  assert.match(cs.ops[0].content, /type: page\n$/);
  assert.deepStrictEqual(cs.ops[1].patch.map((o) => o.path), ["/label", "/nav", "/blocks"]);
  assert.match(cs.title, /^Buat halaman web Promo akhir tahun$/);

  const edit = RA.webSpecFromFile("beranda", FILE);
  edit.home = false;
  edit.blocks[1].markdown = "# Tentang kami";
  edit.blogOn = true;
  edit.categories = [{ value: "", label: "Promo bulanan" }];
  const ops = RA.opsWebPage(edit, { parsed: FILE }).ops;
  assert.strictEqual(ops.length, 1);
  assert.deepStrictEqual(plain(ops[0].patch.map((o) => [o.op, o.path])), [["remove", "/home"], ["replace", "/blocks"], ["add", "/blog"]]);
  assert.deepStrictEqual(plain(ops[0].patch[2].value), { categories: [{ value: "promo-bulanan", label: { id: "Promo bulanan" } }] });
});

test("blocks drop empty keys and keep numbers as numbers", () => {
  const spec = RA.webPageDraft("");
  spec.label = "x";
  spec.blocks = [RA.webBlockNew("menu"), RA.webBlockNew("gallery"), RA.webBlockNew("posts")];
  spec.blocks[0].catalogue = "katalog";
  spec.blocks[0].limit = "12";
  spec.blocks[1].images = [{ src: "https://img.example/a.jpg", alt: "" }, { src: "", alt: "kosong" }];
  spec.blocks[2].blog = "kabar";
  const b = plain(RA.webPageKeys(spec).blocks);
  assert.deepStrictEqual(b[0], { type: "menu", catalogue: "katalog", limit: 12 });
  assert.deepStrictEqual(b[1], { type: "gallery", images: [{ src: "https://img.example/a.jpg" }] });
  assert.deepStrictEqual(b[2], { type: "posts", title: { id: "Kabar terbaru" }, blog: "kabar" });
});

test("problems are found before saving, in order", () => {
  const spec = RA.webPageDraft("");
  assert.match(RA.webPageProblem(spec), /nama halaman/);
  spec.label = "Beranda";
  assert.match(RA.webPageProblem(spec), /Blok 1: isi judul sampul/);
  spec.blocks[0].title = "Kopi";
  spec.blocks[0].button = { label: "Klik", href: "javascript:alert(1)", page: "" };
  assert.match(RA.webPageProblem(spec), /tujuan tombol/);
  spec.blocks[0].button.href = "https://wa.me/62812";
  assert.strictEqual(RA.webPageProblem(spec), "");
  spec.blocks.push(RA.webBlockNew("map"));
  assert.match(RA.webPageProblem(spec), /Blok 2: isi garis lintang/);
  spec.blocks[1].lat = "-6.9"; spec.blocks[1].lng = "107.6";
  const c = RA.webBlockNew("contact");
  c.title = "Hubungi";
  spec.blocks.push(c);
  assert.match(RA.webPageProblem(spec), /Blok 3: isi paling sedikit satu cara/);
  c.hours = { mon: ["21:00-07:00"] };
  assert.match(RA.webPageProblem(spec), /jam buka/);
  c.hours = { mon: ["07:00-24:00"] };
  assert.strictEqual(RA.webPageProblem(spec), "");
  spec.blogOn = true;
  spec.categories = [{ value: "promo", label: "Promo" }, { value: "promo", label: "Lagi" }];
  assert.match(RA.webPageProblem(spec), /dua kali/);
});

test("hours text, shrink size and post problems", () => {
  assert.deepStrictEqual(RA.hoursFromText(" 07.00 – 12.00 , 13:00-22:00"), ["07:00-12:00", "13:00-22:00"]);
  assert.deepStrictEqual(RA.hoursFromText(""), []);
  assert.strictEqual(RA.hoursText(["07:00-12:00", "13:00-22:00"]), "07:00-12:00, 13:00-22:00");
  assert.deepStrictEqual(plain(RA.shrinkSize(4000, 3000)), { width: 1600, height: 1200 });
  assert.deepStrictEqual(plain(RA.shrinkSize(800, 600)), { width: 800, height: 600 });
  assert.deepStrictEqual(plain(RA.shrinkSize(1000, 5000, 1600)), { width: 320, height: 1600 });
  assert.match(RA.webPostProblem({ title: " " }), /judul/);
  assert.strictEqual(RA.webPostProblem({ title: "Halo", summary: "", body: "" }), "");
  assert.match(RA.webPostProblem({ title: "x".repeat(121) }), /120/);
});
