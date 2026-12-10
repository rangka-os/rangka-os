// The visitor block of an open page (contract 0109 §2): the name, phone and email the page declares. phone() follows the
// kernel's portalPhone so a number is checked here the way it is kept there; the server still has the last word.
(function (root) {
  "use strict";
  var KEYS = ["name", "phone", "email"];
  var NAME_MIN = 2, NAME_MAX = 60, EMAIL_MAX = 254;
  var LABEL = { name: "Nama", phone: "Nomor telepon", email: "Email" };
  var HINT = { name: "2 sampai 60 huruf", phone: "Contoh: 0812 3456 7890", email: "Contoh: nama@email.com" };
  var BAD = { name: "Nama 2 sampai 60 huruf.", phone: "Nomor telepon tidak valid. Contoh: 0812 3456 7890.", email: "Alamat email tidak valid." };
  var NOUN = { name: "nama", phone: "nomor telepon", email: "email" };

  function phone(s) {
    s = String(s == null ? "" : s).replace(/[ \-.()]/g, "");
    if (s.slice(0, 2) === "00") s = "+" + s.slice(2); // the international prefix
    if (s.charAt(0) === "+") { /* kept */ }
    else if (s.charAt(0) === "0") s = "+62" + s.slice(1);
    else if (s.slice(0, 2) === "62") s = "+" + s;
    else return { value: "", ok: false };
    if (s.slice(0, 4) === "+620") s = "+62" + s.slice(4); // "+62 0812…": one trunk 0 dropped
    if (!/^\+[1-9][0-9]{7,14}$/.test(s)) return { value: "", ok: false };
    return { value: s, ok: true };
  }
  function name(s) {
    s = String(s == null ? "" : s).trim();
    var n = Array.from(s).length;
    if (/[\u0000-\u001f\u007f-\u009f]/.test(s) || n < NAME_MIN || n > NAME_MAX) return { value: "", ok: false };
    return { value: s, ok: true };
  }
  function email(s) {
    s = String(s == null ? "" : s).trim().toLowerCase();
    var at = s.indexOf("@");
    if (s.length > EMAIL_MAX || at < 1 || at !== s.lastIndexOf("@")) return { value: "", ok: false };
    var domain = s.slice(at + 1);
    if (domain.indexOf(".") < 0 || domain.charAt(0) === "." || domain.charAt(domain.length - 1) === "." || /[\s\u0000-\u001f\u007f-\u009f]/.test(s)) return { value: "", ok: false };
    return { value: s, ok: true };
  }
  var CHECK = { name: name, phone: phone, email: email };

  function storeKey(org, page) { return "rk.visitor." + org + "/" + page; }
  function load(org, page) {
    try { var v = JSON.parse(localStorage.getItem(storeKey(org, page)) || "null"); return v && typeof v === "object" ? v : {}; } catch (e) { return {}; }
  }
  function save(org, page, v) { try { localStorage.setItem(storeKey(org, page), JSON.stringify(v)); } catch (e) { /* private mode */ } }

  // an error body about a visitor key -> {key, message}, else null
  function errorOf(json) {
    var e = json && json.error;
    if (!e || typeof e.code !== "string") return null;
    if (e.code === "visitor_required" || /^visitor_(name|phone|email)$/.test(e.code)) {
      var key = e.key || e.code.replace(/^visitor_/, "");
      if (KEYS.indexOf(key) < 0) return null;
      return { key: key, message: e.message || BAD[key] };
    }
    return null;
  }

  // the mark beside a field that holds personal data (contract 0129 §3)
  function personalTag() {
    var t = document.createElement("span");
    t.className = "tag info personal";
    t.textContent = "Data pribadi";
    return t;
  }

  // spec: {name: {required, personal}, …} from /data; saved: {name, phone, email}; onInput(key, value).
  // The element answers values() (what to post as `visitor`), problems() (shows and returns the first bad key or ""),
  // setError(key, msg) and clearErrors().
  function block(spec, saved, onInput) {
    saved = saved || {};
    var wrap = document.createElement("div");
    wrap.className = "visitor";
    var fields = {};
    var uid = "v" + Math.floor(Math.random() * 1e9).toString(36);
    KEYS.forEach(function (key) {
      if (!spec || !spec[key]) return;
      var required = !!spec[key].required;
      var f = document.createElement("div");
      f.className = "field";
      var id = uid + "-" + key;
      var label = document.createElement("label");
      label.className = "field-label";
      label.htmlFor = id;
      label.textContent = LABEL[key] + (required ? "" : " (boleh kosong)");
      if (required) { var star = document.createElement("span"); star.className = "req"; star.textContent = " *"; star.setAttribute("aria-hidden", "true"); label.appendChild(star); }
      if (spec[key].personal) label.appendChild(personalTag()); // contract 0129 §3
      var inp = document.createElement("input");
      inp.id = id;
      inp.name = key;
      inp.type = key === "phone" ? "tel" : (key === "email" ? "email" : "text");
      inp.autocomplete = key === "phone" ? "tel" : key;
      if (key === "phone") inp.inputMode = "tel";
      if (key === "email") { inp.inputMode = "email"; inp.maxLength = EMAIL_MAX; }
      if (key === "name") inp.maxLength = NAME_MAX;
      if (required) inp.setAttribute("aria-required", "true");
      inp.value = typeof saved[key] === "string" ? saved[key] : "";
      var hint = document.createElement("p");
      hint.className = "hint";
      hint.id = id + "-hint";
      hint.textContent = HINT[key];
      var err = document.createElement("p");
      err.className = "error";
      err.id = id + "-err";
      err.hidden = true;
      inp.setAttribute("aria-describedby", hint.id + " " + err.id);
      inp.addEventListener("input", function () {
        setError(key, "");
        if (onInput) onInput(key, inp.value);
      });
      inp.addEventListener("blur", function () {
        if (inp.value.trim() !== "" && !CHECK[key](inp.value).ok) setError(key, BAD[key]);
      });
      f.appendChild(label); f.appendChild(inp); f.appendChild(hint); f.appendChild(err);
      wrap.appendChild(f);
      fields[key] = { input: inp, err: err, required: required };
    });
    function setError(key, msg) {
      var f = fields[key];
      if (!f) return;
      f.err.textContent = msg || "";
      f.err.hidden = !msg;
      if (msg) f.input.setAttribute("aria-invalid", "true"); else f.input.removeAttribute("aria-invalid");
    }
    wrap.values = function () {
      var out = {};
      Object.keys(fields).forEach(function (k) { out[k] = fields[k].input.value; });
      return out;
    };
    wrap.setError = setError;
    wrap.clearErrors = function () { Object.keys(fields).forEach(function (k) { setError(k, ""); }); };
    // checks before posting; focuses the first bad field
    wrap.problems = function () {
      var first = "";
      KEYS.forEach(function (k) {
        var f = fields[k];
        if (!f) return;
        var v = f.input.value;
        var msg = v.trim() === "" ? (f.required ? "Isi " + NOUN[k] + " dulu ya." : "") : (CHECK[k](v).ok ? "" : BAD[k]);
        setError(k, msg);
        if (msg && !first) first = k;
      });
      if (first) fields[first].input.focus();
      return first;
    };
    // a server refusal about a visitor key shows next to its field; true when it did
    wrap.apply = function (json) {
      var e = errorOf(json);
      if (!e || !fields[e.key]) return false;
      setError(e.key, e.message);
      fields[e.key].input.focus();
      return true;
    };
    return wrap;
  }

  root.RKVisitor = { phone: phone, name: name, email: email, storeKey: storeKey, load: load, save: save, errorOf: errorOf, block: block, personalTag: personalTag };
})(typeof window !== "undefined" ? window : globalThis);
