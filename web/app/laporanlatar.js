/* Rangka end-user app: background reports (contract 0154 §8).
 *
 * RangkaApp.BackgroundRun({ctx, report, params, offer}) is "Siapkan di latar" on a report page: it starts a run
 * (POST /api/v1/reports/{name}/runs), shows "Sedang disiapkan" while the job runs (polled every 2 s while the page is
 * open) and "Laporan siap" with "Buka hasil" when it is ready. offer is why the page suggests it ("truncated" when the
 * request path cut the rows, "timeout" when it ran out of time).
 *
 * RangkaApp.ReportRunPage({route}) is #/laporan-latar/<id>, a run's result: a query report's rows in pages of 200
 * with "Sebelumnya" and "Berikutnya", or a pivot's table; "Unduh" (Excel, CSV); a failed run says why; a stale one
 * (roles or outlets changed) offers "Jalankan ulang". RangkaApp.ReportRunsList({ctx}) lists the person's kept runs on
 * #/laporan ("Laporan di latar").
 *
 * Pure helpers (test/laporanlatar.test.js): runEnded, runStateLabel, runHash, runOffer, runPageInfo, runRestart.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};
  var POLL_MS = 2000;
  var PAGE = 200;

  function num(n) { return Math.round(Number(n) || 0).toString().replace(/\B(?=(\d{3})+(?!\d))/g, "."); }
  function two(n) { return (n < 10 ? "0" : "") + n; }

  /* ================================================================ pure helpers */

  /** Whether a run is ready or failed (no more polling). */
  function runEnded(run) { return !!run && (run.state === "ready" || run.state === "failed"); }

  /** The words and tone of a run's state: Sedang disiapkan, Siap, Gagal. */
  function runStateLabel(run) {
    var s = run && run.state;
    if (s === "ready") return { text: T("Siap"), tone: "ok" };
    if (s === "failed") return { text: T("Gagal"), tone: "bad" };
    return { text: T("Sedang disiapkan"), tone: "warn" };
  }

  /** #/laporan-latar/<id>. */
  function runHash(id) { return "#/laporan-latar/" + encodeURIComponent(id); }

  /** Why a report page offers a background run: "timeout" (report_timeout), "truncated" (rows cut at 10.000) or "". */
  function runOffer(res, err) {
    var code = err && (err.code || (err.body && err.body.error && err.body.error.code));
    if (code === "report_timeout") return "timeout";
    if (res && res.type !== "pivot" && res.truncated) return "truncated";
    return "";
  }

  /** "Baris 201–400 dari 1.000.000" and whether there is a previous and a next page, for a page at offset of total rows. */
  function runPageInfo(offset, shown, total) {
    var from = total ? offset + 1 : 0, to = offset + shown;
    return { text: T("Baris {from}–{to} dari {total}", { from: num(from), to: num(to), total: num(total) }), prev: offset > 0, next: to < total };
  }

  /** What "Jalankan ulang" starts for a run: {kind: "report", name, o} or {kind: "pivot", model, o}, from its params. */
  function runRestart(run) {
    var p = (run && run.params) || {};
    if (run && run.source === "pivot") {
      return { kind: "pivot", model: run.name, o: { rows: p.rows || [], cols: p.cols || [], values: p.values || [], filter: p.filter || "", q: p.q || "", assignedTo: p.assigned_to || "" } };
    }
    return { kind: "report", name: run && run.name, o: { params: p.params || {}, filter: p.filter || "", q: p.q || "" } };
  }

  /** A run's expiry in the person's words: "tersimpan sampai 17 Des 10.30". */
  function runKeptText(run) {
    var d = run && run.expires_at ? new Date(run.expires_at) : null;
    if (!d || isNaN(d.getTime())) return "";
    var months = ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"];
    return T("tersimpan sampai {time}", { time: d.getDate() + " " + months[d.getMonth()] + " " + two(d.getHours()) + "." + two(d.getMinutes()) });
  }

  RA.runEnded = runEnded;
  RA.runStateLabel = runStateLabel;
  RA.runHash = runHash;
  RA.runOffer = runOffer;
  RA.runPageInfo = runPageInfo;
  RA.runRestart = runRestart;
  RA.runKeptText = runKeptText;

  if (!global.React || !global.Rangka) return; // node tests load the helpers alone
  var React = global.React, R = global.Rangka, h = React.createElement;
  var useState = React.useState, useEffect = React.useEffect, useContext = React.useContext;

  function errText(e) { return (e && (e.message || (e.body && e.body.error && e.body.error.message))) || T("Coba lagi sebentar lagi."); }

  /** A run kept up to date: polled every POLL_MS until it ends. */
  function usePolledRun(api, initial) {
    var rs = useState(initial), run = rs[0], setRun = rs[1];
    useEffect(function () {
      if (!run || runEnded(run)) return undefined;
      var dead = false;
      var t = setTimeout(function () {
        api.reportRunGet(run.id).then(function (x) { if (!dead) setRun(x); }, function () { if (!dead) setRun(Object.assign({}, run)); });
      }, POLL_MS);
      return function () { dead = true; clearTimeout(t); };
    }, [run]);
    return [run, setRun];
  }

  /** Where a run stands, as a status line: Sedang disiapkan, Laporan siap with Buka hasil, or why it failed. */
  function RunStatus(p) {
    var run = p.run;
    if (run.state === "ready") {
      return h(R.Alert, { tone: "ok", title: T("Laporan siap"), actions: h(R.Button, { variant: "primary", onClick: function () { p.ctx.navigate(runHash(run.id)); } }, T("Buka hasil")) },
        T("{rows} baris", { rows: num(run.row_count) }) + (run.cached ? ", " + T("disiapkan sebelumnya") : "") + " · " + runKeptText(run) + ".");
    }
    if (run.state === "failed") return h(R.Alert, { tone: "bad", title: T("Laporan gagal disiapkan") }, (run.error && run.error.message) || T("Coba lagi sebentar lagi."));
    return h("div", { className: "ap-run-status", role: "status" }, h(R.Spinner, { size: "sm", label: "" }),
      h("span", null, h("b", null, T("Sedang disiapkan")), " · " + T("Kamu boleh meninggalkan halaman ini; ada notifikasi saat laporannya siap.")));
  }

  /** "Siapkan di latar" for a report and its parameters, and the run it started. */
  function BackgroundRun(p) {
    var ctx = p.ctx;
    var rp = usePolledRun(ctx.api, null), run = rp[0], setRun = rp[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var key = JSON.stringify(p.params || {});
    useEffect(function () { setRun(null); }, [p.report, key]);
    function start(fresh) {
      setBusy(true);
      ctx.api.reportRun(p.report, { params: p.params || {} }, fresh).then(function (x) { setBusy(false); setRun(x); }, function (e) {
        setBusy(false);
        ctx.toast("bad", T("Laporan tidak bisa disiapkan"), errText(e));
      });
    }
    var note = p.offer === "timeout" ? T("Laporan ini terlalu lama untuk ditampilkan langsung. Siapkan di latar: hasilnya lengkap dan tersimpan 24 jam.")
      : p.offer === "truncated" ? T("Yang tampil hanya 10.000 baris pertama. Siapkan di latar untuk semua baris, lalu unduh.") : "";
    return h("div", { className: "ap-run" },
      note && !run ? h("p", { className: "ap-run-note" }, note) : null,
      run ? h(RunStatus, { ctx: ctx, run: run }) : null,
      !run || run.state === "failed" ? h(R.Button, { variant: p.offer ? "primary" : "secondary", loading: busy, disabled: busy || !p.ready, onClick: function () { start(false); } }, T("Siapkan di latar"))
        : run.state === "ready" && run.cached ? h(R.Button, { variant: "secondary", loading: busy, disabled: busy, onClick: function () { start(true); } }, T("Siapkan ulang")) : null);
  }

  /** Download a run's whole result. */
  function RunDownload(p) {
    var bs = useState(""), busy = bs[0], setBusy = bs[1];
    function go(format, sep) {
      setBusy(format);
      p.ctx.api.exportReportRun(p.id, format, sep).then(function (r) {
        var href = URL.createObjectURL(r.blob), a = document.createElement("a");
        a.href = href;
        a.download = r.filename;
        document.body.appendChild(a);
        a.click();
        a.remove();
        setTimeout(function () { URL.revokeObjectURL(href); }, 1000);
      }, function (e) { p.ctx.toast("bad", T("Gagal mengunduh"), errText(e)); }).then(function () { setBusy(""); });
    }
    if (!RA.ToolMenu) return null;
    return h(RA.ToolMenu, { icon: "download", label: busy ? T("Mengunduh…") : T("Unduh"), items: function () {
      return [{ heading: T("Unduh sebagai") },
        { label: T("Excel (.xlsx)"), disabled: !!busy, onSelect: function () { go("xlsx"); } },
        { label: "CSV", disabled: !!busy, onSelect: function () { go("csv"); } },
        { label: "CSV untuk Excel Indonesia (;)", disabled: !!busy, onSelect: function () { go("csv", "semicolon"); } }];
    } });
  }

  /** #/laporan-latar/<id> */
  function ReportRunPage(p) {
    var ctx = useContext(RA.Ctx), api = ctx.api, id = p.route && p.route.id;
    var rp = usePolledRun(api, null), run = rp[0], setRun = rp[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var ps = useState(null), page = ps[0], setPage = ps[1];
    var pe = useState(null), pageErr = pe[0], setPageErr = pe[1];
    var os = useState(0), offset = os[0], setOffset = os[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    useEffect(function () {
      var dead = false;
      setRun(null);
      setErr(null);
      setOffset(0);
      api.reportRunGet(id).then(function (x) { if (!dead) setRun(x); }, function (e) { if (!dead) setErr(e); });
      return function () { dead = true; };
    }, [id, ctx.me && ctx.me.org]);
    var ready = run && run.state === "ready";
    useEffect(function () {
      if (!ready) return undefined;
      var dead = false;
      setPageErr(null);
      api.reportRunResult(id, offset, PAGE).then(function (r) { if (!dead) setPage(r); }, function (e) { if (!dead) { setPage(null); setPageErr(e); } });
      return function () { dead = true; };
    }, [id, ready, offset]);
    function restart() {
      var r = runRestart(run);
      setBusy(true);
      var go = r.kind === "pivot" ? api.pivotRun(r.model, r.o, true) : api.reportRun(r.name, r.o, true);
      go.then(function (x) { setBusy(false); ctx.navigate(runHash(x.id)); }, function (e) { setBusy(false); ctx.toast("bad", T("Laporan tidak bisa disiapkan"), errText(e)); });
    }
    var title = run ? run.label : T("Laporan di latar");
    var body;
    var stale = pageErr && (pageErr.code === "report_run_stale" || (pageErr.body && pageErr.body.error && pageErr.body.error.code === "report_run_stale"));
    if (err && err.status === 404) body = h(R.EmptyState, { title: T("Laporan ini tidak ditemukan") }, T("Hasil laporan di latar tersimpan 24 jam dan hanya bisa dibuka oleh yang memintanya."));
    else if (err) body = h(R.Alert, { tone: "bad", title: T("Laporan tidak bisa dimuat") }, errText(err));
    else if (!run) body = h(R.Skeleton, { variant: "card", height: 120 });
    else if (!ready) body = h(RunStatus, { ctx: ctx, run: run });
    else if (stale) body = h(R.Alert, { tone: "warn", title: T("Laporan ini perlu disiapkan ulang"), actions: h(R.Button, { variant: "primary", loading: busy, disabled: busy, onClick: restart }, T("Jalankan ulang")) }, errText(pageErr));
    else if (pageErr) body = h(R.Alert, { tone: "bad", title: T("Laporan tidak bisa ditampilkan") }, errText(pageErr));
    else if (!page) body = h(R.Skeleton, { variant: "text", lines: 6 });
    else if (page.type === "pivot") {
      var mm = (ctx.meta.models || {})[page.model] || {};
      body = h(React.Fragment, null,
        h("p", { className: "ap-pivot-note", role: "status" }, T("Dari {n} data.", { n: num(page.pivot.count) }) + " " + runKeptText(run) + "."),
        RA.PivotTable ? h(RA.PivotTable, { mm: mm, result: page.pivot, label: run.label }) : null);
    } else {
      var info = runPageInfo(page.offset || 0, (page.rows || []).length, page.total || 0);
      body = !(page.rows || []).length ? h(R.EmptyState, { title: T("Tidak ada baris untuk parameter ini") }) : h(React.Fragment, null,
        h("p", { className: "ap-pivot-note", role: "status" }, info.text + (page.truncated ? " · " + T("hanya 1.000.000 baris pertama") : "") + " · " + runKeptText(run) + "."),
        RA.QueryTable ? h(RA.QueryTable, { result: page, label: run.label }) : null,
        h("nav", { className: "ap-run-pager", "aria-label": T("Halaman hasil") },
          h(R.Button, { variant: "secondary", disabled: !info.prev, onClick: function () { setOffset(Math.max(0, offset - PAGE)); } }, T("Sebelumnya")),
          h(R.Button, { variant: "secondary", disabled: !info.next, onClick: function () { setOffset(offset + PAGE); } }, T("Berikutnya"))));
    }
    return h(React.Fragment, null,
      h(R.PageHeader, { title: title, breadcrumbs: [{ label: T("Laporan"), onClick: function () { ctx.navigate("#/laporan"); } }], onBack: function () { ctx.navigate("#/laporan"); },
        actions: ready && !stale ? h(RunDownload, { ctx: ctx, id: run.id }) : null }),
      h("div", { className: "rk-shell-content ap-report-page" }, body));
  }

  /** "Laporan di latar" on #/laporan: the person's kept runs, newest first. */
  function ReportRunsList(p) {
    var ctx = p.ctx;
    var ls = useState(null), list = ls[0], setList = ls[1];
    useEffect(function () {
      ctx.api.reportRuns({ limit: 20 }).then(function (r) { setList((r && r.data) || []); }, function () { setList([]); });
    }, [ctx.me && ctx.me.org]);
    if (!list || !list.length) return null;
    return h("section", { className: "ap-run-list", "aria-labelledby": "ap-run-list-h" },
      h("h2", { id: "ap-run-list-h" }, T("Laporan di latar")),
      h("ul", { className: "ap-report-list" }, list.map(function (run) {
        var st = runStateLabel(run);
        return h("li", { key: run.id }, h("a", { href: runHash(run.id), className: "ap-report-item" },
          h(R.Icon, { name: run.source === "pivot" ? "table" : "chart" }),
          h("span", null, h("b", null, run.label),
            h("span", { className: "ap-report-item-d" }, (run.state === "ready" ? T("{rows} baris", { rows: num(run.row_count) }) + " · " : "") + runKeptText(run))),
          h(R.Lozenge, { tone: st.tone }, st.text)));
      })));
  }

  RA.BackgroundRun = BackgroundRun;
  RA.ReportRunPage = ReportRunPage;
  RA.ReportRunsList = ReportRunsList;
})(window);
