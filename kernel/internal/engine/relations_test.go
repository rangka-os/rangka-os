package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// relApps: a shop with outlets (row scope by outlet for kasir) and a customer that other models link with every
// on_delete mode (contract 0106).
var relApps = map[string]string{
	"app.rk":         "name: toko\nversion: 1.0.0\ntitle: {id: Toko}\n",
	"roles/kasir.rk": "name: kasir\nlabel: {id: Kasir}\nscope: {field: outlet, from: user.outlets}\n",
	"roles/staf.rk":  "name: staf\nlabel: {id: Staf}\n",
	"models/outlet.rk": `name: outlet
label: {id: Outlet}
naming: OUT-{##}
fields:
  - {name: nama, type: data, label: {id: Nama}}
permissions:
  - {role: kasir, read: true}
  - {role: staf, read: true}
`,
	"models/pelanggan.rk": `name: pelanggan
label: {id: Pelanggan}
naming: PLG-{####}
title_field: nama
fields:
  - {name: nama, type: data, label: {id: Nama}}
  - {name: keterangan, type: text, label: {id: Keterangan}}
permissions:
  - {role: kasir, read: true, create: true, write: true, delete: true}
  - {role: staf, read: true, create: true, write: true, delete: true}
`,
	"models/alamat.rk": `name: alamat
label: {id: Alamat}
naming: ALM-{####}
fields:
  - {name: pelanggan, type: link, to: pelanggan, label: {id: Pelanggan}, on_delete: cascade}
  - {name: outlet, type: link, to: outlet, label: {id: Outlet}}
  - {name: jalan, type: data, label: {id: Jalan}}
  - {name: keterangan, type: text, label: {id: Keterangan}}
permissions:
  - {role: kasir, read: true, create: true, write: true, delete: true}
  - {role: staf, read: true, create: true, write: true}
`,
	"models/catatan_baris.rk": `name: catatan_baris
label: {id: Baris catatan}
is_child: true
fields:
  - {name: pelanggan, type: link, to: pelanggan, label: {id: Pelanggan}, on_delete: set_null}
  - {name: isi, type: data, label: {id: Isi}}
`,
	"models/catatan.rk": `name: catatan
label: {id: Catatan}
naming: CTT-{####}
fields:
  - {name: pelanggan, type: link, to: pelanggan, label: {id: Pelanggan}, on_delete: set_null}
  - {name: outlet, type: link, to: outlet, label: {id: Outlet}}
  - {name: baris, type: table, of: catatan_baris, label: {id: Baris}}
permissions:
  - {role: kasir, read: true, create: true, write: true, delete: true}
  - {role: staf, read: true, create: true, write: true, delete: true}
`,
	"models/faktur.rk": `name: faktur
label: {id: Faktur}
is_submittable: true
naming: FKT-{####}
fields:
  - {name: pelanggan, type: link, to: pelanggan, label: {id: Pelanggan}}
  - {name: outlet, type: link, to: outlet, label: {id: Outlet}}
permissions:
  - {role: kasir, read: true, create: true, write: true, submit: true, cancel: true, delete: true}
  - {role: staf, read: true, create: true, write: true, submit: true, cancel: true, delete: true}
`,
	"models/pesanan.rk": `name: pesanan
label: {id: Pesanan}
is_submittable: true
naming: PSN-{####}
fields:
  - {name: pelanggan, type: link, to: pelanggan, label: {id: Pelanggan}, on_delete: set_null}
  - {name: outlet, type: link, to: outlet, label: {id: Outlet}}
permissions:
  - {role: kasir, read: true, create: true, write: true, submit: true, delete: true}
  - {role: staf, read: true, create: true, write: true, submit: true, delete: true}
`,
	"models/unit.rk": `name: unit
label: {id: Unit}
naming: UNT-{####}
fields:
  - {name: induk, type: link, to: unit, label: {id: Induk}, on_delete: cascade}
`,
	"models/kiriman.rk": `name: kiriman
label: {id: Kiriman}
naming: KRM-{####}
fields:
  - {name: alamat, type: link, to: alamat, label: {id: Alamat}}
`,
	"models/memo.rk": `name: memo
label: {id: Memo}
naming: MMO-{####}
fields:
  - {name: nama, type: data, label: {id: Nama}}
  - {name: pelanggan, type: link, to: pelanggan, label: {id: Pelanggan}}
permissions:
  - {role: staf, read: true, if: "nama == 'publik'"}
`,
	"models/rahasia.rk": `name: rahasia
label: {id: Rahasia}
naming: RHS-{####}
fields:
  - {name: pelanggan, type: link, to: pelanggan, label: {id: Pelanggan}}
permissions:
  - {role: staf, read: true}
`,
}

type relEnv struct {
	t     *testing.T
	e     *Engine
	ctx   context.Context
	owner Actor
	kasir Actor // OUT-01 only
	staf  Actor
}

func relSetup(t *testing.T) *relEnv { return relSetupWith(t, nil) }

// relSetupWith is relSetup with extra files in the app (a flow).
func relSetupWith(t *testing.T, extra map[string]string) *relEnv {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "apps", "toko")
	files := map[string]string{}
	for k, v := range relApps {
		files[k] = v
	}
	for k, v := range extra {
		files[k] = v
	}
	for p, body := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	url := testdb.New(t)
	ctx := context.Background()
	reg, rep := meta.Validate(filepath.Dir(dir), "", nil, schema.Embedded())
	if rep.Errors() > 0 {
		t.Fatalf("metadata errors: %v", rep.All())
	}
	db, err := pg.NewPool(ctx, url, 8)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := store.Migrate(ctx, db, reg, false, "test"); err != nil {
		t.Fatal(err)
	}
	e := New(db, reg)
	e.Now = FixedNow
	r := &relEnv{t: t, e: e, ctx: WithSource(ctx, Source{Via: "api"}),
		owner: Actor{Org: "toko", ID: "pemilik@toko.test", Roles: []string{"owner"}, Human: true},
		kasir: Actor{Org: "toko", ID: "kasir@toko.test", Roles: []string{"kasir"}, Outlets: []string{"OUT-01"}, Human: true},
		staf:  Actor{Org: "toko", ID: "staf@toko.test", Roles: []string{"staf"}, Human: true}}
	r.create(r.owner, "outlet", map[string]any{"nama": "Satu"})
	r.create(r.owner, "outlet", map[string]any{"nama": "Dua"})
	return r
}

