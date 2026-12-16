/* Rangka end-user app: Kurs mata uang, the organisation's exchange rates (contract 0159 §4, §6).
 *
 * RangkaApp.KursPage() — #/pengaturan/kurs: the base currency of the business and its rates, newest day first (GET
 * /api/v1/fx-rates): currency, day, rate in base units per one unit, and where it came from (by hand, or the flow that
 * wrote it). The owner adds a rate (POST /api/v1/fx-rates: a currency code, the rate, the day, today by default) and
 * deletes one (DELETE /api/v1/fx-rates/<code>/<day>); everyone else reads. A document in a foreign currency whose
 * rate is left empty takes the newest rate on or before its date when it is saved.
 *
 * Pure helpers (test/kurs.test.js): kursSource, kursRateText, kursCheck, kursError.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};

  /* ================================================================ pure helpers */

  /** Where a rate came from, in words: "Diisi manual" or "Dari alur kurs_harian". */
  function kursSource(src) {
    src = String(src || "");
    if (src.indexOf("flow:") === 0) return T("Dari alur {name}", { name: src.slice(5) });
    return T("Diisi manual");
  }

  /** A rate as people read it: Indonesian separators, up to 10 decimals as stored ("15.873,5"). */
  function kursRateText(rate) {
    var s = String(rate == null ? "" : rate);
    if (!/^\d+(\.\d+)?$/.test(s)) return s;
    var parts = s.split("."), w = parts[0].replace(/\B(?=(\d{3})+(?!\d))/g, ".");
    return parts[1] ? w + "," + parts[1] : w;
  }

  /** The form's input checked before it is sent: {body} or {error}. The rate takes "15873,5" or "15873.5". */
  function kursCheck(form, base) {
    var code = String(form.currency || "").trim().toUpperCase();
    if (!/^[A-Z]{3}$/.test(code)) return { error: T("Kode mata uang harus tiga huruf, misalnya USD.") };
    if (code === base) return { error: T("{code} adalah mata uang dasar usaha ini; kursnya selalu 1.", { code: code }) };
    var r = String(form.rate || "").trim().replace(/\s/g, "");
    if (/,/.test(r)) r = r.replace(/\./g, "").replace(",", ".");
    if (!/^\d+(\.\d{1,10})?$/.test(r) || Number(r) <= 0) return { error: T("Kurs harus angka lebih dari 0, paling banyak 10 angka desimal.") };
    var body = { currency: code, rate: r };
    if (form.date) body.date = form.date;
    return { body: body };
  }

  /** What to tell the person when a load, save or delete fails. */
  function kursError(e) {
    e = e || {};
    if (e.status === 0) return T("Tidak bisa terhubung ke server. Coba lagi.");
    if (e.status === 403) return T("Hanya pemilik usaha yang bisa mengubah kurs.");
    if (e.status === 404) return T("Kurs ini sudah tidak ada.");
    return e.message || T("Terjadi kesalahan. Coba lagi.");
  }

  RA.kursPure = { kursSource: kursSource, kursRateText: kursRateText, kursCheck: kursCheck, kursError: kursError };

  /* ================================================================ page */

  function KursPage() {
    var React = global.React, h = React.createElement, useState = React.useState, useEffect = React.useEffect, useContext = React.useContext;
    var R = global.Rangka;
    var ctx = useContext(RA.Ctx), api = ctx.api;
    var owner = ((ctx.meta && ctx.meta.user && ctx.meta.user.roles) || []).indexOf("owner") >= 0 && !ctx.readOnly;
    var ls = useState(null), list = ls[0], setList = ls[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var ks = useState(0), tick = ks[0], setTick = ks[1];
    var fs = useState({ currency: "", rate: "", date: "" }), form = fs[0], setForm = fs[1];
    var fe = useState(""), formErr = fe[0], setFormErr = fe[1];
    var bs = useState(""), busy = bs[0], setBusy = bs[1];
    useEffect(function () {
      var dead = false;
      setErr(null);
      api.fxRates().then(function (r) { if (!dead) setList(r || { data: [] }); }, function (e) { if (!dead) setErr(e); });
      return function () { dead = true; };
    }, [tick, ctx.me && ctx.me.org]);
    var base = (list && list.base) || (ctx.meta && ctx.meta.currency && ctx.meta.currency.code) || "IDR";
    function set(k) { return function (e) { var v = e.target.value; setForm(function (f) { var n = Object.assign({}, f); n[k] = v; return n; }); setFormErr(""); }; }
    function save(e) {
      if (e) e.preventDefault();
      var c = kursCheck(form, base);
      if (c.error) { setFormErr(c.error); return; }
      setBusy("save");
      api.saveFxRate(c.body).then(function () {
        setBusy(""); setForm({ currency: "", rate: "", date: "" });
        ctx.toast("ok", T("Kurs {code} disimpan", { code: c.body.currency }));
        setTick(function (x) { return x + 1; });
      }, function (er) { setBusy(""); setFormErr(kursError(er)); });
    }
    function day(d) { return global.RangkaAppAPI ? global.RangkaAppAPI.tanggal(d) : d; }
    function remove(x) {
      setBusy(x.currency + x.date);
      api.deleteFxRate(x.currency, x.date).then(function () {
        setBusy(""); ctx.toast("ok", T("Kurs {code} tanggal {day} dihapus", { code: x.currency, day: day(x.date) }));
        setTick(function (n) { return n + 1; });
      }, function (er) { setBusy(""); ctx.toast("bad", T("Kurs tidak bisa dihapus"), kursError(er)); setTick(function (n) { return n + 1; }); });
    }
    var body;
    if (err) body = h(R.Alert, { tone: "bad", title: T("Tidak bisa dimuat"), actions: h(R.Button, { onClick: function () { setTick(function (x) { return x + 1; }); } }, T("Coba lagi")) }, kursError(err));
    else if (!list) body = h(R.Skeleton, { variant: "card", height: 100 });
    else body = h(React.Fragment, null,
      h("p", { className: "ap-muted ap-kurs-note" }, T("Mata uang dasar usaha ini {code}. Kurs adalah nilai {code} untuk 1 unit mata uang asing. Dokumen mata uang asing yang kursnya dikosongkan memakai kurs terbaru pada atau sebelum tanggal dokumennya.", { code: base })),
      owner ? h("form", { className: "ap-kurs-form", onSubmit: save, "aria-label": T("Tambah kurs") },
        h("label", null, h("span", null, T("Mata uang")), h("input", { value: form.currency, onChange: set("currency"), maxLength: 3, placeholder: "USD", autoCapitalize: "characters", required: true, "aria-invalid": formErr ? "true" : undefined })),
        h("label", null, h("span", null, T("Kurs ({code} per 1 unit)", { code: base })), h("input", { value: form.rate, onChange: set("rate"), inputMode: "decimal", placeholder: "15873,5", required: true })),
        h("label", null, h("span", null, T("Tanggal")), h("input", { type: "date", value: form.date, onChange: set("date"), "aria-describedby": "ap-kurs-date-hint" }),
          h("small", { id: "ap-kurs-date-hint", className: "ap-muted" }, T("Kosongkan untuk hari ini"))),
        h(R.Button, { type: "submit", variant: "primary", disabled: busy === "save" }, busy === "save" ? T("Menyimpan…") : T("Simpan kurs")),
        formErr ? h("p", { className: "ap-kurs-err", role: "alert" }, formErr) : null) : null,
      !list.data.length ? h(R.EmptyState, { title: T("Belum ada kurs.") }, owner ? T("Isi kurs di atas, atau pasang alur yang mengambil kurs dari penghubung.") : T("Pemilik usaha bisa mengisi kurs di sini."))
        : h("div", { className: "ap-kurs-table", role: "region", "aria-label": T("Daftar kurs"), tabIndex: 0 },
          h("table", null,
            h("thead", null, h("tr", null, h("th", { scope: "col" }, T("Mata uang")), h("th", { scope: "col" }, T("Tanggal")), h("th", { scope: "col", className: "rk-num" }, T("Kurs ({code})", { code: base })), h("th", { scope: "col" }, T("Sumber")), owner ? h("th", { scope: "col" }, h("span", { className: "rk-sr-only" }, T("Aksi"))) : null)),
            h("tbody", null, list.data.map(function (x) {
              return h("tr", { key: x.currency + x.date },
                h("td", null, x.currency), h("td", null, day(x.date)), h("td", { className: "rk-num" }, kursRateText(x.rate)), h("td", null, kursSource(x.source)),
                owner ? h("td", null, h(R.Button, { size: "sm", variant: "ghost", disabled: busy === x.currency + x.date, onClick: function () { remove(x); },
                  "aria-label": T("Hapus kurs {code} tanggal {day}", { code: x.currency, day: day(x.date) }) }, T("Hapus"))) : null);
            })))));
    return h(React.Fragment, null,
      h(R.PageHeader, { title: T("Kurs mata uang") }),
      h("div", { className: "rk-shell-content ap-kurs-page" }, body));
  }

  RA.KursPage = KursPage;
})(window);
