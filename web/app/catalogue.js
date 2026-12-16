/* Rangka end-user app: "Modul dan sambungan", the catalogue read only (contract 0036 §6, build steps 2 and 3).
 *
 * RangkaApp.CataloguePage({route}) #/pengaturan/katalog: GET /api/v1/catalogue in plain words. Two tabs, Modul
 * (modules and apps) and Sambungan (connectors), grouped by category, with a search box and a filter Semua ·
 * Terpasang · Belum dipasang. Every card says its status in a word. A card opens a detail panel: what it adds, what
 * it needs, who uses it and, for a connector, the hosts it talks to. A module or app has Pasang (not installed, in the
 * plan) or Lepas (named by config.rk): POST /api/v1/catalogue/propose builds the change set and the shell's change-set
 * card (Ubah, contract 0015) shows its preview, risk word and approve/apply. Connecting a connector comes later (0017).
 * The sidebar entry only exists when features.catalogue is on (api.js: the route answers 200). Anyone else who
 * opens the address sees "no access".
 *
 * Host connectors (contract 0063 §2, provided_by: host) carry the ◆ "Disediakan Rangka Cloud" marker. Rangka Cloud
 * sets their keys, so one that is installed without keys says "Menunggu Rangka Cloud", never "Perlu kunci" or
 * "Atur kunci". One this kernel does not serve (host_unavailable) shows only under the filter Semua.
 *
 * Certification tiers (contract 0079 §1): a verified connector's card says "Diuji tim Rangka", an unofficial one
 * "Tidak resmi" (the detail panel adds the reason as a warning); community, the default, adds nothing to the card.
 * A connector with environments (contract 0079 §2) names the active one in the detail panel.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};

  var CONN_STATE = { available: ["default", T("Belum dipasang")], needs_auth: ["warn", T("Perlu kunci")], untested: ["new", T("Belum diuji")],
    ready: ["ok", T("Siap")], error: ["bad", T("Gangguan")], host_unavailable: ["default", T("Tidak tersedia di sini")] };
  var HOST_MARK = T("◆ Disediakan Rangka Cloud");

  /** A host connector (contract 0063 §2): Rangka Cloud provides its keys. */
  function isHost(c) { return !!c && c.provided_by === "host"; }
  /** The status word of a connector; a host connector waiting for its keys says "Menunggu Rangka Cloud". */
  function connStatus(c) {
    if (isHost(c) && c.state === "needs_auth") return ["warn", T("Menunggu Rangka Cloud")];
    return CONN_STATE[c.state] || ["default", c.state];
  }
  /** Whether a card shows under the filter (all, on, off): a host connector this kernel does not serve only under Semua. */
  function shownBy(x, filter) {
    if (filter === "all") return true;
    if (x.state === "host_unavailable") return false;
    return (filter === "on") === !!x.installed;
  }
  /** The tier marker of a card: [tone, words], or null for community (the default). */
  function tierMark(c) {
    if (!c) return null;
    if (c.tier === "verified") return ["ok", T("Diuji tim Rangka")];
    if (c.tier === "unofficial") return ["warn", T("Tidak resmi")];
    return null;
  }
  var MONTHS = ["Januari", "Februari", "Maret", "April", "Mei", "Juni", "Juli", "Agustus", "September", "Oktober", "November", "Desember"];
  /** YYYY-MM-DD as "20 November 2026"; anything else as it is. */
  function idDate(v) {
    var m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(v || "");
    if (m && MONTHS[+m[2] - 1] && global.RangkaI18n) return global.RangkaI18n.date(v, true); // contract 0125 §6
    return m && MONTHS[+m[2] - 1] ? +m[3] + " " + MONTHS[+m[2] - 1] + " " + m[1] : v;
  }
  /** The detail row of the tier, in plain words. */
  function tierText(c) {
    if (c.tier === "verified") return "Diuji langsung oleh tim Rangka" + (c.verified_at ? " pada " + idDate(c.verified_at) : "");
    if (c.tier === "unofficial") return T("Memakai API tidak resmi");
    return T("Belum diuji langsung oleh tim Rangka");
  }
  /** The active environment's words: its label, else its name, with "(tanpa transaksi nyata)" for a test environment. */
  function envText(c, L) {
    var e = (c.environments || []).filter(function (x) { return x.name === c.environment; })[0];
    if (!e) return null;
    var word = (L && L(e.label)) || e.name;
    return e.test ? word + " (tanpa transaksi nyata)" : word;
  }
  /** The warning of an unofficial connector: its reason, the ban sentence unless the reason already says so, and
   *  who approves installing it. */
  function unofficialText(c, L) {
    var reason = (L ? L(c.risk && c.risk.reason) : "") || T("Penyedianya tidak mengizinkan cara ini.");
    if (!/[.!?]$/.test(reason)) reason += ".";
    var ban = /blokir|ban(ned)?\b/i.test(reason) ? "" : " Nomor atau akun usaha bisa diblokir oleh penyedianya.";
    return reason + ban + " Pemasangannya perlu persetujuan pemilik usaha.";
  }
  /* Extension points (contract 0156 §6): what a unit adds to other units' documents, and who adds to its own. */
  var EXT_WHEN = { created: "saat dibuat", updated: "saat diubah", submitted: "saat diajukan", cancelled: "saat dibatalkan",
    deleted: "saat dihapus", transitioned: "saat pindah tahap", before_save: "sebelum disimpan", validate: "saat diperiksa sebelum disimpan",
    after_save: "sesudah disimpan", after_submit: "sesudah diajukan", after_cancel: "sesudah dibatalkan" };
  function extendsText(x, L) {
    var seen = {}, out = [];
    (x.extends || []).forEach(function (e) {
      var t = (L(e.model_label) || e.model) + " (" + (EXT_WHEN[e.event] || e.event) + ")";
      if (!seen[t]) { seen[t] = 1; out.push(t); }
    });
    return out.join(", ");
  }
  function extendedByText(x, byName, L) {
    var seen = {}, out = [];
    (x.extended_by || []).forEach(function (e) {
      if (seen[e.unit]) return;
      seen[e.unit] = 1;
      var u = byName[e.unit];
      out.push(u ? (L(u.title) || u.name) : e.unit);
    });
    return out.join(", ");
  }
  RA.catalogueExtendsText = extendsText;
  RA.catalogueExtendedByText = extendedByText;
  RA.catalogueUnofficialText = unofficialText;
  RA.catalogueTierMark = tierMark;
  RA.catalogueTierText = tierText;
  RA.catalogueEnvText = envText;
  RA.catalogueConnStatus = connStatus;
  RA.catalogueShownBy = shownBy;
  RA.catalogueIsHost = isHost;
  RA.CATALOGUE_HOST_MARK = HOST_MARK;

  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useContext = React.useContext;

  function L(v) { return RA.L ? RA.L(v) : (v && typeof v === "object" ? v.id || v.en || "" : v || ""); }

  var CATEGORIES = [["sales", T("Penjualan")], ["purchasing", T("Pembelian")], ["stock", T("Stok")], ["finance", T("Keuangan")], ["tax", T("Pajak")],
    ["people", T("Orang")], ["operations", T("Operasional")], ["messaging", T("Pesan")], ["payments", T("Pembayaran")], ["marketplace", T("Marketplace")], ["other", T("Lainnya")]];
  /** The status word of a module or app (§6): Terpasang, Belum dipasang, Tidak termasuk paket. */
  function unitStatus(u) {
    if (u.installed) return ["ok", T("Terpasang")];
    if (u.in_plan === false) return ["warn", T("Tidak termasuk paket")];
    return ["default", T("Belum dipasang")];
  }

  /** One line in plain words: the summary, else the model labels a module adds ("Menambah: Pelanggan, Pemasok"). */
  function summaryOf(x) {
    if (L(x.summary)) return L(x.summary);
    var labels = (x.models || []).map(function (m) { return L(m.label) || m.name; });
    return labels.length ? "Menambah: " + labels.join(", ") : "";
  }
  function titleOf(x) { return L(x.title) || L(x.label) || x.name; }

  function matches(x, q) {
    if (!q) return true;
    var hay = [titleOf(x), summaryOf(x), x.vendor || ""].join(" ").toLowerCase();
    return hay.indexOf(q.toLowerCase()) >= 0;
  }

  function Card(p) {
    var x = p.item, st = p.status, tier = p.conn ? tierMark(x) : null;
    return h("li", null, h("button", { type: "button", className: "ap-cat-card", onClick: p.onOpen, "data-name": x.name },
      h("span", { className: "ap-cat-icon", "aria-hidden": "true" }, h(R.Icon, { name: p.icon })),
      h("span", { className: "ap-cat-text" }, h("b", null, titleOf(x)), summaryOf(x) ? h("span", { className: "ap-muted" }, summaryOf(x)) : null,
        isHost(x) ? h("span", { className: "ap-cat-host" }, HOST_MARK) : null,
        tier ? h("span", { className: "ap-cat-tier ap-cat-tier-" + tier[0] }, tier[1]) : null),
      h(R.Lozenge, { tone: st[0] }, st[1])));
  }

  function nameList(names, byName) {
    return names.map(function (n) { var u = byName[n]; return u ? titleOf(u) : n; }).join(", ");
  }

  function Detail(p) {
    var x = p.item, conn = p.tab === "sambungan", st = conn ? connStatus(x) : unitStatus(x), rows = [];
    var host = conn && isHost(x);
    if (conn) {
      if (host) rows.push([T("Layanan"), HOST_MARK]);
      if (x.vendor) rows.push([T("Penyedia"), x.vendor]);
      rows.push([T("Status uji"), tierText(x)]);
      if (envText(x, L)) rows.push([T("Lingkungan"), envText(x, L)]);
      rows.push([T("Mengirim data ke"), (x.hosts || []).length ? x.hosts.join(", ") : T("Belum tercatat")]);
      rows.push([T("Dipakai oleh"), (x.used_by || []).length ? x.used_by.length + " alur kerja" : T("Belum dipakai")]);
      if (x.money) rows.push([T("Uang"), T("Menyentuh pembayaran atau saldo")]);
      var keys = (x.auth || []).map(function (f) { return (L(f.label) || f.name) + (f.set ? " (terisi)" : " (belum)"); });
      if (host) rows.push([T("Kunci"), T("Diisi oleh Rangka Cloud")]);
      else rows.push([T("Kunci"), keys.length ? keys.join(", ") : T("Tidak perlu kunci")]);
    } else {
      var models = (x.models || []).map(function (m) { return L(m.label) || m.name; });
      rows.push([T("Menambah"), models.length ? models.join(", ") : T("Tidak menambah data baru")]);
      rows.push([T("Butuh"), (x.requires || []).length ? nameList(x.requires, p.byName) : T("Tidak butuh yang lain")]);
      rows.push([T("Dipakai oleh"), (x.required_by || []).length ? nameList(x.required_by, p.byName) : T("Tidak ada")]);
      if ((x.extends || []).length) rows.push([T("Memperluas"), extendsText(x, L)]);
      if ((x.extended_by || []).length) rows.push([T("Diperluas oleh"), extendedByText(x, p.byName, L)]);
      if (x.in_plan === false) rows.push([T("Paket"), "Tidak termasuk paket " + (x.plan || "kamu")]);
    }
    // Pasang / Lepas (contract 0036 §4): the kernel builds the change set; the shell's change-set card takes it from there
    var bs = useState(null), busy = bs[0], setBusy = bs[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var removable = x.installed && (x.kind === "app" || (x.installed_by || []).indexOf("config") >= 0);
    function act(kind) {
      if (busy) return;
      setBusy(kind); setErr(null);
      var body = kind === "add" ? { add: [x.name] } : { remove: [x.name] };
      p.ctx.api.catalogueChange(body).then(function (cs) { setBusy(null); p.onProposed(cs); },
        function (e) { setBusy(null); setErr((e && e.message) || T("Perubahan tidak bisa diusulkan")); });
    }
    var actions = null;
    if (!conn && p.ctx.showChangeSet && !p.ctx.readOnly) { // no change while offline or previewing a change set
      if (!x.installed && x.in_plan !== false) {
        actions = h(R.Button, { variant: "primary", icon: "add", loading: busy === "add", disabled: !!busy, onClick: function () { act("add"); } }, T("Pasang"));
      } else if (removable) {
        actions = h(R.Button, { loading: busy === "remove", disabled: !!busy, onClick: function () { act("remove"); } }, T("Lepas"));
      } else if (x.installed) {
        actions = h("p", { className: "ap-muted" }, "Terpasang karena dibutuhkan " + (nameList(x.required_by || [], p.byName) || T("bagian lain")) + ".");
      }
    }
    return h(R.Drawer, { title: titleOf(x), subtitle: summaryOf(x), icon: conn ? "plug" : "apps", onClose: p.onClose,
      headerActions: h(R.Lozenge, { tone: st[0] }, st[1]) },
      conn && x.tier === "unofficial" ? h(R.DrawerSection, null, h(R.Alert, { tone: "warn", title: T("Sambungan tidak resmi") },
        unofficialText(x, L))) : null,
      h(R.DrawerSection, null, h(R.Descriptions, { column: 1, items: rows })),
      actions ? h(R.DrawerSection, null, err ? h(R.Alert, { tone: "bad", title: err }) : null,
        h("div", { className: "ap-cat-acts" }, actions),
        !x.installed || removable ? h("p", { className: "ap-muted" }, T("Perubahan ini jadi usulan yang perlu disetujui dulu sebelum berlaku.")) : null) : null,
      conn && x.state === "needs_auth" ? h(R.DrawerSection, null, h("p", { className: "ap-muted" }, host
        ? T("Menunggu Rangka Cloud mengisi kuncinya. Kamu tidak perlu mengisi apa pun.")
        : T("Kunci diatur oleh pemilik usaha. Mengisi kunci dari sini menyusul."))) : null,
      conn && x.state === "host_unavailable" ? h(R.DrawerSection, null, h("p", { className: "ap-muted" },
        T("Layanan ini disediakan Rangka Cloud dan hanya bisa dipakai di usaha yang berjalan di Rangka Cloud."))) : null,
      h(R.DrawerSection, null, h("p", { className: "ap-cat-tech" }, (conn ? "Konektor " : x.kind === "module" ? "Modul " : "App ") + x.name + (x.version ? " · versi " + x.version : ""))));
  }

  RA.CataloguePage = function CataloguePage() {
    var ctx = useContext(RA.Ctx);
    var st = useState({ loading: true, data: null, error: null }), s = st[0], set = st[1];
    var ts = useState("modul"), tab = ts[0], setTab = ts[1];
    var fs = useState("all"), filter = fs[0], setFilter = fs[1];
    var qs = useState(""), q = qs[0], setQ = qs[1];
    var os = useState(null), open = os[0], setOpen = os[1];
    useEffect(function () {
      var live = true;
      ctx.api.catalogue().then(function (d) { if (live) set({ loading: false, data: d, error: null }); },
        function (e) { if (live) set({ loading: false, data: null, error: e }); });
      return function () { live = false; };
    }, [ctx.meta]); // an applied change set reloads meta: read the catalogue again
    if (s.error && s.error.status === 403) return h(React.Fragment, null, h(R.PageHeader, { title: T("Modul dan sambungan") }), h(RA.ForbiddenState || "div", { what: T("Modul dan sambungan") }));

    var d = s.data || {}, units = (d.modules || []).concat(d.apps || []), conns = d.connectors || [];
    var byName = {};
    units.forEach(function (u) { byName[u.name] = u; });
    var items = tab === "modul" ? units : conns;
    var shown = items.filter(function (x) { return matches(x, q) && shownBy(x, filter); });
    var tabs = [{ value: "modul", label: T("Modul"), count: s.data ? units.length : undefined }, { value: "sambungan", label: T("Sambungan"), count: s.data ? conns.length : undefined }];
    var cur = open && items.filter(function (x) { return x.name === open; })[0];

    var body;
    if (s.error) body = h(R.Alert, { tone: "bad", title: T("Katalog tidak bisa dimuat") }, s.error.message);
    else if (s.loading) body = h(R.Skeleton, { lines: 4 });
    else if (!shown.length) body = h(R.EmptyState, { title: q ? "Tidak ada yang cocok dengan “" + q + "”" : tab === "modul" ? T("Belum ada modul di sini") : T("Belum ada sambungan di sini") });
    else body = CATEGORIES.map(function (c) {
      var list = shown.filter(function (x) { return (x.category || "other") === c[0]; });
      if (!list.length) return null;
      return h("section", { key: c[0], className: "ap-cat-group", "data-category": c[0] }, h("h2", null, c[1]),
        h("ul", { className: "ap-cat-list" }, list.map(function (x) {
          return h(Card, { key: x.name, item: x, conn: tab !== "modul", icon: tab === "modul" ? "apps" : "plug", status: tab === "modul" ? unitStatus(x) : connStatus(x), onOpen: function () { setOpen(x.name); } });
        })));
    });

    return h(React.Fragment, null,
      h(R.PageHeader, { title: T("Modul dan sambungan"),
        tabs: h(R.Tabs, { tabs: tabs, value: tab, onChange: function (v) { setTab(v); setOpen(null); } }) }),
      h("div", { className: "rk-shell-content" },
        h("p", { className: "ap-muted" }, tab === "modul" ? T("Bagian usaha yang bisa kamu pakai di Rangka, sudah dipasang atau belum.") : T("Layanan lain yang bisa disambungkan ke Rangka, seperti WhatsApp atau pembayaran.")),
        h("div", { className: "ap-cat-tools" },
          h("input", { type: "search", className: "ap-cat-search", placeholder: tab === "modul" ? T("Cari modul") : T("Cari sambungan"), "aria-label": tab === "modul" ? T("Cari modul") : T("Cari sambungan"), value: q,
            onChange: function (e) { setQ(e.target.value); } }),
          h(R.Segmented, { key: tab, label: T("Saring"), value: filter, onChange: setFilter,
            options: [{ value: "all", label: T("Semua") }, { value: "on", label: T("Terpasang") }, { value: "off", label: T("Belum dipasang") }] })),
        body),
      cur ? h(Detail, { key: cur.name, item: cur, tab: tab, byName: byName, ctx: ctx, onClose: function () { setOpen(null); },
        onProposed: function (cs) { setOpen(null); ctx.showChangeSet(cs); } }) : null);
  };
})(window);