func (r *relEnv) create(a Actor, model string, in map[string]any) string {
	r.t.Helper()
	res, err := r.e.Create(r.ctx, a, model, in)
	if err != nil {
		r.t.Fatalf("create %s: %v", model, err)
	}
	return str(res.Record["name"])
}

func (r *relEnv) exists(model, name string) bool {
	r.t.Helper()
	ok, err := store.Exists(r.ctx, r.e.DB, "toko", model, name)
	if err != nil {
		r.t.Fatal(err)
	}
	return ok
}

func linked(t *testing.T, err error) *LinkedError {
	t.Helper()
	var le *LinkedError
	if !errors.As(err, &le) {
		t.Fatalf("want a linked refusal, got %v", err)
	}
	return le
}

func blocker(le *LinkedError, model, reason string) *LinkGroup {
	for i := range le.Blockers {
		if le.Blockers[i].Model == model && le.Blockers[i].Reason == reason {
			return &le.Blockers[i]
		}
	}
	return nil
}

// restrict (the default): every live referrer blocks, the other outlet's too; the kasir is told only the count they
// can see and that others exist, never how many or where. Cancelled documents do not block.
func TestOnDeleteRestrictCountsHiddenWithoutTelling(t *testing.T) {
	r := relSetup(t)
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	r.create(r.owner, "faktur", map[string]any{"pelanggan": p, "outlet": "OUT-01"})
	r.create(r.owner, "faktur", map[string]any{"pelanggan": p, "outlet": "OUT-02"})
	r.create(r.owner, "faktur", map[string]any{"pelanggan": p, "outlet": "OUT-02"})

	le := linked(t, r.e.Delete(r.ctx, r.kasir, "pelanggan", p))
	g := blocker(le, "faktur", "linked")
	if g == nil || g.Count != 1 || !le.Hidden || g.Filter != "pelanggan == '"+p+"'" || g.Record != p {
		t.Fatalf("kasir refusal = %+v", le)
	}
	if strings.Contains(le.Msg, "2") || strings.Contains(le.Msg, "OUT-02") {
		t.Fatalf("the refusal tells how many or where the hidden records are: %q", le.Msg)
	}
	le = linked(t, r.e.Delete(r.ctx, r.owner, "pelanggan", p))
	if g := blocker(le, "faktur", "linked"); g == nil || g.Count != 3 || le.Hidden {
		t.Fatalf("owner refusal = %+v", le)
	}
	if !r.exists("pelanggan", p) {
		t.Fatal("a refused delete removed the record")
	}

	// cancelled documents are history: they never block
	q := r.create(r.owner, "pelanggan", map[string]any{"nama": "Pak Budi"})
	f := r.create(r.owner, "faktur", map[string]any{"pelanggan": q, "outlet": "OUT-01"})
	res, err := r.e.Submit(r.ctx, r.owner, "faktur", f, false)
	if err != nil {
		t.Fatal(err)
	}
	f = str(res.Record["name"])
	if le := linked(t, r.e.Delete(r.ctx, r.owner, "pelanggan", q)); blocker(le, "faktur", "linked").Count != 1 {
		t.Fatalf("a submitted document blocks: %+v", le)
	}
	if _, err := r.e.Cancel(r.ctx, r.owner, "faktur", f); err != nil {
		t.Fatal(err)
	}
	if err := r.e.Delete(r.ctx, r.owner, "pelanggan", q); err != nil {
		t.Fatalf("a cancelled document blocked: %v", err)
	}
}

// A referrer on a model the caller cannot read, or through a field hidden from them, is hidden: it blocks, as a flag.
func TestOnDeleteRestrictUnreadableModel(t *testing.T) {
	r := relSetup(t)
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	r.create(r.owner, "rahasia", map[string]any{"pelanggan": p})
	le := linked(t, r.e.Delete(r.ctx, r.kasir, "pelanggan", p))
	if len(le.Blockers) != 0 || !le.Hidden || !strings.Contains(le.Msg, "tidak bisa kamu lihat") {
		t.Fatalf("refusal = %+v", le)
	}
}

