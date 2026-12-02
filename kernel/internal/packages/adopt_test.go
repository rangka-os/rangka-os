package packages_test

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/packages"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Contract 0004 §10: rangka install --adopt moves a directory copy whose tree equals an official version into the
// lock and deletes the copy in the same change set; an edited copy stays a directory unit and its edits are listed.

// copyUnit writes files as the directory unit root/name.
func (e *env) copyUnit(root, name string, files map[string]string) string {
	e.t.Helper()
	dir := filepath.Join(root, name)
	for rel, body := range files {
		write(e.t, filepath.Join(dir, rel), body)
	}
	return dir
}

// publish adds name@version with files to the catalogue and refreshes the cached index.
func (e *env) publish(files map[string]string) {
	e.t.Helper()
	src := e.t.TempDir()
	for rel, body := range files {
		write(e.t, filepath.Join(src, rel), body)
	}
	e.cat.Add(src, nil)
	e.cat.Index.Serial++
	e.cat.Publish()
	if _, err := e.cat.Sources(e.cache).Refresh(e.ctx); err != nil {
		e.t.Fatal(err)
	}
}

// selectModules writes config.rk selecting mods (name → range) and reloads.
func (e *env) selectModules(mods map[string]string) {
	e.t.Helper()
	cfg := baseCfg + "modules: {"
	for i, n := range sortedNames(mods) {
		if i > 0 {
			cfg += ", "
		}
		cfg += n + ": '" + mods[n] + "'"
	}
	write(e.t, filepath.Join(e.site, "config.rk"), cfg+"}\n")
	e.lenientReload()
}

func (e *env) adopt() (*packages.AdoptReport, *changeset.ChangeSet) {
	e.t.Helper()
	rep, cs, err := e.planner.Adopt(e.ctx, owner)
	if err != nil {
		e.t.Fatalf("adopt: %v", err)
	}
	return rep, cs
}

func (e *env) approveApply(id string) {
	e.t.Helper()
	if _, err := e.svc.Approve(e.ctx, owner, id, ""); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.svc.Apply(e.ctx, owner, id); err != nil {
		e.t.Fatal(err)
	}
}

func opPaths(cs *changeset.ChangeSet, op string) []string {
	var out []string
	for _, o := range cs.Ops {
		if o.Op == op {
			out = append(out, o.Path)
		}
	}
	sort.Strings(out)
	return out
}

func TestAdoptCleanCopy(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	e.cat.Bundle()
	dir := e.copyUnit(e.modules, "contacts", unitFiles("contacts", "1.0.0"))
	e.selectModules(map[string]string{"contacts": "^1.0"})
	if a := e.cur.Load().App["contacts"]; a == nil || a.Source != "directory" {
		t.Fatalf("contacts before adopt: %+v", a)
	}
	cfgBefore, _ := os.ReadFile(filepath.Join(e.site, "config.rk"))
	// a row in contact: deleting the copy's model file does not hide it, because the package defines contact
	reg := e.cur.Load()
	if err := store.Insert(pg.WithOrg(e.ctx, owner.Org), e.db, reg, owner.Org, reg.Models["contact"], store.Record{"name": "C-1", "title": "Bu Sari"}); err != nil {
		t.Fatal(err)
	}

	rep, cs := e.adopt()
	if len(rep.Adopted) != 1 || rep.Adopted[0].Name != "contacts" || rep.Adopted[0].Version != "1.0.0" || rep.Adopted[0].Kind != "module" ||
		rep.Adopted[0].Tree != e.ensure("contacts", "1.0.0").Tree || len(rep.Edited) != 0 {
		t.Fatalf("report: %+v", rep)
	}
	if cs == nil || cs.Source != "package" || cs.Status != "previewed" || cs.Risk != "high" {
		t.Fatalf("change set: %+v", cs)
	}
	l, op := lockOf(t, cs)
	if op.Op != "create" || l.Units["contacts"].Version != "1.0.0" || l.Units["contacts"].Source != pkg.SourceBundled {
		t.Fatalf("lock op %s units %+v", op.Op, l.Units)
	}
	if got := opPaths(cs, "delete"); strings.Join(got, ",") != "modules/contacts/models/contact.rk,modules/contacts/module.rk" {
		t.Fatalf("delete ops: %v", got)
	}
	for _, o := range cs.Ops {
		if o.Op == "delete" && o.Base == "" {
			t.Fatalf("delete %s carries no base", o.Path)
		}
		if o.Path == "config.rk" {
			t.Fatalf("adopt touched config.rk: %+v", o)
		}
	}
	if !cs.Preview.Reversible || cs.Preview.Affected["contact"] != 1 {
		t.Fatalf("adopt marked irreversible: %v", cs.Preview.Notes)
	}

	e.approveApply(cs.ID)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the copy %s is still there (%v)", dir, err)
	}
	if a := e.cur.Load().App["contacts"]; a == nil || a.Source != "bundled" {
		t.Fatalf("contacts after adopt: %+v", a)
	}
	cfgAfter, _ := os.ReadFile(filepath.Join(e.site, "config.rk"))
	if string(cfgAfter) != string(cfgBefore) {
		t.Fatalf("config.rk changed:\n%s\n---\n%s", cfgBefore, cfgAfter)
	}
	// nothing left to adopt
	if rep, cs := e.adopt(); cs != nil || len(rep.Adopted)+len(rep.Edited) != 0 {
		t.Fatalf("second adopt: %+v %+v", rep, cs)
	}
}

