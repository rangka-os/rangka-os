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

func relSetup(t *testing.T) *relEnv {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "apps", "toko")
	for p, body := range relApps {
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
