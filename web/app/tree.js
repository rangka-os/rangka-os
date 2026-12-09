/* Rangka end-user app: the tree view of a tree model (contract 0112 §7): the records as a hierarchy over the model's
 * tree.parent link field, folded and unfolded per node, a child added under a node, a node moved under another one by
 * dragging it there or with Pindahkan (keyboard and touch). A move is an ordinary update of the parent field: the
 * kernel refuses a loop, a parent that is no group, and a group that would lose its children.
 *
 * RangkaApp.TreeView({ctx, model, rows, total, loading, onChanged}).
 * Pure helpers (unit-tested in test/tree.test.js): treeSpec, treeOf, visibleNodes, canParent, moveTargets, isGroup.
 */
(function (global) {
  "use strict";
  function T(s, v) { var i = global.RangkaI18n; return i ? i.t(s, v) : !v ? s : String(s).replace(/\{(\w+)\}/g, function (m, k) { return k in v ? String(v[k]) : m; }); } // UI text in the person's language (contract 0125)

  var RA = global.RangkaApp = global.RangkaApp || {};

  /** The tree: key of a model ({parent, leaf_field}) or null. */
  function treeSpec(mm) {
    var t = mm && mm.tree;
    return t && typeof t === "object" && t.parent ? { parent: t.parent, leaf: t.leaf_field || "" } : null;
  }

  /** Whether rec is a group of a tree with a leaf field (no leaf field: every node may have children). */
  function isGroup(spec, rec) { return !!spec && (!spec.leaf || rec[spec.leaf] === true); }

  /**
   * The hierarchy of rows: {roots: [name], kids: {name: [name]}, byName: {name: row}, parentOf: {name: name}}. A row
   * whose parent is not among rows (filtered out, or hidden from the caller) is a root. Siblings are ordered by
   * title (then name). A parent link that loops is cut where the loop closes.
   */
  function treeOf(rows, spec, title) {
    var byName = {}, kids = {}, roots = [], parentOf = {};
    title = title || function (r) { return r.name; };
    (rows || []).forEach(function (r) { byName[r.name] = r; });
    (rows || []).forEach(function (r) {
      var p = r[spec.parent];
      if (p && byName[p] && p !== r.name && !below(parentOf, p, r.name)) { parentOf[r.name] = p; (kids[p] = kids[p] || []).push(r.name); }
      else roots.push(r.name);
    });
    function cmp(a, b) {
      var ta = String(title(byName[a]) || a).toLowerCase(), tb = String(title(byName[b]) || b).toLowerCase();
      return ta < tb ? -1 : ta > tb ? 1 : a < b ? -1 : a > b ? 1 : 0;
    }
    roots.sort(cmp);
    Object.keys(kids).forEach(function (k) { kids[k].sort(cmp); });
    return { roots: roots, kids: kids, byName: byName, parentOf: parentOf };
  }
  /* whether walking up parentOf from x reaches target */
  function below(parentOf, x, target) {
    for (var i = 0; x && i < 10000; i++) { if (x === target) return true; x = parentOf[x]; }
    return false;
  }

  /** The rows shown with `open` ({name: true}) unfolded: [{name, depth, hasKids, open, setsize, posinset, parent}] in
   *  display order. */
  function visibleNodes(tree, open) {
    var out = [];
    function walk(list, depth, parent) {
      list.forEach(function (n, i) {
        var ks = tree.kids[n] || [];
        var o = !!(open && open[n]) && ks.length > 0;
        out.push({ name: n, depth: depth, hasKids: ks.length > 0, open: o, setsize: list.length, posinset: i + 1, parent: parent || "" });
        if (o) walk(ks, depth + 1, n);
      });
    }
    walk(tree.roots, 0, "");
    return out;
  }

  /** Whether target may become node's parent: not node itself, not one of node's descendants, and a group when the
   *  tree has a leaf field. "" (no parent: a root) is always allowed. */
  function canParent(tree, spec, node, target) {
    if (!target) return true;
    if (target === node || below(tree.parentOf, target, node)) return false;
    var r = tree.byName[target];
    return !!r && isGroup(spec, r);
  }

  /** The parents node can move to, in display order, as [{value, label}]; the first is "" (Jadikan paling atas) unless
   *  node is a root already. The current parent is left out. */
  function moveTargets(tree, spec, node, title) {
    var out = [], cur = tree.parentOf[node] || "";
    if (cur) out.push({ value: "", label: "(Paling atas)" });
    visibleNodes(tree, allOpen(tree)).forEach(function (v) {
      if (v.name !== cur && canParent(tree, spec, node, v.name)) {
        out.push({ value: v.name, label: new Array(v.depth + 1).join(" ") + String((title && title(tree.byName[v.name])) || v.name) });
      }
    });
    return out;
  }
  function allOpen(tree) { var o = {}; Object.keys(tree.kids).forEach(function (k) { o[k] = true; }); return o; }

  RA.treeSpec = treeSpec;
  RA.treeOf = treeOf;
  RA.visibleNodes = visibleNodes;
  RA.canParent = canParent;
  RA.moveTargets = moveTargets;
  RA.isTreeGroup = isGroup;

  var React = global.React, R = global.Rangka;
  if (!React || !R || !global.document) return;
  var h = React.createElement, useState = React.useState, useEffect = React.useEffect, useRef = React.useRef;
  function L(v) { return RA.L ? RA.L(v) : (v && (v.id || v.en)) || (typeof v === "string" ? v : ""); }
  function lower(s) { return String(s || "").toLowerCase(); }
  function errorText(e) {
    var first = e && e.body && Array.isArray(e.body.errors) && e.body.errors[0];
    return (first && first.message) || (e && e.message) || T("Permintaan gagal");
  }

  function TreeView(p) {
    var ctx = p.ctx, m = p.model, mm = ctx.meta.models[m] || {}, spec = treeSpec(mm), label = L(mm.label) || m;
    var title = function (r) { return (r && ctx.eng && ctx.eng.title ? ctx.eng.title(m, r) : "") || (r && r.name) || ""; };
    var tree = treeOf(p.rows, spec, title);
    // what the person folded or unfolded; a root nobody touched starts unfolded (rows may arrive after the first render)
    var os = useState({}), touched = os[0], setOpen = os[1];
    var open = {};
    tree.roots.forEach(function (r) { open[r] = true; });
    Object.keys(touched).forEach(function (k) { open[k] = touched[k]; });
    var fs = useState(null), focus = fs[0], setFocus = fs[1];
    var ds = useState(null), drag = ds[0], setDrag = ds[1];
    var ts = useState(null), over = ts[0], setOver = ts[1];
    var ms = useState(null), moving = ms[0], setMoving = ms[1]; // {node, target}
    var bs = useState(false), busy = bs[0], setBusy = bs[1];
    var refs = useRef({}), keyNav = useRef(false), dragRef = useRef(null); // dragRef: the node being dragged, read by drop targets at once

    var can = mm.can || {}, canWrite = can.write !== false && !ctx.readOnly, canCreate = can.create !== false && !ctx.readOnly;
    var nodes = visibleNodes(tree, open);
    var cur = focus && nodes.some(function (n) { return n.name === focus; }) ? focus : nodes.length ? nodes[0].name : null;

    useEffect(function () {
      if (keyNav.current && cur && refs.current[cur]) refs.current[cur].focus();
      keyNav.current = false;
    }, [cur, nodes.length]);

    function toggle(n, to) { var was = !!open[n]; setOpen(function (o) { var x = Object.assign({}, o); x[n] = to === undefined ? !was : to; return x; }); }
    function addChild(n) {
      var values = {};
      values[spec.parent] = n;
      RA.pendingPrefill = { model: m, values: values, at: Date.now() };
      ctx.navigate("#/r/" + m + "/new");
    }
    function move(node, target) {
      if (busy || !canParent(tree, spec, node, target) || (tree.parentOf[node] || "") === (target || "")) return;
      var patch = {};
      patch[spec.parent] = target || "";
      setBusy(true);
      ctx.api.update(m, node, patch).then(function (rec) {
        setMoving(null);
        if (target) toggle(target, true);
        ctx.toast("ok", title(rec) + " dipindahkan", target ? "Sekarang di bawah " + title(tree.byName[target]) : T("Sekarang paling atas"));
        if (p.onChanged) p.onChanged(rec);
      }, function (e) {
        ctx.toast("bad", T("Tidak bisa dipindahkan"), errorText(e));
      }).then(function () { setBusy(false); });
    }

    function onKey(e, v, i) {
      var k = e.key, next = null;
      if (k === "ArrowDown") next = nodes[Math.min(i + 1, nodes.length - 1)];
      else if (k === "ArrowUp") next = nodes[Math.max(i - 1, 0)];
      else if (k === "Home") next = nodes[0];
      else if (k === "End") next = nodes[nodes.length - 1];
      else if (k === "ArrowRight") {
        if (v.hasKids && !v.open) toggle(v.name, true);
        else if (v.open) next = nodes[i + 1];
      } else if (k === "ArrowLeft") {
        if (v.open) toggle(v.name, false);
        else if (v.parent) next = nodes.filter(function (x) { return x.name === v.parent; })[0];
      } else if (k === "Enter") { ctx.navigate("#/r/" + m + "/" + encodeURIComponent(v.name)); }
      else return;
      e.preventDefault();
      if (next) { keyNav.current = true; setFocus(next.name); }
    }

    if (p.loading && !(p.rows || []).length) return h("div", { className: "ap-tree" }, h(R.Skeleton, { variant: "text", lines: 6 }));
    if (!nodes.length) return h("div", { className: "rk-cmd-empty" }, T("Tidak ada data yang cocok dengan filter"));

    var rootDrop = drag && tree.parentOf[drag] ? h("div", { className: "ap-tree-rootdrop" + (over === "" ? " is-over" : ""),
      onDragOver: function (e) { e.preventDefault(); setOver(""); }, onDragLeave: function () { setOver(null); },
      onDrop: function (e) { e.preventDefault(); var d = dragRef.current || drag; dragRef.current = null; setDrag(null); setOver(null); move(d, ""); } }, T("Lepas di sini untuk menjadikannya paling atas")) : null;

    var items = nodes.map(function (v, i) {
      var r = tree.byName[v.name], group = spec.leaf && isGroup(spec, r), t = title(r);
      function dropOk() { var d = dragRef.current; return !!d && d !== v.name && canParent(tree, spec, d, v.name) && (tree.parentOf[d] || "") !== v.name; }
      return h("li", { key: v.name, role: "treeitem", "aria-level": v.depth + 1, "aria-setsize": v.setsize, "aria-posinset": v.posinset,
        "aria-expanded": v.hasKids ? (v.open ? "true" : "false") : undefined, "aria-selected": v.name === cur ? "true" : "false", "aria-label": t,
        tabIndex: v.name === cur ? 0 : -1, ref: function (el) { refs.current[v.name] = el; },
        className: "ap-tree-row" + (over === v.name ? " is-over" : "") + (drag === v.name ? " is-drag" : ""), style: { "--d": Math.min(v.depth, 8) },
        draggable: canWrite ? "true" : undefined,
        onFocus: function (e) { if (e.target === e.currentTarget) setFocus(v.name); },
        onKeyDown: function (e) { if (e.target === e.currentTarget) onKey(e, v, i); },
        onDragStart: canWrite ? function (e) { dragRef.current = v.name; setDrag(v.name); try { e.dataTransfer.setData("text/plain", v.name); e.dataTransfer.effectAllowed = "move"; } catch (x) { /* old browsers */ } } : undefined,
        onDragEnd: function () { dragRef.current = null; setDrag(null); setOver(null); },
        onDragOver: function (e) { if (!dropOk()) return; e.preventDefault(); if (over !== v.name) setOver(v.name); },
        onDragLeave: function () { if (over === v.name) setOver(null); },
        onDrop: function (e) { if (!dropOk()) return; e.preventDefault(); var d = dragRef.current; dragRef.current = null; setDrag(null); setOver(null); move(d, v.name); } },
        h("span", { className: "ap-tree-line" },
          v.hasKids ? h("button", { type: "button", className: "ap-tree-toggle", tabIndex: -1, "aria-hidden": "true", onClick: function () { toggle(v.name); } },
            h(R.Icon, { name: v.open ? "down" : "right" })) : h("span", { className: "ap-tree-toggle", "aria-hidden": "true" }),
          h("a", { className: "ap-tree-title", tabIndex: -1, href: "#/r/" + m + "/" + encodeURIComponent(v.name) }, t),
          group ? h("span", { className: "rk-chip ap-tree-group" }, T("Kelompok")) : null,
          v.hasKids && !v.open ? h("span", { className: "ap-tree-count" }, (tree.kids[v.name] || []).length + " di bawahnya") : null),
        h("span", { className: "ap-tree-acts" },
          canCreate && isGroup(spec, r) ? h(R.Button, { size: "sm", variant: "quiet", icon: "add", tabIndex: v.name === cur ? 0 : -1, "aria-label": "Tambah anak di bawah " + t,
            onClick: function () { addChild(v.name); } }, T("Tambah anak")) : null,
          canWrite ? h(R.Button, { size: "sm", variant: "quiet", tabIndex: v.name === cur ? 0 : -1, "aria-label": "Pindahkan " + t,
            onClick: function () { setMoving({ node: v.name, target: null }); } }, T("Pindahkan")) : null));
    });

    var dialog = null;
    if (moving) {
      var opts = moveTargets(tree, spec, moving.node, title), mt = moving.target;
      dialog = h(R.Dialog, { title: "Pindahkan " + title(tree.byName[moving.node]), onClose: function () { if (!busy) setMoving(null); },
        footer: [h(R.Button, { key: "c", variant: "quiet", disabled: busy, onClick: function () { setMoving(null); } }, T("Batal")),
          h(R.Button, { key: "o", variant: "primary", loading: busy, disabled: busy || mt === null || !opts.length, onClick: function () { move(moving.node, mt); } }, T("Pindahkan"))] },
        opts.length ? h("div", { className: "rk-field" },
          h("label", { htmlFor: "ap-tree-move" }, T("Pindahkan ke bawah")),
          h("select", { id: "ap-tree-move", value: mt === null ? "__pick" : mt, autoFocus: true,
            onChange: function (e) { var x = e.target.value; setMoving({ node: moving.node, target: x === "__pick" ? null : x }); } },
            [h("option", { key: "__pick", value: "__pick", disabled: true }, T("Pilih induk baru…"))].concat(opts.map(function (o) {
              return h("option", { key: "o:" + o.value, value: o.value }, o.label);
            })))) : h("p", null, "Tidak ada tempat lain untuk " + lower(label) + " ini."));
    }

    return h("div", { className: "ap-tree" },
      p.total > (p.rows || []).length ? h(R.Alert, { tone: "info", title: T("Sebagian saja") }, "Pohon menampilkan " + (p.rows || []).length + " dari " + p.total + " data. Persempit dengan pencarian atau saringan.") : null,
      h("ul", { role: "tree", "aria-label": "Pohon " + lower(label), className: "ap-tree-list", "aria-busy": busy ? "true" : undefined }, items),
      rootDrop, // under the rows, so it appearing at the drag's start moves nothing the pointer is heading for
      dialog);
  }

  RA.TreeView = TreeView;
})(typeof window !== "undefined" ? window : globalThis);
