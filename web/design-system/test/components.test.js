const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

// bundle.js runs against a stub React: createElement records {type, props, children}; render() below expands
// function components by calling them, so a test sees the whole tree as plain objects. Hooks are inert.
const SRC = fs.readFileSync(path.join(__dirname, "..", "bundle.js"), "utf8");
function load(over, win) {
  const React = Object.assign({
    createElement: (type, props, ...children) => ({ type, props: props || {}, children }),
    useState: (v) => [typeof v === "function" ? v() : v, () => {}],
    useRef: (v) => ({ current: v === undefined ? null : v }),
    useEffect: () => {},
    useMemo: (f) => f(),
    useCallback: (f) => f,
    Fragment: "Fragment",
    Children: { map: (c, f) => [].concat(c || []).map(f), toArray: (c) => [].concat(c || []) },
  }, over);
  const w = Object.assign({ React }, win);
  vm.runInNewContext(SRC, { window: w, document: {} }, { filename: "bundle.js" });
  return w.Rangka;
}
const R = load();

function render(el) {
  if (Array.isArray(el)) return el.map(render);
  if (!el || typeof el !== "object") return el;
  if (typeof el.type === "function") return render(el.type(Object.assign({}, el.props, { children: el.children.length > 1 ? el.children : el.children[0] })));
  return { type: el.type, props: el.props, children: el.children.map(render) };
}
function walk(node, f) {
  if (Array.isArray(node)) return node.forEach((n) => walk(n, f));
  if (!node || typeof node !== "object") return f(node, null);
  f(null, node);
  walk(node.children, f);
}
function texts(node) { const out = []; walk(node, (t) => { if (t != null && t !== false && typeof t !== "object") out.push(String(t)); }); return out; }
function nodes(node, pred) { const out = []; walk(node, (_, n) => { if (n && pred(n)) out.push(n); }); return out; }
const hasClass = (n, c) => typeof n.props.className === "string" && n.props.className.split(" ").indexOf(c) >= 0;

const GROUPS = [
  { label: "Penjualan", items: [{ id: "r/sales_invoice", label: "Faktur penjualan", icon: "invoice", count: 3 }, { id: "r/customer", label: "Pelanggan", icon: "user" }] },
  { label: "Stok", items: [{ id: "r/item", label: "Barang", icon: "stock" }] },
];

test("Sidebar collapsed renders no labels", () => {
  const pinned = [{ id: "home", label: "Beranda", icon: "home" }];
  const tree = render(R.Sidebar({ switcher: { title: "Kopi Senja", subtitle: "Outlet Dago" }, pinned, groups: GROUPS, current: "r/customer", collapsed: true, onToggleCollapse() {} }));
  const all = texts(tree);
  const items = pinned.concat(GROUPS[0].items, GROUPS[1].items);
  for (const it of items) {
    assert.ok(all.indexOf(it.label) < 0, it.label + " is not rendered as text");
    assert.strictEqual(nodes(tree, (n) => n.props.title === it.label).length, 1, it.label + " is a title tooltip");
  }
  for (const g of GROUPS) assert.ok(all.indexOf(g.label) < 0, "group label " + g.label + " hidden");
  assert.ok(all.indexOf("Kopi Senja") < 0, "switcher title hidden");
  assert.ok(nodes(tree, (n) => n.type === "aside" && hasClass(n, "collapsed")).length === 1, "aside carries .collapsed");
  assert.strictEqual(nodes(tree, (n) => n.props["aria-current"] === "page").length, 1, "current item marked");
});

test("Sidebar collapsed keeps a compact footer and the expand button", () => {
  const unfold = (t) => nodes(t, (n) => n.type === "button" && n.props["aria-label"] === "Tampilkan menu").length;
  const withUser = render(R.Sidebar({ groups: GROUPS, collapsed: true, user: "Dede Kurniawan", role: "Pemilik", onToggleCollapse() {} }));
  const foot = nodes(withUser, (n) => hasClass(n, "rk-side-foot") && hasClass(n, "collapsed"));
  assert.strictEqual(foot.length, 1, "user footer stays");
  assert.strictEqual(foot[0].props.title, "Dede Kurniawan");
  assert.ok(texts(foot[0]).indexOf("Pemilik") < 0, "only the avatar, no role text");
  assert.strictEqual(unfold(withUser), 1);

  const withFooter = render(R.Sidebar({ groups: GROUPS, collapsed: true, footer: { type: "span", props: { className: "my-foot" }, children: [] }, onToggleCollapse() {} }));
  const f2 = nodes(withFooter, (n) => hasClass(n, "rk-side-foot") && hasClass(n, "collapsed"));
  assert.strictEqual(f2.length, 1, "custom footer stays");
  assert.strictEqual(nodes(f2[0], (n) => hasClass(n, "my-foot")).length, 1);
  assert.strictEqual(unfold(withFooter), 1);

  const links = nodes(withUser, (n) => n.type === "a");
  assert.ok(links.every((a) => a.props["aria-label"] && a.props["aria-label"] === a.props.title), "collapsed links carry aria-label");
  assert.strictEqual(nodes(withUser, (n) => n.type === "aside")[0].props["aria-label"], "Navigasi", "no trailing space without a switcher");
});

test("Sidebar expanded renders labels, counts and the collapse button", () => {
  let toggled = 0;
  const tree = render(R.Sidebar({ switcher: { title: "Kopi Senja" }, groups: GROUPS, current: "r/sales_invoice", onToggleCollapse() { toggled++; } }));
  const all = texts(tree);
  assert.ok(all.indexOf("Faktur penjualan") >= 0 && all.indexOf("Penjualan") >= 0 && all.indexOf("3") >= 0);
  const btn = nodes(tree, (n) => n.type === "button" && n.props["aria-label"] === "Sembunyikan menu");
  assert.strictEqual(btn.length, 1);
  btn[0].props.onClick();
  assert.strictEqual(toggled, 1);
});

test("Sidebar maps legacy app prop to switcher", () => {
  const tree = render(R.Sidebar({ app: { name: "Rangka Console", type: "kopi-senja · 0.5.0", icon: "settings", color: "#1c1917" }, groups: GROUPS, current: "r/item" }));
  const head = nodes(tree, (n) => hasClass(n, "rk-side-head"));
  assert.strictEqual(head.length, 1, "one switcher head");
  const t = texts(head[0]);
  assert.ok(t.indexOf("Rangka Console") >= 0 && t.indexOf("kopi-senja · 0.5.0") >= 0, "title and subtitle from app.name and app.type");
  assert.strictEqual(nodes(head[0], (n) => hasClass(n, "tile") && n.props.style.background === "#1c1917").length, 1, "app tile becomes the mark");
});