// cascade: the addresses go with the customer, each into Sampah tied to it; restoring the customer brings them back,
// an address alone cannot come back while the customer is in Sampah, and purging the customer purges them.
func TestOnDeleteCascadeRoundTrip(t *testing.T) {
	r := relSetup(t)
	p := r.create(r.kasir, "pelanggan", map[string]any{"nama": "Bu Sari"})
	a1 := r.create(r.kasir, "alamat", map[string]any{"pelanggan": p, "outlet": "OUT-01", "jalan": "Jl. Satu"})
	a2 := r.create(r.kasir, "alamat", map[string]any{"pelanggan": p, "outlet": "OUT-01", "jalan": "Jl. Dua"})
	other := r.create(r.kasir, "pelanggan", map[string]any{"nama": "Lain"})
	keep := r.create(r.kasir, "alamat", map[string]any{"pelanggan": other, "outlet": "OUT-01"})

	if err := r.e.Delete(r.ctx, r.kasir, "pelanggan", p); err != nil {
		t.Fatal(err)
	}
	if r.exists("alamat", a1) || r.exists("alamat", a2) || !r.exists("alamat", keep) {
		t.Fatal("cascade deleted the wrong addresses")
	}
	puid := trashUID(t, r.e, r.kasir, "pelanggan", p)
	auid := trashUID(t, r.e, r.kasir, "alamat", a1)
	page, err := r.e.TrashList(r.ctx, r.kasir, TrashQuery{Model: "alamat"})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range page.Data {
		if it.CascadeOf == nil || it.CascadeOf.UID != puid || it.CascadeOf.Name != p || it.CanRestore {
			t.Fatalf("a cascaded entry is not tied to its customer: %+v", it)
		}
	}
	root, err := r.e.TrashGet(r.ctx, r.kasir, "pelanggan", puid)
	if err != nil || len(root.Cascaded) != 2 || root.CascadedHidden {
		t.Fatalf("root entry = %+v, %v", root, err)
	}
	if _, err := r.e.Restore(r.ctx, r.kasir, "alamat", auid); statusCode(err) != "restore_with_parent" || !strings.Contains(err.Error(), p) {
		t.Fatalf("restoring a tied entry alone = %v", err)
	}
	if _, err := r.e.Restore(r.ctx, r.kasir, "pelanggan", puid); err != nil {
		t.Fatal(err)
	}
	if !r.exists("pelanggan", p) || !r.exists("alamat", a1) || !r.exists("alamat", a2) {
		t.Fatal("restoring the customer did not bring its addresses back")
	}
	if trashCount(t, r.e, "alamat", a1) != 0 {
		t.Fatal("a restored address stayed in Sampah")
	}

	// purge takes the tied entries along
	if err := r.e.Delete(r.ctx, r.owner, "pelanggan", p); err != nil {
		t.Fatal(err)
	}
	puid = trashUID(t, r.e, r.owner, "pelanggan", p)
	if _, err := r.e.PurgeTrash(r.ctx, r.owner, "pelanggan", puid); err != nil {
		t.Fatal(err)
	}
	if trashCount(t, r.e, "alamat", a1)+trashCount(t, r.e, "alamat", a2) != 0 {
		t.Fatal("purging the customer left its addresses in Sampah")
	}
}

// cascade never deletes a record the caller cannot see (another outlet's address) nor one they may not delete.
func TestOnDeleteCascadeRefusesHiddenAndDenied(t *testing.T) {
	r := relSetup(t)
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	mine := r.create(r.owner, "alamat", map[string]any{"pelanggan": p, "outlet": "OUT-01"})
	theirs := r.create(r.owner, "alamat", map[string]any{"pelanggan": p, "outlet": "OUT-02"})
	le := linked(t, r.e.Delete(r.ctx, r.kasir, "pelanggan", p))
	if !le.Hidden || len(le.Blockers) != 0 {
		t.Fatalf("kasir refusal = %+v", le)
	}
	if !r.exists("pelanggan", p) || !r.exists("alamat", mine) || !r.exists("alamat", theirs) {
		t.Fatal("a refused cascade deleted something")
	}
	// staf reads addresses but may not delete them
	le = linked(t, r.e.Delete(r.ctx, r.staf, "pelanggan", p))
	if g := blocker(le, "alamat", "denied"); g == nil || g.Count != 2 || le.Hidden {
		t.Fatalf("staf refusal = %+v", le)
	}
}

// cascade is bounded: at most cascadeMaxRecords records and cascadeMaxDepth levels; a loop of links ends.
func TestOnDeleteCascadeBounds(t *testing.T) {
	r := relSetup(t)
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Banyak"})
	for i := 0; i < 3; i++ {
		r.create(r.owner, "alamat", map[string]any{"pelanggan": p, "outlet": "OUT-01"})
	}
	old := cascadeMaxRecords
	cascadeMaxRecords = 2
	err := r.e.Delete(r.ctx, r.owner, "pelanggan", p)
	cascadeMaxRecords = old
	if statusCode(err) != "cascade_too_large" || !r.exists("pelanggan", p) {
		t.Fatalf("over the record bound = %v", err)
	}
	if err := r.e.Delete(r.ctx, r.owner, "pelanggan", p); err != nil {
		t.Fatal(err)
	}

	// a chain of units five deep: deleting the top goes past three levels; the third level from the bottom fits
	chain := []string{r.create(r.owner, "unit", map[string]any{})}
	for i := 0; i < 4; i++ {
		chain = append(chain, r.create(r.owner, "unit", map[string]any{"induk": chain[len(chain)-1]}))
	}
	if err := r.e.Delete(r.ctx, r.owner, "unit", chain[0]); statusCode(err) != "cascade_too_large" {
		t.Fatalf("over the depth bound = %v", err)
	}
	if err := r.e.Delete(r.ctx, r.owner, "unit", chain[1]); err != nil {
		t.Fatalf("three levels: %v", err)
	}
	for _, u := range chain[1:] {
		if r.exists("unit", u) {
			t.Fatalf("%s survived its parent's delete", u)
		}
	}
	// a loop: a unit that is its own grandparent
	u1 := r.create(r.owner, "unit", map[string]any{})
	u2 := r.create(r.owner, "unit", map[string]any{"induk": u1})
	if _, err := r.e.Update(r.ctx, r.owner, "unit", u1, map[string]any{"induk": u2}); err != nil {
		t.Fatal(err)
	}
	if err := r.e.Delete(r.ctx, r.owner, "unit", u1); err != nil || r.exists("unit", u2) {
		t.Fatalf("a loop of cascades: %v", err)
	}
}

