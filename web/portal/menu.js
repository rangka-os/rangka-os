// Menu and basket parts shared by the order page and the catalogue page (contract 0109): the data helpers are pure and take the
// page's /data, so node can test them; the render helpers take the page's own el/button. Text only goes through textContent.
(function (root) {
  "use strict";

  // what this phone keeps, only in this browser (no account); safe where storage throws (private mode)
  function store(key, fallback) {
    return {
      read: function () { try { var v = JSON.parse(localStorage.getItem(key) || "null"); return v == null ? fallback : v; } catch (e) { return fallback; } },
      write: function (v) { try { localStorage.setItem(key, JSON.stringify(v)); } catch (e) { /* private mode: lasts this visit */ } }
    };
  }

  var formats = {};
  // ISO 4217 decimals of a base currency (contract 0159): IDR is whole rupiah; JPY, KRW, VND none; BHD, KWD, OMR three
  var MINOR = { IDR: 0, JPY: 0, KRW: 0, VND: 0, BHD: 3, KWD: 3, OMR: 3 };
  function minorUnits(cur) { return cur in MINOR ? MINOR[cur] : 2; }
  /** A base amount (a currency field: whole minor units of the organisation's currency, contract 0159) as text:
   *  125050 in USD is "US$1.250,50"; IDR prints whole rupiah as before. */
  function money(v, currency) {
    var n = Number(v);
    if (!isFinite(n)) return "";
    var cur = currency || "IDR", d = minorUnits(cur);
    if (d) n = n / Math.pow(10, d);
    try {
      if (!formats[cur]) formats[cur] = new Intl.NumberFormat("id-ID", { style: "currency", currency: cur, minimumFractionDigits: d, maximumFractionDigits: d });
      return formats[cur].format(n);
    } catch (e) { return "Rp " + n.toLocaleString("id-ID"); }
  }

  function menuIndex(data) {
    var idx = {};
    (data.menu || []).forEach(function (m) { idx[m.name] = m; });
    return idx;
  }
  function optionIndex(data) {
    var idx = {}, groups = data.options || {};
    Object.keys(groups).forEach(function (g) { groups[g].options.forEach(function (o) { idx[o.name] = { o: o, g: g }; }); });
    return idx;
  }
  function lineTitle(data, line) {
    var oi = optionIndex(data);
    return (line.options || []).map(function (id) { return oi[id] ? oi[id].o.title : ""; }).filter(Boolean).join(", ");
  }
  function linePrice(data, line) {
    var m = menuIndex(data)[line.item], oi = optionIndex(data);
    if (!m) return 0;
    var extra = (line.options || []).reduce(function (s, id) { return s + (oi[id] ? Number(oi[id].o.price || 0) : 0); }, 0);
    return (Number(m.price || 0) + extra) * line.qty;
  }
  // lines whose dish (or a chosen option) left the menu while they sat in the basket: shown, never sent
  function goneLines(data, basket) {
    var idx = menuIndex(data), oi = optionIndex(data);
    return basket.filter(function (l) {
      return l.qty > 0 && (!idx[l.item] || (l.options || []).some(function (id) { return !oi[id]; }));
    });
  }
  function basketLines(data, basket) {
    var idx = menuIndex(data), gone = goneLines(data, basket);
    return basket.filter(function (l) { return l.qty > 0 && idx[l.item] && gone.indexOf(l) < 0; });
  }
  function sameLine(a, b) {
    return a.item === b.item && (a.note || "") === (b.note || "") && !!a.later === !!b.later && (a.options || []).join() === (b.options || []).join();
  }
  // merges into a line already there (up to the qty limit) or appends while the basket has room; returns the basket
  function addLine(data, basket, line) {
    var lim = data.limits || {};
    var same = basket.filter(function (x) { return sameLine(x, line); })[0];
    if (same) same.qty = Math.min(lim.qty || 50, same.qty + line.qty);
    else if (basketLines(data, basket).length < (lim.lines || 30)) basket.push(line);
    return basket;
  }

  function groups(data) {
    var out = [], seen = {};
    (data.menu || []).forEach(function (m) {
      var g = m.group || "Menu";
      if (!seen[g]) { seen[g] = { title: g, rows: [] }; out.push(seen[g]); }
      seen[g].rows.push(m);
    });
    return out;
  }
  function needsSheet(data, m) {
    var hasGroups = (m.groups || []).some(function (g) { return data.options && data.options[g] && data.options[g].options.length; });
    return hasGroups || !!(data.fields && data.fields.line_note);
  }
  function add(parent) {
    for (var i = 1; i < arguments.length; i++) if (arguments[i]) parent.appendChild(arguments[i]);
    return parent;
  }

  // ctx: {data, basket, onAdd(line), onOpen(row), el, button}; a dish with nothing to choose goes straight to onAdd
  function renderMenu(rootEl, ctx) {
    var el = ctx.el, button = ctx.button, data = ctx.data, cur = data.currency;
    var gs = groups(data);
    if (gs.length > 1) {
      var chips = el("nav", "chips");
      chips.setAttribute("aria-label", "Kategori menu");
      gs.forEach(function (g, i) {
        chips.appendChild(button("chip", g.title, function () {
          var t = document.getElementById("grp-" + i);
          if (t) t.scrollIntoView({ behavior: "smooth", block: "start" });
        }));
      });
      rootEl.appendChild(chips);
    }
    if (!gs.length) {
      rootEl.appendChild(add(el("section", "card empty"), el("h1", null, "Menu belum tersedia"), el("p", null, "Silakan pesan langsung ke pelayan.")));
      return;
    }
    function open(m) {
      if (needsSheet(data, m)) { ctx.onOpen(m); return; }
      ctx.onAdd({ item: m.name, title: m.title, qty: 1, options: [], note: "", later: false });
    }
    gs.forEach(function (g, i) {
      var sec = el("section", "card menu");
      sec.id = "grp-" + i;
      sec.appendChild(el("h2", null, g.title));
      g.rows.forEach(function (m) {
        var row = el("div", "menu-row" + (m.sold_out ? " sold" : ""));
        add(row, add(el("div", "menu-info"), el("div", "menu-title", m.title), m.description ? el("p", "menu-desc", m.description) : null,
          el("div", "menu-price", m.sold_out ? "Habis hari ini" : money(m.price, cur))));
        var inCart = ctx.basket.filter(function (l) { return l.item === m.name; }).reduce(function (s, l) { return s + l.qty; }, 0);
        if (!m.sold_out) {
          row.appendChild(inCart ? button("add", inCart + " di keranjang", function () { open(m); }) : button("add", "Tambah", function () { open(m); }, "Tambah " + m.title));
        }
        sec.appendChild(row);
      });
      rootEl.appendChild(sec);
    });
  }

  // the option sheet: required groups as radio, others as checkboxes up to max; Tambah waits for every required group.
  // ctx adds: sheet {m, picked, qty, note} (the caller keeps it), render() to redraw, onAdd(line). Returns the scrim element;
  // the caller appends it and moves focus. A tap outside calls ctx.onClose().
  function renderSheet(rootEl, ctx) {
    var el = ctx.el, button = ctx.button, data = ctx.data, cur = data.currency;
    var sh = ctx.sheet, m = sh.m, opts = data.options || {}, lim = data.limits || {}, fields = data.fields || {};
    var scrim = el("div", "scrim");
    scrim.addEventListener("click", function (e) { if (e.target === scrim && ctx.onClose) ctx.onClose(); });
    var body = el("div", "sheet");
    body.setAttribute("role", "dialog");
    body.setAttribute("aria-modal", "true");
    body.setAttribute("aria-label", m.title);
    add(body, el("h2", "sheet-title", m.title), el("div", "menu-price", money(m.price, cur)));
    var missing = false, extra = 0;
    (m.groups || []).forEach(function (gid) {
      var g = opts[gid];
      if (!g || !g.options.length) return;
      var picked = sh.picked[gid] || [];
      if (g.required && !picked.length) missing = true;
      var head = el("div", "group-head");
      add(head, el("span", "group-title", g.title), el("span", "hint", g.required ? "Wajib, pilih 1" : (g.multi ? (g.max ? "Boleh sampai " + g.max : "Boleh lebih dari 1") : "Boleh pilih 1")));
      body.appendChild(head);
      g.options.forEach(function (o) {
        var on = picked.indexOf(o.name) >= 0;
        if (on) extra += Number(o.price || 0);
        var single = !g.multi;
        var row = button("opt" + (on ? " on" : ""), "", function () {
          var c = (sh.picked[gid] || []).slice();
          if (single) c = on && !g.required ? [] : [o.name];
          else if (on) c.splice(c.indexOf(o.name), 1);
          else if (!g.max || c.length < g.max) c.push(o.name);
          sh.picked[gid] = c;
          ctx.render();
        });
        row.setAttribute("role", single ? "radio" : "checkbox");
        row.setAttribute("aria-checked", on ? "true" : "false");
        add(row, el("span", single ? "radio" : "check"), el("span", "grow", o.title), Number(o.price) ? el("span", "menu-price", "+" + money(o.price, cur)) : null);
        body.appendChild(row);
      });
    });
    if (fields.line_note) {
      var wrap = el("label", "field");
      var inp = el("input"); inp.type = "text"; inp.maxLength = lim.note || 140; inp.value = sh.note; inp.placeholder = "Misalnya tanpa bawang goreng";
      inp.addEventListener("input", function () { sh.note = inp.value; });
      add(wrap, el("span", "field-label", "Catatan (boleh kosong)"), inp);
      body.appendChild(wrap);
    }
    var foot = el("div", "sheet-foot");
    var st = el("div", "stepper");
    add(st, button("step", "−", function () { sh.qty = Math.max(1, sh.qty - 1); ctx.render(); }, "Kurangi"), el("span", "qty", sh.qty),
      button("step", "+", function () { sh.qty = Math.min(lim.qty || 50, sh.qty + 1); ctx.render(); }, "Tambah"));
    var ok = button("button grow", (missing ? "Pilih yang wajib dulu" : "Tambah · " + money((Number(m.price || 0) + extra) * sh.qty, cur)), function () {
      if (missing) return;
      var chosen = [];
      Object.keys(sh.picked).forEach(function (g) { chosen = chosen.concat(sh.picked[g]); });
      ctx.onAdd({ item: m.name, title: m.title, qty: sh.qty, options: chosen.sort(), note: sh.note.trim(), later: false });
    });
    ok.disabled = missing;
    add(foot, st, ok);
    body.appendChild(foot);
    scrim.appendChild(body);
    rootEl.appendChild(scrim);
    return scrim;
  }

  root.RKMenu = { store: store, money: money, lineTitle: lineTitle, linePrice: linePrice, basketLines: basketLines, goneLines: goneLines,
    addLine: addLine, sameLine: sameLine, menuIndex: menuIndex, optionIndex: optionIndex, groups: groups, needsSheet: needsSheet,
    renderMenu: renderMenu, renderSheet: renderSheet };
})(typeof window !== "undefined" ? window : globalThis);
