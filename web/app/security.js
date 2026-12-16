/* Rangka end-user app: two-factor sign-in (contract 0100) and Pengaturan → Keamanan (contracts 0099, 0100).
 *
 * RangkaApp.TwoFactorStep: the second step of a password sign-in (POST /auth/two-factor/verify), a 6-digit code from
 * the authenticator app or one recovery code. RangkaApp.TwoFactorEnrol: turn two-factor on (POST /auth/two-factor/enrol,
 * the kernel's QR code and the secret to type by hand, the first code to POST /auth/two-factor/confirm, then the 10
 * recovery codes, shown once). The sign-in form uses both when POST /auth/login answers {step}; the enrolment from a
 * full session asks for the current password first.
 *
 * RangkaApp.SecurityPage #/pengaturan/keamanan, for everyone signed in with a browser: two-factor state, turning it on
 * or off, new recovery codes, the password change (POST /api/v1/me/password), the account's sessions with ending one,
 * the others or all (contract 0114 §2), and for an owner the IP allowlist per role (contract 0114 §5.1).
 *
 * Before a first enrolment from a pending session the kernel may ask for proof (contract 0100 §3): the enrolment code an
 * owner handed over after a reset (403 enrol_code_required), or a code it mailed (202 {step: "email_code"}).
 *
 * Passkeys (contract 0127): RangkaApp.PasskeySignInButton signs in without a password; TwoFactorStep offers "Pakai
 * passkey" when the account has one (the "methods" of the pending sign-in); TwoFactorEnrol lets a person who must use
 * two-factor add a passkey instead of the authenticator app; Keamanan lists, adds and removes passkeys. The ceremonies
 * call navigator.credentials with the kernel's options (base64url turned into bytes and back here).
 *
 * Pure helpers (test/security.test.js): secretGroups, normaliseCode, codeKind, signInStep, secondStepOf, nextExpired, recoveryText,
 * twoFactorLabel, loginErrorText, passwordProblem, sessionDeviceText, sessionSeenText, sessionMetaText, sessionsManyOrgs,
 * parseRanges, allowlistBody, allowlistDraft, allowlistErrorText, b64urlToBytes, bytesToB64url, passkeyCreateOptions,
 * passkeyGetOptions, passkeyCredentialJSON, passkeySupported, passkeyHostOk, passkeyErrorText, passkeyDefaultName, passkeyMetaText,
 * stepMethods.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};

  /* ================================================================ pure helpers */

  /** A base32 secret in groups of four, as people copy it by hand. */
  function secretGroups(secret) {
    return String(secret || "").replace(/\s+/g, "").replace(/(.{4})(?=.)/g, "$1 ");
  }

  /** What a person typed as a code, without spaces or dashes, lower case. */
  function normaliseCode(s) { return String(s || "").replace(/[\s-]+/g, "").toLowerCase(); }

  /** "totp" for six digits, "recovery" for 16 letters and digits, "" for anything else. */
  function codeKind(s) {
    var c = normaliseCode(s);
    if (/^[0-9]{6}$/.test(c)) return "totp";
    if (/^[a-z0-9]{16}$/.test(c)) return "recovery";
    return "";
  }

  /** The second step a sign-in answer asks for: "two_factor", "two_factor_enrol" or "" (signed in). */
  function signInStep(body) {
    var s = body && body.step;
    return s === "two_factor" || s === "two_factor_enrol" ? s : "";
  }

  /** The step of a 401 two_factor_required answer body ({error: {code, step}}), else "". */
  function secondStepOf(body) {
    var e = body && body.error;
    return e && e.code === "two_factor_required" ? signInStep({ step: e.step }) : "";
  }

  /** What the expired-session dialog shows after a 401 (prev: what it shows now, true for "Sesi kamu berakhir" or a
   *  step): a step wins, and a step already open is never replaced by a plain 401 that arrived alongside it. */
  function nextExpired(prev, step) {
    if (step) return step;
    return typeof prev === "string" && prev ? prev : true;
  }

  /** The text of the recovery codes file: what it is, when, and one code per line. */
  function recoveryText(codes, email, date) {
    var d = date instanceof Date ? date : new Date();
    var day = d.getFullYear() + "-" + String(d.getMonth() + 1).padStart(2, "0") + "-" + String(d.getDate()).padStart(2, "0");
    return ["Kode pemulihan Rangka" + (email ? " untuk " + email : ""), "Dibuat " + day + ". Setiap kode hanya bisa dipakai sekali.", ""]
      .concat(codes || []).join("\n") + "\n";
  }

  /** The word and tone for a two-factor state from GET /api/v1/me/security. */
  function twoFactorLabel(tf) {
    if (!tf || tf.available === false) return { text: T("Tidak dipakai di usaha ini"), tone: "default" };
    if (tf.enabled) return { text: T("Aktif"), tone: "ok" };
    if (tf.passkey) return { text: T("Aktif lewat passkey"), tone: "ok" }; // contract 0127 §3: a passkey is the second factor
    if (tf.required) return { text: T("Wajib, belum aktif"), tone: "bad" };
    return { text: T("Belum aktif"), tone: "default" };
  }

  /** The message to show for a failed sign-in or code. */
  function loginErrorText(e) {
    if (!e) return "";
    if (e.status === 0) return T("Tidak bisa terhubung ke server. Coba lagi.");
    if (e.status === 401 && e.code === "bad_login") return T("Email atau kata sandi salah");
    return e.message || T("Permintaan gagal. Coba lagi.");
  }

  /** The first problem with a new password before it is sent ("" when none): length, and the two copies equal. */
  function passwordProblem(pw, again, min) {
    min = min || 12;
    if (Array.from(String(pw || "")).length < min) return "Kata sandi minimal " + min + " karakter.";
    if (again !== undefined && pw !== again) return T("Kedua kata sandi tidak sama.");
    return "";
  }

  /* ----- sessions and the IP allowlist (contract 0114) */

  var MONTHS = ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"];
  var METHODS = { password: T("kata sandi"), link: T("tautan masuk"), upstream: T("akun organisasi"), saml: "SSO", ldap: "LDAP", pin: T("PIN kasir"), passkey: T("passkey") };

  /** What a session runs on, from GET /api/v1/me/sessions: "Chrome di Android", the paired device of a PIN session,
   *  a system session, or "Perangkat tidak dikenal". */
  function sessionDeviceText(si) {
    if (!si) return "";
    if (si.device) return "Perangkat kasir " + (si.device.name || si.device.id);
    if (si.system) return T("Sesi sistem");
    var b = si.browser || "", o = si.os || "";
    if (b && o) return b + " di " + o;
    return b || o || T("Perangkat tidak dikenal");
  }

  /** "27 Okt 2026" in the person's time zone and language (the browser's zone without i18n.js). */
  function shortDate(d) { return global.RangkaI18n ? global.RangkaI18n.day(d) : d.getDate() + " " + MONTHS[d.getMonth()] + " " + d.getFullYear(); }

  /** When a session was last used, in words: "Sedang dipakai" (this one), "Belum selesai masuk" (pending),
   *  "Aktif baru saja", "Aktif 5 menit lalu", "Aktif 3 jam lalu", "Aktif 27 Okt 2026". now is a Date (tests). */
  function sessionSeenText(si, now) {
    if (!si) return "";
    if (si.current) return T("Sedang dipakai");
    if (si.pending) return T("Belum selesai masuk");
    var at = new Date(si.last_seen_at || si.created_at || 0), n = now instanceof Date ? now : new Date();
    var min = Math.floor((n.getTime() - at.getTime()) / 60000);
    if (isNaN(min)) return "";
    if (min < 2) return T("Aktif baru saja");
    if (min < 60) return T("Aktif {n} menit lalu", { n: min });
    if (min < 24 * 60) return T("Aktif {n} jam lalu", { n: Math.floor(min / 60) });
    return T("Aktif {date}", { date: shortDate(at) });
  }

  /** The small line under a session: address, last use, how it was opened, and the organisation when the account
   *  has sessions in more than one. */
  function sessionMetaText(si, now, manyOrgs) {
    var out = [];
    if (si.ip) out.push(si.ip);
    var seen = sessionSeenText(si, now);
    if (seen) out.push(seen);
    if (METHODS[si.method]) out.push(T("lewat {method}", { method: METHODS[si.method] }));
    if (manyOrgs && si.org) out.push(si.org.name || si.org.id);
    return out.join(" · ");
  }

  /** Whether the sessions span more than one organisation. */
  function sessionsManyOrgs(list) {
    var seen = {};
    (list || []).forEach(function (si) { if (si && si.org) seen[si.org.id] = true; });
    return Object.keys(seen).length > 1;
  }

  /** The entries typed for one role: one per line, commas and spaces also separate; empty ones dropped. */
  function parseRanges(text) {
    return String(text || "").split(/[\s,;]+/).map(function (x) { return x.trim(); }).filter(Boolean);
  }

  /** PUT /api/v1/ip-allowlist's body from the form's {role: text}: every role in draft, its entries parsed ([] = no limit). */
  function allowlistBody(draft) {
    var roles = {};
    Object.keys(draft || {}).forEach(function (r) { roles[r] = parseRanges(draft[r]); });
    return { roles: roles };
  }

  /** The form's {role: text} from GET /api/v1/ip-allowlist. */
  function allowlistDraft(view) {
    var out = {};
    ((view && view.roles) || []).forEach(function (x) { if (x && x.role) out[x.role] = (x.ranges || []).join("\n"); });
    return out;
  }

  /** The message for a refused allowlist save (422 bad_ip_range / unknown_role / too_many_ranges, 409 lockout). */
  function allowlistErrorText(e) {
    if (!e) return "";
    if (e.status === 0) return T("Tidak bisa terhubung ke server. Coba lagi.");
    return e.message || T("Daftar tidak bisa disimpan. Coba lagi.");
  }

  /* ----- passkeys (contract 0127) */

  /** Bytes of an unpadded (or padded) base64url string, as the kernel writes challenges, user handles and ids. */
  function b64urlToBytes(s) {
    var b = String(s || "").replace(/-/g, "+").replace(/_/g, "/").replace(/=+$/, "");
    while (b.length % 4) b += "=";
    var bin = global.atob ? global.atob(b) : Buffer.from(b, "base64").toString("binary");
    var out = new Uint8Array(bin.length);
    for (var i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out;
  }

  /** Unpadded base64url of an ArrayBuffer or a typed array. */
  function bytesToB64url(buf) {
    if (!buf) return "";
    var a = buf instanceof Uint8Array ? buf : new Uint8Array(buf.buffer ? buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength) : buf);
    var bin = "";
    for (var i = 0; i < a.length; i++) bin += String.fromCharCode(a[i]);
    var b = global.btoa ? global.btoa(bin) : Buffer.from(bin, "binary").toString("base64");
    return b.replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  }

  function descriptors(list) {
    return (list || []).map(function (d) { var o = Object.assign({}, d); o.id = b64urlToBytes(d.id); return o; });
  }

  /** navigator.credentials.create's publicKey from the kernel's options ({challenge_id, options: {publicKey}} or
   *  the publicKey itself): the challenge, the user handle and excluded ids as bytes. */
  function passkeyCreateOptions(o) {
    var pk = (o && o.options && o.options.publicKey) || (o && o.publicKey) || o || {};
    var out = Object.assign({}, pk);
    out.challenge = b64urlToBytes(pk.challenge);
    out.user = Object.assign({}, pk.user || {}, { id: b64urlToBytes(pk.user && pk.user.id) });
    if (pk.excludeCredentials) out.excludeCredentials = descriptors(pk.excludeCredentials);
    return out;
  }

  /** navigator.credentials.get's publicKey from the kernel's options: the challenge and allowed ids as bytes. */
  function passkeyGetOptions(o) {
    var pk = (o && o.options && o.options.publicKey) || (o && o.publicKey) || o || {};
    var out = Object.assign({}, pk);
    out.challenge = b64urlToBytes(pk.challenge);
    if (pk.allowCredentials) out.allowCredentials = descriptors(pk.allowCredentials);
    return out;
  }

  /** The browser's PublicKeyCredential as the JSON the kernel reads (WebAuthn's toJSON shape), for create and get. */
  function passkeyCredentialJSON(c) {
    if (!c) return null;
    var r = c.response || {}, resp = { clientDataJSON: bytesToB64url(r.clientDataJSON) };
    if (r.attestationObject) {
      resp.attestationObject = bytesToB64url(r.attestationObject);
      if (typeof r.getTransports === "function") { try { resp.transports = r.getTransports(); } catch (e) { /* not offered */ } }
    } else {
      resp.authenticatorData = bytesToB64url(r.authenticatorData);
      resp.signature = bytesToB64url(r.signature);
      if (r.userHandle && r.userHandle.byteLength) resp.userHandle = bytesToB64url(r.userHandle);
    }
    var ext = {};
    if (typeof c.getClientExtensionResults === "function") { try { ext = c.getClientExtensionResults() || {}; } catch (e) { ext = {}; } }
    return { id: c.id, rawId: bytesToB64url(c.rawId), type: c.type || "public-key", authenticatorAttachment: c.authenticatorAttachment || undefined,
      response: resp, clientExtensionResults: ext };
  }

  /** Whether this browser can use passkeys (WebAuthn on a secure page). */
  function passkeySupported(g) {
    g = g || global;
    return !!(g && g.PublicKeyCredential && g.navigator && g.navigator.credentials && typeof g.navigator.credentials.create === "function" &&
      g.isSecureContext !== false);
  }

  /** The message for a failed passkey: the browser's refusals in words, else the kernel's. */
  function passkeyErrorText(e) {
    if (!e) return "";
    var n = e.name || "";
    if (n === "NotAllowedError" || n === "AbortError") return T("Passkey dibatalkan atau waktunya habis. Coba lagi.");
    if (n === "InvalidStateError") return T("Perangkat ini sudah menyimpan passkey untuk akunmu.");
    if (n === "SecurityError") return T("Passkey tidak bisa dipakai di alamat ini.");
    if (n === "NotSupportedError") return T("Perangkat ini belum mendukung passkey.");
    return loginErrorText(e);
  }

  /** A name for a new passkey from the browser's user agent: the device it lives on. */
  function passkeyDefaultName(ua) {
    var u = String(ua || "");
    if (/iPhone/.test(u)) return "iPhone";
    if (/iPad/.test(u)) return "iPad";
    if (/Android/.test(u)) return T("HP Android");
    if (/Macintosh|Mac OS X/.test(u)) return "Mac";
    if (/Windows/.test(u)) return "Windows";
    if (/CrOS/.test(u)) return "Chromebook";
    if (/Linux/.test(u)) return "Linux";
    return "Passkey";
  }

  /** Whether a page on host may use passkeys of relying party rpId: the same host or one below it (the browser's own
   *  rule; an IP address or another name cannot). */
  function passkeyHostOk(rpId, host) {
    var r = String(rpId || "").toLowerCase(), h = String(host || "").toLowerCase();
    return !!r && (h === r || h.slice(-(r.length + 1)) === "." + r);
  }

  /** Whether passkeys can be offered on this page: the kernel offers them (rpId), the host fits, the browser can. */
  function passkeysHere(rpId) {
    return passkeyHostOk(rpId, global.location && global.location.hostname) && passkeySupported();
  }

  /** The small line under a passkey: when it was made, when it was last used, and whether it is synced. */
  function passkeyMetaText(pk, now) {
    if (!pk) return "";
    var out = [];
    if (pk.created_at) out.push(T("Dibuat {date}", { date: shortDate(new Date(pk.created_at)) }));
    if (!pk.last_used_at) out.push(T("Belum pernah dipakai"));
    else {
      var at = new Date(pk.last_used_at), n = now instanceof Date ? now : new Date();
      var min = Math.floor((n.getTime() - at.getTime()) / 60000);
      out.push(isNaN(min) ? T("Belum pernah dipakai") : min < 2 ? T("Terakhir dipakai baru saja") : min < 60 ? T("Terakhir dipakai {n} menit lalu", { n: min })
        : min < 24 * 60 ? T("Terakhir dipakai {n} jam lalu", { n: Math.floor(min / 60) }) : T("Terakhir dipakai {date}", { date: shortDate(at) }));
    }
    if (pk.synced) out.push(T("Tersinkron"));
    return out.join(" · ");
  }

  /** The methods a pending second step can be answered with (a sign-in answer or a 401 two_factor_required body):
   *  an array, or null when the kernel did not say. */
  function stepMethods(body) {
    var m = body && (body.methods || (body.error && body.error.methods));
    return Array.isArray(m) ? m.slice() : null;
  }

  RA.b64urlToBytes = b64urlToBytes;
  RA.bytesToB64url = bytesToB64url;
  RA.passkeyCreateOptions = passkeyCreateOptions;
  RA.passkeyGetOptions = passkeyGetOptions;
  RA.passkeyCredentialJSON = passkeyCredentialJSON;
  RA.passkeySupported = passkeySupported;
  RA.passkeyHostOk = passkeyHostOk;
  RA.passkeysHere = passkeysHere;
  RA.passkeyErrorText = passkeyErrorText;
  RA.passkeyDefaultName = passkeyDefaultName;
  RA.passkeyMetaText = passkeyMetaText;
  RA.stepMethods = stepMethods;
  RA.sessionDeviceText = sessionDeviceText;
  RA.sessionSeenText = sessionSeenText;
  RA.sessionMetaText = sessionMetaText;
  RA.sessionsManyOrgs = sessionsManyOrgs;
  RA.parseRanges = parseRanges;
  RA.allowlistBody = allowlistBody;
  RA.allowlistDraft = allowlistDraft;
  RA.allowlistErrorText = allowlistErrorText;
  RA.secretGroups = secretGroups;
  RA.normaliseTwoFactorCode = normaliseCode;
  RA.codeKind = codeKind;
  RA.signInStep = signInStep;
  RA.recoveryText = recoveryText;
  RA.secondStepOf = secondStepOf;
  RA.nextExpired = nextExpired;
  RA.twoFactorLabel = twoFactorLabel;
  RA.loginErrorText = loginErrorText;
  RA.passwordProblem = passwordProblem;

  /* ================================================================ UI */

  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect;

  /* ----- passkey ceremonies (contract 0127): the kernel's options in, the browser's answer out */
  function createPasskey(o) { return global.navigator.credentials.create({ publicKey: passkeyCreateOptions(o) }).then(passkeyCredentialJSON); }
  function getPasskey(o) { return global.navigator.credentials.get({ publicKey: passkeyGetOptions(o) }).then(passkeyCredentialJSON); }

  /** "Masuk dengan passkey": a sign-in without a password. p.api, p.onDone(body). */
  function PasskeySignInButton(p) {
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    function go() {
      if (busy) return;
      setBusy(true);
      setErr(null);
      p.api.passkeySignInOptions().then(function (o) {
        return getPasskey(o).then(function (cred) { return p.api.passkeySignIn(o.challenge_id, cred); });
      }).then(function (b) { setBusy(false); p.onDone(b); }, function (x) { setBusy(false); setErr(x); });
    }
    return h("div", { className: "ap-passkey-signin" },
      err ? h(R.Alert, { tone: "bad", title: passkeyErrorText(err) }) : null,
      h(R.Button, { variant: p.primary ? "primary" : undefined, size: "lg", loading: busy, disabled: busy, onClick: go }, T("Masuk dengan passkey")));
  }

  /** The second step of a sign-in. p.api, p.idPrefix, p.onDone(body), p.onRestart (back to the password); p.methods
   *  (what the kernel said the account can answer with, null when unknown) and p.passkeys (the kernel offers passkeys). */
  function TwoFactorStep(p) {
    var methods = p.methods || null;
    var hasCode = !methods || methods.indexOf("totp") >= 0;
    // p.passkeys: the caller checked the kernel offers passkeys on this host (passkeysHere)
    var canPasskey = !!p.passkeys && (methods ? methods.indexOf("passkey") >= 0 : true);
    var cs = useState(""), code = cs[0], setCode = cs[1];
    var rs = useState(false), recovery = rs[0], setRecovery = rs[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var expired = err && err.code === "two_factor_expired";
    function go(e) {
      if (e) e.preventDefault();
      if (busy || !codeKind(code)) { setErr({ message: recovery ? T("Kode pemulihan 16 huruf dan angka.") : T("Kode 6 angka dari aplikasi autentikator.") }); return; }
      setBusy(true);
      setErr(null);
      p.api.verifyTwoFactor(code).then(function (b) { setBusy(false); p.onDone(b); }, function (x) { setBusy(false); setCode(""); setErr(x); });
    }
    function usePasskey() {
      if (busy) return;
      setBusy(true);
      setErr(null);
      p.api.passkeySecondStepOptions().then(function (o) {
        return getPasskey(o).then(function (cred) { return p.api.passkeySecondStep(o.challenge_id, cred); });
      }).then(function (b) { setBusy(false); p.onDone(b); }, function (x) { setBusy(false); setErr(x); });
    }
    var id = p.idPrefix + "-otp";
    var passkeyBtn = canPasskey ? h(R.Button, { variant: hasCode ? undefined : "primary", size: "lg", loading: busy && !code, disabled: busy, onClick: usePasskey }, T("Pakai passkey")) : null;
    var intro = !hasCode ? T("Pakai passkey di perangkatmu (sidik jari, wajah, atau PIN layar) untuk melanjutkan.")
      : recovery ? T("Masukkan salah satu kode pemulihan yang kamu simpan waktu mengaktifkan verifikasi dua langkah.")
      : canPasskey ? T("Masukkan 6 angka dari aplikasi autentikator di HP-mu, atau pakai passkey.")
      : T("Buka aplikasi autentikator di HP-mu dan masukkan 6 angka untuk Rangka.");
    return h("form", { className: "ap-signin-form ap-twofactor", onSubmit: go, noValidate: true },
      h("p", { className: "ap-muted" }, intro),
      err ? h(R.Alert, { tone: "bad", title: passkeyErrorText(err) }) : null,
      expired ? h(R.Button, { variant: "primary", size: "lg", onClick: p.onRestart }, T("Masuk lagi")) : h(React.Fragment, null,
        hasCode ? h(R.Field, { id: id, label: recovery ? T("Kode pemulihan") : T("Kode verifikasi"), value: code, autoFocus: true, required: true,
          inputMode: recovery ? "text" : "numeric", autoComplete: "one-time-code", maxLength: recovery ? 24 : 7,
          onChange: function (e) { setCode(e.target.value); } }) : null,
        hasCode ? h(R.Button, { variant: "primary", type: "submit", size: "lg", loading: busy && !!code, disabled: busy }, T("Lanjut")) : null,
        passkeyBtn,
        !hasCode && !canPasskey ? h(R.Alert, { tone: "warn", title: T("Browser ini belum mendukung passkey") },
          T("Buka Rangka di perangkat tempat passkey-mu tersimpan, atau minta pemilik usaha mereset verifikasi dua langkahmu.")) : null,
        hasCode ? h("button", { type: "button", className: "ap-signin-owner", onClick: function () { setRecovery(!recovery); setCode(""); setErr(null); } },
          recovery ? T("Pakai kode dari aplikasi") : T("Pakai kode pemulihan")) : null,
        p.onRestart ? h("button", { type: "button", className: "ap-signin-owner", onClick: p.onRestart }, T("Kembali")) : null));
  }

  /** The recovery codes, shown once: copy, download, and a confirm that they are kept. p.codes, p.email, p.onDone. */
  function RecoveryCodes(p) {
    var ks = useState(false), kept = ks[0], setKept = ks[1];
    var text = recoveryText(p.codes, p.email);
    function copy() {
      var c = global.navigator && global.navigator.clipboard;
      if (c && c.writeText) c.writeText(text).then(function () { if (p.toast) p.toast("ok", T("Kode pemulihan disalin")); }, function () {});
    }
    var href = "data:text/plain;charset=utf-8," + encodeURIComponent(text);
    return h("div", { className: "ap-twofactor ap-recovery" },
      h(R.Alert, { tone: "warn", title: T("Simpan kode pemulihan ini") },
        T("Kalau HP-mu hilang, satu kode ini bisa dipakai sekali untuk masuk. Kode tidak akan ditampilkan lagi.")),
      h("ol", { className: "ap-recovery-codes", "aria-label": T("Kode pemulihan") }, (p.codes || []).map(function (c) { return h("li", { key: c }, h("code", null, c)); })),
      h("div", { className: "ap-recovery-actions" },
        h(R.Button, { onClick: copy }, T("Salin")),
        h("a", { className: "rk-btn", href: href, download: "kode-pemulihan-rangka.txt" }, T("Unduh"))),
      h(R.Checkbox, { id: (p.idPrefix || "ap") + "-kept", label: T("Saya sudah menyimpan kode ini"), checked: kept, onChange: function (e) { setKept(!!(e && e.target ? e.target.checked : e)); } }),
      h(R.Button, { variant: "primary", size: "lg", disabled: !kept, onClick: function () { p.onDone(); } }, T("Selesai")));
  }

  /**
   * Turning two-factor on. p.api; p.needsPassword (from a full session: the current password first); p.email;
   * p.idPrefix; p.onDone(body) after the codes are kept (body: the confirm answer, {user} when it signed in);
   * p.onCancel; p.toast.
   */
  function TwoFactorEnrol(p) {
    // a person who must enrol at sign-in may add a passkey instead of the authenticator app (contract 0127 §3)
    var offerPasskey = !p.needsPassword && !!p.passkeys; // p.passkeys: usable on this page (passkeysHere)
    var ss = useState(p.needsPassword ? "password" : offerPasskey ? "choose" : "start"), step = ss[0], setStep = ss[1]; // + "proof"
    var vs = useState("totp"), via = vs[0], setVia = vs[1]; // what the proof step goes on to: "totp" or "passkey"
    var nms = useState(passkeyDefaultName(global.navigator && global.navigator.userAgent)), pkName = nms[0], setPkName = nms[1];
    var prs = useState(null), proof = prs[0], setProof = prs[1]; // {kind: "enrol_code" | "email_code", to}
    var pcs = useState(""), proofCode = pcs[0], setProofCode = pcs[1];
    var es = useState(null), enrol = es[0], setEnrol = es[1];
    var ps = useState(""), pw = ps[0], setPw = ps[1];
    var cs = useState(""), code = cs[0], setCode = cs[1];
    var rs = useState(null), result = rs[0], setResult = rs[1];
    var ers = useState(null), err = ers[0], setErr = ers[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    function proofFailed(x) {
      setBusy(false);
      if (x && x.code === "enrol_code_required") { setProof({ kind: "enrol_code" }); setStep("proof"); return true; }
      // a session held for its second step proves the password again (contract 0100 §5a)
      if (x && x.code === "password_required") { setStep("password"); return true; }
      return false;
    }
    /** The passkey path: the proof the kernel asks for (as for TOTP), then the browser makes the passkey. */
    function beginPasskey(password, extra) {
      setVia("passkey");
      setBusy(true);
      setErr(null);
      p.api.passkeyRegisterOptions(password, extra).then(function (o) {
        if (o && o.step === "email_code") { setBusy(false); setProof({ kind: "email_code", to: o.to }); setProofCode(""); setStep("proof"); return null; }
        setStep("passkey");
        return createPasskey(o).then(function (cred) { return p.api.passkeyRegister(o.challenge_id, cred, pkName); })
          .then(function (b) { setBusy(false); p.onDone(b); });
      }).then(null, function (x) {
        if (proofFailed(x)) return;
        setErr(x);
        if (x && (x.code === "enrol_code_invalid" || x.code === "email_code_invalid")) { setProofCode(""); return; }
        setStep("choose");
      });
    }
    function begin(password, extra) {
      if (via === "passkey") { beginPasskey(password, extra); return; }
      beginTOTP(password, extra);
    }
    function beginTOTP(password, extra) {
      setBusy(true);
      setErr(null);
      p.api.enrolTwoFactor(password, extra).then(function (e) {
        setBusy(false);
        if (e && e.step === "email_code") { setProof({ kind: "email_code", to: e.to }); setProofCode(""); setStep("proof"); return; }
        setEnrol(e); setStep("scan");
      }, function (x) {
        setBusy(false);
        if (x && x.code === "enrol_code_required") { setProof({ kind: "enrol_code" }); setStep("proof"); return; }
        // a session held for its second step proves the password again (contract 0100 §5a)
        if (x && x.code === "password_required") { setStep("password"); return; }
        setErr(x);
        if (x && (x.code === "enrol_code_invalid" || x.code === "email_code_invalid")) { setProofCode(""); return; }
        if (!p.needsPassword) setStep("failed");
      });
    }
    useEffect(function () { if (step === "start") begin(); }, []);
    function confirm(e) {
      if (e) e.preventDefault();
      if (busy) return;
      if (codeKind(code) !== "totp") { setErr({ message: T("Masukkan 6 angka dari aplikasi autentikator.") }); return; }
      setBusy(true);
      setErr(null);
      p.api.confirmTwoFactor(code).then(function (b) { setBusy(false); setResult(b); setStep("codes"); }, function (x) { setBusy(false); setCode(""); setErr(x); });
    }
    var id = p.idPrefix || "ap-enrol";
    var alert = err ? h(R.Alert, { tone: "bad", title: passkeyErrorText(err) }) : null;
    if (step === "choose" || step === "passkey") {
      return h("div", { className: "ap-twofactor" },
        h("p", { className: "ap-muted" }, T("Pilih langkah kedua: passkey di perangkat ini (sidik jari, wajah, atau PIN layar), atau kode dari aplikasi autentikator.")),
        alert,
        h(R.Field, { id: id + "-pkname", label: T("Nama passkey"), value: pkName, maxLength: 60, hint: T("Supaya kamu mengenalinya di Keamanan."),
          onChange: function (e) { setPkName(e.target.value); } }),
        h("div", { className: "ap-recovery-actions" },
          h(R.Button, { variant: "primary", loading: busy, disabled: busy, onClick: function () { beginPasskey(); } }, T("Buat passkey")),
          h(R.Button, { disabled: busy, onClick: function () { setVia("totp"); setErr(null); setStep("start"); beginTOTP(); } }, T("Pakai aplikasi autentikator"))),
        p.onCancel ? h("button", { type: "button", className: "ap-signin-owner", onClick: p.onCancel }, T("Kembali")) : null);
    }
    if (step === "password") {
      return h("form", { className: "ap-twofactor", onSubmit: function (e) { e.preventDefault(); if (!busy) begin(pw); }, noValidate: true },
        h("p", { className: "ap-muted" }, T("Masukkan kata sandimu untuk mulai.")), alert,
        h(R.Field, { id: id + "-pw", label: T("Kata sandi"), type: "password", value: pw, autoComplete: "current-password", autoFocus: true, required: true,
          onChange: function (e) { setPw(e.target.value); } }),
        h("div", { className: "ap-recovery-actions" },
          h(R.Button, { variant: "primary", type: "submit", loading: busy, disabled: busy || !pw }, T("Lanjut")),
          p.onCancel ? h(R.Button, { onClick: p.onCancel }, T("Batal")) : null));
    }
    if (step === "proof" && proof) {
      var mail = proof.kind === "email_code";
      return h("form", { className: "ap-twofactor", noValidate: true, onSubmit: function (e) {
        e.preventDefault();
        if (busy || !proofCode.trim()) return;
        var extra = {};
        extra[proof.kind] = proofCode.trim();
        begin(undefined, extra);
      } },
        h("p", { className: "ap-muted" }, mail ? "Kami mengirim kode 6 angka ke " + (proof.to || "emailmu") + ". Masukkan kode itu untuk mulai."
          : T("Verifikasi dua langkahmu baru direset. Masukkan kode aktivasi yang diberikan pemilik usaha atau operator.")),
        alert,
        h(R.Field, { id: id + "-proof", label: mail ? T("Kode dari email") : T("Kode aktivasi"), value: proofCode, autoFocus: true, required: true,
          inputMode: mail ? "numeric" : "text", autoComplete: "one-time-code", onChange: function (e) { setProofCode(e.target.value); } }),
        h("div", { className: "ap-recovery-actions" },
          h(R.Button, { variant: "primary", type: "submit", loading: busy, disabled: busy || !proofCode.trim() }, T("Lanjut")),
          mail ? h(R.Button, { onClick: function () { begin(); }, disabled: busy }, T("Kirim ulang")) : null,
          p.onCancel ? h(R.Button, { onClick: p.onCancel }, T("Batal")) : null));
    }
    if (step === "start") return h("div", { className: "ap-signin-wait", role: "status", "aria-busy": "true" }, h(R.Spinner, null));
    if (step === "failed") return h("div", { className: "ap-twofactor" }, alert, p.onCancel ? h(R.Button, { onClick: p.onCancel }, T("Kembali")) : null);
    if (step === "codes") {
      return h(RecoveryCodes, { codes: (result && result.recovery_codes) || [], email: p.email, idPrefix: id, toast: p.toast, onDone: function () { p.onDone(result); } });
    }
    return h("form", { className: "ap-twofactor", onSubmit: confirm, noValidate: true },
      h("ol", { className: "ap-enrol-steps" },
        h("li", null, T("Pasang aplikasi autentikator di HP-mu (misalnya aplikasi bawaan pengelola kata sandi, atau aplikasi autentikator lain).")),
        h("li", null, T("Pindai kode QR ini, atau ketik kuncinya.")),
        h("li", null, T("Masukkan 6 angka yang muncul."))),
      enrol && enrol.qr ? h("img", { className: "ap-enrol-qr", src: enrol.qr, width: 180, height: 180, alt: T("Kode QR untuk aplikasi autentikator") }) : null,
      enrol ? h("p", { className: "ap-enrol-secret" }, "Kunci: ", h("code", { "data-secret": enrol.secret }, secretGroups(enrol.secret))) : null,
      alert,
      h(R.Field, { id: id + "-code", label: T("Kode verifikasi"), value: code, inputMode: "numeric", autoComplete: "one-time-code", maxLength: 7, required: true,
        onChange: function (e) { setCode(e.target.value); } }),
      h("div", { className: "ap-recovery-actions" },
        h(R.Button, { variant: "primary", type: "submit", loading: busy, disabled: busy }, T("Aktifkan")),
        p.onCancel ? h(R.Button, { onClick: p.onCancel }, T("Batal")) : null));
  }

  /** Asks for a current TOTP code, then runs act(code). p.title, p.label, p.danger, p.act, p.onClose. */
  function CodeDialog(p) {
    var cs = useState(""), code = cs[0], setCode = cs[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    function go() {
      if (busy) return;
      if (codeKind(code) !== "totp") { setErr({ message: T("Masukkan 6 angka dari aplikasi autentikator.") }); return; }
      setBusy(true);
      setErr(null);
      p.act(code).then(function () { setBusy(false); }, function (x) { setBusy(false); setCode(""); setErr(x); });
    }
    return h(R.Dialog, { title: p.title, onClose: function () { if (!busy) p.onClose(); }, footer: [
      h(R.Button, { key: "c", onClick: p.onClose, disabled: busy }, T("Batal")),
      h(R.Button, { key: "g", variant: p.danger ? "danger" : "primary", onClick: go, loading: busy, disabled: busy }, p.label)] },
      err ? h(R.Alert, { tone: "bad", title: loginErrorText(err) }) : null,
      h(R.Field, { id: "ap-sec-dialog-code", label: T("Kode dari aplikasi autentikator"), value: code, inputMode: "numeric", autoComplete: "one-time-code", maxLength: 7,
        autoFocus: true, onChange: function (e) { setCode(e.target.value); } }));
  }

  function PasswordCard(p) {
    var cs = useState(""), cur = cs[0], setCur = cs[1];
    var ns = useState(""), next = ns[0], setNext = ns[1];
    var as = useState(""), again = as[0], setAgain = as[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var min = (p.sec.password && p.sec.password.min_length) || 12;
    function go(e) {
      e.preventDefault();
      if (busy) return;
      var why = passwordProblem(next, again, min);
      if (why) { setErr({ message: why }); return; }
      setBusy(true);
      setErr(null);
      p.api.changePassword(cur, next).then(function () {
        setBusy(false); setCur(""); setNext(""); setAgain("");
        p.toast("ok", T("Kata sandi diganti"), T("Sesi di perangkat lain sudah keluar."));
      }, function (x) { setBusy(false); setErr(x); });
    }
    if (!p.sec.password || !p.sec.password.can_change) {
      return h(R.Card, { title: T("Kata sandi"), className: "ap-security-card" },
        h("p", { className: "ap-muted" }, T("Akunmu masuk lewat penyedia akun organisasi, jadi tidak punya kata sandi di sini.")));
    }
    return h(R.Card, { title: T("Kata sandi"), className: "ap-security-card" },
      h("form", { className: "ap-security-form", onSubmit: go, noValidate: true },
        err ? h(R.Alert, { tone: "bad", title: loginErrorText(err) }) : null,
        h(R.Field, { id: "ap-sec-cur", label: T("Kata sandi sekarang"), type: "password", value: cur, autoComplete: "current-password", onChange: function (e) { setCur(e.target.value); } }),
        h(R.Field, { id: "ap-sec-new", label: T("Kata sandi baru"), type: "password", value: next, autoComplete: "new-password", hint: "Minimal " + min + " karakter.",
          onChange: function (e) { setNext(e.target.value); } }),
        h(R.Field, { id: "ap-sec-again", label: T("Ulangi kata sandi baru"), type: "password", value: again, autoComplete: "new-password", onChange: function (e) { setAgain(e.target.value); } }),
        h("div", null, h(R.Button, { variant: "primary", type: "submit", loading: busy, disabled: busy || !cur || !next }, T("Ganti kata sandi")))));
  }

  /** Asks for the current password (an account with one), then runs act(password). p.title, p.label, p.danger,
   *  p.needsPassword, p.act, p.onClose, p.children (the question). */
  function PasswordDialog(p) {
    var ps = useState(""), pw = ps[0], setPw = ps[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    function go() {
      if (busy || (p.needsPassword && !pw)) return;
      setBusy(true);
      setErr(null);
      p.act(pw).then(function () { setBusy(false); }, function (x) { setBusy(false); setErr(x); });
    }
    return h(R.Dialog, { title: p.title, onClose: function () { if (!busy) p.onClose(); }, footer: [
      h(R.Button, { key: "c", onClick: p.onClose, disabled: busy }, T("Batal")),
      h(R.Button, { key: "g", variant: p.danger ? "danger" : "primary", onClick: go, loading: busy, disabled: busy || (p.needsPassword && !pw) }, p.label)] },
      p.children,
      err ? h(R.Alert, { tone: "bad", title: passkeyErrorText(err) }) : null,
      p.needsPassword ? h(R.Field, { id: "ap-sec-dialog-pw", label: T("Kata sandi"), type: "password", value: pw, autoComplete: "current-password", autoFocus: true,
        onChange: function (e) { setPw(e.target.value); }, onKeyDown: function (e) { if (e.key === "Enter") go(); } }) : null);
  }

  /** Passkey: the account's passkeys, adding one (password first, then the browser) and removing one (contract 0127 §5). */
  function PasskeysCard(p) {
    var ls = useState({ loading: true, list: [], max: 20, error: null }), s = ls[0], set = ls[1];
    var as = useState(false), adding = as[0], setAdding = as[1];
    var ns = useState(passkeyDefaultName(global.navigator && global.navigator.userAgent)), name = ns[0], setName = ns[1];
    var ps = useState(""), pw = ps[0], setPw = ps[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var rs = useState(null), removing = rs[0], setRemoving = rs[1];
    var needsPassword = !!(p.sec.password && p.sec.password.can_change);
    var supported = passkeySupported();
    var hostOk = passkeyHostOk(p.sec.passkeys.rp_id, global.location && global.location.hostname);
    function load() {
      return p.api.passkeys().then(function (b) { set({ loading: false, list: (b && b.passkeys) || [], max: (b && b.max) || 20, error: null }); },
        function (e) { set({ loading: false, list: [], max: 20, error: e }); });
    }
    useEffect(function () { load(); }, []);
    function add(e) {
      if (e) e.preventDefault();
      if (busy || (needsPassword && !pw)) return;
      setBusy(true);
      setErr(null);
      p.api.passkeyRegisterOptions(needsPassword ? pw : undefined).then(function (o) {
        return createPasskey(o).then(function (cred) { return p.api.passkeyRegister(o.challenge_id, cred, name); });
      }).then(function (b) {
        setBusy(false); setAdding(false); setPw("");
        p.toast("ok", T("Passkey ditambahkan"), (b && b.passkey && b.passkey.name) || "");
        load(); if (p.onChange) p.onChange();
      }, function (x) { setBusy(false); setErr(x); if (x && x.code === "bad_login") setPw(""); });
    }
    var body;
    if (s.loading) body = h(R.Spinner, null);
    else if (s.error) body = h(R.Alert, { tone: "bad", title: T("Daftar passkey tidak bisa dimuat") }, loginErrorText(s.error));
    else if (!s.list.length) body = h("p", { className: "ap-muted" }, T("Belum ada passkey."));
    else body = h("ul", { className: "ap-sessions ap-passkeys", "aria-label": T("Passkey") }, s.list.map(function (pk) {
      return h("li", { key: pk.id, className: "ap-session" },
        h("div", { className: "ap-session-who" }, h("span", { className: "ap-session-dev" }, h("b", null, pk.name)),
          h("span", { className: "ap-muted" }, passkeyMetaText(pk))),
        h(R.Button, { size: "sm", "aria-label": T("Hapus passkey {name}", { name: pk.name }), onClick: function () { setRemoving(pk); } }, T("Hapus")));
    }));
    var form = adding ? h("form", { className: "ap-security-form", onSubmit: add, noValidate: true },
      err ? h(R.Alert, { tone: "bad", title: passkeyErrorText(err) }) : null,
      h(R.Field, { id: "ap-pk-name", label: T("Nama passkey"), value: name, maxLength: 60, hint: T("Misalnya nama HP atau laptopnya."), autoFocus: true,
        onChange: function (ev) { setName(ev.target.value); } }),
      needsPassword ? h(R.Field, { id: "ap-pk-pw", label: T("Kata sandi"), type: "password", value: pw, autoComplete: "current-password",
        onChange: function (ev) { setPw(ev.target.value); } }) : null,
      h("div", { className: "ap-recovery-actions" },
        h(R.Button, { variant: "primary", type: "submit", loading: busy, disabled: busy || (needsPassword && !pw) }, T("Buat passkey")),
        h(R.Button, { disabled: busy, onClick: function () { setAdding(false); setErr(null); setPw(""); } }, T("Batal")))) : null;
    var full = s.list.length >= s.max;
    return h(R.Card, { title: T("Passkey"), className: "ap-security-card", extra: s.list.length ? h("span", { className: "ap-security-title" }, h(R.Lozenge, { tone: "ok" }, T("{n} passkey", { n: s.list.length }))) : null },
      h("div", { className: "ap-twofactor" },
        h("p", { className: "ap-muted" }, T("Masuk tanpa kata sandi dengan sidik jari, wajah, atau PIN layar perangkatmu. Passkey juga dihitung sebagai verifikasi dua langkah.")),
        !p.sec.passkeys.available ? h(R.Alert, { tone: "info", title: T("Passkey belum bisa dipakai di server ini") },
          T("Alamat server belum memakai nama domain. Hubungi operator server.")) : null,
        p.sec.passkeys.available && !hostOk ? h(R.Alert, { tone: "info", title: T("Buka Rangka lewat {host} untuk memakai passkey", { host: p.sec.passkeys.rp_id }) },
          T("Passkey terikat ke alamat itu, jadi tidak bisa dibuat dari alamat yang sedang kamu buka.")) : null,
        p.sec.passkeys.available && hostOk && !supported ? h(R.Alert, { tone: "info", title: T("Browser ini belum mendukung passkey") },
          T("Buka halaman ini di browser terbaru di HP atau laptopmu untuk menambah passkey.")) : null,
        body, form,
        !adding && p.sec.passkeys.available && hostOk && supported ? h("div", { className: "ap-recovery-actions" },
          h(R.Button, { variant: s.list.length ? undefined : "primary", disabled: full, onClick: function () { setErr(null); setAdding(true); } }, T("Tambah passkey")),
          full ? h("span", { className: "ap-muted" }, T("Paling banyak {n} passkey.", { n: s.max })) : null) : null),
      removing ? h(PasswordDialog, { title: T("Hapus passkey {name}?", { name: removing.name }), label: T("Hapus"), danger: true, needsPassword: needsPassword,
        onClose: function () { setRemoving(null); },
        act: function (password) {
          return p.api.removePasskey(removing.id, password).then(function () {
            var n = removing.name;
            setRemoving(null); p.toast("ok", T("Passkey dihapus"), n); load(); if (p.onChange) p.onChange();
          });
        } }, h("p", { className: "ap-muted" }, T("Perangkat itu tidak bisa lagi dipakai untuk masuk, dan sesi yang dibukanya berakhir."))) : null);
  }

  /** Sesi aktif: every session of the account, ending one, the others, or all (contract 0114 §2). */
  function SessionsCard(p) {
    var ls = useState({ loading: true, list: [], error: null }), s = ls[0], set = ls[1];
    var bs = useState(""), busy = bs[0], setBusy = bs[1];
    function load() {
      return p.api.sessions().then(function (b) { set({ loading: false, list: (b && b.sessions) || [], error: null }); },
        function (e) { set({ loading: false, list: [], error: e }); });
    }
    useEffect(function () { load(); }, []);
    function end(si) {
      if (busy) return;
      setBusy(si.id);
      p.api.endSession(si.id).then(function () {
        setBusy("");
        if (si.current) { global.location.reload(); return; }
        p.toast("ok", T("Sesi diakhiri"), sessionDeviceText(si) + " harus masuk lagi.");
        load();
      }, function (e) { setBusy(""); p.toast("bad", T("Sesi tidak bisa diakhiri"), loginErrorText(e)); load(); });
    }
    function endOthers() {
      if (busy) return;
      setBusy("others");
      p.api.endOtherSessions().then(function (b) {
        setBusy("");
        p.toast("ok", (b && b.ended) ? b.ended + " sesi lain diakhiri" : T("Tidak ada sesi lain"), T("Perangkat ini tetap masuk."));
        load();
      }, function (e) { setBusy(""); p.toast("bad", T("Sesi tidak bisa diakhiri"), loginErrorText(e)); });
    }
    var now = new Date(), many = sessionsManyOrgs(s.list);
    var others = s.list.filter(function (si) { return !si.current; }).length;
    var body;
    if (s.loading) body = h(R.Spinner, null);
    else if (s.error) body = h(R.Alert, { tone: "bad", title: T("Daftar sesi tidak bisa dimuat") }, loginErrorText(s.error));
    else body = h("ul", { className: "ap-sessions", "aria-label": T("Sesi aktif") }, s.list.map(function (si) {
      var dev = sessionDeviceText(si);
      return h("li", { key: si.id, className: "ap-session", "data-session": si.id },
        h("div", { className: "ap-session-who" },
          h("span", { className: "ap-session-dev" }, h("b", null, dev),
            si.current ? h(R.Lozenge, { tone: "ok" }, T("Perangkat ini")) : null,
            si.pending ? h(R.Lozenge, { tone: "warn" }, T("Menunggu kode")) : null),
          h("span", { className: "ap-muted" }, sessionMetaText(si, now, many))),
        h(R.Button, { size: "sm", variant: si.current ? "default" : "quiet", loading: busy === si.id, disabled: !!busy,
          "aria-label": (si.current ? "Keluar dari " : "Akhiri sesi ") + dev, onClick: function () { end(si); } }, si.current ? T("Keluar") : T("Akhiri")));
    }));
    return h(R.Card, { title: T("Sesi aktif"), className: "ap-security-card" },
      h("p", { className: "ap-muted" }, "Tempat akunmu sedang masuk. Akhiri sesi yang tidak kamu kenal, misalnya HP yang hilang; perangkat itu harus masuk lagi dengan kata sandi."),
      body,
      h("div", { className: "ap-recovery-actions" },
        h(R.Button, { onClick: endOthers, loading: busy === "others", disabled: !!busy || !others }, T("Akhiri semua sesi lain")),
        h(R.Button, { variant: "quiet", disabled: !!busy, onClick: function () {
          p.api.signOutEverywhere().then(function () { global.location.reload(); }, function (e) { p.toast("bad", T("Tidak bisa keluar"), loginErrorText(e)); });
        } }, T("Keluar dari semua perangkat"))),
      h("p", { className: "ap-muted" }, T("Keluar dari semua perangkat juga mengakhiri sesi ini dan melupakan browser yang sudah dikenal. Token API yang sudah dibuat tetap berlaku.")));
  }

  function roleName(meta, role) {
    if (role === "owner") return T("Pemilik");
    var d = ((meta && meta.roles) || {})[role], l = d && d.label;
    if (l && typeof l === "object") l = RA.L ? RA.L(l) : l.id || l.en;
    return l || role;
  }

  /** Jaringan yang diizinkan: the owner limits roles to addresses (contract 0114 §5.1). */
  function NetworkCard(p) {
    var vs = useState({ loading: true, view: null, error: null }), s = vs[0], set = vs[1];
    var ds = useState({}), draft = ds[0], setDraft = ds[1];
    var as = useState(""), adding = as[0], setAdding = as[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    function show(v) { set({ loading: false, view: v, error: null }); setDraft(allowlistDraft(v)); }
    useEffect(function () {
      p.api.ipAllowlist().then(show, function (e) { set({ loading: false, view: null, error: e }); });
    }, []);
    if (s.error && s.error.status === 403) return null;
    var roles = ["owner"].concat(Object.keys((p.meta && p.meta.roles) || {}).filter(function (r) { return r !== "owner"; }).sort());
    var limited = Object.keys(draft).sort(function (a, b) { return roles.indexOf(a) - roles.indexOf(b); });
    var free = roles.filter(function (r) { return !(r in draft); });
    function save(e) {
      if (e) e.preventDefault();
      if (busy) return;
      setBusy(true);
      setErr(null);
      p.api.setIPAllowlist(allowlistBody(draft)).then(function (v) {
        setBusy(false); show(v);
        p.toast("ok", T("Jaringan yang diizinkan disimpan"), T("Berlaku sekarang untuk semua sesi."));
      }, function (x) { setBusy(false); setErr(x); });
    }
    var body;
    if (s.loading) body = h(R.Spinner, null);
    else if (s.error) body = h(R.Alert, { tone: "bad", title: T("Daftar tidak bisa dimuat") }, allowlistErrorText(s.error));
    else body = h("form", { className: "ap-security-form ap-network-form", onSubmit: save, noValidate: true },
      h("p", { className: "ap-muted" }, "Alamatmu sekarang: ", h("code", { "data-address": s.view.address }, s.view.address || T("tidak diketahui"))),
      err ? h(R.Alert, { tone: "bad", title: allowlistErrorText(err) }) : null,
      limited.length ? null : h("p", { className: "ap-muted" }, T("Belum ada batasan: semua peran bisa dipakai dari mana saja.")),
      limited.map(function (r) {
        return h("div", { key: r, className: "ap-network-role" },
          h(R.Textarea, { id: "ap-net-" + r, label: roleName(p.meta, r), rows: 3, value: draft[r], spellCheck: false,
            hint: T("Satu alamat atau rentang per baris, misalnya 203.0.113.7 atau 10.0.0.0/8."),
            onChange: function (ev) { var v = ev.target.value; setDraft(function (d) { var n = Object.assign({}, d); n[r] = v; return n; }); } }),
          h(R.Button, { size: "sm", variant: "quiet", "aria-label": "Hapus batasan " + roleName(p.meta, r),
            onClick: function () { setDraft(function (d) { var n = Object.assign({}, d); delete n[r]; return n; }); } }, T("Hapus batasan")));
      }),
      free.length ? h("div", { className: "ap-network-add" },
        h(R.NativeSelect, { id: "ap-net-add", label: T("Batasi peran"), value: adding, onChange: function (ev) { setAdding(ev.target.value); },
          options: [{ value: "", label: T("Pilih peran") }].concat(free.map(function (r) { return { value: r, label: roleName(p.meta, r) }; })) }),
        h(R.Button, { disabled: !adding, onClick: function () {
          if (!adding) return;
          var r = adding;
          setDraft(function (d) { var n = Object.assign({}, d); n[r] = r === "owner" && s.view.address ? s.view.address : ""; return n; });
          setAdding("");
        } }, T("Tambah"))) : null,
      h("div", null, h(R.Button, { variant: "primary", type: "submit", loading: busy, disabled: busy }, T("Simpan"))));
    return h(R.Card, { title: T("Jaringan yang diizinkan"), className: "ap-security-card" },
      h("p", { className: "ap-muted" }, T("Batasi peran tertentu supaya hanya bisa dipakai dari jaringan kantor. Orang dengan peran itu ditolak dari alamat lain, termasuk lewat token API. Peran tanpa batasan bisa dipakai dari mana saja.")),
      body);
  }

  /** #/pengaturan/keamanan */
  function SecurityPage() {
    var ctx = React.useContext(RA.Ctx), api = ctx.api;
    var ls = useState({ loading: true, data: null, error: null }), s = ls[0], set = ls[1];
    var ms = useState(""), mode = ms[0], setMode = ms[1]; // "", "enrol", "off", "codes"
    var ns = useState(null), newCodes = ns[0], setNewCodes = ns[1];
    function load() {
      return api.security().then(function (d) { set({ loading: false, data: d, error: null }); }, function (e) { set({ loading: false, data: null, error: e }); });
    }
    useEffect(function () { if (!(ctx.me && ctx.me.impersonation)) load(); }, []);
    var me = ctx.me || {};
    var head = h(R.PageHeader, { title: T("Keamanan"), subTitle: T("Cara kamu masuk ke Rangka") });
    function page(children) { return h(React.Fragment, null, head, h("div", { className: "rk-shell-content ap-security" }, children)); }
    // contract 0152 §4.3: the member's account security stays theirs while someone views as them
    if (me.impersonation) return page(h(R.Alert, { tone: "info", title: T("Keamanan akun hanya bisa dibuka oleh pemiliknya") }, T("Kamu sedang melihat sebagai anggota lain.")));
    if (s.loading) return page(h(R.Spinner, null));
    if (s.error) return page(h(R.Alert, { tone: "bad", title: T("Tidak bisa memuat pengaturan keamanan") }, loginErrorText(s.error)));
    var sec = s.data || {}, tf = sec.two_factor || {}, lab = twoFactorLabel(tf);
    var body;
    if (mode === "enrol") {
      body = h(TwoFactorEnrol, { api: api, needsPassword: true, email: me.email, idPrefix: "ap-sec-enrol", toast: ctx.toast,
        onCancel: function () { setMode(""); }, onDone: function () { setMode(""); ctx.toast("ok", T("Verifikasi dua langkah aktif")); load(); } });
    } else if (newCodes) {
      body = h(RecoveryCodes, { codes: newCodes, email: me.email, idPrefix: "ap-sec-codes", toast: ctx.toast, onDone: function () { setNewCodes(null); load(); } });
    } else {
      body = h(React.Fragment, null,
        h("p", { className: "ap-muted" }, tf.enabled ? T("Setiap kali masuk dengan kata sandi, Rangka juga meminta kode dari aplikasi autentikator di HP-mu.")
          : tf.passkey ? T("Setiap kali masuk dengan kata sandi, Rangka juga meminta passkey-mu. Kamu juga bisa menambah kode dari aplikasi autentikator sebagai cadangan.")
          : tf.required ? "Peranmu wajib memakai verifikasi dua langkah. Aktifkan sekarang; kalau belum, Rangka memintanya waktu kamu masuk lagi."
          : T("Tambahkan kode dari HP-mu setiap kali masuk dengan kata sandi, supaya akunmu tetap aman walau kata sandinya bocor.")),
        tf.enabled ? h("p", { className: "ap-muted" }, "Sisa kode pemulihan: " + (tf.recovery_left || 0) + " dari 10.") : null,
        tf.available === false ? null : h("div", { className: "ap-recovery-actions" },
          !tf.enabled ? h(R.Button, { variant: "primary", onClick: function () { setMode("enrol"); } }, T("Aktifkan")) : null,
          tf.enabled ? h(R.Button, { onClick: function () { setMode("codes"); } }, T("Buat kode pemulihan baru")) : null,
          tf.enabled && !tf.required ? h(R.Button, { variant: "danger", onClick: function () { setMode("off"); } }, T("Matikan")) : null));
    }
    return page([
      h(R.Card, { key: "tf", title: T("Verifikasi dua langkah"), className: "ap-security-card", extra: h("span", { className: "ap-security-title" }, h(R.Lozenge, { tone: lab.tone }, lab.text)) },
        h("div", { className: "ap-twofactor" }, body)),
      sec.passkeys && sec.passkeys.on ? h(PasskeysCard, { key: "passkeys", api: api, sec: sec, toast: ctx.toast, onChange: load }) : null,
      h(PasswordCard, { key: "pw", api: api, sec: sec, toast: ctx.toast }),
      h(SessionsCard, { key: "sessions", api: api, toast: ctx.toast }),
      RA.MyImpersonationsCard && api.myImpersonations ? h(RA.MyImpersonationsCard, { key: "imp", api: api }) : null,
      sec.network && sec.network.restricted ? h(R.Alert, { key: "net", tone: "info", title: T("Peranmu dibatasi ke jaringan tertentu") },
        "Pemilik usaha mengizinkan peranmu hanya dari alamat tertentu. Alamatmu sekarang: " + (sec.network.address || T("tidak diketahui")) + ".") : null,
      (me.roles || []).indexOf("owner") >= 0 && api.ipAllowlist ? h(NetworkCard, { key: "network", api: api, meta: ctx.meta, toast: ctx.toast }) : null,
      mode === "off" ? h(CodeDialog, { key: "off", title: T("Matikan verifikasi dua langkah?"), label: T("Matikan"), danger: true, onClose: function () { setMode(""); },
        act: function (code) { return api.disableTwoFactor(code).then(function () { setMode(""); ctx.toast("ok", T("Verifikasi dua langkah dimatikan")); load(); }); } }) : null,
      mode === "codes" ? h(CodeDialog, { key: "codes", title: T("Buat kode pemulihan baru?"), label: T("Buat kode baru"), onClose: function () { setMode(""); },
        act: function (code) { return api.renewRecoveryCodes(code).then(function (b) { setMode(""); setNewCodes((b && b.recovery_codes) || []); }); } }) : null]);
  }

  RA.PasskeySignInButton = PasskeySignInButton;
  RA.TwoFactorStep = TwoFactorStep;
  RA.TwoFactorEnrol = TwoFactorEnrol;
  RA.SecurityPage = SecurityPage;
})(typeof window !== "undefined" ? window : this);