test("Sidebar navigates with the item id", () => {
  const got = [];
  const tree = render(R.Sidebar({ groups: GROUPS, onNavigate: (id) => got.push(id) }));
  const link = nodes(tree, (n) => n.type === "a" && texts(n).indexOf("Barang") >= 0)[0];
  link.props.onClick({ preventDefault() {} });
  assert.deepStrictEqual(got, ["r/item"]);
});

test("PageHeader: breadcrumbs, status and actions; legacy props still work", () => {
  let clicked = 0;
  const tree = render(R.PageHeader({ breadcrumbs: [{ label: "Penjualan", onClick() { clicked++; } }], title: "Faktur penjualan", status: "S", actions: "A" }));
  const t = texts(tree);
  assert.ok(["Penjualan", "Faktur penjualan", "S", "A"].every((x) => t.indexOf(x) >= 0));
  nodes(tree, (n) => n.type === "a")[0].props.onClick({ preventDefault() {} });
  assert.strictEqual(clicked, 1);

  const nav = [];
  const legacy = render(R.PageHeader({ breadcrumb: ["Penjualan", "Faktur", "INV-1"], onNavigate: (i) => nav.push(i), title: "INV-1", tags: "T", extra: "X", subTitle: "Sub" }));
  const lt = texts(legacy);
  assert.ok(["Penjualan", "Faktur", "INV-1", "T", "X", "Sub"].every((x) => lt.indexOf(x) >= 0));
  assert.strictEqual(lt.filter((x) => x === "INV-1").length, 1, "the last legacy crumb is the title, not repeated");
  nodes(legacy, (n) => n.type === "a")[1].props.onClick({ preventDefault() {} });
  assert.deepStrictEqual(nav, [1]);
  assert.strictEqual(nodes(legacy, (n) => n.type === "h1").length, 1);
});

test("ViewSwitcher marks value as aria-pressed", () => {
  const got = [];
  const tree = render(R.ViewSwitcher({ value: "kanban", onChange: (v) => got.push(v), options: [
    { id: "list", label: "Daftar", icon: "list" }, { id: "kanban", label: "Kanban", icon: "kanban" }, { id: "report", label: "Laporan", icon: "table" }] }));
  const btns = nodes(tree, (n) => n.type === "button");
  assert.deepStrictEqual(btns.map((b) => b.props["aria-pressed"]), ["false", "true", "false"]);
  assert.deepStrictEqual(btns.map((b) => b.props["aria-label"]), ["Daftar", "Kanban", "Laporan"], "named when phones hide the label");
  btns[2].props.onClick();
  assert.deepStrictEqual(got, ["report"]);
});

test("BulkBar renders nothing at 0", () => {
  assert.strictEqual(R.BulkBar({ count: 0, onClear() {} }), null);
  const tree = render(R.BulkBar({ count: 3, onClear() {}, children: "Hapus" }));
  const t = texts(tree);
  assert.ok(t.indexOf("3 dipilih") >= 0 && t.indexOf("Hapus") >= 0);
});

test("GroupList shows (kosong) for null key label", () => {
  const toggled = [];
  const tree = render(R.GroupList({
    groups: [
      { key: "paid", label: "Lunas", count: 12, values: { "sum:grand_total": 1250000 }, open: true, rows: "ROWS" },
      { key: null, label: "", count: 2, values: { "sum:grand_total": 0 } },
    ],
    valueFormat: (k, v) => k + "=" + v,
    onToggle: (k) => toggled.push(k),
  }));
  const t = texts(tree);
  assert.ok(t.indexOf("(kosong)") >= 0 && t.indexOf("Lunas") >= 0 && t.indexOf("ROWS") >= 0);
  assert.ok(t.indexOf("sum:grand_total=1250000") >= 0, "values go through valueFormat");
  const heads = nodes(tree, (n) => n.type === "button");
  assert.deepStrictEqual(heads.map((b) => b.props["aria-expanded"]), ["true", "false"]);
  heads[1].props.onClick();
  assert.deepStrictEqual(toggled, [null]);
});

test("ReportTable renders totals row", () => {
  const tree = render(R.ReportTable({
    columns: [{ field: "name", label: "Nomor" }, { field: "customer", label: "Pelanggan" }, { field: "grand_total", label: "Total", align: "right", render: (v) => "Rp " + v }],
    rows: [{ name: "INV-1", customer: "Warung Bu Sari", grand_total: 5 }],
    totals: { label: "Total semua 142 baris", values: { grand_total: "Rp 1.250.000" } },
  }));
  const foot = nodes(tree, (n) => n.type === "tfoot");
  assert.strictEqual(foot.length, 1);
  const ft = texts(foot[0]);
  assert.ok(ft.indexOf("Total semua 142 baris") >= 0 && ft.indexOf("Rp 1.250.000") >= 0);
  assert.ok(texts(tree).indexOf("Rp 5") >= 0, "cells use render");
  assert.strictEqual(nodes(tree, (n) => hasClass(n, "rk-report")).length, 1, "own scroll container");
});

test("DocPanel renders one titled section per entry", () => {
  const tree = render(R.DocPanel({ sections: [{ title: "Info", content: "dibuat" }, { title: "Lampiran", content: "file" }] }));
  assert.strictEqual(nodes(tree, (n) => n.type === "section").length, 2);
  assert.ok(["Info", "Lampiran", "dibuat", "file"].every((x) => texts(tree).indexOf(x) >= 0));
});

test("CommandMenu: a filter:false group keeps its items whatever the query; others filter by label and sub", () => {
  const tree = render(R.CommandMenu({ query: "maju", ask: false, groups: [
    { label: "Halaman", items: [{ label: "Pelanggan" }, { label: "Maju terus", sub: "x" }] },
    { label: "Data", filter: false, items: [{ label: "CV Sinar", sub: "Pelanggan · CUST-1" }] },
  ] }));
  const t = texts(tree);
  assert.ok(t.includes("CV Sinar"), "server match kept though its title lacks the query");
  assert.ok(t.includes("Maju terus") && !t.includes("Pelanggan"), "the local group still filters");
  assert.ok(!t.some((x) => /Tanya Zafdoz/.test(x)), "ask: false drops Tanya Zafdoz");
});

