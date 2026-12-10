/* Rangka end-user app: scheduled report and dashboard delivery (contract 0121 §9).
 *
 * RangkaApp.DeliveryDialog({source, defaultName, schedule, onClose, onSaved}) — "Jadwalkan kiriman": Nama, Kapan (Setiap
 * hari / Setiap minggu with the day / Setiap bulan with the date, and the hour; "Lainnya" takes a cron text), Kirim
 * lewat (Email / WhatsApp), Bentuk (PDF / Excel / Ringkasan teks; WhatsApp offers only Ringkasan teks), Penerima (the
 * caller; a view manager, GET /schedules can_send_to_others, picks up to 20 members) and "Pratinjau ringkasan" from
 * POST /schedules/preview. Saving is POST /schedules (PATCH /schedules/{id} for `schedule`). The answer's warnings are
 * shown in the dialog, which then offers only "Tutup".
 *
 * RangkaApp.DeliveryButton({source, dateRange, defaultName}) — the "Jadwalkan kiriman" button that opens the dialog, for the
 * dashboard page and a Laporan report. Nothing when the kernel has no schedules or the page is read only.
 *
 * RangkaApp.SchedulesPage() — #/kiriman, Kiriman terjadwal: the schedules the caller sees (GET /schedules) with what,
 * when (in words), how, to whom, the next and last run and its counts; Ubah, Jeda / Lanjutkan, Kirim sekarang, Hapus
 * and Riwayat (GET /schedules/{id}/sends) where can_edit, and "Berhenti menerima" where receiving.
 *
 * Pure helpers (test/kiriman.test.js): buildCron, parseCron, cronWords, cronProblem, validateSchedule, channelLabel,
 * formatLabel, formatsFor, reasonLabel, stateLabel, warningText, resultText, dateTime, scheduleBody, formFromSchedule,
 * sourceHash, sourceParams, toggleRecipient, scheduleError.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};
  var MAX_RECIPIENTS = 20, NAME_MAX = 80;
  var DAYS = ["Minggu", "Senin", "Selasa", "Rabu", "Kamis", "Jumat", "Sabtu"];
  var DAYS_SHORT = ["Min", "Sen", "Sel", "Rab", "Kam", "Jum", "Sab"];
  var MONTHS_SHORT = ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"];
  var CHANNELS = { email: "Email", whatsapp: "WhatsApp", sms: "SMS" };
  // WhatsApp and SMS carry the summary text only, to the phone of the recipient's member record (contract 0136 §4)
  function textOnly(channel) { return channel === "whatsapp" || channel === "sms"; }
  // label maps are read at call time through T(), so a language switch applies
  function FORMATS() { return { pdf: "PDF", xlsx: "Excel", text: T("Ringkasan teks") }; }
  function REASONS() {
    return {
      not_member: T("Bukan anggota lagi"),
      cannot_open: T("Tidak bisa membuka sumbernya"),
      cannot_export: T("Tidak boleh mengunduh"),
      no_phone: T("Tidak ada nomor WhatsApp"),
      source_gone: T("Sumbernya sudah tidak ada"),
      view_unusable: T("Tampilannya tidak bisa dipakai"),
      log: T("Dicatat saja (pengiriman belum disetel)"),
      pdf_unavailable: T("PDF belum tersedia, dikirim sebagai halaman HTML")
    };
  }
  function STATES() { return { sent: T("Terkirim"), skipped: T("Dilewati"), failed: T("Gagal") }; }
  function WARNINGS(name) {
    var v = { name: name };
    return {
      recipient_cannot_open: T("{name} belum bisa membuka sumbernya sekarang.", v),
      recipient_cannot_export: T("{name} belum boleh mengunduh, jadi berkasnya tidak akan dikirim.", v),
      recipient_no_phone: T("{name} belum punya nomor WhatsApp di data anggotanya.", v)
    };
  }
  // names of days and months in the person's language (contract 0125 §6), else Indonesian
  function I18N() { return global.RangkaI18n || null; }
  function dayNames() { var I = I18N(); return I && I.days ? I.days() : DAYS; }
  function dayShort() { var I = I18N(); return I && I.days ? I.days().map(function (x) { return x.slice(0, 3); }) : DAYS_SHORT; }
  function monthShort() { var I = I18N(); return I && I.months ? I.months(false) : MONTHS_SHORT; }

  function pad(n) { return (n < 10 ? "0" : "") + n; }
  function int(s) { return /^\d+$/.test(String(s)) ? parseInt(s, 10) : NaN; }
  function clamp(n, lo, hi, dflt) { n = Number(n); return isFinite(n) && n === Math.floor(n) && n >= lo && n <= hi ? n : dflt; }

  /* ================================================================ pure helpers */

  /** The friendly form {freq: daily|weekly|monthly|custom, hour, minute, dow (0 = Minggu), dom, cron} as a cron string. */
  function buildCron(f) {
    f = f || {};
    if (f.freq === "custom") return String(f.cron || "").trim().replace(/\s+/g, " ");
    var m = clamp(f.minute, 0, 59, 0), hr = clamp(f.hour, 0, 23, 7);
    if (f.freq === "weekly") return m + " " + hr + " * * " + clamp(f.dow, 0, 6, 1);
    if (f.freq === "monthly") return m + " " + hr + " " + clamp(f.dom, 1, 31, 1) + " * *";
    return m + " " + hr + " * * *";
  }

  /** A cron back into the friendly form when it is one of its shapes; anything else is {freq: "custom", cron}. */
  function parseCron(spec) {
    var s = String(spec || "").trim(), base = { hour: 7, minute: 0, dow: 1, dom: 1, cron: s };
    if (s === "@daily") return Object.assign(base, { freq: "daily", hour: 0, minute: 0 });
    if (s === "@weekly") return Object.assign(base, { freq: "weekly", hour: 0, minute: 0, dow: 0 });
    if (s === "@monthly") return Object.assign(base, { freq: "monthly", hour: 0, minute: 0, dom: 1 });
    var p = s.split(/\s+/);
    if (p.length !== 5) return Object.assign(base, { freq: "custom" });
    var mi = int(p[0]), hr = int(p[1]);
    if (!(mi >= 0 && mi <= 59) || !(hr >= 0 && hr <= 23) || p[3] !== "*") return Object.assign(base, { freq: "custom" });
    var out = Object.assign(base, { hour: hr, minute: mi });
    if (p[2] === "*" && p[4] === "*") return Object.assign(out, { freq: "daily" });
    var dw = int(p[4]);
    if (p[2] === "*" && dw >= 0 && dw <= 7) return Object.assign(out, { freq: "weekly", dow: dw % 7 });
    var dm = int(p[2]);
    if (p[4] === "*" && dm >= 1 && dm <= 31) return Object.assign(out, { freq: "monthly", dom: dm });
    return Object.assign(base, { freq: "custom", hour: 7, minute: 0 });
  }

  function clock(hr, mi) { return pad(hr) + "." + pad(mi); }

  /** A cron in words: "Setiap Senin pukul 07.00", "Setiap hari pukul 07.00", "Setiap tanggal 1 pukul 08.30", else
   *  "Jadwal cron: <spec>". */
  function cronWords(spec) {
    var f = parseCron(spec);
    var time = clock(f.hour, f.minute);
    if (f.freq === "daily") return T("Setiap hari pukul {time}", { time: time });
    if (f.freq === "weekly") return T("Setiap {day} pukul {time}", { day: dayNames()[f.dow], time: time });
    if (f.freq === "monthly") return T("Setiap tanggal {n} pukul {time}", { n: f.dom, time: time });
    return T("Jadwal cron: {cron}", { cron: String(spec || "").trim() });
  }

  /** Why a cron text would be refused, in words; "" when it is fine. The minute must name one minute (the kernel's
   *  cron_too_often): at most one run an hour. */
  function cronProblem(spec) {
    var s = String(spec || "").trim();
    if (!s) return T("Isi jadwalnya.");
    if (s === "@daily" || s === "@weekly" || s === "@monthly") return "";
    var p = s.split(/\s+/);
    if (p.length !== 5) return T("Jadwal cron terdiri dari lima bagian: menit, jam, tanggal, bulan, hari.");
    var mi = int(p[0]);
    if (!(mi >= 0 && mi <= 59)) return T("Menit harus satu angka 0–59: kiriman paling sering sekali sejam.");
    if (!/^[0-9*,\-\/]+$/.test(p[1]) || !/^[0-9*,\-\/]+$/.test(p[2]) || !/^[0-9*,\-\/]+$/.test(p[3]) || !/^[0-9*,\-\/]+$/.test(p[4])) return T("Jadwal cron ini tidak bisa dibaca.");
    return "";
  }

  /** The formats a channel offers: WhatsApp sends text only. */
  function formatsFor(channel) { return textOnly(channel) ? ["text"] : ["pdf", "xlsx", "text"]; }

  /** Problems of a schedule before it is sent: [{field, message}] (empty when it may be saved).
   *  s: {name, cron, channel, format, recipients: [email]}. */
  function validateSchedule(s) {
    s = s || {};
    var out = [], name = String(s.name || "").trim();
    if (!name) out.push({ field: "name", message: T("Beri nama kiriman ini.") });
    else if (name.length > NAME_MAX) out.push({ field: "name", message: T("Nama paling panjang {n} karakter.", { n: NAME_MAX }) });
    var cp = cronProblem(s.cron);
    if (cp) out.push({ field: "cron", message: cp });
    if (!CHANNELS[s.channel]) out.push({ field: "channel", message: T("Pilih kirim lewat Email, WhatsApp atau SMS.") });
    if (!FORMATS()[s.format]) out.push({ field: "format", message: T("Pilih bentuk kirimannya.") });
    else if (s.channel === "whatsapp" && s.format !== "text") out.push({ field: "format", message: T("WhatsApp hanya bisa mengirim ringkasan teks.") });
    else if (s.channel === "sms" && s.format !== "text") out.push({ field: "format", message: T("SMS hanya bisa mengirim ringkasan teks.") });
    var r = s.recipients || [];
    if (!r.length) out.push({ field: "recipients", message: T("Pilih setidaknya satu penerima.") });
    else if (r.length > MAX_RECIPIENTS) out.push({ field: "recipients", message: T("Paling banyak {n} penerima.", { n: MAX_RECIPIENTS }) });
    return out;
  }

  function channelLabel(c) { return CHANNELS[c] || String(c || ""); }
  function formatLabel(f) { return FORMATS()[f] || String(f || ""); }
  function reasonLabel(r) { return r ? REASONS()[r] || String(r) : ""; }
  function stateLabel(s) { return STATES()[s] || String(s || ""); }

  /** One save warning {code, email, message} as a sentence; who: the recipient's name when known. */
  function warningText(w, who, channel) {
    w = w || {};
    var name = who || w.email || T("Penerima");
    if (w.code === "recipient_no_phone" && channel === "sms") return T("{name} belum punya nomor ponsel di data anggotanya.", { name: name });
    var t = WARNINGS(name)[w.code];
    if (t) return t;
    return w.message || name + ": " + (w.code || T("peringatan"));
  }

  /** last_result {sent, skipped, failed} as "3 terkirim, 1 dilewati"; "" before the first run. */
  function resultText(r) {
    if (!r || (r.sent == null && r.skipped == null && r.failed == null)) return "";
    var parts = [];
    if (r.sent) parts.push(T("{n} terkirim", { n: r.sent }));
    if (r.skipped) parts.push(T("{n} dilewati", { n: r.skipped }));
    if (r.failed) parts.push(T("{n} gagal", { n: r.failed }));
    return parts.length ? parts.join(", ") : T("Tidak ada yang dikirim");
  }

  /** The wall clock of a moment in a time zone (else the device's): {y, mo (0-11), d, dow, h, mi}. */
  function wall(date, tz) {
    if (tz && typeof Intl !== "undefined" && Intl.DateTimeFormat) {
      try {
        var parts = {};
        new Intl.DateTimeFormat("en-US", { timeZone: tz, hourCycle: "h23", year: "numeric", month: "numeric", day: "numeric", hour: "numeric", minute: "numeric", weekday: "short" })
          .formatToParts(date).forEach(function (x) { parts[x.type] = x.value; });
        var wd = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"].indexOf(parts.weekday);
        if (wd >= 0) return { y: +parts.year, mo: +parts.month - 1, d: +parts.day, dow: wd, h: +parts.hour % 24, mi: +parts.minute };
      } catch (e) { /* an unknown zone: the device's clock */ }
    }
    return { y: date.getFullYear(), mo: date.getMonth(), d: date.getDate(), dow: date.getDay(), h: date.getHours(), mi: date.getMinutes() };
  }

  /** An RFC 3339 time as "Sen, 14 Des 2026 07.00", in tz (the schedule's time zone) when given; "" for none. */
  function dateTime(iso, tz) {
    if (!iso) return "";
    var d = new Date(iso);
    if (isNaN(d.getTime())) return "";
    var w = wall(d, tz);
    return T("{day}, {d} {month} {y} {time}", { day: dayShort()[w.dow], d: w.d, month: monthShort()[w.mo], y: w.y, time: clock(w.h, w.mi) });
  }

  /** A report's parameters as the kernel takes them: text values, empty ones left out. */
  function sourceParams(values) {
    var out = {};
    Object.keys(values || {}).forEach(function (k) {
      var v = values[k];
      if (v === "" || v == null) return;
      out[k] = String(v);
    });
    return out;
  }

  /** The body of POST /schedules from the dialog's state: f {name, freq, hour, minute, dow, dom, cron, channel, format,
   *  recipients, enabled}. */
  /** A dashboard source with a date range relative to each send (contract 0122 x 0121): range replaces the period;
   *  "" keeps the source as it is (its period, else the dashboard's default). */
  function withRange(source, range) {
    if (!source || source.kind !== "dashboard" || !range) return source;
    var out = Object.assign({}, source, { range: range });
    delete out.period;
    return out;
  }

  /** The choices of a dashboard schedule's date range: the period, else a range relative to the send. */
  function rangeOptions(days) {
    return [{ value: "", label: days ? T("{n} hari terakhir", { n: days }) : T("Periode bawaan dasbor") },
      { value: "yesterday", label: T("Kemarin") }, { value: "this_week", label: T("Minggu ini") }, { value: "last_week", label: T("Minggu lalu") },
      { value: "this_month", label: T("Bulan ini") }, { value: "last_month", label: T("Bulan lalu") }];
  }

  function scheduleBody(f, source) {
    var channel = CHANNELS[f.channel] ? f.channel : "email";
    return {
      name: String(f.name || "").trim(),
      source: source,
      cron: buildCron(f),
      channel: channel,
      format: textOnly(channel) ? "text" : f.format || "pdf",
      recipients: (f.recipients || []).slice(),
      enabled: f.enabled !== false
    };
  }

  /** The dialog's starting state: from an existing schedule, else defaults for me (the caller's e-mail). */
  function formFromSchedule(s, defaultName, me) {
    if (s) {
      var c = parseCron(s.cron);
      return Object.assign(c, { name: s.name || "", channel: s.channel || "email", format: s.format || "pdf", enabled: s.enabled !== false,
        recipients: (s.recipients || []).map(function (r) { return r.email; }) });
    }
    return { name: String(defaultName || "").slice(0, NAME_MAX), freq: "weekly", hour: 7, minute: 0, dow: 1, dom: 1, cron: "0 7 * * 1",
      channel: "email", format: "pdf", enabled: true, recipients: me ? [String(me).toLowerCase()] : [] };
  }

  /** The app's page of a schedule's source. */
  function sourceHash(src) {
    src = src || {};
    if (src.kind === "dashboard" && src.name) return "#/d/" + encodeURIComponent(src.name);
    if (src.kind === "report" && src.name) {
      var p = src.params || {}, q = Object.keys(p).filter(function (k) { return p[k] !== "" && p[k] != null; })
        .map(function (k) { return "p." + encodeURIComponent(k) + "=" + encodeURIComponent(p[k]); });
      return "#/laporan/" + encodeURIComponent(src.name) + (q.length ? "?" + q.join("&") : "");
    }
    if (src.kind === "view" && src.model) return "#/r/" + encodeURIComponent(src.model);
    return "";
  }

  /** The recipients with email added, or removed when it is there; at most 20, lower case. */
  function toggleRecipient(list, email) {
    list = list || [];
    var e = String(email || "").toLowerCase();
    if (!e) return list;
    if (list.indexOf(e) >= 0) return list.filter(function (x) { return x !== e; });
    return list.length >= MAX_RECIPIENTS ? list : list.concat([e]);
  }

  /** The message for a refused request, in the kernel's words where it has them. */
  function scheduleError(e) {
    if (!e) return "";
    if (e.status === 0) return T("Server tidak terjangkau. Coba lagi.");
    if (e.status === 422 || e.status === 409 || e.status === 400) {
      var errs = (e.body && e.body.errors) || [];
      if (errs.length) return errs.map(function (x) { return x.message; }).filter(Boolean).join(" ");
      if (e.body && e.body.error && e.body.error.message) return e.body.error.message;
    }
    if (e.status === 403) return e.message && e.code !== "permission_denied" ? e.message : T("Kamu tidak punya akses untuk ini.");
    if (e.status === 404) return T("Kiriman ini sudah tidak ada.");
    return e.message || T("Permintaan gagal. Coba lagi.");
  }

  RA.kiriman = { buildCron: buildCron, parseCron: parseCron, cronWords: cronWords, cronProblem: cronProblem, validateSchedule: validateSchedule,
    channelLabel: channelLabel, formatLabel: formatLabel, formatsFor: formatsFor, reasonLabel: reasonLabel, stateLabel: stateLabel,
    warningText: warningText, resultText: resultText, dateTime: dateTime, scheduleBody: scheduleBody, formFromSchedule: formFromSchedule,
    sourceHash: sourceHash, sourceParams: sourceParams, withRange: withRange, rangeOptions: rangeOptions, toggleRecipient: toggleRecipient, scheduleError: scheduleError,
    DAYS: DAYS, MAX_RECIPIENTS: MAX_RECIPIENTS, NAME_MAX: NAME_MAX };

  /* ================================================================ browser only from here */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useContext = React.useContext, useRef = React.useRef;

  function missingRoute(e) { return !!(global.RangkaAppAPI && global.RangkaAppAPI.isMissingRoute && global.RangkaAppAPI.isMissingRoute(e)); }
  var seqId = 0;
  function useId(prefix) { var r = useRef(null); if (!r.current) r.current = prefix + "-" + (++seqId); return r.current; }

  /** A controlled group of radio buttons with a visible legend. */
  function Radios(p) {
    return h("fieldset", { className: "ap-kr-radios" }, h("legend", null, p.legend),
      h("div", { className: "ap-kr-radio-row" }, p.options.map(function (o) {
        return h("label", { key: o.value, className: "rk-check" },
          h("input", { type: "radio", className: "rk-radio", name: p.name, value: o.value, checked: p.value === o.value, disabled: p.disabled,
            onChange: function () { p.onChange(o.value); } }),
          h("span", null, o.label));
      })),
      p.hint ? h("p", { className: "ap-kr-hint" }, p.hint) : null);
  }

  /** Penerima for a view manager: search the members, tick up to 20. */
  function MemberPicker(p) {
    var qs = useState(""), q = qs[0], setQ = qs[1];
    var members = p.members || [], ql = q.trim().toLowerCase();
    var shown = members.filter(function (m) { return !ql || ((m.name || "") + " " + m.email).toLowerCase().indexOf(ql) >= 0; }).slice(0, 50);
    var byEmail = {};
    members.forEach(function (m) { byEmail[String(m.email).toLowerCase()] = m; });
    return h("fieldset", { className: "ap-kr-people" }, h("legend", null, T("Penerima")),
      p.value.length ? h("ul", { className: "ap-kr-picked", "aria-label": T("Penerima yang dipilih") }, p.value.map(function (e) {
        var m = byEmail[e], nm = (m && m.name) || e;
        return h("li", { key: e }, h("span", null, nm),
          h("button", { type: "button", className: "ap-kr-unpick", "aria-label": T("Hapus {name} dari penerima", { name: nm }), disabled: p.disabled,
            onClick: function () { p.onChange(toggleRecipient(p.value, e)); } }, "×"));
      })) : null,
      h(R.Field, { id: p.id + "-q", label: T("Cari anggota"), value: q, autoComplete: "off", placeholder: T("Ketik nama atau email…"),
        hint: T("Paling banyak {n} orang. Setiap orang menerima angka yang boleh dia lihat.", { n: MAX_RECIPIENTS }), onChange: function (ev) { setQ(ev.target.value); } }),
      p.loading ? h("p", { className: "ap-kr-hint" }, T("Memuat anggota…")) :
        h("ul", { className: "ap-kr-found", "aria-label": T("Anggota") }, shown.length ? shown.map(function (m) {
          var e = String(m.email).toLowerCase(), on = p.value.indexOf(e) >= 0;
          return h("li", { key: e }, h(R.Checkbox, { id: p.id + "-m-" + e.replace(/[^a-z0-9]/g, "_"), label: m.name || e, hint: m.name ? e : undefined, checked: on,
            disabled: p.disabled || (!on && p.value.length >= MAX_RECIPIENTS), onChange: function () { p.onChange(toggleRecipient(p.value, e)); } }));
        }) : h("li", { className: "ap-kr-hint" }, T("Tidak ada anggota yang cocok"))));
  }

  function ScheduleDialog(p) {
    var ctx = useContext(RA.Ctx), api = ctx.api, me = (ctx.me && ctx.me.email) || "";
    var editing = p.schedule || null;
    var rs = useState(""), range = rs[0], setRange = rs[1]; // a dashboard's date range relative to the send (contract 0122)
    var offerRange = !editing && p.dateRange && p.source && p.source.kind === "dashboard";
    var source = editing ? editing.source : withRange(p.source, offerRange ? range : "");
    var id = useId("ap-kr");
    var fs = useState(function () { return formFromSchedule(editing, p.defaultName, me); }), f = fs[0], setF = fs[1];
    var os = useState(null), others = os[0], setOthers = os[1]; // can_send_to_others, null while loading
    var ms = useState(null), members = ms[0], setMembers = ms[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var es = useState(""), err = es[0], setErr = es[1];
    var fe = useState({}), fieldErr = fe[0], setFieldErr = fe[1];
    var ws = useState(null), warned = ws[0], setWarned = ws[1];
    var pv = useState(null), preview = pv[0], setPreview = pv[1]; // {busy} | {subject, text} | {error}

    useEffect(function () {
      var dead = false;
      api.schedules().then(function (r) {
        if (dead) return;
        var can = !!(r && r.can_send_to_others);
        setOthers(can);
        if (can && ctx.me && ctx.me.org) {
          api.orgMembers(ctx.me.org).then(function (x) { if (!dead) setMembers(((x && x.data) || []).filter(function (m) { return m && m.email; })); },
            function () { if (!dead) setMembers([]); });
        }
      }, function () { if (!dead) setOthers(false); });
      return function () { dead = true; };
    }, []);

    function set(patch) {
      setF(function (cur) {
        var n = Object.assign({}, cur, patch);
        if (textOnly(n.channel)) n.format = "text";
        return n;
      });
      setPreview(function (x) { return x && patch.channel ? null : x; });
    }
    function close() { if (!busy) p.onClose(); }

    function runPreview() {
      setPreview({ busy: true });
      api.schedulePreview({ source: source, format: textOnly(f.channel) ? "text" : f.format }).then(function (r) {
        setPreview({ subject: (r && r.subject) || "", text: (r && r.text) || "" });
      }, function (e) { setPreview({ error: scheduleError(e) }); });
    }

    function save(e) {
      if (e && e.preventDefault) e.preventDefault();
      if (busy || warned) return;
      var body = scheduleBody(f, source);
      var probs = validateSchedule(body), fm = {};
      probs.forEach(function (x) { if (!fm[x.field]) fm[x.field] = x.message; });
      setFieldErr(fm);
      if (probs.length) { setErr(probs[0].message); return; }
      setBusy(true);
      setErr("");
      var call = editing ? api.updateSchedule(editing.id, { name: body.name, cron: body.cron, channel: body.channel, format: body.format, recipients: body.recipients })
        : api.createSchedule(body);
      call.then(function (r) {
        setBusy(false);
        if (p.onSaved) p.onSaved(r);
        var w = (r && r.warnings) || [];
        if (w.length) { setWarned({ schedule: r, warnings: w }); return; }
        ctx.toast("ok", editing ? T("Kiriman disimpan") : T("Kiriman dijadwalkan"), r ? cronWords(r.cron) : "");
        p.onClose();
      }, function (x) {
        setBusy(false);
        var fm2 = {};
        ((x && x.body && x.body.errors) || []).forEach(function (y) { if (y && y.field && !fm2[y.field]) fm2[y.field] = y.message; });
        setFieldErr(fm2);
        setErr(scheduleError(x));
      });
    }

    var title = editing ? T("Ubah kiriman") : T("Jadwalkan kiriman");
    if (warned) {
      var names = {};
      ((warned.schedule && warned.schedule.recipients) || []).forEach(function (r) { names[r.email] = r.name; });
      return h(R.Dialog, { title: title, className: "ap-kr-dialog", onClose: p.onClose, footer: [
        h(R.Button, { key: "t", variant: "primary", autoFocus: true, onClick: p.onClose }, T("Tutup"))] },
        h("div", { className: "ap-kr-warn" },
          h(R.Alert, { tone: "warn", title: editing ? T("Kiriman disimpan, dengan catatan") : T("Kiriman dijadwalkan, dengan catatan") },
            h("ul", { className: "ap-kr-warn-list" }, warned.warnings.map(function (w, i) {
              return h("li", { key: i }, warningText(w, names[w.email], warned.schedule && warned.schedule.channel));
            })),
            h("p", null, T("Hak akses bisa berubah sebelum waktunya. Saat dikirim, penerima yang belum bisa akan dilewati.")))));
    }

    var freqOpts = [{ value: "daily", label: T("Setiap hari") }, { value: "weekly", label: T("Setiap minggu") }, { value: "monthly", label: T("Setiap bulan") }, { value: "custom", label: T("Lainnya (cron)") }];
    var dayOpts = dayNames().map(function (d, i) { return { value: String(i), label: d }; });
    // Senin first, as an Indonesian week reads
    dayOpts = dayOpts.slice(1).concat(dayOpts.slice(0, 1));
    var domOpts = [];
    for (var i = 1; i <= 31; i++) domOpts.push({ value: String(i), label: String(i) });
    var timeVal = pad(clamp(f.hour, 0, 23, 7)) + ":" + pad(clamp(f.minute, 0, 59, 0));
    var formats = formatsFor(f.channel).map(function (k) { return { value: k, label: formatLabel(k) }; });
    var recipientsPart = others === null ? h("p", { className: "ap-kr-hint" }, T("Memuat penerima…"))
      : others ? h(MemberPicker, { id: id, members: members || [], loading: members === null, value: f.recipients, disabled: busy, onChange: function (v) { set({ recipients: v }); } })
      : h("div", { className: "ap-kr-me" }, h("span", { className: "ap-kr-label" }, T("Penerima")),
          h("p", null, T("Kamu sendiri"), me ? h("span", { className: "ap-muted" }, " · " + me) : null),
          h("p", { className: "ap-kr-hint" }, T("Mengirim ke anggota lain hanya bisa oleh pemilik usaha atau kantor pusat.")));

    return h(R.Dialog, { title: title, className: "ap-kr-dialog", onClose: close, footer: [
      h(R.Button, { key: "c", variant: "quiet", disabled: busy, onClick: close }, T("Batal")),
      h(R.Button, { key: "o", variant: "primary", loading: busy, disabled: busy, onClick: save }, editing ? T("Simpan") : T("Jadwalkan"))] },
      h("form", { className: "ap-kr-form", onSubmit: save, noValidate: true, "aria-label": title },
        err ? h(R.Alert, { tone: "bad", title: err }) : null,
        h(R.Field, { id: id + "-name", label: T("Nama"), value: f.name, maxLength: NAME_MAX, autoComplete: "off", autoFocus: true, required: true,
          placeholder: T("mis. Ringkasan penjualan mingguan"), error: fieldErr.name, onChange: function (ev) { set({ name: ev.target.value }); } }),
        h("div", { className: "ap-kr-when" },
          h(R.NativeSelect, { id: id + "-freq", label: T("Kapan"), value: f.freq, options: freqOpts, disabled: busy, onChange: function (ev) {
            var v = ev.target.value;
            set(v === "custom" ? { freq: v, cron: f.freq === "custom" ? f.cron : buildCron(f) } : { freq: v });
          } }),
          f.freq === "weekly" ? h(R.NativeSelect, { id: id + "-dow", label: T("Hari"), value: String(f.dow), options: dayOpts, disabled: busy,
            onChange: function (ev) { set({ dow: Number(ev.target.value) }); } }) : null,
          f.freq === "monthly" ? h(R.NativeSelect, { id: id + "-dom", label: T("Tanggal"), value: String(f.dom), options: domOpts, disabled: busy,
            onChange: function (ev) { set({ dom: Number(ev.target.value) }); } }) : null,
          f.freq !== "custom" ? h(R.Field, { id: id + "-time", label: T("Jam"), type: "time", step: 60, value: timeVal, disabled: busy, required: true,
            onChange: function (ev) {
              var m = /^(\d{1,2}):(\d{2})/.exec(ev.target.value || "");
              if (m) set({ hour: Number(m[1]), minute: Number(m[2]) });
            } }) : null),
        f.freq === "custom" ? h(R.Field, { id: id + "-cron", label: T("Jadwal cron"), value: f.cron, autoComplete: "off", spellCheck: false, disabled: busy,
          placeholder: "0 7 * * 1", error: fieldErr.cron, hint: fieldErr.cron ? undefined : T("Lima bagian: menit jam tanggal bulan hari. Menit harus satu angka."),
          onChange: function (ev) { set({ cron: ev.target.value }); } }) : fieldErr.cron ? h("p", { className: "ap-kr-field-err" }, fieldErr.cron) : null,
        h("p", { className: "ap-kr-hint", "aria-live": "polite" }, cronProblem(buildCron(f)) ? "" : cronWords(buildCron(f)) + (editing && editing.timezone ? " (" + editing.timezone + ")" : "")),
        offerRange ? h(R.NativeSelect, { id: id + "-range", label: T("Rentang data"), value: range, options: rangeOptions(p.source.period), disabled: busy,
          hint: p.source.outlet ? T("Hanya outlet {outlet}, seperti saringan dasbor sekarang.", { outlet: p.source.outlet }) : undefined,
          onChange: function (ev) { setRange(ev.target.value); setPreview(null); } }) : null,
        h(Radios, { legend: T("Kirim lewat"), name: id + "-ch", value: f.channel, disabled: busy, options: [{ value: "email", label: "Email" }, { value: "whatsapp", label: "WhatsApp" }, { value: "sms", label: "SMS" }],
          onChange: function (v) { set({ channel: v }); } }),
        h(Radios, { legend: T("Bentuk"), name: id + "-fmt", value: textOnly(f.channel) ? "text" : f.format, disabled: busy, options: formats,
          hint: f.channel === "whatsapp" ? T("WhatsApp hanya mengirim ringkasan teks, ke nomor di data anggota penerima.") :
            f.channel === "sms" ? T("SMS hanya mengirim ringkasan teks, ke nomor di data anggota penerima.") : T("Ringkasan teks selalu ada di badan email."),
          onChange: function (v) { set({ format: v }); } }),
        fieldErr.format ? h("p", { className: "ap-kr-field-err" }, fieldErr.format) : null,
        recipientsPart,
        fieldErr.recipients ? h("p", { className: "ap-kr-field-err" }, fieldErr.recipients) : null,
        h("div", { className: "ap-kr-preview" },
          h(R.Button, { type: "button", icon: "eye", disabled: busy || (preview && preview.busy), loading: !!(preview && preview.busy), onClick: runPreview }, T("Pratinjau ringkasan")),
          h("div", { "aria-live": "polite" },
            preview && preview.error ? h("p", { className: "ap-kr-field-err" }, preview.error) : null,
            preview && preview.text != null ? h("div", { className: "ap-kr-preview-box" },
              preview.subject ? h("b", null, preview.subject) : null,
              h("pre", { className: "ap-kr-pre", tabIndex: 0, "aria-label": T("Pratinjau ringkasan") }, preview.text)) : null))));
  }

  /** The "Jadwalkan kiriman" button with its dialog; nothing without the kernel's schedules or while read only. */
  function ScheduleButton(p) {
    var ctx = useContext(RA.Ctx);
    var os = useState(false), open = os[0], setOpen = os[1];
    if (!ctx || !ctx.features || !ctx.features.schedules || ctx.readOnly) return null;
    return h(React.Fragment, null,
      h(R.Button, { icon: "send", className: "ap-kr-btn", onClick: function () { setOpen(true); } }, T("Jadwalkan kiriman")),
      open ? h(ScheduleDialog, { source: p.source, dateRange: p.dateRange, defaultName: p.defaultName, onClose: function () { setOpen(false); } }) : null);
  }

  /** Riwayat: the latest sends of one schedule. */
  function Sends(p) {
    var ctx = useContext(RA.Ctx);
    var ds = useState(null), data = ds[0], setData = ds[1];
    var es = useState(null), err = es[0], setErr = es[1];
    useEffect(function () {
      var dead = false;
      ctx.api.scheduleSends(p.schedule.id).then(function (r) { if (!dead) setData((r && r.data) || []); }, function (e) { if (!dead) setErr(e); });
      return function () { dead = true; };
    }, [p.schedule.id]);
    var names = {};
    (p.schedule.recipients || []).forEach(function (r) { names[r.email] = r.name; });
    var tz = p.schedule.timezone;
    if (err) return h("p", { className: "ap-kr-field-err", role: "alert" }, scheduleError(err));
    if (!data) return h(R.Skeleton, { variant: "text", lines: 3 });
    if (!data.length) return h("p", { className: "ap-kr-hint" }, T("Belum pernah dikirim."));
    return h("div", { className: "ap-kr-sends", tabIndex: 0, role: "region", "aria-label": T("Riwayat {name}", { name: p.schedule.name }) },
      h("table", { className: "ap-kr-table" },
        h("thead", null, h("tr", null, [T("Jadwal"), T("Penerima"), T("Hasil"), T("Alasan")].map(function (c, i) { return h("th", { key: i, scope: "col" }, c); }))),
        h("tbody", null, data.map(function (s, i) {
          return h("tr", { key: i },
            h("td", null, dateTime(s.slot, tz)),
            h("td", null, names[s.recipient] || s.recipient),
            h("td", null, h(R.Lozenge, { tone: s.state === "sent" ? "ok" : s.state === "failed" ? "bad" : "warn" }, stateLabel(s.state))),
            h("td", null, reasonLabel(s.reason)));
        }))));
  }

  function ScheduleItem(p) {
    var s = p.schedule, busy = p.busy;
    var hs = useState(false), hist = hs[0], setHist = hs[1];
    var recips = (s.recipients || []).map(function (r) { return (r.name || r.email) + (r.member === false ? T(" (bukan anggota lagi)") : ""); });
    var last = resultText(s.last_result);
    var href = sourceHash(s.source);
    var tz = s.timezone;
    return h("li", { className: "ap-kr-item" + (s.enabled ? "" : " is-paused"), "data-id": s.id },
      h("div", { className: "ap-kr-item-head" },
        h("h2", { className: "ap-kr-item-name" }, s.name),
        h(R.Lozenge, { tone: s.enabled ? "ok" : "default" }, s.enabled ? T("Aktif") : T("Dijeda"))),
      h("dl", { className: "ap-kr-facts" },
        h("dt", null, T("Isi")), h("dd", null, href ? h("a", { href: href }, s.source_label || href) : s.source_label || "—"),
        h("dt", null, T("Kapan")), h("dd", null, cronWords(s.cron) + (tz ? " (" + tz + ")" : "")),
        h("dt", null, T("Lewat")), h("dd", null, channelLabel(s.channel) + " · " + formatLabel(s.format)),
        h("dt", null, T("Penerima")), h("dd", null, recips.join(", ") || "—"),
        h("dt", null, T("Berikutnya")), h("dd", null, s.enabled ? dateTime(s.next_run_at, tz) || "—" : T("Dijeda")),
        h("dt", null, T("Terakhir")), h("dd", null, s.last_run_at ? dateTime(s.last_run_at, tz) + (last ? " · " + last : "") : T("Belum pernah"))),
      h("div", { className: "ap-kr-acts" },
        s.can_edit ? h(R.Button, { size: "sm", icon: "edit", disabled: busy, onClick: function () { p.onEdit(s); }, "aria-label": T("Ubah {name}", { name: s.name }) }, T("Ubah")) : null,
        s.can_edit ? h(R.Button, { size: "sm", disabled: busy, onClick: function () { p.onToggle(s); }, "aria-label": s.enabled ? T("Jeda {name}", { name: s.name }) : T("Lanjutkan {name}", { name: s.name }) }, s.enabled ? T("Jeda") : T("Lanjutkan")) : null,
        s.can_edit ? h(R.Button, { size: "sm", icon: "send", disabled: busy, onClick: function () { p.onRun(s); }, "aria-label": T("Kirim sekarang: {name}", { name: s.name }) }, T("Kirim sekarang")) : null,
        s.can_edit ? h(R.Button, { size: "sm", icon: "history", "aria-expanded": hist ? "true" : "false", onClick: function () { setHist(!hist); }, "aria-label": T("Riwayat {name}", { name: s.name }) }, T("Riwayat")) : null,
        s.receiving ? h(R.Button, { size: "sm", variant: "quiet", disabled: busy, onClick: function () { p.onLeave(s); }, "aria-label": T("Berhenti menerima {name}", { name: s.name }) }, T("Berhenti menerima")) : null,
        s.can_edit ? h(R.Button, { size: "sm", variant: "quiet", icon: "delete", disabled: busy, onClick: function () { p.onDelete(s); }, "aria-label": T("Hapus {name}", { name: s.name }) }, T("Hapus")) : null),
      hist ? h(Sends, { schedule: s }) : null);
  }

  function SchedulesPage() {
    var ctx = useContext(RA.Ctx), api = ctx.api;
    var ds = useState(null), data = ds[0], setData = ds[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var ks = useState(0), tick = ks[0], setTick = ks[1];
    var bs = useState(""), busy = bs[0], setBusy = bs[1];
    var eds = useState(null), editing = eds[0], setEditing = eds[1];
    var dls = useState(null), deleting = dls[0], setDeleting = dls[1];
    var seq = useRef(0);
    useEffect(function () {
      var mine = ++seq.current;
      api.schedules().then(function (r) { if (mine === seq.current) { setData((r && r.data) || []); setErr(null); } },
        function (e) { if (mine === seq.current) setErr(e); });
    }, [tick, ctx.me && ctx.me.org]);
    function reload() { setTick(function (x) { return x + 1; }); }
    function act(s, promise, ok, okBody) {
      setBusy(s.id);
      promise.then(function () { setBusy(""); if (ok) ctx.toast("ok", ok, okBody || ""); reload(); },
        function (e) { setBusy(""); ctx.toast("bad", T("Kiriman tidak bisa diubah"), scheduleError(e)); reload(); });
    }
    var ro = !!ctx.readOnly;
    var body;
    if (err && missingRoute(err)) body = h(R.EmptyState, { title: T("Kiriman terjadwal belum tersedia") }, T("Server ini belum mendukung kiriman terjadwal."));
    else if (err) body = h(R.Alert, { tone: "bad", title: T("Kiriman terjadwal tidak bisa dimuat"), actions: h(R.Button, { onClick: reload }, T("Coba lagi")) }, scheduleError(err));
    else if (!data) body = h(R.Skeleton, { variant: "card", height: 120 });
    else if (!data.length) body = h(R.EmptyState, { title: T("Belum ada kiriman terjadwal.") },
      T("Buka dasbor, laporan di Laporan, atau tampilan tersimpan, lalu pilih “Jadwalkan kiriman” supaya angkanya datang sendiri lewat email atau WhatsApp."));
    else body = h("ul", { className: "ap-kr-list", "aria-label": T("Kiriman terjadwal") }, data.map(function (s) {
      return h(ScheduleItem, { key: s.id, schedule: Object.assign({}, s, ro ? { can_edit: false, receiving: false } : {}), busy: busy === s.id,
        onEdit: setEditing,
        onToggle: function (x) { act(x, api.updateSchedule(x.id, { enabled: !x.enabled }), x.enabled ? T("Kiriman dijeda") : T("Kiriman dilanjutkan"), x.name); },
        onRun: function (x) { act(x, api.runSchedule(x.id), T("Kiriman sedang diproses"), x.name); },
        onLeave: function (x) { act(x, api.unsubscribeSchedule(x.id), T("Kamu berhenti menerima kiriman ini"), x.name); },
        onDelete: setDeleting });
    }));
    var dialog = null;
    if (editing) dialog = h(ScheduleDialog, { schedule: editing, onClose: function () { setEditing(null); }, onSaved: reload });
    else if (deleting) dialog = h(R.Dialog, { variant: "danger", icon: "warning", title: T("Hapus kiriman “{name}”?", { name: deleting.name }), confirmLabel: T("Ya, hapus"), cancelLabel: T("Kembali"),
      onClose: function () { setDeleting(null); },
      onConfirm: function () { var x = deleting; setDeleting(null); act(x, api.deleteSchedule(x.id), T("Kiriman dihapus"), x.name); } },
      (deleting.recipients || []).length > 1 ? T("Semua penerimanya tidak akan menerima kiriman ini lagi.") : T("Kiriman ini tidak akan dikirim lagi."));
    return h(React.Fragment, null,
      h(R.PageHeader, { title: T("Kiriman terjadwal") }),
      h("div", { className: "rk-shell-content ap-kr-page" }, body), dialog);
  }

  // not RA.ScheduleDialog: that is calendar.js's "Ubah jadwal" (contract 0118), which the Gantt opens too
  RA.DeliveryDialog = ScheduleDialog;
  RA.DeliveryButton = ScheduleButton;
  RA.SchedulesPage = SchedulesPage;
})(window);
