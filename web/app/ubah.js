/* Rangka end-user app: Ubah mode, change-set op builders (contract 0015 §2, §3).
 *
 * Pure functions, no DOM. Each opsXxx returns {title, ops}: title in Bahasa Indonesia, ops in the change-set shape
 * {op: create|patch, path, content?, patch?: [JSON Patch]}. `existing` is the result of api.file(path) ({path, kind, layer,
 * text, parsed}) or null when the file is absent. A new file is a `create` op with the schema header and its one required
 * key, then a `patch` op on the same path for the rest, so the kernel writes clean strict YAML. A file that exists gets a
 * single `patch` op: `add` for a key it lacks (parents are added first as one nested object), `replace` for a key it has.
 * Lists that are reordered or edited are always replaced whole; appends use `add` on `<list>/-`.
 *
 * Also: moveItem, slugName, slugField. Unit-tested in test/ubah.test.js.
 */
(function (global) {
  "use strict";

  var RA = global.RangkaApp = global.RangkaApp || {};
  var SCHEMA = "https://rangka-os.github.io/rangka-os/schema/0.5/";

  function clone(v) { return v === undefined ? undefined : JSON.parse(JSON.stringify(v)); }
  function isObj(v) { return v && typeof v === "object" && !Array.isArray(v); }
  function has(o, k) { return isObj(o) && Object.prototype.hasOwnProperty.call(o, k); }
  function lbl(text) { return { id: String(text) }; }
  function esc(seg) { return String(seg).replace(/~/g, "~0").replace(/\//g, "~1"); }
  function ptr(segs) { return segs.map(function (s) { return "/" + esc(s); }).join(""); }

  /** Lower-case ASCII slug with underscores, max 60 characters ("" when nothing is left). */
  function rawSlug(label) {
    var s = String(label == null ? "" : label);
    if (s.normalize) s = s.normalize("NFD").replace(/[\u0300-\u036f]/g, "");
    s = s.toLowerCase().replace(/[^a-z0-9]+/g, "_").replace(/^_+|_+$/g, "");
    return s.slice(0, 60).replace(/_+$/, "");
  }
  /** Model / flow / approval name: starts with a letter, snake_case, max 60. */
  function slugName(label) {
    var s = rawSlug(label);
    if (!s) return "baru";
    if (!/^[a-z]/.test(s)) s = ("t_" + s).slice(0, 60);
    return s;
  }
  /** Company field name: x_ + slug ("Nomor PO" -> "x_nomor_po"). */
  function slugField(label) { return "x_" + (rawSlug(label) || "baru"); }
  RA.slugName = slugName;
  RA.slugField = slugField;

  /** A copy of list with the item at `from` moved to index `to`. */
  function moveItem(list, from, to) {
    var out = (list || []).slice();
    if (from < 0 || from >= out.length) return out;
    var it = out.splice(from, 1)[0];
    to = Math.max(0, Math.min(out.length, to));
    out.splice(to, 0, it);
    return out;
  }
  RA.moveItem = moveItem;

  /* A working copy of a file that records the JSON Patch ops that bring it from `existing.parsed` to the wanted state. */
  function editor(existing, created) {
    var doc = clone(existing && existing.parsed) || {}, ops = [];
    function walk(segs) {
      var cur = doc;
      for (var i = 0; i < segs.length; i++) {
        if (!has(cur, segs[i]) && !(Array.isArray(cur) && cur[segs[i]] !== undefined)) return undefined;
        cur = cur[segs[i]];
      }
      return cur;
    }
    var self = {
      doc: doc, ops: ops, created: created,
      get: walk,
      /** Set the value at segs: replace when present, add when absent (adding missing parents as one nested object). */
      put: function (segs, value) {
        value = clone(value);
        var cur = doc;
        for (var i = 0; i < segs.length; i++) {
          var k = segs[i], last = i === segs.length - 1;
          if (last) {
            ops.push({ op: has(cur, k) ? "replace" : "add", path: ptr(segs), value: value });
            cur[k] = clone(value);
            return;
          }
          if (!isObj(cur[k])) {
            var nested = value;
            for (var j = segs.length - 1; j > i; j--) { var o = {}; o[segs[j]] = nested; nested = o; }
            ops.push({ op: "add", path: ptr(segs.slice(0, i + 1)), value: nested });
            cur[k] = clone(nested);
            return;
          }
          cur = cur[k];
        }
      },
      /** Remove the key at segs when present (JSON Patch remove). */
      del: function (segs) {
        var parent = walk(segs.slice(0, -1)), k = segs[segs.length - 1];
        if (!has(parent, k)) return;
        ops.push({ op: "remove", path: ptr(segs) });
        delete parent[k];
      },
      /** Append item to the list at segs (add on <list>/-), creating the list when missing. */
      append: function (segs, item) {
        var list = walk(segs);
        if (Array.isArray(list)) {
          ops.push({ op: "add", path: ptr(segs) + "/-", value: clone(item) });
          list.push(clone(item));
        } else self.put(segs, [item]);
      }
    };
    return self;
  }

  function header(kind) { return "# yaml-language-server: $schema=" + SCHEMA + kind + ".json\n"; }

  /** Ops for one file: `create` + `patch` for a new file, one `patch` for an existing one. The callback edits via ed. */
  function fileOps(path, kind, keyName, keyValue, existing, edit) {
    var ed, ops = [];
    if (existing) {
      ed = editor(existing, false);
    } else {
      var seed = {}; seed[keyName] = keyValue;
      ed = editor({ parsed: seed }, true);
      ops.push({ op: "create", path: path, content: header(kind) + keyName + ": '" + String(keyValue).replace(/'/g, "''") + "'\n" });
    }
    edit(ed);
    if (ed.ops.length) ops.push({ op: "patch", path: path, patch: ed.ops });
    return ops;
  }

  function modelLabel(model, hint) { return hint || model; }

  /* ---------------------------------------------------------------- dashboards */

  /** Site dashboard `dashboards/<name>.rk` with the full ordered widget list (every widget key kept). */
  RA.opsDashboard = function (def, widgets, existing) {
    var name = def.name, path = "dashboards/" + name + ".rk";
    var ops = fileOps(path, "dashboard", "name", name, existing, function (ed) {
      if (ed.created) {
        Object.keys(def).forEach(function (k) {
          if (k !== "name" && k !== "widgets" && k !== "$schema" && def[k] !== undefined) ed.put([k], def[k]);
        });
      }
      ed.put(["widgets"], widgets);
    });
    return { title: "Ubah tata letak dasbor " + (def.label ? (typeof def.label === "object" ? def.label.id || name : def.label) : name), ops: ops };
  };

  /* ---------------------------------------------------------------- message texts (contract 0116 §8) */

  /** The company's words for a message: for a unit's message (msg.app set) the overlay custom/message.<name>.rk, for a
   *  site message its own messages/<name>.rk. subject and body are the new texts ("" leaves a text as it is: the
   *  message's own subject cannot be removed from here); a text equal to the one in force is not written. */
  RA.opsMessageText = function (msg, subject, body, existing) {
    var path = msg.path || (msg.app ? "custom/message." + msg.name + ".rk" : "messages/" + msg.name + ".rk");
    var site = path.indexOf("messages/") === 0;
    function text(v) { return isObj(v) ? String(v.id || "") : String(v == null ? "" : v); }
    function differs(now, next) { return String(next).trim() !== "" && String(next) !== text(now); }
    var ops;
    if (site) {
      if (!existing) throw new Error("Berkas pesan " + msg.name + " tidak ditemukan");
      ops = fileOps(path, "message", "name", msg.name, existing, function (ed) {
        if (differs(ed.get(["subject"]), subject)) ed.put(["subject"], putText(ed.get(["subject"]), subject));
        if (differs(ed.get(["body"]), body)) ed.put(["body"], putText(ed.get(["body"]), body));
      });
    } else {
      ops = fileOps(path, "message-overlay", "message", msg.name, existing, function (ed) {
        if (differs(ed.get(["subject"]) || msg.subject, subject)) ed.put(["subject"], putText(ed.get(["subject"]) || msg.subject, subject));
        if (differs(ed.get(["body"]) || msg.body, body)) ed.put(["body"], putText(ed.get(["body"]) || msg.body, body));
      });
    }
    if (!ops.some(function (o) { return o.op === "patch"; })) throw new Error("Belum ada yang diubah");
    return { title: "Ubah pesan " + (L(msg.label) || msg.name), ops: ops };
  };
  /** A text in the shape the file had: a label keeps its English, a plain string stays a string. */
  function putText(prev, next) {
    if (isObj(prev)) { var l = clone(prev); l.id = String(next); return l; }
    return typeof prev === "string" ? String(next) : lbl(next);
  }

  /* ---------------------------------------------------------------- views overlays */

  function overlayOps(model, existing, edit) {
    return fileOps("custom/" + model + ".rk", "overlay", "model", model, existing, edit);
  }

  /* The kernel applies views.<view>.add after a replaced layout or column list, so a field the new list already places
   * (the app shows merged metadata, added fields included) is dropped from add; else it would show twice. */
  function dropPlaced(ed, view, placed) {
    var add = ed.get(["views", view, "add"]);
    if (!Array.isArray(add)) return;
    var keep = add.filter(function (a) { return placed.indexOf(isObj(a) ? a.field : a) < 0; });
    if (keep.length !== add.length) ed.put(["views", view, "add"], keep);
  }
  function layoutFields(layout) {
    var out = [];
    (layout || []).forEach(function (s) { (s.columns ? [].concat.apply([], s.columns) : s.fields || []).forEach(function (n) { out.push(n); }); });
    return out;
  }

  RA.opsFormLayout = function (model, layout, existing) {
    return { title: "Ubah urutan isian formulir " + model, ops: overlayOps(model, existing, function (ed) {
      ed.put(["views", "form", "layout"], layout);
      dropPlaced(ed, "form", layoutFields(layout));
    }) };
  };
  RA.opsListColumns = function (model, columns, existing) {
    return { title: "Ubah kolom daftar " + model, ops: overlayOps(model, existing, function (ed) {
      ed.put(["views", "list", "columns"], columns);
      dropPlaced(ed, "list", (columns || []).map(function (c) { return isObj(c) ? c.field : c; }));
    }) };
  };
  RA.opsKanbanColumns = function (model, values, existing) {
    return { title: "Ubah urutan kolom papan " + model, ops: overlayOps(model, existing, function (ed) { ed.put(["views", "kanban", "columns"], values); }) };
  };

  /* ---------------------------------------------------------------- menu */

  /** layouts/<layoutName>.rk nav.side. `config` (optional) is the parsed config.rk (or just its layout name): when the layout
   * file is new and config.layout differs, config.rk is pointed at it with `replace` if it has a layout key, else `add`. */
  RA.opsMenu = function (layoutName, side, existing, config) {
    var ops = fileOps("layouts/" + layoutName + ".rk", "layout", "name", layoutName, existing, function (ed) { ed.put(["nav", "side"], side); });
    var current = isObj(config) ? config.layout : config;
    if (!existing && current !== layoutName) {
      var present = isObj(config) ? has(config, "layout") : typeof config === "string";
      ops.push({ op: "patch", path: "config.rk", patch: [{ op: present ? "replace" : "add", path: "/layout", value: layoutName }] });
    }
    return { title: "Ubah menu samping", ops: ops };
  };

  /* ---------------------------------------------------------------- additions */

  var TYPES = { teks: "data", angka: "int", tanggal: "date", pilihan: "select", "ya-tidak": "check", "ya tidak": "check", yatidak: "check" };
  function kernelType(t) {
    var k = String(t == null ? "" : t).toLowerCase();
    return TYPES[k] || (k ? k : "data");
  }
  function uniqueName(base, taken, max) {
    var n = base, i = 2;
    while (taken.indexOf(n) >= 0) { var suf = "_" + i++; n = base.slice(0, max - suf.length) + suf; }
    return n;
  }
  function names(list) { return (list || []).map(function (f) { return f && f.name; }); }
  function fieldDef(label, type, name, optionLabels) {
    var f = { name: name, type: kernelType(type), label: lbl(label) };
    if (f.type === "select") {
      var vals = [];
      f.options = (optionLabels || []).map(function (o) {
        var text = isObj(o) ? (o.label && (o.label.id || o.label) || o.value) : o;
        var v = isObj(o) && o.value ? o.value : rawSlug(text) || "pilihan";
        v = uniqueName(v, vals, 60); vals.push(v);
        return { value: v, label: lbl(text) };
      });
      if (!f.options.length) f.options = [{ value: "pilihan_1", label: lbl("Pilihan 1") }];
    }
    return f;
  }

  /** Company field on a model: fields + views.form.add + views.list.add. */
  RA.opsAddField = function (model, spec, existing) {
    var name = slugField(spec.label);
    var ops = overlayOps(model, existing, function (ed) {
      name = uniqueName(name, names(ed.get(["fields"])), 63);
      ed.append(["fields"], fieldDef(spec.label, spec.type, name, spec.options));
      ed.append(["views", "form", "add"], { field: name });
      ed.append(["views", "list", "add"], { field: name });
    });
    return { title: "Tambah kolom isian " + spec.label + " di " + modelLabel(model, spec.modelLabel), fieldName: name, ops: ops };
  };

  /* Contract 0126: the company's overrides of an app field's properties (overlay `overrides.<field>`). */
  var OVERRIDE_FLAGS = ["required", "hidden", "read_only", "in_list"];
  var OVERRIDE_TEXTS = ["help", "default"];

  /** Whether field f (merged meta) is locked against loosening overrides (meta.LockReason): locked: true, a money or
   * stock field, or the currency or rate field of a money field among fields. */
  RA.fieldLocked = function (f, fields) {
    if (!f) return false;
    if (f.locked === true || f.stock === true) return true;
    if (typeof f.money === "boolean") { if (f.money) return true; } else if (f.type === "currency" || f.type === "money") return true;
    return (fields || []).some(function (m) {
      return m && m.type === "money" && (m.currency_field === f.name || (m.rate_field || "rate") === f.name);
    });
  };

  /** What the form may offer for field f: {flags: {key: allowed}, default: allowed}. A locked field may only get
   * stricter (no flag turned off where it is on, no default) unless the overlay itself set that flag (its own value
   * can go); a heading takes only label, help and hidden; a password no default or in_list; a computed field no default. */
  RA.overrideOptions = function (f, fields, own) {
    own = own || {};
    var locked = RA.fieldLocked(f, fields), out = { flags: {}, text: {}, locked: locked };
    OVERRIDE_FLAGS.forEach(function (k) {
      var ok = !(locked && f[k] === true && !has(own, k));
      if (f.type === "heading" && k !== "hidden") ok = false;
      if (f.type === "password" && k === "in_list") ok = false;
      out.flags[k] = ok;
    });
    out.text.help = true;
    out.text["default"] = !locked && !f.compute && f.type !== "heading" && f.type !== "password";
    return out;
  };

  /** Ops for the overrides of field `field` of `model`. want: {label, help, default: text; required, hidden, read_only,
   * in_list: booleans}; ctx.current is the field as the app shows it now (merged meta). A key is written only when it
   * changes what the app shows; turning back a value the overlay set removes that override (the app's value returns). The
   * label goes to labels.<field> when the overlay words the field there already. Throws when nothing changes. */
  RA.opsFieldOverrides = function (model, field, want, existing, ctx) {
    ctx = ctx || {};
    var cur = ctx.current || {};
    var label = String(want.label == null ? "" : want.label).trim();
    var ops = overlayOps(model, existing, function (ed) {
      var at = ["overrides", field];
      function own(k) { return ed.get(at.concat([k])); }
      function setKey(k, v, now) {
        var o = own(k);
        if (o !== undefined) {
          if (JSON.stringify(o) !== JSON.stringify(v)) ed.del(at.concat([k]));
          return;
        }
        if (JSON.stringify(now) !== JSON.stringify(v)) ed.put(at.concat([k]), v);
      }
      if (label && label !== (L(cur.label) || "")) {
        if (ed.get(["labels", field]) !== undefined) ed.put(["labels", field], putText(ed.get(["labels", field]), label));
        else ed.put(at.concat(["label"]), putText(own("label") || cur.label, label));
      }
      OVERRIDE_FLAGS.forEach(function (k) { if (has(want, k)) setKey(k, !!want[k], !!cur[k]); });
      OVERRIDE_TEXTS.forEach(function (k) {
        if (!has(want, k)) return;
        var v = String(want[k] == null ? "" : want[k]).trim(), now = k === "help" ? (L(cur.help) || "") : (cur[k] == null ? "" : String(cur[k]));
        if (v === now) return;
        if (!v) { ed.del(at.concat([k])); return; }
        ed.put(at.concat([k]), k === "help" ? putText(own(k) || cur.help, v) : v);
      });
      var left = ed.get(at);
      if (isObj(left) && !Object.keys(left).length) ed.del(at);
      var all = ed.get(["overrides"]);
      if (isObj(all) && !Object.keys(all).length) ed.del(["overrides"]);
    });
    if (!ops.some(function (o) { return o.op === "patch"; })) throw new Error("Belum ada yang diubah");
    return { title: "Atur kolom " + (label || L(cur.label) || field) + " di " + modelLabel(model, ctx.modelLabel), ops: ops };
  };

  /** One more option on a select field (overlay `options.<field>`). ctx (optional): {baseOptions: the model's options of that
   * field (values or {value}), modelLabel, kanbanColumns: the board's current views.kanban.columns (merged meta)}. Throws an Error (Bahasa Indonesia) when the value already exists. */
  RA.opsAddStatus = function (model, field, opt, existing, ctx) {
    ctx = ctx || {};
    var value = opt.value || rawSlug(opt.label) || "baru";
    var ops = overlayOps(model, existing, function (ed) {
      var taken = (ctx.baseOptions || []).concat(ed.get(["options", field]) || []).map(function (o) { return isObj(o) ? o.value : o; });
      if (taken.indexOf(value) >= 0) throw new Error("Tahap " + value + " sudah ada");
      ed.append(["options", field], { value: value, label: lbl(opt.label) });
      // an ordered board shows only the values in views.kanban.columns: the new stage joins them
      var cols = ed.get(["views", "kanban", "columns"]);
      if (Array.isArray(cols) && cols.length) ed.append(["views", "kanban", "columns"], value);
      else if (Array.isArray(ctx.kanbanColumns) && ctx.kanbanColumns.length) ed.put(["views", "kanban", "columns"], ctx.kanbanColumns.concat([value]));
    });
    return { title: "Tambah status " + opt.label + " di " + (ctx.modelLabel || model), ops: ops };
  };

  /** One approval policy (contract 0007 shape) appended to the overlay's approvals. */
  RA.opsAddApproval = function (model, spec, existing) {
    var ops = overlayOps(model, existing, function (ed) {
      var item = { name: uniqueName(slugName(spec.name || spec.label || spec.on), names(ed.get(["approvals"])), 60), on: spec.on };
      if (spec.when) item.when = spec.when;
      item.approvers = spec.approvers.slice();
      if (spec.label) item.label = lbl(spec.label);
      ed.append(["approvals"], item);
    });
    return { title: "Tambah persetujuan " + (spec.label || spec.on) + " di " + model, ops: ops };
  };

  /* A flow on <model>.updated. In record-event flows event = the record's fields plus {model, name, op, record, before};
   * event.name is the RECORD's name. The triggering record is event; step 1 finds it again as `record` (update needs a variable that
   * holds a record), step 2 runs when `when` is true: set {field: CEL} updates it, notify <who> sends a message. */
  RA.opsAddAutomation = function (app, model, spec, unitKind) {
    var name = slugName(spec.name || spec.label);
    var path = unitPath({ unit: app, kind: unitKind }) + "flows/" + name + ".rk";
    var step = {};
    if (spec.when) step["if"] = spec.when;
    if (spec.set) { step.update = "record"; step.set = clone(spec.set); }
    else {
      step.notify = spec.notify;
      if (spec.channel) step.channel = spec.channel;
      if (spec.template) step.template = typeof spec.template === "string" ? lbl(spec.template) : spec.template;
    }
    var ops = fileOps(path, "flow", "name", name, null, function (ed) {
      if (spec.label) ed.put(["label"], lbl(spec.label));
      ed.put(["on"], model + ".updated");
      ed.put(["steps"], [{ find: model, where: "name == event.name", as: "record" }, step]);
    });
    return { title: "Tambah otomatisasi " + (spec.label || name) + " di " + model, ops: ops };
  };

  /** The folder of a unit's files as a change-set path prefix: the site company module (contract 0016) is the site
   *  itself, a module modules/<m>/, a 0.4 app apps/<a>/. */
  function unitPath(home) {
    if (home.kind === "site") return "";
    return (home.kind === "module" ? "modules/" : "apps/") + home.unit + "/";
  }

  /** The permissions a new table copies: the first model of the menu group it joins when that has permissions, else
   *  the first model of `app` (a unit name) that has them; undefined when none has (contract 0015 §2, 0016). */
  function siblingPermissions(meta, app, side) {
    var models = (meta && meta.models) || {}, group = null;
    if (Array.isArray(side)) side.forEach(function (g) { if (!group && g && g.group && g.group.id === "Tabel baru") group = g; });
    var first = group && (group.items || []).map(function (it) { return isObj(it) ? it.to : it; })
      .filter(function (to) { return typeof to === "string" && to.indexOf("model:") === 0; })[0];
    var fm = first && models[first.slice(6)];
    if (fm && Array.isArray(fm.permissions)) return clone(fm.permissions);
    var names = Object.keys(models).filter(function (n) { return (models[n].app === app || models[n].module === app) && Array.isArray(models[n].permissions); });
    return names.length ? clone(models[names[0]].permissions) : undefined;
  }

  /** New table: models/<name>.rk plus a `nav.side` entry in the layout (group "Tabel baru"). home: {unit, kind, near}
   *  from RA.tableHome: kind "site" → the site company module, models/x_<slug>.rk (contract 0016); "module" →
   *  modules/<m>/, "app" → apps/<a>/ (a bare unit name means apps/). near: the unit whose models lend their permissions.
   *  meta (optional): the merged metadata, for the permissions copied from a sibling model. */
  RA.opsAddModel = function (home, spec, layoutName, layoutExisting, meta) {
    if (!isObj(home)) home = { unit: home, kind: "app" };
    var perms = siblingPermissions(meta, home.near || home.unit, layoutExisting && layoutExisting.parsed && layoutExisting.parsed.nav && layoutExisting.parsed.nav.side);
    var name = slugName(spec.label);
    if (home.kind === "site") name = ("x_" + name).slice(0, 60).replace(/_+$/, "");
    var path = unitPath(home) + "models/" + name + ".rk";
    var fields = [], taken = [];
    (spec.fields || []).forEach(function (f) {
      var n = uniqueName(slugName(f.label), taken, 60); taken.push(n);
      fields.push(fieldDef(f.label, f.type, n, f.options));
    });
    if (!fields.length) fields.push(fieldDef("Nama", "data", "nama"));
    var modelOps = fileOps(path, "model", "name", name, null, function (ed) {
      ed.put(["label"], lbl(spec.label));
      ed.put(["title_field"], fields[0].name);
      ed.put(["fields"], fields);
      ed.put(["views"], {
        list: { columns: [fields[0].name] },
        form: { layout: [{ section: lbl("Umum"), fields: fields.map(function (f) { return f.name; }) }] }
      });
      if (perms) ed.put(["permissions"], perms);
    });
    var entry = { to: "model:" + name, label: lbl(spec.label) };
    var menuOps = fileOps("layouts/" + layoutName + ".rk", "layout", "name", layoutName, layoutExisting, function (ed) {
      var side = ed.get(["nav", "side"]), idx = -1;
      if (Array.isArray(side)) side.forEach(function (g, i) { if (idx < 0 && g && g.group && g.group.id === "Tabel baru") idx = i; });
      if (idx >= 0) ed.append(["nav", "side", idx, "items"], entry);
      else ed.append(["nav", "side"], { group: lbl("Tabel baru"), items: [entry] });
    });
    return { title: "Tambah tabel " + spec.label, modelName: name, ops: modelOps.concat(menuOps) };
  };

  /* ---------------------------------------------------------------- helpers for the Ubah UI */

  function L(v) {
    if (v == null) return "";
    if (isObj(v)) return v.id || v.en || "";
    return String(v);
  }

  var RISK = { low: "Risiko rendah", medium: "Risiko sedang", high: "Risiko tinggi" };
  RA.riskLabel = function (risk) { return RISK[risk] || "Risiko belum diketahui"; };

  /** The reasons in the last `proposed` history note ("risk medium: medium: new field x; low: views overlay"). */
  RA.riskReasons = function (cs) {
    var hist = (cs && cs.history) || [], note = "";
    for (var i = hist.length - 1; i >= 0; i--) if (hist[i] && hist[i].status === "proposed") { note = hist[i].note || ""; break; }
    var m = /^risk \w+:\s*(.*)$/.exec(note);
    if (!m) return [];
    var seen = {};
    return m[1].split(/;\s*/).map(function (r) { return r.replace(/^(low|medium|high):\s*/, ""); })
      .filter(function (r) { if (!r || seen[r]) return false; seen[r] = 1; return true; }); // one reason per op: a create + patch repeats it
  };

  /* The kernel words risk reasons in English (they also land in the audit log and the Console). The change-set card
   * shows them to owners, so the known shapes (kernel/internal/changeset/risk.go) are said in Bahasa Indonesia; an
   * unknown one is shown as is. Specific shapes come before the general ones. */
  var REASON_ID = [
    [/^installs unofficial connector (\S+) \(the vendor may ban numbers or accounts\)$/, "Memasang sambungan tidak resmi $1: penyedianya bisa memblokir nomor atau akun usaha"],
    [/^installs (.+) \(with what they require\)$/, "Memasang $1 beserta yang dibutuhkannya"],
    [/^removes (.+) \(preview counts their rows; rows stay, tables are kept\)$/, "Melepas $1 (pratinjau menghitung datanya; data dan tabelnya tetap disimpan)"],
    [/^changes the range of module (\S+) \((.*)\)$/, "Mengubah rentang versi modul $1 ($2)"],
    [/^(\S+) leaves config\.modules but stays installed \(another unit requires it\)$/, "$1 keluar dari config.modules tapi tetap terpasang karena dibutuhkan bagian lain"],
    [/^config\.apps \/ config\.modules: the installed units stay the same$/, "Yang terpasang tetap sama"],
    [/^config\.rk unchanged$/, "config.rk tidak berubah"],
    [/^changes system capabilities \(system\.rk\)$/, "Mengubah kapabilitas sistem (system.rk)"],
    [/^changes plans \(features\.rk\)$/, "Mengubah paket (features.rk)"],
    [/^changes roles \((.+)\)$/, "Mengubah peran ($1)"],
    [/^deletes (.+)$/, "Menghapus $1"],
    [/^company automation (.+)$/, "Otomasi perusahaan $1"],
    [/^edits (\w+) file (\S+) \(.*\)$/, "Mengubah berkas $1 $2 (berkas itu milik pembuat app; perusahaan mengubah model lewat custom/<model>.rk)"],
    [/^new dashboard (.+)$/, "Dasbor baru $1"],
    [/^new work screen (.+)$/, "Layar kerja baru $1"],
    [/^new model (\S+) with money\/stock field (.+)$/, "Model baru $1 dengan kolom uang atau stok $2"],
    [/^new model (\S+) without permissions: every role has full access$/, "Model baru $1 tanpa izin: semua peran bisa membuka dan mengubahnya"],
    [/^new model (.+)$/, "Model baru $1"],
    [/^new data patch (\S+) \(changes the records of every organisation once\)$/, "Perbaikan data baru $1 (mengubah data setiap organisasi sekali)"],
    [/^new file (.+)$/, "Berkas baru $1"],
    [/^new overlay (\S+) with (.+)$/, "Lapisan perusahaan baru $1 dengan $2"],
    [/^site dashboard \((.+)\)$/, "Dasbor situs ($1)"],
    [/^presentation \((.+)\)$/, "Tampilan ($1)"],
    [/^removes field (\S+) from (\S+) \(its data stays\)$/, "Menghapus kolom $1 dari $2 (datanya tetap disimpan)"],
    [/^adds money\/stock field (\S+) to (.+)$/, "Menambah kolom uang atau stok $1 ke $2"],
    [/^adds field (\S+) to (.+)$/, "Menambah kolom $1 ke $2"],
    [/^relabels field (\S+) of (.+)$/, "Mengganti label kolom $1 di $2"],
    [/^changes money\/stock field (\S+) of (.+)$/, "Mengubah kolom uang atau stok $1 di $2"],
    [/^changes field (\S+) of a submittable model \((.+)\)$/, "Mengubah kolom $1 di model yang bisa diajukan ($2)"],
    [/^changes field (\S+) of (.+)$/, "Mengubah kolom $1 di $2"],
    [/^changes rules of (.+)$/, "Mengubah aturan $1"],
    [/^changes permissions of (.+)$/, "Mengubah izin $1"],
    [/^changes append_only of (\S+) \(.*\)$/, "Mengubah append_only $1 (baris buku besar jadi bisa diubah, atau sebaliknya)"],
    [/^changes approvals of (.+)$/, "Mengubah persetujuan $1"],
    [/^changes select options of a submittable model \((.+)\)$/, "Mengubah pilihan di model yang bisa diajukan ($1)"],
    [/^changes select options of (.+)$/, "Mengubah pilihan $1"],
    [/^changes views of (.+)$/, "Mengubah tampilan $1"],
    // the company's overrides of an app field (contract 0126); the keys in brackets are said in words too
    [/^changes how field (\S+) of (\S+) is shown \((.+)\)$/, function (_, f, m, k) { return "Mengubah tampilan kolom " + f + " di " + m + " (" + overrideWords(k) + ")"; }],
    [/^overrides locked field (\S+) of (\S+) \((.+)\) \[(.+)\]$/, function (_, f, m, k) { return "Mengubah kolom terkunci " + f + " di " + m + " (" + overrideWords(k) + "); kolom ini hanya boleh dibuat lebih ketat"; }],
    [/^overrides field (\S+) of (\S+), which some roles may not change or see \((.+)\)$/, function (_, f, m, k) { return "Mengubah kolom " + f + " di " + m + " yang dibatasi untuk sebagian peran (" + overrideWords(k) + ")"; }],
    [/^overrides field (\S+) of a submittable model (\S+) \((.+)\)$/, function (_, f, m, k) { return "Mengubah kolom " + f + " di model yang bisa diajukan " + m + " (" + overrideWords(k) + ")"; }],
    [/^overrides field (\S+) of (\S+) \((.+)\)$/, function (_, f, m, k) { return "Mengubah kolom " + f + " di " + m + " (" + overrideWords(k) + ")"; }],
    [/^field (\S+) of (\S+) copies (\S+) \(hidden from some roles\) through its default override$/, "Nilai awal kolom $1 di $2 menyalin $3, yang disembunyikan dari sebagian peran"],
    // the company's words (contract 0049): a field or a table renamed, an app's menu groups renamed
    [/^relabels (\S+) of (\S+): "(.*)" -> "(.*)"$/, 'Mengganti nama kolom $1 di $2: "$3" menjadi "$4"'],
    [/^relabels (\S+): "(.*)" -> "(.*)"$/, 'Mengganti nama tabel $1: "$2" menjadi "$3"'],
    [/^changes menu labels of (.+)$/, "Mengganti nama grup menu di $1"],
    [/^changes (.+)$/, "Mengubah $1"]
  ];
  var OVERRIDE_WORDS = { required: "wajib diisi", hidden: "disembunyikan", read_only: "hanya dibaca", "default": "nilai awal", label: "nama", help: "keterangan", in_list: "tampil di daftar", personal: "data pribadi" };
  function overrideWords(keys) {
    return String(keys).split(/,\s*/).map(function (k) { return OVERRIDE_WORDS[k] || k; }).join(", ");
  }
  RA.riskReasonText = function (r) {
    for (var i = 0; i < REASON_ID.length; i++) if (REASON_ID[i][0].test(r)) return r.replace(REASON_ID[i][0], REASON_ID[i][1]);
    return r;
  };

  /** One data patch of a preview (contract 0134 §5) as a sentence: what its dry run would change here, or why it failed. */
  RA.patchLine = function (x) {
    var name = L(x.label) || (x.unit + "/" + x.name), parts = [];
    if (x.error) return "Perbaikan data " + name + " gagal di uji coba: " + x.error;
    if (x.ran === false) return "Perbaikan data " + name + " dijalankan saat diterapkan";
    if (x.created) parts.push(x.created + " dibuat");
    if (x.updated) parts.push(x.updated + " diubah");
    if (x.deleted) parts.push(x.deleted + " dihapus");
    return "Perbaikan data " + name + ": " + (parts.length ? parts.join(", ") : "tidak ada data yang berubah") +
      (x.idempotent === false ? " (kalau dijalankan lagi masih mengubah data)" : "");
  };

  /** The change set's dry run as display lines [{kind: migration|file|affected|patch|note, text}]. meta (optional) names models. */
  RA.dryRunLines = function (cs, meta) {
    var p = cs && cs.preview, out = [];
    if (!p) return out;
    (p.migrations || []).forEach(function (sql) { out.push({ kind: "migration", text: sql }); });
    (p.files || []).forEach(function (f) {
      out.push({ kind: "file", text: (f.before == null ? "Buat " : f.after == null ? "Hapus " : "Ubah ") + f.path });
    });
    var models = (meta && meta.models) || {};
    Object.keys(p.affected || {}).forEach(function (m) {
      var n = p.affected[m];
      if (n > 0) out.push({ kind: "affected", text: n + " data " + (L((models[m] || {}).label) || m) + " terdampak" });
    });
    (p.patches || []).forEach(function (x) { out.push({ kind: "patch", text: RA.patchLine(x) }); });
    (p.notes || []).forEach(function (t) { out.push({ kind: "note", text: t }); });
    if (p.reversible === false) out.push({ kind: "note", text: "Tidak bisa dibatalkan otomatis" });
    return out;
  };

  /** nav.side groups for the menu the app shows without a layout nav: dashboards, then each app's menu groups, then the
   *  module groups of a composed site (meta.menu). */
  RA.sideFromMenus = function (meta) {
    var models = meta.models || {}, dashes = meta.dashboards || {}, out = [], d = [];
    // the kernel's module groups of a composed site (contract 0032 §5) count like app menus
    (meta.apps || []).concat(meta.menu || []).forEach(function (a) {
      (a.dashboards || []).forEach(function (n) { if (dashes[n]) d.push({ to: "dashboard:" + n }); });
    });
    if (d.length) out.push({ group: lbl("Dasbor"), items: d });
    (meta.apps || []).forEach(function (a) {
      (a.menu || []).forEach(function (g) {
        var items = (g.items || []).map(function (it) {
          if (typeof it === "string") return models[it] ? { to: "model:" + it } : null;
          // a sub-menu (contract 0037) stays one in nav.side
          var kids = ((it && it.items) || []).filter(function (m) { return models[m]; }).map(function (m) { return { to: "model:" + m }; });
          if (!kids.length) return null;
          var sub = { label: it.label || lbl(kids[0].to), items: kids };
          if (it.icon) sub.icon = it.icon;
          return sub;
        }).filter(Boolean);
        var grp = { group: lbl(L(g.group) || L(a.title) || a.name), items: items };
        if (typeof g.collapsed === "boolean") grp.collapsed = g.collapsed;
        if (items.length) out.push(grp);
      });
    });
    (meta.menu || []).forEach(function (g) {
      var items = (g.items || []).filter(function (m) { return models[m]; }).map(function (m) { return { to: "model:" + m }; });
      if (items.length) out.push({ group: lbl(L(g.group) || g.module), items: items });
    });
    return out;
  };

  var DASH_KEYS = ["label", "description", "periods", "default_period", "roles", "cache"];
  var WIDGET_KEYS = ["name", "label", "description", "type", "source", "model", "filter", "period", "aggregate", "field", "chart", "group_by", "grain",
    "sort", "limit", "columns", "span", "good_when", "compact", "if", "empty"];
  function pick(o, keys) {
    var out = {};
    keys.forEach(function (k) { if (o && o[k] !== undefined) out[k] = clone(o[k]); });
    return out;
  }
  /** The installed dashboard as a site dashboard definition (only the schema's keys; meta adds `app`). */
  RA.dashDef = function (meta, name) {
    var d = ((meta && meta.dashboards) || {})[name] || {};
    var out = { name: name };
    Object.keys(pick(d, DASH_KEYS)).forEach(function (k) { out[k] = clone(d[k]); });
    out.widgets = (d.widgets || []).map(function (w) { return pick(w, WIDGET_KEYS); });
    return out;
  };

  /** The unit a model belongs to and whether it is an app (apps/), a module (modules/) or the site company module
   *  (kind "site", contract 0016). */
  RA.unitOf = function (meta, model) {
    var mm = ((meta && meta.models) || {})[model] || {}, unit = mm.app || mm.module;
    var isApp = ((meta && meta.apps) || []).some(function (a) { return a && a.name === unit; });
    var isSite = ((meta && meta.modules) || []).some(function (m) { return m && m.name === unit && m.kind === "site"; });
    return { unit: unit, kind: isSite ? "site" : isApp ? "app" : "module" };
  };

  /** The unit a new table sits next to: the unit of the model on screen, else the module of the app's first menu model,
   *  else the app's first module; a 0.4 app (kind legacy) is its own unit. */
  function nearUnit(meta, routeModel, appName) {
    var apps = (meta && meta.apps) || [], ap = apps.filter(function (a) { return a && a.name === appName; })[0] || {};
    if (routeModel && ((meta && meta.models) || {})[routeModel]) return RA.unitOf(meta, routeModel).unit;
    if (ap.kind !== "app") return appName;
    var first = null;
    (ap.menu || []).forEach(function (g) {
      (g && g.items || []).forEach(function (it) {
        // a model name, a link {to}, or a sub-menu {label, items} (contract 0037)
        (isObj(it) && Array.isArray(it.items) ? it.items : [it]).forEach(function (x) {
          var m = isObj(x) ? String(x.to || "").replace(/^model:/, "") : x;
          if (!first && ((meta.models || {})[m])) first = m;
        });
      });
    });
    if (first) return RA.unitOf(meta, first).unit;
    return (ap.modules || [])[0] || appName;
  }

  /** Where a new table goes: always the site company module (contract 0016: company changes never edit apps or
   *  catalogue modules). near is the unit next to it (nearUnit), whose models lend their permissions. */
  RA.tableHome = function (meta, routeModel, appName) {
    return { unit: "site", kind: "site", near: nearUnit(meta, routeModel, appName) };
  };

  function celLit(f, text, what) {
    var t = f && f.type, v = String(text == null ? "" : text).trim();
    if (t === "check") return v === "true" || v === "1" || v.toLowerCase() === "ya" ? "true" : "false";
    if (t === "int" || t === "float" || t === "currency" || t === "percent") {
      if (!/^-?\d+([.,]\d+)?$/.test(v)) throw new Error(what + " harus berupa angka");
      return v.replace(",", ".");
    }
    return "'" + v.replace(/\\/g, "\\\\").replace(/'/g, "\\'") + "'";
  }
  /** "When <field> becomes <value>, set <target> to <to>" as an opsAddAutomation spec (update flow). Throws in Bahasa
   *  Indonesia on a bad value. */
  RA.automationSpec = function (mm, a) {
    var fields = (mm && mm.fields) || [];
    function fd(n) { return fields.filter(function (f) { return f.name === n; })[0]; }
    var f = fd(a.field), t = fd(a.target);
    if (!f || !t) throw new Error("Pilih kolom pemicu dan kolom yang diisi");
    if (a.field === a.target) throw new Error("Kolom yang diisi harus berbeda dari kolom pemicu");
    var opt = (f.options || []).filter(function (o) { return o.value === a.value; })[0];
    var shown = opt ? L(opt.label) || a.value : a.value;
    var set = {}, v = celLit(f, a.value, "Nilai pemicu");
    set[a.target] = celLit(t, a.to, "Nilai isian");
    return { label: "Saat " + (L(f.label) || f.name) + " jadi " + shown + ", isi " + (L(t.label) || t.name),
      // only when the field BECOMES the value (before is null on created), so later edits of the target stick
      when: "record." + f.name + " == " + v + " && (event.before == null || event.before." + f.name + " != " + v + ")", set: set };
  };

  /** A copy of a form layout with one field moved. from/to: {s: section index, c: column index (sections with
   *  `columns`), i: position}. Within one list `to.i` is the final position; into another list the field goes before i. */
  RA.moveInLayout = function (layout, from, to) {
    var out = clone(layout || []);
    function list(at) { var sec = out[at.s] || {}; return sec.columns ? sec.columns[at.c || 0] : sec.fields; }
    var src = list(from), dst = list(to);
    if (!src || !dst || from.i < 0 || from.i >= src.length) return out;
    var it = src.splice(from.i, 1)[0];
    dst.splice(Math.max(0, Math.min(dst.length, to.i)), 0, it);
    return out;
  };

  /* ---------------------------------------------------------------- menu (layout nav.side) */

  /** The menu as nav.side: the layout's when it has one, else the app menus converted. */
  RA.menuSide = function (meta) {
    var side = meta.layout && meta.layout.nav && meta.layout.nav.side;
    return Array.isArray(side) && side.length ? clone(side) : RA.sideFromMenus(meta);
  };

  /** config.rk and the layout file the menu lives in → {name, existing, config}. */
  RA.menuFiles = function (api) {
    return api.file("config.rk").then(function (cfg) {
      var conf = (cfg && cfg.parsed) || {}, name = conf.layout || "utama";
      return api.file("layouts/" + name + ".rk").then(function (ex) { return { name: name, existing: ex, config: conf }; });
    });
  };

  /** A new table and its menu entry. When the layout file has no nav.side yet, the shown menu is written first so the
   *  sidebar keeps every entry it had. */
  RA.opsAddTable = function (meta, files, home, spec) {
    var ex = files.existing, side = ex && ex.parsed && ex.parsed.nav && ex.parsed.nav.side;
    if (Array.isArray(side) && side.length) return RA.opsAddModel(home, spec, files.name, ex, meta);
    var shown = RA.menuSide(meta), seed = RA.opsMenu(files.name, shown, ex, files.config);
    var after = clone((ex && ex.parsed) || { name: files.name });
    after.nav = Object.assign({}, after.nav || {}, { side: shown });
    var add = RA.opsAddModel(home, spec, files.name, { parsed: after }, meta);
    return { title: add.title, modelName: add.modelName, ops: add.ops.slice(0, 2).concat(seed.ops, add.ops.slice(2)) };
  };

  /** Embedding (contract 0015 §5): tell the framing page about a change set. No-op when the app is not in a frame.
   *  event: created | applied | reverted. The message carries no record data, hence target origin "*". */
  RA.postChangeset = function (event, cs, win) {
    win = win || global;
    if (!cs || !win.parent || win.parent === win) return;
    try {
      win.parent.postMessage({ type: "rangka:changeset", event: event,
        changeset: { id: cs.id, title: cs.title, status: cs.status, risk: cs.risk } }, "*");
    } catch (e) { /* a frame that refuses the message is not our failure */ }
  };

  /** One Ubah edit at a time. run(fn) calls fn (which returns a value or a Promise) unless an edit is still running, in
   *  which case it rejects with code "busy" (a second click in the same tick included). onBusy(true) when fn starts,
   *  onBusy(false) once its Promise settles, success or failure. */
  RA.makeExclusive = function (onBusy) {
    var running = false;
    function done() { running = false; if (onBusy) onBusy(false); }
    return function run(fn) {
      if (running) {
        var e = new Error("Perubahan sebelumnya masih diproses");
        e.code = "busy";
        return Promise.reject(e);
      }
      running = true;
      if (onBusy) onBusy(true);
      return Promise.resolve().then(fn).then(function (r) { done(); return r; }, function (e) { done(); throw e; });
    };
  };

  /** The change sets the pending list shows: previewed (waiting for a decision) and approved (an apply that did not
   *  happen or failed), newest first, each id once. */
  RA.pendingChangesets = function (previewed, approved) {
    var seen = {}, out = [];
    (previewed || []).concat(approved || []).forEach(function (c) { if (c && !seen[c.id]) { seen[c.id] = 1; out.push(c); } });
    return out.sort(function (a, b) { var x = a.updated_at || a.created_at || "", y = b.updated_at || b.created_at || ""; return x < y ? 1 : x > y ? -1 : 0; });
  };

  /* ================================================================ browser only from here
   * RA.UbahCtx (provided by the shell): {on, preview, busy, canApprove, canApproveHigh, run(change), edit(path, build),
   * menu(build), quiet(promise), toggle(), showPending()}. on is false while previewing or without changesets.propose;
   * preview is the previewed change set or null; busy is true from an edit's first request until the app has reloaded.
   * run proposes and, for a low-risk change by an approver, applies it (toast "Perubahan diterapkan" + "Urungkan");
   * anything else opens the change-set card. edit fetches the target file first and hands it to build(existing) →
   * {title, ops}; menu hands build the layout files {name, existing, config}; a build that throws rejects with its
   * message. run/edit/menu reject with code "busy" while another edit runs. quiet turns a rejection into a toast.
   * Components: ModeToggle, UbahBar, PreviewBanner, ChangeSetCard, EditDialog and the add dialogs (field, approval,
   * automation, status, table). */
  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useContext = React.useContext;

  function errText(e) {
    var first = e && e.body && Array.isArray(e.body.errors) && e.body.errors[0];
    if (e && e.status === 0) return "Tidak bisa terhubung ke server. Coba lagi.";
    return (first && first.message) || (e && e.message) || "Permintaan gagal";
  }
  RA.ubahError = errText;

  RA.UbahCtx = React.createContext(null);
  var OFF = { on: false, preview: null, busy: false };
  RA.useUbah = function () { return useContext(RA.UbahCtx) || OFF; };

  /* ---------------------------------------------------------------- the 40px strips under the header and the mode toggle */

  /** Pakai / Ubah. Own markup (not Segmented) so the views' `.rk-seg` selectors keep matching one control. */
  RA.ModeToggle = function (p) {
    return h("div", { className: "ap-ubah-mode", role: "group", "aria-label": "Mode" }, [["pakai", "Pakai"], ["ubah", "Ubah"]].map(function (o) {
      var on = (o[0] === "ubah") === !!p.on;
      return h("button", { key: o[0], type: "button", "aria-pressed": on ? "true" : "false", onClick: function () { if (!on) p.onChange(o[0] === "ubah"); } }, o[1]);
    }));
  };

  RA.UbahBar = function (p) {
    return h("div", { className: "ap-ubah-bar", role: "region", "aria-label": "Mode ubah" },
      h(R.Icon, { name: "edit" }), h("span", { className: "ap-ubah-bar-t" }, "Mode ubah · perubahan jadi change set"),
      p.busy ? h(R.Spinner, { size: "sm", label: "Menyimpan perubahan" }) : null,
      h(R.Button, { size: "sm", variant: "quiet", icon: "time", onClick: p.onPending }, "Perubahan menunggu"),
      p.onDone ? h(R.Button, { size: "sm", icon: "check", onClick: p.onDone }, "Selesai") : null);
  };

  RA.PreviewBanner = function (p) {
    return h("div", { className: "ap-ubah-preview", role: "status" },
      h(R.Icon, { name: "eye" }), h("span", { className: "ap-ubah-preview-t" }, "Pratinjau: " + (p.cs.title || p.cs.id)),
      h(R.Button, { size: "sm", onClick: p.onExit }, "Keluar pratinjau"));
  };

  /* ---------------------------------------------------------------- change-set card */

  var TONE = { low: "ok", medium: "warn", high: "bad" };
  var OPEN = { proposed: 1, validated: 1, invalid: 1, previewed: 1, approved: 1 };

  /** One change set (p.cs) or the pending list (p.list). Actions: onPreview(cs), onApprove(cs) → Promise,
   *  onReject(cs) → Promise, onOpen(id), onClose. */
  RA.ChangeSetCard = function (p) {
    var bs = useState(null), busy = bs[0], setBusy = bs[1];
    var es = useState(null), err = es[0], setErr = es[1];
    var ls = useState(null), list = ls[0], setList = ls[1];
    var cs = p.cs;
    useEffect(function () {
      if (!p.list) return undefined;
      var dead = false;
      setList(null);
      Promise.all([p.api.changesets({ status: "previewed" }), p.api.changesets({ status: "approved" })]).then(function (rs) {
        if (!dead) setList(RA.pendingChangesets((rs[0] && rs[0].data) || [], (rs[1] && rs[1].data) || []));
      }, function (e) { if (!dead) { setList([]); setErr(errText(e)); } });
      return function () { dead = true; };
    }, [p.list]);

    function act(kind, fn) {
      if (busy) return;
      setBusy(kind);
      setErr(null);
      Promise.resolve().then(fn).then(function () { setBusy(null); }, function (e) {
        setBusy(null);
        if (e && e.code === "busy") return;
        setErr(errText(e));
        if (cs && p.onReload) p.onReload(cs.id); // its status may have moved (approved, then the apply failed)
      });
    }
    function frame(title, body, acts) {
      return h("div", { className: "ap-ubah-card", role: "dialog", "aria-labelledby": "ap-ubah-card-t" },
        h("div", { className: "ap-ubah-card-head" }, h("h2", { id: "ap-ubah-card-t" }, title),
          h(R.IconButton, { icon: "close", label: "Tutup kartu", onClick: p.onClose })),
        h("div", { className: "ap-ubah-card-body" }, err ? h(R.Alert, { tone: "bad", title: err }) : null, body),
        h("div", { className: "ap-ubah-card-acts" }, acts));
    }

    if (p.list) {
      var rows = list == null ? h(R.Spinner, { label: "Memuat" })
        : !list.length ? h("p", { className: "ap-muted" }, "Tidak ada perubahan yang menunggu.")
          : h("ul", { className: "ap-ubah-pending" }, list.map(function (c) {
            return h("li", { key: c.id }, h("button", { type: "button", onClick: function () { p.onOpen(c.id); } },
              h("span", null, c.title || c.id), c.source === "ai" ? h(R.Lozenge, { tone: "new" }, "Dari Zafdoz") : null,
              h(R.Lozenge, { tone: c.status === "approved" ? "info" : TONE[c.risk] }, c.status === "approved" ? "Disetujui" : RA.riskLabel(c.risk))));
          }));
      return frame("Perubahan menunggu", rows, h(R.Button, { onClick: p.onClose }, "Tutup"));
    }

    var invalid = cs.status === "invalid";
    var reasons = RA.riskReasons(cs), lines = RA.dryRunLines(cs, p.meta);
    var errs = (cs.validation && cs.validation.errors) || [];
    var mayDecide = !!p.caps.approve && (cs.risk !== "high" || !!p.caps.approveHigh);
    var canApprove = mayDecide && cs.status === "previewed", canApply = mayDecide && cs.status === "approved";
    function group(kind) { return lines.filter(function (l) { return l.kind === kind; }); }
    var mig = group("migration"), files = group("file"), aff = group("affected"), patches = group("patch"), notes = group("note");
    var body = h(React.Fragment, null,
      h("p", { className: "ap-ubah-card-cs" }, h("b", null, cs.title || cs.id), " ", h(R.Lozenge, { tone: invalid ? "bad" : TONE[cs.risk] }, invalid ? "Belum valid" : RA.riskLabel(cs.risk)),
        cs.source === "ai" ? h(React.Fragment, null, " ", h(R.Lozenge, { tone: "new" }, "Dari Zafdoz")) : null),
      cs.source === "ai" ? h("p", { className: "ap-muted" }, "Diusulkan Zafdoz atas permintaan " + ((cs.author && cs.author.id) || "seseorang") + ". Periksa isinya sebelum menyetujui.") : null,
      invalid ? h("ul", { className: "ap-errlist" }, (errs.length ? errs : [{ message: "Change set ini tidak lolos validasi." }]).map(function (x, i) {
        return h("li", { key: i }, x.message, x.file ? h("span", { className: "ap-muted" }, " (" + x.file + ")") : null);
      })) : null,
      reasons.length ? h("ul", { className: "ap-ubah-reasons" }, reasons.map(function (r, i) { return h("li", { key: i }, RA.riskReasonText(r)); })) : null,
      mig.length ? h("pre", { className: "ap-ubah-sql" }, h("code", null, mig.map(function (l) { return l.text; }).join("\n"))) : null,
      files.length || aff.length || patches.length || notes.length ? h("ul", { className: "ap-ubah-dry" }, files.concat(aff, patches, notes).map(function (l, i) { return h("li", { key: i, className: "k-" + l.kind }, l.text); })) : null,
      !canApprove && !invalid && cs.status === "previewed" ? h("p", { className: "ap-muted" }, cs.risk === "high" ? "Perubahan berisiko tinggi hanya bisa disetujui pemilik usaha." : "Menunggu persetujuan orang yang berwenang.") : null);
    var acts = [];
    if (!invalid && OPEN[cs.status]) acts.push(h(R.Button, { key: "p", icon: "eye", disabled: !!busy, onClick: function () { p.onPreview(cs); } }, "Pratinjau"));
    if (canApprove) acts.push(h(R.Button, { key: "a", variant: "primary", loading: busy === "a", disabled: !!busy, onClick: function () { act("a", function () { return p.onApprove(cs); }); } }, "Setujui & terapkan"));
    if (canApply) acts.push(h(R.Button, { key: "t", variant: "primary", loading: busy === "t", disabled: !!busy, onClick: function () { act("t", function () { return p.onApply(cs); }); } }, "Terapkan"));
    if (OPEN[cs.status]) acts.push(h(R.Button, { key: "r", variant: "danger", loading: busy === "r", disabled: !!busy, onClick: function () { act("r", function () { return p.onReject(cs); }); } }, "Tolak"));
    acts.push(h(R.Button, { key: "c", variant: "quiet", onClick: p.onClose }, "Tutup"));
    return frame(invalid ? "Belum valid" : cs.status === "approved" ? "Disetujui, belum diterapkan" : "Perlu persetujuan", body, acts);
  };

  /* ---------------------------------------------------------------- dialogs */

  /** A form dialog: p.onSubmit() → Promise; success closes it, a failure (or a thrown builder error) shows inline. */
  function EditDialog(p) {
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var es = useState(null), err = es[0], setErr = es[1];
    function go(e) {
      if (e) e.preventDefault();
      if (busy) return;
      setBusy(true);
      setErr(null);
      Promise.resolve().then(p.onSubmit).then(function () { setBusy(false); p.onClose(); }, function (x) { setBusy(false); setErr(errText(x)); });
    }
    return h(R.Dialog, { title: p.title, onClose: p.onClose, footer: [
      h(R.Button, { key: "c", variant: "quiet", onClick: p.onClose }, "Batal"),
      h(R.Button, { key: "o", variant: "primary", loading: busy, disabled: busy, onClick: go }, p.confirmLabel || "Simpan")] },
      h("form", { className: "ap-ubah-form", onSubmit: go, noValidate: true },
        err ? h(R.Alert, { tone: "bad", title: err }) : null, p.children,
        h("button", { type: "submit", style: { display: "none" }, tabIndex: -1, "aria-hidden": "true" })));
  }
  RA.EditDialog = EditDialog;

  function need(v, msg) { if (!String(v || "").trim()) throw new Error(msg); return String(v).trim(); }
  function val(set) { return function (e) { set(e.target.value); }; }
  var TYPES_UI = [{ value: "Teks", label: "Teks" }, { value: "Angka", label: "Angka" }, { value: "Tanggal", label: "Tanggal" }, { value: "Pilihan", label: "Pilihan" }, { value: "Ya-tidak", label: "Ya-tidak" }];
  function lines(t) { return String(t || "").split(/\n|,/).map(function (x) { return x.trim(); }).filter(Boolean); }

  /** "Tambah kolom isian": p.model, p.u, p.meta, p.onClose. */
  RA.AddFieldDialog = function (p) {
    var ls = useState(""), label = ls[0], setLabel = ls[1];
    var ts = useState("Teks"), type = ts[0], setType = ts[1];
    var os = useState(""), opts = os[0], setOpts = os[1];
    var mm = p.meta.models[p.model] || {};
    return h(EditDialog, { title: "Tambah kolom isian", confirmLabel: "Tambah", onClose: p.onClose, onSubmit: function () {
      var l = need(label, "Isi nama kolom dulu");
      if (type === "Pilihan" && !lines(opts).length) throw new Error("Isi pilihan dulu, satu per baris");
      return p.u.edit("custom/" + p.model + ".rk", function (ex) {
        return RA.opsAddField(p.model, { label: l, type: type, options: lines(opts), modelLabel: L(mm.label) || p.model }, ex);
      });
    } },
      h(R.Field, { id: "ap-ubah-f-label", label: "Nama kolom", value: label, autoFocus: true, onChange: val(setLabel) }),
      h(R.NativeSelect, { id: "ap-ubah-f-type", label: "Jenis", value: type, options: TYPES_UI, onChange: val(setType) }),
      type === "Pilihan" ? h(R.Textarea, { id: "ap-ubah-f-opts", label: "Pilihan", hint: "Satu per baris", rows: 4, value: opts, onChange: val(setOpts) }) : null);
  };

  /** "Atur kolom" (contract 0126): the company's overrides of a field of p.model: its name, note, required, hidden,
   *  read-only, list column and starting value. A locked field (money, stock, locked: true) only gets stricter: the
   *  controls that would loosen it are off. p.model, p.meta, p.api (to read the overlay), p.u, p.onClose. */
  RA.FieldOverridesDialog = function (p) {
    var mm = p.meta.models[p.model] || {};
    var fields = (mm.fields || []).filter(function (f) { return f && f.name && !f.money_of; });
    var fs = useState(fields.length ? fields[0].name : ""), name = fs[0], setName = fs[1];
    var os = useState(null), overlay = os[0], setOverlay = os[1]; // the overlay's own overrides, once read
    var f = fields.filter(function (x) { return x.name === name; })[0] || {};
    function initial(x) {
      return { label: L(x.label), help: L(x.help), "default": x["default"] == null ? "" : String(x["default"]),
        required: !!x.required, hidden: !!x.hidden, read_only: !!x.read_only, in_list: !!x.in_list };
    }
    var vs = useState(initial(f)), v = vs[0], setV = vs[1];
    useEffect(function () { setV(initial(f)); }, [name]);
    useEffect(function () {
      if (!p.api || !p.api.file) return undefined;
      var dead = false;
      Promise.resolve(p.api.file("custom/" + p.model + ".rk")).then(function (r) {
        if (!dead) setOverlay(((r && r.parsed) || {}).overrides || {});
      }, function () { if (!dead) setOverlay({}); });
      return function () { dead = true; };
    }, [p.model]);
    if (!fields.length) {
      return h(R.Dialog, { title: "Atur kolom", onClose: p.onClose, footer: [h(R.Button, { key: "c", onClick: p.onClose }, "Tutup")] },
        h("p", { className: "ap-muted" }, "Tabel ini belum punya kolom."));
    }
    var opt = RA.overrideOptions(f, fields, (overlay || {})[name]);
    function set(k, x) { var n = Object.assign({}, v); n[k] = x; setV(n); }
    function check(k, label, hint) {
      var off = !opt.flags[k];
      return h(R.Checkbox, { key: k, id: "ap-ubah-o-" + k, label: label, checked: !!v[k], disabled: off,
        hint: off ? (opt.locked && f[k] ? "Kolom terkunci: tidak bisa dilonggarkan" : "Tidak berlaku untuk kolom ini") : hint,
        onChange: function (e) { set(k, !!(e && e.target ? e.target.checked : e)); } });
    }
    var flagLabel = { required: "Wajib diisi", hidden: "Sembunyikan di formulir", read_only: "Hanya bisa dibaca", in_list: "Tampil di daftar" };
    return h(EditDialog, { title: "Atur kolom", confirmLabel: "Simpan", onClose: p.onClose, onSubmit: function () {
      var want = { label: v.label, help: v.help, required: v.required, hidden: v.hidden, read_only: v.read_only, in_list: v.in_list };
      if (opt.text["default"]) want["default"] = v["default"];
      Object.keys(opt.flags).forEach(function (k) { if (!opt.flags[k]) delete want[k]; });
      if (f.type === "heading") delete want.in_list;
      return p.u.edit("custom/" + p.model + ".rk", function (ex) {
        return RA.opsFieldOverrides(p.model, name, want, ex, { current: f, modelLabel: L(mm.label) || p.model });
      });
    } },
      h(R.NativeSelect, { id: "ap-ubah-o-field", label: "Kolom", value: name, onChange: val(setName),
        options: fields.map(function (x) { return { value: x.name, label: (L(x.label) || x.name) + (RA.fieldLocked(x, fields) ? " (terkunci)" : "") }; }) }),
      opt.locked ? h(R.Alert, { tone: "info", title: "Kolom ini dikunci app" }, "Kolom uang, stok, atau yang ditandai terkunci hanya bisa dibuat lebih ketat: boleh diwajibkan, disembunyikan, atau dibuat hanya-baca, tapi tidak sebaliknya.") : null,
      h(R.Field, { id: "ap-ubah-o-label", label: "Nama kolom", value: v.label, onChange: function (e) { set("label", e.target.value); } }),
      h(R.Field, { id: "ap-ubah-o-help", label: "Keterangan", hint: "Tampil di bawah kolom pada formulir. Kosongkan untuk memakai keterangan app.", value: v.help, onChange: function (e) { set("help", e.target.value); } }),
      h("fieldset", { className: "ap-ubah-flags" }, h("legend", null, "Sifat kolom"),
        f.type === "heading" ? check("hidden", flagLabel.hidden) : ["required", "hidden", "read_only", "in_list"].map(function (k) {
          return check(k, flagLabel[k], k === "hidden" ? "Kolom wajib tanpa nilai awal tetap tampil" : k === "read_only" ? "Otomasi tetap bisa mengisinya" : undefined);
        })),
      opt.text["default"] ? h(R.Field, { id: "ap-ubah-o-default", label: "Nilai awal (opsional)", value: v["default"], onChange: function (e) { set("default", e.target.value); },
        hint: "Rumus saat data dibuat, misalnya 'Jakarta' (dengan tanda kutip) atau today(). Kosongkan untuk memakai nilai awal app." }) : null);
  };

  /** "Tambah persetujuan": saat Kirim/Batal, syarat (CEL, optional), penyetuju (a role). */
  RA.AddApprovalDialog = function (p) {
    var roles = Object.keys(p.meta.roles || {});
    if (roles.indexOf("owner") < 0) roles.unshift("owner");
    var os = useState("submit"), on = os[0], setOn = os[1];
    var ws = useState(""), when = ws[0], setWhen = ws[1];
    var rs = useState(roles[0]), role = rs[0], setRole = rs[1];
    return h(EditDialog, { title: "Tambah persetujuan", confirmLabel: "Tambah", onClose: p.onClose, onSubmit: function () {
      return p.u.edit("custom/" + p.model + ".rk", function (ex) {
        return RA.opsAddApproval(p.model, { on: on, when: when.trim() || undefined, approvers: [role], label: "Persetujuan " + (on === "submit" ? "kirim" : "batal") }, ex);
      });
    } },
      h(R.NativeSelect, { id: "ap-ubah-a-on", label: "Saat", value: on, options: [{ value: "submit", label: "Kirim" }, { value: "cancel", label: "Batal" }], onChange: val(setOn) }),
      h(R.Field, { id: "ap-ubah-a-when", label: "Syarat (opsional)", hint: "Contoh: grand_total > 10000000", value: when, onChange: val(setWhen) }),
      h(R.NativeSelect, { id: "ap-ubah-a-role", label: "Penyetuju", value: role, onChange: val(setRole),
        options: roles.map(function (r) { return { value: r, label: L(((p.meta.roles || {})[r] || {}).label) || r }; }) }));
  };

  function valueInput(id, label, f, v, set) {
    if (f && f.type === "select") {
      return h(R.NativeSelect, { id: id, label: label, value: v, onChange: val(set),
        options: [{ value: "", label: "Pilih…" }].concat((f.options || []).map(function (o) { return { value: o.value, label: L(o.label) || o.value }; })) });
    }
    if (f && f.type === "check") return h(R.NativeSelect, { id: id, label: label, value: v, onChange: val(set), options: [{ value: "", label: "Pilih…" }, { value: "true", label: "Ya" }, { value: "false", label: "Tidak" }] });
    return h(R.Field, { id: id, label: label, value: v, onChange: val(set) });
  }

  /** "Tambah otomasi": saat <kolom> berubah menjadi <nilai> → isi <kolom lain> dengan <nilai>. */
  RA.AddAutomationDialog = function (p) {
    var mm = p.meta.models[p.model] || {};
    var all = (mm.fields || []).filter(function (f) { return f.type !== "table" && f.type !== "link_multi"; });
    var writable = all.filter(function (f) { return !f.compute && !f.read_only; });
    var fs = useState(""), field = fs[0], setField = fs[1];
    var vs = useState(""), value = vs[0], setValue = vs[1];
    var ts = useState(""), target = ts[0], setTarget = ts[1];
    var tos = useState(""), to = tos[0], setTo = tos[1];
    function fd(n) { return all.filter(function (f) { return f.name === n; })[0]; }
    function opts(list) { return [{ value: "", label: "Pilih kolom…" }].concat(list.map(function (f) { return { value: f.name, label: L(f.label) || f.name }; })); }
    return h(EditDialog, { title: "Tambah otomasi", confirmLabel: "Tambah", onClose: p.onClose, onSubmit: function () {
      need(value, "Isi nilai pemicu dulu");
      var spec = RA.automationSpec(mm, { field: field, value: value, target: target, to: to });
      var flows = p.meta.flows || {}, base = RA.slugName(spec.label), name = base, i = 2;
      while (flows[name]) name = base.slice(0, 56) + "_" + i++;
      spec.name = name;
      return p.u.run(RA.opsAddAutomation("site", p.model, spec, "site")); // a company automation (contract 0016)
    } },
      h(R.NativeSelect, { id: "ap-ubah-o-field", label: "Saat kolom", value: field, options: opts(all), onChange: function (e) { setField(e.target.value); setValue(""); } }),
      valueInput("ap-ubah-o-value", "Berubah menjadi", fd(field), value, setValue),
      h(R.NativeSelect, { id: "ap-ubah-o-target", label: "Isi kolom", value: target, options: opts(writable), onChange: function (e) { setTarget(e.target.value); setTo(""); } }),
      valueInput("ap-ubah-o-to", "Dengan nilai", fd(target), to, setTo));
  };

  var CHANNEL_UI = { email: "Email", whatsapp: "WhatsApp", sms: "SMS", push: "Notifikasi ponsel", in_app: "Kotak masuk aplikasi" };

  /** "Ubah pesan" (contract 0116 §8): the messages of p.model, their subject and body, and a preview rendered by the
   *  kernel with p.record (the open record) or a sample. Saving proposes the change set (custom/message.<name>.rk for a
   *  unit's message, messages/<name>.rk for the company's own). p.model, p.meta, p.api, p.u, p.record, p.onClose. */
  RA.MessageDialog = function (p) {
    var list = (p.meta.messages || []).filter(function (m) { return m.model === p.model; });
    var ns = useState(list.length ? list[0].name : ""), name = ns[0], setName = ns[1];
    var msg = list.filter(function (m) { return m.name === name; })[0] || list[0] || {};
    var ss = useState(L(msg.subject)), subject = ss[0], setSubject = ss[1];
    var bs = useState(L(msg.body)), body = bs[0], setBody = bs[1];
    var ps = useState(null), prev = ps[0], setPrev = ps[1]; // the kernel's preview, or {error}
    var hasSubject = msg.channel !== "whatsapp" && msg.channel !== "sms"; // a text message has no subject
    useEffect(function () { setSubject(L(msg.subject)); setBody(L(msg.body)); setPrev(null); }, [name]);
    useEffect(function () {
      if (!msg.name || !p.api || !p.api.messagePreview) return undefined;
      var dead = false;
      var t = setTimeout(function () {
        var req = { subject: hasSubject && subject.trim() ? subject : undefined, body: body.trim() ? body : undefined };
        if (p.record) req.record = p.record;
        p.api.messagePreview(msg.name, req).then(function (r) { if (!dead) setPrev(r); }, function (e) { if (!dead) setPrev({ error: errText(e) }); });
      }, 350);
      return function () { dead = true; clearTimeout(t); };
    }, [name, subject, body]);
    if (!msg.name) {
      return h(R.Dialog, { title: "Ubah pesan", onClose: p.onClose, footer: [h(R.Button, { key: "c", onClick: p.onClose }, "Tutup")] },
        h("p", { className: "ap-muted" }, "Tabel ini belum punya pesan."));
    }
    var preview = !prev ? h(R.Spinner, { label: "Memuat pratinjau" })
      : prev.error ? h(R.Alert, { tone: "bad", title: "Pratinjau gagal: " + prev.error })
        : h(React.Fragment, null,
          hasSubject && prev.subject ? h("p", { className: "ap-ubah-msg-subject" }, prev.subject) : null,
          h("p", { className: "ap-ubah-msg-body" }, prev.body),
          h("p", { className: "ap-ubah-msg-note" }, prev.sample ? "Contoh dengan data karangan: belum ada dokumen yang bisa kamu lihat." : "Dengan data " + (prev.record || "dokumen")),
          (prev.problems || []).length ? h("p", { className: "ap-ubah-msg-note", role: "alert" },
            "Tidak bisa diisi: " + prev.problems.map(function (x) { return "{" + x.expr + "}"; }).join(", ") + ". Periksa nama kolomnya.") : null);
    return h(EditDialog, { title: "Ubah pesan", confirmLabel: "Simpan", onClose: p.onClose, onSubmit: function () {
      need(body, "Isi teks pesan dulu");
      return p.u.edit(msg.path, function (ex) { return RA.opsMessageText(msg, hasSubject ? subject : "", body, ex); });
    } },
      list.length > 1 ? h(R.NativeSelect, { id: "ap-ubah-m-name", label: "Pesan", value: name, onChange: val(setName),
        options: list.map(function (m) { return { value: m.name, label: L(m.label) || m.name }; }) }) : null,
      h("p", { className: "ap-muted" }, (L(msg.label) || msg.name) + " · " + (CHANNEL_UI[msg.channel] || msg.channel) + (msg.overridden ? " · sudah diubah perusahaan" : "")),
      hasSubject ? h(R.Field, { id: "ap-ubah-m-subject", label: "Judul", value: subject, onChange: val(setSubject) }) : null,
      h(R.Textarea, { id: "ap-ubah-m-body", label: "Isi pesan", rows: 6, value: body, onChange: val(setBody),
        hint: "Tulis {record.nama_kolom} untuk isi dari dokumen, misalnya {record.name}" }),
      h("section", { className: "ap-ubah-msg", "aria-label": "Pratinjau pesan", "aria-live": "polite" }, h("h3", null, "Pratinjau"), preview));
  };

  /** "Tambah tahap" on a kanban: one more option on its group_by field. */
  RA.AddStatusDialog = function (p) {
    var ls = useState(""), label = ls[0], setLabel = ls[1];
    var mm = p.meta.models[p.model] || {};
    return h(EditDialog, { title: "Tambah tahap", confirmLabel: "Tambah", onClose: p.onClose, onSubmit: function () {
      var l = need(label, "Isi nama tahap dulu");
      return p.u.edit("custom/" + p.model + ".rk", function (ex) {
        return RA.opsAddStatus(p.model, p.field, { label: l }, ex, { baseOptions: p.baseOptions, kanbanColumns: p.kanbanColumns, modelLabel: L(mm.label) || p.model });
      });
    } }, h(R.Field, { id: "ap-ubah-s-label", label: "Nama tahap", value: label, autoFocus: true, onChange: val(setLabel) }));
  };

  /** "Tambah tabel": nama tabel and up to 5 kolom. p.onSubmit(spec) → Promise. */
  RA.AddTableDialog = function (p) {
    var ns = useState(""), label = ns[0], setLabel = ns[1];
    var cs = useState([{ label: "", type: "Teks" }]), cols = cs[0], setCols = cs[1];
    function setCol(i, k, v) { setCols(cols.map(function (c, j) { if (j !== i) return c; var n = Object.assign({}, c); n[k] = v; return n; })); }
    return h(EditDialog, { title: "Tambah tabel", confirmLabel: "Tambah", onClose: p.onClose, onSubmit: function () {
      var l = need(label, "Isi nama tabel dulu");
      return p.onSubmit({ label: l, fields: cols.filter(function (c) { return c.label.trim(); }).map(function (c) { return { label: c.label.trim(), type: c.type }; }) });
    } },
      h(R.Field, { id: "ap-ubah-t-label", label: "Nama tabel", value: label, autoFocus: true, onChange: val(setLabel) }),
      cols.map(function (c, i) {
        return h("div", { key: i, className: "ap-ubah-tcol" },
          h(R.Field, { id: "ap-ubah-t-c" + i, label: "Kolom " + (i + 1), value: c.label, onChange: function (e) { setCol(i, "label", e.target.value); } }),
          h(R.NativeSelect, { id: "ap-ubah-t-t" + i, label: "Jenis kolom " + (i + 1), value: c.type, options: TYPES_UI, onChange: function (e) { setCol(i, "type", e.target.value); } }));
      }),
      cols.length < 5 ? h(R.Button, { icon: "add", variant: "quiet", onClick: function () { setCols(cols.concat([{ label: "", type: "Teks" }])); } }, "Tambah kolom") : null);
  };

})(typeof window !== "undefined" ? window : globalThis);