const CTX = { label: "Faktur penjualan" };
const askBar = (over) => Object.assign({ open: true, context: CTX, value: "Berapa faktur jatuh tempo?", onRemoveContext() {}, onChange() {}, onSend() {}, onOpenChat() {}, onClose() {} }, over);
const textarea = (tree) => nodes(tree, (n) => n.type === "textarea")[0];
const key = (k, shift) => ({ key: k, shiftKey: !!shift, prevented: false, preventDefault() { this.prevented = true; } });

test("AskBar renders chip and removes it", () => {
  let removed = 0;
  const tree = render(R.AskBar(askBar({ onRemoveContext() { removed++; } })));
  const chip = nodes(tree, (n) => hasClass(n, "rk-askbar-chip"));
  assert.strictEqual(chip.length, 1);
  assert.ok(texts(chip[0]).join("").indexOf("Halaman ini · Faktur penjualan") >= 0);
  const x = nodes(chip[0], (n) => n.type === "button");
  assert.strictEqual(x.length, 1);
  assert.strictEqual(x[0].props["aria-label"], "Hapus konteks Faktur penjualan");
  x[0].props.onClick();
  assert.strictEqual(removed, 1);
  assert.strictEqual(nodes(render(R.AskBar(askBar({ context: null }))), (n) => hasClass(n, "rk-askbar-chip")).length, 0, "no chip without context");
  assert.strictEqual(R.AskBar(askBar({ open: false })), null, "closed renders nothing");
  const t = texts(tree);
  assert.ok(t.indexOf("Buka chat") >= 0 && t.indexOf("Kirim") >= 0, "footer: Buka chat and Kirim");
});

test("AskBar shows ⌘J on a Mac and Ctrl J elsewhere", () => {
  const shortcut = (platform) => {
    const Rp = load({}, { navigator: { platform } });
    const chatBtn = nodes(render(Rp.AskBar(askBar({}))), (n) => hasClass(n, "rk-askbar-chat"))[0];
    return texts(chatBtn).filter((x) => x !== "Buka chat").join("");
  };
  assert.strictEqual(shortcut("MacIntel"), "⌘J");
  assert.strictEqual(shortcut("iPhone"), "⌘J");
  assert.strictEqual(shortcut("Win32"), "Ctrl J");
  assert.strictEqual(shortcut("Linux x86_64"), "Ctrl J");
  assert.strictEqual(shortcut(""), "Ctrl J");
});

test("AskBar Enter calls onSend, Shift+Enter does not", () => {
  const sent = [], closed = [], changed = [];
  const tree = render(R.AskBar(askBar({ onSend() { sent.push(1); }, onClose() { closed.push(1); }, onChange(v) { changed.push(v); } })));
  const ta = textarea(tree);
  const shift = key("Enter", true);
  ta.props.onKeyDown(shift);
  assert.strictEqual(sent.length, 0, "Shift+Enter is a newline");
  assert.strictEqual(shift.prevented, false);
  const enter = key("Enter");
  ta.props.onKeyDown(enter);
  assert.strictEqual(sent.length, 1);
  assert.ok(enter.prevented, "Enter does not add a newline");
  ta.props.onChange({ target: { value: "halo" } });
  assert.deepStrictEqual(changed, ["halo"]);
  nodes(tree, (n) => hasClass(n, "rk-askbar"))[0].props.onKeyDown(key("Escape"));
  assert.strictEqual(closed.length, 1, "Esc closes");

  const empty = render(R.AskBar(askBar({ value: "  ", onSend() { sent.push(2); } })));
  textarea(empty).props.onKeyDown(key("Enter"));
  assert.strictEqual(sent.length, 1, "blank input does not send");
  const busy = render(R.AskBar(askBar({ busy: true, onSend() { sent.push(3); } })));
  textarea(busy).props.onKeyDown(key("Enter"));
  assert.strictEqual(sent.length, 1, "busy does not send");
  const kirim = nodes(busy, (n) => n.type === "button" && texts(n).indexOf("Kirim") >= 0)[0];
  assert.ok(kirim.props.disabled, "Kirim disabled while busy");
});

const TURNS = [
  { role: "user", text: "Tambah field Nomor PO di faktur" },
  { role: "assistant", text: "Sudah aku susun usulannya.", activity: ["Membaca 142 faktur…", "Menyusun change set…"],
    changesets: [{ id: "cs-7", title: "Nomor PO wajib untuk pelanggan grosir", risk: "low", status: "previewed" }] },
];

test("ChatDrawer renders turns with activity and a changeset card", () => {
  const previewed = [], opened = [];
  const tree = render(R.ChatDrawer({ open: true, turns: TURNS, onSend() {}, onNew() {}, onClose() {}, onPreview: (id) => previewed.push(id), onOpenUbah: (id) => opened.push(id) }));
  const t = texts(tree);
  ["Tambah field Nomor PO di faktur", "Sudah aku susun usulannya.", "Membaca 142 faktur…", "Menyusun change set…", "Nomor PO wajib untuk pelanggan grosir", "Risiko rendah"]
    .forEach((x) => assert.ok(t.indexOf(x) >= 0, x));
  const log = nodes(tree, (n) => n.props.role === "log");
  assert.strictEqual(log.length, 1);
  assert.strictEqual(log[0].props["aria-live"], "polite");
  assert.strictEqual(nodes(tree, (n) => hasClass(n, "rk-scrim")).length, 0, "non-modal: no scrim");
  const pill = nodes(tree, (n) => hasClass(n, "rk-pill") && texts(n).indexOf("Risiko rendah") >= 0)[0];
  assert.ok(hasClass(pill, "ok"));
  const btn = (label) => nodes(tree, (n) => n.type === "button" && texts(n).indexOf(label) >= 0)[0];
  btn("Lihat pratinjau").props.onClick();
  btn("Buka di Ubah").props.onClick();
  assert.deepStrictEqual([previewed, opened], [["cs-7"], ["cs-7"]]);

  const risks = render(R.ChatDrawer({ open: true, turns: [{ role: "assistant", text: "", changesets: ["medium", "high", "unknown"].map((r, i) => ({ id: "c" + i, title: "T" + i, risk: r, status: "proposed" })) }] }));
  const pills = nodes(risks, (n) => hasClass(n, "rk-pill")).map((n) => [texts(n).join(""), ["ok", "warn", "bad", "draft"].find((c) => hasClass(n, c))]);
  assert.deepStrictEqual(pills, [["Risiko sedang", "warn"], ["Risiko tinggi", "bad"], ["Risiko belum diketahui", "draft"]]);

  // applied by the kernel on config.ai.auto_apply: low_risk: no preview or Ubah buttons, a note instead
  const done = render(R.ChatDrawer({ open: true, turns: [{ role: "assistant", text: "", changesets: [{ id: "c9", title: "Warna grafik", risk: "low", status: "applied" }] }] }));
  const dt = texts(done);
  assert.ok(dt.indexOf("Diterapkan") >= 0 && dt.some((x) => /diterapkan otomatis/.test(x)), "applied card says so");
  assert.ok(dt.indexOf("Lihat pratinjau") < 0 && dt.indexOf("Buka di Ubah") < 0, "nothing left to preview or approve");

  const custom = render(R.ChatDrawer({ open: true, turns: TURNS, renderChangeset: (cs) => ({ type: "i", props: { className: "mine" }, children: [cs.id] }) }));
  assert.ok(texts(custom).indexOf("cs-7") >= 0 && texts(custom).indexOf("Lihat pratinjau") < 0, "renderChangeset replaces the card");

  const other = render(R.ChatDrawer({ open: true, turns: [{ role: "assistant", text: "", escalate: "Hanya pemilik yang bisa mengubah peran.", error: "Zafdoz tidak bisa dihubungi." }] }));
  assert.ok(nodes(other, (n) => hasClass(n, "rk-alert-info") && texts(n).indexOf("Hanya pemilik yang bisa mengubah peran.") >= 0).length === 1, "escalation is an info Alert");
  assert.ok(nodes(other, (n) => hasClass(n, "rk-alert-bad") && texts(n).indexOf("Zafdoz tidak bisa dihubungi.") >= 0).length === 1, "error is a bad Alert");
  assert.strictEqual(R.ChatDrawer({ open: false, turns: [] }), null);
});