// set_null empties the link on the record and in child rows, writes a version for each changed record, and is not
// undone by a restore. A submitted document blocks; a draft is emptied.
func TestOnDeleteSetNull(t *testing.T) {
	r := relSetup(t)
	p := r.create(r.kasir, "pelanggan", map[string]any{"nama": "Bu Sari"})
	other := r.create(r.kasir, "pelanggan", map[string]any{"nama": "Lain"})
	c := r.create(r.kasir, "catatan", map[string]any{"pelanggan": p, "outlet": "OUT-01",
		"baris": []any{map[string]any{"pelanggan": p, "isi": "a"}, map[string]any{"pelanggan": other, "isi": "b"}}})
	draft := r.create(r.kasir, "pesanan", map[string]any{"pelanggan": p, "outlet": "OUT-01"})

	if err := r.e.Delete(r.ctx, r.kasir, "pelanggan", p); err != nil {
		t.Fatal(err)
	}
	got, err := r.e.Get(r.ctx, r.owner, "catatan", c)
	if err != nil {
		t.Fatal(err)
	}
	rr := rows(got["baris"])
	if str(got["pelanggan"]) != "" || len(rr) != 2 || str(rr[0]["pelanggan"]) != "" || str(rr[1]["pelanggan"]) != other {
		t.Fatalf("set_null left %v / rows %v", got["pelanggan"], rr)
	}
	if d, _ := r.e.Get(r.ctx, r.owner, "pesanan", draft); str(d["pelanggan"]) != "" {
		t.Fatalf("a draft kept the link: %v", d)
	}
	vs := historyPage(t, r.e, r.owner, "catatan", c)
	if len(vs) < 2 || vs[0].Op != "updated" || vs[0].Actor != r.kasir.ID {
		t.Fatalf("no version for the emptied link: %+v", vs)
	}
	uid := trashUID(t, r.e, r.owner, "pelanggan", p)
	if _, err := r.e.Restore(r.ctx, r.owner, "pelanggan", uid); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.e.Get(r.ctx, r.owner, "catatan", c); str(got["pelanggan"]) != "" {
		t.Fatal("a restore re-linked an emptied field")
	}

	// a submitted document is immutable: it blocks
	q := r.create(r.owner, "pelanggan", map[string]any{"nama": "Pak Budi"})
	s := r.create(r.owner, "pesanan", map[string]any{"pelanggan": q, "outlet": "OUT-01"})
	if _, err := r.e.Submit(r.ctx, r.owner, "pesanan", s, false); err != nil {
		t.Fatal(err)
	}
	le := linked(t, r.e.Delete(r.ctx, r.owner, "pelanggan", q))
	if g := blocker(le, "pesanan", "submitted"); g == nil || g.Count != 1 {
		t.Fatalf("submitted refusal = %+v", le)
	}
	// another outlet's note: hidden from the kasir, so the delete is refused rather than editing it unseen
	z := r.create(r.owner, "pelanggan", map[string]any{"nama": "Zaki"})
	n := r.create(r.owner, "catatan", map[string]any{"pelanggan": z, "outlet": "OUT-02"})
	if le := linked(t, r.e.Delete(r.ctx, r.kasir, "pelanggan", z)); !le.Hidden {
		t.Fatalf("hidden set_null referrer = %+v", le)
	}
	if got, _ := r.e.Get(r.ctx, r.owner, "catatan", n); str(got["pelanggan"]) != z {
		t.Fatal("a refused delete emptied a link")
	}
}

// GET links: per model and field, what the caller can see; another outlet's records are not counted, a model the
// caller cannot read gives no group.
func TestLinksCountsWhatTheCallerSees(t *testing.T) {
	r := relSetup(t)
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	r.create(r.owner, "faktur", map[string]any{"pelanggan": p, "outlet": "OUT-01"})
	r.create(r.owner, "faktur", map[string]any{"pelanggan": p, "outlet": "OUT-02"})
	r.create(r.owner, "catatan", map[string]any{"outlet": "OUT-01", "baris": []any{map[string]any{"pelanggan": p}, map[string]any{"pelanggan": p}}})
	r.create(r.owner, "rahasia", map[string]any{"pelanggan": p})
	count := func(gs []LinkGroup, model, field string) int {
		for _, g := range gs {
			if g.Model == model && g.Field == field {
				return g.Count
			}
		}
		return -1
	}
	gs, err := r.e.Links(r.ctx, r.kasir, "pelanggan", p)
	if err != nil {
		t.Fatal(err)
	}
	if count(gs, "faktur", "pelanggan") != 1 || count(gs, "catatan", "baris.pelanggan") != 1 || count(gs, "rahasia", "pelanggan") != -1 {
		t.Fatalf("kasir links = %+v", gs)
	}
	for _, g := range gs {
		if g.Field == "baris.pelanggan" && (g.Filter != "baris.exists(r, r.pelanggan == '"+p+"')" || g.OnDelete != "set_null") {
			t.Fatalf("row group = %+v", g)
		}
	}
	gs, err = r.e.Links(r.ctx, r.owner, "pelanggan", p)
	if err != nil {
		t.Fatal(err)
	}
	if count(gs, "faktur", "pelanggan") != 2 || count(gs, "rahasia", "pelanggan") != 1 {
		t.Fatalf("owner links = %+v", gs)
	}
	// the filter opens exactly those records in the list
	list, _, err := r.e.List(r.ctx, r.kasir, "catatan", ListOpts{Filter: "baris.exists(r, r.pelanggan == '" + p + "')"})
	if err != nil || len(list) != 1 {
		t.Fatalf("filtered list = %v, %v", list, err)
	}
	if _, err := r.e.Links(r.ctx, r.kasir, "faktur", "FKT-NOPE"); !IsNotFound(err) {
		t.Fatalf("links of a missing record = %v", err)
	}
}

