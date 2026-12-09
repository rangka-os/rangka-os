const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const SRC = fs.readFileSync(path.join(__dirname, "..", "fieldtypes.js"), "utf8");
function load() {
  const w = {};
  vm.runInNewContext(SRC, { window: w }, { filename: "fieldtypes.js" });
  return w.RangkaApp;
}
const plain = (x) => JSON.parse(JSON.stringify(x));

// the vendored ZXing, as an independent Code 128 reader
function zxing() {
  const g = { self: {}, console, TextEncoder, TextDecoder, btoa, atob };
  g.window = g;
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "vendor", "zxing.min.js"), "utf8"), g);
  return g.ZXing;
}

/* ---------------------------------------------------------------- Code 128 */
test("code128: every symbol is 11 modules (STOP 13), three bars and three spaces", () => {
  const A = load();
  const c = A.code128("A");
  assert.deepStrictEqual(plain(c.values), [104, 33, 34, 106], "start B, 'A' = 33, check (104 + 33) mod 103 = 34, STOP");
  // the full table through a string that uses all 95 values of the B set, in chunks of at most 80
  const all = Array.from({ length: 95 }, (_, i) => String.fromCharCode(32 + i)).join("");
  for (const part of [all.slice(0, 80), all.slice(80)]) {
    const e = A.code128(part);
    assert.ok(e, part);
    const syms = e.values.length;
    assert.strictEqual(e.widths.length, (syms - 1) * 6 + 7);
    for (let i = 0; i < syms - 1; i++) {
      const w = e.widths.slice(i * 6, i * 6 + 6).split("").map(Number);
      assert.strictEqual(w.reduce((a, b) => a + b, 0), 11, "symbol " + e.values[i]);
    }
    assert.strictEqual(e.widths.slice(-7), "2331112", "STOP");
  }
});

test("code128: known patterns and checksums", () => {
  const A = load();
  // "Wikipedia": W=55 i=73 k=75 p=80 e=69 d=68 a=65, check (104 + Σ position × value) mod 103
  const w = A.code128("Wikipedia");
  assert.strictEqual(w.values[w.values.length - 2], (104 + [55, 73, 75, 73, 80, 69, 68, 73, 65].reduce((s, v, i) => s + (i + 1) * v, 0)) % 103);
  assert.strictEqual(w.widths.slice(0, 6), "211214", "start B");
  assert.strictEqual(w.widths.slice(6, 12), "311321", "'W' (value 55)");
  const r = A.code128("RK-001");
  // values R=50 K=43 -=13 0=16 0=16 1=17; check (104 + 50 + 86 + 39 + 64 + 80 + 102) mod 103 = 525 mod 103 = 10
  assert.deepStrictEqual(plain(r.values), [104, 50, 43, 13, 16, 16, 17, 10, 106]);
  assert.strictEqual(r.widths.slice(-13, -7), "221312", "check value 10");
});

test("code128: refuses what the B set cannot carry", () => {
  const A = load();
  assert.strictEqual(A.code128(""), null);
  assert.strictEqual(A.code128(null), null);
  assert.strictEqual(A.code128("é"), null);
  assert.strictEqual(A.code128("a\tb"), null);
  assert.strictEqual(A.code128("x".repeat(81)), null);
  assert.ok(A.code128("x".repeat(80)));
  assert.strictEqual(A.code128Bars(""), null);
});

test("code128Bars: what is drawn reads back with ZXing's Code 128 reader", () => {
  const A = load(), Z = zxing();
  for (const text of ["RK-001", "Kopi Senja 250g", "a~ {}|", "0123456789", "SKU/2026/12/09 #7"]) {
    const b = A.code128Bars(text);
    assert.strictEqual(b.bars[0][0], 10, "quiet zone");
    const row = new Z.BitArray(b.width);
    for (const [x, w] of b.bars) for (let i = 0; i < w; i++) row.set(x + i);
    const res = new Z.Code128Reader().decodeRow(0, row, new Map());
    assert.strictEqual(res.getText(), text);
  }
});

/* ---------------------------------------------------------------- richtext allow list */
const el = (name, attrs, kids) => ({ nodeType: 1, nodeName: name.toUpperCase(), attributes: Object.entries(attrs || {}).map(([n, v]) => ({ name: n, value: v })), childNodes: kids || [] });
const tx = (v) => ({ nodeType: 3, nodeValue: v });

test("rtElement: the allow list, the dropped-with-content list, everything else unwrapped", () => {
  const A = load();
  for (const t of "p br strong b em i u s ul ol li a h2 h3 h4 blockquote code pre".split(" ")) assert.strictEqual(A.rtElement(t), "keep", t);
  for (const t of "script style iframe object embed template noscript textarea title svg math select option form".split(" ")) assert.strictEqual(A.rtElement(t), "drop", t);
  for (const t of ["div", "span", "img", "font", "table", "h1", "video", "SCRIPT".toLowerCase()]) assert.notStrictEqual(A.rtElement(t), "keep", t);
  assert.strictEqual(A.rtElement("DIV"), "unwrap");
  assert.strictEqual(A.rtElement("Script"), "drop");
});

