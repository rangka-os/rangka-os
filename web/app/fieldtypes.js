/* Rangka end-user app: the field types of contract 0111 that need more than an input (fields.js uses these).
 *
 * RangkaApp.RichTextView({html}): a richtext value, sanitised again in the browser with the kernel's allow list (§3)
 *   before it is shown: parsed in an inert <template>, walked, and serialised from the allowed parts only.
 * RangkaApp.RichTextInput({id, label, value, required, error, hint, onChange(html)}): a contenteditable region
 *   (role=textbox, aria-multiline) under a role=toolbar with Tebal, Miring, Daftar, Daftar bernomor and Tautan; arrow
 *   keys, Home and End move in the toolbar, Ctrl/Cmd+B and +I format. Every edit is sanitised before it is sent.
 * RangkaApp.MarkdownInput({…}): a text area with a Tulis / Pratinjau switch; the preview is the design system's
 *   RichText (React elements, never HTML).
 * RangkaApp.BarcodeView({value, symbology}): the code drawn as SVG, Code 128 (B set, encoded here) or QR (the vendored
 *   ZXing encoder, loaded on first need through scan.js), with the text under it.
 * RangkaApp.BarcodeInput({…}): a text input with Pindai (scan.js's camera scanner) and the drawn code under it.
 *
 * Pure helpers (unit-tested in test/fieldtypes.test.js): code128, code128Bars, rtElement, rtHref, serializeRich,
 * htmlText, markdownPlain, withScheme, timeText.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};

  /* ================================================================ Code 128 (B set) */

  // bar/space widths of the 107 symbols (values 0-105, then STOP), each 11 modules wide (STOP 13)
  var C128 = [
    "212222", "222122", "222221", "121223", "121322", "131222", "122213", "122312", "132212", "221213",
    "221312", "231212", "112232", "122132", "122231", "113222", "123122", "123221", "223211", "221132",
    "221231", "213212", "223112", "312131", "311222", "321122", "321221", "312212", "322112", "322211",
    "212123", "212321", "232121", "111323", "131123", "131321", "112313", "132113", "132311", "211313",
    "231113", "231311", "112133", "112331", "132131", "113123", "113321", "133121", "313121", "211331",
    "231131", "213113", "213311", "213131", "311123", "311321", "331121", "312113", "312311", "332111",
    "314111", "221411", "431111", "111224", "111422", "121124", "121421", "141122", "141221", "112214",
    "112412", "122114", "122411", "142112", "142211", "241211", "221114", "413111", "241112", "134111",
    "111242", "121142", "121241", "114212", "124112", "124211", "411212", "421112", "421211", "212141",
    "214121", "412121", "111143", "111341", "131141", "114113", "114311", "411113", "411311", "113141",
    "114131", "311141", "411131", "211412", "211214", "211232", "2331112"
  ];
  var START_B = 104, STOP = 106, C128_MAX = 80;

  /** Code 128 B for text of 1 to 80 printable ASCII characters (space to ~): {values, widths} with the start symbol,
   *  the data, the check symbol ((104 + Σ position × value) mod 103) and STOP; widths is the bar/space run lengths, bar
   *  first. null when the text cannot be encoded (empty, too long, or a character outside the B set). */
  function code128(text) {
    var s = String(text == null ? "" : text);
    if (!s.length || s.length > C128_MAX) return null;
    var values = [START_B], sum = START_B;
    for (var i = 0; i < s.length; i++) {
      var c = s.charCodeAt(i);
      if (c < 32 || c > 126) return null;
      values.push(c - 32);
      sum += (i + 1) * (c - 32);
    }
    values.push(sum % 103, STOP);
    return { values: values, widths: values.map(function (v) { return C128[v]; }).join("") };
  }

  /** The bars of code128(text) in modules, with a quiet zone of `quiet` modules (default 10) on each side:
   *  {width, bars: [[x, w]]}, or null. */
  function code128Bars(text, quiet) {
    var c = code128(text);
    if (!c) return null;
    var q = quiet == null ? 10 : quiet, x = q, bars = [];
    for (var i = 0; i < c.widths.length; i++) {
      var w = Number(c.widths[i]);
      if (i % 2 === 0) bars.push([x, w]);
      x += w;
    }
    return { width: x + q, bars: bars };
  }

  /* ================================================================ richtext allow list (contract 0111 §3) */
  var RT_KEEP = {}, RT_DROP = {};
  "p br strong b em i u s ul ol li a h2 h3 h4 blockquote code pre".split(" ").forEach(function (t) { RT_KEEP[t] = 1; });
  "script style iframe object embed template noscript textarea title svg math select option form".split(" ").forEach(function (t) { RT_DROP[t] = 1; });

  /** What the sanitiser does with an element: "keep" it, "drop" it with its content, or "unwrap" it (its text stays). */
  function rtElement(tag) {
    var t = String(tag || "").toLowerCase();
    return RT_KEEP[t] ? "keep" : RT_DROP[t] ? "drop" : "unwrap";
  }

  /** An href a kept link may carry: an absolute http:, https: or mailto: URL, trimmed; "" for anything else
   *  (javascript:, data:, relative, protocol-relative, a scheme hidden behind control characters). */
  function rtHref(url) {
    var u = String(url == null ? "" : url).trim();
    if (/[\u0000- \u007f]/.test(u)) return "";
    if (/^https?:\/\/[^/?#]/i.test(u)) return u;
    if (/^mailto:[^/]/i.test(u)) return u;
    return "";
  }

  function escText(s) { return String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;"); }
  function escAttr(s) { return escText(s).replace(/"/g, "&quot;"); }
  function attrOf(node, name) {
    var as = node.attributes || [];
    for (var i = 0; i < as.length; i++) if (String(as[i].name).toLowerCase() === name) return as[i].value;
    return null;
  }

  /** Serialise parsed nodes (DOM nodes, or anything with nodeType / nodeName / childNodes / attributes / nodeValue)
   *  keeping only the allow list: elements by rtElement, `href` on `a` by rtHref, every other attribute dropped, text
   *  escaped, comments and other nodes dropped. A result whose text is only whitespace is "". opts.display adds
   *  target=_blank rel="noopener noreferrer" to links (for showing, never for the stored value). */
  function serializeRich(nodes, opts) {
    var display = !!(opts && opts.display), text = "";
    function walk(list) {
      var out = "";
      for (var i = 0; i < (list ? list.length : 0); i++) {
        var n = list[i];
        if (n.nodeType === 3) { text += n.nodeValue || ""; out += escText(n.nodeValue || ""); continue; }
        if (n.nodeType === 11) { out += walk(n.childNodes); continue; }
        if (n.nodeType !== 1) continue; // comments, doctype, processing instructions, CDATA
        var tag = String(n.localName || n.nodeName || "").toLowerCase(), what = rtElement(tag);
        // a <template>'s children live in .content: dropped with it either way
        if (what === "drop") continue;
        var inner = walk(n.childNodes);
        if (what === "unwrap") { out += inner; continue; }
        if (tag === "br") { out += "<br>"; continue; }
        var attrs = "";
        if (tag === "a") {
          var href = rtHref(attrOf(n, "href"));
          if (href) attrs = ' href="' + escAttr(href) + '"' + (display ? ' target="_blank" rel="noopener noreferrer"' : "");
        }
        out += "<" + tag + attrs + ">" + inner + "</" + tag + ">";
      }
      return out;
    }
    var html = walk(nodes);
    return /\S/.test(text.replace(/ /g, " ")) ? html : "";
  }

  var ENT = { amp: "&", lt: "<", gt: ">", quot: '"', apos: "'", nbsp: " ", "#39": "'" };
  /** A richtext value as plain text on one line (list cells, summaries): tags out, entities decoded, spaces collapsed. */
  function htmlText(html) {
    return String(html == null ? "" : html)
      .replace(/<(script|style)[^>]*>[\s\S]*?<\/\1\s*>/gi, " ")
      .replace(/<[^>]*>/g, " ")
      .replace(/&(#x?[0-9a-f]+|[a-z]+|#39);/gi, function (m, e) {
        var k = e.toLowerCase();
        if (ENT[k] != null) return ENT[k];
        if (k[0] === "#") { var n = k[1] === "x" ? parseInt(k.slice(2), 16) : parseInt(k.slice(1), 10); return isFinite(n) && n > 0 && n < 0x110000 ? String.fromCodePoint(n) : ""; }
        return m;
      })
      .replace(/\s+/g, " ").trim();
  }

  /** A Markdown value as plain text on one line: markers of headings, quotes, lists, emphasis and code out, a link's
   *  text kept, spaces collapsed. */
  function markdownPlain(md) {
    return String(md == null ? "" : md).split(/\r?\n/).map(function (l) {
      if (/^\s*(```|~~~)/.test(l)) return "";
      return l.replace(/^\s{0,3}(#{1,6}\s+|>\s?|[-*+]\s+|\d+[.)]\s+)/, "");
    }).join(" ")
      .replace(/!?\[([^\]]*)\]\([^)]*\)/g, "$1")
      .replace(/(\*\*|__|\*|_|`|~~)/g, "")
      .replace(/\s+/g, " ").trim();
  }

  /** A typed web address as the kernel will store it: https:// added when there is no scheme ("tokoku.id",
   *  "tokoku.id:8080/x"); a value that names a scheme is left for the kernel to judge. */
  function withScheme(s) {
    var v = String(s == null ? "" : s).trim();
    if (!v) return "";
    if (/^[a-z][a-z0-9+.-]*:(?!\d)/i.test(v)) return v;
    return "https://" + v.replace(/^\/\//, "");
  }

  /** A stored time shown as HH:MM ("08:30:15" → "08:30"); anything else as written. */
  function timeText(v) {
    var m = /^(\d{2}):(\d{2})(:\d{2})?$/.exec(String(v == null ? "" : v));
    return m ? m[1] + ":" + m[2] : String(v == null ? "" : v);
  }

  RA.code128 = code128;
  RA.code128Bars = code128Bars;
  RA.rtElement = rtElement;
  RA.rtHref = rtHref;
  RA.serializeRich = serializeRich;
  RA.htmlText = htmlText;
  RA.markdownPlain = markdownPlain;
  RA.withScheme = withScheme;
  RA.timeText = timeText;

  /* ================================================================ browser only from here */
  var React = global.React, R = global.Rangka, doc = global.document;
  if (!doc) return;

  /** A richtext value sanitised in the browser: parsed in an inert <template> (no script runs, no image loads), then
   *  serialised from the allowed parts only. */
  function sanitizeHtml(html, opts) {
    var s = String(html == null ? "" : html);
    if (!s) return "";
    var t = doc.createElement("template");
    t.innerHTML = s;
    return serializeRich(t.content.childNodes, opts);
  }
  RA.sanitizeHtml = sanitizeHtml;

  if (!React || !R) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useRef = React.useRef;
  var seq = 0;
  function useId(prefix) {
    var r = useRef(null);
    if (r.current === null) r.current = prefix + (++seq);
    return r.current;
  }
  function cx() { return Array.prototype.filter.call(arguments, Boolean).join(" "); }

  function RichTextView(p) {
    return h("div", { className: cx("ap-rt", p.className), dangerouslySetInnerHTML: { __html: sanitizeHtml(p.html, { display: true }) } });
  }

  /* ---------------------------------------------------------------- richtext editor */
  var TOOLS = [
    { cmd: "bold", label: T("Tebal"), glyph: "B", key: "b" },
    { cmd: "italic", label: T("Miring"), glyph: "I", key: "i" },
    { cmd: "insertUnorderedList", label: T("Daftar"), icon: "list" },
    { cmd: "insertOrderedList", label: T("Daftar bernomor"), glyph: "1." },
    { cmd: "link", label: T("Tautan"), icon: "link" }
  ];

  function RichTextInput(p) {
    var ref = useRef(null), last = useRef(undefined), range = useRef(null);
    var labelId = useId("ap-rt-l-"), hintId = useId("ap-rt-h-");
    var fs = useState(0), focusIdx = fs[0], setFocusIdx = fs[1];
    var ls = useState(null), linkText = ls[0], setLinkText = ls[1]; // null: the link row is closed
    var btns = useRef([]);

    useEffect(function () {
      var el = ref.current;
      if (!el || p.value === last.current) return;
      var clean = sanitizeHtml(p.value || "");
      if (sanitizeHtml(el.innerHTML) !== clean) el.innerHTML = clean; // only ever the sanitised value
      last.current = p.value;
    }, [p.value]);

    function emit() {
      var v = sanitizeHtml(ref.current.innerHTML);
      last.current = v;
      p.onChange(v);
    }
    function exec(cmd, arg) {
      ref.current.focus();
      try { doc.execCommand(cmd, false, arg); } catch (e) { /* an old browser without the command */ }
      emit();
    }
    function saveRange() {
      var sel = global.getSelection && global.getSelection();
      if (sel && sel.rangeCount && ref.current.contains(sel.getRangeAt(0).commonAncestorContainer)) range.current = sel.getRangeAt(0).cloneRange();
    }
    function restoreRange() {
      var sel = global.getSelection && global.getSelection();
      ref.current.focus();
      if (sel && range.current) { sel.removeAllRanges(); sel.addRange(range.current); }
    }
    function tool(t) {
      if (t.cmd === "link") { saveRange(); setLinkText(""); return; }
      exec(t.cmd);
    }
    function applyLink(e) {
      if (e) e.preventDefault();
      var url = RA.rtHref(withScheme(linkText || ""));
      setLinkText(null);
      restoreRange();
      if (!url) return;
      var sel = global.getSelection && global.getSelection();
      if (sel && sel.isCollapsed) exec("insertHTML", '<a href="' + escAttr(url) + '">' + escText(url) + "</a>");
      else exec("createLink", url);
    }
    function barKey(e) {
      var n = TOOLS.length, i = focusIdx;
      if (e.key === "ArrowRight" || e.key === "ArrowDown") i = (i + 1) % n;
      else if (e.key === "ArrowLeft" || e.key === "ArrowUp") i = (i - 1 + n) % n;
      else if (e.key === "Home") i = 0;
      else if (e.key === "End") i = n - 1;
      else return;
      e.preventDefault();
      setFocusIdx(i);
      if (btns.current[i]) btns.current[i].focus();
    }
    function editKey(e) {
      if (!(e.ctrlKey || e.metaKey) || e.altKey) return;
      var k = String(e.key || "").toLowerCase();
      var t = TOOLS.filter(function (x) { return x.key === k; })[0];
      if (!t) return;
      e.preventDefault();
      exec(t.cmd);
    }

    var describedBy = p.error || p.hint ? hintId : undefined;
    return h("div", { className: cx("rk-field ap-rte", p.error && "rk-field-error") },
      h("label", { id: labelId, onClick: function () { if (ref.current) ref.current.focus(); } }, p.label,
        p.required ? h("span", { className: "rk-req", "aria-hidden": "true" }, "*") : null),
      h("div", { className: "ap-rte-box" },
        h("div", { className: "ap-rte-bar", role: "toolbar", "aria-label": "Format " + p.label, "aria-controls": p.id, onKeyDown: barKey },
          TOOLS.map(function (t, i) {
            return h("button", { key: t.cmd, type: "button", className: "ap-rte-btn", tabIndex: i === focusIdx ? 0 : -1, "aria-label": t.label, title: t.label,
              ref: function (el) { btns.current[i] = el; },
              onFocus: function () { setFocusIdx(i); },
              onMouseDown: function (e) { e.preventDefault(); }, // the editor keeps its selection
              onClick: function () { tool(t); } },
              t.icon ? h(R.Icon, { name: t.icon }) : h("span", { className: "ap-rte-glyph ap-rte-" + t.cmd, "aria-hidden": "true" }, t.glyph));
          })),
        linkText != null ? h("form", { className: "ap-rte-link", onSubmit: applyLink },
          h(R.Field, { id: p.id + "-link", label: T("Alamat tautan"), value: linkText, type: "url", inputMode: "url", autoFocus: true, placeholder: "https://",
            autoComplete: "off", onChange: function (e) { setLinkText(e.target.value); },
            onKeyDown: function (e) { if (e.key === "Escape") { e.preventDefault(); e.stopPropagation(); setLinkText(null); restoreRange(); } } }),
          h(R.Button, { size: "sm", type: "submit", disabled: !String(linkText).trim() }, T("Pasang")),
          h(R.Button, { size: "sm", variant: "quiet", onClick: function () { setLinkText(null); restoreRange(); } }, T("Batal"))) : null,
        h("div", { ref: ref, id: p.id, className: "ap-rte-area ap-rt", contentEditable: true, suppressContentEditableWarning: true,
          role: "textbox", "aria-multiline": "true", "aria-labelledby": labelId, "aria-describedby": describedBy,
          "aria-required": p.required ? "true" : undefined, "aria-invalid": p.error ? "true" : undefined, tabIndex: 0,
          onInput: emit, onBlur: emit, onKeyDown: editKey })),
      p.error || p.hint ? h("span", { className: "rk-field-hint", id: hintId, role: p.error ? "alert" : undefined }, p.error || p.hint) : null);
  }

  /* ---------------------------------------------------------------- markdown: Tulis / Pratinjau */
  function MarkdownInput(p) {
    var ms = useState("tulis"), mode = ms[0], setMode = ms[1];
    var hintId = useId("ap-md-h-");
    var v = p.value == null ? "" : String(p.value);
    return h("div", { className: cx("rk-field ap-md", p.error && "rk-field-error") },
      h("div", { className: "ap-md-head" },
        h("label", { htmlFor: p.id }, p.label, p.required ? h("span", { className: "rk-req", "aria-hidden": "true" }, "*") : null),
        h(R.Segmented, { label: "Tampilan " + p.label, value: mode, options: [{ value: "tulis", label: T("Tulis") }, { value: "pratinjau", label: T("Pratinjau") }], onChange: setMode })),
      mode === "tulis"
        ? h("textarea", { id: p.id, value: v, rows: 6, minLength: p.minLength, maxLength: p.maxLength, "aria-required": p.required ? "true" : undefined,
          "aria-invalid": p.error ? "true" : undefined, "aria-describedby": p.error || p.hint ? hintId : undefined,
          onChange: function (e) { p.onChange(e.target.value); } })
        : h("div", { className: "ap-md-preview", id: p.id, role: "region", "aria-label": "Pratinjau " + p.label },
          v.trim() ? h(R.RichText, { text: v }) : h("p", { className: "ap-muted" }, T("Belum ada isi"))),
      p.error || p.hint ? h("span", { className: "rk-field-hint", id: hintId }, p.error || p.hint) : null);
  }

  /* ---------------------------------------------------------------- barcodes */
  function Code128Svg(p) {
    var b = code128Bars(p.value);
    if (!b) return h("p", { className: "ap-muted ap-bc-bad" }, T("Kode ini tidak bisa digambar sebagai barcode"));
    return h("svg", { className: "ap-bc-svg", viewBox: "0 0 " + b.width + " 40", preserveAspectRatio: "none", role: "img",
      "aria-label": "Barcode " + p.value, "data-symbology": "code128", shapeRendering: "crispEdges" },
      h("rect", { x: 0, y: 0, width: b.width, height: 40, fill: "#fff" }),
      h("path", { fill: "#000", d: b.bars.map(function (x) { return "M" + x[0] + " 0h" + x[1] + "v40h-" + x[1] + "z"; }).join("") }));
  }

  var qrCache = {};
  function QrSvg(p) {
    var v = String(p.value || "");
    var ss = useState(qrCache[v] || null), mx = ss[0], setMx = ss[1];
    var es = useState(false), failed = es[0], setFailed = es[1];
    useEffect(function () {
      if (qrCache[v]) { setMx(qrCache[v]); return undefined; }
      var dead = false;
      setMx(null); setFailed(false);
      var load = RA.scan && RA.scan.loadZxing ? RA.scan.loadZxing() : Promise.reject(new Error(T("no zxing")));
      load.then(function (Z) {
        var hints = new global.Map();
        hints.set(Z.EncodeHintType.CHARACTER_SET, "UTF-8");
        var m = Z.QRCodeEncoder.encode(v, Z.QRCodeDecoderErrorCorrectionLevel.M, hints).getMatrix();
        var n = m.getWidth(), d = "";
        for (var y = 0; y < n; y++) for (var x = 0; x < n; x++) if (m.get(x, y) === 1) d += "M" + (x + 4) + " " + (y + 4) + "h1v1h-1z";
        qrCache[v] = { n: n + 8, d: d };
        if (!dead) setMx(qrCache[v]);
      }).then(null, function () { if (!dead) setFailed(true); });
      return function () { dead = true; };
    }, [v]);
    if (failed) return h("p", { className: "ap-muted ap-bc-bad" }, T("Kode QR belum bisa digambar"));
    if (!mx) return h("span", { className: "ap-bc-wait", role: "status" }, T("Menggambar kode QR…"));
    return h("svg", { className: "ap-qr-svg", viewBox: "0 0 " + mx.n + " " + mx.n, role: "img", "aria-label": "Kode QR " + v, "data-symbology": "qr", shapeRendering: "crispEdges" },
      h("rect", { x: 0, y: 0, width: mx.n, height: mx.n, fill: "#fff" }), h("path", { fill: "#000", d: mx.d }));
  }

  function BarcodeView(p) {
    var v = p.value == null ? "" : String(p.value);
    if (!v) return h("span", null, "—");
    return h("figure", { className: "ap-bc" }, p.symbology === "qr" ? h(QrSvg, { value: v }) : h(Code128Svg, { value: v }),
      h("figcaption", { className: "ap-bc-text" }, v));
  }

  function BarcodeInput(p) {
    var ss = useState(false), scanning = ss[0], setScanning = ss[1];
    var v = p.value == null ? "" : String(p.value);
    return h("div", { className: "ap-bci" },
      h("div", { className: "ap-bci-row" },
        h(R.Field, { id: p.id, label: p.label, required: p.required, value: v, error: p.error, hint: p.error ? undefined : p.hint, autoComplete: "off",
          minLength: p.minLength, maxLength: p.maxLength, onChange: function (e) { p.onChange(e.target.value); } }),
        RA.Scanner ? h(R.Button, { className: "ap-bci-scan", "aria-label": "Pindai " + p.label, onClick: function () { setScanning(true); } }, T("Pindai")) : null),
      v.trim() ? h(BarcodeView, { value: v.trim(), symbology: p.symbology }) : null,
      scanning ? h(RA.Scanner, { title: "Pindai " + p.label, onClose: function () { setScanning(false); },
        onCode: function (code) { setScanning(false); p.onChange(code); } }) : null);
  }

  RA.RichTextView = RichTextView;
  RA.RichTextInput = RichTextInput;
  RA.MarkdownInput = MarkdownInput;
  RA.BarcodeView = BarcodeView;
  RA.BarcodeInput = BarcodeInput;
})(window);
