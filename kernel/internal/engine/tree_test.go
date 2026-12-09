package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0112: tree models (a three-level item category tree), postings to it, and a single settings model.

var treeFiles = map[string]string{
	"toko/app.rk":                unitHead + "app.json\nname: toko\nversion: 1.0.0\ntitle: {id: Toko}\n",
	"toko/roles/outlet_staff.rk": unitHead + "role.json\nname: outlet_staff\nlabel: {id: Staf outlet}\nscope: {field: outlet, from: user.outlets}\n",
	"toko/models/kategori.rk": unitHead + `model.json
name: kategori
label: {id: Kategori}
title_field: nama
tree: {parent: induk, leaf_field: is_group}
fields:
  - {name: nama, type: data, label: {id: Nama}, required: true}
  - {name: induk, type: link, to: kategori, label: {id: Induk}}
  - {name: is_group, type: check, label: {id: Kelompok}}
  - {name: outlet, type: data, label: {id: Outlet}}
permissions:
  - {role: staff, read: true, create: true, write: true, delete: true}
  - {role: outlet_staff, read: true}
`,
	"toko/models/barang.rk": unitHead + `model.json
name: barang
label: {id: Barang}
title_field: nama
fields:
  - {name: nama, type: data, label: {id: Nama}, required: true}
  - {name: kategori, type: link, to: kategori, label: {id: Kategori}}
  - {name: rak_kelompok, type: link, to: kategori, label: {id: Kelompok rak}, allow_group: true}
  - {name: nilai_stok, type: currency, label: {id: Nilai stok}}
  - {name: diskon, type: percent, label: {id: Diskon}, default: settings.pengaturan_toko.diskon_standar}
  - {name: outlet, type: data, label: {id: Outlet}}
rules:
  - name: batas_nilai
    on: save
    check: "settings.pengaturan_toko.batas_nilai == 0 || nilai_stok <= settings.pengaturan_toko.batas_nilai"
    message: {id: Nilai stok melewati batas}
permissions:
  - {role: staff, read: true, create: true, write: true, delete: true}
  - {role: outlet_staff, read: true}
`,
	"toko/models/pengaturan_toko.rk": unitHead + `model.json
name: pengaturan_toko
label: {id: Pengaturan toko}
single: true
fields:
  - {name: nama_toko, type: data, label: {id: Nama toko}}
  - {name: batas_nilai, type: currency, label: {id: Batas nilai}, default: "0"}
  - {name: diskon_standar, type: percent, label: {id: Diskon standar}, default: "5"}
permissions:
  - {role: staff, read: true, create: true, write: true}
  - {role: viewer, read: true}
`,
}

type treeFix struct {
	e     *Engine
	ctx   context.Context
	reg   *meta.Registry
	url   string
	staff Actor
}