test("ChatDrawer disables send while busy", () => {
  // seed the composer's text state so the send button is only disabled by busy
  const R2 = load({ useState: (v) => [v === "" ? "Tambah field Nomor PO" : typeof v === "function" ? v() : v, () => {}] });
  const sent = [];
  const props = { open: true, turns: TURNS, onSend: (x) => sent.push(x), onNew() {}, onClose() {} };
  const sendBtn = (tree) => nodes(tree, (n) => n.type === "button" && n.props["aria-label"] === "Kirim")[0];
  const busy = render(R2.ChatDrawer(Object.assign({}, props, { busy: true })));
  assert.strictEqual(sendBtn(busy).props.disabled, true);
  textarea(busy).props.onKeyDown(key("Enter"));
  assert.deepStrictEqual(sent, [], "Enter does not send while busy");
  const idle = render(R2.ChatDrawer(props));
  assert.strictEqual(sendBtn(idle).props.disabled, false);
  textarea(idle).props.onKeyDown(key("Enter"));
  assert.deepStrictEqual(sent, ["Tambah field Nomor PO"]);
  let fresh = 0;
  const withNew = render(R2.ChatDrawer(Object.assign({}, props, { onNew() { fresh++; } })));
  nodes(withNew, (n) => n.type === "button" && texts(n).indexOf("Percakapan baru") >= 0)[0].props.onClick();
  assert.strictEqual(fresh, 1);
});

test("AskBar and ChatDrawer ignore Enter and Esc while an IME is composing", () => {
  const composing = (k) => Object.assign(key(k), { nativeEvent: { isComposing: true } });
  const ime229 = (k) => Object.assign(key(k), { keyCode: 229 });
  const sent = [], closed = [];
  const bar = render(R.AskBar(askBar({ onSend() { sent.push("bar"); }, onClose() { closed.push("bar"); } })));
  for (const ev of [composing, ime229]) {
    const e = ev("Enter");
    textarea(bar).props.onKeyDown(e);
    assert.strictEqual(e.prevented, false, "the IME keeps its Enter");
    nodes(bar, (n) => hasClass(n, "rk-askbar"))[0].props.onKeyDown(ev("Escape"));
  }
  const R2 = load({ useState: (v) => [v === "" ? "Nomor PO" : typeof v === "function" ? v() : v, () => {}] });
  const drawer = render(R2.ChatDrawer({ open: true, turns: TURNS, onSend: () => sent.push("drawer"), onClose: () => closed.push("drawer") }));
  for (const ev of [composing, ime229]) {
    textarea(drawer).props.onKeyDown(ev("Enter"));
    nodes(drawer, (n) => hasClass(n, "rk-chat"))[0].props.onKeyDown(ev("Escape"));
  }
  assert.deepStrictEqual([sent, closed], [[], []]);
  textarea(drawer).props.onKeyDown(key("Enter"));
  nodes(drawer, (n) => hasClass(n, "rk-chat"))[0].props.onKeyDown(key("Escape"));
  assert.deepStrictEqual([sent, closed], [["drawer"], ["drawer"]], "plain keys still work");
});

// ---- RichText: Zafdoz's markdown (Figma "Zafdoz Chat" › Isi jawaban), drawn as elements, never HTML
const md = (text, extra) => render(R.RichText(Object.assign({ text }, extra)));
const tags = (tree, t) => nodes(tree, (n) => n.type === t);

test("RichText draws headings, emphasis, code, lists, quotes and paragraphs", () => {
  const tree = md("## Ringkasan\nAda **7 faktur**, *lama*, dari `sales_invoice`.\nBaris baru.\n\n- satu\n- dua\n\n1. a\n2. b\n\n> kutipan\n\n---");
  assert.strictEqual(tags(tree, "h4")[0].props.className, "rk-md-h1");
  assert.deepStrictEqual(texts(tags(tree, "strong")[0]), ["7 faktur"]);
  assert.deepStrictEqual(texts(tags(tree, "em")[0]), ["lama"]);
  assert.deepStrictEqual(texts(tags(tree, "code")[0]), ["sales_invoice"]);
  assert.strictEqual(tags(tree, "br").length, 1, "a single newline is a line break");
  assert.deepStrictEqual([...tags(tree, "ul")[0].children[0]].map((li) => texts(li).join("")), ["satu", "dua"]);
  assert.strictEqual(tags(tree, "ol").length, 1);
  assert.deepStrictEqual(texts(tags(tree, "blockquote")[0]), ["kutipan"]);
  assert.strictEqual(tags(tree, "hr").length, 1);
});

test("RichText keeps plain text as it was: snake_case, 2 * 3 and stars without a pair stay text", () => {
  const tree = md("Pakai sales_invoice dan days_overdue. Hitung 2 * 3 * 4 = 24. Harga *mulai Rp 10.000");
  assert.strictEqual(tags(tree, "em").length, 0);
  assert.strictEqual(texts(tree).join(""), "Pakai sales_invoice dan days_overdue. Hitung 2 * 3 * 4 = 24. Harga *mulai Rp 10.000");
});

