"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const w = {};
vm.runInNewContext(fs.readFileSync(path.join(__dirname, "..", "comments.js"), "utf8"), { window: w }, { filename: "comments.js" });
const C = w.RangkaApp.comments;
const plain = (x) => JSON.parse(JSON.stringify(x));

/** Every node of a tree, depth first. */
function walk(list, out = []) {
  for (const n of list) {
    out.push(n);
    if (n.c) walk(n.c, out);
    if (n.items) n.items.forEach((it) => walk(it, out));
  }
  return out;
}
const allNodes = (body) => walk(C.commentBlocks(body));

test("commentHref opens http, https and mailto only", () => {
  assert.strictEqual(C.commentHref("https://contoh.id/x?a=1"), "https://contoh.id/x?a=1");
  assert.strictEqual(C.commentHref(" http://contoh.id "), "http://contoh.id");
  assert.strictEqual(C.commentHref("mailto:halo@contoh.id"), "mailto:halo@contoh.id");
  for (const bad of ["javascript:alert(1)", "JaVaScRiPt:alert(1)", "data:text/html,<script>alert(1)</script>", "/app/#/x", "#/r/deal",
    "//evil.example", "vbscript:x", "https://a b", "https://x\"onmouseover=\"alert(1)", "", null]) {
    assert.strictEqual(C.commentHref(bad), "", String(bad));
  }
});

test("inline markup: bold, italic, code, links, mentions, line breaks", () => {
  assert.deepStrictEqual(plain(C.commentInline("**tebal** dan *miring* dan _juga_ `kode`")), [
    { t: "b", c: [{ t: "text", v: "tebal" }] }, { t: "text", v: " dan " }, { t: "i", c: [{ t: "text", v: "miring" }] },
    { t: "text", v: " dan " }, { t: "i", c: [{ t: "text", v: "juga" }] }, { t: "text", v: " " }, { t: "code", v: "kode" }]);
  assert.deepStrictEqual(plain(C.commentInline("@[Rina Sari](user:12) cek\n[stok](https://contoh.id/s)")), [
    { t: "mention", id: 12, name: "Rina Sari" }, { t: "text", v: " cek" }, { t: "br" },
    { t: "a", href: "https://contoh.id/s", c: [{ t: "text", v: "stok" }] }]);
  assert.deepStrictEqual(plain(C.commentInline("2 * 3 * 4 dan snake_case_name")), [{ t: "text", v: "2 * 3 * 4 dan snake_case_name" }]);
  assert.deepStrictEqual(plain(C.commentInline("\\*bukan miring\\*")), [{ t: "text", v: "*bukan miring*" }]);
});

test("lists and paragraphs", () => {
  const b = plain(C.commentBlocks("Tolong:\n- cek stok\n- telpon pemasok\n\n3. satu\n4. dua\n\nselesai"));
  assert.deepStrictEqual(b.map((x) => x.t), ["p", "ul", "ol", "p"]);
  assert.strictEqual(b[1].items.length, 2);
  assert.strictEqual(b[2].start, 3);
});