// Concurrency (contract 0106 §6): a save that linked the customer holds it for key share; the delete waits for it and
// then sees the link. An edit of the customer does not wait for that save.
func TestOnDeleteWaitsForALinkingSave(t *testing.T) {
	r := relSetup(t)
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	f := r.create(r.owner, "faktur", map[string]any{"outlet": "OUT-01"})

	tx, err := r.e.DB.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(r.ctx)
	if ok, err := store.LockForKey(r.ctx, tx, "toko", "pelanggan", p); err != nil || !ok {
		t.Fatalf("key share: %v %v", ok, err)
	}
	if _, err := tx.Exec(r.ctx, "update r_faktur set pelanggan = $1 where org_id = 'toko' and name = $2", p, f); err != nil {
		t.Fatal(err)
	}

	edited := make(chan error, 1)
	go func() {
		_, err := r.e.Update(r.ctx, r.owner, "pelanggan", p, map[string]any{"nama": "Bu Sari W."})
		edited <- err
	}()
	select {
	case err := <-edited:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an edit of the customer waited for a save linking it")
	}

	done := make(chan error, 1)
	go func() { done <- r.e.Delete(r.ctx, r.owner, "pelanggan", p) }()
	select {
	case err := <-done:
		t.Fatalf("the delete did not wait for the linking save: %v", err)
	case <-time.After(400 * time.Millisecond):
	}
	if err := tx.Commit(r.ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if le := linked(t, err); blocker(le, "faktur", "linked").Count != 1 {
			t.Fatalf("refusal = %+v", le)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the delete never finished")
	}
	if !r.exists("pelanggan", p) {
		t.Fatal("the customer was deleted under a committed link")
	}
}

// H1: a save that links a cascaded address while the delete runs holds it for key share; the delete takes the address
// for update before planning its referrers, so it waits, sees the shipment and refuses instead of leaving it dangling.
func TestOnDeleteCascadedRecordWaitsForALinkingSave(t *testing.T) {
	r := relSetup(t)
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	a := r.create(r.owner, "alamat", map[string]any{"pelanggan": p, "outlet": "OUT-01"})
	k := r.create(r.owner, "kiriman", map[string]any{})
	tx, err := r.e.DB.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(r.ctx)
	if ok, err := store.LockForKey(r.ctx, tx, "toko", "alamat", a); err != nil || !ok {
		t.Fatalf("key share: %v %v", ok, err)
	}
	if _, err := tx.Exec(r.ctx, "update r_kiriman set alamat = $1 where org_id = 'toko' and name = $2", a, k); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- r.e.Delete(r.ctx, r.owner, "pelanggan", p) }()
	select {
	case err := <-done:
		t.Fatalf("the delete did not wait for the save linking the cascaded address: %v", err)
	case <-time.After(400 * time.Millisecond):
	}
	if err := tx.Commit(r.ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		le := linked(t, err)
		if g := blocker(le, "kiriman", "linked"); g == nil || g.Count != 1 || g.Record != a {
			t.Fatalf("refusal = %+v", le)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the delete never finished")
	}
	if !r.exists("pelanggan", p) || !r.exists("alamat", a) {
		t.Fatal("a record was deleted under a committed link")
	}
}

// H2: <model>.deleted flows of cascaded records run once every record is gone, so a flow that links the customer being
// deleted fails link_not_found and rolls the delete back instead of leaving a dangling link.
func TestOnDeleteFlowsRunAfterEveryDelete(t *testing.T) {
	r := relSetupWith(t, map[string]string{"flows/alamat_dihapus.rk": `name: alamat_dihapus
label: {id: Alamat dihapus}
on: alamat.deleted
steps:
  - create: catatan
    set:
      pelanggan: event.pelanggan
`})
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	r.create(r.owner, "alamat", map[string]any{"pelanggan": p, "outlet": "OUT-01"})
	err := r.e.Delete(r.ctx, r.owner, "pelanggan", p)
	if le := linked(t, err); !le.Hidden || len(le.Blockers) != 0 || strings.Contains(le.Msg, p) {
		t.Fatalf("a flow re-linking the deleted customer = %+v, want 409 linked naming nothing", le)
	}
	if !r.exists("pelanggan", p) {
		t.Fatal("the delete was not rolled back")
	}
	res, err := r.e.DB.Query(r.ctx, "select count(*) from r_catatan where org_id = 'toko' and pelanggan = $1", p)
	if err != nil || toInt(res.Rows[0][0]) != 0 {
		t.Fatalf("the flow's record survived: %v %v", res, err)
	}
}

// M1 and L1: with a conditional read grant, records that fail its if: are never a group, not even "0+"; they are the
// hidden flag. The request's load budget bounds the work and what it leaves unevaluated counts as hidden.
func TestOnDeleteConditionalGrantHidesUnseen(t *testing.T) {
	r := relSetup(t)
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	for i := 0; i < 3; i++ {
		r.create(r.owner, "memo", map[string]any{"nama": "rahasia", "pelanggan": p})
	}
	oldCap, oldBudget := linkEvalCap, linkLoadBudget
	defer func() { linkEvalCap, linkLoadBudget = oldCap, oldBudget }()
	linkEvalCap = 2
	gs, err := r.e.Links(r.ctx, r.staf, "pelanggan", p)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range gs {
		if g.Model == "memo" {
			t.Fatalf("a group of records the staf cannot read: %+v", g)
		}
	}
	le := linked(t, r.e.Delete(r.ctx, r.staf, "pelanggan", p))
	if blocker(le, "memo", "linked") != nil || !le.Hidden || strings.Contains(le.Msg, "0+") {
		t.Fatalf("refusal = %+v", le)
	}
	// two public memos: counted; with the cap at 2 and a secret one unevaluated, the rest is hidden
	r2 := r.create(r.owner, "pelanggan", map[string]any{"nama": "Pak Budi"})
	r.create(r.owner, "memo", map[string]any{"nama": "publik", "pelanggan": r2})
	r.create(r.owner, "memo", map[string]any{"nama": "publik", "pelanggan": r2})
	r.create(r.owner, "memo", map[string]any{"nama": "rahasia", "pelanggan": r2})
	gs, _ = r.e.Links(r.ctx, r.staf, "pelanggan", r2)
	if len(gs) != 1 || gs[0].Count != 2 || !gs[0].More {
		t.Fatalf("links with the cap = %+v", gs)
	}
	le = linked(t, r.e.Delete(r.ctx, r.staf, "pelanggan", r2))
	if g := blocker(le, "memo", "linked"); g == nil || g.Count != 2 || !le.Hidden {
		t.Fatalf("refusal with the cap = %+v", le)
	}
	linkLoadBudget = 1
	gs, _ = r.e.Links(r.ctx, r.staf, "pelanggan", r2)
	if len(gs) != 1 || gs[0].Count > 1 {
		t.Fatalf("links over the budget = %+v", gs)
	}
	if le := linked(t, r.e.Delete(r.ctx, r.staf, "pelanggan", r2)); !le.Hidden {
		t.Fatalf("refusal over the budget = %+v", le)
	}
}

// M2: set_null never empties a set_once field (the next edit could point it elsewhere); the engine restricts.
func TestOnDeleteSetNullNeverOnSetOnce(t *testing.T) {
	m := &meta.Model{Name: "kontrak"}
	f := &meta.Field{Name: "pelanggan", Type: "link", To: "pelanggan", SetOnce: true, Raw: map[string]any{"on_delete": "set_null", "set_once": true}}
	if got := effMode(store.LinkRef{Model: m, Field: f}); got != "restrict" {
		t.Fatalf("set_null on a set_once field = %s, want restrict", got)
	}
	f.SetOnce = false
	if got := effMode(store.LinkRef{Model: m, Field: f}); got != "set_null" {
		t.Fatalf("set_null = %s", got)
	}
}

// M3: a delete takes no advisory lock per referrer (row locks only), and a lock it waits for too long fails it with
// 409 busy instead of holding the pool.
func TestOnDeleteLocksRowsAndTimesOut(t *testing.T) {
	r := relSetup(t)
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	var last string
	for i := 0; i < 3; i++ {
		last = r.create(r.owner, "alamat", map[string]any{"pelanggan": p, "outlet": "OUT-01"})
	}
	old := deleteLockTimeout
	defer func() { deleteLockTimeout = old }()
	deleteLockTimeout = "3s"
	tx, err := r.e.DB.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(r.ctx)
	if _, err := tx.Exec(r.ctx, "select 1 from r_alamat where org_id = 'toko' and name = $1 for update", last); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- r.e.Delete(r.ctx, r.owner, "pelanggan", p) }()
	time.Sleep(500 * time.Millisecond)
	// pg_locks is cluster-wide: count only this test database's advisory locks (other packages run alongside)
	res, err := r.e.DB.Query(r.ctx, "select count(*) from pg_locks where locktype = 'advisory' and granted and database = (select oid from pg_database where datname = current_database())")
	n := int64(-1)
	if err == nil {
		n = toInt(res.Rows[0][0])
	}
	tx.Rollback(r.ctx)
	if err := <-done; err != nil {
		t.Fatalf("delete after the lock was released: %v", err)
	}
	if n < 0 || n > 1 {
		t.Fatalf("the delete held %d advisory locks; want only its record's", n)
	}

	q := r.create(r.owner, "pelanggan", map[string]any{"nama": "Pak Budi"})
	a := r.create(r.owner, "alamat", map[string]any{"pelanggan": q, "outlet": "OUT-01"})
	deleteLockTimeout = "300ms"
	tx2, err := r.e.DB.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx2.Rollback(r.ctx)
	if _, err := tx2.Exec(r.ctx, "select 1 from r_alamat where org_id = 'toko' and name = $1 for update", a); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = r.e.Delete(r.ctx, r.owner, "pelanggan", q)
	if statusCode(err) != "busy" || time.Since(start) > 5*time.Second {
		t.Fatalf("delete behind a held lock = %v after %v, want 409 busy", err, time.Since(start))
	}
}