test("RichText never renders HTML and only opens safe links", () => {
  const tree = md("<img src=x onerror=alert(1)> <script>alert(1)</script>\n\n[a](javascript:alert(1)) [b](data:text/html,x) [c](//evil.com) " +
    "[d](https://rangka.id/x) [e](/console#faktur) [f](mailto:a@b.id) [g](JaVaScRiPt:alert(1))");
  assert.strictEqual(nodes(tree, (n) => n.props && n.props.dangerouslySetInnerHTML).length, 0);
  assert.strictEqual(nodes(tree, (n) => n.type === "img" || n.type === "script").length, 0);
  assert.ok(texts(tree).join("").indexOf("<script>alert(1)</script>") >= 0, "HTML stays visible as text");
  const hrefs = tags(tree, "a").map((a) => a.props.href);
  assert.deepStrictEqual(hrefs, ["https://rangka.id/x", "/console#faktur", "mailto:a@b.id"]);
  const ext = tags(tree, "a")[0];
  assert.deepStrictEqual([ext.props.target, ext.props.rel], ["_blank", "noopener noreferrer"]);
  for (const bad of ["javascript:alert(1)", " javascript:x", "vbscript:x", "data:x", "//evil.com", "/\\evil.com", "https://a b"]) {
    assert.strictEqual(R.safeHref(bad), "", bad);
  }
});

test("RichText tables right-align numbers; a list of **Label:** value is a key-value card", () => {
  const tree = md("| Pelanggan | Lewat | Sisa |\n| --- | --- | --- |\n| Hotel Savoy | 31 hr | Rp 4.200.000 |\n| Kantin \\| PT Len | 28 hr | Rp 2.875.000 |\n\n" +
    "- **Total jatuh tempo:** Rp 18.250.000\n- **Faktur**: 7");
  const th = tags(tree, "th").map((n) => n.props.className);
  assert.deepStrictEqual(th, [undefined, "num", "num"]);
  assert.deepStrictEqual(texts(tags(tree, "tr")[2].children[0][0]), ["Kantin | PT Len"], "an escaped pipe stays in its cell");
  assert.deepStrictEqual(tags(tree, "dt").map((n) => texts(n).join("")), ["Total jatuh tempo", "Faktur"]);
  assert.deepStrictEqual(tags(tree, "dd").map((n) => texts(n).join("")), ["Rp 18.250.000", "7"]);
});

test("RichText code blocks show language, file, line numbers and Salin; an open fence streams without Salin", () => {
  const done = md("```yaml pengingat.rk\nname: x\ntrigger:\n```");
  assert.deepStrictEqual(texts(nodes(done, (n) => hasClass(n, "rk-md-codehead"))[0]).slice(0, 2), ["yaml", "pengingat.rk"]);
  assert.ok(nodes(done, (n) => hasClass(n, "rk-md-numbered")).length === 1);
  assert.strictEqual(nodes(done, (n) => hasClass(n, "rk-md-copy")).length, 1);
  const open = md("```js\nconst a = 1;", { streaming: true });
  assert.strictEqual(nodes(open, (n) => hasClass(n, "rk-md-copy")).length, 0);
  assert.deepStrictEqual(JSON.parse(JSON.stringify(R.markdownBlocks("```\n<b>x</b>\n```")[0])), { t: "code", lang: "", file: "", text: "<b>x</b>", open: false });
});

test("RichText callouts take GitHub and Indonesian markers with a default or given title", () => {
  const tree = md("> [!WARNING]\n> Toko Maju belum punya nomor.\n\n> [!TIP] Terjadwal\n> 6 pengingat.\n\n> [!GAGAL]\n> 2 ditolak.");
  const c = nodes(tree, (n) => hasClass(n, "rk-md-callout"));
  assert.deepStrictEqual(c.map((n) => n.props.className.split(" ")[1]), ["rk-md-callout-warn", "rk-md-callout-ok", "rk-md-callout-bad"]);
  assert.deepStrictEqual(c.map((n) => texts(tags(n, "b")[0]).join("")), ["Perlu dicek", "Terjadwal", "Gagal"]);
  assert.strictEqual(c[2].props.role, "alert");
});

test("RichText folds a long answer behind Tampilkan semua, not while streaming", () => {
  const long = Array.from({ length: 12 }, (_, i) => "Paragraf " + (i + 1) + ".").join("\n\n");
  const folded = md(long, { collapse: 4 });
  const more = nodes(folded, (n) => hasClass(n, "rk-md-more"))[0];
  assert.match(texts(more).join(""), /Tampilkan semua · 8 baris lagi$/);
  assert.strictEqual(nodes(folded, (n) => hasClass(n, "rk-md-fade")).length, 1);
  assert.strictEqual(tags(folded, "p").length, 5);
  const streaming = md(long, { collapse: 4, streaming: true });
  assert.strictEqual(nodes(streaming, (n) => hasClass(n, "rk-md-more")).length, 0);
  assert.strictEqual(tags(streaming, "p").length, 12);
  assert.strictEqual(nodes(md("Pendek.", { collapse: 4 }), (n) => hasClass(n, "rk-md-more")).length, 0);
});

test("ChatDrawer draws Zafdoz's answer with RichText and keeps the owner's text plain", () => {
  const tree = render(R.ChatDrawer({ open: true, turns: [{ role: "user", text: "**tebal?**" }, { role: "assistant", text: "Ada **3 faktur**." }] }));
  assert.deepStrictEqual(texts(nodes(tree, (n) => hasClass(n, "rk-chat-me"))[0]), ["**tebal?**"]);
  assert.deepStrictEqual(texts(tags(nodes(tree, (n) => hasClass(n, "rk-chat-raka"))[0], "strong")[0]), ["3 faktur"]);
});

test("clampDockWidth keeps the dock between 360 and 640 and leaves the page 640px", () => {
  assert.strictEqual(R.clampDockWidth(452), 452);
  assert.strictEqual(R.clampDockWidth(100), 360);
  assert.strictEqual(R.clampDockWidth(9999), 640);
  assert.strictEqual(R.clampDockWidth("abc"), 400);
  assert.strictEqual(R.clampDockWidth(undefined), 400);
  assert.strictEqual(R.clampDockWidth(640, 1280), 640);
  assert.strictEqual(R.clampDockWidth(640, 1100), 460);
  assert.strictEqual(R.clampDockWidth(500, 900), 360);
});

