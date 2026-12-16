/* Rangka Console v0: the control pane of Rangka OS. Plain JS + React UMD + the Rangka design system (window.Rangka).
 * Data comes only through api.js (RangkaConsoleAPI), which speaks CONTRACTS.md or falls back to the demo backend. */
(function () {
  "use strict";
  var React = window.React, h = React.createElement, useState = React.useState, useEffect = React.useEffect, useRef = React.useRef, useMemo = React.useMemo;
  var R = window.Rangka, API = window.RangkaConsoleAPI;
  var api = API({ baseUrl: (window.RANGKA_CONSOLE_CONFIG || {}).baseUrl || "" });
  /* Zafdoz (contract 0020) is the end-user app's assistant (../app/ai.js) mounted here; it only needs aiChat, so it gets the app's API client. */
  var aiApi = window.RangkaAppAPI ? window.RangkaAppAPI({ baseUrl: api.baseUrl }) : null;

  /* ================================================================ formatting */
  function L(x) { return x == null ? "" : typeof x === "string" ? x : (x.id || x.en || ""); }
  function cx() { return Array.prototype.filter.call(arguments, Boolean).join(" "); }
  function num(n) { return n == null || isNaN(n) ? "—" : Number(n).toLocaleString("id-ID"); }
  function pct(n) { return (Math.round(n * 10) / 10).toLocaleString("id-ID") + "%"; }
  var MONTHS = ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"];
  function pad(n) { return (n < 10 ? "0" : "") + n; }
  function dt(iso) { if (!iso) return "—"; var d = new Date(iso); return d.getDate() + " " + MONTHS[d.getMonth()] + " " + d.getFullYear() + " " + pad(d.getHours()) + "." + pad(d.getMinutes()); }
  function hm(iso) { if (!iso) return "—"; var d = new Date(iso); return pad(d.getHours()) + "." + pad(d.getMinutes()); }
  function rel(iso) {
    if (!iso) return "—";
    var s = Math.round((Date.parse(iso) - Date.now()) / 1000), a = Math.abs(s), fut = s > 0, v;
    if (a < 45) return fut ? "sebentar lagi" : "baru saja";
    if (a < 3600) v = Math.round(a / 60) + " menit";
    else if (a < 86400) v = Math.round(a / 3600) + " jam";
    else if (a < 172800 && !fut) return "kemarin";
    else v = Math.round(a / 86400) + " hari";
    return fut ? "dalam " + v : v + " lalu";
  }
  function uptime(s) {
    if (s == null) return "—";
    var d = Math.floor(s / 86400), hh = Math.floor(s % 86400 / 3600), m = Math.floor(s % 3600 / 60);
    return d ? d + " hari " + hh + " jam" : hh ? hh + " jam " + m + " menit" : m + " menit";
  }
  function plural(n, w) { return num(n) + " " + w; }
  function mono(t, cls) { return h("code", { className: cx("cn-mono", cls) }, t); }
  /* The catalogue entry's tier and active environment (contract 0079) as Descriptions rows; values are text or elements,
   * never an element joined into a string. */
  function tierEnvRows(ce) {
    var tier = ce.tier === "verified" ? "Diuji tim Rangka" + (ce.verified_at ? " (" + ce.verified_at + ")" : "")
      : ce.tier === "unofficial" ? "Tidak resmi: " + (L(ce.risk && ce.risk.reason) || "nomor atau akun bisa diblokir")
      : "Komunitas (belum diuji langsung)";
    var others = (ce.environments || []).map(function (e) { return e.name + (e.test ? " (uji)" : ""); }).join(", ");
    var env = ce.environment ? h("span", null, mono(ce.environment), " dari " + others) : "—";
    return [["Tingkat", tier], ["Lingkungan", env]];
  }

  /* ================================================================ vocabulary */
  var CS_STATUS = {
    draft: ["default", "Draf"], proposed: ["info", "Diusulkan"], validated: ["info", "Tervalidasi"], invalid: ["bad", "Tidak valid"],
    previewed: ["new", "Dipratinjau"], approved: ["ok", "Disetujui"], rejected: ["default", "Ditolak"], applied: ["ok", "Diterapkan", true],
    reverted: ["warn", "Dikembalikan"], failed: ["bad", "Gagal", true]
  };
  var RISK = { low: ["ok", "Risiko rendah"], medium: ["warn", "Risiko sedang"], high: ["bad", "Risiko tinggi", true] };
  var AUTHOR = { ai: "Rangka AI", user: "Pengguna", console: "Console", cli: "CLI" };
  var DEPLOY = { dev: "Dev (lokal)", docker: "Docker", helm: "Kubernetes (Helm)", desktop: "Desktop", cloud: "Rangka Cloud", partner: "Mitra", "docker-compose": "Docker Compose" };
  var LAYERS = { 0: "Deploy", 1: "Kernel", 2: "Kapabilitas sistem", 3: "Integrasi", 4: "Organisasi", 5: "Aplikasi", 6: "Presentasi" };
  var JOB_STATE = { available: ["info", "Menunggu"], running: ["new", "Berjalan"], retryable: ["warn", "Dicoba ulang"], completed: ["ok", "Selesai"], discarded: ["bad", "Dibuang"], scheduled: ["default", "Terjadwal"], cancelled: ["default", "Dibatalkan"] };
  var ROLE_LABEL = { owner: "Pemilik", admin: "Admin", sales_manager: "Manajer sales", sales_rep: "Sales" };
  function csLoz(s) { var x = CS_STATUS[s] || ["default", s]; return h(R.Lozenge, { tone: x[0], bold: !!x[2] }, x[1]); }
  function riskLoz(r) { var x = RISK[r] || ["default", r || "—"]; return h(R.Lozenge, { tone: x[0], bold: !!x[2] }, x[1]); }
  function jobLoz(s) { var x = JOB_STATE[s] || ["default", s]; return h(R.Lozenge, { tone: x[0] }, x[1]); }
  function roleLoz(r) { return h(R.Lozenge, { key: r, tone: r === "owner" ? "new" : r === "admin" ? "info" : "default" }, ROLE_LABEL[r] || r); }
  function layerLoz(n) { return h(R.Lozenge, { key: "l" + n }, "Lapis " + n); }
  function authorText(a) { return a ? (a.kind === "ai" ? "Rangka AI" + (a.model ? " (" + a.model + ")" : "") : a.id + " · " + (AUTHOR[a.kind] || a.kind)) : "—"; }

  /* ================================================================ capability health */
  function capGet(status, key) { var c = status && status.capabilities, p = key.split("."); for (var i = 0; c && i < p.length; i++) c = c[p[i]]; return c; }
  function siteCfg(meta) { var c = meta.site && meta.site.config; return (c && Object.keys(c).length ? c : meta.config) || {}; }
  function siteFeatures(meta) { var f = meta.site && meta.site.features; return (f && Object.keys(f).length ? f : meta.features) || {}; }
  function siteSystem(meta) { return (meta.site && meta.site.system) || {}; }
  function approversOf(meta) { return (siteCfg(meta).ai || {}).approvers || ["owner"]; }
  /* schedule last_status is a job state in the kernel (completed, discarded …); older shapes say ok/error */
  function runTone(v) { return !v ? "default" : /^(ok|completed|success)$/.test(v) ? "ok" : /^(error|discarded|failed|cancelled)$/.test(v) ? "bad" : /^(retryable)$/.test(v) ? "warn" : "info"; }
  function runWord(v) { return !v ? "Belum jalan" : { ok: "Berhasil", completed: "Berhasil", success: "Berhasil", error: "Gagal", discarded: "Gagal", failed: "Gagal", cancelled: "Dibatalkan", retryable: "Dicoba ulang", running: "Berjalan", available: "Menunggu" }[v] || v; }
  function capHealth(key, c) {
    if (!c) return { tone: "default", word: "Tidak dilaporkan" };
    if (c.enabled === false) return { tone: "default", word: "Mati" };
    if (c.ok === false) return { tone: "bad", word: "Gangguan" };
    if (key === "queue" && c.counts && (c.counts.discarded || c.counts.retryable)) return { tone: "warn", word: "Perhatian" };
    if (key === "scheduler" && (c.schedules || []).some(function (s) { return runTone(s.last_status) === "bad"; })) return { tone: "warn", word: "Ada gagal" };
    if (/^notify\./.test(key) && c.enabled === false) return { tone: "default", word: "Mati" };
    if (key === "notify.email" && c.driver === "log") return { tone: "warn", word: "Log saja" };
    if (key === "secrets" && (c.missing || []).length) return { tone: "warn", word: "Ada yang kurang" };
    if (/^notify\./.test(key) && c.failed_24h) return { tone: "warn", word: c.failed_24h + " gagal" };
    return { tone: "ok", word: "OK" };
  }
  var CAPS = [["db", "Database", "building"], ["cache", "Cache", "refresh"], ["queue", "Antrean", "menu"], ["scheduler", "Penjadwal", "calendar"], ["realtime", "Realtime", "line"],
    ["files", "Berkas", "attach"], ["search", "Pencarian", "search"], ["notify.email", "Email", "send"], ["notify.push", "Push", "bell"], ["notify.whatsapp", "WhatsApp", "send"],
    ["auth", "Rangka ID", "key"], ["secrets", "Rahasia", "lock"], ["audit", "Audit", "shield"]];

  /* which capabilities a model uses, from the metadata */
  function flowModels(f) {
    var out = [];
    (f.steps || []).forEach(function (s) { ["find", "find_all", "create", "update", "delete"].forEach(function (k) { if (typeof s[k] === "string" && out.indexOf(s[k]) < 0) out.push(s[k]); }); });
    return out;
  }
  function modelCaps(meta, name) {
    var m = (meta.models || {})[name] || {}, out = [];
    if (m.realtime) out.push({ cap: "realtime", label: "Realtime", why: "realtime: true di model ini: layar yang terbuka ikut berubah lewat SSE" });
    Object.keys(meta.dashboards || {}).forEach(function (d) {
      var db = meta.dashboards[d];
      if (db.cache && (db.widgets || []).some(function (w) { return w.model === name; })) out.push({ cap: "cache", label: "Cache", why: "Dasbor " + d + " (cache: " + db.cache + ") menghitung dari model ini", to: "/apps/dashboard/" + d });
    });
    (m.actions || []).forEach(function (a) { if (a.queue) out.push({ cap: "queue", label: "Antrean", why: "Aksi " + a.name + " (" + a.hook + ") berjalan di antrean " + a.queue }); });
    Object.keys(meta.flows || {}).forEach(function (fn) {
      var f = meta.flows[fn]; if (flowModels(f).indexOf(name) < 0) return;
      if (f.schedule) out.push({ cap: "schedule", label: "Jadwal", why: "Flow " + fn + " (" + f.schedule + ") membaca/menulis model ini", to: "/apps/flow/" + fn });
      if (f.on) out.push({ cap: "queue", label: "Antrean", why: "Flow " + fn + " dipicu " + f.on + " dan berjalan sebagai job", to: "/apps/flow/" + fn });
    });
    return out;
  }
  function capLoz(c, i) { return h(R.Lozenge, { key: c.cap + i, tone: c.cap === "realtime" ? "new" : c.cap === "cache" ? "info" : c.cap === "queue" ? "warn" : "ok" }, c.label); }
  function uniqCaps(cs) { var seen = {}; return cs.filter(function (c) { if (seen[c.cap]) return false; seen[c.cap] = 1; return true; }); }

  /* ================================================================ data hook */
  function useLoad(fn, deps) {
    var st = useState({ loading: true, data: null, error: null }), s = st[0], set = st[1], rv = useState(0), rev = rv[0], setRev = rv[1];
    useEffect(function () {
      var live = true; set(function (o) { return { loading: true, data: o.data, error: null }; });
      Promise.resolve().then(fn).then(function (d) { if (live) set({ loading: false, data: d, error: null }); }, function (e) { if (live) set({ loading: false, data: null, error: e }); });
      return function () { live = false; };
    }, (deps || []).concat([rev]));
    return { loading: s.loading, data: s.data, error: s.error, reload: function () { setRev(rev + 1); } };
  }
  function ErrorBox(p) {
    return h(R.Alert, { tone: "bad", title: p.title || "Data tidak bisa dimuat", actions: p.onRetry ? h(R.Button, { size: "sm", icon: "refresh", onClick: p.onRetry }, "Coba lagi") : null },
      (p.error && p.error.message) || String(p.error || ""), p.error && p.error.status ? " (HTTP " + p.error.status + ")" : "");
  }
  function Loading(p) { return h("div", { className: "cn-loading" }, h(R.Skeleton, { lines: p && p.lines || 4 })); }

  /* ================================================================ local components (suggested DS additions) */
  function Section(p) {
    return h("section", { className: cx("cn-sec", p.className), id: p.id },
      h("div", { className: "cn-sec-head" }, h("h2", null, p.title), p.tags || null, p.description ? h("p", null, p.description) : null, p.extra ? h("div", { className: "cn-sec-extra" }, p.extra) : null),
      p.children);
  }

  /* CodeView: .rk text with line numbers; scrolls inside itself */
  function CodeView(p) {
    var lines = (p.text || "").replace(/\n$/, "").split("\n");
    return h("div", { className: "cn-code", role: "region", "aria-label": p.label || "Kode", tabIndex: 0, style: p.maxHeight ? { maxHeight: p.maxHeight } : undefined },
      h("table", null, h("tbody", null, lines.map(function (l, i) {
        return h("tr", { key: i, className: p.highlight && p.highlight.indexOf(i + 1) >= 0 ? "hl" : undefined }, h("td", { className: "ln" }, i + 1), h("td", { className: "tx" }, rkTokens(l)));
      }))));
  }
  /* light .rk highlighting: comments, keys, quoted strings */
  function rkTokens(l) {
    if (!l) return " ";
    var m = /^(\s*)(#.*)$/.exec(l); if (m) return [m[1], h("span", { key: "c", className: "cm" }, m[2])];
    m = /^(\s*(?:- )?)([A-Za-z_$][\w$.-]*)(:)(.*)$/.exec(l);
    if (m) return [m[1], h("span", { key: "k", className: "ky" }, m[2]), m[3], strTokens(m[4])];
    return strTokens(l);
  }
  function strTokens(s) {
    var parts = s.split(/('[^']*'|"[^"]*")/);
    return parts.map(function (x, i) { return i % 2 ? h("span", { key: i, className: "st" }, x) : x; });
  }

  /* DiffView: line diff with both line numbers; unchanged runs fold */
  function DiffView(p) {
    var rows = useMemo(function () { return API.diffLines(p.before || "", p.after || ""); }, [p.before, p.after]);
    var es = useState(false), all = es[0], setAll = es[1];
    var add = rows.filter(function (r) { return r.t === "+"; }).length, del = rows.filter(function (r) { return r.t === "-"; }).length;
    var out = [], CTX = 3;
    if (all) out = rows.map(function (r) { return { r: r }; });
    else {
      var keep = rows.map(function (r, i) { for (var k = Math.max(0, i - CTX); k <= Math.min(rows.length - 1, i + CTX); k++) if (rows[k].t !== " ") return true; return false; });
      var gap = 0;
      rows.forEach(function (r, i) { if (keep[i]) { if (gap) out.push({ gap: gap }); gap = 0; out.push({ r: r }); } else gap++; });
      if (gap) out.push({ gap: gap });
    }
    return h("div", { className: "cn-diff-wrap" },
      h("div", { className: "cn-diff-head" }, p.showPath ? h(R.Icon, { name: "invoice" }) : null, p.showPath ? mono(p.path) : null, h("span", { className: "cn-add" }, "+" + add), h("span", { className: "cn-del" }, "−" + del), h("span", { className: "rk-sp" }),
        h(R.Button, { size: "sm", variant: "quiet", onClick: function () { setAll(!all); } }, all ? "Lipat baris sama" : "Tampilkan semua baris")),
      h("div", { className: "cn-code cn-diff", role: "region", "aria-label": "Perbedaan " + p.path, tabIndex: 0 },
        h("table", null, h("tbody", null, out.map(function (o, i) {
          if (o.gap) return h("tr", { key: "g" + i, className: "gap" }, h("td", { className: "ln" }), h("td", { className: "ln" }), h("td", { className: "sg" }), h("td", { className: "tx" }, "··· " + o.gap + " baris tidak berubah"));
          var r = o.r;
          return h("tr", { key: i, className: r.t === "+" ? "ins" : r.t === "-" ? "del" : undefined },
            h("td", { className: "ln" }, r.a || ""), h("td", { className: "ln" }, r.b || ""), h("td", { className: "sg", "aria-label": r.t === "+" ? "ditambah" : r.t === "-" ? "dihapus" : undefined }, r.t === " " ? "" : r.t === "-" ? "−" : "+"), h("td", { className: "tx" }, rkTokens(r.text)));
        })))));
  }

  /* Meter: usage bar with words, not colour alone */
  function Meter(p) {
    var max = p.max || 0, v = p.value || 0, ratio = max ? Math.min(1, v / max) : 0, tone = p.tone || (ratio >= 0.9 ? "bad" : ratio >= 0.75 ? "warn" : "ok");
    return h("div", { className: "cn-meter" },
      h("div", { className: "cn-meter-top" }, h("span", { className: "l" }, p.label), h("span", { className: "v" }, p.text || (num(v) + (max ? " / " + num(max) : "") + (p.unit ? " " + p.unit : "")))),
      h("div", { className: "cn-meter-bar", role: "meter", "aria-label": p.label, "aria-valuenow": v, "aria-valuemin": 0, "aria-valuemax": max || v },
        h("span", { className: "cn-meter-fill " + tone, style: { width: (max ? ratio * 100 : 0) + "%" } })),
      p.caption ? h("small", null, p.caption) : null);
  }

  /* Timeline: change-set history */
  function Timeline(p) {
    return h("ol", { className: "cn-timeline" }, (p.items || []).slice().reverse().map(function (it, i) {
      var tone = (CS_STATUS[it.status] || ["default"])[0];
      return h("li", { key: i, className: "t-" + tone },
        h("span", { className: "dot", "aria-hidden": "true" }),
        h("div", { className: "b" }, h("div", { className: "t" }, csLoz(it.status), h("span", { className: "by" }, it.by)),
          h("div", { className: "w", title: dt(it.at) }, dt(it.at) + " · " + rel(it.at)), it.note ? h("div", { className: "n" }, it.note) : null));
    }));
  }

  function HChip(p) { return h("button", { type: "button", className: "cn-hchip", onClick: p.onClick, title: p.title }, h("span", { className: "nm" }, p.label), h(R.Lozenge, { tone: p.tone, bold: p.tone === "bad" }, p.word)); }

  function SourcePanel(p) {
    var f = useLoad(function () { return api.file(p.path); }, [p.path, p.rev]);
    var ms = useState("text"), mode = ms[0], setMode = ms[1];
    return h(React.Fragment, null,
      h("div", { className: "cn-src-bar" }, h(R.Icon, { name: "invoice" }), mono(p.path), f.data && f.data.source ? h("span", { className: "cn-muted cn-hide-sm" }, f.data.source) : null, h("span", { className: "rk-sp" }),
        h(R.Segmented, { label: "Tampilan sumber", value: mode, options: [{ value: "text", label: "Teks .rk" }, { value: "parsed", label: "Hasil parse" }], onChange: setMode })),
      f.error ? h(ErrorBox, { error: f.error, onRetry: f.reload }) : !f.data ? h(Loading) :
        mode === "text" ? h(CodeView, { text: f.data.text, label: p.path, maxHeight: p.maxHeight }) : h(CodeView, { text: JSON.stringify(f.data.parsed, null, 2), label: p.path + " (JSON)", maxHeight: p.maxHeight }));
  }

  /* ================================================================ screens registry */
  var SCREENS = [
    { id: "ringkasan", label: "Ringkasan", icon: "dashboard", group: "Ikhtisar" },
    { id: "system", label: "Kapabilitas sistem", icon: "settings", group: "Lapis 0–2 · Kernel dan sistem" },
    { id: "jobs", label: "Monitor job", icon: "time", group: "Lapis 0–2 · Kernel dan sistem" },
    { id: "errors", label: "Log galat", icon: "warning", group: "Lapis 0–2 · Kernel dan sistem" },
    { id: "profiler", label: "Profil permintaan", icon: "time", group: "Lapis 0–2 · Kernel dan sistem" },
    { id: "connectors", label: "Konektor", icon: "plug", group: "Lapis 3 · Integrasi" },
    { id: "webhooks", label: "Webhook keluar", icon: "send", group: "Lapis 3 · Integrasi" },
    { id: "orgs", label: "Organisasi & member", icon: "building", group: "Lapis 4 · Organisasi" },
    { id: "sso", label: "Masuk dengan SSO", icon: "key", group: "Lapis 4 · Organisasi" },
    { id: "apps", label: "App & model", icon: "apps", group: "Lapis 5 · Aplikasi" },
    { id: "processes", label: "Proses", icon: "time", group: "Lapis 5 · Aplikasi" },
    { id: "catalogue", label: "Katalog", icon: "store", group: "Lapis 5 · Aplikasi" },
    { id: "packages", label: "Paket", icon: "store", group: "Lapis 5 · Aplikasi" },
    { id: "scripts", label: "Skrip", icon: "invoice", group: "Lapis 5 · Aplikasi" },
    { id: "appearance", label: "Tampilan", icon: "palette", group: "Lapis 6 · Presentasi" },
    { id: "changesets", label: "Change set", icon: "amend", group: "Tata kelola" },
    { id: "audit", label: "Audit log", icon: "shield", group: "Tata kelola" },
    { id: "sampah", label: "Sampah", icon: "delete", group: "Lapis 4 · Organisasi" }
  ];
  var PINNED = ["ringkasan", "changesets", "audit"];
  /* screens reached from another one: Pemetaan data opens from Konektor (the sidebar marks Konektor) */
  var SUB_SCREENS = { mappings: { id: "mappings", label: "Pemetaan data", icon: "switch", group: "Lapis 3 · Integrasi", parent: "connectors" } };
  function screenOf(id) { return SUB_SCREENS[id] || SCREENS.filter(function (s) { return s.id === id; })[0] || SCREENS[0]; }
  function parseRoute() {
    var p = (location.hash || "#/ringkasan").split("?")[0].replace(/^#\/?/, "").split("/").map(decodeURIComponent); // ?query is read by the screen
    return { screen: p[0] || "ringkasan", parts: p.slice(1) };
  }

  /* ================================================================ Ringkasan */
  function LayerStack(p) {
    var s = p.status || {}, meta = p.meta || {}, caps = s.capabilities || {}, nav = p.nav;
    var conns = s.connectors || [];
    var rows = [
      { n: 6, to: "/appearance", files: "themes/*.rk · layouts/*.rk", chips: [
        { label: "Tema " + ((meta.theme || {}).name || "—"), tone: meta.theme ? "ok" : "default", word: meta.theme ? "Aktif" : "Tidak ada" },
        { label: "Layout " + ((meta.layout || {}).name || "—"), tone: meta.layout && meta.layout.name ? "ok" : "default", word: meta.layout && meta.layout.name ? (meta.layout.shell || "side-only") : "Tidak ada" }] },
      { n: 5, to: "/apps", files: "apps/*/app.rk · models · dashboards · flows", chips: (meta.apps || []).map(function (a) {
        var st = (s.apps || []).filter(function (x) { return x.name === a.name; })[0];
        return { label: a.name + " " + (a.version || ""), tone: st || !s.apps ? "ok" : "warn", word: st || !s.apps ? "Terpasang" : "Tidak dimuat", to: "/apps" };
      }) },
      { n: 4, to: "/orgs", files: "features.rk · config.rk · org di database", chips: [
        { label: plural(s.orgs, "organisasi"), tone: "ok", word: "OK" }, { label: plural(s.members, "member"), tone: "ok", word: "OK" },
        { label: "Paket " + (siteCfg(meta).plan || "—"), tone: (siteFeatures(meta).plans || []).some(function (x) { return x.name === siteCfg(meta).plan; }) ? "ok" : "warn", word: (siteFeatures(meta).plans || []).some(function (x) { return x.name === siteCfg(meta).plan; }) ? "features.rk" : "Tidak ada" },
        { label: "Lapisan perusahaan", tone: "ok", word: Object.keys(meta.models || {}).filter(function (m) { return meta.models[m].overlay; }).length + " overlay", to: "/apps" }] },
      { n: 3, to: "/connectors", files: "connectors/*.rk", chips: conns.length ? conns.map(function (c) { return { label: c.name + " " + (c.version || ""), tone: c.ok === false ? "bad" : c.errors_24h ? "warn" : "ok", word: c.ok === false ? "Gangguan" : c.errors_24h ? c.errors_24h + " galat 24 jam" : "OK" }; })
        : Object.keys(meta.connectors || {}).map(function (n) { return { label: n, tone: "default", word: "Tak dilaporkan" }; }) },
      { n: 2, to: "/system", files: "system.rk", chips: CAPS.map(function (c) { var x = capGet(s, c[0]), hh = capHealth(c[0], x); return { label: c[1] + (x && x.driver ? " · " + x.driver : ""), tone: hh.tone, word: hh.word, to: "/system" }; }) },
      { n: 1, to: "/system", files: "kernel (Go)", chips: [{ label: "Rangka " + (s.version || "—"), tone: s.version ? "ok" : "default", word: s.version ? "Jalan" : "—" }, { label: "Skema " + (s.schema_version || s.schema || "—"), tone: s.schema_version || s.schema ? "ok" : "default", word: "OK" },
        { label: "Aktif " + uptime(s.uptime_s), tone: "ok", word: "Uptime" }] },
      { n: 0, to: "/system", files: "target deploy", chips: s.deploy ? [{ label: DEPLOY[s.deploy.target] || s.deploy.target || "—", tone: "ok", word: s.deploy.nodes ? plural(s.deploy.nodes, "node") : "Jalan" },
        { label: "Mulai " + rel(s.deploy.started_at || s.started_at), tone: "ok", word: "OK" }] : [{ label: "Tidak dilaporkan kernel", tone: "default", word: "—" }] }
    ];
    return h("ol", { className: "cn-stack", "aria-label": "Tumpukan lapis Rangka OS" }, rows.map(function (r) {
      var worst = r.chips.some(function (c) { return c.tone === "bad"; }) ? "bad" : r.chips.some(function (c) { return c.tone === "warn"; }) ? "warn" : "ok";
      return h("li", { key: r.n, className: "cn-layer w-" + worst },
        h("button", { type: "button", className: "cn-layer-head", onClick: function () { nav(r.to); } },
          h("span", { className: "n" }, r.n), h("span", { className: "g" }, h("b", null, LAYERS[r.n]), h("small", null, r.files)), h(R.Icon, { name: "right" })),
        h("div", { className: "cn-layer-chips" }, r.chips.map(function (c, i) { return h(HChip, { key: i, label: c.label, tone: c.tone, word: c.word, onClick: function () { nav(c.to || r.to); } }); })));
    }));
  }

  function Overview(ctx) {
    var s = ctx.status, meta = ctx.meta, cs = ctx.csList || [];
    var audit = useLoad(function () { return api.audit({ limit: 8 }); }, [ctx.csRev]);
    var pending = cs.filter(function (c) { return ["proposed", "validated", "previewed", "approved"].indexOf(c.status) >= 0; });
    var q = (capGet(s, "queue") || {}).counts || {};
    var nModels = Object.keys(meta.models || {}).length, nDash = Object.keys(meta.dashboards || {}).length, nFlows = Object.keys(meta.flows || {}).length;
    return h(React.Fragment, null,
      h(R.PageHeader, { title: "Ringkasan", breadcrumb: ["Rangka Console", "Ringkasan"], onNavigate: function () {},
        tags: [h(R.Lozenge, { key: "s", tone: "info" }, s.site || meta.site || "site")],
        subtitle: "Rangka " + (s.version || "—") + " · aktif " + uptime(s.uptime_s),
        extra: [h(R.Button, { key: "r", icon: "refresh", onClick: ctx.reloadAll }, "Muat ulang")] }),
      h("div", { className: "rk-shell-content" },
        h(R.DashGrid, null,
          h(R.NumberCard, { span: 2, label: "App terpasang", value: (meta.apps || []).length, caption: nModels + " model · " + nDash + " dasbor · " + nFlows + " flow", icon: "apps", onClick: function () { ctx.nav("/apps"); } }),
          h(R.NumberCard, { span: 2, label: "Organisasi", value: s.orgs || 0, caption: plural(s.members, "member"), icon: "building", onClick: function () { ctx.nav("/orgs"); } }),
          h(R.NumberCard, { span: 2, label: "Change set menunggu", value: pending.length, caption: pending.filter(function (c) { return c.status === "previewed"; }).length + " siap disetujui", icon: "amend", onClick: function () { ctx.nav("/changesets"); } }),
          h(R.NumberCard, { span: 2, label: "Job di antrean", value: (q.available || 0) + (q.running || 0) + (q.retryable || 0), caption: (q.retryable || 0) + " dicoba ulang · " + (q.discarded || 0) + " dibuang", icon: "menu", onClick: function () { ctx.nav("/system/queue"); } }),
          h(R.NumberCard, { span: 2, label: "Koneksi realtime", value: (capGet(s, "realtime") || {}).connections || 0, caption: ((capGet(s, "realtime") || {}).transports || []).join(", ") || "—", icon: "line", onClick: function () { ctx.nav("/system/realtime"); } }),
          h(R.NumberCard, { span: 2, label: "Cache hit", value: cacheRate(capGet(s, "cache")), percent: true, caption: num((capGet(s, "cache") || {}).keys) + " kunci", icon: "refresh", onClick: function () { ctx.nav("/system/cache"); } })),
        h(R.Card, { title: "Tumpukan lapis", extra: h("span", { className: "rk-card-sub" }, "Klik lapis untuk membuka detail") }, h(LayerStack, { status: s, meta: meta, nav: ctx.nav })),
        h(R.DashGrid, null,
          h(R.ListCard, { span: 6, title: "Change set terbaru", subtitle: cs.length + " total", columns: [
              { key: "title", label: "Judul", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", null, v), h("small", null, mono(r.id), " · " + rel(r.created_at))); } },
              { key: "status", label: "Status", render: function (v) { return csLoz(v); } }, { key: "risk", label: "Risiko", render: function (v) { return riskLoz(v); } }],
            rows: cs.slice(0, 5), onOpen: function (r) { ctx.nav("/changesets/" + r.id); }, emptyText: "Belum ada change set" }),
          audit.loading && !audit.data ? h(R.ListCard, { span: 6, loading: true, title: "Audit", columns: [], rows: [] }) :
          h(R.ListCard, { span: 6, title: "Audit terbaru", subtitle: h("a", { href: "#/audit", className: "cn-link" }, "Semua"), columns: [
              { key: "summary", label: "Kejadian", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", null, v), h("small", null, mono(r.kind), " · " + r.actor)); } },
              { key: "at", label: "Waktu", render: function (v) { return h("span", { className: "cn-nowrap", title: dt(v) }, rel(v)); } }],
            rows: (audit.data || []).slice(0, 6), onOpen: function () { ctx.nav("/audit"); } }),
          h(R.ListCard, { span: 12, title: "Peristiwa langsung", subtitle: api.mode === "demo" ? "SSE disimulasikan" : "/api/v1/events", columns: [
              { key: "event", label: "Jenis", render: function (v) { return h(R.Lozenge, { tone: v === "changeset" ? "new" : v === "job" ? "warn" : "info" }, v); } },
              { key: "text", label: "Isi", render: function (v) { return h("span", { className: "cn-wrap" }, v); } },
              { key: "at", label: "Waktu", render: function (v) { return h("span", { className: "cn-nowrap" }, hm(v)); } }],
            rows: ctx.live.slice(0, 6), emptyText: "Menunggu peristiwa…" }))));
  }
  function cacheRate(c) { return c && (c.hits + c.misses) ? Math.round(c.hits / (c.hits + c.misses) * 1000) / 10 : 0; }

  /* ================================================================ Kapabilitas sistem */
  function SystemScreen(ctx) {
    var s = ctx.status, caps = s.capabilities || {}, tab = ctx.route.parts[0] === "source" ? "source" : "caps";
    var sysf = useLoad(function () { return api.file("system.rk"); }, [ctx.csRev]);
    var sysrk = (sysf.data && sysf.data.parsed) || siteSystem(ctx.meta);
    var focus = ctx.route.parts[0];
    useEffect(function () { if (focus && focus !== "source") { var el = document.getElementById("cap-" + focus); if (el) el.scrollIntoView({ block: "start" }); } }, [focus]);
    function head(key, label) { var hh = capHealth(key, capGet(s, key)); return [h(R.Lozenge, { key: "h", tone: hh.tone, bold: hh.tone === "bad" }, hh.word)]; }
    function capCard(key, label, items, extra, column) {
      var c = capGet(s, key) || {};
      return h(R.Card, { key: key, className: "cn-cap", title: h("span", { className: "cn-cap-title", id: "cap-" + key.replace(".", "-") }, label, c.driver ? mono(c.driver) : null), extra: head(key, label) },
        items ? h(R.Descriptions, { column: column || 2, items: items }) : null, extra || null);
    }
    var db = caps.db || {}, cache = caps.cache || {}, queue = caps.queue || {}, sch = caps.scheduler || {}, rt = caps.realtime || {}, auth = caps.auth || {}, notify = caps.notify || {};
    var cacheUsers = Object.keys(ctx.meta.dashboards || {}).filter(function (d) { return ctx.meta.dashboards[d].cache; });
    var rtModels = Object.keys(ctx.meta.models || {}).filter(function (m) { return ctx.meta.models[m].realtime; });
    var sysClients = (sysrk.auth || {}).clients || [];
    var clients = (auth.clients || []).length ? auth.clients.map(function (c) { return typeof c === "string" ? Object.assign({ id: c }, sysClients.filter(function (x) { return x.id === c; })[0]) : c; }) : sysClients;
    var pool = db.pool && typeof db.pool === "object" ? db.pool : { max: db.pool, open: db.pool_in_use }, poolMax = pool.max || (sysrk.db || {}).pool;
    var dep = s.deploy || {};
    var content = tab === "source" ? h(R.Card, { title: "system.rk", extra: h("span", { className: "rk-card-sub" }, "Lapis 2 · satu file per instalasi") }, h(SourcePanel, { path: "system.rk", rev: ctx.csRev }))
      : h("div", { className: "cn-grid2" },
        h(R.Card, { className: "cn-span2", title: h("span", { className: "cn-cap-title", id: "cap-kernel" }, "Kernel dan deploy", mono("lapis 0–1")), extra: h(R.Lozenge, { tone: s.version ? "ok" : "default" }, s.version ? "Jalan" : "—") },
          h(R.Descriptions, { column: 3, items: [["Versi", s.version || "—"], ["Skema", s.schema_version || s.schema || "—"], ["Aktif", uptime(s.uptime_s)], ["Mulai", dt(dep.started_at || s.started_at)], ["Target deploy", DEPLOY[dep.target] || dep.target || "Tidak dilaporkan"],
            ["Node", dep.nodes != null ? num(dep.nodes) : "—"], ["Host", dep.host || "—"], ["Image", dep.image ? mono(dep.image) : "—"], ["Go", dep.go || "—"]] })),
        capCard("db", "Database", [["Versi", db.version || "—"], ["Latensi", db.latency_ms != null ? num(db.latency_ms) + " ms" : "—"], ["Isolasi", db.isolation || "—"], ["Ukuran", db.size_mb != null ? num(db.size_mb) + " MB" : "—"]],
          pool.open != null ? h(Meter, { label: "Koneksi pool terbuka", value: pool.open, max: poolMax, caption: pool.idle != null ? num(pool.idle) + " menganggur" : null }) : null),
        capCard("cache", "Cache", [["Kunci", num(cache.keys)], ["Hit / miss", num(cache.hits) + " / " + num(cache.misses)], ["Fallback", (sysrk.cache || {}).fallback || "memory"], ["Dipakai oleh", cacheUsers.length ? cacheUsers.map(function (d) { return d + " (" + ctx.meta.dashboards[d].cache + ")"; }).join(", ") : "—"]],
          h("div", { className: "cn-meters" }, h(Meter, { label: "Hit rate", value: cacheRate(cache), max: 100, text: pct(cacheRate(cache)), tone: cacheRate(cache) >= 80 ? "ok" : "warn" }),
            cache.max_mb ? h(Meter, { label: "Memori", value: cache.used_mb, max: cache.max_mb, unit: "MB" }) : null), 1),
        capCard("realtime", "Realtime", [["Transport", (rt.transports || []).join(", ") || "—"], ["Koneksi", num(rt.connections) + (rt.max_connections ? " / " + num(rt.max_connections) : "")], ["Peristiwa/menit", num(rt.events_per_min)],
          ["Model realtime", rtModels.length ? rtModels.join(", ") : "—"]],
          rt.by_model ? h("div", { className: "cn-chips" }, Object.keys(rt.by_model).map(function (m) { return h("span", { key: m, className: "cn-chip" }, mono(m), " " + num(rt.by_model[m]) + " koneksi"); })) : null),
        capCard("auth", "Rangka ID", [["Issuer", auth.issuer ? mono(auth.issuer) : "—"], ["Sesi aktif", num(auth.sessions)], ["Masa sesi", auth.session_ttl || (sysrk.auth || {}).session_ttl || "—"], ["Dua langkah", auth.two_factor || (sysrk.auth || {}).two_factor || "—"],
          ["Token API", num(auth.tokens)], ["Discovery", auth.issuer ? mono("/.well-known/openid-configuration") : "—"]],
          h("div", { className: "cn-sub" }, h("h3", null, "Klien OIDC"), h("div", { className: "rk-tw" }, h("table", { className: "rk-table cn-mini" },
            h("thead", null, h("tr", null, h("th", null, "Klien"), h("th", null, "Jenis"), h("th", null, "Redirect"), h("th", null, "Scope"))),
            h("tbody", null, clients.map(function (c) {
              return h("tr", { key: c.id }, h("td", { className: "cn-nowrap" }, h("span", { className: "cn-cell-title" }, h("b", null, c.label || c.id), h("small", null, mono(c.id)))), h("td", null, h(R.Lozenge, { tone: c.public ? "info" : "default" }, c.public ? "Publik · PKCE" : "Rahasia")),
                h("td", null, (c.redirect_uris || []).map(function (u) { return h("div", { key: u }, mono(u)); })), h("td", null, h("span", { className: "cn-chips" }, (c.scopes || []).map(function (x) { return h("span", { key: x, className: "cn-chip" }, x); }))));
            }))))), 1),
        h(R.Card, { className: "cn-span2", title: h("span", { className: "cn-cap-title", id: "cap-queue" }, "Antrean", queue.driver ? mono(queue.driver) : null), extra: head("queue") },
          h(R.Descriptions, { column: 4, items: [["Worker", num(queue.busy_workers) + " sibuk / " + num(queue.workers)], ["Coba ulang", num(queue.retries) + "×"], ["Dead letter", queue.dead_letter_after || "—"], ["Selesai", num((queue.counts || {}).completed)]] }),
          h(JobsTable, { counts: queue.counts || {}, csRev: ctx.csRev, live: ctx.live }),
          h("div", { className: "cn-more" }, h(R.Button, { size: "sm", icon: "time", onClick: function () { ctx.nav("/jobs"); } }, "Buka monitor job"))),
        h(R.Card, { className: "cn-span2", title: h("span", { className: "cn-cap-title", id: "cap-scheduler" }, "Penjadwal", sch.driver ? mono(sch.driver) : null), extra: head("scheduler") },
          h(R.Descriptions, { column: 3, items: [["Zona waktu", sch.timezone || (sysrk.scheduler || {}).timezone || "—"], ["Leader", sch.leader === false ? "Bukan node ini" : "Node ini"], ["Jadwal", num((sch.schedules || []).length)]] }),
          h("div", { className: "cn-sub" }, h(R.Table, { card: false, searchPlaceholder: "Cari jadwal…", rows: (sch.schedules || []).map(function (x) { return Object.assign({ id: x.name }, x); }), emptyText: "Tidak ada jadwal",
            onOpen: function (r) { if (r.source && r.source !== "kernel") { var m = /flows\/([a-z0-9_]+)\.rk$/.exec(r.source); if (m) ctx.nav("/apps/flow/" + m[1]); } },
            columns: [{ key: "name", label: "Jadwal", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", null, L(r.label) || v), h("small", null, mono(v))); } },
              { key: "source", label: "Sumber", render: function (v) { return v === "kernel" ? h(R.Lozenge, null, "Kernel") : mono(v); } },
              { key: "cron", label: "Cron", render: function (v) { return mono(v); } },
              { key: "next_run", label: "Berikutnya", render: function (v) { return h("span", { className: "cn-nowrap", title: dt(v) }, rel(v)); } },
              { key: "last_run", label: "Terakhir", render: function (v) { return h("span", { className: "cn-nowrap", title: dt(v) }, rel(v)); } },
              { key: "last_status", label: "Hasil", render: function (v, r) { return h("span", { title: r.last_error || "" }, h(R.Lozenge, { tone: runTone(v) }, runWord(v))); } }] }),
            (sch.schedules || []).filter(function (x) { return x.last_error; }).map(function (x) { return h(R.Alert, { key: x.name, tone: "warn", title: x.name + " gagal " + rel(x.last_run) }, x.last_error); }))),
        h(R.Card, { className: "cn-span2", title: h("span", { className: "cn-cap-title", id: "cap-notify" }, "Notifikasi"), extra: h("span", { className: "rk-card-sub" }, "Driver, bukan konektor") },
          h("div", { className: "rk-tw" }, h("table", { className: "rk-table cn-mini" },
            h("thead", null, h("tr", null, h("th", null, "Kanal"), h("th", null, "Driver"), h("th", null, "Status"), h("th", { className: "rk-num" }, "Terkirim 24 jam"), h("th", { className: "rk-num" }, "Gagal 24 jam"))),
            h("tbody", null, ["email", "push", "sms", "whatsapp"].map(function (k) {
              var c = notify[k]; if (!c) return null; var hh = capHealth("notify." + k, c);
              return h("tr", { key: k }, h("td", null, { email: "Email", push: "Push", sms: "SMS", whatsapp: "WhatsApp" }[k]), h("td", null, mono(c.connector ? "konektor " + c.connector : c.driver || "—")),
                h("td", null, h(R.Lozenge, { tone: hh.tone }, hh.word)), h("td", { className: "rk-num" }, num(c.sent_24h)), h("td", { className: "rk-num" }, num(c.failed_24h)));
            }))))),
        capCard("files", "Berkas", [["Lokasi", (caps.files || {}).path ? mono(caps.files.path) : (caps.files || {}).bucket || "—"], ["Objek", num((caps.files || {}).objects)], ["Terpakai", num((caps.files || {}).used_mb) + " MB"], ["Unggah maks", num((caps.files || {}).max_upload_mb) + " MB"]], null, 1),
        capCard("search", "Pencarian", [["Dokumen", num((caps.search || {}).documents)], ["Vektor", (caps.search || {}).vectors ? "pgvector aktif" : "Mati"]]),
        capCard("secrets", "Rahasia", [["Sumber ${VAR}", (caps.secrets || {}).driver || (sysrk.secrets || {}).driver || "—"], ["Belum diisi", ((caps.secrets || {}).missing || []).length ? h("span", { className: "cn-chips" }, caps.secrets.missing.map(function (x) { return h("span", { key: x, className: "cn-chip" }, mono(x)); })) : "Tidak ada"]], null, 1),
        capCard("audit", "Audit dan observabilitas", [["Retensi", num((caps.audit || {}).retention_days) + " hari"], ["Entri", num((caps.audit || {}).entries)], ["Log level", ((caps.observability || {}).log_level) || "—"],
          ["Metrik Prometheus", (caps.observability || {}).metrics ? "Aktif di /metrics" : "Mati"], ["Ekspor OTLP", ((caps.observability || {}).otlp || {}).enabled ? "Aktif" : "Mati"],
          ["Galat terbuka", (caps.observability || {}).errors_open != null ? h(R.Button, { size: "sm", variant: "quiet", onClick: function () { ctx.nav("/errors"); } }, num(caps.observability.errors_open)) : "—"]]));
    return h(React.Fragment, null,
      h(R.PageHeader, { title: "Kapabilitas sistem", breadcrumb: ["Rangka Console", "Lapis 0–2", "Kapabilitas sistem"], onNavigate: function () {},
        subtitle: "Driver dari system.rk dan kesehatannya saat ini",
        extra: [h(R.Button, { key: "r", icon: "refresh", onClick: ctx.reloadAll }, "Muat ulang")],
        tabs: h(R.Tabs, { key: tab, value: tab, tabs: [{ value: "caps", label: "Kapabilitas", count: CAPS.length }, { value: "source", label: "Sumber system.rk" }], onChange: function (v) { ctx.nav(v === "source" ? "/system/source" : "/system"); } }) }),
      h("div", { className: "rk-shell-content" }, content));
  }

  function JobsTable(p) {
    var fs = useState({}), f = fs[0], setF = fs[1];
    var states = f.state || [], single = states.length === 1 ? states[0] : null;
    var jobs = useLoad(function () { return api.jobs(single); }, [single, p.csRev, Math.floor(p.live.length / 3)]);
    var rows = (jobs.data || []).filter(function (j) { return (!states.length || states.indexOf(j.state) >= 0) && (!(f.kind || []).length || f.kind.indexOf(j.kind) >= 0); });
    var kinds = []; (jobs.data || []).forEach(function (j) { if (kinds.indexOf(j.kind) < 0) kinds.push(j.kind); });
    var ps = useState(1), page = ps[0], setPage = ps[1], SIZE = 10, pages = Math.max(1, Math.ceil(rows.length / SIZE)), pg = Math.min(page, pages);
    var filters = h(R.FilterBar, { key: "fb", search: false, value: f, onChange: function (v) { setF(v); setPage(1); }, filters: [
      { key: "state", label: "Status", options: Object.keys(JOB_STATE).filter(function (k) { return p.counts[k] != null; }).map(function (k) { return { value: k, label: JOB_STATE[k][1], tone: JOB_STATE[k][0] === "default" ? undefined : JOB_STATE[k][0], count: p.counts[k] }; }) },
      { key: "kind", label: "Jenis", options: kinds.map(function (k) { return { value: k, label: k }; }) }] });
    return h("div", { className: "cn-sub" },
      h("div", { className: "cn-counts", role: "list", "aria-label": "Jumlah job per status" }, Object.keys(JOB_STATE).filter(function (k) { return p.counts[k] != null; }).map(function (k) {
        return h("button", { key: k, type: "button", role: "listitem", className: cx("cn-count", states.indexOf(k) >= 0 && "on"), onClick: function () { setF(Object.assign({}, f, { state: states.length === 1 && states[0] === k ? [] : [k] })); setPage(1); } },
          h("b", null, num(p.counts[k])), jobLoz(k));
      })),
      jobs.error ? h(ErrorBox, { error: jobs.error, onRetry: jobs.reload }) :
      h(R.Table, { key: "jt" + rows.length + pg + JSON.stringify(f), card: false, loading: jobs.loading && !jobs.data, loadingRows: 5, filters: filters, searchPlaceholder: "Cari job…", emptyText: "Tidak ada job dengan filter ini",
        rows: rows.slice((pg - 1) * SIZE, pg * SIZE).map(function (j) { return Object.assign({}, j, { argstxt: JSON.stringify(j.args || {}) }); }),
        pagination: rows.length > SIZE ? h(R.Pagination, { total: rows.length, page: pg, pageSize: SIZE, jumper: false, onChange: setPage }) : null,
        columns: [{ key: "id", label: "Job", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", null, mono(r.kind)), h("small", null, v + (r.org ? " · " + r.org : ""))); } },
          { key: "state", label: "Status", render: function (v) { return jobLoz(v); } },
          { key: "attempt", label: "Percobaan", numeric: true, render: function (v, r) { return num(v) + "/" + num(r.max_attempts); } },
          { key: "argstxt", label: "Argumen / galat", render: function (v, r) { return r.error ? h("span", { className: "cn-err" }, r.error) : h("span", { className: "cn-muted cn-wrap" }, mono(v === "{}" ? "—" : v)); } },
          { key: "created_at", label: "Dibuat", render: function (v, r) { return h("span", { className: "cn-nowrap", title: dt(v) }, rel(r.state === "available" || r.state === "retryable" ? r.scheduled_at : v)); } }] }));
  }

  /* ================================================================ App & model */
  function AppsScreen(ctx) {
    var parts = ctx.route.parts, meta = ctx.meta;
    if (parts[0] === "model" && parts[1]) return h(ModelDetail, Object.assign({ name: parts[1], tab: parts[2] }, ctx));
    if ((parts[0] === "dashboard" || parts[0] === "flow" || parts[0] === "role" || parts[0] === "app") && parts[1]) return h(ArtifactDetail, Object.assign({ kind: parts[0], name: parts[1] }, ctx));
    var apps = meta.apps || [];
    return h(React.Fragment, null,
      h(R.PageHeader, { title: "App & model", breadcrumb: ["Rangka Console", "Lapis 5", "App & model"], onNavigate: function () {},
        subtitle: apps.length + " app · " + Object.keys(meta.models || {}).length + " model · " + Object.keys(meta.dashboards || {}).length + " dasbor · " + Object.keys(meta.flows || {}).length + " flow" }),
      h("div", { className: "rk-shell-content" }, apps.map(function (a) {
        var rows = [{ id: "app:" + a.name, kind: "app", name: "app", label: "Manifest " + L(a.title), caps: [], info: (a.menu || []).map(function (g) { return L(g.group); }).join(", ") }];
        Object.keys(meta.models || {}).filter(function (m) { return meta.models[m].app === a.name; }).forEach(function (m) {
          var md = meta.models[m];
          var nx = (md.fields || []).filter(function (f) { return /^x_/.test(f.name); }).length;
          rows.push({ id: "model:" + m, kind: "model", name: m, label: L(md.label), caps: uniqCaps(modelCaps(meta, m)), info: ((md.fields || []).length - (md.overlay ? nx : 0)) + " field" + ((md.rules || []).length ? " · " + md.rules.length + " aturan" : "") + (md.is_submittable ? " · bisa diajukan" : "") });
          if (md.overlay) rows.push({ id: "overlay:" + m, kind: "overlay", name: md.overlay, label: "Lapisan perusahaan · " + L(md.label), caps: [], info: nx + " field x_ · lapis 4" });
        });
        (a.dashboards || []).forEach(function (d) { var db = (meta.dashboards || {})[d] || {}; rows.push({ id: "dashboard:" + d, kind: "dashboard", name: d, label: L(db.label), caps: db.cache ? [{ cap: "cache", label: "Cache " + db.cache }] : [], info: (db.widgets || []).length + " widget" }); });
        Object.keys(meta.flows || {}).filter(function (f) { return meta.flows[f].app === a.name; }).forEach(function (f) {
          var fl = meta.flows[f]; rows.push({ id: "flow:" + f, kind: "flow", name: f, label: L(fl.label), caps: fl.schedule ? [{ cap: "schedule", label: "Jadwal" }] : fl.on ? [{ cap: "queue", label: "Antrean" }] : [], info: fl.schedule ? "cron " + fl.schedule : fl.on ? "pada " + fl.on : "" });
        });
        Object.keys(meta.roles || {}).filter(function (r) { return meta.roles[r].app === a.name; }).forEach(function (r) { rows.push({ id: "role:" + r, kind: "role", name: r, label: L(meta.roles[r].label), caps: [], info: L(meta.roles[r].description) }); });
        var KIND = { app: ["default", "App"], model: ["info", "Model"], overlay: ["new", "Perusahaan"], dashboard: ["new", "Dasbor"], flow: ["warn", "Flow"], role: ["default", "Peran"] };
        return h(R.ListCard, { key: a.name, title: L(a.title) + " · " + a.name + " " + (a.version || ""), subtitle: Object.keys(a.requires || {}).map(function (k) { return k + " " + a.requires[k]; }).join(" · "),
          columns: [{ key: "kind", label: "Jenis", render: function (v) { return h(R.Lozenge, { tone: KIND[v][0] }, KIND[v][1]); } },
            { key: "label", label: "Nama", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", null, v), h("small", null, mono(r.kind === "app" ? "apps/" + a.name + "/app.rk" : r.name))); } },
            { key: "info", label: "Isi", render: function (v) { return h("span", { className: "cn-muted cn-wrap" }, v); } },
            { key: "caps", label: "Kapabilitas", render: function (v) { return v.length ? h("span", { className: "cn-chips" }, v.map(capLoz)) : h("span", { className: "cn-faint" }, "—"); } }],
          rows: rows, onOpen: function (r) { var p = r.id.split(":"); ctx.nav(p[0] === "model" ? "/apps/model/" + p[1] : p[0] === "overlay" ? "/apps/model/" + p[1] + "/fields" : p[0] === "app" ? "/apps/app/" + a.name : "/apps/" + p[0] + "/" + p[1]); } });
      })));
  }

  function fieldFlags(f) {
    var out = [];
    if (f.required) out.push(h(R.Lozenge, { key: "r", tone: "info" }, "Wajib"));
    if (f.in_list) out.push(h(R.Lozenge, { key: "l" }, "Di daftar"));
    if (f.read_only) out.push(h(R.Lozenge, { key: "ro" }, "Hanya baca"));
    if (f.chip) out.push(h(R.Lozenge, { key: "c" }, "Chip"));
    if (/^x_/.test(f.name)) out.push(h(R.Lozenge, { key: "x", tone: "new" }, "Lapis perusahaan"));
    return out;
  }
  function fieldTable(key, fields, empty) {
    if (!fields.length) return h("p", { className: "cn-empty-line" }, empty);
    return h(R.Table, { key: key + fields.length, card: false, searchPlaceholder: "Cari field…", rows: fields.map(function (f, i) { return Object.assign({ id: f.name, idx: i + 1, lbl: L(f.label), target: f.to || f.of || "", expr: f.compute || f.default || f.depends_on || "" }, f); }),
      columns: [{ key: "idx", label: "#", numeric: true },
        { key: "name", label: "Field", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", null, r.lbl || v), h("small", null, mono(v))); } },
        { key: "type", label: "Tipe", render: function (v, r) { return h("span", { className: "cn-nowrap" }, mono(v), r.target ? h("span", { className: "cn-muted" }, " → ", mono(r.target)) : null); } },
        { key: "expr", label: "Ekspresi", render: function (v, r) { return r.compute ? h("span", { className: "cn-expr" }, h("small", null, "compute"), mono(r.compute)) : r.default ? h("span", { className: "cn-expr" }, h("small", null, "default"), mono(r.default)) : r.depends_on ? h("span", { className: "cn-expr" }, h("small", null, "depends_on"), mono(r.depends_on)) : h("span", { className: "cn-faint" }, "—"); } },
        { key: "required", label: "Sifat", sortable: false, render: function (v, r) { return h("span", { className: "cn-chips" }, fieldFlags(r)); } }] });
  }
  function rulesTable(rules, empty) {
    return miniTable(["Nama", "Saat", "Tingkat", "Cek (CEL)", "Pesan"], rules.map(function (r) {
      return [mono(r.name), r.on || "save", h(R.Lozenge, { tone: r.level === "warn" ? "warn" : "bad" }, r.level === "warn" ? "Peringatan" : "Galat"), mono(r.check), L(r.message)];
    }), empty);
  }
  function ModelDetail(ctx) {
    var meta = ctx.meta, m = (meta.models || {})[ctx.name], ovPath = m && m.overlay;
    var ovf = useLoad(function () { return ovPath ? api.file(ovPath) : Promise.resolve(null); }, [ovPath, ctx.csRev]);
    if (!m) return h("div", { className: "rk-shell-content" }, h(R.EmptyState, { title: "Model " + ctx.name + " tidak ada", actions: h(R.Button, { onClick: function () { ctx.nav("/apps"); } }, "Kembali ke daftar") }));
    var app = (meta.apps || []).filter(function (a) { return a.name === m.app; })[0] || { title: m.app };
    var path = "apps/" + m.app + "/models/" + m.name + ".rk", tab = ctx.tab || "fields", caps = modelCaps(meta, m.name);
    /* the kernel serves the model with its overlay merged in; split it back using the overlay file (x_ names as fallback) */
    var ov = (ovf.data && ovf.data.parsed) || null;
    var ovFieldNames = ov ? (ov.fields || []).map(function (f) { return f.name; }) : ovPath ? (m.fields || []).filter(function (f) { return /^x_/.test(f.name); }).map(function (f) { return f.name; }) : [];
    var ovRuleNames = ov ? (ov.rules || []).map(function (r) { return r.name; }) : [];
    var appFields = (m.fields || []).filter(function (f) { return ovFieldNames.indexOf(f.name) < 0; }), ovFields = (m.fields || []).filter(function (f) { return ovFieldNames.indexOf(f.name) >= 0; });
    var appRules = (m.rules || []).filter(function (r) { return ovRuleNames.indexOf(r.name) < 0; }), ovRules = (m.rules || []).filter(function (r) { return ovRuleNames.indexOf(r.name) >= 0; });
    function companyCard(inner) {
      return h(R.Card, { title: h("span", { className: "cn-cap-title" }, "Lapisan perusahaan", h(R.Lozenge, { tone: "new" }, "Lapis 4")),
        extra: h(R.Button, { size: "sm", variant: "link", onClick: function () { ctx.nav("/apps/model/" + m.name + "/source"); } }, ovPath) },
        h("p", { className: "cn-note cn-note-top" }, "Ditambahkan organisasi di ", mono(ovPath), ", digabung kernel ke model app saat dimuat. Upgrade app ", mono(m.app), " tidak menyentuhnya; field x_ disimpan di kolom x (JSONB)."), inner);
    }
    var body;
    if (tab === "fields") {
      body = h("div", { className: "cn-stackv" },
        ovPath ? h(Section, { title: "Field app " + m.app, tags: h(R.Badge, null, appFields.length) }, fieldTable("fa" + m.name, appFields, "Tidak ada field")) : fieldTable("fa" + m.name, appFields, "Tidak ada field"),
        ovPath ? companyCard(ovf.loading && !ovf.data ? h(Loading) : fieldTable("fo" + m.name, ovFields, "Overlay ini tidak menambah field")) : null);
    } else if (tab === "views") {
      var v = m.views || {}, ovAdd = ((ov && ov.views) || {}), added = ((ovAdd.form || {}).add || []).concat((ovAdd.list || {}).add || []).map(function (a) { return a.field; });
      body = h("div", { className: "cn-grid2" },
        h(R.Card, { title: "Daftar", extra: h(R.Lozenge, { tone: v.default === "list" || !v.default ? "info" : "default" }, v.default === "list" || !v.default ? "Bawaan" : "Daftar") },
          v.list ? h(R.Descriptions, { column: 1, items: [["Kolom", h("span", { className: "cn-chips" }, (v.list.columns || []).map(function (c) { return h("span", { key: c, className: cx("cn-chip", added.indexOf(c) >= 0 && "cn-chip-new") }, mono(c)); }))], ["Urutan", v.list.sort ? mono(v.list.sort) : "—"]] }) : h("p", { className: "cn-muted" }, "Kolom dari field in_list.")),
        h(R.Card, { title: "Papan (kanban)", extra: v.kanban ? h(R.Lozenge, { tone: v.default === "kanban" ? "info" : "default" }, v.default === "kanban" ? "Bawaan" : "Ada") : null },
          v.kanban ? h(R.Descriptions, { column: 1, items: [["Kelompok", mono(v.kanban.group_by)], ["Judul kartu", mono(v.kanban.title || "—")], ["Isi kartu", (v.kanban.card || []).join(", ") || "—"], ["Jumlah", v.kanban.sum ? mono(v.kanban.sum) : "—"]] }) : h("p", { className: "cn-muted" }, "Tidak ada papan.")),
        h(R.Card, { className: "cn-span2", title: "Form", extra: added.length ? h("span", { className: "cn-chips" }, h(R.Lozenge, { tone: "new" }, "Lapisan perusahaan"), h("span", { className: "rk-card-sub" }, "ditandai ungu")) : null },
          v.form && v.form.layout ? h("div", { className: "cn-form-prev" }, v.form.layout.map(function (sec, i) {
          var cols = sec.columns || [sec.fields || []];
          return h("div", { key: i, className: "cn-form-sec" }, h("b", null, L(sec.section) || "Rincian"), h("div", { className: "cn-form-cols", style: { gridTemplateColumns: "repeat(" + cols.length + ", minmax(0, 1fr))" } },
            cols.map(function (c, j) { return h("div", { key: j }, c.map(function (fn) { var fd = (m.fields || []).filter(function (x) { return x.name === fn; })[0]; return h("div", { key: fn, className: cx("cn-form-field", !fd && "bad", ovFieldNames.indexOf(fn) >= 0 && "company") }, h("span", null, fd ? L(fd.label) : fn), mono(fd ? fd.type : "tidak ada")); })); })));
        })) : h("p", { className: "cn-muted" }, "Form dibuat dari urutan field.")));
    } else if (tab === "rules") {
      body = h("div", { className: "cn-stackv" },
        h(R.Card, { title: "Aturan app (" + appRules.length + ")", flush: true }, rulesTable(appRules, "Tidak ada aturan")),
        ovPath ? companyCard(rulesTable(ovRules, "Overlay ini tidak menambah aturan")) : null,
        h(R.Card, { title: "Aksi dan otomasi", flush: true }, miniTable(["Nama", "Jenis", "Hook", "Syarat"], (m.actions || []).map(function (a) { return [h("span", { className: "cn-cell-title" }, h("b", null, L(a.label)), h("small", null, mono(a.name))), "Aksi" + (a.queue ? " · antrean " + a.queue : ""), mono(a.hook), a.if ? mono(a.if) : "—"]; })
          .concat((m.automations || []).map(function (a) { return [mono(a.name), "Otomasi · " + a.when, mono(a.do), a.if ? mono(a.if) : "—"]; })), "Tidak ada aksi atau otomasi")),
        h(R.Card, { title: "Izin", flush: true }, miniTable(["Peran", "Baca", "Buat", "Ubah", "Hapus", "Ekspor", "Syarat"], (m.permissions || []).map(function (p) {
          function yn(x) { return x ? h(R.Icon, { name: "check", label: "Ya" }) : h("span", { className: "cn-faint" }, "—"); }
          return [roleLoz(p.role), yn(p.read), yn(p.create), yn(p.write), yn(p.delete), yn(p.export), p.if ? mono(p.if) : "—"];
        }), "Semua peran memakai izin bawaan")));
    } else if (tab === "caps") {
      body = h(R.Card, { title: "Kapabilitas yang dipakai model ini" }, caps.length ? h("ul", { className: "cn-caplist" }, caps.map(function (c, i) {
        return h("li", { key: i }, capLoz(c, i), h("span", null, c.why), c.to ? h(R.Button, { size: "sm", variant: "link", onClick: function () { ctx.nav(c.to); } }, "Buka") : null);
      })) : h("p", { className: "cn-muted" }, "Model ini hanya memakai database. Tambah realtime: true, cache di dasbor, atau flow dengan schedule: untuk memakai kapabilitas lain."),
        h("p", { className: "cn-note" }, "Driver tiap kapabilitas ditentukan system.rk, bukan file app. ", h("a", { href: "#/system", className: "cn-link" }, "Lihat kapabilitas sistem")));
    } else body = h("div", { className: "cn-stackv" }, h(R.Card, { title: "Sumber app" }, h(SourcePanel, { path: path, rev: ctx.csRev })),
      ovPath ? companyCard(h(SourcePanel, { path: ovPath, rev: ctx.csRev })) : null);
    return h(React.Fragment, null,
      h(R.PageHeader, { title: L(m.label) || m.name, breadcrumb: ["App & model", L(app.title) + " (" + m.app + ")", L(m.label)], onNavigate: function (i) { if (i < 2) ctx.nav("/apps"); }, onBack: function () { ctx.nav("/apps"); },
        tags: [mono(m.name, "cn-tag"), m.is_submittable ? h(R.Lozenge, { key: "s", tone: "info" }, "Bisa diajukan") : null, ovPath ? h(R.Lozenge, { key: "o", tone: "new" }, "+ lapisan perusahaan") : null].concat(uniqCaps(caps).map(capLoz)),
        subtitle: appFields.length + " field app" + (ovFields.length ? " + " + ovFields.length + " perusahaan" : "") + " · tabel r_" + m.name + (m.naming ? " · penomoran " + (typeof m.naming === "object" ? (m.naming.pattern || (m.naming.series ? "seri " + m.naming.series : "")) : m.naming) : ""),
        tabs: h(R.Tabs, { key: tab, value: tab, onChange: function (t) { ctx.nav("/apps/model/" + m.name + "/" + t); }, tabs: [{ value: "fields", label: "Field", count: (m.fields || []).length },
          { value: "views", label: "Tampilan" }, { value: "rules", label: "Aturan dan izin", count: (m.rules || []).length }, { value: "caps", label: "Kapabilitas", count: caps.length }, { value: "source", label: "Sumber .rk" }] }) }),
      h("div", { className: "rk-shell-content" }, body));
  }
  function miniTable(cols, rows, empty) {
    if (!rows.length) return h("p", { className: "cn-empty-line" }, empty);
    return h("div", { className: "rk-tw" }, h("table", { className: "rk-table cn-mini" }, h("thead", null, h("tr", null, cols.map(function (c) { return h("th", { key: c }, c); }))),
      h("tbody", null, rows.map(function (r, i) { return h("tr", { key: i }, r.map(function (c, j) { return h("td", { key: j }, c); })); }))));
  }
  function ArtifactDetail(ctx) {
    var meta = ctx.meta, k = ctx.kind, n = ctx.name, item, path, app, info;
    if (k === "app") { item = (meta.apps || []).filter(function (a) { return a.name === n; })[0]; path = "apps/" + n + "/app.rk"; app = n; }
    else { item = (meta[k === "dashboard" ? "dashboards" : k === "flow" ? "flows" : "roles"] || {})[n]; app = item && item.app; path = "apps/" + app + "/" + k + "s/" + n + ".rk"; }
    if (!item) return h("div", { className: "rk-shell-content" }, h(R.EmptyState, { title: n + " tidak ditemukan", actions: h(R.Button, { onClick: function () { ctx.nav("/apps"); } }, "Kembali") }));
    var title = k === "app" ? "App " + L(item.title) : L(item.label) || n;
    if (k === "dashboard") info = h(R.Card, { title: "Widget (" + (item.widgets || []).length + ")", flush: true, extra: item.cache ? h(R.Lozenge, { tone: "info" }, "Cache " + item.cache) : null },
      miniTable(["Widget", "Jenis", "Model", "Hitung", "Filter", "Lebar"], (item.widgets || []).map(function (w) {
        return [h("span", { className: "cn-cell-title" }, h("b", null, L(w.label)), h("small", null, mono(w.name))), w.type + (w.chart ? " · " + w.chart : ""), h("a", { href: "#/apps/model/" + w.model, className: "cn-link" }, w.model),
          (w.aggregate || "count") + (w.field ? "(" + w.field + ")" : "") + (w.group_by ? " per " + w.group_by : ""), w.filter ? mono(w.filter) : "—", num(w.span || 3)];
      })));
    if (k === "flow") info = h(R.Card, { title: "Pemicu dan langkah" },
      h(R.Descriptions, { column: 2, items: [["Pemicu", item.schedule ? h("span", null, "Jadwal ", mono(item.schedule)) : item.on ? h("span", null, "Peristiwa ", mono(item.on)) : "Manual"],
        ["Kapabilitas", item.schedule ? "Penjadwal → antrean" : item.on ? "Konektor → antrean" : "—"], ["Model", flowModels(item).map(function (x) { return x; }).join(", ") || "—"], ["Idempoten", item.idempotency ? mono(item.idempotency) : "—"]] }),
      h("ol", { className: "cn-steps" }, (item.steps || []).map(function (s, i) {
        var verb = Object.keys(s).filter(function (x) { return ["find", "find_all", "create", "update", "notify", "if"].indexOf(x) >= 0; });
        return h("li", { key: i }, h("span", { className: "n" }, i + 1), h("div", null, verb.map(function (v) { return h("span", { key: v, className: "cn-step-k" }, h(R.Lozenge, { tone: v === "if" ? "warn" : v === "create" ? "ok" : "info" }, v), " ", mono(typeof s[v] === "string" ? s[v] : JSON.stringify(s[v]))); }),
          s.where ? h("div", { className: "cn-muted" }, "where ", mono(s.where)) : null, s.as ? h("div", { className: "cn-muted" }, "as ", mono(s.as)) : null));
      })));
    if (k === "app") info = h(R.Card, { title: "Manifest" }, h(R.Descriptions, { column: 2, items: [["Versi", item.version || "—"], ["Butuh", Object.keys(item.requires || {}).map(function (x) { return x + " " + item.requires[x]; }).join(", ") || "—"],
      ["Opsional", Object.keys(item.optional || {}).map(function (x) { return x + " " + item.optional[x]; }).join(", ") || "—"], ["Hook", (item.hooks || []).join(", ") || "—"], ["Menu", (item.menu || []).map(function (g) { return L(g.group) + ": " + g.items.join(", "); }).join(" · ")], ["Dasbor", (item.dashboards || []).join(", ") || "—"]] }));
    if (k === "role") info = h(R.Card, { title: "Peran" }, h(R.Descriptions, { column: 1, items: [["Nama", mono(item.name)], ["Label", L(item.label)], ["Deskripsi", L(item.description) || "—"]] }));
    return h(React.Fragment, null,
      h(R.PageHeader, { title: title, breadcrumb: ["App & model", app, n], onNavigate: function (i) { if (i < 2) ctx.nav("/apps"); }, onBack: function () { ctx.nav("/apps"); }, tags: [mono(path, "cn-tag")] }),
      h("div", { className: "rk-shell-content" }, info, h(R.Card, { title: "Sumber" }, h(SourcePanel, { path: path, rev: ctx.csRev }))));
  }

  /* ================================================================ Proses (process canvas, contract 0014) */
  function ProcessesScreen(ctx) {
    var name = ctx.route.parts[0];
    if (name) return h(ProcessDetail, Object.assign({ name: name }, ctx));
    var list = useLoad(function () { return api.processes(); }, [ctx.csRev]);
    var rows = (list.data || []).map(function (x) { return Object.assign({ id: x.name, lbl: L(x.label) || x.name }, x); });
    return h(React.Fragment, null,
      h(R.PageHeader, { title: "Proses", breadcrumb: ["Rangka Console", "Lapis 5", "Proses"], onNavigate: function () {},
        subtitle: "Satu proses bisnis sebagai tahap yang bisa dibuka di tempat. Perubahan dari kanvas menjadi change set." }),
      h("div", { className: "rk-shell-content" }, list.error ? h(ErrorBox, { error: list.error, onRetry: list.reload }) :
        h(R.Card, { flush: true, title: "Proses (" + rows.length + ")" }, !list.data ? h(Loading) : !rows.length ? h("p", { className: "cn-empty-line cn-card-pad" }, "Belum ada proses yang bisa kamu lihat.") :
          h(R.Table, { card: false, searchPlaceholder: "Cari proses…", rows: rows, onOpen: function (r) { ctx.nav("/processes/" + encodeURIComponent(r.name)); }, emptyText: "Tidak ada proses",
            columns: [
              { key: "lbl", label: "Proses", render: function (v, r) { return h("a", { className: "cn-cell-title cn-link", href: "#/processes/" + encodeURIComponent(r.name), onClick: function (e) { e.stopPropagation(); } }, h("b", null, v), h("small", null, mono(r.name))); } },
              { key: "stages", label: "Tahap", numeric: true },
              { key: "inferred", label: "Asal", sortable: false, render: function (v) { return v ? h(R.Lozenge, { tone: "new" }, "Disimpulkan") : h(R.Lozenge, null, "Dideklarasikan"); } },
              { key: "source", label: "Sumber", sortable: false, render: function (v) { return v && v.file ? mono(v.file) : h("span", { className: "cn-faint" }, "—"); } }] }))));
  }
  function ProcessDetail(ctx) {
    var name = ctx.name, parts = ctx.route.parts, srcPath = parts[1] === "source" ? parts.slice(2).join("/") : "";
    var lb = useState(null), loaded = lb[0], setLoaded = lb[1]; // {name, label} of the graph once it has loaded
    var csChanged = useRef(ctx.csChanged);
    csChanged.current = ctx.csChanged;
    var adapter = useMemo(function () {
      var demo = api.mode === "demo";
      return {
        get: function (n) { return api.process(n).then(function (g) { setLoaded({ name: n, label: L(g && g.label) }); return g; }); },
        ops: function (n, edits) { return api.processOps(n, edits); },
        propose: function (title, ops) {
          if (demo) return Promise.resolve({ id: "cs_demo", status: "proposed" });
          // a new change set: refresh the change-set list and count like the other propose paths
          return api.proposeChangeset({ title: title, ops: ops }).then(function (cs) { if (csChanged.current) csChanged.current(); return cs; });
        },
        saveLayout: function (n, layout) { return api.saveProcessLayout(n, layout); }
      };
    }, []);
    var RC = window.RangkaCanvas;
    return h(React.Fragment, null,
      h(R.PageHeader, { title: (loaded && loaded.name === name && loaded.label) || name, breadcrumb: ["Proses", (loaded && loaded.name === name && loaded.label) || name], onNavigate: function (i) { if (i < 1) ctx.nav("/processes"); }, onBack: function () { ctx.nav("/processes"); },
        subtitle: "Buka tahap untuk melihat isinya. Ubah nilai di panel samping, lalu usulkan: hasilnya change set." }),
      h("div", { className: "cn-canvas-wrap" }, RC ? h(RC.Mounted, { api: adapter, process: name, lang: "id", readOnly: false,
        sourceHref: function (src) { return src && src.file ? "#/processes/" + encodeURIComponent(name) + "/source/" + src.file.split("/").map(encodeURIComponent).join("/") : null; },
        changesetHref: function (id) { return api.mode === "demo" ? "#/changesets" : "#/changesets/" + encodeURIComponent(id); } })
        : h(ErrorBox, { title: "Kanvas tidak termuat", error: { message: "../canvas/canvas.js tidak ditemukan." } })),
      srcPath ? h(R.Drawer, { title: "Sumber", subtitle: srcPath, icon: "invoice", wide: true, onClose: function () { ctx.nav("/processes/" + encodeURIComponent(name)); } },
        h(R.DrawerSection, null, h(SourcePanel, { path: srcPath }))) : null);
  }

  /* ================================================================ Change sets */
  function ChangesetList(ctx) {
    var cs = ctx.csList || [], fs = useState({}), f = fs[0], setF = fs[1];
    if (ctx.route.parts[0]) return h(ChangesetDetail, Object.assign({ id: ctx.route.parts[0] }, ctx));
    function count(k, v) { return cs.filter(function (c) { return k === "author" ? c.author && c.author.kind === v : c[k] === v; }).length; }
    var rows = cs.filter(function (c) {
      return (!(f.status || []).length || f.status.indexOf(c.status) >= 0) && (!(f.risk || []).length || f.risk.indexOf(c.risk) >= 0) && (!(f.author || []).length || f.author.indexOf(c.author && c.author.kind) >= 0)
        && (!(f.layer || []).length || (c.layers || []).some(function (l) { return f.layer.indexOf(String(l)) >= 0; }));
    }).map(function (c) { return Object.assign({}, c, { last: (c.history || []).length ? c.history[c.history.length - 1].at : c.created_at, who: authorText(c.author), lay: (c.layers || []).join(",") }); });
    var filters = h(R.FilterBar, { key: "fb", search: false, value: f, onChange: setF, filters: [
      { key: "status", label: "Status", options: Object.keys(CS_STATUS).filter(function (k) { return count("status", k); }).map(function (k) { return { value: k, label: CS_STATUS[k][1], tone: CS_STATUS[k][0] === "default" ? undefined : CS_STATUS[k][0], count: count("status", k) }; }) },
      { key: "risk", label: "Risiko", options: ["low", "medium", "high"].map(function (k) { return { value: k, label: RISK[k][1], tone: RISK[k][0], count: count("risk", k) }; }) },
      { key: "author", label: "Penulis", options: Object.keys(AUTHOR).filter(function (k) { return count("author", k); }).map(function (k) { return { value: k, label: AUTHOR[k], count: count("author", k) }; }) },
      { key: "layer", label: "Lapis", options: [2, 3, 4, 5, 6].map(function (n) { return { value: String(n), label: "Lapis " + n + " · " + LAYERS[n] }; }) }] });
    return h(React.Fragment, null,
      h(R.PageHeader, { title: "Change set", breadcrumb: ["Rangka Console", "Tata kelola", "Change set"], onNavigate: function () {},
        subtitle: "Satu-satunya jalan mengubah instalasi yang berjalan: validasi, pratinjau di salinan, persetujuan, terapkan, kembalikan",
        extra: [h(R.Button, { key: "n", variant: "primary", icon: "add", onClick: function () { ctx.openPropose(); } }, "Usulkan perubahan")] }),
      h("div", { className: "rk-shell-content" },
        h(R.Table, { key: "cs" + rows.length + JSON.stringify(f) + ctx.csRev, card: false, filters: filters, searchPlaceholder: "Cari change set…", emptyText: "Tidak ada change set dengan filter ini",
          rows: rows, onOpen: function (r) { ctx.nav("/changesets/" + r.id); },
          columns: [{ key: "title", label: "Change set", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", null, v), h("small", null, mono(r.id), " · " + (r.ops || []).map(function (o) { return o.path; }).join(", "))); } },
            { key: "status", label: "Status", render: function (v) { return csLoz(v); } },
            { key: "risk", label: "Risiko", render: function (v) { return riskLoz(v); } },
            { key: "lay", label: "Lapis", render: function (v, r) { return h("span", { className: "cn-chips" }, (r.layers || []).map(layerLoz)); } },
            { key: "who", label: "Penulis", render: function (v, r) { return r.source === "ai" ? h(R.Lozenge, { tone: "new" }, "Dari Zafdoz") : r.author && r.author.kind === "ai" ? h(R.Lozenge, { tone: "new" }, "Rangka AI") : h("span", { className: "cn-muted" }, r.author ? r.author.id : "—"); } },
            { key: "last", label: "Terakhir", render: function (v) { return h("span", { className: "cn-nowrap", title: dt(v) }, rel(v)); } }] })));
  }

  var LIFE = [["proposed", "Diusulkan"], ["validated", "Divalidasi"], ["previewed", "Dipratinjau"], ["approved", "Disetujui"], ["applied", "Diterapkan"]];
  function lifecycleSteps(cs) {
    var st = cs.status, idx = { draft: 0, proposed: 0, validated: 1, invalid: 1, previewed: 2, approved: 3, rejected: 3, applied: 4, failed: 4, reverted: 5 }[st] || 0;
    var hist = cs.history || [];
    function when(s) { var x = hist.filter(function (e) { return e.status === s; }).pop(); return x ? rel(x.at) : null; }
    var items = LIFE.map(function (s, i) { return { title: s[1], description: when(s[0]) || undefined }; });
    if (st === "invalid") items[1] = { title: "Tidak valid", description: when("invalid"), status: "error" };
    if (st === "rejected") { var at = hist.filter(function (e) { return e.status === "rejected"; }).pop(); var prev = hist.length > 1 ? hist[hist.length - 2].status : "proposed"; idx = { proposed: 1, validated: 2, invalid: 2, previewed: 3, approved: 4 }[prev] || 1; items[idx] = { title: "Ditolak", description: at ? rel(at.at) : undefined, status: "error" }; }
    if (st === "failed") items[4] = { title: "Gagal", status: "error" };
    if (st === "reverted") items.push({ title: "Dikembalikan", description: when("reverted"), status: "finish" });
    if (st === "applied") items[4].status = "finish";
    return { items: items, current: idx };
  }

  function ChangesetDetail(ctx) {
    var id = ctx.id, me = ctx.me || { roles: [] };
    var cs = useLoad(function () { return api.changeset(id); }, [id, ctx.csRev]);
    var bs = useState(null), busy = bs[0], setBusy = bs[1], ds = useState(null), dlg = ds[0], setDlg = ds[1], ns = useState(""), note = ns[0], setNote = ns[1];
    if (cs.error) return h("div", { className: "rk-shell-content" }, h(ErrorBox, { error: cs.error, onRetry: cs.reload }), h(R.Button, { onClick: function () { ctx.nav("/changesets"); } }, "Kembali ke daftar"));
    if (!cs.data) return h(React.Fragment, null, h(R.PageHeader, { title: h(R.Skeleton, { lines: 1 }), breadcrumb: ["Change set", id] }), h("div", { className: "rk-shell-content" }, h(Loading, { lines: 8 })));
    var c = cs.data, st = c.status, T = API.TRANSITIONS;
    var pkgUnits = ((c.preview && c.preview.packages && c.preview.packages.units) || []);
    var hasInstall = pkgUnits.some(function (u) { return u.change === "install" || u.change === "reattach"; }), isPurge = pkgUnits.some(function (u) { return u.change === "purge"; });
    var roles = me.roles || [], isOwner = roles.indexOf("owner") >= 0, approvers = approversOf(ctx.meta);
    var isApprover = isOwner || roles.some(function (r) { return approvers.indexOf(r) >= 0; });
    var roleName = roles.map(function (r) { return ROLE_LABEL[r] || r; }).join(", ") || "tanpa peran";
    var approveBlock = c.risk === "high" && !isOwner ? "Risiko tinggi (" + ((c.layers || []).indexOf(2) >= 0 ? "menyentuh system.rk, lapis 2" : "menghapus data atau mengubah izin/uang/stok") + ") hanya bisa disetujui pemilik. Kamu masuk sebagai " + roleName + "."
      : !isApprover ? "Peran kamu (" + roleName + ") tidak termasuk penyetuju di config.rk (ai.approvers: " + approvers.join(", ") + ")." : null;
    function can(a) { return T[a][0].indexOf(st) >= 0; }
    function run(action, body) {
      setBusy(action); setDlg(null);
      api.changesetAction(c.id, action, body).then(function (r) {
        setBusy(null); ctx.toast(r.status === "invalid" ? "warn" : "ok", { validate: r.status === "invalid" ? "Validasi menemukan galat" : "Validasi lulus", preview: "Pratinjau siap", approve: "Change set disetujui", reject: "Change set ditolak", apply: "Change set diterapkan", revert: "Change set dikembalikan" }[action], c.title);
        ctx.csChanged(); if (action === "apply" || action === "revert") ctx.reloadMeta();
      }, function (e) {
        setBusy(null);
        if (e.code === "purge_needs_operator") { ctx.toast("warn", "Penghapusan data dijalankan operator", "Console tidak menerapkannya. Operator menjalankan rangka purge --changeset " + c.id + " di host."); cs.reload(); return; }
        if (e.code === "revert_conflicts") { ctx.toast("bad", "Tidak bisa dikembalikan", e.message + (hasInstall ? " Memasang paket tidak dikembalikan lewat Kembalikan: lepas lewat Lepas di layar Paket." : "")); cs.reload(); return; }
        ctx.toast("bad", e.code === "owner_required" ? "Hanya pemilik yang bisa menyetujui" : e.code === "not_approver" ? "Kamu bukan penyetuju" : e.status === 409 ? "Status sudah berubah" : "Gagal " + action,
          e.message + (e.status ? " (HTTP " + e.status + ")" : ""));
        cs.reload();
      });
    }
    function btn(action, label, variant, icon, extraDisabled, why) {
      var dis = !can(action) || !!busy || !!extraDisabled;
      var title = !can(action) ? label + " tidak tersedia untuk status " + (CS_STATUS[st] || [0, st])[1].toLowerCase() : why || undefined;
      return h(R.Button, { key: action, variant: variant, icon: icon, disabled: dis, loading: busy === action, title: title, "data-action": action,
        onClick: function () { if (action === "approve" || action === "apply" || action === "revert") setDlg(action); else if (action === "reject") { setNote(""); setDlg("reject"); } else run(action); } }, label);
    }
    var steps = lifecycleSteps(c), v = c.validation, pv = c.preview;
    var pvFiles = (pv && pv.files) || [];
    var opsCards = (c.ops || []).map(function (op, i) {
      var f = pvFiles.filter(function (x) { return x.path === op.path; })[0];
      var bodyEl = f ? h(DiffView, { path: op.path, before: f.before, after: f.after })
        : op.op === "patch" ? h(PatchList, { patch: op.patch || [], path: op.path })
        : h(OpContentDiff, { op: op });
      return h("div", { key: i, className: "cn-op" },
        h("div", { className: "cn-op-head" }, h(R.Lozenge, { tone: op.op === "delete" ? "bad" : op.op === "create" ? "ok" : "info" }, { create: "Buat", replace: "Ganti", patch: "Patch", delete: "Hapus" }[op.op] || op.op),
          mono(op.path), layerLoz(API.layerOf(op.path)), !f && op.op === "patch" ? h("span", { className: "cn-muted cn-hide-sm" }, "Diff teks muncul setelah pratinjau") : null),
        bodyEl);
    });
    var dialog = null;
    if (dlg === "approve") dialog = h(R.Dialog, { variant: "confirm", icon: "check", title: "Setujui change set ini?", confirmLabel: "Setujui", cancelLabel: "Batal", onClose: function () { setDlg(null); }, onConfirm: function () { run("approve"); } },
      "“" + c.title + "” (" + (RISK[c.risk] || [0, c.risk])[1].toLowerCase() + ", lapis " + (c.layers || []).join(", ") + "). " +
      (pv && pv.affected ? "Berdampak ke " + Object.keys(pv.affected).map(function (k) { return num(pv.affected[k]) + " " + k; }).join(", ") + ". " : "") + "Persetujuanmu dicatat di audit atas nama " + (me.email || me.name) + ". Change set belum berubah apa pun sampai diterapkan.");
    if (dlg === "apply") dialog = h(R.Dialog, { variant: "confirm", icon: "warning", title: "Terapkan sekarang?", confirmLabel: "Terapkan", onClose: function () { setDlg(null); }, onConfirm: function () { run("apply"); } },
      (pv && pv.migrations && pv.migrations.length ? pv.migrations.length + " langkah migrasi dijalankan. " : "Tanpa migrasi database. ") + (pv && pv.reversible === false ? "Perubahan ini tidak bisa dikembalikan." : "Versi file sebelumnya disimpan, jadi bisa dikembalikan."));
    if (dlg === "revert") dialog = h(R.Dialog, { variant: "danger", icon: "warning", title: "Kembalikan change set?", confirmLabel: "Kembalikan", onClose: function () { setDlg(null); }, onConfirm: function () { run("revert"); } },
      "File " + (c.ops || []).map(function (o) { return o.path; }).join(", ") + " kembali ke versi sebelum diterapkan. Data yang sudah diisi di field baru tetap tersimpan di kolom x.");
    if (dlg === "reject") dialog = h(R.Dialog, { title: "Tolak change set", confirmLabel: "Tolak", onClose: function () { setDlg(null); }, onConfirm: function () { run("reject", { note: note }); },
      footer: [h(R.Button, { key: "c", variant: "quiet", onClick: function () { setDlg(null); } }, "Batal"), h(R.Button, { key: "o", variant: "danger", onClick: function () { run("reject", { note: note }); } }, "Tolak")] },
      h(R.Textarea, { label: "Alasan penolakan", hint: "Dikirim ke penulis" + (c.author && c.author.kind === "ai" ? " (Rangka AI belajar dari alasan ini)" : "") + " dan dicatat di riwayat.", value: note, onChange: function (e) { setNote(e.target.value); }, autoFocus: true }));
    return h(React.Fragment, null,
      h(R.PageHeader, { title: c.title, breadcrumb: ["Change set", c.id], onNavigate: function (i) { if (i === 0) ctx.nav("/changesets"); }, onBack: function () { ctx.nav("/changesets"); },
        tags: [h(React.Fragment, { key: "t" }, csLoz(st), riskLoz(c.risk), (c.layers || []).map(layerLoz), c.source === "ai" ? h(R.Lozenge, { key: "ai", tone: "new" }, "Dari Zafdoz") : c.author && c.author.kind === "ai" ? h(R.Lozenge, { key: "ai", tone: "new" }, "Rangka AI") : null)],
        extra: [btn("validate", "Validasi", "default", "check"), btn("preview", "Pratinjau", "default", "eye"), btn("reject", "Tolak", "danger"),
          btn("approve", "Setujui", "primary", "check", approveBlock, approveBlock), btn("apply", "Terapkan", "primary", "send"), btn("revert", "Kembalikan", "default", "amend")] },
        h("div", { className: "cn-steps-wrap" }, h(R.Steps, { size: "small", items: steps.items, current: steps.current, status: ["invalid", "rejected", "failed"].indexOf(st) >= 0 ? "error" : undefined, label: "Siklus change set" }))),
      h("div", { className: "rk-shell-content" },
        approveBlock && can("approve") ? h(R.Alert, { tone: "warn", title: "Kamu tidak bisa menyetujui change set ini" }, approveBlock, api.mode === "demo" ? " Di mode demo, ganti peran di panel samping." : "") : null,
        st === "invalid" ? h(R.Alert, { tone: "bad", title: "Validasi gagal" }, "Perbaiki galat di bawah lalu usulkan ulang, atau tolak change set ini.") : null,
        st === "applied" ? h(R.Alert, { tone: "ok", title: "Sudah diterapkan " + rel((c.history || []).slice(-1)[0].at) }, "Instalasi memakai versi baru. Kembalikan untuk memakai versi sebelumnya.") : null,
        isPurge ? h(R.Alert, { tone: "warn", title: "Penghapusan data diterapkan operator" }, "Pemilik menyetujui di sini, tetapi Console tidak menjalankannya. Operator menjalankan ", mono("rangka purge --changeset " + c.id), " di host; cadangan diambil dulu dan tidak bisa dikembalikan setelahnya.") : null,
        hasInstall && st === "applied" ? h(R.Alert, { tone: "info", title: "Pemasangan paket tidak dikembalikan lewat Kembalikan" }, "Untuk melepasnya, lepas lewat Lepas di layar Paket. Tabel dan datanya disimpan.") : null,
        h("div", { className: "cn-detail" },
          h("div", { className: "cn-detail-main" },
            c.reason ? h(R.Card, { title: "Alasan" }, h("p", { className: "cn-reason" }, c.reason)) : null,
            h(PackagePlanPanel, { plan: pv && pv.packages, onOpenUbah: function (path) { ctx.openPropose(path); } }),
            h(DataPatchPanel, { patches: pv && pv.patches }),
            h(R.Card, { title: "Perubahan (" + (c.ops || []).length + " op)" }, h("div", { className: "cn-stackv" }, opsCards)),
            h(R.Card, { title: "Validasi", extra: v ? h(R.Lozenge, { tone: v.errors.length ? "bad" : v.warnings.length ? "warn" : "ok" }, v.errors.length + " galat · " + v.warnings.length + " peringatan") : h(R.Lozenge, null, "Belum") },
              v ? h(Findings, { v: v }) : h("p", { className: "cn-empty-line" }, "Belum divalidasi. Validasi menjalankan pemeriksaan sintaksis, skema dan makna (rangka_validate) di salinan.")),
            h(R.Card, { title: "Pratinjau", extra: pv ? h(R.Lozenge, { tone: pv.reversible === false ? "warn" : "ok" }, pv.reversible === false ? "Tidak bisa dikembalikan" : "Bisa dikembalikan") : h(R.Lozenge, null, "Belum") },
              pv ? h("div", { className: "cn-stackv" },
                h("div", null, h("h3", { className: "cn-h3" }, "Data terdampak"), h("div", { className: "cn-affected" }, Object.keys(pv.affected || {}).length ? Object.keys(pv.affected).map(function (k) { return h("div", { key: k }, h("b", null, num(pv.affected[k])), h("span", null, k)); }) : h("p", { className: "cn-empty-line" }, "Tidak ada data yang berubah."))),
                (pv.notes || pv.screens || []).length ? h("div", null, h("h3", { className: "cn-h3" }, "Catatan"), h("ul", { className: "cn-notes" }, (pv.notes || pv.screens).map(function (s) { return h("li", { key: s }, s); }))) : null,
                h("div", null, h("h3", { className: "cn-h3" }, "Migrasi (" + (pv.migrations || []).length + ")"), (pv.migrations || []).length ? h(CodeView, { text: pv.migrations.join("\n\n"), label: "SQL migrasi" }) : h("p", { className: "cn-empty-line" }, "Tanpa migrasi database.")))
                : h("p", { className: "cn-empty-line" }, "Belum ada pratinjau. Pratinjau menjalankan change set di salinan: SQL migrasi, jumlah data terdampak, layar yang berubah."))),
          h("div", { className: "cn-detail-side" },
            h(R.Card, { title: "Rincian" }, h(R.Descriptions, { column: 1, items: [["ID", mono(c.id)], ["Penulis", c.source === "ai" ? "Zafdoz, atas permintaan " + ((c.author && c.author.id) || "—") : authorText(c.author)], ["Organisasi", c.org || "Seluruh instalasi"], ["Dibuat", dt(c.created_at || ((c.history || [])[0] || {}).at)],
              ["Lapis", (c.layers || []).map(function (l) { return l + " · " + LAYERS[l]; }).join(", ")], ["Risiko", riskLoz(c.risk)]] })),
            h(R.Card, { title: "Riwayat" }, h(Timeline, { items: c.history || [] }))))),
      dialog);
  }
  function Findings(p) {
    var all = (p.v.errors || []).map(function (x) { return Object.assign({ level: "error" }, x); }).concat((p.v.warnings || []).map(function (x) { return Object.assign({ level: "warn" }, x); }));
    if (!all.length) return h(R.Alert, { tone: "ok", title: "Lulus tanpa catatan" }, "Sintaksis, skema dan makna sudah diperiksa.");
    return h("ul", { className: "cn-findings" }, all.map(function (x, i) {
      return h("li", { key: i }, h(R.Lozenge, { tone: x.level === "error" ? "bad" : "warn" }, x.level === "error" ? "Galat" : "Peringatan"),
        h("div", null, h("b", null, x.message), h("small", null, mono(x.code), x.file || x.at ? h("span", null, " · ", mono(x.file ? x.file + (x.pos ? ":" + x.pos : "") : x.at)) : null, x.path && x.path !== "-" ? h("span", null, " · ", mono(x.path)) : null)));
    }));
  }
  function PatchList(p) {
    var V = { add: ["ok", "Tambah"], remove: ["bad", "Hapus"], replace: ["info", "Ganti"], move: ["info", "Pindah"], copy: ["info", "Salin"], test: ["default", "Uji"] };
    return h("ul", { className: "cn-patch" }, p.patch.map(function (x, i) {
      return h("li", { key: i }, h(R.Lozenge, { tone: (V[x.op] || ["default"])[0] }, (V[x.op] || [0, x.op])[1]), mono(x.path),
        x.value !== undefined ? h(CodeView, { text: typeof x.value === "string" ? x.value : JSON.stringify(x.value, null, 2), label: "Nilai " + x.path }) : null);
    }));
  }
  function OpContentDiff(p) {
    var f = useLoad(function () { return p.op.op === "create" ? Promise.resolve({ text: "" }) : api.file(p.op.path).catch(function () { return { text: "" }; }); }, [p.op.path]);
    if (!f.data) return h(Loading);
    return h(DiffView, { path: p.op.path, before: f.data.text, after: p.op.op === "delete" ? "" : p.op.content || "" });
  }

  function ProposeDialog(ctx) {
    var files = useLoad(function () { return api.files(); }, []);
    var existing = (files.data || []).filter(function (f) { return f.layer >= 2; });
    var have = {}; existing.forEach(function (f) { have[f.path] = 1; });
    /* company layer: a new overlay for any model that has none yet (decision 2) */
    var newOverlays = Object.keys(ctx.meta.models || {}).filter(function (m) { return !have["custom/" + m + ".rk"]; }).map(function (m) { return { path: "custom/" + m + ".rk", layer: 4, create: true, model: m }; });
    var options = existing.concat(newOverlays);
    var ps = useState(ctx.initialPath || ""), path = ps[0], setPath = ps[1], ts = useState(""), text = ts[0], setText = ts[1], tt = useState(""), title = tt[0], setTitle = tt[1], rs = useState(""), reason = rs[0], setReason = rs[1];
    var es = useState(null), err = es[0], setErr = es[1], bs = useState(false), busy = bs[0], setBusy = bs[1], orig = useRef("");
    var cur = options.filter(function (o) { return o.path === path; })[0] || {};
    useEffect(function () { if (!path && options.length) setPath((ctx.initialPath && options.filter(function (f) { return f.path === ctx.initialPath; })[0]) || (options.filter(function (f) { return /^themes\//.test(f.path); })[0] || options[0]).path); }, [options.length]);
    useEffect(function () {
      if (!path) return;
      if (cur.create) { var t = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/overlay.json\nmodel: " + cur.model + "\nfields:\n  - name: x_\n    type: data\n    label: {id: }\n"; orig.current = ""; setText(t); return; }
      api.file(path).then(function (f) { orig.current = f.text; setText(f.text); }, function (e) { setErr(e.message); });
    }, [path]);
    function submit() {
      if (title.trim().length < 3) return setErr({ title: "Judul minimal 3 huruf" });
      if (text === orig.current) return setErr({ title: "Isi file belum berubah" });
      setBusy(true); setErr(null);
      api.proposeChangeset({ title: title.trim(), reason: reason.trim() || undefined, org: (ctx.me || {}).org, ops: [{ op: cur.create ? "create" : "replace", path: path, content: text }] })
        .then(function (c) { setBusy(false); ctx.onClose(); ctx.toast("ok", "Change set diusulkan", c.id + " · " + (RISK[c.risk] || [0, ""])[1]); ctx.csChanged(); ctx.nav("/changesets/" + c.id); },
          function (e) { setBusy(false); setErr({ title: e.status === 422 ? "Usulan belum valid" : e.message, items: e.errors }); });
    }
    var layer = path ? API.layerOf(path) : null, risk = path ? API.computeRisk([{ op: cur.create ? "create" : "replace", path: path, content: text }], ctx.meta, have) : null;
    return h(R.Dialog, { title: "Usulkan perubahan", onClose: ctx.onClose, footer: [h("span", { key: "r", className: "cn-muted cn-grow" }, path ? h(React.Fragment, null, layerLoz(layer), " ", riskLoz(risk)) : null),
      h(R.Button, { key: "c", variant: "quiet", onClick: ctx.onClose }, "Batal"), h(R.Button, { key: "o", variant: "primary", loading: busy, onClick: submit }, "Usulkan")] },
      h("div", { className: "cn-stackv" },
        err ? h(R.Alert, { tone: "bad", title: err.title }, (err.items || []).map(function (x) { return (x.field ? x.field + ": " : "") + x.message; }).join(" · ")) : null,
        h(R.Field, { label: "Judul", required: true, value: title, placeholder: "Contoh: Tambah warna aksen untuk outlet Kemang", onChange: function (e) { setTitle(e.target.value); } }),
        h(R.Textarea, { label: "Alasan", hint: "Kenapa perubahan ini perlu. Dibaca penyetuju.", value: reason, onChange: function (e) { setReason(e.target.value); } }),
        h(R.NativeSelect, { label: "Berkas", value: path, onChange: function (e) { setPath(e.target.value); }, options: options.map(function (f) { return { value: f.path, label: f.create ? f.path + " · lapisan perusahaan baru" : f.path + " · lapis " + f.layer }; }) }),
        h("div", { className: "rk-field" }, h("label", { htmlFor: "cn-editor" }, cur.create ? "Isi overlay baru" : "Isi baru"), h("textarea", { id: "cn-editor", className: "cn-editor", spellCheck: false, value: text, onChange: function (e) { setText(e.target.value); } }),
          h("span", { className: "rk-field-hint" }, cur.create ? "Field lapisan perusahaan diawali x_. File app tidak diubah." : "Seluruh isi file (op replace). Lapis 2, izin dan pajak butuh persetujuan pemilik."))));
  }
  /* ================================================================ Catalogue (contract 0036, read only) */
  var CAT_LABEL = { sales: "Penjualan", purchasing: "Pembelian", stock: "Stok", finance: "Keuangan", tax: "Pajak", people: "Orang", operations: "Operasional",
    messaging: "Pesan", payments: "Pembayaran", marketplace: "Marketplace", other: "Lainnya" };
  function catalogueStatus(u) {
    if (u.installed) return h(R.Lozenge, { tone: "ok" }, "Terpasang");
    if (u.in_plan === false) return h(R.Lozenge, { tone: "warn" }, "Tidak termasuk paket");
    return h(R.Lozenge, null, "Belum dipasang");
  }
  function unitPath(u) { return u.kind === "module" ? "modules/" + u.name + "/module.rk" : "apps/" + u.name + "/app.rk"; }
  function CatalogueScreen(ctx) {
    var cat = useLoad(function () { return api.catalogue(); }, [ctx.csRev]);
    // "Versi baru tersedia" comes from the package status (contract 0004 §9); a 403 or an older kernel just shows none
    var pk = useLoad(function () { return api.packages().catch(function () { return null; }); }, [ctx.csRev]);
    var newer = {}; ((pk.data && pk.data.updates) || []).forEach(function (u) { newer[u.name] = u; });
    var ds = useState(null), open = ds[0], setOpen = ds[1];
    var d = cat.data || {}, units = (d.modules || []).concat(d.apps || []);
    var rows = units.map(function (u) {
      return { id: u.kind + ":" + u.name, u: u, title: L(u.title) || u.name, kind: u.kind, version: u.version, category: CAT_LABEL[u.category] || u.category, source: u.source || "directory",
        state: u.installed ? 0 : u.in_plan === false ? 2 : 1, by: (u.installed_by || []).join(", "), requires: (u.requires || []).length, required_by: (u.required_by || []).length };
    });
    var cur = open && units.filter(function (u) { return u.kind + ":" + u.name === open; })[0];
    var installed = units.filter(function (u) { return u.installed; }).length;
    var bs = useState(null), busy = bs[0], setBusy = bs[1];
    // Pasang / Lepas (contract 0036 §4): the kernel writes config.rk and returns the change set, validated and previewed
    function change(u, kind) {
      if (busy) return;
      setBusy(kind);
      api.catalogueChange(kind === "add" ? { add: [u.name] } : { remove: [u.name] }).then(function (c) {
        setBusy(null); setOpen(null);
        ctx.toast("ok", "Change set diusulkan", c.title + " · " + (RISK[c.risk] || [0, c.risk])[1]);
        ctx.csChanged(); ctx.nav("/changesets/" + c.id);
      }, function (e) { setBusy(null); ctx.toast("bad", "Tidak bisa diusulkan", (e && e.message) || String(e)); });
    }
    function actionsOf(u) {
      if (!u.installed && u.in_plan !== false) return h(R.Button, { variant: "primary", icon: "add", loading: busy === "add", disabled: !!busy, onClick: function () { change(u, "add"); } }, "Pasang");
      if (u.installed && (u.kind === "app" || (u.installed_by || []).indexOf("config") >= 0)) return h(R.Button, { loading: busy === "remove", disabled: !!busy, onClick: function () { change(u, "remove"); } }, "Lepas");
      return null;
    }
    return h(React.Fragment, null,
      h(R.PageHeader, { title: "Katalog", breadcrumb: ["Rangka Console", "Lapis 5", "Katalog"], onNavigate: function () {},
        subtitle: cat.data ? units.length + " modul dan app di folder kernel · " + installed + " terpasang" : "Modul dan app yang bisa dipasang kernel ini" }),
      h("div", { className: "rk-shell-content" },
        cat.error ? (cat.error.status === 403 ? h(R.Alert, { tone: "warn", title: "Tidak ada akses" }, "Katalog hanya untuk yang boleh mengusulkan perubahan.") : h(ErrorBox, { error: cat.error, onRetry: cat.reload }))
        : !cat.data ? h(Loading)
        : rows.length ? h(R.Table, { card: false, searchPlaceholder: "Cari modul atau app…", rows: rows, onOpen: function (r) { setOpen(r.id); },
          columns: [{ key: "title", label: "Nama", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", null, v), h("small", null, mono(r.u.name), r.u.summary ? " · " + L(r.u.summary) : "")); } },
            { key: "kind", label: "Jenis", render: function (v) { return h(R.Lozenge, { tone: v === "module" ? "info" : "default" }, v === "module" ? "Modul" : "App"); } },
            { key: "category", label: "Kategori" },
            { key: "version", label: "Versi", render: function (v) { return mono(v || "—"); } },
            { key: "source", label: "Sumber", render: function (v) { return srcCell(v); } },
            { key: "state", label: "Status", render: function (v, r) { return h("span", { className: "cn-chips" }, catalogueStatus(r.u), newer[r.u.name] ? h(R.Lozenge, { tone: "info", title: r.u.version + " \u2192 " + newer[r.u.name].to }, "Versi baru tersedia") : null); } },
            { key: "by", label: "Dipasang oleh", render: function (v) { return v ? mono(v) : h("span", { className: "cn-faint" }, "—"); } },
            { key: "requires", label: "Butuh", numeric: true }, { key: "required_by", label: "Dibutuhkan", numeric: true }] })
        : h(R.EmptyState, { title: "Katalog kosong" }, "Tidak ada modul atau app di folder kernel.")),
      cur ? h(R.Drawer, { title: L(cur.title) || cur.name, subtitle: cur.name + " " + (cur.version || "") + " · " + (cur.kind === "module" ? "modul" : "app"), icon: "store", wide: true,
          onClose: function () { setOpen(null); }, headerActions: catalogueStatus(cur) },
        actionsOf(cur) ? h(R.DrawerSection, { title: "Tindakan" }, h("div", { className: "cn-chips" }, actionsOf(cur)),
          h("p", { className: "cn-note" }, "Menulis config.rk lewat change set: divalidasi dan dipratinjau, lalu perlu disetujui.")) : null,
        h(R.DrawerSection, { title: "Ringkasan" }, h(R.Descriptions, { column: 2, items: [["Ringkasan", L(cur.summary) || "Belum ada ringkasan"], ["Kategori", CAT_LABEL[cur.category] || cur.category],
          ["Ikon", cur.icon ? mono(cur.icon) : "—"], ["Sumber", cur.source], ["Paket", (cur.plan || "—") + (cur.in_plan === false ? " · tidak termasuk" : "")],
          ["Dipasang oleh", (cur.installed_by || []).length ? mono(cur.installed_by.join(", ")) : "—"]] })),
        h(R.DrawerSection, { title: "Ketergantungan" }, h(R.Descriptions, { column: 1, items: [
          ["Butuh", (cur.requires || []).length ? h("span", { className: "cn-chips" }, cur.requires.map(function (x) { return h("span", { key: x, className: "cn-chip" }, x); })) : "—"],
          ["Dibutuhkan oleh", (cur.required_by || []).length ? h("span", { className: "cn-chips" }, cur.required_by.map(function (x) { return h("span", { key: x, className: "cn-chip" }, x); })) : "—"]] })),
        h(R.DrawerSection, { title: "Model yang ditambah" }, miniTable(["Model", "Nama"], (cur.models || []).map(function (m) { return [L(m.label) || m.name, mono(m.name)]; }), "Tanpa model")),
        (cur.source || "directory") === "directory" ? h(R.DrawerSection, { title: "Sumber " + unitPath(cur) }, h(SourcePanel, { path: unitPath(cur), maxHeight: "360px" }))
          : h(R.DrawerSection, { title: "Paket" }, h("p", { className: "cn-note cn-note-top" }, "Dibaca dari paket (" + cur.source + "), hanya baca. Kelola di layar Paket."),
            h(R.Button, { onClick: function () { setOpen(null); ctx.nav("/packages"); } }, "Buka Paket")))
        : null);
  }

  /* ================================================================ Packages (contract 0004 §9) */
  var PKG_CHANGE = { install: ["ok", "Pasang"], upgrade: ["info", "Perbarui"], uninstall: ["warn", "Lepas"], reattach: ["ok", "Pasang lagi"], purge: ["bad", "Hapus data"] };
  var PKG_SOURCE = { bundled: "Dibawa kernel", index: "Dari indeks", local: "Lokal, tanpa tanda tangan", directory: "Folder kernel" };
  function srcCell(v) { return v ? h("span", { title: PKG_SOURCE[v] || undefined }, mono(v)) : h("span", { className: "cn-faint" }, "—"); }
  function newLine(u) { return u ? L(u.changelog) : ""; }
  /** Rencana paket: preview.packages of a change set that writes rangka.lock (changeset.PackagesDiff). Nothing when there is no plan.
   *  Every string comes from the kernel and is rendered as text. */
  function PackageConflictGroup(p) {
    var os = useState(false), open = os[0], setOpen = os[1];
    return h("div", { className: "cn-pkg-group", "data-file": p.file },
      h("div", { className: "cn-op-head" }, h(R.Lozenge, { tone: p.tone }, p.label), mono(p.file),
        p.onOpenUbah ? h(R.Button, { size: "sm", onClick: function () { p.onOpenUbah(p.file); } }, "Buka di Ubah") : null,
        p.file.indexOf("/") > 0 ? h(R.Button, { size: "sm", variant: "quiet", "aria-expanded": open, onClick: function () { setOpen(!open); } }, open ? "Tutup sumber" : "Lihat sumber overlay") : null),
      h("ul", { className: "cn-findings" }, p.items.map(function (x, i) {
        return h("li", { key: i }, h("div", null, h("b", null, x.message), h("small", null, mono(x.code), x.pos ? h("span", null, " · ", mono(x.file + ":" + x.pos)) : null, x.path && x.path !== "-" ? h("span", null, " · ", mono(x.path)) : null,
          x.unit ? h("span", null, " · dari ", mono(x.unit + (x.change ? " " + x.change : ""))) : null)));
      })),
      open ? h(SourcePanel, { path: p.file, maxHeight: "280px" }) : null);
  }
  function groupByFile(items) {
    var order = [], by = {};
    (items || []).forEach(function (x) { var f = x.file || "(umum)"; if (!by[f]) { by[f] = []; order.push(f); } by[f].push(x); });
    return order.map(function (f) { return { file: f, items: by[f] }; });
  }
  function dataStepText(s) {
    if (s.rename_field) return "ganti nama field " + s.rename_field.model + "." + s.rename_field.from + " → " + s.rename_field.model + "." + s.rename_field.to;
    if (s.copy_field) return "salin field " + s.copy_field.model + "." + s.copy_field.from + " → " + s.copy_field.model + "." + s.copy_field.to;
    if (s.rename_model) return "ganti nama model " + s.rename_model.from + " → " + s.rename_model.to;
    return "langkah data";
  }
  function PackagePlanPanel(p) {
    var d = p.plan;
    if (!d) return null;
    var units = d.units || [], steps = d.steps || [], dsteps = d.data_steps || [], rows = d.rows || {}, rowKeys = Object.keys(rows).sort();
    var purge = units.some(function (u) { return u.change === "purge"; });
    return h(R.Card, { title: "Rencana paket", className: "cn-pkgplan", extra: d.conflicts && d.conflicts.length ? h(R.Lozenge, { tone: "bad" }, d.conflicts.length + " konflik") : h(R.Lozenge, { tone: "ok" }, "Tanpa konflik") },
      h("div", { className: "cn-stackv" },
        h("div", null, h("h3", { className: "cn-h3" }, "Paket"),
          units.length ? h("ul", { className: "cn-pkg-units" }, units.map(function (u) {
            var c = PKG_CHANGE[u.change] || ["default", u.change];
            return h("li", { key: u.name + u.change, "data-unit": u.name },
              h("div", { className: "cn-op-head" }, h(R.Lozenge, { tone: c[0] }, c[1]), h("b", null, u.name), u.kind ? h("span", { className: "cn-muted" }, u.kind) : null,
                mono((u.from || "") + (u.from && u.to ? " → " : "") + (u.to || "")), u.source ? srcCell(u.source) : null, u.key ? h("span", { className: "cn-muted cn-hide-sm" }, "kunci ", mono(u.key)) : null),
              newLine(u) ? h("p", { className: "cn-note cn-pkg-log" }, newLine(u)) : null);
          })) : h("p", { className: "cn-empty-line" }, "Tidak ada paket yang berubah.")),
        h("div", null, h("h3", { className: "cn-h3" }, "Langkah database (" + steps.length + ")"),
          steps.length ? h("ul", { className: "cn-patch" }, steps.map(function (s, i) {
            var r = RISK[s.risk] || ["default", s.risk];
            return h("li", { key: i }, h(R.Lozenge, { tone: r[0] }, r[1].replace("Risiko ", "")), s.destructive ? h(R.Lozenge, { tone: "bad" }, "Menghapus") : null, h(CodeView, { text: s.sql, label: "SQL langkah " + (i + 1) }));
          })) : h("p", { className: "cn-empty-line" }, "Tanpa perubahan tabel.")),
        dsteps.length ? h("div", null, h("h3", { className: "cn-h3" }, "Langkah data (" + dsteps.length + ")"),
          h("ul", { className: "cn-patch" }, dsteps.map(function (s) { return h("li", { key: s.id }, mono(s.id), h("span", { className: "cn-muted" }, "sejak " + s.since + ": " + dataStepText(s))); }))) : null,
        (d.conflicts || []).length ? h("div", null, h("h3", { className: "cn-h3" }, "Konflik dengan berkas perusahaan"),
          h("p", { className: "cn-note cn-note-top" }, "Galat yang baru muncul setelah perubahan ini. Selama ada, change set tidak bisa disetujui. Perbaiki overlay lewat change set terpisah."),
          groupByFile(d.conflicts).map(function (g) { return h(PackageConflictGroup, { key: g.file, file: g.file, items: g.items, tone: "bad", label: "Konflik", onOpenUbah: p.onOpenUbah }); })) : null,
        (d.changed || []).length ? h("div", null, h("h3", { className: "cn-h3" }, "Field overlay yang berubah"),
          groupByFile(d.changed).map(function (g) { return h(PackageConflictGroup, { key: g.file, file: g.file, items: g.items, tone: "warn", label: "Peringatan", onOpenUbah: p.onOpenUbah }); })) : null,
        (d.dormant || []).length ? h("div", null, h("h3", { className: "cn-h3" }, "Overlay tidak aktif"),
          groupByFile(d.dormant).map(function (g) { return h(PackageConflictGroup, { key: g.file, file: g.file, items: g.items, tone: "default", label: "Disimpan" }); })) : null,
        rowKeys.length ? h("div", null, h("h3", { className: "cn-h3" }, purge ? "Baris yang dihapus (semua organisasi)" : "Baris yang disimpan (semua organisasi)"),
          miniTable(["Model", "Baris"], rowKeys.map(function (m) { return [mono(m), num(rows[m])]; }), "")) : null,
        (d.risks || []).length ? h("ul", { className: "cn-notes" }, d.risks.map(function (r) { return h("li", { key: r }, r); })) : null,
        d.backup ? h("p", { className: "cn-note" }, "Cadangan: ", mono(d.backup)) : null));
  }

  /** "Perbaikan data": preview.patches of a change set (contract 0134 §5), the data patches the apply runs once per
   *  organisation, with the dry run's numbers in this organisation. Nothing when none is pending. Kernel strings are text. */
  function patchCounts(x) {
    var parts = [];
    if (x.created) parts.push(num(x.created) + " dibuat");
    if (x.updated) parts.push(num(x.updated) + " diubah");
    if (x.deleted) parts.push(num(x.deleted) + " dihapus");
    return parts.length ? parts.join(", ") : "tidak ada data yang berubah";
  }
  function DataPatchPanel(p) {
    var list = p.patches || [];
    if (!list.length) return null;
    var failed = list.filter(function (x) { return x.error; }).length;
    return h(R.Card, { title: "Perbaikan data", className: "cn-patchplan", extra: failed ? h(R.Lozenge, { tone: "bad" }, failed + " gagal") : h(R.Lozenge, { tone: "ok" }, list.length + " siap") },
      h("div", { className: "cn-stackv" },
        h("p", { className: "cn-note cn-note-top" }, "Dijalankan sekali per organisasi saat change set diterapkan, di dalam migrasi. Kalau satu gagal, semuanya dibatalkan. Angka di bawah dari uji coba di salinan; tidak ada data yang berubah."),
        h("ul", { className: "cn-pkg-units" }, list.map(function (x) {
          var title = L(x.label) || x.name;
          return h("li", { key: x.org + x.unit + x.name, "data-patch": x.unit + "/" + x.name },
            h("div", { className: "cn-op-head" },
              x.error ? h(R.Lozenge, { tone: "bad" }, "Gagal") : x.ran === false ? h(R.Lozenge, { tone: "default" }, "Belum diuji") : x.idempotent === false ? h(R.Lozenge, { tone: "warn" }, "Berulang") : h(R.Lozenge, { tone: "ok" }, "Siap"),
              h("b", null, title), mono(x.unit + "/" + x.name), h("span", { className: "cn-muted" }, "sejak " + x.since)),
            x.error ? h("p", { className: "cn-note", role: "alert" }, x.error)
              : x.ran === false ? null
              : h("p", { className: "cn-note" }, patchCounts(x) + (x.org ? " di " + x.org : "") + "." + (x.idempotent === false ? " Kalau dijalankan lagi masih mengubah data: pilih hanya data yang belum diperbaiki." : "")),
            (x.steps || []).length ? h("details", { className: "cn-patch-steps" }, h("summary", null, "Langkah uji coba (" + x.steps.length + ")"),
              h("ul", { className: "cn-notes" }, x.steps.map(function (st, i) { return h("li", { key: i }, mono(st)); }))) : null);
        }))));
  }
  /** "Perbaikan data" on Paket: GET /api/v1/patches, each patch with when it ran here (contract 0134 §6). */
  function DataPatchesCard() {
    var st = useLoad(function () { return api.patches(); }, []);
    var list = (st.data && st.data.patches) || [];
    var pending = list.filter(function (x) { return !x.applied_at; }).length;
    var rows = list.map(function (x) { return { id: x.unit + "/" + x.name, x: x }; });
    return h(R.Card, { title: "Perbaikan data", className: "cn-patches", extra: st.data ? h("span", { className: "rk-card-sub" }, list.length + " perbaikan" + (pending ? " · " + pending + " menunggu migrasi" : "")) : null },
      st.error ? h(ErrorBox, { error: st.error, onRetry: st.reload })
      : !st.data ? h(Loading, { lines: 3 })
      : rows.length ? h(R.Table, { card: false, rows: rows,
        columns: [{ key: "id", label: "Perbaikan", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", null, L(r.x.label) || r.x.name), h("small", null, mono(v))); } },
          { key: "since", label: "Versi", render: function (v, r) { return mono(r.x.since); } },
          { key: "at", label: "Di organisasi ini", render: function (v, r) {
            var x = r.x;
            if (!x.applied_at) return h(R.Lozenge, { tone: "warn" }, "Menunggu migrasi");
            if (x.baseline) return h("span", null, h(R.Lozenge, { tone: "default" }, "Tidak perlu"), " ", h("span", { className: "cn-muted" }, "data dibuat versi ini · " + dt(x.applied_at)));
            return h("span", null, h(R.Lozenge, { tone: "ok" }, "Selesai"), " ", h("span", { className: "cn-muted" }, patchCounts(x) + " · " + dt(x.applied_at)));
          } }] })
      : h("p", { className: "cn-empty-line" }, "Modul dan app yang terpasang tidak membawa perbaikan data."));
  }

  function PackagesScreen(ctx) {
    var st = useLoad(function () { return api.packages(); }, [ctx.csRev]);
    var bs = useState(null), busy = bs[0], setBusy = bs[1], ps = useState(null), purge = ps[0], setPurge = ps[1], rs = useState(null), rowsOf = rs[0], setRowsOf = rs[1];
    var d = st.data || {}, ix = d.index || {}, ro = !!ix.request_only, roles = (ctx.me && ctx.me.roles) || [], isOwner = roles.indexOf("owner") >= 0;
    var installed = d.installed || [], detached = d.detached || [], updates = d.updates || [];
    var ROWHINT = "Kernel ini request-only: tidak mengambil dari jaringan dan tidak menghapus data dari Console.";
    function updOf(n) { return updates.filter(function (u) { return u.name === n; })[0] || null; }
    function plan(key, body) {
      if (busy) return;
      setBusy(key);
      api.packagesPlan(body).then(function (c) {
        setBusy(null); ctx.toast(c.status === "invalid" ? "warn" : "ok", c.status === "invalid" ? "Rencana punya konflik" : "Change set diusulkan", c.title);
        ctx.csChanged(); ctx.nav("/changesets/" + c.id);
      }, function (e) { setBusy(null); ctx.toast("bad", "Tidak bisa diusulkan", (e && e.message) || String(e)); });
    }
    function upgrade(u) { var body = { upgrade: [u.name] }; if (u.major) body.to = "^" + u.to.split(".").slice(0, 2).join("."); plan("up:" + u.name, body); }
    function refresh() {
      setBusy("refresh");
      api.packagesRefresh().then(function () { setBusy(null); ctx.toast("ok", "Indeks dimuat ulang", "Daftar pembaruan sudah diperbarui"); st.reload(); },
        function (e) { setBusy(null); ctx.toast("bad", "Indeks tidak bisa dimuat ulang", (e && e.message) || String(e)); });
    }
    function btn(key, label, onClick, o) {
      o = o || {};
      return h(R.Button, { key: key, size: "sm", variant: o.variant, loading: busy === key, disabled: !!busy || !!o.disabled, title: o.title, onClick: onClick }, label);
    }
    var instRows = installed.map(function (u) { return { id: u.name, u: u, name: u.name, kind: u.kind, version: u.version, source: u.source, key: u.key || "", check: u.check, by: (u.installed_by || []).join(", "), byConfig: (u.installed_by || []).indexOf("config") >= 0 }; });
    var updRows = updates.map(function (u) { return { id: u.name, u: u, name: u.name, from: u.from, to: u.to, major: u.major }; });
    var detRows = detached.map(function (u) { return { id: u.name, u: u, name: u.name, version: u.version, at: u.detached_at, total: Object.keys(u.rows || {}).reduce(function (a, k) { return a + u.rows[k]; }, 0) }; });
    var allUpd = updates.filter(function (u) { return !u.major; });
    return h(React.Fragment, null,
      h(R.PageHeader, { title: "Paket", breadcrumb: ["Rangka Console", "Lapis 5", "Paket"], onNavigate: function () {},
        subtitle: st.data ? installed.length + " paket terpasang · " + updates.length + " pembaruan · " + detached.length + " dilepas" : "Paket aplikasi dari indeks, bundel kernel dan folder lokal",
        extra: allUpd.length > 1 ? [h(R.Button, { key: "all", variant: "primary", icon: "send", loading: busy === "up:all", disabled: !!busy, onClick: function () { plan("up:all", { upgrade: [] }); } }, "Perbarui semua")] : null }),
      h("div", { className: "rk-shell-content" },
        st.error ? (st.error.status === 403 ? h(R.Alert, { tone: "warn", title: "Tidak ada akses" }, "Paket hanya untuk yang boleh mengusulkan perubahan.") : h(ErrorBox, { error: st.error, onRetry: st.reload }))
        : !st.data ? h(Loading)
        : h("div", { className: "cn-stackv" },
          ro ? h(R.Alert, { tone: "warn", title: "Kernel request-only" }, ROWHINT + " Pasang dan perbarui hanya dari cache atau bundel. Muat ulang indeks dan Hapus data dimatikan.") : null,
          h("div", { className: "cn-pkg-index", "data-testid": "pkg-index" },
            h("span", null, h("b", null, "Indeks"), " ", mono(ix.url || "—"), " · serial ", mono(String(ix.serial == null ? "—" : ix.serial)), " · diperbarui ", ix.refreshed_at ? rel(ix.refreshed_at) : "belum pernah", " · ",
              ro ? h(R.Lozenge, { tone: "warn" }, "request-only") : ix.offline ? h(R.Lozenge, { tone: "warn" }, "offline") : h(R.Lozenge, { tone: "ok" }, "online")),
            h(R.Button, { size: "sm", icon: "refresh", loading: busy === "refresh", disabled: ro || !!busy, title: ro ? ROWHINT : undefined, onClick: refresh }, "Muat ulang indeks")),
          h(R.Card, { title: "Terpasang", extra: h("span", { className: "rk-card-sub" }, installed.length + " paket") },
            instRows.length ? h(R.Table, { card: false, rows: instRows,
              columns: [{ key: "name", label: "Nama", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", null, v), h("small", null, r.u.kind === "app" ? "App" : "Modul")); } },
                { key: "version", label: "Versi", render: function (v) { return mono(v); } },
                { key: "source", label: "Sumber", render: function (v) { return srcCell(v); } },
                { key: "key", label: "Kunci", render: function (v) { return v ? mono(v) : h("span", { className: "cn-faint" }, "tanpa tanda tangan"); } },
                { key: "check", label: "Pemeriksaan", render: function (v) { return v === "ok" ? h(R.Lozenge, { tone: "ok" }, "OK") : h(R.Lozenge, { tone: "bad", bold: true }, v); } },
                { key: "by", label: "Dipasang oleh", render: function (v) { return v ? mono(v) : h("span", { className: "cn-faint" }, "—"); } },
                { key: "act", label: "Tindakan", render: function (v, r) {
                  var u = updOf(r.name);
                  return h("span", { className: "cn-chips" }, u ? btn("up:" + r.name, "Perbarui", function () { upgrade(u); }, { variant: "primary" }) : null,
                    btn("rm:" + r.name, "Lepas", function () { plan("rm:" + r.name, { uninstall: [r.name] }); }, { disabled: !r.byConfig, title: !r.byConfig ? "Dipasang karena dibutuhkan " + (r.by || "paket lain") + "; lepas itu dulu" : undefined }));
                } }] }) : h(R.EmptyState, { title: "Belum ada paket terpasang" }, "Semua unit masih dibaca dari folder kernel.")),
          h(R.Card, { title: "Pembaruan", extra: allUpd.length ? h("span", { className: "rk-card-sub" }, updates.length + " tersedia") : null },
            updRows.length ? h(R.Table, { card: false, rows: updRows,
              columns: [{ key: "name", label: "Nama", render: function (v) { return h("b", null, v); } },
                { key: "from", label: "Saat ini", render: function (v) { return mono(v); } },
                { key: "to", label: "Baru", render: function (v, r) { return h("span", { className: "cn-chips" }, mono(v), r.major ? h(R.Lozenge, { tone: "warn", title: "Di luar rentang versi di config.rk: perlu mengubah rentang" }, "major") : null); } },
                { key: "log", label: "Perubahan", render: function (v, r) { return h("span", { className: "cn-pkg-log" }, newLine(r.u) || "—"); } },
                { key: "act", label: "Tindakan", render: function (v, r) { return btn("upd:" + r.name, "Perbarui", function () { upgrade(r.u); }, { variant: "primary" }); } }] })
            : h("p", { className: "cn-empty-line" }, "Semua paket sudah memakai versi terbaru di indeks.")),
          h(R.Card, { title: "Dilepas", extra: h("span", { className: "rk-card-sub" }, "Tabel dan datanya disimpan sampai dihapus") },
            detRows.length ? h(R.Table, { card: false, rows: detRows,
              columns: [{ key: "name", label: "Nama", render: function (v) { return h("b", null, v); } },
                { key: "version", label: "Versi", render: function (v) { return mono(v); } },
                { key: "total", label: "Baris disimpan", render: function (v, r) {
                  return h("span", { className: "cn-chips" }, Object.keys(r.u.rows || {}).sort().map(function (m) {
                    return isOwner ? h("button", { key: m, type: "button", className: "cn-chip cn-chip-btn", title: "Lihat baris, hanya baca", onClick: function () { setRowsOf(m); } }, m + " · " + num(r.u.rows[m]))
                      : h("span", { key: m, className: "cn-chip" }, m + " · " + num(r.u.rows[m])); }));
                } },
                { key: "at", label: "Dilepas sejak", render: function (v) { return v ? dt(v) : "—"; } },
                { key: "act", label: "Tindakan", render: function (v, r) {
                  var why = ro ? ROWHINT : !isOwner ? "Hanya pemilik yang bisa menghapus data paket" : undefined;
                  return h("span", { className: "cn-chips" }, btn("re:" + r.name, "Pasang lagi", function () { plan("re:" + r.name, { install: [r.name] }); }),
                    btn("purge:" + r.name, "Hapus data", function () { setPurge(r.name); }, { variant: "danger", disabled: ro || !isOwner, title: why }));
                } }] })
            : h("p", { className: "cn-empty-line" }, "Tidak ada paket yang dilepas.")),
          h(DataPatchesCard),
          h("p", { className: "cn-note cn-note-top" }, "Pasang, perbarui, lepas dan hapus data selalu lewat change set: divalidasi, dipratinjau, lalu disetujui. Memasang paket tidak dikembalikan lewat Kembalikan; lepas lewat Lepas."))),
      purge ? h(PurgeDialog, { unit: detached.filter(function (u) { return u.name === purge; })[0] || { name: purge, rows: {} }, onClose: function () { setPurge(null); },
        onDone: function (c) { setPurge(null); ctx.toast("ok", "Penghapusan diusulkan", c.title); ctx.csChanged(); ctx.nav("/changesets/" + c.id); } }) : null,
      rowsOf ? h(DetachedRowsDrawer, { model: rowsOf, onError: function (e) { ctx.toast("bad", "CSV tidak bisa diunduh", (e && e.message) || String(e)); }, onClose: function () { setRowsOf(null); } }) : null);
  }
  function PurgeDialog(p) {
    var ts = useState(""), typed = ts[0], setTyped = ts[1], bs = useState(false), busy = bs[0], setBusy = bs[1], es = useState(null), err = es[0], setErr = es[1];
    var u = p.unit, models = Object.keys(u.rows || {}).sort(), ok = typed === u.name;
    function go() {
      if (!ok || busy) return;
      setBusy(true); setErr(null);
      api.packagesPurge(u.name, typed).then(function (c) { setBusy(false); p.onDone(c); }, function (e) { setBusy(false); setErr((e && e.message) || String(e)); });
    }
    return h(R.Dialog, { title: "Hapus data " + u.name, onClose: p.onClose,
      footer: [h(R.Button, { key: "c", variant: "quiet", onClick: p.onClose }, "Batal"), h(R.Button, { key: "o", variant: "danger", loading: busy, disabled: !ok, onClick: go }, "Usulkan penghapusan")] },
      h("div", { className: "cn-stackv" },
        err ? h(R.Alert, { tone: "bad", title: "Tidak bisa diusulkan" }, err) : null,
        h("p", null, "Tabel ", models.length ? mono(models.join(", ")) : "paket ini", " dan semua barisnya dihapus permanen dari semua organisasi. Tidak bisa dikembalikan."),
        h("p", null, h("b", null, "Cadangan diambil dulu."), " Seluruh instalasi dicadangkan dan dibaca ulang sebelum apa pun dihapus; kalau cadangan gagal, tidak ada yang dihapus."),
        h("p", null, "Console hanya mengusulkan, lalu pemilik menyetujui. Operator yang menerapkannya di host dengan ", mono("rangka purge --changeset <id>"), "."),
        h(R.Field, { label: "Ketik nama paket untuk mengonfirmasi", hint: u.name, value: typed, autoFocus: true, onChange: function (e) { setTyped(e.target.value); } })));
  }
  function DetachedRowsDrawer(p) {
    var f = useLoad(function () { return api.packagesDetached(p.model, { limit: 50, offset: 0 }); }, [p.model]);
    var rows = (f.data && f.data.data) || [], cols = [];
    rows.forEach(function (r) { Object.keys(r).forEach(function (k) { if (cols.indexOf(k) < 0 && cols.length < 6 && (r[k] == null || typeof r[k] !== "object")) cols.push(k); }); });
    var cs = useState(false), saving = cs[0], setSaving = cs[1];
    function csv() { setSaving(true); api.packagesDetachedCsv(p.model).then(function () { setSaving(false); }, function (e) { setSaving(false); p.onError && p.onError(e); }); }
    return h(R.Drawer, { title: p.model, subtitle: "Baris yang disimpan · hanya baca", icon: "store", wide: true, onClose: p.onClose,
      headerActions: api.mode === "demo" ? null : h(R.Button, { size: "sm", loading: saving, onClick: csv }, "Unduh CSV") },
      f.error ? h(ErrorBox, { error: f.error, onRetry: f.reload }) : !f.data ? h(Loading)
      : h(R.DrawerSection, { title: num(f.data.total) + " baris" + (f.data.total > rows.length ? " (" + rows.length + " pertama)" : "") },
        miniTable(cols, rows.map(function (r) { return cols.map(function (c) { return r[c] == null ? "—" : String(r[c]); }); }), "Tidak ada baris di organisasi ini.")));
  }

  /* ================================================================ Connectors */
  function ConnectorsScreen(ctx) {
    var meta = ctx.meta, s = ctx.status, conns = meta.connectors || {};
    var ds = useState(null), open = ds[0], setOpen = ds[1];
    var kr = useState(0), keysRev = kr[0], setKeysRev = kr[1];
    // back from the vendor's consent screen (contract 0090 §4): ?oauth=connected|error&code=…&connector=… opens the
    // connector and says what happened; the query leaves the address bar so a reload does not repeat it
    useEffect(function () {
      var q = new URLSearchParams(window.location.search), result = q.get("oauth"), name = q.get("connector");
      if (!result) return;
      if (name && /^[a-z][a-z0-9_]*$/.test(name)) setOpen(name);
      if (result === "connected") ctx.toast("ok", "Akun tersambung", name || "");
      else ctx.toast("bad", "Belum tersambung", CONSENT_ERROR[q.get("code")] || CONSENT_ERROR.default);
      ["oauth", "code", "connector"].forEach(function (k) { q.delete(k); });
      var rest = q.toString();
      try { window.history.replaceState(null, "", window.location.pathname + (rest ? "?" + rest : "") + window.location.hash); } catch (e) { /* a sandboxed frame */ }
    }, []);
    var full = useLoad(function () { return open ? api.file("connectors/" + open + ".rk") : Promise.resolve(null); }, [open]);
    var events = useLoad(function () { return open ? api.audit({ kind: "connector", limit: 100 }) : Promise.resolve([]); }, [open, ctx.csRev]);
    var maps = useLoad(function () { return open ? api.mappings({ connector: open }).catch(function () { return null; }) : Promise.resolve([]); }, [open, ctx.csRev]);
    // the catalogue (contract 0036) adds the connectors on disk that are not installed; a 403 leaves the installed ones
    var cat = useLoad(function () { return api.catalogue().catch(function () { return null; }); }, [ctx.csRev]);
    var catConns = ((cat.data || {}).connectors || []);
    function catOf(n) { return catConns.filter(function (x) { return x.name === n; })[0] || null; }
    function healthOf(n) { var st = (s.connectors || []).filter(function (x) { return x.name === n; })[0]; return st || null; }
    // health per connector (contract 0080): owner and connector_auth roles; a 403 or an older kernel keeps the status counts
    // only a 403 (not the owner) or a 404 (an older kernel) falls back quietly; any other failure is said under the table
    var hl = useLoad(function () { return api.connectorsHealth().catch(function (e) { if (e && (e.status === 403 || e.status === 404)) return null; throw e; }); }, [ctx.csRev]);
    var hsBy = {};
    (((hl.data || {}).connectors) || []).forEach(function (x) { hsBy[x.connector] = x; });
    var rows = Object.keys(conns).map(function (n) {
      var c = conns[n], st = healthOf(n) || {};
      return { id: n, name: c.name || n, vendor: c.vendor, version: c.version, lbl: L(c.label) || n, triggers: (c.triggers || []).length, actions: (c.actions || []).length, st: st, hs: hsBy[n] || null,
        installed: true, health: hsBy[n] ? HEALTH_ORDER.indexOf(hsBy[n].state) : !st.name ? 6 : st.ok === false ? 0 : st.errors_24h ? 2 : 5 };
    }).concat(catConns.filter(function (x) { return !conns[x.name]; }).map(function (x) {
      return { id: x.name, name: x.name, vendor: x.vendor, version: x.version, lbl: L(x.label) || x.name, triggers: null, actions: null, st: {}, installed: false, health: 7 };
    }));
    var available = rows.filter(function (r) { return !r.installed; }).length;
    function health(r) { return r && r.hs ? h(HealthWord, { h: r.hs }) : r && r.health === 7 ? h(R.Lozenge, null, "Belum dipasang") : !r || r.health === 6 ? h(R.Lozenge, null, "Tak dilaporkan") : r.health === 0 ? h(R.Lozenge, { tone: "bad", bold: true }, "Gangguan") : r.health === 2 ? h(R.Lozenge, { tone: "warn" }, r.st.errors_24h + " galat 24 jam") : h(R.Lozenge, { tone: "ok" }, "Sehat"); }
    var ce = open && catOf(open);
    var c = open && (conns[open] || (ce ? { label: ce.label, version: ce.version, vendor: ce.vendor, triggers: [], actions: [] } : null)), cst = (open && healthOf(open)) || {}, def = (full.data && full.data.parsed) || {};
    var usedBy = open ? Object.keys(meta.flows || {}).filter(function (f) { var fl = meta.flows[f]; return String(fl.on || "").indexOf(open + ".") === 0 || JSON.stringify(fl.steps || []).indexOf('"' + open + ".") >= 0; }) : [];
    var notify = siteSystem(meta).notify || {}, notifyUse = open && Object.keys(notify).filter(function (k) { return (notify[k] || {}).connector === open; });
    var evs = (events.data || []).filter(function (a) { return a.target === "connector/" + open || a.actor === open; }).slice(0, 8);
    var KIND = { "connector.event": ["info", "Peristiwa"], "connector.call": ["ok", "Panggilan"], "connector.error": ["bad", "Galat"] };
    return h(React.Fragment, null,
      h(R.PageHeader, { title: "Konektor", breadcrumb: ["Rangka Console", "Lapis 3", "Konektor"], onNavigate: function () {}, extra: h(R.Button, { icon: "switch", onClick: function () { ctx.nav("/mappings"); } }, "Pemetaan data"), subtitle: "Terpasang: dipicu atau dipanggil flow, dipakai notify di system.rk, atau disebut config.rk connectors" + (available ? " · " + available + " lagi belum dipasang" : "") }),
      h("div", { className: "rk-shell-content" },
        hl.error ? h("p", { className: "cn-note cn-note-top", role: "status" }, "Kesehatan penghubung tidak bisa dimuat (" + ((hl.error && hl.error.message) || "galat") + "). Kolom Kesehatan memakai hitungan /system/status.") : null,
        rows.length ? h(R.Table, { card: false, searchPlaceholder: "Cari konektor…", rows: rows, onOpen: function (r) { setOpen(r.id); },
          columns: [{ key: "lbl", label: "Konektor", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", null, v), h("small", null, mono(r.id), r.vendor ? " · " + r.vendor : "")); } },
            { key: "version", label: "Versi", render: function (v) { return mono(v || "—"); } },
            { key: "health", label: "Kesehatan", render: function (v, r) { return health(r); } },
            { key: "triggers", label: "Pemicu", numeric: true, render: function (v) { return v == null ? "—" : num(v); } }, { key: "actions", label: "Aksi", numeric: true, render: function (v) { return v == null ? "—" : num(v); } },
            { key: "ev", label: "Peristiwa 24 jam", numeric: true, render: function (v, r) { return num(r.st.events_24h); } },
            { key: "calls", label: "Panggilan 24 jam", numeric: true, render: function (v, r) { return num(r.st.calls_24h); } },
            { key: "last", label: "Peristiwa terakhir", render: function (v, r) { return h("span", { className: "cn-nowrap", title: dt(r.st.last_event_at) }, r.st.last_event_at ? rel(r.st.last_event_at) : "Belum ada"); } }] })
          : h(R.EmptyState, { title: "Belum ada konektor" }, "Konektor terpasang saat flow memakainya (on: atau call:), system.rk notify menyebutnya, atau config.rk connectors mendaftarnya.")),
      c ? h(R.Drawer, { title: L(c.label) || open, subtitle: open + " " + (c.version || "") + (c.vendor ? " · " + c.vendor : ""), icon: "plug", wide: true, onClose: function () { setOpen(null); },
          headerActions: health(rows.filter(function (r) { return r.id === open; })[0]) },
        ce ? h(R.DrawerSection, { title: "Katalog" }, h(R.Descriptions, { column: 2, items: [
          ["Status", ce.provided_by === "host" && ce.state === "needs_auth" ? "Menunggu Rangka Cloud" : { available: "Belum dipasang", needs_auth: "Perlu kunci", untested: "Belum diuji", ready: "Siap", error: "Gangguan", host_unavailable: "Tidak tersedia di kernel ini" }[ce.state] || ce.state],
          ["Disediakan", ce.provided_by === "host" ? "◆ Rangka Cloud (provided_by: host)" : "Pemilik usaha"]].concat(tierEnvRows(ce), [
          ["Ringkasan", L(ce.summary) || "Belum ada ringkasan"], ["Uang", ce.money ? "Menyentuh uang" : "Tidak"],
          ["Host", (ce.hosts || []).length ? h(React.Fragment, null, mono(ce.hosts.join(", ")), ce.host_risk === "any_domain" ? h("small", null, " · kunci dikirim ke domain yang diketik pemilik (hanya https, hanya alamat publik)") : null) : "—"], ["Port", (ce.provides || []).length ? mono(ce.provides.join(", ")) : "—"],
          ["Dipilih untuk port", (ce.ports_selected || []).length ? mono(ce.ports_selected.join(", ")) : "—"]]) }),
          miniTable(["Kunci", "Rahasia", "Terisi"], (ce.auth || []).map(function (f) { return [h("span", { className: "cn-cell-title" }, h("b", null, L(f.label) || f.name), h("small", null, mono(f.name))), f.secret ? "Ya" : "Tidak", f.set ? "Terisi" : "Belum"]; }), "Tanpa kunci"),
          h("p", { className: "cn-note" }, ce.provided_by === "host" ? "Kunci konektor ini diisi Rangka Cloud dengan token secrets:host. Memasangnya lewat layanan ◆ di Rangka Cloud." : "Isi kunci di bagian Kunci di bawah. Memasang konektor lewat change set.")) : null,
        h(HealthPanel, { key: "health-" + open, name: open, csRev: ctx.csRev, fallback: h(R.Descriptions, { column: 2, items: [["Status", cst.ok === false ? "Gangguan" : cst.name ? "Sehat" : "Tidak dilaporkan"], ["Peristiwa 24 jam", num(cst.events_24h)], ["Panggilan 24 jam", num(cst.calls_24h)],
          ["Galat 24 jam", num(cst.errors_24h)], ["Peristiwa terakhir", cst.last_event_at ? dt(cst.last_event_at) : "Belum ada"], ["Batas", (def.limits || {}).rate || "—"]] }) }),
        h(R.DrawerSection, { title: "Dipakai oleh" }, usedBy.length || (notifyUse && notifyUse.length) ? h("div", { className: "cn-chips" }, usedBy.map(function (f) { return h("a", { key: f, className: "cn-chip cn-link", href: "#/apps/flow/" + f }, "Flow " + f); }),
          (notifyUse || []).map(function (k) { return h("a", { key: k, className: "cn-chip cn-link", href: "#/system/notify" }, "Notifikasi " + k + " (system.rk)"); })) : h("p", { className: "cn-muted" }, "Tidak dipakai.")),
        maps.data ? h(R.DrawerSection, { title: "Pemetaan data" }, maps.data.length ? h("ul", { className: "cn-map-links" }, maps.data.map(function (m) {
          var tm = (meta.models || {})[m.target] || {};
          return h("li", { key: m.name }, h("a", { className: "cn-link", href: "#/mappings/" + m.name }, L(m.label) || m.name), h("small", null, mono((m.source.trigger || m.source.action)), " → " + (L(tm.label) || m.target)));
        })) : h("p", { className: "cn-muted" }, "Belum ada pemetaan dari konektor ini.")) : null,
        ce && ce.consent && ce.provided_by !== "host" ? h(ConsentPanel, { key: "oauth-" + open + "-" + keysRev, name: open, vendor: c.vendor || L(c.label) || open, ctx: ctx, onChanged: function () { cat.reload(); setKeysRev(keysRev + 1); } }) : null,
        h(KeysPanel, { key: open + "-" + keysRev, name: open, ctx: ctx, onChanged: function () { cat.reload(); setKeysRev(keysRev + 1); } }),
        h(R.DrawerSection, { title: "Pemicu" }, miniTable(["Nama", "Lewat", "Data"], (def.triggers || (c.triggers || []).map(function (n) { return { name: n }; })).map(function (t) { return [h("span", { className: "cn-cell-title" }, h("b", null, L(t.label) || t.name), h("small", null, mono(open + "." + t.name))), t.via || "—", h("span", { className: "cn-chips" }, Object.keys(t.emit || {}).map(function (k) { return h("span", { key: k, className: "cn-chip" }, k); }))]; }), "Tanpa pemicu")),
        h(R.DrawerSection, { title: "Aksi" }, miniTable(["Nama", "Permintaan", "Coba ulang"], (def.actions || (c.actions || []).map(function (n) { return { name: n }; })).map(function (a) { return [h("span", { className: "cn-cell-title" }, h("b", null, L(a.label) || a.name), h("small", null, mono(a.name))), a.request ? mono(((a.request || {}).method || "") + " " + String((a.request || {}).url || "").replace(/^https?:\/\//, "")) : "—", a.retry ? a.retry.max + "× " + (a.retry.backoff || "") : "—"]; }), "Tanpa aksi")),
        h(R.DrawerSection, { title: "Peristiwa terakhir" }, events.loading && !events.data ? h(Loading) : miniTable(["Waktu", "Jenis", "Ringkasan"], evs.map(function (e) { var k = KIND[e.kind] || ["default", e.kind]; return [h("span", { className: "cn-nowrap", title: dt(e.at) }, rel(e.at)), h(R.Lozenge, { tone: k[0] }, k[1]), e.summary]; }), "Belum ada peristiwa")),
        h(R.DrawerSection, { title: "Sumber" }, h(SourcePanel, { path: "connectors/" + open + ".rk", maxHeight: "360px" }))) : null);
  }
  /* Kesehatan penghubung (contract 0080): a word and a tone per state, never colour alone; the reason in a sentence. */
  var HEALTH_ORDER = ["failing", "needs_auth", "degraded", "not_configured", "disabled", "healthy"];
  var HEALTH_WORD = { healthy: ["ok", "Sehat"], degraded: ["warn", "Terganggu"], failing: ["bad", "Gagal"], needs_auth: ["bad", "Perlu disambung ulang"],
    not_configured: ["warn", "Belum diatur"], disabled: ["default", "Nonaktif"] };
  var HEALTH_REASON = {
    ok: "Panggilan terakhir berhasil dan tidak ada galat dalam 24 jam.",
    idle: "Belum ada panggilan atau peristiwa dalam 7 hari.",
    errors: "Ada panggilan yang gagal dalam 24 jam terakhir.",
    rate_limited: "Penyedia menolak sebagian panggilan karena terlalu sering (HTTP 429). Panggilan itu dicoba ulang.",
    vendor_refused: "Penyedia menolak kunci yang tersimpan (HTTP 401, atau login surel ditolak). Periksa kuncinya di akun penyedia, lalu isi ulang di bagian Kunci.",
    vendor_forbidden: "Penyedia menerima kuncinya tetapi menolak sebagian permintaan (HTTP 403). Periksa izin atau cakupan (scope) kunci itu di akun penyedia.",
    oauth2_refresh_failed: "Izin masuk ke penyedia sudah habis dan tidak bisa diperbarui. Sambungkan ulang akunnya.",
    keys_missing: "Ada kunci wajib yang belum diisi, jadi belum ada yang dikirim.",
    not_installed: "Konektor ini belum dipasang.",
    host_unavailable: "Disediakan Rangka Cloud dan tidak dilayani kernel ini.",
    untested: "Isi file konektor berubah dan belum diuji, jadi tidak ada yang dikirim.",
    sandbox: "Ruang coba tidak mengirim apa pun ke penyedia."
  };
  var PER_WORD = { second: "detik", minute: "menit", hour: "jam", day: "hari" };
  var JOB_WORD = { completed: "berhasil", discarded: "gagal", running: "berjalan", available: "menunggu", retryable: "dicoba ulang", cancelled: "dibatalkan" };
  function every(s) { return s < 60 ? s + " detik" : s < 3600 ? Math.round(s / 60) + " menit" : Math.round(s / 3600) + " jam"; }
  function healthReason(x) {
    if (x.state === "failing") return "Sebagian besar panggilan dalam 24 jam terakhir gagal, termasuk yang terakhir.";
    return HEALTH_REASON[x.reason] || x.reason || "";
  }
  function HealthWord(p) { var w = HEALTH_WORD[p.h.state] || ["default", p.h.state]; return h(R.Lozenge, { tone: w[0], bold: p.h.state === "failing" || p.h.state === "needs_auth" }, w[1]); }
  function ms(v) { return v == null ? "—" : Math.round(v).toLocaleString("id-ID") + " ms"; }
  function pct(v) { return v == null ? "—" : (Math.round(v * 1000) / 10).toLocaleString("id-ID") + "%"; }
  function when(iso) { return iso ? h("span", { className: "cn-nowrap", title: dt(iso) }, rel(iso)) : "Belum ada"; }
  function HealthPanel(p) {
    var hd = useLoad(function () { return api.connectorHealth(p.name); }, [p.name, p.csRev]);
    var x = hd.data, body;
    if (hd.error && (hd.error.status === 403 || hd.error.status === 404)) body = h(React.Fragment, null, p.fallback,
      hd.error.status === 403 ? h("p", { className: "cn-note" }, "Rincian kesehatan hanya bisa dilihat oleh pemilik usaha atau peran yang diberi izin connector_auth.") : null);
    else if (hd.error) body = h(ErrorBox, { error: hd.error, onRetry: hd.reload });
    else if (!x) body = h(Loading, { lines: 3 });
    else {
      var w1 = x.window_24h || {}, w7 = x.window_7d || {}, le = x.last_error, q = x.quota, wh = x.webhooks;
      var quota = !q ? "Tidak dicantumkan" : q.limit ? h("span", null, num(q.limit.count) + " per " + (PER_WORD[q.limit.per] || q.limit.per) + " · puncak 24 jam " + num(q.used_peak_24h) + " per " + (PER_WORD[q.limit.per] || q.limit.per) + " ",
        q.near ? h(R.Lozenge, { tone: "warn" }, "Mendekati batas") : null) : q.rate || "Tidak dicantumkan";
      body = h("div", { className: "cn-health-body" },
        h("p", { className: "cn-health-line" }, h(HealthWord, { h: x }), " ", healthReason(x)),
        h(R.Descriptions, { column: 2, items: [
          ["Berhasil terakhir", when(x.last_success_at)],
          ["Galat terakhir", le ? h("span", null, when(le.at), " · ", mono(le.code || "galat"), le.status ? " · HTTP " + le.status : "") : "Belum ada"],
          ["Antrean", num((x.queue || {}).pending) + " menunggu · " + num((x.queue || {}).failed_7d) + " gagal (7 hari)"],
          ["Batas penyedia", quota]].concat(q && q.limit && q.rate ? [["Tertulis di konektor", q.rate]] : [])
          .concat(wh ? [["Webhook 24 jam", num(wh.received_24h) + " diterima · " + num(wh.refused_24h) + " ditolak (tanda tangan atau token salah)"]] : []) }),
        miniTable(["Rentang", "Panggilan", "Galat", "Tingkat galat", "Ditolak 429", "p50", "p95"], [w1, w7].map(function (w, i) {
          return [i ? "7 hari" : "24 jam", num(w.calls), num(w.errors), pct(w.error_rate), num(w.rate_limited), ms(w.p50_ms), ms(w.p95_ms)]; }), ""),
        (x.polls || []).length ? miniTable(["Pemicu poll", "Tiap", "Terakhir jalan", "Berikutnya", "Kursor bergerak"], x.polls.map(function (pl) {
          return [mono(pl.trigger), every(pl.every_s), pl.last_run_at ? h("span", null, when(pl.last_run_at), pl.last_state ? " · " + (JOB_WORD[pl.last_state] || pl.last_state) : "") : "Belum pernah",
            when(pl.next_run_at), when(pl.cursor_at)]; }), "") : null,
        x.recent_errors ? h("div", { className: "cn-health-errs" }, h("h4", null, "Galat terbaru (7 hari)"),
          miniTable(["Waktu", "Kode", "Aksi/pemicu", "Pesan"], x.recent_errors.map(function (e) {
            return [when(e.at), mono(e.code || "—"), e.action || e.trigger || "—", h("span", { className: "cn-health-msg" }, e.message)]; }), "Tidak ada galat dalam 7 hari.")) : null);
    }
    return h(R.DrawerSection, { title: "Kesehatan" }, body,
      h("p", { className: "cn-note" }, "Dihitung dari jejak audit: panggilan, galat, peristiwa, dan antrean. Pesan galat sudah disamarkan, kunci tidak pernah ditampilkan."));
  }
  /* Sambungkan: OAuth consent (contract 0090). The kernel sends the browser to the vendor's consent screen and back;
     the Console never sees a token, a code or a client secret. */
  var CONSENT_ERROR = {
    invalid_state: "Sesi persetujuan sudah habis atau dimulai orang lain. Tekan Sambungkan lagi.",
    signed_out: "Kamu keluar sebelum persetujuan selesai. Masuk lagi, lalu tekan Sambungkan.",
    consent_denied: "Persetujuan dibatalkan di halaman penyedia.",
    provider_error: "Penyedia menolak persetujuan. Coba lagi.",
    exchange_failed: "Penyedia menolak kode persetujuan. Tekan Sambungkan lagi.",
    oauth_unavailable: "Penyedia sedang tidak bisa dihubungi. Coba lagi sebentar.",
    issuer_mismatch: "Jawaban datang dari penyedia lain, jadi persetujuan dihentikan demi keamanan.",
    app_changed: "Aplikasi OAuth berubah saat persetujuan berjalan. Tekan Sambungkan lagi.",
    account_changed: "Kunci akun konektor berubah saat persetujuan berjalan. Tekan Sambungkan lagi.",
    secret_host_refused: "Alamat token penyedia tidak terdaftar di konektor ini.",
    forbidden: "Kamu tidak lagi punya izin mengatur kunci konektor ini. Minta pemilik usaha menyambungkannya.",
    rate_limited: "Terlalu banyak percobaan. Tunggu sebentar, lalu coba lagi.",
    "default": "Persetujuan belum berhasil. Coba lagi."
  };
  var CONSENT_SOURCE = { owner: "aplikasi OAuth milikmu (Client ID di bagian Kunci)", site: "aplikasi OAuth situs ini", host: "aplikasi OAuth Rangka Cloud" };
  function ConsentPanel(p) {
    var ctx = p.ctx;
    var st = useLoad(function () { return api.connectorOAuth(p.name); }, [p.name]);
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var cs = useState(false), confirming = cs[0], setConfirming = cs[1];
    var d = st.data || {};
    if (st.error && st.error.status === 403) return null; // Kunci below says who may connect
    function failed(e) { setBusy(false); ctx.toast("bad", "Belum tersambung", (e && e.message) || CONSENT_ERROR.default); }
    function connect() {
      setBusy(true);
      api.startConnectorOAuth(p.name, "/console/#/connectors").then(function (r) {
        if (r && r.authorize_url) { // to the vendor over https only; the callback brings us back
          if (!/^https:\/\//.test(r.authorize_url)) { failed({ message: CONSENT_ERROR.default }); return; }
          window.location.assign(r.authorize_url); return;
        }
        setBusy(false); st.reload(); if (p.onChanged) p.onChanged(); ctx.toast("ok", "Akun tersambung", p.name);
      }, failed);
    }
    function disconnect() {
      setConfirming(false); setBusy(true);
      api.disconnectConnectorOAuth(p.name).then(function (r) {
        setBusy(false); st.reload(); if (p.onChanged) p.onChanged();
        ctx.toast("ok", "Sambungan diputus", r && r.revoked ? "Izin juga dicabut di " + p.vendor + "." : "Token dihapus dari Rangka.");
      }, failed);
    }
    var body;
    if (st.error) body = h(ErrorBox, { error: st.error, onRetry: st.reload });
    else if (st.loading && !st.data) body = h(Loading);
    else if (!d.supported) return null;
    else if (!d.driver_writable) body = h(R.Alert, { tone: "info", title: "Belum bisa disambungkan di situs ini" }, "Token persetujuan disimpan terenkripsi di basis data. Situs ini memakai kunci dari system.rk (driver env, file atau vault), jadi isi token di sana.");
    else if (d.connected) body = h(React.Fragment, null,
      h("div", { className: "cn-consent", role: "status" },
        h(R.Lozenge, { tone: "ok", bold: true }, "Tersambung"),
        h("span", null, d.account ? h(React.Fragment, null, "sebagai ", h("b", null, d.account)) : "Akun " + p.vendor),
        d.connected_at ? h("span", { className: "cn-muted cn-nowrap", title: dt(d.connected_at) }, rel(d.connected_at) + (d.connected_by ? " · " + d.connected_by : "")) : null),
      d.via ? h("p", { className: "cn-note" }, "Lewat " + (CONSENT_SOURCE[d.via.source] || d.via.source) + ".") : null,
      confirming
        ? h("div", { className: "cn-consent-confirm", role: "group", "aria-label": "Konfirmasi putuskan" },
            h("p", null, d.revocable ? "Putuskan sambungan? Izin di " + p.vendor + " ikut dicabut, dan flow yang memakai konektor ini berhenti sampai kamu menyambungkannya lagi." : "Putuskan sambungan? Token dihapus dari Rangka, dan flow yang memakai konektor ini berhenti sampai kamu menyambungkannya lagi."),
            h("div", { className: "cn-chips" },
              h(R.Button, { size: "sm", variant: "danger", onClick: disconnect, disabled: busy, autoFocus: true }, "Ya, putuskan"),
              h(R.Button, { size: "sm", variant: "quiet", onClick: function () { setConfirming(false); } }, "Batal")))
        : h("div", { className: "cn-chips" },
            h(R.Button, { size: "sm", onClick: connect, disabled: busy }, "Sambungkan ulang"),
            h(R.Button, { size: "sm", variant: "quiet", onClick: function () { setConfirming(true); }, disabled: busy }, "Putuskan")));
    else if (!d.app) body = h(R.Alert, { tone: "warn", title: "Belum ada aplikasi OAuth" },
      "Daftarkan aplikasi di " + p.vendor + " dengan alamat kembali ", h("code", { className: "cn-mono" }, d.redirect_uri), ", lalu isi Client ID dan Client secret-nya di bagian Kunci. Setelah itu tombol Sambungkan muncul di sini.");
    else body = h(React.Fragment, null,
      h("p", null, "Kamu akan dibawa ke halaman " + p.vendor + " untuk memberi izin, lalu kembali ke sini. Rangka tidak pernah melihat kata sandimu."),
      h("div", { className: "cn-chips" }, h(R.Button, { variant: "primary", onClick: connect, disabled: busy }, busy ? "Membuka " + p.vendor + "…" : "Sambungkan")),
      h("p", { className: "cn-note" }, "Memakai " + (CONSENT_SOURCE[d.app.source] || d.app.source) + "."));
    return h(R.DrawerSection, { title: "Sambungkan akun" }, body);
  }
  /* Kunci: connector secrets, write-only (contract 0017 §3). The Console sends a value once and never gets it back;
     it shows only whether a field is set, its last 4 characters for long values, and who set it. */
  function KeysPanel(p) {
    var ctx = p.ctx;
    var auth = useLoad(function () { return api.connectorAuth(p.name); }, [p.name]);
    var es = useState(null), editing = es[0], setEditing = es[1];
    var vs = useState(""), value = vs[0], setValue = vs[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var d = auth.data || {}, fields = d.fields || [], host = d.provided_by === "host";
    function done(msg, field) { setBusy(false); setEditing(null); setValue(""); auth.reload(); if (p.onChanged) p.onChanged(); ctx.toast("ok", msg, field); }
    function failed(e) {
      setBusy(false);
      if (e && (e.code === "account_host_changed" || e.code === "account_expected")) auth.reload(); // show the account the key would go to now
      ctx.toast("bad", e.code === "secrets_read_only_driver" ? "Kunci diatur di system.rk" : e.code === "secrets_key_missing" ? "Kernel belum punya kunci enkripsi" : e.code === "account_host_invalid" ? "Alamat akun tidak sah" : e.code === "account_host_first" ? "Isi alamat akun dulu" : e.code === "account_host_changed" ? "Alamat akun berubah: periksa lalu isi lagi" : e.code === "account_expected" ? "Muat ulang lalu simpan lagi" : e.status === 403 ? "Tidak ada akses" : "Kunci tidak tersimpan", (e && e.message) || String(e));
    }
    function save(f) {
      if (!value) return;
      setBusy(true);
      var v = value;
      setValue(""); // the value leaves the page state as soon as it is sent
      // a secret names the account shown in this form (contract 0082 §5): a host changed meanwhile refuses the key
      api.setConnectorAuth(p.name, f.field, v, f.secret ? d.account : undefined).then(function () { done("Kunci tersimpan", f.field); }, failed);
    }
    function clear(f) { setBusy(true); api.clearConnectorAuth(p.name, f.field).then(function () { done("Kunci dihapus", f.field); }, failed); }
    var body;
    if (auth.error && auth.error.status === 403) body = h(R.Alert, { tone: "warn", title: "Tidak ada akses" }, "Kunci penghubung hanya bisa dilihat dan diatur oleh pemilik usaha atau peran yang diberi izin connector_auth.");
    else if (auth.error) body = h(ErrorBox, { error: auth.error, onRetry: auth.reload });
    else if (auth.loading && !auth.data) body = h(Loading);
    else body = h(React.Fragment, null,
      host ? h(R.Alert, { tone: "info", title: "◆ Disediakan Rangka Cloud" }, "Kunci konektor ini diisi Rangka Cloud. Pemilik usaha tidak mengisinya.") : null,
      d.writable || host ? null : h(R.Alert, { tone: "info", title: "Diatur di system.rk" }, "Situs ini memakai driver " + (d.driver || "env") + ": kunci diikat di system.rk connector_auth ke ${VARIABEL}, bukan dari sini."),
      miniTable(["Kunci", "Status", "Diubah", ""], fields.map(function (f) {
        var state = f.set ? h(R.Lozenge, { tone: "ok" }, f.secret && f.hint ? "Terisi ····" + f.hint : f.secret ? "Terisi" : "Terisi: " + f.value) : host ? h(R.Lozenge, { tone: "warn" }, "Menunggu Rangka Cloud") : h(R.Lozenge, { tone: f.required ? "warn" : "default" }, f.required ? "Belum diisi" : "Belum diisi (opsional)");
        // a host connector's keys come from Rangka Cloud only (contract 0063 §2): no Isi, Ganti or Hapus here
        var actions = !d.writable || host ? null : editing === f.field
          ? h("form", { className: "cn-key-form", autoComplete: "off", onSubmit: function (e) { e.preventDefault(); save(f); } },
              h(R.Field, { label: "Nilai baru " + (L(f.label) || f.field), type: f.secret ? "password" : "text", value: value, autoComplete: f.secret ? "new-password" : "off", autoFocus: true, onChange: function (e) { setValue(e.target.value); } }),
              h("div", { className: "cn-chips" },
                h(R.Button, { size: "sm", variant: "primary", type: "submit", disabled: busy || !value }, "Simpan"),
                h(R.Button, { size: "sm", variant: "quiet", onClick: function () { setEditing(null); setValue(""); } }, "Batal")))
          : h("div", { className: "cn-chips" },
              h(R.Button, { size: "sm", onClick: function () { setEditing(f.field); setValue(""); }, disabled: busy }, f.set ? "Ganti" : "Isi"),
              f.set ? h(R.Button, { size: "sm", variant: "quiet", onClick: function () { clear(f); }, disabled: busy }, "Hapus") : null);
        return [h("span", { className: "cn-cell-title" }, h("b", null, L(f.label) || f.field), h("small", null, mono(f.field), f.secret ? " · rahasia" : "")), state,
          f.set_at ? h("span", { className: "cn-nowrap", title: dt(f.set_at) }, rel(f.set_at) + (f.source === "host" ? " · Rangka Cloud" : f.set_by ? " · " + f.set_by : "")) : "—", actions];
      }), "Konektor ini tidak butuh kunci"));
    return h(R.DrawerSection, { title: "Kunci" }, body,
      h("p", { className: "cn-note" }, "Nilai kunci dikirim sekali ke kernel dan tidak pernah dikirim balik ke Console, ke Zafdoz, atau ke change set."));
  }
  /* ================================================================ Pemetaan data (contract 0081) */
  /* Which vendor field goes into which Rangka field. Read from GET /api/v1/mappings; a change is a change set that
     writes the whole file to mappings/<name>.rk in the site (it replaces a module's mapping of the same name). */
  var MAP_FORBIDDEN = "Pemetaan data hanya bisa dilihat dan diubah oleh yang boleh mengusulkan perubahan.";
  function mapSourceRef(expr) { var m = /^\s*source\.([A-Za-z_]\w*)\s*$/.exec(typeof expr === "string" ? expr : ""); return m ? m[1] : null; }
  function mapLiteral(expr) { var m = /^\s*(?:'([^'\\]*)'|"([^"\\]*)")\s*$/.exec(typeof expr === "string" ? expr : ""); return m ? (m[1] != null ? m[1] : m[2]) : null; }
  function mapSourceText(m) { var s = m.source || {}; return s.connector + "." + (s.trigger || s.action); }
  function mapFieldOf(d, name) { return ((d && d.target_fields) || []).filter(function (f) { return f.name === name; })[0] || null; }
  function mapOptionLabel(f, v) { var o = ((f && f.options) || []).filter(function (x) { return x.value === v; })[0]; return o ? L(o.label) || v : v; }
  function mapFieldLabel(d, name) { var f = mapFieldOf(d, name); return f ? L(f.label) || name : name; }
  /** How a pair reads in words: a vendor field, a fixed value or an expression. */
  function mapFrom(d, f, v) {
    if (v && typeof v === "object") return h("span", { className: "cn-chips" }, h("span", { className: "cn-muted" }, "Peta nilai dari"), mapFrom(d, f, v.from));
    if (typeof v !== "string") return h("span", null, "Nilai tetap ", mono(String(v)));
    var ref = mapSourceRef(v), lit = mapLiteral(v);
    if (ref) return h("span", { className: "cn-chip" }, ref);
    if (lit != null) return h("span", null, "Nilai tetap ", h("b", null, f && f.type === "select" ? mapOptionLabel(f, lit) : lit));
    return h("span", { className: "cn-cell-title" }, h("small", null, "Ekspresi"), mono(v));
  }
  function MappingsScreen(ctx) {
    if (ctx.route.parts[0]) return h(MappingDetail, Object.assign({ name: ctx.route.parts[0] }, ctx));
    var list = useLoad(function () { return api.mappings(); }, [ctx.csRev]);
    var rows = (list.data || []).map(function (m) {
      var tm = (ctx.meta.models || {})[m.target] || {}, c = (ctx.meta.connectors || {})[m.source.connector] || {};
      return { id: m.name, m: m, lbl: L(m.label) || m.name, src: L(c.label) || m.source.connector, trig: m.source.trigger || m.source.action, target: L(tm.label) || m.target,
        key: m.key ? L(((tm.fields || []).filter(function (f) { return f.name === m.key; })[0] || {}).label) || m.key : "", pairs: Object.keys(m.fields || {}).length, used: (m.used_by || []).length, origin: m.app === "site" ? "Perusahaan" : "Modul " + m.app };
    });
    var body = list.error && list.error.status === 403 ? h(R.Alert, { tone: "warn", title: "Tidak ada akses" }, MAP_FORBIDDEN)
      : list.error ? h(ErrorBox, { error: list.error, onRetry: list.reload })
      : list.loading && !list.data ? h(Loading)
      : rows.length ? h(R.Table, { card: false, searchPlaceholder: "Cari pemetaan…", rows: rows, onOpen: function (r) { ctx.nav("/mappings/" + r.id); },
          columns: [{ key: "lbl", label: "Pemetaan", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", null, v), h("small", null, mono(r.id))); } },
            { key: "src", label: "Dari konektor", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", null, v), h("small", null, mono(r.trig))); } },
            { key: "target", label: "Ke tabel" }, { key: "pairs", label: "Kolom", numeric: true, render: function (v) { return num(v); } },
            { key: "key", label: "Dicocokkan lewat", render: function (v) { return v || h("span", { className: "cn-muted" }, "Selalu data baru"); } },
            { key: "origin", label: "Asal" }] })
      : h(R.EmptyState, { title: "Belum ada pemetaan data" }, "Pemetaan dikirim modul (mappings/*.rk) atau dibuat perusahaan. Flow memakainya dengan langkah map:.");
    return h(React.Fragment, null,
      h(R.PageHeader, { title: "Pemetaan data", breadcrumb: ["Konektor", "Pemetaan data"], onNavigate: function () { ctx.nav("/connectors"); }, onBack: function () { ctx.nav("/connectors"); }, subtitle: "Kolom data dari konektor yang masuk ke tabel Rangka, dan terjemahan nilainya" }),
      h("div", { className: "rk-shell-content" }, body));
  }
  /** The mapping object as the file holds it, from the detail and the edited fields. */
  function mapDoc(d, fields) {
    var out = { name: d.name, label: d.label, source: d.source, target: d.target, fields: fields };
    if (d.description && (typeof d.description === "string" || Object.keys(d.description).length)) out.description = d.description;
    if (d.key) out.key = d.key;
    return out;
  }
  function MappingDetail(ctx) {
    var det = useLoad(function () { return api.mapping(ctx.name); }, [ctx.name, ctx.csRev]);
    var es = useState(null), draft = es[0], setDraft = es[1]; // null = reading; else the fields being edited
    var ss = useState(null), sample = ss[0], setSample = ss[1];
    var ps = useState(null), prev = ps[0], setPrev = ps[1], bs = useState(false), busy = bs[0], setBusy = bs[1], perr = useState(null), sampleErr = perr[0], setSampleErr = perr[1];
    var ds = useState(false), proposing = ds[0], setProposing = ds[1], ads = useState(""), adding = ads[0], setAdding = ads[1];
    var d = det.data;
    useEffect(function () {
      if (!d || sample != null) return;
      var s = d.sample && d.sample.event, skel = {};
      if (!s) (d.source_fields || []).forEach(function (f) { skel[f] = ""; });
      setSample(JSON.stringify(s || skel, null, 2));
    }, [d]);
    if (det.error) return h(React.Fragment, null, h(R.PageHeader, { title: ctx.name, breadcrumb: ["Pemetaan data", ctx.name], onNavigate: function () { ctx.nav("/mappings"); }, onBack: function () { ctx.nav("/mappings"); } }),
      h("div", { className: "rk-shell-content" }, det.error.status === 403 ? h(R.Alert, { tone: "warn", title: "Tidak ada akses" }, MAP_FORBIDDEN)
        : det.error.status === 404 ? h(R.EmptyState, { title: "Pemetaan " + ctx.name + " tidak ditemukan", actions: h(R.Button, { onClick: function () { ctx.nav("/mappings"); } }, "Kembali") })
        : h(ErrorBox, { error: det.error, onRetry: det.reload })));
    if (!d) return h("div", { className: "rk-shell-content" }, h(Loading));
    var canEdit = (ctx.meta.changesets || {}).propose !== false;
    var fields = draft || d.fields || {}, editing = !!draft;
    var srcName = L(d.connector_label) || d.source.connector, tgtName = L(d.target_label) || d.target;
    var order = (d.target_fields || []).map(function (f) { return f.name; });
    var names = Object.keys(fields).sort(function (a, b) { var i = order.indexOf(a), j = order.indexOf(b); return (i < 0 ? 999 : i) - (j < 0 ? 999 : j) || (a < b ? -1 : 1); });
    var srcOpts = (d.source_fields || []).map(function (f) { return { value: "src:" + f, label: f }; }).concat([{ value: "expr", label: "Ekspresi atau nilai tetap…" }]);
    function set(name, v) { var n = Object.assign({}, fields); if (v === undefined) delete n[name]; else n[name] = v; setDraft(n); setPrev(null); }
    function startEdit() { setDraft(JSON.parse(JSON.stringify(d.fields || {}))); setPrev(null); }
    function runPreview() {
      var s;
      try { s = JSON.parse(sample || "{}"); } catch (e) { setSampleErr("Contoh data bukan JSON yang benar: " + e.message); return; }
      if (!s || typeof s !== "object" || Array.isArray(s)) { setSampleErr("Contoh data harus satu objek JSON { … }"); return; }
      setSampleErr(null); setBusy(true);
      api.mappingPreview(editing ? { mapping: mapDoc(d, fields), sample: s } : { name: d.name, sample: s })
        .then(function (r) { setBusy(false); setPrev(r); }, function (e) { setBusy(false); setPrev({ failed: e }); });
    }

    /* one pair: Rangka field ← source */
    function pairRow(name) {
      var f = mapFieldOf(d, name), v = fields[name], isMap = v && typeof v === "object", ref = isMap ? null : mapSourceRef(v);
      var label = mapFieldLabel(d, name), control = null;
      if (editing && !isMap) {
        var sel = ref && (d.source_fields || []).indexOf(ref) >= 0 ? "src:" + ref : "expr";
        control = h("div", { className: "cn-map-edit" },
          h(R.NativeSelect, { label: "Ambil " + label + " dari", value: sel, options: srcOpts, onChange: function (e) { var x = e.target.value; set(name, x === "expr" ? (ref ? "" : v) : "source." + x.slice(4)); } }),
          sel === "expr" ? h(R.Field, { label: "Ekspresi untuk " + label, hint: "Nilai tetap ditulis dalam kutip, misalnya 'whatsapp'. Kolom konektor: source.<nama>.", value: typeof v === "string" ? v : String(v), spellCheck: false,
            onChange: function (e) { set(name, e.target.value); } }) : null,
          h("div", { className: "cn-chips" },
            f && f.type === "select" && (f.options || []).length ? h(R.Button, { size: "sm", variant: "quiet", onClick: function () { var o = {}; o[f.options[0].value] = f.options[0].value; set(name, { from: typeof v === "string" && v ? v : "source." + ((d.source_fields || [])[0] || "value"), values: o }); } }, "Pakai peta nilai") : null,
            d.key === name ? null : h(R.Button, { size: "sm", variant: "quiet", icon: "delete", onClick: function () { set(name, undefined); } }, "Hapus pasangan")));
      }
      return h("li", { key: name, className: "cn-map-row" },
        h("div", { className: "cn-map-to" }, h("b", null, label), h("small", null, mono(name), f && f.required ? " · wajib" : "", d.key === name ? " · kunci pencocok" : "", f && f.money ? " · uang" : "")),
        h("div", { className: "cn-map-from" }, control || h(React.Fragment, null, h("span", { className: "cn-map-arrow", "aria-hidden": "true" }, "←"), mapFrom(d, f, v))));
    }

    /* one value map: vendor value → Rangka option */
    function valueMap(name) {
      var f = mapFieldOf(d, name), vm = fields[name], label = mapFieldLabel(d, name), vals = vm.values || {}, keys = Object.keys(vals);
      var optList = ((f && f.options) || []).map(function (o) { return { value: o.value, label: L(o.label) || o.value }; });
      function setVM(next) { set(name, Object.assign({}, vm, next)); }
      function rename(oldK, newK) { var n = {}; keys.forEach(function (k) { n[k === oldK ? newK : k] = vals[k]; }); setVM({ values: n }); }
      var from = mapSourceRef(vm.from);
      var head = editing ? h("div", { className: "cn-map-edit" },
          h(R.NativeSelect, { label: "Nilai " + label + " diambil dari", value: from && (d.source_fields || []).indexOf(from) >= 0 ? "src:" + from : "expr", options: srcOpts,
            onChange: function (e) { var x = e.target.value; setVM({ from: x === "expr" ? vm.from : "source." + x.slice(4) }); } }),
          from && (d.source_fields || []).indexOf(from) >= 0 ? null : h(R.Field, { label: "Ekspresi nilai " + label, value: vm.from || "", spellCheck: false, onChange: function (e) { setVM({ from: e.target.value }); } }))
        : h("p", { className: "cn-note cn-map-note" }, "Nilai dari ", mapFrom(d, f, vm.from), " diterjemahkan ke pilihan ", h("b", null, label), ".");
      var rows = keys.map(function (k, i) {
        if (!editing) return [mono(k), h("span", { className: "cn-map-arrow", "aria-hidden": "true" }, "→"), h("b", null, f && f.type === "select" ? mapOptionLabel(f, vals[k]) : String(vals[k]))];
        return [h(R.Field, { key: "k", label: "Nilai dari " + srcName + " (" + (i + 1) + ")", value: k, spellCheck: false, onChange: function (e) { rename(k, e.target.value); } }),
          h("span", { key: "a", className: "cn-map-arrow", "aria-hidden": "true" }, "→"),
          h("div", { key: "v", className: "cn-map-pick" },
            optList.length ? h(R.NativeSelect, { label: "Jadi " + label + " (" + (i + 1) + ")", value: vals[k], options: optList.some(function (o) { return o.value === vals[k]; }) ? optList : [{ value: vals[k], label: vals[k] + " (bukan pilihan)" }].concat(optList),
                onChange: function (e) { var n = Object.assign({}, vals); n[k] = e.target.value; setVM({ values: n }); } })
              : h(R.Field, { label: "Jadi " + label + " (" + (i + 1) + ")", value: String(vals[k]), onChange: function (e) { var n = Object.assign({}, vals); n[k] = e.target.value; setVM({ values: n }); } }),
            h(R.IconButton, { icon: "delete", label: "Hapus nilai " + (k || "kosong"), onClick: function () { var n = Object.assign({}, vals); delete n[k]; setVM({ values: n }); } }))];
      });
      var hasDef = vm["default"] != null && vm["default"] !== "";
      var other = editing
        ? h(R.NativeSelect, { label: "Nilai lain jadi", value: hasDef ? String(vm["default"]) : "", options: [{ value: "", label: "Biarkan " + label + " seperti adanya" }].concat(optList),
            onChange: function (e) { var n = Object.assign({}, vm); if (e.target.value) n["default"] = e.target.value; else delete n["default"]; set(name, n); } })
        : h("p", { className: "cn-note" }, "Nilai lain: ", hasDef ? h("b", null, f && f.type === "select" ? mapOptionLabel(f, vm["default"]) : String(vm["default"])) : "kolom " + label + " dibiarkan seperti adanya.");
      return h(R.Card, { key: "vm-" + name, title: "Peta nilai: " + label, extra: editing ? h(R.Button, { size: "sm", variant: "quiet", onClick: function () { set(name, vm.from || ""); } }, "Jadikan pasangan biasa") : null },
        h("div", { className: "cn-card-pad-in" }, head,
          miniTable(["Nilai dari " + srcName, "", "Jadi " + label], rows, "Belum ada nilai yang diterjemahkan."),
          editing ? h(R.Button, { size: "sm", icon: "add", onClick: function () { var n = Object.assign({}, vals), k = "nilai_baru", j = 2; while (n[k] !== undefined) k = "nilai_baru_" + j++; n[k] = optList.length ? optList[0].value : ""; setVM({ values: n }); } }, "Tambah nilai") : null,
          other));
    }

    var unmappedTargets = (d.target_fields || []).filter(function (f) { return fields[f.name] === undefined; });
    var addPair = editing && unmappedTargets.length ? h("div", { className: "cn-map-add" },
      h(R.NativeSelect, { label: "Tambah kolom " + tgtName, value: adding || unmappedTargets[0].name, options: unmappedTargets.map(function (f) { return { value: f.name, label: (L(f.label) || f.name) + (f.required ? " (wajib)" : "") }; }), onChange: function (e) { setAdding(e.target.value); } }),
      h(R.Button, { icon: "add", onClick: function () { var n = adding || unmappedTargets[0].name; set(n, "source." + ((d.source_fields || [])[0] || n)); setAdding(""); } }, "Tambah pasangan")) : null;

    var missing = (d.target_fields || []).filter(function (f) { return f.required && fields[f.name] === undefined; });
    var vmNames = names.filter(function (n) { return fields[n] && typeof fields[n] === "object"; });
    var changed = editing && JSON.stringify(draft) !== JSON.stringify(d.fields || {});

    return h(React.Fragment, null,
      h(R.PageHeader, { title: L(d.label) || d.name, breadcrumb: ["Pemetaan data", L(d.label) || d.name], onNavigate: function () { ctx.nav("/mappings"); }, onBack: function () { ctx.nav("/mappings"); },
        tags: [mono(d.name, "cn-tag"), d.app === "site" ? h(R.Lozenge, { key: "o", tone: "new" }, "Perusahaan") : h(R.Lozenge, { key: "o" }, "Modul " + d.app), editing ? h(R.Lozenge, { key: "e", tone: "warn" }, "Sedang diubah") : null],
        subtitle: "Data " + srcName + " (" + (d.source.trigger || d.source.action) + ") masuk ke " + tgtName,
        extra: !canEdit ? null : editing ? h("div", { className: "cn-chips" }, h(R.Button, { variant: "quiet", onClick: function () { setDraft(null); setPrev(null); } }, "Batal"),
            h(R.Button, { variant: "primary", disabled: !changed, onClick: function () { setProposing(true); } }, "Usulkan perubahan"))
          : h(R.Button, { icon: "edit", onClick: startEdit }, "Ubah pemetaan") }),
      h("div", { className: "rk-shell-content cn-stackv" },
        h(R.Card, { title: "Ringkasan" }, h("div", { className: "cn-card-pad-in" }, h(R.Descriptions, { column: 2, items: [
          ["Dari", h("span", null, h("a", { className: "cn-link", href: "#/connectors" }, srcName), " · ", mono(mapSourceText(d)))],
          ["Ke tabel", h("a", { className: "cn-link", href: "#/apps/model/" + d.target }, tgtName)],
          ["Dicocokkan lewat", d.key ? h("span", null, h("b", null, mapFieldLabel(d, d.key)), ": data dengan nilai yang sama diperbarui, selain itu dibuat baru") : "Tidak ada: setiap data jadi baris baru"],
          ["Dipakai flow", (d.used_by || []).length ? h("span", { className: "cn-chips" }, d.used_by.map(function (f) { return h("a", { key: f, className: "cn-chip cn-link", href: "#/apps/flow/" + f }, f); })) : "Belum dipakai flow"],
          ["Berkas", mono(d.file)], ["Perubahan ditulis ke", h("span", null, mono(d.site_path), d.site_file ? "" : " (baru, menggantikan berkas modul)")]] }))),
        missing.length ? h(R.Alert, { tone: "bad", title: "Kolom wajib belum dipetakan" }, missing.map(function (f) { return L(f.label) || f.name; }).join(", ") + ": data baru akan ditolak.") : null,
        h(R.Card, { title: "Pasangan kolom (" + names.length + ")" }, h("div", { className: "cn-card-pad-in" },
          h("ul", { className: "cn-map-list", "aria-label": "Pasangan kolom " + tgtName }, names.map(pairRow)), addPair,
          h("p", { className: "cn-note" }, "Kolom konektor yang kosong dibiarkan: data yang ada tidak ditimpa, data baru memakai nilai bawaannya."))),
        vmNames.map(valueMap),
        h(R.Card, { title: "Coba dengan contoh" }, h("div", { className: "cn-card-pad-in cn-stackv" },
          h(R.Textarea, { label: "Contoh data dari " + srcName, className: "cn-editor cn-map-sample", spellCheck: false, value: sample || "", onChange: function (e) { setSample(e.target.value); },
            hint: d.sample && d.sample.event ? "Diisi dari peristiwa terakhir " + rel(d.sample.at) + ". Ubah sesukanya; tidak ada yang disimpan." : "Belum ada peristiwa yang masuk. Isi nilainya untuk mencoba; tidak ada yang disimpan." }),
          sampleErr ? h(R.Alert, { tone: "bad", title: "Contoh belum bisa dipakai" }, sampleErr) : null,
          h("div", null, h(R.Button, { icon: "eye", loading: busy, onClick: runPreview }, editing ? "Coba pemetaan yang diubah" : "Coba")),
          prev ? h(MappingPreview, { d: d, r: prev }) : null)),
        h(R.Card, { title: "Sumber .rk" }, h(CodeView, { text: d.text || "", label: d.file, maxHeight: "320px" }))),
      proposing ? h(MappingPropose, Object.assign({}, ctx, { d: d, fields: fields, onClose: function () { setProposing(false); }, onDone: function (c) { setProposing(false); setDraft(null); ctx.csChanged(); ctx.nav("/changesets/" + c.id); } })) : null);
  }
  function MappingPreview(p) {
    var d = p.d, r = p.r;
    if (r.failed) return h(ErrorBox, { title: "Pratinjau gagal", error: r.failed });
    var probs = (r.problems || []).filter(function (x) { return x.level === "error"; });
    if (probs.length) return h(R.Alert, { tone: "bad", title: "Pemetaan belum benar" }, h(Findings, { v: { errors: probs, warnings: [] } }));
    var errs = r.errors || [], vals = r.values || {}, rec = r.record;
    var rows = Object.keys(vals).map(function (k) { var f = mapFieldOf(d, k), v = rec && rec[k] !== undefined ? rec[k] : vals[k]; return [h("span", { className: "cn-cell-title" }, h("b", null, mapFieldLabel(d, k)), h("small", null, mono(k))), f && f.type === "select" ? mapOptionLabel(f, v) : v == null ? "—" : String(v)]; });
    return h("div", { className: "cn-stackv", role: "status", "aria-live": "polite" },
      h("p", { className: "cn-map-verdict" }, errs.length ? h(R.Lozenge, { tone: "bad" }, "Akan ditolak") : r.action === "update" ? h(R.Lozenge, { tone: "info" }, "Memperbarui " + r.match) : h(R.Lozenge, { tone: "ok" }, "Membuat data baru"),
        " ", r.sample_from === "last_event" ? "Memakai peristiwa terakhir." : r.sample_from === "none" ? "Tanpa contoh data." : "Memakai contoh di atas.", " Tidak ada yang disimpan."),
      errs.length ? h(R.Alert, { tone: "bad", title: "Data ini akan ditolak" }, h("ul", { className: "cn-map-issues" }, errs.map(function (e, i) { return h("li", { key: i }, e.field ? h("b", null, mapFieldLabel(d, e.field) + ": ") : null, e.message); }))) : null,
      (r.unmapped || []).length ? h(R.Alert, { tone: "warn", title: "Nilai belum punya terjemahan" }, h("ul", { className: "cn-map-issues" }, r.unmapped.map(function (u, i) { return h("li", { key: i }, "“" + String(u.value) + "” untuk " + mapFieldLabel(d, u.field) + ": kolom ini dibiarkan. Tambahkan di peta nilainya atau isi “Nilai lain”."); }))) : null,
      miniTable(["Kolom " + (L(d.target_label) || d.target), "Nilai"], rows, "Tidak ada kolom yang terisi dari contoh ini."));
  }
  function MappingPropose(p) {
    var d = p.d, comments = API.leadingComments(d.text), text = API.mappingText(mapDoc(d, p.fields), { comments: comments });
    var ts = useState("Ubah pemetaan " + (L(d.label) || d.name)), title = ts[0], setTitle = ts[1], rs = useState(""), reason = rs[0], setReason = rs[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1], es = useState(null), err = es[0], setErr = es[1];
    function submit() {
      if (title.trim().length < 3) return setErr({ title: "Judul minimal 3 huruf" });
      var op = { op: d.site_file ? "replace" : "create", path: d.site_path, content: text };
      if (d.site_file && /^[0-9a-f]{64}$/.test(d.sha || "")) op.base = d.sha;
      setBusy(true); setErr(null);
      api.proposeChangeset({ title: title.trim(), reason: reason.trim() || undefined, org: (p.me || {}).org, ops: [op] })
        .then(function (c) { setBusy(false); p.toast("ok", "Change set diusulkan", c.id + " · " + (RISK[c.risk] || [0, ""])[1]); p.onDone(c); },
          function (e) { setBusy(false); setErr({ title: e.status === 422 ? "Usulan belum valid" : e.message, items: e.errors }); });
    }
    return h(R.Dialog, { title: "Usulkan perubahan pemetaan", onClose: p.onClose, footer: [h("span", { key: "r", className: "cn-muted cn-grow" }, layerLoz(4)),
      h(R.Button, { key: "c", variant: "quiet", onClick: p.onClose }, "Batal"), h(R.Button, { key: "o", variant: "primary", loading: busy, onClick: submit }, "Usulkan")] },
      h("div", { className: "cn-stackv" },
        err ? h(R.Alert, { tone: "bad", title: err.title }, (err.items || []).map(function (x) { return (x.field ? x.field + ": " : "") + x.message; }).join(" · ")) : null,
        h(R.Field, { label: "Judul", required: true, value: title, onChange: function (e) { setTitle(e.target.value); } }),
        h(R.Textarea, { label: "Alasan", hint: "Kenapa pemetaan ini diubah. Dibaca penyetuju.", value: reason, onChange: function (e) { setReason(e.target.value); } }),
        h("p", { className: "cn-note" }, d.site_file ? "Berkas perusahaan " : "Berkas baru ", mono(d.site_path), d.site_file ? " diganti." : " menggantikan pemetaan modul; berkas modul tidak diubah.", " Perubahan berlaku setelah disetujui dan diterapkan.",
          " Catatan di awal berkas ikut disimpan; catatan di antara pasangan kolom tidak."),
        h(DiffView, { path: d.site_path, before: d.site_file ? d.text : "", after: text, showPath: true })));
  }
  /* ================================================================ Webhook keluar (contract 0092) */
  /* Signed POSTs of record events to the systems a business runs. Owner only. The secret is shown once, right after
     it is made; the Console never gets it back. */
  var HOOK_OPS = { created: "dibuat", updated: "diubah", submitted: "diajukan", cancelled: "dibatalkan", deleted: "dihapus", "*": "semua kejadian" };
  var DELIVERY = { pending: ["info", "Menunggu"], retrying: ["warn", "Dicoba ulang"], delivered: ["ok", "Terkirim"], failed: ["bad", "Gagal"], skipped: ["default", "Dilewati"], simulated: ["new", "Simulasi"] };
  function deliveryLoz(s) { var x = DELIVERY[s] || ["default", s]; return h(R.Lozenge, { tone: x[0] }, x[1]); }
  function hookState(w) {
    if (w.source === "site" && w.declared === false) return ["default", "Deklarasi dihapus"];
    if (w.declaration_changed) return ["bad", "Deklarasi berubah"];
    if (!w.secret || !w.secret.set) return ["warn", w.source === "site" ? "Belum diaktifkan" : "Belum ada rahasia"];
    if (!w.enabled) return w.disabled_reason === "failures" ? ["bad", "Dimatikan otomatis"] : ["default", "Mati"];
    return ["ok", "Aktif"];
  }
  /* the secret of a webhook just made, held in memory only until its detail shows it once (the route change remounts
     the screen, so component state would lose it) */
  var freshHookSecret = null;
  function hookLoz(w) { var x = hookState(w); return h(R.Lozenge, { tone: x[0], bold: x[0] === "bad" }, x[1]); }
  function hookHost(u) { return String(u || "").replace(/^https:\/\//, "").replace(/[/?].*$/, ""); }
  function eventLabel(e, cat) {
    if (/^custom:/.test(e)) return "Kejadian flow " + e.slice(7);
    var i = e.lastIndexOf("."), m = e.slice(0, i), op = e.slice(i + 1);
    var mm = ((cat || {}).models || []).filter(function (x) { return x.name === m; })[0];
    return (mm ? mm.label : m) + " " + (HOOK_OPS[op] || op);
  }
  function eventOptions(cat) {
    var out = [];
    ((cat || {}).models || []).forEach(function (m) {
      out.push({ value: m.name + ".*", label: m.label + ": " + HOOK_OPS["*"], hint: m.name + ".*" });
      (m.ops || []).forEach(function (op) { out.push({ value: m.name + "." + op, label: m.label + " " + HOOK_OPS[op], hint: m.name + "." + op }); });
    });
    ((cat || {}).custom || []).forEach(function (c) { out.push({ value: c.event, label: "Kejadian flow " + c.name, hint: c.event + " · " + (c.flows || []).join(", ") }); });
    return out;
  }
  function apiErrors(e) { var b = e && e.body; return (b && b.errors) || []; }
  function fieldError(e, f) { var x = apiErrors(e).filter(function (it) { return it.field === f || String(it.field).indexOf(f + "/") === 0; })[0]; return x ? x.message : null; }

  /* The secret, once: a code block, a copy button and the warning. */
  function SecretOnce(p) {
    var cs = useState(null), copied = cs[0], setCopied = cs[1], ref = useRef(null); // null, "ok" or "manual"
    function manual() { // the clipboard refused: select the text so the person copies it themselves
      setCopied("manual");
      var el = ref.current, sel = window.getSelection && window.getSelection();
      if (el && sel && document.createRange) { var rg = document.createRange(); rg.selectNodeContents(el); sel.removeAllRanges(); sel.addRange(rg); }
    }
    function copy() {
      if (navigator.clipboard && navigator.clipboard.writeText) navigator.clipboard.writeText(p.secret).then(function () { setCopied("ok"); }, manual); else manual();
    }
    return h(R.Alert, { tone: "warn", title: "Simpan rahasia ini sekarang" },
      "Rahasia penanda tangan hanya ditampilkan sekali. Simpan di sistem penerima untuk memeriksa header webhook-signature. Kalau hilang, buat rahasia baru.",
      h("div", { className: "cn-secret" }, h("code", { ref: ref, "aria-label": "Rahasia webhook" }, p.secret),
        h(R.Button, { size: "sm", icon: copied === "ok" ? "check" : "copy", onClick: copy }, copied === "ok" ? "Tersalin" : "Salin")),
      copied === "manual" ? h("p", { className: "cn-err", role: "alert" }, "Salin gagal. Teksnya sudah dipilih: salin manual (Ctrl+C atau tahan lalu Salin).") : null,
      p.previous ? h("p", { className: "cn-note" }, "Rahasia lama masih ikut menandatangani sampai " + dt(p.previous) + ", jadi penerima sempat berganti.") : null);
  }

  function WebhookForm(p) {
    var cat = p.catalogue, roles = (p.roles || []).filter(function (r) { return r !== "owner"; });
    var ls = useState(""), label = ls[0], setLabel = ls[1], us = useState(""), url = us[0], setUrl = us[1];
    var es = useState([]), events = es[0], setEvents = es[1], fs = useState(""), filter = fs[0], setFilter = fs[1];
    var rs = useState(roles[0] || "owner"), role = rs[0], setRole = rs[1], ns = useState("60"), rate = ns[0], setRate = ns[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1], ers = useState(null), err = ers[0], setErr = ers[1];
    var roleOpts = roles.map(function (r) { return { value: r, label: (ROLE_LABEL[r] || r) + " (" + r + ")" }; }).concat([{ value: "owner", label: "Pemilik: semua field ikut terkirim" }]);
    function submit(e) {
      e.preventDefault(); setBusy(true); setErr(null);
      var body = { label: label.trim() || undefined, url: url.trim(), events: events, role: role, filter: filter.trim() || undefined, rate_per_minute: Number(rate) || 60 };
      api.createWebhook(body).then(function (w) { setBusy(false); p.onCreated(w); }, function (x) { setBusy(false); setErr(x); });
    }
    var general = err && !apiErrors(err).length ? (err.code === "secrets_key_missing" ? "Kernel ini belum punya kunci induk (RANGKA_MASTER_KEY), jadi rahasia webhook tidak bisa disimpan." : err.message) : null;
    return h("form", { className: "cn-hook-form", onSubmit: submit, autoComplete: "off", noValidate: true },
      general ? h(R.Alert, { tone: "bad", title: "Webhook belum dibuat" }, general) : null,
      h(R.Field, { label: "Nama", value: label, maxLength: 80, placeholder: "Gudang pusat", hint: "Untuk dikenali di daftar. Kosong: nama host penerima.", onChange: function (e) { setLabel(e.target.value); } }),
      h(R.Field, { label: "Alamat penerima", required: true, type: "url", inputMode: "url", value: url, placeholder: "https://sistem-anda.contoh.id/rangka", error: fieldError(err, "url"),
        hint: "Wajib https dan nama domain (bukan alamat IP). Taruh token di query (?token=…), jangan di path: isi query disembunyikan di log.", onChange: function (e) { setUrl(e.target.value); } }),
      h(R.MultiSelect, { label: "Kejadian", value: events, options: eventOptions(cat), placeholder: "Pilih kejadian yang dikirim…", onChange: setEvents }),
      fieldError(err, "events") ? h("p", { className: "cn-err", role: "alert" }, fieldError(err, "events")) : null,
      h(R.NativeSelect, { label: "Izin data", value: role, options: roleOpts, onChange: function (e) { setRole(e.target.value); } }),
      h("p", { className: "cn-note" }, "Webhook hanya mengirim record yang boleh dibaca peran ini, tanpa field yang disembunyikan darinya. Record semua outlet ikut terkirim; batasi dengan filter, mis. outlet == 'OUT-01'. Isi kejadian flow (custom:…) ditentukan flow-nya dan tidak disaring izin data."),
      fieldError(err, "role") ? h("p", { className: "cn-err", role: "alert" }, fieldError(err, "role")) : null,
      h(R.Field, { label: "Filter (opsional)", value: filter, placeholder: "outlet == 'OUT-01' && grand_total >= 1000000", error: fieldError(err, "filter"),
        hint: "Ekspresi atas field record. Tanpa pemanggilan fungsi, paling panjang 1.000 karakter.", onChange: function (e) { setFilter(e.target.value); } }),
      h(R.Field, { label: "Batas per menit", numeric: true, value: rate, error: fieldError(err, "rate_per_minute"), hint: "1 sampai 600 pengiriman per menit.", onChange: function (e) { setRate(e.target.value.replace(/[^0-9]/g, "")); } }),
      h("div", { className: "cn-hook-acts" },
        h(R.Button, { variant: "primary", type: "submit", icon: "send", disabled: busy || !url.trim() || !events.length }, busy ? "Membuat…" : "Buat webhook"),
        h(R.Button, { variant: "quiet", onClick: p.onCancel }, "Batal")));
  }

  var VERIFY_SNIPPET = [
    "import base64, hashlib, hmac, time",
    "",
    "def verify(secret, headers, body, tolerance=300):",
    "    msg_id, ts = headers['webhook-id'], headers['webhook-timestamp']",
    "    if abs(time.time() - int(ts)) > tolerance:",
    "        return False",
    "    key = base64.b64decode(secret.removeprefix('whsec_'))",
    "    signed = f'{msg_id}.{ts}.'.encode() + body",
    "    want = base64.b64encode(hmac.new(key, signed, hashlib.sha256).digest()).decode()",
    "    return any(s.startswith('v1,') and hmac.compare_digest(s[3:], want)",
    "               for s in headers['webhook-signature'].split(' '))"].join("\n");

  function DeliveryDetail(p) {
    var d = useLoad(function () { return api.webhookDelivery(p.hook.id, p.id); }, [p.id, p.rev]);
    var x = d.data || {};
    if (d.error) return h(ErrorBox, { error: d.error, onRetry: d.reload });
    if (!d.data) return h(Loading, { lines: 3 });
    var finished = ["delivered", "failed", "skipped", "simulated"].indexOf(x.status) >= 0;
    return h("div", { className: "cn-stackv" },
      h(R.Descriptions, { column: 2, items: [["Id (kunci idempoten)", mono(x.id)], ["Kejadian", mono(x.type)], ["Status", deliveryLoz(x.status)], ["Percobaan", num(x.attempts)],
        ["Waktu kejadian", dt(x.event_at)], ["Selesai", x.finished_at ? dt(x.finished_at) : x.next_at ? "Dicoba lagi " + rel(x.next_at) : "—"]] }),
      miniTable(["Waktu", "Hasil", "Kode", "Lama", "Keterangan"], (x.attempt_log || []).map(function (a) {
        return [h("span", { className: "cn-nowrap", title: dt(a.at) }, hm(a.at)), deliveryLoz(a.status), a.code || "—", a.ms != null ? num(a.ms) + " ms" : "—", a.error || "—"];
      }), "Belum ada percobaan"),
      x.last_response ? h("div", null, h("b", { className: "cn-sub" }, "Jawaban terakhir penerima (1 KB pertama, rahasia disamarkan)"), h("pre", { className: "cn-pre", tabIndex: 0 }, x.last_response)) : null,
      h("div", null, h("b", { className: "cn-sub" }, "Isi yang dikirim"), h("pre", { className: "cn-pre", tabIndex: 0 }, JSON.stringify(x.body, null, 2))),
      finished && !x.test ? h("div", { className: "cn-hook-acts" }, h(R.Button, { size: "sm", icon: "repeat", disabled: p.busy || !p.hook.active, onClick: function () { p.onRedeliver(x.id); } }, "Kirim ulang"),
        p.hook.active ? null : h("span", { className: "cn-muted" }, "Nyalakan webhook dulu untuk mengirim ulang.")) : null);
  }

  function WebhookDetail(p) {
    var ctx = p.ctx, w = p.hook;
    var rv = useState(0), rev = rv[0], setRev = rv[1];
    var dl = useLoad(function () { return api.webhookDeliveries(w.id); }, [w.id, rev]);
    var os = useState(null), openD = os[0], setOpenD = os[1], bs = useState(false), busy = bs[0], setBusy = bs[1];
    var ss = useState(null), secret = ss[0], setSecret = ss[1], dg = useState(null), dlg = dg[0], setDlg = dg[1];
    useEffect(function () {
      if (freshHookSecret && freshHookSecret.id === w.id) { setSecret({ value: freshHookSecret.value }); freshHookSecret = null; }
    }, [w.id]);
    // a delivery that is still running is polled until it ends
    useEffect(function () {
      var running = (dl.data || []).some(function (d) { return d.status === "pending" || d.status === "retrying"; });
      if (!running) return;
      var t = setTimeout(function () { setRev(function (x) { return x + 1; }); }, 2500);
      return function () { clearTimeout(t); };
    }, [dl.data]);
    function act(promise, ok, after) {
      setBusy(true);
      return promise.then(function (r) { setBusy(false); if (ok) ctx.toast("ok", ok); if (after) after(r); p.onChanged(); setRev(function (x) { return x + 1; }); },
        function (e) {
          setBusy(false);
          // the declaration changed while this page was open: reload it so the owner reviews what is declared now
          if (e.code === "declaration_changed") { ctx.toast("warn", "Deklarasi berubah", "Pengaturan dimuat ulang. Periksa lagi, lalu ulangi."); p.onChanged(); return; }
          ctx.toast("bad", e.status === 403 ? "Tidak ada akses" : "Tidak berhasil", e.message);
        });
    }
    var declared = w.source === "site";
    var st = hookState(w);
    var dialog = null;
    if (dlg === "rotate") dialog = h(R.Dialog, { variant: "confirm", icon: "key", title: w.secret && w.secret.set ? "Ganti rahasia?" : "Buat rahasia?", confirmLabel: w.secret && w.secret.set ? "Ganti rahasia" : "Buat rahasia",
      onClose: function () { setDlg(null); }, onConfirm: function () { setDlg(null); act(api.rotateWebhookSecret(w.id, declared && !(w.secret && w.secret.set) ? w.declaration_hash : undefined), null, function (r) { setSecret({ value: r.secret_value, previous: r.previous_valid_until }); }); } },
      w.secret && w.secret.set ? "Rahasia baru langsung dipakai. Rahasia lama masih ikut menandatangani selama 24 jam supaya penerima sempat berganti." : "Webhook mulai mengirim setelah rahasianya dibuat. Rahasia hanya ditampilkan sekali.");
    if (dlg === "delete") dialog = h(R.Dialog, { variant: "danger", icon: "delete", title: "Hapus webhook ini?", confirmLabel: "Hapus",
      onClose: function () { setDlg(null); }, onConfirm: function () { setDlg(null); act(api.deleteWebhook(w.id), "Webhook dihapus", function () { p.onClose(); }); } },
      "Log pengirimannya ikut terhapus. Sistem penerima tidak akan menerima kejadian lagi.");
    var deliveries = dl.data || [];
    return h(R.Drawer, { title: w.label || w.name || w.id, subtitle: hookHost(w.url) + (declared ? " · system.rk" : ""), icon: "send", wide: true, onClose: p.onClose, headerActions: hookLoz(w) },
      secret ? h(R.DrawerSection, null, h(SecretOnce, { secret: secret.value, previous: secret.previous })) : null,
      w.declaration_changed ? h(R.DrawerSection, null, h(R.Alert, { tone: "bad", title: "Deklarasi di system.rk berubah sejak diaktifkan",
        actions: h(R.Button, { size: "sm", variant: "primary", disabled: busy, onClick: function () { act(api.confirmWebhook(w.id, w.declaration_hash), "Deklarasi dikonfirmasi ulang"); } }, "Konfirmasi ulang") },
        "Webhook ini berhenti mengirim untuk usaha ini sampai pemilik memeriksa pengaturan di bawah (alamat, kejadian, filter, izin data) dan mengonfirmasi ulang.")) : null,
      st[1] === "Dimatikan otomatis" ? h(R.DrawerSection, null, h(R.Alert, { tone: "bad", title: "Dimatikan setelah " + num(w.consecutive_failures) + " pengiriman gagal berturut-turut" },
        "Periksa alamat penerima dan jawabannya di log di bawah, lalu nyalakan lagi. Pengiriman yang gagal bisa dikirim ulang.")) : null,
      h(R.DrawerSection, { title: "Pengaturan" },
        h(R.Descriptions, { column: 2, items: [["Alamat penerima", mono(w.url)], ["Sumber", declared ? "system.rk (lewat change set)" : "Dibuat pemilik"],
          ["Izin data", w.role === "owner" ? "Pemilik: semua field" : (ROLE_LABEL[w.role] || w.role) + " (" + w.role + ")"], ["Batas", num(w.rate_per_minute) + " per menit"],
          ["Filter", w.filter ? mono(w.filter) : "Tanpa filter"], ["Rahasia", w.secret && w.secret.set ? "Dibuat " + dt(w.secret.created_at) : "Belum ada"]] }),
        h("div", { className: "cn-chips", style: { margin: "12px 0" }, "aria-label": "Kejadian" }, (w.events || []).map(function (e) { return h("span", { key: e, className: "cn-chip", title: e }, eventLabel(e, p.catalogue)); })),
        h("div", { className: "cn-hook-acts" },
          w.secret && w.secret.set ? h(R.Button, { size: "sm", icon: "send", disabled: busy, onClick: function () { act(api.testWebhook(w.id), "Pengiriman uji dijadwalkan"); } }, "Kirim uji") : null,
          w.enabled ? h(R.Button, { size: "sm", disabled: busy, onClick: function () { act(api.patchWebhook(w.id, { enabled: false }), "Webhook dimatikan"); } }, "Matikan")
            : h(R.Button, { size: "sm", variant: "primary", disabled: busy, onClick: function () { act(api.patchWebhook(w.id, { enabled: true }), "Webhook dinyalakan"); } }, "Nyalakan"),
          h(R.Button, { size: "sm", icon: "key", disabled: busy || (declared && w.declared === false), onClick: function () { setDlg("rotate"); } }, w.secret && w.secret.set ? "Ganti rahasia" : declared ? "Aktifkan (buat rahasia)" : "Buat rahasia"),
          declared ? null : h(R.Button, { size: "sm", variant: "quiet", icon: "delete", disabled: busy, onClick: function () { setDlg("delete"); } }, "Hapus")),
        declared ? h("p", { className: "cn-note" }, "Alamat, kejadian, filter dan izin webhook ini ada di system.rk; ubah lewat change set. Di sini hanya menyalakan, mematikan dan membuat rahasia.") : null),
      h(R.DrawerSection, { title: "Log pengiriman" },
        dl.error ? h(ErrorBox, { error: dl.error, onRetry: dl.reload }) : !dl.data ? h(Loading, { lines: 3 }) :
          deliveries.length ? h(R.Table, { card: false, searchPlaceholder: "Cari pengiriman…", rows: deliveries.map(function (d) { return Object.assign({}, d, { id: d.id }); }), onOpen: function (r) { setOpenD(openD === r.id ? null : r.id); },
            columns: [{ key: "created_at", label: "Waktu", render: function (v) { return h("span", { className: "cn-nowrap", title: dt(v) }, rel(v)); } },
              { key: "type", label: "Kejadian", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", null, r.test ? "Uji" : eventLabel(v, p.catalogue)), h("small", null, mono(r.record || r.id))); } },
              { key: "status", label: "Status", render: function (v) { return deliveryLoz(v); } },
              { key: "attempts", label: "Percobaan", numeric: true, render: function (v) { return num(v); } },
              { key: "last_code", label: "Kode", render: function (v, r) { return v ? mono(String(v)) : r.last_error ? h("span", { className: "cn-muted", title: r.last_error }, "—") : "—"; } }] })
            : h("p", { className: "cn-empty-line" }, w.active ? "Belum ada pengiriman. Kirim uji untuk memeriksa penerima." : "Belum ada pengiriman."),
        openD ? h("div", { className: "cn-stackv", style: { marginTop: "12px" } }, h("b", { className: "cn-sub" }, "Pengiriman " + openD),
          h(DeliveryDetail, { hook: w, id: openD, rev: rev, busy: busy, onRedeliver: function (id) { act(api.redeliverWebhook(w.id, id), "Dikirim ulang dengan id yang sama"); } })) : null),
      h(R.DrawerSection, { title: "Memeriksa tanda tangan di penerima" },
        h("p", { className: "cn-note" }, "Setiap POST membawa header webhook-id, webhook-timestamp dan webhook-signature (Standard Webhooks v1). Hitung HMAC-SHA256 atas id.timestamp.isi mentah dengan rahasia, tolak timestamp yang selisihnya lebih dari 5 menit, dan buang id yang sudah pernah diproses. Urutan pengiriman tidak dijamin."),
        h("pre", { className: "cn-pre", tabIndex: 0, "aria-label": "Contoh verifikasi Python" }, VERIFY_SNIPPET)),
      dialog);
  }

  function WebhooksScreen(ctx) {
    var list = useLoad(function () { return api.webhooks(); }, [ctx.csRev, ((ctx.me || {}).roles || []).join(",")]);
    var open = ctx.route.parts[0] || null;
    var cs = useState(false), creating = cs[0], setCreating = cs[1];
    var data = list.data || {}, hooks = data.data || [];
    var cur = open ? hooks.filter(function (w) { return w.id === open; })[0] : null;
    var head = h(R.PageHeader, { title: "Webhook keluar", breadcrumb: ["Rangka Console", "Lapis 3", "Webhook keluar"], onNavigate: function () {},
      subtitle: "Kirim kejadian record (dibuat, diubah, diajukan, dibatalkan, dihapus) ke sistem lain sebagai POST bertanda tangan, tanpa menulis konektor",
      actions: list.error ? null : h(R.Button, { variant: "primary", icon: "add", onClick: function () { setCreating(true); } }, "Buat webhook") });
    var body;
    if (list.error && list.error.status === 403) body = h(R.Alert, { tone: "warn", title: "Hanya pemilik usaha" }, "Webhook keluar mengirim data ke luar, jadi hanya pemilik usaha yang bisa melihat dan mengaturnya.");
    else if (list.error) body = h(ErrorBox, { error: list.error, onRetry: list.reload });
    else if (!list.data) body = h(Loading);
    else body = h(React.Fragment, null,
      data.secrets_ready === false ? h(R.Alert, { tone: "warn", title: "Kernel belum punya kunci induk" }, "Rahasia webhook disimpan terenkripsi dengan kunci induk (RANGKA_MASTER_KEY). Tanpa kunci itu webhook baru tidak bisa dibuat.") : null,
      hooks.length ? h(R.Table, { card: false, searchPlaceholder: "Cari webhook…", rows: hooks, onOpen: function (r) { ctx.nav("/webhooks/" + r.id); },
        columns: [{ key: "label", label: "Webhook", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", null, v || r.name || r.id), h("small", null, mono(hookHost(r.url)), r.source === "site" ? " · system.rk" : "")); } },
          { key: "events", label: "Kejadian", render: function (v) { return (v || []).length === 1 ? eventLabel(v[0], data.catalogue) : num((v || []).length) + " kejadian"; } },
          { key: "role", label: "Izin data", render: function (v) { return v === "owner" ? "Pemilik" : ROLE_LABEL[v] || v; } },
          { key: "enabled", label: "Status", render: function (v, r) { return hookLoz(r); } },
          { key: "last_delivery", label: "Pengiriman terakhir", render: function (v) { return v ? h("span", { className: "cn-chips" }, deliveryLoz(v.status), h("span", { className: "cn-nowrap", title: dt(v.at) }, rel(v.at))) : "Belum ada"; } }] })
        : h(R.EmptyState, { title: "Belum ada webhook keluar", actions: h(R.Button, { variant: "primary", icon: "add", onClick: function () { setCreating(true); } }, "Buat webhook") },
            "Webhook mengirim record yang dipilih ke alamat https sistem lain setiap kali dibuat, diubah, diajukan, dibatalkan atau dihapus. Setiap kiriman ditandatangani dan dicoba ulang kalau gagal."));
    return h(React.Fragment, null, head, h("div", { className: "rk-shell-content" }, body),
      creating ? h(R.Drawer, { title: "Buat webhook keluar", subtitle: "Rahasia penanda tangan ditampilkan sekali setelah dibuat", icon: "send", wide: true, onClose: function () { setCreating(false); } },
        h(R.DrawerSection, null, h(WebhookForm, { catalogue: data.catalogue, roles: data.roles, onCancel: function () { setCreating(false); },
          onCreated: function (w) { setCreating(false); freshHookSecret = { id: w.id, value: w.secret_value }; list.reload(); ctx.nav("/webhooks/" + w.id); ctx.toast("ok", "Webhook dibuat", w.label); } }))) : null,
      cur ? h(WebhookDetail, { key: cur.id, ctx: ctx, hook: cur, catalogue: data.catalogue,
        onClose: function () { freshHookSecret = null; ctx.nav("/webhooks"); }, onChanged: list.reload }) : null);
  }
  /* ================================================================ Organisations */
  function effectivePlan(features, name) {
    var plans = (features || {}).plans || [], by = {}; plans.forEach(function (p) { by[p.name] = p; });
    function res(n, seen) {
      var p = by[n]; if (!p) return null; seen = seen || {}; if (seen[n]) return p; seen[n] = 1;
      var base = p.extends ? res(p.extends, seen) : null, out = Object.assign({}, p);
      if (base) { out.apps = uniq((base.apps || []).concat(p.apps || [])); out.capabilities = uniq((base.capabilities || []).concat(p.capabilities || [])); out.limits = Object.assign({}, base.limits, p.limits); }
      return out;
    }
    return res(name);
  }
  function uniq(a) { return a.filter(function (x, i) { return a.indexOf(x) === i; }); }
  var LIMIT_LABEL = { users: ["Pengguna", ""], outlets: ["Outlet", ""], storage_mb: ["Penyimpanan", "MB"], ai_credits_month: ["Kredit AI bulan ini", ""], records: ["Data", ""], api_calls_day: ["Panggilan API hari ini", ""] };
  function OrgsScreen(ctx) {
    var orgs = useLoad(function () { return api.orgs(); }, [ctx.csRev]);
    var sel = ctx.route.parts[0] || ((orgs.data || [])[0] || {}).id;
    var members = useLoad(function () { return sel ? api.members(sel) : Promise.resolve([]); }, [sel]);
    var features = siteFeatures(ctx.meta), cfg = siteCfg(ctx.meta);
    if (orgs.error) return h("div", { className: "rk-shell-content" }, h(ErrorBox, { error: orgs.error, onRetry: orgs.reload }));
    var list = orgs.data || [], org = list.filter(function (o) { return o.id === sel; })[0];
    var plan = org && effectivePlan(features, org.plan), installed = ctx.meta.installed || cfg.apps || (ctx.meta.apps || []).map(function (a) { return a.name; });
    var allCaps = ["realtime", "queue", "scheduler", "files", "search", "search_vectors", "notify_email", "notify_push", "notify_sms", "notify_whatsapp", "sso", "api", "mcp", "ai"];
    var isSite = org && org.id === (ctx.meta.org || (ctx.me || {}).org);
    return h(React.Fragment, null,
      h(R.PageHeader, { title: "Organisasi & member", breadcrumb: ["Rangka Console", "Lapis 4", "Organisasi & member"], onNavigate: function () {}, subtitle: "Organisasi dan member ada di database; paket dari features.rk, bawaan dari config.rk",
        tabs: list.length ? h(R.Tabs, { key: sel, value: sel, onChange: function (v) { ctx.nav("/orgs/" + v); }, tabs: list.map(function (o) { return { value: o.id, label: o.name || o.id }; }) }) : null }),
      h("div", { className: "rk-shell-content" },
        !org ? (orgs.loading ? h(Loading) : h(R.EmptyState, { title: "Belum ada organisasi" })) : h(React.Fragment, null,
          h("div", { className: "cn-grid2" },
            h(R.Card, { title: "Paket " + (plan ? L(plan.label) : org.plan || "—"), extra: plan && plan.extends ? h("span", { className: "rk-card-sub" }, "turunan dari " + plan.extends) : null },
              plan ? h("div", { className: "cn-stackv" },
                h("div", { className: "cn-meters" }, Object.keys(plan.limits || {}).map(function (k) { var lb = LIMIT_LABEL[k] || [k, ""], used = (org.usage || {})[k]; return h(Meter, { key: k, label: lb[0], value: used || 0, max: plan.limits[k], unit: lb[1], caption: used == null ? "Kernel belum melaporkan pemakaian ini" : null }); })),
                h("div", null, h("h3", { className: "cn-h3" }, "App di paket"), h("div", { className: "cn-chips" }, (plan.apps || []).map(function (a) { var on = installed.indexOf(a) >= 0; return h(R.Lozenge, { key: a, tone: on ? "info" : "default" }, a + (on ? "" : " · belum dipasang")); }),
                  installed.filter(function (a) { return (plan.apps || []).indexOf(a) < 0; }).map(function (a) { return h(R.Lozenge, { key: "x" + a, tone: "bad" }, a + " · di luar paket"); }))),
                h("div", null, h("h3", { className: "cn-h3" }, "Kapabilitas"), h("div", { className: "cn-chips" }, allCaps.map(function (c) { var on = (plan.capabilities || []).indexOf(c) >= 0; return h(R.Lozenge, { key: c, tone: on ? "ok" : "default" }, (on ? "" : "tanpa ") + c.replace(/_/g, " ")); }))))
                : h(R.Alert, { tone: "warn", title: "Paket " + (org.plan || "—") + " tidak ada di features.rk" })),
            h(R.Card, { title: "Organisasi" }, h(R.Descriptions, { column: 1, items: [["ID", mono(org.id)], ["Nama", org.name || "—"], ["Paket", org.plan || "—"], ["Member", num((org.usage || {}).users != null ? org.usage.users : org.members)],
              ["Outlet", num((org.usage || {}).outlets)], ["Data", num((org.usage || {}).records)]] }),
              isSite && Object.keys(cfg).length ? h("div", { className: "cn-sub" }, h("h3", { className: "cn-h3" }, "Bawaan dari config.rk"),
                h(R.Descriptions, { column: 1, items: [["App terpasang", (cfg.apps || installed).join(", ")], ["Lokal · mata uang", (cfg.locale || "—") + " · " + (cfg.currency || "—")], ["Zona waktu", cfg.timezone || "—"], ["Pajak", cfg.tax ? "PPN " + cfg.tax.ppn_rate + "% · DPP " + cfg.tax.dpp_ratio + (cfg.tax.pkp ? " · PKP" : "") : "—"],
                  ["Penomoran", Object.keys(cfg.numbering || {}).map(function (k) { return k + ": " + cfg.numbering[k]; }).join(", ") || "—"], ["Tema · layout", (cfg.theme || "—") + " · " + (cfg.layout || "—")], ["SSO", cfg.sso ? (cfg.sso.domains || []).join(", ") + (cfg.sso.required ? " · wajib" : " · opsional") : "—"],
                  ["Rangka AI", cfg.ai ? (cfg.ai.enabled === false ? "Mati" : "Aktif") + " · terapkan otomatis: " + (cfg.ai.auto_apply || "never") + " · penyetuju: " + (cfg.ai.approvers || ["owner"]).join(", ") : "Aktif · penyetuju: owner"]] })) : null)),
          h(Section, { title: "Member", tags: h(R.Badge, null, (members.data || []).length) },
            members.error ? h(ErrorBox, { error: members.error, onRetry: members.reload }) :
            h(R.Table, { key: "m" + sel + (members.data || []).length, card: false, loading: members.loading && !members.data, searchPlaceholder: "Cari member…", rows: (members.data || []).map(function (m) { return Object.assign({ rl: (m.roles || []).join(",") }, m, { id: String(m.id || m.email) }); }),
              columns: [{ key: "name", label: "Nama", render: function (v, r) { return h("span", { className: "cn-person" }, h(R.Avatar, { name: v || r.email, size: 28 }), h("span", { className: "cn-cell-title" }, h("b", null, v || r.email), h("small", null, r.email))); } },
                { key: "rl", label: "Peran", render: function (v, r) { return h("span", { className: "cn-chips" }, (r.roles || []).map(roleLoz)); } },
                { key: "two_factor", label: "Dua langkah", render: function (v, r) { return v ? h(R.Lozenge, { tone: "ok" }, "Aktif") : h(R.Lozenge, { tone: (r.roles || []).indexOf("owner") >= 0 ? "bad" : "default" }, "Belum"); } },
                // contract 0099 §3: a locked sign-in, and the owner's unlock in the session's own organisation
                { key: "locked", label: "Masuk", render: function (v, r) {
                  if (!v) return h("span", { className: "cn-muted" }, "Normal");
                  var mine = sel === (ctx.me || {}).org && ((ctx.me || {}).roles || []).indexOf("owner") >= 0;
                  return h("span", { className: "cn-chips" }, h(R.Lozenge, { tone: "bad" }, "Terkunci"), mine ? h(R.Button, { size: "sm", onClick: function () {
                    api.unlockMember(r.id).then(function () { ctx.toast("ok", "Akses masuk dibuka", r.email); members.reload(); },
                      function (e) { ctx.toast("bad", "Tidak bisa membuka kunci", (e && e.message) || ""); });
                  } }, "Buka kunci") : null);
                } },
                { key: "status", label: "Status", render: function (v) { return v === "invited" ? h(R.Lozenge, { tone: "info" }, "Diundang") : v === "disabled" ? h(R.Lozenge, null, "Nonaktif") : h(R.Lozenge, { tone: "ok" }, "Aktif"); } },
                { key: "last_seen_at", label: "Terakhir aktif", render: function (v) { return h("span", { className: "cn-nowrap", title: dt(v) }, v ? rel(v) : "Belum pernah"); } }] })))));
  }

  /* ================================================================ Masuk dengan SSO (contract 0096) */
  function splitCerts(text) {
    var out = [], re = /-----BEGIN CERTIFICATE-----[\s\S]*?-----END CERTIFICATE-----/g, m;
    while ((m = re.exec(text || ""))) out.push(m[0] + "\n");
    return out;
  }
  function copyText(ctx, text, what) {
    var done = function () { ctx.toast("ok", what + " disalin"); };
    if (navigator.clipboard && navigator.clipboard.writeText) navigator.clipboard.writeText(text).then(done, function () { ctx.toast("warn", "Salin manual", text); });
    else ctx.toast("warn", "Salin manual", text);
  }
  function CopyRow(p) {
    return h("div", { className: "cn-copyrow" }, h("code", { className: "cn-mono cn-copyval" }, p.value || "—"),
      p.value ? h(R.Button, { size: "sm", variant: "quiet", icon: "copy", "aria-label": "Salin " + p.label, onClick: function () { copyText(p.ctx, p.value, p.label); } }, "Salin") : null);
  }
  /** The provider's signing certificates as the kernel reads them (contract 0153 §7): which one to drop after a rotation. */
  function CertList(p) {
    if (!p.certs.length) return null;
    return h("ul", { className: "cn-stackv cn-certlist", "aria-label": "Sertifikat tersimpan" }, p.certs.map(function (c) {
      return h("li", { key: c.sha256 }, h("span", null, c.subject || "Sertifikat"), " · ",
        c.expired ? h(R.Badge, { appearance: "important" }, "Kedaluwarsa") : h("span", { className: "cn-muted" }, "berlaku sampai " + dt(c.not_after)),
        h("div", { className: "cn-mono cn-muted" }, "SHA-256 " + c.sha256.slice(0, 16) + "…"));
    }));
  }
  /* ---------------------------------------------------------------- Direktori LDAP / Active Directory (contract 0153) */
  function LDAPSection(p) {
    var ctx = p.ctx;
    var v = useLoad(function () { return api.ldap(); }, []);
    var fs = useState(null), form = fs[0], setForm = fs[1];
    var es = useState({}), errs = es[0], setErrs = es[1];
    var bs = useState(null), busy = bs[0], setBusy = bs[1];
    var ts = useState({ username: "", result: null }), test = ts[0], setTest = ts[1];
    var ds = useState(false), confirmDel = ds[0], setConfirmDel = ds[1];
    var ls = useState(null), linkForm = ls[0], setLinkForm = ls[1];
    useEffect(function () {
      if (!v.data) return;
      var st = v.data.settings || {};
      setForm(Object.assign({}, st, { bind_password: "", domainsText: (st.domains || []).join(", "), role_map: (st.role_map || []).slice() }));
    }, [v.data]);
    var title = "Direktori LDAP / Active Directory";
    var desc = "Anggota masuk dengan nama pengguna dan kata sandi direktori kantor. Rangka mencari orangnya dengan akun layanan lewat TLS, lalu memeriksa kata sandinya ke direktori.";
    if (v.error) return h(Section, { title: title, description: desc }, h(ErrorBox, { error: v.error, onRetry: v.reload }));
    if (!v.data || !form) return h(Section, { title: title, description: desc }, h(Loading));
    var d = v.data, roles = (d.roles || []).map(function (r) { return { value: r.name, label: r.label + " (" + r.name + ")" }; });
    var roleOpts = [{ value: "", label: "Tidak ada" }].concat(roles);
    var rows = form.role_map || [];
    function set(k, val) { var n = Object.assign({}, form); n[k] = val; setForm(n); var e = Object.assign({}, errs); delete e[k]; setErrs(e); }
    function field(k, label, extra) {
      return h(R.Field, Object.assign({ label: label, value: form[k] || "", error: errs[k], onChange: function (e) { set(k, e.target.value); } }, extra || {}));
    }
    function body() {
      var b = { enabled: !!form.enabled, label: form.label || "", url: form.url || "", start_tls: !!form.start_tls, ca_cert: form.ca_cert || "", bind_dn: form.bind_dn || "",
        user_base: form.user_base || "", user_attr: form.user_attr || "", user_filter: form.user_filter || "", attr_id: form.attr_id || "", attr_email: form.attr_email || "",
        attr_name: form.attr_name || "", attr_groups: form.attr_groups || "", group_base: form.group_base || "", nested: !!form.nested,
        role_map: rows.filter(function (r) { return r.group || r.role; }), require_group: !!form.require_group, jit: !!form.jit, jit_role: form.jit_role || "",
        domains: (form.domainsText || "").split(/[\s,]+/).filter(Boolean), required: !!form.required };
      if (form.bind_password) b.bind_password = form.bind_password; // write-only: left out keeps the stored one
      return b;
    }
    function save() {
      setBusy("save");
      api.saveLDAP(body()).then(function () { setBusy(null); ctx.toast("ok", "Pengaturan LDAP disimpan"); v.reload(); },
        function (e) { setBusy(null); var f = e && e.body && e.body.error && e.body.error.field; if (f) { var x = {}; x[f === "domains" ? "domainsText" : f] = e.message; setErrs(x); } ctx.toast("bad", "Belum bisa disimpan", e.message); });
    }
    function runTest() {
      setBusy("test");
      api.testLDAP({ username: test.username }).then(function (r) { setBusy(null); setTest({ username: test.username, result: r }); },
        function (e) { setBusy(null); setTest({ username: test.username, result: { error: e.message } }); });
    }
    function remove() {
      setConfirmDel(false);
      api.deleteLDAP().then(function () { ctx.toast("ok", "Pengaturan LDAP dihapus"); v.reload(); }, function (e) { ctx.toast("bad", "Belum bisa dihapus", e.message); });
    }
    function link() {
      setBusy("link");
      api.linkLDAP(ctx.me && ctx.me.org || "", { username: linkForm.username, directory_password: linkForm.directory, password: linkForm.password }).then(function () {
        setBusy(null); setLinkForm(null); ctx.toast("ok", "Akun direktori terhubung", "Mulai sekarang kamu bisa masuk dengan " + (d.settings.label || "LDAP") + ".");
      }, function (e) { setBusy(null); ctx.toast("bad", "Belum bisa menghubungkan", e.message); });
    }
    var res = test.result, user = res && res.user;
    return h(React.Fragment, null,
      h(Section, { title: title, description: desc },
        h("div", { className: "cn-grid2" },
          h(R.Card, { title: "Server" }, h("div", { className: "cn-stackv" },
            field("label", "Teks tombol", { hint: "Muncul sebagai \"Masuk dengan …\". Kosong: LDAP." }),
            field("url", "Alamat server", { placeholder: "ldaps://dc1.kantor.co.id", hint: errs.url ? undefined : d.plaintext_allowed ? "Mode pengembangan: ldap:// tanpa StartTLS diizinkan operator." : "ldaps:// (port 636), atau ldap:// dengan StartTLS." }),
            h(R.Switch, { label: "StartTLS", description: "Untuk ldap://: koneksi dienkripsi sebelum apa pun dikirim.", checked: !!form.start_tls, onChange: function (on) { set("start_tls", on); } }),
            h(R.Textarea, { label: "Sertifikat CA (PEM, opsional)", hint: errs.ca_cert || "Kosong memakai CA sistem. Tempel CA perusahaan, atau sertifikat server sendiri untuk menyematkannya.", rows: 3, value: form.ca_cert || "", onChange: function (e) { set("ca_cert", e.target.value); } }),
            field("bind_dn", "Akun layanan (DN)", { placeholder: "cn=rangka,ou=layanan,dc=kantor,dc=co,dc=id" }),
            h(R.Field, { label: "Kata sandi akun layanan", type: "password", autoComplete: "new-password", value: form.bind_password || "", error: errs.bind_password,
              placeholder: form.bind_password_set ? "Tersimpan. Ketik untuk mengganti." : "", hint: "Disimpan terenkripsi dan tidak pernah ditampilkan lagi.", onChange: function (e) { set("bind_password", e.target.value); } }))),
          h(R.Card, { title: "Pencarian pengguna" }, h("div", { className: "cn-stackv" },
            field("user_base", "Base pengguna", { placeholder: "ou=people,dc=kantor,dc=co,dc=id" }),
            field("user_attr", "Atribut nama pengguna", { hint: "uid untuk OpenLDAP; sAMAccountName atau userPrincipalName untuk Active Directory." }),
            field("user_filter", "Filter tambahan (opsional)", { placeholder: "(objectClass=person)" }),
            field("attr_id", "Atribut ID tetap (opsional)", { hint: "objectGUID (Active Directory) atau entryUUID (OpenLDAP). Kosong: DN entri." }),
            field("attr_email", "Atribut e-mail"),
            field("attr_name", "Atribut nama", { placeholder: "displayName" })))),
        h("div", { className: "cn-grid2" },
          h(R.Card, { title: "Grup" }, h("div", { className: "cn-stackv" },
            field("attr_groups", "Atribut grup di entri pengguna", { hint: "memberOf. Kosongkan kalau direktori tidak mengisinya." }),
            field("group_base", "Base grup (opsional)", { hint: "Juga cari grup yang anggotanya (member, uniqueMember, memberUid) orang ini." }),
            h(R.Switch, { label: "Grup bertingkat", description: "Ikuti grup di dalam grup di base grup, sampai 5 tingkat.", checked: !!form.nested, onChange: function (on) { set("nested", on); } }),
            errs.nested ? h(R.Alert, { tone: "bad" }, errs.nested) : null)),
          h(R.Card, { title: "Grup ke peran", extra: h("span", { className: "rk-card-sub" }, "Nama grup (cn) atau DN-nya. Baris pertama yang cocok dipakai.") }, h("div", { className: "cn-stackv" },
            rows.length ? rows.map(function (r, i) {
              return h("div", { key: i, className: "cn-maprow" },
                h(R.Field, { label: "Grup", value: r.group, onChange: function (e) { var n = rows.slice(); n[i] = { group: e.target.value, role: r.role }; set("role_map", n); } }),
                h(R.NativeSelect, { label: "Peran", value: r.role, options: roleOpts, onChange: function (e) { var n = rows.slice(); n[i] = { group: r.group, role: e.target.value }; set("role_map", n); } }),
                h(R.Button, { variant: "quiet", icon: "delete", "aria-label": "Hapus baris grup LDAP " + (i + 1), onClick: function () { set("role_map", rows.filter(function (_, j) { return j !== i; })); } }));
            }) : h("p", { className: "cn-muted" }, "Belum ada. Tanpa baris, peran anggota tidak diubah saat masuk."),
            errs.role_map ? h(R.Alert, { tone: "bad" }, errs.role_map) : null,
            h("div", null, h(R.Button, { icon: "add", onClick: function () { set("role_map", rows.concat([{ group: "", role: "" }])); } }, "Tambah baris")),
            h(R.Switch, { label: "Hanya anggota grup yang dipetakan", description: "Orang tanpa grup di daftar ini ditolak, dan anggota yang sudah terhubung kehilangan keanggotaannya saat mencoba masuk. Akun yang dinonaktifkan di Active Directory juga. Pemilik tidak pernah ditolak.", checked: !!form.require_group, onChange: function (on) { set("require_group", on); } }),
            errs.require_group ? h(R.Alert, { tone: "bad" }, errs.require_group) : null))),
        h(R.Card, { title: "Anggota dan keamanan" }, h("div", { className: "cn-stackv" },
          h(R.Field, { label: "Domain e-mail perusahaan", hint: errs.domainsText || "Dipisah koma. Akun yang ada hanya dihubungkan otomatis kalau e-mailnya di domain ini dan akun itu tidak dipakai di usaha lain.", value: form.domainsText || "", onChange: function (e) { set("domainsText", e.target.value); } }),
          h(R.Switch, { label: "Buat anggota otomatis", description: "Orang dengan e-mail di domain di atas yang belum punya akun langsung jadi anggota saat pertama masuk.", checked: !!form.jit, onChange: function (on) { set("jit", on); } }),
          form.jit ? h(R.NativeSelect, { label: "Peran anggota baru", value: form.jit_role || "", options: roleOpts, onChange: function (e) { set("jit_role", e.target.value); } }) : null,
          errs.jit_role ? h(R.Alert, { tone: "bad" }, errs.jit_role) : null,
          h(R.Switch, { label: "Aktifkan masuk dengan LDAP", description: "Tombol masuk muncul di halaman masuk usaha ini.", checked: !!form.enabled, onChange: function (on) { set("enabled", on); } }),
          h(R.Switch, { label: "Wajibkan LDAP", description: "Anggota selain pemilik tidak bisa lagi masuk dengan kata sandi Rangka, dan sesi kata sandi mereka langsung berakhir. Pemilik tetap bisa sebagai jalan darurat.", checked: !!form.required, onChange: function (on) { set("required", on); } }),
          errs.required ? h(R.Alert, { tone: "bad" }, errs.required) : null,
          h("div", { className: "cn-actions" },
            h(R.Button, { variant: "primary", onClick: save, loading: busy === "save" }, "Simpan LDAP"),
            d.saved && d.settings.enabled ? h(R.Button, { onClick: function () { setLinkForm({ username: "", directory: "", password: "" }); } }, "Hubungkan akun LDAP saya") : null,
            d.saved ? h(R.Button, { variant: "danger", onClick: function () { setConfirmDel(true); } }, "Hapus pengaturan LDAP") : null))),
        h(R.Card, { title: "Uji koneksi" }, h("div", { className: "cn-stackv" },
          h("p", { className: "cn-muted" }, "Memakai pengaturan yang tersimpan. Tidak memeriksa kata sandi siapa pun."),
          h(R.Field, { label: "Nama pengguna (opsional)", value: test.username, onChange: function (e) { setTest({ username: e.target.value, result: null }); } }),
          h("div", null, h(R.Button, { onClick: runTest, loading: busy === "test", disabled: !d.saved }, "Uji koneksi")),
          h("div", { role: "status", "aria-live": "polite" },
            res && res.error ? h(R.Alert, { tone: "bad", title: "Belum berhasil" }, res.error) : null,
            res && !res.error && !user ? h(R.Alert, { tone: res.found === false ? "warn" : "ok", title: res.found === false ? "Terhubung, tapi pengguna tidak ditemukan (atau ada lebih dari satu)" : "Terhubung dan akun layanan diterima" }) : null,
            user ? h(R.Alert, { tone: user.disabled ? "warn" : "ok", title: user.disabled ? "Ditemukan, tapi akunnya dinonaktifkan" : "Pengguna ditemukan" },
              h(R.Descriptions, { column: 1, items: [["DN", h("code", { className: "cn-mono" }, user.dn)], ["E-mail", user.email || "—"], ["Nama", user.name || "—"],
                ["Grup", (user.groups || []).map(function (g) { return g.name || g.dn; }).join(", ") || "—"], ["Peran dari grup", user.role || "Tidak ada yang cocok"]] })) : null)))),
      confirmDel ? h(R.Dialog, { variant: "danger", icon: "warning", title: "Hapus pengaturan LDAP?", confirmLabel: "Hapus", cancelLabel: "Batal", onClose: function () { setConfirmDel(false); }, onConfirm: remove },
        "Tombol masuk dengan LDAP hilang, kewajiban LDAP berakhir, dan kata sandi akun layanan dihapus. Akun dan keanggotaan tetap ada.") : null,
      linkForm ? h(R.Dialog, { title: "Hubungkan akun LDAP", confirmLabel: "Hubungkan", cancelLabel: "Batal", onClose: function () { setLinkForm(null); }, onConfirm: link },
        h("p", null, "Masuk sekali dengan akun direktorimu, lalu ketik kata sandi Rangka-mu untuk memastikan ini memang akunmu."),
        h(R.Field, { label: "Nama pengguna direktori", autoComplete: "off", value: linkForm.username, onChange: function (e) { setLinkForm(Object.assign({}, linkForm, { username: e.target.value })); } }),
        h(R.Field, { label: "Kata sandi direktori", type: "password", autoComplete: "off", value: linkForm.directory, onChange: function (e) { setLinkForm(Object.assign({}, linkForm, { directory: e.target.value })); } }),
        h(R.Field, { label: "Kata sandi Rangka", type: "password", autoComplete: "current-password", value: linkForm.password, onChange: function (e) { setLinkForm(Object.assign({}, linkForm, { password: e.target.value })); } })) : null);
  }
  function SSOScreen(ctx) {
    var v = useLoad(function () { return api.sso(); }, []);
    var fs = useState(null), form = fs[0], setForm = fs[1];
    var es = useState({}), errs = es[0], setErrs = es[1];
    var bs = useState(null), busy = bs[0], setBusy = bs[1];
    var ms = useState({ xml: "", url: "" }), md = ms[0], setMd = ms[1];
    var ts = useState({ name: "", days: "" }), tk = ts[0], setTk = ts[1];
    var ns = useState(null), fresh = ns[0], setFresh = ns[1];
    var ds = useState(false), confirmDel = ds[0], setConfirmDel = ds[1];
    var rs = useState(null), confirmRevoke = rs[0], setConfirmRevoke = rs[1];
    var ls = useState(null), linkPw = ls[0], setLinkPw = ls[1];
    useEffect(function () {
      if (!v.data) return;
      var st = v.data.settings || {};
      setForm(Object.assign({}, st, { certs: (st.idp_certs || []).join(""), domainsText: (st.domains || []).join(", "), role_map: (st.role_map || []).slice() }));
    }, [v.data]);
    var head = h(R.PageHeader, { title: "Masuk dengan SSO", breadcrumb: ["Rangka Console", "Lapis 4", "Masuk dengan SSO"], onNavigate: function () {},
      subtitle: "SAML 2.0 dan SCIM 2.0 untuk usaha ini. Penyedia identitas perusahaan menentukan siapa yang masuk; peran tetap diatur di Rangka." });
    if (v.error) return h(React.Fragment, null, head, h("div", { className: "rk-shell-content" },
      v.error.status === 403 ? h(R.Alert, { tone: "info", title: "Khusus pemilik usaha" }, v.error.message) : h(ErrorBox, { error: v.error, onRetry: v.reload })));
    if (!v.data || !form) return h(React.Fragment, null, head, h("div", { className: "rk-shell-content" }, h(Loading)));
    var d = v.data, sp = d.sp || {}, roles = (d.roles || []).map(function (r) { return { value: r.name, label: r.label + " (" + r.name + ")" }; });
    var roleOpts = [{ value: "", label: "Tidak ada" }].concat(roles);
    function set(k, val) { var n = Object.assign({}, form); n[k] = val; setForm(n); var e = Object.assign({}, errs); delete e[k]; setErrs(e); }
    function body() {
      return { enabled: !!form.enabled, label: form.label || "", idp_entity_id: form.idp_entity_id || "", idp_sso_url: form.idp_sso_url || "", idp_certs: splitCerts(form.certs),
        metadata_url: form.metadata_url || "", attr_email: form.attr_email || "", attr_name: form.attr_name || "", attr_groups: form.attr_groups || "",
        role_map: (form.role_map || []).filter(function (r) { return r.group || r.role; }), require_group: !!form.require_group, jit: !!form.jit, jit_role: form.jit_role || "",
        domains: (form.domainsText || "").split(/[\s,]+/).filter(Boolean), sso_required: !!form.sso_required, scim_role: form.scim_role || "" };
    }
    function save() {
      setBusy("save");
      api.saveSSO(body()).then(function () { setBusy(null); ctx.toast("ok", "Pengaturan SSO disimpan"); v.reload(); },
        function (e) { setBusy(null); var f = e && e.body && e.body.error && e.body.error.field; if (f) { var x = {}; x[f === "idp_certs" ? "certs" : f === "domains" ? "domainsText" : f] = e.message; setErrs(x); } ctx.toast("bad", "Belum bisa disimpan", e.message); });
    }
    function readMetadata(fromUrl) {
      setBusy(fromUrl ? "mdurl" : "mdxml");
      api.ssoMetadata(fromUrl ? { url: md.url } : { xml: md.xml }).then(function (m) {
        setBusy(null);
        setForm(Object.assign({}, form, { idp_entity_id: m.idp_entity_id, idp_sso_url: m.idp_sso_url, certs: (m.idp_certs || []).join(""), metadata_url: fromUrl ? md.url : form.metadata_url }));
        ctx.toast("ok", "Metadata terbaca", "Periksa isiannya lalu simpan.");
      }, function (e) { setBusy(null); ctx.toast("bad", "Metadata tidak bisa dibaca", e.message); });
    }
    function readFile(ev) {
      var file = ev.target.files && ev.target.files[0];
      if (!file) return;
      var rd = new FileReader();
      rd.onload = function () { setMd({ xml: String(rd.result || ""), url: md.url }); };
      rd.readAsText(file);
    }
    function link() {
      setBusy("link");
      api.linkSSO(ctx.me && ctx.me.org || "", "/console/#/sso", linkPw || "").then(function (r) { window.location.href = r.location; },
        function (e) { setBusy(null); ctx.toast("bad", "Belum bisa menghubungkan", e.message); });
    }
    function ackKey() {
      setBusy("ack");
      api.ackSPKey().then(function () { setBusy(null); ctx.toast("ok", "Catatan sertifikat ditutup"); v.reload(); },
        function (e) { setBusy(null); ctx.toast("bad", "Belum bisa disimpan", e.message); });
    }
    function mint() {
      setBusy("mint");
      api.createSCIMToken({ name: tk.name, expires_in_days: tk.days ? parseInt(tk.days, 10) || 0 : 0 }).then(function (r) { setBusy(null); setFresh(r.token); setTk({ name: "", days: "" }); v.reload(); },
        function (e) { setBusy(null); ctx.toast("bad", "Token belum dibuat", e.message); });
    }
    function revoke(id) {
      setConfirmRevoke(null);
      api.revokeSCIMToken(id).then(function () { ctx.toast("ok", "Token dicabut"); v.reload(); }, function (e) { ctx.toast("bad", "Token belum dicabut", e.message); });
    }
    function remove() {
      setConfirmDel(false);
      api.deleteSSO().then(function () { ctx.toast("ok", "Pengaturan SSO dihapus"); setFresh(null); v.reload(); }, function (e) { ctx.toast("bad", "Belum bisa dihapus", e.message); });
    }
    var rows = form.role_map || [];
    return h(React.Fragment, null, head,
      h("div", { className: "rk-shell-content" },
        sp.certificate_regenerated_at ? h(R.Alert, { tone: "warn", title: "Sertifikat SP berubah",
          actions: h(R.Button, { size: "sm", onClick: ackKey, loading: busy === "ack" }, "Sudah diperbarui di penyedia") },
          "Pasangan kunci SP usaha ini dibuat ulang " + rel(sp.certificate_regenerated_at) + " (misalnya setelah usaha dipulihkan dari arsip). Metadata dan sertifikat SP di bawah sudah baru: perbarui di penyedia identitas, terutama kalau penyedia mengenkripsi assertion, karena sampai itu masuk dengan SSO bisa gagal.") : null,
        h(R.Card, { title: "Data untuk penyedia identitas", extra: h("span", { className: "rk-card-sub" }, "Tempel di aplikasi SAML perusahaanmu") },
          h(R.Descriptions, { column: 1, items: [
            ["Entity ID (Audience)", h(CopyRow, { ctx: ctx, label: "Entity ID", value: sp.entity_id })],
            ["ACS URL (Reply URL)", h(CopyRow, { ctx: ctx, label: "ACS URL", value: sp.acs_url })],
            ["Metadata SP", h(CopyRow, { ctx: ctx, label: "Alamat metadata", value: sp.metadata_url })],
            ["Sertifikat SP", sp.certificate ? h(CopyRow, { ctx: ctx, label: "Sertifikat SP", value: sp.certificate }) : h("span", { className: "cn-muted" }, "Dibuat saat pengaturan pertama kali disimpan.")]] })),
        h(Section, { title: "Penyedia identitas", description: "Isi dari metadata IdP, atau ketik sendiri. Hanya binding HTTP-Redirect yang dipakai untuk memulai masuk." },
          h("div", { className: "cn-grid2" },
            h(R.Card, { title: "Dari metadata" }, h("div", { className: "cn-stackv" },
              h(R.Field, { label: "Alamat metadata (https)", value: md.url, placeholder: "https://login.contoh.example/federationmetadata.xml", onChange: function (e) { setMd({ xml: md.xml, url: e.target.value }); } }),
              h("div", null, h(R.Button, { onClick: function () { readMetadata(true); }, loading: busy === "mdurl", disabled: !md.url }, "Ambil dari alamat")),
              h(R.Textarea, { label: "Atau tempel XML metadata", rows: 4, value: md.xml, onChange: function (e) { setMd({ xml: e.target.value, url: md.url }); } }),
              h("label", { className: "cn-file" }, h("span", null, "Atau pilih file .xml"), h("input", { type: "file", accept: ".xml,application/xml,text/xml", onChange: readFile })),
              h("div", null, h(R.Button, { onClick: function () { readMetadata(false); }, loading: busy === "mdxml", disabled: !md.xml }, "Baca metadata")))),
            h(R.Card, { title: "Isian penyedia" }, h("div", { className: "cn-stackv" },
              h(R.Field, { label: "Teks tombol", hint: "Muncul sebagai \"Masuk dengan …\". Kosong: SSO.", value: form.label || "", onChange: function (e) { set("label", e.target.value); }, error: errs.label }),
              h(R.Field, { label: "Entity ID penyedia", value: form.idp_entity_id || "", onChange: function (e) { set("idp_entity_id", e.target.value); }, error: errs.idp_entity_id }),
              h(R.Field, { label: "Alamat SSO penyedia (HTTP-Redirect)", type: "url", value: form.idp_sso_url || "", onChange: function (e) { set("idp_sso_url", e.target.value); }, error: errs.idp_sso_url }),
              h(R.Textarea, { label: "Sertifikat penanda tangan (PEM)", hint: errs.certs || "Boleh lebih dari satu untuk pergantian sertifikat. Pesan tanpa tanda tangan selalu ditolak.", rows: 4, value: form.certs || "", onChange: function (e) { set("certs", e.target.value); } }),
              h(CertList, { certs: d.idp_cert_info || [] }))))),
        h(Section, { title: "Atribut dan peran", description: "Nama atribut kosong memakai NameID (kalau berupa e-mail) atau nama atribut yang umum." },
          h("div", { className: "cn-grid2" },
            h(R.Card, { title: "Atribut" }, h("div", { className: "cn-stackv" },
              h(R.Field, { label: "Atribut e-mail", value: form.attr_email || "", placeholder: "email", onChange: function (e) { set("attr_email", e.target.value); } }),
              h(R.Field, { label: "Atribut nama", value: form.attr_name || "", placeholder: "displayName", onChange: function (e) { set("attr_name", e.target.value); } }),
              h(R.Field, { label: "Atribut grup", value: form.attr_groups || "", placeholder: "groups", onChange: function (e) { set("attr_groups", e.target.value); } }))),
            h(R.Card, { title: "Grup ke peran", extra: h("span", { className: "rk-card-sub" }, "Baris pertama yang cocok dipakai. Pemilik tidak pernah diubah.") }, h("div", { className: "cn-stackv" },
              rows.length ? rows.map(function (r, i) {
                return h("div", { key: i, className: "cn-maprow" },
                  h(R.Field, { label: "Grup", value: r.group, onChange: function (e) { var n = rows.slice(); n[i] = { group: e.target.value, role: r.role }; set("role_map", n); } }),
                  h(R.NativeSelect, { label: "Peran", value: r.role, options: roleOpts, onChange: function (e) { var n = rows.slice(); n[i] = { group: r.group, role: e.target.value }; set("role_map", n); } }),
                  h(R.Button, { variant: "quiet", icon: "delete", "aria-label": "Hapus baris " + (i + 1), onClick: function () { set("role_map", rows.filter(function (_, j) { return j !== i; })); } }));
              }) : h("p", { className: "cn-muted" }, "Belum ada. Tanpa baris, peran anggota tidak diubah saat masuk."),
              errs.role_map ? h(R.Alert, { tone: "bad" }, errs.role_map) : null,
              h("div", null, h(R.Button, { icon: "add", onClick: function () { set("role_map", rows.concat([{ group: "", role: "" }])); } }, "Tambah baris")),
              h(R.Switch, { label: "Hanya anggota grup yang dipetakan", description: "Orang tanpa grup di daftar ini ditolak, dan anggota yang sudah terhubung kehilangan keanggotaannya saat mencoba masuk. Pemilik tidak pernah ditolak.", checked: !!form.require_group, onChange: function (on) { set("require_group", on); } }),
              errs.require_group ? h(R.Alert, { tone: "bad" }, errs.require_group) : null)))),
        h(Section, { title: "Anggota" },
          h(R.Card, null, h("div", { className: "cn-stackv" },
            h(R.Field, { label: "Domain e-mail perusahaan", hint: errs.domainsText || "Dipisah koma. Akun yang ada hanya dihubungkan otomatis kalau e-mailnya di domain ini dan akun itu tidak dipakai di usaha lain.", value: form.domainsText || "", onChange: function (e) { set("domainsText", e.target.value); } }),
            h(R.Switch, { label: "Buat anggota otomatis", description: "Orang dengan e-mail di domain di atas yang belum punya akun langsung jadi anggota saat pertama masuk. Mati: hanya orang yang sudah diundang atau dikirim SCIM.", checked: !!form.jit, onChange: function (on) { set("jit", on); } }),
            form.jit ? h(R.NativeSelect, { label: "Peran anggota baru", value: form.jit_role || "", options: roleOpts, onChange: function (e) { set("jit_role", e.target.value); } }) : null,
            errs.jit_role ? h(R.Alert, { tone: "bad" }, errs.jit_role) : null,
            h(R.NativeSelect, { label: "Peran bawaan SCIM", value: form.scim_role || "", options: roleOpts, onChange: function (e) { set("scim_role", e.target.value); } })))),
        h(Section, { title: "Keamanan" },
          h(R.Card, null, h("div", { className: "cn-stackv" },
            h(R.Switch, { label: "Aktifkan masuk dengan SSO", description: "Tombol masuk muncul di halaman masuk. Hanya masuk yang dimulai dari Rangka yang diterima.", checked: !!form.enabled, onChange: function (on) { set("enabled", on); } }),
            h(R.Switch, { label: "Wajibkan SSO", description: "Anggota selain pemilik tidak bisa lagi masuk dengan kata sandi, dan sesi kata sandi mereka langsung berakhir. Pemilik tetap bisa masuk dengan kata sandi sebagai jalan darurat.", checked: !!form.sso_required, onChange: function (on) { set("sso_required", on); } }),
            errs.sso_required ? h(R.Alert, { tone: "bad" }, errs.sso_required) : null,
            h("div", { className: "cn-actions" },
              h(R.Button, { variant: "primary", onClick: save, loading: busy === "save" }, "Simpan"),
              d.saved && d.settings.enabled ? h("a", { className: "rk-btn", href: (sp.login_url || "") + "?to=" + encodeURIComponent("/console/#/sso") }, "Coba masuk") : null,
              d.saved && d.settings.enabled ? h(R.Button, { onClick: function () { setLinkPw(""); }, loading: busy === "link" }, "Hubungkan akun SSO saya") : null,
              d.saved ? h(R.Button, { variant: "danger", onClick: function () { setConfirmDel(true); } }, "Hapus pengaturan") : null)))),
        h(Section, { title: "Token SCIM", description: "Untuk sinkronisasi anggota dari direktori (Entra ID, Okta, JumpCloud). Satu token per aplikasi direktori." },
          h(R.Card, null, h("div", { className: "cn-stackv" },
            h(R.Descriptions, { column: 1, items: [["Alamat dasar SCIM", h(CopyRow, { ctx: ctx, label: "Alamat SCIM", value: (d.scim || {}).url })]] }),
            fresh ? h(R.Alert, { tone: "warn", title: "Salin token sekarang", onClose: function () { setFresh(null); } }, "Token ini tidak akan ditampilkan lagi. ", h(CopyRow, { ctx: ctx, label: "Token SCIM", value: fresh })) : null,
            h(R.Table, { key: "tk" + ((d.scim || {}).tokens || []).length, card: false, emptyText: "Belum ada token", rows: ((d.scim || {}).tokens || []).map(function (t) { return Object.assign({}, t, { id: String(t.id), tid: t.id }); }),
              columns: [{ key: "name", label: "Nama", render: function (val) { return val || "—"; } },
                { key: "created_at", label: "Dibuat", render: function (val, r) { return h("span", { title: dt(val) }, rel(val) + " · " + (r.created_by || "")); } },
                { key: "last_used_at", label: "Terakhir dipakai", render: function (val) { return val ? h("span", { title: dt(val) }, rel(val)) : "Belum pernah"; } },
                { key: "expires_at", label: "Berlaku sampai", render: function (val) { return val ? dt(val) : "Tanpa batas"; } },
                { key: "tid", label: "", render: function (val) { return h(R.Button, { size: "sm", variant: "danger", onClick: function () { setConfirmRevoke(val); } }, "Cabut"); } }] }),
            h("div", { className: "cn-maprow" },
              h(R.Field, { label: "Nama token", value: tk.name, placeholder: "Entra ID", onChange: function (e) { setTk({ name: e.target.value, days: tk.days }); } }),
              h(R.Field, { label: "Berlaku (hari, kosong = tanpa batas)", numeric: true, value: tk.days, onChange: function (e) { setTk({ name: tk.name, days: e.target.value.replace(/[^0-9]/g, "") }); } }),
              h(R.Button, { icon: "key", onClick: mint, loading: busy === "mint", disabled: !d.saved }, "Buat token")),
            !d.saved ? h("p", { className: "cn-muted" }, "Simpan pengaturan di atas dulu sebelum membuat token.") : null))),
        h(LDAPSection, { ctx: ctx })),
      confirmDel ? h(R.Dialog, { variant: "danger", icon: "warning", title: "Hapus pengaturan SSO?", confirmLabel: "Hapus", cancelLabel: "Batal", onClose: function () { setConfirmDel(false); }, onConfirm: remove },
        "Tombol masuk dengan SSO hilang, kewajiban SSO berakhir, dan semua token SCIM dicabut. Akun dan keanggotaan tetap ada.") : null,
      confirmRevoke != null ? h(R.Dialog, { variant: "danger", icon: "warning", title: "Cabut token SCIM?", confirmLabel: "Cabut", cancelLabel: "Batal", onClose: function () { setConfirmRevoke(null); }, onConfirm: function () { revoke(confirmRevoke); } },
        "Direktori yang memakai token ini berhenti menyinkronkan anggota sampai diberi token baru.") : null,
      linkPw != null ? h(R.Dialog, { title: "Hubungkan akun SSO", confirmLabel: "Lanjut ke penyedia", cancelLabel: "Batal", onClose: function () { setLinkPw(null); }, onConfirm: function () { link(); } },
        h("p", null, "Ketik kata sandimu untuk memastikan ini memang akunmu. Setelah itu kamu masuk di penyedia identitas, dan akun SSO itu terhubung ke akun ini."),
        h(R.Field, { label: "Kata sandi", type: "password", autoComplete: "current-password", value: linkPw, onChange: function (e) { setLinkPw(e.target.value); } })) : null);
  }
  /* ================================================================ Appearance */
  var SWATCH_GROUPS = [["Aksi dan pilihan", ["primary", "primary-hover", "link", "selected", "selected-ink", "focus"]], ["Permukaan", ["app", "surface", "soft", "line", "line-strong", "border"]],
    ["Teks", ["ink", "ink-2", "muted", "faint"]], ["Status", ["ok", "ok-tint", "warn", "warn-solid", "bad", "bad-tint", "info", "discovery"]], ["Grafik", ["chart-1", "chart-2", "chart-3", "chart-4", "chart-5", "chart-6"]], ["Brand", ["brand", "brand-deep", "brand-soft", "spark"]]];
  function AppearanceScreen(ctx) {
    var meta = ctx.meta, themes = [meta.theme].filter(Boolean), layout = meta.layout || {};
    var otherThemes = ((meta.site || {}).themes || []).filter(function (n) { return !meta.theme || n !== meta.theme.name; }), otherLayouts = ((meta.site || {}).layouts || []).filter(function (n) { return n !== layout.name; });
    var dark = ctx.isDark;
    return h(React.Fragment, null,
      h(R.PageHeader, { title: "Tampilan", breadcrumb: ["Rangka Console", "Lapis 6", "Tampilan"], onNavigate: function () {}, subtitle: "Tema dan layout situs. Terang dan gelap selalu dibuat berdua." }),
      h("div", { className: "rk-shell-content" },
        themes.map(function (t) {
          var ov = t.overrides || {};
          return h(Section, { key: t.name, title: "Tema " + (L(t.label) || t.name), tags: h(React.Fragment, null, mono(t.path || "themes/" + t.name + ".rk", "cn-tag"), (meta.theme || {}).name === t.name ? h(R.Lozenge, { tone: "ok" }, "Dipakai") : null),
              extra: h(R.Button, { size: "sm", icon: "eye", onClick: function () { ctx.nav("/appearance/source/" + (t.path || "themes/" + t.name + ".rk")); } }, "Sumber") },
            h(R.Descriptions, { column: 2, items: [["Turunan dari", t.extends || "rangka/standard"], ["Mode", { system: "Ikuti sistem", light: "Terang", dark: "Gelap" }[t.mode] || t.mode], ["Sudut", t.radius || "standard"], ["Kepadatan", t.density || "standard"]] }),
            Object.keys(ov).length ? h(R.Alert, { tone: "info", title: Object.keys(ov).length + " token diubah tema ini" }, Object.keys(ov).map(function (k) { return k + (ov[k].dark_derived ? " (gelap diturunkan: hue tetap, terang +15 atau 100 − L·0,6, lalu batas kontras)" : ""); }).join(", ")) : null,
            h("div", { className: "cn-swatch-groups" }, SWATCH_GROUPS.map(function (g) {
              return h("div", { key: g[0], className: "cn-swatch-group" }, h("h3", { className: "cn-h3" }, g[0]), h("div", { className: "cn-swatches" }, g[1].filter(function (k) { return t.tokens && (k in t.tokens.light); }).map(function (k) {
                var lv = t.tokens.light[k], dv = t.tokens.dark[k], o = ov[k];
                return h("div", { key: k, className: cx("cn-swatch", o && "changed") },
                  h("div", { className: "chips" }, h("span", { className: "c", style: { background: lv }, title: "Terang " + lv }), h("span", { className: "c", style: { background: dv }, title: "Gelap " + dv })),
                  h("div", { className: "meta" }, h("b", null, k, o ? h(R.Lozenge, { tone: "new" }, "Diubah") : null), h("small", null, mono(lv), " · ", mono(dv), o && o.dark_derived ? " (turunan)" : "")));
              })));
            })));
        }),
        otherThemes.length || otherLayouts.length ? h(R.Card, { title: "File lain di situs" }, h("div", { className: "cn-chips" }, otherThemes.map(function (n) { return h("a", { key: n, className: "cn-chip cn-link", href: "#/appearance/source/themes/" + n + ".rk" }, "themes/" + n + ".rk"); }),
          otherLayouts.map(function (n) { return h("a", { key: n, className: "cn-chip cn-link", href: "#/appearance/source/layouts/" + n + ".rk" }, "layouts/" + n + ".rk"); }))) : null,
        h(Section, { title: "Layout " + (L(layout.label) || layout.name || "—"), tags: layout.name ? mono("layouts/" + layout.name + ".rk", "cn-tag") : null,
            extra: layout.name ? h(R.Button, { size: "sm", icon: "eye", onClick: function () { ctx.nav("/appearance/source/layouts/" + layout.name + ".rk"); } }, "Sumber") : null },
          h("div", { className: "cn-grid2" },
            h(R.Card, { title: "Pengaturan" }, h(R.Descriptions, { column: 1, items: [["Shell", layout.shell || "side-only"], ["Turunan dari", layout.extends || "—"], ["Halaman awal", layout.home ? mono(layout.home) : "—"],
              ["Tombol Buat", ((layout.nav || {}).create || []).join(", ") || "—"], ["Pindah aplikasi", (layout.nav || {}).app_switcher === false ? "Mati" : "Aktif"], ["Halaman khusus", (layout.pages || []).map(function (p) { return L(p.label) + " (" + p.blocks.length + " blok)"; }).join(", ") || "—"]] })),
            h(R.Card, { title: "Pratinjau shell", extra: h("span", { className: "rk-card-sub" }, dark ? "Gelap" : "Terang") }, h(LayoutPreview, { layout: layout, meta: meta, theme: meta.theme, dark: dark })))),
        ctx.route.parts[0] === "source" ? h(R.Drawer, { title: "Sumber", subtitle: ctx.route.parts.slice(1).join("/"), icon: "invoice", wide: true, onClose: function () { ctx.nav("/appearance"); } },
          h(R.DrawerSection, null, h(SourcePanel, { path: ctx.route.parts.slice(1).join("/") }))) : null));
  }
  function LayoutPreview(p) {
    var l = p.layout || {}, meta = p.meta, tk = p.theme && p.theme.tokens ? p.theme.tokens[p.dark ? "dark" : "light"] : {}, nav = l.nav || {};
    var style = {}; ["primary", "surface", "app", "soft", "ink", "ink-2", "muted", "line-strong", "selected", "selected-ink", "brand", "chart-1"].forEach(function (k) { if (tk[k]) style["--pv-" + k] = tk[k]; });
    var side = nav.side && nav.side.length ? nav.side.map(function (g) { return { group: L(g.group), items: g.items.map(function (i) { return Array.isArray(i.items) ? L(i.label) + " ›" : L(i.label) || i.to; }) }; })
      : (meta.apps || []).reduce(function (a, ap) { return a.concat((ap.menu || []).map(function (g) { return { group: L(g.group), items: g.items.map(function (m) { return typeof m === "string" ? L(((meta.models || {})[m] || {}).label) || m : L(m.label) + " ›"; }) }; })); }, []);
    var home = l.home || "", pages = l.pages || [];
    return h("div", { className: "cn-lp", style: style, role: "img", "aria-label": "Pratinjau layout " + (l.name || "") },
      h("div", { className: "cn-lp-top" }, h("span", { className: "tile" }), (nav.top || []).map(function (t, i) { return h("span", { key: i, className: cx("it", i === 0 && "on") }, L(t.label) || t.to, t.if ? h("i", { title: t.if }, "*") : null); }),
        h("span", { className: "sp" }), (nav.create || []).length ? h("span", { className: "create" }, "+ Buat") : null, h("span", { className: "av" })),
      h("div", { className: "cn-lp-body" },
        l.shell === "pos" || l.shell === "portal" ? null : h("div", { className: "cn-lp-side" }, pages.map(function (pg) { return h("div", { key: pg.name, className: "lnk on" }, L(pg.label)); }),
          side.map(function (g, i) { return h("div", { key: i }, h("div", { className: "grp" }, g.group), g.items.map(function (x, j) { return h("div", { key: j, className: "lnk" }, x); })); })),
        h("div", { className: "cn-lp-main" }, h("div", { className: "ttl" }, home ? home.replace(":", " · ") : "Halaman awal"), h("div", { className: "cards" }, [0, 1, 2, 3].map(function (i) { return h("span", { key: i, className: "card" }, h("i", { style: { width: (40 + i * 12) + "%" } })); })),
          h("div", { className: "chart" }, [40, 64, 52, 80, 70, 92, 60].map(function (v, i) { return h("span", { key: i, style: { height: v + "%" } }); })))));
  }

  /* ================================================================ Audit */
  function AuditScreen(ctx) {
    var fs = useState({}), f = fs[0], setF = fs[1], ps = useState(1), page = ps[0], setPage = ps[1], SIZE = 15;
    function one(k) { return (f[k] || []).length === 1 ? f[k][0] : undefined; }
    /* single selections go to the kernel as ?kind=&actor=&org= (decision 8); several are filtered here */
    var q = { limit: 500, kind: one("kind"), actor: one("actor"), org: one("org") === "-" ? undefined : one("org") };
    var a = useLoad(function () { return api.audit(q); }, [ctx.csRev, q.kind, q.actor, q.org]);
    var all = useLoad(function () { return api.audit({ limit: 500 }); }, [ctx.csRev]); // for filter options
    var data = a.data || [], opts = all.data || data;
    function grp(k) { return String(k || "").split(".")[0]; }
    var kinds = uniq(opts.map(function (x) { return grp(x.kind); })).sort(), actors = uniq(opts.map(function (x) { return x.actor; })).sort(), orgs = uniq(opts.map(function (x) { return x.org || "-"; }));
    var rows = data.filter(function (x) { return (!(f.kind || []).length || f.kind.indexOf(grp(x.kind)) >= 0) && (!(f.actor || []).length || f.actor.indexOf(x.actor) >= 0) && (!(f.org || []).length || f.org.indexOf(x.org || "-") >= 0); })
      .map(function (x, i) { return Object.assign({ id: "a" + i + x.at }, x); });
    var pages = Math.max(1, Math.ceil(rows.length / SIZE)), pg = Math.min(page, pages);
    var KLBL = { auth: "Masuk dan token", changeset: "Change set", record: "Data", job: "Job", schedule: "Jadwal", member: "Member", connector: "Konektor", system: "Sistem", automation: "Otomasi", flow: "Flow", trash: "Sampah", history: "Riwayat" };
    var filters = h(R.FilterBar, { key: "fb", search: false, value: f, onChange: function (v) { setF(v); setPage(1); }, filters: [
      { key: "kind", label: "Jenis", options: kinds.map(function (k) { return { value: k, label: KLBL[k] || k, count: opts.filter(function (x) { return grp(x.kind) === k; }).length }; }) },
      { key: "actor", label: "Pelaku", options: actors.map(function (k) { return { value: k, label: k, avatar: /@/.test(k) }; }) },
      { key: "org", label: "Organisasi", options: orgs.map(function (k) { return { value: k, label: k === "-" ? "Seluruh instalasi" : k }; }) }] });
    return h(React.Fragment, null,
      h(R.PageHeader, { title: "Audit log", breadcrumb: ["Rangka Console", "Tata kelola", "Audit log"], onNavigate: function () {}, subtitle: "Siapa mengubah apa. Disimpan " + num(((capGet(ctx.status, "audit") || {}).retention_days) || (siteSystem(ctx.meta).audit || {}).retention_days || 365) + " hari.",
        extra: [h(R.Button, { key: "r", icon: "refresh", onClick: function () { a.reload(); all.reload(); } }, "Muat ulang")] }),
      h("div", { className: "rk-shell-content" },
        a.error ? h(ErrorBox, { error: a.error, onRetry: a.reload }) :
        h(R.Table, { key: "au" + rows.length + pg + JSON.stringify(f), card: false, loading: a.loading && !a.data, loadingRows: 8, filters: filters, searchPlaceholder: "Cari di audit…", emptyText: "Tidak ada kejadian dengan filter ini",
          rows: rows.slice((pg - 1) * SIZE, pg * SIZE),
          onOpen: function (r) { if (/^changeset\./.test(r.kind)) ctx.nav("/changesets/" + r.target); },
          pagination: rows.length > SIZE ? h(R.Pagination, { total: rows.length, page: pg, pageSize: SIZE, jumper: false, onChange: setPage }) : null,
          columns: [{ key: "at", label: "Waktu", render: function (v) { return h("span", { className: "cn-cell-title" }, h("b", { className: "cn-nowrap" }, dt(v)), h("small", null, rel(v))); } },
            { key: "actor", label: "Pelaku", render: function (v) { return /@/.test(v) ? h("span", { className: "cn-person" }, h(R.Avatar, { name: v, size: 20 }), v) : h(R.Lozenge, { tone: v === "rangka-ai" ? "new" : "default" }, v); } },
            { key: "kind", label: "Jenis", render: function (v) { return mono(v); } },
            { key: "target", label: "Target", render: function (v) { return mono(v); } },
            { key: "summary", label: "Ringkasan", render: function (v) { return h("span", { className: "cn-wrap" }, v); } }] })));
  }
  /* ================================================================ Log galat (contract 0131 §1) */
  var ERR_SOURCE = { http: ["bad", "Permintaan"], flow: ["warn", "Flow"], job: ["info", "Job"], script: ["warn", "Skrip"] };
  var ERR_LEVEL = { error: ["bad", "Galat"], warn: ["warn", "Peringatan"] };
  function errSourceLoz(s) { var x = ERR_SOURCE[s] || ["default", s]; return h(R.Lozenge, { tone: x[0] }, x[1]); }
  function errStateLoz(s) { return s === "resolved" ? h(R.Lozenge, { tone: "ok" }, "Selesai") : h(R.Lozenge, { tone: "bad", bold: true }, "Terbuka"); }
  function errLevelLoz(l) { var x = ERR_LEVEL[l] || ["default", l]; return h(R.Lozenge, { tone: x[0] }, x[1]); }
  /** A search box that asks the kernel (Enter or the button), not a filter over the rows already loaded. */
  function SearchBox(p) {
    var vs = useState(p.value || ""), v = vs[0], setV = vs[1];
    return h("form", { className: "cn-searchbox", role: "search", onSubmit: function (e) { e.preventDefault(); p.onSearch(v.trim()); } },
      h(R.Field, { label: p.label, type: "search", value: v, placeholder: p.placeholder, onChange: function (e) { setV(e.target.value); if (!e.target.value) p.onSearch(""); } }),
      h(R.Button, { type: "submit", icon: "search" }, "Cari"));
  }
  function readQuery() { var q = {}; (location.hash.split("?")[1] || "").split("&").forEach(function (kv) { var p = kv.split("="); if (p[0]) q[decodeURIComponent(p[0])] = decodeURIComponent(p[1] || ""); }); return q; }
  function ErrorsScreen(ctx) {
    var init = readQuery();
    var fs = useState({ state: ["open"] }), f = fs[0], setF = fs[1], qs = useState(init.request_id || ""), text = qs[0], setText = qs[1];
    function one(k) { return (f[k] || []).length === 1 ? f[k][0] : undefined; }
    var rid = /^[A-Za-z0-9._:-]{8,128}$/.test(text) && !/\s/.test(text) && /\d/.test(text) ? text : "";
    var q = { source: one("source"), state: one("state"), level: one("level"), q: rid ? undefined : text || undefined, request_id: rid || undefined, limit: 200 };
    var list = useLoad(function () { return api.errors(q); }, [ctx.csRev, q.source, q.state, q.level, q.q, q.request_id]);
    var open = ctx.route.parts[0] || null;
    var data = list.data || {}, groups = data.data || [], counts = data.open || {};
    var filters = h(R.FilterBar, { key: "fb", search: false, value: f, onChange: setF, filters: [
      { key: "state", label: "Status", options: [{ value: "open", label: "Terbuka", tone: "bad" }, { value: "resolved", label: "Selesai", tone: "ok" }] },
      { key: "source", label: "Sumber", options: Object.keys(ERR_SOURCE).map(function (k) { return { value: k, label: ERR_SOURCE[k][1], count: counts[k] }; }) },
      { key: "level", label: "Tingkat", options: [{ value: "error", label: "Galat" }, { value: "warn", label: "Peringatan" }] }] });
    var head = h(R.PageHeader, { title: "Log galat", breadcrumb: ["Rangka Console", "Lapis 0–2", "Log galat"], onNavigate: function () {},
      subtitle: "Permintaan yang gagal, flow yang gagal jalan, job yang gagal dan skrip yang galat, dikelompokkan per penyebab. Rahasia dan alamat email disamarkan sebelum disimpan.",
      extra: [h(R.Button, { key: "r", icon: "refresh", onClick: list.reload }, "Muat ulang")] });
    var body;
    if (list.error && list.error.status === 403) body = h(R.Alert, { tone: "warn", title: "Hanya pemilik usaha" }, "Log galat bisa memuat isi data usaha, jadi hanya pemilik usaha yang bisa membukanya.");
    else if (list.error) body = h(ErrorBox, { error: list.error, onRetry: list.reload });
    else body = h(React.Fragment, null,
      h("div", { className: "cn-counts", role: "list", "aria-label": "Galat terbuka per sumber" }, Object.keys(ERR_SOURCE).map(function (k) {
        var on = one("source") === k;
        return h("button", { key: k, type: "button", role: "listitem", "aria-pressed": on, className: cx("cn-count", on && "on"), onClick: function () { setF(Object.assign({}, f, { source: on ? [] : [k], state: ["open"] })); } },
          h("b", null, num(counts[k] || 0)), h("span", null, ERR_SOURCE[k][1] + " terbuka"));
      })),
      h(SearchBox, { label: "Cari pesan, flow, rute atau request id", placeholder: "Contoh: stok kurang, kirim_tagihan, 7f3c9a…", value: text, onSearch: setText }),
      rid ? h("p", { className: "cn-note", role: "status" }, "Menampilkan galat dengan request id ", mono(rid), ".") : null,
      h(R.Table, { key: "eg" + groups.length + JSON.stringify(f) + text, card: false, loading: list.loading && !list.data, loadingRows: 6, filters: filters, searchPlaceholder: "Saring di hasil…",
        emptyText: (f.state || [])[0] === "open" && !text ? "Tidak ada galat terbuka. Semua berjalan normal." : "Tidak ada galat dengan filter ini",
        rows: groups.map(function (g) { return Object.assign({}, g, { id: String(g.id) }); }), onOpen: function (r) { ctx.nav("/errors/" + r.id); },
        columns: [{ key: "message", label: "Galat", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", { className: "cn-wrap" }, v), h("small", null, mono(r.kind || "—"), r.code ? " · " + r.code : "")); } },
          { key: "source", label: "Sumber", render: function (v) { return errSourceLoz(v); } },
          { key: "count", label: "Kejadian", numeric: true, render: function (v) { return num(v); } },
          { key: "last_seen", label: "Terakhir", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", { className: "cn-nowrap", title: dt(v) }, rel(v)), h("small", null, "pertama " + rel(r.first_seen))); } },
          { key: "state", label: "Status", render: function (v, r) { return h("span", { className: "cn-chips" }, errStateLoz(v), r.level === "warn" ? errLevelLoz("warn") : null); } }] }));
    return h(React.Fragment, null, head, h("div", { className: "rk-shell-content" }, body),
      open ? h(ErrorDetail, { key: open, ctx: ctx, id: open, onClose: function () { ctx.nav("/errors"); }, onChanged: list.reload }) : null);
  }
  function ErrorDetail(p) {
    var ctx = p.ctx, g = useLoad(function () { return api.errorGroup(p.id); }, [p.id]);
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    function setResolved(on) {
      setBusy(true);
      api.resolveError(p.id, on).then(function () { setBusy(false); ctx.toast("ok", on ? "Ditandai selesai" : "Dibuka lagi", on ? "Galat ini terbuka lagi sendiri kalau terjadi lagi." : ""); g.reload(); p.onChanged(); },
        function (e) { setBusy(false); ctx.toast("bad", e.status === 403 ? "Tidak ada akses" : "Tidak berhasil", e.message); });
    }
    var d = g.data;
    var content = g.error ? h(R.DrawerSection, null, h(ErrorBox, { error: g.error, onRetry: g.reload })) : !d ? h(R.DrawerSection, null, h(Loading)) : h(React.Fragment, null,
      h(R.DrawerSection, { title: "Ringkasan" },
        h("p", { className: "cn-err-msg" }, d.message),
        h(R.Descriptions, { column: 2, items: [["Sumber", errSourceLoz(d.source)], [d.source === "http" ? "Rute" : d.source === "flow" ? "Flow" : d.source === "script" ? "Skrip" : "Jenis job", mono(d.kind || "—")],
          ["Kode", d.code ? mono(d.code) : "—"], ["Tingkat", errLevelLoz(d.level)], ["Kejadian", num(d.count)], ["Pertama", dt(d.first_seen)], ["Terakhir", dt(d.last_seen) + " · " + rel(d.last_seen)],
          ["Request id terakhir", d.last_request_id ? mono(d.last_request_id) : "—"], ["Status", d.state === "resolved" ? h("span", null, errStateLoz("resolved"), " oleh " + (d.resolved_by || "—") + ", " + rel(d.resolved_at)) : errStateLoz("open")]] }),
        h("div", { className: "cn-hook-acts", style: { marginTop: "12px" } },
          d.state === "open" ? h(R.Button, { size: "sm", variant: "primary", icon: "check", disabled: busy, onClick: function () { setResolved(true); } }, "Tandai selesai")
            : h(R.Button, { size: "sm", disabled: busy, onClick: function () { setResolved(false); } }, "Buka lagi"),
          d.source === "flow" && (ctx.meta.flows || {})[d.kind] ? h(R.Button, { size: "sm", variant: "quiet", icon: "time", onClick: function () { ctx.nav("/apps/flow/" + d.kind); } }, "Lihat flow") : null,
          d.source === "script" ? h(R.Button, { size: "sm", variant: "quiet", icon: "code", onClick: function () { ctx.nav("/scripts/" + d.kind); } }, "Lihat skrip") : null),
        h("p", { className: "cn-note" }, "Cari request id ini di log kernel (field request_id) untuk melihat baris log lengkapnya. Jumlah kejadian tetap naik meski satu menit sudah tercatat 10 kali; yang disimpan per kelompok hanya 100 kejadian terbaru selama 30 hari.")),
      h(R.DrawerSection, { title: "Kejadian terbaru" },
        (d.occurrences || []).length ? h(R.Table, { card: false, searchPlaceholder: "Cari kejadian…", rows: d.occurrences.map(function (o) { return Object.assign({}, o, { id: String(o.id) }); }),
          onOpen: function (r) { if (r.job_id) ctx.nav("/jobs/" + r.job_id); },
          columns: [{ key: "at", label: "Waktu", render: function (v) { return h("span", { className: "cn-cell-title" }, h("b", { className: "cn-nowrap" }, dt(v)), h("small", null, rel(v))); } },
            { key: "request_id", label: "Request id", render: function (v) { return v ? mono(v) : "—"; } },
            { key: "job_id", label: "Job", render: function (v, r) { return v ? h("span", { className: "cn-cell-title" }, h("b", null, "#" + v), h("small", null, r.attempt ? "percobaan " + r.attempt : "buka job")) : r.status ? mono(String(r.status)) : "—"; } },
            { key: "record", label: "Data", render: function (v, r) { return v ? h("span", { className: "cn-cell-title" }, h("b", null, mono(v)), h("small", null, r.model)) : "—"; } },
            { key: "actor", label: "Pelaku", render: function (v) { return v || "—"; } },
            { key: "message", label: "Pesan", render: function (v) { return h("span", { className: "cn-err" }, v); } }] })
          : h("p", { className: "cn-empty-line" }, "Kejadian lama sudah dibersihkan (disimpan 30 hari).")));
    return h(R.Drawer, { title: d ? (ERR_SOURCE[d.source] || [0, d.source])[1] + " · " + (d.kind || "galat") : "Galat", subtitle: d ? num(d.count) + " kejadian" : null, icon: "warning", wide: true, onClose: p.onClose,
      headerActions: d ? errStateLoz(d.state) : null }, content);
  }

  /* ================================================================ Profil permintaan (contract 0155, profiler.js) */
  var ProfilerScreen = window.RangkaConsoleProfiler ? window.RangkaConsoleProfiler.screen({ h: h, R: R, useState: useState, useEffect: useEffect, useLoad: useLoad, api: api,
    num: num, dt: dt, rel: rel, mono: mono, cx: cx, ErrorBox: ErrorBox, Loading: Loading }) : null;

  /* ================================================================ Skrip (contract 0108) */
  var SCRIPT_ON = { before_save: "Sebelum simpan", validate: "Validasi", after_save: "Sesudah simpan", after_submit: "Sesudah diajukan", after_cancel: "Sesudah dibatalkan", api: "Endpoint API", schedule: "Terjadwal",
    form_load: "Formulir dibuka", form_change: "Isian diubah", form_button: "Tombol formulir" }; // form events: the web app's form only (#365)
  var SCRIPT_OUTCOME = { ok: ["ok", "Berhasil"], failed: ["bad", "Gagal"], limit: ["warn", "Kena batas"], skipped: ["default", "Dilewati"] };
  var SCRIPT_TRIGGER = { event: "Data disimpan", async: "Antrean", api: "Panggilan API", schedule: "Jadwal" };
  function scriptOutcomeLoz(v) { var x = SCRIPT_OUTCOME[v] || ["default", v || "—"]; return h(R.Lozenge, { tone: x[0] }, x[1]); }
  function scriptStateLoz(sc) { return sc.disabled ? h(R.Lozenge, { tone: "bad" }, "Dimatikan") : h(R.Lozenge, { tone: "ok" }, "Aktif"); }
  function scriptKind(sc) {
    var k = SCRIPT_ON[sc.on] || sc.on;
    if (sc.model) k += " · " + sc.model;
    if (sc.async) k += " · antrean";
    if (/^form_/.test(sc.on || "")) k += " · hanya di formulir";
    else if ((sc.runs || []).indexOf("form") >= 0) k += " · juga di formulir";
    return k;
  }
  function ScriptsScreen(ctx) {
    var list = useLoad(function () { return api.scripts(); }, [ctx.csRev]);
    var open = ctx.route.parts[0] ? decodeURIComponent(ctx.route.parts[0]) : null;
    var rows = ((list.data && list.data.scripts) || []).map(function (sc) { return Object.assign({}, sc, { id: sc.name }); });
    var off = rows.filter(function (r) { return r.disabled; }).length;
    var head = h(R.PageHeader, { title: "Skrip", breadcrumb: ["Rangka Console", "Lapis 5", "Skrip"], onNavigate: function () {},
      subtitle: "Kode kecil yang berjalan di dalam kernel saat data disimpan, saat endpoint dipanggil, atau sesuai jadwal. Setiap perubahan skrip lewat change set berisiko tinggi.",
      extra: [h(R.Button, { key: "r", icon: "refresh", onClick: list.reload }, "Muat ulang")] });
    var body;
    if (list.error && list.error.status === 403) body = h(R.Alert, { tone: "warn", title: "Hanya pemilik atau kantor pusat" }, "Skrip dan log jalannya bisa memuat isi data usaha, jadi hanya pemilik usaha dan kantor pusat yang bisa membukanya.");
    else if (list.error) body = h(ErrorBox, { error: list.error, onRetry: list.reload });
    else body = h(React.Fragment, null,
      off ? h(R.Alert, { tone: "warn", title: off + " skrip dimatikan" }, "Skrip yang dimatikan dilewati sejak panggilan berikutnya. Menyalakannya lagi lewat change set yang mengubah skrip itu.") : null,
      h(R.Table, { card: false, loading: list.loading && !list.data, loadingRows: 4, searchPlaceholder: "Cari skrip…", rows: rows, onOpen: function (r) { ctx.nav("/scripts/" + encodeURIComponent(r.name)); },
        emptyText: "Situs ini belum punya skrip. Skrip adalah jalan terakhir: pakai aturan, flow dan workflow dulu.",
        columns: [{ key: "name", label: "Skrip", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", null, L(r.label) || v), h("small", null, mono(v), " · " + r.unit)); } },
          { key: "on", label: "Kapan", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", null, SCRIPT_ON[v] || v), h("small", null, r.model || r.path || r.schedule || "")); } },
          { key: "disabled", label: "Status", render: function (v, r) { return scriptStateLoz(r); } },
          { key: "stats", label: "Terakhir jalan", render: function (v) { return v && v.last_run_at ? h("span", { className: "cn-chips" }, scriptOutcomeLoz(v.last_outcome), h("span", { className: "cn-muted", title: dt(v.last_run_at) }, rel(v.last_run_at))) : h("span", { className: "cn-faint" }, "Belum pernah"); } },
          { key: "fails", label: "Gagal (14 hari)", numeric: true, render: function (v, r) { var st = r.stats || {}; return num(st.failures || 0) + " / " + num(st.runs || 0); } }] }));
    return h(React.Fragment, null, head, h("div", { className: "rk-shell-content" }, body),
      open ? h(ScriptDetail, { key: open, ctx: ctx, name: open, onClose: function () { ctx.nav("/scripts"); }, onChanged: list.reload }) : null);
  }
  function ScriptDetail(p) {
    var ctx = p.ctx, sc = useLoad(function () { return api.script(p.name); }, [p.name, ctx.csRev]);
    var runs = useLoad(function () { return api.scriptRuns(p.name); }, [p.name, ctx.csRev]);
    var ds = useState(false), dlg = ds[0], setDlg = ds[1], bs = useState(false), busy = bs[0], setBusy = bs[1];
    var roles = (ctx.me || {}).roles || [], isOwner = roles.indexOf("owner") >= 0;
    function disable() {
      setBusy(true);
      api.disableScript(p.name).then(function () { setBusy(false); setDlg(false); ctx.toast("ok", "Skrip dimatikan", "Dilewati sejak panggilan berikutnya."); sc.reload(); p.onChanged(); },
        function (e) { setBusy(false); setDlg(false); ctx.toast("bad", e.status === 403 ? "Tidak ada akses" : "Tidak berhasil", e.message); });
    }
    var d = sc.data;
    var lim = d && d.limits || {};
    var content = sc.error ? h(R.DrawerSection, null, h(ErrorBox, { error: sc.error, onRetry: sc.reload })) : !d ? h(R.DrawerSection, null, h(Loading)) : h(React.Fragment, null,
      h(R.DrawerSection, { title: "Ringkasan" },
        h(R.Descriptions, { column: 2, items: [["Kapan", scriptKind(d)], ["Berjalan sebagai", d.run_as ? h("span", null, "peran ", mono(d.run_as)) : /^form_/.test(d.on || "") ? "di browser orang yang membuka formulir" : "orang yang menyimpan"],
          d.path ? ["Endpoint", mono("POST " + d.path)] : ["Model", d.model ? mono(d.model) : "—"], d.callers ? ["Boleh memanggil", (d.callers || []).join(", ") || "—"] : ["Jadwal", d.schedule ? mono(d.schedule) : "—"],
          ["Batas", num(lim.CPUMs) + " ms CPU · " + num(lim.MemoryMB) + " MB · " + num(lim.Calls) + " panggilan · " + num(lim.Rows) + " baris"], ["Versi", mono((d.version || "").slice(0, 12))],
          ["Berkas", mono(d.file)], ["Status", d.disabled ? h("span", null, scriptStateLoz(d), " oleh " + (d.disabled.disabled_by || "—") + ", " + rel(d.disabled.disabled_at)) : scriptStateLoz(d)]] }),
        d.disabled ? h("p", { className: "cn-note" }, "Menyalakan lagi butuh change set yang mengubah berkas skrip ini (berisiko tinggi), supaya perbaikannya ditinjau dulu.")
          : h("div", { className: "cn-hook-acts", style: { marginTop: "12px" } },
            h(R.Button, { size: "sm", variant: "danger", icon: "warning", disabled: busy || !isOwner, title: isOwner ? undefined : "Hanya pemilik usaha", onClick: function () { setDlg(true); } }, "Matikan skrip"),
            h("span", { className: "cn-muted" }, "Tanpa change set; tercatat di audit log.")),
        d.disabled ? h("div", { className: "cn-hook-acts" }, h(R.Button, { size: "sm", icon: "add", onClick: function () { ctx.openPropose(d.file.replace(/\.rk$/, ".js")); } }, "Usulkan perbaikan")) : null),
      h(R.DrawerSection, { title: "Kode" }, h(CodeView, { text: d.code || "", label: d.file.replace(/\.rk$/, ".js"), maxHeight: 320 })),
      h(R.DrawerSection, { title: "Log jalan" },
        runs.error ? h(ErrorBox, { error: runs.error, onRetry: runs.reload })
        : !runs.data ? h(Loading, { lines: 3 })
        : (runs.data.runs || []).length ? h(R.Table, { card: false, searchPlaceholder: "Cari jalan…", rows: runs.data.runs.map(function (r) { return Object.assign({}, r, { id: String(r.id) }); }),
          columns: [{ key: "started_at", label: "Waktu", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", { className: "cn-nowrap", title: dt(v) }, rel(v)), h("small", null, SCRIPT_TRIGGER[r.trigger] || r.trigger)); } },
            { key: "outcome", label: "Hasil", render: function (v) { return scriptOutcomeLoz(v); } },
            { key: "record", label: "Data", render: function (v, r) { return v ? h("span", { className: "cn-cell-title" }, h("b", null, mono(v)), h("small", null, r.model)) : r.caller ? h("span", { className: "cn-cell-title" }, h("b", null, r.caller), h("small", null, "pemanggil")) : "—"; } },
            { key: "actor", label: "Sebagai", render: function (v) { return v || "—"; } },
            { key: "cpu_us", label: "CPU", numeric: true, render: function (v, r) { return (v / 1000).toLocaleString("id-ID", { maximumFractionDigits: 1 }) + " ms · " + num(r.calls) + " panggilan"; } },
            { key: "error", label: "Galat dan log", render: function (v, r) {
              return h("span", { className: "cn-cell-title" }, v ? h("span", { className: "cn-err" }, v + (r.line ? " (baris " + r.line + ")" : "")) : null,
                r.log ? h("details", null, h("summary", null, "Log"), h("pre", { className: "cn-err-msg" }, r.log)) : v ? null : h("span", { className: "cn-faint" }, "—"));
            } }] })
          : h("p", { className: "cn-empty-line" }, "Belum ada jalan dalam 14 hari terakhir. Jalan di formulir tidak dicatat di server."),
        h("p", { className: "cn-note" }, "Log disimpan 14 hari. Rahasia konektor dan alamat email disamarkan sebelum disimpan.")));
    return h(R.Drawer, { title: d ? L(d.label) || d.name : p.name, subtitle: d ? d.name + " · " + (SCRIPT_ON[d.on] || d.on) : null, icon: "invoice", wide: true, onClose: p.onClose,
      headerActions: d ? scriptStateLoz(d) : null }, content,
      dlg ? h(R.Dialog, { variant: "danger", icon: "warning", title: "Matikan skrip " + p.name + "?", confirmLabel: busy ? "Mematikan…" : "Matikan", cancelLabel: "Batal", onClose: function () { setDlg(false); }, onConfirm: disable },
        h("p", null, "Skrip ini dilewati sejak panggilan berikutnya" + (d && d.on === "validate" ? ": data yang tadinya ditolak skrip ini bisa tersimpan." : ".") + " Menyalakannya lagi butuh change set.")) : null);
  }

  /* ================================================================ Monitor job (contract 0131 §2) */
  function JobsScreen(ctx) {
    var init = readQuery();
    var fs = useState({}), f = fs[0], setF = fs[1], ts = useState(""), text = ts[0], setText = ts[1];
    var ps = useState([]), pages = ps[0], setPages = ps[1]; // the "before" cursors of the pages loaded after the first
    function one(k) { return (f[k] || []).length === 1 ? f[k][0] : undefined; }
    var base = { state: one("state"), kind: one("kind"), queue: one("queue"), q: text || undefined, request_id: init.request_id || undefined, limit: 50 };
    var key = JSON.stringify(base);
    var first = useLoad(function () { return api.jobsPage(Object.assign({ facets: 1 }, base)); }, [key, ctx.csRev, Math.floor(ctx.live.length / 3)]);
    var more = useLoad(function () {
      return Promise.all(pages.map(function (b) { return api.jobsPage(Object.assign({}, base, { before: b })); }));
    }, [key, pages.join(",")]);
    useEffect(function () { setPages([]); }, [key]);
    var d = first.data || {}, counts = d.counts || {};
    var rows = (d.data || []).concat.apply(d.data || [], (more.data || []).map(function (x) { return x.data || []; }));
    var next = pages.length ? ((more.data || [])[pages.length - 1] || {}).next : d.next;
    var open = ctx.route.parts[0] || null;
    var filters = h(R.FilterBar, { key: "fb", search: false, value: f, onChange: setF, filters: [
      { key: "state", label: "Status", options: Object.keys(JOB_STATE).filter(function (k) { return counts[k] != null; }).map(function (k) { return { value: k, label: JOB_STATE[k][1], tone: JOB_STATE[k][0] === "default" ? undefined : JOB_STATE[k][0], count: counts[k] }; }) },
      { key: "kind", label: "Jenis", options: (d.kinds || []).map(function (k) { return { value: k, label: k }; }) },
      { key: "queue", label: "Antrean", options: (d.queues || []).map(function (k) { return { value: k, label: k }; }) }] });
    var head = h(R.PageHeader, { title: "Monitor job", breadcrumb: ["Rangka Console", "Lapis 0–2", "Monitor job"], onNavigate: function () {},
      subtitle: "Setiap job di antrean: statusnya, percobaannya, galatnya, dan request yang membuatnya. Job yang dibuang (dead letter) bisa diulang.",
      extra: [h(R.Button, { key: "r", icon: "refresh", onClick: function () { first.reload(); more.reload(); } }, "Muat ulang")] });
    var body = first.error ? h(ErrorBox, { error: first.error, onRetry: first.reload }) : h(React.Fragment, null,
      init.request_id ? h(R.Alert, { tone: "info", title: "Job dari satu permintaan", actions: h(R.Button, { size: "sm", onClick: function () { ctx.nav("/jobs"); } }, "Tampilkan semua") }, "Hanya job yang dibuat request ", mono(init.request_id), ".") : null,
      h("div", { className: "cn-counts", role: "list", "aria-label": "Jumlah job per status" }, Object.keys(JOB_STATE).filter(function (k) { return counts[k] != null; }).map(function (k) {
        var on = one("state") === k;
        return h("button", { key: k, type: "button", role: "listitem", "aria-pressed": on, className: cx("cn-count", on && "on"), onClick: function () { setF(Object.assign({}, f, { state: on ? [] : [k] })); } },
          h("b", null, num(counts[k])), jobLoz(k));
      })),
      h(SearchBox, { label: "Cari nomor job, jenis atau galat", placeholder: "Contoh: 1287, xendit, timeout", value: text, onSearch: setText }),
      h(R.Table, { key: "jm" + rows.length + key, card: false, loading: first.loading && !first.data, loadingRows: 8, filters: filters, searchPlaceholder: "Saring di hasil…", emptyText: "Tidak ada job dengan filter ini",
        rows: rows.map(function (j) { return Object.assign({}, j, { id: String(j.id) }); }), onOpen: function (r) { ctx.nav("/jobs/" + r.id); },
        columns: [{ key: "id", label: "Job", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", null, mono(r.kind)), h("small", null, "#" + v + " · " + (r.queue || "default") + (r.replay_of ? " · ulangan #" + r.replay_of : ""))); } },
          { key: "state", label: "Status", render: function (v) { return jobLoz(v); } },
          { key: "attempt", label: "Percobaan", numeric: true, render: function (v, r) { return num(v) + "/" + num(r.max_attempts); } },
          { key: "error", label: "Galat terakhir", render: function (v) { return v ? h("span", { className: "cn-err" }, v) : h("span", { className: "cn-faint" }, "—"); } },
          { key: "created_at", label: "Waktu", render: function (v, r) { var w = r.state === "available" || r.state === "retryable" ? r.scheduled_at : r.finished_at || v; return h("span", { className: "cn-cell-title" }, h("b", { className: "cn-nowrap", title: dt(w) }, rel(w)), h("small", null, r.state === "available" || r.state === "retryable" ? "jadwal" : r.finished_at ? "selesai" : "dibuat")); } }] }),
      next ? h("div", { className: "cn-more" }, h(R.Button, { disabled: more.loading, onClick: function () { setPages(pages.concat([next])); } }, more.loading ? "Memuat…" : "Muat lebih banyak")) : null);
    return h(React.Fragment, null, head, h("div", { className: "rk-shell-content" }, body),
      open ? h(JobDetail, { key: open, ctx: ctx, id: open, onClose: function () { ctx.nav("/jobs"); }, onChanged: function () { first.reload(); more.reload(); } }) : null);
  }
  function JobDetail(p) {
    var ctx = p.ctx, j = useLoad(function () { return api.job(p.id); }, [p.id, Math.floor(ctx.live.length / 3)]);
    var bs = useState(false), busy = bs[0], setBusy = bs[1], dg = useState(false), dlg = dg[0], setDlg = dg[1];
    var owner = ((ctx.me || {}).roles || []).indexOf("owner") >= 0;
    function replay() {
      setDlg(false); setBusy(true);
      api.replayJob(p.id).then(function (r) { setBusy(false); ctx.toast("ok", "Job diulang", "Job baru #" + r.id + " sudah di antrean."); p.onChanged(); ctx.nav("/jobs/" + r.id); },
        function (e) { setBusy(false); ctx.toast("bad", e.status === 403 ? "Tidak ada akses" : e.code === "job_not_dead" ? "Belum bisa diulang" : "Tidak berhasil", e.message); });
    }
    var d = j.data;
    var content = j.error ? h(R.DrawerSection, null, h(ErrorBox, { error: j.error, onRetry: j.reload })) : !d ? h(R.DrawerSection, null, h(Loading)) : h(React.Fragment, null,
      d.state === "discarded" ? h(R.DrawerSection, null, h(R.Alert, { tone: "bad", title: "Job ini gagal permanen (dead letter)",
        actions: h(R.Button, { size: "sm", variant: "primary", icon: "refresh", disabled: busy || !owner, onClick: function () { setDlg(true); } }, "Ulangi job") },
        owner ? "Perbaiki penyebabnya dulu (misalnya kunci konektor), lalu ulangi. Job lama tetap tersimpan sebagai catatan." : "Hanya pemilik atau peran yang diberi izin connector_auth yang bisa mengulang job.")) : null,
      h(R.DrawerSection, { title: "Ringkasan" },
        h(R.Descriptions, { column: 2, items: [["Status", jobLoz(d.state)], ["Jenis", mono(d.kind)], ["Antrean", mono(d.queue || "default")], ["Percobaan", num(d.attempt) + " dari " + num(d.max_attempts)],
          ["Dibuat", dt(d.created_at)], ["Dijadwalkan", dt(d.scheduled_at)], ["Terakhir dicoba", dt(d.attempted_at)], ["Selesai", dt(d.finished_at)],
          ["Request id", d.request_id ? mono(d.request_id) : "Dibuat kernel atau penjadwal"], ["Ulangan dari", d.replay_of ? h(R.Button, { size: "sm", variant: "quiet", onClick: function () { ctx.nav("/jobs/" + d.replay_of); } }, "Job #" + d.replay_of) : "—"]] }),
        d.request_id && owner ? h("div", { className: "cn-hook-acts", style: { marginTop: "12px" } },
          h(R.Button, { size: "sm", variant: "quiet", icon: "warning", onClick: function () { location.hash = "#/errors?request_id=" + encodeURIComponent(d.request_id); } }, "Galat dari request ini")) : null),
      h(R.DrawerSection, { title: "Percobaan yang gagal" },
        (d.errors || []).length ? h("ol", { className: "cn-attempts" }, d.errors.slice().reverse().map(function (e, i) {
          return h("li", { key: i }, h("div", { className: "cn-cell-title" }, h("b", null, "Percobaan " + (e.attempt || "?")), h("small", null, e.at ? dt(e.at) + " · " + rel(e.at) : "")), h("p", { className: "cn-err" }, e.error));
        })) : h("p", { className: "cn-empty-line" }, "Belum ada percobaan yang gagal.")),
      h(R.DrawerSection, { title: "Argumen" }, h(CodeView, { text: JSON.stringify(d.args || {}, null, 2), label: "Argumen job " + d.id, maxHeight: "240px" })),
      d.result != null ? h(R.DrawerSection, { title: "Hasil" }, h(CodeView, { text: JSON.stringify(d.result, null, 2), label: "Hasil job " + d.id, maxHeight: "240px" })) : null);
    return h(R.Drawer, { title: d ? d.kind : "Job", subtitle: "Job #" + p.id, icon: "time", wide: true, onClose: p.onClose, headerActions: d ? jobLoz(d.state) : null }, content,
      dlg ? h(R.Dialog, { variant: "confirm", icon: "refresh", title: "Ulangi job #" + p.id + "?", confirmLabel: "Ulangi", cancelLabel: "Batal", onClose: function () { setDlg(false); }, onConfirm: replay },
        "Job baru dibuat dengan argumen yang sama. Panggilan konektor dikirim lagi dengan kunci yang berlaku sekarang, jadi pastikan pembayaran atau pesan tidak terkirim dua kali.") : null);
  }

  /* ================================================================ Sampah (contract 0104) */
  /** Deleted records waiting in the restore bin, newest first. Restore and purge happen in the app, where the record's
   *  fields and the person's permissions are at hand: a row opens /app/#/sampah/<model>/<uid>. */
  function TrashScreen(ctx) {
    var t = useLoad(function () { return api.trash({ limit: 100 }); }, [ctx.csRev]);
    var page = t.data || {}, rows = (page.data || []).map(function (x) { return Object.assign({}, x, { id: x.id }); });
    function open(r) {
      if (api.mode === "demo") { ctx.toast("info", "Mode demo", "Pulihkan atau hapus permanen dari aplikasi yang tersambung ke kernel."); return; }
      window.open((api.baseUrl || "") + "/app/#/sampah/" + encodeURIComponent(r.model) + "/" + encodeURIComponent(r.uid), "_blank", "noopener");
    }
    return h(React.Fragment, null,
      h(R.PageHeader, { title: "Sampah", breadcrumb: ["Rangka Console", "Lapis 4 · Organisasi", "Sampah"], onNavigate: function () {},
        subtitle: "Record yang dihapus, disimpan " + num(page.retention_days || 30) + " hari sebelum terhapus permanen. Pulihkan atau hapus permanen dari aplikasi.",
        extra: [h(R.Button, { key: "r", icon: "refresh", onClick: t.reload }, "Muat ulang")] }),
      h("div", { className: "rk-shell-content" },
        t.error ? h(ErrorBox, { error: t.error, onRetry: t.reload }) :
        h(R.Table, { key: "tr" + rows.length, card: false, loading: t.loading && !t.data, loadingRows: 6, searchPlaceholder: "Cari di Sampah…", emptyText: "Sampah kosong",
          rows: rows, onOpen: open,
          columns: [{ key: "deleted_at", label: "Dihapus", render: function (v) { return h("span", { className: "cn-cell-title" }, h("b", { className: "cn-nowrap" }, dt(v)), h("small", null, rel(v))); } },
            { key: "name", label: "Data", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", null, r.title || v), h("small", null, (r.model_label || r.model) + " · " + v)); } },
            { key: "deleted_by", label: "Oleh", render: function (v) { return /@/.test(v) ? h("span", { className: "cn-person" }, h(R.Avatar, { name: v, size: 20 }), v) : h(R.Lozenge, { tone: "default" }, v); } },
            { key: "purge_at", label: "Terhapus permanen", render: function (v) { return h("span", { className: "cn-nowrap" }, dt(v)); } },
            { key: "attachments", label: "Lampiran", render: function (v) { return v ? num(v) : "–"; } }] })));
  }
  /* ================================================================ login (kernel mode, no session) */
  function Login(p) {
    var es = useState("ceo@saga.co.id"), email = es[0], setEmail = es[1], ps = useState(""), pw = ps[0], setPw = ps[1], er = useState(null), err = er[0], setErr = er[1], bs = useState(false), busy = bs[0], setBusy = bs[1];
    function go(e) { if (e) e.preventDefault(); setBusy(true); setErr(null); api.login(email, pw).then(function () { setBusy(false); p.onDone(); }, function (x) { setBusy(false); setErr(x.status === 401 ? "Email atau kata sandi salah" : x.message); }); }
    return h("div", { className: "cn-login" }, h(R.AuthLayout, { chip: "Rangka Console", title: "Masuk ke Console",
      subtitle: "Kernel di " + (api.baseUrl || location.origin) + " meminta sesi.",
      brand: { title: "Semua lapisan, satu panel.", text: "Lihat aplikasi, change set, konektor dan audit di kernel ini." },
      footer: [h("a", { key: "demo", href: "?demo=1" }, "Buka mode demo tanpa kernel")] },
      h("form", { onSubmit: go, className: "cn-login-form" },
        err ? h(R.Alert, { tone: "bad", title: err }) : null,
        h(R.Field, { label: "Email", type: "email", value: email, onChange: function (e) { setEmail(e.target.value); }, autoComplete: "username" }),
        h(R.Field, { label: "Kata sandi", type: "password", value: pw, onChange: function (e) { setPw(e.target.value); }, autoComplete: "current-password" }),
        h(R.Button, { variant: "primary", type: "submit", loading: busy, size: "lg" }, "Masuk"))));
  }

  /* ================================================================ app shell */
  // Light unless the person picked a mode. The old key also held the "system" default written on every load, so it
  // is dropped rather than read.
  var THEME_KEY = "rk.console.theme";
  function readTheme() {
    try { localStorage.removeItem("rk-console-theme"); var t = localStorage.getItem(THEME_KEY); return t === "dark" || t === "system" ? t : "light"; } catch (e) { return "light"; }
  }
  function pickTheme(setTheme, t) { setTheme(t); try { localStorage.setItem(THEME_KEY, t); } catch (e) {} }
  var COLLAPSE_KEY = "rk.console.sidebar.collapsed", PHONE = "(max-width: 767px)"; // tokens.json breakpoint
  function readCollapsed() { try { return localStorage.getItem(COLLAPSE_KEY) === "1"; } catch (e) { return false; } }
  function writeCollapsed(on) { try { localStorage.setItem(COLLAPSE_KEY, on ? "1" : "0"); } catch (e) {} }
  function isPhone() { return !!(window.matchMedia && window.matchMedia(PHONE).matches); }
  /** Below 768px the sidebar is a drawer behind the 48px bar: no collapse there. */
  function usePhone() {
    var ps = useState(isPhone()), phone = ps[0], setPhone = ps[1];
    useEffect(function () {
      if (!window.matchMedia) return undefined;
      var mq = window.matchMedia(PHONE), on = function () { setPhone(mq.matches); };
      if (mq.addEventListener) mq.addEventListener("change", on); else mq.addListener(on);
      return function () { if (mq.removeEventListener) mq.removeEventListener("change", on); else mq.removeListener(on); };
    }, []);
    return phone;
  }
  /** R.Menu under the sidebar's switcher (p.at: its rect); closes on a pick, a click outside it or Escape. */
  function SwitcherMenu(p) {
    var ref = useRef(null);
    useEffect(function () {
      function down(e) {
        if (ref.current && ref.current.contains(e.target)) return;
        if (e.target.closest && e.target.closest(".rk-side-switch")) return; // the switcher toggles it itself
        p.onClose();
      }
      function key(e) { if (e.key === "Escape") p.onClose(); }
      document.addEventListener("mousedown", down);
      document.addEventListener("keydown", key);
      return function () { document.removeEventListener("mousedown", down); document.removeEventListener("keydown", key); };
    }, []);
    var top = Math.round(p.at.bottom + 4), left = Math.max(8, Math.round(p.at.left));
    return h("div", { ref: ref, className: "cn-switch-menu" },
      h(R.Menu, { float: true, items: p.items, onClose: p.onClose,
        style: { top: top + "px", left: left + "px", maxHeight: "calc(100vh - " + (top + 8) + "px)", overflowY: "auto" } }));
  }
  function App(p) {
    var rs = useState(parseRoute()), route = rs[0], setRoute = rs[1];
    var ms = useState(null), meta = ms[0], setMeta = ms[1], ss = useState(null), status = ss[0], setStatus = ss[1], es = useState(null), err = es[0], setErr = es[1];
    var mes = useState(null), me = mes[0], setMe = mes[1], cl = useState([]), csList = cl[0], setCsList = cl[1], cr = useState(0), csRev = cr[0], setCsRev = cr[1];
    var ts = useState(readTheme()), theme = ts[0], setTheme = ts[1], ks = useState(false), cmd = ks[0], setCmd = ks[1], nv = useState(false), navOpen = nv[0], setNavOpen = nv[1];
    var tt = useState([]), toasts = tt[0], setToasts = tt[1], lv = useState([]), live = lv[0], setLive = lv[1], po = useState(false), propose = po[0], setPropose = po[1];
    var cls = useState(readCollapsed()), collapsed = cls[0], setCollapsed = cls[1], sms = useState(null), switchAt = sms[0], setSwitchAt = sms[1]; // the switcher's rect while its menu is open
    var phone = usePhone();
    // tablet portrait (768-1023): the sidebar is the icon rail; unfolding it floats the full sidebar over the page
    var rail = (R.useBreakpoint ? R.useBreakpoint() : "desktop") === "tablet-portrait";
    var ros = useState(false), railOpen = ros[0], setRailOpen = ros[1];
    var mq = useState(window.matchMedia ? window.matchMedia("(prefers-color-scheme: dark)").matches : false), sysDark = mq[0], setSysDark = mq[1];
    var demo = api.mode === "demo";
    var aiRef = useRef(null);

    function toast(tone, title, body) { var id = Date.now() + Math.random(); setToasts(function (t) { return t.concat([{ id: id, tone: tone, title: title, body: body }]).slice(-3); }); setTimeout(function () { setToasts(function (t) { return t.filter(function (x) { return x.id !== id; }); }); }, 5000); }
    function nav(path) { location.hash = "#" + path; setNavOpen(false); }
    function loadMeta() { return api.meta().then(setMeta, setErr); }
    function loadStatus() { return api.status().then(setStatus, function (e) { setStatus(function (s) { return s || {}; }); toast("bad", "Status sistem tidak bisa dimuat", e.message); }); }
    function loadCs() { return api.changesets().then(setCsList, function () {}); }
    function loadMe() { return api.me().then(setMe, function () { setMe({ roles: [] }); }); }
    useEffect(function () { loadMeta(); loadStatus(); loadCs(); loadMe(); }, []);
    useEffect(function () { function f() { setRoute(parseRoute()); window.scrollTo(0, 0); var m = document.querySelector(".cn-main"); if (m) m.scrollTop = 0; } window.addEventListener("hashchange", f); return function () { window.removeEventListener("hashchange", f); }; }, []);
    useEffect(function () { var t = setInterval(loadStatus, 15000); return function () { clearInterval(t); }; }, []);
    useEffect(function () {
      return api.subscribe(function (ev) {
        if (ev.event === "session") { loadMe(); return; }
        var d = ev.data || {}, text = ev.event === "record" ? d.model + "/" + d.name + " " + d.op : ev.event === "job" ? d.kind + " → " + d.state : ev.event === "changeset" ? d.id + " → " + d.status : JSON.stringify(d);
        setLive(function (l) { return [{ id: ev.at + Math.random(), event: ev.event, text: text, at: ev.at }].concat(l).slice(0, 30); });
        if (ev.event === "changeset") { loadCs(); setCsRev(function (x) { return x + 1; }); }
        if (ev.event === "job") loadStatus();
      });
    }, []);
    useEffect(function () { function k(e) { if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") { e.preventDefault(); setSwitchAt(null); setNavOpen(false); setCmd(true); } } document.addEventListener("keydown", k); return function () { document.removeEventListener("keydown", k); }; }, []);
    useEffect(function () {
      if (theme === "system") document.documentElement.removeAttribute("data-theme"); else document.documentElement.setAttribute("data-theme", theme);
    }, [theme]);
    useEffect(function () { if (!window.matchMedia) return; var m = window.matchMedia("(prefers-color-scheme: dark)"), f = function () { setSysDark(m.matches); }; if (m.addEventListener) m.addEventListener("change", f); return function () { if (m.removeEventListener) m.removeEventListener("change", f); }; }, []);

    if (err) return h("div", { className: "cn-fatal" }, h(ErrorBox, { title: "Metadata tidak bisa dimuat", error: err, onRetry: function () { setErr(null); loadMeta(); } }));
    if (!meta || !status) return h("div", { className: "cn-splash" }, h(R.Spinner, { size: "lg", label: "Memuat Console" }), h("span", null, "Memuat Rangka Console…"));

    var pending = csList.filter(function (c) { return ["proposed", "validated", "previewed", "approved"].indexOf(c.status) >= 0; }).length;
    // Ringkasan, Change set and Audit log are pinned above the layer groups
    var pinned = [], groups = [];
    SCREENS.forEach(function (s) {
      var errOpen = (capGet(status, "observability") || {}).errors_open; // contract 0131 §5
      var it = { id: s.id, label: s.label, icon: s.icon, count: s.id === "changesets" ? pending || null : s.id === "errors" ? errOpen || null : null };
      if (PINNED.indexOf(s.id) >= 0) { pinned.push(it); return; }
      var g = groups.filter(function (x) { return x.label === s.group; })[0]; if (!g) groups.push(g = { label: s.group, items: [] });
      g.items.push(it);
    });
    var isDark = theme === "dark" || (theme === "system" && sysDark);
    var ctx = { route: route, meta: meta, status: status, me: me, csList: csList, csRev: csRev, live: live, nav: nav, toast: toast, isDark: isDark,
      reloadAll: function () { loadMeta(); loadStatus(); loadCs(); setCsRev(csRev + 1); toast("info", "Dimuat ulang", demo ? "Data demo" : "Dari kernel"); },
      reloadMeta: loadMeta, csChanged: function () { loadCs(); setCsRev(function (x) { return x + 1; }); loadStatus(); }, openPropose: function (path) { setPropose(typeof path === "string" ? path : true); } };
    var screen = route.screen, body;
    if (screen === "system") body = h(SystemScreen, ctx);
    else if (screen === "connectors") body = h(ConnectorsScreen, ctx);
    else if (screen === "mappings") body = h(MappingsScreen, ctx);
    else if (screen === "webhooks") body = h(WebhooksScreen, ctx);
    else if (screen === "orgs") body = h(OrgsScreen, ctx);
    else if (screen === "sso") body = h(SSOScreen, ctx);
    else if (screen === "apps") body = h(AppsScreen, ctx);
    else if (screen === "processes") body = h(ProcessesScreen, ctx);
    else if (screen === "catalogue") body = h(CatalogueScreen, ctx);
    else if (screen === "packages") body = h(PackagesScreen, ctx);
    else if (screen === "scripts") body = h(ScriptsScreen, ctx);
    else if (screen === "appearance") body = h(AppearanceScreen, ctx);
    else if (screen === "changesets") body = h(ChangesetList, ctx);
    else if (screen === "audit") body = h(AuditScreen, ctx);
    else if (screen === "jobs") body = h(JobsScreen, ctx);
    else if (screen === "errors") body = h(ErrorsScreen, ctx);
    else if (screen === "profiler" && ProfilerScreen) body = h(ProfilerScreen, ctx);
    else if (screen === "sampah") body = h(TrashScreen, ctx);
    else body = h(Overview, ctx);

    var cmdGroups = [
      { label: "Layar", items: SCREENS.concat([SUB_SCREENS.mappings]).map(function (s) { return { label: s.label, icon: s.icon, sub: s.group, onSelect: function () { nav("/" + s.id); } }; }).concat([{ label: "Sumber system.rk", icon: "invoice", sub: "Lapis 2", onSelect: function () { nav("/system/source"); } }, { label: "Usulkan perubahan", icon: "add", sub: "Change set baru", onSelect: function () { setPropose(true); } }]) },
      { label: "Model", items: Object.keys(meta.models || {}).map(function (m) { return { label: L(meta.models[m].label) || m, icon: meta.models[m].icon || "invoice", sub: meta.models[m].app + " · " + m, onSelect: function () { nav("/apps/model/" + m); } }; }) },
      { label: "Dasbor dan flow", items: Object.keys(meta.dashboards || {}).map(function (d) { return { label: L(meta.dashboards[d].label) || d, icon: "dashboard", sub: "Dasbor · " + d, onSelect: function () { nav("/apps/dashboard/" + d); } }; })
        .concat(Object.keys(meta.flows || {}).map(function (f) { return { label: L(meta.flows[f].label) || f, icon: "time", sub: "Flow · " + f, onSelect: function () { nav("/apps/flow/" + f); } }; })) },
      { label: "Change set", items: csList.map(function (c) { return { label: c.title, icon: "amend", sub: c.id + " · " + (CS_STATUS[c.status] || [0, c.status])[1], onSelect: function () { nav("/changesets/" + c.id); } }; }) }];
    var role = me && me.roles && me.roles[0];

    /* Zafdoz: only on a kernel that reports meta.features.ai (never in demo mode) */
    var aiKey = window.RangkaApp && window.RangkaApp.consoleAiStorageKey ? window.RangkaApp.consoleAiStorageKey(me && me.email) : null; // one per person
    var aiOn = !demo && !!(meta.features && meta.features.ai === true && aiApi && window.RangkaApp && window.RangkaApp.AssistantRoot && aiKey);
    function askRaka(q) { setNavOpen(false); if (aiRef.current) aiRef.current.ask(q); }
    /** "Halaman ini": the Console screen, and the model when a model page is open. */
    function aiPage() {
      var r = parseRoute(), ctx = { route: "#/" + [r.screen].concat(r.parts).map(encodeURIComponent).join("/"), title: screenOf(r.screen).label };
      if (r.screen === "apps" && r.parts[0] === "model" && r.parts[1]) { ctx.model = r.parts[1]; ctx.title += " · " + r.parts[1]; }
      return ctx;
    }
    if (aiOn) cmdGroups.push({ label: "Tanya Zafdoz", filter: false, items: [{ label: "Tanya Zafdoz", icon: "spark", sub: "AI", ai: true }] });

    function help() { toast("info", "Bantuan", "Console membaca /api/v1 sesuai CONTRACTS.md. Tekan ⌘K untuk lompat ke layar mana pun."); }
    function openCmd() { setSwitchAt(null); setNavOpen(false); setCmd(true); }
    function toggleCollapsed() { if (rail) { setRailOpen(!railOpen); return; } var on = !collapsed; setCollapsed(on); writeCollapsed(on); }
    function logout() {
      if (window.RangkaApp && window.RangkaApp.clearAiStorage) window.RangkaApp.clearAiStorage(); // Zafdoz's history leaves with the person
      api.logout().then(function () {
        toast("info", "Keluar", demo ? "Mode demo tidak punya sesi." : "Sesi diakhiri.");
        if (!demo) location.reload();
      });
    }
    /** The switcher's menu: propose a change, theme, help and the account (Console has no org switch). */
    function switcherItems() {
      return [{ label: "Usulkan perubahan", icon: "add", onSelect: function () { setNavOpen(false); setPropose(true); } }, "-", { heading: "Tema" }].concat(
        [["light", "sun", "Terang"], ["dark", "moon", "Gelap"], ["system", "palette", "Ikuti sistem"]].map(function (t) {
          return { label: t[2], icon: t[1], checked: theme === t[0], onSelect: function () { pickTheme(setTheme, t[0]); } };
        }), ["-", { label: "Bantuan", icon: "help", onSelect: help }, "-", { heading: (me && (me.name || me.email)) || "Akun" },
        { label: "Profil", icon: "user", onSelect: function () { toast("info", "Belum ada di Console v0", "Profil dan keamanan akun ada di Rangka ID."); } },
        { label: "Keluar", icon: "logout", onSelect: logout }]);
    }
    var narrow = !phone && (rail ? !railOpen : collapsed), floating = rail && railOpen;
    var mode = h("span", { className: "cn-mode", title: demo ? "Data demo dari demo-data.js: " + api.modeReason : "Terhubung ke kernel " + api.modeReason },
      h(R.Lozenge, { tone: demo ? "new" : "ok", bold: demo }, demo ? "Mode demo" : "Terhubung"));
    var askBtn = !aiOn ? null : narrow ? h(R.IconButton, { icon: "spark", label: "Tanya Zafdoz", className: "cn-ask-icon", onClick: function () { askRaka(); } })
      : h(R.Button, { variant: "quiet", icon: "spark", className: "cn-ask", onClick: function () { askRaka(); } }, "Tanya Zafdoz");
    var footer = narrow
      ? h(React.Fragment, null, askBtn, me ? h("span", { title: (me.name || "") + (demo ? " · Mode demo" : ""), role: "img", "aria-label": me.name || "Akun" }, h(R.Avatar, { name: me.name || "?", size: 28, presence: "online" })) : null)
      : h("div", { className: "cn-side-foot" }, askBtn,
          demo ? h("div", { className: "cn-demo-note" }, mode, h("span", null, "Data dari file .rk asli; status disimulasikan. " + (api.modeReason === "?demo=1" ? "Dibuka dengan ?demo=1." : "Kernel tidak terjangkau: " + api.modeReason + ".")),
            h("label", null, "Masuk sebagai"), h(R.Segmented, { label: "Peran demo", value: role || "owner", options: [{ value: "owner", label: "Pemilik" }, { value: "sales_manager", label: "Manajer sales" }],
              onChange: function (v) { api.setDemoRole(v); toast("info", "Peran demo: " + (ROLE_LABEL[v] || v), v === "owner" ? "Bisa menyetujui semua risiko." : "Tidak bisa menyetujui risiko tinggi."); } }))
            : h("div", { className: "cn-demo-note ok" }, mode, h("span", null, api.modeReason)),
          me ? h("div", { className: "rk-side-foot" }, h(R.Avatar, { name: me.name || "?", size: 28, presence: "online" }), h("span", { className: "g" }, h("b", null, me.name), h("small", null, (me.roles || []).map(function (r) { return ROLE_LABEL[r] || r; }).join(", ")))) : null);

    return h("div", { className: cx("rk-shell cn-shell", navOpen && "cn-nav-open") },
      h(R.Sidebar, {
        switcher: { title: "Rangka Console", subtitle: [status.site || meta.site, status.version].filter(Boolean).join(" · ") || undefined,
          mark: h("span", { className: "tile", style: { background: "var(--brand)" } }, h(R.Icon, { name: "settings" })),
          onClick: function (e) { var r = e.currentTarget.getBoundingClientRect(); setSwitchAt(switchAt ? null : { left: r.left, bottom: r.bottom }); } },
        search: { label: "Cari", onOpen: openCmd },
        pinned: pinned, groups: groups, current: (SUB_SCREENS[screen] || {}).parent || screen, onNavigate: function (id) { setRailOpen(false); nav("/" + id); },
        collapsed: narrow, float: floating, onToggleCollapse: phone ? undefined : toggleCollapsed, footer: footer }),
      navOpen ? h("div", { className: "cn-nav-scrim", onClick: function () { setNavOpen(false); } }) : null,
      floating ? h("div", { className: "cn-rail-scrim", onClick: function () { setRailOpen(false); } }) : null,
      h("div", { className: "rk-shell-main" },
        h("header", { className: "cn-mhead" }, // phone only: the sidebar opens as a drawer
          h(R.IconButton, { icon: "menu", label: "Buka navigasi", className: "cn-menu-btn", "aria-expanded": navOpen, onClick: function () { setNavOpen(!navOpen); } }),
          h("b", { className: "cn-mhead-t" }, "Rangka Console"),
          h(R.IconButton, { icon: "search", label: "Cari", onClick: openCmd })),
        h("main", { className: "cn-main", key: screen + "/" + route.parts.join("/") }, body)),
      switchAt ? h(SwitcherMenu, { at: switchAt, items: switcherItems(), onClose: function () { setSwitchAt(null); } }) : null,
      cmd ? h(R.CommandMenu, { groups: cmdGroups, ask: false, placeholder: "Cari layar, model, dasbor, flow atau change set…", onClose: function () { setCmd(false); },
        onSelect: function (it, q) { if (it.ai) askRaka(q); } }) : null,
      aiOn ? h(window.RangkaApp.AssistantRoot, { key: aiKey, api: aiApi, storageKey: aiKey, getContext: aiPage, navigate: function (hash) { location.hash = hash; },
        onPreview: function (id) { nav("/changesets/" + encodeURIComponent(id)); }, onOpenUbah: function (id) { nav("/changesets/" + encodeURIComponent(id)); },
        blocked: function () { return false; }, control: aiRef }) : null,
      propose ? h(ProposeDialog, Object.assign({}, ctx, { initialPath: typeof propose === "string" ? propose : "", onClose: function () { setPropose(false); } })) : null,
      h(R.Toaster, { float: true }, toasts.map(function (t) { return h(R.Toast, { key: t.id, tone: t.tone, title: t.title, onClose: function () { setToasts(function (x) { return x.filter(function (y) { return y.id !== t.id; }); }); } }, t.body); })));
  }

  function Root() {
    var cs = useState(null), conn = cs[0], setConn = cs[1], as = useState(null), authed = as[0], setAuthed = as[1];
    useEffect(function () { api.connect().then(function (c) { setConn(c); setAuthed(c.mode === "demo" || c.auth !== false); }); }, []);
    if (!conn) return h("div", { className: "cn-splash" }, h(R.Spinner, { size: "lg", label: "Menghubungi kernel" }), h("span", null, "Menghubungi kernel…"));
    if (!authed) return h(Login, { onDone: function () { setAuthed(true); } });
    return h(App);
  }

  window.RangkaConsole = { api: api, tierEnvRows: tierEnvRows };
  ReactDOM.createRoot(document.getElementById("rk-app")).render(h(Root));
})();
