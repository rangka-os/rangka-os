/* Rangka end-user app: auto-repeat on a record (contract 0144 §10) and personal reminders (contract 0145 §10).
 *
 * RangkaApp.RepeatSection({model, name, onOpen}) — the form side panel's "Ulangi" section on a saved record of a
 * submittable model: the repeat in words (GET …/repeat), its next copy and last outcome, and Atur / Ubah, Jeda /
 * Lanjutkan and Hapus for who may (can_edit). onOpen opens the dialog.
 *
 * RangkaApp.RepeatDialog({model, name, record, onClose, onSaved}) — "Ulangi": Ulangi (tiap hari … tiap tahun), Mulai
 * dari (the template's day: its first date field, else today), Sampai (optional), Setelah dibuat (draft or submit),
 * "Beri tahu saya", and the next three days; PUT …/repeat.
 *
 * RangkaApp.ReminderSection({model, name, onOpen}) — the "Pengingat" section: the person's own reminders on the record
 * (GET …/reminders) with Batalkan on a pending one.
 *
 * RangkaApp.ReminderDialog({model, name, onClose, onSaved}) — "Ingatkan saya": quick choices (Nanti sore, Besok pagi,
 * Senin depan) computed from the kernel's now in the person's zone (GET /reminders), a date and a time, a note and
 * "Kirim juga ke WhatsApp" when the kernel can and the person has a phone; POST …/reminders.
 *
 * RangkaApp.ScheduledPage() — #/terjadwal, Terjadwal: tab Pengingat (the person's reminders, pending soonest first,
 * then "Sudah lewat") and tab Pengulangan (GET /repeats).
 *
 * Notes are plain text: drawn as text nodes, never as markup.
 *
 * Pure helpers (test/terjadwal.test.js): addMonths, repeatDay, repeatDays, freqLabel, repeatWords, repeatResult,
 * templateDay, quickTimes, splitLocal, reminderWhen, reminderReason, scheduledError, reminderBody, repeatBody.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};
  var NOTE_MAX = 500;
  var MONTHS_SHORT = ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"];
  // months per cycle, or days for the day cycles (contract 0144 §3)
  var CYCLES = { daily: { d: 1 }, weekly: { d: 7 }, monthly: { m: 1 }, quarterly: { m: 3 }, half_yearly: { m: 6 }, yearly: { m: 12 } };
  var FREQ_ORDER = ["daily", "weekly", "monthly", "quarterly", "half_yearly", "yearly"];

  function I18N() { return global.RangkaI18n || null; }
  function monthShort() { var I = I18N(); return I && I.months ? I.months(false) : MONTHS_SHORT; }
  function pad(n) { return (n < 10 ? "0" : "") + n; }
  function enc(s) { return encodeURIComponent(s); }
  function L(v) { return RA.L ? RA.L(v) : (v && typeof v === "object" ? v.id || v.en || "" : v == null ? "" : String(v)); }

  /* ================================================================ pure helpers */

  function parseDay(s) {
    var m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(String(s || ""));
    if (!m) return null;
    var y = +m[1], mo = +m[2], d = +m[3], t = new Date(Date.UTC(y, mo - 1, d));
    return t.getUTCFullYear() === y && t.getUTCMonth() === mo - 1 && t.getUTCDate() === d ? { y: y, mo: mo, d: d } : null;
  }
  function fmtDay(y, mo, d) { return y + "-" + pad(mo) + "-" + pad(d); }

  /** A day n calendar months later, a day past the end of the month taken to its last day (the kernel's add_months,
   *  contract 0031 §1): addMonths("2027-01-31", 1) is "2027-02-28". "" for a bad day. */
  function addMonths(day, n) {
    var p = parseDay(day);
    if (!p) return "";
    var idx = p.y * 12 + (p.mo - 1) + n, y = Math.floor(idx / 12), mo = idx - y * 12 + 1;
    var last = new Date(Date.UTC(y, mo, 0)).getUTCDate();
    return fmtDay(y, mo, Math.min(p.d, last));
  }

  /** The day of copy k of a repeat that starts on start (contract 0144 §3): anchored to start, never chained. */
  function repeatDay(start, freq, k) {
    var c = CYCLES[freq], p = parseDay(start);
    if (!c || !p) return "";
    if (c.m) return addMonths(start, c.m * k);
    var t = new Date(Date.UTC(p.y, p.mo - 1, p.d + c.d * k));
    return fmtDay(t.getUTCFullYear(), t.getUTCMonth() + 1, t.getUTCDate());
  }

  /** The next n copy days on or after from (YYYY-MM-DD), never copy 0, none after end. */
  function repeatDays(start, freq, from, n, end) {
    var out = [];
    if (!CYCLES[freq] || !parseDay(start)) return out;
    for (var k = 1; k < 100000 && out.length < n; k++) {
      var d = repeatDay(start, freq, k);
      if (!d) break;
      if (end && d > end) break;
      if (!from || d >= from) out.push(d);
    }
    return out;
  }

  function FREQS() {
    return { daily: T("Tiap hari"), weekly: T("Tiap minggu"), monthly: T("Tiap bulan"), quarterly: T("Tiap 3 bulan"), half_yearly: T("Tiap 6 bulan"), yearly: T("Tiap tahun") };
  }
  function freqLabel(f) { return FREQS()[f] || f || ""; }

  /** A calendar day in words: "28 Feb 2027". */
  function dayWords(day) {
    var p = parseDay(day);
    return p ? p.d + " " + monthShort()[p.mo - 1] + " " + p.y : "";
  }

  /** A repeat in words: "Tiap bulan, mulai 31 Jan 2027 · berikutnya 28 Feb 2027", "… · dijeda", "… · selesai". */
  function repeatWords(r) {
    if (!r) return "";
    var s = T("{freq}, mulai {day}", { freq: freqLabel(r.frequency), day: dayWords(r.start_on) });
    if (r.end_on) s += " " + T("sampai {day}", { day: dayWords(r.end_on) });
    if (!r.enabled) return s + " · " + T("dijeda");
    if (!r.next_on) return s + " · " + T("selesai");
    return s + " · " + T("berikutnya {day}", { day: dayWords(r.next_on) });
  }

  function REASONS() {
    return {
      owner_left: T("Pembuatnya sudah tidak di tim ini"),
      source_gone: T("Dokumen sumbernya sudah tidak ada"),
      source_cancelled: T("Dokumen sumbernya dibatalkan"),
      cannot_open: T("Pembuatnya tidak bisa membuka dokumen ini lagi"),
      paused: T("Jadwal usaha sedang dijeda"),
      ended: T("Sudah lewat tanggal selesai"),
      failing: T("Gagal tiga kali berturut-turut"),
      held: T("Menunggu persetujuan")
    };
  }

  /** The last outcome of a repeat in words, "" when it never ran. */
  function repeatResult(last) {
    if (!last) return "";
    var why = REASONS()[last.reason] || "";
    if (last.state === "made") return T("{record} dibuat {day}", { record: last.record || "", day: dayWords(last.on) }) + (why ? " · " + why : "");
    if (last.state === "failed") return T("Gagal {day}", { day: dayWords(last.on) }) + (why ? " · " + why : last.error || last.reason ? " · " + (last.error || last.reason) : "");
    if (last.state === "skipped") return T("Dilewati {day}", { day: dayWords(last.on) }) + (why ? " · " + why : "");
    return why;
  }

  /** The template's day for "Mulai dari": its first date field with a value (posting_date on an invoice), else today. */
  function templateDay(model, record, today) {
    var fields = (model && model.fields) || [];
    for (var i = 0; i < fields.length; i++) {
      var f = fields[i], v = record && f && record[f.name];
      if (f && f.type === "date" && typeof v === "string" && parseDay(v.slice(0, 10))) return v.slice(0, 10);
    }
    return today || "";
  }

  /** The wall clock of an instant in a zone: {y, mo, d, h, mi, wd}. */
  function wallOf(iso, tz) {
    var d = new Date(iso);
    if (isNaN(d.getTime())) return null;
    var I = I18N();
    if (I && I.parts) {
      var p = I.parts(d, tz);
      if (p) return { y: p.y, mo: p.mo, d: p.d, h: p.h, mi: p.mi, wd: p.wd };
    }
    try {
      var out = {};
      new Intl.DateTimeFormat("en-GB", { timeZone: tz || undefined, year: "numeric", month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23", weekday: "short" })
        .formatToParts(d).forEach(function (x) { out[x.type] = x.value; });
      return { y: +out.year, mo: +out.month, d: +out.day, h: +out.hour % 24, mi: +out.minute, wd: ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"].indexOf(out.weekday) };
    } catch (e) {
      return { y: d.getUTCFullYear(), mo: d.getUTCMonth() + 1, d: d.getUTCDate(), h: d.getUTCHours(), mi: d.getUTCMinutes(), wd: d.getUTCDay() };
    }
  }
  function plusDays(w, n) {
    var t = new Date(Date.UTC(w.y, w.mo - 1, w.d + n));
    return fmtDay(t.getUTCFullYear(), t.getUTCMonth() + 1, t.getUTCDate());
  }

  /** The quick choices of "Ingatkan saya" from the kernel's now in the person's zone (contract 0145 §10): Nanti sore
   *  (16.00 today, while it is before 15.00), Besok pagi (09.00), Senin depan (09.00). Each {key, label, local}. */
  function quickTimes(nowIso, tz) {
    var w = wallOf(nowIso, tz), out = [];
    if (!w) return out;
    var today = fmtDay(w.y, w.mo, w.d);
    if (w.h < 15) out.push({ key: "sore", label: T("Nanti sore, 16.00"), local: today + "T16:00" });
    out.push({ key: "besok", label: T("Besok pagi, 09.00"), local: plusDays(w, 1) + "T09:00" });
    var toMon = ((8 - w.wd) % 7) || 7; // the coming Monday; a week ahead on a Monday
    out.push({ key: "senin", label: T("Senin depan, 09.00"), local: plusDays(w, toMon) + "T09:00" });
    return out;
  }

  /** "YYYY-MM-DDTHH:MM" as {date, time}; empty parts for anything else. */
  function splitLocal(s) {
    var m = /^(\d{4}-\d{2}-\d{2})T(\d{2}:\d{2})/.exec(String(s || ""));
    return m ? { date: m[1], time: m[2] } : { date: "", time: "" };
  }

  /** When a reminder fires, in words, in the zone it was set in: "31 Okt 2026 09.00", with the zone when it is not the
   *  person's own ("31 Okt 2026 09.00 (Asia/Jayapura)"). */
  function reminderWhen(r, myZone) {
    if (!r) return "";
    var sp = splitLocal(r.local);
    if (!sp.date) return "";
    var s = dayWords(sp.date) + " " + sp.time.replace(":", (I18N() && I18N().language && I18N().language() === "en") ? ":" : ".");
    return r.timezone && myZone && r.timezone !== myZone ? s + " (" + r.timezone + ")" : s;
  }

  function reminderReason(r) {
    if (!r) return "";
    var m = { no_phone: T("WhatsApp tidak terkirim: data anggotamu tidak punya nomor HP"), log: T("WhatsApp hanya dicatat (pengiriman belum disetel)"),
      not_member: T("Kamu bukan anggota lagi"), cannot_open: T("Kamu tidak bisa membuka dokumen ini lagi"), rate_limited: T("Terlalu banyak pemberitahuan saat itu") };
    return m[r.reason] || "";
  }

  /** A refused request in the kernel's words where it has them. */
  function scheduledError(e) {
    if (!e) return "";
    if (e.status === 0) return T("Server tidak terjangkau. Coba lagi.");
    var errs = (e.body && e.body.errors) || [];
    if (errs.length) return errs.map(function (x) { return x.message; }).filter(Boolean).join(" ");
    if (e.body && e.body.error && e.body.error.message) return e.body.error.message;
    if (e.status === 403) return e.message && e.code !== "permission_denied" ? e.message : T("Kamu tidak punya akses untuk ini.");
    if (e.status === 404) return T("Dokumen ini sudah tidak ada.");
    return e.message || T("Permintaan gagal. Coba lagi.");
  }

  /** The body of POST …/reminders from the dialog's form; {error} when it is incomplete. */
  function reminderBody(f) {
    if (!f || !parseDay(f.date) || !/^\d{2}:\d{2}$/.test(f.time || "")) return { error: T("Pilih tanggal dan jam.") };
    var note = String(f.note || "").trim();
    if (note.length > NOTE_MAX) return { error: T("Catatan paling panjang {n} karakter.", { n: NOTE_MAX }) };
    return { at: f.date + "T" + f.time, note: note, whatsapp: !!f.whatsapp };
  }

  /** The body of PUT …/repeat from the dialog's form; {error} when it is incomplete. */
  function repeatBody(f) {
    if (!f || !CYCLES[f.frequency]) return { error: T("Pilih seberapa sering.") };
    if (!parseDay(f.start_on)) return { error: T("Pilih tanggal mulai.") };
    if (f.end_on && !parseDay(f.end_on)) return { error: T("Tanggal selesai tidak valid.") };
    return { frequency: f.frequency, start_on: f.start_on, end_on: f.end_on || null, submit: !!f.submit, notify: f.notify !== false };
  }

  RA.terjadwal = { addMonths: addMonths, repeatDay: repeatDay, repeatDays: repeatDays, freqLabel: freqLabel, repeatWords: repeatWords,
    repeatResult: repeatResult, templateDay: templateDay, quickTimes: quickTimes, splitLocal: splitLocal, reminderWhen: reminderWhen,
    reminderReason: reminderReason, scheduledError: scheduledError, reminderBody: reminderBody, repeatBody: repeatBody, dayWords: dayWords,
    FREQ_ORDER: FREQ_ORDER, NOTE_MAX: NOTE_MAX };

  /* ================================================================ browser only from here */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useContext = React.useContext, useRef = React.useRef;

  function todayISO() {
    var I = I18N();
    if (I && I.dayOf) return I.dayOf(new Date());
    var d = new Date();
    return d.getFullYear() + "-" + pad(d.getMonth() + 1) + "-" + pad(d.getDate());
  }
  function strip(s) { return RA.comments && RA.comments.stripHidden ? RA.comments.stripHidden(s) : String(s == null ? "" : s); }
  function myZone() { var I = I18N(); return I && I.timeZone ? I.timeZone() : ""; }

  /** "Ulangi" in the side panel. */
  function RepeatSection(p) {
    var ctx = useContext(RA.Ctx), api = ctx.api;
    var ds = useState(null), data = ds[0], setData = ds[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var cs = useState(false), confirm = cs[0], setConfirm = cs[1];
    var ks = useState(0), tick = ks[0], setTick = ks[1];
    useEffect(function () {
      var dead = false;
      api.recordRepeat(p.model, p.name).then(function (r) { if (!dead) { setData(r || { data: null }); setErr(null); } }, function (e) { if (!dead) setErr(e); });
      return function () { dead = true; };
    }, [p.model, p.name, tick]);
    function act(promise, ok) {
      setBusy(true);
      promise.then(function () { setBusy(false); ctx.toast("ok", ok); setTick(function (x) { return x + 1; }); },
        function (e) { setBusy(false); ctx.toast("bad", T("Pengulangan tidak bisa diubah"), scheduledError(e)); });
    }
    if (err) return h("p", { className: "ap-tj-err", role: "alert" }, scheduledError(err));
    if (!data) return h(R.Skeleton, { variant: "text", lines: 2 });
    var r = data.data;
    if (!r) {
      return h("div", { className: "ap-tj-section" },
        h("p", { className: "ap-muted" }, T("Belum diulang otomatis.")),
        data.can_create && !ctx.readOnly ? h(R.Button, { size: "sm", icon: "repeat", onClick: p.onOpen }, T("Ulangi…")) : null);
    }
    var last = repeatResult(r.last_result);
    return h("div", { className: "ap-tj-section", "data-repeat": r.id },
      h("p", { className: "ap-tj-words" }, repeatWords(r)),
      h("p", { className: "ap-muted" }, (r.submit ? T("Salinan langsung diajukan") : T("Salinan disimpan sebagai draf")) + " · " + T("oleh {name}", { name: strip(r.owner && r.owner.name) })),
      last ? h("p", { className: "ap-muted" }, T("Terakhir: {what}", { what: last })) : null,
      r.can_edit && !ctx.readOnly ? h("div", { className: "ap-tj-acts" },
        h(R.Button, { size: "sm", icon: "edit", disabled: busy, onClick: p.onOpen }, T("Ubah")),
        h(R.Button, { size: "sm", disabled: busy, onClick: function () { act(api.saveRepeat(p.model, p.name, { enabled: !r.enabled }), r.enabled ? T("Pengulangan dijeda") : T("Pengulangan dilanjutkan")); } },
          r.enabled ? T("Jeda") : T("Lanjutkan")),
        h(R.Button, { size: "sm", variant: "quiet", icon: "delete", disabled: busy, onClick: function () { setConfirm(true); } }, T("Hapus"))) : null,
      confirm ? h(R.Dialog, { variant: "danger", icon: "warning", title: T("Hapus pengulangan {name}?", { name: p.name }), confirmLabel: T("Ya, hapus"), cancelLabel: T("Kembali"),
        onClose: function () { setConfirm(false); },
        onConfirm: function () { setConfirm(false); act(api.deleteRepeat(p.model, p.name), T("Pengulangan dihapus")); } },
        T("Salinan yang sudah dibuat tetap ada. Tidak ada salinan baru lagi.")) : null);
  }

  /** The "Ulangi" dialog. */
  function RepeatDialog(p) {
    var ctx = useContext(RA.Ctx), api = ctx.api;
    var mm = (ctx.meta && ctx.meta.models && ctx.meta.models[p.model]) || {};
    var today = todayISO();
    var fs = useState(null), f = fs[0], setF = fs[1];
    var cur = useRef(null);
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var es = useState(""), err = es[0], setErr = es[1];
    var canSubmit = !mm.workflow && !(mm.can && mm.can.submit === false);
    useEffect(function () {
      var dead = false;
      api.recordRepeat(p.model, p.name).then(function (r) {
        if (dead) return;
        var x = r && r.data;
        cur.current = x;
        setF(x ? { frequency: x.frequency, start_on: x.start_on, end_on: x.end_on || "", submit: !!x.submit, notify: x.notify !== false }
          : { frequency: "monthly", start_on: templateDay(mm, p.record, today), end_on: "", submit: false, notify: true });
      }, function (e) { if (!dead) { setF({ frequency: "monthly", start_on: templateDay(mm, p.record, today), end_on: "", submit: false, notify: true }); setErr(scheduledError(e)); } });
      return function () { dead = true; };
    }, [p.model, p.name]);
    function set(patch) { setF(function (c) { return Object.assign({}, c, patch); }); setErr(""); }
    function close() { if (!busy) p.onClose(); }
    function save(e) {
      if (e && e.preventDefault) e.preventDefault();
      if (busy || !f) return;
      var body = repeatBody(f);
      if (body.error) { setErr(body.error); return; }
      if (cur.current && !cur.current.enabled) body.enabled = true; // saving a paused repeat turns it on again
      setBusy(true);
      api.saveRepeat(p.model, p.name, body).then(function (r) {
        setBusy(false);
        ctx.toast("ok", cur.current ? T("Pengulangan disimpan") : T("Dokumen ini akan diulang"), r ? repeatWords(r) : "");
        if (p.onSaved) p.onSaved(r);
        p.onClose();
      }, function (x) { setBusy(false); setErr(scheduledError(x)); });
    }
    var title = T("Ulangi {name}", { name: p.name });
    var id = "ap-tj-rp";
    var footer = [h(R.Button, { key: "c", variant: "quiet", disabled: busy, onClick: close }, T("Batal")),
      h(R.Button, { key: "o", variant: "primary", loading: busy, disabled: busy || !f, onClick: save }, T("Simpan"))];
    if (!f) return h(R.Dialog, { title: title, className: "ap-tj-dialog", onClose: close, footer: footer }, h(R.Skeleton, { variant: "text", lines: 4 }));
    var next = repeatDays(f.start_on, f.frequency, today, 3, f.end_on);
    var freqOpts = FREQ_ORDER.map(function (k) { return { value: k, label: freqLabel(k) }; });
    return h(R.Dialog, { title: title, className: "ap-tj-dialog", onClose: close, footer: footer },
      h("form", { className: "ap-tj-form", onSubmit: save, noValidate: true, "aria-label": title },
        err ? h(R.Alert, { tone: "bad", title: err }) : null,
        h(R.NativeSelect, { id: id + "-freq", label: T("Seberapa sering"), value: f.frequency, options: freqOpts, disabled: busy, autoFocus: true,
          onChange: function (ev) { set({ frequency: ev.target.value }); } }),
        h("div", { className: "ap-tj-row" },
          h(R.Field, { id: id + "-start", label: T("Mulai dari"), type: "date", value: f.start_on, disabled: busy, required: true,
            hint: T("Dokumen ini dihitung yang pertama."), onChange: function (ev) { set({ start_on: ev.target.value }); } }),
          h(R.Field, { id: id + "-end", label: T("Sampai (boleh kosong)"), type: "date", value: f.end_on, disabled: busy, min: f.start_on || undefined,
            onChange: function (ev) { set({ end_on: ev.target.value }); } })),
        h("fieldset", { className: "ap-tj-radios" }, h("legend", null, T("Setelah dibuat")),
          [{ v: false, l: T("Simpan sebagai draf") }, { v: true, l: T("Langsung ajukan") }].filter(function (o) { return !o.v || canSubmit || f.submit; }).map(function (o) {
            return h("label", { key: String(o.v), className: "rk-check" },
              h("input", { type: "radio", className: "rk-radio", name: id + "-submit", checked: !!f.submit === o.v, disabled: busy, onChange: function () { set({ submit: o.v }); } }),
              h("span", null, o.l));
          })),
        h(R.Checkbox, { id: id + "-notify", label: T("Beri tahu saya tiap salinan dibuat"), checked: f.notify !== false, disabled: busy,
          onChange: function (ev) { set({ notify: !!(ev && ev.target ? ev.target.checked : ev) }); } }),
        h("div", { className: "ap-tj-preview", "aria-live": "polite" },
          h("b", null, T("Salinan berikutnya")),
          next.length ? h("ul", null, next.map(function (d) { return h("li", { key: d }, dayWords(d)); }))
            : h("p", { className: "ap-muted" }, T("Tidak ada salinan lagi sebelum tanggal selesai."))),
        h("p", { className: "ap-muted" }, T("Isi dokumen ini disalin, tanggal-tanggalnya ikut maju. Salinan dibuat pukul 00.00 di harinya, atas namamu."))));
  }

  /** "Pengingat" in the side panel: the person's own reminders on the record. */
  function ReminderSection(p) {
    var ctx = useContext(RA.Ctx), api = ctx.api;
    var ds = useState(null), data = ds[0], setData = ds[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(""), busy = bs[0], setBusy = bs[1];
    var ks = useState(0), tick = ks[0], setTick = ks[1];
    useEffect(function () {
      var dead = false;
      api.recordReminders(p.model, p.name).then(function (r) { if (!dead) { setData((r && r.data) || []); setErr(null); } }, function (e) { if (!dead) setErr(e); });
      return function () { dead = true; };
    }, [p.model, p.name, tick]);
    function cancel(r) {
      setBusy(r.id);
      api.cancelReminder(r.id).then(function () { setBusy(""); ctx.toast("ok", T("Pengingat dibatalkan")); setTick(function (x) { return x + 1; }); },
        function (e) { setBusy(""); ctx.toast("bad", T("Pengingat tidak bisa dibatalkan"), scheduledError(e)); setTick(function (x) { return x + 1; }); });
    }
    if (err) return h("p", { className: "ap-tj-err", role: "alert" }, scheduledError(err));
    if (!data) return h(R.Skeleton, { variant: "text", lines: 2 });
    var pending = data.filter(function (r) { return r.state === "pending"; });
    return h("div", { className: "ap-tj-section" },
      pending.length ? h("ul", { className: "ap-tj-list", "aria-label": T("Pengingatmu") }, pending.map(function (r) {
        return h("li", { key: r.id, className: "ap-tj-item", "data-id": r.id },
          h("div", { className: "ap-tj-main" },
            h("b", null, reminderWhen(r, myZone())),
            r.note ? h("p", { className: "ap-tj-note" }, strip(r.note)) : null,
            r.whatsapp ? h("span", { className: "ap-muted" }, T("Juga lewat WhatsApp")) : null),
          ctx.readOnly ? null : h(R.Button, { size: "sm", variant: "quiet", disabled: busy === r.id, onClick: function () { cancel(r); },
            "aria-label": T("Batalkan pengingat {when}", { when: reminderWhen(r, myZone()) }) }, T("Batalkan")));
      })) : h("p", { className: "ap-muted" }, T("Belum ada pengingat untukmu di sini.")),
      ctx.readOnly ? null : h(R.Button, { size: "sm", icon: "bell", onClick: p.onOpen }, T("Ingatkan saya…")));
  }

  /** The "Ingatkan saya" dialog. */
  function ReminderDialog(p) {
    var ctx = useContext(RA.Ctx), api = ctx.api;
    var is = useState(null), info = is[0], setInfo = is[1]; // GET /reminders: now, timezone, whatsapp_available, has_phone
    var fs = useState({ date: "", time: "09:00", note: "", whatsapp: false, quick: "" }), f = fs[0], setF = fs[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var es = useState(""), err = es[0], setErr = es[1];
    useEffect(function () {
      var dead = false;
      api.reminders({ limit: 1 }).then(function (r) {
        if (dead) return;
        setInfo(r || {});
        var q = quickTimes((r && r.now) || new Date().toISOString(), r && r.timezone);
        var pick = q.filter(function (x) { return x.key === "besok"; })[0] || q[0];
        if (pick) { var sp = splitLocal(pick.local); setF(function (c) { return Object.assign({}, c, { date: sp.date, time: sp.time, quick: pick.key }); }); }
      }, function () { if (!dead) setInfo({}); });
      return function () { dead = true; };
    }, []);
    function set(patch) { setF(function (c) { return Object.assign({}, c, patch); }); setErr(""); }
    function close() { if (!busy) p.onClose(); }
    function save(e) {
      if (e && e.preventDefault) e.preventDefault();
      if (busy) return;
      var body = reminderBody(f);
      if (body.error) { setErr(body.error); return; }
      setBusy(true);
      api.setReminder(p.model, p.name, body).then(function (r) {
        setBusy(false);
        ctx.toast("ok", T("Pengingat disimpan"), reminderWhen(r, myZone()));
        if (p.onSaved) p.onSaved(r);
        p.onClose();
      }, function (x) { setBusy(false); setErr(scheduledError(x)); });
    }
    var title = T("Ingatkan saya");
    var id = "ap-tj-rm";
    var footer = [h(R.Button, { key: "c", variant: "quiet", disabled: busy, onClick: close }, T("Batal")),
      h(R.Button, { key: "o", variant: "primary", loading: busy, disabled: busy || !info, onClick: save }, T("Simpan"))];
    if (!info) return h(R.Dialog, { title: title, className: "ap-tj-dialog", onClose: close, footer: footer }, h(R.Skeleton, { variant: "text", lines: 4 }));
    var quick = quickTimes(info.now || new Date().toISOString(), info.timezone);
    var canWA = !!info.whatsapp_available && !!info.has_phone;
    return h(R.Dialog, { title: title, className: "ap-tj-dialog", onClose: close, footer: footer },
      h("form", { className: "ap-tj-form", onSubmit: save, noValidate: true, "aria-label": T("Ingatkan saya tentang {name}", { name: p.name }) },
        err ? h(R.Alert, { tone: "bad", title: err }) : null,
        h("fieldset", { className: "ap-tj-radios" }, h("legend", null, T("Kapan")),
          h("div", { className: "ap-tj-quick" }, quick.map(function (q) {
            return h("label", { key: q.key, className: "rk-check" },
              h("input", { type: "radio", className: "rk-radio", name: id + "-quick", checked: f.quick === q.key, disabled: busy,
                onChange: function () { var sp = splitLocal(q.local); set({ date: sp.date, time: sp.time, quick: q.key }); } }),
              h("span", null, q.label));
          }))),
        h("div", { className: "ap-tj-row" },
          h(R.Field, { id: id + "-date", label: T("Tanggal"), type: "date", value: f.date, disabled: busy, required: true,
            onChange: function (ev) { set({ date: ev.target.value, quick: "" }); } }),
          h(R.Field, { id: id + "-time", label: T("Jam"), type: "time", step: 60, value: f.time, disabled: busy, required: true,
            onChange: function (ev) { set({ time: String(ev.target.value || "").slice(0, 5), quick: "" }); } })),
        info.timezone ? h("p", { className: "ap-muted" }, T("Waktu menurut zona waktumu: {zone}.", { zone: info.timezone })) : null,
        h(R.Textarea, { id: id + "-note", label: T("Catatan (boleh kosong)"), rows: 2, maxLength: NOTE_MAX, value: f.note, disabled: busy,
          placeholder: T("mis. Telepon pelanggan soal pembayaran"), onChange: function (ev) { set({ note: ev.target.value }); } }),
        canWA ? h(R.Checkbox, { id: id + "-wa", label: T("Kirim juga ke WhatsApp"), checked: !!f.whatsapp, disabled: busy,
          onChange: function (ev) { set({ whatsapp: !!(ev && ev.target ? ev.target.checked : ev) }); } })
          : h("p", { className: "ap-muted" }, info.whatsapp_available ? T("WhatsApp butuh nomor HP di data anggotamu.") : T("Pengingat muncul di notifikasi aplikasi dan HP-mu."))));
  }

  /** One reminder in Terjadwal. */
  function ReminderRow(p) {
    var r = p.reminder;
    return h("li", { className: "ap-tj-item", "data-id": r.id },
      h("div", { className: "ap-tj-main" },
        h("b", null, reminderWhen(r, myZone())),
        h("a", { href: "#/r/" + enc(r.model) + "/" + enc(r.record) }, strip(r.title ? r.title + " · " + r.record : r.record)),
        r.note ? h("p", { className: "ap-tj-note" }, strip(r.note)) : null,
        r.state !== "pending" ? h("span", { className: "ap-muted" }, (r.state === "sent" ? T("Terkirim") : r.state === "cancelled" ? T("Dibatalkan") : T("Dilewati")) +
          (reminderReason(r) ? " · " + reminderReason(r) : "")) : null),
      r.state === "pending" && p.onCancel ? h(R.Button, { size: "sm", variant: "quiet", disabled: p.busy, onClick: function () { p.onCancel(r); },
        "aria-label": T("Batalkan pengingat {when}", { when: reminderWhen(r, myZone()) }) }, T("Batalkan")) : null);
  }

  /** #/terjadwal: Pengingat and Pengulangan. */
  function ScheduledPage() {
    var ctx = useContext(RA.Ctx), api = ctx.api;
    var ts = useState("pengingat"), tab = ts[0], setTab = ts[1];
    var ps = useState(null), pending = ps[0], setPending = ps[1];
    var dns = useState(null), done = dns[0], setDone = dns[1];
    var rps = useState(null), repeats = rps[0], setRepeats = rps[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(""), busy = bs[0], setBusy = bs[1];
    var ks = useState(0), tick = ks[0], setTick = ks[1];
    useEffect(function () {
      var dead = false;
      setErr(null);
      if (tab === "pengingat") {
        Promise.all([api.reminders({ state: "pending", limit: 100 }), api.reminders({ state: "done", limit: 20 })]).then(function (x) {
          if (!dead) { setPending((x[0] && x[0].data) || []); setDone((x[1] && x[1].data) || []); }
        }, function (e) { if (!dead) setErr(e); });
      } else {
        api.repeats().then(function (r) { if (!dead) setRepeats((r && r.data) || []); }, function (e) { if (!dead) setErr(e); });
      }
      return function () { dead = true; };
    }, [tab, tick, ctx.me && ctx.me.org]);
    function cancel(r) {
      setBusy(r.id);
      api.cancelReminder(r.id).then(function () { setBusy(""); ctx.toast("ok", T("Pengingat dibatalkan")); setTick(function (x) { return x + 1; }); },
        function (e) { setBusy(""); ctx.toast("bad", T("Pengingat tidak bisa dibatalkan"), scheduledError(e)); setTick(function (x) { return x + 1; }); });
    }
    var body;
    if (err) body = h(R.Alert, { tone: "bad", title: T("Tidak bisa dimuat"), actions: h(R.Button, { onClick: function () { setTick(function (x) { return x + 1; }); } }, T("Coba lagi")) }, scheduledError(err));
    else if (tab === "pengingat") {
      if (!pending) body = h(R.Skeleton, { variant: "card", height: 100 });
      else body = h(React.Fragment, null,
        pending.length ? h("ul", { className: "ap-tj-list ap-tj-page-list", "aria-label": T("Pengingat yang menunggu") }, pending.map(function (r) {
          return h(ReminderRow, { key: r.id, reminder: r, busy: busy === r.id, onCancel: ctx.readOnly ? null : cancel });
        })) : h(R.EmptyState, { title: T("Belum ada pengingat.") }, T("Buka sebuah data, lalu pilih “Ingatkan saya” di menu ⋯ atau di panel samping.")),
        done && done.length ? h("section", { className: "ap-tj-done" }, h("h2", null, T("Sudah lewat")),
          h("ul", { className: "ap-tj-list ap-tj-page-list" }, done.map(function (r) { return h(ReminderRow, { key: r.id, reminder: r }); }))) : null);
    } else {
      if (!repeats) body = h(R.Skeleton, { variant: "card", height: 100 });
      else if (!repeats.length) body = h(R.EmptyState, { title: T("Belum ada pengulangan.") }, T("Buka dokumen yang bisa diajukan, misalnya faktur, lalu pilih “Ulangi” supaya salinannya dibuat sendiri tiap periode."));
      else body = h("ul", { className: "ap-tj-list ap-tj-page-list", "aria-label": T("Pengulangan") }, repeats.map(function (r) {
        var last = repeatResult(r.last_result), mm = (ctx.meta && ctx.meta.models && ctx.meta.models[r.model]) || {};
        return h("li", { key: r.id, className: "ap-tj-item" + (r.enabled ? "" : " is-paused"), "data-id": r.id },
          h("div", { className: "ap-tj-main" },
            h("a", { href: "#/r/" + enc(r.model) + "/" + enc(r.record) }, (L(mm.label) ? L(mm.label) + " " : "") + r.record + (r.title ? " · " + strip(r.title) : "")),
            h("p", null, repeatWords(r)),
            h("span", { className: "ap-muted" }, T("oleh {name}", { name: strip(r.owner && r.owner.name) }) + (last ? " · " + last : ""))),
          h(R.Lozenge, { tone: r.enabled && r.next_on ? "ok" : "default" }, !r.enabled ? T("Dijeda") : r.next_on ? T("Aktif") : T("Selesai")));
      }));
    }
    return h(React.Fragment, null,
      h(R.PageHeader, { title: T("Terjadwal"), tabs: h(R.Tabs, { value: tab, onChange: setTab, tabs: [
        { value: "pengingat", label: T("Pengingat") }, { value: "pengulangan", label: T("Pengulangan") }] }) }),
      h("div", { className: "rk-shell-content ap-tj-page" }, body));
  }

  RA.RepeatSection = RepeatSection;
  RA.RepeatDialog = RepeatDialog;
  RA.ReminderSection = ReminderSection;
  RA.ReminderDialog = ReminderDialog;
  RA.ScheduledPage = ScheduledPage;
})(window);
