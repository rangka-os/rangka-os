// Catalogue pages of contract 0109 §3: a visitor reads the menu, fills a basket, gives contact and fulfilment, sends one
// order and lands on its receipt. The receipt view (RKReceiptPage) shows the order's status and lets the holder cancel while
// the kernel allows it. Text only goes through textContent. Every price shown before sending is the kernel's estimate.
(function (root) {
  "use strict";
  var POLL_MS = 10000;
  var KEEP = 10;

  // ---- pure helpers (exported for tests) ----
  function trim(s) { return typeof s === "string" ? s.trim() : ""; }

  // choice: {fulfilment, address, note}. No fulfilment unless the page has one; no address unless that value asks for it.
  function orderBody(data, basket, visitor, choice) {
    choice = choice || {};
    var f = data.fields || {};
    var lines = RKMenu.basketLines(data, basket).map(function (l) {
      var out = { item: l.item, qty: l.qty };
      if (l.options && l.options.length) out.options = l.options.slice();
      if (f.line_note && trim(l.note)) out.note = trim(l.note);
      return out;
    });
    var body = { lines: lines, visitor: visitor || {} };
    var fo = data.fulfilment;
    if (fo && choice.fulfilment) {
      body.fulfilment = choice.fulfilment;
      if (fo.address && fo.address.when === choice.fulfilment) body.address = trim(choice.address);
    }
    if (f.note && trim(choice.note)) body.note = trim(choice.note);
    return body;
  }
  function receiptsKey(org, page) { return "rk.receipts." + org + "/" + page; }
  // the last KEEP receipt paths, newest first, no repeats
  function remember(list, path) {
    var out = [path].concat((list || []).filter(function (p) { return p !== path; }));
    return out.slice(0, KEEP);
  }
  // the receipt link as a same-origin path: the kernel may answer an absolute URL, only its /p/… path is ever opened
  function receiptPath(url) {
    var s = String(url || "");
    var i = s.indexOf("/p/");
    if (i < 0) return "";
    var p = s.slice(i).split(/[?#]/)[0];
    return /^\/p\/[A-Za-z0-9._~@%-]+(\/[A-Za-z0-9._~@%-]+)+$/.test(p) ? p : "";
  }
  // where a refusal belongs: beside the fulfilment choice, beside the address, or the general message (visitor_* go to the block)
  function errorTarget(json) {
    var e = (json && json.error) || {};
    var msg = e.message || "";
    if (e.code === "fulfilment_value") return { where: "fulfilment", message: msg };
    if (e.code === "fulfilment_address" || (e.key === "address" && /^portal_(text|required|field_value)$/.test(e.code))) return { where: "address", message: msg };
    return { where: "general", message: msg };
  }
  // a refusal that says the menu changed: reload it
  function menuChanged(json) {
    var e = (json && json.error) || {};
    return /^order_(item|option)_/.test(e.code || "");
  }
  function fieldValue(type, v, currency) {
    if (v === null || v === undefined || v === "") return "";
    if (typeof v === "boolean") return v ? "Ya" : "Tidak";
    if ((type === "currency") && isFinite(Number(v))) return RKMenu.money(v, currency);
    return String(v);
  }
  // the kernel's estimate rows: label + value, the last is the total; a zero fee in between says nothing
  function estimateRows(est) {
    if (!Array.isArray(est)) return [];
    return est.map(function (x, i) { return { label: x.label, value: x.value, total: i === est.length - 1 }; })
      .filter(function (r, i) { return r.total || i === 0 || Number(r.value) !== 0; });
  }

  root.RKCatalogue = { orderBody: orderBody, receiptsKey: receiptsKey, remember: remember, receiptPath: receiptPath, errorTarget: errorTarget,
    menuChanged: menuChanged, fieldValue: fieldValue, estimateRows: estimateRows, POLL_MS: POLL_MS };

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
  function mark(name) {
    var m = el("div", "seller-mark", (name || "?").trim().charAt(0).toUpperCase());
    m.setAttribute("aria-hidden", "true");
    return m;
  }
  function orgName(d) { var o = d.org || {}; return o.name || o.legal_name || ""; }
  function segments() { return location.pathname.replace(/\/+$/, "").split("/"); } // ["", "p", org, page, …]

  var seq = 0;
  function uid() { return "cf-" + (++seq); }

  // ---------------- catalogue ----------------
  window.RKCataloguePage = function (d) {
    var portal = document.getElementById("portal");
    var base = location.pathname.replace(/\/+$/, "");
    var seg = segments();
    var org = seg[2] || "", page = seg[3] || "";
    var basketStore = RKMenu.store("rk-cat:" + base, []);
    var receipts = RKMenu.store(receiptsKey(org, page), []);
    RKOpen.use(base, d);
    var S = { data: d, basket: basketStore.read(), view: "menu", sheet: null, notice: "", estimate: null, sending: false, error: "",
      sig: "", key: "", est: { timer: 0, seq: 0 } };
    var F = null; // the details form, built once so typed values survive redraws

    function money(v) { return RKMenu.money(v, S.data.currency); }
    function lines() { return RKMenu.basketLines(S.data, S.basket); }
    function gone() { return RKMenu.goneLines(S.data, S.basket); }
    function count() { return lines().reduce(function (s, l) { return s + l.qty; }, 0); }
    function saveBasket() { basketStore.write(S.basket); S.estimate = null; scheduleEstimate(); }
    function go(v) { S.view = v; S.error = ""; render(); window.scrollTo(0, 0); }

    // ---- details form ----
    function build() {
      var f = {};
      var spec = S.data;
      var wrap = el("section", "card");
      f.visitor = RKVisitor.block(spec.visitor || {}, RKVisitor.load(org, page));
      wrap.appendChild(f.visitor);
      var fo = spec.fulfilment;
      f.radios = [];
      if (fo && fo.values && fo.values.length) {
        var fs = el("fieldset", "choice");
        var lg = el("legend", "field-label", "Cara pesanan sampai");
        var ferr = el("p", "error"); ferr.id = uid(); ferr.hidden = true;
        add(fs, lg);
        var name = uid();
        fo.values.forEach(function (v, i) {
          var row = el("label", "choice-row");
          var r = el("input"); r.type = "radio"; r.name = name; r.value = v.value;
          if (fo.values.length === 1) r.checked = true;
          r.addEventListener("change", function () { syncAddress(); ferr.hidden = true; scheduleEstimate(true); });
          add(row, r, el("span", null, v.label));
          fs.appendChild(row);
          f.radios.push(r);
        });
        fs.appendChild(ferr);
        f.fulfilErr = ferr; f.fulfilSet = fs;
        wrap.appendChild(fs);
        if (fo.address) {
          var aid = uid();
          var aw = el("div", "field");
          var al = el("label", "field-label", fo.address.label || "Alamat"); al.htmlFor = aid;
          var ai = el("textarea"); ai.id = aid; ai.rows = 2; ai.maxLength = (spec.limits && spec.limits.text) || 1000; ai.autocomplete = "street-address";
          var aerr = el("p", "error"); aerr.id = aid + "-err"; aerr.hidden = true;
          ai.setAttribute("aria-describedby", aerr.id);
          ai.addEventListener("input", function () { aerr.hidden = true; ai.removeAttribute("aria-invalid"); });
          add(aw, al, ai, aerr);
          aw.hidden = true;
          f.addrWrap = aw; f.addr = ai; f.addrErr = aerr;
          wrap.appendChild(aw);
        }
      }
      if (spec.fields && spec.fields.note) {
        var nid = uid();
        var nw = el("div", "field");
        var nl = el("label", "field-label", "Catatan (boleh kosong)"); nl.htmlFor = nid;
        var ni = el("input"); ni.id = nid; ni.type = "text"; ni.autocomplete = "off"; ni.maxLength = (spec.limits && spec.limits.note) || 140;
        add(nw, nl, ni);
        f.note = ni;
        wrap.appendChild(nw);
      }
      f.hpWrap = RKOpen.honeypot();
      f.hp = f.hpWrap.querySelector("input");
      wrap.appendChild(f.hpWrap);
      f.sums = el("div", "sums");
      wrap.appendChild(f.sums);
      f.err = el("p", "error"); f.err.hidden = true;
      wrap.appendChild(f.err);
      f.wrap = wrap;
      return f;
    }
    function chosen() {
      var r = F.radios.filter(function (x) { return x.checked; })[0];
      return r ? r.value : "";
    }
    function needsAddress() {
      var fo = S.data.fulfilment;
      return !!(fo && fo.address && chosen() && fo.address.when === chosen());
    }
    function syncAddress() { if (F.addrWrap) F.addrWrap.hidden = !needsAddress(); }
    function choice() { return { fulfilment: chosen(), address: F.addr ? F.addr.value : "", note: F.note ? F.note.value : "" }; }
    function body() { return orderBody(S.data, S.basket, F.visitor.values(), choice()); }
    function showError(msg) { F.err.textContent = msg || ""; F.err.hidden = !msg; }

    // ---- estimate: the kernel prices the basket; a change waits a moment, then asks once ----
    function scheduleEstimate(now) {
      if (!F || !S.data.fields || !S.data.fields.estimate) return;
      clearTimeout(S.est.timer);
      S.estimate = null;
      var fo = S.data.fulfilment;
      if (!lines().length || (fo && fo.values && fo.values.length > 1 && !chosen())) { paintEstimate(); return; }
      S.estimate = "loading"; paintEstimate();
      S.est.timer = setTimeout(askEstimate, now ? 150 : 500);
    }
    function askEstimate() {
      if (!lines().length) { S.estimate = null; paintEstimate(); return; }
      var b = body();
      delete b.visitor; delete b.address; delete b.note; // neither changes the price
      var mine = ++S.est.seq;
      var retried = false;
      (function ask() { fetch(base + "/estimate", { method: "POST", credentials: "omit", cache: "no-store", referrerPolicy: "no-referrer",
        headers: { "Content-Type": "application/json" }, body: JSON.stringify(b) })
        .then(function (res) { return res.json().catch(function () { return {}; }).then(function (j) { return { ok: res.ok, status: res.status, json: j, wait: Number(res.headers.get("Retry-After")) }; }); })
        .then(function (r) {
          if (mine !== S.est.seq) return;
          if (r.status === 429 && !retried && r.wait > 0 && r.wait <= 60) { retried = true; setTimeout(function () { if (mine === S.est.seq) ask(); }, r.wait * 1000); return; }
          S.estimate = r.ok && Array.isArray(r.json.estimate) ? r.json.estimate : "failed";
          paintEstimate();
        }, function () { if (mine === S.est.seq) { S.estimate = "failed"; paintEstimate(); } });
      })();
    }
    function paintEstimate() {
      if (!F) return;
      F.sums.textContent = "";
      var rows = estimateRows(S.estimate);
      if (rows.length) {
        rows.forEach(function (r) {
          add(F.sums, add(el("div", "sum" + (r.total ? " total" : "")), el("span", null, r.total ? "Perkiraan" : r.label), el("strong", null, money(r.value))));
        });
        F.sums.appendChild(el("p", "hint", "Perkiraan dari penjual. Total akhir dihitung penjual saat pesanan diterima."));
      } else if (S.estimate === "loading") F.sums.appendChild(el("p", "hint", "Menghitung perkiraan…"));
      else if (S.estimate === "failed") F.sums.appendChild(el("p", "hint", "Perkiraan belum bisa dihitung. Total tetap dihitung penjual."));
    }

    // ---- views ----
    function header() {
      var h = el("header", "seller");
      var sub = [S.data.page && S.data.page.label, S.data.anchor && S.data.anchor.title].filter(Boolean).join(" · ");
      add(h, mark(orgName(S.data)), add(el("div", "grow"), el("div", "seller-name", orgName(S.data)), sub ? el("div", "seller-sub", sub) : null));
      if (S.view === "basket") h.appendChild(button("pill", "Menu", function () { go("menu"); }));
      return h;
    }
    function menuCtx() {
      return { data: S.data, basket: S.basket, el: el, button: button, onAdd: addLine, onOpen: function (m) { S.sheet = { m: m, picked: {}, qty: 1, note: "" }; render(); },
        sheet: S.sheet, render: render, onClose: function () { S.sheet = null; render(); } };
    }
    function addLine(l) {
      RKMenu.addLine(S.data, S.basket, l);
      saveBasket();
      S.sheet = null;
      S.notice = l.qty + "× " + l.title + " masuk keranjang";
      render();
    }
    function renderBasket() {
      var g = gone(), ls = lines(), lim = S.data.limits || {};
      if (g.length) {
        var gc = el("section", "card gone");
        gc.appendChild(el("p", "warn-text", g.length + " menu baru saja habis. Hapus dulu supaya pesananmu bisa dikirim."));
        g.forEach(function (l) {
          var row = el("div", "basket-top");
          add(row, add(el("div", "menu-info"), el("div", "menu-title muted", l.title || "Menu"), el("div", "hint", "Habis atau pilihannya berubah")),
            button("add", "Hapus", function () { S.basket.splice(S.basket.indexOf(l), 1); saveBasket(); render(); }));
          gc.appendChild(row);
        });
        portal.appendChild(gc);
      }
      var sec = el("section", "card basket");
      add(sec, add(el("div", "basket-head"), el("h2", null, "Keranjang kamu"), button("link", "Tambah menu", function () { go("menu"); })));
      var idx = RKMenu.menuIndex(S.data);
      ls.forEach(function (l, li) {
        var m = idx[l.item];
        var row = el("div", "basket-row"), top = el("div", "basket-top"), info = el("div", "menu-info");
        var sub = [RKMenu.lineTitle(S.data, l), l.note].filter(Boolean).join(" · ");
        add(info, el("div", "menu-title", m.title), sub ? el("div", "hint", sub) : null, el("div", "menu-price", money(RKMenu.linePrice(S.data, l))));
        var st = el("div", "stepper");
        var dec = button("step", "−", function () { l.qty -= 1; if (l.qty <= 0) S.basket.splice(S.basket.indexOf(l), 1); saveBasket(); render(); }, "Kurangi " + m.title);
        var inc = button("step", "+", function () { l.qty = Math.min(lim.qty || 50, l.qty + 1); saveBasket(); render(); }, "Tambah " + m.title);
        dec.setAttribute("data-fk", "dec-" + l.item + "-" + li); inc.setAttribute("data-fk", "inc-" + l.item + "-" + li);
        add(st, dec, el("span", "qty", l.qty), inc);
        add(top, info, st);
        row.appendChild(top);
        sec.appendChild(row);
      });
      portal.appendChild(sec);
      if (!F) F = build();
      syncAddress();
      portal.appendChild(F.wrap);
      paintEstimate();
      if (S.estimate === null && S.data.fields && S.data.fields.estimate && ls.length) scheduleEstimate(true);
    }
    function previous() {
      var list = receipts.read().filter(function (p) { return typeof p === "string" && receiptPath(p) === p; });
      if (!list.length) return null;
      var c = el("section", "card");
      var a = el("a", "link", "Lihat pesanan terakhir");
      a.href = list[0];
      add(c, a);
      return c;
    }
    function render() {
      var y = window.scrollY;
      var ae = document.activeElement, fk = ae && ae.getAttribute ? ae.getAttribute("data-fk") : null;
      portal.textContent = "";
      portal.appendChild(header());
      if (S.view === "basket" && (lines().length || gone().length)) renderBasket();
      else {
        S.view = "menu";
        if (S.notice && !S.sheet) portal.appendChild(el("p", "notice", S.notice));
        var prev = previous();
        if (prev) portal.appendChild(prev);
        RKMenu.renderMenu(portal, menuCtx());
      }
      var old = document.getElementById("order-bar");
      if (old) old.parentNode.removeChild(old);
      var n = count();
      var bar = el("div", "order-bar");
      bar.id = "order-bar";
      if (S.view === "menu" && n > 0) {
        var total = lines().reduce(function (s, l) { return s + RKMenu.linePrice(S.data, l); }, 0);
        bar.appendChild(add(button("bar-button", "", function () { go("basket"); }), el("span", null, n + " menu · " + money(total)), el("span", null, "Lihat keranjang")));
      } else if (S.view === "basket") {
        var send = button("bar-button", "", sendOrder);
        add(send, el("span", null, S.sending ? "Mengirim…" : "Kirim pesanan"), el("span", null, n + " menu"));
        send.disabled = S.sending || !n || gone().length > 0;
        bar.appendChild(send);
        S.sendBtn = send;
      }
      if (bar.childNodes.length) { document.body.appendChild(bar); portal.classList.add("with-bar"); } else portal.classList.remove("with-bar");
      if (S.sheet) {
        var sh = RKMenu.renderSheet(portal, menuCtx());
        if (!S.sheet.focused) { S.sheet.focused = true; var first = sh.querySelector("button"); if (first) first.focus(); }
      }
      window.scrollTo(0, y);
      if (fk) { var again = portal.querySelector('[data-fk="' + fk + '"]') || (fk.indexOf("dec-") === 0 || fk.indexOf("inc-") === 0 ? portal.querySelector("[data-fk]") : null); if (again) again.focus(); }
    }

    // ---- send ----
    function fail(target, input) {
      if (target === "fulfilment" && F.fulfilErr) { F.fulfilSet.setAttribute("aria-invalid", "true"); F.fulfilErr.textContent = input; F.fulfilErr.hidden = false; if (F.radios[0]) F.radios[0].focus(); return true; }
      if (target === "address" && F.addr) { F.addrWrap.hidden = false; F.addrErr.textContent = input; F.addrErr.hidden = false; F.addr.setAttribute("aria-invalid", "true"); F.addr.focus(); return true; }
      return false;
    }
    function check() {
      F.visitor.clearErrors();
      if (F.fulfilErr) { F.fulfilErr.hidden = true; F.fulfilSet.removeAttribute("aria-invalid"); }
      if (F.addrErr) { F.addrErr.hidden = true; F.addr.removeAttribute("aria-invalid"); }
      showError("");
      if (F.visitor.problems()) return false;
      if (S.data.fulfilment && S.data.fulfilment.values.length && !chosen()) { fail("fulfilment", "Pilih cara pesanan sampai ke Anda."); return false; }
      if (needsAddress() && !trim(F.addr.value)) { fail("address", "Isi alamat pengiriman dulu ya."); return false; }
      return true;
    }
    function sendOrder() {
      if (S.sending || !F || !check()) return;
      var b = body();
      // one key per body: a resend after a lost answer returns the first order, a changed basket is a new order
      var sig = JSON.stringify(b);
      if (sig !== S.sig || !S.key) { S.sig = sig; S.key = RKOpen.newKey("co-"); }
      S.sending = true; render();
      RKOpen.post(base, "/order", b, { key: S.key, honeypot: F.hp }).then(function (r) {
        S.sending = false;
        if (r.status === 201) {
          // the order is made: whatever the receipt link looks like, never offer a resend
          var path = receiptPath(r.json && r.json.url);
          RKVisitor.save(org, page, F.visitor.values());
          if (path) receipts.write(remember(receipts.read(), path));
          S.basket = []; basketStore.write(S.basket);
          portal.textContent = "";
          var done = el("section", "card empty");
          add(done, el("h1", null, "Pesanan terkirim"),
            el("p", null, path ? "Membuka struk pesananmu…" : "Nomor pesanan: " + ((r.json && r.json.name) || "") + ". Simpan nomor ini dan hubungi penjual untuk melihat statusnya."));
          portal.appendChild(done);
          var bar = document.getElementById("order-bar");
          if (bar) bar.parentNode.removeChild(bar);
          if (path) location.replace(path);
          return;
        }
        if (!RKOpen.keepKey(r)) S.key = ""; // a final refusal; a lost answer, 5xx, spent bucket or claim in progress resends under the same key
        render();
        if (F.visitor.apply(r.json)) return;
        var t = errorTarget(r.json);
        if (t.message && fail(t.where, t.message)) return;
        showError(RKOpen.refusal(r));
        if (menuChanged(r.json)) refreshData();
      });
    }
    function refreshData() {
      fetch(base + "/data", { credentials: "omit", cache: "no-store", referrerPolicy: "no-referrer" })
        .then(function (res) { return res.ok ? res.json() : null; })
        .then(function (nd) { if (nd) { S.data = nd; RKOpen.use(base, nd); render(); } }, function () {});
    }

    document.title = (d.page && d.page.label) || "Pesan";
    render();
  };

  // ---------------- receipt ----------------
  window.RKReceiptPage = function (d) {
    var portal = document.getElementById("portal");
    var base = location.pathname.replace(/\/+$/, "");
    var S = { d: d, confirm: false, busy: false, msg: "", timer: 0, copied: "" };

    function expiry() {
      var t = new Date(S.d.expires_at || "");
      if (isNaN(t.getTime())) return "";
      try { return new Intl.DateTimeFormat("id-ID", { day: "numeric", month: "long", year: "numeric" }).format(t); } catch (e) { return t.toISOString().slice(0, 10); }
    }
    function copy() {
      var done = function () { S.copied = "Tautan disalin."; render(); };
      var fail = function () { S.copied = "Tautan belum bisa disalin. Salin dari kolom alamat browser."; render(); };
      if (navigator.clipboard && navigator.clipboard.writeText) navigator.clipboard.writeText(location.href).then(done, fail);
      else {
        var t = el("textarea"); t.value = location.href; document.body.appendChild(t); t.select();
        try { document.execCommand("copy"); done(); } catch (e) { fail(); }
        document.body.removeChild(t);
      }
    }
    function cancel() {
      if (S.busy) return;
      S.busy = true; S.msg = ""; render();
      fetch(base + "/cancel", { method: "POST", credentials: "omit", cache: "no-store", referrerPolicy: "no-referrer",
        headers: { "Content-Type": "application/json" }, body: "{}" })
        .then(function (res) { return res.json().catch(function () { return {}; }).then(function (j) {
          var h = Number(res.headers.get("Retry-After"));
          return { status: res.status, json: j, retryAfter: res.status === 429 && isFinite(h) && h > 0 ? h : 0 };
        }); })
        .then(function (r) {
          S.busy = false; S.confirm = false;
          if (r.status !== 200) S.msg = RKOpen.refusal(r);
          return load();
        }, function () { S.busy = false; S.msg = "Koneksi terputus. Coba lagi setelah internet kembali."; render(); });
    }
    function load() {
      return fetch(base + "/data", { credentials: "omit", cache: "no-store", referrerPolicy: "no-referrer" })
        .then(function (res) {
          if (res.status === 404 || res.status === 410) { stop(); S.msg = "Tautan ini sudah tidak berlaku."; render(); return null; }
          return res.ok ? res.json() : null;
        })
        .then(function (nd) { if (nd && nd.receipt) { S.d = nd; if (!nd.receipt.open) stop(); } render(); }, function () { render(); });
    }
    function stop() { if (S.timer) { clearInterval(S.timer); S.timer = 0; } }
    function start() {
      stop();
      if (!S.d.receipt.open) return;
      S.timer = setInterval(function () { if (!document.hidden && !S.busy && !S.confirm) load(); }, POLL_MS);
    }

    function render() {
      var r = S.d.receipt, cur = S.d.currency;
      portal.textContent = "";
      var h = el("header", "seller");
      var sub = [S.d.page && S.d.page.label, S.d.anchor && S.d.anchor.title].filter(Boolean).join(" · ");
      add(h, mark(orgName(S.d)), add(el("div", "grow"), el("div", "seller-name", orgName(S.d)), sub ? el("div", "seller-sub", sub) : null));
      portal.appendChild(h);

      var c = el("section", "card receipt");
      var head = el("div", "round-head");
      add(head, el("h1", "receipt-title", "Pesanan " + r.name), el("span", "tag" + (r.cancelled ? "" : (r.open ? " warn" : " ok")), r.label || r.status));
      c.appendChild(head);
      (r.lines || []).forEach(function (l) {
        var sub2 = [(l.options || []).join(", "), l.note].filter(Boolean).join(" · ");
        add(c, add(el("div", "line"), add(el("div", "grow"), el("div", "menu-title", l.qty + "× " + l.title), sub2 ? el("div", "hint", sub2) : null)));
      });
      var facts = (r.fields || []).filter(function (f) { return fieldValue(f.type, f.value, cur) !== ""; });
      if (facts.length) {
        var dl = el("dl", "facts");
        facts.forEach(function (f) { add(dl, el("dt", null, f.label), el("dd", null, fieldValue(f.type, f.value, cur))); });
        c.appendChild(dl);
      }
      if (r.can_cancel) {
        if (S.confirm) {
          var row = el("div", "actions2");
          add(row, button("button soft", "Tidak jadi", function () { S.confirm = false; render(); }),
            button("button danger", S.busy ? "Membatalkan…" : "Ya, batalkan", cancel));
          row.lastChild.disabled = S.busy;
          add(c, el("p", "hint", "Pesanan ini tidak akan diproses."), row);
        } else c.appendChild(button("link", "Batalkan", function () { S.confirm = true; S.msg = ""; render(); }));
      } else if (r.open) c.appendChild(el("p", "hint", "Sudah tidak bisa dibatalkan di sini. Hubungi penjual untuk mengubahnya."));
      if (S.msg) c.appendChild(el("p", "error", S.msg));
      portal.appendChild(c);

      var keep = el("section", "card");
      add(keep, el("h2", null, "Simpan tautan ini"), el("p", "hint", "Simpan tautan ini untuk melihat status pesanan."),
        button("button soft", "Salin tautan", copy), S.copied ? el("p", "hint", S.copied) : null,
        expiry() ? el("p", "hint", "Tautan berlaku sampai " + expiry() + ".") : null);
      portal.appendChild(keep);
      document.title = "Pesanan " + r.name + (orgName(S.d) ? " · " + orgName(S.d) : "");
    }
    render();
    start();
  };
})(typeof window !== "undefined" ? window : globalThis);