func setupTree(t *testing.T) *treeFix {
	t.Helper()
	dir := writeUnitApp(t, treeFiles)
	reg, rep := meta.Validate(dir, "", nil, schema.Embedded())
	if rep.Errors() > 0 {
		t.Fatalf("fixture: %v", rep.All())
	}
	url := testdb.New(t)
	ctx := context.Background()
	db, err := pg.NewPool(ctx, url, 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := store.Migrate(ctx, db, reg, false, "test"); err != nil {
		t.Fatal(err)
	}
	e := New(db, reg)
	e.Now = FixedNow
	return &treeFix{e: e, ctx: ctx, reg: reg, url: url, staff: Actor{Org: "a", ID: "staf@a.test", UserName: "staf", Roles: []string{"staff"}, Human: true}}
}

func (f *treeFix) as(org string) Actor { a := f.staff; a.Org = org; return a }

func (f *treeFix) create(t *testing.T, a Actor, model string, in map[string]any) string {
	t.Helper()
	res, err := f.e.Create(f.ctx, a, model, in)
	if err != nil {
		t.Fatalf("create %s %v: %v", model, in, err)
	}
	return str(res.Record["name"])
}

// cat makes a category; parent "" is a root.
func (f *treeFix) cat(t *testing.T, a Actor, nama, parent string, group bool) string {
	t.Helper()
	return f.create(t, a, "kategori", map[string]any{"nama": nama, "induk": parent, "is_group": group})
}

func (f *treeFix) names(t *testing.T, a Actor, model string, opts ListOpts) []string {
	t.Helper()
	opts.Limit = 500
	rows, _, err := f.e.List(f.ctx, a, model, opts)
	if err != nil {
		t.Fatalf("list %+v: %v", opts, err)
	}
	var out []string
	for _, r := range rows {
		out = append(out, str(r["nama"]))
	}
	sort.Strings(out)
	return out
}

func (f *treeFix) path(t *testing.T, org, name string) string {
	t.Helper()
	res, err := f.e.DB.Query(f.ctx, "select coalesce(_tree_path, ''), _rid::text from r_kategori where org_id = $1 and name = $2", org, name)
	if err != nil || len(res.Rows) == 0 {
		t.Fatalf("path of %s: %v", name, err)
	}
	p := str(res.Rows[0][0])
	if !strings.HasSuffix(p, str(res.Rows[0][1])+"/") {
		t.Fatalf("path %q of %s does not end in its uid", p, name)
	}
	return p
}

// numText is a number as plain text (200000), whatever type the engine kept it in.
func numText(v any) string { return strconv.FormatFloat(num(v), 'f', -1, 64) }

func wantIssue(t *testing.T, err error, code string) {
	t.Helper()
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("want validation %s, got %v", code, err)
	}
	for _, is := range ve.Errors {
		if is.Code == code || is.Rule == code {
			return
		}
	}
	t.Fatalf("want %s, got %+v", code, ve.Errors)
}

func eq(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
}

// tree3 builds Semua > {Minuman > {Kopi, Teh}, Roti} in org a.
func (f *treeFix) tree3(t *testing.T, a Actor) map[string]string {
	t.Helper()
	n := map[string]string{}
	n["semua"] = f.cat(t, a, "Semua", "", true)
	n["minuman"] = f.cat(t, a, "Minuman", n["semua"], true)
	n["kopi"] = f.cat(t, a, "Kopi", n["minuman"], false)
	n["teh"] = f.cat(t, a, "Teh", n["minuman"], false)
	n["roti"] = f.cat(t, a, "Roti", n["semua"], false)
	return n
}

