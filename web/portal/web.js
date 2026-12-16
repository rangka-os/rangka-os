/* Web pages (contract 0158 §3): the only script of a web page, loaded when it has a contact form or a map.
 *
 * - A contact form posts to its intake page's own POST {base}/submit (contract 0109 §4): the form token comes from the
 *   intake's {base}/data when the visitor first touches the form (the cached page holds none), the honeypot, consent
 *   and an Idempotency-Key go with it, and the kernel's limits answer as they do for the form's own page.
 * - A map loads Leaflet from /app/vendor and the tiles of system.rk maps only when the visitor presses "Tampilkan peta".
 *
 * Pure helpers (test/web.test.js): number, body, firstMissing, errorTarget. Text only goes through textContent.
 */
(function (root) {
  "use strict";

  var NUMERIC = { int: 1, float: 1, currency: 1, percent: 1, rating: 1, duration: 1 };
  var FORM_MIN_AGE = 2100; // a form token is good 2 s after it was issued (contract 0109 §5), with a margin

  /** "25.000", "12,5", "12.5" or "1500" as a number; null when it is none (the same reading as intake.js). */
  function number(s) {
    s = String(s).trim();
    if (!/^[+-]?(\d{1,3}(\.\d{3})+|\d+)(,\d+)?$/.test(s)) {
      if (/^[+-]?\d+\.\d+$/.test(s)) { var p = Number(s); return isFinite(p) ? p : null; }
      return null;
    }
    var n = Number(s.replace(/\./g, "").replace(",", "."));
    return isFinite(n) ? n : null;
  }

  /** The submit body from the form's items ({name, type, visitor, value}): visitor keys (v_name → name), fields by
   *  name (numbers as numbers, a datetime as UTC ISO, empties left out, a check only when ticked), the token, the
   *  honeypot and the consent box when the form has one. */
  function body(items, form, website, consent) {
    var visitor = {}, fields = {};
    (items || []).forEach(function (it) {
      var v = it.value;
      if (it.visitor) {
        if (typeof v === "string" && v.trim() !== "") visitor[String(it.name).replace(/^v_/, "")] = v.trim();
        return;
      }
      if (it.type === "check") { if (v === true) fields[it.name] = true; return; }
      if (typeof v !== "string" || v.trim() === "") return;
      v = v.trim();
      if (NUMERIC[it.type]) { var n = number(v); fields[it.name] = n === null ? v : n; }
      else if (it.type === "datetime") { var t = new Date(v); fields[it.name] = isNaN(t.getTime()) ? v : t.toISOString(); }
      else fields[it.name] = v;
    });
    var b = { visitor: visitor, fields: fields, form: form || "", website: website || "" };
    if (consent !== undefined) b.consent = consent === true;
    return b;
  }

  /** The first required item left empty, or null. */
  function firstMissing(items) {
    for (var i = 0; i < (items || []).length; i++) {
      var it = items[i];
      if (!it.required) continue;
      if (it.type === "check" || it.name === "consent" ? it.value !== true : (typeof it.value !== "string" || it.value.trim() === "")) return it;
    }
    return null;
  }

  /** Which item a refusal belongs to ({name, message}) or the general message ({name: "", message}). */
  function errorTarget(status, json) {
    var e = (json && json.error) || {};
    if (status === 429) return { name: "", message: e.message || "Terlalu banyak kiriman. Coba lagi sebentar." };
    if (e.code === "portal_consent") return { name: "consent", message: e.message || "Centang persetujuan dulu ya." };
    if (/^visitor_/.test(e.code || "") && e.key) return { name: "v_" + e.key, message: e.message || "" };
    if (e.key) return { name: e.key, message: e.message || "" };
    return { name: "", message: e.message || "Pesan belum bisa dikirim. Coba lagi sebentar." };
  }

  function randomKey() {
    var a = new Uint8Array(16);
    (root.crypto || {}).getRandomValues ? root.crypto.getRandomValues(a) : a.forEach(function (_, i) { a[i] = Math.floor(Math.random() * 256); });
    return Array.prototype.map.call(a, function (x) { return (x < 16 ? "0" : "") + x.toString(16); }).join("");
  }

  root.RKWeb = { number: number, body: body, firstMissing: firstMissing, errorTarget: errorTarget };
  if (typeof document === "undefined") return;

  /* ------------------------------------------------------------------ the contact form */

  function setupForm(form) {
    var base = form.getAttribute("data-form");
    var msg = form.querySelector(".msg");
    var button = form.querySelector("button[type=submit]");
    var token = null, issued = 0, loading = null, key = null, busy = false;

    function fetchToken(fresh) {
      if (fresh) loading = null;
      if (!loading) {
        loading = fetch(base + "/data", { credentials: "omit", cache: "no-store" }).then(function (r) {
          if (!r.ok) throw new Error(String(r.status));
          return r.json();
        }).then(function (d) { token = d.form || ""; issued = Date.now(); return token; });
        loading.catch(function () { loading = null; });
      }
      return loading;
    }
    form.addEventListener("focusin", function () { fetchToken(false).catch(function () {}); }, { once: true });

    function controls() { return Array.prototype.slice.call(form.querySelectorAll("input[name], select[name], textarea[name]")); }
    function items() {
      return controls().filter(function (el) { return el.name !== "website"; }).map(function (el) {
        return { el: el, name: el.name, type: el.getAttribute("data-type") || (el.name === "consent" ? "check" : "data"), visitor: el.hasAttribute("data-visitor"),
          required: el.required, value: el.type === "checkbox" ? el.checked : el.value };
      });
    }
    function errorOf(el) {
      var n = el.nextElementSibling;
      if (el.type === "checkbox" && el.parentNode) n = el.parentNode.nextElementSibling;
      return n && n.classList && n.classList.contains("err") ? n : null;
    }
    function clear() {
      controls().forEach(function (el) { el.removeAttribute("aria-invalid"); var e = errorOf(el); if (e) { e.textContent = ""; e.hidden = true; } });
      msg.textContent = ""; msg.className = "msg";
    }
    function show(name, text) {
      var el = name ? form.querySelector("[name='" + name.replace(/[^a-z0-9_]/gi, "") + "']") : null;
      var e = el && errorOf(el);
      if (el && e) {
        el.setAttribute("aria-invalid", "true");
        e.textContent = text; e.hidden = false; el.focus();
        return;
      }
      msg.textContent = text; msg.className = "msg bad";
    }
    function done() { busy = false; button.disabled = false; }

    form.addEventListener("submit", function (ev) {
      ev.preventDefault();
      if (busy) return;
      clear();
      var list = items();
      var miss = firstMissing(list);
      if (miss) {
        var label = form.querySelector("label[for='" + miss.el.id + "']");
        var words = label ? Array.prototype.filter.call(label.childNodes, function (n) { return n.nodeType === 3; }).map(function (n) { return n.textContent; }).join(" ").trim() : "";
        show(miss.name, miss.name === "consent" ? "Centang persetujuan dulu ya." : miss.type === "check" ? "Centang " + (words || "pilihan ini").toLowerCase() + " dulu ya." : "Isi " + (words || "isian ini").toLowerCase() + " dulu ya.");
        return;
      }
      busy = true; button.disabled = true;
      msg.textContent = "Mengirim…";
      var consent = form.querySelector("[name=consent]");
      var hp = form.querySelector("[name=website]");
      if (!key) key = randomKey();
      function send(retried) {
        return fetchToken(false).then(function () {
          var wait = Math.max(0, FORM_MIN_AGE - (Date.now() - issued));
          return new Promise(function (res) { setTimeout(res, wait); });
        }).then(function () {
          var b = body(list, token, hp ? hp.value : "", consent ? consent.checked : undefined);
          return fetch(base + "/submit", { method: "POST", credentials: "omit", cache: "no-store",
            headers: { "Content-Type": "application/json", "Idempotency-Key": key }, body: JSON.stringify(b) });
        }).then(function (r) {
          return r.json().then(function (j) { return { status: r.status, json: j }; }, function () { return { status: r.status, json: {} }; });
        }).then(function (res) {
          var code = res.json && res.json.error && res.json.error.code;
          if (code === "portal_form_stale" && !retried) { key = randomKey(); return fetchToken(true).then(function () { return send(true); }); }
          return res;
        });
      }
      send(false).then(function (res) {
        done();
        if (res.status === 201) {
          key = null; loading = null;
          form.reset();
          msg.textContent = (res.json && res.json.thanks) || "Terima kasih, pesan kamu sudah terkirim.";
          msg.className = "msg ok";
          return;
        }
        if (res.status < 500 && res.status !== 429) key = null; // a final refusal: the next try is a new message
        var t = errorTarget(res.status, res.json);
        show(t.name, t.message);
      }, function () {
        done();
        msg.textContent = "Tidak tersambung. Periksa internet lalu kirim lagi."; msg.className = "msg bad";
      });
    });
  }

  /* ------------------------------------------------------------------ the map */

  var leaflet = null;
  function loadLeaflet() {
    if (root.L) return Promise.resolve(root.L);
    if (leaflet) return leaflet;
    leaflet = new Promise(function (resolve, reject) {
      var css = document.createElement("link");
      css.rel = "stylesheet"; css.href = "/app/vendor/leaflet.css";
      document.head.appendChild(css);
      var s = document.createElement("script");
      s.src = "/app/vendor/leaflet.min.js";
      s.onload = function () { root.L ? resolve(root.L) : reject(new Error("leaflet")); };
      s.onerror = function () { leaflet = null; reject(new Error("leaflet")); };
      document.head.appendChild(s);
    });
    return leaflet;
  }

  function setupMap(box) {
    var btn = box.querySelector("button");
    if (!btn) return;
    btn.addEventListener("click", function () {
      btn.disabled = true; btn.textContent = "Memuat peta…";
      loadLeaflet().then(function (L) {
        var lat = Number(box.getAttribute("data-lat")), lng = Number(box.getAttribute("data-lng"));
        box.textContent = "";
        box.setAttribute("role", "region");
        box.setAttribute("aria-label", "Peta " + (box.getAttribute("data-label") || "lokasi"));
        var map = L.map(box, { scrollWheelZoom: false }).setView([lat, lng], Number(box.getAttribute("data-zoom")) || 16);
        var opts = { maxZoom: Number(box.getAttribute("data-max")) || 19, attribution: box.getAttribute("data-attr") || "" };
        if (box.getAttribute("data-sub")) opts.subdomains = box.getAttribute("data-sub");
        L.tileLayer(box.getAttribute("data-tiles"), opts).addTo(map);
        var m = L.circleMarker([lat, lng], { radius: 9, color: "#a33b23", weight: 3, fillColor: "#e0623f", fillOpacity: 0.9 }).addTo(map);
        if (box.getAttribute("data-label")) m.bindTooltip(box.getAttribute("data-label"), { permanent: true, direction: "top", offset: [0, -10] });
      }, function () {
        btn.disabled = false; btn.textContent = "Peta belum bisa dimuat. Coba lagi";
      });
    });
  }

  function start() {
    Array.prototype.forEach.call(document.querySelectorAll("form.cform[data-form]"), setupForm);
    Array.prototype.forEach.call(document.querySelectorAll(".mapbox"), setupMap);
  }
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", start); else start();
})(typeof window !== "undefined" ? window : globalThis);
