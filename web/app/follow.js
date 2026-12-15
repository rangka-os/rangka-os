/* Rangka end-user app: follow a record, free tags, and share one record with one person (contract 0151 §6).
 *
 * RangkaApp.RecordBar({model, name}) — on a saved record, above its fields: the "Ikuti" toggle (aria-pressed, "Mengikuti"
 * when on, with the number of followers) and the record's tags as chips, with "Ubah label" for who may change them (a
 * text box with the organisation's tags as suggestions, chips with a remove button, Simpan and Batal).
 *
 * RangkaApp.RecordShares({model, name, onMine}) — the "Bagikan" section of the form's side panel: for who may share, the
 * live shares (person, "Bisa melihat" / "Bisa mengubah", "Cabut") and "Bagikan" (a person search over
 * …/shares/candidates and the access choice); for a person reading through a share, "Dibagikan denganmu oleh <name>"
 * and "Kembalikan akses". onMine(access) tells the form the caller's own share ("read", "write" or null).
 *
 * RangkaApp.SharedPage() — #/dibagikan, Dibagikan denganku: the records shared with the person (GET /api/v1/shared).
 *
 * RangkaApp.TagChips({tags}) — a row's tags as small chips (the list).
 *
 * Names and tags are drawn as text nodes, never as markup.
 *
 * Pure helpers (test/follow.test.js): normalizeTag, addTag, accessText, followText, shareError, sharedHash, tagFilterText.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};
  var TAG_MAX = 32, TAGS_PER_RECORD = 10;

  function L(v) { return RA.L ? RA.L(v) : (v && typeof v === "object" ? v.id || v.en || "" : v == null ? "" : String(v)); }
  function enc(s) { return encodeURIComponent(s); }

  /* ================================================================ pure helpers */

  /** A tag as the kernel stores it: trimmed, inner whitespace one space, lowercased; null when it is empty, longer than
   *  32 characters or has a character other than a letter, a digit, a space, - or _ (contract 0151 §3). */
  function normalizeTag(s) {
    var t = String(s == null ? "" : s).trim().split(/\s+/).join(" ").toLowerCase();
    if (!t || Array.from(t).length > TAG_MAX) return null;
    try {
      if (!/^[\p{L}\p{N} _-]+$/u.test(t)) return null;
    } catch (e) {
      if (!/^[A-Za-z0-9À-￿ _-]+$/.test(t)) return null;
    }
    return t;
  }

  /** tags with raw added (normalised, once, sorted): {tags, error}; error is a sentence when it cannot be added. */
  function addTag(tags, raw) {
    tags = tags || [];
    var t = normalizeTag(raw);
    if (!t) return { tags: tags, error: T("Label paling panjang 32 karakter: huruf, angka, spasi, - atau _.") };
    if (tags.indexOf(t) >= 0) return { tags: tags, error: "" };
    if (tags.length >= TAGS_PER_RECORD) return { tags: tags, error: T("Satu data paling banyak punya 10 label.") };
    return { tags: tags.concat([t]).sort(), error: "" };
  }

  /** The words of an access. */
  function accessText(access) { return access === "write" ? T("Bisa mengubah") : T("Bisa melihat"); }

  /** The follow button's label and its screen reader text. */
  function followText(st) {
    var on = !!(st && st.following), n = (st && st.followers) || 0;
    return { label: on ? T("Mengikuti") : T("Ikuti"), title: n === 1 && on ? T("Kamu mengikuti data ini") : T("{n} orang mengikuti data ini", { n: n }) };
  }

  /** The message for a refused request, in the kernel's words where it has them. */
  function shareError(e) {
    if (!e) return "";
    if (e.status === 0) return T("Server tidak terjangkau. Coba lagi.");
    if (e.status === 422) {
      var errs = (e.body && e.body.errors) || [];
      if (errs.length) return errs.map(function (x) { return x.message; }).join(" ");
    }
    if (e.status === 403) return e.message && e.code !== "permission_denied" ? e.message : T("Kamu tidak punya akses untuk ini.");
    if (e.status === 404) return T("Data ini sudah tidak ada.");
    return e.message || T("Tidak bisa disimpan.");
  }

  /** The record a share opens. */
  function sharedHash(s) { return "#/r/" + enc((s && s.model) || "") + "/" + enc((s && s.record) || ""); }

  /** The list's label filter button text. */
  function tagFilterText(tag) { return tag ? T("Label: {tag}", { tag: tag }) : T("Label"); }

  RA.follow = { normalizeTag: normalizeTag, addTag: addTag, accessText: accessText, followText: followText, shareError: shareError,
    sharedHash: sharedHash, tagFilterText: tagFilterText, TAG_MAX: TAG_MAX, TAGS_PER_RECORD: TAGS_PER_RECORD };

  /* ================================================================ browser only from here */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useRef = React.useRef, useContext = React.useContext;

  function strip(s) { return RA.comments && RA.comments.stripHidden ? RA.comments.stripHidden(s) : String(s == null ? "" : s); }
  function missing(e) { return global.RangkaAppAPI && global.RangkaAppAPI.isMissingRoute && global.RangkaAppAPI.isMissingRoute(e); }

  function TagChips(p) {
    var tags = p.tags || [];
    if (!tags.length) return null;
    return h("ul", { className: "ap-tags", "aria-label": T("Label") }, tags.map(function (t) {
      return h("li", { key: t, className: "ap-tag" }, strip(t));
    }));
  }

  /** The tags of a record and their editor. */
  function TagEditor(p) {
    var ctx = useContext(RA.Ctx), api = ctx.api;
    var ts = useState(p.tags || []), tags = ts[0], setTags = ts[1];
    var vs = useState(""), text = vs[0], setText = vs[1];
    var ss = useState([]), sugg = ss[0], setSugg = ss[1];
    var es = useState(""), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    useEffect(function () {
      api.orgTags({ model: p.model }).then(function (r) { setSugg((r && r.data) || []); }, function () {});
    }, [p.model]);
    function add(raw) {
      var r = addTag(tags, raw);
      setErr(r.error);
      if (!r.error) { setTags(r.tags); setText(""); }
    }
    function save(e) {
      if (e) e.preventDefault();
      var list = tags;
      if (text.trim()) { var r = addTag(tags, text); if (r.error) { setErr(r.error); return; } list = r.tags; }
      setBusy(true);
      api.setTags(p.model, p.name, list).then(function (r) { setBusy(false); p.onDone((r && r.data) || list); },
        function (x) { setBusy(false); setErr(shareError(x)); });
    }
    var id = "ap-tag-in-" + p.name, dl = "ap-tag-sugg-" + p.name;
    return h("form", { className: "ap-tag-form", onSubmit: save, "aria-label": T("Ubah label") },
      tags.length ? h("ul", { className: "ap-tags", "aria-label": T("Label yang dipasang") }, tags.map(function (t) {
        return h("li", { key: t, className: "ap-tag" }, h("span", null, strip(t)),
          h("button", { type: "button", className: "ap-tag-x", "aria-label": T("Hapus label {tag}", { tag: strip(t) }),
            onClick: function () { setTags(tags.filter(function (x) { return x !== t; })); } }, "×"));
      })) : null,
      h(R.Field, { id: id, label: T("Tambah label"), placeholder: T("Contoh: vip, garansi"), value: text, list: dl, autoComplete: "off", autoFocus: true,
        hint: T("Tekan Enter untuk menambah. Paling banyak 10 label."), onChange: function (ev) { setText(ev.target.value); },
        onKeyDown: function (ev) { if (ev.key === "Enter" && text.trim()) { ev.preventDefault(); add(text); } } }),
      h("datalist", { id: dl }, sugg.filter(function (s) { return tags.indexOf(s) < 0; }).map(function (s) { return h("option", { key: s, value: s }); })),
      err ? h("p", { className: "ap-cm-err", role: "alert" }, err) : null,
      h("div", { className: "ap-task-acts" },
        h(R.Button, { type: "submit", size: "sm", variant: "primary", loading: busy }, T("Simpan label")),
        h(R.Button, { type: "button", size: "sm", variant: "quiet", disabled: busy, onClick: p.onCancel }, T("Batal"))));
  }

  function RecordBar(p) {
    var ctx = useContext(RA.Ctx), api = ctx.api;
    var fs = useState(null), fol = fs[0], setFol = fs[1];
    var ts = useState(null), tags = ts[0], setTags = ts[1];
    var es = useState(false), editing = es[0], setEditing = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var hs = useState(false), hidden = hs[0], setHidden = hs[1];
    useEffect(function () {
      var dead = false;
      setEditing(false);
      api.follow(p.model, p.name).then(function (r) { if (!dead) setFol(r); }, function (e) { if (!dead && (missing(e) || e.status === 403)) setHidden(true); });
      api.tags(p.model, p.name).then(function (r) { if (!dead) setTags(r); }, function () { if (!dead) setTags({ data: [], can_edit: false }); });
      return function () { dead = true; };
    }, [p.model, p.name]);
    if (hidden) return null;
    function toggle() {
      setBusy(true);
      api.setFollow(p.model, p.name, !(fol && fol.following)).then(function (r) {
        setBusy(false);
        setFol(r);
        ctx.toast("ok", r.following ? T("Kamu mengikuti data ini") : T("Kamu berhenti mengikuti data ini"),
          r.following ? T("Kamu diberi tahu saat orang lain mengubah atau mengomentarinya.") : "");
      }, function (e) { setBusy(false); ctx.toast("bad", T("Tidak bisa mengikuti data ini"), shareError(e)); });
    }
    var ft = followText(fol);
    var list = (tags && tags.data) || [];
    return h("div", { className: "ap-recbar" },
      h("div", { className: "ap-recbar-row" },
        fol ? h(R.Button, { size: "sm", icon: fol.following ? "check" : "bell", variant: fol.following ? "primary" : undefined, className: "ap-follow",
          "aria-pressed": fol.following ? "true" : "false", title: ft.title, disabled: busy || ctx.readOnly, onClick: toggle },
          ft.label, fol.followers ? h("span", { className: "ap-follow-n", "aria-hidden": "true" }, " · " + fol.followers) : null) : null,
        fol ? h("span", { className: "rk-sr" }, ft.title) : null,
        !editing ? h(TagChips, { tags: list }) : null,
        !editing && tags && tags.can_edit && !ctx.readOnly ? h(R.Button, { size: "sm", variant: "quiet", icon: "edit", className: "ap-tag-edit",
          onClick: function () { setEditing(true); } }, list.length ? T("Ubah label") : T("Tambah label")) : null),
      editing ? h(TagEditor, { model: p.model, name: p.name, tags: list, onCancel: function () { setEditing(false); },
        onDone: function (next) { setEditing(false); setTags({ data: next, can_edit: true }); ctx.toast("ok", T("Label disimpan"), ""); } }) : null);
  }

  /** The Bagikan form: a person and the access. */
  function ShareForm(p) {
    var ctx = useContext(RA.Ctx), api = ctx.api;
    var qs = useState(""), q = qs[0], setQ = qs[1];
    var fs = useState(null), found = fs[0], setFound = fs[1];
    var ps = useState(null), pick = ps[0], setPick = ps[1];
    var as = useState("read"), access = as[0], setAccess = as[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var es = useState(""), err = es[0], setErr = es[1];
    var seq = useRef(0);
    useEffect(function () {
      var mine = ++seq.current;
      var tm = setTimeout(function () {
        api.shareCandidates(p.model, p.name, q.trim()).then(function (r) { if (mine === seq.current) setFound((r && r.data) || []); },
          function () { if (mine === seq.current) setFound([]); });
      }, 150);
      return function () { clearTimeout(tm); };
    }, [q, p.model, p.name]);
    function submit(e) {
      if (e) e.preventDefault();
      if (busy) return;
      if (!pick) { setErr(T("Pilih orang yang diberi akses.")); return; }
      setBusy(true);
      setErr("");
      api.share(p.model, p.name, { user: pick.id, access: access }).then(function (r) { setBusy(false); p.onDone(r); },
        function (x) { setBusy(false); setErr(shareError(x)); });
    }
    return h("form", { className: "ap-task-form ap-share-form", onSubmit: submit, "aria-label": T("Bagikan {name}", { name: p.name }) },
      h(R.Field, { id: "ap-share-q-" + p.name, label: T("Cari orang"), placeholder: T("Ketik nama…"), value: q, autoComplete: "off", autoFocus: true,
        hint: T("Orang ini hanya bisa membuka data ini, bukan data yang ditautkannya."), onChange: function (ev) { setQ(ev.target.value); } }),
      h("ul", { className: "ap-task-found", "aria-label": T("Orang di tim") },
        found == null ? h("li", { className: "ap-muted" }, T("Memuat…"))
          : !found.length ? h("li", { className: "ap-muted" }, T("Tidak ada orang yang cocok"))
          : found.slice(0, 8).map(function (m) {
            var on = !!pick && pick.id === m.id;
            return h("li", { key: m.id }, h("button", { type: "button", className: "ap-task-person" + (on ? " on" : ""), "aria-pressed": on ? "true" : "false",
              onClick: function () { setPick(on ? null : m); } },
              h(R.Avatar, { name: strip(m.name), size: 24 }), h("span", null, strip(m.name)), on ? h(R.Icon, { name: "check" }) : null));
          })),
      h("div", { className: "rk-field" }, h("span", { className: "ap-share-l", id: "ap-share-acc-" + p.name }, T("Akses")),
        h("div", { className: "rk-seg", role: "group", "aria-labelledby": "ap-share-acc-" + p.name },
          ["read", "write"].map(function (a) {
            return h("button", { key: a, type: "button", "aria-pressed": access === a ? "true" : "false", onClick: function () { setAccess(a); } }, accessText(a));
          }))),
      err ? h("p", { className: "ap-cm-err", role: "alert" }, err) : null,
      h("div", { className: "ap-task-acts" },
        h(R.Button, { type: "submit", size: "sm", variant: "primary", loading: busy }, pick ? T("Bagikan ke {name}", { name: strip(pick.name) }) : T("Bagikan")),
        h(R.Button, { type: "button", size: "sm", variant: "quiet", disabled: busy, onClick: p.onCancel }, T("Batal"))));
  }

  function RecordShares(p) {
    var ctx = useContext(RA.Ctx), api = ctx.api;
    var ls = useState(null), info = ls[0], setInfo = ls[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var fs = useState(false), formOpen = fs[0], setFormOpen = fs[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var ks = useState(0), tick = ks[0], setTick = ks[1];
    var hs = useState(false), hidden = hs[0], setHidden = hs[1];
    useEffect(function () {
      var dead = false;
      api.shares(p.model, p.name).then(function (r) {
        if (dead) return;
        setInfo(r);
        setErr(null);
        if (p.onMine) p.onMine((r && r.mine) || null);
      }, function (e) { if (!dead) { if (missing(e)) setHidden(true); else setErr(e); } });
      return function () { dead = true; };
    }, [p.model, p.name, tick]);
    useEffect(function () { setFormOpen(false); }, [p.model, p.name]);
    if (hidden) return null;
    function revoke(s, own) {
      setBusy(true);
      api.revokeShare(p.model, p.name, s.id || s).then(function () {
        setBusy(false);
        ctx.toast("ok", own ? T("Akses dikembalikan") : T("Akses dicabut"), "");
        if (own) { ctx.navigate("#/dibagikan"); return; }
        setTick(function (x) { return x + 1; });
      }, function (e) { setBusy(false); ctx.toast("bad", T("Akses tidak bisa dicabut"), shareError(e)); });
    }
    if (err) return h("p", { className: "ap-muted" }, err.status === 403 ? T("Kamu tidak punya akses ke data ini.") : shareError(err));
    if (!info) return h(R.Skeleton, { variant: "card", height: 56 });
    if (info.mine && !info.can_share) {
      return h("div", { className: "ap-shares" },
        h("p", null, T("Data ini dibagikan denganmu."), " ", h(R.Lozenge, null, accessText(info.mine))),
        h("p", { className: "ap-muted" }, T("Kamu hanya bisa membuka data ini, bukan data yang ditautkannya.")),
        ctx.readOnly ? null : h(R.Button, { size: "sm", variant: "quiet", disabled: busy, onClick: function () { revoke(info.mine_id, true); } }, T("Kembalikan akses")));
    }
    if (!info.can_share) return h("p", { className: "ap-muted" }, T("Hanya yang boleh mengubah data ini yang bisa membagikannya."));
    return h("div", { className: "ap-shares" },
      info.data.length ? h("ul", { className: "ap-task-list", "aria-label": T("Orang yang diberi akses") }, info.data.map(function (s) {
        return h("li", { key: s.id, className: "ap-task" },
          h(R.Avatar, { name: strip(s.user.name), size: 32 }),
          h("div", { className: "ap-task-main" },
            h("b", null, strip(s.user.name)),
            h("div", { className: "ap-task-meta" }, h(R.Lozenge, { tone: s.access === "write" ? "warn" : "default" }, accessText(s.access)),
              h("span", { className: "ap-muted" }, T("dari {name}", { name: strip(s.shared_by.name) }))),
            s.can_revoke && !ctx.readOnly ? h("div", { className: "ap-task-acts" }, h(R.Button, { size: "sm", variant: "quiet", disabled: busy,
              "aria-label": T("Cabut akses {name}", { name: strip(s.user.name) }), onClick: function () { revoke(s, false); } }, T("Cabut"))) : null));
      })) : h("p", { className: "ap-muted ap-cm-empty" }, T("Belum dibagikan ke siapa pun.")),
      ctx.readOnly ? null : formOpen
        ? h(ShareForm, { model: p.model, name: p.name, onCancel: function () { setFormOpen(false); }, onDone: function (r) {
          setFormOpen(false);
          setTick(function (x) { return x + 1; });
          ctx.toast("ok", T("Dibagikan ke {name}", { name: strip((r && r.user && r.user.name) || "") }), accessText(r && r.access));
        } })
        : h(R.Button, { size: "sm", icon: "add", className: "ap-task-new", onClick: function () { setFormOpen(true); } }, T("Bagikan")));
  }

  function SharedPage() {
    var ctx = useContext(RA.Ctx), api = ctx.api;
    var ds = useState(null), data = ds[0], setData = ds[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var ks = useState(0), tick = ks[0], setTick = ks[1];
    useEffect(function () {
      var dead = false;
      setData(null);
      api.shared({ limit: 100 }).then(function (r) { if (!dead) { setData(r); setErr(null); } }, function (e) { if (!dead) setErr(e); });
      return function () { dead = true; };
    }, [tick, ctx.me && ctx.me.org]);
    var body;
    if (err) body = h(R.Alert, { tone: "bad", title: T("Data tidak bisa dimuat"), actions: h(R.Button, { onClick: function () { setTick(tick + 1); } }, T("Coba lagi")) }, shareError(err));
    else if (!data) body = h(R.Skeleton, { variant: "card", height: 120 });
    else if (!data.data.length) body = h(R.EmptyState, { title: T("Belum ada yang dibagikan denganmu") },
      T("Data yang dibagikan rekan setimmu satu per satu muncul di sini."));
    else body = h("ul", { className: "ap-task-list ap-task-inbox", "aria-label": T("Dibagikan denganku") }, data.data.map(function (s) {
      var mm = ((ctx.meta && ctx.meta.models) || {})[s.model];
      return h("li", { key: s.id, className: "ap-task" },
        h("div", { className: "ap-task-main" },
          h("div", { className: "ap-task-rec" },
            h("span", { className: "ap-muted" }, (mm && L(mm.label)) || s.model),
            h("a", { href: sharedHash(s) }, strip(s.title || s.record)),
            s.title && s.title !== s.record ? h("span", { className: "ap-muted" }, s.record) : null),
          h("div", { className: "ap-task-meta" }, h(R.Lozenge, { tone: s.access === "write" ? "warn" : "default" }, accessText(s.access)),
            h("span", { className: "ap-muted" }, T("dari {name}", { name: strip(s.shared_by.name) })))));
    }));
    return h(React.Fragment, null,
      h(R.PageHeader, { title: T("Dibagikan denganku") }),
      h("div", { className: "rk-shell-content ap-tasks-page" }, body,
        data && data.next != null ? h("p", { className: "ap-muted" }, T("Menampilkan 100 data pertama.")) : null));
  }

  RA.RecordBar = RecordBar;
  RA.RecordShares = RecordShares;
  RA.SharedPage = SharedPage;
  RA.TagChips = TagChips;
})(window);