func TestTreePathsAndSubtreeQueries(t *testing.T) {
	f := setupTree(t)
	a := f.staff
	n := f.tree3(t, a)
	if p, root := f.path(t, "a", n["kopi"]), f.path(t, "a", n["semua"]); !strings.HasPrefix(p, f.path(t, "a", n["minuman"])) || !strings.HasPrefix(p, root) || strings.Count(p, "/") != 3 {
		t.Fatalf("kopi path %q", p)
	}
	eq(t, "descendants of Semua", f.names(t, a, "kategori", ListOpts{DescendantsOf: n["semua"]}), "Minuman", "Kopi", "Teh", "Roti")
	eq(t, "descendants of Minuman", f.names(t, a, "kategori", ListOpts{DescendantsOf: n["minuman"]}), "Kopi", "Teh")
	eq(t, "descendants of Kopi", f.names(t, a, "kategori", ListOpts{DescendantsOf: n["kopi"]}))
	eq(t, "ancestors of Kopi", f.names(t, a, "kategori", ListOpts{AncestorsOf: n["kopi"]}), "Semua", "Minuman")
	eq(t, "ancestors of Semua", f.names(t, a, "kategori", ListOpts{AncestorsOf: n["semua"]}))
	eq(t, "descendants of a missing record", f.names(t, a, "kategori", ListOpts{DescendantsOf: "NOPE"}))
	// CEL: on the tree model a record name, elsewhere a link
	eq(t, "descendant_of(name)", f.names(t, a, "kategori", ListOpts{Filter: "descendant_of(name, '" + n["minuman"] + "')"}), "Kopi", "Teh")
	eq(t, "ancestor_of(name)", f.names(t, a, "kategori", ListOpts{Filter: "ancestor_of(name, '" + n["teh"] + "')"}), "Semua", "Minuman")
	f.create(t, a, "barang", map[string]any{"nama": "Arabika", "kategori": n["kopi"]})
	f.create(t, a, "barang", map[string]any{"nama": "Tawar", "kategori": n["roti"]})
	f.create(t, a, "barang", map[string]any{"nama": "Tanpa"})
	eq(t, "items under Minuman", f.names(t, a, "barang", ListOpts{Filter: "descendant_of(kategori, '" + n["minuman"] + "')"}), "Arabika")
	eq(t, "items under Semua or in it", f.names(t, a, "barang", ListOpts{Filter: "kategori == '" + n["semua"] + "' || descendant_of(kategori, '" + n["semua"] + "')"}), "Arabika", "Tawar")
	// a rule or flow runs as the kernel: the same function
	if ok, err := f.e.Holds(f.ctx, a, "barang", store.Record{"kategori": n["kopi"]}, "descendant_of(kategori, '"+n["semua"]+"') && !ancestor_of(kategori, '"+n["teh"]+"')", nil); err != nil || !ok {
		t.Fatalf("Holds = %v, %v", ok, err)
	}
	// filters on a model that is not a tree
	if _, _, err := f.e.List(f.ctx, a, "barang", ListOpts{DescendantsOf: "x"}); err == nil || !strings.Contains(err.Error(), "not a tree") {
		t.Fatalf("descendants_of on barang: %v", err)
	}
	if _, _, err := f.e.List(f.ctx, a, "kategori", ListOpts{DescendantsOf: n["semua"], AncestorsOf: n["kopi"]}); err == nil {
		t.Fatal("both filters at once must be refused")
	}
}

func TestTreeCycleAndReparent(t *testing.T) {
	f := setupTree(t)
	a := f.staff
	n := f.tree3(t, a)
	// a leaf is no parent: that answer comes first
	_, err := f.e.Update(f.ctx, a, "kategori", n["semua"], map[string]any{"induk": n["kopi"]})
	wantIssue(t, err, "tree_parent_not_group")
	_, err = f.e.Update(f.ctx, a, "kategori", n["minuman"], map[string]any{"induk": n["minuman"]})
	wantIssue(t, err, "tree_cycle")
	_, err = f.e.Update(f.ctx, a, "kategori", n["semua"], map[string]any{"induk": n["minuman"]})
	wantIssue(t, err, "tree_cycle")
	// re-parent Minuman (with its children) under a new root group: every path below it follows
	lain := f.cat(t, a, "Lain", "", true)
	if _, err := f.e.Update(f.ctx, a, "kategori", n["minuman"], map[string]any{"induk": lain}); err != nil {
		t.Fatal(err)
	}
	eq(t, "descendants of Lain", f.names(t, a, "kategori", ListOpts{DescendantsOf: lain}), "Minuman", "Kopi", "Teh")
	eq(t, "descendants of Semua", f.names(t, a, "kategori", ListOpts{DescendantsOf: n["semua"]}), "Roti")
	eq(t, "ancestors of Teh", f.names(t, a, "kategori", ListOpts{AncestorsOf: n["teh"]}), "Lain", "Minuman")
	if !strings.HasPrefix(f.path(t, "a", n["teh"]), f.path(t, "a", lain)) {
		t.Fatal("Teh's path does not start with Lain's")
	}
	// back to a root
	if _, err := f.e.Update(f.ctx, a, "kategori", n["minuman"], map[string]any{"induk": ""}); err != nil {
		t.Fatal(err)
	}
	eq(t, "ancestors of Kopi", f.names(t, a, "kategori", ListOpts{AncestorsOf: n["kopi"]}), "Minuman")
	// a delete to Sampah and a restore give the record its path again
	if err := f.e.Delete(f.ctx, a, "kategori", n["teh"]); err != nil {
		t.Fatal(err)
	}
	eq(t, "after delete", f.names(t, a, "kategori", ListOpts{DescendantsOf: n["minuman"]}), "Kopi")
	page, err := f.e.TrashList(f.ctx, a, TrashQuery{Model: "kategori"})
	if err != nil || len(page.Data) != 1 {
		t.Fatalf("trash = %+v, %v", page, err)
	}
	if _, err := f.e.Restore(f.ctx, a, "kategori", page.Data[0].UID); err != nil {
		t.Fatal(err)
	}
	eq(t, "after restore", f.names(t, a, "kategori", ListOpts{DescendantsOf: n["minuman"]}), "Kopi", "Teh")
}

