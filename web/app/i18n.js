/* Rangka end-user app: language, time zone and formats (contract 0125). Loads first, before the design system.
 *
 * Indonesian is the source language. Every UI string is written in Indonesian and goes through t(src, vars); an
 * English catalogue (i18n/en.js, keyed by the Indonesian text) gives the English words, and a string without an entry
 * stays Indonesian. {name} placeholders are filled from vars after the lookup.
 *
 * .rk labels ({id, en}) go through L(label): Indonesian reads id; English reads the label's own en, else the
 * translation files' text for its id (/meta.translations), else id.
 *
 * Dates follow the language ("10 Des 2026" / "10 Dec 2026"); an instant (a datetime, a comment's time) is shown in the
 * person's time zone. Numbers and money keep the Indonesian notation (Rp 1.250.000) in every language: inputs parse
 * that notation, and a document reads the same for everyone.
 *
 * The locale comes from /meta.locale at boot (set). It is cached in localStorage (rk.app.locale) so the sign-in
 * screen and the first paint already speak the person's language.
 *
 *   RangkaI18n.set({language: "en", timezone: "Asia/Makassar"}, translations)
 *   RangkaI18n.t("Simpan") → "Save";  RangkaI18n.t("Hapus {name}?", {name: "INV-1"}) → "Delete INV-1?"
 *   RangkaI18n.L({id: "Pelanggan"}) → "Customer" (through translations)
 *   RangkaI18n.date("2026-12-10") → "10 Dec 2026";  RangkaI18n.dateTime("2026-12-10T07:05:00Z") → "10 Dec 2026 15:05"
 *   RangkaI18n.wall("2026-12-10T07:05:00Z").getHours() → 15 in Asia/Makassar; RangkaI18n.instant(thatWall) → the instant
 */
