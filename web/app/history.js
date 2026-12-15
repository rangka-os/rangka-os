/* Rangka end-user app: the Riwayat tab of a saved record (contract 0101 §9).
 *
 * RangkaApp.RecordHistory({ctx, model, name, rev}) — the record's history from GET /api/v1/r/<model>/<name>/versions,
 * newest first: who, what they did, when and how, then each field as label, old → new, and the child rows as
 * "Baris n ditambah / dihapus / diubah". The kernel already left out every field hidden from the viewer (it decides by
 * their current permissions), so nothing here says "disembunyikan"; fields with hidden: true are left out as on the
 * form. "Muat lebih lama" loads the next page. rev changes after every save, which reloads the first page.
 *
 * Pure helpers (unit-tested in test/history.test.js): historyAction, historyWho, historyVia, historyTime, historyText,
 * historyEntries, historyView.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};
  var API = global.RangkaAppAPI;

  function L(v) { return RA.L ? RA.L(v) : (v && typeof v === "object" ? v.id || v.en || "" : v == null ? "" : String(v)); }

  /* ================================================================ pure helpers */

  var ACTIONS = { created: "membuat", updated: "mengubah", submitted: "mengajukan", cancelled: "membatalkan", deleted: "menghapus", restored: T("memulihkan dari Sampah"), transitioned: "memindahkan tahap",
    renamed: T("mengganti nama"), merged: "menggabungkan", anonymised: T("menghapus data pribadi atas permintaan") };

  /** The verb of a version's op ("mengubah"). With the version v, a merge names the other record (contract 0124 §7):
   *  "menggabungkan CUST-2 ke record ini" on the target, "menggabungkan record ini ke CUST-1" on the source. */
  function historyAction(op, v) {
    var mg = v && typeof v === "object" && v.merge;
    if (op === "merged" && mg) {
      if (mg.from) return T("menggabungkan {name} ke record ini", { name: mg.from });
      if (mg.into) return T("menggabungkan record ini ke {name}", { name: mg.into });
    }
    return ACTIONS[op] || "mengubah";
  }

  /** Who wrote it: the member's email, or "Sistem" for the kernel (schedules, kernel-started flows, syncs). */
  function historyWho(v) {
    v = v || {};
    if (v.actor_kind === "system" || !v.actor || v.actor === "system" || /^flow:/.test(v.actor)) return T("Sistem");
    if (v.actor_kind === "guest") return T("Tamu (halaman pesan)");
    return v.actor;
  }

  /** How it came in, as short phrases ("lewat impor", "dari perangkat K1", "oleh alur Catat harga"). A person in this
   *  app writes through the API too: that says nothing, so it is left out. flows maps flow names to their labels. */
  function historyVia(v, flows) {
    v = v || {};
    var out = [];
    switch (v.via) {
      case "api":
        if (v.actor_kind === "token") out.push(T("lewat token API"));
        else if (v.actor_kind === "assistant") out.push(T("lewat asisten"));
        break;
      case "mcp": out.push(T("lewat MCP")); break;
      case "import": out.push(T("lewat impor")); break;
      case "device": out.push(v.device ? "dari perangkat " + v.device : T("dari perangkat")); break;
      case "portal": out.push(T("dari halaman pesan")); break;
      case "schedule": out.push("terjadwal"); break;
      case "job": out.push(T("dari antrean")); break;
      case "connector": out.push(T("dari konektor")); break;
    }
    if (v.via !== "device" && v.device) out.push("di perangkat " + v.device);
    if (v.flow) {
      var f = flows && flows[v.flow];
      out.push("oleh alur " + (f && L(f.label) ? L(f.label) : v.flow));
    } else if (v.hook) {
      out.push("otomatis (" + v.hook + ")");
    }
    return out;
  }

  var MONTHS = ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"];

  /** "29 Nov 2026 10.12" in the person's time zone and language (contract 0125 §6; the browser's zone without
   *  i18n.js); the raw text when it is not a date. */
  function historyTime(iso) {
    var d = new Date(iso);
    if (!iso || isNaN(d.getTime())) return iso ? String(iso) : "";
    if (global.RangkaI18n) return global.RangkaI18n.dateTime(d);
    var hh = ("0" + d.getHours()).slice(-2), mm = ("0" + d.getMinutes()).slice(-2);
    return d.getDate() + " " + MONTHS[d.getMonth()] + " " + d.getFullYear() + " " + hh + "." + mm;
  }

  function number(n) {
    var x = Number(n);
    if (!isFinite(x)) return String(n);
    var parts = String(Math.abs(x)).split(".");
    return (x < 0 ? "-" : "") + parts[0].replace(/\B(?=(\d{3})+(?!\d))/g, ".") + (parts[1] ? "," + parts[1] : "");
  }

  /** One stored value as text for field f (f may be missing: a field the model dropped). Empty reads "kosong". */
  function historyText(f, v) {
    if (f && f.type === "check") return v ? T("Ya") : T("Tidak");
    if (v == null || v === "") return "kosong";
    if (!f) return typeof v === "object" ? JSON.stringify(v) : String(v);
    if (f.masked && typeof v === "string" && v.indexOf("****") >= 0) return v; // the kernel sent the masked form (contract 0143)
    switch (f.type) {
      case "select":
        var o = (f.options || []).filter(function (x) { return x.value === v; })[0];
        return o ? L(o.label) || String(v) : String(v);
      case "multiselect":
        return [].concat(v).map(function (x) {
          var o2 = (f.options || []).filter(function (y) { return y.value === x; })[0];
          return o2 ? L(o2.label) || String(x) : String(x);
        }).join(", ") || "kosong";
      case "multilink": return [].concat(v).map(String).join(", ") || "kosong"; // record names (contract 0115 §7)
      case "currency": return API && API.rupiah ? API.rupiah(v) : "Rp " + number(v);
      case "date": return API && API.tanggal ? API.tanggal(v) : String(v);
      case "datetime": return historyTime(v);
      case "percent": return number(v) + "%";
      case "int": case "float": return f.grouping === false ? String(v) : number(v);
      case "image": return "foto " + v;
      case "signature": return "tanda tangan " + v;
      case "attach": return "lampiran " + v;
      default: return typeof v === "object" ? JSON.stringify(v) : String(v);
    }
  }

  function fieldOf(models, model, name) {
    var mm = (models || {})[model];
    return mm ? (mm.fields || []).filter(function (f) { return f.name === name; })[0] || null : null;
  }

  /** A transition entry as "Ajukan: Draf → Diperiksa": the labels of the model's workflow in meta, else the ones the
   *  kernel sent (a state or transition since removed keeps its name). "" when the version carries none. */
  function transitionText(t, models, model) {
    if (!t) return "";
    var w = ((models || {})[model] || {}).workflow || {};
    function pick(list, name, fallback) {
      var x = (list || []).filter(function (y) { return y.name === name; })[0];
      return (x && L(x.label)) || fallback || name;
    }
    return pick(w.transitions, t.name, t.label) + ": " + pick(w.states, t.from, t.from_label) + " → " + pick(w.states, t.to, t.to_label);
  }

  /** A version as lines to show: {fields: [{label, from?, to, changed, truncated}], rows: [{title, values?, fields?}]}.
   *  from is absent on a created version (the value it started with). changed: the field changed, values not kept.
   *  Fields with hidden: true are left out, as on the form. */
  function historyEntries(v, models, model) {
    v = v || {};
    function line(m, c, created) {
      var f = fieldOf(models, m, c.field);
      if (f && f.hidden) return null;
      var label = c.label || (f && L(f.label)) || c.field;
      if (c.changed) return { label: label, changed: true };
      var out = { label: label, to: historyText(f, c["new"]), truncated: !!c.truncated };
      if (!created && "old" in c) out.from = historyText(f, c.old);
      return out;
    }
    var created = v.op === "created";
    var fields = (v.fields || []).map(function (c) { return line(model, c, created); }).filter(Boolean);
    var rows = [];
    (v.tables || []).forEach(function (t) {
      var tf = fieldOf(models, model, t.field), child = tf && tf.of;
      if (tf && tf.hidden) return;
      if (t.counts) { // a version too large to keep its rows: how many changed (contract 0101 §4)
        var c = t.counts, parts = [];
        if (c.added) parts.push(c.added + " baris ditambah");
        if (c.removed) parts.push(c.removed + " baris dihapus");
        if (c.changed) parts.push(c.changed + " baris diubah");
        if (parts.length) rows.push({ title: (t.label || t.field) + " · " + parts.join(", ") + " (rinciannya terlalu besar untuk disimpan)", op: "counts" });
      }
      (t.rows || []).forEach(function (r) {
        var verb = r.op === "added" ? "ditambah" : r.op === "removed" ? "dihapus" : "diubah";
        var row = { title: (t.label || t.field) + " · baris " + r.idx + " " + verb, op: r.op };
        if (r.op === "changed") {
          row.fields = (r.fields || []).map(function (c) { return line(child, c, false); }).filter(Boolean);
          if (!row.fields.length) return;
        } else {
          var cm = (models || {})[child];
          var order = cm ? (cm.fields || []).map(function (f) { return f.name; }) : [];
          row.values = Object.keys(r.values || {}).sort(function (a, b) {
            var ia = order.indexOf(a), ib = order.indexOf(b);
            return (ia < 0 ? 1e9 : ia) - (ib < 0 ? 1e9 : ib) || (a < b ? -1 : a > b ? 1 : 0);
          }).map(function (k) {
            var f = fieldOf(models, child, k);
            if (f && f.hidden) return null;
            return { label: (f && L(f.label)) || k, to: historyText(f, r.values[k]) };
          }).filter(Boolean);
        }
        rows.push(row);
      });
    });
    var out2 = { fields: fields, rows: rows };
    if (v.transition) out2.transition = transitionText(v.transition, models, model);
    return out2;
  }

  /** What the tab shows for a loaded page: "list" (versions), "more" (none on this page but next: the server stopped
   *  at its read bound, so only "Muat lebih lama"), "empty" (no history at all), "loading" (nothing yet). */
  function historyView(items, next) {
    if (!items) return "loading";
    if (items.length) return "list";
    return next ? "more" : "empty";
  }

  RA.historyView = historyView;
  RA.historyAction = historyAction;
  RA.historyWho = historyWho;
  RA.historyVia = historyVia;
  RA.historyTime = historyTime;
  RA.historyText = historyText;
  RA.historyEntries = historyEntries;

  /* ================================================================ the tab */

  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect;

  function historyError(e) {
    e = e || {};
    if (e.status === 0) return T("Tidak bisa terhubung ke server. Coba lagi.");
    if (e.status === 403) return T("Kamu tidak punya akses ke riwayat catatan ini.");
    if (e.status === 404) return T("Catatannya sudah tidak ada.");
    return e.message || T("Riwayat tidak bisa dimuat");
  }

  function Line(p) {
    var x = p.x;
    return h("li", { className: "ap-hist-line" },
      h("span", { className: "ap-hist-label" }, x.label),
      x.changed ? h("span", { className: "ap-hist-muted" }, T("diubah (nilai tidak disimpan)"))
        : h("span", { className: "ap-hist-val" },
          "from" in x ? h(React.Fragment, null, h("s", null, x.from), h("span", { "aria-hidden": "true" }, " → "), h("span", { className: "rk-sr" }, " menjadi ")) : null,
          h("b", null, x.to), x.truncated ? h("span", { className: "ap-hist-muted" }, " … (dipotong)") : null));
  }

  function Item(p) {
    var v = p.v, ctx = p.ctx;
    var models = (ctx.meta && ctx.meta.models) || {};
    var e = historyEntries(v, models, p.model);
    var via = historyVia(v, ctx.meta && ctx.meta.flows);
    return h("li", { className: "ap-hist-item" },
      h("div", { className: "ap-hist-head" },
        h("b", null, historyWho(v)), " ", historyAction(v.op, v),
        h("span", { className: "ap-hist-meta" }, " · ", h("time", { dateTime: v.at }, historyTime(v.at)), via.length ? " · " + via.join(" · ") : "")),
      e.transition ? h("p", { className: "ap-hist-transition" }, e.transition) : null,
      e.fields.length ? h("ul", { className: "ap-hist-lines" }, e.fields.map(function (x, i) { return h(Line, { key: i, x: x }); })) : null,
      e.rows.map(function (r, i) {
        return h("div", { key: "r" + i, className: "ap-hist-row" },
          h("div", { className: "ap-hist-rowtitle" }, r.title),
          (r.fields || r.values || []).length ? h("ul", { className: "ap-hist-lines" }, (r.fields || r.values).map(function (x, j) { return h(Line, { key: j, x: x }); })) : null);
      }),
      v.truncated && !e.fields.some(function (x) { return x.truncated; }) ? h("p", { className: "ap-hist-muted" }, T("Sebagian perubahan terlalu panjang dan tidak disimpan utuh.")) : null);
  }

  function RecordHistory(p) {
    var ctx = p.ctx;
    var ss = useState({ items: null, next: null, error: null, busy: false }), s = ss[0], setS = ss[1];
    function load(before) {
      setS(function (cur) { return Object.assign({}, cur, { busy: true, error: null }); });
      return ctx.api.versions(p.model, p.name, before).then(function (r) {
        setS(function (cur) {
          var items = before ? (cur.items || []).concat(r.data || []) : r.data || [];
          return { items: items, next: r.next || null, error: null, busy: false };
        });
      }, function (e) {
        setS(function (cur) { return Object.assign({}, cur, { busy: false, error: historyError(e) }); });
      });
    }
    useEffect(function () { load(null); }, [p.model, p.name, p.rev]);
    if (s.items === null && !s.error) return h("div", { className: "ap-hist" }, h(R.Skeleton, { lines: 4 }), h("span", { className: "rk-sr", role: "status" }, T("Memuat riwayat…")));
    return h("section", { className: "ap-hist", "aria-label": T("Riwayat perubahan") },
      s.error ? h(R.Alert, { tone: "bad", title: s.error }, h(R.Button, { size: "sm", onClick: function () { load(null); } }, T("Coba lagi"))) : null,
      // an empty page with next (the server stopped at its read bound): older changes may still come
      historyView(s.items, s.next) === "empty" ? h(R.EmptyState, { title: T("Belum ada riwayat perubahan.") },
        T("Setiap simpan, ajukan, dan batal dicatat di sini: siapa, kapan, dan nilai sebelum dan sesudahnya.")) : null,
      historyView(s.items, s.next) === "more" ? h("p", { className: "ap-hist-muted" }, T("Belum ada perubahan yang bisa kamu lihat di bagian ini.")) : null,
      s.items && s.items.length ? h("ol", { className: "ap-hist-list" }, s.items.map(function (v) { return h(Item, { key: v.id, v: v, ctx: ctx, model: p.model }); })) : null,
      s.next ? h("div", { className: "ap-hist-more" }, h(R.Button, { variant: "quiet", disabled: s.busy, onClick: function () { load(s.next); } }, s.busy ? T("Memuat…") : T("Muat lebih lama"))) : null);
  }

  RA.RecordHistory = RecordHistory;
})(window);
