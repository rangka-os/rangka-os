/* Rangka end-user app: assignments on a record and the Tugas saya inbox (contract 0113 §8).
 *
 * RangkaApp.Assignments({model, name}) — the "Tugas" section of the form's side panel on a saved record: the open
 * assignments (assignee, due date, red "Lewat tenggat" when overdue, the note as text, who assigned it) with "Selesai"
 * and "Batalkan" while the kernel says can_done / can_cancel, the closed ones folded under "Selesai dan dibatalkan (n)",
 * and "Tugaskan": people picked from the members who may read the record (GET …/assignments/assignable), a due date not
 * before today and a note. It reloads when the page becomes visible again.
 *
 * RangkaApp.TasksPage() — #/tugas, Tugas saya: the person's own assignments (GET /api/v1/assignments), tabs Terbuka and
 * Selesai, overdue first (the kernel's order); "Selesai" on a row closes it and the row leaves the list at once.
 *
 * Notes are plain text: they are drawn as text nodes, never as markup or HTML.
 *
 * Pure helpers (test/assignments.test.js): todayISO, dueText, taskError, taskHash, splitTasks, taskModelLabel,
 * tasksBadge, pickToggle.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};
  var NOTE_MAX = 500, MAX_PEOPLE = 10;
  var BULAN = ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"];
  function bulan(i) { return global.RangkaI18n ? global.RangkaI18n.months()[i] : BULAN[i]; } // contract 0125 §6

  function L(v) { return RA.L ? RA.L(v) : (v && typeof v === "object" ? v.id || v.en || "" : v == null ? "" : String(v)); }
  function enc(s) { return encodeURIComponent(s); }
  function pad(n) { return (n < 10 ? "0" : "") + n; }

  /* ================================================================ pure helpers */

  /** Today as YYYY-MM-DD (the date input's min): the person's day in their zone (contract 0125 §6); the kernel still
   *  flags overdue by the business's day. now given: that Date's local day. */
  function todayISO(now) {
    if (!now && global.RangkaI18n && global.RangkaI18n.dayOf) return global.RangkaI18n.dayOf(new Date());
    var d = now || new Date();
    return d.getFullYear() + "-" + pad(d.getMonth() + 1) + "-" + pad(d.getDate());
  }

  function parseDay(s) {
    var m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(String(s || ""));
    return m ? Date.UTC(+m[1], +m[2] - 1, +m[3]) : null;
  }

  /** A due date in words, seen from today (YYYY-MM-DD): "Tanpa tenggat", "Tenggat hari ini", "Tenggat besok",
   *  "Tenggat 12 Des" ("12 Des 2027" in another year); overdue (the kernel's flag): "Lewat tenggat · 12 Des". */
  function dueText(due, today, overdue) {
    var d = parseDay(due), t = parseDay(today);
    if (d == null) return T("Tanpa tenggat");
    var dt = new Date(d), day = dt.getUTCDate() + " " + bulan(dt.getUTCMonth()) + (t != null && new Date(t).getUTCFullYear() !== dt.getUTCFullYear() ? " " + dt.getUTCFullYear() : "");
    if (overdue) return T("Lewat tenggat · {day}", { day: day });
    if (t != null && d === t) return T("Tenggat hari ini");
    if (t != null && d - t === 86400000) return T("Tenggat besok");
    return "Tenggat " + day;
  }

  /** The message for a refused request, in the kernel's words where it has them. */
  function taskError(e) {
    if (!e) return "";
    if (e.status === 0) return T("Server tidak terjangkau. Coba lagi.");
    if (e.status === 422) {
      var errs = (e.body && e.body.errors) || [];
      if (errs.length) return errs.map(function (x) { return x.message; }).join(" ");
    }
    if (e.status === 403 && e.code === "permission_denied") return T("Kamu tidak punya akses ke dokumen ini.");
    if (e.status === 404) return T("Tugas atau dokumen ini sudah tidak ada.");
    return e.message || T("Tugas tidak bisa disimpan.");
  }

  /** The record an assignment belongs to. */
  function taskHash(t) { return "#/r/" + enc((t && t.model) || "") + "/" + enc((t && t.record) || ""); }

  /** A record's assignments as the form shows them: {open, closed}, each in the kernel's order. */
  function splitTasks(list) {
    var out = { open: [], closed: [] };
    (list || []).forEach(function (t) { (t && t.state === "open" ? out.open : out.closed).push(t); });
    return out;
  }

  /** The model's label from /meta, else its name. */
  function taskModelLabel(meta, model) {
    var m = ((meta && meta.models) || {})[model];
    return (m && L(m.label)) || model || "";
  }

  /** The sidebar badge: the open count when there is one. */
  function tasksBadge(n) { return n > 0 ? n : undefined; }

  /** The picked people with p added, or removed when it is there; at most MAX_PEOPLE. */
  function pickToggle(picked, p) {
    picked = picked || [];
    if (picked.some(function (x) { return x.id === p.id; })) return picked.filter(function (x) { return x.id !== p.id; });
    return picked.length >= MAX_PEOPLE ? picked : picked.concat([{ id: p.id, name: p.name }]);
  }

  RA.tasks = { todayISO: todayISO, dueText: dueText, taskError: taskError, taskHash: taskHash, splitTasks: splitTasks,
    taskModelLabel: taskModelLabel, tasksBadge: tasksBadge, pickToggle: pickToggle, NOTE_MAX: NOTE_MAX, MAX_PEOPLE: MAX_PEOPLE };

  /* ================================================================ browser only from here */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useRef = React.useRef, useContext = React.useContext;

  function strip(s) { return RA.comments && RA.comments.stripHidden ? RA.comments.stripHidden(s) : String(s == null ? "" : s); }

  /** One assignment: who, the due date, the note, who assigned it and the actions the kernel allows. */
  function TaskItem(p) {
    var t = p.task, today = todayISO();
    var who = p.showRecord ? null : strip((t.assignee && t.assignee.name) || "");
    var by = strip((t.assigned_by && t.assigned_by.name) || "") + (t.assigned_by && t.assigned_by.kind === "assistant" ? " (asisten)" : "");
    var state = t.state === "done" ? T("Selesai") : t.state === "cancelled" ? T("Dibatalkan") : null;
    return h("li", { className: "ap-task" + (t.overdue ? " is-overdue" : "") + (state ? " is-closed" : ""), "data-id": t.id },
      p.showRecord ? null : h(R.Avatar, { name: who, size: 32 }),
      h("div", { className: "ap-task-main" },
        p.showRecord ? h("div", { className: "ap-task-rec" },
          h("span", { className: "ap-muted" }, taskModelLabel(p.meta, t.model)),
          h("a", { href: taskHash(t) }, strip(t.title || t.record)),
          t.title && t.title !== t.record ? h("span", { className: "ap-muted" }, t.record) : null)
          : h("b", null, who),
        h("div", { className: "ap-task-meta" },
          state ? h(R.Lozenge, { tone: t.state === "done" ? "ok" : "default" }, state)
            : h("span", { className: t.overdue ? "ap-task-late" : "ap-muted" }, dueText(t.due_on, today, t.overdue)),
          h("span", { className: "ap-muted" }, "dari " + by)),
        t.note ? h("p", { className: "ap-task-note" }, strip(t.note)) : null,
        !state && (t.can_done || t.can_cancel) ? h("div", { className: "ap-task-acts" },
          t.can_done ? h(R.Button, { size: "sm", variant: p.showRecord ? "primary" : undefined, icon: "check", disabled: p.busy, onClick: function () { p.onClose(t, true); },
            "aria-label": "Tandai selesai: " + (p.showRecord ? strip(t.title || t.record) : who) }, T("Selesai")) : null,
          t.can_cancel ? h(R.Button, { size: "sm", variant: "quiet", disabled: p.busy, onClick: function () { p.onClose(t, false); },
            "aria-label": "Batalkan tugas " + (p.showRecord ? strip(t.title || t.record) : who) }, T("Batalkan")) : null) : null));
  }

  /** The Tugaskan form: people, due date and note. p: {model, name, onDone(result), onCancel}. */
  function AssignForm(p) {
    var ctx = useContext(RA.Ctx), api = ctx.api;
    var qs = useState(""), q = qs[0], setQ = qs[1];
    var fs = useState(null), found = fs[0], setFound = fs[1];
    var ps = useState([]), picked = ps[0], setPicked = ps[1];
    var ds = useState(""), due = ds[0], setDue = ds[1];
    var ns = useState(""), note = ns[0], setNote = ns[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var es = useState(""), err = es[0], setErr = es[1];
    var seq = useRef(0);
    useEffect(function () {
      var mine = ++seq.current;
      var tm = setTimeout(function () {
        api.assignable(p.model, p.name, q.trim()).then(function (r) { if (mine === seq.current) setFound((r && r.data) || []); },
          function () { if (mine === seq.current) setFound([]); });
      }, 150);
      return function () { clearTimeout(tm); };
    }, [q, p.model, p.name]);
    function submit(e) {
      if (e) e.preventDefault();
      if (busy) return;
      if (!picked.length) { setErr(T("Pilih orang yang ditugaskan.")); return; }
      setBusy(true);
      setErr("");
      api.assign(p.model, p.name, { assignees: picked.map(function (x) { return x.id; }), due_on: due || null, note: note }).then(function (r) {
        setBusy(false);
        p.onDone(r);
      }, function (x) { setBusy(false); setErr(taskError(x)); });
    }
    var pid = "ap-task-q-" + p.name;
    return h("form", { className: "ap-task-form", onSubmit: submit, "aria-label": "Tugaskan " + p.name },
      h(R.Field, { id: pid, label: T("Cari orang"), placeholder: T("Ketik nama…"), value: q, autoComplete: "off", autoFocus: true,
        hint: T("Hanya orang yang bisa membuka dokumen ini."), onChange: function (ev) { setQ(ev.target.value); } }),
      picked.length ? h("ul", { className: "ap-task-picked", "aria-label": T("Orang yang dipilih") }, picked.map(function (x) {
        return h("li", { key: x.id }, h("span", null, strip(x.name)),
          h("button", { type: "button", className: "ap-task-unpick", "aria-label": "Hapus " + strip(x.name), onClick: function () { setPicked(pickToggle(picked, x)); } }, "×"));
      })) : null,
      h("ul", { className: "ap-task-found", "aria-label": T("Orang yang bisa ditugaskan") },
        found == null ? h("li", { className: "ap-muted" }, T("Memuat…"))
          : !found.length ? h("li", { className: "ap-muted" }, T("Tidak ada orang dengan akses ke dokumen ini yang cocok"))
          : found.slice(0, 8).map(function (m) {
            var on = picked.some(function (x) { return x.id === m.id; });
            return h("li", { key: m.id }, h("button", { type: "button", className: "ap-task-person" + (on ? " on" : ""), "aria-pressed": on ? "true" : "false",
              disabled: !on && picked.length >= MAX_PEOPLE, onClick: function () { setPicked(pickToggle(picked, m)); } },
              h(R.Avatar, { name: strip(m.name), size: 24 }), h("span", null, strip(m.name)), on ? h(R.Icon, { name: "check" }) : null));
          })),
      h(R.Field, { id: "ap-task-due-" + p.name, label: T("Tenggat"), type: "date", min: todayISO(), value: due, hint: T("Boleh kosong."),
        onChange: function (ev) { setDue(ev.target.value); } }),
      h(R.Textarea, { id: "ap-task-note-" + p.name, label: T("Catatan"), rows: 2, maxLength: NOTE_MAX, value: note, placeholder: T("Apa yang perlu dikerjakan"),
        onChange: function (ev) { setNote(ev.target.value); } }),
      err ? h("p", { className: "ap-cm-err", role: "alert" }, err) : null,
      h("div", { className: "ap-task-acts" },
        h(R.Button, { type: "submit", size: "sm", variant: "primary", loading: busy }, picked.length > 1 ? "Tugaskan " + picked.length + " orang" : T("Tugaskan")),
        h(R.Button, { type: "button", size: "sm", variant: "quiet", disabled: busy, onClick: p.onCancel }, T("Batal"))));
  }

  function Assignments(p) {
    var ctx = useContext(RA.Ctx), api = ctx.api;
    var ls = useState(null), list = ls[0], setList = ls[1];
    var es = useState(null), loadErr = es[0], setLoadErr = es[1];
    var fs = useState(false), formOpen = fs[0], setFormOpen = fs[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var ks = useState(0), tick = ks[0], setTick = ks[1];
    var cs = useState(false), showClosed = cs[0], setShowClosed = cs[1];
    var off = useState(false), hidden = off[0], setHidden = off[1];
    useEffect(function () {
      var dead = false;
      if (!p.name) return undefined;
      api.assignments(p.model, p.name).then(function (r) { if (!dead) { setList((r && r.data) || []); setLoadErr(null); } }, function (e) {
        if (dead) return;
        if (global.RangkaAppAPI && global.RangkaAppAPI.isMissingRoute && global.RangkaAppAPI.isMissingRoute(e)) setHidden(true);
        else setLoadErr(e);
      });
      return function () { dead = true; };
    }, [p.model, p.name, tick]);
    useEffect(function () {
      function vis() { if (global.document.visibilityState === "visible") setTick(function (x) { return x + 1; }); }
      global.document.addEventListener("visibilitychange", vis);
      return function () { global.document.removeEventListener("visibilitychange", vis); };
    }, []);
    useEffect(function () { setFormOpen(false); setShowClosed(false); }, [p.model, p.name]);

    function close(t, done) {
      setBusy(true);
      (done ? api.assignmentDone : api.assignmentCancel)(p.model, p.name, t.id).then(function () {
        setBusy(false);
        setTick(function (x) { return x + 1; });
        if (ctx.refreshTasks) ctx.refreshTasks();
      }, function (e) { setBusy(false); ctx.toast("bad", done ? T("Tugas tidak bisa ditandai selesai") : T("Tugas tidak bisa dibatalkan"), taskError(e)); setTick(function (x) { return x + 1; }); });
    }

    if (hidden) return null;
    var parts = splitTasks(list);
    var body;
    if (loadErr && loadErr.status === 403) body = h("p", { className: "ap-muted" }, T("Kamu tidak punya akses ke tugas dokumen ini."));
    else if (loadErr) body = h(R.Alert, { tone: "bad", title: T("Tugas tidak bisa dimuat"), actions: h(R.Button, { onClick: function () { setTick(tick + 1); } }, T("Coba lagi")) }, taskError(loadErr));
    else if (!list) body = h(R.Skeleton, { variant: "card", height: 56 });
    else body = h(React.Fragment, null,
      parts.open.length ? h("ul", { className: "ap-task-list", "aria-label": T("Tugas terbuka") }, parts.open.map(function (t) {
        return h(TaskItem, { key: t.id, task: t, busy: busy, onClose: close });
      })) : h("p", { className: "ap-muted ap-cm-empty" }, T("Belum ada tugas terbuka di dokumen ini.")),
      parts.closed.length ? h("div", { className: "ap-task-closed" },
        h(R.Button, { size: "sm", variant: "quiet", "aria-expanded": showClosed ? "true" : "false", onClick: function () { setShowClosed(!showClosed); } },
          "Selesai dan dibatalkan (" + parts.closed.length + ")"),
        showClosed ? h("ul", { className: "ap-task-list", "aria-label": T("Tugas selesai dan dibatalkan") }, parts.closed.map(function (t) {
          return h(TaskItem, { key: t.id, task: t, busy: busy, onClose: close });
        })) : null) : null);
    return h("div", { className: "ap-tasks" }, body,
      ctx.readOnly ? null : formOpen
        ? h(AssignForm, { model: p.model, name: p.name, onCancel: function () { setFormOpen(false); }, onDone: function (r) {
          setFormOpen(false);
          setTick(function (x) { return x + 1; });
          if (ctx.refreshTasks) ctx.refreshTasks();
          ctx.toast("ok", r && r.created ? T("Tugas diberikan") : T("Orang ini sudah punya tugas terbuka di dokumen ini"), "");
        } })
        : h(R.Button, { size: "sm", icon: "add", className: "ap-task-new", onClick: function () { setFormOpen(true); } }, T("Tugaskan")));
  }

  function TasksPage() {
    var ctx = useContext(RA.Ctx), api = ctx.api;
    var ss = useState("open"), state = ss[0], setState = ss[1];
    var ds = useState(null), data = ds[0], setData = ds[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var ks = useState(0), tick = ks[0], setTick = ks[1];
    var seq = useRef(0);
    useEffect(function () {
      var mine = ++seq.current;
      setData(null);
      api.myTasks({ state: state, limit: 100 }).then(function (r) { if (mine === seq.current) { setData(r); setErr(null); } },
        function (e) { if (mine === seq.current) setErr(e); });
    }, [state, tick, ctx.me && ctx.me.org]);
    useEffect(function () {
      function vis() { if (global.document.visibilityState === "visible") setTick(function (x) { return x + 1; }); }
      global.document.addEventListener("visibilitychange", vis);
      return function () { global.document.removeEventListener("visibilitychange", vis); };
    }, []);
    function close(t, done) {
      setBusy(true);
      (done ? api.assignmentDone : api.assignmentCancel)(t.model, t.record, t.id).then(function () {
        setBusy(false);
        // it leaves the list at once; the counts follow
        setData(function (cur) {
          if (!cur) return cur;
          return Object.assign({}, cur, { data: cur.data.filter(function (x) { return x.id !== t.id; }), open: Math.max(0, (cur.open || 0) - 1),
            overdue: Math.max(0, (cur.overdue || 0) - (t.overdue ? 1 : 0)) });
        });
        ctx.toast("ok", done ? T("Tugas selesai") : T("Tugas dibatalkan"), strip(t.title || t.record));
        if (ctx.refreshTasks) ctx.refreshTasks();
      }, function (e) { setBusy(false); ctx.toast("bad", T("Tugas tidak bisa diubah"), taskError(e)); setTick(tick + 1); });
    }
    var tabs = h(R.Tabs, { key: state, value: state, onChange: setState, tabs: [
      { value: "open", label: T("Terbuka"), count: data && state === "open" ? data.open : undefined },
      { value: "closed", label: T("Selesai") }] });
    var body;
    if (err) body = h(R.Alert, { tone: "bad", title: T("Tugas tidak bisa dimuat"), actions: h(R.Button, { onClick: function () { setTick(tick + 1); } }, T("Coba lagi")) }, taskError(err));
    else if (!data) body = h(R.Skeleton, { variant: "card", height: 120 });
    else if (!data.data.length) body = h(R.EmptyState, { title: state === "open" ? T("Tidak ada tugas terbuka") : T("Belum ada tugas yang selesai") },
      state === "open" ? T("Tugas yang diberikan kepadamu muncul di sini.") : T("Tugas yang kamu selesaikan atau yang dibatalkan muncul di sini."));
    else body = h("ul", { className: "ap-task-list ap-task-inbox", "aria-label": state === "open" ? T("Tugas terbuka") : T("Tugas selesai") }, data.data.map(function (t) {
      return h(TaskItem, { key: t.id, task: t, busy: busy, showRecord: true, meta: ctx.meta, onClose: close });
    }));
    var sub = data && state === "open" && data.overdue ? h(R.Lozenge, { tone: "bad" }, data.overdue + " lewat tenggat") : null;
    return h(React.Fragment, null,
      h(R.PageHeader, { title: T("Tugas saya"), tags: sub }),
      h("div", { className: "rk-shell-content ap-tasks-page" }, tabs, body,
        data && data.next != null ? h("p", { className: "ap-muted" }, T("Menampilkan 100 tugas pertama.")) : null));
  }

  RA.Assignments = Assignments;
  RA.TasksPage = TasksPage;
})(window);
