/* Rangka end-user app: Pengaturan › Bahasa dan zona waktu (contract 0125 §6).
 *
 * The person picks their own language (Bahasa Indonesia or English) and time zone, or follows the business's
 * (config.locale, config.timezone). Saved with PUT /api/v1/me/locale; no approval, it changes only what they read.
 * After a save the app reloads, so every screen, label and date speaks the new choice. An owner also sees how many
 * labels of the installed apps have no English yet (GET /api/v1/translations/missing) and where they are.
 *
 * Pure helpers (unit-tested in test/bahasa.test.js): languageOptions, zoneOptions, zoneName, localeBody, sampleText.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); }

  var RA = global.RangkaApp = global.RangkaApp || {};
  var React = global.React, h = React && React.createElement;
  var R = global.Rangka || {};
  var useState = React && React.useState, useEffect = React && React.useEffect;

  var LANG_NAMES = { id: "Bahasa Indonesia", en: "English" };
  var HOME = { "Asia/Jakarta": "WIB", "Asia/Makassar": "WITA", "Asia/Jayapura": "WIT" };

  /** "Asia/Makassar (WITA)" for Indonesia's zones, the IANA name otherwise. */
  function zoneName(z) { return HOME[z] ? z + " (" + HOME[z] + ")" : z; }

  /** The language picker: follow the business (named), then each language in its own name. */
  function languageOptions(view) {
    var biz = (view && view.business && view.business.language) || "id";
    var langs = (view && view.languages) || [{ code: "id", name: LANG_NAMES.id }, { code: "en", name: LANG_NAMES.en }];
    return [{ value: "", label: T("Ikuti usaha ({name})", { name: LANG_NAMES[biz] || biz }) }]
      .concat(langs.map(function (l) { return { value: l.code, label: l.name || LANG_NAMES[l.code] || l.code }; }));
  }

  /** The zone picker: follow the business (named), Indonesia's zones, then the rest the browser knows; a saved zone
   *  the list lacks is kept so it shows as picked. */
  function zoneOptions(view, zones) {
    var biz = (view && view.business && view.business.timezone) || "Asia/Jakarta";
    var list = (zones || ["Asia/Jakarta", "Asia/Makassar", "Asia/Jayapura", "UTC"]).slice();
    var mine = view && view.personal && view.personal.timezone;
    if (mine && list.indexOf(mine) < 0) list.unshift(mine);
    return [{ value: "", label: T("Ikuti usaha ({zone})", { zone: zoneName(biz) }) }].concat(list.map(function (z) { return { value: z, label: zoneName(z) }; }));
  }

  /** The body of PUT /me/locale: "" (follow the business) is null. */
  function localeBody(language, timezone) { return { language: language || null, timezone: timezone || null }; }

  /** How an instant reads with a language and zone: "10 Des 2026 14.05" / "10 Dec 2026 14:05". */
  function sampleText(at, language, timezone) {
    var I = global.RangkaI18n;
    if (!I) return "";
    var p = I.parts(at, timezone);
    if (!p) return "";
    var pad = function (n) { return (n < 10 ? "0" : "") + n; };
    return p.d + " " + I.months(false, language)[p.mo - 1] + " " + p.y + " " + pad(p.h) + (language === "en" ? ":" : ".") + pad(p.mi);
  }

  function isOwner(meta) { return (((meta && meta.user && meta.user.roles) || []).indexOf("owner") >= 0); }

  function LanguagePage() {
    var ctx = React.useContext(RA.Ctx), api = ctx.api;
    var ls = useState({ loading: true, view: null, error: null }), s = ls[0], set = ls[1];
    var fs = useState({ language: "", timezone: "" }), form = fs[0], setForm = fs[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var ms = useState(null), miss = ms[0], setMiss = ms[1];
    var owner = isOwner(ctx.meta);
    useEffect(function () {
      var live = true;
      api.locale().then(function (v) {
        if (!live) return;
        set({ loading: false, view: v, error: null });
        setForm({ language: (v.personal && v.personal.language) || "", timezone: (v.personal && v.personal.timezone) || "" });
      }, function (e) { if (live) set({ loading: false, view: null, error: e }); });
      if (owner && api.missingTranslations) api.missingTranslations("en").then(function (m) { if (live) setMiss(m); }, function () {});
      return function () { live = false; };
    }, []);
    function done(v) {
      if (global.RangkaI18n) global.RangkaI18n.set(v || {}, null);
      ctx.toast("ok", T("Bahasa dan zona waktu disimpan"), T("Aplikasi dimuat ulang dengan pilihanmu."));
      global.setTimeout(function () { global.location.reload(); }, 600);
    }
    function save() {
      setBusy(true);
      api.setLocale(localeBody(form.language, form.timezone)).then(done, function (e) {
        setBusy(false);
        ctx.toast("bad", T("Tidak bisa menyimpan"), (e && e.message) || "");
      });
    }
    function follow() {
      setBusy(true);
      api.clearLocale().then(function () { return api.locale(); }).then(done, function (e) {
        setBusy(false);
        ctx.toast("bad", T("Tidak bisa menyimpan"), (e && e.message) || "");
      });
    }
    var v = s.view, zones = global.RangkaI18n ? global.RangkaI18n.zones() : null;
    var effLang = form.language || (v && v.business && v.business.language) || "id";
    var effZone = form.timezone || (v && v.business && v.business.timezone) || "Asia/Jakarta";
    var sample = sampleText(new Date(), effLang, effZone);
    var card = !v ? null : h(R.Card, { title: T("Untukmu") }, h("div", { className: "ap-locale" },
      h(R.NativeSelect, { id: "ap-locale-language", label: T("Bahasa"), value: form.language, options: languageOptions(v), disabled: busy,
        onChange: function (e) { setForm(Object.assign({}, form, { language: e.target.value })); } }),
      h("p", { className: "ap-notice-prefs-note" }, T("Menu, tombol, dan label aplikasi memakai bahasa ini. Label yang belum diterjemahkan tetap tampil dalam Bahasa Indonesia.")),
      h(R.NativeSelect, { id: "ap-locale-timezone", label: T("Zona waktu"), value: form.timezone, options: zoneOptions(v, zones), disabled: busy,
        onChange: function (e) { setForm(Object.assign({}, form, { timezone: e.target.value })); } }),
      h("p", { className: "ap-notice-prefs-note" }, T("Jam di komentar, riwayat, notifikasi, dan kolom tanggal-waktu memakai zona ini. Tanggal jatuh tempo dan \"hari ini\" usaha tetap mengikuti zona usaha.")),
      h("p", { className: "ap-locale-sample", role: "status", "aria-live": "polite" }, T("Contoh: {sample}", { sample: sample })),
      h("p", { className: "ap-notice-prefs-note" }, T("Angka dan rupiah tetap ditulis Rp 1.250.000 di semua bahasa.")),
      h("div", { className: "ap-locale-actions" },
        h(R.Button, { variant: "primary", disabled: busy, onClick: save }, busy ? T("Menyimpan…") : T("Simpan")),
        v.personal && (v.personal.language || v.personal.timezone) ? h(R.Button, { variant: "quiet", disabled: busy, onClick: follow }, T("Ikuti usaha lagi")) : null)));
    var report = !owner || !miss ? null : h(R.Card, { title: T("Terjemahan label"), className: "ap-locale-report" },
      h("p", { className: "ap-notice-prefs-note" }, miss.count
        ? T("{n} teks di aplikasi yang terpasang belum punya terjemahan English. Tambahkan di file {file} (lewat Ubah atau file situs).", { n: miss.count, file: miss.site_file || "translations/en.rk" })
        : T("Semua label aplikasi yang terpasang sudah punya terjemahan English.")),
      miss.count ? h("ul", { className: "ap-locale-missing" }, (miss.missing || []).slice(0, 30).map(function (m) {
        return h("li", { key: m.text }, h("span", null, m.text), h("small", null, (m.where || []).join(", ")));
      })) : null,
      miss.count > 30 ? h("p", { className: "ap-notice-prefs-note" }, T("dan {n} lainnya.", { n: miss.count - 30 })) : null);
    return h(React.Fragment, null,
      h(R.PageHeader, { title: T("Bahasa dan zona waktu"), subTitle: T("Pilihanmu sendiri. Orang lain di usaha ini tidak ikut berubah.") }),
      h("div", { className: "rk-shell-content ap-locale-page" },
        s.loading ? h(R.Spinner, null) : s.error ? h(R.Alert, { tone: "bad", title: T("Tidak bisa memuat pilihan bahasa") }, (s.error && s.error.message) || "") : card,
        report));
  }

  RA.LanguagePage = LanguagePage;
  RA.languageOptions = languageOptions;
  RA.zoneOptions = zoneOptions;
  RA.zoneName = zoneName;
  RA.localeBody = localeBody;
  RA.sampleText = sampleText;
})(typeof window !== "undefined" ? window : this);
