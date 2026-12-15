/* Rangka end-user app: keyboard shortcuts and their map (contract 0147 §2).
 *
 * One keydown listener on the document maps a key to an action (shortcutFor) and runs the handler the screen on top
 * registered for it: RangkaApp.useShortcuts(get) registers get() → {new, search, save, submit, next, prev} (a function,
 * or null when the screen does not offer it now) for as long as the component is mounted; the last mounted wins.
 *   ?          the map (RangkaApp.ShortcutHost, mounted once by the shell)
 *   /          search box of the list            n   a new record (list, form)
 *   Ctrl/⌘+S   Simpan on the form                Ctrl/⌘+Enter   Ajukan on a draft
 *   j / k      next / previous record of the list the form was opened from
 * Character keys never fire in an editable element or with Ctrl, ⌘ or Alt; the chords fire outside fields and in the
 * form's own fields (fieldset.ap-form-fields) only. Nothing fires under a modal dialog or when another handler already
 * took the key (defaultPrevented). A key the screen does not offer is left to the browser.
 *
 * Next and previous: the list screen remembers the names it shows per model in sessionStorage (rememberOrder,
 * rk.order.<org>.<model>, at most 500) and the form walks them (neighbour).
 *
 * Pure helpers (unit-tested in test/shortcuts.test.js): isEditable, shortcutFor, neighbour, orderKey, saveOrder,
 * loadOrder, SHORTCUTS.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};
  var ORDER_MAX = 500;

  /** The map's rows: action, the keys as shown and as read aloud, where it works, what it does. */
  var SHORTCUTS = [
    { action: "help", keys: ["?"], spoken: T("tanda tanya"), where: T("Di mana saja"), does: T("Buka daftar pintasan ini") },
    { action: "search", keys: ["/"], spoken: T("garis miring"), where: T("Daftar"), does: T("Ke kotak pencarian") },
    { action: "new", keys: ["N"], spoken: "N", where: T("Daftar dan formulir"), does: T("Buat data baru") },
    { action: "save", keys: ["Ctrl", "S"], spoken: T("Ctrl plus S"), where: T("Formulir"), does: T("Simpan") },
    { action: "submit", keys: ["Ctrl", "Enter"], spoken: T("Ctrl plus Enter"), where: T("Formulir draf"), does: T("Ajukan") },
    { action: "next", keys: ["J"], spoken: "J", where: T("Formulir"), does: T("Data berikutnya di daftar") },
    { action: "prev", keys: ["K"], spoken: "K", where: T("Formulir"), does: T("Data sebelumnya di daftar") }
  ];

  /* ================================================================ pure helpers */

  var TEXT_INPUTS = { "": 1, text: 1, search: 1, email: 1, url: 1, tel: 1, password: 1, number: 1, date: 1, "datetime-local": 1, month: 1, week: 1, time: 1 };

  /** Whether typing into el would type text: a text input, a textarea, a select, anything contenteditable, or an
   *  element with role textbox, combobox or searchbox. Checkboxes and buttons are not. */
  function isEditable(el) {
    if (!el || el.nodeType !== 1) return false;
    var tag = String(el.tagName || "").toLowerCase();
    if (tag === "textarea" || tag === "select") return true;
    if (tag === "input") return !!TEXT_INPUTS[String(el.type || (el.getAttribute && el.getAttribute("type")) || "").toLowerCase()];
    if (el.isContentEditable) return true;
    var ce = el.getAttribute && el.getAttribute("contenteditable");
    if (ce === "" || ce === "true" || ce === "plaintext-only") return true;
    var role = el.getAttribute && el.getAttribute("role");
    return role === "textbox" || role === "combobox" || role === "searchbox";
  }

  /** The action of a keydown, or null. e: {key, ctrlKey, metaKey, altKey, shiftKey, defaultPrevented, isComposing};
   *  at: {editable, inForm, modal}: whether the focus is editable, inside the form's own fields, and whether a modal
   *  dialog is open. */
  function shortcutFor(e, at) {
    at = at || {};
    if (!e || e.defaultPrevented || e.isComposing || at.modal) return null;
    var mod = !!e.ctrlKey !== !!e.metaKey; // one of Ctrl and ⌘, not both
    if (mod && !e.altKey) {
      if (at.editable && !at.inForm) return null;
      var k = String(e.key || "");
      if (k.toLowerCase() === "s" && !e.shiftKey) return "save";
      if (k === "Enter" && !e.shiftKey) return "submit";
      return null;
    }
    if (e.ctrlKey || e.metaKey || e.altKey || at.editable) return null;
    switch (e.key) {
      case "?": return "help";
      case "/": return "search";
      case "n": return "new";
      case "j": return "next";
      case "k": return "prev";
    }
    return null;
  }

  /** The record next to name in a remembered order: {name} to open, {end: "first"|"last"} at either end, {missing:
   *  true} when name is not in it. dir: 1 next, -1 previous. */
  function neighbour(names, name, dir) {
    var i = (names || []).indexOf(name);
    if (i < 0) return { missing: true };
    var j = i + (dir < 0 ? -1 : 1);
    if (j < 0) return { end: "first" };
    if (j >= names.length) return { end: "last" };
    return { name: names[j] };
  }

  function orderKey(org, model) { return "rk.order." + (org || "default") + "." + model; }
  function saveOrder(storage, org, model, names) {
    try { if (storage) storage.setItem(orderKey(org, model), JSON.stringify((names || []).slice(0, ORDER_MAX))); } catch (e) { /* private window or full storage */ }
  }
  function loadOrder(storage, org, model) {
    try {
      var v = storage ? JSON.parse(storage.getItem(orderKey(org, model)) || "null") : null;
      return Array.isArray(v) ? v.filter(function (x) { return typeof x === "string"; }) : [];
    } catch (e) { return []; }
  }

  RA.SHORTCUTS = SHORTCUTS;
  RA.isEditable = isEditable;
  RA.shortcutFor = shortcutFor;
  RA.neighbour = neighbour;
  RA.orderKey = orderKey;
  RA.saveOrder = saveOrder;
  RA.loadOrder = loadOrder;

  /* ================================================================ browser only from here */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useRef = React.useRef;
  var doc = global.document;

  function session() { try { return global.sessionStorage; } catch (e) { return null; } }
  function orgOf(ctx) { return (ctx && ctx.me && ctx.me.org) || "default"; }
  RA.rememberOrder = function (ctx, model, names) { saveOrder(session(), orgOf(ctx), model, names); };
  RA.rememberedOrder = function (ctx, model) { return loadOrder(session(), orgOf(ctx), model); };

  var stack = []; // registered screens, the last mounted on top
  var openMap = null; // set by the mounted ShortcutHost

  /** Register the screen's handlers while the component is mounted: get() is read at key time, so it sees this render. */
  function useShortcuts(get) {
    var ref = useRef(get);
    ref.current = get;
    useEffect(function () {
      var entry = { get: function () { return ref.current() || {}; } };
      stack.push(entry);
      return function () { var i = stack.indexOf(entry); if (i >= 0) stack.splice(i, 1); };
    }, []);
  }
  function current() { return stack.length ? stack[stack.length - 1].get() : {}; }

  function modalOpen() { return !!doc.querySelector("[aria-modal='true']"); }

  function onKey(e) {
    var t = e.target && e.target.nodeType === 1 ? e.target : doc.activeElement;
    var action = shortcutFor(e, { editable: isEditable(t), inForm: !!(t && t.closest && t.closest("fieldset.ap-form-fields")), modal: modalOpen() });
    if (!action) return;
    if (action === "help") {
      if (!openMap) return;
      e.preventDefault();
      openMap();
      return;
    }
    var fn = current()[action];
    if (typeof fn !== "function") return; // not offered here: the browser keeps the key (Ctrl+S, a typed letter)
    e.preventDefault();
    fn();
  }
  doc.addEventListener("keydown", onKey);

  /** The map dialog, mounted once by the shell: "?" (or ⌘K's Pintasan keyboard) opens it; focus moves into it and
   *  back to where it was when it closes. */
  function ShortcutHost() {
    var os = useState(false), open = os[0], setOpen = os[1];
    var back = useRef(null), body = useRef(null);
    useEffect(function () {
      openMap = function () { back.current = doc.activeElement; setOpen(true); };
      return function () { openMap = null; };
    }, []);
    useEffect(function () {
      if (!open) return undefined;
      // move focus into the dialog so a screen reader announces it (its role, name and first row)
      var t = setTimeout(function () {
        var close = body.current && body.current.closest(".rk-dialog") && body.current.closest(".rk-dialog").querySelector("button");
        if (close) close.focus();
      }, 0);
      return function () { clearTimeout(t); };
    }, [open]);
    function close() {
      setOpen(false);
      var b = back.current;
      back.current = null;
      setTimeout(function () { if (b && b.focus && doc.contains(b)) b.focus(); }, 0);
    }
    if (!open) return null;
    var here = current();
    return h(R.Dialog, { title: T("Pintasan keyboard"), onClose: close, footer: [h(R.Button, { key: "c", variant: "primary", onClick: close }, T("Tutup"))] },
      h("div", { ref: body, className: "ap-keys" },
        h("p", { className: "ap-muted" }, T("Pintasan tidak berlaku saat kamu sedang mengetik di kolom isian, kecuali Simpan dan Ajukan di formulir.")),
        h("table", { className: "ap-keys-t" },
          h("thead", null, h("tr", null, h("th", { scope: "col" }, T("Tombol")), h("th", { scope: "col" }, T("Fungsi")), h("th", { scope: "col" }, T("Di")))),
          h("tbody", null, SHORTCUTS.map(function (s) {
            var off = s.action !== "help" && typeof here[s.action] !== "function";
            return h("tr", { key: s.action, className: off ? "off" : undefined },
              h("td", null, h("span", { className: "ap-keys-k", "aria-label": s.spoken }, s.keys.map(function (k, i) {
                return h(React.Fragment, { key: i }, i ? h("span", { "aria-hidden": "true" }, " + ") : null, h("kbd", { "aria-hidden": "true" }, k === "Ctrl" && isMac() ? "⌘" : k));
              }))),
              h("td", null, s.does, off ? h("span", { className: "ap-keys-off" }, T("Tidak tersedia di layar ini")) : null),
              h("td", null, s.where));
          })))));
  }
  function isMac() { return /Mac|iPhone|iPad|iPod/.test((global.navigator && global.navigator.platform) || ""); }

  RA.useShortcuts = useShortcuts;
  RA.ShortcutHost = ShortcutHost;
  RA.openShortcutMap = function () { if (openMap) openMap(); };
})(window);
