/* Rangka end-user app: kernel adapter (the only code in the app that calls the kernel).
 *
 *   var api = RangkaAppAPI({ baseUrl: "" });
 *   api.me().then(function (me) { return api.meta().then(function (meta) { return api.features(meta, me); }); });
 *
 * Every method returns a Promise. Failures reject with ApiError {status, code, message, body, fieldErrors, warnings,
 * needsForce}. 422 bodies are {errors:[{field?,rule?,code,message}], warnings, needs_force?}; other bodies are
 * {error:{code,message}}; network errors have status 0 and code "network". All requests send credentials.
 * Helpers on the namespace: parseRupiah, rupiah, money, tanggal, isMissingRoute, isFilesOff, printFormats, formatSize, parseSSE, ApiError.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var MONTHS = ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"];

  function ApiError(status, code, message, body) {
    var e = new Error(message || code || T("Permintaan gagal"));
    e.name = "ApiError";
    e.status = status;
    e.code = code;
    e.body = body;
    e.fieldErrors = {};
    e.warnings = [];
    e.needsForce = false;
    // a script's refusal (422 script_failed, contract 0108 §6) carries its field errors inside error
    var list = body && (Array.isArray(body.errors) ? body.errors : body.error && Array.isArray(body.error.errors) ? body.error.errors : null);
    if (list) {
      list.forEach(function (x) {
        if (x && x.field && !(x.field in e.fieldErrors)) e.fieldErrors[x.field] = x.message;
      });
      e.warnings = body.warnings || [];
    }
    if (body && body.needs_force) e.needsForce = true;
    return e;
  }

  function isMissingRoute(err) {
    return !!err && err.status === 404 && err.code === "not_found" && /^no such endpoint/.test(err.message || "");
  }

  /** Attachments are off for this install: the route is missing (404) or the files capability is off (501 files_disabled). */
  function isFilesOff(err) {
    return isMissingRoute(err) || (!!err && err.status === 501 && err.code === "files_disabled");
  }

  /** Print formats of a model, default first: meta.models[m].prints [{name, label, paper, default}] (S3), or the older
   *  top-level meta.prints {name: {name, model, label, paper}} filtered to the model. */
  function printFormats(meta, model) {
    meta = meta || {};
    var own = ((meta.models || {})[model] || {}).prints;
    var list = Array.isArray(own) ? own.slice() : [];
    if (!list.length && meta.prints && !Array.isArray(meta.prints)) {
      Object.keys(meta.prints).forEach(function (k) {
        var p = meta.prints[k];
        if (p && p.model === model) list.push(p);
      });
    }
    var def = list.filter(function (p) { return p.default; });
    return def.concat(list.filter(function (p) { return !p.default; }));
  }

  /** 1,2 MB / 512 KB / 900 B (Indonesian decimal comma, one decimal at most). */
  function formatSize(n) {
    n = Number(n) || 0;
    var unit = ["B", "KB", "MB", "GB"], i = 0;
    while (n >= 1024 && i < unit.length - 1) { n /= 1024; i++; }
    var t = i === 0 ? String(Math.round(n)) : String(Math.round(n * 10) / 10).replace(".", ",");
    return t + " " + unit[i];
  }

  /** "Rp 1.250.000" / "1.250.000" / "1,250,000" / "1250000" / "12,5" → integer rupiah. A "," or "." groups thousands
   *  when every group after it has exactly 3 digits and the part before the first separator is not "0" or empty;
   *  otherwise it is a decimal mark, rounded half-up ("0,500" = 1). */
  function parseRupiah(text) {
    if (BASE.code !== "IDR") return parseBase(text);
    if (typeof text === "number") return Math.round(text);
    var s = String(text == null ? "" : text).replace(/[^0-9,.\-]/g, "");
    var neg = /^-/.test(s);
    s = s.replace(/-/g, "");
    if (s.replace(/[,.]/g, "") === "") return 0;
    var last = Math.max(s.lastIndexOf(","), s.lastIndexOf("."));
    var whole = s, frac = "";
    var first = s.search(/[,.]/);
    if (first >= 0 && (first === 0 || s.slice(0, first) === "0")) {
      // "0,500", ",5": nothing to group before the separator, so it is a decimal mark
      whole = s.slice(0, first); frac = s.slice(first + 1);
    } else if (last >= 0) {
      var groups = s.split(s.charAt(last)).slice(1);
      if (!groups.every(function (x) { return x.length === 3; })) { whole = s.slice(0, last); frac = s.slice(last + 1); }
    }
    whole = whole.replace(/[,.]/g, "");
    frac = frac.replace(/[,.]/g, "");
    var n = parseFloat((whole || "0") + "." + (frac || "0"));
    if (isNaN(n)) return 0;
    n = Math.floor(n + 0.5);
    return neg ? -n : n;
  }

  /* The organisation's base currency (contract 0159, /api/v1/meta currency): a currency field holds whole minor units
   * of it. IDR (the default, every site before 0159) keeps rupiah and parseRupiah exactly as they were; another base
   * writes "USD 1.250,50" for 125050 and reads "12,50" (or "12.50", "USD 12,50") as 1250. setBase sets it (api.meta
   * does, for the signed-in organisation) and passes it on to the design system's amounts. */
  var BASE = { code: "IDR", minor: 0 };
  var MINOR = { IDR: 0, JPY: 0, KRW: 0, VND: 0, BHD: 3, KWD: 3, OMR: 3 }; // ISO 4217 decimals; others 2 (contract 0159 §3)
  function minorUnits(code) { code = String(code || "IDR").toUpperCase(); return code in MINOR ? MINOR[code] : 2; }
  function setBase(c) {
    c = c || {};
    var code = typeof c.code === "string" && /^[A-Z]{3}$/.test(c.code) ? c.code : "IDR";
    BASE = { code: code, minor: code === "IDR" ? 0 : minorUnits(code) };
    if (global.Rangka && global.Rangka.setCurrency) global.Rangka.setCurrency({ code: BASE.code, minor_units: BASE.minor });
    return BASE;
  }
  function base() { return { code: BASE.code, minor: BASE.minor }; }
  /** A typed amount in the base's major units as whole minor units: the grouping rules of parseRupiah, then × 10^minor. */
  function parseBase(text) {
    var p = Math.pow(10, BASE.minor);
    if (typeof text === "number") return Math.round(text * p);
    var s = String(text == null ? "" : text).replace(/[^0-9,.\-]/g, "");
    var neg = /^-/.test(s);
    s = s.replace(/-/g, "");
    if (s.replace(/[,.]/g, "") === "") return 0;
    var last = Math.max(s.lastIndexOf(","), s.lastIndexOf(".")), whole = s, frac = "", first = s.search(/[,.]/);
    if (first >= 0 && (first === 0 || s.slice(0, first) === "0")) { whole = s.slice(0, first); frac = s.slice(first + 1); }
    else if (last >= 0) {
      var groups = s.split(s.charAt(last)).slice(1);
      if (!groups.every(function (x) { return x.length === 3; })) { whole = s.slice(0, last); frac = s.slice(last + 1); }
    }
    whole = whole.replace(/[,.]/g, "") || "0";
    frac = frac.replace(/[,.]/g, "");
    // whole minor units from the digits, rounded half up on the first dropped digit: no binary float decides a cent
    var digits = frac.slice(0, BASE.minor), rest = frac.slice(BASE.minor);
    while (digits.length < BASE.minor) digits += "0";
    var n = parseInt(whole + digits, 10);
    if (isNaN(n)) return 0;
    if (rest && Number(rest.charAt(0)) >= 5) n += 1;
    return neg ? -n : n;
  }

  function rupiah(n) {
    if (BASE.code !== "IDR") {
      var x = Math.round(Number(n) || 0), p = Math.pow(10, BASE.minor), a = Math.abs(x);
      var w = String(Math.floor(a / p)).replace(/\B(?=(\d{3})+(?!\d))/g, "."), f = BASE.minor ? "," + String(a % p).padStart(BASE.minor, "0") : "";
      return (x < 0 ? "-" : "") + BASE.code + " " + w + f;
    }
    n = Math.round(Number(n) || 0);
    var s = String(Math.abs(n)).replace(/\B(?=(\d{3})+(?!\d))/g, ".");
    return (n < 0 ? "-" : "") + "Rp " + s;
  }

  /** An amount in a currency (contract 0013 money fields): IDR (or no code) as rupiah; any other ISO code before the
   *  amount, rounded half away from zero to 2 decimals on the decimal text (not a binary float: 10.005 -> 10,01), with
   *  the sign first as id-ID does ("-EUR 10,01"). "" for a value that is not a number. */
  function money(n, cur) {
    if (n == null || n === "") return "";
    cur = String(cur || "IDR").toUpperCase();
    if (cur === "IDR") return isFinite(Number(n)) ? (BASE.code === "IDR" ? rupiah(n) : "Rp " + String(Math.round(Number(n))).replace(/\B(?=(\d{3})+(?!\d))/g, ".")) : "";
    var m = /^\s*([+-]?)(\d*)(?:\.(\d*))?(?:e([+-]?\d+))?\s*$/i.exec(String(n));
    if (!m || (!m[2] && !m[3])) return "";
    var dec = minorUnits(cur); // ISO decimals (contract 0159 §6): two for most, none for JPY, three for KWD
    var digits = (m[2] || "0") + (m[3] || ""), point = (m[2] || "0").length + (m[4] ? parseInt(m[4], 10) : 0);
    while (point < 1) { digits = "0" + digits; point++; }
    while (digits.length < point + dec + 1) digits += "0";
    var keep = digits.slice(0, point + dec).split("").map(Number), carry = Number(digits.charAt(point + dec)) >= 5 ? 1 : 0;
    for (var i = keep.length - 1; i >= 0 && carry; i--) { keep[i] += 1; carry = keep[i] === 10 ? 1 : 0; if (carry) keep[i] = 0; }
    if (carry) keep.unshift(1);
    var whole = keep.slice(0, keep.length - dec).join("").replace(/^0+(?=\d)/, "") || "0", cents = dec ? keep.slice(-dec).join("") : "";
    var zero = /^0*$/.test(whole + cents);
    return (m[1] === "-" && !zero ? "-" : "") + cur + " " + whole.replace(/\B(?=(\d{3})+(?!\d))/g, ".") + (dec ? "," + cents : "");
  }

  function tanggal(iso) {
    if (global.RangkaI18n) return global.RangkaI18n.date(iso); // the person's language (contract 0125 §6)
    var m = /^(\d{4})-(\d{2})-(\d{2})/.exec(String(iso || ""));
    if (!m) return iso == null ? "" : String(iso);
    return parseInt(m[3], 10) + " " + MONTHS[parseInt(m[2], 10) - 1] + " " + m[1];
  }

  /** Server-sent events: feed each chunk of the stream as it arrives, with the same `state` object every time; returns
   *  the events completed by this chunk as [{type, data}] (data parsed as JSON). A frame split across chunks waits in
   *  state.buf; comments (": …") and frames whose data is not JSON are dropped. */
  function parseSSE(chunk, state) {
    state = state || {};
    var buf = (state.buf || "") + String(chunk == null ? "" : chunk), tail = "";
    if (buf.slice(-1) === "\r") { tail = "\r"; buf = buf.slice(0, -1); } // its "\n" may come in the next chunk
    var frames = buf.replace(/\r\n?/g, "\n").split("\n\n");
    state.buf = frames.pop() + tail;
    var out = [];
    frames.forEach(function (f) {
      var type = "message", data = [];
      f.split("\n").forEach(function (line) {
        if (!line || line.charAt(0) === ":") return;
        var i = line.indexOf(":"), k = i < 0 ? line : line.slice(0, i), v = i < 0 ? "" : line.slice(i + 1).replace(/^ /, "");
        if (k === "event") type = v;
        else if (k === "data") data.push(v);
      });
      if (!data.length) return;
      try { out.push({ type: type, data: JSON.parse(data.join("\n")) }); } catch (e) { /* not ours */ }
    });
    return out;
  }

  function qs(pairs) {
    var out = [];
    pairs.forEach(function (p) {
      if (p[1] === undefined || p[1] === null || p[1] === "") return;
      out.push(encodeURIComponent(p[0]) + "=" + encodeURIComponent(String(p[1])).replace(/%20/g, "+"));
    });
    return out.length ? "?" + out.join("&") : "";
  }

  function enc(x) { return encodeURIComponent(x); }

  function create(opts) {
    opts = opts || {};
    var base = opts.baseUrl || "";
    var doFetch = opts.fetch || (global.fetch && global.fetch.bind(global));
    var attachmentsOK = true;
    var previewing = null;
    var api = {};

    function raw(method, path, body, extra, signal) {
      var init = { method: method, credentials: "include", headers: { Accept: "application/json" } };
      if (signal) init.signal = signal;
      Object.keys(extra || {}).forEach(function (k) { init.headers[k] = extra[k]; });
      if (body instanceof FormData) init.body = body;
      else if (body !== undefined) { init.body = JSON.stringify(body); init.headers["Content-Type"] = "application/json"; }
      return doFetch(base + path, init).then(function (res) {
        return res;
      }, function (err) {
        if (signal && err && err.name === "AbortError") throw err; // the caller's own abort, not a lost connection
        throw ApiError(0, "network", T("Tidak bisa terhubung ke server"), { cause: String(err && err.message || err) });
      });
    }

    function failure(res) {
      return res.text().then(function (t) {
        var body = null;
        try { body = t ? JSON.parse(t) : null; } catch (e) { body = null; }
        var code, msg;
        if (body && body.error) { code = body.error.code; msg = body.error.message; }
        else if (body && Array.isArray(body.errors) && body.errors.length) { code = body.errors[0].code || "invalid"; msg = body.errors[0].message; }
        return ApiError(res.status, code || "http_" + res.status, msg || res.statusText || T("Permintaan gagal"), body);
      });
    }

    /** → Promise<{status, body}>; rejects with ApiError on any non-2xx. */
    function call(method, path, body, headers, signal) {
      return raw(method, path, body, headers, signal).then(function (res) {
        if (res.status < 200 || res.status >= 300) return failure(res).then(function (e) { throw e; });
        // read the (empty) body anyway: an unread 204 shows up as an aborted request
        if (res.status === 204) return res.text().then(function () { return { status: 204, body: null }; }, function () { return { status: 204, body: null }; });
        return res.text().then(function (t) {
          var b = null;
          try { b = t ? JSON.parse(t) : null; } catch (e) { b = null; }
          return { status: res.status, body: b, replayed: !!(res.headers && res.headers.get && res.headers.get("Idempotency-Replayed") === "true") };
        });
      });
    }
    /**
     * With opts.readCache (readcache.js), a GET it keeps reads through it: a good answer is stored and opts.onFresh()
     * is told; without a connection (status 0) the stored answer comes back instead and opts.onStale(at) gets its time.
     * A path never opened on this device rejects with a status 0 error that says so.
     */
    function json(method, path, body, signal) {
      var rc = opts.readCache;
      if (!rc || method !== "GET" || !rc.cacheable(path)) return call(method, path, body, undefined, signal).then(function (r) { return r.body; });
      return call(method, path, body).then(function (r) {
        rc.put(path, r.body);
        if (opts.onFresh) opts.onFresh(path);
        return r.body;
      }, function (e) {
        if (!e || e.status !== 0) throw e;
        return rc.get(path).then(function (hit) {
          if (!hit) throw ApiError(0, "network", T("Belum ada koneksi, dan halaman ini belum pernah dibuka di perangkat ini."), e.body);
          if (opts.onStale) opts.onStale(hit.at, path);
          return hit.body;
        });
      });
    }

    /** "/api/v1" or, while a change set is previewed, "/api/v1/preview/{id}": the four read routes only. */
    function root() { return previewing ? "/api/v1/preview/" + enc(previewing) : "/api/v1"; }
    function rec(model, name) { return root() + "/r/" + enc(model) + (name === undefined ? "" : "/" + enc(name)); }
    function wrec(model, name) { return "/api/v1/r/" + enc(model) + (name === undefined ? "" : "/" + enc(name)); }

    /* ----- latest-wins save channels */
    var channels = {};
    function staleError() { var e = new Error(T("superseded by a newer request")); e.name = "AbortError"; e.stale = true; return e; }
    /**
     * api.latest(key, send): one save channel per key. send(signal) starts the request with an AbortSignal (null where
     * the browser has no AbortController). A newer call on the same key aborts the previous request; the previous
     * promise then rejects with a stale error, and so does any answer that lands after a newer call started, so a late
     * answer never overwrites newer state. Only the newest call resolves or rejects with its own result.
     */
    api.latest = function (key, send) {
      var ch = channels[key] || (channels[key] = { seq: 0, ctl: null });
      if (ch.ctl) { try { ch.ctl.abort(); } catch (e) { /* already settled */ } }
      var seq = ++ch.seq, ctl = global.AbortController ? new global.AbortController() : null;
      ch.ctl = ctl;
      function done() { if (seq === ch.seq) ch.ctl = null; }
      return Promise.resolve().then(function () { return send(ctl ? ctl.signal : null); }).then(function (v) {
        done();
        if (seq !== ch.seq) throw staleError();
        return v;
      }, function (e) {
        done();
        if (seq !== ch.seq) throw staleError(); // replaced: also covers the AbortError this channel caused
        throw e;
      });
    };
    /** True for the error api.latest rejects with when a newer call replaced this one: callers ignore it. */
    api.isStale = function (e) { return !!(e && e.stale); };

    /* ----- session */
    /** /auth/me (and POST /auth/org, which answers the same body) → {id, email, name, org, orgName, roles, orgs, approver,
     *  human}. `org` arrives as an id string or, from S5 on, an object {id, name, code, roles} (null when the session's
     *  org is not one of the user's); `org` here is always the id and `orgName` its name. */
    function normaliseMe(m) {
      m = m || {};
      var u = m.user || m;
      var raw = m.org !== undefined ? m.org : u.org;
      var obj = raw && typeof raw === "object" ? raw : null;
      var org = obj ? obj.id : raw || undefined;
      var roles = (u.roles && u.roles.length ? u.roles : obj && obj.roles) || [];
      var orgs = m.orgs || u.orgs;
      if (!Array.isArray(orgs) || !orgs.length) orgs = org ? [{ id: org, name: (obj && obj.name) || org, roles: roles }] : [];
      var mine = orgs.filter(function (o) { return o && o.id === org; })[0];
      var orgName = org ? (obj && obj.name) || (mine && mine.name) || org : undefined;
      return { id: u.id, email: u.email, name: u.full_name || u.email, org: org, orgName: orgName, roles: roles, orgs: orgs, approver: m.approver, human: m.human !== false,
        impersonation: m.impersonation || null }; // contract 0152: viewing the app as this member
    }

    api.me = function () { return json("GET", "/auth/me").then(normaliseMe); };
    api.login = function (email, password) { return json("POST", "/auth/login", { email: email, password: password }); };
    /** POST /auth/ldap/<org>/login (contract 0153 §2): the directory user name and password; answers like api.login
     *  ({user, location} or {step}). href is a providers().ldap href. */
    api.ldapLogin = function (href, username, password, to) { return json("POST", href, { username: username, password: password, to: to || "" }); };
    /** GET /auth/providers (contract 0042, 0096 §7): {password: true|false|"owners", upstream: [{id, label}],
     *  saml: [{org, label, href}], ldap: [{org, label, href}] (contract 0153 §8), minLength, passkeys, passkeyRpId} (passkeys: "Masuk dengan passkey" can be offered on a page whose host is passkeyRpId or below it, contract 0127; minLength: the kernel's password_min_length, contract 0099 §1, 12 when
     *  not said). Anything the kernel does not answer (an older kernel, a network error) reads as the password form
     *  alone, as before. A saml href is kept only when it is this kernel's /auth/saml/<org>/login, an ldap one only when
     *  it is /auth/ldap/<org>/login. */
    api.providers = function () {
      return json("GET", "/auth/providers").then(function (b) {
        var pw = b && (b.password === false || b.password === "owners") ? b.password : true;
        var ups = b && Array.isArray(b.upstream) ? b.upstream.filter(function (u) { return u && u.id; }) : [];
        var min = b && typeof b.password_min_length === "number" ? b.password_min_length : 12;
        var saml = b && Array.isArray(b.saml) ? b.saml.filter(function (x) { return x && x.org && /^\/auth\/saml\/[^/?#]+\/login$/.test(String(x.href || "")); }) : [];
        var ldap = b && Array.isArray(b.ldap) ? b.ldap.filter(function (x) { return x && x.org && /^\/auth\/ldap\/[^/?#]+\/login$/.test(String(x.href || "")); }) : [];
        return { password: pw, upstream: ups.map(function (u) { return { id: String(u.id), label: String(u.label || u.id) }; }),
          saml: saml.map(function (x) { return { org: String(x.org), label: String(x.label || x.org), href: String(x.href) }; }),
          ldap: ldap.map(function (x) { return { org: String(x.org), label: String(x.label || "LDAP"), href: String(x.href) }; }), minLength: min,
          passkeys: !!(b && b.passkeys === true), passkeyRpId: b && typeof b.passkey_rp_id === "string" ? b.passkey_rp_id : "" };
      }, function () { return { password: true, upstream: [], saml: [], ldap: [], minLength: 12, passkeys: false, passkeyRpId: "" }; });
    };
    api.logout = function () { return json("POST", "/auth/logout"); };
    /* ----- two-factor sign-in and Pengaturan → Keamanan (contracts 0099, 0100). api.login answers {user}, or {step:
     *  "two_factor" | "two_factor_enrol"} with a pending session that only these calls accept. */
    /** POST /auth/two-factor/verify {code}: a 6-digit code or a recovery code → {user, recovery_left?}. */
    api.verifyTwoFactor = function (code) { return json("POST", "/auth/two-factor/verify", { code: String(code || "").trim() }); };
    /** POST /auth/two-factor/enrol {password?, enrol_code?, email_code?} → {secret, uri, qr}, or 202 {step: "email_code", to}
     *  when the kernel just mailed a code; the password only from a full session, the codes only from a pending one. */
    api.enrolTwoFactor = function (password, extra) {
      var b = Object.assign({}, extra || {});
      if (password) b.password = password;
      return json("POST", "/auth/two-factor/enrol", b);
    };
    /* ----- passkeys (contract 0127). Each ceremony is two calls: options ({challenge_id, options: {publicKey}}) for
     *  navigator.credentials, then the browser's answer with the challenge_id. */
    /** POST /auth/passkey/sign-in/options: a sign-in without a password begins (no account named). */
    api.passkeySignInOptions = function () { return json("POST", "/auth/passkey/sign-in/options", {}); };
    /** POST /auth/passkey/sign-in {challenge_id, credential} → {user}, as api.login answers a full sign-in. */
    api.passkeySignIn = function (challenge, credential) { return json("POST", "/auth/passkey/sign-in", { challenge_id: challenge, credential: credential }); };
    /** POST /auth/two-factor/passkey/options: the second step of a pending sign-in, with a passkey. */
    api.passkeySecondStepOptions = function () { return json("POST", "/auth/two-factor/passkey/options", {}); };
    api.passkeySecondStep = function (challenge, credential) { return json("POST", "/auth/two-factor/passkey", { challenge_id: challenge, credential: credential }); };
    /** POST /auth/passkey/register/options {password?, enrol_code?, email_code?}: from a full session the password, from a
     *  pending enrolment the proof of contract 0100 §5a (202 {step: "email_code", to} after a mailed code). */
    api.passkeyRegisterOptions = function (password, extra) {
      var b = Object.assign({}, extra || {});
      if (password) b.password = password;
      return json("POST", "/auth/passkey/register/options", b);
    };
    /** POST /auth/passkey/register {challenge_id, credential, name} → {passkey} (and {user} from a pending enrolment). */
    api.passkeyRegister = function (challenge, credential, name) {
      return json("POST", "/auth/passkey/register", { challenge_id: challenge, credential: credential, name: name || "" });
    };
    /** GET /api/v1/me/passkeys → {available, max, passkeys: [{id, name, created_at, last_used_at, synced}]}. */
    api.passkeys = function () { return json("GET", "/api/v1/me/passkeys"); };
    /** DELETE /api/v1/me/passkeys/{id} {password}: removes one and ends the sessions it opened. */
    api.removePasskey = function (id, password) { return json("DELETE", "/api/v1/me/passkeys/" + enc(String(id)), password ? { password: password } : {}); };
    /** POST /api/v1/me/sign-out-everywhere: every session of the person ends, this one too, and known browsers are forgotten. */
    api.signOutEverywhere = function () { return json("POST", "/api/v1/me/sign-out-everywhere"); };
    /** POST /auth/two-factor/confirm {code} → {recovery_codes, user?} (user when it signed a pending session in). */
    api.confirmTwoFactor = function (code) { return json("POST", "/auth/two-factor/confirm", { code: String(code || "").trim() }); };
    /** GET /api/v1/me/security → {two_factor: {mode, available, enabled, required, confirmed_at, recovery_left}, password: {...}}. */
    api.security = function () { return json("GET", "/api/v1/me/security"); };
    api.disableTwoFactor = function (code) { return json("DELETE", "/api/v1/me/two-factor", { code: code }); };
    api.renewRecoveryCodes = function (code) { return json("POST", "/api/v1/me/two-factor/recovery-codes", { code: code }); };
    api.changePassword = function (current, password) { return json("POST", "/api/v1/me/password", { current: current, password: password }); };
    /** The owner's member actions: reset a member's two-factor (→ {enrol_code, expires_in}: the one-time code to hand
     *  over), unlock a member's sign-in. */
    api.resetMemberTwoFactor = function (userId) { return json("DELETE", "/api/v1/members/" + enc(String(userId)) + "/two-factor"); };
    api.unlockMember = function (userId) { return json("DELETE", "/api/v1/members/" + enc(String(userId)) + "/lock"); };
    /* ----- sessions and the IP allowlist (contract 0114) */
    /** GET /api/v1/me/sessions → {sessions: [{id, current, method, system, pending, browser, os, device, ip, created_at,
     *  last_seen_at, expires_at, org: {id, name}}]}: every session of the person's account, this one first. */
    api.sessions = function () { return json("GET", "/api/v1/me/sessions"); };
    /** DELETE /api/v1/me/sessions/{id}: ends one session (this one too: the kernel clears the cookie). */
    api.endSession = function (id) { return json("DELETE", "/api/v1/me/sessions/" + enc(String(id))); };
    /** POST /api/v1/me/sessions/end-others → {ended}: every other session of the account ends; this one stays. */
    api.endOtherSessions = function () { return json("POST", "/api/v1/me/sessions/end-others"); };
    /** The owner ends every session of a member, in every organisation → {ended}. */
    api.endMemberSessions = function (userId) { return json("DELETE", "/api/v1/members/" + enc(String(userId)) + "/sessions"); };
    /** GET /api/v1/ip-allowlist → {roles: [{role, ranges, updated_by, updated_at}], address} (owner, browser session). */
    api.ipAllowlist = function () { return json("GET", "/api/v1/ip-allowlist"); };
    /** PUT /api/v1/ip-allowlist {roles: {role: [entries]}}: replaces the whole list; rejects 422 bad_ip_range /
     *  unknown_role / too_many_ranges, 409 ip_allowlist_locks_out. */
    api.setIPAllowlist = function (body) { return json("PUT", "/api/v1/ip-allowlist", body); };
    /** POST /auth/link {token, password} (contract 0056 §4): sets the first password of a new member from Tim's
     *  sign-in link and opens a session. Rejects 400 link_invalid (unknown, used or expired) or 422 weak_password. */
    api.signinWithLink = function (token, password) { return json("POST", "/auth/link", { token: token, password: password }); };
    api.switchOrg = function (org) { return json("POST", "/auth/org", { org: org }).then(normaliseMe); };

    api.meta = function () {
      return json("GET", root() + "/meta").then(function (m) {
        m = m || {};
        if (!m.changesets) m.changesets = { propose: false, approve: false, approve_high: false };
        if (!m.prints) m.prints = {};
        if (!m.imports) m.imports = {};
        // the tile source for RangkaApp.MapView and MapThumb (map.js, contract 0072 §2.4)
        if (global.RangkaApp) global.RangkaApp.mapsConfig = m.maps || null;
        setBase(m.currency); // contract 0159: amounts of this organisation are minor units of its base currency
        return m;
      });
    };

    /* ----- records */
    api.list = function (model, o) {
      o = o || {};
      return json("GET", rec(model) + qs([["q", o.q], ["filter", o.filter], ["sort", o.sort], ["limit", o.limit], ["offset", o.offset], ["children", o.children ? 1 : null],
        ["assigned_to", o.assignedTo], ["descendants_of", o.descendantsOf], ["ancestors_of", o.ancestorsOf],
        ["tag", o.tag], ["tags", o.withTags ? 1 : null]])); // contract 0151 §3
    };
    api.get = function (model, name) { return json("GET", rec(model, name)); };
    /** A single (settings) model's one record (contract 0112 §5): GET /r/<model> → the record, with _unsaved: true and its
     *  defaults before the first save; putSingle saves it (PUT /r/<model>, created on the first save). */
    api.single = function (model) { return json("GET", rec(model)); };
    api.putSingle = function (model, r) { return json("PUT", wrec(model), r); };
    /** Write options (contract 0030 §6, §7): {key} sends Idempotency-Key (a retry with the same key never writes twice);
     *  {occurredAt} adds _occurred_at (ISO time the user pressed the button) for a write that waited in a queue. */
    function wopts(o, body) {
      o = o || {};
      var b = body;
      if (o.occurredAt) { b = {}; Object.keys(body || {}).forEach(function (k) { b[k] = body[k]; }); b._occurred_at = o.occurredAt; }
      return { body: b, headers: o.key ? { "Idempotency-Key": o.key } : undefined };
    }
    api.create = function (model, r, o) { var w = wopts(o, r); return call("POST", wrec(model), w.body, w.headers).then(function (x) { return x.body; }); };
    /** POST /api/v1/compute/{model} (contract 0034): the record as the model would save it, nothing written →
     *  {record, errors, warnings}. */
    api.compute = function (model, r) { return json("POST", "/api/v1/compute/" + enc(model), r); };
    api.update = function (model, name, patch) { return json("PATCH", wrec(model, name), patch); };
    api.remove = function (model, name) { return json("DELETE", wrec(model, name)); };
    api.submit = function (model, name, o) {
      var w = wopts(o, o && o.force ? { force: true } : {});
      return call("POST", wrec(model, name) + "/submit", w.body, w.headers).then(function (r) {
        if (r.status === 202) return { record: r.body && r.body.record, approval: (r.body && r.body.approval) || null };
        return { record: r.body, approval: null };
      });
    };
    /** → {record, approval}: a 202 {approval, approvals, record} (S2) means the cancel waits for approval. */
    api.cancel = function (model, name) {
      return call("POST", wrec(model, name) + "/cancel", {}).then(function (r) {
        if (r.status === 202) return { record: r.body && r.body.record, approval: (r.body && r.body.approval) || null };
        return { record: r.body, approval: null };
      });
    };
    /** GET /messages (contract 0116 §9) → [{name, label, model, channel, subject, body, attach, app, overridden, path}]. */
    api.messages = function () { return json("GET", "/api/v1/messages").then(function (r) { return (r && r.data) || []; }); };
    /** POST /messages/{name}/preview {record?, subject?, body?} → {subject, body, record, sample, problems}: the message
     *  rendered with a sample record; subject and body replace its texts for this preview only. Sends nothing. */
    api.messagePreview = function (name, body, signal) { return json("POST", "/api/v1/messages/" + enc(name) + "/preview", body || {}, signal); };
    /* ----- print format designer (contract 0135 §5): always live, never under a change set's preview */
    /** GET /print-designer/{format} → {name, model, label, paper, default, unit, site, raw, template, design, manual, files: {rk, html}}. */
    api.printDesign = function (format) { return json("GET", "/api/v1/print-designer/" + enc(format)); };
    /** POST /print-designer/render {model, record?, format?, paper?, label?, design | template} → {template, html, record, sample}. */
    api.printDesignRender = function (body, signal) { return json("POST", "/api/v1/print-designer/render", body || {}, signal); };
    /** GET …/transitions (contract 0107 §6) → [{name, label, to, fields, require, held, primary}]: what the caller may
     *  run on this record now. */
    api.transitions = function (model, name) { return json("GET", wrec(model, name) + "/transitions").then(function (r) { return Array.isArray(r) ? r : (r && r.data) || []; }); };
    /** POST …/transition {transition, values} → {record, approval}: a 202 {approval, approvals, record} means the
     *  transition waits for approval. 409 state_changed, 403 state_locked / transition_forbidden, 422 transition_condition /
     *  field_not_allowed / unknown_transition reject as ApiError. */
    api.transition = function (model, name, transition, values) {
      return call("POST", wrec(model, name) + "/transition", { transition: transition, values: values || {} }).then(function (r) {
        if (r.status === 202) return { record: r.body && r.body.record, approval: (r.body && r.body.approval) || null };
        return { record: r.body, approval: null };
      });
    };
    /** POST /r/{model}/submit {names, force} (Kernel v0 additions, Nov 2026) → {results: [{name, status, new_name |
     *  approval | error}], submitted, held, failed}: each draft on its own, one refusal does not stop the others. */
    api.submitMany = function (model, names, force) { return json("POST", wrec(model) + "/submit", { names: names, force: !!force }); };
    /** POST …/rename {name, merge} (contract 0124 §2) → {record, approval}: the record under its new name (or the merge
     *  target); a 202 {approval, approvals, record} means the merge waits for the owner. 409 name_taken /
     *  rename_not_allowed / merge_submittable, 422 validation reject as ApiError. */
    api.rename = function (model, name, newName, merge) {
      return call("POST", wrec(model, name) + "/rename", { name: newName, merge: !!merge }).then(function (r) {
        if (r.status === 202) return { record: r.body && r.body.record, approval: (r.body && r.body.approval) || null };
        return { record: r.body, approval: null };
      });
    };
    /** POST /api/v1/m/<name> (contract 0108 §3): an api script, called by a form script's button with the person's
     *  session → its JSON answer. */
    api.callScript = function (name, body) { return json("POST", "/api/v1/m/" + enc(name), body === undefined ? {} : body); };
    api.amend = function (model, name) { return json("POST", wrec(model, name) + "/amend", {}); };
    /** → the action's result; {queued, jobId} for a queued job (202 {job_id, status:"queued"}); {record, approval} when
     *  an approval policy holds the action (202 {approval, approvals, record}); a flow action's {record, flow, message,
     *  waiting_call} (202 while waiting_call). */
    api.action = function (model, name, action, args, o) {
      var w = wopts(o, args || {});
      return call("POST", wrec(model, name) + "/actions/" + enc(action), w.body, w.headers).then(function (r) {
        if (r.status === 202 && r.body && r.body.approval) return { record: r.body.record || null, approval: r.body.approval };
        // a flow action still waiting for a call's answer (contract 0139 §5): its record and run, waiting_call set
        if (r.status === 202 && r.body && r.body.waiting_call) return r.body;
        if (r.status === 202) return { queued: true, jobId: r.body && r.body.job_id };
        return r.body;
      });
    };
    /** GET /api/v1/aggregate/{model} (contract 0018) with the list's q and filter, an optional group field and fns like
     *  ["count", "sum:grand_total"] (default ["count"]) → {count, values, groups, other?}. Resolves null while a change
     *  set is previewed: the endpoint has no preview variant, so totals are hidden there. */
    api.aggregate = function (model, o) {
      o = o || {};
      if (previewing) return Promise.resolve(null);
      var fns = o.fns && o.fns.length ? o.fns : ["count"];
      return json("GET", "/api/v1/aggregate/" + enc(model) + qs([["q", o.q], ["filter", o.filter], ["group", o.group], ["fn", fns.join(",")], ["assigned_to", o.assignedTo],
        ["rollup", o.rollup ? 1 : null], ["descendants_of", o.descendantsOf], ["ancestors_of", o.ancestorsOf], ["tag", o.tag]]));
    };
    /* ----- pivots and reports (contract 0120); no preview variant: they resolve null while a change set is previewed */
    function pivotPairs(o) {
      return [["rows", (o.rows || []).join(",")], ["cols", (o.cols || []).join(",")], ["values", (o.values || []).join(",")], ["q", o.q],
        ["filter", o.filter], ["view", o.view], ["assigned_to", o.assignedTo], ["tag", o.tag]];
    }
    function reportPairs(o) {
      var out = [["filter", o.filter], ["q", o.q]];
      Object.keys(o.params || {}).forEach(function (k) { if (o.params[k] != null && o.params[k] !== "") out.push(["p." + k, o.params[k]]); });
      return out;
    }
    /** GET /api/v1/pivot/{model} {rows, cols, values, q, filter, view} → {row_keys, col_keys, cells, row_totals, col_totals, total, count, truncated}. */
    api.pivot = function (model, o) {
      if (previewing) return Promise.resolve(null);
      return json("GET", "/api/v1/pivot/" + enc(model) + qs(pivotPairs(o || {})));
    };
    /** GET /api/v1/reports → {data: [report]} the caller may open. */
    api.reports = function () {
      if (previewing) return Promise.resolve({ data: [] });
      return json("GET", "/api/v1/reports");
    };
    /** GET /api/v1/reports/{name} {params, filter, q} → a query report's {columns, rows, labels, totals, params} or
     *  {type: "pivot", pivot}. */
    api.report = function (name, o) { return json("GET", "/api/v1/reports/" + enc(name) + qs(reportPairs(o || {}))); };
    /** A pivot's or a report's file (format csv, xlsx, pdf) → {blob, filename}; 501 pdf_unavailable without Chromium. */
    function exportFile(path, format) {
      return raw("GET", path).then(function (res) {
        if (res.status === 501) return failure(res).then(function (e) { throw ApiError(501, "pdf_unavailable", e.message, e.body); });
        if (res.status < 200 || res.status >= 300) return failure(res).then(function (e) { throw e; });
        var m = /filename="([^"]+)"/.exec(res.headers.get("Content-Disposition") || "");
        return res.blob().then(function (b) { return { blob: b, filename: m ? m[1] : "laporan." + format }; });
      });
    }
    api.exportPivot = function (model, o, format, sep) {
      return exportFile("/api/v1/export/pivot/" + enc(model) + qs(pivotPairs(o || {}).concat([["format", format], ["sep", sep]])), format);
    };
    api.exportReport = function (name, o, format, sep) {
      return exportFile("/api/v1/export/reports/" + enc(name) + qs(reportPairs(o || {}).concat([["format", format], ["sep", sep]])), format);
    };
    /** A list's file (contract 0024; format pdf and the printed page: contract 0148): the list's q, filter, sort,
     *  columns and assigned_to → {blob, filename}; 501 pdf_unavailable without Chromium. */
    function listPairs(o) {
      return [["q", o.q], ["filter", o.filter], ["sort", o.sort], ["columns", (o.columns || []).join(",")], ["assigned_to", o.assignedTo], ["tag", o.tag]];
    }
    api.exportList = function (model, o, format, sep) {
      return exportFile("/api/v1/export/r/" + enc(model) + qs(listPairs(o || {}).concat([["format", format], ["sep", sep]])), format);
    };
    api.listPageUrl = function (model, o) { return "/api/v1/export/r/" + enc(model) + qs(listPairs(o || {}).concat([["format", "html"]])); };
    /* ----- background report runs (contract 0154): a report or pivot prepared by a job, kept 24 hours */
    /** POST /api/v1/reports/{name}/runs {params, filter, q} (fresh: skip a cached result) → the run; 202 new, 200 cached or open. */
    api.reportRun = function (name, o, fresh) {
      return json("POST", "/api/v1/reports/" + enc(name) + "/runs" + qs(reportPairs(o || {}).concat([["fresh", fresh ? 1 : null]])), {});
    };
    /** POST /api/v1/pivot/{model}/runs {rows, cols, values, q, filter, view} → the run. */
    api.pivotRun = function (model, o, fresh) {
      return json("POST", "/api/v1/pivot/" + enc(model) + "/runs" + qs(pivotPairs(o || {}).concat([["fresh", fresh ? 1 : null]])), {});
    };
    /** GET /api/v1/report-runs {source, name, limit} → {data: [run]}, the person's runs not expired, newest first. */
    api.reportRuns = function (o) {
      o = o || {};
      if (previewing) return Promise.resolve({ data: [] });
      return json("GET", "/api/v1/report-runs" + qs([["source", o.source], ["name", o.name], ["limit", o.limit]]));
    };
    /** GET /api/v1/report-runs/{id} → {id, source, name, label, state, cached, params, row_count, truncated, error, expires_at, …}. */
    api.reportRunGet = function (id) { return json("GET", "/api/v1/report-runs/" + enc(id)); };
    /** GET /api/v1/report-runs/{id}/result → a page of a query report's rows {columns, rows, labels, totals, total, offset} or {type: "pivot", pivot}. */
    api.reportRunResult = function (id, offset, limit) {
      return json("GET", "/api/v1/report-runs/" + enc(id) + "/result" + qs([["offset", offset || null], ["limit", limit || null]]));
    };
    /** A run's whole result as a file (format csv or xlsx) → {blob, filename}. */
    api.exportReportRun = function (id, format, sep) {
      return exportFile("/api/v1/report-runs/" + enc(id) + "/export" + qs([["format", format], ["sep", sep]]), format);
    };
    /** The printable page of a pivot or report (format=html), for "Cetak" when the server has no PDF. */
    api.pivotPageUrl = function (model, o) { return "/api/v1/export/pivot/" + enc(model) + qs(pivotPairs(o || {}).concat([["format", "html"]])); };
    api.reportPageUrl = function (name, o) { return "/api/v1/export/reports/" + enc(name) + qs(reportPairs(o || {}).concat([["format", "html"]])); };
    /** GET /api/v1/screens/{name} (contract 0030) → {name, screen, set}: set: evaluated for the caller now. */
    api.screen = function (name, q) { q = q || {}; return json("GET", "/api/v1/screens/" + enc(name) + qs([["stop", q.stop], ["doc", q.doc]])); };
    /** A dashboard computed for a period, or for the filters it lists (contract 0122): {from, to, outlet}. */
    api.dashboard = function (name, period, f) {
      f = f || {};
      return json("GET", root() + "/dashboards/" + enc(name) + qs([["period", period], ["from", f.from], ["to", f.to], ["outlet", f.outlet]]));
    };

    /* ----- saved views (contract 0102) */
    /** GET /api/v1/views/{model} → {data: [view], default: id | null, can_share}; while a change set is previewed, none
     *  (the views name the live fields). */
    api.views = function (model) {
      if (previewing) return Promise.resolve({ data: [], default: null, can_share: false });
      return json("GET", "/api/v1/views/" + enc(model));
    };
    /** POST /api/v1/views/{model} {name, view_type, filter_rows, filter, columns, sort, group_by, board, shared_with} → the view
     *  (with warnings when a role it is shared with cannot use it). */
    api.createView = function (model, body) { return json("POST", "/api/v1/views/" + enc(model), body); };
    api.updateView = function (model, id, body) { return json("PATCH", "/api/v1/views/" + enc(model) + "/" + enc(id), body); };
    api.deleteView = function (model, id) { return json("DELETE", "/api/v1/views/" + enc(model) + "/" + enc(id)); };
    /** PUT /api/v1/views/{model}/defaults/{role} {view}: the role's default view (owner and head office only). */
    api.setViewDefault = function (model, role, id) { return json("PUT", "/api/v1/views/" + enc(model) + "/defaults/" + enc(role), { view: id }); };
    api.clearViewDefault = function (model, role) { return json("DELETE", "/api/v1/views/" + enc(model) + "/defaults/" + enc(role)); };

    /* ----- approvals */
    api.approvals = function (o) {
      o = o || {};
      return json("GET", "/api/v1/approvals" + qs([["state", o.state], ["limit", o.limit], ["model", o.model], ["name", o.name]]));
    };
    api.approve = function (id) { return json("POST", "/api/v1/approvals/" + enc(id) + "/approve", {}); };
    api.reject = function (id, reason) { return json("POST", "/api/v1/approvals/" + enc(id) + "/reject", { reason: reason }); };

    /* ----- notices (contract 0066 §4.1): the person's own inbox */
    /** GET /api/v1/notices → {data: [{id, kind, severity, title, text, link, at, read}], unread, next}. */
    api.notices = function (o) {
      o = o || {};
      return json("GET", "/api/v1/notices" + qs([["limit", o.limit], ["before", o.before], ["unread", o.unread ? 1 : ""]]));
    };
    /** POST /api/v1/notices/read {ids}: those read; no ids marks all. → {marked, unread}. */
    api.readNotices = function (ids) { return json("POST", "/api/v1/notices/read", { ids: ids || [] }); };
    /** GET /api/v1/notices/prefs → {mail: {available, managed_by: kernel|host}, kinds: [{kind, label, severity, mail}]}. */
    api.noticePrefs = function () { return json("GET", "/api/v1/notices/prefs"); };
    /** PUT /api/v1/notices/prefs {kinds: {<kind>: bool}} → the prefs again; 409 managed_by_host with a host. */
    api.setNoticePrefs = function (kinds) { return json("PUT", "/api/v1/notices/prefs", { kinds: kinds }); };

    /* ----- print */
    api.printUrl = function (model, name, o) {
      o = o || {};
      return base + wrec(model, name) + "/print" + qs([["format", o.format], ["as", o.as]]);
    };
    /** HEAD of the HTML print (S3 answers headers only: no browser, no audit entry) → resolves when the caller may
     *  print; rejects with ApiError 403 permission_denied, 404 not_found (also an unknown format), or the status. */
    api.printCheck = function (model, name, format) {
      var path = wrec(model, name) + "/print" + qs([["format", format], ["as", "html"]]);
      return raw("HEAD", path).then(function (res) {
        // drain the (empty) body: an unread answer shows up as an aborted request
        return res.text().then(function () { return res; }, function () { return res; });
      }).then(function (res) {
        if (res.status >= 200 && res.status < 300) return true;
        var code = { 401: "unauthorized", 403: "permission_denied", 404: "not_found" }[res.status] || "http_" + res.status;
        throw ApiError(res.status, code, res.statusText || T("Permintaan gagal"), null);
      });
    };
    api.printPdf = function (model, name, format) {
      var path = wrec(model, name) + "/print" + qs([["format", format], ["as", "pdf"]]);
      return raw("GET", path).then(function (res) {
        if (res.status === 501) return failure(res).then(function (e) { throw ApiError(501, "pdf_unavailable", e.message, e.body); });
        if (res.status < 200 || res.status >= 300) return failure(res).then(function (e) { throw e; });
        return res.blob();
      });
    };

    /** An XML file format (contract 0028): GET the file → {blob, filename}; rejects with ApiError (422 export_invalid
     *  carries body.error.problems [{list, name, message}]). */
    api.printFile = function (model, name, format) {
      var path = wrec(model, name) + "/print" + qs([["format", format]]);
      return raw("GET", path).then(function (res) {
        if (res.status < 200 || res.status >= 300) return failure(res).then(function (e) { throw e; });
        var cd = res.headers.get("Content-Disposition") || "";
        var m = /filename="([^"]+)"/.exec(cd);
        return res.blob().then(function (b) { return { blob: b, filename: m ? m[1] : format + ".xml" }; });
      });
    };

    /* ----- record history (contract 0101 §7): newest first; before is the next of the previous page */
    api.versions = function (model, name, before, limit) {
      var q = [];
      if (before) q.push("before=" + enc(before));
      if (limit) q.push("limit=" + enc(limit));
      return json("GET", wrec(model, name) + "/versions" + (q.length ? "?" + q.join("&") : ""));
    };

    /* ----- what links to a record (contract 0106 §7): {data: [{model, model_label, field, field_label, count, more, on_delete, filter}]} */
    api.links = function (model, name) { return json("GET", wrec(model, name) + "/links"); };

    /* ----- Sampah, the restore bin (contract 0104): list newest first, one entry, restore, purge (the owner) */
    api.trash = function (o) {
      o = o || {};
      var q = [];
      ["model", "q", "before", "limit"].forEach(function (k) { if (o[k]) q.push(k + "=" + enc(o[k])); });
      return json("GET", "/api/v1/trash" + (q.length ? "?" + q.join("&") : ""));
    };
    api.trashEntry = function (model, uid) { return json("GET", "/api/v1/trash/" + enc(model) + "/" + enc(uid)); };
    api.restoreTrash = function (model, uid) { return json("POST", "/api/v1/trash/" + enc(model) + "/" + enc(uid) + "/restore"); };
    api.purgeTrash = function (model, uid) { return json("DELETE", "/api/v1/trash/" + enc(model) + "/" + enc(uid)); };
    /** Kosongkan Sampah (the owner): every entry, or one model's; entries [{model, uid}] purges a selection instead. */
    api.purgeTrashMany = function (o) { return json("POST", "/api/v1/trash/purge", o || { all: true }); };
    /* ----- the audit log with the access log of sensitive models (contract 0123 §3), the owner's: filters {actor, model,
     *  kind (comma-separated kinds or prefixes), from, to (YYYY-MM-DD)}; list → {data: [{id, at, actor, kind, model,
     *  target, summary, data}], next}; export → {blob, filename} (the kernel audits the download as audit.exported) */
    function auditQs(o, extra) {
      o = o || {};
      return qs([["actor", o.actor], ["model", o.model], ["kind", o.kind], ["from", o.from], ["to", o.to]].concat(extra || []));
    }
    /* ----- paired devices (contract 0058 §2, §11) and rangka-edge self-update per outlet (contract 0138 §2): owner and
     *  head office. devices → {items: [{id, outlet, code, name, kind, revoked_at, last_seen_at, status, status_at}]};
     *  edgeUpdates → {items: [{outlet, mode, manifest_url, version, updated_by, updated_at}]}; putEdgeUpdate(outlet,
     *  {mode: rollout | hold, version?, manifest_url?}) → the setting; deleteEdgeUpdate(outlet) → null */
    api.devices = function (outlet) { return json("GET", "/api/v1/devices" + qs([["outlet", outlet]])); };
    api.edgeUpdates = function () { return json("GET", "/api/v1/devices/updates"); };
    api.putEdgeUpdate = function (outlet, body) { return json("PUT", "/api/v1/devices/updates/" + encodeURIComponent(outlet), body); };
    api.deleteEdgeUpdate = function (outlet) { return json("DELETE", "/api/v1/devices/updates/" + encodeURIComponent(outlet)); };
    api.audit = function (o) {
      o = o || {};
      return json("GET", "/api/v1/audit" + auditQs(o, [["before", o.before], ["limit", o.limit]]));
    };
    api.auditExport = function (o) {
      return raw("GET", "/api/v1/audit/export" + auditQs(o, [["format", (o && o.format) || "csv"]])).then(function (res) {
        if (res.status < 200 || res.status >= 300) return failure(res).then(function (e) { throw e; });
        var m = /filename="([^"]+)"/.exec(res.headers.get("Content-Disposition") || "");
        return res.blob().then(function (b) { return { blob: b, filename: m ? m[1] : "log-audit.csv" }; });
      });
    };
    /* ----- personal data requests under UU PDP (contract 0128 §5): the owner's register */
    api.dataRequests = function (o) {
      o = o || {};
      return json("GET", "/api/v1/data-requests" + qs([["state", o.state], ["before", o.before], ["limit", o.limit]]));
    };
    api.dataRequest = function (id) { return json("GET", "/api/v1/data-requests/" + enc(id)); };
    api.createDataRequest = function (body) { return json("POST", "/api/v1/data-requests", body); };
    api.completeDataRequest = function (id) { return json("POST", "/api/v1/data-requests/" + enc(id) + "/complete"); };
    api.rejectDataRequest = function (id, reason) { return json("POST", "/api/v1/data-requests/" + enc(id) + "/reject", { reason: reason }); };
    api.notifiedDataRequest = function (id) { return json("POST", "/api/v1/data-requests/" + enc(id) + "/notified"); };
    /** The copy of an access request (contract 0128 §7): GET …/export → {blob, filename}; rejects with ApiError. */
    api.dataRequestExport = function (id) {
      return raw("GET", "/api/v1/data-requests/" + enc(id) + "/export").then(function (res) {
        if (res.status < 200 || res.status >= 300) return failure(res).then(function (e) { throw e; });
        var m = /filename="([^"]+)"/.exec(res.headers.get("Content-Disposition") || "");
        return res.blob().then(function (b) { return { blob: b, filename: m ? m[1] : "data-pribadi.zip" }; });
      });
    };
    /* ----- record timeline (contract 0105 §4): newest first; before is the next of the previous page */
    api.timeline = function (model, name, before, limit) {
      var q = [];
      if (before) q.push("before=" + enc(before));
      if (limit) q.push("limit=" + enc(limit));
      return json("GET", wrec(model, name) + "/timeline" + (q.length ? "?" + q.join("&") : ""));
    };

    /* ----- attachments */
    api.attachments = function (model, name) {
      return json("GET", wrec(model, name) + "/attachments").then(function (r) { return r; }, function (e) {
        if (isFilesOff(e)) attachmentsOK = false;
        throw e;
      });
    };
    api.upload = function (model, name, file) {
      var fd = new FormData();
      fd.append("file", file);
      return json("POST", wrec(model, name) + "/attachments", fd);
    };
    api.attachmentUrl = function (id) { return base + "/api/v1/attachments/" + enc(id); };
    api.removeAttachment = function (id) { return json("DELETE", "/api/v1/attachments/" + enc(id)); };

    /* ----- comments (contract 0103) */
    api.comments = function (model, name, before) { return call("GET", wrec(model, name) + "/comments" + qs([["before", before]])).then(function (r) { return r.body; }); };
    api.addComment = function (model, name, body) { return json("POST", wrec(model, name) + "/comments", { body: body }); };
    api.editComment = function (model, name, id, body) { return json("PATCH", wrec(model, name) + "/comments/" + enc(id), { body: body }); };
    api.removeComment = function (model, name, id) { return json("DELETE", wrec(model, name) + "/comments/" + enc(id)); };
    api.mentionable = function (model, name, q) { return json("GET", wrec(model, name) + "/comments/mentionable" + qs([["q", q]])); };

    /* ----- assignments and Tugas saya (contract 0113) */
    api.assignments = function (model, name) { return json("GET", wrec(model, name) + "/assignments"); };
    /** {assignees: [id], due_on, note} → {data: [assignment], created} */
    api.assign = function (model, name, body) { return json("POST", wrec(model, name) + "/assignments", body); };
    api.editAssignment = function (model, name, id, patch) { return json("PATCH", wrec(model, name) + "/assignments/" + enc(id), patch); };
    api.assignmentDone = function (model, name, id) { return json("POST", wrec(model, name) + "/assignments/" + enc(id) + "/done", {}); };
    api.assignmentCancel = function (model, name, id) { return json("POST", wrec(model, name) + "/assignments/" + enc(id) + "/cancel", {}); };
    api.assignable = function (model, name, q) { return json("GET", wrec(model, name) + "/assignments/assignable" + qs([["q", q]])); };
    /* ----- bulk field edit (contract 0119 §5) */
    /** POST /api/v1/bulk-edits {model, field, value, names | where: {filter, q, assigned_to}} → the bulk edit (202, queued).
     *  422 field_not_editable / too_many_records / no_records or the value's errors, 409 bulk_edit_busy, 403 session_required. */
    api.bulkEdit = function (body) { return json("POST", "/api/v1/bulk-edits", body); };
    /** GET /api/v1/bulk-edits/{id} → {id, model, field, value, state, total, done, updated, failed, skipped, errors, can_cancel}. */
    api.bulkEditGet = function (id) { return json("GET", "/api/v1/bulk-edits/" + enc(id)); };
    api.bulkEditCancel = function (id) { return json("POST", "/api/v1/bulk-edits/" + enc(id) + "/cancel", {}); };
    /** GET /api/v1/assignments {state: open|closed, limit, offset} → {data, next, open, overdue}: the caller's own */
    api.myTasks = function (o) { o = o || {}; return json("GET", "/api/v1/assignments" + qs([["state", o.state], ["limit", o.limit], ["offset", o.offset]])); };

    /* ----- auto-repeat (contract 0144 §8) and personal reminders (contract 0145 §8) on records */
    /** GET …/repeat → {data: repeat | null, can_create}. */
    api.recordRepeat = function (model, name) { return json("GET", wrec(model, name) + "/repeat"); };
    /** PUT …/repeat {frequency, start_on, end_on?, submit?, notify?, enabled?} → the repeat (201 when set up). */
    api.saveRepeat = function (model, name, body) { return json("PUT", wrec(model, name) + "/repeat", body); };
    api.deleteRepeat = function (model, name) { return json("DELETE", wrec(model, name) + "/repeat"); };
    api.repeatRuns = function (model, name) { return json("GET", wrec(model, name) + "/repeat/runs"); };
    /** GET /api/v1/repeats → {data: [repeat]}: the caller's own, every one for the owner. */
    api.repeats = function () { return json("GET", "/api/v1/repeats"); };
    /** GET …/reminders → {data: [reminder]}: the caller's own on the record. */
    api.recordReminders = function (model, name) { return json("GET", wrec(model, name) + "/reminders"); };
    /** POST …/reminders {at: "YYYY-MM-DDTHH:MM" in the caller's zone, note?, whatsapp?} → the reminder. */
    api.setReminder = function (model, name, body) { return json("POST", wrec(model, name) + "/reminders", body); };
    /** GET /api/v1/reminders {state: pending|done, limit, offset} → {data, next, now, timezone, whatsapp_available, has_phone}. */
    api.reminders = function (o) { o = o || {}; return json("GET", "/api/v1/reminders" + qs([["state", o.state], ["limit", o.limit], ["offset", o.offset]])); };
    api.cancelReminder = function (id) { return json("DELETE", "/api/v1/reminders/" + enc(id)); };
    /* ----- follow, tags and shares (contract 0151) */
    api.follow = function (model, name) { return json("GET", wrec(model, name) + "/follow"); };
    api.setFollow = function (model, name, on) { return json(on ? "PUT" : "DELETE", wrec(model, name) + "/follow"); };
    api.tags = function (model, name) { return json("GET", wrec(model, name) + "/tags"); };
    api.setTags = function (model, name, tags) { return json("PUT", wrec(model, name) + "/tags", { tags: tags }); };
    /** GET /api/v1/tags {model, q} → {data: ["vip"]}: the organisation's tags for suggestions */
    api.orgTags = function (o) { o = o || {}; return json("GET", "/api/v1/tags" + qs([["model", o.model], ["q", o.q]])); };
    api.shares = function (model, name) { return json("GET", wrec(model, name) + "/shares"); };
    /** {user, access: read|write} → the share (201 new, 200 access changed) */
    api.share = function (model, name, body) { return json("POST", wrec(model, name) + "/shares", body); };
    api.revokeShare = function (model, name, id) { return json("DELETE", wrec(model, name) + "/shares/" + enc(id)); };
    api.shareCandidates = function (model, name, q) { return json("GET", wrec(model, name) + "/shares/candidates" + qs([["q", q]])); };
    /** GET /api/v1/shared {limit, offset} → {data: [share], next}: what is shared with the caller */
    api.shared = function (o) { o = o || {}; return json("GET", "/api/v1/shared" + qs([["limit", o.limit], ["offset", o.offset]])); };

    /* ----- exchange rates (contract 0159 §4) */
    /** GET /api/v1/fx-rates {currency?} → {base, minor_units, data: [{currency, base, date, rate, source, set_by, updated_at}]}. */
    api.fxRates = function (currency) { return json("GET", "/api/v1/fx-rates" + qs([["currency", currency]])); };
    /** POST /api/v1/fx-rates {currency, rate, date?}: the owner's rate of that day (replacing one set before). */
    api.saveFxRate = function (body) { return json("POST", "/api/v1/fx-rates", body); };
    api.deleteFxRate = function (currency, date) { return json("DELETE", "/api/v1/fx-rates/" + enc(currency) + "/" + enc(date)); };

    /* ----- scheduled delivery (contract 0121 §7) */
    /** GET /api/v1/schedules → {data: [schedule], can_send_to_others}. */
    api.schedules = function () { return call("GET", "/api/v1/schedules").then(function (r) { return r.body; }); };
    api.createSchedule = function (body) { return json("POST", "/api/v1/schedules", body); };
    api.updateSchedule = function (id, patch) { return json("PATCH", "/api/v1/schedules/" + enc(id), patch); };
    api.deleteSchedule = function (id) { return json("DELETE", "/api/v1/schedules/" + enc(id)); };
    /** POST …/run → 202 {job}: a run for the current minute. */
    api.runSchedule = function (id) { return json("POST", "/api/v1/schedules/" + enc(id) + "/run", {}); };
    api.unsubscribeSchedule = function (id) { return json("POST", "/api/v1/schedules/" + enc(id) + "/unsubscribe", {}); };
    /** GET …/sends → {data: [{slot, recipient, state, reason, at}]}, newest first. */
    api.scheduleSends = function (id) { return call("GET", "/api/v1/schedules/" + enc(id) + "/sends").then(function (r) { return r.body; }); };
    /** POST /api/v1/schedules/preview {source, format?} → {subject, text}. */
    api.schedulePreview = function (body) { return json("POST", "/api/v1/schedules/preview", body); };
    /** GET /api/v1/orgs/{org}/members → {data: [{id, email, name, roles}]}: the members a view manager may send to. */
    api.orgMembers = function (org) { return json("GET", "/api/v1/orgs/" + enc(org) + "/members"); };

    /* ----- imports */
    api.importUpload = function (name, file, o) {
      var fd = new FormData();
      fd.append("file", file);
      if (o && o.outlet) fd.append("outlet", o.outlet);
      if (o && o.values) fd.append("values", o.values); // contract 0132 §4: the person's mapping of unresolved link values
      return json("POST", "/api/v1/imports/" + enc(name), fd);
    };
    api.importCommit = function (name, id) { return json("POST", "/api/v1/imports/" + enc(name) + "/" + enc(id) + "/commit", {}); };
    /** The import's template (contract 0012 §7): GET …/template?format=xlsx|csv → {blob, filename}. */
    api.importTemplate = function (name, format) {
      return raw("GET", "/api/v1/imports/" + enc(name) + "/template" + qs([["format", format]])).then(function (res) {
        if (res.status < 200 || res.status >= 300) return failure(res).then(function (e) { throw e; });
        var m = /filename="([^"]+)"/.exec(res.headers.get("Content-Disposition") || "");
        return res.blob().then(function (b) { return { blob: b, filename: m ? m[1] : "template-" + name + "." + (format || "csv") }; });
      });
    };
    api.importList = function (name) { return json("GET", "/api/v1/imports/" + enc(name)); };
    api.importGet = function (name, id) { return json("GET", "/api/v1/imports/" + enc(name) + "/" + enc(id)); };

    /* ----- change sets (contract 0015) */
    api.changesets = function (o) { return json("GET", "/api/v1/changesets" + qs([["status", o && o.status]])); };
    api.changeset = function (id) { return json("GET", "/api/v1/changesets/" + enc(id)); };
    api.propose = function (c) { return json("POST", "/api/v1/changesets", { title: c.title, reason: c.reason, ops: c.ops }); };
    /** verb: validate | preview | approve | reject | apply | revert; `note` rides along when given. */
    api.csVerb = function (id, verb, note) {
      return json("POST", "/api/v1/changesets/" + enc(id) + "/" + enc(verb), note ? { note: note } : {});
    };
    /** GET /files/{path} → {path, kind, layer, text, parsed}, or null when the file does not exist yet. */
    api.file = function (path) {
      return json("GET", "/api/v1/files/" + String(path).split("/").map(enc).join("/")).then(null, function (e) {
        if (e && e.status === 404 && e.code === "not_found") return null;
        throw e;
      });
    };
    /** propose → validate → preview; a low-risk change set continues approve → apply when the caller may approve.
     *  Medium and high stop at "previewed" (the UI approves them separately). → {cs, applied}. An invalid change set
     *  (from validate, or a 409 invalid from preview) resolves with cs.status "invalid" and applied false. */
    api.runChange = function (change, caps) {
      caps = caps || {};
      var cs;
      return api.propose(change).then(function (c) {
        if (caps.onCreated) caps.onCreated(c);
        return api.csVerb(c.id, "validate");
      }).then(function (c) {
        cs = c;
        if (cs.status === "invalid") return null;
        return api.csVerb(cs.id, "preview").then(function (p) { cs = p; return p; }, function (e) {
          if (e && e.status === 409 && e.code === "invalid" && e.body && e.body.changeset) { cs = e.body.changeset; return null; }
          throw e;
        });
      }).then(function (p) {
        if (!p || cs.status !== "previewed" || cs.risk !== "low" || !caps.canApprove) return { cs: cs, applied: false };
        return api.csVerb(cs.id, "approve").then(function () {
          return api.csVerb(cs.id, "apply");
        }).then(function (done) { return { cs: done, applied: true }; });
      });
    };

    /* ----- themes (contract 0067 §6) */
    /** GET /api/v1/themes → {themes: [{name, label, source, accent, button, neutral, custom, swatches}], current, fonts, allowed}. */
    api.themes = function () { return json("GET", "/api/v1/themes"); };
    /** POST /api/v1/themes/derive {accent, button, neutral, color?, extends?} → {light, dark, overrides, checks}. Stores nothing. */
    api.themeDerive = function (spec) { return json("POST", "/api/v1/themes/derive", spec); };
    /** POST /api/v1/themes/from-image (a logo) → {colours, suggested}. */
    api.themeFromImage = function (file) { var fd = new FormData(); fd.append("file", file); return json("POST", "/api/v1/themes/from-image", fd); };
    /** GET /api/v1/me/locale → {language, timezone, personal: {language, timezone}, business, languages} (contract 0125 §2). */
    api.locale = function () { return json("GET", "/api/v1/me/locale"); };
    /** PUT /api/v1/me/locale {language: "id"|"en"|null, timezone: IANA|null}: the person's own choice (null follows the business). */
    api.setLocale = function (l) { return json("PUT", "/api/v1/me/locale", { language: (l && l.language) || null, timezone: (l && l.timezone) || null }); };
    /** DELETE /api/v1/me/locale: follow the business's language and time zone again. */
    api.clearLocale = function () { return json("DELETE", "/api/v1/me/locale"); };
    /** GET /api/v1/translations/missing?language=en (owner) → {language, missing: [{text, where}], count, translated, files, site_file}. */
    api.missingTranslations = function (lang) { return json("GET", "/api/v1/translations/missing" + qs([["language", lang || "en"]])); };
    /** GET / PUT /api/v1/me/appearance {theme: name|null, mode}: the person's own pick, no approval. */
    api.appearance = function () { return json("GET", "/api/v1/me/appearance"); };
    /** DELETE /api/v1/me/appearance: forget the person's pick (back to the business theme and the device's mode). */
    api.clearAppearance = function () { return json("DELETE", "/api/v1/me/appearance"); };
    /** Latest wins (save channel "appearance"): a newer pick aborts the request still in flight, and an answer that
     *  arrives after a newer pick rejects with a stale error (api.isStale) instead of resolving. */
    api.setAppearance = function (a) {
      var b = { theme: a.theme || null, mode: a.mode || "system" };
      return api.latest("appearance", function (signal) { return json("PUT", "/api/v1/me/appearance", b, signal); });
    };

    /* ----- push notifications from this kernel (contract 0098 §2): the person's own devices */
    /** GET /api/v1/me/push → {enabled, webpush: {available, public_key}, fcm: {available}, max_devices, devices}. */
    api.pushInfo = function () { return json("GET", "/api/v1/me/push"); };
    /** POST /api/v1/me/push/devices {kind: "webpush", endpoint, keys: {p256dh, auth}, label} → the device (201 new, 200 known). */
    api.pushSubscribe = function (body) { return json("POST", "/api/v1/me/push/devices", body); };
    /** POST /api/v1/me/push/devices/remove {endpoint} → {removed}: forget this browser's subscription. */
    api.pushRemove = function (endpoint) { return json("POST", "/api/v1/me/push/devices/remove", { endpoint: endpoint }); };
    /** POST /api/v1/me/push/devices/check {endpoint, auth} → {mine, expired, stale}: whether this browser's
     *  subscription is the person's here and delivered to now (and, when it is, ties it to the current session).
     *  Other people's subscriptions of this browser end (in other organisations only where auth, the subscription's
     *  keys.auth, proves it is the same browser); stale: made with an older VAPID key and gone; expired: nothing is
     *  delivered to it. Either way the menu offers to turn notifications on. */
    api.pushCheck = function (endpoint, auth) {
      var body = { endpoint: endpoint };
      if (auth) body.auth = auth;
      return json("POST", "/api/v1/me/push/devices/check", body);
    };
    /** DELETE /api/v1/me/push/devices/{id}: remove one of the person's devices. */
    api.pushDelete = function (id) { return json("DELETE", "/api/v1/me/push/devices/" + encodeURIComponent(id)); };

    /* ----- Pengaturan → Tim (contract 0056 §4): the owner's browser session only; 403 for everyone else */
    /** GET /api/v1/team → {managed_by: "kernel" | "host", members: [{user_id, email, full_name, role, outlets, record, access}]}. */
    api.team = function () { return json("GET", "/api/v1/team"); };
    /** POST /api/v1/team {email, full_name, role, outlets, record?} → {user_id, record, signin_link?}. */
    api.teamInvite = function (body) { return json("POST", "/api/v1/team", body); };
    /** PATCH /api/v1/team/{user_id} {role?, outlets?}. */
    api.teamUpdate = function (id, patch) { return json("PATCH", "/api/v1/team/" + enc(id), patch); };
    /** DELETE /api/v1/team/{user_id} → 204 (409 owner_protected for the owner). */
    api.teamRemove = function (id) { return json("DELETE", "/api/v1/team/" + enc(id)); };
    /* ----- Lihat sebagai and support access (contract 0152) */
    api.impersonationStart = function (body) { return json("POST", "/api/v1/impersonations", body); };
    api.impersonationEnd = function () { return json("DELETE", "/api/v1/impersonation"); };
    api.impersonationEndById = function (id) { return json("POST", "/api/v1/impersonations/" + enc(id) + "/end"); };
    api.impersonations = function (o) { return json("GET", "/api/v1/impersonations" + (o && o.active ? "?active=true" : "")); };
    api.myImpersonations = function () { return json("GET", "/api/v1/me/impersonations"); };
    api.supportGrants = function () { return json("GET", "/api/v1/support-grants"); };
    api.supportGrantCreate = function (body) { return json("POST", "/api/v1/support-grants", body); };
    api.supportGrantRevoke = function (id) { return json("DELETE", "/api/v1/support-grants/" + enc(id)); };
    api.supportSignIn = function (code) { return json("POST", "/auth/impersonation", { code: code }); };
    /* ----- Halaman publik (contract 0109 §7) */
    /** GET /api/v1/portal → {data: [{name, type, label, model, lifetime_days, index, anchor: {model, title}|null}]}. */
    api.portalPages = function () { return json("GET", "/api/v1/portal"); };
    /** GET /api/v1/portal/{page}/links → {data: [{id, slug, record, title, url, path, qr, views, last_view_at, closed_at}], page, label}. */
    api.portalOpenLinks = function (page) { return json("GET", "/api/v1/portal/" + enc(page) + "/links"); };
    /** POST /api/v1/portal/{page}/open {record?, slug?} → the link; 201 new, 200 switched back on (409 portal_slug_taken, 400 portal_slug). */
    api.portalOpen = function (page, body) { return json("POST", "/api/v1/portal/" + enc(page) + "/open", body || {}); };
    /** POST /api/v1/portal/{page}/open/close {id} → {closed: 1}. The row and its slug stay. */
    api.portalClose = function (page, id) { return json("POST", "/api/v1/portal/" + enc(page) + "/open/close", { id: id }); };
    /* ----- Halaman web (contract 0158 §4) */
    /** GET /api/v1/web/posts?page= → {data: [post], total}; POST creates, PATCH /{id} changes, DELETE /{id} removes. */
    api.webPosts = function (page) { return json("GET", "/api/v1/web/posts?page=" + enc(page)); };
    api.webPostCreate = function (body) { return json("POST", "/api/v1/web/posts", body); };
    api.webPostUpdate = function (id, body) { return json("PATCH", "/api/v1/web/posts/" + enc(id), body); };
    api.webPostDelete = function (id) { return json("DELETE", "/api/v1/web/posts/" + enc(id)); };
    /** GET /api/v1/web/media → {data: [{id, url, width, height, …}]}; POST (multipart file) uploads one picture. */
    api.webMedia = function () { return json("GET", "/api/v1/web/media"); };
    api.webMediaUpload = function (blob, name) { var fd = new FormData(); fd.append("file", blob, name || "gambar.jpg"); return json("POST", "/api/v1/web/media", fd); };
    /** POST /api/v1/web/preview {name, page?, post?} → the HTML the kernel would serve, for a sandboxed frame. */
    api.webPreview = function (body) {
      return raw("POST", "/api/v1/web/preview", body).then(function (res) {
        if (res.status < 200 || res.status >= 300) return failure(res).then(function (e) { throw e; });
        return res.text();
      });
    };
    /* ----- preview mode: reads go to /preview/{id}, every write is refused */
    api.setPreview = function (id) { previewing = id || null; };
    api.previewId = function () { return previewing; };
    [ "create", "update", "remove", "submit", "submitMany", "transition", "cancel", "amend", "action", "upload", "removeAttachment", "importUpload",
      "importCommit", "approve", "reject", "propose", "csVerb", "teamInvite", "teamUpdate", "teamRemove", "portalOpen", "portalClose", "bulkEdit",
      "webPostCreate", "webPostUpdate", "webPostDelete", "webMediaUpload",
      "bulkEditCancel", "reportRun", "pivotRun" ].forEach(function (name) {
      var inner = api[name];
      api[name] = function () {
        if (previewing) return Promise.reject(ApiError(405, "preview_read_only", T("Pratinjau hanya untuk dilihat")));
        return inner.apply(api, arguments);
      };
    });

    /* ----- process canvas (contract 0014, stream S10): the list; the canvas itself talks to the kernel through RangkaCanvas */
    /** GET /api/v1/catalogue (contract 0036): modules, apps and connectors; 403 for members who may not propose changes. */
    api.catalogue = function () { return json("GET", "/api/v1/catalogue"); };
    /** POST /api/v1/catalogue/propose {add, remove} → the change set, validated and previewed (contract 0036 §4). */
    api.catalogueChange = function (body) { return json("POST", "/api/v1/catalogue/propose", body); };
    /** Mulai di sini (contract 0053 §2–3): GET /api/v1/onboarding; hide(true|false) is the owner's. */
    api.onboarding = function () { return json("GET", "/api/v1/onboarding"); };
    api.onboardingHide = function (hidden) { return json("POST", "/api/v1/onboarding/hide", { hidden: !!hidden }); };
    /** Tur sorotan (contract 0053 §7): the caller's own tour states {tours: {name: {state, at}}}; mark(name, "seen" |
     *  "skipped" | "") stores one ("" forgets it). */
    api.tours = function () { return json("GET", "/api/v1/onboarding/tours"); };
    api.tourMark = function (name, state) { return json("PUT", "/api/v1/onboarding/tours/" + String(name).split("/").map(enc).join("/"), { state: state || "" }); };
    /** One process graph (GET /api/v1/processes/<name>): groups carry each stage's id, model and when. */
    api.process = function (name) { return json("GET", "/api/v1/processes/" + enc(name)); };
    api.processes = function () { return json("GET", "/api/v1/processes").then(function (r) { return (r && r.data) || []; }); };

    /* ----- Zafdoz (contract 0020) */
    /** POST /api/v1/ai/chat {message, history, context} and read the text/event-stream answer: onEvent({type, data}) for
     *  every event in order (text, tool, changeset, escalate, error, done); resolves when the stream ends. A refusal before
     *  streaming (404 not_found, 403 ai_disabled | ai_forbidden, 429 ai_busy | ai_rate_limited, 400 bad_request) rejects
     *  with its ApiError. o.signal (an AbortSignal) stops the request; it then rejects with the AbortError. */
    api.aiChat = function (body, onEvent, o) {
      var init = { method: "POST", credentials: "include", headers: { Accept: "text/event-stream", "Content-Type": "application/json" }, body: JSON.stringify(body || {}) };
      if (o && o.signal) init.signal = o.signal;
      return doFetch(base + "/api/v1/ai/chat", init).then(null, function (err) {
        if (err && err.name === "AbortError") throw err;
        throw ApiError(0, "network", T("Tidak bisa terhubung ke server"), { cause: String(err && err.message || err) });
      }).then(function (res) {
        if (res.status < 200 || res.status >= 300) return failure(res).then(function (e) { throw e; });
        var st = {};
        function emit(text) { parseSSE(text, st).forEach(function (ev) { onEvent(ev); }); }
        if (!res.body || !res.body.getReader || !global.TextDecoder) return res.text().then(function (t) { emit(t + "\n\n"); });
        var reader = res.body.getReader(), dec = new global.TextDecoder();
        function pump() {
          return reader.read().then(function (r) {
            if (r.done) { emit(dec.decode() + "\n\n"); return; } // a last frame without its blank line still counts
            emit(dec.decode(r.value, { stream: true }));
            return pump();
          });
        }
        return pump();
      });
    };

    /* ----- feature detection */
    api.features = function (meta, me) {
      meta = meta || {};
      me = me || {};
      var f = {
        orgs: (me.orgs || []).length > 1,
        approvals: false,
        print: Object.keys(meta.prints || {}).length > 0 || Object.keys(meta.models || {}).some(function (m) { return printFormats(meta, m).length > 0; }),
        attachments: attachmentsOK,
        imports: Object.keys(meta.imports || {}).length > 0,
        processes: false,
        catalogue: false,
        tasks: false, // Tugas saya (contract 0113): on when GET /api/v1/assignments answers
        follow: false, // follow, tags and shares (contract 0151): on when GET /api/v1/shared answers
        schedules: false, // Kiriman terjadwal (contract 0121): on when GET /api/v1/schedules answers
        // Ulangi and Ingatkan saya, Terjadwal (contracts 0144, 0145): on when GET /api/v1/reminders answers
        repeats: false,
        reminders: false,
        // Sampah (contract 0104 §10): a kernel that keeps a bin says so per model in /meta
        trash: Object.keys(meta.models || {}).some(function (k) { return (meta.models[k] || {}).trash === true; }),
        // Permintaan data pribadi (contract 0128 §9): the owner, when some model has a personal field
        dataRequests: false
      };
      var owner = ((meta.user && meta.user.roles) || []).indexOf("owner") >= 0;
      var personal = Object.keys(meta.models || {}).some(function (k) {
        return ((meta.models[k] || {}).fields || []).some(function (fd) { return fd && fd.personal === true; });
      });
      return api.approvals({ state: "pending", limit: 1 }).then(function () {
        f.approvals = true;
      }, function (e) {
        f.approvals = !isMissingRoute(e);
      }).then(function () {
        // processes: on only for a 200 with at least one process; 404, 403 or any failure leaves it off
        return Promise.resolve().then(function () { return api.processes(); }).then(function (list) { f.processes = list.length > 0; }, function () { f.processes = false; });
      }).then(function () {
        // catalogue: the "Modul dan sambungan" entry shows only when the route answers 200 (403 and 404 hide it)
        return Promise.resolve().then(function () { return api.catalogue(); }).then(function () { f.catalogue = true; }, function () { f.catalogue = false; });
      }).then(function () {
        // Tugas saya: an older kernel answers 404 and the entry, the form's Tugas and the list toggle stay off
        return Promise.resolve().then(function () { return api.myTasks({ limit: 1 }); }).then(function (r) { f.tasks = true; f.taskCount = (r && r.open) || 0; },
          function (e) { f.tasks = !isMissingRoute(e); });
      }).then(function () {
        // follow, tags and Dibagikan denganku (contract 0151): an older kernel answers 404 and they stay off
        return Promise.resolve().then(function () { return api.shared({ limit: 1 }); }).then(function () { f.follow = true; },
          function (e) { f.follow = !isMissingRoute(e); });
      }).then(function () {
        // the badge counts requests due within 24 hours or overdue; an older kernel answers 404 and the entry stays off
        if (!owner || !personal || !api.dataRequests) return;
        return Promise.resolve().then(function () { return api.dataRequests({ state: "open", limit: 1 }); }).then(function (r) {
          f.dataRequests = true;
          f.dataRequestCount = ((r && r.counts && r.counts.due_soon) || 0) + ((r && r.counts && r.counts.overdue) || 0);
        }, function () { f.dataRequests = false; });
      }).then(function () {
        // Kiriman terjadwal (contract 0121): an older kernel answers 404 and its entry and buttons stay off
        return Promise.resolve().then(function () { return api.schedules(); }).then(function () { f.schedules = true; },
          function (e) { f.schedules = !isMissingRoute(e); });
      }).then(function () {
        // Ulangi and Ingatkan saya (contracts 0144, 0145): an older kernel answers 404 and both stay off
        if (!api.reminders) return;
        return Promise.resolve().then(function () { return api.reminders({ limit: 1 }); }).then(function () { f.reminders = f.repeats = true; },
          function (e) { f.reminders = f.repeats = !isMissingRoute(e); });
      }).then(function () {
        f.attachments = attachmentsOK;
        return f;
      });
    };

    return api;
  }

  create.ApiError = ApiError;
  create.isMissingRoute = isMissingRoute;
  create.isFilesOff = isFilesOff;
  create.printFormats = printFormats;
  create.formatSize = formatSize;
  create.parseRupiah = parseRupiah;
  create.rupiah = rupiah;
  create.money = money;
  create.setBase = setBase;
  create.base = base;
  create.minorUnits = minorUnits;
  create.tanggal = tanggal;
  create.parseSSE = parseSSE;
  global.RangkaAppAPI = create;
})(window);