test("conversationTitle is the first message, cut at 60 on a word", () => {
  assert.strictEqual(R.conversationTitle([]), "Zafdoz");
  assert.strictEqual(R.conversationTitle([{ role: "user", text: "  Halo   Zafdoz " }]), "Halo Zafdoz");
  assert.strictEqual(R.conversationTitle([{ role: "assistant", text: "x" }, { role: "user", text:
    "Berapa faktur jatuh tempo minggu ini dan siapa saja pelanggan yang paling sering telat bayar?" }]),
    "Berapa faktur jatuh tempo minggu ini dan siapa saja…");
  assert.strictEqual(R.conversationTitle([{ role: "user", text: "a".repeat(70) }]), "a".repeat(60) + "…");
});

test("ChatDrawer head per mode, and no approval note or subtitle in any mode", () => {
  const base = { open: true, turns: TURNS, onSend() {}, onNew() {}, onClose() {}, onExpand() {}, onCollapse() {}, subtitle: "Kopi Senja" };
  const labels = (mode) => [...new Set(nodes(render(R.ChatDrawer(Object.assign({}, base, { mode }))),
    (n) => n.props && (n.props["aria-label"] || n.props.label)).map((n) => n.props["aria-label"] || n.props.label))];
  assert.deepStrictEqual(labels("dock").filter((l) => /Percakapan baru|Perbesar|Kecilkan|Tutup/.test(l)), ["Percakapan baru", "Perbesar", "Tutup"]);
  assert.deepStrictEqual(labels("full").filter((l) => /Percakapan baru|Perbesar|Kecilkan|Tutup/.test(l)), ["Percakapan baru", "Kecilkan", "Tutup"]);
  assert.deepStrictEqual(labels("drawer").filter((l) => /Percakapan baru|Perbesar|Kecilkan|Tutup/.test(l)), ["Percakapan baru", "Tutup"]);
  for (const mode of ["drawer", "float", "dock", "full"]) {
    const t = texts(render(R.ChatDrawer(Object.assign({}, base, { mode })))).join(" ");
    assert.ok(t.indexOf("Zafdoz hanya mengusulkan") < 0, mode + ": no approval note");
    assert.ok(t.indexOf("Kopi Senja") < 0, mode + ": no subtitle");
  }
  const full = render(R.ChatDrawer(Object.assign({}, base, { mode: "full", turns: [{ role: "user", text: "Berapa faktur jatuh tempo?" }] })));
  const title = nodes(full, (n) => hasClass(n, "rk-chat-title"))[0];
  assert.ok(title && texts(title).indexOf("Berapa faktur jatuh tempo?") >= 0, "Full head shows the conversation title");
  assert.ok(String(full.props.className).indexOf("rk-chat-full") >= 0);
  assert.ok(String(render(R.ChatDrawer(Object.assign({}, base, { floating: true }))).props.className).indexOf("rk-chat-float") >= 0, "floating still floats");
});

test("ChatDrawer Esc: Full collapses to Dock, Dock closes; the grip resizes by 16px", () => {
  const calls = [];
  const props = (mode) => ({ open: true, turns: [], mode, width: 400, onSend() {}, onClose: () => calls.push("close"),
    onCollapse: () => calls.push("collapse"), onResize: (w) => calls.push(w) });
  const esc = { key: "Escape", preventDefault() {}, nativeEvent: {} };
  render(R.ChatDrawer(props("full"))).props.onKeyDown(esc);
  render(R.ChatDrawer(props("dock"))).props.onKeyDown(esc);
  assert.deepStrictEqual(calls.splice(0), ["collapse", "close"]);
  const grip = nodes(render(R.ChatDrawer(props("dock"))), (n) => n.props && n.props.role === "separator")[0];
  assert.strictEqual(grip.props["aria-label"], "Ubah lebar panel Zafdoz");
  assert.strictEqual(grip.props["aria-valuenow"], 400);
  assert.strictEqual(grip.props["aria-valuemin"], 360);
  assert.strictEqual(grip.props["aria-valuemax"], 640);
  grip.props.onKeyDown({ key: "ArrowLeft", preventDefault() {} });
  grip.props.onKeyDown({ key: "ArrowRight", preventDefault() {} });
  assert.deepStrictEqual(calls.splice(0), [416, 384], "left widens the panel, right narrows it");
  assert.strictEqual(nodes(render(R.ChatDrawer(props("full"))), (n) => n.props && n.props.role === "separator").length, 0, "no grip in Full");
});

test("ChatDrawer keeps the same wrapper chain to the log and composer in Dock and Full", () => {
  const path = (tree, pred) => { const out = []; (function f(n, trail) {
    if (!n || typeof n !== "object") return;
    if (Array.isArray(n)) return n.forEach((x) => f(x, trail));
    if (pred(n)) out.push(trail.concat(n.type + "." + (n.props.className || "")).join(">"));
    f(n.children, trail.concat(n.type + "." + (n.props.className || "")));
  })(tree, []); return out; };
  const mk = (mode) => render(R.ChatDrawer({ open: true, turns: TURNS, mode, width: 400, onSend() {}, onClose() {} }));
  for (const pred of [(n) => hasClass(n, "rk-chat-log"), (n) => n.type === "textarea"]) {
    const d = path(mk("dock"), pred), f = path(mk("full"), pred);
    assert.strictEqual(d.length, 1);
    assert.deepStrictEqual(f, d.map((x) => x.replace("aside.rk-chat rk-chat-dock", "aside.rk-chat rk-chat-full")));
  }
});

