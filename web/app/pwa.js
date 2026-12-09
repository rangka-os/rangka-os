/* Rangka end-user app: installable app (PWA) glue on the page side.
 *
 * RangkaApp.pwa:
 *   start({onUpdate, onChange})  registers sw.js (scope /app/) when it can, and watches for an update, the install
 *                                prompt and the connection. onUpdate() fires once when a new version is waiting;
 *                                onChange() whenever installable / online / standalone changes.
 *   state()                      {online, installable, standalone, ios, iosHint}
 *   install()                    shows the browser's install prompt (Android, desktop Chrome/Edge); resolves to
 *                                "accepted" | "dismissed" | "unavailable"
 *   applyUpdate()                tells the waiting worker to take over, then reloads once it does
 *   themeColor(color)            sets <meta name="theme-color"> (the status bar of the installed app)
 *   name()                       the installed app's name from the manifest (a deployment can brand it, kernel
 *                                RANGKA_BRAND_DIR); "Rangka" until the manifest is read, then the window gets a
 *                                "rangka:appname" event
 *   push.refresh() / enable() / disable()
 *                                web push for a hosted business (contract 0074 §6). The page is framed by Rangka
 *                                Cloud, which owns the browser permission, the VAPID key and the subscription, so
 *                                the page only relays the ask to its parent with postMessage:
 *                                  to the parent    {type: "rangka:push", op: "state" | "enable" | "disable", id}
 *                                  from the parent  {type: "rangka:push-state", id, state}
 *                                state is "on" | "off" | "blocked" | "unsupported". A parent that does not answer
 *                                within 1.5 s leaves push "unsupported": no menu entry.
 *                                A page that is not framed uses its own kernel instead (contract 0098 §5) when
 *                                start() got the api, the worker is registered, the browser has PushManager and
 *                                Notification, and GET /api/v1/me/push says enabled with webpush available:
 *                                enable asks permission, subscribes with the kernel's VAPID key and registers the
 *                                device; disable unsubscribes and removes it. Otherwise "unsupported". The state
 *                                is "on" only when the kernel confirms this browser's subscription is this person's
 *                                in this organisation (POST …/devices/check). push.signOut() removes and
 *                                unsubscribes before the app signs out.
 *
 * The worker is not registered inside a frame (Rangka Cloud embeds the app; the outer page owns that origin's
 * install), without navigator.serviceWorker (plain HTTP on a LAN address, old browsers), or when the page asks
 * with ?sw=0 (tests, debugging). Everything still works without it, just not installable or offline.
 *
 * Pure helpers (unit-tested in test/pwa.test.js): canRegister, isIOS, isStandalone, appName, relayOrigin, pushAnswer,
 * vapidKey, subscriptionBody, deviceLabel.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};

  /* ================================================================ pure helpers */

  /** Whether this page may register the worker. env: {sw, framed, secure, search}. */
  function canRegister(env) {
    if (!env || !env.sw || env.framed || !env.secure) return false;
    return !/(^|[?&])sw=0(&|$)/.test(String(env.search || "").replace(/^\?/, ""));
  }

  /** iPhone or iPad Safari (iPadOS reports a Mac with touch). */
  function isIOS(ua, platform, touchPoints) {
    if (/iPhone|iPad|iPod/.test(ua || "")) return true;
    return platform === "MacIntel" && (touchPoints || 0) > 1;
  }

  /** Opened from the home screen (any browser), not in a browser tab. */
  function isStandalone(matchMedia, navigatorStandalone) {
    if (navigatorStandalone === true) return true;
    try { return !!(matchMedia && matchMedia("(display-mode: standalone)").matches); } catch (e) { return false; }
  }

  var PUSH_STATES = ["on", "off", "blocked", "unsupported"];

  /** The parent's origin to post to: the first ancestor origin, else the referrer's. "" when there is none (no relay). */
  function relayOrigin(ancestors, referrer) {
    var o = ancestors && ancestors[0] ? String(ancestors[0]) : "";
    if (!o && referrer) { try { o = new URL(referrer).origin; } catch (e) { o = ""; } }
    return /^https?:\/\/[^/]+$/.test(o) ? o : "";
  }

  /** The state a parent's answer carries when it answers this ask from this origin, else null. */
  function pushAnswer(data, id, from, origin) {
    if (!data || data.type !== "rangka:push-state" || data.id !== id || !origin || from !== origin) return null;
    return PUSH_STATES.indexOf(data.state) >= 0 ? data.state : null;
  }

  /** The name a phone shows under the app's icon: the manifest's short_name, else its name, else "Rangka". */
  function appName(manifest) {
    var m = manifest && typeof manifest === "object" ? manifest : {};
    var n = typeof m.short_name === "string" && m.short_name.trim() ? m.short_name : m.name;
    return typeof n === "string" && n.trim() ? n.trim().slice(0, 40) : T("Rangka");
  }

  /** The applicationServerKey bytes of a base64url VAPID public key (null when it is not 65 bytes). */
  function vapidKey(b64) {
    if (typeof b64 !== "string" || !b64) return null;
    var s = b64.replace(/-/g, "+").replace(/_/g, "/");
    while (s.length % 4) s += "=";
    var raw;
    try { raw = global.atob(s); } catch (e) { return null; }
    if (raw.length !== 65) return null;
    var out = new Uint8Array(raw.length);
    for (var i = 0; i < raw.length; i++) out[i] = raw.charCodeAt(i);
    return out;
  }

  /** The body of POST /api/v1/me/push/devices from a PushSubscription's toJSON(); null without endpoint and keys. */
  function subscriptionBody(json, label) {
    if (!json || typeof json.endpoint !== "string" || !json.keys || !json.keys.p256dh || !json.keys.auth) return null;
    return { kind: "webpush", endpoint: json.endpoint, keys: { p256dh: json.keys.p256dh, auth: json.keys.auth }, label: label || "" };
  }

  /** The proof of holding this browser's subscription for POST …/devices/check: its endpoint and keys.auth (re-review
   *  2 R2: other organisations' rows for it end only where auth matches); null without an endpoint. */
  function checkBody(json) {
    if (!json || typeof json.endpoint !== "string" || !json.endpoint) return null;
    return { endpoint: json.endpoint, auth: json.keys && typeof json.keys.auth === "string" ? json.keys.auth : "" };
  }

  /** What the person sees for this device in their list: "Chrome di Android", "Safari di iPhone", "Firefox di Windows". */
  function deviceLabel(ua) {
    ua = String(ua || "");
    var b = /Edg\//.test(ua) ? T("Edge") : /SamsungBrowser/.test(ua) ? T("Samsung Internet") : /OPR\//.test(ua) ? T("Opera") :
      /Firefox\//.test(ua) ? T("Firefox") : /Chrome\//.test(ua) ? T("Chrome") : /Safari\//.test(ua) ? T("Safari") : T("Browser");
    var o = /Android/.test(ua) ? T("Android") : /iPhone/.test(ua) ? "iPhone" : /iPad/.test(ua) ? "iPad" : /Windows/.test(ua) ? T("Windows") :
      /Mac OS X|Macintosh/.test(ua) ? "Mac" : /Linux/.test(ua) ? T("Linux") : "";
    return o ? b + " di " + o : b;
  }

  RA.pwaHelpers = { canRegister: canRegister, isIOS: isIOS, isStandalone: isStandalone, relayOrigin: relayOrigin, pushAnswer: pushAnswer,
    appName: appName, vapidKey: vapidKey, subscriptionBody: subscriptionBody, checkBody: checkBody, deviceLabel: deviceLabel };

  if (!global.document) return; // loaded by a unit test

  /* ================================================================ page side */

  var nav = global.navigator || {};
  var deferred = null; // the beforeinstallprompt event, kept until the user asks
  var waiting = null;  // the new worker waiting to take over
  var listeners = { update: null, change: null };
  var reloading = false;
  var appTitle = T("Rangka");

  /** Reads the manifest the page links (the deployment may have branded it) and names the app after it: iOS takes
   *  the home-screen name from apple-mobile-web-app-title when the person adds the page, not from the manifest. */
  function readManifest() {
    var link = global.document.querySelector('link[rel="manifest"]');
    if (!link || !global.fetch) return;
    global.fetch(link.href, { credentials: "same-origin" }).then(function (r) { return r.ok ? r.json() : null; }).then(function (m) {
      if (!m) return;
      appTitle = appName(m);
      var meta = global.document.querySelector('meta[name="apple-mobile-web-app-title"]');
      if (meta) meta.setAttribute("content", appTitle);
      // screens drawn before the name arrived (the offline splash) draw again with it
      try { global.dispatchEvent(new global.Event("rangka:appname")); } catch (e) { /* very old browser: next redraw */ }
    }, function () {});
  }
  // at load, not in start(): the sign-in and offline screens come before start(), and an iPhone can add the page
  // to its home screen from the sign-in screen
  readManifest();
  var pushState = null;
  var pushSeq = 0;
  var kernel = null; // the app's api (start opts.api): push from this kernel when not framed
  var swReg = null;  // the worker's registration, once registered
  var pushKey = "";  // the kernel's VAPID public key

  function framed() { try { return global.self !== global.top; } catch (e) { return true; } }

  function state() {
    var standalone = isStandalone(global.matchMedia && global.matchMedia.bind(global), nav.standalone);
    var ios = isIOS(nav.userAgent, nav.platform, nav.maxTouchPoints);
    return {
      online: nav.onLine !== false,
      installable: !!deferred && !standalone,
      standalone: standalone,
      updateReady: !!waiting,
      push: pushState, // null until the parent answered; "off" is the only one that offers "Nyalakan notifikasi"
      ios: ios,
      // iOS has no install prompt: the account menu shows how to add it from the Share sheet instead
      iosHint: ios && !standalone && !framed()
    };
  }

  function changed() { if (listeners.change) listeners.change(state()); }

  function foundWaiting(w) {
    if (!w || waiting === w) return;
    waiting = w;
    if (listeners.update) listeners.update();
    changed();
  }

  function watch(reg) {
    // a browser with workers turned off (policy, private modes, test runners) resolves without a registration
    if (!reg) return;
    // a worker already waiting (installed while another tab was open)
    if (reg.waiting && nav.serviceWorker.controller) foundWaiting(reg.waiting);
    reg.addEventListener("updatefound", function () {
      var w = reg.installing;
      if (!w) return;
      w.addEventListener("statechange", function () {
        // the first install (no controller yet) is not an update: nothing to reload
        if (w.state === "installed" && nav.serviceWorker.controller) foundWaiting(w);
      });
    });
    // look for a new version when the app comes back to the front (a phone keeps it open for days)
    global.document.addEventListener("visibilitychange", function () {
      if (global.document.visibilityState === "visible") reg.update().then(null, function () {});
    });
  }

  /** One relay round trip to Rangka Cloud (the parent frame); resolves to a push state, "unsupported" without an answer. */
  function relay(op) {
    var origin = framed() ? relayOrigin(global.location.ancestorOrigins, global.document.referrer) : "";
    if (!origin || !global.parent || global.parent === global) return Promise.resolve("unsupported");
    var id = "p" + (++pushSeq);
    return new Promise(function (resolve) {
      var done = false;
      function finish(st) {
        if (done) return;
        done = true;
        global.removeEventListener("message", on);
        clearTimeout(t);
        resolve(st);
      }
      function on(e) {
        if (e.source !== global.parent) return;
        var st = pushAnswer(e.data, id, e.origin, origin);
        if (st) finish(st);
      }
      var t = setTimeout(function () { finish("unsupported"); }, op === "enable" ? 60000 : 1500); // enable waits for the permission prompt
      global.addEventListener("message", on);
      try { global.parent.postMessage({ type: "rangka:push", op: op, id: id }, origin); } catch (e) { finish("unsupported"); }
    });
  }

  /** Push from this kernel (contract 0098 §5): only for a page that is not framed and can subscribe itself. */
  function nativeReady() {
    return !framed() && !!kernel && !!swReg && !!swReg.pushManager && !!global.PushManager && !!global.Notification;
  }

  function nativeState() {
    if (!nativeReady()) return Promise.resolve("unsupported");
    return kernel.pushInfo().then(function (info) {
      if (!info || !info.enabled || !info.webpush || !info.webpush.available || !vapidKey(info.webpush.public_key)) return "unsupported";
      pushKey = info.webpush.public_key;
      if (global.Notification.permission === "denied") return "blocked";
      // "on" only when the kernel holds this browser's subscription for this person in this organisation: a shared
      // browser that someone else subscribed shows "off" (review 18.14b M4)
      return swReg.pushManager.getSubscription().then(function (sub) {
        if (!sub || global.Notification.permission !== "granted") return "off";
        var b = checkBody(typeof sub.toJSON === "function" ? sub.toJSON() : null) || { endpoint: sub.endpoint, auth: "" };
        return kernel.pushCheck(b.endpoint, b.auth).then(function (r) { return r && r.mine ? "on" : "off"; }, function () { return "off"; });
      });
    }, function () { return "unsupported"; });
  }

  function nativeEnable() {
    if (!nativeReady() || !pushKey) return nativeState();
    return Promise.resolve(global.Notification.requestPermission()).then(function (p) {
      if (p === "denied") return "blocked";
      if (p !== "granted") return "off";
      // an old subscription (another VAPID key, a lost device row) is replaced, so the kernel always holds this one
      return swReg.pushManager.getSubscription().then(function (old) { return old ? old.unsubscribe() : true; }).then(function () {
        return swReg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: vapidKey(pushKey) });
      }).then(function (sub) {
        var body = subscriptionBody(sub.toJSON(), deviceLabel(nav.userAgent));
        if (!body) return sub.unsubscribe().then(function () { return "off"; });
        return kernel.pushSubscribe(body).then(function () { return "on"; }, function () {
          return sub.unsubscribe().then(function () { return "off"; }, function () { return "off"; });
        });
      });
    }).then(null, function () { return "off"; });
  }

  function nativeDisable() {
    if (!nativeReady()) return Promise.resolve("unsupported");
    return swReg.pushManager.getSubscription().then(function (sub) {
      if (!sub) return "off";
      var ep = sub.endpoint;
      return sub.unsubscribe().then(function () {
        return kernel.pushRemove(ep).then(function () { return "off"; }, function () { return "off"; });
      });
    }).then(null, function () { return "off"; });
  }

  /** Before signing out: forget this browser's subscription on the kernel and in the browser, so the next person on
   *  this browser never gets the previous person's notices (review 18.14b M4). Resolves either way. */
  function nativeSignOut() {
    if (framed() || !kernel || !swReg || !swReg.pushManager) return Promise.resolve();
    return swReg.pushManager.getSubscription().then(function (sub) {
      if (!sub) return;
      var ep = sub.endpoint;
      return kernel.pushRemove(ep).then(null, function () {}).then(function () { return sub.unsubscribe(); });
    }).then(function () { pushState = null; changed(); }, function () {});
  }

  function pushOp(op) {
    var run = framed() ? relay(op) : op === "enable" ? nativeEnable() : op === "disable" ? nativeDisable() : nativeState();
    return run.then(function (st) { pushState = st; changed(); return st; });
  }

  var started = false;
  function start(opts) {
    opts = opts || {};
    listeners.update = opts.onUpdate || null;
    listeners.change = opts.onChange || null;
    if (opts.api) kernel = opts.api;
    // the app can mount again (sign out, sign in): listeners move to the new mount, the worker registers once
    if (started) { changed(); return; }
    started = true;
    if (framed()) pushOp("state"); // fills state().push once the parent answers; not framed: after the worker registers

    global.addEventListener("beforeinstallprompt", function (e) {
      e.preventDefault(); // our own "Pasang aplikasi" in the account menu asks instead
      deferred = e;
      changed();
    });
    global.addEventListener("appinstalled", function () { deferred = null; changed(); });
    global.addEventListener("online", changed);
    global.addEventListener("offline", changed);

    var env = { sw: !!nav.serviceWorker, framed: framed(), secure: !!global.isSecureContext, search: global.location.search };
    if (!canRegister(env)) return;
    nav.serviceWorker.addEventListener("controllerchange", function () {
      if (!waiting || reloading) return; // the first claim after a fresh install: the page is already current
      reloading = true;
      global.location.reload();
    });
    nav.serviceWorker.register("sw.js", { scope: "./" }).then(function (reg) {
      watch(reg);
      if (reg) { swReg = reg; pushOp("state"); } // push from this kernel needs the registration
    }, function () {});
  }

  function install() {
    if (!deferred) return Promise.resolve("unavailable");
    var e = deferred;
    deferred = null;
    e.prompt();
    return (e.userChoice || Promise.resolve({ outcome: "dismissed" })).then(function (c) {
      changed();
      return c && c.outcome === "accepted" ? "accepted" : "dismissed";
    });
  }

  function applyUpdate() {
    if (waiting) waiting.postMessage({ type: "SKIP_WAITING" });
    else global.location.reload();
  }

  function themeColor(color) {
    if (!color) return;
    var metas = global.document.querySelectorAll('meta[name="theme-color"]');
    // the app's own theme picker wins over the light/dark media pair in index.html
    for (var i = 0; i < metas.length; i++) {
      metas[i].removeAttribute("media");
      metas[i].setAttribute("content", color);
    }
  }

  var push = {
    refresh: function () { return pushOp("state"); },
    enable: function () { return pushOp("enable"); },
    disable: function () { return pushOp("disable"); },
    signOut: nativeSignOut
  };

  RA.pwa = { start: start, state: state, install: install, applyUpdate: applyUpdate, themeColor: themeColor, push: push,
    name: function () { return appTitle; } };
})(window);
