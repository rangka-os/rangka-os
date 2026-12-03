// Order page of contract 0073 §9: a guest at a table reads the menu, picks options, builds a basket, sends rounds to the
// table's bill and follows the table. Text only goes through textContent. Every number shown before sending comes from
// the kernel's estimate (the model's own computes); the table view shows the bill's own totals.
(function () {
  "use strict";

  // ---- pure helpers (exported for tests) ----
  // the visitor keys the page asks for beyond the name (the name is the guest field): {phone?, email?}, or null
  function contactSpec(fields) {
    var v = (fields && fields.visitor) || {}, out = null;
    ["phone", "email"].forEach(function (k) { if (v[k]) { out = out || {}; out[k] = v[k]; } });
    return out;
  }
  // the name input: the guest field, or a visitor.name declared without guest (the kernel reads guest as the name)
  function nameSpec(fields) {
    if (!fields) return null;
    var n = fields.visitor && fields.visitor.name;
    if (!fields.guest && !n) return null;
    return { required: !!(n && n.required) };
  }
  // the body of /order and /estimate; `visitor` only when the page declares a phone or an email, so a page without
  // them posts exactly what it always did
  function orderBody(lines, guest, note, contact, values) {
    var b = { lines: lines, guest: guest, note: note };
    if (contact) {
      var v = {};
      Object.keys(contact).forEach(function (k) { v[k] = values && typeof values[k] === "string" ? values[k] : ""; });
      b.visitor = v;
    }
    return b;
  }
  window.RKOrder = { contactSpec: contactSpec, nameSpec: nameSpec, orderBody: orderBody };
  if (typeof document === "undefined") return; // loaded by a test

  var root = document.getElementById("portal");
  var base = location.pathname.replace(/\/+$/, "");
  var POLL_MS = 10000;
  var LATE_MS = 5 * 60 * 1000;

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
  function tag(text, kind) { return el("span", "tag" + (kind ? " " + kind : ""), text); }

  var keep = RKMenu.store;
  var mineStore = keep("rk-order:" + base, []);
  var basketStore = keep("rk-basket:" + base, []);

  var seg = base.split("/"); // ["", "p", org, page, token]
  var vOrg = seg[2] || "", vPage = seg[3] || "";

  var S = { data: null, basket: basketStore.read(), view: "menu", guest: "", note: "", sending: false, error: "",
    mine: mineStore.read().slice(-10), estimate: null, sheet: null, notice: "", timer: null, sendKey: "", guestError: "", focusGuest: false,
    visitor: {}, visitorErr: null, vblock: null };
  function money(v) { return RKMenu.money(v, S.data.currency); }
  function menuIndex() { return RKMenu.menuIndex(S.data); }
  function lineTitle(l) { return RKMenu.lineTitle(S.data, l); }
  function linePrice(l) { return RKMenu.linePrice(S.data, l); }
  function basketLines() { return RKMenu.basketLines(S.data, S.basket); }
  function goneLines() { return RKMenu.goneLines(S.data, S.basket); }
  function basketCount() { return basketLines().reduce(function (s, l) { return s + l.qty; }, 0); }
  function saveBasket() { basketStore.write(S.basket); S.estimate = null; S.sendKey = ""; }

  function header() {
    var d = S.data, org = d.org || {};
    var name = d.anchor.outlet || org.name || org.legal_name || "";
    var h = el("header", "seller");
    var mark = el("div", "seller-mark", (name || "?").trim().charAt(0).toUpperCase());
    mark.setAttribute("aria-hidden", "true");
    var sess = d.session;
    var rounds = sess && sess.rounds ? sess.rounds.filter(function (r) { return !r.kind || r.kind === "order"; }).length : 0;
    var sub = "Meja " + d.anchor.title + (rounds ? " · " + rounds + " pesanan" : "");
    add(h, mark, add(el("div", "grow"), el("div", "seller-name", name), el("div", "seller-sub", sub)));
    if (S.view === "menu" && sess) h.appendChild(button("pill", "Tagihan meja", function () { go("table"); }));
    if (S.view !== "menu") h.appendChild(button("pill", "Menu", function () { go("menu"); }));
    return h;
  }
  function go(v) { S.view = v; S.error = ""; render(); window.scrollTo(0, 0); }

  function renderIntro() {
    if (S.data.session || S.mine.length) return;
    var c = el("section", "card intro");
    add(c, el("h1", null, "Pesan dari meja " + S.data.anchor.title),
      el("p", null, "Pilih menu lalu kirim dari HP. Pesanan pertama dicek kasir dulu untuk membuka meja; setelah itu tambahan pesanan langsung diproses. Teman semeja bisa scan QR yang sama, semua masuk satu tagihan. Bayar di kasir."));
    root.appendChild(c);
  }

  function menuCtx() {
    return { data: S.data, basket: S.basket, el: el, button: button, onAdd: addLine, onOpen: openSheet, sheet: S.sheet, render: render,
      onClose: function () { S.sheet = null; render(); } };
  }
  function renderMenu() { RKMenu.renderMenu(root, menuCtx()); }
  function openSheet(m) {
    S.sheet = { m: m, picked: {}, qty: 1, note: "" };
    render();
  }
  function addLine(l) {
    RKMenu.addLine(S.data, S.basket, l);
    saveBasket();
    S.sheet = null;
    S.notice = l.qty + "× " + menuIndex()[l.item].title + " masuk keranjang";
    render();
  }

  function estimate() {
    var lines = basketLines();
    if (!lines.length || !S.data.fields.estimate || S.estimate) return;
    S.estimate = "loading";
    // a failed estimate waits before the next try (never a loop: guests on one WiFi share the address buckets)
    var failed = function () {
      S.estimate = "failed";
      setTimeout(function () { if (S.estimate === "failed") { S.estimate = null; if (S.view === "basket") render(); } }, 8000);
      if (S.view === "basket") render();
    };
    post("/estimate", body(false)).then(function (r) {
      if (!r.ok) { if (r.body.error && r.status !== 429) S.error = r.body.error.message; failed(); return; }
      S.estimate = r.body.estimate;
      if (S.view === "basket") render();
    }, failed);
  }
  // withVisitor false (an estimate) leaves the phone and email out: the kernel does not read them there
  function body(withVisitor) {
    var lines = basketLines().map(function (l) { return { item: l.item, qty: l.qty, note: l.note, later: !!l.later, options: l.options || [] }; });
    return orderBody(lines, S.guest, S.note, withVisitor === false ? null : contactSpec(S.data.fields), S.visitor);
  }

  function renderBasket() {
    var lines = basketLines(), f = S.data.fields, lim = S.data.limits, gone = goneLines();
    if (gone.length) {
      var g = el("section", "card gone");
      g.appendChild(el("p", "warn-text", gone.length + " menu baru saja habis. Hapus dulu supaya pesananmu bisa dikirim."));
      gone.forEach(function (l) {
        var row = el("div", "basket-top");
        add(row, add(el("div", "menu-info"), el("div", "menu-title muted", l.title || "Menu"), el("div", "hint", "Habis atau pilihannya berubah")),
          button("add", "Hapus", function () { S.basket.splice(S.basket.indexOf(l), 1); saveBasket(); render(); }));
        g.appendChild(row);
      });
      root.appendChild(g);
    }
    var sec = el("section", "card basket");
    var head = el("div", "basket-head");
    add(head, el("h2", null, "Keranjang kamu"), button("link", "Tambah menu", function () { go("menu"); }));
    sec.appendChild(head);
    lines.forEach(function (l) {
      var m = menuIndex()[l.item];
      var row = el("div", "basket-row");
      var top = el("div", "basket-top");
      var info = el("div", "menu-info");
      var sub = [lineTitle(l), l.note].filter(Boolean).join(" · ");
      add(info, el("div", "menu-title", m.title), sub ? el("div", "hint", sub) : null, el("div", "menu-price", money(linePrice(l))));
      var st = el("div", "stepper");
      add(st, button("step", "−", function () { l.qty -= 1; if (l.qty <= 0) S.basket.splice(S.basket.indexOf(l), 1); saveBasket(); render(); }, "Kurangi " + m.title),
        el("span", "qty", l.qty), button("step", "+", function () { l.qty = Math.min(lim.qty || 50, l.qty + 1); saveBasket(); render(); }, "Tambah " + m.title));
      add(top, info, st);
      row.appendChild(top);
      if (f.later) {
        var later = el("div", "later");
        if (l.later) add(later, tag("Antar nanti", "warn"), button("link small", "Antar begitu siap", function () { l.later = false; saveBasket(); render(); }));
        else later.appendChild(button("link small muted", "Antar nanti?", function () { l.later = true; saveBasket(); render(); }));
        row.appendChild(later);
      }
      sec.appendChild(row);
    });
    root.appendChild(sec);
    if (f.later) root.appendChild(el("p", "hint pad", "Menu bertanda \"Antar nanti\" ditahan dulu. Tekan \"Minta diantar\" di tagihan meja kalau sudah siap."));

    var who = el("section", "card");
    var ns = nameSpec(f);
    if (ns) who.appendChild(field(ns.required ? "Nama kamu" : "Nama kamu (boleh kosong)", S.guest, lim.guest || 60, function (v) { S.guest = v; S.guestError = ""; S.sendKey = ""; }, "Supaya pelayan tahu pesanan siapa", ns.required ? "2 sampai 60 huruf" : "2 sampai 60 huruf kalau diisi", S.guestError));
    var cs = contactSpec(f);
    S.vblock = null;
    if (cs && window.RKVisitor) {
      var vb = RKVisitor.block(cs, S.visitor, function (k, v) { S.visitor[k] = v; S.visitorErr = null; S.sendKey = ""; });
      if (S.visitorErr) vb.setError(S.visitorErr.key, S.visitorErr.message);
      who.appendChild(vb);
      S.vblock = vb;
    }
    if (f.note) who.appendChild(field("Catatan untuk kasir (boleh kosong)", S.note, lim.note || 140, function (v) { S.note = v; S.sendKey = ""; }));
    var sum = el("div", "sums");
    if (Array.isArray(S.estimate)) {
      S.estimate.forEach(function (x, i) {
        var last = i === S.estimate.length - 1;
        if (!last && i > 0 && !Number(x.value)) return; // no service or tax at this outlet: no Rp 0 line
        add(sum, add(el("div", "sum" + (last ? " total" : "")), el("span", null, last ? "Perkiraan" : x.label), el("strong", null, money(x.value))));
      });
    } else sum.appendChild(el("div", "hint", S.estimate === "loading" ? "Menghitung perkiraan…" : (S.estimate === "failed" ? "Perkiraan belum bisa dihitung. Total tetap dihitung kasir." : "")));
    who.appendChild(sum);
    who.appendChild(el("p", "hint", "Dihitung dari harga dan tarif outlet ini. Bayar di kasir setelah selesai."));
    if (S.error) who.appendChild(el("p", "error", S.error));
    root.appendChild(who);
    estimate();
  }
  var fieldSeq = 0;
  function field(label, value, max, onInput, placeholder, hint, error) {
    var id = "of-" + (++fieldSeq);
    var wrap = el("div", "field");
    var lab = el("label", "field-label", label);
    lab.htmlFor = id;
    var inp = el("input");
    inp.id = id; inp.type = "text"; inp.maxLength = max; inp.value = value; inp.autocomplete = "off";
    if (placeholder) inp.placeholder = placeholder;
    var hintEl = el("span", "hint", hint || "");
    hintEl.id = id + "-hint";
    var err = el("p", "error", error || "");
    err.id = id + "-err";
    err.hidden = !error;
    inp.setAttribute("aria-describedby", (hint ? hintEl.id + " " : "") + err.id);
    if (error) inp.setAttribute("aria-invalid", "true");
    inp.addEventListener("input", function () { onInput(inp.value); err.hidden = true; inp.removeAttribute("aria-invalid"); });
    add(wrap, lab, inp, hint ? hintEl : null, err);
    return wrap;
  }

  var LINE_STATE = { new: ["Menunggu kasir", "warn"], accepted: ["Diterima", ""], cooking: ["Sedang disiapkan", "info"], ready: ["Siap diantar", "ok"],
    served: ["Sudah diantar", ""], rejected: ["Ditolak kasir", "bad"], cancelled: ["Dibatalkan", ""], done: ["Sudah ditangani", ""] };
  function renderTable() {
    var sess = S.data.session;
    var acts = el("div", "actions2");
    var reqs = S.data.requests || [];
    if (reqs.indexOf("call") >= 0) acts.appendChild(button("button soft", "Panggil pelayan", function () { request("call"); }));
    if (reqs.indexOf("bill") >= 0 && sess) acts.appendChild(button("button soft", "Minta tagihan", function () { request("bill"); }));
    if (acts.childNodes.length) root.appendChild(acts);
    if (S.notice) root.appendChild(el("p", "notice", S.notice));
    if (sess) {
      var t = el("section", "card");
      t.appendChild(el("h2", null, "Tagihan meja " + S.data.anchor.title));
      (sess.totals || []).forEach(function (x, i) {
        if (!Number(x.value) && i !== sess.totals.length - 1) return;
        var last = i === sess.totals.length - 1;
        add(t, add(el("div", "sum" + (last ? " total" : "")), el("span", null, last ? "Total sementara" : x.label), el("strong", null, money(x.value))));
      });
      t.appendChild(el("p", "hint", "Angka dari kasir. Bayar di kasir; tagihan bisa dibagi di sana."));
      root.appendChild(t);
    }
    var rounds = sess ? sess.rounds.slice() : [];
    S.orders.forEach(function (o) { if (!rounds.some(function (r) { return r.name === o.name; })) rounds.push(o); });
    rounds.slice().reverse().forEach(function (o, n) {
      if (o.kind && o.kind !== "order") return;
      var c = el("section", "card");
      var st = LINE_STATE[o.status] || [o.label, ""];
      var head = el("div", "round-head");
      var at = new Date(o.created_at), hhmm = isNaN(at.getTime()) ? "" : " · " + ("0" + at.getHours()).slice(-2) + "." + ("0" + at.getMinutes()).slice(-2);
      add(head, el("h2", null, "Pesanan" + (o.guest ? " · " + o.guest : "") + ((o.mine || S.mine.indexOf(o.name) >= 0) ? " (kamu)" : "") + hhmm), tag(o.label || st[0], st[1]));
      c.appendChild(head);
      var held = false;
      (o.lines || []).forEach(function (l) {
        var row = el("div", "line");
        var sub = [(l.options || []).join(", "), l.note].filter(Boolean).join(" · ");
        add(row, add(el("div", "grow"), el("div", "menu-title", l.qty + "× " + l.title), sub ? el("div", "hint", sub) : null,
          l.later && o.status !== "new" && o.status !== "rejected" && o.status !== "cancelled" ? tag("Ditahan sampai diminta", "warn") : null));
        if (l.later) held = true;
        c.appendChild(row);
      });
      var age = Date.now() - new Date(o.created_at).getTime();
      if (o.open && age > LATE_MS) c.appendChild(el("p", "hint", "Belum diterima kasir? Panggil pelayan."));
      if (o.can_cancel) c.appendChild(button("link", "Batalkan pesanan ini", function () { cancelOrder(o.name); }));
      if (held && reqs.indexOf("fire") >= 0 && S.mine.indexOf(o.name) >= 0 && !o.open && o.status !== "rejected" && o.status !== "cancelled") {
        c.appendChild(button("button soft", "Minta diantar", function () { request("fire", o.name); }));
      }
      root.appendChild(c);
    });
    if (!rounds.length) root.appendChild(add(el("section", "card empty"), el("p", null, "Belum ada pesanan dari meja ini.")));
  }

  function render() {
    var y = window.scrollY;
    root.textContent = "";
    S.vblock = null; // renderBasket makes it again when the basket is shown
    root.appendChild(header());
    if (S.view === "basket" && (basketLines().length || goneLines().length)) renderBasket();
    else if (S.view === "table") renderTable();
    else { S.view = "menu"; renderIntro(); if (S.notice && !S.sheet) root.appendChild(el("p", "notice", S.notice)); renderMenu(); }
    var bar = document.getElementById("order-bar");
    if (bar) bar.parentNode.removeChild(bar);
    var count = basketCount();
    if (S.view === "menu" || S.view === "basket") root.appendChild(add(el("div", "help"), button("link", "Butuh bantuan? Panggil pelayan", function () { request("call"); })));
    bar = el("div", "order-bar");
    bar.id = "order-bar";
    if (S.view === "menu" && count > 0) {
      var b = button("bar-button", "", function () { go("basket"); });
      var total = basketLines().reduce(function (s, l) { return s + linePrice(l); }, 0);
      add(b, el("span", null, count + " menu · " + money(total)), el("span", null, "Lihat keranjang"));
      bar.appendChild(b);
    } else if (S.view === "basket") {
      var send = button("bar-button", "", sendOrder);
      add(send, el("span", null, S.sending ? "Mengirim…" : "Kirim pesanan"), el("span", null, count + " menu"));
      send.disabled = S.sending || !count || goneLines().length > 0;
      bar.appendChild(send);
    } else if (S.view === "table") {
      var more = button("bar-button", "", function () { go("menu"); });
      add(more, el("span", null, "Tambah pesanan"), el("span", null, "Menu"));
      bar.appendChild(more);
    }
    if (bar.childNodes.length) { document.body.appendChild(bar); root.classList.add("with-bar"); } else root.classList.remove("with-bar");
    if (S.sheet) {
      var sheetEl = RKMenu.renderSheet(root, menuCtx());
      if (!S.sheet.focused) { S.sheet.focused = true; var first = sheetEl.querySelector("button"); if (first) first.focus(); }
    }
    window.scrollTo(0, y);
    if (S.focusGuest) {
      S.focusGuest = false;
      var gi = root.querySelector(".field input[aria-invalid]");
      if (gi) gi.focus();
    }
  }

  function post(path, b, key) {
    var headers = { "Content-Type": "application/json" };
    if (key) headers["Idempotency-Key"] = key;
    return fetch(base + path, { method: "POST", credentials: "omit", cache: "no-store", referrerPolicy: "no-referrer", headers: headers, body: JSON.stringify(b || {}) })
      .then(function (res) { return res.json().catch(function () { return {}; }).then(function (x) { return { ok: res.ok, status: res.status, body: x }; }); });
  }
  function newKey() {
    var a = new Uint8Array(16);
    try { (window.crypto || window.msCrypto).getRandomValues(a); } catch (e) { for (var i = 0; i < a.length; i++) a[i] = Math.floor(Math.random() * 256); }
    return "so-" + Array.prototype.map.call(a, function (b) { return ("0" + b.toString(16)).slice(-2); }).join("");
  }
  function remember(o) {
    S.mine.push(o.name);
    S.mine = S.mine.slice(-10);
    mineStore.write(S.mine);
  }
  function sendOrder() {
    if (S.sending) return;
    if (S.vblock && S.vblock.problems()) return; // shown next to the field, which has the focus
    S.sending = true; S.error = ""; S.guestError = ""; S.visitorErr = null; render();
    // one key per basket: a resend after a lost answer returns the first order, never a second round
    if (!S.sendKey) S.sendKey = newKey();
    post("/order", body(), S.sendKey).then(function (r) {
      S.sending = false;
      if (!r.ok) {
        var ve = window.RKVisitor && RKVisitor.errorOf(r.body);
        if (ve && ve.key === "name" && nameSpec(S.data.fields)) {
          // the name error belongs next to the field, with the field focused
          S.guestError = ve.message; S.error = "";
          S.focusGuest = true;
          render();
          return;
        }
        var cs = contactSpec(S.data.fields);
        if (ve && cs && cs[ve.key]) {
          S.visitorErr = ve; S.error = "";
          S.focusGuest = true; // the field marked aria-invalid is focused after the render
          render();
          return;
        }
        S.error = (r.status === 429 ? "Tunggu sebentar sebelum mengirim lagi." : (r.body.error && r.body.error.message)) || "Pesanan belum terkirim. Coba lagi.";
        if (r.body.error && /^order_(item|option)_/.test(r.body.error.code)) poll();
        render();
        return;
      }
      S.basket = []; saveBasket(); S.note = ""; S.sendKey = "";
      if (contactSpec(S.data.fields) && window.RKVisitor) RKVisitor.save(vOrg, vPage, S.visitor);
      remember(r.body.order);
      S.notice = r.body.order.status === "new" ? "Terkirim. Kasir mengecek pesanan pertama meja ini." : "Terkirim, langsung diproses.";
      S.orders.push(r.body.order);
      go("table");
      poll();
    }, function () { S.sending = false; S.error = "Koneksi terputus. Keranjang tetap tersimpan; kirim lagi setelah internet kembali."; render(); });
  }
  function request(kind, about) {
    var rb = { kind: kind, about: about || "", guest: S.guest };
    var cs = contactSpec(S.data.fields);
    if (cs) rb.visitor = orderBody([], "", "", cs, S.visitor).visitor;
    post("/request", rb).then(function (r) {
      if (r.ok) { remember(r.body.order); S.notice = { call: "Pelayan dipanggil ke meja " + S.data.anchor.title + ".", bill: "Permintaan tagihan sampai ke kasir.", fire: "Permintaan antar sampai ke kasir." }[kind]; }
      else S.notice = (r.status === 429 ? "Tunggu sebentar ya." : (r.body.error && r.body.error.message)) || "Belum terkirim. Coba lagi.";
      render();
    }, function () { S.notice = "Koneksi terputus. Coba lagi atau panggil pelayan langsung."; render(); });
  }
  function cancelOrder(name) {
    post("/order/" + encodeURIComponent(name) + "/cancel").then(function (r) {
      if (!r.ok) S.notice = (r.body.error && r.body.error.message) || "";
      poll();
    });
  }
  function poll() {
    fetch(base + "/data?mine=" + encodeURIComponent(S.mine.join(",")), { credentials: "omit", cache: "no-store", referrerPolicy: "no-referrer" })
      .then(function (res) { return res.ok ? res.json() : null; })
      .then(function (d) {
        if (!d) return;
        S.data = d;
        S.orders = d.orders || [];
        if (S.sheet || (document.activeElement && document.activeElement.tagName === "INPUT")) return; // never steal the keyboard
        render();
      }, function () { /* offline: keep what is shown, try again on the next tick */ });
  }

  window.RKOrderPage = function (d) {
    S.data = d;
    var cs = contactSpec(d.fields);
    if (cs && window.RKVisitor) {
      var saved = RKVisitor.load(vOrg, vPage);
      Object.keys(cs).forEach(function (k) { if (typeof saved[k] === "string" && S.visitor[k] === undefined) S.visitor[k] = saved[k]; });
    }
    S.orders = d.orders || [];
    document.title = "Pesan · Meja " + d.anchor.title;
    if (/#meja$/.test(location.hash)) S.view = "table";
    render();
    if (S.timer) clearInterval(S.timer);
    S.timer = setInterval(function () { if (!document.hidden && (S.mine.length || S.view === "table")) poll(); }, POLL_MS);
  };
  window.RKOrderMine = function () { return mineStore.read().join(","); };
})();