func TestAdoptEditedCopy(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	files := unitFiles("contacts", "1.0.0")
	files["models/contact.rk"] = strings.Replace(files["models/contact.rk"], "label: {id: Judul}", "label: {id: Nama}", 1)
	files["models/contact.rk"] += "  - {name: email, type: data, label: {id: Surel}}\n"
	files["print/contact.html"] = "<p>{{ title }}</p>\n"
	e.copyUnit(e.modules, "contacts", files)
	e.copyUnit(e.modules, "notes", unitFiles("notes", "1.0.0"))
	e.selectModules(map[string]string{"contacts": "^1.0", "notes": "^1.0"})

	rep, cs := e.adopt()
	if len(rep.Edited) != 1 || rep.Edited[0].Name != "contacts" || rep.Edited[0].Nearest != "1.0.0" {
		t.Fatalf("edited: %+v", rep.Edited)
	}
	byPath := map[string]packages.FileDiff{}
	for _, f := range rep.Edited[0].Files {
		byPath[f.Path] = f
	}
	if len(byPath) != 2 {
		t.Fatalf("file diffs: %+v", rep.Edited[0].Files)
	}
	m := byPath["models/contact.rk"]
	if m.Change != "changed" || !strings.Contains(m.Diff, "-  - {name: title, type: data, label: {id: Judul}}") ||
		!strings.Contains(m.Diff, "+  - {name: title, type: data, label: {id: Nama}}") || !strings.Contains(m.Diff, "+  - {name: email") ||
		!strings.HasPrefix(m.Diff, "--- contacts 1.0.0/models/contact.rk\n+++ modules/contacts/models/contact.rk\n@@ ") {
		t.Fatalf("model diff: %+v", m)
	}
	if !strings.Contains(m.Suggest, "custom/contact.rk") || !strings.Contains(m.Suggest, "labels.title") || !strings.Contains(m.Suggest, "fields.email") {
		t.Fatalf("model suggestion: %q", m.Suggest)
	}
	if p := byPath["print/contact.html"]; p.Change != "added" || !strings.Contains(p.Suggest, "change set manual") {
		t.Fatalf("print file: %+v", p)
	}
	// notes is clean: it alone is adopted; no op touches contacts
	if len(rep.Adopted) != 1 || rep.Adopted[0].Name != "notes" || cs == nil {
		t.Fatalf("adopted: %+v", rep.Adopted)
	}
	for _, o := range cs.Ops {
		if strings.Contains(o.Path, "contacts") {
			t.Fatalf("an op touches the edited copy: %+v", o)
		}
	}
	l, _ := lockOf(t, cs)
	if _, ok := l.Units["contacts"]; ok || l.Units["notes"].Version != "1.0.0" {
		t.Fatalf("lock units: %+v", l.Units)
	}
}

// An edit that no overlay can carry (a field's type) says it needs a change set by hand.
func TestAdoptEditedNeedsHand(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	files := unitFiles("contacts", "1.1.0")
	files["models/contact.rk"] = strings.Replace(files["models/contact.rk"], "{name: phone, type: data", "{name: phone, type: int", 1)
	e.copyUnit(e.modules, "contacts", files)
	e.selectModules(map[string]string{"contacts": "^1.0"})
	rep, cs := e.adopt()
	if cs != nil || len(rep.Edited) != 1 || rep.Edited[0].Nearest != "1.1.0" || len(rep.Edited[0].Files) != 1 {
		t.Fatalf("report %+v cs %v", rep, cs)
	}
	if f := rep.Edited[0].Files[0]; f.Change != "changed" || !strings.Contains(f.Suggest, "change set manual") {
		t.Fatalf("diff: %+v", f)
	}
}