(function (global) {
  "use strict";

  var CACHE = "rk.app.locale";
  var SHORT = {
    id: ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"],
    en: ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"]
  };
  var LONG = {
    id: ["Januari", "Februari", "Maret", "April", "Mei", "Juni", "Juli", "Agustus", "September", "Oktober", "November", "Desember"],
    en: ["January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"]
  };
  var DAYS = {
    id: ["Minggu", "Senin", "Selasa", "Rabu", "Kamis", "Jumat", "Sabtu"],
    en: ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"]
  };
  // the zones of Indonesia first in the picker (WIB, WITA, WIT)
  var HOME_ZONES = ["Asia/Jakarta", "Asia/Makassar", "Asia/Jayapura"];

  var state = { language: "id", timezone: "", translations: {} };
  var catalogues = { en: {} };
  var seen = {}; // keys looked up without an entry, for the missing-translation report (missing())

  function storage() { try { return global.localStorage || null; } catch (e) { return null; } }

  function langOf(code) {
    var c = String(code || "").toLowerCase().split(/[-_]/)[0];
    return c === "en" || c === "id" ? c : "";
  }

  function validZone(tz) {
    if (!tz || typeof tz !== "string") return false;
    try { new Intl.DateTimeFormat("en-GB", { timeZone: tz }); return true; } catch (e) { return false; }
  }

  /** The person's language and zone: {language, timezone}, and the translation files' texts for that language. */
  function set(loc, translations) {
    loc = loc || {};
    state.language = langOf(loc.language) || "id";
    state.timezone = validZone(loc.timezone) ? loc.timezone : "";
    state.translations = translations && typeof translations === "object" ? translations : {};
    var st = storage();
    if (st) { try { st.setItem(CACHE, JSON.stringify({ language: state.language, timezone: state.timezone })); } catch (e) { /* private mode */ } }
    if (global.document && global.document.documentElement) global.document.documentElement.lang = state.language;
    return { language: state.language, timezone: state.timezone };
  }

  /** The cached locale of the last session; Indonesian (the source language) before anyone picked another. */
  function restore() {
    var st = storage(), c = null;
    if (st) { try { c = JSON.parse(st.getItem(CACHE) || "null"); } catch (e) { c = null; } }
    if (c && typeof c === "object") set(c, {});
  }

  function language() { return state.language; }
  /** The person's zone, else the browser's. */
  function timeZone() {
    if (state.timezone) return state.timezone;
    try { return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC"; } catch (e) { return "UTC"; }
  }

  function fill(s, vars) {
    if (!vars) return s;
    return String(s).replace(/\{([A-Za-z0-9_]+)\}/g, function (m, k) { return Object.prototype.hasOwnProperty.call(vars, k) && vars[k] != null ? String(vars[k]) : m; });
  }

  /** A UI string in the person's language: src is the Indonesian text; vars fill its {name} placeholders. */
  function t(src, vars) {
    var s = src == null ? "" : String(src);
    if (state.language !== "id") {
      var cat = catalogues[state.language] || {};
      if (Object.prototype.hasOwnProperty.call(cat, s)) s = cat[s];
      else seen[s] = true;
    }
    return fill(s, vars);
  }

  /** Adds entries to a language's catalogue (i18n/en.js calls it). */
  function add(lang, entries) {
    var cat = catalogues[lang] = catalogues[lang] || {};
    Object.keys(entries || {}).forEach(function (k) { cat[k] = entries[k]; });
  }

  /** A .rk label ({id, en}, or a plain text) in the person's language. */
  function L(v) {
    if (v == null) return "";
    if (typeof v !== "object") return String(v);
    if (state.language === "en") {
      if (v.en) return String(v.en);
      if (v.id && Object.prototype.hasOwnProperty.call(state.translations, v.id)) return String(state.translations[v.id]);
    }
    if (v.id) return String(v.id);
    if (v.en) return String(v.en);
    var ks = Object.keys(v);
    return ks.length ? String(v[ks[0]]) : "";
  }

  /** A text that is not a label (a message body, a string of a .rk file) through the translation files. */
  function text(s) {
    if (state.language === "en" && s && Object.prototype.hasOwnProperty.call(state.translations, s)) return String(state.translations[s]);
    return s == null ? "" : String(s);
  }

  function months(long, lang) { return (long ? LONG : SHORT)[(lang || state.language) === "en" ? "en" : "id"]; }
  function days() { return DAYS[state.language === "en" ? "en" : "id"]; }

  /** A calendar day ("2026-12-10", or the date part of a datetime as written) → "10 Des 2026" / "10 Dec 2026"; long:
   *  "10 Desember 2026". A day is never moved between zones. Anything else comes back as given. */
  function date(iso, long) {
    var m = /^(\d{4})-(\d{2})-(\d{2})/.exec(String(iso == null ? "" : iso));
    if (!m || +m[2] < 1 || +m[2] > 12) return iso == null ? "" : String(iso);
    return parseInt(m[3], 10) + " " + months(long)[+m[2] - 1] + " " + m[1];
  }

  function toDate(v) {
    if (v instanceof Date) return isNaN(v.getTime()) ? null : v;
    if (v == null || v === "") return null;
    var s = String(v);
    if (/^\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}(:\d{2}(\.\d+)?)?$/.test(s)) s = s.replace(" ", "T") + "Z"; // stored without a zone: UTC
    var d = new Date(s);
    return isNaN(d.getTime()) ? null : d;
  }

  /** The parts of an instant in the person's zone: {y, mo (1-12), d, h, mi, wd (0 = Sunday)}; null for no instant. */
  function parts(v, tz) {
    var d = toDate(v);
    if (!d) return null;
    try {
      var out = {};
      new Intl.DateTimeFormat("en-GB", { timeZone: tz || timeZone(), year: "numeric", month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23", weekday: "short" })
        .formatToParts(d).forEach(function (p) { out[p.type] = p.value; });
      var wd = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"].indexOf(out.weekday);
      return { y: +out.year, mo: +out.month, d: +out.day, h: +out.hour % 24, mi: +out.minute, wd: wd };
    } catch (e) {
      return { y: d.getFullYear(), mo: d.getMonth() + 1, d: d.getDate(), h: d.getHours(), mi: d.getMinutes(), wd: d.getDay() };
    }
  }

  function pad(n) { return (n < 10 ? "0" : "") + n; }

  /** The time of day of an instant in the person's zone: "14.05" (Indonesian) / "14:05" (English). */
  function time(v, tz) {
    var p = parts(v, tz);
    if (!p) return "";
    return pad(p.h) + (state.language === "en" ? ":" : ".") + pad(p.mi);
  }

  /** An instant in the person's zone: "10 Des 2026 14.05" / "10 Dec 2026 14:05"; opts.year false leaves the year out. */
  function dateTime(v, opts, tz) {
    var p = parts(v, tz);
    if (!p) return v == null ? "" : String(v);
    var day = p.d + " " + months(false)[p.mo - 1] + (opts && opts.year === false ? "" : " " + p.y);
    return day + " " + pad(p.h) + (state.language === "en" ? ":" : ".") + pad(p.mi);
  }

  /** The day of an instant in the person's zone in words: "27 Okt 2026" / "27 Oct 2026"; opts.year false: "27 Okt". */
  function day(v, opts, tz) {
    var p = parts(v, tz);
    if (!p) return "";
    return p.d + " " + months(opts && opts.long)[p.mo - 1] + (opts && opts.year === false ? "" : " " + p.y);
  }

  /** The day of an instant in the person's zone as YYYY-MM-DD (what "today" is for them). */
  function dayOf(v, tz) {
    var p = parts(v, tz);
    return p ? p.y + "-" + pad(p.mo) + "-" + pad(p.d) : "";
  }

  /** An instant as the person's wall clock: a Date whose local fields (getHours, getDate, …) are the time in their zone,
   *  for views that lay out days and hours with local Date arithmetic (the calendar, the Gantt). An invalid Date for no
   *  instant. instant() turns such a wall clock back into the real instant. */
  function wall(v, tz) {
    var d = toDate(v), p = d && parts(d, tz);
    if (!p) return new Date(NaN);
    return new Date(p.y, p.mo - 1, p.d, p.h, p.mi, d.getUTCSeconds(), d.getUTCMilliseconds());
  }

  /** The instant a wall clock w (local fields read as the person's zone) stands for; w itself when it is no Date. */
  function instant(w, tz) {
    if (!(w instanceof Date) || isNaN(w.getTime())) return w;
    var want = Date.UTC(w.getFullYear(), w.getMonth(), w.getDate(), w.getHours(), w.getMinutes(), w.getSeconds(), w.getMilliseconds()), at = want;
    for (var i = 0; i < 3; i++) { // the zone's offset at the instant itself (daylight saving moves it)
      var g = new Date(at), p = parts(g, tz);
      if (!p) return w;
      var got = Date.UTC(p.y, p.mo - 1, p.d, p.h, p.mi, g.getUTCSeconds(), g.getUTCMilliseconds());
      if (got === want) break;
      at += want - got;
    }
    return new Date(at);
  }

  /** Zones for a picker: Indonesia's first, then every zone the browser knows (or just Indonesia's). */
  function zones() {
    var all = [];
    try { if (Intl.supportedValuesOf) all = Intl.supportedValuesOf("timeZone"); } catch (e) { all = []; }
    var out = HOME_ZONES.slice();
    all.forEach(function (z) { if (out.indexOf(z) < 0) out.push(z); });
    if (out.indexOf("UTC") < 0) out.push("UTC");
    return out;
  }

  /** The keys looked up this session without an entry in the current language (sorted). */
  function missing() { return Object.keys(seen).sort(); }

  var api = {
    set: set, restore: restore, language: language, timeZone: timeZone, t: t, add: add, L: L, text: text, langOf: langOf,
    months: months, days: days, date: date, dateTime: dateTime, time: time, day: day, dayOf: dayOf, parts: parts, wall: wall, instant: instant, zones: zones,
    validZone: validZone, missing: missing, catalogue: function (lang) { return catalogues[lang] || {}; },
    HOME_ZONES: HOME_ZONES, CACHE: CACHE
  };
  global.RangkaI18n = api;
  restore();
  if (typeof module !== "undefined" && module.exports) module.exports = api;
})(typeof window !== "undefined" ? window : globalThis);
