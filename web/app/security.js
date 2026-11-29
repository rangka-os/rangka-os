/* Rangka end-user app: two-factor sign-in (contract 0100) and Pengaturan → Keamanan (contracts 0099, 0100).
 *
 * RangkaApp.TwoFactorStep: the second step of a password sign-in (POST /auth/two-factor/verify), a 6-digit code from
 * the authenticator app or one recovery code. RangkaApp.TwoFactorEnrol: turn two-factor on (POST /auth/two-factor/enrol,
 * the kernel's QR code and the secret to type by hand, the first code to POST /auth/two-factor/confirm, then the 10
 * recovery codes, shown once). The sign-in form uses both when POST /auth/login answers {step}; the enrolment from a
 * full session asks for the current password first.
 *
 * RangkaApp.SecurityPage #/pengaturan/keamanan, for everyone signed in with a browser: two-factor state, turning it on
 * or off, new recovery codes, and the password change (POST /api/v1/me/password).
 *
 * Before a first enrolment from a pending session the kernel may ask for proof (contract 0100 §3): the enrolment code an
 * owner handed over after a reset (403 enrol_code_required), or a code it mailed (202 {step: "email_code"}).
 *
 * Pure helpers (test/security.test.js): secretGroups, normaliseCode, codeKind, signInStep, secondStepOf, nextExpired, recoveryText,
 * twoFactorLabel, loginErrorText, passwordProblem.
 */