func TestAdoptNothing(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	e.copyUnit(e.modules, "arsip", map[string]string{
		"module.rk":            "name: arsip\nversion: 0.1.0\ntitle: {id: Arsip}\nrequires: {rangka: '>=0.4'}\n",
		"models/arsip_item.rk": "name: arsip_item\nlabel: {id: Arsip}\nfields:\n  - {name: title, type: data, label: {id: Judul}}\n",
	})
	e.selectModules(map[string]string{"arsip": "^0.1"})
	rep, cs := e.adopt()
	if cs != nil || rep == nil || len(rep.Adopted) != 0 || len(rep.Edited) != 0 {
		t.Fatalf("report %+v cs %+v", rep, cs)
	}
}

func TestAdoptNoShadowAfter(t *testing.T) {
	e := newEnv(t, map[string]string{"notes": "1.0.0"}, nil, nil)
	e.copyUnit(e.modules, "pipeline", unitFiles("pipeline", "1.1.0"))
	e.selectModules(map[string]string{"notes": "^1.0", "pipeline": "^1.0"})
	rep, cs := e.adopt()
	if len(rep.Adopted) != 1 || rep.Adopted[0].Version != "1.1.0" || cs == nil {
		t.Fatalf("report %+v", rep)
	}
	if cs.Status != "previewed" || cs.Validation == nil || len(cs.Validation.Errors) != 0 {
		t.Fatalf("status %s validation %+v", cs.Status, cs.Validation)
	}
	for _, it := range append(append([]meta.Item{}, cs.Validation.Errors...), cs.Validation.Warnings...) {
		if it.Code == "package_shadowed" {
			t.Fatalf("package_shadowed in the sandbox: %+v", cs.Validation)
		}
	}
	l, op := lockOf(t, cs)
	if op.Op != "replace" || op.Base != e.liveHash() || l.Units["notes"].Version != "1.0.0" || l.Units["pipeline"].Source != pkg.SourceIndex {
		t.Fatalf("lock op %s units %+v", op.Op, l.Units)
	}
}

// Files a change set cannot delete (README.md, print templates) stay behind, named in the report; the unit file is
// gone, so the package is the one that loads.
func TestAdoptLeftovers(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	files := map[string]string{
		"module.rk":             "name: arsip\nversion: 1.0.0\ntitle: {id: Arsip}\nrequires: {rangka: '>=0.4'}\n",
		"models/arsip_item.rk":  "name: arsip_item\nlabel: {id: Arsip}\nfields:\n  - {name: title, type: data, label: {id: Judul}}\n",
		"README.md":             "# Arsip\n",
		"print/arsip_item.html": "<p>{{ title }}</p>\n",
		"data_steps.rk":         "data_steps: []\n",
	}
	e.publish(files)
	e.copyUnit(e.modules, "arsip", files)
	e.selectModules(map[string]string{"arsip": "^1.0"})
	rep, cs := e.adopt()
	if len(rep.Adopted) != 1 || strings.Join(rep.Adopted[0].Leftovers, ",") != "README.md,data_steps.rk,print/arsip_item.html" {
		t.Fatalf("report: %+v", rep)
	}
	if got := opPaths(cs, "delete"); strings.Join(got, ",") != "modules/arsip/models/arsip_item.rk,modules/arsip/module.rk" {
		t.Fatalf("delete ops: %v", got)
	}
	e.approveApply(cs.ID)
	if a := e.cur.Load().App["arsip"]; a == nil || a.Source != pkg.SourceIndex {
		t.Fatalf("arsip after adopt: %+v", a)
	}
	left, err := e.planner.Leftovers()
	if err != nil || len(left) != 1 || left[0].Unit != "arsip" || strings.Join(left[0].Remove, ",") != "README.md,data_steps.rk,print/arsip_item.html" || len(left[0].Keep) != 0 {
		t.Fatalf("leftovers %+v %v", left, err)
	}
	// a company file beside them is kept
	write(t, filepath.Join(e.modules, "arsip", "NOTES.txt"), "milik kami\n")
	left, _ = e.planner.Leftovers()
	if len(left) != 1 || strings.Join(left[0].Keep, ",") != "NOTES.txt" {
		t.Fatalf("leftovers with a company file: %+v", left)
	}
	if err := packages.RemoveLeftovers(left[0]); err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(filepath.Join(e.modules, "arsip"))
	if len(ents) != 1 || ents[0].Name() != "NOTES.txt" {
		t.Fatalf("after removal: %v", ents)
	}
}

