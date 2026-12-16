/* Rangka end-user app: Pengaturan › Perangkat outlet (contracts 0058 §11, 0138 §2 and §4), for the owner and head
 * office.
 *
 * RangkaApp.OutletDevicesPage #/pengaturan/perangkat: the paired devices per outlet (GET /api/v1/devices) with their
 * last heartbeat: version, queue, printers, and from rangka-edge its scanners and scales (name, kind, status, error,
 * last read) and where its self-update stands (state, version, error, last check). Per outlet the owner says how its
 * rangka-edge devices update (GET/PUT/DELETE /api/v1/devices/updates/<outlet>): follow every signed release as it comes
 * (rollout) or stay at one version (hold), optionally from another release manifest; rangka-edge reads it from its
 * config (update: {manifest_url, version}) and still checks every signature itself.
 *
 * Pure helpers (test/outletdevices.test.js): outletGroups, updateDraft, updateBody, updateProblem, updateStateText,
 * deviceStatusText, driverText, printerFlags.
 *
 * A printer rangka-edge asks for its real-time status (DLE EOT, contract 0162 §1) also shows its paper (hampir habis,
 * habis), an open cover, offline, and when it was last checked.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};

  /* ================================================================ pure helpers */

  /** [{outlet, devices, update}] sorted by outlet: every outlet with a paired (not revoked) device or a setting. */
  function outletGroups(devices, updates) {
    var by = {};
    function at(o) { return by[o] || (by[o] = { outlet: o, devices: [], update: null }); }
    (devices || []).forEach(function (d) { if (d && !d.revoked_at) at(d.outlet || "").devices.push(d); });
    (updates || []).forEach(function (u) { if (u && u.outlet) at(u.outlet).update = u; });
    return Object.keys(by).sort().map(function (k) { return by[k]; });
  }

  /** The form of an outlet's setting: rollout without one. */
  function updateDraft(u) {
    return { mode: u && u.mode === "hold" ? "hold" : "rollout", version: (u && u.version) || "", manifest_url: (u && u.manifest_url) || "" };
  }

  var VERSION = /^v?[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}(-[0-9A-Za-z.-]{1,40})?$/;

  /** What is wrong with a draft before it is sent ("" when nothing), in the kernel's own words. */
  function updateProblem(d) {
    if (d.mode === "hold" && !VERSION.test(String(d.version || "").trim())) return T("Tulis versi yang ditahan seperti 1.4.2 (boleh diawali v).");
    var u = String(d.manifest_url || "").trim();
    if (u && (!/^https:\/\/[^\s/@]+(\/\S*)?$/.test(u) || u.length > 500)) return T("Alamat manifest harus https://, paling panjang 500 karakter.");
    return "";
  }

  /** The PUT body of a draft. */
  function updateBody(d) {
    var b = { mode: d.mode === "hold" ? "hold" : "rollout" };
    if (b.mode === "hold") b.version = String(d.version || "").trim();
    var u = String(d.manifest_url || "").trim();
    if (u) b.manifest_url = u;
    return b;
  }

  var UPDATE_STATES = {
    current: T("Versi terbaru"), available: T("Versi baru tersedia"), installed: T("Baru dipasang, sedang dicoba"), committed: T("Versi baru dipakai"),
    rolled_back: T("Dikembalikan ke versi lama"), refused: T("Rilis ditolak"), error: T("Gagal memeriksa pembaruan"), unknown: T("Tidak diketahui")
  };
  function updateStateText(st) { return UPDATE_STATES[st] || UPDATE_STATES.unknown; }

  var DEVICE_STATUS = { ok: T("Tersambung"), error: T("Bermasalah"), unknown: T("Belum dibuka"), disabled: T("Dimatikan") };
  function deviceStatusText(st) { return DEVICE_STATUS[st] || DEVICE_STATUS.unknown; }

  var DRIVERS = { scanner: T("Pemindai barcode"), scale: T("Timbangan") };
  function driverText(d) { return DRIVERS[d] || T("Perangkat lain"); }

  /** A printer's real-time state from rangka-edge (contract 0162 §1): [{text, tone}] for each problem it reports, paper
   * first, then the cover and offline (each a word on screen, so a screen reader reads it with the printer); [] when it reports none or sent no real-time fields (an older agent, a browser). */
  function printerFlags(p) {
    var out = [];
    if (!p) return out;
    if (p.paper === "out") out.push({ text: T("Kertas habis"), tone: "bad" });
    else if (p.paper === "near_end") out.push({ text: T("Kertas hampir habis"), tone: "draft" });
    if (p.cover === "open") out.push({ text: T("Tutup printer terbuka"), tone: "bad" });
    if (p.online === false) out.push({ text: T("Offline"), tone: "bad" });
    return out;
  }

  RA.outletDevicesPure = { outletGroups: outletGroups, updateDraft: updateDraft, updateBody: updateBody, updateProblem: updateProblem,
    updateStateText: updateStateText, deviceStatusText: deviceStatusText, driverText: driverText, printerFlags: printerFlags };

  /* ================================================================ views */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useContext = React.useContext;

  function when(iso) { return !iso ? "" : RA.historyTime ? RA.historyTime(iso) : iso; }
  function tone(st) { return st === "ok" || st === "committed" || st === "current" ? "ok" : st === "error" || st === "refused" || st === "rolled_back" ? "bad" : "draft"; }

  function DeviceCard(p) {
    var d = p.device, s = d.status || {}, q = s.queue || {};
    var printers = s.printers || [], devices = s.devices || [], up = s.update || null;
    return h("li", { className: "ap-odev-card" },
      h("div", { className: "ap-odev-head" },
        h("b", null, d.name || d.code), h("span", { className: "ap-muted" }, d.code + " · " + (d.kind === "edge" ? "rangka-edge" : T("Browser")))),
      h("p", { className: "ap-muted" }, d.status_at ? T("Terakhir lapor {when}", { when: when(d.status_at) }) + (s.version ? " · " + T("versi {v}", { v: s.version }) : "") +
        (q.pending ? " · " + T("{n} menunggu dikirim", { n: q.pending }) : "") : T("Belum pernah lapor")),
      printers.length ? h("ul", { className: "ap-odev-list", "aria-label": T("Printer") }, printers.map(function (x, i) {
        var flags = printerFlags(x);
        return h("li", { key: "p" + i },
          h("span", null, x.name || T("Printer")), h(R.Lozenge, { tone: tone(x.status) }, deviceStatusText(x.status)),
          flags.map(function (f, j) { return h(R.Lozenge, { key: "f" + j, tone: f.tone }, f.text); }),
          x.error ? h("small", null, x.error) : null, x.checked_at ? h("small", null, T("Dicek {when}", { when: when(x.checked_at) })) : null);
      })) : null,
      devices.length ? h("ul", { className: "ap-odev-list", "aria-label": T("Pemindai dan timbangan") }, devices.map(function (x, i) {
        return h("li", { key: "d" + i }, h("span", null, x.name + " · " + driverText(x.driver)), h(R.Lozenge, { tone: tone(x.status) }, deviceStatusText(x.status)),
          x.error ? h("small", null, x.error) : null, x.last_read_at ? h("small", null, T("Terakhir dibaca {when}", { when: when(x.last_read_at) })) : null);
      })) : null,
      up ? h("p", { className: "ap-odev-update" }, h(R.Lozenge, { tone: tone(up.state) }, updateStateText(up.state)),
        up.version ? " " + up.version : "", up.error ? h("small", null, up.error) : null,
        up.checked_at ? h("small", null, T("Diperiksa {when}", { when: when(up.checked_at) })) : null) : null);
  }

  function UpdateForm(p) {
    var ctx = p.ctx, g = p.group, id = "ap-odev-" + String(g.outlet).replace(/[^A-Za-z0-9_-]/g, "_");
    var ds = useState(function () { return updateDraft(g.update); }), d = ds[0], setD = ds[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var ms = useState(null), msg = ms[0], setMsg = ms[1];
    // the setting as the kernel answers it after a save or a reload; the form stays mounted, so the saved message stays
    var stamp = g.update ? g.update.updated_at : "";
    useEffect(function () { setD(updateDraft(g.update)); }, [stamp]);
    function set(k, v) { var n = Object.assign({}, d); n[k] = v; setD(n); setMsg(null); }
    function save(e) {
      e.preventDefault();
      var bad = updateProblem(d);
      if (bad) { setMsg({ tone: "bad", text: bad }); return; }
      setBusy(true);
      ctx.api.putEdgeUpdate(g.outlet, updateBody(d)).then(function () { setBusy(false); setMsg({ tone: "ok", text: T("Pengaturan pembaruan disimpan.") }); p.onSaved(); },
        function (x) { setBusy(false); setMsg({ tone: "bad", text: (x && x.message) || T("Pengaturan belum tersimpan.") }); });
    }
    function clear() {
      setBusy(true);
      ctx.api.deleteEdgeUpdate(g.outlet).then(function () { setBusy(false); setD(updateDraft(null)); setMsg({ tone: "ok", text: T("Perangkat outlet ini kembali memakai sumber rilisnya sendiri.") }); p.onSaved(); },
        function (x) { setBusy(false); setMsg({ tone: "bad", text: (x && x.message) || T("Pengaturan belum terhapus.") }); });
    }
    return h("form", { className: "ap-odev-form", onSubmit: save, "aria-labelledby": id + "-h" },
      h("h3", { id: id + "-h" }, T("Pembaruan rangka-edge")),
      h("div", { role: "radiogroup", "aria-label": T("Cara pembaruan"), className: "ap-dev-options" },
        [["rollout", T("Ikuti rilis terbaru"), T("Setiap rilis bertanda tangan dipasang otomatis, bertahap sesuai rilisnya.")],
          ["hold", T("Tahan di satu versi"), T("Perangkat outlet ini tetap di versi yang kamu tulis sampai kamu ubah.")]].map(function (o) {
          return h("label", { key: o[0], className: "ap-dev-option" + (d.mode === o[0] ? " on" : "") },
            h("input", { type: "radio", name: id + "-mode", value: o[0], checked: d.mode === o[0], disabled: p.readOnly, onChange: function () { set("mode", o[0]); } }),
            h("span", null, h("b", null, o[1]), h("small", null, o[2])));
        })),
      d.mode === "hold" ? h(R.Field, { id: id + "-version", label: T("Versi"), value: d.version, placeholder: "1.4.2", autoComplete: "off", disabled: p.readOnly,
        onChange: function (x) { set("version", x.target.value); } }) : null,
      h(R.Field, { id: id + "-manifest", label: T("Alamat manifest rilis (opsional)"), value: d.manifest_url, type: "url", autoComplete: "off", disabled: p.readOnly,
        hint: T("Kosongkan untuk memakai sumber rilis bawaan rangka-edge."), onChange: function (x) { set("manifest_url", x.target.value); } }),
      msg ? h(R.Alert, { tone: msg.tone, title: msg.text }) : null,
      p.readOnly ? null : h("div", { className: "ap-dev-actions" },
        h(R.Button, { type: "submit", variant: "primary", loading: busy, disabled: busy }, T("Simpan")),
        g.update ? h(R.Button, { variant: "quiet", disabled: busy, onClick: clear }, T("Pakai sumber bawaan perangkat")) : null));
  }

  function OutletDevices(p) {
    var ctx = p.ctx;
    var ss = useState({ loading: true, devices: [], updates: [], error: null }), s = ss[0], setS = ss[1];
    function load() {
      Promise.all([ctx.api.devices(), ctx.api.edgeUpdates()]).then(function (x) {
        setS({ loading: false, devices: (x[0] && x[0].items) || [], updates: (x[1] && x[1].items) || [], error: null });
      }, function (e) { setS({ loading: false, devices: [], updates: [], error: e }); });
    }
    useEffect(load, []);
    var roles = (ctx.meta && ctx.meta.user && ctx.meta.user.roles) || [];
    var readOnly = roles.indexOf("owner") < 0 && roles.indexOf("head_office") < 0;
    var body;
    if (s.loading) body = h(R.Skeleton, { variant: "card", height: 160 });
    else if (s.error) body = h(R.Alert, { tone: "bad", title: s.error.status === 403 ? T("Hanya pemilik atau kantor pusat yang bisa melihat perangkat outlet.") : (s.error.message || T("Perangkat belum bisa dimuat.")) });
    else {
      var groups = outletGroups(s.devices, s.updates);
      body = groups.length ? groups.map(function (g) {
        return h("section", { key: g.outlet, className: "ap-odev-outlet", "aria-labelledby": "ap-odev-o-" + g.outlet },
          h("h2", { id: "ap-odev-o-" + g.outlet }, T("Outlet {outlet}", { outlet: g.outlet || "-" })),
          g.devices.length ? h("ul", { className: "ap-odev-cards", "aria-label": T("Perangkat outlet {outlet}", { outlet: g.outlet }) }, g.devices.map(function (d) { return h(DeviceCard, { key: d.id, device: d }); }))
            : h("p", { className: "ap-muted" }, T("Belum ada perangkat terpasang di outlet ini.")),
          h(UpdateForm, { key: g.outlet, ctx: ctx, group: g, readOnly: readOnly, onSaved: load }));
      }) : h(R.EmptyState, { title: T("Belum ada perangkat outlet") }, T("Pasangkan perangkat kasir atau rangka-edge dulu dengan kode pemasangan."));
    }
    return h(React.Fragment, null,
      h(R.PageHeader, { title: T("Perangkat outlet") }),
      h("div", { className: "rk-shell-content ap-odev" },
        h("p", { className: "ap-muted" }, T("Kasir dan rangka-edge di tiap outlet: kapan terakhir lapor, printer, pemindai dan timbangannya, dan pembaruan rangka-edge.")),
        body));
  }

  RA.OutletDevicesPage = function OutletDevicesPage() {
    var ctx = useContext(RA.Ctx);
    return h(OutletDevices, { ctx: ctx });
  };
})(window);
