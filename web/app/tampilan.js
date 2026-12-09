/* Rangka end-user app: Pengaturan › Tampilan (contract 0067 §4, §8).
 *
 * RangkaApp.AppearancePage #/pengaturan/tampilan:
 * - "Untukmu", for everyone: the person's own mode (Ikuti sistem, Terang, Gelap) and theme ("Ikuti tema usaha" or any
 *   theme of GET /api/v1/themes). A pick paints at once (ctx.patchMeta, from the business theme or the card's derived
 *   colours, fetched once per card when the page opens) and is saved behind it with PUT /api/v1/me/appearance, latest
 *   wins (api.latest): a newer pick aborts the older request, a late answer is ignored, an error paints the last
 *   saved look again. No approval.
 * - "Tema usaha", for the owner: the gallery. A click tries the theme on this page only (POST /themes/derive, painted
 *   with RA.paintTheme); "Terapkan" points config.rk theme at it through a change set (api.runChange: low risk, so it
 *   applies when the owner may approve).
 * - "Buat tema sendiri", for the owner when the plan allows it (allowed.custom; else a note about Zafdoz Pro): name,
 *   one colour (picker, hex, or a colour from the logo via POST /themes/from-image), button style, neutral family and
 *   font. Every change is derived and tried on the page with the contrast checks; "Simpan dan pakai" writes
 *   themes/<name>.rk and points config.rk at it, as one change set.
 *
 * Pure helpers (test/tampilan.test.js): slug, themeYaml, themeOps, checkSummary, deriveSpec, withPersonal,
 * businessEffective, cardEffective.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};

  /* ================================================================ pure helpers */

  var SCHEMA = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/theme.json\n";
  var BUTTONS = [{ value: "ink", label: T("Tinta") }, { value: "accent", label: T("Warna utama") }];
  var NEUTRALS = [{ value: "stone", label: T("Hangat") }, { value: "slate", label: T("Dingin") }, { value: "gray", label: T("Abu") }];
  var FONTS = [{ value: "system", label: T("Bawaan sistem") }, { value: "inter", label: T("Inter") }, { value: "plus-jakarta-sans", label: T("Plus Jakarta Sans") },
    { value: "nunito-sans", label: T("Nunito Sans") }, { value: "ibm-plex-sans", label: T("IBM Plex Sans") }];
  var MODES = [{ value: "system", label: T("Ikuti sistem") }, { value: "light", label: T("Terang") }, { value: "dark", label: T("Gelap") }];

  function L(v) { return RA.L ? RA.L(v) : (v && typeof v === "object" ? v.id || v.en || "" : v || ""); }
  function isHex(v) { return typeof v === "string" && /^#[0-9a-fA-F]{6}$/.test(v); }

  /** A theme file name from its label: lower case, a-z 0-9 and _, starting with a letter; "tema_usaha" when empty. */
  function slug(label) {
    var s = String(label || "").toLowerCase().replace(/[^a-z0-9]+/g, "_").replace(/^_+|_+$/g, "").slice(0, 40);
    if (!/^[a-z]/.test(s)) s = s ? "tema_" + s : "tema_usaha";
    return s;
  }

  function q(s) { return "'" + String(s).replace(/'/g, "''") + "'"; }

  /** The .rk text of a theme of one's own (strict YAML: hex quoted). spec: {label, accent, button, neutral, font}. */
  function themeYaml(name, spec) {
    var out = SCHEMA + "# Dibuat di Pengaturan › Tampilan (contract 0067).\nname: " + name + "\nlabel: {id: " + q(spec.label || name) + "}\nextends: rangka/standard\n";
    out += "accent: " + q(String(spec.accent).toLowerCase()) + "\nbutton: " + (spec.button === "accent" ? "accent" : "ink") + "\nneutral: " + (spec.neutral || "stone") + "\n";
    if (spec.font && spec.font !== "system") out += "font: {sans: " + spec.font + "}\n";
    return out;
  }

  /** The change set ops that save spec as themes/<name>.rk and make it the business theme. existing: the file is
   *  already there (patched, keeping what else it has); config: the parsed config.rk (its theme key). */
  function themeOps(name, spec, existing, config) {
    var path = "themes/" + name + ".rk", ops = [];
    if (!existing) ops.push({ op: "create", path: path, content: themeYaml(name, spec) });
    else {
      var p = [{ op: "add", path: "/label", value: { id: spec.label || name } }, { op: "add", path: "/accent", value: String(spec.accent).toLowerCase() },
        { op: "add", path: "/button", value: spec.button === "accent" ? "accent" : "ink" }, { op: "add", path: "/neutral", value: spec.neutral || "stone" }];
      if (spec.font && spec.font !== "system") p.push({ op: "add", path: "/font", value: { sans: spec.font } });
      else if (existing.font) p.push({ op: "remove", path: "/font" });
      ops.push({ op: "patch", path: path, patch: p });
    }
    var cfg = config || {};
    if (cfg.theme !== name) ops.push({ op: "patch", path: "config.rk", patch: [{ op: Object.prototype.hasOwnProperty.call(cfg, "theme") ? "replace" : "add", path: "/theme", value: name }] });
    return ops;
  }

  /** {ok, total, failing: [pair]} from /themes/derive checks. */
  function checkSummary(checks) {
    var failing = (checks || []).filter(function (c) { return !c.ok; }).map(function (c) { return c.pair; });
    return { ok: failing.length === 0, total: (checks || []).length, failing: failing };
  }

  /** The /themes/derive body to try a gallery card: bundled themes by their template, the site's own by their keys. */
  function deriveSpec(card) {
    if (!card) return null;
    if (card.source === "bundled") return { "extends": "rangka/" + card.name };
    var s = {};
    if (isHex(card.accent)) s.accent = card.accent;
    if (card.button) s.button = card.button;
    if (card.neutral) s.neutral = card.neutral;
    return s;
  }

  /** The business theme (the top-level keys of meta.theme) in the shape of meta.theme.effective. */
  function businessEffective(theme) {
    var t = theme || {}, out = {};
    ["name", "label", "mode", "tokens", "overrides", "font", "radius", "density"].forEach(function (k) { if (t[k] !== undefined) out[k] = t[k]; });
    return out;
  }

  /** A gallery card with its /themes/derive answer, in the shape of meta.theme.effective. */
  function cardEffective(card, d) {
    return { name: card.name, label: card.label, tokens: { light: (d && d.light) || {}, dark: (d && d.dark) || {} }, overrides: (d && d.overrides) || {} };
  }

  /** meta with the person's pick {theme, mode} in theme.personal and, when given, eff as theme.effective; the rest of
   *  meta is shared, not copied. Painting it is what the server will answer once the pick is saved. */
  function withPersonal(meta, pick, eff) {
    var t = Object.assign({}, (meta && meta.theme) || {});
    t.personal = { theme: (pick && pick.theme) || null, mode: (pick && pick.mode) || "system" };
    if (eff) t.effective = eff;
    return Object.assign({}, meta, { theme: t });
  }

  /** meta with card (and its /themes/derive answer d) as the business theme; the effective theme follows it unless
   *  the person has a theme of their own. */
  function withBusiness(meta, card, d) {
    var t = Object.assign({}, (meta && meta.theme) || {});
    var eff = cardEffective(card, d);
    t.name = card.name;
    if (card.label !== undefined) t.label = card.label;
    t.overrides = eff.overrides;
    t.tokens = eff.tokens;
    delete t.font;
    delete t.path;
    var mine = t.personal && t.personal.theme;
    if (!mine || mine === card.name) t.effective = eff;
    return Object.assign({}, meta, { theme: t });
  }

  /** meta with the person's earlier pick was {personal, effective, device} put back; the business keys stay as they are
   *  now. A pick never saved has no mode: the device's mode then (or system), so the shell repaints that mode too. */
  function restorePersonal(meta, was) {
    var t = Object.assign({}, (meta && meta.theme) || {});
    var p = (was && was.personal) || {};
    t.personal = { theme: p.theme || null, mode: p.mode || ({ light: 1, dark: 1, system: 1 }[was && was.device] ? was.device : "system") };
    t.effective = p.theme && p.theme !== t.name && was.effective ? was.effective : businessEffective(t);
    return Object.assign({}, meta, { theme: t });
  }

  RA.tampilan = { restorePersonal: restorePersonal, withBusiness: withBusiness, slug: slug, themeYaml: themeYaml, themeOps: themeOps, checkSummary: checkSummary, deriveSpec: deriveSpec,
    withPersonal: withPersonal, businessEffective: businessEffective, cardEffective: cardEffective };

  if (!global.React || !global.Rangka) return;
  var React = global.React, h = React.createElement, R = global.Rangka;
  var useState = React.useState, useEffect = React.useEffect, useContext = React.useContext, useRef = React.useRef;

  function errText(e) { return (e && (e.message || e.code)) || T("Coba lagi sebentar lagi."); }

  /** A gallery card: a miniature of the theme drawn from its swatches, name, and a state lozenge. */
  function ThemeCard(p) {
    var c = p.card, sw = (c.swatches && c.swatches[p.dark ? "dark" : "light"]) || {};
    var lozenge = p.state === "used" ? h(R.Lozenge, { tone: "ok" }, T("Dipakai")) : p.state === "trying" ? h(R.Lozenge, { tone: "info" }, T("Dicoba")) : null;
    return h("button", { type: "button", className: "ap-tp-card", "aria-pressed": p.selected ? "true" : "false", onClick: p.onClick },
      h("span", { className: "ap-tp-mini", style: { background: sw.app, borderColor: sw["line-strong"] }, "aria-hidden": "true" },
        h("span", { className: "ap-tp-mini-side", style: { background: sw.soft } },
          h("span", { className: "ap-tp-bar", style: { width: 10, height: 10, background: sw.brand } }),
          h("span", { className: "ap-tp-bar", style: { background: sw.selected, borderLeft: "8px solid " + sw["selected-ink"] } }),
          h("span", { className: "ap-tp-bar", style: { background: sw["line-strong"] } })),
        h("span", { className: "ap-tp-mini-main" },
          h("span", { className: "ap-tp-bar", style: { width: "40%", background: sw.ink } }),
          h("span", { className: "ap-tp-bars" }, [10, 16, 12, 22, 18].map(function (x, i) { return h("span", { key: i, style: { height: x, background: sw["chart-1"] } }); })),
          h("span", { className: "ap-tp-bar", style: { width: 24, height: 10, background: sw.primary } }))),
      h("span", { className: "ap-tp-name" }, L(c.label) || c.name, lozenge),
      p.desc ? h("span", { className: "ap-tp-desc" }, p.desc) : null);
  }

  function followCard(p) {
    return h("button", { type: "button", className: "ap-tp-card", "aria-pressed": p.selected ? "true" : "false", onClick: p.onClick },
      h("span", { className: "ap-tp-mini", style: { alignItems: "center", justifyContent: "center", background: "var(--soft)", borderColor: "var(--line-strong)" }, "aria-hidden": "true" },
        h(R.Icon, { name: "store" })),
      h("span", { className: "ap-tp-name" }, T("Ikuti tema usaha")),
      h("span", { className: "ap-tp-desc" }, T("Sama dengan timmu")));
  }

  var DESC = { standard: T("Tinta dan Bata"), laut: T("Biru, dasar dingin"), daun: T("Hijau"), senja: T("Oranye"), anggur: T("Ungu, tombol tinta"), arang: T("Hitam putih") };

  RA.AppearancePage = function AppearancePage() {
    var ctx = useContext(RA.Ctx), meta = ctx.meta, api = ctx.api;
    var owner = ((meta.user && meta.user.roles) || []).indexOf("owner") >= 0;
    var personal = (meta.theme && meta.theme.personal) || {};
    var devicePick = null;
    try { devicePick = global.localStorage.getItem("rk.app.theme"); } catch (e) { devicePick = null; }
    var modeNow = personal.mode || ({ light: 1, dark: 1, system: 1 }[devicePick] ? devicePick : "system");
    var dark = global.document && global.document.documentElement.getAttribute("data-theme") === "dark";
    var ls = useState({ loading: true, data: null, error: null }), s = ls[0], set = ls[1];
    var ts = useState(null), trying = ts[0], setTrying = ts[1]; // {name, label, overrides, checks} or {custom: true, ...}
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var es = useState({ label: "", accent: "#7a4520", button: "accent", neutral: "stone", font: "system" }), ed = es[0], setEd = es[1];
    var cs = useState(null), logo = cs[0], setLogo = cs[1]; // {colours, suggested}
    var editing = useState(false), open = editing[0], setOpen = editing[1];
    var timer = useRef(null);
    var sv = useState(false), saving = sv[0], setSaving = sv[1];
    var saveSeq = useRef(0), base = useRef(null), derived = useRef({});
    var gs = useState(0), galleryRev = gs[0], setGalleryRev = gs[1], revRef = useRef(0);
    revRef.current = galleryRev;
    var applyQ = useRef({ running: false, next: null, confirmed: null, want: null });
    var as = useState(null), applying = as[0], setApplying = as[1]; // the business theme shown as current while saving
    var metaRef = useRef(meta);
    metaRef.current = meta;
    var bizName = (meta.theme && meta.theme.name) || "standard";

    // the gallery; reloaded when the business theme changes, not on every personal pick
    useEffect(function () {
      var live = true, rev = galleryRev;
      api.themes().then(function (d) {
        if (!live) return;
        set({ loading: false, data: d, error: null });
        var aq = applyQ.current;
        if (aq.settled && rev >= aq.settled && !aq.running && !aq.next) { aq.settled = 0; setApplying(null); }
        // every card's colours once, so a pick paints without waiting for the server
        ((d && d.themes) || []).forEach(function (c) { if (c.source === "bundled") deriveOf(c).then(null, function () {}); });
      }, function (e) {
        var aq = applyQ.current;
        if (aq.settled && rev >= aq.settled && !aq.running && !aq.next) { aq.settled = 0; setApplying(null); } // not stuck on "Menyimpan…"
        if (live) set({ loading: false, data: null, error: e });
      });
      return function () { live = false; };
    }, [bizName, meta.theme && meta.theme.path, galleryRev]);
    // leaving the page puts the effective theme back (the newest meta, not the one the page opened with)
    useEffect(function () { return function () { RA.paintTheme(metaRef.current); }; }, []);

    var data = s.data || { themes: [], current: "standard", allowed: { custom: true } };
    var themes = data.themes || [];
    function cardOf(name) { for (var i = 0; i < themes.length; i++) if (themes[i].name === name) return themes[i]; return null; }

    /** The card's /themes/derive answer: asked once per card, then kept (a failed ask is asked again next time). */
    function deriveOf(card) {
      var key = card && card.name;
      if (!key) return Promise.reject(new Error(T("no card")));
      if (!derived.current[key]) {
        derived.current[key] = api.themeDerive(RA.tampilan.deriveSpec(card)).then(function (d) {
          derived.current[key] = Promise.resolve(d);
          return d;
        }, function (e) { delete derived.current[key]; throw e; });
      }
      return derived.current[key];
    }

    // Paint first, save behind: the pick shows at once; PUT /me/appearance runs latest wins; /meta is reloaded
    // quietly once the newest pick is saved; on an error the person's last saved pick comes back (the business keys of
    // meta.theme are never rolled back: they may have changed meanwhile). Only a bundled theme paints its colours ahead
    // of the server: a site theme's font, radius, extends and colour edits are known to the server alone.
    function savePersonal(next) {
      var body = { theme: next.theme !== undefined ? next.theme : personal.theme || null, mode: next.mode || modeNow };
      var seq = ++saveSeq.current, settled = false;
      if (!base.current) base.current = { personal: meta.theme && meta.theme.personal, effective: meta.theme && meta.theme.effective, device: devicePick };
      function latest() { return seq === saveSeq.current; }
      function paint(eff) { if (latest() && !settled) ctx.patchMeta(function (m) { return RA.tampilan.withPersonal(m, body, eff); }); }
      var card = body.theme ? cardOf(body.theme) : null;
      if (!body.theme || body.theme === bizName) paint(RA.tampilan.businessEffective(meta.theme));
      else if (card && card.source === "bundled") {
        paint(null); // the mode at once; the colours as soon as the card's are known (usually already)
        deriveOf(card).then(function (d) { paint(RA.tampilan.cardEffective(card, d)); }, function () {});
      } else paint(null);
      setSaving(true);
      api.setAppearance(body).then(function () {
        settled = true;
        if (!latest()) return null;
        base.current = null;
        return ctx.reloadMeta(undefined, { stale: function () { return !latest(); } }).then(null, function () {});
      }).then(function () { if (latest()) setSaving(false); }, function (e) {
        settled = true;
        if (api.isStale && api.isStale(e)) {
          if (latest()) { // replaced by the account menu: its save is the newest, and it already patched meta
            setSaving(false);
            base.current = null;
          }
          return;
        }
        if (!latest()) return;
        setSaving(false);
        var was = base.current;
        base.current = null;
        if (was) {
          ctx.patchMeta(function (m) { return RA.tampilan.restorePersonal(m, was); });
          try { if (was.device) global.localStorage.setItem("rk.app.theme", was.device); else global.localStorage.removeItem("rk.app.theme"); } catch (x) { /* private window */ }
        }
        ctx.reloadMeta().then(null, function () {});
        ctx.toast("bad", T("Tampilan tidak bisa disimpan"), errText(e));
      });
    }

    function stopTrying() { setTrying(null); RA.paintTheme(ctx.meta); }

    function tryCard(card) {
      if (card.name === (applying || data.current)) { stopTrying(); return; }
      deriveOf(card).then(function (d) {
        setTrying({ name: card.name, label: L(card.label) || card.name, overrides: d.overrides, checks: d.checks });
        RA.paintTheme(ctx.meta, { overrides: d.overrides });
      }, function (e) { ctx.toast("bad", T("Tema tidak bisa dicoba"), errText(e)); });
    }

    function run(change, okTitle) {
      setBusy(true);
      return api.runChange(change, { canApprove: !!(meta.changesets && meta.changesets.approve) }).then(function (r) {
        setBusy(false);
        if (r.cs && r.cs.status === "invalid") {
          var err = (r.cs.validation && r.cs.validation.errors && r.cs.validation.errors[0]) || {};
          ctx.toast("bad", T("Tema tidak bisa dipakai"), err.message || T("Periksa isian lalu coba lagi."));
          return false;
        }
        setTrying(null);
        derived.current = {}; // a saved theme file may have new colours
        setGalleryRev(function (x) { return x + 1; });
        return ctx.reloadMeta().then(function () {
          if (r.applied) ctx.toast("ok", okTitle, T("Berlaku untuk semua orang di usaha ini."));
          else ctx.toast("info", T("Usulan tema dibuat"), T("Menunggu persetujuan di Perubahan."));
          return true;
        });
      }, function (e) { setBusy(false); ctx.toast("bad", T("Tema tidak bisa dipakai"), RA.ubahError ? RA.ubahError(e) : errText(e)); return false; });
    }

    // "Terapkan": the theme becomes the business theme on this page at once; the change set runs behind it. Single
    // flight: one change set at a time; picks made meanwhile wait, and only the last of them is applied next. On an
    // error (or when the change waits for approval) the last applied theme comes back.
    function applyTrying() {
      if (!trying || trying.custom) return;
      var card = cardOf(trying.name) || { name: trying.name, label: trying.label };
      var q = applyQ.current;
      if (!q.confirmed) q.confirmed = { theme: meta.theme, current: data.current };
      q.next = { card: card, label: trying.label, overrides: trying.overrides };
      setApplying(card.name);
      setTrying(null);
      q.want = card.name;
      if (card.source === "bundled") {
        var tried = { overrides: trying.overrides };
        deriveOf(card).then(null, function () { return tried; }).then(function (d) {
          if (q.want === card.name) ctx.patchMeta(function (m) { return RA.tampilan.withBusiness(m, card, d); });
        });
      } // a site theme keeps the page's try paint until /meta brings the real one
      if (!q.running) drainApply();
    }

    function drainApply() {
      var q = applyQ.current, job = q.next;
      if (!job) return;
      q.next = null;
      q.running = true;
      var title = "Tema " + job.label + " dipakai";
      api.file("config.rk").then(function (f) {
        var cfg = (f && f.parsed) || {};
        if (cfg.theme === job.card.name) return { applied: true, same: true };
        return api.runChange({ title: "Ganti tema usaha ke " + job.label, reason: T("Pengaturan › Tampilan"),
          ops: [{ op: "patch", path: "config.rk", patch: [{ op: Object.prototype.hasOwnProperty.call(cfg, "theme") ? "replace" : "add", path: "/theme", value: job.card.name }] }] },
          { canApprove: !!(meta.changesets && meta.changesets.approve) });
      }).then(function (r) {
        var bad = r.cs && r.cs.status === "invalid";
        if (bad) {
          var err = (r.cs.validation && r.cs.validation.errors && r.cs.validation.errors[0]) || {};
          return { fail: err.message || T("Periksa isian lalu coba lagi.") };
        }
        return { applied: !!r.applied };
      }, function (e) { return { fail: RA.ubahError ? RA.ubahError(e) : errText(e) }; }).then(function (res) {
        q.running = false;
        if (q.next) { drainApply(); return; } // a newer pick: apply it; this one's result no longer shows
        q.want = null; // a colour answer that lands from now on must not paint over the server's
        var was = q.confirmed;
        q.confirmed = null;
        if (res.fail || !res.applied) {
          if (was) ctx.patchMeta(function (m) { // the business theme comes back; the person's own pick stays
            var t = Object.assign({}, was.theme, { personal: m.theme && m.theme.personal });
            var mine = t.personal && t.personal.theme;
            if (mine && mine !== (was.theme && was.theme.name)) t.effective = m.theme && m.theme.effective;
            return Object.assign({}, m, { theme: t });
          });
          setApplying(null);
          ctx.reloadMeta().then(null, function () {}).then(function () { setGalleryRev(function (x) { return x + 1; }); });
          if (res.fail) ctx.toast("bad", T("Tema tidak bisa dipakai"), res.fail);
          else ctx.toast("info", T("Usulan tema dibuat"), T("Menunggu persetujuan di Perubahan."));
          return;
        }
        ctx.reloadMeta(undefined, { stale: function () { return !!(q.running || q.next); } }).then(null, function () {}).then(function () {
          if (!q.running && !q.next) {
            q.settled = revRef.current + 1; // the gallery read this reload (or a later one) names the new theme
            setGalleryRev(function (x) { return x + 1; }); // the gallery read while saving still names the old theme;
            // "applying" clears once that reload lands, so the badge never jumps back
            ctx.toast("ok", title, T("Berlaku untuk semua orang di usaha ini."));
          }
        });
      });
    }

    // the custom editor: derive and try on every change (debounced)
    function edit(patch) {
      var next = Object.assign({}, ed, patch);
      setEd(next);
      if (timer.current) global.clearTimeout(timer.current);
      if (!isHex(next.accent)) return;
      timer.current = global.setTimeout(function () {
        api.themeDerive({ accent: next.accent, button: next.button, neutral: next.neutral }).then(function (d) {
          setTrying({ custom: true, overrides: d.overrides, checks: d.checks });
          RA.paintTheme(ctx.meta, { overrides: d.overrides, font: next.font === "system" ? {} : { sans: next.font } });
        }, function () {});
      }, 250);
    }
    function openEditor() { setOpen(true); edit({}); }
    function pickLogo(e) {
      var file = e.target.files && e.target.files[0];
      if (!file) return;
      api.themeFromImage(file).then(function (r) {
        setLogo(r);
        if (r.suggested) edit({ accent: r.suggested });
      }, function (err) { ctx.toast("bad", T("Logo tidak bisa dibaca"), errText(err)); });
    }
    function saveCustom() {
      if (!isHex(ed.accent)) { ctx.toast("bad", T("Warna belum benar"), "Tulis warna seperti #7A4520."); return; }
      var name = slug(ed.label);
      Promise.all([api.file("themes/" + name + ".rk"), api.file("config.rk")]).then(function (fs) {
        var spec = Object.assign({}, ed, { label: ed.label || T("Tema usaha") });
        return run({ title: "Tema usaha: " + spec.label, reason: T("Pengaturan › Tampilan › Buat tema sendiri"),
          ops: themeOps(name, spec, fs[0] ? (fs[0].parsed || {}) : null, (fs[1] && fs[1].parsed) || {}) }, "Tema " + spec.label + " dipakai");
      }).then(function (ok) { if (ok) setOpen(false); }, function (e) { ctx.toast("bad", T("Tema tidak bisa disimpan"), errText(e)); });
    }

    var mine = h(R.Card, { title: T("Untukmu"), extra: saving ? h("span", { className: "ap-tp-desc", role: "status" }, T("Menyimpan…")) : null },
      h("div", { className: "ap-tp" },
        h("div", null, h("p", { className: "ap-tp-label" }, T("Mode")),
          h(R.Segmented, { key: "m" + modeNow, label: T("Mode"), value: modeNow, options: MODES, onChange: function (v) {
            try { global.localStorage.setItem("rk.app.theme", v); } catch (e) { /* private window */ }
            savePersonal({ mode: v });
          } })),
        h("div", null, h("p", { className: "ap-tp-label" }, T("Tema")),
          h("div", { className: "ap-tp-grid" },
            followCard({ selected: !personal.theme, onClick: function () { savePersonal({ theme: null }); } }),
            themes.map(function (c) {
              return h(ThemeCard, { key: c.name, card: c, dark: dark, desc: DESC[c.name] || (c.custom ? T("Tema usaha") : ""), selected: personal.theme === c.name,
                onClick: function () { savePersonal({ theme: c.name }); } });
            })),
          h("p", { className: "ap-tp-desc" }, T("Hanya kamu yang melihat pilihan ini. Timmu tetap melihat tema usaha.")))));

    var newTheme = data.allowed && data.allowed.custom === false ? null : h(R.Button, { key: "n", size: "sm", icon: "plus", onClick: openEditor }, T("Buat tema sendiri"));
    var business = !owner ? null : h(R.Card, { title: T("Tema usaha"), extra: applying ? h("span", { className: "ap-tp-status" }, h("span", { className: "ap-tp-desc", role: "status" }, T("Menyimpan…")), newTheme) : newTheme },
      h("div", { className: "ap-tp" },
        trying && !trying.custom ? h(R.Alert, { tone: "info", title: "Kamu sedang mencoba tema " + trying.label,
          actions: [h(R.Button, { key: "b", size: "sm", onClick: stopTrying }, T("Batal")), h(R.Button, { key: "a", size: "sm", variant: "primary", disabled: busy, onClick: applyTrying }, T("Terapkan"))] },
          T("Belum ada yang berubah untuk timmu. Halaman ini memakai tema itu sebagai pratinjau.")) : null,
        s.error ? h(R.Alert, { tone: "bad", title: T("Tema tidak bisa dimuat") }, errText(s.error)) : null,
        h("div", { className: "ap-tp-grid" }, themes.map(function (c) {
          var cur = applying || data.current;
          var state = c.name === cur ? "used" : trying && trying.name === c.name ? "trying" : null;
          return h(ThemeCard, { key: c.name, card: c, dark: dark, desc: DESC[c.name] || (c.custom ? T("Buatan usaha ini") : ""), state: state,
            selected: trying ? trying.name === c.name : c.name === cur, onClick: function () { tryCard(c); } });
        })),
        data.allowed && data.allowed.custom === false ? h(R.Alert, { tone: "info", title: T("Tema buatan sendiri mulai paket Zafdoz Pro") },
          T("Warna sendiri, warna dari logo, dan font tersedia di Zafdoz Pro. Tema bawaan di atas bisa dipakai di semua paket.")) : null));

    var summary = trying && trying.custom ? checkSummary(trying.checks) : null;
    var editor = !owner || !open ? null : h(R.Card, { title: T("Buat tema sendiri"), extra: h(R.Button, { size: "sm", onClick: function () { setOpen(false); stopTrying(); } }, T("Tutup")) },
      h("div", { className: "ap-tp" },
        h("div", { className: "ap-tp-row" },
          h(R.Field, { label: T("Nama tema"), value: ed.label, placeholder: T("Misalnya Kopi Senja"), onChange: function (e) { setEd(Object.assign({}, ed, { label: e.target.value })); } }),
          h("div", null, h("p", { className: "ap-tp-label" }, T("Warna utama")),
            h("div", { className: "ap-tp-colour" },
              h("input", { type: "color", "aria-label": T("Pilih warna utama"), value: isHex(ed.accent) ? ed.accent : "#7a4520", onChange: function (e) { edit({ accent: e.target.value }); } }),
              h(R.Field, { label: T("Hex"), value: ed.accent, onChange: function (e) { edit({ accent: e.target.value.trim() }); }, error: ed.accent && !isHex(ed.accent) ? "Tulis seperti #7A4520" : undefined })))),
        h("div", null, h("p", { className: "ap-tp-label" }, T("Dari logo usaha")),
          h("div", { className: "ap-tp-row" },
            h("input", { type: "file", accept: "image/png,image/jpeg,image/gif", "aria-label": T("Unggah logo"), onChange: pickLogo }),
            logo && logo.colours ? h("div", { className: "ap-tp-chips" }, logo.colours.map(function (c) {
              return h("button", { key: c, type: "button", className: "ap-tp-chip", style: { background: c }, title: c, "aria-label": "Pakai " + c, "aria-pressed": ed.accent === c ? "true" : "false", onClick: function () { edit({ accent: c }); } });
            })) : null)),
        h("div", { className: "ap-tp-row" },
          h("div", null, h("p", { className: "ap-tp-label" }, T("Tombol utama")), h(R.Segmented, { label: T("Tombol utama"), value: ed.button, options: BUTTONS, onChange: function (v) { edit({ button: v }); } })),
          h("div", null, h("p", { className: "ap-tp-label" }, T("Warna dasar")), h(R.Segmented, { label: T("Warna dasar"), value: ed.neutral, options: NEUTRALS, onChange: function (v) { edit({ neutral: v }); } })),
          h(R.NativeSelect, { label: T("Huruf"), value: ed.font, options: FONTS, onChange: function (e) { edit({ font: e.target.value }); } })),
        summary ? h(R.Alert, { tone: summary.ok ? "ok" : "warn", title: summary.ok ? T("Lolos cek kontras") : T("Ada warna yang kurang terbaca") },
          summary.ok ? "Semua " + summary.total + " pasangan warna terbaca, terang dan gelap. Halaman ini sudah memakai tema ini sebagai pratinjau." : summary.failing.join(", ")) : null,
        h("div", { className: "ap-tp-row" },
          h(R.Button, { variant: "primary", disabled: busy || !isHex(ed.accent), onClick: saveCustom }, busy ? T("Menyimpan…") : T("Simpan dan pakai")),
          h("span", { className: "ap-tp-desc" }, T("Warna status (berhasil, peringatan, bahaya) dan warna Zafdoz tidak ikut berubah.")))));

    return h(React.Fragment, null,
      h(R.PageHeader, { title: T("Tampilan"), subTitle: owner ? T("Tema usaha untuk semua orang, dan pilihanmu sendiri") : T("Pilihan tampilanmu sendiri") }),
      h("div", { className: "rk-shell-content ap-tp" }, s.loading ? h(R.Skeleton, { lines: 4 }) : null, mine, business, editor));
  };
})(typeof window !== "undefined" ? window : globalThis);