// Leftovers refuses a copy whose unit file is still there: the adopt change set is not applied yet.
func TestLeftoversBeforeApply(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	e.copyUnit(e.modules, "contacts", unitFiles("contacts", "1.0.0"))
	e.selectModules(map[string]string{"contacts": "^1.0"})
	left, err := e.planner.Leftovers()
	if err != nil || len(left) != 0 {
		t.Fatalf("a directory unit not in the lock has no leftovers: %+v %v", left, err)
	}
}

// Request-only: matching uses the cache and the bundle only; an uncached official version is package_not_cached.
func TestAdoptRequestOnly(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	e.copyUnit(e.modules, "contacts", unitFiles("contacts", "1.0.0"))
	e.selectModules(map[string]string{"contacts": "^1.0"})
	e.planner.RequestOnly = true
	before := e.cat.Requests()
	_, _, err := e.planner.Adopt(e.ctx, owner)
	wantRefusal(t, err, 409, pkg.CodeNotCached)
	if n := e.cat.Requests() - before; n != 0 {
		t.Fatalf("request-only adopt made %d request(s)", n)
	}
	e.ensure("contacts", "1.0.0") // now cached (the test's own fetch)
	before = e.cat.Requests()
	rep, cs := e.adopt()
	if len(rep.Adopted) != 1 || cs == nil || cs.Status != "previewed" || e.cat.Requests() != before {
		t.Fatalf("report %+v cs %+v requests %d", rep, cs, e.cat.Requests()-before)
	}
}