// L2: a hidden cascade referrer is the hidden flag, never counted toward the bounds, so the refusal is linked + hidden
// rather than cascade_too_large (which would tell how many records the caller cannot see).
func TestOnDeleteHiddenReferrersDoNotHitTheBound(t *testing.T) {
	r := relSetup(t)
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	r.create(r.owner, "alamat", map[string]any{"pelanggan": p, "outlet": "OUT-02"})
	r.create(r.owner, "alamat", map[string]any{"pelanggan": p, "outlet": "OUT-02"})
	old := cascadeMaxRecords
	defer func() { cascadeMaxRecords = old }()
	cascadeMaxRecords = 1
	err := r.e.Delete(r.ctx, r.kasir, "pelanggan", p)
	if le := linked(t, err); !le.Hidden || len(le.Blockers) != 0 {
		t.Fatalf("refusal = %+v", le)
	}
}

// L3: blocker counts cut at the query's limit say so with more.
func TestOnDeleteBlockerCountsMarkTruncation(t *testing.T) {
	r := relSetup(t)
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	for i := 0; i < 3; i++ {
		r.create(r.owner, "alamat", map[string]any{"pelanggan": p, "outlet": "OUT-01"})
	}
	old := cascadeMaxRecords
	defer func() { cascadeMaxRecords = old }()
	cascadeMaxRecords = 1
	le := linked(t, r.e.Delete(r.ctx, r.staf, "pelanggan", p))
	if g := blocker(le, "alamat", "denied"); g == nil || g.Count != 2 || !g.More {
		t.Fatalf("refusal = %+v", le)
	}
}