func TestTreeGroupsTakeNoPostings(t *testing.T) {
	f := setupTree(t)
	a := f.staff
	n := f.tree3(t, a)
	_, err := f.e.Create(f.ctx, a, "kategori", map[string]any{"nama": "Espresso", "induk": n["kopi"]})
	wantIssue(t, err, "tree_parent_not_group")
	_, err = f.e.Create(f.ctx, a, "barang", map[string]any{"nama": "Campur", "kategori": n["minuman"]})
	wantIssue(t, err, "tree_group_posting")
	item := f.create(t, a, "barang", map[string]any{"nama": "Arabika", "kategori": n["kopi"], "rak_kelompok": n["minuman"]}) // allow_group
	_, err = f.e.Update(f.ctx, a, "kategori", n["minuman"], map[string]any{"is_group": false})
	wantIssue(t, err, "tree_group_has_children")
	_, err = f.e.Update(f.ctx, a, "kategori", n["kopi"], map[string]any{"is_group": true})
	wantIssue(t, err, "tree_leaf_has_postings")
	// a leaf nothing posts to may become a group, and a group without children a leaf
	if _, err := f.e.Update(f.ctx, a, "kategori", n["teh"], map[string]any{"is_group": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.Update(f.ctx, a, "kategori", n["teh"], map[string]any{"is_group": false}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.Update(f.ctx, a, "barang", item, map[string]any{"nilai_stok": 10}); err != nil {
		t.Fatal(err)
	}
}

// Contract 0112 acceptance: subtree queries under row-level security and row scope.
func TestTreeSubtreeUnderRLSAndRowScope(t *testing.T) {
	f := setupTree(t)
	na := f.tree3(t, f.as("a"))
	nb := f.tree3(t, f.as("b"))
	f.cat(t, f.as("b"), "Jus", nb["minuman"], false)
	eq(t, "org a below Minuman", f.names(t, f.as("a"), "kategori", ListOpts{DescendantsOf: na["minuman"]}), "Kopi", "Teh")
	eq(t, "org b below Minuman", f.names(t, f.as("b"), "kategori", ListOpts{DescendantsOf: nb["minuman"]}), "Kopi", "Teh", "Jus")
	// names are per organisation: org b asking for org a's record sees only its own tree, never a's rows
	if na["minuman"] != nb["minuman"] {
		eq(t, "org b asking for a's name", f.names(t, f.as("b"), "kategori", ListOpts{DescendantsOf: na["minuman"]}))
	}
	// Postgres row-level security: a plain role's connection scoped to org a reads none of org b's paths, and its own
	plain := plainPool(t, f)
	km := f.reg.Model("kategori")
	if rels, err := store.TreeRelatives(pg.WithOrg(f.ctx, "a"), plain, "b", km, nb["minuman"], true); err != nil || len(rels) != 0 {
		t.Fatalf("org a's connection read org b's subtree: %v %v", rels, err)
	}
	if rels, err := store.TreeRelatives(pg.WithOrg(f.ctx, "b"), plain, "b", km, nb["minuman"], true); err != nil || len(rels) != 3 {
		t.Fatalf("org b's connection below Minuman = %v %v", rels, err)
	}
	// row scope: an outlet member reads the categories of their outlet only; an anchor outside it keeps nothing
	a := f.as("a")
	o1 := f.cat(t, a, "Outlet 1", "", true)
	if _, err := f.e.Update(f.ctx, a, "kategori", o1, map[string]any{"outlet": "O1"}); err != nil {
		t.Fatal(err)
	}
	k1 := f.cat(t, a, "Kue", o1, false)
	if _, err := f.e.Update(f.ctx, a, "kategori", k1, map[string]any{"outlet": "O1"}); err != nil {
		t.Fatal(err)
	}
	f.cat(t, a, "Kue O2", o1, false) // no outlet: outside an outlet member's scope
	member := Actor{Org: "a", ID: "o1@a.test", UserName: "o1", Roles: []string{"outlet_staff"}, Outlets: []string{"O1"}, Human: true}
	eq(t, "member below Outlet 1", f.names(t, member, "kategori", ListOpts{DescendantsOf: o1}), "Kue")
	eq(t, "member below Semua (outside their scope)", f.names(t, member, "kategori", ListOpts{DescendantsOf: na["semua"]}))
	eq(t, "member filter on a hidden anchor", f.names(t, member, "kategori", ListOpts{Filter: "descendant_of(name, '" + na["semua"] + "')"}))
}

// plainPool connects as a new non-superuser role, which row-level security binds (a superuser bypasses it).
func plainPool(t *testing.T, f *treeFix) *pg.Pool {
	t.Helper()
	b := make([]byte, 4)
	rand.Read(b)
	role, pass := "rk_tree_"+hex.EncodeToString(b), "pw"+hex.EncodeToString(b)
	for _, q := range []string{"create role " + role + " login password '" + pass + "'", "grant usage on schema public to " + role,
		"grant all on all tables in schema public to " + role} {
		if _, err := f.e.DB.Exec(f.ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	u, _ := url.Parse(f.url)
	u.User = url.UserPassword(role, pass)
	p, err := pg.NewPool(f.ctx, u.String(), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		p.Close()
		f.e.DB.Exec(f.ctx, "drop owned by "+role)
		f.e.DB.Exec(f.ctx, "drop role "+role)
	})
	return p
}

// Contract 0112 acceptance (e2e in the engine): a three-level category tree and its stock value rolled up.
func TestTreeRollupStockValue(t *testing.T) {
	f := setupTree(t)
	a := f.staff
	n := f.tree3(t, a)
	for _, it := range []struct {
		nama, kat, outlet string
		nilai             int
	}{{"Arabika", "kopi", "O1", 100000}, {"Robusta", "kopi", "O2", 20000}, {"Melati", "teh", "O1", 50000}, {"Tawar", "roti", "O1", 30000}, {"Tanpa", "", "O1", 5000}} {
		in := map[string]any{"nama": it.nama, "nilai_stok": it.nilai, "outlet": it.outlet}
		if it.kat != "" {
			in["kategori"] = n[it.kat]
		}
		f.create(t, a, "barang", in)
	}
	fns := []AggFn{{Kind: "count"}, {Kind: "sum", Field: "nilai_stok"}}
	res, err := f.e.AggregateTree(f.ctx, a, "barang", ListOpts{}, "kategori", fns)
	if err != nil {
		t.Fatal(err)
	}
	type g struct {
		label, parent string
		depth         int
		count         int64
		sum           string
	}
	var got []g
	for _, x := range res.Groups {
		got = append(got, g{x.Label, x.Parent, x.Depth, x.Count, numText(x.Values["sum:nilai_stok"])})
	}
	want := []g{{"Semua", "", 0, 4, "200000"}, {"Minuman", n["semua"], 1, 3, "170000"}, {"Kopi", n["minuman"], 2, 2, "120000"},
		{"Teh", n["minuman"], 2, 1, "50000"}, {"Roti", n["semua"], 1, 1, "30000"}, {"(kosong)", "", 0, 1, "5000"}}
	if len(got) != len(want) {
		t.Fatalf("groups = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("group %d = %+v, want %+v (all %+v)", i, got[i], want[i], got)
		}
	}
	if res.Count != 5 || numText(res.Values["sum:nilai_stok"]) != "205000" {
		t.Fatalf("totals = %d %v", res.Count, res.Values)
	}
	// rolled up within a subtree, and over the tree model itself (group by name)
	sub, err := f.e.AggregateTree(f.ctx, a, "barang", ListOpts{Filter: "descendant_of(kategori, '" + n["semua"] + "')"}, "kategori", fns)
	if err != nil || sub.Count != 4 {
		t.Fatalf("subtree roll-up = %+v, %v", sub, err)
	}
	self, err := f.e.AggregateTree(f.ctx, a, "kategori", ListOpts{}, "name", []AggFn{{Kind: "count"}})
	if err != nil || len(self.Groups) != 5 || self.Groups[0].Count != 5 || self.Groups[1].Count != 3 {
		t.Fatalf("roll-up over the tree itself = %+v, %v", self.Groups, err)
	}
	// row scope: an outlet member's totals hold only the items they can read
	member := Actor{Org: "a", ID: "o1@a.test", UserName: "o1", Roles: []string{"outlet_staff"}, Outlets: []string{"O1"}, Human: true}
	if _, err := f.e.Update(f.ctx, a, "kategori", n["semua"], map[string]any{"outlet": "O1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.Update(f.ctx, a, "kategori", n["kopi"], map[string]any{"outlet": "O1"}); err != nil {
		t.Fatal(err)
	}
	mres, err := f.e.AggregateTree(f.ctx, member, "barang", ListOpts{}, "kategori", fns)
	if err != nil {
		t.Fatal(err)
	}
	// the member reads Semua and Kopi only: Teh's and Roti's items roll into Semua, Minuman is left out
	var labels []string
	for _, x := range mres.Groups {
		labels = append(labels, x.Label+"="+numText(x.Values["sum:nilai_stok"]))
	}
	if strings.Join(labels, ",") != "Semua=180000,Kopi=100000,(kosong)=5000" {
		t.Fatalf("member roll-up = %v", labels)
	}
	if mres.Groups[1].Parent != n["semua"] || mres.Groups[1].Depth != 1 {
		t.Fatalf("Kopi's nearest readable parent = %+v", mres.Groups[1])
	}
	if _, err := f.e.AggregateTree(f.ctx, a, "barang", ListOpts{}, "nama", fns); err == nil {
		t.Fatal("a roll-up over a field that is not a tree link must be refused")
	}
}

// The migration gives a tree its paths from the parent links (a model that just became a tree, rows written behind
// the kernel's back).
func TestTreeRepathOnMigrate(t *testing.T) {
	f := setupTree(t)
	a := f.staff
	n := f.tree3(t, a)
	if _, err := f.e.DB.Exec(f.ctx, "update r_kategori set _tree_path = null"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.DB.Exec(f.ctx, "update r_kategori set induk = $1 where name = $2", n["semua"], n["teh"]); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Migrate(f.ctx, f.e.DB, f.reg, false, "test"); err != nil {
		t.Fatal(err)
	}
	eq(t, "below Minuman after migrate", f.names(t, a, "kategori", ListOpts{DescendantsOf: n["minuman"]}), "Kopi")
	eq(t, "below Semua after migrate", f.names(t, a, "kategori", ListOpts{DescendantsOf: n["semua"]}), "Minuman", "Kopi", "Teh", "Roti")
}

// Contract 0112 acceptance: a second insert of a single model is refused; its record reads as defaults before the
// first save, and a rule reads it through settings.
func TestSingleModel(t *testing.T) {
	f := setupTree(t)
	a := f.staff
	rec, saved, err := f.e.Single(f.ctx, a, "pengaturan_toko")
	if err != nil || saved || rec["name"] != "pengaturan_toko" || numText(rec["diskon_standar"]) != "5" {
		t.Fatalf("unsaved single = %v %v %v", rec, saved, err)
	}
	// an item takes its default from the settings' defaults
	it := f.create(t, a, "barang", map[string]any{"nama": "Mahal", "nilai_stok": 900000000})
	if got, _ := f.e.Get(f.ctx, a, "barang", it); numText(got["diskon"]) != "5" {
		t.Fatalf("diskon from settings defaults = %v", got["diskon"])
	}
	res, created, err := f.e.PutSingle(f.ctx, a, "pengaturan_toko", map[string]any{"nama_toko": "Toko A", "batas_nilai": 100000, "diskon_standar": 10})
	if err != nil || !created || res.Record["name"] != "pengaturan_toko" {
		t.Fatalf("first put = %v %v %v", res, created, err)
	}
	_, err = f.e.Create(f.ctx, a, "pengaturan_toko", map[string]any{"nama_toko": "Lagi"})
	wantWfStatus(t, err, 409, "single_exists")
	// the database refuses a second row under another name too
	if _, err := f.e.DB.Exec(f.ctx, "insert into r_pengaturan_toko (org_id, name) values ('a', 'lain')"); err == nil {
		t.Fatal("a second row in the table must be refused")
	}
	// another organisation has its own
	if _, created, err := f.e.PutSingle(f.ctx, f.as("b"), "pengaturan_toko", map[string]any{"nama_toko": "Toko B"}); err != nil || !created {
		t.Fatalf("org b put = %v %v", created, err)
	}
	res, created, err = f.e.PutSingle(f.ctx, a, "pengaturan_toko", map[string]any{"batas_nilai": 150000})
	if err != nil || created || numText(res.Record["batas_nilai"]) != "150000" || res.Record["nama_toko"] != "Toko A" {
		t.Fatalf("second put = %v %v %v", res, created, err)
	}
	// the rule reads the saved settings
	_, err = f.e.Create(f.ctx, a, "barang", map[string]any{"nama": "Terlalu", "nilai_stok": 200000})
	wantIssue(t, err, "batas_nilai")
	if _, err := f.e.Create(f.ctx, a, "barang", map[string]any{"nama": "Pas", "nilai_stok": 150000}); err != nil {
		t.Fatal(err)
	}
	// org b has no limit
	if _, err := f.e.Create(f.ctx, f.as("b"), "barang", map[string]any{"nama": "Bebas", "nilai_stok": 200000}); err != nil {
		t.Fatal(err)
	}
	// a list filter reads settings as the caller
	eq(t, "items over the limit", f.names(t, a, "barang", ListOpts{Filter: "nilai_stok > settings.pengaturan_toko.batas_nilai"}), "Mahal")
	viewer := Actor{Org: "a", ID: "v@a.test", Roles: []string{"viewer"}, Human: true}
	if rec, saved, err := f.e.Single(f.ctx, viewer, "pengaturan_toko"); err != nil || !saved || rec["nama_toko"] != "Toko A" {
		t.Fatalf("viewer read = %v %v %v", rec, saved, err)
	}
	if _, _, err := f.e.PutSingle(f.ctx, viewer, "pengaturan_toko", map[string]any{"nama_toko": "X"}); err == nil {
		t.Fatal("a viewer cannot save settings")
	}
	if _, _, err := f.e.Single(f.ctx, a, "barang"); err == nil {
		t.Fatal("barang is not single")
	}
}