// Reverting an applied adopt brings the copy back and drops the unit from the lock: the copy keeps its tables.
func TestAdoptRevert(t *testing.T) {
	e := newEnv(t, map[string]string{"notes": "1.0.0"}, nil, nil)
	dir := e.copyUnit(e.modules, "contacts", unitFiles("contacts", "1.0.0"))
	e.selectModules(map[string]string{"contacts": "^1.0"})
	_, cs := e.adopt()
	e.approveApply(cs.ID)
	if _, err := e.svc.Revert(e.ctx, owner, cs.ID); err != nil {
		t.Fatalf("revert: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "module.rk")); err != nil {
		t.Fatalf("copy not restored: %v", err)
	}
	if a := e.cur.Load().App["contacts"]; a == nil || a.Source != "directory" {
		t.Fatalf("contacts after revert: %+v", a)
	}
	l, err := pkg.ReadLock(e.site, nil)
	if err != nil || l.Units["notes"].Version != "1.0.0" || len(l.Units) != 1 {
		t.Fatalf("lock after revert: %+v %v", l, err)
	}
}

// Dropping a locked unit with no directory copy to take its tables is still bad_lock.
func TestAdoptLockItemsStillRefuse(t *testing.T) {
	e := newEnv(t, map[string]string{"notes": "1.0.0", "contacts": "1.0.0"}, nil, nil)
	l, _ := pkg.ReadLock(e.site, nil)
	delete(l.Units, "contacts")
	cs, err := e.svc.ProposeFrom(e.ctx, owner, map[string]any{"title": "Buang contacts", "reason": "uji", "ops": []any{
		map[string]any{"op": "replace", "path": pkg.LockFile, "content": string(l.Bytes()), "base": e.liveHash()}}}, "package")
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.Preview(e.ctx, owner, cs.ID)
	var ce *changeset.Error
	if !errors.As(err, &ce) || ce.Code != "invalid" {
		t.Fatalf("want invalid, got %v", err)
	}
	got, _ := e.svc.Get(e.ctx, owner.Org, cs.ID)
	if got.Validation == nil || len(got.Validation.Errors) == 0 || got.Validation.Errors[0].Code != "bad_lock" {
		t.Fatalf("validation: %+v", got.Validation)
	}
}

func TestTreeOfDirMatchesBuild(t *testing.T) {
	src := t.TempDir()
	for rel, body := range unitFiles("pipeline", "1.1.0") {
		write(t, filepath.Join(src, rel), body)
	}
	write(t, filepath.Join(src, "README.md"), "# Pipeline\n")
	write(t, filepath.Join(src, "data_steps.rk"), "data_steps: []\n")
	m, _, err := pkg.Build(src, pkg.Built{})
	if err != nil {
		t.Fatal(err)
	}
	tree, files, err := packages.TreeOfDir(src)
	if err != nil || tree != m.Tree || len(files) != len(m.Files) {
		t.Fatalf("tree %s files %d err %v; build %s files %d", tree, len(files), err, m.Tree, len(m.Files))
	}
	for i := range files {
		if files[i] != m.Files[i] {
			t.Fatalf("file %d: %+v != %+v", i, files[i], m.Files[i])
		}
	}
}

// A change set that rewrites the lock but keeps a unit pinned still may not write that unit's files.
func TestAdoptReadOnlyStillGuards(t *testing.T) {
	e := newEnv(t, map[string]string{"notes": "1.0.0", "contacts": "1.0.0"}, nil, nil)
	l, _ := pkg.ReadLock(e.site, nil)
	l.Index.Serial = 7
	cs, err := e.svc.ProposeFrom(e.ctx, owner, map[string]any{"title": "Tulis notes", "reason": "uji", "ops": []any{
		map[string]any{"op": "replace", "path": pkg.LockFile, "content": string(l.Bytes()), "base": e.liveHash()},
		map[string]any{"op": "create", "path": "modules/notes/models/extra.rk", "content": "name: extra\n"}}}, "package")
	if err == nil {
		_, err = e.svc.Preview(e.ctx, owner, cs.ID)
		got, _ := e.svc.Get(e.ctx, owner.Org, cs.ID)
		if got != nil && got.Validation != nil && len(got.Validation.Errors) > 0 && got.Validation.Errors[0].Code == "package_read_only" {
			return
		}
	}
	var ce *changeset.Error
	if !errors.As(err, &ce) || ce.Code != "package_read_only" {
		t.Fatalf("want package_read_only, got %v", err)
	}
}

// A change set may not drop a package and write a fork of it in its place: the live roots are never narrowed.
func TestAdoptForkSwapRefused(t *testing.T) {
	for _, tc := range []struct {
		name   string
		detach bool
	}{{"dropped", false}, {"detached", true}} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, map[string]string{"notes": "1.0.0", "contacts": "1.0.0"}, nil, nil)
			l, _ := pkg.ReadLock(e.site, nil)
			if tc.detach {
				if l.Detached == nil {
					l.Detached = map[string]pkg.DetachedUnit{}
				}
				l.Detached["contacts"] = pkg.DetachedUnit{LockUnit: l.Units["contacts"], DetachedAt: time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC), Models: []string{"contact"}}
			}
			delete(l.Units, "contacts")
			files := unitFiles("contacts", "1.0.0")
			_, err := e.svc.ProposeFrom(e.ctx, owner, map[string]any{"title": "Ganti contacts dengan salinan", "reason": "uji", "ops": []any{
				map[string]any{"op": "replace", "path": pkg.LockFile, "content": string(l.Bytes()), "base": e.liveHash()},
				map[string]any{"op": "create", "path": "modules/contacts/module.rk", "content": files["module.rk"]},
				map[string]any{"op": "create", "path": "modules/contacts/models/contact.rk", "content": files["models/contact.rk"]}}}, "package")
			wantRefusal(t, err, 422, "package_read_only")
		})
	}
}

