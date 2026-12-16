/* Rangka end-user app: the shell. Loads last and mounts #rk-app.
 *
 * Boot: api.me() (401 → sign-in screen) → api.meta() → RangkaEngine.create(meta, cache.lookup) → api.features().
 * Then the shell layout.shell names (shellKind: the Frappe Sidebar for side-only, the default, with the TopNav above the
 * page from 768px up (contract 0065); TopNav + Sidebar for
 * top-nav), ⌘K (CommandPalette over commandGroups), Zafdoz (ai.js RA.AssistantRoot: ⌘J, the ⌘K "Tanya Zafdoz" item and the
 * sidebar footer's "Tanya Zafdoz", only when meta.features.ai === true), data-density from the theme, and a hash
 * router (#/d/<dashboard>, #/r/<model>, #/r/<model>/new, #/r/<model>/<name>, #/approvals, #/import/<name>, #/proses, #/proses/<name>).
 * Views are looked up on window.RangkaApp at render time (ListView, FormView, DashboardView, ApprovalInbox,
 * ImportWizard), so later files add them without touching the shell; a missing view shows "Halaman ini belum tersedia".
 *
 * Org switcher (features.orgs, i.e. /auth/me lists more than one org): picking another org in the switcher (or TopNav's user) menu calls
 * POST /auth/org and, once it succeeds, reloads the whole app at #/ (boot loads me, meta and features for the new org);
 * a refused switch leaves everything as it was and toasts the server's message.
 * The sidebar's Persetujuan entry carries the number of pending requests the user may decide (ctx.refreshApprovals()
 * recounts; it also runs on every route change).
 *
 * Any kernel answer 401 after sign-in opens a sign-in dialog over the app. The current route stays mounted, so drafts
 * kept in React state survive; nothing is retried (the user presses the button again).
 *
 * Exposes on window.RangkaApp: route, navigate(hash), toast(tone, title, body), Ctx (React context with
 * {api, meta, eng, me, features, cache, reloadMeta, patchMeta, refreshApprovals, refreshTasks, route, navigate, toast}), and the pure helpers
 * parseRoute, homeHash, navGroups, sideNav, navFromLayout, navId, orgByLabel, hashQuery, withHashQuery, shellKind, densityOf,
 * commandGroups, L (unit-tested in test/shell.test.js).
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};

  /* ================================================================ pure helpers */

  function L(v) {
    if (global.RangkaI18n) return global.RangkaI18n.L(v); // the person's language (contract 0125 §6)
    if (v == null) return "";
    if (typeof v === "object") return v.id || v.en || Object.keys(v).map(function (k) { return v[k]; })[0] || "";
    return String(v);
  }

  function dec(s) { try { return decodeURIComponent(s); } catch (e) { return s; } }

  /** "#/r/lead/new" → {kind: "form", model: "lead", name: null, isNew: true}; see the header for every form. */
  function parseRoute(hash) {
    var parts = String(hash || "").replace(/^#/, "").split("?")[0].split("/").filter(Boolean).map(dec);
    if (!parts.length) return { kind: "home" };
    if (parts[0] === "d" && parts.length === 2) return { kind: "dash", dash: parts[1] };
    if (parts[0] === "r" && parts.length === 2) { // #/r/<model>?filter=<cel>&ket=<text>: a list opened from Terkait (contract 0106 §9)
      var lq = { kind: "list", model: parts[1] }, lqs = String(hash || "").split("?")[1] || "";
      lqs.split("&").forEach(function (kv) { var i = kv.indexOf("="); if (i > 0 && /^(filter|ket)$/.test(kv.slice(0, i))) lq[kv.slice(0, i)] = dec(kv.slice(i + 1)); });
      return lq;
    }
    if (parts[0] === "r" && parts.length === 3) {
      return parts[2] === "new" ? { kind: "form", model: parts[1], name: null, isNew: true } : { kind: "form", model: parts[1], name: parts[2], isNew: false };
    }
    if (parts[0] === "approvals" && parts.length === 1) return { kind: "approvals" };
    if (parts[0] === "proses" && parts.length === 1) return { kind: "processes" };
    if (parts[0] === "proses" && parts.length === 2) return { kind: "process", process: parts[1] };
    if (parts[0] === "mulai" && parts.length === 1) return { kind: "mulai" }; // Mulai di sini (contract 0053 §5)
    if (parts[0] === "pengaturan" && parts[1] === "katalog" && parts.length === 2) return { kind: "catalogue" };
    if (parts[0] === "pengaturan" && parts[1] === "tim" && parts.length === 2) return { kind: "team" };
    if (parts[0] === "pengaturan" && parts[1] === "tampilan" && parts.length === 2) return { kind: "appearance" };
    if (parts[0] === "pengaturan" && parts[1] === "publik" && parts.length === 2) return { kind: "publicPages" }; // contract 0109 §7
    if (parts[0] === "pengaturan" && parts[1] === "notifikasi" && parts.length === 2) return { kind: "noticePrefs" }; // contract 0066 §4.1
    if (parts[0] === "pengaturan" && parts[1] === "keamanan" && parts.length === 2) return { kind: "security" }; // contracts 0099, 0100
    if (parts[0] === "pengaturan" && parts[1] === "bahasa" && parts.length === 2) return { kind: "language" }; // contract 0125 §6
    if (parts[0] === "pengaturan" && parts[1] === "audit" && parts.length === 2) return { kind: "audit" }; // contract 0123 §4
    if (parts[0] === "pengaturan" && parts[1] === "perangkat" && parts.length === 2) return { kind: "outletDevices" }; // contracts 0058 §11, 0138
    if (parts[0] === "pengaturan" && parts[1] === "kurs" && parts.length === 2) return { kind: "fxRates" }; // contract 0159 §6
    // a sign-in link from Tim (contract 0056 §4): #/masuk/tautan?t=<token>; Root opens it before asking who you are
    if (parts[0] === "masuk" && parts[1] === "tautan" && parts.length === 2) return { kind: "signinLink" };
    // the support team's one-time link (contract 0152 §3.3): #/masuk/dukungan?k=<code>
    if (parts[0] === "masuk" && parts[1] === "dukungan" && parts.length === 2) return { kind: "supportLink" };
    if (parts[0] === "sampah" && parts.length === 1) return { kind: "trash" }; // contract 0104 §10
    if (parts[0] === "tugas" && parts.length === 1) return { kind: "tasks" }; // Tugas saya (contract 0113 §8)
    if (parts[0] === "dibagikan" && parts.length === 1) return { kind: "shared" }; // Dibagikan denganku (contract 0151 §6)
    if (parts[0] === "kiriman" && parts.length === 1) return { kind: "schedules" }; // Kiriman terjadwal (contract 0121 §9)
    if (parts[0] === "terjadwal" && parts.length === 1) return { kind: "scheduled" }; // Terjadwal: reminders and repeats (contracts 0144, 0145)
    if (parts[0] === "ubah-massal" && parts.length === 2) return { kind: "bulkEdit", id: parts[1] }; // a bulk edit's result (contract 0119 §6)
    if (parts[0] === "laporan-latar" && parts.length === 2) return { kind: "reportRun", id: parts[1] }; // a background report run (contract 0154 §8)
    if (parts[0] === "sampah" && parts.length === 3) return { kind: "trash", model: parts[1], uid: parts[2] };
    // Permintaan data pribadi (contract 0128 §9): the register, a new request (for a record), one request
    if (parts[0] === "permintaan-data" && parts.length === 1) return { kind: "dataRequests" };
    if (parts[0] === "permintaan-data" && parts[1] === "baru" && (parts.length === 2 || parts.length === 4)) return { kind: "dataRequests", isNew: true, model: parts[2] || null, record: parts[3] || null };
    if (parts[0] === "permintaan-data" && parts.length === 2) return { kind: "dataRequests", id: parts[1] };
    if (parts[0] === "import" && parts.length === 2) return { kind: "import", import: parts[1] };
    if (parts[0] === "laporan" && parts.length === 1) return { kind: "reports" }; // contract 0120 §10
    if (parts[0] === "laporan" && parts.length === 2) { // #/laporan/<name>?p.<param>=<value>
      var rp = {}, rqs = String(hash || "").split("?")[1] || "";
      rqs.split("&").forEach(function (kv) { var i = kv.indexOf("="); if (i > 2 && kv.slice(0, 2) === "p.") rp[dec(kv.slice(2, i))] = dec(kv.slice(i + 1).replace(/\+/g, " ")); });
      return { kind: "reports", report: parts[1], params: rp };
    }
    if (parts[0] === "w" && parts.length === 2) { // #/w/<screen>?stop=<model>/<name>&doc=<name> (contract 0030 §3)
      var q = {}, qs = String(hash || "").split("?")[1] || "";
      qs.split("&").forEach(function (kv) { var i = kv.indexOf("="); if (i > 0 && /^(stop|doc)$/.test(kv.slice(0, i))) q[kv.slice(0, i)] = dec(kv.slice(i + 1)); });
      return { kind: "work", screen: parts[1], query: q };
    }
    return { kind: "notfound" };
  }

  /** The models a menu group lists in order, sub-menus {label, items} (contract 0037) included. */
  function menuModels(g) {
    var out = [];
    ((g && g.items) || []).forEach(function (it) {
      if (typeof it === "string") out.push(it);
      else if (it && Array.isArray(it.items)) it.items.forEach(function (x) { if (typeof x === "string") out.push(x); });
    });
    return out;
  }
  /** Nav entries with their children flattened (parents left out): [{...item, parent: label|undefined}]. */
  function flatNav(items) {
    var out = [];
    (items || []).forEach(function (it) {
      if (it && it.items) it.items.forEach(function (c) { out.push(Object.assign({ parent: it.label }, c)); });
      else out.push(it);
    });
    return out;
  }

  /** layout.responsive.tabs (contract 0038) → phone tabs [{href, label, icon, current, approvals?, search?}]. Links to
   *  models or dashboards that are not installed are left out; page:approvals and page:search are the app's own.
   *  approver false (RA.canApprove: the person decides nothing) leaves page:approvals ("Setujui") out. */
  function tabLinks(meta, tabs, route, home, approver) {
    var models = (meta && meta.models) || {}, dashes = (meta && meta.dashboards) || {}, here = navId(route, home), out = [];
    (tabs || []).forEach(function (t) {
      var to = String((t && t.to) || ""), k = to.slice(0, to.indexOf(":")), n = to.slice(to.indexOf(":") + 1), x = null;
      if (k === "model" && models[n]) x = { id: "r/" + n, label: L(models[n].label) || n, icon: models[n].icon || "invoice" };
      else if (k === "dashboard" && dashes[n]) x = { id: "d/" + n, label: L(dashes[n].label) || n, icon: "dashboard" };
      else if (to === "page:approvals" && approver !== false) x = { id: "approvals", label: T("Setujui"), icon: "check", approvals: true };
      else if (to === "page:search") x = { id: null, label: T("Cari"), icon: "search", search: true };
      if (!x) return;
      if (t.label) x.label = L(t.label);
      if (t.icon) x.icon = t.icon;
      x.href = x.id ? (home && "#/" + x.id === home ? home : "#/" + x.id) : null;
      x.current = !!x.id && (x.id === here || (here === "home" && home === "#/" + x.id));
      out.push(x);
    });
    return out;
  }

  /** Home: the first work screen marked home for the user (contract 0030 §3: meta.work is already theirs, in order),
   *  else the layout's home when it names an installed dashboard or model (contract 0032 §5), else the first dashboard
   *  (apps in meta.apps order) that names one of the user's roles in its `roles`, else the first dashboard the user may
   *  open, else the first menu item's list; on a composed site (meta.menu) the first dashboard of a module group, else
   *  its first list. A dashboard the user may not open is not in meta.dashboards (0027) and is never home; the owner's
   *  role is not listed by dashboards, so the owner keeps the first dashboard. */
  function homeHash(meta) {
    var apps = (meta && meta.apps) || [], work = (meta && meta.work) || [], screens = (meta && meta.screens) || {}, i, j;
    var mods = (meta && meta.menu) || [];
    for (i = 0; i < work.length; i++) if (work[i].home && screens[work[i].screen]) return "#/w/" + work[i].screen;
    var lh = String((meta && meta.layout && meta.layout.home) || ""), lk = lh.slice(0, lh.indexOf(":")), ln = lh.slice(lh.indexOf(":") + 1);
    if (lk === "dashboard" && ((meta.dashboards || {})[ln])) return "#/d/" + ln;
    if (lk === "model" && ((meta.models || {})[ln])) return "#/r/" + ln;
    var described = meta && meta.dashboards, mine = ((meta && meta.user && meta.user.roles) || []).filter(function (r) { return r !== "owner"; });
    var open = [];
    for (i = 0; i < apps.length; i++) {
      (apps[i].dashboards || []).forEach(function (d) { if (!described || described[d]) open.push(d); });
    }
    for (i = 0; i < open.length; i++) {
      var roles = (described && described[open[i]] && described[open[i]].roles) || [];
      if (mine.some(function (r) { return roles.indexOf(r) >= 0; })) return "#/d/" + open[i];
    }
    if (open.length) return "#/d/" + open[0];
    for (i = 0; i < apps.length; i++) {
      var menu = apps[i].menu || [];
      for (j = 0; j < menu.length; j++) if (menuModels(menu[j]).length) return "#/r/" + menuModels(menu[j])[0];
    }
    for (i = 0; i < mods.length; i++) if ((mods[i].dashboards || []).length) return "#/d/" + mods[i].dashboards[0];
    for (i = 0; i < mods.length; i++) if ((mods[i].items || []).length) return "#/r/" + mods[i].items[0];
    return null;
  }

  /** The hash query ("#/d/x?ubah=1&preview=cs_1") → {ubah, preview}. */
  function hashQuery(hash) {
    var q = String(hash || "").split("?").slice(1).join("?"), out = { ubah: false, preview: null };
    q.split("&").forEach(function (kv) {
      var i = kv.indexOf("="), k = dec(i < 0 ? kv : kv.slice(0, i)), v = i < 0 ? "" : dec(kv.slice(i + 1));
      if (k === "ubah") out.ubah = v === "1";
      if (k === "preview" && v) out.preview = v;
    });
    return out;
  }

  /** The same route with ubah / preview set (true / an id) or removed (false / null); other query keys stay. */
  function withHashQuery(hash, set) {
    var s = String(hash || "").replace(/^#/, ""), i = s.indexOf("?");
    var path = (i < 0 ? s : s.slice(0, i)) || "/", rest = i < 0 ? [] : s.slice(i + 1).split("&").filter(Boolean);
    var touched = {};
    Object.keys(set || {}).forEach(function (k) { touched[k] = true; });
    var out = rest.filter(function (kv) { return !touched[dec(kv.split("=")[0])]; });
    if (set && set.ubah) out.push("ubah=1");
    if (set && set.preview) out.push("preview=" + encodeURIComponent(set.preview));
    return "#" + path + (out.length ? "?" + out.join("&") : "");
  }

  /** Sidebar groups from the site layout's nav.side ([{group, items: [{to: "model:m" | "dashboard:d", label?, icon?}]}]);
   *  links to models or dashboards that are not installed are left out, and so are empty groups. Null when the layout
   *  has no nav.side (the app menus are used then). */
  /** A layout link {to: model:<m>|dashboard:<d>, label, icon} → a menu entry {id, label, icon}, or null for a target
   *  this site does not have (or a kind the app does not open yet: page, settings, url). */
  function layoutLink(meta, it) {
    var models = (meta && meta.models) || {}, dashes = (meta && meta.dashboards) || {};
    var to = String((it && it.to) || ""), k = to.slice(0, to.indexOf(":")), n = to.slice(to.indexOf(":") + 1);
    if (k === "model" && models[n]) return { id: "r/" + n, label: L(it.label) || L(models[n].label) || n, icon: it.icon || models[n].icon || "invoice" };
    if (k === "dashboard" && dashes[n]) return { id: "d/" + n, label: L(it.label) || L(dashes[n].label) || n, icon: it.icon || "dashboard" };
    return null;
  }

  /** layout.nav.top: the links the top bar shows, in file order (at most 6, the schema's limit), or null when the
   *  layout names none (the top bar then follows the sidebar groups). */
  function navTop(meta) {
    var top = meta && meta.layout && meta.layout.nav && meta.layout.nav.top;
    if (!Array.isArray(top) || !top.length) return null;
    var seen = {}, out = top.map(function (it) { return layoutLink(meta, it); }).filter(function (x) {
      if (!x || seen[x.id]) return false;
      seen[x.id] = true;
      return true;
    });
    return out.length ? out.slice(0, 6) : null;
  }

  function navFromLayout(meta) {
    var side = meta && meta.layout && meta.layout.nav && meta.layout.nav.side;
    if (!Array.isArray(side) || !side.length) return null;
    function linkItem(it) { return layoutLink(meta, it); }
    return side.map(function (g) {
      var items = ((g && g.items) || []).map(function (it) {
        if (it && Array.isArray(it.items)) { // a sub-menu (contract 0037); empty once its links are left out
          var kids = it.items.map(linkItem).filter(Boolean);
          return kids.length ? { label: L(it.label) || kids[0].label, icon: it.icon || kids[0].icon, items: kids } : null;
        }
        return linkItem(it);
      }).filter(Boolean);
      var out = { label: L(g && g.group), items: items };
      if (typeof (g && g.collapsed) === "boolean") out.collapsed = g.collapsed;
      return out;
    }).filter(function (g) { return g.items.length; });
  }

  /** The default sidebar: every app's dashboards, then each app's menu groups, then the kernel's one group per module
   *  of a composed site (meta.menu, contract 0032 §5: modules no installed app brings in). */
  function appGroups(meta) {
    var models = meta.models || {}, dashes = meta.dashboards || {}, groups = [], dashItems = [];
    (meta.apps || []).concat(meta.menu || []).forEach(function (a) {
      // a dashboard the caller may not open is not in meta.dashboards (contract 0027 roles:): left out, not listed
      // by its file name (an employee saw gaji_ringkas and transfer_gaji under Lainnya, rangka-os#261)
      (a.dashboards || []).forEach(function (d) {
        if (dashes[d]) dashItems.push({ id: "d/" + d, label: L(dashes[d].label) || d, icon: "dashboard" });
      });
    });
    if (dashItems.length) groups.push({ label: T("Dasbor"), items: dashItems });
    (meta.apps || []).forEach(function (a) {
      (a.menu || []).forEach(function (g) {
        // a model the caller may not read (can.read false in /meta) is left out of the menu
        function modelItem(m) { return models[m] && !(models[m].can && models[m].can.read === false) ? { id: "r/" + m, label: L(models[m].label) || m, icon: models[m].icon || "invoice" } : null; }
        var items = (g.items || []).map(function (it) {
          if (typeof it === "string") return modelItem(it);
          var kids = ((it && it.items) || []).map(modelItem).filter(Boolean); // a sub-menu (contract 0037)
          return kids.length ? { label: L(it.label) || kids[0].label, icon: it.icon || kids[0].icon, items: kids } : null;
        }).filter(Boolean);
        var grp = { label: L(g.group) || L(a.title) || a.name, items: items };
        if (typeof g.collapsed === "boolean") grp.collapsed = g.collapsed;
        if (items.length) groups.push(grp);
      });
    });
    (meta.menu || []).forEach(function (g) {
      var items = (g.items || []).map(function (m) { return models[m] && !(models[m].can && models[m].can.read === false) ? { id: "r/" + m, label: L(models[m].label) || m, icon: models[m].icon || "invoice" } : null; }).filter(Boolean);
      if (items.length) groups.push({ label: L(g.group) || g.module, items: items });
    });
    return groups;
  }

  /** True when the design system draws the icon (or cannot say: no design system loaded, as under node --test). */
  function drawn(icon) {
    var icons = global.Rangka && global.Rangka.ICONS;
    return !icons || icons.indexOf(icon) >= 0;
  }

  /** The installed app a route belongs to: the app whose dashboards hold the dashboard, or whose menu lists the model;
   *  null for pages of no app (approvals, processes, imports, work screens, home pages). */
  function appOfRoute(apps, route) {
    if (!route) return null;
    for (var i = 0; i < (apps || []).length; i++) {
      var a = apps[i];
      if (route.kind === "dash" && (a.dashboards || []).indexOf(route.dash) >= 0) return a;
      if ((route.kind === "list" || route.kind === "form") && (a.menu || []).some(function (g) { return menuModels(g).indexOf(route.model) >= 0; })) return a;
    }
    return null;
  }
  var APP_ICONS = { core: "building", crm: "team", sales: "invoice", pos: "store", kasir: "store", stock: "stock", inventory: "stock",
    purchasing: "cart", accounting: "chart", hr: "user", projects: "list" };
  /** The app's icon: its own when the design system draws it, else one by the app's name, else the apps grid. */
  function appIcon(a) {
    var own = a && a.icon;
    return own && drawn(own) ? own : APP_ICONS[a && a.name] || "apps";
  }

  /** The user's work screens (meta.work order) as sidebar entries: the "Kerja" group (contract 0030 §3). */
  function workItems(meta) {
    var screens = (meta && meta.screens) || {};
    return ((meta && meta.work) || []).filter(function (w) { return screens[w.screen]; }).map(function (w) {
      var s = screens[w.screen];
      // an icon the design system does not draw would leave a blank rail or tab tile: fall back by screen type
      var icon = s.icon && drawn(s.icon) ? s.icon : s.type === "counter" ? "store" : "edit";
      return { id: "w/" + w.screen, label: L(s.label) || w.screen, icon: icon };
    });
  }
  function withWork(meta, groups) {
    var items = workItems(meta);
    return items.length ? [{ label: T("Kerja"), items: items }].concat(groups) : groups;
  }

  /** The work shell (contract 0030 §3): no sidebar, the home screen full screen and a bottom bar. For a user whose
   *  every role is a staff role (role desk: false) and who has a home screen; never for the owner. */
  function workShell(meta) {
    var roles = (meta && meta.user && meta.user.roles) || [], defs = (meta && meta.roles) || {};
    if (!roles.length || roles.indexOf("owner") >= 0) return false;
    if (!roles.every(function (r) { return defs[r] && defs[r].desk === false; })) return false;
    var home = homeHash(meta);
    return !!home && home.indexOf("#/w/") === 0;
  }

  /** The work shell's bottom bar: up to 5 screens, then Lainnya (lists the user may read, approvals) when there is any. */
  function workBar(meta, features, counts) {
    var items = workItems(meta).slice(0, 5), more = [];
    navGroups(Object.assign({}, meta, { work: [] }), features, counts).forEach(function (g) { more = more.concat(flatNav(g.items)); });
    return { items: items, more: more };
  }

  /** The list filter that counts a queue screen's first column (contract 0048 §7 rail badge: e.g. new kitchen tickets):
   *  its source filter and columns.by == the first columns.values; null for another screen or a queue without values. */
  function queueBadgeFilter(s) {
    var q = s && s.type === "queue" && s.queue, c = q && q.columns, v = c && c.by && c.values && c.values[0];
    if (!q || !q.source || !q.source.model) return null;
    // a row queue without columns (contract 0077) counts its open records; a grouped one counts on its own load only
    if (v == null) return !q.group_by && (q.line_steps || q.bulk_steps) ? q.source.filter || "true" : null;
    var own = c.by + " == '" + String(v).replace(/\\/g, "\\\\").replace(/'/g, "\\'") + "'";
    return q.source.filter ? "(" + q.source.filter + ") && " + own : own;
  }

  /** The entries the kernel's features add: Persetujuan (counts.approvals as a badge), Proses bisnis, Impor data (one
   *  entry for a single import, else a group of the imports by label) and Sampah (contract 0104). */
  /** Whether the business can use exchange rates (contract 0159 §6): its base is not IDR, or a model has a money field. */
  function usesRates(meta) {
    if (meta.currency && meta.currency.rupiah === false) return true;
    var ms = meta.models || {};
    return Object.keys(ms).some(function (k) { return ((ms[k] && ms[k].fields) || []).some(function (f) { return f && f.type === "money"; }); });
  }

  function featureNav(meta, features, counts) {
    var more = [], imports = null;
    // Tugas saya (contract 0113 §8): the person's open assignments as its badge
    if (features.tasks) more.push({ id: "tugas", label: T("Tugas saya"), icon: "list", count: counts.tasks > 0 ? counts.tasks : undefined });
    if (features.follow) more.push({ id: "dibagikan", label: T("Dibagikan denganku"), icon: "team" }); // contract 0151 §6
    if (features.approvals) more.push({ id: "approvals", label: T("Persetujuan"), icon: "check", count: counts.approvals > 0 ? counts.approvals : undefined });
    if (features.processes) more.push({ id: "proses", label: T("Proses bisnis"), icon: "time" });
    if (features.catalogue) more.push({ id: "pengaturan/katalog", label: T("Modul dan sambungan"), icon: "apps" });
    // Tim (contract 0056 §4): the kernel answers its routes for the owner alone
    if (((meta.user && meta.user.roles) || []).indexOf("owner") >= 0) more.push({ id: "pengaturan/tim", label: T("Tim"), icon: "team" });
    // Tampilan (contract 0067 §8): the owner's business theme; everyone else reaches their own part from the account menu
    if (((meta.user && meta.user.roles) || []).indexOf("owner") >= 0) more.push({ id: "pengaturan/tampilan", label: T("Tampilan"), icon: "palette" });
    // Log audit (contract 0123 §4): who did what, the access log of sensitive models; the kernel answers the owner alone
    if (((meta.user && meta.user.roles) || []).indexOf("owner") >= 0) more.push({ id: "pengaturan/audit", label: T("Log audit"), icon: "shield" });
    // Kurs mata uang (contract 0159 §6): the owner's exchange rates, once the business can use them (a base other than
    // IDR, or a model with a money field); members read them from the page's address
    if (((meta.user && meta.user.roles) || []).indexOf("owner") >= 0 && usesRates(meta)) more.push({ id: "pengaturan/kurs", label: T("Kurs mata uang"), icon: "chart" });
    // Perangkat outlet (contracts 0058 §11, 0138): paired devices, their heartbeat and rangka-edge updates; owner and head office
    if (((meta.user && meta.user.roles) || []).some(function (r) { return r === "owner" || r === "head_office"; })) more.push({ id: "pengaturan/perangkat", label: T("Perangkat outlet"), icon: "print" });
    // Halaman publik (contract 0109 §7): shown when the member may share at least one open page, or may propose a
    // change set and so build a form there (contract 0129 §6)
    if ((meta.portals || []).length > 0 || (meta.changesets && meta.changesets.propose)) more.push({ id: "pengaturan/publik", label: T("Halaman publik"), icon: "globe" });
    var imps = features.imports ? Object.keys(meta.imports || {}) : [];
    if (imps.length === 1) more.push({ id: "import/" + imps[0], label: T("Impor data"), icon: "download" });
    if (imps.length > 1) {
      imports = { label: T("Impor data"), items: imps.map(function (k) {
        var l = (meta.imports[k] || {}).label;
        return { id: "import/" + k, label: L(l) || k, icon: "download" };
      }).sort(function (a, b) { return a.label < b.label ? -1 : a.label > b.label ? 1 : 0; }) };
    }
    if (Object.keys(meta.reports || {}).length) more.push({ id: "laporan", label: T("Laporan"), icon: "chart" }); // contract 0120 §10
    if (features.schedules) more.push({ id: "kiriman", label: T("Kiriman terjadwal"), icon: "send" }); // contract 0121 §9
    if (features.reminders) more.push({ id: "terjadwal", label: T("Terjadwal"), icon: "bell" }); // contracts 0144, 0145 §10
    if (features.trash) more.push({ id: "sampah", label: T("Sampah"), icon: "delete" }); // contract 0104 §10
    if (features.dataRequests) more.push({ id: "permintaan-data", label: T("Permintaan data pribadi"), icon: "shield", // contract 0128 §9
      count: features.dataRequestCount > 0 ? features.dataRequestCount : undefined });
    return { more: more, imports: imports };
  }

  /** Sidebar groups (top-nav shell and the Ubah sidebar): the layout's or the apps' groups, then Lainnya with the
   *  feature entries; counts.approvals (requests the user may decide) shows as a badge on Persetujuan. */
  function navGroups(meta, features, counts) {
    meta = meta || {};
    var groups = withWork(meta, navFromLayout(meta) || appGroups(meta)), f = featureNav(meta, features || {}, counts || {});
    // riset desain K-A1: Persetujuan is what the owner decides, so it sits in the first group, not under Lainnya; Tugas
    // saya (contract 0113) is the person's own work and sits there too
    var first = { approvals: 1, tugas: 1 };
    var approvals = f.more.filter(function (x) { return first[x.id]; }), rest = f.more.filter(function (x) { return !first[x.id]; });
    if (approvals.length) {
      if (groups.length) groups[0] = { label: groups[0].label, items: groups[0].items.concat(approvals) };
      else groups.push({ label: null, items: approvals });
    }
    if (rest.length) groups.push({ label: T("Lainnya"), items: rest });
    if (f.imports) groups.push(f.imports);
    return groups;
  }

  /** The desktop top bar's items in the top-nav shell: one per sidebar group (its label; a group without a label gives
   *  its own entries), at most `max` (6). Each opens the group's first entry; `current` is the item whose group holds
   *  the page (here: navId of the route). Below 1024px the bar hides them and the sidebar or tabs carry the menu. */
  function topNavItems(groups, here, max, top) {
    if (top && top.length) { // the layout's own top menu (nav.top): its links as they are, the open one marked
      var hit = top.filter(function (x) { return x.id === here; })[0];
      return { items: top.map(function (x) { return { id: x.id, label: x.label }; }), current: hit ? hit.id : null };
    }
    var out = [];
    (groups || []).forEach(function (g) {
      var leaves = flatNav(g.items).filter(function (x) { return x && x.id; });
      if (!leaves.length) return;
      if (g.label) out.push({ id: leaves[0].id, label: g.label, ids: leaves.map(function (x) { return x.id; }) });
      else leaves.forEach(function (x) { out.push({ id: x.id, label: x.label, ids: [x.id] }); });
    });
    out = out.slice(0, max || 6);
    var cur = out.filter(function (x) { return x.ids.indexOf(here) >= 0; })[0];
    return { items: out.map(function (x) { return { id: x.id, label: x.label }; }), current: cur ? cur.id : null };
  }

  /** The "Mulai di sini" entry with "<done>/<total>" (contract 0053 §5), or null while the org has no steps, hid them
   *  or has not answered yet. ob is GET /api/v1/onboarding. */
  function mulaiEntry(ob) {
    var steps = (ob && ob.steps) || [], done = steps.filter(function (x) { return x.state === "done"; }).length;
    if (!steps.length || ob.hidden) return null;
    return { id: "mulai", label: T("Mulai di sini"), icon: "star", count: done + "/" + steps.length };
  }
  /** Whether this person sets the business up (Mulai di sini is their checklist): the owner, the one role that may hide
   *  it (contract 0053 §3) and invite the team (0056 §4). A meta without the user's roles (an older kernel) keeps the
   *  checklist for everyone, as before. */
  function canSetUp(meta) {
    // one rule with the tour and Setujui (mulai.js ownerOrUnknown, loaded before this file)
    return RA.ownerOrUnknown ? RA.ownerOrUnknown(meta) : true;
  }

  /** The side-only sidebar: Beranda, Mulai di sini and the feature entries pinned on top, the layout's or the apps'
   *  groups below. */
  function sideNav(meta, features, counts, ob) {
    meta = meta || {};
    var groups = withWork(meta, navFromLayout(meta) || appGroups(meta)), f = featureNav(meta, features || {}, counts || {});
    if (f.imports) groups.push(f.imports);
    var mulai = canSetUp(meta) ? mulaiEntry(ob) : null;
    return { pinned: [{ id: "home", label: T("Beranda"), icon: "home" }].concat(mulai ? [mulai] : [], f.more), groups: groups };
  }

  /** layout.shell → the shell drawn: top-nav when named, side-only otherwise (side, pos and portal until they exist).
   *  A layout that names no shell but has a top menu (nav.top) gets the top bar: it asked for one. */
  function shellKind(meta) {
    var l = meta && meta.layout;
    if (l && l.shell === "top-nav") return "top-nav";
    return l && !l.shell && navTop(meta) ? "top-nav" : "side-only";
  }

  var DENSITIES = { compact: 1, standard: 1, comfortable: 1 };
  /** theme.density → data-density on <html>; standard when missing or unknown. */
  function densityOf(meta) {
    var d = meta && meta.theme && meta.theme.density;
    return DENSITIES[d] ? d : "standard";
  }

  /* Contract 0067: the theme the person sees (meta.theme.effective: their own pick, else the business theme) is
   * applied on top of the base look as inline custom properties on <html>, one per overridden token, for the mode in
   * use. Tokens a theme leaves alone keep the stylesheet's (Rangka or Juragan) values. */
  var FONT_FAMILIES = { inter: T("Inter"), "plus-jakarta-sans": T("Plus Jakarta Sans"), "nunito-sans": T("Nunito Sans"), "ibm-plex-sans": T("IBM Plex Sans"), "source-serif-4": T("Source Serif 4") };
  function effectiveTheme(meta) { var t = meta && meta.theme; return (t && t.effective) || t || {}; }
  /** {"--token": value} for the effective theme in light or dark: overridden tokens, the focus rings built from focus,
   *  and the font stacks of bundled fonts. overrides (optional) replaces the theme's own, e.g. a theme being tried. */
  function themeVars(meta, dark, overrides, font) {
    var eff = effectiveTheme(meta), over = overrides || eff.overrides || {}, out = {};
    Object.keys(over).sort().forEach(function (k) {
      var o = over[k], v = o && (dark ? o.dark : o.light);
      if (typeof v === "string" && v) out["--" + k] = v;
    });
    if (out["--focus"]) { out["--focus-ring"] = "0 0 0 2px " + out["--focus"]; out["--focus-soft"] = "inset 0 0 0 1px " + out["--focus"]; }
    var f = font || eff.font || {};
    if (FONT_FAMILIES[f.sans]) out["--font-sans"] = '"' + FONT_FAMILIES[f.sans] + '", ui-sans-serif, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif';
    if (FONT_FAMILIES[f.display]) out["--font-display"] = '"' + FONT_FAMILIES[f.display] + '", ui-sans-serif, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif';
    return out;
  }
  /** The Google Fonts stylesheet for the bundled fonts a theme uses (cached offline by sw.js), or "". */
  function fontHref(font) {
    var fams = [];
    ["sans", "display"].forEach(function (k) { var n = font && FONT_FAMILIES[font[k]]; if (n && fams.indexOf(n) < 0) fams.push(n); });
    if (!fams.length) return "";
    return "https://fonts.googleapis.com/css2?" + fams.map(function (n) { return "family=" + n.replace(/ /g, "+") + ":wght@400..700"; }).join("&") + "&display=swap";
  }
  /** Puts vars on <html>, removing the ones a previous call set; sets data-font while a theme font is in use. */
  function paintTheme(root, vars, font) {
    (root.__rkThemeVars || []).forEach(function (k) { if (!(k in vars)) root.style.removeProperty(k); });
    Object.keys(vars).forEach(function (k) { root.style.setProperty(k, vars[k]); });
    root.__rkThemeVars = Object.keys(vars);
    var href = fontHref(font), doc = root.ownerDocument;
    if (href && doc) {
      var link = doc.getElementById("rk-theme-font");
      if (!link) { link = doc.createElement("link"); link.id = "rk-theme-font"; link.rel = "stylesheet"; doc.head.appendChild(link); }
      if (link.getAttribute("href") !== href) link.setAttribute("href", href);
    }
    if (vars["--font-sans"]) root.setAttribute("data-font", "theme"); else root.removeAttribute("data-font");
  }
  /** Whether <html> shows the dark set now (data-theme, else the OS preference). */
  function isDark(root, global) {
    var t = root.getAttribute("data-theme");
    if (t) return t === "dark";
    return !!(global.matchMedia && global.matchMedia("(prefers-color-scheme: dark)").matches);
  }
  /** Repaints the effective theme of meta (or a theme being tried: {overrides, font}) for the current mode. */
  RA.paintTheme = function (meta, trying) {
    var root = global.document && global.document.documentElement;
    if (!root) return;
    var eff = effectiveTheme(meta);
    paintTheme(root, themeVars(meta, isDark(root, global), trying && trying.overrides, trying ? trying.font || {} : null), trying ? trying.font || {} : eff.font);
  };

  var THEMES = { light: 1, dark: 1, system: 1 };
  /** The colour mode: the person's own pick (light, dark or system), else the company theme's mode when it names one
   * (light or dark; its "system" is no preference), else light. */
  function themeOf(pick, meta) {
    if (THEMES[pick]) return pick;
    var pm = meta && meta.theme && meta.theme.personal && meta.theme.personal.mode;
    if (THEMES[pm]) return pm; // saved with the person's appearance (contract 0067 §4)
    var m = meta && meta.theme && meta.theme.mode;
    return m === "light" || m === "dark" ? m : "light";
  }
  /** The mode a work screen sets while it is open (screen theme, contract 0048 §6): light or dark above the person's
   *  pick and the company's mode (a shared kitchen TV stays dark), else null. */
  function screenMode(route, meta) {
    if (!route || route.kind !== "work") return null;
    var s = ((meta && meta.screens) || {})[route.screen];
    return s && (s.theme === "light" || s.theme === "dark") ? s.theme : null;
  }

  function lowerFirst(s) { return s ? s.charAt(0).toLowerCase() + s.slice(1) : s; }
  function recHash(model, name) { return "#/r/" + encodeURIComponent(model) + "/" + encodeURIComponent(name); }

  /** ⌘K groups: Halaman (every sidebar entry once, nav = sideNav(…)), Buat baru (layout.nav.create models the user may
   *  create; none while readOnly, i.e. a preview), Data (found: [{model, name, title}] from the record search, already
   *  matched by the server so filter: false), and Tanya Zafdoz when meta.features.ai (filter: false; hash null: the shell
   *  opens the ask bar with the query). Items: {id, label, sub, icon, hash}. */
  function commandGroups(meta, features, nav, found, readOnly) {
    meta = meta || {};
    nav = nav || { pinned: [], groups: [] };
    var models = meta.models || {}, seen = {}, pages = [], out = [];
    function add(it, sub) {
      if (seen[it.id]) return;
      seen[it.id] = true;
      pages.push({ id: it.id, label: it.label, sub: sub || undefined, icon: it.icon, hash: it.id === "home" ? homeHash(meta) || "#/" : "#/" + it.id });
    }
    (nav.pinned || []).forEach(function (it) { add(it, ""); });
    (navTop(meta) || []).forEach(function (it) { add(it, T("Menu atas")); });
    (nav.groups || []).forEach(function (g) { flatNav(g.items).forEach(function (it) { add(it, it.parent ? g.label + " · " + it.parent : g.label); }); });
    if (pages.length) out.push({ label: T("Halaman"), items: pages });
    var create = ((meta.layout && meta.layout.nav && meta.layout.nav.create) || []).filter(function (m) {
      return models[m] && !(models[m].can && models[m].can.create === false);
    });
    if (create.length && !readOnly) {
      out.push({ label: T("Buat baru"), items: create.map(function (m) {
        return { id: "new/" + m, label: "Buat " + lowerFirst(L(models[m].label) || m), icon: "add", hash: "#/r/" + m + "/new" };
      }) });
    }
    if (found && found.length) {
      out.push({ label: T("Data"), filter: false, items: found.map(function (r) {
        var title = String(r.title || r.name), kind = L((models[r.model] || {}).label) || r.model;
        return { id: "rec/" + r.model + "/" + r.name, label: title, sub: title === String(r.name) ? kind : kind + " · " + r.name,
          icon: (models[r.model] || {}).icon || "invoice", hash: recHash(r.model, r.name) };
      }) });
    }
    // unfiltered: whatever is typed stays visible here and becomes the question in the ask bar
    if (meta.features && meta.features.ai === true) out.push({ label: T("Tanya Zafdoz"), filter: false, items: [{ id: "ask", label: T("Tanya Zafdoz"), sub: "AI", icon: "spark", hash: null }] });
    return out;
  }

  /** The sidebar entry a route belongs to. With `home` (homeHash: the side-only sidebar's pinned Beranda), the home
   *  route and the home dashboard are "home". */
  function navId(route, home) {
    switch (route && route.kind) {
      case "home": return home ? "home" : null;
      case "dash": return home && home === "#/d/" + route.dash ? "home" : "d/" + route.dash;
      case "list": case "form": return "r/" + route.model;
      case "approvals": return "approvals";
      case "processes": case "process": return "proses";
      case "import": return "import/" + route.import;
      case "trash": return "sampah";
      case "dataRequests": return "permintaan-data";
      case "tasks": return "tugas";
      case "shared": return "dibagikan";
      case "schedules": return "kiriman";
      case "scheduled": return "terjadwal";
      case "reports": case "reportRun": return "laporan";
      case "catalogue": return "pengaturan/katalog";
      case "team": return "pengaturan/tim";
      case "appearance": return "pengaturan/tampilan";
      case "publicPages": return "pengaturan/publik";
      case "noticePrefs": return "pengaturan/notifikasi";
      case "fxRates": return "pengaturan/kurs";
      case "security": return "pengaturan/keamanan";
      case "language": return "pengaturan/bahasa";
      case "audit": return "pengaturan/audit";
      case "outletDevices": return "pengaturan/perangkat";
      case "mulai": return "mulai";
      case "work": return home && home === "#/w/" + route.screen ? "home" : "w/" + route.screen;
      default: return null;
    }
  }

  /** The installed app a route belongs to (its dashboard or menu model), else the first app with a page; null with none. */
  function appOf(meta, route) {
    var apps = ((meta && meta.apps) || []).filter(function (a) { return (a.dashboards || []).length || (a.menu || []).length; });
    var owns = function (a) {
      if (route && route.kind === "dash") return (a.dashboards || []).indexOf(route.dash) >= 0;
      if (route && (route.kind === "list" || route.kind === "form")) return (a.menu || []).some(function (g) { return menuModels(g).indexOf(route.model) >= 0; });
      return false;
    };
    return apps.filter(owns)[0] || apps[0] || null;
  }

  /** The org a user-menu entry names (the menu shows names; an org without a name shows its id). */
  function orgByLabel(orgs, label) {
    return (orgs || []).filter(function (o) { return o && (o.name || o.id) === label; })[0] || null;
  }

  /**
   * What the account menu offers for the installable app, from pwa.js state(): "update" when a new version waits,
   * then "install" (the browser can prompt) or "ios" (iPhone/iPad: how to add it from the Share sheet). An app that
   * already runs from the home screen offers no install.
   */
  function pwaMenu(s) {
    if (!s) return [];
    var out = [];
    if (s.updateReady) out.push("update");
    // web push through Rangka Cloud (contract 0074 §6): only offered when the parent says it can; "blocked" explains
    if (s.push === "off") out.push("push");
    else if (s.push === "on") out.push("push-off");
    else if (s.push === "blocked") out.push("push-blocked");
    if (!s.standalone) {
      if (s.installable) out.push("install");
      else if (s.iosHint) out.push("ios");
    }
    return out;
  }

  /** When a device copy was made, for "data terakhir dilihat …": "hari ini 14.05", "kemarin 09.30", else "8 Nov 2026 14.05" (local time). */
  function lastSeen(iso, now) {
    var d = new Date(iso);
    if (isNaN(d.getTime())) return "";
    var I = global.RangkaI18n;
    if (I) { // in the person's zone and language (contract 0125 §6)
      var yd = new Date(now.getTime() - 86400000);
      if (I.dayOf(d) === I.dayOf(now)) return T("hari ini {time}", { time: I.time(d) });
      if (I.dayOf(d) === I.dayOf(yd)) return T("kemarin {time}", { time: I.time(d) });
      return I.dateTime(d);
    }
    var hm = (d.getHours() < 10 ? "0" : "") + d.getHours() + "." + (d.getMinutes() < 10 ? "0" : "") + d.getMinutes();
    var day = function (x) { return x.getFullYear() + "-" + x.getMonth() + "-" + x.getDate(); };
    var y = new Date(now.getTime()); y.setDate(y.getDate() - 1);
    if (day(d) === day(now)) return "hari ini " + hm;
    if (day(d) === day(y)) return "kemarin " + hm;
    var M = ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"];
    return d.getDate() + " " + M[d.getMonth()] + " " + d.getFullYear() + " " + hm;
  }

  /**
   * The account menu's extra sections: "Mode" (Pakai / Ubah) when the person may propose changes (o.propose), then
   * "Aplikasi" from pwaMenu() keys (o.pwa). Items are {key, icon, label, on}; empty sections are left out.
   */
  function accountSections(o) {
    var out = [];
    if (o.propose) out.push({ heading: T("Mode"), items: [
      { key: "mode:pakai", icon: "eye", label: T("Pakai"), on: !o.ubah },
      { key: "mode:ubah", icon: "edit", label: T("Ubah tampilan dan data"), on: !!o.ubah }] });
    var app = (o.pwa || []).map(function (k) {
      return k === "update" ? { key: "app:update", icon: "download", label: T("Muat versi baru") }
        : k === "install" ? { key: "app:install", icon: "phone", label: T("Pasang aplikasi") }
        : k === "push" ? { key: "app:push", icon: "bell", label: T("Nyalakan notifikasi") }
        : k === "push-off" ? { key: "app:push-off", icon: "bell", label: T("Matikan notifikasi") }
        : k === "push-blocked" ? { key: "app:push-blocked", icon: "bell", label: T("Notifikasi diblokir") }
        : { key: "app:ios", icon: "phone", label: T("Pasang di layar utama") };
    });
    if (app.length) out.push({ heading: T("Aplikasi"), items: app });
    return out;
  }

  RA.L = L;
  RA.accountSections = accountSections;
  RA.pwaMenu = pwaMenu;
  RA.lastSeen = lastSeen;
  RA.orgByLabel = orgByLabel;
  RA.parseRoute = parseRoute;
  RA.homeHash = homeHash;
  RA.workItems = workItems;
  RA.workShell = workShell;
  RA.workBar = workBar;
  RA.queueBadgeFilter = queueBadgeFilter;
  RA.navGroups = navGroups;
  RA.topNavItems = topNavItems;
  RA.sideNav = sideNav;
  RA.canSetUp = canSetUp;
  RA.mulaiEntry = mulaiEntry;
  RA.shellKind = shellKind;
  RA.densityOf = densityOf;
  RA.themeOf = themeOf;
  RA.screenMode = screenMode;
  RA.themeVars = themeVars;
  RA.fontHref = fontHref;
  RA.commandGroups = commandGroups;
  RA.navFromLayout = navFromLayout;
  RA.hashQuery = hashQuery;
  RA.withHashQuery = withHashQuery;
  RA.navId = navId;
  RA.appOf = appOf;
  RA.menuModels = menuModels;
  RA.tabLinks = tabLinks;
  RA.flatNav = flatNav;

  /** The words an owner reads when the business cannot open (contract 0053 §5: a reason, never a blank page). A
   *  server error (5xx) or a page that broke while drawing says the records are safe and to try again; a refusal
   *  the kernel explains (4xx) keeps its own message. */
  function bootErrorText(err) {
    var st = err && err.status;
    // the role is limited to other addresses in this organisation (contract 0114 §5.2): signing out lets the person
    // enter another organisation of theirs, or come back from the office network
    if (st === 403 && err.code === "ip_not_allowed") return { title: T("Jaringan ini tidak diizinkan"), body: err.message, signOut: true };
    if (st && st < 500 && err.message) return { title: T("Usahamu belum bisa dibuka"), body: err.message };
    return { title: T("Usahamu belum bisa dibuka"), body: T("Sistem sedang sibuk atau ada gangguan sebentar. Catatanmu aman. Tunggu sebentar, lalu coba lagi.") };
  }
  RA.bootErrorText = bootErrorText;

  /* ================================================================ browser only from here */
  var React = global.React, ReactDOM = global.ReactDOM, R = global.Rangka;
  if (!React || !ReactDOM || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useRef = React.useRef;

  function cx() { return Array.prototype.filter.call(arguments, Boolean).join(" "); }

  /* ---------------------------------------------------------------- kernel adapter with 401 detection */
  var onExpired = null; // set by App while signed in
  var onBlocked = null; // set by App: a 403 ip_not_allowed answer (contract 0114 §5.2)
  function watchingFetch(url, init) {
    return global.fetch(url, init).then(function (res) {
      if (res.status === 403 && onBlocked) {
        res.clone().json().then(function (b) { if (b && b.error && b.error.code === "ip_not_allowed" && onBlocked) onBlocked(b.error.message || ""); }, function () {});
      }
      if (res.status === 401 && !/\/auth\/(login|logout)$/.test(String(url))) {
        // a session that ended takes the device's copy of its pages with it (readcache.js)
        if (RA.readCache) RA.readCache.clear();
        // a session that now waits for its second step (contract 0100 §4) opens the dialog at that step
        if (onExpired) res.clone().json().then(function (b) { onExpired(RA.secondStepOf ? RA.secondStepOf(b) : ""); }, function () { onExpired(""); });
      }
      return res;
    });
  }
  // Pages read from the device copy while there is no connection (readcache.js): the time of the copy on screen, and
  // the App's listeners for "shown from the copy" / "the server answers again".
  var lastStale = null, staleImpl = null, freshImpl = null;
  var api = global.RangkaAppAPI({ baseUrl: "", fetch: watchingFetch, readCache: RA.readCache || null,
    onStale: function (at) { lastStale = at; if (staleImpl) staleImpl(at); },
    onFresh: function () { if (!lastStale) return; lastStale = null; if (freshImpl) freshImpl(); } });

  /* ---------------------------------------------------------------- record cache (feeds the engine's lookup) */
  function makeCache(onChange) {
    var recs = {}, pending = {}, eng = null;
    function key(m, n) { return m + "\u0000" + n; }
    var cache = {
      setEngine: function (e) { eng = e; },
      lookup: function (model, name) { return name == null ? null : recs[key(model, name)] || null; },
      put: function (model, rec) { if (rec && rec.name != null) { recs[key(model, rec.name)] = rec; onChange(); } return rec; },
      fetch: function (model, name) {
        var k = key(model, name);
        if (!pending[k]) {
          pending[k] = api.get(model, name).then(function (rec) { delete pending[k]; return cache.put(model, rec); },
            function (e) { delete pending[k]; throw e; });
        }
        return pending[k];
      },
      /** Cached title, else the name; fetches the record in the background so the next render has the title. */
      title: function (model, name) {
        if (name == null || name === "") return "";
        var rec = recs[key(model, name)];
        if (rec) return (eng && eng.title(model, rec)) || String(name);
        cache.fetch(model, name).then(null, function () {});
        return String(name);
      },
      clear: function () { recs = {}; pending = {}; }
    };
    return cache;
  }

  /* ---------------------------------------------------------------- navigation and toasts */
  var toastImpl = null;
  RA.navigate = function (hash) {
    hash = String(hash || "#/");
    if (hash.charAt(0) !== "#") hash = "#" + (hash.charAt(0) === "/" ? "" : "/") + hash;
    var q = hashQuery(global.location.hash); // Ubah and preview survive moving around (and a reload)
    if (hash.indexOf("?") < 0 && (q.ubah || q.preview)) hash = withHashQuery(hash, q);
    if (global.location.hash === hash) return;
    global.location.hash = hash;
  };
  RA.toast = function (tone, title, body, opts) { if (toastImpl) toastImpl(tone, title, body, opts); };
  RA.route = parseRoute(global.location.hash);
  RA.Ctx = React.createContext(null);
  RA.api = api;

  // Only a mode the person picked is stored. The old key also held the "system" default written on every load, so it
  // is dropped rather than read: people who never picked now get the company theme's mode, else light.
  var THEME_KEY = "rk.app.theme";
  function readThemePick() {
    try { global.localStorage.removeItem("rk-app-theme"); return global.localStorage.getItem(THEME_KEY); } catch (e) { return null; }
  }
  function writeThemePick(t) { try { global.localStorage.setItem(THEME_KEY, t); } catch (e) {} }
  var COLLAPSE_KEY = "rk.sidebar.collapsed";
  function readCollapsed() { try { return global.localStorage.getItem(COLLAPSE_KEY) === "1"; } catch (e) { return false; } }
  function writeCollapsed(on) { try { global.localStorage.setItem(COLLAPSE_KEY, on ? "1" : "0"); } catch (e) {} }
  var PHONE = "(max-width: 767px)"; // tokens.json breakpoint: phone below 768px
  function isPhone() { return !!(global.matchMedia && global.matchMedia(PHONE).matches); }
  /** True at phone width (≤ 767px), kept up to date. */
  function usePhone() {
    var ps = useState(isPhone()), phone = ps[0], setPhone = ps[1];
    useEffect(function () {
      if (!global.matchMedia) return undefined;
      var mq = global.matchMedia(PHONE), on = function () { setPhone(mq.matches); };
      if (mq.addEventListener) mq.addEventListener("change", on); else mq.addListener(on);
      return function () { if (mq.removeEventListener) mq.removeEventListener("change", on); else mq.removeListener(on); };
    }, []);
    return phone;
  }
  function titleCase(id) { return String(id || "").split(/[-_]/).filter(Boolean).map(function (w) { return w.charAt(0).toUpperCase() + w.slice(1); }).join(" "); }
  function siteName(meta, me) {
    var org = (me && me.org) || (meta && meta.org);
    if (me && me.org && me.orgName && me.orgName !== me.org) return me.orgName;
    var o = ((me && me.orgs) || []).filter(function (x) { return x.id === org; })[0];
    if (o && o.name && o.name !== o.id) return o.name;
    if (org) return titleCase(org);
    var first = ((meta && meta.apps) || [])[0];
    return first ? L(first.title) || first.name : "Rangka";
  }

  /* ---------------------------------------------------------------- sign-in form (screen and dialog) */
  function SignInForm(p) {
    var es = useState(p.email || ""), email = es[0], setEmail = es[1];
    var ps = useState(""), pw = ps[0], setPw = ps[1];
    var er = useState(null), err = er[0], setErr = er[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    function go(e) {
      if (e) e.preventDefault();
      if (busy) return;
      setBusy(true);
      setErr(null);
      api.login(email, pw).then(function (b) {
        setBusy(false);
        // a second step (contract 0100 §4): the kernel holds a pending session until the code or the enrolment
        var step = RA.signInStep ? RA.signInStep(b) : "";
        if (step && p.onStep) p.onStep(step, email, RA.stepMethods ? RA.stepMethods(b) : null); else p.onDone();
      }, function (x) {
        setBusy(false);
        setErr(x.status === 401 ? T("Email atau kata sandi salah") : x.status === 0 ? T("Tidak bisa terhubung ke server. Coba lagi.") : x.message);
      });
    }
    return h("form", { className: "ap-signin-form", onSubmit: go, noValidate: true },
      err ? h(R.Alert, { tone: "bad", title: err }) : null,
      h(R.Field, { id: p.idPrefix + "-email", label: T("Email"), type: "email", value: email, autoComplete: "username", autoFocus: !p.email, required: true,
        onChange: function (e) { setEmail(e.target.value); } }),
      h(R.Field, { id: p.idPrefix + "-password", label: T("Kata sandi"), type: "password", value: pw, autoComplete: "current-password", autoFocus: !!p.email, required: true,
        onChange: function (e) { setPw(e.target.value); } }),
      h(R.Button, { variant: "primary", type: "submit", size: "lg", loading: busy, disabled: busy }, T("Masuk")));
  }

  /** The directory sign-in form of an organisation (contract 0153 §8): user name and password posted to its
   *  /auth/ldap/<org>/login; a second step continues like the password form's. */
  function LdapSignInForm(p) {
    var us = useState(""), user = us[0], setUser = us[1];
    var ps = useState(""), pw = ps[0], setPw = ps[1];
    var er = useState(null), err = er[0], setErr = er[1];
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    function go(e) {
      if (e) e.preventDefault();
      if (busy) return;
      setBusy(true);
      setErr(null);
      var loc = global.location || {};
      api.ldapLogin(p.provider.href, user, pw, (loc.pathname || "/app/") + (loc.search || "")).then(function (b) {
        setBusy(false);
        var step = RA.signInStep ? RA.signInStep(b) : "";
        if (step && p.onStep) p.onStep(step, user, RA.stepMethods ? RA.stepMethods(b) : null); else p.onDone();
      }, function (x) {
        setBusy(false);
        setErr(x.status === 401 ? T("Nama pengguna atau kata sandi salah") : x.status === 0 ? T("Tidak bisa terhubung ke server. Coba lagi.") : x.message);
      });
    }
    return h("form", { className: "ap-signin-form ap-signin-ldap", onSubmit: go, noValidate: true, "aria-label": "Masuk dengan " + p.provider.label },
      err ? h(R.Alert, { tone: "bad", title: err }) : null,
      h(R.Field, { id: p.idPrefix + "-ldap-user", label: T("Nama pengguna"), value: user, autoComplete: "username", autoFocus: true, required: true,
        hint: T("Nama pengguna akun kantormu, bukan email."), onChange: function (e) { setUser(e.target.value); } }),
      h(R.Field, { id: p.idPrefix + "-ldap-password", label: T("Kata sandi"), type: "password", value: pw, autoComplete: "current-password", required: true,
        onChange: function (e) { setPw(e.target.value); } }),
      h(R.Button, { variant: "primary", type: "submit", size: "lg", loading: busy, disabled: busy }, "Masuk dengan " + p.provider.label),
      h("button", { type: "button", className: "ap-signin-owner", onClick: p.onBack }, T("Cara masuk lain")));
  }

  /** Where an upstream sign-in returns to: the page the person is on (the hash stays on this side). */
  function upstreamHref(id) {
    var loc = global.location || {}, to = (loc.pathname || "/app/") + (loc.search || "");
    return "/auth/upstream/" + encodeURIComponent(id) + "/start?to=" + encodeURIComponent(to);
  }

  /** Where an organisation's SAML sign-in starts (contract 0096 §2.1), returning to the page the person is on. */
  function samlHref(href) {
    var loc = global.location || {}, to = (loc.pathname || "/app/") + (loc.search || "");
    return href + "?to=" + encodeURIComponent(to);
  }

  /** How long the sign-in screen waits for /auth/providers before it shows the password form alone. */
  var PROVIDERS_WAIT_MS = 5000;

  /** The ways to sign in, from /auth/providers (contract 0042 §6): provider buttons first, then the password form
   *  when allowed; under "owners" the form sits behind "Masuk sebagai pemilik". When the kernel has not answered
   *  within PROVIDERS_WAIT_MS the password form shows alone, as for a kernel without the endpoint. */
  function SignInOptions(p) {
    var ps = useState(null), prov = ps[0], setProv = ps[1];
    var os = useState(false), ownerForm = os[0], setOwnerForm = os[1];
    var ls = useState(null), ldapProv = ls[0], setLdapProv = ls[1]; // the directory whose form is open (contract 0153)
    var ss = useState(p.initialStep ? { step: p.initialStep, email: p.email, methods: null } : null), step = ss[0], setStep = ss[1]; // {step, email, methods} while a second step is asked
    function restart() { api.logout().then(null, function () {}); setStep(null); }
    useEffect(function () {
      var live = true, settled = false, timer;
      function settle(x) { global.clearTimeout(timer); if (live && !settled) { settled = true; setProv(x); } }
      timer = global.setTimeout(function () { settle({ password: true, upstream: [], saml: [] }); }, PROVIDERS_WAIT_MS);
      api.providers().then(settle);
      return function () { live = false; global.clearTimeout(timer); };
    }, []);
    // contract 0127: offered when the kernel has passkeys, this page's host fits its relying party, and the browser can
    var passkeys = !!(prov && prov.passkeys && RA.passkeysHere && RA.passkeysHere(prov.passkeyRpId));
    if (step && step.step === "two_factor" && RA.TwoFactorStep) {
      return h("div", { className: "ap-signin-options" }, h("h2", { className: "ap-signin-step" }, T("Verifikasi dua langkah")),
        h(RA.TwoFactorStep, { key: passkeys ? "pk" : "code", api: api, idPrefix: p.idPrefix, methods: step.methods, passkeys: passkeys, onDone: function () { p.onDone(); }, onRestart: restart }));
    }
    if (step && step.step === "two_factor_enrol" && RA.TwoFactorEnrol) {
      // the enrolment may offer a passkey: wait for /auth/providers before it starts (it may mail a code at once)
      if (!prov) return h("div", { className: "ap-signin-wait", role: "status", "aria-busy": "true" }, h(R.Spinner, null));
      return h("div", { className: "ap-signin-options" }, h("h2", { className: "ap-signin-step" }, T("Aktifkan verifikasi dua langkah")),
        h("p", { className: "ap-muted" }, T("Peranmu wajib memakai verifikasi dua langkah. Siapkan sekarang, sekali saja.")),
        h(RA.TwoFactorEnrol, { api: api, email: step.email, idPrefix: p.idPrefix + "-enrol", passkeys: passkeys, onDone: function () { p.onDone(); }, onCancel: restart }));
    }
    if (!prov) return h("div", { className: "ap-signin-wait", role: "status", "aria-busy": "true" }, h(R.Spinner, null));
    var onStep = function (st, em, methods) { setStep({ step: st, email: em, methods: methods }); };
    if (ldapProv) {
      return h("div", { className: "ap-signin-options" },
        h(LdapSignInForm, { idPrefix: p.idPrefix, provider: ldapProv, onDone: p.onDone, onStep: onStep, onBack: function () { setLdapProv(null); } }));
    }
    var form = h(SignInForm, { idPrefix: p.idPrefix, email: p.email, onDone: p.onDone, onStep: onStep });
    var passkeyBtn = passkeys && RA.PasskeySignInButton
      ? h(RA.PasskeySignInButton, { key: "passkey", api: api, onDone: function () { p.onDone(); } }) : null;
    var buttons = prov.upstream.map(function (u) {
      return h("a", { key: u.id, className: "rk-btn rk-btn-primary rk-btn-lg ap-signin-upstream", href: upstreamHref(u.id) }, "Masuk dengan " + u.label);
    }).concat((prov.saml || []).map(function (x) {
      return h("a", { key: "saml-" + x.org, className: "rk-btn rk-btn-primary rk-btn-lg ap-signin-upstream ap-signin-saml", href: samlHref(x.href) }, "Masuk dengan " + x.label);
    })).concat((prov.ldap || []).map(function (x) {
      return h("button", { key: "ldap-" + x.org, type: "button", className: "rk-btn rk-btn-primary rk-btn-lg ap-signin-upstream ap-signin-ldap-open",
        onClick: function () { setLdapProv(x); } }, "Masuk dengan " + x.label);
    }));
    var showForm = prov.password === true || (prov.password === "owners" && ownerForm);
    var ownerLink = prov.password === "owners" && !ownerForm
      ? h("button", { type: "button", className: "ap-signin-owner", onClick: function () { setOwnerForm(true); } }, T("Masuk sebagai pemilik")) : null;
    return h("div", { className: "ap-signin-options" }, buttons,
      buttons.length && showForm ? h("div", { className: "ap-signin-or", role: "separator" }, "atau") : null,
      showForm ? form : null, ownerLink,
      passkeyBtn && (showForm || buttons.length) ? h("div", { className: "ap-signin-or", role: "separator" }, T("atau")) : null, passkeyBtn);
  }

  function SignInScreen(p) {
    return h("div", { className: "ap-signin" }, h(R.AuthLayout, { title: T("Masuk ke akunmu"), subtitle: T("Pakai email dan kata sandi akunmu."),
      footer: [h("span", { key: "id" }, T("Rangka ID"))] },
      h(SignInOptions, { idPrefix: "ap-signin", onDone: p.onDone, initialStep: p.step || null })));
  }

  function SignInDialog(p) {
    return h(React.Fragment, null, h("div", { className: "rk-scrim ap-signin-scrim" }),
      h("div", { className: "rk-dialog ap-signin-dialog", role: "dialog", "aria-modal": "true", "aria-labelledby": "ap-expired-t" },
        h("div", { className: "rk-dialog-head" }, h("h2", { id: "ap-expired-t" }, p.step ? T("Lanjutkan dengan verifikasi dua langkah") : T("Sesi kamu berakhir"))),
        h("div", { className: "rk-dialog-main" },
          h("p", { className: "ap-muted" }, T("Masuk lagi untuk melanjutkan. Halaman dan isian yang belum disimpan tetap ada.")),
          h(SignInOptions, { idPrefix: "ap-expired", email: p.email, onDone: p.onDone, initialStep: p.step || null }))));
  }

  /* ---------------------------------------------------------------- views */
  var VIEWS = { list: "ListView", form: "FormView", dash: "DashboardView", approvals: "ApprovalInbox", import: "ImportWizard", processes: "ProcessList", process: "ProcessView", catalogue: "CataloguePage", team: "TeamPage", appearance: "AppearancePage", publicPages: "PublicPagesPage", noticePrefs: "NoticePrefsPage", security: "SecurityPage", language: "LanguagePage", audit: "AuditPage", outletDevices: "OutletDevicesPage", work: "WorkScreenView", mulai: "MulaiPage", trash: "TrashPage", dataRequests: "DataRequestsPage", tasks: "TasksPage", schedules: "SchedulesPage", scheduled: "ScheduledPage", shared: "SharedPage", bulkEdit: "BulkEditPage", reports: "ReportsPage", reportRun: "ReportRunPage", fxRates: "KursPage" };

  function Placeholder(p) {
    return h("div", { className: "rk-shell-content" }, h(R.EmptyState, { title: p.title, actions: p.home ? h(R.Button, { onClick: function () { RA.navigate(p.home); } }, T("Ke beranda")) : null }, p.children));
  }

  function routeKnown(route, meta, features) {
    if (route.kind === "list" || route.kind === "form") return !!(meta.models || {})[route.model];
    if (route.kind === "dash") return !!(meta.dashboards || {})[route.dash];
    if (route.kind === "import") return !!(meta.imports || {})[route.import];
    if (route.kind === "work") return !!(meta.screens || {})[route.screen];
    if (route.kind === "processes" || route.kind === "process") return !!(features && features.processes);
    if (route.kind === "trash") return !!(features && features.trash);
    if (route.kind === "dataRequests") return !!(features && features.dataRequests);
    if (route.kind === "tasks") return !!(features && features.tasks);
    if (route.kind === "scheduled") return !!(features && features.reminders);
    if (route.kind === "shared") return !!(features && features.follow);
    if (route.kind === "reports") return route.report ? !!(meta.reports || {})[route.report] : Object.keys(meta.reports || {}).length > 0;
    // the catalogue and Tim pages answer "no access" themselves
    return route.kind === "approvals" || route.kind === "schedules" || route.kind === "bulkEdit" || route.kind === "reportRun" || route.kind === "catalogue" || route.kind === "team" || route.kind === "appearance" || route.kind === "publicPages" || route.kind === "noticePrefs" || route.kind === "security" || route.kind === "language" || route.kind === "audit" || route.kind === "outletDevices" || route.kind === "mulai" || route.kind === "fxRates";
  }

  function Page(p) {
    var route = p.route, meta = p.meta;
    if (route.kind === "home") return null;
    if (route.kind === "notfound" || !routeKnown(route, meta, p.features)) return h(Placeholder, { title: T("Halaman tidak ditemukan"), home: p.home }, T("Alamat ini tidak cocok dengan halaman mana pun."));
    var View = RA[VIEWS[route.kind]];
    if (typeof View !== "function") return h(Placeholder, { title: T("Halaman ini belum tersedia"), home: p.home }, T("Bagian ini sedang disiapkan."));
    return h(View, { route: route, readOnly: !!p.readOnly });
  }

  /* ---------------------------------------------------------------- the sidebar in Ubah: the menu as layout nav.side */
  function UbahSidebar(p) {
    var meta = p.meta, u = p.u, models = meta.models || {}, dashes = meta.dashboards || {};
    var side = RA.menuSide(meta);
    var ds = useState(false), adding = ds[0], setAdding = ds[1];
    var rs = useState(null), renaming = rs[0], setRenaming = rs[1]; // {g, text}
    var escRef = useRef(false); // Escape: the blur that follows cancels instead of saving
    function itemOf(it) {
      if (it && Array.isArray(it.items)) return { id: null, label: (L(it.label) || T("Sub-menu")) + " (" + it.items.length + ")", icon: it.icon || "list" }; // moved and hidden as one
      var to = String((it && it.to) || ""), k = to.slice(0, to.indexOf(":")), n = to.slice(to.indexOf(":") + 1);
      if (k === "model") return { id: "r/" + n, label: L(it.label) || L((models[n] || {}).label) || n, icon: it.icon || (models[n] || {}).icon || "invoice" };
      if (k === "dashboard") return { id: "d/" + n, label: L(it.label) || L((dashes[n] || {}).label) || n, icon: it.icon || "dashboard" };
      return { id: null, label: L(it.label) || to, icon: it.icon || "link" };
    }
    function save(next) {
      return u.quiet(u.menu(function (f) { return RA.opsMenu(f.name, next, f.existing, f.config); }));
    }
    function moveItem(g, i, d) {
      var next = side.map(function (x) { return Object.assign({}, x, { items: (x.items || []).slice() }); });
      next[g].items = RA.moveItem(next[g].items, i, i + d);
      save(next);
    }
    function hide(g, i) {
      var next = side.map(function (x, j) { return Object.assign({}, x, { items: (x.items || []).filter(function (_, k) { return j !== g || k !== i; }) }); })
        .filter(function (x) { return x.items.length; });
      save(next);
    }
    function rename() {
      var r = renaming, cancelled = escRef.current;
      escRef.current = false;
      setRenaming(null);
      if (cancelled || !r || r.text.trim() === L(side[r.g].group)) return;
      var next = side.map(function (x, j) {
        if (j !== r.g) return x;
        var n = Object.assign({}, x);
        if (r.text.trim()) n.group = { id: r.text.trim() }; else delete n.group;
        return n;
      });
      save(next);
    }
    function addTable(spec) {
      var apps = (meta.apps || []).filter(function (a) { return (a.menu || []).length; });
      var app = (apps[apps.length - 1] || (meta.apps || [])[0] || {}).name;
      var home = RA.tableHome(meta, p.route && p.route.model, app);
      return u.menu(function (f) { return RA.opsAddTable(meta, f, home, spec); });
    }
    var more = navGroups({ imports: meta.imports }, p.features, p.counts); // Persetujuan and Impor data stay as they are
    var dis = !!u.busy;
    return h("aside", { className: "rk-side ap-ubah-side", "aria-label": "Navigasi " + p.name },
      p.switcher // side-only: the same business switcher as the Sidebar, so theme, apps, org and Keluar stay reachable
        ? h("button", { type: "button", className: "rk-side-head rk-side-switch", onClick: p.switcher.onClick },
          h("span", { className: "rk-side-mark", "aria-hidden": "true" }),
          h("span", { className: "g" }, h("b", null, p.switcher.title), h("small", null, T("Ubah menu"))), h(R.Icon, { name: "updown" }))
        : h("div", { className: "rk-side-head" }, h("span", { className: "tile", style: { background: "var(--brand)" } }, h(R.Icon, { name: "store" })),
          h("span", { className: "g" }, h("b", null, p.name), h("small", null, T("Ubah menu")))),
      h("nav", null, side.map(function (g, gi) {
        var items = g.items || [];
        var label = L(g.group);
        return h("div", { key: gi, className: "rk-navgroup ap-ubah-navgroup" },
          renaming && renaming.g === gi
            ? h("input", { className: "ap-ubah-rename", "aria-label": T("Nama grup"), value: renaming.text, autoFocus: true,
              onChange: function (e) { setRenaming({ g: gi, text: e.target.value }); }, onBlur: rename,
              onKeyDown: function (e) { if (e.key === "Enter") { e.preventDefault(); e.target.blur(); } if (e.key === "Escape") { escRef.current = true; e.target.blur(); } } })
            : h("button", { type: "button", className: "ap-ubah-group", disabled: dis, title: T("Ganti nama grup"), onClick: function () { setRenaming({ g: gi, text: label }); } },
              label || T("Tanpa nama"), h(R.Icon, { name: "edit" })),
          items.map(function (it, i) {
            var x = itemOf(it);
            return h("div", { key: i, className: "ap-ubah-navitem" + (x.id && x.id === p.current ? " on" : "") },
              h("a", { href: x.id ? "#/" + x.id : "#", className: "rk-navlink", "aria-current": x.id && x.id === p.current ? "page" : undefined,
                onClick: function (e) { e.preventDefault(); if (x.id) p.onNavigate(x.id); } }, h(R.Icon, { name: x.icon }), h("span", { className: "l", title: x.label }, x.label)),
              h("span", { className: "ap-ubah-tools" },
                h(R.IconButton, { icon: "arrowup", label: T("Naik"), disabled: dis || i === 0, onClick: function () { moveItem(gi, i, -1); } }),
                h(R.IconButton, { icon: "arrowdown", label: T("Turun"), disabled: dis || i === items.length - 1, onClick: function () { moveItem(gi, i, 1); } }),
                h(R.IconButton, { icon: "eye", label: T("Sembunyikan"), disabled: dis, onClick: function () { hide(gi, i); } })));
          }));
      }),
      h("div", { className: "ap-ubah-navadd" }, h(R.Button, { icon: "add", disabled: dis, onClick: function () { setAdding(true); } }, T("Tambah tabel"))),
      more.map(function (g) {
        return h("div", { key: "m" + g.label, className: "rk-navgroup" }, h("p", null, g.label), g.items.map(function (it) {
          return h("a", { key: it.id, href: "#/" + it.id, className: "rk-navlink", "aria-current": it.id === p.current ? "page" : undefined,
            onClick: function (e) { e.preventDefault(); p.onNavigate(it.id); } }, h(R.Icon, { name: it.icon }), it.label, it.count ? h("span", { className: "rk-count" }, it.count) : null);
        }));
      })),
      p.footer || null,
      adding ? h(RA.AddTableDialog, { onClose: function () { setAdding(false); }, onSubmit: addTable }) : null);
  }

  /* ---------------------------------------------------------------- ⌘K: pages, create, records */
  /** CommandMenu over commandGroups(); typing searches the records of every model in the sidebar (first 5 each). */
  function CommandPalette(p) {
    var fs = useState([]), found = fs[0], setFound = fs[1];
    var seq = useRef(0), timer = useRef(null);
    useEffect(function () { return function () { seq.current++; clearTimeout(timer.current); }; }, []);
    var models = p.meta.models || {}, searchable = [];
    [].concat.apply([], p.nav.groups.map(function (g) { return flatNav(g.items); })).forEach(function (it) {
      var m = it.id.indexOf("r/") === 0 ? it.id.slice(2) : null;
      if (m && models[m] && searchable.indexOf(m) < 0 && !(models[m].can && models[m].can.read === false)) searchable.push(m);
    });
    function onQuery(q) {
      var s = ++seq.current;
      clearTimeout(timer.current);
      q = q.trim();
      if (!q) { setFound([]); return; }
      timer.current = setTimeout(function () {
        Promise.all(searchable.map(function (m) {
          return p.api.list(m, { q: q, limit: 5 }).then(function (r) {
            return ((r && r.data) || []).slice(0, 5).map(function (rec) { return { model: m, name: rec.name, title: (p.eng && p.eng.title(m, rec)) || rec.name }; });
          }, function () { return []; });
        })).then(function (lists) { if (s === seq.current) setFound([].concat.apply([], lists)); });
      }, 200);
    }
    var groups = commandGroups(p.meta, p.features, p.nav, found, p.readOnly).map(function (g) {
      return { label: g.label, filter: g.filter, items: g.items.map(function (it) {
        return Object.assign({}, it, { onSelect: function (q) { if (it.hash) RA.navigate(it.hash); else if (p.onAsk) p.onAsk(q); } });
      }) };
    });
    // the keyboard shortcut map (contract 0147 §2), from ⌘K as well as "?"
    if (RA.openShortcutMap) groups.push({ label: T("Bantuan"), items: [{ id: "keys", label: T("Pintasan keyboard"), icon: "help", kbd: "?",
      onSelect: function () { setTimeout(RA.openShortcutMap, 0); } }] });
    return h(R.CommandMenu, { groups: groups, ask: false, onQuery: onQuery, placeholder: T("Cari halaman atau data, atau buat baru…"), onClose: p.onClose });
  }

  /* ---------------------------------------------------------------- the business switcher's menu */
  /** R.Menu under the sidebar's switcher (p.at: its rect); closes on a pick, a click outside it or Escape. */
  function SwitcherMenu(p) {
    var ref = useRef(null);
    useEffect(function () {
      function down(e) {
        if (ref.current && ref.current.contains(e.target)) return;
        if (e.target.closest && e.target.closest(".rk-side-switch, .ap-wme")) return; // the switcher toggles it itself
        p.onClose();
      }
      function key(e) { if (e.key === "Escape") p.onClose(); }
      global.document.addEventListener("mousedown", down);
      global.document.addEventListener("keydown", key);
      return function () { global.document.removeEventListener("mousedown", down); global.document.removeEventListener("keydown", key); };
    }, []);
    var top = Math.round(p.at.bottom + 4), left = Math.max(8, Math.round(p.at.left));
    // p.at.up (the work rail's account button at the bottom): the menu grows upwards from p.at.top
    var style = p.at.up ? { bottom: Math.round(Math.max(8, global.innerHeight - p.at.top)) + "px", left: left + "px", maxHeight: "calc(100vh - 16px)", overflowY: "auto" }
      : { top: top + "px", left: left + "px", maxHeight: "calc(100vh - " + (top + 8) + "px)", overflowY: "auto" };
    return h("div", { ref: ref, className: "ap-switch-menu" },
      h(R.Menu, { float: true, items: p.items, onClose: p.onClose, style: style }));
  }

  /* ---------------------------------------------------------------- the signed-in app */
  function App(p) {
    var boot = p.boot, me = p.me, setMe = p.setMe;
    var rs = useState(parseRoute(global.location.hash)), route = rs[0], setRoute = rs[1];
    var ts = useState(readThemePick), themePick = ts[0], setThemePick = ts[1];
    var tt = useState([]), toasts = tt[0], setToasts = tt[1];
    var xs = useState(false), expired = xs[0], setExpired = xs[1];
    var bls = useState(""), blocked = bls[0], setBlocked = bls[1]; // the message of a 403 ip_not_allowed
    var ns = useState(false), navOpen = ns[0], setNavOpen = ns[1];
    var ms = useState(boot.meta), meta = ms[0], setMeta = ms[1];
    var theme = screenMode(route, meta) || themeOf(themePick, meta);
    var es = useState(boot.eng), eng = es[0], setEng = es[1];
    var fs = useState(boot.features), features = fs[0], setFeatures = fs[1];
    var cr = useState(0), setCacheRev = cr[1];
    var acs = useState(0), approvalCount = acs[0], setApprovalCount = acs[1];
    var tcs = useState(0), taskCount = tcs[0], setTaskCount = tcs[1]; // Tugas saya's open count (contract 0113 §8)
    // the welcome tour's state for this person ("seen", "skipped", null): Beranda offers it again while skipped
    var kns = useState(null), kenalan = kns[0], setKenalan = kns[1];
    // the notifications of the top bar (contract 0066 §4.1): the person's inbox, live over SSE
    var notices = RA.useNotices ? RA.useNotices({ api: api, me: me, toast: function (a, b, c, d) { toast(a, b, c, d); },
      navigate: function (href) { RA.navigate(href); } }) : null;
    var sws = useState(false), switching = sws[0], setSwitching = sws[1];
    var ubs = useState(!!boot.ubah), ubah = ubs[0], setUbah = ubs[1];
    var pvs = useState(boot.previewCs || null), previewCs = pvs[0], setPreviewCs = pvs[1];
    var cds = useState(null), card = cds[0], setCard = cds[1]; // {cs} | {list: true}
    var ubz = useState(false), ubahBusy = ubz[0], setUbahBusy = ubz[1];
    var rvs = useState(0), rev = rvs[0], setRev = rvs[1]; // bumped after an apply, undo or preview change: the view remounts
    var cls = useState(readCollapsed()), collapsed = cls[0], setCollapsed = cls[1];
    var cms = useState(false), cmdOpen = cms[0], setCmdOpen = cms[1];
    var sms = useState(null), switchAt = sms[0], setSwitchAt = sms[1]; // the switcher's rect while its menu is open
    var pws = useState(RA.pwa ? RA.pwa.state() : null), pwa = pws[0], setPwa = pws[1]; // pwa.js: online, install, update
    var sas = useState(lastStale), staleAt = sas[0], setStaleAt = sas[1]; // the time of the device copy on screen
    // no connection, or a page shown from the device copy: the app reads only until the server answers again
    var offline = !!staleAt || !!(pwa && !pwa.online);
    var phone = usePhone();
    // tablet portrait (768-1023): the sidebar is the icon rail; its unfold button floats the full sidebar over the page
    // layout.responsive (contract 0038): tablet rail (default) | sidebar | drawer, phone drawer (default) | tabs
    var bp = R.useBreakpoint ? R.useBreakpoint() : "desktop";
    var resp = (meta && meta.layout && meta.layout.responsive) || {};
    var tabletMode = resp.tablet === "sidebar" || resp.tablet === "drawer" ? resp.tablet : "rail";
    var rail = bp === "tablet-portrait" && tabletMode === "rail";
    var drawerNav = phone || (bp === "tablet-portrait" && tabletMode === "drawer"); // the sidebar opens over the page
    var ros = useState(false), railOpen = ros[0], setRailOpen = ros[1];
    var cacheRef = useRef(boot.cache);
    var featRef = useRef(features);
    featRef.current = features;
    // Mulai di sini (contract 0053 §5): GET /api/v1/onboarding, read again on every navigation
    var obs = useState(null), ob = obs[0], setOb = obs[1];
    var obPrev = useRef(null);
    // tur sorotan (contract 0053 §7): the person's tour states, loaded once per org
    var tours = useRef(null);
    var ctxRef = useRef(null); // the newest ctx, for a tour started from an older render's handler

    /** opts (optional): {action, onAction} adds a button to the toast (it then stays 10 s). */
    function toast(tone, title, body, opts) {
      var id = Date.now() + Math.random();
      opts = opts || {};
      setToasts(function (t) { return t.concat([{ id: id, tone: tone || "info", title: title, body: body, action: opts.action, onAction: opts.onAction }]).slice(-3); });
      setTimeout(function () { setToasts(function (t) { return t.filter(function (x) { return x.id !== id; }); }); }, opts.action ? 10000 : 5000);
    }
    function dropToast(id) { setToasts(function (x) { return x.filter(function (y) { return y.id !== id; }); }); }

    useEffect(function () {
      boot.cacheListener.fn = function () { setCacheRev(function (x) { return x + 1; }); };
      onExpired = function (step) { setExpired(function (prev) { return RA.nextExpired ? RA.nextExpired(prev, step) : step || true; }); };
      onBlocked = function (msg) { setBlocked(msg || T("Peranmu di usaha ini hanya bisa dipakai dari jaringan yang diizinkan pemilik usaha.")); };
      // the kernel ended the event stream: its session ended, perhaps from another device (contract 0114 §4)
      var offEnd = RA.events && RA.events.onEnd ? RA.events.onEnd(function () {
        if (RA.readCache) RA.readCache.clear();
        if (onExpired) onExpired("");
      }) : null;
      toastImpl = toast;
      // the person changed their language or zone in another tab (event locale, contract 0125 §2): load it everywhere
      var offLocale = RA.events && RA.events.on ? RA.events.on("locale", function () {
        api.meta().then(function (m) {
          var I = global.RangkaI18n, l = (m && m.locale) || {};
          if (I && (l.language !== I.language() || (l.timezone || "") !== I.timeZone())) { I.set(l, m.translations); global.location.reload(); }
        }, function () {});
      }) : null;
      // ?preview=<id> that could not be opened (403, 404, 409 preview_permissions …): say why, the live app is shown
      if (boot.previewErr) toast("bad", T("Pratinjau tidak bisa dibuka"), RA.ubahError ? RA.ubahError(boot.previewErr) : boot.previewErr.message);
      return function () { onExpired = null; onBlocked = null; if (offEnd) offEnd(); if (offLocale) offLocale(); toastImpl = null; boot.cacheListener.fn = null; };
    }, []);

    // pages from the device copy (readcache.js): show its time; when the server answers again, load the view afresh
    useEffect(function () {
      staleImpl = setStaleAt;
      freshImpl = function () { setStaleAt(null); setRev(function (x) { return x + 1; }); };
      return function () { staleImpl = null; freshImpl = null; };
    }, []);
    var onlineNow = !pwa || pwa.online;
    useEffect(function () {
      // the phone is back online while a copy is on screen: ask the server again (its answer clears staleAt)
      if (onlineNow && staleAt) setRev(function (x) { return x + 1; });
    }, [onlineNow]);

    // installable app (pwa.js): register the worker once, say when a new version is ready, track online / install
    useEffect(function () {
      if (!RA.pwa) return;
      RA.pwa.start({
        api: api, // push from this kernel when the page is not framed by Rangka Cloud (contract 0098 §5)
        onChange: setPwa,
        onUpdate: function () {
          toast("info", T("Versi baru tersedia"), T("Muat ulang untuk memakainya."), { action: "Muat ulang", onAction: RA.pwa.applyUpdate });
        }
      });
    }, []);

    useEffect(function () {
      function onHash() {
        var r = parseRoute(global.location.hash);
        if (r.kind === "home") {
          var home = homeHash(meta);
          if (home) { global.history.replaceState(null, "", withHashQuery(home, hashQuery(global.location.hash))); r = parseRoute(home); }
        }
        RA.route = r;
        setRoute(r);
        setNavOpen(false);
        var m = global.document.querySelector(".ap-main");
        if (m) m.scrollTop = 0;
        // Keep roles and org fresh; with an expired session this is the call that opens the sign-in dialog.
        api.me().then(setMe, function () {});
        refreshApprovals();
        refreshTasks();
        loadOnboarding();
        tourForRoute(r);
      }
      global.addEventListener("hashchange", onHash);
      if (route.kind === "home") onHash(); else loadOnboarding();
      return function () { global.removeEventListener("hashchange", onHash); };
    }, [meta]);

    useEffect(function () {
      var root = global.document.documentElement;
      // The Juragan look has one light and one dark set: "system" is resolved to one of them (and follows the OS), so
      // the Rangka media-query tokens never mix with the Juragan ones under an OS dark mode.
      var mq = root.getAttribute("data-brand") === "juragan" && global.matchMedia ? global.matchMedia("(prefers-color-scheme: dark)") : null;
      var osDark = global.matchMedia ? global.matchMedia("(prefers-color-scheme: dark)") : null;
      function apply() {
        if (theme !== "system") root.setAttribute("data-theme", theme);
        else if (mq) root.setAttribute("data-theme", mq.matches ? "dark" : "light");
        else root.removeAttribute("data-theme");
        RA.paintTheme(meta);
        // the installed app's status bar takes the top bar's colour (--surface), light or dark
        if (RA.pwa && global.getComputedStyle) RA.pwa.themeColor(global.getComputedStyle(root).getPropertyValue("--surface").trim());
      }
      apply();
      var q = mq || osDark;
      if (!q || theme !== "system") return undefined;
      if (q.addEventListener) q.addEventListener("change", apply); else q.addListener(apply);
      return function () { if (q.removeEventListener) q.removeEventListener("change", apply); else q.removeListener(apply); };
    }, [theme, meta]);

    // the mode saved with the person's appearance wins over this device's last pick once /meta has it
    useEffect(function () {
      var pm = meta && meta.theme && meta.theme.personal && meta.theme.personal.mode;
      if (THEMES[pm] && pm !== themePick) { setThemePick(pm); writeThemePick(pm); }
    }, [meta]);

    useEffect(function () { global.document.documentElement.dataset.density = densityOf(meta); }, [meta]);

    // Escape closes the navigation drawer (phone, tablet drawer) or the floating rail, like any other overlay
    useEffect(function () {
      if (!navOpen && !railOpen) return undefined;
      function key(e) { if (e.key === "Escape") { setNavOpen(false); setRailOpen(false); } }
      global.addEventListener("keydown", key);
      return function () { global.removeEventListener("keydown", key); };
    }, [navOpen, railOpen]);

    // ⌘K on a Mac, Ctrl+K elsewhere, opens the command menu from anywhere in the app (not under the sign-in dialog)
    var expiredRef = useRef(expired);
    expiredRef.current = expired;
    useEffect(function () {
      var mac = /Mac|iPhone|iPad|iPod/.test((global.navigator && global.navigator.platform) || "");
      function key(e) {
        if (expiredRef.current || e.altKey || String(e.key).toLowerCase() !== "k" || !(mac ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey)) return;
        e.preventDefault(); setSwitchAt(null); setCmdOpen(true);
      }
      global.addEventListener("keydown", key);
      return function () { global.removeEventListener("keydown", key); };
    }, []);

    function loadOnboarding() {
      if (!api.onboarding) return Promise.resolve(null);
      return api.onboarding().then(function (d) {
        var before = obPrev.current;
        obPrev.current = d;
        setOb(d);
        // a step turned done since the last look: say so once, with the next one (no confetti, no points)
        var was = {};
        ((before && before.steps) || []).forEach(function (x) { if (x.state === "done") was[x.stage] = true; });
        var fresh = before ? (d.steps || []).filter(function (x) { return x.state === "done" && !was[x.stage]; })[0] : null;
        if (fresh && !d.hidden) {
          var done = (d.steps || []).filter(function (x) { return x.state === "done"; }).length, next = (d.steps || []).filter(function (x) { return x.stage === d.current; })[0];
          // the checklist is the owner's (canSetUp): staff get the note without the way into #/mulai
          var nowMeta = (ctxRef.current && ctxRef.current.meta) || meta;
          toast("ok", "Langkah beres: " + L(fresh.label), done + " dari " + d.steps.length + " langkah beres." + (next ? " Berikutnya: " + L(next.label) + "." : " Tahap ini beres."),
            canSetUp(nowMeta) ? { action: "Lihat langkah", onAction: function () { RA.navigate("#/mulai"); } } : undefined);
        }
        return d;
      }, function () { return null; }); // an older kernel without the route: no Mulai di sini, nothing else changes
    }
    function hideOnboarding(v) { return api.onboardingHide(v).then(function () { return loadOnboarding(); }); }

    /* tur sorotan (tur.js): auto-start a tour once per person; the states come from the kernel */
    function tourStates() {
      if (!RA.tour) return Promise.resolve({});
      if (!tours.current) tours.current = RA.tour.states(api, me);
      return tours.current;
    }
    function startTour(def, auto) {
      if (!RA.tour || !def) return;
      RA.tour.start(def, { onEnd: function (state) {
        setNavOpen(false); // a tour that opened the phone drawer leaves it closed
        if (def.id === "kenalan") setKenalan(state); // Beranda offers it again while it stays skipped
        tours.current = tourStates().then(function (all) { var x = Object.assign({}, all); x[def.id] = { state: state }; return x; });
        RA.tour.mark(api, me, def.id, state);
      } });
    }
    /** Start def when the person has never seen or skipped it (a tour on a phone waits for a free screen). */
    RA.tourAuto = function (id, def) {
      if (!RA.tour || RA.tour.active() || previewCs || ubahOn) return;
      tourStates().then(function (all) { if (!all[id] && !RA.tour.active()) startTour(def, true); });
    };
    /** The welcome tour for this person (mulai.js kenalanSteps): the owner's tour of the business, or a staff
     *  member's own work, from the sidebar as drawn (the work shell: its bottom bar or rail). */
    function kenalanDef() {
      var ws = workShell(meta) && !ubahOn && !previewCs;
      var groups = ws ? [{ label: T("Kerja"), items: workItems(meta).slice(0, 5) }] : sideNav(meta, features, { approvals: approvalCount, tasks: taskCount }, obPrev.current).groups;
      return { id: "kenalan", eyebrow: T("Kenalan"), steps: RA.kenalanSteps({ company: companyName, mulai: !!(RA.mulaiEntry && RA.mulaiEntry(obPrev.current)),
        meta: meta, groups: groups, raka: !ws && !!(meta.features && meta.features.ai === true && RA.AssistantRoot && aiKey),
        approvals: !!(features && features.approvals),
        drawer: drawerNav && !ws ? function (open) { setNavOpen(open); return new Promise(function (r) { global.setTimeout(r, 220); }); } : null }) };
    }
    function replayTour() {
      setSwitchAt(null);
      RA.tour.mark(api, me, "kenalan", "");
      tours.current = null;
      setKenalan(null);
      global.setTimeout(function () { startTour(kenalanDef()); }, 150);
    }
    /** A page's own tour: Kerjakan in Mulai di sini left a pending step tour for the form it opened. */
    function tourForRoute(r) {
      var pend = RA.pendingTour;
      if (!pend || !RA.stepTour) return;
      if (r.kind !== "form" || !r.isNew || r.model !== pend.stage.model || Date.now() - pend.at > 10000) { if (r.kind !== "mulai") RA.pendingTour = null; return; }
      RA.pendingTour = null;
      // contextual: every time Kerjakan is pressed, once the form has its fields (at most 4 s)
      var t0 = Date.now();
      (function ready() {
        if (global.document.querySelector(".ap-main .rk-field") || Date.now() - t0 > 4000) return startTour(RA.stepTour(ctxRef.current, pend.when === undefined ? pend.stage : Object.assign({}, pend.stage, { when: pend.when })));
        global.setTimeout(ready, 100);
      })();
    }

    /** o.stale (optional) is asked once /meta answers: true drops the answer, because the page has newer local state
     *  (for example a theme pick made while this reload ran) that a later reload will confirm. */
    function reloadMeta(who, o) {
      return api.meta().then(function (m) {
        if (global.RangkaI18n && m && m.locale) global.RangkaI18n.set(m.locale, m.translations);
        if (o && o.stale && o.stale()) return m;
        var e = global.RangkaEngine.create(m, cacheRef.current.lookup);
        cacheRef.current.setEngine(e);
        setMeta(m);
        setEng(e);
        return api.features(m, who || me).then(function (f) { setFeatures(f); return m; });
      });
    }

    /** Changes the page's copy of /meta at once, before the server confirms it (a theme pick paints instantly):
     *  fn(meta) returns the new meta. A later reloadMeta brings the server's answer. */
    function patchMeta(fn) { setMeta(function (m) { return fn(m) || m; }); }

    /** Recount the pending requests the user may decide (the sidebar badge). Quiet on failure. */
    var countSeq = useRef(0);
    function refreshApprovals() {
      if (!featRef.current || !featRef.current.approvals) { setApprovalCount(0); return; }
      var seq = ++countSeq.current;
      api.approvals({ state: "pending", limit: 100 }).then(function (r) {
        if (seq === countSeq.current) setApprovalCount(RA.countDecidable ? RA.countDecidable((r && r.data) || []) : 0);
      }, function () {});
    }
    useEffect(refreshApprovals, [features, me && me.org]);

    /** Recount the person's open assignments (the Tugas saya badge). Quiet on failure. */
    var taskSeq = useRef(0);
    function refreshTasks() {
      if (!featRef.current || !featRef.current.tasks) { setTaskCount(0); return; }
      var seq = ++taskSeq.current;
      api.myTasks({ limit: 1 }).then(function (r) { if (seq === taskSeq.current) setTaskCount((r && r.open) || 0); }, function () {});
    }
    useEffect(refreshTasks, [features, me && me.org]);

    // the work shell's queue badges (contract 0048 §7): the first column's count of each queue screen in the bar,
    // fetched every 60 seconds while the tab is visible and online; quiet on failure (the badge keeps its last count)
    var qcs = useState({}), queueCounts = qcs[0], setQueueCounts = qcs[1];
    useEffect(function () {
      function onCount(e) {
        var d = e && e.detail;
        if (d && d.screen) setQueueCounts(function (c0) { if (c0[d.screen] === d.n) return c0; var c = Object.assign({}, c0); c[d.screen] = d.n; return c; });
      }
      global.addEventListener("rk-queue-count", onCount);
      return function () { global.removeEventListener("rk-queue-count", onCount); };
    }, []);
    useEffect(function () {
      if (!workShell(meta)) return undefined;
      var screens = (meta && meta.screens) || {}, alive = true;
      var counted = workItems(meta).slice(0, 5).map(function (it) { var n = it.id.slice(2); return { name: n, s: screens[n], filter: queueBadgeFilter(screens[n]) }; })
        .filter(function (x) { return x.filter; });
      if (!counted.length) return undefined;
      function tick() {
        if (global.document.hidden || global.navigator.onLine === false) return;
        counted.forEach(function (x) {
          api.list(x.s.queue.source.model, { filter: x.filter, limit: 1 }).then(function (r) {
            if (!alive || !r || typeof r.total !== "number") return;
            setQueueCounts(function (c0) { var c = Object.assign({}, c0); c[x.name] = r.total; return c; });
          }, function () {});
        });
      }
      tick();
      var t = global.setInterval(tick, 60000);
      return function () { alive = false; global.clearInterval(t); };
    }, [meta, me && me.org]);

    /** Move the session to another org. On success the whole app reloads at #/ so me, meta, features and every view
     *  come fresh from the server for the new org; nothing from the old org survives. On failure nothing changes. */
    function switchOrg(o) {
      if (switching || !o || o.id === me.org) return;
      setSwitching(true);
      api.switchOrg(o.id).then(function () {
        onExpired = null;
        // the device copy belongs to the old org: gone before the reload reads anything
        return (RA.readCache ? RA.readCache.clear() : Promise.resolve()).then(function () {
          global.history.replaceState(null, "", global.location.pathname + global.location.search + "#/");
          global.location.reload();
        });
      }, function (e) {
        setSwitching(false);
        if (e && e.status === 401) return;
        var fallback = e && e.status === 403 ? T("Kamu bukan anggota organisasi ini.") : e && e.code === "org_fixed" ? T("Sesi ini terikat ke satu organisasi. Masuk lewat browser untuk pindah.") : "";
        toast("bad", T("Tidak bisa pindah organisasi"), (e && e.status === 0 ? T("Tidak bisa terhubung ke server. Coba lagi.") : e && e.message) || fallback);
      });
    }

    function afterReSignIn() {
      setExpired(false);
      if (RA.events) RA.events.restart(); // a stream the kernel ended stays closed until now (events.js onEnd)
      api.me().then(function (m2) {
        // someone else signed in: nothing on screen is theirs (drafts, cache, menus), start the app over as them
        if (me && m2.id !== me.id) { onExpired = null; if (RA.clearAiStorage) RA.clearAiStorage(); global.location.reload(); return; }
        var orgChanged = me && m2.org !== me.org;
        setMe(m2);
        if (orgChanged) { cacheRef.current.clear(); reloadMeta(m2); }
      }, function () {});
    }

    function logout() {
      onExpired = null;
      if (RA.readCache) RA.readCache.clear();
      // this browser's push subscription goes first, while the session can still remove it (contract 0098 §5)
      var forget = RA.pwa && RA.pwa.push && RA.pwa.push.signOut ? RA.pwa.push.signOut() : Promise.resolve();
      forget.then(null, function () {}).then(function () { return api.logout(); }).then(null, function () {}).then(function () { p.onSignedOut(); });
    }

    /* ---------------------------------------------------------------- Ubah (contract 0015) */
    var cs8 = meta.changesets || {};
    var caps = { approve: !!cs8.approve, approveHigh: !!cs8.approve_high };
    function setQuery(set) { global.history.replaceState(null, "", withHashQuery(global.location.hash, set)); }
    function refresh() { cacheRef.current.clear(); return reloadMeta().then(function () { setRev(function (x) { return x + 1; }); }); }
    // one edit at a time, busy from the first request until the app has reloaded (a second click builds nothing)
    var exclusiveRef = useRef(null);
    if (!exclusiveRef.current) exclusiveRef.current = RA.makeExclusive ? RA.makeExclusive(setUbahBusy) : function (fn) { return Promise.resolve().then(fn); };
    function exclusive(fn) { return exclusiveRef.current(fn); }
    function undo(cs) {
      exclusive(function () {
        return api.csVerb(cs.id, "revert").then(function (done) {
          RA.postChangeset("reverted", done || cs);
          return refresh().then(function () { toast("info", T("Perubahan dibatalkan"), cs.title); },
            function () { toast("info", T("Perubahan dibatalkan"), cs.title + " · Muat ulang halaman untuk melihat hasilnya."); });
        });
      }).then(null, function (e) { if (e && e.code !== "busy") toast("bad", T("Perubahan tidak bisa dibatalkan"), RA.ubahError(e)); });
    }
    /** After an apply: reload and toast with Urungkan. A failed reload does not turn the apply into a failure. */
    function applied(cs) {
      RA.postChangeset("applied", cs);
      var undoAct = { action: "Urungkan", onAction: function () { undo(cs); } };
      return refresh().then(function () { toast("ok", T("Perubahan diterapkan"), cs.title, undoAct); },
        function () { toast("ok", T("Perubahan diterapkan"), cs.title + " · Muat ulang halaman untuk melihat hasilnya.", undoAct); });
    }
    /** Propose, and apply when low risk and the caller approves; else open the card. Rejects on a kernel error. */
    function runInner(change) {
      return api.runChange(change, { canApprove: caps.approve, canApproveHigh: caps.approveHigh,
        onCreated: function (c) { RA.postChangeset("created", c); } }).then(function (res) {
        if (res.applied) return applied(res.cs).then(function () { return res; });
        setCard({ cs: res.cs });
        return res;
      });
    }
    function runUbah(change) { return exclusive(function () { return runInner(change); }); }
    function editUbah(path, build) {
      return exclusive(function () { return api.file(path).then(function (ex) { return runInner(build(ex)); }); });
    }
    /** The menu: build(files) gets {name, existing, config} of the layout (RA.menuFiles). */
    function menuUbah(build) {
      return exclusive(function () { return RA.menuFiles(api).then(function (f) { return runInner(build(f)); }); });
    }
    /** For buttons without a dialog: a failure becomes a toast (a click while busy is ignored). */
    function quiet(p) { return p.then(null, function (e) { if (e && e.code !== "busy") toast("bad", T("Perubahan gagal"), RA.ubahError(e)); }); }
    function enterPreview(cs) {
      api.setPreview(cs.id);
      return reloadMeta().then(function () {
        setPreviewCs(cs); setCard(null); setQuery({ preview: cs.id }); cacheRef.current.clear(); setRev(function (x) { return x + 1; });
      }).then(null, function (e) {
        // back to the live metadata: no preview meta on screen without the banner
        api.setPreview(null);
        return reloadMeta().then(null, function () {}).then(function () { toast("bad", T("Pratinjau tidak bisa dibuka"), RA.ubahError(e)); });
      });
    }
    function exitPreview() {
      api.setPreview(null);
      setPreviewCs(null);
      setQuery({ preview: null });
      return refresh().then(null, function (e) { toast("bad", T("Aplikasi tidak bisa dimuat ulang"), RA.ubahError(e)); });
    }
    function applyCs(cs) {
      return exclusive(function () {
        return api.csVerb(cs.id, "apply").then(function (done) { setCard(null); return applied(done || cs); });
      });
    }
    function approveCs(cs) {
      return exclusive(function () {
        var leave = previewCs && previewCs.id === cs.id ? exitPreview() : Promise.resolve();
        return leave.then(function () { return api.csVerb(cs.id, "approve"); }).then(function () { return api.csVerb(cs.id, "apply"); })
          .then(function (done) { setCard(null); return applied(done || cs); });
      });
    }
    function rejectCs(cs) {
      return api.csVerb(cs.id, "reject").then(function () {
        setCard(null);
        toast("info", T("Perubahan ditolak"), cs.title);
        if (previewCs && previewCs.id === cs.id) exitPreview();
      });
    }
    function openCs(id) { api.changeset(id).then(function (cs) { setCard({ cs: cs }); }, function (e) { toast("bad", T("Change set tidak bisa dibuka"), RA.ubahError(e)); }); }
    /** After a failed action in the card: show the change set as it is now (an approve may have gone through). */
    function reloadCs(id) { return api.changeset(id).then(function (cs) { setCard(function (c) { return c && c.cs && c.cs.id === id ? { cs: cs } : c; }); }, function () {}); }
    function toggleUbah(on) { setUbah(on); setQuery({ ubah: on }); }
    var ubahOn = ubah && !previewCs && !offline && !!cs8.propose && !!RA.UbahCtx;
    var uctx = { on: ubahOn, preview: previewCs, busy: ubahBusy, canApprove: caps.approve, canApproveHigh: caps.approveHigh,
      run: runUbah, edit: editUbah, menu: menuUbah, quiet: quiet, toggle: function () { toggleUbah(!ubah); }, showPending: function () { setCard({ list: true }); } };

    var home = homeHash(meta);
    var name = siteName(meta, me);
    var orgs = (me && me.orgs) || [];
    var current = orgs.filter(function (o) { return o.id === me.org; })[0];
    var companyName = me.orgName || (current ? current.name || current.id : name);
    // viewing as a member (contract 0152): the banner on every page; read only unless writes were asked for
    var impRO = !!(RA.impReadOnly && RA.impReadOnly(me));
    var impBanner = me && me.impersonation && RA.ImpersonationBanner ? h(RA.ImpersonationBanner, { me: me, api: api }) : null;
    var ctx = { api: api, meta: meta, eng: eng, me: me, features: features, cache: cacheRef.current, reloadMeta: reloadMeta, patchMeta: patchMeta,
      refreshApprovals: refreshApprovals, refreshTasks: refreshTasks, route: route, navigate: RA.navigate, toast: toast, readOnly: !!previewCs || offline || impRO, offline: offline,
      // a change set built elsewhere (the catalogue's Pasang / Lepas) opens in the same card as Ubah's
      showChangeSet: function (cs) { RA.postChangeset("created", cs); setCard({ cs: cs }); },
      // an existing change set (Persetujuan › Perubahan sistem) opens in the same card, without telling a framing page it was created
      openChangeSet: openCs,
      onboarding: { data: ob, hide: hideOnboarding, reload: loadOnboarding }, askRaka: function (q) { askRaka(q); },
      // the guided tour of a Mulai di sini step (mulai.js)
      startTour: function (def) { startTour(def); },
      // Beranda (the home dashboard or home work screen) offers the welcome tour to a person who skipped it
      home: home, tourOffer: kenalan === "skipped" && RA.tour && !previewCs && !ubahOn ? function () { replayTour(); } : null };
    ctxRef.current = ctx;
    var installed = (meta.apps || []).filter(function (a) { return (a.dashboards || []).length || (a.menu || []).length; });

    var kind = shellKind(meta);
    // top-nav: the sidebar belongs to the app that is open (the top bar already shows the business). A page of no app
    // keeps the last one; before any, the first installed app.
    var routeApp = appOfRoute(installed, route);
    var las = useState(null), lastAppName = las[0], setLastAppName = las[1];
    useEffect(function () { if (routeApp && routeApp.name !== lastAppName) setLastAppName(routeApp.name); }, [routeApp && routeApp.name]);
    var openApp = routeApp || installed.filter(function (a) { return a.name === lastAppName; })[0] || installed[0] || null;
    var roleText = ((me && me.roles) || []).map(function (r) { return L(((meta.roles || {})[r] || {}).label) || r; }).join(", ");
    var companies = features.orgs && orgs.length > 1 ? orgs.map(function (o) { return o.name || o.id; }) : [companyName];
    function goApp(a) { var h2 = homeHash({ apps: installed.filter(function (x) { return x.name === a.id; }) }); if (h2) RA.navigate(h2); }
    function help() { toast("info", T("Bantuan"), T("Hubungi pemilik usaha atau admin kalau kamu butuh akses ke halaman lain.")); }
    function account(k) {
      if (k === "mode:pakai" || k === "mode:ubah") {
        // on a phone the menu sits in the drawer: close it so the Ubah bar and the page are in view
        setNavOpen(false); setSwitchAt(null);
        if ((k === "mode:ubah") !== ubah) toggleUbah(k === "mode:ubah");
      }
      else if (k === "app:update") RA.pwa.applyUpdate();
      else if (k === "app:install") RA.pwa.install().then(function (r) { if (r === "accepted") toast("ok", RA.pwa.name() + " terpasang", T("Buka dari layar utama HP-mu.")); });
      else if (k === "app:push") RA.pwa.push.enable().then(function (r) {
        if (r === "on") toast("ok", T("Notifikasi menyala"), T("Kabar penting sampai ke HP-mu, walau aplikasi ditutup."));
        else if (r === "blocked") toast("info", T("Notifikasi diblokir"), T("Izinkan notifikasi untuk situs ini di pengaturan browser, lalu coba lagi."));
      });
      else if (k === "app:push-off") RA.pwa.push.disable().then(function (r) { if (r === "off") toast("info", T("Notifikasi dimatikan"), T("Kamu tetap bisa melihat kabar di lonceng.")); });
      else if (k === "app:push-blocked") toast("info", T("Notifikasi diblokir"), T("Izinkan notifikasi untuk situs ini di pengaturan browser, lalu nyalakan lagi dari menu ini."));
      else if (k === "app:ios") toast("info", T("Pasang di iPhone atau iPad"), T("Di Safari, ketuk Bagikan lalu Tambahkan ke Layar Utama."));
      else if (k.indexOf("theme:") === 0) {
        var mode = k.slice(6), mine = meta && meta.theme && meta.theme.personal;
        setThemePick(mode); writeThemePick(mode);
        // the page's meta knows the new mode too, so a theme picked next on Tampilan does not save the old one
        setMeta(function (m) {
          if (!m || !m.theme) return m;
          var t = Object.assign({}, m.theme, { personal: { theme: (mine && mine.theme) || null, mode: mode } });
          return Object.assign({}, m, { theme: t });
        });
        // saved for the person's other devices; this page already shows it, so /meta is not reloaded
        if (api.setAppearance) api.setAppearance({ theme: mine && mine.theme, mode: mode }).then(null, function () {});
      }
      else if (k === "appearance") { setNavOpen(false); setSwitchAt(null); RA.navigate("#/pengaturan/tampilan"); }
      else if (k === "noticePrefs") { setNavOpen(false); setSwitchAt(null); RA.navigate("#/pengaturan/notifikasi"); }
      else if (k === "security") { setNavOpen(false); setSwitchAt(null); RA.navigate("#/pengaturan/keamanan"); }
      else if (k === "language") { setNavOpen(false); setSwitchAt(null); RA.navigate("#/pengaturan/bahasa"); }
      else if (k === "schedules") { setNavOpen(false); setSwitchAt(null); RA.navigate("#/kiriman"); }
      else if (k === "tour") { setNavOpen(false); replayTour(); }
      else if (k === "logout" || k === "switch") logout();
      else if (k.indexOf("co:") === 0) { if (features.orgs) switchOrg(orgByLabel(orgs, k.slice(3))); }
      else toast("info", T("Belum tersedia"), T("Profil dan keamanan akun diatur di Rangka ID."));
    }
    function onNavigate(id) { RA.navigate(id === "home" ? home || "#/" : "#/" + id); setNavOpen(false); setRailOpen(false); }
    function openCmd() { setSwitchAt(null); setNavOpen(false); setCmdOpen(true); }
    function toggleCollapsed() { if (rail) { setRailOpen(!railOpen); return; } var on = !collapsed; setCollapsed(on); writeCollapsed(on); }
    // offline: Ubah writes change sets, so it waits for the connection like every other write

    /* ---------------------------------------------------------------- Zafdoz (ai.js, contract 0020) */
    var aiKey = RA.aiStorageKey ? RA.aiStorageKey(me && me.org, me && me.email) : null; // one conversation per person
    // viewing as a member (contract 0152) never chats: the assistant would act for the member
    var aiOn = !!(meta.features && meta.features.ai === true && RA.AssistantRoot && aiKey) && !(me && me.impersonation);
    var aiRef = useRef(null);
    function askRaka(q) { setNavOpen(false); if (aiRef.current) aiRef.current.ask(q); }
    /** "Halaman ini": the route, plus the record's title from the cache on a document page. */
    function aiPage() {
      var r = parseRoute(global.location.hash), rec = r.kind === "form" && r.name ? cacheRef.current.lookup(r.model, r.name) : null;
      return RA.aiContext(global.location.hash, meta, rec && eng ? eng.title(r.model, rec) : null);
    }
    /** "Lihat pratinjau" opens the change set's preview (?preview=<id>, the same as the Ubah card's Pratinjau). */
    function aiPreview(id) {
      api.changeset(id).then(enterPreview, function (e) { toast("bad", T("Pratinjau tidak bisa dibuka"), RA.ubahError ? RA.ubahError(e) : e.message); });
    }
    /** "Buka di Ubah": Ubah on (?ubah=1) with the change set's card open. */
    function aiOpenUbah(id) {
      if (!cs8.propose) { toast("info", T("Tidak bisa membuka Ubah"), T("Kamu tidak punya akses untuk mengubah aplikasi. Minta pemilik usaha meninjau perubahan ini.")); return; }
      (previewCs ? exitPreview() : Promise.resolve()).then(function () { toggleUbah(true); openCs(id); });
    }
    function askButton(iconOnly) {
      if (!aiOn) return null;
      return iconOnly ? h(R.IconButton, { key: "ask", icon: "spark", label: T("Tanya Zafdoz"), className: "ap-ask", onClick: function () { askRaka(); } })
        : h(R.Button, { key: "ask", variant: "quiet", icon: "spark", className: "ap-ask", onClick: function () { askRaka(); } }, T("Tanya Zafdoz"));
    }
    /** The sidebar footer: Tanya Zafdoz, then the Pakai / Ubah toggle (not on a phone, where it sits in the top bar). */
    function sideFooter(iconOnly, toggle) {
      var items = [askButton(iconOnly), phone ? null : toggle].filter(Boolean);
      if (!items.length) return null;
      return iconOnly ? h(React.Fragment, null, items) : h("div", { className: "rk-side-foot ap-side-foot" }, items);
    }

    /** Install / update entries for the switcher's menu (pwa.js state); empty when there is nothing to offer. */
    /** Extra sections of the account menu (TopNav's avatar menu and the side shell's switcher menu): the Pakai / Ubah
     *  mode for people who may propose changes, then install / update of the app (pwa.js). */
    function accountExtra() {
      return accountSections({ propose: !!cs8.propose && !previewCs && !offline, ubah: ubah, pwa: pwaMenu(pwa) });
    }

    /** The account menu in a top bar (TopNav's avatar): accountExtra() plus what the side switcher's menu used to carry
     *  alone, so nothing is lost when the switcher shrinks to the business: Tema dan tampilan, Notifikasi, Ulangi tur. */
    function topAccountExtra() {
      return accountExtra().concat([{ heading: T("Pengaturan"), items: [
        { key: "appearance", icon: "palette", label: T("Tema dan tampilan") },
        { key: "language", icon: "globe", label: T("Bahasa dan zona waktu") },
        { key: "noticePrefs", icon: "bell", label: T("Notifikasi") },
        { key: "security", icon: "shield", label: T("Keamanan") }].concat(features.schedules ? [{ key: "schedules", icon: "send", label: T("Kiriman terjadwal") }] : []) }],
        RA.tour ? [{ heading: T("Bantuan"), items: [{ key: "tour", icon: "map", label: T("Ulangi tur") }] }] : []);
    }

    /** The switcher's menu. Beside a top bar (side-only from tablet up, contract 0065) it is the business switcher
     *  only: the companies. The bar already has the app switcher, help and the account menu, and two menus with the
     *  same actions confused owners. Without a top bar (phone, drawer tablet, the work shell's rail) it carries
     *  everything: the apps, companies, theme, help and the account. */
    function switcherItems(full) {
      var items = [];
      if (!full && topBar) {
        return [{ heading: T("Perusahaan") }].concat(companies.map(function (c) {
          return { label: c, icon: "building", checked: c === companyName, onSelect: function () { account("co:" + c); } };
        }));
      }
      if (installed.length) items = items.concat([{ heading: T("Beralih ke") }], installed.map(function (a) {
        return { label: L(a.title) || a.name, icon: "apps", onSelect: function () { goApp({ id: a.name }); } };
      }), ["-"]);
      items = items.concat([{ heading: T("Perusahaan") }], companies.map(function (c) {
        return { label: c, icon: "building", checked: c === companyName, onSelect: function () { account("co:" + c); } };
      }), ["-", { heading: T("Tema") }], [["light", "sun", T("Terang")], ["dark", "moon", T("Gelap")], ["system", "settings", T("Ikuti sistem")]].map(function (t) {
        return { label: t[2], icon: t[1], checked: theme === t[0], onSelect: function () { account("theme:" + t[0]); } };
      }), [{ label: T("Tema dan tampilan"), icon: "palette", onSelect: function () { account("appearance"); } },
        { label: T("Bahasa dan zona waktu"), icon: "globe", onSelect: function () { account("language"); } },
        { label: T("Notifikasi"), icon: "bell", onSelect: function () { account("noticePrefs"); } },
        { label: T("Keamanan"), icon: "shield", onSelect: function () { account("security"); } }].concat(features.schedules ? [{ label: T("Kiriman terjadwal"), icon: "send", onSelect: function () { account("schedules"); } }] : []), ["-"], [].concat.apply([], accountExtra().map(function (g) {
        return [{ heading: g.heading }].concat(g.items.map(function (it) {
          return { label: it.label, icon: it.icon, checked: it.on, onSelect: function () { account(it.key); } };
        }), ["-"]);
      })), [{ label: T("Bantuan"), icon: "help", onSelect: help }].concat(RA.tour ? [{ label: T("Ulangi tur"), icon: "map", onSelect: replayTour }] : [], ["-"]), [ { heading: (me && (me.name || me.email)) || T("Akun") },
        { label: T("Profil"), icon: "user", onSelect: function () { account("profile"); } },
        { label: T("Ganti akun"), icon: "switch", onSelect: function () { account("switch"); } },
        { label: T("Keluar"), icon: "logout", onSelect: function () { account("logout"); } }]);
      return items;
    }

    var sideNavItems = sideNav(meta, features, { approvals: approvalCount, tasks: taskCount }, ob);
    // the phone's "Setujui" tab: only for a person who may decide a request (mulai.js canApprove; true when not loaded)
    var approver = RA.canApprove ? RA.canApprove(meta, features, approvalCount) : true;
    // the welcome tour: once per person, on the desk, after Mulai di sini has answered (it names that entry). The
    // owner's tour lights the side shell's sidebar, so a top-nav layout skips it; the work shell draws its own bar
    // whatever the layout's shell, so its staff get theirs on a top-nav layout too.
    var deskReady = !!ob && (kind !== "top-nav" || (workShell(meta) && !ubahOn && !previewCs));
    useEffect(function () {
      if (!deskReady || !RA.kenalanSteps) return;
      tourStates().then(function (all) { setKenalan((all.kenalan && all.kenalan.state) || null); });
      var t = global.setTimeout(function () { RA.tourAuto("kenalan", kenalanDef()); }, 700);
      return function () { global.clearTimeout(t); };
    }, [deskReady]);
    var switcher = { title: companyName, subtitle: roleText || undefined,
      onClick: function (e) { var r = e.currentTarget.getBoundingClientRect(); setSwitchAt(switchAt ? null : { left: r.left, bottom: r.bottom }); } };
    var narrow = !drawerNav && (rail ? !railOpen : collapsed), floating = rail && railOpen;
    var side;
    if (ubahOn) {
      side = h(UbahSidebar, { meta: meta, features: features, counts: { approvals: approvalCount, tasks: taskCount }, current: navId(route), route: route, u: uctx, name: name,
        switcher: kind === "side-only" ? switcher : null,
        footer: sideFooter(false, null),
        onNavigate: function (id) { RA.navigate("#/" + id); setNavOpen(false); } });
    } else if (kind === "top-nav") {
      // the top bar already names the business; the sidebar is the open app (openApp above)
      side = h(R.Sidebar, {
        app: openApp ? { name: L(openApp.title) || openApp.name, icon: appIcon(openApp), color: "var(--primary)" } : null,
        groups: navGroups(openApp ? Object.assign({}, meta, { apps: [openApp] }) : meta, features, { approvals: approvalCount, tasks: taskCount }), current: navId(route), onNavigate: onNavigate,
        collapsed: rail && !railOpen, float: floating, onToggleCollapse: rail ? toggleCollapsed : undefined,
        footer: sideFooter(rail && !railOpen, null)
      });
    } else {
      side = h(R.Sidebar, {
        switcher: switcher,
        search: { label: T("Cari"), onOpen: openCmd },
        pinned: sideNavItems.pinned, groups: sideNavItems.groups, current: navId(route, home || "#/"), onNavigate: onNavigate,
        collapsed: narrow, float: floating, onToggleCollapse: drawerNav ? undefined : toggleCollapsed,
        footer: sideFooter(narrow, null)
      });
    }

    var topNav = kind === "top-nav" ? topNavItems(navGroups(openApp ? Object.assign({}, meta, { apps: [openApp] }) : meta, features, { approvals: approvalCount, tasks: taskCount }), navId(route), 6, navTop(meta)) : null;
    var top = kind !== "top-nav" ? null : h(R.TopNav, {
      product: { name: name, icon: "store", color: "var(--brand)" }, items: topNav.items, current: topNav.current, onNavigate: onNavigate,
      createLabel: false, theme: theme,
      searchPlaceholder: T("Cari"), currentApp: openApp ? openApp.name : null,
      apps: installed.map(function (a) { return { id: a.name, name: L(a.title) || a.name, desc: (a.menu || []).map(function (g) { return L(g.group); }).join(", "), icon: appIcon(a), color: "var(--primary)" }; }),
      user: { name: (me && me.name) || "", email: me && me.email, company: companyName, companies: companies },
      // a phone with layout tabs opens the menu from its last tab: no second menu button in the top bar
      actions: phone && resp.phone === "tabs" && tabLinks(meta, resp.tabs, route, home, approver).length ? null
        : h(R.IconButton, { icon: "menu", label: T("Buka navigasi"), className: "ap-menu-btn", "aria-expanded": navOpen, onClick: function () { setNavOpen(!navOpen); } }),
      accountExtra: topAccountExtra(),
      onHome: function () { if (home) RA.navigate(home); },
      onSwitch: goApp, onSearch: openCmd, onHelp: help, onAccount: account,
      unread: notices ? notices.unread : 0, onNotifications: function () { if (notices) notices.toggle(); }
    });
    // side-only from tablet up (contract 0065): the TopNav above the page, beside the full sidebar. The sidebar keeps
    // the business switcher (companies only while the bar shows), Mulai di sini and the tour's targets; the bar adds
    // the menu (one item per sidebar group, or the layout's nav.top), search, notifications, help and the account.
    // Hidden where the 48px phone bar shows (phone, drawer tablet).
    var deskNav = kind === "top-nav" || phone ? null : topNavItems(sideNavItems.groups, navId(route), 6, navTop(meta));
    var topBar = !!deskNav && !drawerNav;
    var deskTop = !deskNav ? null : h("div", { className: cx("ap-dtop", !installed.length && "ap-dtop-noapps") }, h(R.TopNav, {
      product: { name: companyName, icon: "store", color: "var(--brand)" },
      items: deskNav.items, current: deskNav.current, onNavigate: onNavigate,
      createLabel: false, theme: theme, searchPlaceholder: T("Cari"), currentApp: openApp ? openApp.name : null,
      apps: installed.map(function (a) { return { id: a.name, name: L(a.title) || a.name, desc: (a.menu || []).map(function (g) { return L(g.group); }).join(", "), icon: appIcon(a), color: "var(--primary)" }; }),
      user: { name: (me && me.name) || "", email: me && me.email, company: companyName, companies: companies },
      accountExtra: topAccountExtra(),
      onHome: function () { if (home) RA.navigate(home); },
      onSwitch: goApp, onSearch: openCmd, onHelp: help, onAccount: account,
      unread: notices ? notices.unread : 0, onNotifications: function () { if (notices) notices.toggle(); }
    }));
    // side-only on a phone: a 48px bar with the menu button; the sidebar opens as a drawer
    var phoneBar = kind === "top-nav" ? null : h("header", { className: "ap-mhead" },
      h(R.IconButton, { icon: "menu", label: T("Buka navigasi"), className: "ap-menu-btn", "aria-expanded": navOpen, onClick: function () { setNavOpen(!navOpen); } }),
      h("b", { className: "ap-mhead-t" }, companyName),
      h(R.IconButton, { icon: "search", label: T("Cari"), onClick: openCmd }),
      notices ? h(R.IconButton, { icon: "bell", label: T("Notifikasi"), className: "ap-bell", dot: notices.unread, "aria-expanded": notices.open,
        onClick: function () { notices.toggle(); } }) : null);
    var noticePanel = notices && notices.open ? h(RA.NoticePanel, { state: notices, settingsHref: "#/pengaturan/notifikasi", settingsLabel: T("Atur notifikasi"), onClose: function () { notices.setOpen(false); } }) : null;

    // phone (desain arah E, P7): a bottom tab bar for the three things an owner does most; Menu opens the drawer
    var onHome = route.kind === "dash" && home && ("#/d/" + route.dash) === home;
    var layoutTabs = phone && resp.phone === "tabs" ? tabLinks(meta, resp.tabs, route, home, approver) : [];
    var tabBar = layoutTabs.length ? h("nav", { className: "ap-tabbar ap-tabbar-layout", "aria-label": T("Navigasi bawah"), style: { gridTemplateColumns: "repeat(" + (layoutTabs.length + 1) + ", 1fr)" } },
      layoutTabs.map(function (t) {
        return t.search ? h("button", { key: "search", type: "button", onClick: openCmd }, h(R.Icon, { name: t.icon }), h("span", null, t.label))
          : h("a", { key: t.href, href: t.href, "aria-current": t.current ? "page" : undefined }, h(R.Icon, { name: t.icon }), h("span", null, t.label),
            t.approvals && approvalCount > 0 ? h("i", { className: "ap-tabbar-n" }, approvalCount) : null);
      }),
      h("button", { type: "button", "aria-expanded": navOpen, onClick: function () { setNavOpen(!navOpen); } }, h(R.Icon, { name: "menu" }), h("span", null, T("Menu"))))
    : phone && kind !== "top-nav" && global.document.documentElement.getAttribute("data-brand") === "juragan" ? h("nav", { className: "ap-tabbar", "aria-label": T("Navigasi bawah"),
        style: approver ? undefined : { gridTemplateColumns: "repeat(3, 1fr)" } },
      h("a", { href: home || "#/", "aria-current": onHome ? "page" : undefined }, h(R.Icon, { name: "home" }), h("span", null, T("Beranda"))),
      // Setujui only for a person who decides something (staff who approve nothing reach Persetujuan from the menu)
      approver ? h("a", { href: "#/approvals", "aria-current": route.kind === "approvals" ? "page" : undefined }, h(R.Icon, { name: "check" }), h("span", null, T("Setujui")),
        approvalCount > 0 ? h("i", { className: "ap-tabbar-n" }, approvalCount) : null) : null,
      h("button", { type: "button", onClick: openCmd }, h(R.Icon, { name: "search" }), h("span", null, T("Cari"))),
      h("button", { type: "button", "aria-expanded": navOpen, onClick: function () { setNavOpen(!navOpen); } }, h(R.Icon, { name: "menu" }), h("span", null, T("Menu")))) : null;

    var toaster = h(R.Toaster, { float: true }, toasts.map(function (t) {
      return h(R.Toast, { key: t.id, tone: t.tone, title: t.title, action: t.action, onAction: t.onAction ? function () { dropToast(t.id); t.onAction(); } : undefined,
        onClose: function () { dropToast(t.id); } }, t.body);
    }));

    // contract 0030 §3: staff whose roles are all desk: false work in the work shell, no sidebar
    if (workShell(meta) && !ubahOn && !previewCs) {
      var wb = workBar(meta, features, { approvals: approvalCount, tasks: taskCount }), here = navId(route);
      var moreHere = wb.more.some(function (it) { return it.id === here; });
      var work = h("div", { className: "rk-shell ap-shell ap-workshell" },
        h("header", { className: "ap-whead" },
          h("b", { className: "ap-whead-t" }, companyName),
          h(R.IconButton, { icon: "user", label: T("Akun"), className: "ap-wacct", onClick: function (e) { var r = e.currentTarget.getBoundingClientRect(); setSwitchAt(switchAt ? null : { left: Math.max(8, r.right - 260), bottom: r.bottom }); } })),
        h("main", { className: "ap-main", key: (me && me.org || "") + JSON.stringify(route) + "#" + rev }, impBanner, h(Page, { route: route, meta: meta, features: features, home: home, readOnly: impRO })),
        navOpen ? h("div", { className: "ap-wmore", role: "dialog", "aria-label": T("Lainnya") },
          h("div", { className: "ap-nav-scrim", onClick: function () { setNavOpen(false); } }),
          h("ul", null, wb.more.map(function (it) {
            return h("li", { key: it.id }, h("a", { href: "#/" + it.id, "aria-current": it.id === here ? "page" : undefined, onClick: function () { setNavOpen(false); } },
              h(R.Icon, { name: it.icon || "invoice" }), h("span", null, it.label), it.count ? h("i", { className: "ap-tabbar-n" }, it.count) : null));
          }))) : null,
        h("nav", { className: "ap-workbar", "aria-label": T("Layar kerja"), style: { gridTemplateColumns: "repeat(" + (wb.items.length + (wb.more.length ? 1 : 0)) + ", 1fr)" } },
          // tablet and desktop: the rail carries the business tile on top and the connection and account at the bottom
          // (the 48px header is hidden there); a phone keeps the header and the bottom bar
          h("span", { className: "ap-wbrand", title: companyName, "aria-hidden": "true" }, String(companyName || "R").trim().charAt(0).toUpperCase()),
          wb.items.map(function (it) {
            var qn = queueCounts[it.id.slice(2)];
            return h("a", { key: it.id, href: "#/" + it.id, "aria-current": it.id === here ? "page" : undefined }, h(R.Icon, { name: it.icon }), h("span", null, it.label),
              qn > 0 ? h("i", { className: "ap-tabbar-n", "aria-label": qn + " baru" }, qn > 99 ? "99+" : qn) : null);
          }),
          wb.more.length ? h("button", { type: "button", "aria-expanded": navOpen, "aria-current": moreHere ? "page" : undefined, onClick: function () { setNavOpen(!navOpen); } },
            h(R.Icon, { name: "menu" }), h("span", null, T("Lainnya")), approvalCount > 0 ? h("i", { className: "ap-tabbar-n" }, approvalCount) : null) : null),
        // the rail's foot (tablet and desktop): connection and account, outside the work screens' nav
        h("div", { className: "ap-wfoot" },
            h("span", { className: "ap-wsync" + (offline ? " off" : ""), role: "status" }, offline ? T("Offline") : T("Online")),
            h("button", { type: "button", className: "ap-wme", "aria-label": T("Akun"), title: (me && me.email) || T("Akun"),
              onClick: function (e) { var r = e.currentTarget.getBoundingClientRect(); setSwitchAt(switchAt ? null : { left: r.right + 8, top: r.bottom, up: true }); } },
              String((me && (me.name || me.email)) || "?").split(/[\s@.]+/).filter(Boolean).slice(0, 2).map(function (w) { return w.charAt(0); }).join("").toUpperCase())),

        switchAt ? h(SwitcherMenu, { at: switchAt, items: switcherItems(true).slice(installed.length ? installed.length + 2 : 0), onClose: function () { setSwitchAt(null); } }) : null,
        expired ? h(SignInDialog, { email: me && me.email, step: typeof expired === "string" ? expired : null, onDone: afterReSignIn }) : null,
        blocked && !expired ? h(BlockedDialog, { message: blocked, onClose: function () { setBlocked(""); } }) : null,
        RA.TourRoot ? h(RA.TourRoot) : null,
        toaster);
      return h(RA.Ctx.Provider, { value: ctx }, work);
    }

    var shell = h("div", { className: cx("rk-shell ap-shell", kind === "top-nav" ? "top ap-top" : "ap-side", navOpen && "ap-nav-open", ubahOn && "ap-ubah-on",
        tabletMode !== "rail" && "ap-tablet-" + tabletMode) },
        top, side,
        navOpen ? h("div", { className: "ap-nav-scrim", onClick: function () { setNavOpen(false); } }) : null,
        floating && !ubahOn ? h("div", { className: "ap-rail-scrim", onClick: function () { setRailOpen(false); } }) : null,
        h("div", { className: "rk-shell-main" },
          deskTop, phoneBar,
          offline ? h("div", { className: "ap-offline", role: "status" }, h(R.Icon, { name: "offline" }),
            h("span", null, h("b", null, "Kamu sedang offline. "), staleAt
              ? "Menampilkan data terakhir dilihat " + lastSeen(staleAt, new Date()) + ". Menyimpan menunggu koneksi."
              : "Halaman yang sudah pernah dibuka masih bisa dibaca; menyimpan menunggu koneksi.")) : null,
          impBanner,
          previewCs && RA.PreviewBanner ? h(RA.PreviewBanner, { cs: previewCs, onExit: exitPreview }) : null,
          ubahOn ? h(RA.UbahBar, { busy: ubahBusy, onPending: uctx.showPending, onDone: function () { toggleUbah(false); } }) : null,
          h("main", { className: "ap-main", key: (me && me.org || "") + JSON.stringify(route) + "#" + rev, "aria-busy": switching ? "true" : undefined }, h(Page, { route: route, meta: meta, features: features, home: home, readOnly: !!previewCs || offline || impRO })), tabBar),
        switchAt ? h(SwitcherMenu, { at: switchAt, items: switcherItems(), onClose: function () { setSwitchAt(null); } }) : null,
        noticePanel,
        RA.ShortcutHost ? h(RA.ShortcutHost, { key: "keys" }) : null, // "?" and its map (contract 0147 §2)
        cmdOpen ? h(CommandPalette, { meta: meta, features: features, nav: sideNavItems, api: api, eng: eng, readOnly: !!previewCs || offline, onAsk: aiOn ? askRaka : null, onClose: function () { setCmdOpen(false); } }) : null,
        aiOn ? h(RA.AssistantRoot, { key: aiKey, api: api, storageKey: aiKey, getContext: aiPage, navigate: RA.navigate, tuckFor: ".ap-counter-bar",
          onPreview: aiPreview, onOpenUbah: aiOpenUbah, blocked: function () { return expiredRef.current; }, control: aiRef }) : null,
        card && RA.ChangeSetCard ? h(RA.ChangeSetCard, { key: card.list ? "list" : card.cs.id, list: !!card.list, cs: card.cs, meta: meta, api: api, caps: caps,
          onClose: function () { setCard(null); }, onOpen: openCs, onPreview: enterPreview, onApprove: approveCs, onApply: applyCs, onReject: rejectCs, onReload: reloadCs }) : null,
        expired ? h(SignInDialog, { email: me && me.email, step: typeof expired === "string" ? expired : null, onDone: afterReSignIn }) : null,
        blocked && !expired ? h(BlockedDialog, { message: blocked, onClose: function () { setBlocked(""); } }) : null,
        RA.TourRoot ? h(RA.TourRoot) : null,
        toaster);
    var inner = RA.UbahCtx ? h(RA.UbahCtx.Provider, { value: uctx }, shell) : shell;
    return h(RA.Ctx.Provider, { value: ctx }, inner);
  }

  /* ---------------------------------------------------------------- root: boot, sign-in screen, app */
  function BootError(p) {
    var t = bootErrorText(p.err);
    // the button stands below the alert as a normal design-system button (Alert actions are link-styled)
    return h("div", { className: "ap-splash", role: "alert" }, h(R.Alert, { tone: "bad", title: t.title }, t.body),
      h("div", { className: "ap-splash-acts" },
        h(R.Button, { variant: "primary", onClick: p.onRetry }, T("Coba lagi")),
        t.signOut ? h(R.Button, { onClick: function () { api.logout().then(p.onRetry, p.onRetry); } }, T("Keluar")) : null));
  }

  /** A request answered 403 ip_not_allowed (contract 0114 §5.2): the person moved off the network their role is
   *  limited to. Coba lagi reloads (back on the office network); Keluar ends this session. */
  function BlockedDialog(p) {
    return h(R.Dialog, { title: T("Jaringan ini tidak diizinkan"), onClose: p.onClose, footer: [
      h(R.Button, { key: "out", onClick: function () { api.logout().then(function () { global.location.reload(); }, function () { global.location.reload(); }); } }, T("Keluar")),
      h(R.Button, { key: "again", variant: "primary", onClick: function () { global.location.reload(); } }, T("Coba lagi"))] },
      h("p", { "data-blocked": "1" }, p.message));
  }
  /** Whatever breaks while drawing the app shows BootError instead of an empty page (React unmounts everything on
   *  an uncaught render error). Coba lagi reloads the page. */
  function Guard(props) { React.Component.call(this, props); this.state = { err: null }; }
  Guard.prototype = Object.create(React.Component.prototype);
  Guard.prototype.constructor = Guard;
  Guard.getDerivedStateFromError = function (e) { return { err: e || new Error("render") }; };
  Guard.prototype.componentDidCatch = function (e) { if (global.console) global.console.warn("Rangka: halaman gagal digambar", e); };
  Guard.prototype.render = function () {
    if (this.state.err) return h(BootError, { err: { status: 500 }, onRetry: function () { global.location.reload(); } });
    return this.props.children;
  };

  function Root() {
    var ps = useState("boot"), phase = ps[0], setPhase = ps[1];
    var ms = useState(null), me = ms[0], setMe = ms[1];
    var bs = useState(null), boot = bs[0], setBoot = bs[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var sts = useState(null), bootStep = sts[0], setBootStep = sts[1]; // a session waiting for its second step

    function start() {
      // a sign-in link (contract 0056 §4) opens its page without asking who is signed in: the visitor has no session yet
      if (parseRoute(global.location.hash).kind === "signinLink" && RA.SignInLinkPage) { setPhase("link"); return; }
      if (parseRoute(global.location.hash).kind === "supportLink" && RA.SupportSignInPage) { setPhase("support"); return; }
      setPhase("boot");
      setErr(null);
      var q = hashQuery(global.location.hash), previewCs = null, previewErr = null;
      api.me().then(function (m) {
        setMe(m);
        // ?preview=<id>: read through the change set; one that cannot be previewed opens the app as it is
        var pv = !q.preview ? Promise.resolve(null) : api.changeset(q.preview).then(function (cs) {
          api.setPreview(cs.id);
          return api.meta().then(function (pm) { previewCs = cs; return pm; });
        }).then(null, function (e) {
          api.setPreview(null);
          previewErr = e;
          global.history.replaceState(null, "", withHashQuery(global.location.hash, { preview: null }));
          return null;
        });
        return pv.then(function (pm) { return pm || api.meta(); }).then(function (meta) {
          if (global.RangkaI18n) global.RangkaI18n.set(meta.locale, meta.translations); // contract 0125 §6
          var listener = { fn: null };
          var cache = makeCache(function () { if (listener.fn) listener.fn(); });
          var eng = global.RangkaEngine.create(meta, cache.lookup);
          cache.setEngine(eng);
          return api.features(meta, m).then(function (f) {
            setBoot({ meta: meta, eng: eng, features: f, cache: cache, cacheListener: listener, previewCs: previewCs, previewErr: previewErr,
              ubah: (q.ubah || /(^|[?&])mode=ubah(&|$)/.test(global.location.search || "")) && !!(meta.changesets && meta.changesets.propose) });
            setPhase("ready");
          });
        });
      }).then(null, function (e) {
        if (e && e.status === 401) { setBootStep(RA.secondStepOf ? RA.secondStepOf(e.body) || null : null); setPhase("signin"); return; }
        setErr(e);
        setPhase("error");
      });
    }
    useEffect(start, []);
    // a sign-in link pasted into a tab that already has the app open arrives as a hash change
    useEffect(function () {
      function onHash() {
        var k = parseRoute(global.location.hash).kind;
        if (k === "signinLink" && RA.SignInLinkPage) setPhase("link");
        if (k === "supportLink" && RA.SupportSignInPage) setPhase("support");
      }
      global.addEventListener("hashchange", onHash);
      return function () { global.removeEventListener("hashchange", onHash); };
    }, []);
    function leaveLink() {
      global.history.replaceState(null, "", (global.location.pathname || "/app/") + (global.location.search || "") + "#/");
      start();
    }

    // no connection at start (the installed app opened from the home screen without signal): try again by itself
    // as soon as the phone is back online
    var noNet = phase === "error" && err && err.status === 0;
    var nameS = useState(RA.pwa ? RA.pwa.name() : T("Rangka")), appName = nameS[0], setAppName = nameS[1];
    useEffect(function () { // the brand name read from the manifest after this screen first drew (pwa.js)
      function onName() { if (RA.pwa) setAppName(RA.pwa.name()); }
      global.addEventListener("rangka:appname", onName);
      onName();
      return function () { global.removeEventListener("rangka:appname", onName); };
    }, []);
    useEffect(function () {
      if (!noNet) return undefined;
      global.addEventListener("online", start);
      return function () { global.removeEventListener("online", start); };
    }, [noNet]);

    if (phase === "link") return h(RA.SignInLinkPage, { api: api, token: RA.linkToken(global.location.hash), onDone: leaveLink, onSignIn: leaveLink });
    if (phase === "support") return h(RA.SupportSignInPage, { api: api, code: RA.supportCode(global.location.hash), onDone: leaveLink, onSignIn: leaveLink });
    if (phase === "signin") return h(SignInScreen, { onDone: start, step: bootStep });
    if (phase === "error" && noNet) {
      return h("div", { className: "ap-splash" }, h(R.Alert, { tone: "warn", title: T("Belum ada koneksi") },
        appName + " terbuka lagi begitu HP-mu tersambung ke internet atau server bisnismu."), h(R.Button, { variant: "primary", onClick: start }, T("Coba lagi")));
    }
    if (phase === "error") return h(BootError, { err: err, onRetry: start });
    if (phase !== "ready") return h("div", { className: "ap-splash" }, h(R.Spinner, { size: "lg", label: T("Memuat") }), h("span", null, T("Memuat…")));
    return h(App, { boot: boot, me: me, setMe: setMe, onSignedOut: function () {
      if (RA.clearAiStorage) RA.clearAiStorage(); // Zafdoz's conversations stay with the person who signed out
      setBoot(null); setMe(null); setPhase("signin");
    } });
  }

  ReactDOM.createRoot(global.document.getElementById("rk-app")).render(h(Guard, null, h(Root)));
})(window);