// ---- Zafdoz (Lampu status, 20 Nov 2026; actions 21 Nov): ink head with cut-out eyes, titik teal only while Zafdoz works
test("Zafdoz draws the head, two visible eyes in the mask and the titik; teal only while working, red when failed", () => {
  for (const s of R.RAKA_STATES) {
    const tree = render(R.Raka({ size: 40, state: s }));
    assert.strictEqual(tree.type, "svg");
    assert.strictEqual(tree.props["data-state"], s);
    const mask = nodes(tree, (n) => n.type === "mask")[0];
    assert.ok(mask, s + ": eyes are cut out with a mask");
    const eyes = nodes(mask, (n) => (n.type === "rect" || n.type === "polygon") && n.props.fill === "#000");
    assert.strictEqual(eyes.filter((n) => n.props.display !== "none").length, 2, s + ": two visible eyes");
    const titik = nodes(tree, (n) => hasClass(n, "rk-mascot-titik"))[0];
    const working = ["mikir", "ngetik", "cari", "baca", "kerja", "nyusun", "muter", "sinkron"].includes(s);
    assert.strictEqual(titik.props["data-on"] !== undefined, working, s + ": titik lit only while working");
    assert.strictEqual(titik.props["data-bad"] !== undefined, s === "gagal", s + ": red only when failed");
    assert.strictEqual(nodes(tree, (n) => n.type === "path" && n.props.fill === "currentColor" && n.props.mask).length, 1, s + ": body follows currentColor");
  }
  assert.strictEqual(render(R.Raka({ state: "bogus" })).props["data-state"], "netral", "unknown state falls back to netral");
  assert.strictEqual(render(R.Raka({ title: "" })).props["aria-hidden"], "true", "an empty title hides a decorative Zafdoz");
  assert.match(render(R.Raka({ state: "kerja" })).props["aria-label"], /sedang bekerja/);
  assert.match(render(R.Raka({ state: "nyusun" })).props["aria-label"], /sedang menyusun/);
  const happy = nodes(render(R.Raka({ state: "senang" })), (n) => n.type === "polygon" && n.props.display !== "none");
  assert.strictEqual(happy.length, 2, "senang shows the chevron eyes");
});

test("Zafdoz keeps a particle pool and lists its states and reactions", () => {
  const tree = render(R.Raka({ size: 56 }));
  assert.strictEqual(nodes(tree, (n) => hasClass(n, "rk-mascot-fx")).length, 12, "12 reusable squares");
  assert.strictEqual(nodes(tree, (n) => n.type === "path" && n.props["data-rk"] === "fz").length, 3, "3 z letters for tidur");
  assert.deepStrictEqual(Array.from(R.RAKA_REACTIONS), ["lompat", "angguk", "geleng", "kaget", "ide", "dadah", "kedip", "lihat", "pusing"]);
  for (const s of ["mikir", "ngetik", "cari", "baca", "nyusun", "muter", "sinkron", "gagal", "tidur", "senang"]) assert.ok(R.RAKA_STATES.includes(s), s);
  assert.ok(hasClass(tree, "playful"), "56 px is playful");
  assert.ok(!hasClass(render(R.Raka({ size: 22 })), "playful"), "22 px is not");
  assert.ok(!hasClass(render(R.Raka({ size: 56, playful: false })), "playful"), "playful: false turns it off");
  assert.strictEqual(R.rakaReact("lompat"), 0, "nothing live in a test, nothing played");
});

test("rakaMood maps a step label to a working state; rakaTurnState follows a chat turn", () => {
  assert.strictEqual(R.rakaMood("Membaca berkasmu"), "baca");
  assert.strictEqual(R.rakaMood("Membaca panduan kepingan"), "baca");
  assert.strictEqual(R.rakaMood("Melihat kepingan yang tersedia"), "cari");
  assert.strictEqual(R.rakaMood("Mengambil data penjualan…"), "cari");
  assert.strictEqual(R.rakaMood("Menyusun usulan perubahan"), "nyusun");
  assert.strictEqual(R.rakaMood("Menyambungkan WhatsApp"), "sinkron");
  assert.strictEqual(R.rakaMood("Menyiapkan pratinjau"), "muter");
  assert.strictEqual(R.rakaTurnState({}, true), "mikir");
  assert.strictEqual(R.rakaTurnState({ activity: ["Membaca berkasmu"] }, true), "baca");
  assert.strictEqual(R.rakaTurnState({ activity: ["Membaca berkasmu"], text: "Hal" }, true), "ngetik");
  assert.strictEqual(R.rakaTurnState({ error: "x" }, false), "gagal");
  assert.strictEqual(R.rakaTurnState({ text: "ok" }, false), "netral");
});

test("every Zafdoz is alive by default; interactive: false keeps one still", () => {
  const live = (tree) => hasClass(tree, "live") && typeof tree.props.onClick === "function";
  assert.ok(live(render(R.Raka({ size: 22, title: "" }))), "a 22 px chat avatar is live");
  assert.ok(live(render(R.Raka({ size: 56 }))), "a large Zafdoz is live");
  assert.ok(!live(render(R.Raka({ size: 22, interactive: false }))), "interactive: false keeps it still");
  const drawer = render(R.ChatDrawer({ open: true, turns: [{ role: "assistant", text: "Halo" }] }));
  const avatars = nodes(drawer, (n) => n.type === "svg" && hasClass(n, "rk-mascot"));
  assert.ok(avatars.length >= 1 && avatars.every(live), "chat drawer avatars are live");
});

test("RakaLauncher shows Zafdoz working (muter) while busy; pending changesets do not light the titik", () => {
  const raka = (p) => nodes(render(R.RakaLauncher(Object.assign({ open: false, onToggle() {} }, p))), (n) => n.type === "svg" && hasClass(n, "rk-mascot"))[0];
  assert.strictEqual(raka({ busy: true }).props["data-state"], "muter");
  assert.strictEqual(raka({ state: "nyusun" }).props["data-state"], "nyusun");
  assert.strictEqual(raka({ pending: 2 }).props["data-state"], "netral");
});

test("ChatDrawer: Zafdoz thinks before the first word, follows the running step, and shows gagal on a failed turn", () => {
  const tree = render(R.ChatDrawer({ open: true, busy: true, turns: [{ role: "user", text: "rekap minggu ini" }] }));
  const states = nodes(tree, (n) => n.type === "svg" && hasClass(n, "rk-mascot")).map((n) => n.props["data-state"]);
  assert.ok(states.filter((x) => x === "mikir").length >= 2, "head and waiting row think before the first word: " + states);
  const working = render(R.ChatDrawer({ open: true, busy: true, turns: [{ role: "user", text: "x" }, { role: "assistant", text: "", activity: ["Menyusun usulan"] }] }));
  const ws = nodes(working, (n) => n.type === "svg" && hasClass(n, "rk-mascot")).map((n) => n.props["data-state"]);
  assert.ok(ws.filter((x) => x === "nyusun").length >= 2, "head and turn follow the running step: " + ws);
  const failed = render(R.ChatDrawer({ open: true, turns: [{ role: "user", text: "x" }, { role: "assistant", text: "", error: "Zafdoz tidak bisa dihubungi." }] }));
  assert.ok(nodes(failed, (n) => n.type === "svg" && hasClass(n, "rk-mascot")).some((n) => n.props["data-state"] === "gagal"), "a failed turn shows gagal");
});

