const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

// gallery.js with list.js and views.js, as index.html loads them (contract 0146)
function load() {
  const w = {};
  for (const f of ["tree.js", "calendar.js", "gantt.js", "gallery.js", "filterpanel.js", "shortcuts.js", "list.js", "views.js"]) {
    vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", f), "utf8"), { window: w, Date }, { filename: f });
  }
  return w.RangkaApp;
}
const plain = (x) => JSON.parse(JSON.stringify(x));

const PRODUK = {
  label: { id: "Produk" }, title_field: "nama",
  fields: [
    { name: "nama", type: "data", in_list: true },
    { name: "foto", type: "image" },
    { name: "gambar", type: "url" },
    { name: "harga", type: "currency", in_list: true },
    { name: "judul", type: "heading" },
    { name: "kategori", type: "select", options: [{ value: "minuman" }] }
  ],
  views: { default: "gallery", gallery: { image: "foto", title: "nama", sub: "harga" } }
};

test("gallerySpec: views.gallery as the viewer's meta has it, no implicit gallery", () => {
  const A = load();
  assert.deepStrictEqual(plain(A.gallerySpec(PRODUK)), { image: "foto", imageType: "image", title: "nama", sub: "harga" });
  assert.deepStrictEqual(plain(A.gallerySpec({ fields: PRODUK.fields, views: { gallery: { image: "gambar" } } })), { image: "gambar", imageType: "url", title: "", sub: "" });
  // the image field hidden from the viewer (not in their meta): no gallery; a hidden title or sub is dropped
  assert.strictEqual(A.gallerySpec({ fields: [{ name: "nama", type: "data" }], views: { gallery: { image: "foto" } } }), null);
  assert.deepStrictEqual(plain(A.gallerySpec({ fields: [{ name: "foto", type: "image" }, { name: "judul", type: "heading" }], views: { gallery: { image: "foto", title: "nama", sub: "judul" } } })),
    { image: "foto", imageType: "image", title: "", sub: "" });
  assert.strictEqual(A.gallerySpec({ fields: [{ name: "nama", type: "data" }], views: { gallery: { image: "nama" } } }), null, "a data field is no photo");
  assert.strictEqual(A.gallerySpec({ fields: PRODUK.fields }), null, "an image field alone makes no gallery");
  assert.strictEqual(A.gallerySpec(Object.assign({}, PRODUK, { single: true })), null);
  assert.strictEqual(A.gallerySpec(null), null);
});

test("galleryImageSrc: attachments by id, addresses only http(s)", () => {
  const A = load();
  const att = (id) => "/base/api/v1/attachments/" + encodeURIComponent(id);
  assert.strictEqual(A.galleryImageSrc("image", "att_1", att), "/base/api/v1/attachments/att_1");
  assert.strictEqual(A.galleryImageSrc("image", "a b", null), "/api/v1/attachments/a%20b");
  assert.strictEqual(A.galleryImageSrc("image", "", att), "");
  assert.strictEqual(A.galleryImageSrc("url", "https://cdn.example.com/kopi.jpg", att), "https://cdn.example.com/kopi.jpg");
  assert.strictEqual(A.galleryImageSrc("url", "http://127.0.0.1:8080/app/icons/icon-192.png?n=3", att), "http://127.0.0.1:8080/app/icons/icon-192.png?n=3");
  for (const bad of ["/app/icons/icon-192.png", "javascript:alert(1)", "data:image/png;base64,AAAA", "//evil.example/x.png", "ftp://x/y.png", "kopi.jpg", "https://a b"]) {
    assert.strictEqual(A.galleryImageSrc("url", bad, att), "", bad);
  }
  assert.strictEqual(A.galleryImageSrc("data", "x", att), "");
});

test("initials, tints and pages", () => {
  const A = load();
  assert.strictEqual(A.galleryInitials("kopi susu gula aren"), "KS");
  assert.strictEqual(A.galleryInitials("Teh"), "T");
  assert.strictEqual(A.galleryInitials(""), "?");
  assert.strictEqual(A.galleryTint("Kopi"), A.galleryTint("Kopi"));
  assert.match(A.galleryTint("Kopi"), /^t[0-5]$/);
  assert.strictEqual(A.GALLERY_PAGE, 48);
  const p1 = [{ name: "a" }, { name: "b" }];
  assert.deepStrictEqual(A.mergePage(p1, [{ name: "b" }, { name: "c" }]).map((r) => r.name), ["a", "b", "c"], "a record that moved pages shows once");
  assert.deepStrictEqual(A.mergePage(p1, null).map((r) => r.name), ["a", "b"]);
});

test("the view switcher offers Galeri with views.gallery; views.default opens it; saved as a gallery view", () => {
  const A = load();
  const META = { models: { produk: PRODUK, plain: { fields: [{ name: "nama", type: "data" }, { name: "foto", type: "image" }] } } };
  assert.ok(A.availableViews(META, "produk").includes("gallery"));
  assert.ok(!A.availableViews(META, "plain").includes("gallery"), "no implicit gallery");
  assert.strictEqual(A.loadListPrefs(null, "kopi", "produk", META).view, "gallery");
  assert.strictEqual(A.loadListPrefs(null, "kopi", "plain", META).view, "list");
  const body = A.viewBody({ view: "gallery", sort: "-harga", columns: ["name"] }, {}, [], null);
  assert.strictEqual(body.view_type, "gallery");
  assert.strictEqual(body.sort, "-harga");
  assert.strictEqual(A.viewState({ view_type: "gallery", filter_rows: [], columns: [] }, [], {}).prefs.view, "gallery");
});
