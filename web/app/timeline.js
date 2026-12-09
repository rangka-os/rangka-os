/* Rangka end-user app: the Linimasa tab of a saved record (contract 0105 §7).
 *
 * RangkaApp.RecordTimeline({ctx, model, name, rev, onRenamed}) — everything that happened to the record, newest first,
 * from GET /api/v1/r/<model>/<name>/timeline: changes (field old → new, as Riwayat shows them), submits, cancels and
 * status changes, comments, approval requests and decisions, attachments, and the viewer's own notices about it. The
 * kernel already filtered every entry by its own rule (hidden fields, the viewer's inbox only), so nothing here hides
 * or reveals anything. "Muat lebih lama" loads the next page; a page can be empty with next (the server stopped at its
 * read bound), which shows only that button.
 *
 * Live: while the tab is open it listens on the page's one event stream (events.js: record, approval and timeline events
 * of this record, and the viewer's notices) and reloads the newest page, merging it in; new entries are marked and
 * announced. A record event whose `was` is this name (a submit numbered the draft) calls onRenamed(newName). While the
 * stream is not live (request-only kernels answer it 409 realtime_poll, old browsers) it reloads every 60 s while the
 * page is visible. rev changes after every save, which reloads too. A "Muat lebih lama" whose cursor the kernel
 * refuses (400) starts over at the newest page.
 *
 * Pure helpers (test/timeline.test.js): timelineMerge, timelineHead, timelineSize, timelineMatch, timelineView.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};
  var API = global.RangkaAppAPI;

  function L(v) { return RA.L ? RA.L(v) : (v && typeof v === "object" ? v.id || v.en || "" : v == null ? "" : String(v)); }

  /* ================================================================ pure helpers */

  /** The newest page merged into the loaded list: the page first (server order), then the loaded entries it does not
   *  hold. When the page has next and shares nothing with the list, the list is too far behind: the page replaces it.
   *  fresh lists the ids the page brought that the list did not have. */
  function timelineMerge(cur, page) {
    var head = (page && page.data) || [];
    var items = (cur && cur.items) || [];
    var have = {}, inHead = {}, fresh = [];
    items.forEach(function (x) { have[x.id] = true; });
    head.forEach(function (x) { inHead[x.id] = true; if (!have[x.id]) fresh.push(x.id); });
    var overlap = head.some(function (x) { return have[x.id]; });
    if (!cur || cur.items == null || (page && page.next && !overlap && items.length)) {
      return { items: head, next: (page && page.next) || null, fresh: cur && cur.items ? fresh : [] };
    }
    return { items: head.concat(items.filter(function (x) { return !inHead[x.id]; })), next: items.length ? cur.next : (page.next || null), fresh: fresh };
  }

  /** What an entry says, as {icon, tone, who, action, extra}: who did it and what, in Indonesian. */
  function timelineHead(e, flows) {
    e = e || {};
    var v = e.version, who = v && RA.historyWho ? RA.historyWho(v) : (v && v.actor) || "";
    switch (e.kind) {
      case "status":
        var st = e.status || {};
        if (st.op === "submitted") return { icon: "success", tone: "good", who: who, action: "mengajukan dokumen ini" };
        if (st.op === "cancelled") return { icon: "undo", tone: "bad", who: who, action: "membatalkan dokumen ini" };
        return { icon: "switch", tone: "info", who: who, action: "mengubah status" };
      case "version":
        return { icon: "edit", tone: "", who: who, action: RA.historyAction ? RA.historyAction(v && v.op, v) : "mengubah", via: v && RA.historyVia ? RA.historyVia(v, flows) : [] };
      case "comment":
        var c = e.comment || {};
        return { icon: "send", tone: "", who: (c.author && c.author.name) || "", action: c.deleted ? T("berkomentar (dihapus)") : "berkomentar", assistant: c.author && c.author.kind === "assistant" };
      case "approval":
        var a = e.approval || {}, label = a.label || a.policy || "persetujuan";
        if (a.event === "approved") return { icon: "check", tone: "good", who: a.by, action: "menyetujui", extra: label };
        if (a.event === "rejected") return { icon: "close", tone: "bad", who: a.by, action: "menolak", extra: label };
        return { icon: "time", tone: "warn", who: a.by, action: "meminta persetujuan", extra: label, void: a.state === "void" };
      case "attachment":
        return { icon: "attach", tone: "", who: (e.attachment && e.attachment.by) || "", action: "melampirkan file" };
      case "notice":
        return { icon: "bell", tone: "info", who: "", action: "Notifikasi untukmu" };
    }
    return { icon: "info", tone: "", who: "", action: "" };
  }

  /** A file size: "820 B", "12 KB", "3,4 MB". */
  function timelineSize(n) {
    n = Number(n) || 0;
    if (n < 1024) return n + " B";
    if (n < 1024 * 1024) return Math.round(n / 1024) + " KB";
    return (Math.round(n / 104857.6) / 10).toString().replace(".", ",") + " MB";
  }

  /** What an event-stream event means for the timeline of model/name: "reload", {renamed: name}, or "" (not ours). */
  function timelineMatch(type, data, model, name) {
    data = data || {};
    if (type === "notice") return "reload"; // the viewer's own notice: it may be about this record
    if (data.model !== model) return "";
    if (type === "record" && data.was && data.was === name && data.name) return { renamed: data.name };
    if ((type === "record" || type === "approval" || type === "timeline") && data.name === name) return "reload";
    return "";
  }

  /** What the tab shows for a loaded list: "list", "more" (nothing visible on this page but next), "empty", "loading". */
  function timelineView(items, next) {
    if (!items) return "loading";
    if (items.length) return "list";
    return next ? "more" : "empty";
  }

  RA.timelineMerge = timelineMerge;
  RA.timelineHead = timelineHead;
  RA.timelineSize = timelineSize;
  RA.timelineMatch = timelineMatch;
  RA.timelineView = timelineView;

  /* ================================================================ the tab */

  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useRef = React.useRef;

  function timelineError(e) {
    e = e || {};
    if (e.status === 0) return T("Tidak bisa terhubung ke server. Coba lagi.");
    if (e.status === 403) return T("Kamu tidak punya akses ke linimasa catatan ini.");
    if (e.status === 404) return T("Catatannya sudah tidak ada.");
    return e.message || T("Linimasa tidak bisa dimuat");
  }

  function Lines(p) {
    var e = RA.historyEntries ? RA.historyEntries(p.v, p.models, p.model) : { fields: [], rows: [] };
    if (!e.fields.length && !e.rows.length) return null;
    function line(x, i) {
      return h("li", { key: i, className: "ap-hist-line" },
        h("span", { className: "ap-hist-label" }, x.label),
        x.changed ? h("span", { className: "ap-hist-muted" }, T("diubah (nilai tidak disimpan)"))
          : h("span", { className: "ap-hist-val" },
            "from" in x ? h(React.Fragment, null, h("s", null, x.from), h("span", { "aria-hidden": "true" }, " → "), h("span", { className: "rk-sr" }, " menjadi ")) : null,
            h("b", null, x.to)));
    }
    return h(React.Fragment, null,
      e.fields.length ? h("ul", { className: "ap-hist-lines" }, e.fields.map(line)) : null,
      e.rows.map(function (r, i) {
        return h("div", { key: "r" + i, className: "ap-hist-row" },
          h("div", { className: "ap-hist-rowtitle" }, r.title),
          (r.fields || r.values || []).length ? h("ul", { className: "ap-hist-lines" }, (r.fields || r.values).map(line)) : null);
      }));
  }

  function statusText(p, e) {
    var st = e.status || {};
    if (st.op !== "changed") return null;
    var f = null, mm = (p.models || {})[p.model];
    if (mm) f = (mm.fields || []).filter(function (x) { return x.name === st.field; })[0] || null;
    var txt = RA.historyText || function (_, v) { return String(v); };
    return h("p", { className: "ap-tl-text" }, st.from !== undefined ? h(React.Fragment, null, h("s", null, txt(f, st.from)), " → ") : null, h("b", null, txt(f, st.to)));
  }

  function Body(p) {
    var e = p.e;
    switch (e.kind) {
      case "version":
        return h(Lines, { v: e.version, models: p.models, model: p.model });
      case "status":
        return statusText(p, e);
      case "comment":
        var c = e.comment || {};
        if (c.deleted) return h("p", { className: "ap-muted ap-tl-text" }, T("Komentar ini dihapus"));
        return RA.CommentBody ? h(RA.CommentBody, { body: c.body }) : h("p", { className: "ap-tl-text" }, c.body);
      case "approval":
        var a = e.approval || {};
        return a.reason ? h("p", { className: "ap-tl-text" }, "Alasan: " + a.reason) : null;
      case "attachment":
        var f = e.attachment || {};
        return h("p", { className: "ap-tl-text" }, h("a", { href: f.url, target: "_blank", rel: "noopener" }, f.filename), h("span", { className: "ap-muted" }, " · " + timelineSize(f.size)));
      case "notice":
        var n = e.notice || {};
        return h("div", { className: "ap-tl-text" }, h("b", null, n.title), n.text ? h("p", { className: "ap-muted" }, n.text) : null,
          n.mail === "sent" ? h("p", { className: "ap-muted" }, T("Juga dikirim ke emailmu")) : n.mail === "failed" ? h("p", { className: "ap-muted" }, T("Email ke kamu gagal dikirim")) : null);
    }
    return null;
  }

  function Item(p) {
    var e = p.e, hd = timelineHead(e, p.flows);
    var time = RA.historyTime ? RA.historyTime(e.at) : e.at;
    return h("li", { className: "ap-tl-item" + (p.fresh ? " is-new" : ""), "data-kind": e.kind, "data-id": e.id },
      h("span", { className: "ap-tl-dot" + (hd.tone ? " t-" + hd.tone : ""), "aria-hidden": "true" }, h(R.Icon, { name: hd.icon })),
      h("div", { className: "ap-tl-main" },
        h("div", { className: "ap-tl-head" },
          hd.who ? h("b", null, hd.who) : null, hd.who ? " " : null, hd.action,
          hd.extra ? h("span", { className: "ap-tl-extra" }, " · " + hd.extra) : null,
          hd.assistant ? h("span", { className: "ap-cm-badge" }, T("Asisten")) : null,
          hd["void"] ? h("span", { className: "ap-tl-void" }, T("dibatalkan karena dokumen diubah")) : null,
          h("span", { className: "ap-hist-meta" }, " · ", h("time", { dateTime: e.at }, time), hd.via && hd.via.length ? " · " + hd.via.join(" · ") : "")),
        h(Body, { e: e, models: p.models, model: p.model })));
  }

  function RecordTimeline(p) {
    var ctx = p.ctx;
    var ss = useState({ items: null, next: null, error: null, busy: false, fresh: {} }), s = ss[0], setS = ss[1];
    var said = useState(""), announce = said[0], setAnnounce = said[1];
    var cb = useRef(p);
    cb.current = p;
    function load(before) {
      setS(function (cur) { return Object.assign({}, cur, { busy: true, error: null }); });
      return ctx.api.timeline(p.model, p.name, before).then(function (r) {
        setS(function (cur) {
          var items = before ? (cur.items || []).concat(r.data || []) : r.data || [];
          return { items: items, next: r.next || null, error: null, busy: false, fresh: {} };
        });
      }, function (e) {
        // a cursor the kernel no longer takes (a restore changed its key): start over at the newest page
        if (before && e && e.status === 400) return load(null);
        setS(function (cur) { return Object.assign({}, cur, { busy: false, error: timelineError(e) }); });
      });
    }
    // the newest page merged in; a live reload that fails (the record was just renamed) says nothing
    function refresh() {
      return ctx.api.timeline(p.model, p.name, null).then(function (r) {
        setS(function (cur) {
          var m = timelineMerge(cur, r), fresh = {};
          m.fresh.forEach(function (id) { fresh[id] = true; });
          if (m.fresh.length) setAnnounce(m.fresh.length === 1 ? "1 entri baru di linimasa" : m.fresh.length + " entri baru di linimasa");
          return { items: m.items, next: m.next, error: null, busy: false, fresh: fresh };
        });
      }, function () {});
    }
    useEffect(function () { load(null); }, [p.model, p.name, p.rev]);
    useEffect(function () {
      var timer = null, bus = RA.events, offs = [];
      function soon() { if (timer) return; timer = global.setTimeout(function () { timer = null; refresh(); }, 250); }
      function live() { return !!bus && bus.state() === "live"; }
      if (bus) {
        // the page's one stream (events.js), never a second one: filtered here by model and name
        ["record", "approval", "timeline", "notice"].forEach(function (t) {
          offs.push(bus.on(t, function (data) {
            var what = timelineMatch(t, data, p.model, p.name);
            if (what && what.renamed) { if (cb.current.onRenamed) cb.current.onRenamed(what.renamed); return; }
            if (what === "reload") soon();
          }));
        });
        // back to live after a gap: what came meanwhile was not streamed
        var was = bus.state();
        offs.push(bus.onState(function (st) { if (st === "live" && was !== "live") soon(); was = st; }));
      }
      // polling only while there is no live stream (request-only kernels, a stream the browser gave up)
      var poll = global.setInterval(function () { if (global.document.visibilityState !== "hidden" && !live()) refresh(); }, 60000);
      function vis() { if (global.document.visibilityState === "visible") refresh(); }
      global.document.addEventListener("visibilitychange", vis);
      return function () {
        offs.forEach(function (f) { f(); });
        if (timer) global.clearTimeout(timer);
        global.clearInterval(poll);
        global.document.removeEventListener("visibilitychange", vis);
      };
    }, [p.model, p.name]);

    var models = (ctx.meta && ctx.meta.models) || {}, flows = ctx.meta && ctx.meta.flows;
    var live = h("span", { className: "rk-sr", role: "status", "aria-live": "polite" }, announce);
    if (s.items === null && !s.error) return h("div", { className: "ap-tl" }, h(R.Skeleton, { lines: 4 }), h("span", { className: "rk-sr", role: "status" }, T("Memuat linimasa…")));
    var view = timelineView(s.items, s.next);
    return h("section", { className: "ap-tl", "aria-label": T("Linimasa") },
      live,
      s.error ? h(R.Alert, { tone: "bad", title: s.error }, h(R.Button, { size: "sm", onClick: function () { load(null); } }, T("Coba lagi"))) : null,
      view === "empty" ? h(R.EmptyState, { title: T("Belum ada apa-apa di linimasa.") },
        T("Perubahan, komentar, persetujuan, lampiran, dan notifikasimu tentang catatan ini muncul di sini, yang terbaru di atas.")) : null,
      view === "more" ? h("p", { className: "ap-hist-muted" }, T("Belum ada yang bisa kamu lihat di bagian ini.")) : null,
      s.items && s.items.length ? h("ol", { className: "ap-tl-list" }, s.items.map(function (e) {
        return h(Item, { key: e.id, e: e, models: models, model: p.model, flows: flows, fresh: !!s.fresh[e.id] });
      })) : null,
      s.next ? h("div", { className: "ap-hist-more" }, h(R.Button, { variant: "quiet", disabled: s.busy, onClick: function () { load(s.next); } }, s.busy ? T("Memuat…") : T("Muat lebih lama"))) : null);
  }

  RA.RecordTimeline = RecordTimeline;
})(window);