// L4 and L5: a hook's Find for update does not wait for a save holding the row for key share, and a hook write takes
// its link targets for key share (a missing target is link_not_found).
func TestHookLocksAndLinks(t *testing.T) {
	r := relSetup(t)
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	tx, err := r.e.DB.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(r.ctx)
	if ok, err := store.LockForKey(r.ctx, tx, "toko", "pelanggan", p); err != nil || !ok {
		t.Fatal(err)
	}
	found := make(chan error, 1)
	go func() {
		found <- r.e.run(r.ctx, r.owner, func(o *op) error {
			_, err := store.Find(o.ctx, o.tx, o.registry(), "toko", o.registry().Model("pelanggan"), map[string]any{"name": p}, store.FindOpts{ForUpdate: true})
			return err
		})
	}()
	select {
	case err := <-found:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a hook's Find waited for a save linking the row")
	}
	err = r.e.run(r.ctx, r.owner, func(o *op) error {
		m := o.registry().Model("catatan")
		return o.holdLinks(m, store.Record{"pelanggan": "PLG-NOPE"}, map[string]bool{"pelanggan": true})
	})
	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Errors[0].Code != "link_not_found" {
		t.Fatalf("hook link to a missing record = %v", err)
	}
	if err := r.e.run(r.ctx, r.owner, func(o *op) error {
		return o.holdLinks(o.registry().Model("catatan"), store.Record{"pelanggan": p}, map[string]bool{"pelanggan": true})
	}); err != nil {
		t.Fatal(err)
	}
}

// R1: a cascaded record's <model>.deleted flow runs right after its own row, while its parent still exists, so a flow
// that maintains the parent works during a cascade as it does on its own.
func TestOnDeleteChildFlowUpdatesParent(t *testing.T) {
	r := relSetupWith(t, map[string]string{"flows/alamat_hitung.rk": `name: alamat_hitung
label: {id: Alamat dihapus dicatat di pelanggan}
on: alamat.deleted
steps:
  - {find: pelanggan, where: name == event.pelanggan, as: c}
  - update: c
    set: {keterangan: "'alamat dihapus'"}
`})
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	a := r.create(r.owner, "alamat", map[string]any{"pelanggan": p, "outlet": "OUT-01"})
	q := r.create(r.owner, "pelanggan", map[string]any{"nama": "Pak Budi"})
	b := r.create(r.owner, "alamat", map[string]any{"pelanggan": q, "outlet": "OUT-01"})
	if err := r.e.Delete(r.ctx, r.owner, "alamat", b); err != nil {
		t.Fatalf("an address alone: %v", err)
	}
	if got, _ := r.e.Get(r.ctx, r.owner, "pelanggan", q); str(got["keterangan"]) != "alamat dihapus" {
		t.Fatalf("the flow did not update the customer: %v", got)
	}
	if err := r.e.Delete(r.ctx, r.owner, "pelanggan", p); err != nil {
		t.Fatalf("a cascade whose child flow updates its parent: %v", err)
	}
	if r.exists("pelanggan", p) || r.exists("alamat", a) {
		t.Fatal("the cascade did not delete both")
	}
}