// Contract 0122: the new chart types and drill-down picks.
test("Chart draws pie, area, stacked_bar, heatmap, percent_bar and table", () => {
  const data = [{ label: "Tunai", value: 30, count: 3 }, { label: "QRIS", value: 10, count: 1 }];
  const pie = render(R.Chart({ type: "pie", data }));
  assert.ok(pie.props.className.includes("rk-pie"));
  assert.strictEqual(nodes(pie, (n) => n.type === "text" && n.props.className === "big").length, 0, "a pie has no centre total");
  assert.ok(texts(pie).includes("75%"), "the legend shows each share");
  const area = render(R.Chart({ type: "area", data }));
  assert.ok(nodes(area, (n) => n.type === "path" && n.props.opacity === 0.28).length === 1, "an area is filled");
  const pb = render(R.Chart({ type: "percent_bar", data, label: "Metode" }));
  const segs = nodes(pb, (n) => n.props.className && String(n.props.className).startsWith("rk-pbar-seg"));
  assert.deepStrictEqual(segs.map((s) => s.props.style.width), ["75%", "25%"]);
  assert.ok(nodes(pb, (n) => n.props.role === "img")[0].props["aria-label"].includes("Tunai 75%"));
  const tb = render(R.Chart({ type: "table", data }));
  assert.strictEqual(nodes(tb, (n) => n.type === "tr").length, 3);
  assert.ok(texts(tb).includes("Porsi") && texts(tb).includes("25%"));
  const heat = render(R.Chart({ type: "heatmap", data: [{ day: 4, hour: 18, value: 6, count: 6 }, { day: 0, hour: 8, value: 2, count: 2 }] }));
  const rows = nodes(heat, (n) => n.type === "tr");
  assert.strictEqual(rows.length, 8, "a header row and seven days");
  assert.strictEqual(nodes(rows[1], (n) => n.type === "td").length, 24);
  const friday = nodes(heat, (n) => n.type === "td" && n.props.title === "Jumat 18.00: 6 (6 data)");
  assert.strictEqual(friday.length, 1);
  assert.strictEqual(nodes(friday[0], (n) => n.type === "i")[0].props.style.opacity, 1, "the busiest cell is full");
  const series = [{ key: "a", label: "A" }, { key: "", label: "Lainnya" }];
  const st = render(R.Chart({ type: "stacked_bar", series, data: [{ label: "Okt", value: 5, parts: [{ key: "a", value: 3 }, { key: "", value: 2 }] }] }));
  const rects = nodes(st, (n) => n.type === "rect" && n.props.fill && n.props.fill !== "transparent");
  assert.strictEqual(rects.length, 2);
  assert.strictEqual(rects[1].props.fill, "var(--line-strong)", "Lainnya is neutral");
  assert.ok(texts(st).includes("Lainnya"), "the series legend names each part");
});

test("onPick turns bars, segments, legend entries and rows into buttons", () => {
  const picked = [];
  const onPick = (d, part) => picked.push([d.label, part && part.key]);
  const data = [{ label: "Kemang", value: 1200, count: 2 }];
  const bar = render(R.Chart({ type: "bar", data, onPick }));
  const btn = nodes(bar, (n) => n.props.role === "button")[0];
  assert.strictEqual(btn.props["aria-label"], "Kemang: 1.200, buka daftar");
  assert.strictEqual(btn.props.tabIndex, 0);
  btn.props.onClick();
  let prevented = false;
  btn.props.onKeyDown({ key: "Enter", preventDefault: () => { prevented = true; } });
  btn.props.onKeyDown({ key: "Tab", preventDefault: () => {} });
  assert.ok(prevented);
  assert.deepStrictEqual(picked, [["Kemang", null], ["Kemang", null]]);
  picked.length = 0;
  const st = render(R.Chart({ type: "stacked_bar", onPick, series: [{ key: "qris", label: "QRIS" }], data: [{ label: "Okt", value: 4, parts: [{ key: "qris", value: 4 }] }] }));
  const seg = nodes(st, (n) => n.props.role === "button")[0];
  assert.strictEqual(seg.props["aria-label"], "Okt · QRIS: 4, buka daftar");
  seg.props.onClick();
  assert.deepStrictEqual(picked, [["Okt", "qris"]]);
  for (const type of ["pie", "donut", "percent_bar"]) {
    picked.length = 0;
    const el = render(R.Chart({ type, data, onPick }));
    const lb = nodes(el, (n) => n.type === "button" && n.props.className === "rk-legend-btn");
    assert.strictEqual(lb.length, 1, type + " legend entry is a button");
    lb[0].props.onClick();
    assert.deepStrictEqual(picked, [["Kemang", null]], type);
  }
  const tb = render(R.Chart({ type: "table", data, onPick }));
  assert.strictEqual(nodes(tb, (n) => n.type === "button" && n.props.className === "rk-linkbtn").length, 1);
  const fn = render(R.Chart({ type: "funnel", data, onPick }));
  assert.strictEqual(nodes(fn, (n) => n.type === "button" && n.props.className === "rk-funnel-btn").length, 1);
  const line = render(R.Chart({ type: "line", data: data.concat([{ label: "Bintaro", value: 5 }]), onPick }));
  assert.strictEqual(nodes(line, (n) => n.type === "circle" && n.props.role === "button").length, 2, "each point of a line is focusable");
  assert.ok(nodes(line, (n) => n.type === "circle" && n.props.role === "button").every((n) => n.props.r * 2 >= 44), "a point's target is 44px wide (touch)");
  // without onPick nothing is a button
  assert.strictEqual(nodes(render(R.Chart({ type: "bar", data })), (n) => n.props.role === "button").length, 0);
});

// Contract 0159: amounts are whole minor units of the organisation's base currency; IDR prints as before.
test("formatRupiah and compactNumber follow the base currency", () => {
  const D = load();
  assert.strictEqual(D.formatRupiah(1250000), "Rp 1.250.000");
  assert.strictEqual(D.compactNumber(1250000, true), "Rp 1,3 jt");
  D.setCurrency({ code: "USD", minor_units: 2 });
  assert.strictEqual(D.formatRupiah(125050), "USD 1.250,50");
  assert.strictEqual(D.formatRupiah(-5), "−USD 0,05");
  assert.strictEqual(D.compactNumber(125000000, true), "USD 1,3 jt");
  D.setCurrency({ code: "JPY", minor_units: 0 });
  assert.strictEqual(D.formatRupiah(125050), "JPY 125.050");
  D.setCurrency({ code: "IDR", minor_units: 0 });
  assert.strictEqual(D.formatRupiah(1250000), "Rp 1.250.000");
  D.setCurrency({ code: "bad" });
  assert.strictEqual(D.formatRupiah(5), "Rp 5");
});
