// Booking pages of contract 0130: a visitor picks a service, a resource, a day and a free start, gives contact and books;
// the receipt view (RKBookingReceipt) shows the booking and lets the holder cancel while the kernel allows it. Times are the
// business's (data.slots.timezone). Text only goes through textContent; prices shown are the kernel's.
(function (root) {
  "use strict";
  var DAYS = ["Min", "Sen", "Sel", "Rab", "Kam", "Jum", "Sab"];
  var MONTHS = ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"];

  // ---- pure helpers (exported for tests) ----
  function trim(s) { return typeof s === "string" ? s.trim() : ""; }

  // "2026-10-31" -> "Sab, 31 Okt" (the date itself, no time zone involved)
  function dayLabel(date) {
    var m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(String(date || ""));
    if (!m) return String(date || "");
    var d = new Date(Date.UTC(+m[1], +m[2] - 1, +m[3]));
    return DAYS[d.getUTCDay()] + ", " + (+m[3]) + " " + MONTHS[+m[2] - 1];
  }
  // the wall-clock time of an RFC 3339 instant in tz: "11.00" (Indonesian style)
  function timeLabel(iso, tz) {
    var d = new Date(iso);
    if (isNaN(d.getTime())) return "";
    try {
      var parts = new Intl.DateTimeFormat("en-GB", { timeZone: tz || undefined, hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).formatToParts(d);
      var h = "", mi = "";
      parts.forEach(function (p) { if (p.type === "hour") h = p.value; if (p.type === "minute") mi = p.value; });
      return h + "." + mi;
    } catch (e) {
      return ("0" + d.getHours()).slice(-2) + "." + ("0" + d.getMinutes()).slice(-2);
    }
  }
  // the date (YYYY-MM-DD) of an instant in tz
  function dateIn(iso, tz) {
    var d = new Date(iso);
    if (isNaN(d.getTime())) return "";
    try {
      return new Intl.DateTimeFormat("en-CA", { timeZone: tz || undefined, year: "numeric", month: "2-digit", day: "2-digit" }).format(d);
    } catch (e) {
      return d.toISOString().slice(0, 10);
    }
  }
  // "Sab, 31 Okt · 11.00–11.30"
  function whenLabel(start, end, tz) {
    if (!start) return "";
    return dayLabel(dateIn(start, tz)) + " · " + timeLabel(start, tz) + (end ? "–" + timeLabel(end, tz) : "");
  }
  // minutes as words: 90 -> "1 jam 30 menit"
  function duration(min) {
    var n = Number(min);
    if (!isFinite(n) || n <= 0) return "";
    var h = Math.floor(n / 60), m = n % 60;
    return [h ? h + " jam" : "", m ? m + " menit" : ""].filter(Boolean).join(" ");
  }
  // the part of the day a start falls in, for grouping the slot buttons
  function partOfDay(iso, tz) {
    var h = parseInt(timeLabel(iso, tz), 10);
    if (h < 11) return "Pagi";
    if (h < 15) return "Siang";
    if (h < 18) return "Sore";
    return "Malam";
  }
  function groupSlots(slots, tz) {
    var out = [];
    (slots || []).forEach(function (s) {
      var p = partOfDay(s.start, tz);
      var g = out.length && out[out.length - 1].label === p ? out[out.length - 1] : null;
      if (!g) { g = { label: p, slots: [] }; out.push(g); }
      g.slots.push(s);
    });
    return out;
  }
  // the query of GET {base}/slots: the day, and the service and resource when chosen
  function slotsQuery(c) {
    var q = "date=" + encodeURIComponent(c.date || "");
    if (c.service) q += "&service=" + encodeURIComponent(c.service);
    if (c.resource) q += "&resource=" + encodeURIComponent(c.resource);
    return q;
  }
  // the body of POST {base}/book: only what the page declares; never a price. consent goes when the page asks for it
  // (contract 0129 §3 beside 0130): true only when the box is ticked
  function bookBody(data, c, visitor, note, consent) {
    var b = { start: c.start, visitor: visitor || {} };
    if (data.services && c.service) b.service = c.service;
    if (data.resources && c.resource) b.resource = c.resource;
    if (data.fields && data.fields.note && trim(note)) b.note = trim(note);
    if (data.consent) b.consent = consent === true;
    return b;
  }
  // what is still missing before a start can be listed: a service, a resource (unless any), a day
  function ready(data, c) {
    if (data.services && !c.service) return "Pilih layanan dulu.";
    if (data.resources && !c.resource && !data.any) return "Pilih dulu salah satu.";
    if (!c.date) return "Pilih tanggal dulu.";
    return "";
  }
  // a refusal that means the chosen start is gone: list the day again
  function slotGone(json) {
    var c = json && json.error && json.error.code;
    return c === "booking_taken" || c === "booking_slot";
  }
  function cancelHint(min) {
    var n = Number(min);
    if (!isFinite(n) || n <= 0) return "Kamu bisa membatalkan dari struk sampai jam mulainya.";
    return "Kamu bisa membatalkan dari struk paling lambat " + duration(n) + " sebelum jam mulainya.";
  }
  function receiptsKey(org, page) { return "rk.bookings." + org + "/" + page; }
  // a safe https link of a url field, or ""
  function safeURL(v) {
    var s = String(v || "");
    return /^https:\/\/[^\s"<>]+$/i.test(s) ? s : "";
  }

  root.RKBooking = { dayLabel: dayLabel, timeLabel: timeLabel, dateIn: dateIn, whenLabel: whenLabel, duration: duration, groupSlots: groupSlots,
    slotsQuery: slotsQuery, bookBody: bookBody, ready: ready, slotGone: slotGone, cancelHint: cancelHint, receiptsKey: receiptsKey, safeURL: safeURL };

  if (typeof document === "undefined") return;

  // ---- DOM ----
  function el(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text !== undefined && text !== null) n.textContent = String(text);
    return n;
  }
  function add(parent) {
    for (var i = 1; i < arguments.length; i++) if (arguments[i]) parent.appendChild(arguments[i]);
    return parent;
  }
  function button(cls, text, onClick, label) {
    var b = el("button", cls, text);
    b.type = "button";
    if (label) b.setAttribute("aria-label", label);
    b.addEventListener("click", onClick);
    return b;
  }
  function header(d) {
    var o = d.org || {}, name = o.name || o.legal_name || "";
    var h = el("header", "seller");
    var mk = el("div", "seller-mark", (name || "?").trim().charAt(0).toUpperCase());
    mk.setAttribute("aria-hidden", "true");
    var sub = [d.page && d.page.label, d.anchor && d.anchor.title].filter(Boolean).join(" · ");
    add(h, mk, add(el("div", "grow"), el("div", "seller-name", name), sub ? el("div", "seller-sub", sub) : null));
    return h;
  }
  function orgName(d) { var o = d.org || {}; return o.name || o.legal_name || ""; }
  var seq = 0;
  function uid() { return "bk-" + (++seq); }

  // a radio list in a card: items [{value, title, sub}]
  function radios(title, items, current, onPick) {
    var card = el("section", "card");
    var fs = el("fieldset", "choice");
    fs.appendChild(el("legend", "field-label", title));
    var name = uid();
    items.forEach(function (it) {
      var row = el("label", "choice-row");
      var r = el("input"); r.type = "radio"; r.name = name; r.value = it.value; r.checked = it.value === current;
      r.addEventListener("change", function () { onPick(it.value); });
      var txt = el("span", "grow");
      add(txt, el("span", "menu-title", it.title), it.sub ? el("span", "hint booking-sub", it.sub) : null);
      add(row, r, txt);
      fs.appendChild(row);
    });
    card.appendChild(fs);
    return card;
  }

  // ---------------- booking ----------------
  window.RKBookingPage = function (d) {
    var portal = document.getElementById("portal");
    var base = location.pathname.replace(/\/+$/, "");
    var seg = base.split("/");
    var org = seg[2] || "", page = seg[3] || "";
    var receipts = RKMenu.store(receiptsKey(org, page), []);
    RKOpen.use(base, d);
    var tz = (d.slots && d.slots.timezone) || "";
    var S = { data: d, c: { service: "", resource: "", date: "", start: "", end: "" }, slots: null, loading: false, sending: false, error: "", sig: "", key: "", focus: "" };
    if (d.services && d.services.length === 1) S.c.service = d.services[0].name;
    if (d.resources && d.resources.length === 1 && !d.any) S.c.resource = d.resources[0].name;
    var F = null;

    function build() {
      var f = {};
      var wrap = el("section", "card");
      wrap.appendChild(el("h2", null, "Data kamu"));
      f.visitor = RKVisitor.block(S.data.visitor || {}, RKVisitor.load(org, page));
      wrap.appendChild(f.visitor);
      if (S.data.fields && S.data.fields.note) {
        var nid = uid();
        var nw = el("div", "field");
        var nl = el("label", "field-label", "Catatan (boleh kosong)"); nl.htmlFor = nid;
        var ni = el("input"); ni.id = nid; ni.type = "text"; ni.autocomplete = "off"; ni.maxLength = (S.data.limits && S.data.limits.note) || 140;
        add(nw, nl, ni);
        f.note = ni;
        wrap.appendChild(nw);
      }
      if (S.data.consent) { // the consent the page asks for (contract 0129 §3): one box the visitor ticks
        var cid = uid();
        var cw = el("div", "field consent");
        var crow = el("label", "choice-row");
        var cb = el("input"); cb.type = "checkbox"; cb.id = cid; cb.setAttribute("aria-required", "true");
        var cerr = el("p", "error"); cerr.id = cid + "-err"; cerr.hidden = true;
        cb.setAttribute("aria-describedby", cerr.id);
        cb.addEventListener("change", function () { f.consentShow(""); });
        add(crow, cb, el("span", null, S.data.consent));
        add(cw, crow, cerr);
        f.consent = cb;
        f.consentShow = function (msg) {
          cerr.textContent = msg || ""; cerr.hidden = !msg;
          if (msg) cb.setAttribute("aria-invalid", "true"); else cb.removeAttribute("aria-invalid");
        };
        wrap.appendChild(cw);
      }
      f.hpWrap = RKOpen.honeypot();
      f.hp = f.hpWrap.querySelector("input");
      wrap.appendChild(f.hpWrap);
      f.summary = el("p", "booking-summary");
      f.err = el("p", "error"); f.err.hidden = true; f.err.setAttribute("role", "alert");
      f.send = button("button primary", "Pesan jam ini", send);
      f.send.setAttribute("data-fk", "send");
      add(wrap, f.summary, f.err, f.send, el("p", "hint", cancelHint(S.data.cancel_before)));
      f.wrap = wrap;
      return f;
    }
    function showError(msg) { if (F) { F.err.textContent = msg || ""; F.err.hidden = !msg; } }

    function pick(k, v) {
      S.c[k] = v;
      if (k !== "start") { S.c.start = ""; S.c.end = ""; }
      S.error = "";
      if (k === "start") { render(); return; }
      S.focus = k;
      loadSlots();
    }
    function loadSlots() {
      S.slots = null;
      if (ready(S.data, S.c)) { render(); return; }
      S.loading = true; render();
      var mine = ++seq;
      S.req = mine;
      fetch(base + "/slots?" + slotsQuery(S.c), { credentials: "omit", cache: "no-store", referrerPolicy: "no-referrer" })
        .then(function (res) { return res.json().catch(function () { return {}; }).then(function (j) { return { ok: res.ok, json: j, status: res.status }; }); })
        .then(function (r) {
          if (S.req !== mine) return;
          S.loading = false;
          S.slots = r.ok && Array.isArray(r.json.slots) ? r.json.slots : [];
          if (!r.ok) S.error = RKOpen.refusal(r);
          render();
        }, function () { if (S.req === mine) { S.loading = false; S.slots = []; S.error = "Koneksi terputus. Coba lagi setelah internet kembali."; render(); } });
    }

    function render() {
      var ae = document.activeElement, fk = ae && ae.getAttribute ? ae.getAttribute("data-fk") : null;
      var y = window.scrollY;
      portal.textContent = "";
      portal.appendChild(header(S.data));
      var prev = receipts.read().filter(function (p) { return typeof p === "string" && RKCatalogue.receiptPath(p) === p; });
      if (prev.length) {
        var pc = el("section", "card");
        var a = el("a", "link", "Lihat reservasi terakhir"); a.href = prev[0];
        portal.appendChild(add(pc, a));
      }
      var cur = S.data.currency;
      if (S.data.services) {
        if (!S.data.services.length) portal.appendChild(add(el("section", "card"), el("p", null, "Belum ada layanan yang bisa dipesan.")));
        else portal.appendChild(radios("Layanan", S.data.services.map(function (s) {
          return { value: s.name, title: s.title, sub: [duration(s.duration), s.price != null ? RKMenu.money(s.price, cur) : ""].filter(Boolean).join(" · ") };
        }), S.c.service, function (v) { pick("service", v); }));
      }
      if (S.data.resources) {
        var items = S.data.resources.map(function (r) { return { value: r.name, title: r.title }; });
        if (S.data.any) items.unshift({ value: "", title: "Siapa saja yang kosong" });
        portal.appendChild(radios(S.data.resource_label ? "Pilih " + String(S.data.resource_label).toLowerCase() : "Pilih", items, S.c.resource, function (v) { pick("resource", v); }));
      }
      // days
      var dc = el("section", "card");
      dc.appendChild(el("h2", null, "Tanggal"));
      var days = (S.data.slots && S.data.slots.days) || [];
      if (!days.length) dc.appendChild(el("p", null, "Belum ada tanggal yang bisa dipesan."));
      var row = el("div", "booking-days");
      row.setAttribute("role", "group");
      row.setAttribute("aria-label", "Tanggal");
      days.forEach(function (day) {
        var b = button("chip" + (S.c.date === day ? " on" : ""), dayLabel(day), function () { pick("date", day); });
        b.setAttribute("aria-pressed", S.c.date === day ? "true" : "false");
        b.setAttribute("data-fk", "day-" + day);
        row.appendChild(b);
      });
      dc.appendChild(row);
      portal.appendChild(dc);
      // times
      var tc = el("section", "card");
      tc.appendChild(el("h2", null, "Jam"));
      var need = ready(S.data, S.c);
      if (need) tc.appendChild(el("p", "hint", need));
      else if (S.loading) tc.appendChild(el("p", "hint", "Memuat jam yang kosong…"));
      else if (S.slots && !S.slots.some(function (s) { return s.free; })) tc.appendChild(el("p", "hint", "Tidak ada jam kosong di tanggal ini. Coba tanggal lain."));
      groupSlots(S.slots, tz).forEach(function (g) {
        tc.appendChild(el("div", "booking-part", g.label));
        var grid = el("div", "booking-slots");
        g.slots.forEach(function (s) {
          var on = S.c.start === s.start;
          var b = button("slot" + (on ? " on" : ""), timeLabel(s.start, tz), function () { S.c.start = s.start; S.c.end = s.end; pick("start", s.start); },
            timeLabel(s.start, tz) + (s.free ? "" : ", penuh"));
          b.disabled = !s.free;
          b.setAttribute("aria-pressed", on ? "true" : "false");
          b.setAttribute("data-fk", "slot-" + s.start);
          grid.appendChild(b);
        });
        tc.appendChild(grid);
      });
      if (S.error) tc.appendChild(el("p", "error", S.error));
      portal.appendChild(tc);
      // details
      if (!F) F = build();
      var chosen = [];
      if (S.data.services) { var sv = (S.data.services || []).filter(function (s) { return s.name === S.c.service; })[0]; if (sv) chosen.push(sv.title); }
      if (S.data.resources) { var rs = (S.data.resources || []).filter(function (r) { return r.name === S.c.resource; })[0]; chosen.push(rs ? rs.title : "Siapa saja"); }
      if (S.c.start) chosen.push(whenLabel(S.c.start, S.c.end, tz));
      F.summary.textContent = S.c.start ? chosen.join(" · ") : "Pilih jam dulu.";
      F.send.disabled = S.sending || !S.c.start;
      F.send.textContent = S.sending ? "Mengirim…" : "Pesan jam ini";
      portal.appendChild(F.wrap);
      window.scrollTo(0, y);
      var again = fk && portal.querySelector('[data-fk="' + fk + '"]');
      if (again && !again.disabled) again.focus();
    }

    function send() {
      if (S.sending || !F || !S.c.start) return;
      F.visitor.clearErrors();
      showError("");
      if (F.visitor.problems()) return;
      if (F.consent) {
        F.consentShow("");
        if (!F.consent.checked) { F.consentShow("Centang persetujuan dulu ya."); F.consent.focus(); return; }
      }
      var b = bookBody(S.data, S.c, F.visitor.values(), F.note ? F.note.value : "", F.consent ? F.consent.checked : undefined);
      var sig = JSON.stringify(b);
      if (sig !== S.sig || !S.key) { S.sig = sig; S.key = RKOpen.newKey("bk-"); }
      S.sending = true; render();
      RKOpen.post(base, "/book", b, { key: S.key, honeypot: F.hp }).then(function (r) {
        S.sending = false;
        if (r.status === 201) {
          var path = RKCatalogue.receiptPath(r.json && r.json.url);
          RKVisitor.save(org, page, F.visitor.values());
          if (path) receipts.write(RKCatalogue.remember(receipts.read(), path));
          portal.textContent = "";
          add(portal, add(el("section", "card empty"), el("h1", null, "Reservasi terkirim"),
            el("p", null, path ? "Membuka struk reservasimu…" : "Nomor reservasi: " + ((r.json && r.json.name) || "") + ". Simpan nomor ini.")));
          if (path) location.replace(path);
          return;
        }
        if (!RKOpen.keepKey(r)) S.key = "";
        render();
        if (F.visitor.apply(r.json)) return;
        if (F.consent && r.json && r.json.error && r.json.error.code === "portal_consent") {
          F.consentShow(r.json.error.message || "Centang persetujuan dulu ya."); F.consent.focus(); return;
        }
        showError(RKOpen.refusal(r));
        if (slotGone(r.json)) { S.c.start = ""; S.c.end = ""; loadSlotsKeep(); }
        if (r.json && r.json.error && /^booking_(service|resource)/.test(r.json.error.code || "")) refreshData();
      });
    }
    // list the day again but keep the refusal on screen
    function loadSlotsKeep() {
      var msg = F.err.textContent;
      fetch(base + "/slots?" + slotsQuery(S.c), { credentials: "omit", cache: "no-store", referrerPolicy: "no-referrer" })
        .then(function (res) { return res.ok ? res.json() : null; })
        .then(function (j) { if (j && Array.isArray(j.slots)) S.slots = j.slots; render(); showError(msg); }, function () {});
    }
    function refreshData() {
      fetch(base + "/data", { credentials: "omit", cache: "no-store", referrerPolicy: "no-referrer" })
        .then(function (res) { return res.ok ? res.json() : null; })
        .then(function (nd) { if (nd) { S.data = nd; RKOpen.use(base, nd); render(); } }, function () {});
    }

    document.title = ((d.page && d.page.label) || "Reservasi") + (orgName(d) ? " · " + orgName(d) : "");
    render();
  };

  // ---------------- receipt ----------------
  window.RKBookingReceipt = function (d) {
    var portal = document.getElementById("portal");
    var base = location.pathname.replace(/\/+$/, "");
    var S = { d: d, confirm: false, busy: false, msg: "", copied: "" };

    function copy() {
      var done = function () { S.copied = "Tautan disalin."; render(); };
      var fail = function () { S.copied = "Tautan belum bisa disalin. Salin dari kolom alamat browser."; render(); };
      if (navigator.clipboard && navigator.clipboard.writeText) navigator.clipboard.writeText(location.href).then(done, fail);
      else fail();
    }
    function load() {
      return fetch(base + "/data", { credentials: "omit", cache: "no-store", referrerPolicy: "no-referrer" })
        .then(function (res) { return res.ok ? res.json() : null; })
        .then(function (nd) { if (nd && nd.receipt) S.d = nd; render(); }, function () { render(); });
    }
    function cancel() {
      if (S.busy) return;
      S.busy = true; S.msg = ""; render();
      fetch(base + "/cancel", { method: "POST", credentials: "omit", cache: "no-store", referrerPolicy: "no-referrer",
        headers: { "Content-Type": "application/json" }, body: "{}" })
        .then(function (res) { return res.json().catch(function () { return {}; }).then(function (j) { return { status: res.status, json: j }; }); })
        .then(function (r) {
          S.busy = false; S.confirm = false;
          if (r.status !== 200) S.msg = RKOpen.refusal(r);
          return load();
        }, function () { S.busy = false; S.msg = "Koneksi terputus. Coba lagi setelah internet kembali."; render(); });
    }
    function render() {
      var r = S.d.receipt, tz = S.d.timezone || "";
      portal.textContent = "";
      portal.appendChild(header(S.d));
      var c = el("section", "card receipt");
      var head = el("div", "round-head");
      add(head, el("h1", "receipt-title", "Reservasi " + r.name), el("span", "tag" + (r.cancelled ? "" : (r.open ? " warn" : " ok")), r.label || r.status));
      c.appendChild(head);
      var dl = el("dl", "facts");
      var fact = function (k, v, node) { if (v || node) { dl.appendChild(el("dt", null, k)); var dd = el("dd", null, node ? null : v); if (node) dd.appendChild(node); dl.appendChild(dd); } };
      fact("Tanggal", dayLabel(dateIn(r.start, tz)));
      fact("Jam", timeLabel(r.start, tz) + (r.end ? "–" + timeLabel(r.end, tz) : ""));
      fact("Layanan", r.service);
      fact("Pilihan", r.resource);
      (r.fields || []).forEach(function (f) {
        if (f.type === "url") {
          var u = safeURL(f.value);
          if (u) { var a = el("a", "link", "Buka"); a.href = u; a.target = "_blank"; a.rel = "noopener noreferrer"; fact(f.label, "", a); }
          return;
        }
        fact(f.label, RKCatalogue.fieldValue(f.type, f.value, S.d.currency));
      });
      c.appendChild(dl);
      if (r.can_cancel) {
        if (S.confirm) {
          var row = el("div", "actions2");
          add(row, button("button soft", "Tidak jadi", function () { S.confirm = false; render(); }),
            button("button danger", S.busy ? "Membatalkan…" : "Ya, batalkan", cancel));
          row.lastChild.disabled = S.busy;
          add(c, el("p", "hint", "Jam ini akan dilepas untuk orang lain."), row);
        } else c.appendChild(button("link", "Batalkan reservasi", function () { S.confirm = true; S.msg = ""; render(); }));
      } else if (r.open) c.appendChild(el("p", "hint", "Sudah tidak bisa dibatalkan di sini. Hubungi kami untuk mengubahnya."));
      if (S.msg) c.appendChild(el("p", "error", S.msg));
      portal.appendChild(c);
      var keep = el("section", "card");
      add(keep, el("h2", null, "Simpan tautan ini"), el("p", "hint", "Buka tautan ini untuk melihat status reservasimu."),
        button("button soft", "Salin tautan", copy), S.copied ? el("p", "hint", S.copied) : null);
      portal.appendChild(keep);
      document.title = "Reservasi " + r.name + (orgName(S.d) ? " · " + orgName(S.d) : "");
    }
    render();
  };
})(typeof window !== "undefined" ? window : globalThis);
