/* Rangka end-user app: the notifications panel of the top bar (contract 0066 §4.1, the 0065 slot).
 *
 * RangkaApp.useNotices({api, me, toast, navigate}) → {items, unread, open, setOpen, toggle, markAll, openItem, ready}: loads
 * GET /api/v1/notices (newest 50) when the person or the org changes, listens to the page's one event stream (events.js:
 * event notice, the item, sent to its recipient only) and polls every 60 s while the tab is visible and the stream is
 * not live, so a kernel that cannot stream (request-only: 409 realtime_poll) still updates. A `high` notice that arrives while the app is open shows a toast with "Lihat".
 *
 * RangkaApp.NoticePanel({state, settingsHref, settingsLabel, onClose}) — the panel under the bell: the newest 50 grouped by day,
 * "Tandai semua dibaca", each item a link to its `link`; "Belum ada notifikasi" when empty; a settings link at the
 * bottom (Pengaturan › Notifikasi, or the host's page when the host manages mail).
 *
 * Pure helpers (test/notices.test.js): noticeHref, dayKey, dayLabel, groupNotices, mergeNotice.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};

  /* ================================================================ pure helpers */

  var MONTHS = ["Januari", "Februari", "Maret", "April", "Mei", "Juni", "Juli", "Agustus", "September", "Oktober", "November", "Desember"];

  /** A notice link (/app/#/approvals) → the in-app hash (#/approvals); "" for anything else. */
  function noticeHref(link) {
    var s = String(link || "");
    if (s.indexOf("/app/#/") !== 0) return "";
    return s.slice(5);
  }

  function pad(n) { return (n < 10 ? "0" : "") + n; }

  /** The local day of an RFC 3339 time: YYYY-MM-DD. */
  function dayKey(at) {
    var d = new Date(at);
    if (isNaN(d.getTime())) return "";
    return d.getFullYear() + "-" + pad(d.getMonth() + 1) + "-" + pad(d.getDate());
  }

  /** "Hari ini", "Kemarin" or "3 November 2026" for a day key, seen from today (a Date). */
  function dayLabel(key, today) {
    var t = today || new Date();
    if (key === dayKey(t)) return T("Hari ini");
    var y = new Date(t.getFullYear(), t.getMonth(), t.getDate() - 1);
    if (key === dayKey(y)) return T("Kemarin");
    var m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(key || "");
    if (m && global.RangkaI18n) return global.RangkaI18n.date(key, true); // contract 0125 §6
    return m ? parseInt(m[3], 10) + " " + MONTHS[parseInt(m[2], 10) - 1] + " " + m[1] : "";
  }

  /** Items (newest first) → [{key, label, items}] per local day, in the same order. */
  function groupNotices(items, today) {
    var out = [];
    (items || []).forEach(function (it) {
      var k = dayKey(it.at);
      var g = out.length && out[out.length - 1].key === k ? out[out.length - 1] : null;
      if (!g) { g = { key: k, label: dayLabel(k, today), items: [] }; out.push(g); }
      g.items.push(it);
    });
    return out;
  }

  /** A notice from the stream into the list state {items, unread}: new ones go on top (at most 50); a known id is ignored. */
  function mergeNotice(state, item) {
    state = state || { items: [], unread: 0 };
    if (!item || !item.id || state.items.some(function (x) { return x.id === item.id; })) return state;
    return { items: [item].concat(state.items).slice(0, 50), unread: (state.unread || 0) + (item.read ? 0 : 1) };
  }

  RA.notices = { noticeHref: noticeHref, dayKey: dayKey, dayLabel: dayLabel, groupNotices: groupNotices, mergeNotice: mergeNotice };

  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useRef = React.useRef;

  /* ================================================================ state */

  function useNotices(p) {
    var api = p.api, me = p.me;
    var ss = useState({ items: [], unread: 0 }), st = ss[0], setSt = ss[1];
    var os = useState(false), open = os[0], setOpen = os[1];
    var rs = useState(false), ready = rs[0], setReady = rs[1];
    var known = useRef(null); // ids seen, so a poll toasts only what is new
    var cb = useRef(p);
    cb.current = p;
    var org = me && me.org, who = me && me.id;

    function shout(item) {
      if (!item || item.severity !== "high" || !cb.current.toast) return;
      var href = noticeHref(item.link);
      cb.current.toast("bad", item.title, item.text, href ? { action: "Lihat", onAction: function () { cb.current.navigate(href); } } : undefined);
    }

    function load() {
      if (!api.notices) return Promise.resolve();
      return api.notices({ limit: 50 }).then(function (r) {
        var items = (r && r.data) || [];
        if (known.current) items.forEach(function (it) { if (!known.current[it.id] && !it.read) shout(it); });
        known.current = {};
        items.forEach(function (it) { known.current[it.id] = true; });
        setSt({ items: items, unread: (r && r.unread) || 0 });
        setReady(true);
      }, function () { setReady(true); });
    }

    useEffect(function () {
      known.current = null;
      setSt({ items: [], unread: 0 });
      if (!who) return;
      load();
      // the page's one event stream (events.js), reopened for this person and organisation
      var bus = RA.events, off = null;
      if (bus) {
        bus.restart();
        off = bus.on("notice", function (item) {
          if (!item || (known.current && known.current[item.id])) return;
          if (known.current) known.current[item.id] = true;
          setSt(function (s) { return mergeNotice(s, item); });
          shout(item);
        });
      }
      // polling only while there is no live stream (a request-only kernel answers the stream 409 realtime_poll)
      var timer = global.setInterval(function () {
        if (global.document.visibilityState !== "hidden" && !(bus && bus.state() === "live")) load();
      }, 60000);
      function vis() { if (global.document.visibilityState === "visible") load(); }
      global.document.addEventListener("visibilitychange", vis);
      return function () {
        if (off) off();
        global.clearInterval(timer);
        global.document.removeEventListener("visibilitychange", vis);
      };
    }, [who, org]);

    function markAll() {
      setSt(function (s) { return { items: s.items.map(function (x) { return Object.assign({}, x, { read: true }); }), unread: 0 }; });
      return api.readNotices ? api.readNotices([]).then(null, function () {}) : Promise.resolve();
    }
    function openItem(item) {
      if (item && !item.read) {
        setSt(function (s) {
          return { items: s.items.map(function (x) { return x.id === item.id ? Object.assign({}, x, { read: true }) : x; }), unread: Math.max(0, s.unread - 1) };
        });
        if (api.readNotices) api.readNotices([item.id]).then(null, function () {});
      }
      setOpen(false);
      var href = noticeHref(item && item.link);
      if (href) cb.current.navigate(href);
    }
    return { items: st.items, unread: st.unread, open: open, setOpen: setOpen, toggle: function () { setOpen(!open); if (!open) load(); },
      markAll: markAll, openItem: openItem, ready: ready, reload: load };
  }

  /* ================================================================ the panel */

  var ICON = { high: "warning", warn: "bell", info: "bell" };

  function NoticePanel(p) {
    var n = p.state, ref = useRef(null);
    useEffect(function () {
      function down(e) {
        if (ref.current && !ref.current.contains(e.target) && !(e.target.closest && e.target.closest(".ap-bell, .rk-topnav-bell"))) p.onClose();
      }
      function key(e) { if (e.key === "Escape") p.onClose(); }
      global.document.addEventListener("mousedown", down);
      global.document.addEventListener("keydown", key);
      return function () { global.document.removeEventListener("mousedown", down); global.document.removeEventListener("keydown", key); };
    }, []);
    var groups = groupNotices(n.items);
    return h("section", { ref: ref, className: "ap-notices", role: "dialog", "aria-label": T("Notifikasi") },
      h("header", { className: "ap-notices-head" },
        h("b", null, T("Notifikasi")),
        n.unread > 0 ? h("button", { type: "button", className: "ap-notices-all", onClick: n.markAll }, T("Tandai semua dibaca")) : null),
      h("div", { className: "ap-notices-body" },
        !n.items.length ? h("p", { className: "ap-notices-empty" }, n.ready ? T("Belum ada notifikasi") : T("Memuat…"))
          : groups.map(function (g) {
            return h("div", { key: g.key, className: "ap-notices-day" },
              h("p", { className: "ap-notices-dl" }, g.label),
              h("ul", null, g.items.map(function (it) {
                var href = noticeHref(it.link);
                return h("li", { key: it.id },
                  h("a", { href: href || "#", className: "ap-notice " + (it.read ? "is-read" : "is-unread") + " sev-" + (it.severity || "info"),
                    onClick: function (e) { e.preventDefault(); n.openItem(it); } },
                    h(R.Icon, { name: ICON[it.severity] || "bell" }),
                    h("span", { className: "ap-notice-t" }, h("b", null, it.title), it.text ? h("span", null, it.text) : null),
                    it.read ? null : h("i", { className: "ap-notice-dot", "aria-label": T("Belum dibaca") })));
              })));
          })),
      p.settingsHref ? h("footer", { className: "ap-notices-foot" },
        h("a", { href: p.settingsHref, target: /^https?:/.test(p.settingsHref) ? "_blank" : undefined, rel: "noopener", onClick: function () { p.onClose(); } }, p.settingsLabel || T("Atur notifikasi"))) : null);
  }

  /* ================================================================ Pengaturan › Notifikasi */

  /** #/pengaturan/notifikasi: per kind, whether the person gets it by email (GET/PUT /api/v1/notices/prefs). With a host
   *  (managed_by host) the host keeps the choices and the page says so; without any mail the page says notices stay in
   *  the app. Every notice always reaches the inbox. */
  function NoticePrefsPage() {
    var ctx = React.useContext(RA.Ctx), api = ctx.api;
    var ls = useState({ loading: true, data: null, error: null }), s = ls[0], set = ls[1];
    useEffect(function () {
      var live = true;
      api.noticePrefs().then(function (d) { if (live) set({ loading: false, data: d, error: null }); }, function (e) { if (live) set({ loading: false, data: null, error: e }); });
      return function () { live = false; };
    }, []);
    function save(kind, on) {
      var body = {};
      body[kind] = on;
      api.setNoticePrefs(body).then(function (d) { set({ loading: false, data: d, error: null }); ctx.toast("ok", T("Pilihan notifikasi disimpan")); },
        function (e) { ctx.toast("bad", T("Tidak bisa menyimpan"), (e && e.message) || ""); });
    }
    var ps = useState(null), push = ps[0], setPush = ps[1]; // GET /api/v1/me/push: the person's devices
    useEffect(function () {
      var live = true;
      if (api.pushInfo) api.pushInfo().then(function (x) { if (live) setPush(x); }, function () {});
      return function () { live = false; };
    }, []);
    function removeDevice(id) {
      api.pushDelete(id).then(function () {
        setPush(Object.assign({}, push, { devices: (push.devices || []).filter(function (x) { return x.id !== id; }) }));
        ctx.toast("ok", T("Perangkat dihapus"), T("Notifikasi push tidak lagi dikirim ke perangkat itu."));
      }, function (e) { ctx.toast("bad", T("Tidak bisa menghapus"), (e && e.message) || ""); });
    }
    var d = s.data || { mail: {}, kinds: [] }, mail = d.mail || {};
    var note = mail.managed_by === "host" ? T("Email notifikasi dikirim dan diatur oleh layanan yang menjalankan usaha ini. Semua notifikasi tetap muncul di lonceng aplikasi.")
      : !mail.available ? T("Email belum disiapkan untuk usaha ini, jadi notifikasi hanya muncul di lonceng aplikasi.")
      : T("Pilih notifikasi yang juga dikirim ke emailmu. Semua notifikasi tetap muncul di lonceng aplikasi.");
    return h("div", { className: "ap-page ap-notice-prefs" },
      h(R.PageHeader, { title: T("Notifikasi"), subTitle: T("Pilihan notifikasimu sendiri") }),
      s.loading ? h(R.Spinner, null) : s.error ? h(R.Alert, { tone: "bad", title: T("Tidak bisa memuat pilihan notifikasi") }, (s.error && s.error.message) || "") :
      h("section", { className: "ap-card" },
        h("p", { className: "ap-notice-prefs-note" }, note),
        mail.available && mail.managed_by !== "host" ? d.kinds.map(function (k) {
          return h(R.Switch, { key: k.kind, label: k.label || k.kind, description: T("Kirim ke email"), checked: !!k.mail, onChange: function (on) { save(k.kind, on); } });
        }) : null),
      push && push.devices && push.devices.length ? h("section", { className: "ap-card ap-push-devices" },
        h("h3", null, T("Perangkat untuk notifikasi push")),
        h("p", { className: "ap-notice-prefs-note" }, T("Notifikasi push dikirim ke perangkat ini. Hapus perangkat yang tidak kamu kenal atau tidak kamu pakai lagi.")),
        push.devices.map(function (x) { return h(PushDeviceRow, { key: x.id, device: x, onRemove: removeDevice }); })) : null);
  }

  /** One device of the person (label, where it came from, last delivery) with "Hapus". */
  function PushDeviceRow(p) {
    var x = p.device, when = x.last_used_at || x.created_at;
    var day = global.RangkaAppAPI && global.RangkaAppAPI.tanggal ? global.RangkaAppAPI.tanggal(when) : String(when || "").slice(0, 10);
    var what = x.kind === "fcm" ? "Aplikasi " + (x.platform || "") : x.host || T("Browser");
    return h("div", { className: "ap-push-device" },
      h("div", null, h("b", null, x.label || what), h("div", { className: "ap-notice-prefs-note" },
        what + (x.last_used_at ? " · terakhir terkirim " : " · didaftarkan ") + day + (x.failing ? " · gagal terkirim" : ""))),
      h(R.Button, { variant: "quiet", onClick: function () { p.onRemove(x.id); } }, T("Hapus")));
  }

  RA.NoticePrefsPage = NoticePrefsPage;
  RA.useNotices = useNotices;
  RA.NoticePanel = NoticePanel;
})(typeof window !== "undefined" ? window : this);