test("rtHref: absolute http, https and mailto only", () => {
  const A = load();
  assert.strictEqual(A.rtHref(" https://tokoku.id/a?b=1 "), "https://tokoku.id/a?b=1");
  assert.strictEqual(A.rtHref("HTTP://x.id"), "HTTP://x.id");
  assert.strictEqual(A.rtHref("mailto:halo@kopisenja.test"), "mailto:halo@kopisenja.test");
  for (const bad of ["javascript:alert(1)", "JaVaScRiPt:alert(1)", "java\tscript:alert(1)", "data:text/html,x", "//evil.test", "/relative", "ftp://x.id",
    "https://", "https:///x", "vbscript:x", "http://a b", "", null]) assert.strictEqual(A.rtHref(bad), "", String(bad));
});

test("serializeRich: keeps the allow list, drops scripts with content, strips every attribute but a safe href", () => {
  const A = load();
  const tree = [
    el("p", { onclick: "x()", style: "color:red", class: "c", id: "i" }, [tx("Halo "), el("b", {}, [tx("tebal")]), tx(" & <aman>")]),
    el("script", {}, [tx("alert(1)")]),
    el("style", {}, [tx("p{}")]),
    el("img", { src: "x", onerror: "alert(1)" }),
    el("div", { onmouseover: "x" }, [tx("isi div "), el("span", {}, [tx("tetap")])]),
    el("a", { href: "javascript:alert(1)" }, [tx("jahat")]),
    el("a", { href: "https://tokoku.id/?a=1&b=\"2\"", target: "_self", onclick: "x" }, [tx("baik")]),
    el("svg", {}, [el("a", { href: "https://x.id" }, [tx("di svg")])]),
    { nodeType: 8, nodeValue: " komentar " },
    el("ul", {}, [el("li", {}, [tx("satu")]), el("li", {}, [el("br")])])
  ];
  assert.strictEqual(A.serializeRich(tree),
    "<p>Halo <b>tebal</b> &amp; &lt;aman&gt;</p>isi div tetap<a>jahat</a><a href=\"https://tokoku.id/?a=1&amp;b=&quot;2&quot;\">baik</a><ul><li>satu</li><li><br></li></ul>");
  assert.strictEqual(A.serializeRich([el("a", { href: "https://x.id" }, [tx("x")])], { display: true }),
    '<a href="https://x.id" target="_blank" rel="noopener noreferrer">x</a>', "display: a new tab without an opener");
});

test("serializeRich: a value whose text is only whitespace is empty", () => {
  const A = load();
  assert.strictEqual(A.serializeRich([el("p", {}, [tx("  \n ")]), el("p", {}, [el("br")])]), "");
  assert.strictEqual(A.serializeRich([el("p", {}, [tx(" ")])]), "");
  assert.strictEqual(A.serializeRich([el("script", {}, [tx("x")])]), "");
  assert.strictEqual(A.serializeRich([]), "");
  assert.strictEqual(A.serializeRich({ length: 1, 0: { nodeType: 11, childNodes: [el("em", {}, [tx("a")])] } }), "<em>a</em>", "a fragment is walked");
});

test("htmlText and markdownPlain: one line of plain text", () => {
  const A = load();
  assert.strictEqual(A.htmlText("<p>Halo <b>dunia</b></p><ul><li>satu</li><li>dua &amp; tiga</li></ul>"), "Halo dunia satu dua & tiga");
  assert.strictEqual(A.htmlText("<p>a&nbsp;b &#39;c&#39; &#x41;</p><script>x()</script>"), "a b 'c' A");
  assert.strictEqual(A.htmlText(null), "");
  assert.strictEqual(A.markdownPlain("# Judul\n\n- **satu** dan _dua_\n1. [tautan](https://x.id)\n> kutip `kode`\n```\nblok\n```"), "Judul satu dan dua tautan kutip kode blok");
  assert.strictEqual(A.markdownPlain(""), "");
});

test("withScheme: https:// when a web address has no scheme; timeText shows HH:MM", () => {
  const A = load();
  assert.strictEqual(A.withScheme("tokoku.id"), "https://tokoku.id");
  assert.strictEqual(A.withScheme(" tokoku.id:8080/x "), "https://tokoku.id:8080/x");
  assert.strictEqual(A.withScheme("//tokoku.id"), "https://tokoku.id");
  assert.strictEqual(A.withScheme("http://tokoku.id"), "http://tokoku.id");
  assert.strictEqual(A.withScheme("javascript:alert(1)"), "javascript:alert(1)", "a scheme is the kernel's to refuse");
  assert.strictEqual(A.withScheme(""), "");
  assert.strictEqual(A.timeText("08:30:15"), "08:30");
  assert.strictEqual(A.timeText("08:30"), "08:30");
  assert.strictEqual(A.timeText("8.30"), "8.30");
  assert.strictEqual(A.timeText(null), "");
});
