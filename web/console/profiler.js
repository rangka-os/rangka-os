/* Rangka Console: Profil permintaan, the request profiler (contract 0155).
 *
 * An owner records the organisation's requests for a few minutes and reads them back: the routes, the SQL statements
 * that took the most time, and each request with its statements. Values are never recorded: the kernel stores the
 * statement text with every literal taken out.
 *
 * console.js calls RangkaConsoleProfiler.screen(deps) with its helpers and mounts the returned component on #/profiler.
 * The pure helpers below are exported for test/profiler.test.js. */
(function () {
  "use strict";

  function dec(x, n) { return x.toFixed(n).replace(".", ","); }

  /** A duration in milliseconds, Indonesian style: "0,42 ms", "4,2 ms", "412 ms", "1,23 dtk". */
  function fmtMs(ms) {
    if (ms == null || isNaN(ms)) return "—";
    ms = Number(ms);
    if (ms >= 1000) return dec(ms / 1000, 2) + " dtk";
    if (ms >= 100) return Math.round(ms) + " ms";
    if (ms >= 10) return dec(ms, 1).replace(/,0$/, "") + " ms";
    return dec(ms, 2) + " ms";
  }

  /** The statements of one request grouped by text, most total time first: {sql, count, total, max, seqs}. A text that
   *  ran many times in one request is the N+1 sign. */
  function groupStatements(stmts) {
    var by = {}, order = [];
    (stmts || []).forEach(function (s) {
      var g = by[s.sql];
      if (!g) { g = by[s.sql] = { sql: s.sql, count: 0, total: 0, max: 0, seqs: [] }; order.push(g); }
      g.count++; g.total += s.ms || 0; g.max = Math.max(g.max, s.ms || 0); g.seqs.push(s.seq);
    });
    order.forEach(function (g) { g.total = Math.round(g.total * 1000) / 1000; });
    return order.sort(function (a, b) { return b.total - a.total || b.count - a.count; });
  }

  /** The share of a request's time spent in the database, 0 to 100. */
  function dbShare(r) {
    if (!r || !r.duration_ms) return 0;
    return Math.max(0, Math.min(100, Math.round((r.sql_ms || 0) / r.duration_ms * 100)));
  }

  /** The seq numbers of the n slowest statements (at least 1 ms), to mark them in the list. */
  function slowestSeqs(stmts, n) {
    var out = {};
    (stmts || []).slice().filter(function (s) { return (s.ms || 0) >= 1; }).sort(function (a, b) { return b.ms - a.ms; }).slice(0, n).forEach(function (s) { out[s.seq] = true; });
    return out;
  }

  /** "berakhir 14.30 (8 menit lagi)" for a running recording. */
  function endsText(endsAt, now) {
    var end = new Date(endsAt), left = Math.max(0, Math.round((end - (now || Date.now())) / 60000));
    var pad = function (x) { return (x < 10 ? "0" : "") + x; };
    return "berakhir " + pad(end.getHours()) + "." + pad(end.getMinutes()) + " (" + (left < 1 ? "kurang dari 1 menit lagi" : left + " menit lagi") + ")";
  }

  function lengthText(p) {
    var a = Date.parse(p.started_at), b = Date.parse(p.stopped_at || p.ends_at);
    var m = Math.max(0, Math.round((b - a) / 60000));
    return m < 1 ? "kurang dari 1 menit" : m + " menit";
  }

  var MINUTES = [5, 10, 15, 30];
  var SORTS = [{ value: "slowest", label: "Paling lambat" }, { value: "sql", label: "SQL terlama" }, { value: "newest", label: "Terbaru" }];

  function screen(d) {
    var h = d.h, R = d.R, useState = d.useState, useEffect = d.useEffect, useLoad = d.useLoad, api = d.api;
    var num = d.num, dt = d.dt, rel = d.rel, mono = d.mono, cx = d.cx, ErrorBox = d.ErrorBox, Loading = d.Loading;

    function statusLoz(code) {
      var tone = code >= 500 ? "bad" : code >= 400 ? "warn" : "ok";
      return h(R.Lozenge, { tone: tone }, String(code));
    }
    function stateLoz(p) {
      if (p.state === "running") return h(R.Lozenge, { tone: "info", bold: true }, "Merekam");
      return h(R.Lozenge, { tone: "default" }, p.stop_reason === "expired" ? "Selesai (waktu habis)" : "Dihentikan");
    }
    function sqlCell(sql) { return h("code", { className: "cn-mono cn-prof-sql" }, sql); }
    function owner403(err) {
      return err && err.status === 403 ? h(R.Alert, { tone: "warn", title: "Hanya pemilik usaha" },
        "Profil permintaan menunjukkan pernyataan SQL dan waktu setiap permintaan anggota, jadi hanya pemilik usaha yang bisa membukanya.") : null;
    }
    // while a recording runs, its numbers move: reload every 5 seconds
    function usePoll(on, fn) {
      useEffect(function () {
        if (!on) return undefined;
        var t = setInterval(fn, 5000);
        return function () { clearInterval(t); };
      }, [on]);
    }

    function StartCard(p) {
      var ms = useState(String((p.limits && p.limits.default_minutes) || 10)), minutes = ms[0], setMinutes = ms[1];
      var bs = useState(false), busy = bs[0], setBusy = bs[1];
      function start() {
        setBusy(true);
        api.startProfile(Number(minutes)).then(function (rec) {
          setBusy(false); p.ctx.toast("ok", "Mulai merekam", "Selama " + minutes + " menit. Buka layar yang lambat sekarang.");
          p.onStarted(rec);
        }, function (e) { setBusy(false); p.ctx.toast("bad", e.status === 409 ? "Sudah merekam" : "Tidak berhasil", e.message); p.onChanged(); });
      }
      return h(R.Card, { title: "Rekam permintaan" },
        h("p", { className: "cn-prof-lead" }, "Selama merekam, setiap permintaan anggota di organisasi ini dicatat: rute, status, lama, dan pernyataan SQL yang dijalankannya. Nilai data tidak pernah dicatat, hanya bentuk pernyataannya."),
        h("div", { className: "cn-prof-start" },
          h(R.NativeSelect, { label: "Lama merekam", value: minutes, onChange: function (e) { setMinutes(e.target.value); },
            options: MINUTES.map(function (m) { return { value: String(m), label: m + " menit" }; }) }),
          h(R.Button, { variant: "primary", icon: "time", disabled: busy, onClick: start }, busy ? "Memulai…" : "Mulai merekam")),
        h("p", { className: "cn-note" }, "Paling lama 30 menit dan 2.000 permintaan per rekaman. Rekaman disimpan 7 hari, paling banyak 10."));
    }

    function RunningCard(p) {
      var bs = useState(false), busy = bs[0], setBusy = bs[1], r = p.rec;
      function stop() {
        setBusy(true);
        api.stopProfile(r.id).then(function () { setBusy(false); p.ctx.toast("ok", "Rekaman dihentikan", num(r.requests) + " permintaan tercatat."); p.onChanged(); },
          function (e) { setBusy(false); p.ctx.toast("bad", "Tidak berhasil", e.message); });
      }
      return h(R.Alert, { tone: "info", title: "Sedang merekam · " + endsText(r.ends_at) },
        h("span", { role: "status" }, num(r.requests) + " permintaan tercatat sejauh ini. Buka layar yang terasa lambat, lalu lihat hasilnya di sini."),
        h("div", { className: "cn-hook-acts cn-prof-acts" },
          p.open ? null : h(R.Button, { size: "sm", variant: "primary", icon: "search", onClick: function () { p.ctx.nav("/profiler/" + r.id); } }, "Lihat hasil"),
          h(R.Button, { size: "sm", disabled: busy, onClick: stop }, busy ? "Menghentikan…" : "Hentikan")));
    }

    function ProfilerScreen(ctx) {
      var list = useLoad(function () { return api.profiles(); }, [ctx.csRev]);
      var data = list.data || {}, running = data.running;
      usePoll(!!running, list.reload);
      var openId = ctx.route.parts[0] || null;
      if (openId) return h(RecordingView, { key: openId, ctx: ctx, id: openId, rid: ctx.route.parts[1] || null, onChanged: list.reload });
      var head = h(R.PageHeader, { title: "Profil permintaan", breadcrumb: ["Rangka Console", "Lapis 0–2", "Profil permintaan"], onNavigate: function () {},
        subtitle: "Rekam permintaan organisasi ini selama beberapa menit untuk melihat kenapa sebuah layar lambat: berapa pernyataan SQL yang dijalankan dan mana yang paling lama.",
        extra: [h(R.Button, { key: "r", icon: "refresh", onClick: list.reload }, "Muat ulang")] });
      var body;
      if (owner403(list.error)) body = owner403(list.error);
      else if (list.error) body = h(ErrorBox, { error: list.error, onRetry: list.reload });
      else if (!list.data) body = h(Loading);
      else body = h(React.Fragment, null,
        running ? h(RunningCard, { ctx: ctx, rec: running, onChanged: list.reload }) : h(StartCard, { ctx: ctx, limits: data.limits, onChanged: list.reload, onStarted: function (rec) { list.reload(); ctx.nav("/profiler/" + rec.id); } }),
        h("h2", { className: "cn-prof-h" }, "Rekaman"),
        h(R.Table, { card: false, searchPlaceholder: "Cari rekaman…", emptyText: "Belum ada rekaman. Mulai merekam, lalu buka layar yang lambat.",
          rows: (data.data || []).map(function (p) { return Object.assign({}, p, { id: String(p.id) }); }), onOpen: function (r) { ctx.nav("/profiler/" + r.id); },
          columns: [{ key: "started_at", label: "Mulai", render: function (v, r) { return h("span", { className: "cn-cell-title" }, h("b", { className: "cn-nowrap" }, dt(v)), h("small", null, rel(v) + " · " + r.started_by)); } },
            { key: "state", label: "Status", render: function (v, r) { return stateLoz(r); } },
            { key: "ends_at", label: "Lama", render: function (v, r) { return r.state === "running" ? endsText(r.ends_at) : lengthText(r); } },
            { key: "requests", label: "Permintaan", numeric: true, render: function (v, r) { return num(v) + (r.dropped ? " (+" + num(r.dropped) + " tak disimpan)" : ""); } }] }));
      return h(React.Fragment, null, head, h("div", { className: "rk-shell-content" }, body));
    }

    function RecordingView(p) {
      var ctx = p.ctx;
      var rec = useLoad(function () { return api.profile(p.id); }, [p.id]);
      var ss = useState("slowest"), sort = ss[0], setSort = ss[1], rs = useState(""), route = rs[0], setRoute = rs[1];
      var reqs = useLoad(function () { return api.profileRequests(p.id, { sort: sort, route: route || undefined, limit: 200 }); }, [p.id, sort, route]);
      var ds = useState(false), dlg = ds[0], setDlg = ds[1];
      var r = rec.data, running = r && r.state === "running";
      usePoll(running, function () { rec.reload(); reqs.reload(); });
      function changed() { rec.reload(); reqs.reload(); p.onChanged(); }
      function remove() {
        setDlg(false);
        api.deleteProfile(p.id).then(function () { ctx.toast("ok", "Rekaman dihapus", ""); p.onChanged(); ctx.nav("/profiler"); },
          function (e) { ctx.toast("bad", "Tidak berhasil", e.message); });
      }
      var head = h(R.PageHeader, { title: "Rekaman #" + p.id, breadcrumb: ["Rangka Console", "Profil permintaan", "Rekaman #" + p.id], onNavigate: function () { ctx.nav("/profiler"); },
        subtitle: r ? "Dimulai " + dt(r.started_at) + " oleh " + r.started_by + " · " + num(r.requests) + " permintaan" : null,
        extra: [h(R.Button, { key: "b", onClick: function () { ctx.nav("/profiler"); } }, "Semua rekaman"),
          h(R.Button, { key: "r", icon: "refresh", onClick: changed }, "Muat ulang"),
          r && !running ? h(R.Button, { key: "d", icon: "delete", variant: "danger", onClick: function () { setDlg(true); } }, "Hapus") : null] });
      var body;
      if (owner403(rec.error)) body = owner403(rec.error);
      else if (rec.error) body = h(ErrorBox, { error: rec.error, onRetry: rec.reload });
      else if (!r) body = h(Loading);
      else {
        var routes = r.routes || [], stmts = r.statements || [], rows = (reqs.data && reqs.data.data) || [], total = (reqs.data && reqs.data.total) || 0;
        body = h(React.Fragment, null,
          running ? h(RunningCard, { ctx: ctx, rec: r, open: true, onChanged: changed }) : null,
          r.dropped ? h(R.Alert, { tone: "warn", title: num(r.dropped) + " permintaan tidak disimpan" }, "Batasnya 2.000 permintaan per rekaman. Rekam lebih singkat kalau ingin melihat semuanya.") : null,
          h(R.Card, { title: "Rute", extra: h("span", { className: "rk-card-sub" }, "Total waktu terbesar di atas") },
            routes.length ? h(R.Table, { card: false, searchPlaceholder: "Cari rute…", rows: routes.map(function (x, i) { return Object.assign({ id: String(i) }, x); }),
              onOpen: function (x) { setRoute(x.route); },
              columns: [{ key: "route", label: "Rute", render: function (v, x) { return h("span", { className: "cn-cell-title" }, h("b", null, mono(v)), x.errors ? h("small", { className: "cn-err" }, num(x.errors) + " gagal (5xx)") : null); } },
                { key: "count", label: "Jumlah", numeric: true, render: function (v) { return num(v); } },
                { key: "avg_ms", label: "Rata-rata", numeric: true, render: function (v) { return fmtMs(v); } },
                { key: "p95_ms", label: "p95", numeric: true, render: function (v) { return fmtMs(v); } },
                { key: "max_ms", label: "Terlama", numeric: true, render: function (v) { return fmtMs(v); } },
                { key: "avg_sql_count", label: "SQL per permintaan", numeric: true, render: function (v, x) { return h("span", { className: "cn-cell-title" }, h("b", null, String(v).replace(".", ",")), h("small", null, fmtMs(x.avg_sql_ms))); } }] })
              : h("p", { className: "cn-empty-line" }, running ? "Belum ada permintaan. Buka layar yang lambat di tab lain." : "Tidak ada permintaan yang tercatat.")),
          h(R.Card, { title: "Pernyataan SQL terberat", extra: h("span", { className: "rk-card-sub" }, "Dijumlah dari semua permintaan") },
            stmts.length ? h(R.Table, { card: false, searchPlaceholder: "Cari pernyataan…", rows: stmts.map(function (x, i) { return Object.assign({ id: String(i) }, x); }),
              columns: [{ key: "sql", label: "Pernyataan", render: function (v) { return sqlCell(v); } },
                { key: "count", label: "Dijalankan", numeric: true, render: function (v, x) { return h("span", { className: "cn-cell-title" }, h("b", null, num(v) + "×"), h("small", null, "di " + num(x.requests) + " permintaan")); } },
                { key: "total_ms", label: "Total", numeric: true, render: function (v) { return fmtMs(v); } },
                { key: "avg_ms", label: "Rata-rata", numeric: true, render: function (v) { return fmtMs(v); } },
                { key: "max_ms", label: "Terlama", numeric: true, render: function (v) { return fmtMs(v); } }] })
              : h("p", { className: "cn-empty-line" }, "Belum ada pernyataan.")),
          h(R.Card, { title: "Permintaan", extra: h("span", { className: "rk-card-sub" }, total > rows.length ? "Menampilkan " + num(rows.length) + " dari " + num(total) : num(total) + " permintaan") },
            h("div", { className: "cn-prof-filters" },
              h(R.Segmented, { label: "Urutkan", value: sort, options: SORTS, onChange: setSort }),
              h(R.NativeSelect, { label: "Rute", value: route, onChange: function (e) { setRoute(e.target.value); },
                options: [{ value: "", label: "Semua rute" }].concat(routes.map(function (x) { return { value: x.route, label: x.route }; }).filter(function (o, i, a) { return a.findIndex(function (y) { return y.value === o.value; }) === i; })) })),
            reqs.error ? h(ErrorBox, { error: reqs.error, onRetry: reqs.reload }) :
            h(R.Table, { key: sort + route, card: false, loading: reqs.loading && !reqs.data, loadingRows: 5, searchPlaceholder: "Saring di hasil…", emptyText: "Tidak ada permintaan dengan filter ini",
              rows: rows.map(function (x) { return Object.assign({}, x, { id: String(x.id) }); }), onOpen: function (x) { ctx.nav("/profiler/" + p.id + "/" + x.id); },
              columns: [{ key: "route", label: "Permintaan", render: function (v, x) { return h("span", { className: "cn-cell-title" }, h("b", null, mono(v)), h("small", null, dt(x.at) + " · " + (x.actor || "—"))); } },
                { key: "status", label: "Status", render: function (v) { return statusLoz(v); } },
                { key: "duration_ms", label: "Lama", numeric: true, render: function (v) { return h("b", null, fmtMs(v)); } },
                { key: "sql_count", label: "SQL", numeric: true, render: function (v, x) { return h("span", { className: "cn-cell-title" }, h("b", null, num(v) + "×"), h("small", null, fmtMs(x.sql_ms) + " · " + dbShare(x) + "%")); } }] })),
          h("p", { className: "cn-note" }, "Waktu SQL termasuk menunggu koneksi database. Nilai di dalam pernyataan diganti '?' sebelum disimpan; parameter ($1, $2, …) tidak pernah dicatat isinya."));
      }
      return h(React.Fragment, null, head, h("div", { className: "rk-shell-content" }, body),
        p.rid ? h(RequestDrawer, { key: p.rid, id: p.id, rid: p.rid, onClose: function () { ctx.nav("/profiler/" + p.id); } }) : null,
        dlg ? h(R.Dialog, { variant: "danger", icon: "warning", title: "Hapus rekaman ini?", confirmLabel: "Hapus", cancelLabel: "Batal", onClose: function () { setDlg(false); }, onConfirm: remove },
          "Rekaman #" + p.id + " dan " + num(r ? r.requests : 0) + " permintaannya dihapus. Tercatat di audit log.") : null);
    }

    function RequestDrawer(p) {
      var q = useLoad(function () { return api.profileRequest(p.id, p.rid); }, [p.id, p.rid]);
      var r = q.data, content;
      if (q.error) content = h(R.DrawerSection, null, h(ErrorBox, { error: q.error, onRetry: q.reload }));
      else if (!r) content = h(R.DrawerSection, null, h(Loading));
      else {
        var groups = groupStatements(r.statements), repeated = groups.filter(function (g) { return g.count > 1; }), slow = slowestSeqs(r.statements, 3);
        content = h(React.Fragment, null,
          h(R.DrawerSection, { title: "Ringkasan" },
            h(R.Descriptions, { column: 2, items: [["Rute", mono(r.route)], ["Status", statusLoz(r.status)], ["Lama", h("b", null, fmtMs(r.duration_ms))],
              ["Di database", fmtMs(r.sql_ms) + " (" + dbShare(r) + "%)"], ["Pernyataan SQL", num(r.sql_count) + (r.trimmed ? " (" + num(r.trimmed) + " tidak disimpan)" : "")],
              ["Waktu", dt(r.at)], ["Oleh", r.actor || "—"], ["Request id", r.request_id ? mono(r.request_id) : "—"]] }),
            h("div", { className: "cn-prof-bar", role: "img", "aria-label": "Di database " + dbShare(r) + "% dari waktu permintaan" },
              h("span", { style: { width: dbShare(r) + "%" } })),
            r.trimmed ? h("p", { className: "cn-note" }, "Permintaan ini menjalankan lebih dari 200 pernyataan; yang disimpan adalah 200 yang paling lama.") : null),
          repeated.length ? h(R.DrawerSection, { title: "Pernyataan berulang" },
            h("p", { className: "cn-prof-lead" }, "Pernyataan yang sama dijalankan berkali-kali dalam satu permintaan biasanya tanda data dibaca satu per satu (N+1). Membacanya sekaligus biasanya jauh lebih cepat."),
            h("ul", { className: "cn-prof-list" }, repeated.map(function (g) {
              return h("li", { key: g.sql }, h("span", { className: "cn-chips" }, h(R.Lozenge, { tone: g.count >= 10 ? "warn" : "default", bold: g.count >= 10 }, "dipanggil " + g.count + "×"),
                h("span", { className: "cn-muted" }, "total " + fmtMs(g.total) + " · terlama " + fmtMs(g.max))), sqlCell(g.sql));
            }))) : null,
          h(R.DrawerSection, { title: "Semua pernyataan (" + num((r.statements || []).length) + ")" },
            (r.statements || []).length ? h("ol", { className: "cn-prof-list cn-prof-stmts" }, r.statements.map(function (s) {
              return h("li", { key: s.seq, className: cx(slow[s.seq] && "slow") },
                h("span", { className: "cn-chips" }, h("b", null, "#" + s.seq), h("span", null, fmtMs(s.ms)), slow[s.seq] ? h(R.Lozenge, { tone: "warn" }, "terlama") : null,
                  s.error ? h(R.Lozenge, { tone: "bad" }, "gagal " + s.error) : null,
                  h("span", { className: "cn-muted" }, num(s.rows) + " baris" + (s.params ? " · " + s.params + " parameter" : ""))),
                sqlCell(s.sql));
            })) : h("p", { className: "cn-empty-line" }, "Permintaan ini tidak menjalankan SQL.")));
      }
      return h(R.Drawer, { title: r ? r.method + " " + r.route.replace(/^[A-Z]+ /, "") : "Permintaan", subtitle: r ? fmtMs(r.duration_ms) + " · " + num(r.sql_count) + " pernyataan SQL" : null,
        icon: "time", wide: true, onClose: p.onClose, headerActions: r ? statusLoz(r.status) : null }, content);
    }

    return ProfilerScreen;
  }

  window.RangkaConsoleProfiler = { screen: screen, fmtMs: fmtMs, groupStatements: groupStatements, dbShare: dbShare, slowestSeqs: slowestSeqs, endsText: endsText };
})();