// R2: a Sampah page resolves the roots of its tied entries by size, one payload chunk at a time, so large roots never
// load together.
func TestTrashListBudgetsRootPayloads(t *testing.T) {
	r := relSetup(t)
	big := strings.Repeat("x", 700<<10)
	var names []string
	for i := 0; i < 3; i++ {
		p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Besar", "keterangan": big})
		r.create(r.owner, "alamat", map[string]any{"pelanggan": p, "outlet": "OUT-01"})
		if err := r.e.Delete(r.ctx, r.owner, "pelanggan", p); err != nil {
			t.Fatal(err)
		}
		names = append(names, p)
	}
	var fetches []int64
	trashFetched = func(n int64) { fetches = append(fetches, n) }
	defer func() { trashFetched = nil }()
	page, err := r.e.TrashList(r.ctx, r.owner, TrashQuery{Model: "alamat"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Data) != 3 {
		t.Fatalf("page = %+v", page.Data)
	}
	for _, it := range page.Data {
		if it.CascadeOf == nil || it.CascadeOf.Model != "pelanggan" {
			t.Fatalf("root not resolved: %+v", it)
		}
	}
	roots := 0
	for _, n := range fetches {
		if n > trashChunkBytes {
			t.Fatalf("one fetch held %d bytes of payload (budget %d): %v", n, trashChunkBytes, fetches)
		}
		if n >= 700<<10 {
			roots++
		}
	}
	if roots != 3 {
		t.Fatalf("want each large root fetched on its own: %v", fetches)
	}
	_ = names
}

// R4: a hook write's missing link target in a table row is reported on the row's path, as a save reports it.
func TestHookLinkIssueRowPath(t *testing.T) {
	r := relSetup(t)
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	err := r.e.run(r.ctx, r.owner, func(o *op) error {
		return o.holdLinks(o.registry().Model("catatan"), store.Record{"baris": []any{map[string]any{"pelanggan": p}, map[string]any{"pelanggan": "PLG-NOPE"}}},
			map[string]bool{"baris": true})
	})
	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Errors[0].Field != "baris.1.pelanggan" || ve.Errors[0].Code != "link_not_found" {
		t.Fatalf("row issue = %v", err)
	}
}

// N1: a cascade holds at most cascadeMaxBytes of the records it removes or empties, measured in SQL before they are
// loaded: past it the delete is refused with cascade_too_large and nothing is deleted. Hidden referrers never count
// toward it, so the refusal never tells how large hidden data is.
func TestOnDeleteCascadePayloadCap(t *testing.T) {
	r := relSetup(t)
	big := strings.Repeat("x", 700<<10)
	old := cascadeMaxBytes
	defer func() { cascadeMaxBytes = old }()
	cascadeMaxBytes = 1 << 20
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	a1 := r.create(r.owner, "alamat", map[string]any{"pelanggan": p, "outlet": "OUT-01", "keterangan": big})
	a2 := r.create(r.owner, "alamat", map[string]any{"pelanggan": p, "outlet": "OUT-01", "keterangan": big})
	if err := r.e.Delete(r.ctx, r.owner, "pelanggan", p); statusCode(err) != "cascade_too_large" || !strings.Contains(err.Error(), "MB") {
		t.Fatalf("over the payload cap = %v", err)
	}
	if !r.exists("pelanggan", p) || !r.exists("alamat", a1) || !r.exists("alamat", a2) {
		t.Fatal("a refused cascade deleted something")
	}
	// the kasir sees one small address; two large ones at another outlet are hidden: linked + hidden, not too large
	q := r.create(r.owner, "pelanggan", map[string]any{"nama": "Pak Budi"})
	r.create(r.owner, "alamat", map[string]any{"pelanggan": q, "outlet": "OUT-01"})
	r.create(r.owner, "alamat", map[string]any{"pelanggan": q, "outlet": "OUT-02", "keterangan": big})
	r.create(r.owner, "alamat", map[string]any{"pelanggan": q, "outlet": "OUT-02", "keterangan": big})
	err := r.e.Delete(r.ctx, r.kasir, "pelanggan", q)
	if le := linked(t, err); !le.Hidden || len(le.Blockers) != 0 || strings.Contains(le.Msg, "MB") {
		t.Fatalf("hidden large referrers = %+v", le)
	}
	// within the cap the cascade goes through
	cascadeMaxBytes = 4 << 20
	if err := r.e.Delete(r.ctx, r.owner, "pelanggan", p); err != nil {
		t.Fatalf("within the cap: %v", err)
	}
}

// N1: restoring a cascade reads its tied entries' payloads in chunks of at most trashChunkBytes, never all at once.
func TestRestoreCascadeChunked(t *testing.T) {
	r := relSetup(t)
	big := strings.Repeat("x", 700<<10)
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	var addrs []string
	for i := 0; i < 3; i++ {
		addrs = append(addrs, r.create(r.owner, "alamat", map[string]any{"pelanggan": p, "outlet": "OUT-01", "keterangan": big}))
	}
	if err := r.e.Delete(r.ctx, r.owner, "pelanggan", p); err != nil {
		t.Fatal(err)
	}
	uid := trashUID(t, r.e, r.owner, "pelanggan", p)
	var fetches []int64
	trashFetched = func(n int64) { fetches = append(fetches, n) }
	defer func() { trashFetched = nil }()
	if _, err := r.e.Restore(r.ctx, r.owner, "pelanggan", uid); err != nil {
		t.Fatal(err)
	}
	trashFetched = nil
	large := 0
	for _, n := range fetches {
		if n > trashChunkBytes {
			t.Fatalf("one fetch held %d bytes (budget %d): %v", n, trashChunkBytes, fetches)
		}
		if n >= 700<<10 {
			large++
		}
	}
	if large != 3 {
		t.Fatalf("want each large entry fetched on its own: %v", fetches)
	}
	for _, a := range addrs {
		if !r.exists("alamat", a) {
			t.Fatalf("%s not restored", a)
		}
	}
}

// N2: the last check is one presence query per link over all removed names, table-row links included; a flow that
// re-links the root through a row is refused as well.
func TestOnDeleteFinalCheckBatched(t *testing.T) {
	r := relSetupWith(t, map[string]string{"flows/alamat_baris.rk": `name: alamat_baris
label: {id: Alamat dihapus dicatat di baris}
on: alamat.deleted
steps:
  - create: catatan
    set:
      baris: "[{'pelanggan': event.pelanggan, 'isi': 'alamat dihapus'}]"
`})
	p := r.create(r.owner, "pelanggan", map[string]any{"nama": "Bu Sari"})
	q := r.create(r.owner, "pelanggan", map[string]any{"nama": "Pak Budi"})
	r.create(r.owner, "catatan", map[string]any{"baris": []any{map[string]any{"pelanggan": q}}})
	reg := r.e.Reg()
	var row, field store.LinkRef
	for _, ref := range store.LinkRefs(reg, "pelanggan") {
		if ref.Model.Name == "catatan" && ref.Table != nil {
			row = ref
		}
		if ref.Model.Name == "catatan" && ref.Table == nil {
			field = ref
		}
	}
	for _, c := range []struct {
		ref   store.LinkRef
		names []string
		want  bool
	}{{row, []string{p, q}, true}, {row, []string{p}, false}, {field, []string{p, q}, false}, {row, nil, false}} {
		got, err := store.AnyLinks(r.ctx, r.e.DB, "toko", c.ref, c.names, store.LinkQuery{Live: true})
		if err != nil || got != c.want {
			t.Fatalf("AnyLinks(%s, %v) = %v, %v; want %v", c.ref.Path(), c.names, got, err, c.want)
		}
	}
	r.create(r.owner, "alamat", map[string]any{"pelanggan": p, "outlet": "OUT-01"})
	if le := linked(t, r.e.Delete(r.ctx, r.owner, "pelanggan", p)); !le.Hidden || len(le.Blockers) != 0 {
		t.Fatalf("a row re-link = %+v", le)
	}
	if !r.exists("pelanggan", p) {
		t.Fatal("not rolled back")
	}
}
