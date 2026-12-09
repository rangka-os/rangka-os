/* Rangka end-user app: comments and @mentions on a record (contract 0103 §9).
 *
 * RangkaApp.Comments({model, name}) — the "Komentar" section of the form's side panel on a saved record: the loaded page
 * oldest first (newest at the bottom) with "Muat komentar sebelumnya", each comment with its author, "Asisten" for the
 * assistant's, the time, "(diubah)" and its body; a tombstone reads "Komentar ini dihapus". Edit and Hapus show while
 * the kernel says can_edit / can_delete. The composer opens a picker of the members who may read the record when the
 * person types @, writes "@Name" and turns every picked name still in the text into @[Name](user:<id>) on send. The
 * section reloads when the page becomes visible again (the form does not listen to the event stream).
 *
 * The body is drawn as elements and text, never as HTML: **bold**, *italic*, `code`, [text](url) for http, https and
 * mailto only (new tab, rel noopener noreferrer), "- " and "1. " lists, line breaks and mentions; anything else stays
 * text.
 *
 * Pure helpers (test/comments.test.js): commentHref, commentInline, commentBlocks, encodeMentions, decodeMentions,
 * mentionQuery, insertMention, commentTime, commentError.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};
  var MAX_CHARS = 4000;

  /* ================================================================ pure helpers */

  /** The address a comment link may open: http(s) or mailto; "" for anything else (javascript:, data:, paths). */
  function commentHref(u) {
    u = String(u == null ? "" : u).trim();
    return /^(https?:\/\/[^\s<>"]+|mailto:[^\s<>"]+)$/i.test(u) ? u : "";
  }

  var MENTION = /^@\[([^\]\n]{0,80})\]\(user:(\d{1,18})\)/;
  var LINK = /^\[([^\]\n]+)\]\(\s*<?((?:[^\s()<>]|\([^\s()<>]*\))+)>?\s*\)/;

  /** Inline markup → nodes: {t: "text", v} | {t: "br"} | {t: "b"|"i", c} | {t: "code", v} | {t: "a", href, c} |
   *  {t: "mention", id, name}. A link whose address commentHref refuses becomes its text. */
  function commentInline(s) {
    s = String(s == null ? "" : s);
    var out = [], buf = "", i = 0, m;
    function flush() {
      if (!buf) return;
      buf.split("\n").forEach(function (part, j) {
        if (j) out.push({ t: "br" });
        if (part) out.push({ t: "text", v: part });
      });
      buf = "";
    }
    while (i < s.length) {
      var c = s[i], rest = s.slice(i), prev = s[i - 1] || "";
      if (c === "\\" && /[\\`*_\[\]()@]/.test(s[i + 1] || "")) { buf += s[i + 1]; i += 2; continue; }
      if (c === "@" && (m = MENTION.exec(rest))) {
        flush();
        out.push({ t: "mention", id: Number(m[2]), name: m[1] });
        i += m[0].length;
        continue;
      }
      if (c === "`" && (m = /^`([^`\n]+)`/.exec(rest))) {
        flush();
        out.push({ t: "code", v: m[1] });
        i += m[0].length;
        continue;
      }
      if ((c === "*" || c === "_") && (m = /^(\*\*|__)(?=\S)([\s\S]*?\S)\1/.exec(rest)) && (c === "*" || !/\w/.test(prev))) {
        flush();
        out.push({ t: "b", c: commentInline(m[2]) });
        i += m[0].length;
        continue;
      }
      if ((c === "*" || c === "_") && (m = /^(\*|_)(?=[^\s*_])([^\n]*?[^\s*_])\1(?![*_])/.exec(rest)) &&
          (c === "*" || (!/\w/.test(prev) && !/\w/.test(s[i + m[0].length] || "")))) {
        flush();
        out.push({ t: "i", c: commentInline(m[2]) });
        i += m[0].length;
        continue;
      }
      if (c === "[" && (m = LINK.exec(rest))) {
        flush();
        var href = commentHref(m[2]), label = commentInline(m[1]);
        if (href) out.push({ t: "a", href: href, c: label });
        else out = out.concat(label);
        i += m[0].length;
        continue;
      }
      buf += c;
      i++;
    }
    flush();
    return out;
  }

  var LIST = /^\s{0,3}([-*+]|\d{1,3}[.)])\s+(.*)$/;
  // invisible format characters that can disguise text (Unicode Cf: bidi embeddings, overrides and isolates,
  // zero-width spaces, the BOM, the soft hyphen, tag characters), the same set the kernel strips (IsHiddenFormat): the
  // zero-width joiner (emoji sequences) and non-joiner (Persian, several Indic scripts) stay
  var HIDDEN = /(?![\u200C\u200D])\p{Cf}/gu;

  /** Text without hidden format characters (bodies written before the kernel removed them, names). */
  function stripHidden(s) { return String(s == null ? "" : s).replace(HIDDEN, ""); }

  /** A body → blocks: {t: "p", c} | {t: "ul"|"ol", start, items: [nodes]}; blank lines split paragraphs. */
  function commentBlocks(body) {
    var lines = stripHidden(body).replace(/\r\n?/g, "\n").split("\n"), out = [], i = 0, m;
    while (i < lines.length) {
      if (!lines[i].trim()) { i++; continue; }
      if ((m = LIST.exec(lines[i]))) {
        var ordered = /\d/.test(m[1]), items = [], start = ordered ? parseInt(m[1], 10) : 1;
        while (i < lines.length && (m = LIST.exec(lines[i])) && /\d/.test(m[1]) === ordered) { items.push(commentInline(m[2])); i++; }
        out.push({ t: ordered ? "ol" : "ul", start: start, items: items });
        continue;
      }
      var para = [];
      while (i < lines.length && lines[i].trim() && !LIST.exec(lines[i])) para.push(lines[i++]);
      out.push({ t: "p", c: commentInline(para.join("\n")) });
    }
    return out;
  }

  function escapeRe(s) { return s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"); }

  /** The composer's text → the body: every picked member whose "@Name" is still in the text becomes
   *  @[Name](user:<id>); longer names first, so "@Rina Sari" wins over "@Rina". */
  function encodeMentions(text, picked) {
    var out = String(text == null ? "" : text);
    (picked || []).slice().sort(function (a, b) { return b.name.length - a.name.length; }).forEach(function (p) {
      var re = new RegExp("(^|[^\\w\\[])@" + escapeRe(p.name) + "(?![\\w\\]])", "g");
      out = out.replace(re, function (all, pre) { return pre + "@[" + p.name + "](user:" + p.id + ")"; });
    });
    return out;
  }

  /** A stored body → {text, picked} for editing it in the composer. */
  function decodeMentions(body) {
    var picked = [], seen = {};
    var text = String(body == null ? "" : body).replace(/@\[([^\]\n]{0,80})\]\(user:(\d{1,18})\)/g, function (all, name, id) {
      if (!seen[id]) { seen[id] = true; picked.push({ id: Number(id), name: name }); }
      return "@" + name;
    });
    return { text: text, picked: picked };
  }

  /** The @word being typed before the caret: {start, q} (start is the index of @), or null. */
  function mentionQuery(text, caret) {
    var before = String(text || "").slice(0, caret == null ? String(text || "").length : caret);
    var m = /(^|\s)@([^\s@\[\]()]{0,30})$/.exec(before);
    return m ? { start: before.length - m[2].length - 1, q: m[2] } : null;
  }

  /** text with the @word at q.start replaced by "@Name "; → {text, caret}. */
  function insertMention(text, caret, q, name) {
    var s = String(text || ""), ins = "@" + name + " ";
    var next = s.slice(0, q.start) + ins + s.slice(caret);
    return { text: next, caret: q.start + ins.length };
  }

  var BULAN = ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"];
  function pad(n) { return (n < 10 ? "0" : "") + n; }

  /** When a comment was written, seen from now: "baru saja", "5 mnt lalu", "14.05" (today), "27 Okt", "27 Okt 2025". */
  function commentTime(iso, now) {
    var d = new Date(iso), n = now || new Date();
    if (isNaN(d.getTime())) return "";
    var mins = Math.floor((n.getTime() - d.getTime()) / 60000);
    if (mins < 1) return T("baru saja");
    if (mins < 60) return T("{n} mnt lalu", { n: mins });
    var I = global.RangkaI18n;
    if (I) { // the person's zone and language (contract 0125 §6)
      if (I.dayOf(d) === I.dayOf(n)) return I.time(d);
      return I.day(d, { year: I.parts(d).y !== I.parts(n).y });
    }
    if (d.toDateString() === n.toDateString()) return pad(d.getHours()) + "." + pad(d.getMinutes());
    return d.getDate() + " " + BULAN[d.getMonth()] + (d.getFullYear() === n.getFullYear() ? "" : " " + d.getFullYear());
  }

  /** The message under the composer for a refused write, in the kernel's words where it has them. */
  function commentError(e) {
    if (!e) return "";
    if (e.status === 0) return T("Server tidak terjangkau. Komentarmu masih di kotak, coba kirim lagi.");
    if (e.status === 403 && e.code === "permission_denied") return T("Kamu tidak punya akses ke dokumen ini.");
    return e.message || T("Komentar tidak bisa dikirim.");
  }

  /* ================================================================ React */

  RA.comments = { commentHref: commentHref, commentInline: commentInline, commentBlocks: commentBlocks, encodeMentions: encodeMentions,
    decodeMentions: decodeMentions, mentionQuery: mentionQuery, insertMention: insertMention, commentTime: commentTime, commentError: commentError,
    stripHidden: stripHidden };

  /* ================================================================ browser only from here */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useRef = React.useRef, useContext = React.useContext;

  function nodes(list, kp) {
    return list.map(function (n, i) {
      var k = kp + i;
      switch (n.t) {
        case "br": return h("br", { key: k });
        case "b": return h("strong", { key: k }, nodes(n.c, k + "."));
        case "i": return h("em", { key: k }, nodes(n.c, k + "."));
        case "code": return h("code", { key: k, className: "ap-cm-code" }, n.v);
        case "a": return h("a", { key: k, href: n.href, target: "_blank", rel: "noopener noreferrer" }, nodes(n.c, k + "."));
        case "mention": return h("span", { key: k, className: "ap-cm-mention" }, "@" + n.name);
        default: return n.v;
      }
    });
  }

  function CommentBody(p) {
    return h("div", { className: "ap-cm-body" }, commentBlocks(p.body).map(function (b, i) {
      if (b.t === "p") return h("p", { key: i }, nodes(b.c, i + ":"));
      return h(b.t, { key: i, start: b.t === "ol" && b.start !== 1 ? b.start : undefined },
        b.items.map(function (it, j) { return h("li", { key: j }, nodes(it, i + ":" + j + ":")); }));
    }));
  }

  /** The text area with the @ picker. p: {value, onChange(text), picked, onPicked(list), members ({q, list}: the
   *  kernel's answer for the query q), onQuery(q) (asks the kernel for the readers whose name contains q), onSubmit,
   *  busy, label, id, autoFocus}. */
  function Composer(p) {
    var ta = useRef(null);
    var caretAfter = useRef(null); // where the caret goes once the picked name is in the box
    React.useLayoutEffect(function () {
      var el = ta.current, at = caretAfter.current;
      if (el && at != null && el.value === p.value) { caretAfter.current = null; el.focus(); el.setSelectionRange(at, at); }
    }, [p.value]);
    var qs = useState(null), q = qs[0], setQ = qs[1];
    var as = useState(0), act = as[0], setAct = as[1];
    var found = q && p.members && p.members.q === q.q ? p.members.list : null; // null while the kernel answers
    var opts = found ? found.slice(0, 8) : [];
    var listId = p.id + "-mentions";
    function track(text, caret) {
      var nq = mentionQuery(text, caret);
      setQ(nq);
      setAct(0);
      if (nq && !(p.members && p.members.q === nq.q)) p.onQuery(nq.q);
    }
    function pick(m) {
      var el = ta.current, caret = el ? el.selectionStart : p.value.length;
      var r = insertMention(p.value, caret, q, m.name);
      caretAfter.current = r.caret;
      p.onChange(r.text);
      if (!p.picked.some(function (x) { return x.id === m.id; })) p.onPicked(p.picked.concat([{ id: m.id, name: m.name }]));
      setQ(null);
    }
    function onKey(e) {
      if (q && opts.length) {
        if (e.key === "ArrowDown") { e.preventDefault(); setAct((act + 1) % opts.length); return; }
        if (e.key === "ArrowUp") { e.preventDefault(); setAct((act - 1 + opts.length) % opts.length); return; }
        if (e.key === "Enter" || e.key === "Tab") { e.preventDefault(); pick(opts[act]); return; }
      }
      if (q && e.key === "Escape") { e.preventDefault(); setQ(null); return; }
      if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) { e.preventDefault(); p.onSubmit(); }
    }
    var open = !!q;
    return h("div", { className: "ap-cm-composer" },
      h("label", { htmlFor: p.id, className: "rk-sr" }, p.label),
      h("textarea", { id: p.id, ref: ta, className: "ap-cm-input", rows: 3, value: p.value, maxLength: MAX_CHARS + 200, autoFocus: p.autoFocus,
        placeholder: "Tulis komentar… ketik @ untuk menyebut orang", disabled: p.busy,
        role: "combobox", "aria-autocomplete": "list", "aria-expanded": open ? "true" : "false", "aria-controls": open ? listId : undefined,
        "aria-activedescendant": open && opts[act] ? listId + "-" + opts[act].id : undefined,
        onChange: function (e) { p.onChange(e.target.value); track(e.target.value, e.target.selectionStart); },
        onKeyDown: onKey, onClick: function (e) { track(e.target.value, e.target.selectionStart); },
        onBlur: function () { setTimeout(function () { setQ(null); }, 150); } }),
      open ? h("ul", { id: listId, role: "listbox", className: "ap-cm-picker", "aria-label": T("Sebut orang") },
        opts.length ? opts.map(function (m, i) {
          return h("li", { key: m.id, id: listId + "-" + m.id, role: "option", "aria-selected": i === act ? "true" : "false", className: i === act ? "on" : undefined,
            onMouseDown: function (e) { e.preventDefault(); pick(m); } }, h(R.Avatar, { name: m.name, size: 24 }), h("span", null, m.name));
        }) : h("li", { className: "ap-cm-none", role: "option", "aria-disabled": "true" }, found ? T("Tidak ada orang dengan akses ke dokumen ini yang cocok") : T("Memuat…"))) : null);
  }

  function Comments(p) {
    var ctx = useContext(RA.Ctx);
    var api = ctx.api;
    var ls = useState(null), list = ls[0], setList = ls[1]; // newest first, as the API answers
    var ns = useState(null), next = ns[0], setNext = ns[1];
    var es = useState(null), loadErr = es[0], setLoadErr = es[1];
    var ts = useState(""), text = ts[0], setText = ts[1];
    var ps = useState([]), picked = ps[0], setPicked = ps[1];
    var ms = useState(null), members = ms[0], setMembers = ms[1]; // {q, list}
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var fs = useState(""), err = fs[0], setErr = fs[1];
    var eds = useState(null), editing = eds[0], setEditing = eds[1]; // {id, text, picked, err}
    var cds = useState(null), confirmDel = cds[0], setConfirmDel = cds[1];
    var ks = useState(0), tick = ks[0], setTick = ks[1];
    var off = useState(false), hidden = off[0], setHidden = off[1];
    var qTimer = useRef(null), qSeq = useRef(0);

    useEffect(function () {
      var dead = false;
      if (!p.name) return undefined;
      api.comments(p.model, p.name).then(function (r) {
        if (dead) return;
        setList(r.data || []);
        setNext(r.next || null);
        setLoadErr(null);
      }, function (e) {
        if (dead) return;
        if (global.RangkaAppAPI && global.RangkaAppAPI.isMissingRoute && global.RangkaAppAPI.isMissingRoute(e)) setHidden(true);
        else setLoadErr(e);
      });
      return function () { dead = true; };
    }, [p.model, p.name, tick]);
    useEffect(function () { // the form has no event stream: reload when the page is seen again
      function vis() { if (global.document.visibilityState === "visible") setTick(function (x) { return x + 1; }); }
      global.document.addEventListener("visibilitychange", vis);
      return function () { global.document.removeEventListener("visibilitychange", vis); };
    }, []);
    useEffect(function () { setMembers(null); setPicked([]); setText(""); setErr(""); setEditing(null); }, [p.model, p.name]);

    /** The kernel searches the readers of the record (debounced; the newest query wins). */
    function queryMembers(q) {
      if (qTimer.current) clearTimeout(qTimer.current);
      var seq = ++qSeq.current;
      qTimer.current = setTimeout(function () {
        api.mentionable(p.model, p.name, q).then(function (r) { if (seq === qSeq.current) setMembers({ q: q, list: (r && r.data) || [] }); },
          function () { if (seq === qSeq.current) setMembers({ q: q, list: [] }); });
      }, 150);
    }
    // another record: a pending query or a late answer belongs to the one before (bumping qSeq drops it)
    useEffect(function () {
      return function () { qSeq.current++; if (qTimer.current) clearTimeout(qTimer.current); };
    }, [p.model, p.name]);
    function older() {
      if (!next) return;
      api.comments(p.model, p.name, next).then(function (r) {
        setList(function (cur) { return (cur || []).concat(r.data || []); });
        setNext(r.next || null);
      }, function (e) { ctx.toast("bad", T("Komentar lama tidak bisa dimuat"), commentError(e)); });
    }
    function replace(c) { setList(function (cur) { return (cur || []).map(function (x) { return x.id === c.id ? c : x; }); }); }
    function send() {
      if (busy) return;
      var body = encodeMentions(text, picked).trim();
      if (!body) { setErr(T("Tulis komentarnya dulu.")); return; }
      if (body.length > MAX_CHARS) { setErr("Komentar paling panjang " + MAX_CHARS + " karakter."); return; }
      setBusy(true);
      setErr("");
      api.addComment(p.model, p.name, body).then(function (c) {
        setBusy(false);
        setList(function (cur) { return [c].concat(cur || []); });
        setText("");
        setPicked([]);
      }, function (e) { setBusy(false); setErr(commentError(e)); });
    }
    function saveEdit() {
      var body = encodeMentions(editing.text, editing.picked).trim();
      if (!body) { setEditing(Object.assign({}, editing, { err: T("Tulis komentarnya dulu.") })); return; }
      setBusy(true);
      api.editComment(p.model, p.name, editing.id, body).then(function (c) { setBusy(false); replace(c); setEditing(null); },
        function (e) { setBusy(false); setEditing(Object.assign({}, editing, { err: commentError(e) })); });
    }
    function remove(c) {
      setBusy(true);
      api.removeComment(p.model, p.name, c.id).then(function () {
        setBusy(false);
        setConfirmDel(null);
        replace(Object.assign({}, c, { deleted: true, body: "", mentions: [], can_edit: false, can_delete: false }));
      }, function (e) { setBusy(false); setConfirmDel(null); ctx.toast("bad", T("Komentar tidak bisa dihapus"), commentError(e)); setTick(tick + 1); });
    }

    if (hidden) return null;
    var now = new Date();
    var shown = (list || []).slice().reverse();
    var body;
    if (loadErr && loadErr.status === 403) body = h("p", { className: "ap-muted" }, T("Kamu tidak punya akses ke komentar dokumen ini."));
    else if (loadErr) body = h(R.Alert, { tone: "bad", title: T("Komentar tidak bisa dimuat"), actions: h(R.Button, { onClick: function () { setTick(tick + 1); } }, T("Coba lagi")) }, commentError(loadErr));
    else if (!list) body = h(R.Skeleton, { variant: "card", height: 56 });
    else if (!shown.length) body = h("p", { className: "ap-muted ap-cm-empty" }, T("Belum ada komentar. Tulis yang perlu diketahui orang lain tentang dokumen ini."));
    else body = h("ol", { className: "ap-cm-list", "aria-label": T("Komentar") }, shown.map(function (c) {
      var who = stripHidden((c.author && c.author.name) || "");
      var isEdit = editing && editing.id === c.id;
      return h("li", { key: c.id, className: "ap-cm-item" + (c.deleted ? " is-deleted" : ""), "data-id": c.id },
        h(R.Avatar, { name: who, size: 32 }),
        h("div", { className: "ap-cm-main" },
          h("div", { className: "ap-cm-head" },
            h("b", null, who),
            c.author && c.author.kind === "assistant" ? h("span", { className: "ap-cm-badge" }, T("Asisten")) : null,
            h("time", { dateTime: c.created_at, title: (global.RangkaAppAPI ? global.RangkaAppAPI.tanggal(c.created_at) : c.created_at) }, commentTime(c.created_at, now)),
            c.edited && !c.deleted ? h("span", { className: "ap-muted" }, "(diubah)") : null),
          c.deleted ? h("p", { className: "ap-muted ap-cm-gone" }, T("Komentar ini dihapus"))
            : isEdit ? h("div", { className: "ap-cm-edit" },
              h(Composer, { id: "ap-cm-edit-" + c.id, label: T("Ubah komentar"), value: editing.text, picked: editing.picked, members: members, busy: busy, autoFocus: true,
                onChange: function (v) { setEditing(function (x) { return Object.assign({}, x, { text: v }); }); },
                onPicked: function (l) { setEditing(function (x) { return Object.assign({}, x, { picked: l }); }); },
                onQuery: queryMembers, onSubmit: saveEdit }),
              editing.err ? h("p", { className: "ap-cm-err", role: "alert" }, editing.err) : null,
              h("div", { className: "ap-cm-acts" },
                h(R.Button, { size: "sm", variant: "primary", loading: busy, onClick: saveEdit }, T("Simpan")),
                h(R.Button, { size: "sm", variant: "quiet", disabled: busy, onClick: function () { setEditing(null); } }, T("Batal"))))
            : h(CommentBody, { body: c.body }),
          !c.deleted && !isEdit && (c.can_edit || c.can_delete) ? h("div", { className: "ap-cm-acts" },
            c.can_edit ? h(R.Button, { size: "sm", variant: "quiet", disabled: busy, onClick: function () { var d = decodeMentions(c.body); setEditing({ id: c.id, text: d.text, picked: d.picked, err: "" }); } }, T("Ubah")) : null,
            c.can_delete ? h(R.Button, { size: "sm", variant: "quiet", disabled: busy, onClick: function () { setConfirmDel(c); } }, T("Hapus")) : null) : null));
    }));

    return h("div", { className: "ap-cm" },
      next ? h(R.Button, { size: "sm", variant: "quiet", className: "ap-cm-older", onClick: older }, T("Muat komentar sebelumnya")) : null,
      body,
      loadErr && loadErr.status === 403 ? null : h("div", { className: "ap-cm-new" },
        h(Composer, { id: "ap-cm-new", label: T("Tulis komentar"), value: text, picked: picked, members: members, busy: busy,
          onChange: function (v) { setText(v); if (err) setErr(""); }, onPicked: setPicked, onQuery: queryMembers, onSubmit: send }),
        err ? h("p", { className: "ap-cm-err", role: "alert" }, err) : null,
        h("div", { className: "ap-cm-foot" },
          h("span", { className: "ap-muted ap-cm-hint" }, "**tebal**, *miring*, `kode`, - daftar"),
          h(R.Button, { variant: "primary", icon: "send", loading: busy, disabled: busy || !text.trim(), onClick: send }, T("Kirim")))),
      confirmDel ? h(R.Dialog, { variant: "danger", icon: "warning", title: T("Hapus komentar ini?"), confirmLabel: T("Ya, hapus"), cancelLabel: T("Kembali"),
        onClose: function () { if (!busy) setConfirmDel(null); }, onConfirm: function () { remove(confirmDel); } },
        T("Isinya hilang untuk semua orang. Tempatnya tetap ditandai \"Komentar ini dihapus\".")) : null);
  }

  RA.Comments = Comments;
  RA.CommentBody = CommentBody; // the timeline draws comments the same way (timeline.js)
})(window);
