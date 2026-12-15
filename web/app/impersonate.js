/* Rangka end-user app: Lihat sebagai (impersonation for support, contract 0152).
 *
 * RA.ImpersonationBanner: while /auth/me answers `impersonation`, a bar on every page says whose view this is, whether
 * it is read only, when it ends, and has "Selesai" (DELETE /api/v1/impersonation). It reloads the app when the time is
 * up, so the next page is the owner's own again (or the sign-in screen, for a support session).
 *
 * RA.ImpersonateDialog: from Pengaturan → Tim, the owner picks a member (never an owner, never themselves), writes why,
 * picks how long (15 to 120 minutes) and, only when ticked, lets changes be saved in the member's name. The kernel
 * tells the member and audits everything (POST /api/v1/impersonations).
 *
 * RA.SupportAccessCard (Tim): the owner gives the host's support team access for a while (POST /api/v1/support-grants),
 * sees active views (GET /api/v1/impersonations?active=true) and ends them or revokes the access.
 *
 * RA.MyImpersonationsCard (Keamanan): who viewed the app as you (GET /api/v1/me/impersonations).
 *
 * RA.SupportSignInPage #/masuk/dukungan?k=<code>: the support person's browser trades the one-time code for its
 * session (POST /auth/impersonation), then the app opens as the member with the banner.
 *
 * Pure helpers (test/impersonate.test.js): impReadOnly, impMinutesLeft, impBannerText, impStartBody, impCanStart,
 * supportCode, grantBody, impWhen, impEndLabel.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); }

  var RA = global.RangkaApp = global.RangkaApp || {};

  /* ================================================================ pure helpers */

  /** True while the session views as a member without writes: the app then hides its save buttons. */
  function impReadOnly(me) { return !!(me && me.impersonation && !me.impersonation.writes); }

  /** Whole minutes until im ends (0 when it already has); now in ms. */
  function impMinutesLeft(im, now) {
    var end = im && Date.parse(im.expires_at);
    if (!end || isNaN(end)) return 0;
    return Math.max(0, Math.ceil((end - now) / 60000));
  }

  function two(n) { return (n < 10 ? "0" : "") + n; }
  /** "14.30": the local time an instant falls on. */
  function impWhen(iso) {
    var d = new Date(iso);
    if (isNaN(d.getTime())) return "";
    return two(d.getHours()) + "." + two(d.getMinutes());
  }

  /** The banner's words for the person at the keyboard. */
  function impBannerText(me, now) {
    var im = me && me.impersonation;
    if (!im) return "";
    var who = (me.name && me.name !== me.email ? me.name : "") || im.user_name || im.user_email || me.email || "";
    var left = impMinutesLeft(im, now);
    return T("Kamu melihat sebagai {who}", { who: who }) + " · " + (im.writes ? T("perubahan disimpan atas namanya") : T("hanya baca")) + " · " +
      (left > 0 ? T("berakhir {at} ({n} menit lagi)", { at: impWhen(im.expires_at), n: left }) : T("waktunya habis"));
  }

  /** The POST /api/v1/impersonations body from the dialog. */
  function impStartBody(member, form) {
    form = form || {};
    var minutes = parseInt(form.minutes, 10);
    return { user_id: member && member.user_id, reason: String(form.reason || "").trim(), minutes: minutes > 0 ? minutes : 30, writes: form.writes === true };
  }

  /** Whether the owner may start viewing as m: a member who is not an owner and not the owner themselves, while the
   *  owner is not viewing as someone already. */
  function impCanStart(m, me) {
    if (!m || !me || me.impersonation) return false;
    if (m.role === "owner") return false;
    if (me.id !== undefined && me.id !== null && String(m.user_id) === String(me.id)) return false;
    return m.access !== "removed" && m.access !== "none";
  }

  /** The k= code of "#/masuk/dukungan?k=<code>", or "". */
  function supportCode(hash) {
    var q = String(hash || "").split("?").slice(1).join("?"), out = "";
    q.split("&").forEach(function (kv) {
      var i = kv.indexOf("=");
      if (i > 0 && kv.slice(0, i) === "k") { try { out = decodeURIComponent(kv.slice(i + 1)); } catch (e) { out = kv.slice(i + 1); } }
    });
    return out;
  }

  /** The POST /api/v1/support-grants body. */
  function grantBody(form) {
    form = form || {};
    var hours = parseInt(form.hours, 10);
    return { hours: hours > 0 ? hours : 24, writes: form.writes === true, note: String(form.note || "").trim() };
  }

  var END_LABELS = { ended: T("Diakhiri"), expired: T("Waktunya habis"), signed_out: T("Keluar"), member_changed: T("Anggota berubah"), grant_revoked: T("Akses dicabut") };
  /** The word for an impersonation's end reason. */
  function impEndLabel(reason) { return END_LABELS[reason] || reason || ""; }

  RA.impReadOnly = impReadOnly;
  RA.impMinutesLeft = impMinutesLeft;
  RA.impWhen = impWhen;
  RA.impBannerText = impBannerText;
  RA.impStartBody = impStartBody;
  RA.impCanStart = impCanStart;
  RA.supportCode = supportCode;
  RA.grantBody = grantBody;
  RA.impEndLabel = impEndLabel;

  /* ================================================================ UI */

  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect;

  function errText(e) { return (e && e.message) || T("Permintaan gagal. Coba lagi."); }
  function reloadHome() {
    global.location.hash = "#/";
    global.location.reload();
  }
  function dateTime(iso) {
    var d = new Date(iso);
    if (isNaN(d.getTime())) return "";
    return d.toLocaleDateString(global.RangkaI18n && global.RangkaI18n.language() === "en" ? "en-GB" : "id-ID", { day: "numeric", month: "short" }) + " " + impWhen(iso);
  }

  /** The bar on every page while viewing as a member. p.me, p.api. */
  RA.ImpersonationBanner = function ImpersonationBanner(p) {
    var ns = useState(Date.now()), now = ns[0], setNow = ns[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var im = p.me && p.me.impersonation;
    useEffect(function () {
      if (!im) return undefined;
      var t = global.setInterval(function () {
        var n = Date.now();
        setNow(n);
        if (impMinutesLeft(im, n) === 0) reloadHome(); // over: the kernel answers as the owner (or signs support out)
      }, 30000);
      return function () { global.clearInterval(t); };
    }, [im && im.id]);
    if (!im) return null;
    function end() {
      if (busy) return;
      setBusy(true);
      p.api.impersonationEnd().then(reloadHome, function () { setBusy(false); reloadHome(); });
    }
    return h("div", { className: "ap-imp-banner" + (im.writes ? " writes" : ""), role: "status" },
      h(R.Icon, { name: "eye" }),
      h("span", { className: "ap-imp-banner-t" }, impBannerText(p.me, now)),
      h(R.Button, { size: "sm", loading: busy, disabled: busy, onClick: end }, T("Selesai")));
  };

  /** Start viewing as p.member. p.ctx, p.onClose. */
  RA.ImpersonateDialog = function ImpersonateDialog(p) {
    var m = p.member, who = m.full_name || m.email;
    var rs = useState(""), reason = rs[0], setReason = rs[1];
    var ms = useState("30"), minutes = ms[0], setMinutes = ms[1];
    var ws = useState(false), writes = ws[0], setWrites = ws[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    function go(e) {
      if (e) e.preventDefault();
      if (busy) return;
      var body = impStartBody(m, { reason: reason, minutes: minutes, writes: writes });
      if (!body.reason) { setErr(T("Tulis alasannya dulu.")); return; }
      setBusy(true); setErr(null);
      p.ctx.api.impersonationStart(body).then(reloadHome, function (x) { setBusy(false); setErr(errText(x)); });
    }
    return h(R.Dialog, { title: T("Lihat sebagai {who}", { who: who }), className: "ap-team-dialog", onClose: function () { if (!busy) p.onClose(); }, footer: [
      h(R.Button, { key: "c", variant: "quiet", disabled: busy, onClick: p.onClose }, T("Batal")),
      h(R.Button, { key: "o", variant: writes ? "danger" : "primary", loading: busy, disabled: busy, onClick: go }, T("Mulai lihat sebagai"))] },
      h("form", { className: "ap-team-form", onSubmit: go, noValidate: true },
        err ? h(R.Alert, { tone: "bad", title: err }) : null,
        h("p", { className: "ap-muted" }, T("Kamu melihat aplikasi persis seperti yang dia lihat, dengan haknya saja. Dia diberi tahu, dan semuanya dicatat di log audit.")),
        h(R.Textarea, { id: "ap-imp-reason", label: T("Alasan"), value: reason, required: true, maxLength: 500, disabled: busy, autoFocus: true, rows: 3,
          hint: T("Misalnya: dia tidak melihat tombol Ajukan."), onChange: function (e) { setReason(e.target.value); } }),
        h(R.NativeSelect, { id: "ap-imp-minutes", label: T("Lama"), value: minutes, disabled: busy, onChange: function (e) { setMinutes(e.target.value); },
          options: [{ value: "15", label: T("15 menit") }, { value: "30", label: T("30 menit") }, { value: "60", label: T("1 jam") }, { value: "120", label: T("2 jam") }] }),
        h(R.Checkbox, { id: "ap-imp-writes", label: T("Boleh menyimpan perubahan atas namanya"), checked: writes, disabled: busy, onChange: function (e) { setWrites(e.target.checked); },
          hint: T("Biarkan kosong untuk hanya melihat. Kalau dicentang, setiap perubahan tercatat atas namanya dan namamu.") }),
        h("button", { type: "submit", style: { display: "none" }, tabIndex: -1, "aria-hidden": "true" })));
  };

  function GrantDialog(p) {
    var hs = useState("24"), hours = hs[0], setHours = hs[1];
    var ws = useState(false), writes = ws[0], setWrites = ws[1];
    var ns = useState(""), note = ns[0], setNote = ns[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    function go(e) {
      if (e) e.preventDefault();
      if (busy) return;
      setBusy(true); setErr(null);
      p.api.supportGrantCreate(grantBody({ hours: hours, writes: writes, note: note })).then(function () { setBusy(false); p.onDone(); }, function (x) { setBusy(false); setErr(errText(x)); });
    }
    return h(R.Dialog, { title: T("Beri akses dukungan"), className: "ap-team-dialog", onClose: function () { if (!busy) p.onClose(); }, footer: [
      h(R.Button, { key: "c", variant: "quiet", disabled: busy, onClick: p.onClose }, T("Batal")),
      h(R.Button, { key: "o", variant: "primary", loading: busy, disabled: busy, onClick: go }, T("Beri akses"))] },
      h("form", { className: "ap-team-form", onSubmit: go, noValidate: true },
        err ? h(R.Alert, { tone: "bad", title: err }) : null,
        h("p", { className: "ap-muted" }, T("Tim dukungan bisa melihat aplikasi sebagai anggota yang bukan pemilik selama akses ini berlaku. Anggotanya diberi tahu, kamu juga, dan semuanya dicatat di log audit.")),
        h(R.NativeSelect, { id: "ap-grant-hours", label: T("Berlaku"), value: hours, disabled: busy, onChange: function (e) { setHours(e.target.value); },
          options: [{ value: "1", label: T("1 jam") }, { value: "24", label: T("1 hari") }, { value: "72", label: T("3 hari") }, { value: "168", label: T("7 hari") }] }),
        h(R.Checkbox, { id: "ap-grant-writes", label: T("Boleh menyimpan perubahan atas nama anggota"), checked: writes, disabled: busy, onChange: function (e) { setWrites(e.target.checked); },
          hint: T("Biarkan kosong supaya tim dukungan hanya melihat.") }),
        h(R.Field, { id: "ap-grant-note", label: T("Catatan (tidak wajib)"), value: note, maxLength: 500, disabled: busy, hint: T("Misalnya nomor tiket dukungan."),
          onChange: function (e) { setNote(e.target.value); } }),
        h("button", { type: "submit", style: { display: "none" }, tabIndex: -1, "aria-hidden": "true" })));
  }

  /** Tim: support access and the views open now. p.ctx. */
  RA.SupportAccessCard = function SupportAccessCard(p) {
    var api = p.ctx.api;
    var ss = useState({ loading: true, grants: [], active: [], error: null }), s = ss[0], set = ss[1];
    var ns = useState(0), nonce = ns[0], setNonce = ns[1];
    var ds = useState(false), dialog = ds[0], setDialog = ds[1];
    var bs = useState(""), busy = bs[0], setBusy = bs[1];
    useEffect(function () {
      var live = true;
      Promise.all([api.supportGrants(), api.impersonations({ active: true })]).then(function (rs) {
        if (live) set({ loading: false, grants: (rs[0] && rs[0].data) || [], host: !!(rs[0] && rs[0].host), active: (rs[1] && rs[1].data) || [], error: null });
      }, function (e) { if (live) set({ loading: false, grants: [], active: [], error: e }); });
      return function () { live = false; };
    }, [nonce]);
    function reload() { setNonce(nonce + 1); }
    function act(key, pr, done) {
      if (busy) return;
      setBusy(key);
      pr().then(function () { setBusy(""); reload(); p.ctx.toast("ok", done); }, function (e) { setBusy(""); p.ctx.toast("bad", T("Tidak bisa menyimpan"), errText(e)); });
    }
    if (s.error && (s.error.status === 404 || s.error.status === 403)) return null; // an older kernel, or not the owner
    var grants = s.grants.filter(function (g) { return g.active; });
    var body;
    if (s.loading) body = h(R.Skeleton, { lines: 2 });
    else if (s.error) body = h(R.Alert, { tone: "bad", title: T("Akses dukungan tidak bisa dimuat") }, errText(s.error));
    else body = h(React.Fragment, null,
      grants.length ? h("ul", { className: "ap-imp-list" }, grants.map(function (g) {
        return h("li", { key: g.id },
          h("div", null, h("b", null, g.writes ? T("Boleh mengubah") : T("Hanya melihat")), " · ", T("sampai {when}", { when: dateTime(g.expires_at) }),
            g.note ? h("span", { className: "ap-muted" }, " · " + g.note) : null),
          h(R.Button, { size: "sm", variant: "quiet", loading: busy === g.id, "aria-label": T("Cabut akses dukungan sampai {when}", { when: dateTime(g.expires_at) }),
            onClick: function () { act(g.id, function () { return api.supportGrantRevoke(g.id); }, T("Akses dukungan dicabut")); } }, T("Cabut")));
      })) : h("p", { className: "ap-muted" }, T("Tim dukungan tidak punya akses sekarang.")),
      s.active.length ? h("div", { className: "ap-imp-active" }, h("h3", null, T("Sedang melihat sebagai anggota")),
        h("ul", { className: "ap-imp-list" }, s.active.map(function (im) {
          return h("li", { key: im.id },
            h("div", null, h("b", null, im.by_name || im.by_email), " → ", im.user_name || im.user_email, " · ",
              im.writes ? T("boleh mengubah") : T("hanya baca"), " · ", T("sampai {at}", { at: impWhen(im.expires_at) }),
              h("span", { className: "ap-muted" }, " · " + im.reason)),
            h(R.Button, { size: "sm", variant: "quiet", loading: busy === im.id, "aria-label": T("Akhiri lihat sebagai {who}", { who: im.user_name || im.user_email }),
              onClick: function () { act(im.id, function () { return api.impersonationEndById(im.id); }, T("Lihat sebagai diakhiri")); } }, T("Akhiri")));
        }))) : null);
    return h(R.Card, { title: T("Akses dukungan"), className: "ap-imp-card", extra: s.host ? h(R.Button, { size: "sm", icon: "add", onClick: function () { setDialog(true); } }, T("Beri akses")) : null },
      h("p", { className: "ap-muted" }, s.host ? T("Izinkan tim dukungan melihat aplikasi sebagai anggota timmu untuk membantu, untuk waktu yang kamu tentukan.")
        : T("Kamu bisa melihat aplikasi sebagai anggota tim dari tombol Lihat sebagai di daftar di atas.")),
      body,
      dialog ? h(GrantDialog, { api: api, onClose: function () { setDialog(false); }, onDone: function () { setDialog(false); reload(); p.ctx.toast("ok", T("Akses dukungan diberikan")); } }) : null);
  };

  /** Keamanan: who viewed the app as you. p.api. */
  RA.MyImpersonationsCard = function MyImpersonationsCard(p) {
    var ls = useState(null), list = ls[0], setList = ls[1];
    useEffect(function () {
      var live = true;
      p.api.myImpersonations().then(function (b) { if (live) setList((b && b.data) || []); }, function () { if (live) setList([]); });
      return function () { live = false; };
    }, []);
    if (!list || !list.length) return null;
    return h(R.Card, { title: T("Dilihat sebagai kamu"), className: "ap-imp-card" },
      h("p", { className: "ap-muted" }, T("Pemilik usaha atau tim dukungan yang melihat aplikasi sebagai kamu, dan berapa perubahan yang disimpan atas namamu.")),
      h("ul", { className: "ap-imp-list" }, list.map(function (im) {
        return h("li", { key: im.id }, h("div", null,
          h("b", null, im.by_kind === "support" ? T("Tim dukungan ({email})", { email: im.by_email }) : im.by_name || im.by_email), " · ", dateTime(im.started_at),
          " · ", im.active ? h(R.Lozenge, { tone: "warn" }, T("Sedang berlangsung")) : impEndLabel(im.end_reason),
          " · ", T("{n} perubahan", { n: im.writes_made || 0 }),
          h("div", { className: "ap-muted" }, im.reason)));
      })));
  };

  /** #/masuk/dukungan?k=<code>: the support person's browser opens the member's view. p.api, p.code, p.onDone, p.onSignIn. */
  RA.SupportSignInPage = function SupportSignInPage(p) {
    var es = useState(null), err = es[0], setErr = es[1];
    useEffect(function () {
      if (!p.code) { setErr(T("Tautan ini tidak lengkap.")); return; }
      p.api.supportSignIn(p.code).then(p.onDone, function (x) { setErr(x.status === 0 ? T("Tidak bisa terhubung ke server. Coba lagi.") : errText(x)); });
    }, []);
    return h("div", { className: "ap-signin" }, h(R.AuthLayout, { title: T("Membuka tampilan dukungan"), footer: [h("span", { key: "id" }, T("Rangka ID"))] },
      err ? h(R.Alert, { tone: "bad", title: err }) : h(R.Spinner, { label: T("Memuat") }),
      err ? h("button", { type: "button", className: "ap-signin-owner", onClick: p.onSignIn }, T("Masuk dengan akunmu")) : null));
  };
})(window);