// Deleting a company overlay leaves the model, and its rows, in place: the change set stays reversible.
func TestDeleteOverlayStaysReversible(t *testing.T) {
	e := newEnv(t, map[string]string{"contacts": "1.0.0"}, nil, nil)
	write(t, filepath.Join(e.site, "custom", "contact.rk"), "model: contact\nlabels: {title: {id: Nama}}\n")
	e.selectModules(map[string]string{"contacts": "^1.0"})
	reg := e.cur.Load()
	if err := store.Insert(pg.WithOrg(e.ctx, owner.Org), e.db, reg, owner.Org, reg.Models["contact"], store.Record{"name": "C-1", "title": "Bu Sari"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(e.site, "custom", "contact.rk"))
	cs, err := e.svc.ProposeFrom(e.ctx, owner, map[string]any{"title": "Hapus overlay", "reason": "uji", "ops": []any{
		map[string]any{"op": "delete", "path": "custom/contact.rk", "base": store.FileHash(string(b))}}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := e.svc.Preview(e.ctx, owner, cs.ID); err != nil || !got.Preview.Reversible || got.Preview.Affected["contact"] != 1 {
		t.Fatalf("preview %+v err %v", got, err)
	}
}

// The nearest-version search scores what the cache holds, then downloads at most 5 of the newest others.
func TestAdoptNearestSearchCapped(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	mod := func(v string) string {
		return "name: arsip\nversion: " + v + "\ntitle: {id: Arsip}\nrequires: {rangka: '>=0.4'}\n"
	}
	model := "name: arsip_item\nlabel: {id: Arsip}\nfields:\n  - {name: title, type: data, label: {id: Judul}}\n"
	for _, v := range []string{"1.0.0", "1.1.0", "1.2.0", "1.3.0", "1.4.0", "1.5.0", "1.6.0"} {
		src := t.TempDir()
		write(t, filepath.Join(src, "module.rk"), mod(v))
		write(t, filepath.Join(src, "models", "arsip_item.rk"), model+"  - {name: v"+strings.ReplaceAll(v, ".", "")+", type: data, label: {id: x}}\n")
		e.cat.Add(src, nil)
	}
	e.cat.Index.Serial++
	e.cat.Publish()
	if _, err := e.cat.Sources(e.cache).Refresh(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.ensure("arsip", "1.0.0") // cached: scored without a download
	e.copyUnit(e.modules, "arsip", map[string]string{"module.rk": mod("1.0.0"), "models/arsip_item.rk": model})
	e.selectModules(map[string]string{"arsip": "^1.0"})
	before := e.cat.Requests()
	rep, cs := e.adopt()
	if cs != nil || len(rep.Edited) != 1 || rep.Edited[0].Nearest != "1.0.0" || !strings.Contains(rep.Edited[0].Note, "Pencarian dibatasi") {
		t.Fatalf("report %+v", rep)
	}
	if n := e.cat.Requests() - before; n != 5 {
		t.Fatalf("downloads: %d, want 5", n)
	}
}

// TestAdoptRecordsDataSteps: a copy already running the new version's schema keeps a stale column its directory
// migrate never dropped, so the declared rename (since <= the adopted version) cannot run. Adopt records such steps
// as applied instead of leaving them pending and refused (contract 0004 §6.4, §10).
func TestAdoptRecordsDataSteps(t *testing.T) {
	e := newEnv(t, nil, nil, nil)
	files := map[string]string{
		"module.rk":            "name: arsip\nversion: 2.0.0\ntitle: {id: Arsip}\nrequires: {rangka: '>=0.4'}\n",
		"models/arsip_item.rk": "name: arsip_item\nlabel: {id: Arsip}\nfields:\n  - {name: title, type: data, label: {id: Judul}}\n  - {name: value, type: data, label: {id: Nilai}}\n",
		"data_steps.rk":        "data_steps:\n  - {id: item-amount-value, since: 2.0.0, rename_field: {model: arsip_item, from: amount, to: value}}\n",
	}
	e.publish(files)
	e.copyUnit(e.modules, "arsip", files)
	e.selectModules(map[string]string{"arsip": "^2.0"})
	if _, err := e.db.Exec(e.ctx, "alter table r_arsip_item add column amount text"); err != nil {
		t.Fatal(err)
	}
	rep, cs := e.adopt()
	if len(rep.Adopted) != 1 || cs == nil {
		t.Fatalf("report %+v cs %+v", rep, cs)
	}
	if cs.Status != "previewed" {
		t.Fatalf("adopt change set %s: %+v", cs.Status, cs.Validation)
	}
	if cs.Preview.Packages != nil && len(cs.Preview.Packages.DataSteps) != 0 {
		t.Errorf("data steps still pending in the preview: %+v", cs.Preview.Packages.DataSteps)
	}
	e.approveApply(cs.ID)
	if a := e.cur.Load().App["arsip"]; a == nil || a.Source != pkg.SourceIndex {
		t.Fatalf("arsip after adopt: %+v", a)
	}
	r, err := e.db.Query(e.ctx, "select count(*) from rk_package_steps where unit = 'arsip' and step_id = 'item-amount-value'")
	if err != nil || r.Rows[0][0].(int64) != 1 {
		t.Fatalf("step not recorded: %v %v", r, err)
	}
	pending, err := store.PendingDataSteps(e.ctx, e.db, e.cur.Load())
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending after adopt: %+v %v", pending, err)
	}
}