(function (global) {
  "use strict";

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
    if (!tf || tf.available === false) return { text: "Tidak dipakai di usaha ini", tone: "default" };
    if (tf.enabled) return { text: "Aktif", tone: "ok" };
    if (tf.required) return { text: "Wajib, belum aktif", tone: "bad" };
    return { text: "Belum aktif", tone: "default" };
  }

  /** The message to show for a failed sign-in or code. */
  function loginErrorText(e) {
    if (!e) return "";
    if (e.status === 0) return "Tidak bisa terhubung ke server. Coba lagi.";
    if (e.status === 401 && e.code === "bad_login") return "Email atau kata sandi salah";
    return e.message || "Permintaan gagal. Coba lagi.";
  }

  /** The first problem with a new password before it is sent ("" when none): length, and the two copies equal. */
  function passwordProblem(pw, again, min) {
    min = min || 12;
    if (Array.from(String(pw || "")).length < min) return "Kata sandi minimal " + min + " karakter.";
    if (again !== undefined && pw !== again) return "Kedua kata sandi tidak sama.";
    return "";
  }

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

  /** The second step of a sign-in. p.api, p.idPrefix, p.onDone(body), p.onRestart (back to the password). */
  function TwoFactorStep(p) {
    var cs = useState(""), code = cs[0], setCode = cs[1];
    var rs = useState(false), recovery = rs[0], setRecovery = rs[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var expired = err && err.code === "two_factor_expired";
    function go(e) {
      if (e) e.preventDefault();
      if (busy || !codeKind(code)) { setErr({ message: recovery ? "Kode pemulihan 16 huruf dan angka." : "Kode 6 angka dari aplikasi autentikator." }); return; }
      setBusy(true);
      setErr(null);
      p.api.verifyTwoFactor(code).then(function (b) { setBusy(false); p.onDone(b); }, function (x) { setBusy(false); setCode(""); setErr(x); });
    }
    var id = p.idPrefix + "-otp";
    return h("form", { className: "ap-signin-form ap-twofactor", onSubmit: go, noValidate: true },
      h("p", { className: "ap-muted" }, recovery ? "Masukkan salah satu kode pemulihan yang kamu simpan waktu mengaktifkan verifikasi dua langkah."
        : "Buka aplikasi autentikator di HP-mu dan masukkan 6 angka untuk Rangka."),
      err ? h(R.Alert, { tone: "bad", title: loginErrorText(err) }) : null,
      expired ? h(R.Button, { variant: "primary", size: "lg", onClick: p.onRestart }, "Masuk lagi") : h(React.Fragment, null,
        h(R.Field, { id: id, label: recovery ? "Kode pemulihan" : "Kode verifikasi", value: code, autoFocus: true, required: true,
          inputMode: recovery ? "text" : "numeric", autoComplete: "one-time-code", maxLength: recovery ? 24 : 7,
          onChange: function (e) { setCode(e.target.value); } }),
        h(R.Button, { variant: "primary", type: "submit", size: "lg", loading: busy, disabled: busy }, "Lanjut"),
        h("button", { type: "button", className: "ap-signin-owner", onClick: function () { setRecovery(!recovery); setCode(""); setErr(null); } },
          recovery ? "Pakai kode dari aplikasi" : "Pakai kode pemulihan"),
        p.onRestart ? h("button", { type: "button", className: "ap-signin-owner", onClick: p.onRestart }, "Kembali") : null));
  }

  /** The recovery codes, shown once: copy, download, and a confirm that they are kept. p.codes, p.email, p.onDone. */
  function RecoveryCodes(p) {
    var ks = useState(false), kept = ks[0], setKept = ks[1];
    var text = recoveryText(p.codes, p.email);
    function copy() {
      var c = global.navigator && global.navigator.clipboard;
      if (c && c.writeText) c.writeText(text).then(function () { if (p.toast) p.toast("ok", "Kode pemulihan disalin"); }, function () {});
    }
    var href = "data:text/plain;charset=utf-8," + encodeURIComponent(text);
    return h("div", { className: "ap-twofactor ap-recovery" },
      h(R.Alert, { tone: "warn", title: "Simpan kode pemulihan ini" },
        "Kalau HP-mu hilang, satu kode ini bisa dipakai sekali untuk masuk. Kode tidak akan ditampilkan lagi."),
      h("ol", { className: "ap-recovery-codes", "aria-label": "Kode pemulihan" }, (p.codes || []).map(function (c) { return h("li", { key: c }, h("code", null, c)); })),
      h("div", { className: "ap-recovery-actions" },
        h(R.Button, { onClick: copy }, "Salin"),
        h("a", { className: "rk-btn", href: href, download: "kode-pemulihan-rangka.txt" }, "Unduh")),
      h(R.Checkbox, { id: (p.idPrefix || "ap") + "-kept", label: "Saya sudah menyimpan kode ini", checked: kept, onChange: function (e) { setKept(!!(e && e.target ? e.target.checked : e)); } }),
      h(R.Button, { variant: "primary", size: "lg", disabled: !kept, onClick: function () { p.onDone(); } }, "Selesai"));
  }

  /**
   * Turning two-factor on. p.api; p.needsPassword (from a full session: the current password first); p.email;
   * p.idPrefix; p.onDone(body) after the codes are kept (body: the confirm answer, {user} when it signed in);
   * p.onCancel; p.toast.
   */
  function TwoFactorEnrol(p) {
    var ss = useState(p.needsPassword ? "password" : "start"), step = ss[0], setStep = ss[1]; // + "proof"
    var prs = useState(null), proof = prs[0], setProof = prs[1]; // {kind: "enrol_code" | "email_code", to}
    var pcs = useState(""), proofCode = pcs[0], setProofCode = pcs[1];
    var es = useState(null), enrol = es[0], setEnrol = es[1];
    var ps = useState(""), pw = ps[0], setPw = ps[1];
    var cs = useState(""), code = cs[0], setCode = cs[1];
    var rs = useState(null), result = rs[0], setResult = rs[1];
    var ers = useState(null), err = ers[0], setErr = ers[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    function begin(password, extra) {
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
      if (codeKind(code) !== "totp") { setErr({ message: "Masukkan 6 angka dari aplikasi autentikator." }); return; }
      setBusy(true);
      setErr(null);
      p.api.confirmTwoFactor(code).then(function (b) { setBusy(false); setResult(b); setStep("codes"); }, function (x) { setBusy(false); setCode(""); setErr(x); });
    }
    var id = p.idPrefix || "ap-enrol";
    var alert = err ? h(R.Alert, { tone: "bad", title: loginErrorText(err) }) : null;
    if (step === "password") {
      return h("form", { className: "ap-twofactor", onSubmit: function (e) { e.preventDefault(); if (!busy) begin(pw); }, noValidate: true },
        h("p", { className: "ap-muted" }, "Masukkan kata sandimu untuk mulai."), alert,
        h(R.Field, { id: id + "-pw", label: "Kata sandi", type: "password", value: pw, autoComplete: "current-password", autoFocus: true, required: true,
          onChange: function (e) { setPw(e.target.value); } }),
        h("div", { className: "ap-recovery-actions" },
          h(R.Button, { variant: "primary", type: "submit", loading: busy, disabled: busy || !pw }, "Lanjut"),
          p.onCancel ? h(R.Button, { onClick: p.onCancel }, "Batal") : null));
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
          : "Verifikasi dua langkahmu baru direset. Masukkan kode aktivasi yang diberikan pemilik usaha atau operator."),
        alert,
        h(R.Field, { id: id + "-proof", label: mail ? "Kode dari email" : "Kode aktivasi", value: proofCode, autoFocus: true, required: true,
          inputMode: mail ? "numeric" : "text", autoComplete: "one-time-code", onChange: function (e) { setProofCode(e.target.value); } }),
        h("div", { className: "ap-recovery-actions" },
          h(R.Button, { variant: "primary", type: "submit", loading: busy, disabled: busy || !proofCode.trim() }, "Lanjut"),
          mail ? h(R.Button, { onClick: function () { begin(); }, disabled: busy }, "Kirim ulang") : null,
          p.onCancel ? h(R.Button, { onClick: p.onCancel }, "Batal") : null));
    }
    if (step === "start") return h("div", { className: "ap-signin-wait", role: "status", "aria-busy": "true" }, h(R.Spinner, null));
    if (step === "failed") return h("div", { className: "ap-twofactor" }, alert, p.onCancel ? h(R.Button, { onClick: p.onCancel }, "Kembali") : null);
    if (step === "codes") {
      return h(RecoveryCodes, { codes: (result && result.recovery_codes) || [], email: p.email, idPrefix: id, toast: p.toast, onDone: function () { p.onDone(result); } });
    }
    return h("form", { className: "ap-twofactor", onSubmit: confirm, noValidate: true },
      h("ol", { className: "ap-enrol-steps" },
        h("li", null, "Pasang aplikasi autentikator di HP-mu (misalnya aplikasi bawaan pengelola kata sandi, atau aplikasi autentikator lain)."),
        h("li", null, "Pindai kode QR ini, atau ketik kuncinya."),
        h("li", null, "Masukkan 6 angka yang muncul.")),
      enrol && enrol.qr ? h("img", { className: "ap-enrol-qr", src: enrol.qr, width: 180, height: 180, alt: "Kode QR untuk aplikasi autentikator" }) : null,
      enrol ? h("p", { className: "ap-enrol-secret" }, "Kunci: ", h("code", { "data-secret": enrol.secret }, secretGroups(enrol.secret))) : null,
      alert,
      h(R.Field, { id: id + "-code", label: "Kode verifikasi", value: code, inputMode: "numeric", autoComplete: "one-time-code", maxLength: 7, required: true,
        onChange: function (e) { setCode(e.target.value); } }),
      h("div", { className: "ap-recovery-actions" },
        h(R.Button, { variant: "primary", type: "submit", loading: busy, disabled: busy }, "Aktifkan"),
        p.onCancel ? h(R.Button, { onClick: p.onCancel }, "Batal") : null));
  }

  /** Asks for a current TOTP code, then runs act(code). p.title, p.label, p.danger, p.act, p.onClose. */
  function CodeDialog(p) {
    var cs = useState(""), code = cs[0], setCode = cs[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    function go() {
      if (busy) return;
      if (codeKind(code) !== "totp") { setErr({ message: "Masukkan 6 angka dari aplikasi autentikator." }); return; }
      setBusy(true);
      setErr(null);
      p.act(code).then(function () { setBusy(false); }, function (x) { setBusy(false); setCode(""); setErr(x); });
    }
    return h(R.Dialog, { title: p.title, onClose: function () { if (!busy) p.onClose(); }, footer: [
      h(R.Button, { key: "c", onClick: p.onClose, disabled: busy }, "Batal"),
      h(R.Button, { key: "g", variant: p.danger ? "danger" : "primary", onClick: go, loading: busy, disabled: busy }, p.label)] },
      err ? h(R.Alert, { tone: "bad", title: loginErrorText(err) }) : null,
      h(R.Field, { id: "ap-sec-dialog-code", label: "Kode dari aplikasi autentikator", value: code, inputMode: "numeric", autoComplete: "one-time-code", maxLength: 7,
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
        p.toast("ok", "Kata sandi diganti", "Sesi di perangkat lain sudah keluar.");
      }, function (x) { setBusy(false); setErr(x); });
    }
    if (!p.sec.password || !p.sec.password.can_change) {
      return h(R.Card, { title: "Kata sandi", className: "ap-security-card" },
        h("p", { className: "ap-muted" }, "Akunmu masuk lewat penyedia akun organisasi, jadi tidak punya kata sandi di sini."));
    }
    return h(R.Card, { title: "Kata sandi", className: "ap-security-card" },
      h("form", { className: "ap-security-form", onSubmit: go, noValidate: true },
        err ? h(R.Alert, { tone: "bad", title: loginErrorText(err) }) : null,
        h(R.Field, { id: "ap-sec-cur", label: "Kata sandi sekarang", type: "password", value: cur, autoComplete: "current-password", onChange: function (e) { setCur(e.target.value); } }),
        h(R.Field, { id: "ap-sec-new", label: "Kata sandi baru", type: "password", value: next, autoComplete: "new-password", hint: "Minimal " + min + " karakter.",
          onChange: function (e) { setNext(e.target.value); } }),
        h(R.Field, { id: "ap-sec-again", label: "Ulangi kata sandi baru", type: "password", value: again, autoComplete: "new-password", onChange: function (e) { setAgain(e.target.value); } }),
        h("div", null, h(R.Button, { variant: "primary", type: "submit", loading: busy, disabled: busy || !cur || !next }, "Ganti kata sandi"))));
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
    useEffect(function () { load(); }, []);
    var me = ctx.me || {};
    var head = h(R.PageHeader, { title: "Keamanan", subTitle: "Cara kamu masuk ke Rangka" });
    function page(children) { return h(React.Fragment, null, head, h("div", { className: "rk-shell-content ap-security" }, children)); }
    if (s.loading) return page(h(R.Spinner, null));
    if (s.error) return page(h(R.Alert, { tone: "bad", title: "Tidak bisa memuat pengaturan keamanan" }, loginErrorText(s.error)));
    var sec = s.data || {}, tf = sec.two_factor || {}, lab = twoFactorLabel(tf);
    var body;
    if (mode === "enrol") {
      body = h(TwoFactorEnrol, { api: api, needsPassword: true, email: me.email, idPrefix: "ap-sec-enrol", toast: ctx.toast,
        onCancel: function () { setMode(""); }, onDone: function () { setMode(""); ctx.toast("ok", "Verifikasi dua langkah aktif"); load(); } });
    } else if (newCodes) {
      body = h(RecoveryCodes, { codes: newCodes, email: me.email, idPrefix: "ap-sec-codes", toast: ctx.toast, onDone: function () { setNewCodes(null); load(); } });
    } else {
      body = h(React.Fragment, null,
        h("p", { className: "ap-muted" }, tf.enabled ? "Setiap kali masuk dengan kata sandi, Rangka juga meminta kode dari aplikasi autentikator di HP-mu."
          : tf.required ? "Peranmu wajib memakai verifikasi dua langkah. Aktifkan sekarang; kalau belum, Rangka memintanya waktu kamu masuk lagi."
          : "Tambahkan kode dari HP-mu setiap kali masuk dengan kata sandi, supaya akunmu tetap aman walau kata sandinya bocor."),
        tf.enabled ? h("p", { className: "ap-muted" }, "Sisa kode pemulihan: " + (tf.recovery_left || 0) + " dari 10.") : null,
        tf.available === false ? null : h("div", { className: "ap-recovery-actions" },
          !tf.enabled ? h(R.Button, { variant: "primary", onClick: function () { setMode("enrol"); } }, "Aktifkan") : null,
          tf.enabled ? h(R.Button, { onClick: function () { setMode("codes"); } }, "Buat kode pemulihan baru") : null,
          tf.enabled && !tf.required ? h(R.Button, { variant: "danger", onClick: function () { setMode("off"); } }, "Matikan") : null));
    }
    return page([
      h(R.Card, { key: "tf", title: "Verifikasi dua langkah", className: "ap-security-card", extra: h("span", { className: "ap-security-title" }, h(R.Lozenge, { tone: lab.tone }, lab.text)) },
        h("div", { className: "ap-twofactor" }, body)),
      h(PasswordCard, { key: "pw", api: api, sec: sec, toast: ctx.toast }),
      h(R.Card, { key: "out", title: "Perangkat", className: "ap-security-card" },
        h("p", { className: "ap-muted" }, "Keluar dari semua perangkat, termasuk yang ini. Browser yang sudah dikenal juga dilupakan. Token API yang sudah dibuat tetap berlaku."),
        h("div", null, h(R.Button, { onClick: function () {
          api.signOutEverywhere().then(function () { global.location.reload(); }, function (e) { ctx.toast("bad", "Tidak bisa keluar", loginErrorText(e)); });
        } }, "Keluar dari semua perangkat"))),
      mode === "off" ? h(CodeDialog, { key: "off", title: "Matikan verifikasi dua langkah?", label: "Matikan", danger: true, onClose: function () { setMode(""); },
        act: function (code) { return api.disableTwoFactor(code).then(function () { setMode(""); ctx.toast("ok", "Verifikasi dua langkah dimatikan"); load(); }); } }) : null,
      mode === "codes" ? h(CodeDialog, { key: "codes", title: "Buat kode pemulihan baru?", label: "Buat kode baru", onClose: function () { setMode(""); },
        act: function (code) { return api.renewRecoveryCodes(code).then(function (b) { setMode(""); setNewCodes((b && b.recovery_codes) || []); }); } }) : null]);
  }

  RA.TwoFactorStep = TwoFactorStep;
  RA.TwoFactorEnrol = TwoFactorEnrol;
  RA.SecurityPage = SecurityPage;
})(typeof window !== "undefined" ? window : this);
