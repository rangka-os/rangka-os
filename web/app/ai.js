/* Rangka end-user app: Zafdoz, the assistant (contract 0020). Loads after api.js; the Console loads it too.
 *
 * RA.AssistantRoot renders the ⌘J ask bar (R.AskBar) and the chat drawer (R.ChatDrawer) and talks to the kernel over
 * api.aiChat (POST /api/v1/ai/chat, a text/event-stream answer). It is self-contained; the host passes:
 *   api          {aiChat(body, onEvent, {signal})}: RangkaAppAPI or anything with the same method
 *   storageKey   sessionStorage key of the conversation, one per person: the app aiStorageKey(org, email)
 *                ("rk.ai.<org>.<email>"), the Console consoleAiStorageKey(email) ("rk.console.ai.<email>"). Give the
 *                element key={storageKey} so another person or company starts from their own conversation.
 *   getContext   () → {route, title, model?, record?} | null: the page the person is on (aiContext in the app)
 *   navigate     (hash) → void: used by the default "Lihat pratinjau" (#<route>?preview=<id>) and "Buka di Ubah" (#<route>?ubah=1)
 *   onPreview, onOpenUbah   (id) → void, optional: replace those defaults
 *   blocked      () → boolean, optional: ⌘J does nothing while it is true (the expired-session dialog)
 *   control      a ref, optional: gets {ask(query), open()} so ⌘K and the sidebar can open the ask bar or the drawer
 *   launcher     false to leave out the floating Zafdoz button (R.RakaLauncher, rangka.pen "OS / Zafdoz · *"); with it
 *                the panel floats above the button below 1280px. The button is hidden while Zafdoz is docked or Full. Shown only where AssistantRoot is mounted, which
 *                the hosts do only when meta.features.ai === true (Rangka Cloud), never on a plain self-hosted kernel.
 *   tuckFor      optional CSS selector: while an element matches (a screen with its own button at the bottom right),
 *                the launcher sits tucked against the right edge
 * ⌘J (Ctrl+J off a Mac) opens the ask bar; with the ask bar open it opens the drawer instead; with the drawer open it
 * focuses the drawer's composer. The ask bar is not rendered while the drawer is open. Mount it only when
 * meta.features.ai === true.
 *
 * Panel mode (contract 0064 §1), picked by rakaMode: from 1280px (breakpoint "desktop") Zafdoz docks beside the page
 * ("dock", default width 400, 360–640, dragged by the panel's edge and kept in localStorage "rk.raka.dock.w") or covers
 * the window ("full", the Perbesar button; Esc goes back to the dock). Below 1280px it is today's panel: "float" above
 * the launcher, else the fixed "drawer". While docked or Full, <html data-raka="dock|full"> and --raka-dock-w are set so
 * the design-system CSS makes room for the panel; both are removed on close and unmount. Opening focuses the composer;
 * closing returns focus to the element focused before.
 *
 * On sign-out the host calls clearAiStorage(), which drops every stored conversation (keys rk.ai.* and rk.console.ai*).
 *
 * Pure helpers (unit-tested in test/ai.test.js): parseSSE (from api.js), aiContext, aiErrorText, pushTurn, trimHistory, aiReduce,
 * rakaMode, rememberOpener, aiStorageKey, consoleAiStorageKey, clearAiStorage.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};
  var API = global.RangkaAppAPI || {};

  /* ================================================================ pure helpers */

  var UNAVAILABLE = T("Zafdoz sedang tidak bisa dihubungi. Coba lagi sebentar lagi.");
  var TOO_LONG = T("Zafdoz butuh waktu terlalu lama. Coba pertanyaan yang lebih singkat.");
  var MSG = {
    // the kernel's codes
    ai_unavailable: UNAVAILABLE,
    ai_timeout: TOO_LONG,
    ai_busy: T("Tunggu jawaban sebelumnya selesai."),
    ai_rate_limited: T("Terlalu banyak pertanyaan. Coba lagi beberapa menit lagi."),
    ai_disabled: T("Zafdoz dimatikan untuk perusahaan ini."),
    bad_request: T("Pertanyaannya tidak bisa diproses. Coba tulis ulang."),
    // the sidecar's own codes, passed through by the kernel
    timeout: TOO_LONG,
    agent_failed: T("Zafdoz gagal menyelesaikan permintaan ini. Coba tulis ulang."),
    unauthorized: UNAVAILABLE
  };
  /** The Bahasa Indonesia message for an error code from the kernel or the sidecar (an error event or a refusal before
   *  streaming); any other code reads as "Zafdoz is unavailable". */
  function aiErrorText(code) { return MSG[code] || MSG.ai_unavailable; }

  function L(v) {
    if (v == null) return "";
    if (typeof v === "object") return v.id || v.en || Object.keys(v).map(function (k) { return v[k]; })[0] || "";
    return String(v);
  }

  /** The app page as Zafdoz's context: {route (the hash without its query), title, model?, record?}; null for an unknown
   *  route. On a document page the title carries the record's name, then its display title (recordTitle) when that differs. */
  function aiContext(hash, meta, recordTitle) {
    meta = meta || {};
    var route = String(hash || "").split("?")[0] || "#/";
    var r = RA.parseRoute ? RA.parseRoute(route) : { kind: "notfound" };
    var models = meta.models || {};
    function label(m) { return L((models[m] || {}).label) || m; }
    switch (r.kind) {
      case "home": return { route: route, title: T("Beranda") };
      case "dash": return { route: route, title: L(((meta.dashboards || {})[r.dash] || {}).label) || r.dash };
      case "list": return { route: route, title: label(r.model), model: r.model };
      case "form":
        if (r.isNew) return { route: route, title: label(r.model) + " baru", model: r.model };
        var t = label(r.model) + " " + r.name;
        if (recordTitle && String(recordTitle) !== String(r.name)) t += " · " + recordTitle;
        return { route: route, title: t, model: r.model, record: r.name };
      case "approvals": return { route: route, title: T("Persetujuan") };
      case "processes": return { route: route, title: T("Proses bisnis") };
      case "process": return { route: route, title: "Proses bisnis " + r.process };
      case "import": return { route: route, title: L(((meta.imports || {})[r.import] || {}).label) || T("Impor data") };
      default: return null;
    }
  }

  /** A new turn list with one stream event ({type, data}) folded into the last assistant turn (started when the last
   *  turn is the person's): text deltas, tool activity lines, change set cards (one per id), an escalation, an error. */
  function pushTurn(turns, ev) {
    turns = turns || [];
    var d = (ev && ev.data) || {}, type = ev && ev.type;
    if (["text", "tool", "changeset", "escalate", "error"].indexOf(type) < 0) return turns;
    var last = turns[turns.length - 1], out = turns.slice();
    var t = last && last.role === "assistant" ? Object.assign({}, last) : { role: "assistant", text: "" };
    if (last && last.role === "assistant") out.pop();
    if (type === "text") t.text = (t.text || "") + String(d.delta || "");
    if (type === "tool") t.activity = (t.activity || []).concat([String(d.summary || d.name || "")]);
    if (type === "changeset") {
      var cs = { id: d.id, title: d.title, risk: d.risk || "unknown", status: d.status };
      t.changesets = (t.changesets || []).filter(function (c) { return c.id !== cs.id; }).concat([cs]);
    }
    if (type === "escalate") t.escalate = String(d.reason || "");
    if (type === "error") t.error = aiErrorText(d.code);
    out.push(t);
    return out;
  }

  /** The history sent with a message: the last `n` (20) turns that have text, as {role, text}. */
  function trimHistory(turns, n) {
    n = n == null ? 20 : n;
    var h = (turns || []).filter(function (t) { return t && (t.role === "user" || t.role === "assistant") && t.text; })
      .map(function (t) { return { role: t.role, text: t.text }; });
    return n > 0 ? h.slice(-n) : [];
  }

  /** The assistant's state {turns, busy}. Actions: load {turns}, send {text} (ignored while busy or when empty: the same
   *  state comes back), event {ev} (done or error ends the turn), end (the stream stopped: without done or error the
   *  turn gets the unavailable message), new (clears the conversation). */
  function aiReduce(s, a) {
    s = s || { turns: [], busy: false };
    switch (a.type) {
      case "load": return { turns: a.turns || [], busy: false };
      case "send":
        var text = String(a.text || "").trim();
        if (s.busy || !text) return s;
        return { turns: s.turns.concat([{ role: "user", text: text }]), busy: true };
      case "event":
        if (!s.busy) return s;
        var turns = pushTurn(s.turns, a.ev), done = a.ev.type === "done" || a.ev.type === "error";
        return turns === s.turns && !done ? s : { turns: turns, busy: !done };
      case "end":
        if (!s.busy) return s;
        return { turns: pushTurn(s.turns, { type: "error", data: { code: a.code || "ai_unavailable" } }), busy: false };
      case "new": return { turns: [], busy: false };
      default: return s;
    }
  }

  /** The app's sessionStorage key for one person's conversation in one company; null without both (do not mount then). */
  function aiStorageKey(org, email) { return org && email ? "rk.ai." + org + "." + email : null; }
  /** The Console's key for the signed-in person; null without an email. */
  function consoleAiStorageKey(email) { return email ? "rk.console.ai." + email : null; }
  /** Removes every stored conversation (app and Console) from `storage` (default sessionStorage); never throws. */
  function clearAiStorage(storage) {
    try {
      storage = storage || global.sessionStorage;
      var keys = [];
      for (var i = 0; i < storage.length; i++) keys.push(storage.key(i));
      keys.forEach(function (k) { if (k && (k.indexOf("rk.ai.") === 0 || k.indexOf("rk.console.ai") === 0)) storage.removeItem(k); });
    } catch (e) { /* no storage (private mode, blocked): nothing was kept */ }
  }

  RA.parseSSE = API.parseSSE;
  RA.aiStorageKey = aiStorageKey;
  RA.consoleAiStorageKey = consoleAiStorageKey;
  RA.clearAiStorage = clearAiStorage;
  RA.aiContext = aiContext;
  RA.aiErrorText = aiErrorText;
  RA.pushTurn = pushTurn;
  RA.trimHistory = trimHistory;
  RA.aiReduce = aiReduce;

  var DOCK_WIDTH_KEY = "rk.raka.dock.w";
  /** The panel's mode: "closed"; on a desktop "full" or "dock"; below it "float" (with the launcher) or "drawer". */
  function rakaMode(o) {
    if (!o.open) return "closed";
    if (o.bp === "desktop") return o.full ? "full" : "dock";
    return o.launcher ? "float" : "drawer";
  }
  RA.rakaMode = rakaMode;
  /** The element to give focus back to when Zafdoz closes: the one focused before the ask bar or the panel opened.
   *  While either is already open the kept element stays; the ask bar handing over to the panel must not replace it. */
  function rememberOpener(kept, active, askOpen, drawerOpen) { return askOpen || drawerOpen ? kept : active; }
  RA.rememberOpener = rememberOpener;
  RA.DOCK_WIDTH_KEY = DOCK_WIDTH_KEY;

  /* ================================================================ diagrams
   * Zafdoz's answers may hold ```mermaid fences; RichText draws them with the vendored Mermaid. The URL is resolved from
   * this script's own address so the Console (which loads ../app/ai.js) finds app/vendor/ too. Not precached by sw.js:
   * offline, the Diagram fallback shows. The bundle loads before ai.js; the guard keeps older bundles working. */
  (function () {
    if (!global.Rangka || typeof global.Rangka.configureDiagrams !== "function") return;
    var src = "vendor/mermaid.min.js";
    try {
      var cs = global.document && global.document.currentScript;
      if (cs && cs.src) src = cs.src.replace(/[^\/]*(\?.*)?$/, "") + src;
    } catch (e) { /* keep the relative path */ }
    global.Rangka.configureDiagrams({ src: src, onRenderError: function (source, message) { console.warn("raka diagram", message); } });
  })();

  /* ================================================================ browser only from here */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useRef = React.useRef, useReducer = React.useReducer;

  function readTurns(key) {
    try { var t = JSON.parse(global.sessionStorage.getItem(key) || "[]"); return Array.isArray(t) ? t : []; } catch (e) { return []; }
  }
  function writeTurns(key, turns) {
    try {
      if (turns.length) global.sessionStorage.setItem(key, JSON.stringify(turns));
      else global.sessionStorage.removeItem(key);
    } catch (e) { /* private mode or full: the conversation lives until the reload */ }
  }
  var WAITING = { proposed: true, validated: true, previewed: true };
  var TUCK_KEY = "rk.raka.tucked";
  function readTuck() { try { return global.localStorage.getItem(TUCK_KEY) === "1"; } catch (e) { return false; } }
  function writeTuck(v) { try { if (v) global.localStorage.setItem(TUCK_KEY, "1"); else global.localStorage.removeItem(TUCK_KEY); } catch (e) { /* no storage */ } }
  function readDockWidth() {
    var raw = null;
    try { raw = global.localStorage.getItem(DOCK_WIDTH_KEY); } catch (e) { /* no storage */ }
    return R.clampDockWidth(raw == null ? NaN : Number(raw), global.innerWidth);
  }
  function writeDockWidth(w) { try { global.localStorage.setItem(DOCK_WIDTH_KEY, String(w)); } catch (e) { /* no storage */ } }
  function withQuery(hash, kv) { return (String(hash || "#/").split("?")[0] || "#/") + "?" + kv; }

  RA.AssistantRoot = function (p) {
    var st = useReducer(aiReduce, null, function () { return { turns: readTurns(p.storageKey), busy: false }; });
    var s = st[0], dispatch = st[1];
    var as = useState(false), askOpen = as[0], setAskOpen = as[1];
    var ds = useState(false), drawerOpen = ds[0], setDrawerOpen = ds[1];
    var fs = useState(false), full = fs[0], setFull = fs[1];
    var ws = useState(readDockWidth), width = ws[0], setWidth = ws[1];
    var bp = R.useBreakpoint();
    var mode = rakaMode({ open: drawerOpen, full: full, bp: bp, launcher: !!R.RakaLauncher && p.launcher !== false });
    var opener = useRef(null); // the element that had focus before Zafdoz opened
    var vs = useState(""), value = vs[0], setValue = vs[1];
    var cs = useState(null), askCtx = cs[0], setAskCtx = cs[1];
    var seq = useRef(0), abort = useRef(null), live = useRef({});
    var inflight = useRef(false); // set at once, so a double Enter before the next render sends one request
    var tk = useState(readTuck()), tucked = tk[0], setTucked = tk[1];
    var at = useState(false), autoTuck = at[0], setAutoTuck = at[1];
    function setTuck(v) { setTucked(!!v); writeTuck(!!v); }
    // OS / Zafdoz · Tersembunyi is used on its own on a screen that has its own button at the bottom right
    useEffect(function () {
      if (!p.tuckFor || !global.MutationObserver) return;
      var raf = 0;
      function check() { raf = 0; setAutoTuck(!!global.document.querySelector(p.tuckFor)); }
      var mo = new global.MutationObserver(function () { if (!raf) raf = global.requestAnimationFrame(check); });
      mo.observe(global.document.body, { childList: true, subtree: true });
      check();
      return function () { mo.disconnect(); if (raf) global.cancelAnimationFrame(raf); };
    }, [p.tuckFor]);
    // make room for the panel: the design-system CSS reads data-raka and --raka-dock-w on <html>
    useEffect(function () {
      var root = global.document.documentElement;
      if (mode === "dock" || mode === "full") {
        root.dataset.raka = mode;
        root.style.setProperty("--raka-dock-w", width + "px");
      } else {
        delete root.dataset.raka;
        root.style.removeProperty("--raka-dock-w");
      }
    }, [mode, width]);
    useEffect(function () {
      return function () {
        var root = global.document.documentElement;
        delete root.dataset.raka;
        root.style.removeProperty("--raka-dock-w");
      };
    }, []);
    // focus: into the composer on open, back to where it was on close
    var wasOpen = useRef(false);
    useEffect(function () {
      if (drawerOpen && !wasOpen.current) focusComposer();
      else if (!drawerOpen && wasOpen.current) {
        var o = opener.current;
        opener.current = null;
        if (o && o.focus && global.document.contains(o)) o.focus();
      }
      wasOpen.current = drawerOpen;
      if (!drawerOpen && !askOpen) opener.current = null; // the ask bar closed alone: keep nothing
    }, [drawerOpen, askOpen]);
    function resize(w) { setWidth(w); writeDockWidth(w); }
    live.current = { s: s, askOpen: askOpen, drawerOpen: drawerOpen, p: p };

    useEffect(function () { writeTurns(p.storageKey, s.turns); }, [s.turns, p.storageKey]);
    useEffect(function () { return function () { seq.current++; if (abort.current) abort.current.abort(); }; }, []);

    function openAsk(query) {
      opener.current = rememberOpener(opener.current, global.document.activeElement, live.current.askOpen, live.current.drawerOpen);
      setAskCtx(p.getContext ? p.getContext() : null);
      if (query != null) setValue(String(query));
      setAskOpen(true);
    }
    function showDrawer() {
      opener.current = rememberOpener(opener.current, global.document.activeElement, live.current.askOpen, live.current.drawerOpen);
      setDrawerOpen(true);
    }
    function closeDrawer() { setFull(false); setDrawerOpen(false); }
    function openDrawer() { setAskOpen(false); showDrawer(); }
    function focusComposer() {
      var c = global.document.querySelector(".rk-chat textarea");
      if (c) c.focus();
    }

    if (p.control) p.control.current = { ask: function (q) { if (live.current.drawerOpen) focusComposer(); else openAsk(q); }, open: openDrawer };

    // ⌘J on a Mac, Ctrl+J elsewhere (the same rule as ⌘K); nothing while the host says so (the sign-in dialog)
    useEffect(function () {
      var mac = /Mac|iPhone|iPad|iPod/.test((global.navigator && global.navigator.platform) || "");
      function key(e) {
        if (e.altKey || String(e.key).toLowerCase() !== "j" || !(mac ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey)) return;
        var cur = live.current;
        if (cur.p.blocked && cur.p.blocked()) return;
        e.preventDefault();
        if (cur.drawerOpen) focusComposer();
        else if (cur.askOpen) openDrawer();
        else openAsk(null);
      }
      global.addEventListener("keydown", key);
      return function () { global.removeEventListener("keydown", key); };
    }, []);

    function send(text, context) {
      var cur = live.current.s;
      text = String(text || "").trim();
      if (cur.busy || inflight.current || !text) return;
      inflight.current = true;
      var history = trimHistory(cur.turns, 20);
      dispatch({ type: "send", text: text });
      showDrawer();
      var my = ++seq.current, ctrl = global.AbortController ? new global.AbortController() : null;
      abort.current = ctrl;
      var body = { message: text, history: history };
      if (context) body.context = context;
      function onEvent(ev) { if (my === seq.current) dispatch({ type: "event", ev: ev }); }
      p.api.aiChat(body, onEvent, ctrl ? { signal: ctrl.signal } : undefined).then(function () {
        if (my !== seq.current) return;
        inflight.current = false;
        dispatch({ type: "end" });
      }, function (e) {
        if (my !== seq.current || (e && e.name === "AbortError")) return;
        inflight.current = false;
        dispatch({ type: "end", code: e && e.code });
      });
    }
    function sendAsk() {
      if (s.busy || !value.trim()) return;
      send(value, askCtx);
      setValue("");
      setAskOpen(false);
    }
    function fresh() {
      seq.current++;
      inflight.current = false;
      if (abort.current) abort.current.abort();
      dispatch({ type: "new" });
    }
    function hereHash() { return p.currentHash ? p.currentHash() : global.location.hash; }
    // the page is hidden in Full: the card actions leave it first, so they act on a page the person can see
    function preview(id) {
      setFull(false);
      if (p.onPreview) p.onPreview(id);
      else if (p.navigate) p.navigate(withQuery(hereHash(), "preview=" + encodeURIComponent(id)));
    }
    function openUbah(id) {
      setFull(false);
      if (p.onOpenUbah) p.onOpenUbah(id);
      else if (p.navigate) p.navigate(withQuery(hereHash(), "ubah=1"));
    }

    // the launcher's count: Zafdoz's change sets in this conversation that still wait for a person
    var pending = 0;
    s.turns.forEach(function (t) { (t.changesets || []).forEach(function (c) { if (WAITING[c.status]) pending++; }); });
    var here = drawerOpen && p.getContext ? p.getContext() : null;
    return h(React.Fragment, null,
      h(R.ChatDrawer, { open: drawerOpen, turns: s.turns, busy: s.busy, onNew: fresh, onClose: closeDrawer,
        mode: mode === "closed" ? "drawer" : mode, width: width, onResize: resize,
        onExpand: function () { setFull(true); }, onCollapse: function () { setFull(false); }, context: here ? here.title : null,
        onSend: function (t) { send(t, p.getContext ? p.getContext() : null); }, onPreview: preview, onOpenUbah: openUbah }),
      R.RakaLauncher && p.launcher !== false && mode !== "dock" && mode !== "full" ? h(R.RakaLauncher, { open: drawerOpen, pending: pending, busy: s.busy, tucked: tucked || autoTuck,
        onToggle: function () { if (drawerOpen) closeDrawer(); else { setTuck(false); openDrawer(); } }, onTuck: setTuck }) : null,
      drawerOpen ? null : h(R.AskBar, { open: askOpen, context: askCtx ? { label: askCtx.title } : null, onRemoveContext: function () { setAskCtx(null); },
        value: value, onChange: setValue, onSend: sendAsk, onOpenChat: openDrawer, onClose: function () { setAskOpen(false); }, busy: s.busy }));
  };
})(window);