test("XSS payloads stay text: no node carries HTML and no unsafe link survives", () => {
  const payloads = [
    "<script>alert(1)</script>",
    "<img src=x onerror=alert(1)>",
    "[klik](javascript:alert(1))",
    "[klik](JAVASCRIPT:alert(document.cookie))",
    "[x](data:text/html;base64,PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0Pg==)",
    "**<b onmouseover=alert(1)>tebal</b>**",
    "`<script>alert(1)</script>`",
    "@[<img src=x onerror=alert(1)>](user:1)",
    "[<svg/onload=alert(1)>](https://contoh.id)",
    "<a href=\"javascript:alert(1)\">x</a>",
    "[a](https://contoh.id\"onclick=\"alert(1))",
  ];
  for (const p of payloads) {
    for (const n of allNodes(p)) {
      assert.ok(["text", "br", "b", "i", "code", "a", "mention", "p", "ul", "ol"].includes(n.t), p + ": node " + n.t);
      if (n.t === "a") assert.ok(/^(https?:\/\/|mailto:)/i.test(n.href) && !/["\s<>]/.test(n.href), p + ": href " + n.href);
    }
  }
  // the payload text is kept, as text, so the reader sees what was written
  const n = allNodes("<script>alert(1)</script>");
  assert.deepStrictEqual(plain(n.filter((x) => x.t === "text").map((x) => x.v)), ["<script>alert(1)</script>"]);
  assert.ok(!allNodes("[klik](javascript:alert(1))").some((x) => x.t === "a"));
});

test("encodeMentions turns picked @Names into tokens, longest name first; decodeMentions reverses it", () => {
  const picked = [{ id: 3, name: "Rina" }, { id: 7, name: "Rina Sari" }];
  assert.strictEqual(C.encodeMentions("@Rina Sari dan @Rina, cek ya", picked), "@[Rina Sari](user:7) dan @[Rina](user:3), cek ya");
  assert.strictEqual(C.encodeMentions("email rina@Rina.id", picked), "email rina@Rina.id", "not inside a word");
  assert.strictEqual(C.encodeMentions("@Budi", picked), "@Budi", "a name nobody picked stays text");
  assert.strictEqual(C.encodeMentions("@Rina.", [{ id: 3, name: "Rina" }]), "@[Rina](user:3).");
  assert.deepStrictEqual(plain(C.decodeMentions("@[Rina Sari](user:7) dan @[Rina](user:3) @[Rina](user:3)")),
    { text: "@Rina Sari dan @Rina @Rina", picked: [{ id: 7, name: "Rina Sari" }, { id: 3, name: "Rina" }] });
  const round = C.decodeMentions("hai @[A. B](user:9)!");
  assert.strictEqual(C.encodeMentions(round.text, round.picked), "hai @[A. B](user:9)!");
});

test("mentionQuery finds the @word before the caret; insertMention replaces it", () => {
  assert.deepStrictEqual(plain(C.mentionQuery("halo @ri", 8)), { start: 5, q: "ri" });
  assert.deepStrictEqual(plain(C.mentionQuery("@", 1)), { start: 0, q: "" });
  assert.strictEqual(C.mentionQuery("rina@contoh", 11), null, "an e-mail is not a mention");
  assert.strictEqual(C.mentionQuery("halo @ri sudah", 14), null);
  const r = C.insertMention("halo @ri sudah", 8, { start: 5, q: "ri" }, "Rina Sari");
  assert.deepStrictEqual(plain(r), { text: "halo @Rina Sari  sudah", caret: 16 });
});

test("commentTime reads like the rest of the app", () => {
  const now = new Date(2026, 10, 30, 14, 30, 0);
  assert.strictEqual(C.commentTime(new Date(2026, 10, 30, 14, 29, 40).toISOString(), now), "baru saja");
  assert.strictEqual(C.commentTime(new Date(2026, 10, 30, 14, 25, 0).toISOString(), now), "5 mnt lalu");
  assert.strictEqual(C.commentTime(new Date(2026, 10, 30, 9, 5, 0).toISOString(), now), "09.05");
  assert.strictEqual(C.commentTime(new Date(2026, 9, 27, 9, 5, 0).toISOString(), now), "27 Okt");
  assert.strictEqual(C.commentTime(new Date(2025, 9, 27, 9, 5, 0).toISOString(), now), "27 Okt 2025");
  assert.strictEqual(C.commentTime("bukan tanggal", now), "");
});

test("commentError keeps the kernel's words", () => {
  assert.strictEqual(C.commentError({ status: 422, code: "mention_no_access", message: "Budi tidak bisa membuka DEAL-1, jadi tidak bisa disebut." }),
    "Budi tidak bisa membuka DEAL-1, jadi tidak bisa disebut.");
  assert.match(C.commentError({ status: 0 }), /^Server tidak terjangkau/);
  assert.match(C.commentError({ status: 403, code: "permission_denied", message: "x" }), /akses/);
});

test("hidden format characters are removed before drawing: bidi overrides and zero-width characters", () => {
  const n = allNodes("cek ‮gnp.exe‬ [ba​nk](https://contoh.id) a‍b");
  const texts = n.filter((x) => x.t === "text").map((x) => x.v).join("|");
  assert.strictEqual(texts, "cek gnp.exe |bank| a‍b");
  assert.strictEqual(C.stripHidden("Ri⁦na⁩﻿"), "Rina");
});

test("the hidden set matches the kernel: soft hyphen and tag characters go, ZWJ and ZWNJ stay", () => {
  assert.strictEqual(C.stripHidden("a­b\u{E0041}c⁠"), "abc");
  const persian = "می‌خواهم";
  assert.strictEqual(C.stripHidden(persian), persian);
  assert.strictEqual(C.stripHidden("\u{1F468}‍\u{1F373}"), "\u{1F468}‍\u{1F373}");
});
