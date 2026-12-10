// Posting from an open page (contract 0109): every create carries the page's form token (`form`) and an empty honeypot
// (`website`). A stale token is refreshed once from {base}/data and the post is resent once, no sooner than the server's
// minimum form age after the fresh token arrived (a younger token is refused as too fresh). A 429 resolves with the wait.
(function (root) {
  "use strict";
  var MIN_AGE_MS = 2000; // the kernel's portalFormMinAge
  var lastHoneypot = null; // the input honeypot() made last: its value goes out as `website`
  var latest = {};       // base -> {form, at}: the newest token this page has and when it arrived

  function defaults(opts) {
    opts = opts || {};
    return { key: opts.key, honeypot: opts.honeypot, now: opts.now || Date.now, sleep: opts.sleep || function (ms) { return new Promise(function (r) { setTimeout(r, ms); }); },
      fetch: opts.fetch || (typeof fetch === "function" ? function () { return fetch.apply(root, arguments); } : null) };
  }
  function json(res) {
    return res.json().catch(function () { return {}; }).then(function (j) {
      var out = { status: res.status, json: j };
      if (res.status === 429 || res.status === 409) {
        var h = res.headers && res.headers.get ? Number(res.headers.get("Retry-After")) : NaN;
        out.retryAfter = isFinite(h) && h > 0 ? h : 0;
      }
      return out;
    });
  }
  // the page calls this with the /data it fetched, so the first post needs no extra round trip
  function use(base, data, at) {
    if (data && typeof data.form === "string") latest[base] = { form: data.form, at: at === undefined ? Date.now() : at };
  }
  function getData(base, o) {
    return o.fetch(base + "/data", { credentials: "omit", cache: "no-store", referrerPolicy: "no-referrer" }).then(function (res) {
      if (!res.ok) return null;
      return res.json().then(function (d) { use(base, d, o.now()); return d; }, function () { return null; });
    }, function () { return null; });
  }
  // a token is refused until it is MIN_AGE_MS old: wait out what is left of that before using it
  function send(base, path, body, o) {
    var cur = latest[base];
    var wait = cur ? Math.max(0, MIN_AGE_MS - (o.now() - cur.at)) : 0;
    return (wait > 0 ? o.sleep(wait) : Promise.resolve()).then(function () { return sendNow(base, path, body, o); });
  }
  function sendNow(base, path, body, o) {
    var headers = { "Content-Type": "application/json" };
    if (o.key) headers["Idempotency-Key"] = o.key;
    var cur = latest[base];
    var b = {};
    Object.keys(body || {}).forEach(function (k) { b[k] = body[k]; });
    b.form = cur ? cur.form : "";
    var hp = o.honeypot || lastHoneypot;
    b.website = hp && typeof hp.value === "string" ? hp.value : "";
    return o.fetch(base + path, { method: "POST", credentials: "omit", cache: "no-store", referrerPolicy: "no-referrer", headers: headers, body: JSON.stringify(b) }).then(json, function () { return { status: 0, json: {} }; });
  }
  function post(base, path, body, opts) {
    var o = defaults(opts);
    var ready = latest[base] ? Promise.resolve() : getData(base, o);
    return ready.then(function () {
      return send(base, path, body, o);
    }).then(function (r) {
      if (r.status !== 400 || !r.json || !r.json.error || r.json.error.code !== "portal_form_stale") return r;
      return getData(base, o).then(function (d) {
        if (!d || !latest[base]) return r;
        return send(base, path, body, o);
      });
    });
  }
  // one file to an intake page's {base}/upload (contract 0129 §2): the form token and the honeypot go first, the file
  // last, as the kernel reads them. A stale token is refreshed once, like post(). Resolves {status, json, retryAfter}.
  function upload(base, file, opts) {
    var o = defaults(opts);
    function once() {
      var cur = latest[base];
      var wait = cur ? Math.max(0, MIN_AGE_MS - (o.now() - cur.at)) : 0;
      return (wait > 0 ? o.sleep(wait) : Promise.resolve()).then(function () {
        var fd = new FormData();
        fd.append("form", latest[base] ? latest[base].form : "");
        var hp = o.honeypot || lastHoneypot;
        fd.append("website", hp && typeof hp.value === "string" ? hp.value : "");
        fd.append("file", file, file && file.name ? file.name : "file");
        return o.fetch(base + "/upload", { method: "POST", credentials: "omit", cache: "no-store", referrerPolicy: "no-referrer", body: fd })
          .then(json, function () { return { status: 0, json: {} }; });
      });
    }
    var ready = latest[base] ? Promise.resolve() : getData(base, o);
    return ready.then(once).then(function (r) {
      if (r.status !== 400 || !r.json || !r.json.error || r.json.error.code !== "portal_form_stale") return r;
      return getData(base, o).then(function (d) { return d && latest[base] ? once() : r; });
    });
  }

  // the hidden field bots fill: a real visitor never reaches it (inert, off screen, no autofill, no password-manager prompt).
  // post() sends its value as `website`, so a filled one makes the kernel drop the create.
  function honeypot() {
    var wrap = document.createElement("div");
    wrap.setAttribute("aria-hidden", "true");
    wrap.setAttribute("inert", "");
    wrap.style.cssText = "position:absolute;left:-10000px;top:auto;width:1px;height:1px;overflow:hidden";
    var inp = document.createElement("input");
    inp.type = "text"; inp.name = "website"; inp.tabIndex = -1; inp.autocomplete = "off"; inp.value = "";
    inp.setAttribute("data-1p-ignore", "");
    inp.setAttribute("data-lpignore", "true");
    inp.setAttribute("data-form-type", "other");
    wrap.appendChild(inp);
    lastHoneypot = inp;
    return wrap;
  }
  // a fresh Idempotency-Key for one submit (kept by the page until it succeeds, so a resend returns the first answer)
  function newKey(prefix) {
    var a = new Uint8Array(16);
    try { (root.crypto || root.msCrypto).getRandomValues(a); } catch (e) { for (var i = 0; i < a.length; i++) a[i] = Math.floor(Math.random() * 256); }
    return (prefix || "op-") + Array.prototype.map.call(a, function (x) { return ("0" + x.toString(16)).slice(-2); }).join("");
  }
  // the words for the refusals every open page can meet
  function refusal(r) {
    var e = (r && r.json && r.json.error) || {};
    if (r.status === 0) return "Koneksi terputus. Coba lagi setelah internet kembali.";
    if (r.status === 409 && e.code === "order_in_progress") return r.retryAfter ? "Pesanan masih diproses. Tunggu " + r.retryAfter + " detik, lalu kirim lagi." : "Pesanan masih diproses. Tunggu sebentar, lalu kirim lagi.";
    if (r.status === 429 && e.code === "portal_daily_max") return e.message || "Halaman ini sudah penuh hari ini. Coba lagi besok.";
    if (r.status === 429) return r.retryAfter ? "Terlalu banyak permintaan. Coba lagi dalam " + r.retryAfter + " detik." : "Terlalu banyak permintaan. Coba lagi sebentar lagi.";
    return e.message || "Belum terkirim. Coba lagi.";
  }

  // which page script draws an open page's /data: a receipt (its data carries `receipt`), a catalogue, an intake or a booking
  function pick(d) {
    if (!d || !d.page) return "";
    if (d.receipt && d.page.type === "catalogue") return "RKReceiptPage";
    if (d.page.type === "catalogue") return "RKCataloguePage";
    if (d.page.type === "intake") return "RKIntakePage";
    if (d.receipt && d.page.type === "booking") return "RKBookingReceipt";
    if (d.page.type === "booking") return "RKBookingPage";
    return "";
  }

  // keep the Idempotency-Key for a resend when the answer may not be final: no answer (0), a server error, a spent bucket
  // (the key only changes with the body) and the claim states 409 order_in_progress / order_unknown. Every other refusal is final.
  function keepKey(r) {
    var s = r && r.status, c = r && r.json && r.json.error && r.json.error.code;
    if (s === 0 || s >= 500 || s === 429) return true;
    return s === 409 && (c === "order_in_progress" || c === "order_unknown");
  }

  root.RKOpen = { pick: pick, keepKey: keepKey, post: post, upload: upload, use: use, honeypot: honeypot, newKey: newKey, refusal: refusal, MIN_AGE_MS: MIN_AGE_MS };
})(typeof window !== "undefined" ? window : globalThis);
