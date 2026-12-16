package changeset

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Package operations as change sets (contract 0004 §5–§7): a replace of rangka.lock, plus a config.rk change when the
// selection changes. The lock says which versions load; config still says what is installed.

// LockPath is the change-set path of rangka.lock (the site root).
const LockPath = pkg.LockFile

// PackagesDiff is the upgrade plan a change set that writes rangka.lock shows (contract 0004 §6).
type PackagesDiff struct {
	Units     []UnitChange     `json:"units"`
	Steps     []store.Step     `json:"steps"`      // data steps' SQL, then the model diff (PlanSteps, allowDestructive=false)
	DataSteps []meta.DataStep  `json:"data_steps"` // declared in manifests and not applied yet
	Conflicts []meta.Item      `json:"conflicts"`  // blocking: site-file errors that appear only after the change
	Changed   []meta.Item      `json:"changed"`    // warnings: overlay_field_changed
	Dormant   []meta.Item      `json:"dormant"`    // detached_model: overlays kept for detached models
	Rows      map[string]int64 `json:"rows"`       // per detached or purged model, in every org
	Risks     []string         `json:"risks"`
	// Backup is the archive a purge took before it dropped anything; set when the change set is applied.
	Backup string `json:"backup,omitempty"`
}

// UnitChange is one unit the lock change touches.
type UnitChange struct {
	Name      string            `json:"name"`
	Kind      string            `json:"kind"`
	From      string            `json:"from,omitempty"`
	To        string            `json:"to,omitempty"`
	Change    string            `json:"change"` // install | upgrade | uninstall | reattach | purge
	Source    string            `json:"source,omitempty"`
	Key       string            `json:"key,omitempty"`
	Changelog map[string]string `json:"changelog,omitempty"`
}

// PackageUnits loads a site's lock and returns the loader's units (pkg.SitePackages); set by the server.
type PackageUnits func(siteDir string) ([]meta.PackageUnit, error)

// applyRefusals are the validation codes apply answers as 409 with the code itself (contract 0004 §5 "Apply
// re-checks"): the cache, a hook or the kernel changed since the plan, or the plan never fitted them.
var applyRefusals = map[string]bool{
	pkg.CodeMissing: true, pkg.CodeTampered: true, pkg.CodeUnsigned: true, pkg.CodeBadSignature: true,
	pkg.CodeRevokedKey: true, pkg.CodeMismatch: true, "hook_unavailable": true, "kernel_too_old": true,
}

func touchesLock(ops []Op) bool {
	for _, op := range ops {
		if op.Path == LockPath {
			return true
		}
	}
	return false
}

// parseLock reads lock text; nil or empty text is an empty lock.
func parseLock(b []byte) (*pkg.Lock, error) {
	if len(strings.TrimSpace(string(b))) == 0 {
		return &pkg.Lock{Lock: 1}, nil
	}
	return pkg.ParseLock(b, nil)
}

func textBytes(t *string) []byte {
	if t == nil {
		return nil
	}
	return []byte(*t)
}

// purgedUnits are units in the before lock's detached set and in neither set of the after lock. An unreadable lock
// purges nothing (validation reports it).
func purgedUnits(before, after []byte) []string {
	b, err := parseLock(before)
	if err != nil {
		return nil
	}
	a, err := parseLock(after)
	if err != nil {
		return nil
	}
	var out []string
	for n := range b.Detached {
		_, u := a.Units[n]
		_, d := a.Detached[n]
		if !u && !d {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// unitChanges compares two locks. units are the after side's loaded units (for the changelog).
func unitChanges(before, after *pkg.Lock, units []meta.PackageUnit) []UnitChange {
	byName := map[string]meta.PackageUnit{}
	for _, u := range units {
		byName[u.Name] = u
	}
	names := map[string]bool{}
	for n := range before.Units {
		names[n] = true
	}
	for n := range before.Detached {
		names[n] = true
	}
	for n := range after.Units {
		names[n] = true
	}
	for n := range after.Detached {
		names[n] = true
	}
	out := []UnitChange{}
	for _, n := range sortedSet(names) {
		bu, bInst := before.Units[n]
		bd, bDet := before.Detached[n]
		au, aInst := after.Units[n]
		ad, aDet := after.Detached[n]
		c := UnitChange{Name: n}
		set := func(from, to pkg.LockUnit, change string) {
			c.Change, c.From, c.To = change, from.Version, to.Version
			ref := to
			if to.Version == "" {
				ref = from
			}
			c.Kind, c.Source, c.Key = ref.Kind, ref.Source, ref.Key
		}
		switch {
		case !bInst && !bDet && aInst:
			set(pkg.LockUnit{}, au, "install")
		case bInst && aInst:
			if bu.Version == au.Version && bu.Tree == au.Tree {
				continue
			}
			set(bu, au, "upgrade")
		case bInst && aDet:
			set(bu, pkg.LockUnit{}, "uninstall")
			c.Kind, c.Source, c.Key = ad.Kind, ad.Source, ad.Key
		case bInst: // removed from the lock altogether
			set(bu, pkg.LockUnit{}, "uninstall")
		case bDet && aInst:
			set(bd.LockUnit, au, "reattach")
		case bDet && !aDet:
			set(bd.LockUnit, pkg.LockUnit{}, "purge")
		default:
			continue // detached before and after
		}
		if pu, ok := byName[n]; ok && c.To != "" && c.From != c.To && len(pu.Changelog) > 0 {
			c.Changelog = pu.Changelog
		}
		out = append(out, c)
	}
	return out
}

// siteFile reports whether a change-set path is a file of the site the company writes: an overlay, a company model,
// flow, dashboard, layout or process, or config.rk (contract 0004 §6.1).
func siteFile(p string) bool {
	for _, pre := range []string{"custom/", "models/", "flows/", "dashboards/", "layouts/", "processes/"} {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	return p == "config.rk"
}

type itemKey struct{ file, where, code string }

// errorCounts counts the error items by (file, where, code).
func errorCounts(items []meta.Item) map[itemKey]int {
	out := map[itemKey]int{}
	for _, it := range items {
		if it.Level == "error" {
			out[itemKey{it.File, it.Where, it.Code}]++
		}
	}
	return out
}

// conflicts returns the after-report's site-file errors whose (file, where, code) is not in the live report, each
// with the unit and from→to of the package change it comes from: the model's unit when the file names one, else the
// only changed unit.
func conflicts(live, after []meta.Item, units []UnitChange, unitOf func(model string) string) []meta.Item {
	seen := errorCounts(live) // an item the live site has twice excuses two in the after-report, not more
	byName := map[string]UnitChange{}
	for _, u := range units {
		byName[u.Name] = u
	}
	out := []meta.Item{}
	for _, it := range after {
		if it.Level != "error" || !siteFile(it.File) {
			continue
		}
		if k := (itemKey{it.File, it.Where, it.Code}); seen[k] > 0 {
			seen[k]--
			continue
		}
		var u *UnitChange
		if unitOf != nil {
			if n := unitOf(strings.TrimSuffix(pathBase(it.File), ".rk")); n != "" {
				if c, ok := byName[n]; ok {
					u = &c
				}
			}
		}
		if u == nil && len(units) == 1 {
			u = &units[0]
		}
		if u != nil {
			it.Unit = u.Name
			it.Change = u.From + "→" + u.To
			what := map[string]string{"uninstall": "paket " + u.Name + " dilepas", "purge": "data paket " + u.Name + " dihapus"}[u.Change]
			if what == "" {
				what = "paket " + u.Name + " " + u.To
			}
			it.Message += " (" + what + "). Ubah atau hapus baris ini, lalu rencanakan perubahan paket lagi."
		}
		out = append(out, it)
	}
	return out
}

// fieldChanges returns overlay_field_changed warnings: overlay-named fields (labels, options, checks, overrides) whose
// type, options, to, required or locked changed between the before and the after model, or for checks and overrides a
// key they set (and compute for overrides), and which both versions still have (contract 0004 §6.2, 0126 §6).
func fieldChanges(before, after *meta.Registry) []meta.Item {
	out := []meta.Item{}
	if before == nil || after == nil {
		return out
	}
	for _, stem := range keysOfDocs(after.Overlays) {
		d := after.Overlays[stem]
		o := meta.AsMap(d.Data)
		mn := meta.Str(o, "model")
		if mn == "" {
			mn = stem
		}
		bm, am := before.Models[mn], after.Models[mn]
		if bm == nil || am == nil || bm.Doc == nil || am.Doc == nil {
			continue
		}
		bf, af := ownFields(bm), ownFields(am)
		for _, sec := range []string{"labels", "options", "checks", "overrides"} {
			for _, fn := range sortedKeysAny(meta.AsMap(o[sec])) {
				b, a := bf[fn], af[fn]
				if b == nil || a == nil {
					continue
				}
				// what the overlay relies on: the field's kind and required, whether the app locks it (contract
				// 0126 §3), and for checks and overrides each key they set (and compute, which refuses a default)
				watch := []string{"type", "options", "to", "required", "locked"}
				if sec == "checks" || sec == "overrides" {
					watch = append(watch, sortedKeysAny(meta.AsMap(meta.AsMap(o[sec])[fn]))...)
					if sec == "overrides" {
						watch = append(watch, "compute")
					}
				}
				var what []string
				seen := map[string]bool{}
				for _, k := range watch {
					if seen[k] {
						continue
					}
					seen[k] = true
					if !reflect.DeepEqual(normalize(b[k]), normalize(a[k])) {
						what = append(what, k)
					}
				}
				if len(what) == 0 {
					continue
				}
				ver := am.App
				if u := after.App[am.App]; u != nil {
					ver += " " + u.Version
				}
				out = append(out, meta.Item{Level: "warn", File: "custom/" + stem + ".rk", Pos: "1:1", Where: sec + "/" + fn, Code: "overlay_field_changed",
					Message: fmt.Sprintf("Field %s di model %s berubah (%s) di %s; overlay ini masih berlaku, periksa apakah isinya masih sesuai.",
						fn, mn, strings.Join(what, ", "), ver)})
			}
		}
	}
	return out
}

// ownFields are a model's own fields (its file, without overlays) by name.
func ownFields(m *meta.Model) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, f := range meta.AsList(meta.AsMap(m.Doc.Data)["fields"]) {
		fm := meta.AsMap(f)
		if n := meta.Str(fm, "name"); n != "" {
			out[n] = fm
		}
	}
	return out
}

func sortedKeysAny(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// packageItems are the Go-only checks of the units a change set would load (contract 0004 §5): every installed unit's
// manifest hooks are registered in this kernel (hook_unavailable) and its rangka range covers this kernel
// (kernel_too_old). They depend on the running kernel, so the static validators do not report them.
func (s *Service) packageItems(units []meta.PackageUnit) []meta.Item {
	var out []meta.Item
	for _, u := range units {
		if u.Detached {
			continue
		}
		if s.Hooks != nil {
			for _, h := range u.Hooks {
				if !s.Hooks(h) {
					out = append(out, meta.Item{Level: "error", File: LockPath, Pos: "1:1", Where: "units/" + u.Name, Code: "hook_unavailable",
						Message: fmt.Sprintf("Paket %s %s memakai hook %s yang tidak ada di kernel ini; perbarui kernel atau pilih versi paket lain.", u.Name, u.Version, h)})
				}
			}
		}
		if ok, err := pkg.KernelFits(s.KernelVersion, u.Rangka); err != nil || !ok {
			out = append(out, meta.Item{Level: "error", File: LockPath, Pos: "1:1", Where: "units/" + u.Name, Code: "kernel_too_old",
				Message: fmt.Sprintf("Paket %s %s butuh kernel Rangka %s; kernel ini %s. Perbarui kernel dulu.", u.Name, u.Version, u.Rangka, s.KernelVersion)})
		}
	}
	return out
}

// lockItems refuses (bad_lock) a lock change that drops an installed unit without detaching it: its tables would be
// left with no unit that keeps them, and the next migrate soft-deletes them. Uninstall moves a unit to detached; only
// purge removes a detached one. A unit whose directory copy comes back in the same change set (the revert of an adopt, contract 0004 §10) keeps its
// tables through the copy and is not refused.
func (s *Service) lockItems(site string, afterReg *meta.Registry) []meta.Item {
	before, err := parseLock(readLockAt(s.SiteDir))
	if err != nil {
		return nil
	}
	after, err := parseLock(readLockAt(site))
	if err != nil {
		return nil // loadPackages reports an unreadable lock
	}
	var out []meta.Item
	for _, n := range sortedKeysLock(before.Units) {
		_, u := after.Units[n]
		_, d := after.Detached[n]
		if a := afterReg.App[n]; !u && !d && (a == nil || a.Source != meta.SourceDirectory) {
			out = append(out, meta.Item{Level: "error", File: LockPath, Pos: "1:1", Where: "units/" + n, Code: "bad_lock",
				Message: "Paket " + n + " dihapus dari rangka.lock tanpa dilepas. Lepas paketnya dulu (datanya disimpan), lalu hapus datanya bila perlu."})
		}
	}
	return out
}

// applyRefusal is the 409 apply answers when the change set's validation holds a package re-check error.
func applyRefusal(v *Validation) *Error {
	for _, it := range v.Errors {
		if applyRefusals[it.Code] {
			return &Error{409, it.Code, it.Message, map[string]any{"errors": v.Errors}}
		}
	}
	return nil
}

// loadPackages returns the units the site at dir locks, or the validation item for a lock that does not load.
func (s *Service) loadPackages(site string) ([]meta.PackageUnit, *meta.Item) {
	if s.Packages == nil || site == "" {
		return nil, nil
	}
	units, err := s.Packages(site)
	if err == nil {
		return units, nil
	}
	code := pkg.CodeOf(err)
	if code == "" {
		code = "bad_lock"
	}
	return nil, &meta.Item{Level: "error", File: LockPath, Pos: "1:1", Where: "(packages)", Code: code, Message: err.Error()}
}

// liveReport validates the live installation the way check validates a change set (a sandbox copy with no ops), so
// its items use the same paths.
func (s *Service) liveReport() ([]meta.Item, error) {
	v, _, _, cleanup, _, err := s.check(&ChangeSet{})
	if err != nil {
		return nil, err
	}
	defer cleanup()
	return append(append([]meta.Item{}, v.Errors...), v.Warnings...), nil
}

func readLockAt(site string) []byte {
	if site == "" {
		return nil
	}
	b, _ := os.ReadFile(filepath.Join(site, LockPath))
	return b
}

// newKeys are the ids of system.rk packages.keys the after site trusts and the live site does not.
func newKeys(live, after string) []string {
	if after == "" {
		return nil
	}
	old := map[string]bool{}
	if ks, err := pkg.SiteKeys(live); err == nil {
		for _, k := range ks {
			old[k.ID+"\x00"+string(k.Pub)] = true
		}
	}
	var out []string
	ks, _ := pkg.SiteKeys(after)
	for _, k := range ks {
		if !old[k.ID+"\x00"+string(k.Pub)] {
			out = append(out, k.ID)
		}
	}
	sort.Strings(out)
	return out
}

// packagesDiff builds the upgrade plan (contract 0004 §6) of a change set that writes rangka.lock: r is the sandbox
// the change set was validated in, after its registry (nil when the lock did not load) and units its packages.
func (s *Service) packagesDiff(ctx context.Context, cs *ChangeSet, r roots, after *meta.Registry, units []meta.PackageUnit, v *Validation, live *store.Live, p *Preview) (*PackagesDiff, error) {
	d := &PackagesDiff{Units: []UnitChange{}, Steps: []store.Step{}, DataSteps: []meta.DataStep{}, Conflicts: []meta.Item{}, Changed: []meta.Item{},
		Dormant: []meta.Item{}, Rows: map[string]int64{}, Risks: []string{"high: changes installed packages"}}
	beforeLock, err := parseLock(readLockAt(s.SiteDir))
	if err != nil {
		beforeLock = &pkg.Lock{Lock: 1}
	}
	afterLock, err := parseLock(readLockAt(r.site))
	if err != nil {
		afterLock = &pkg.Lock{Lock: 1}
	}
	d.Units = unitChanges(beforeLock, afterLock, units)
	var before *meta.Registry
	if s.Reg != nil {
		before = s.Reg()
	}
	liveItems, err := s.liveReport()
	if err != nil {
		return nil, err
	}
	unitOf := func(model string) string {
		for _, reg := range []*meta.Registry{after, before} {
			if reg != nil && reg.Models[model] != nil {
				return reg.Models[model].App
			}
		}
		return ""
	}
	d.Conflicts = conflicts(liveItems, v.Errors, d.Units, unitOf)
	bad := map[string]bool{}
	for _, it := range v.Errors {
		bad[it.File+"\x00"+it.Where] = true
	}
	for _, it := range fieldChanges(before, after) {
		if !bad[it.File+"\x00"+it.Where] {
			d.Changed = append(d.Changed, it)
		}
	}
	for _, it := range v.Warnings {
		if it.Code == "detached_model" {
			d.Dormant = append(d.Dormant, it)
		}
	}
	// rows kept (uninstall) or dropped (purge), counted now in every org
	for _, u := range d.Units {
		var models []string
		switch u.Change {
		case "uninstall":
			if before != nil && before.App[u.Name] != nil {
				models = before.App[u.Name].Models
			}
		case "purge":
			models = beforeLock.Detached[u.Name].Models
		default:
			continue
		}
		for _, m := range models {
			if _, ok := live.Columns[store.TableName(m)]; !ok {
				d.Rows[m] = 0
				continue
			}
			n, err := store.CountAllOrgs(ctx, s.DB, m)
			if err != nil {
				return nil, err
			}
			d.Rows[m] = n
		}
		if u.Change == "purge" {
			d.Risks = append(d.Risks, "high: menghapus permanen tabel "+u.Name+" ("+strings.Join(models, ", ")+") setelah cadangan seluruh instalasi; tidak bisa dikembalikan")
			p.Notes = append(p.Notes, "hapus data "+u.Name+": cadangan seluruh instalasi diambil dan dibaca ulang dulu; kalau cadangan gagal, tidak ada yang dihapus")
			p.Reversible = false
		} else {
			d.Risks = append(d.Risks, "high: "+u.Name+" dilepas; tabel dan datanya disimpan sampai dihapus")
		}
	}
	for _, k := range newKeys(s.SiteDir, r.site) {
		msg := "kunci tepercaya baru: " + k + " (system.rk packages.keys); paket yang ditandatangani kunci ini akan dimuat"
		d.Risks = append(d.Risks, "high: "+msg)
		p.Notes = append(p.Notes, msg)
		for i := range d.Units {
			if d.Units[i].Key == k {
				p.Notes = append(p.Notes, fmt.Sprintf("%s %s ditandatangani kunci baru %s", d.Units[i].Name, d.Units[i].To, k))
			}
		}
	}
	if after != nil && len(v.Errors) == 0 {
		pending, err := store.PendingDataStepsExcept(ctx, s.DB, after, s.adoptedSteps(after))
		if err != nil {
			return nil, err
		}
		for _, ps := range pending {
			d.DataSteps = append(d.DataSteps, ps.Step)
		}
		steps, _, err := s.plannedSteps(ctx, after, live)
		if err != nil {
			return nil, err
		}
		d.Steps = steps
	}
	return d, nil
}

// adoptedSteps are the units an adopt moves into the lock (contract 0004 §10): installed package units of after that
// the live registry runs as installed directory units. Such a copy already has its version's schema, so its data
// steps up to that version are recorded as applied at apply instead of run (store.StepsDone). Nil without any.
func (s *Service) adoptedSteps(after *meta.Registry) store.StepsDone {
	if after == nil || s.Reg == nil {
		return nil
	}
	before := s.Reg()
	if before == nil {
		return nil
	}
	var done store.StepsDone
	for _, a := range after.Apps {
		if len(a.DataSteps) == 0 || a.Detached || !after.IsPackage(a.Name) || !after.IsInstalled(a.Name) {
			continue
		}
		if b := before.App[a.Name]; b == nil || b.Source != meta.SourceDirectory || !before.IsInstalled(a.Name) {
			continue
		}
		if done == nil {
			done = store.StepsDone{}
		}
		done[a.Name] = a.Version
	}
	return done
}

// plannedSteps are the steps a reload would run for reg, as MigrateWith plans them: the pending data steps (renames,
// copies) compiled against live, then the model diff against the schema after the renames, keeping detached tables.
// A data step that needs an operator is an error.
func (s *Service) plannedSteps(ctx context.Context, reg *meta.Registry, live *store.Live) ([]store.Step, []string, error) {
	data, afterLive, err := store.PreviewDataStepsExcept(ctx, s.DB, reg, live, s.adoptedSteps(reg))
	if err != nil {
		return nil, nil, err
	}
	desired, err := store.DesiredTables(ctx, s.DB, reg) // contract 0160: the tables as this installation's mode stores them
	if err != nil {
		return nil, nil, err
	}
	steps, notes := store.PlanSteps(desired, afterLive, time.Now(), false, store.KeepTables(reg))
	return append(append([]store.Step{}, data...), steps...), notes, nil
}

// errPurgeNeedsOperator is Apply's answer to a purge change set in every mode (owner decision, 2 Dec 2026): an org
// owner approves it in the Console; an operator applies it from the CLI (Service.ApplyPurge).
var errPurgeNeedsOperator = &Error{409, "purge_needs_operator", "Hapus data paket sudah bisa disetujui pemilik, tetapi hanya operator yang menerapkannya: " +
	"jalankan `rangka purge --changeset <id>` di server. Console dan API tidak menghapus tabel.", nil}

// purgeGate refuses a purge apply before anything is backed up or dropped: a unit that is not detached, shares a
// model with the installed site, or that an installed model links to (uses_uninstalled_model, with the links).
func (s *Service) purgeGate(units []string) error {
	if s.Reg == nil || s.Reg() == nil {
		return nil
	}
	for _, u := range units {
		if _, err := store.PurgeCheck(s.Reg(), u); err != nil {
			return purgeRefused(u, err)
		}
	}
	return nil
}

func purgeRefused(unit string, err error) error {
	var pr *store.PurgeRefusal
	if errors.As(err, &pr) {
		if len(pr.Links) > 0 {
			return &Error{409, "uses_uninstalled_model", "Data " + unit + " tidak bisa dihapus: model yang terpasang masih menautkan ke modelnya (" +
				strings.Join(pr.Links, ", ") + "). Ubah atau hapus tautan itu dulu.", map[string]any{"unit": unit, "links": pr.Links}}
		}
		return &Error{409, "purge_refused", "Data " + unit + " tidak bisa dihapus: " + pr.Reason, map[string]any{"unit": unit}}
	}
	return err
}

// purge takes the verified whole-installation backup, then drops each unit's tables (store.PurgeUnit: tables, kernel
// rows and the audit row naming the backup, in one transaction per unit). A failed backup drops nothing. Everything
// runs installation-wide (pg.WithOrg ""), never limited to the caller's org.
func (s *Service) purge(ctx context.Context, cs *ChangeSet, a Actor, units []string) (string, error) {
	ctx = pg.WithOrg(ctx, "")
	if s.Backup == nil {
		return "", &Error{409, "purge_needs_operator", "Kernel ini tidak bisa membuat cadangan sebelum menghapus data paket; operator menjalankan purge.", nil}
	}
	path, err := s.Backup(ctx)
	if err != nil {
		return "", &Error{500, "backup_failed", "Cadangan sebelum hapus data gagal, jadi tidak ada yang dihapus: " + err.Error(), nil}
	}
	for _, u := range units {
		if _, err := store.PurgeUnit(ctx, s.DB, s.Reg(), u, a.ID, path); err != nil {
			if errors.Is(err, store.ErrPurgeRefused) {
				return path, purgeRefused(u, err)
			}
			return path, err
		}
	}
	return path, nil
}

// reverseDataSteps undoes the renames the newer versions applied, for each unit the restored lock pins at a lower
// version (store.ReverseDataSteps; copies stay). reg is the registry that has the newer versions: the live one before a
// revert writes the older lock, the change set's after-registry when a failed apply goes back. It runs
// installation-wide (pg.WithOrg "").
func (s *Service) reverseDataSteps(ctx context.Context, reg *meta.Registry, current, restored []byte) error {
	if s.DB == nil || reg == nil {
		return nil
	}
	ctx = pg.WithOrg(ctx, "")
	cur, err := parseLock(current)
	if err != nil {
		return nil
	}
	back, err := parseLock(restored)
	if err != nil {
		return nil
	}
	for _, n := range sortedKeysLock(cur.Units) {
		old, ok := back.Units[n]
		if !ok || meta.CompareVersions(old.Version, cur.Units[n].Version) >= 0 {
			continue
		}
		if _, err := store.ReverseDataSteps(ctx, s.DB, reg, n, old.Version, store.KeepTables(reg)); err != nil {
			return &Error{409, "revert_failed", "Langkah data " + n + " tidak bisa dibalik: " + err.Error(), nil}
		}
	}
	return nil
}

func sortedKeysLock[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// purgedBy are the units a change set's lock op purges (purgedUnits of the live lock and the lock it writes).
func (s *Service) purgedBy(ops []Op) []string {
	if !touchesLock(ops) {
		return nil
	}
	live := s.live()
	files, err := live.result(ops)
	if err != nil {
		return nil // apply reports the ops' own error
	}
	after, ok := files[LockPath]
	if !ok {
		return nil
	}
	f, err := live.file(LockPath)
	if err != nil {
		return nil
	}
	cur, _ := readFile(f)
	return purgedUnits(textBytes(cur), textBytes(after))
}

// restoreOps are the ops that put previous back over current: replace, create a file the change set deleted, or delete
// one it created.
func restoreOps(previous, current map[string]*string) []Op {
	ops := []Op{}
	for _, p := range sortedKeysLock(previous) {
		prev, cur := previous[p], current[p]
		switch {
		case prev == nil && cur == nil:
		case prev == nil:
			ops = append(ops, Op{Op: "delete", Path: p})
		case cur == nil:
			ops = append(ops, Op{Op: "create", Path: p, Content: *prev})
		default:
			ops = append(ops, Op{Op: "replace", Path: p, Content: *prev})
		}
	}
	return ops
}

// checkRevert validates the state a package revert restores (contract 0004 §5): the older lock must still load and fit
// this kernel, and no site file may break that the live site does not already have broken (an overlay added after the
// upgrade may name a field the older version lacks: 422 revert_conflicts with the items). The data steps the newer
// versions applied are then undone, so the restored models find their columns.
func (s *Service) checkRevert(ctx context.Context, previous, current map[string]*string) error {
	v, _, _, cleanup, _, err := s.check(&ChangeSet{Ops: restoreOps(previous, current), restore: true})
	if err != nil {
		return err
	}
	cleanup()
	if e := applyRefusal(v); e != nil {
		return e
	}
	liveItems, err := s.liveReport()
	if err != nil {
		return err
	}
	c := conflicts(liveItems, v.Errors, nil, nil)
	// a new error on any other file (a unit, the lock) refuses the revert as well
	known := errorCounts(liveItems)
	for _, it := range v.Errors {
		if siteFile(it.File) {
			continue
		}
		if k := (itemKey{it.File, it.Where, it.Code}); known[k] > 0 {
			known[k]--
			continue
		}
		c = append(c, it)
	}
	if len(c) > 0 {
		return &Error{422, "revert_conflicts", fmt.Sprintf("Versi paket sebelumnya tidak cocok lagi dengan %d baris di berkas usaha (mis. %s %s: %s). "+
			"Ubah berkas itu dulu, lalu kembalikan lagi.", len(c), c[0].File, c[0].Where, c[0].Message), map[string]any{"conflicts": c}}
	}
	return s.reverseDataSteps(ctx, s.Reg(), textBytes(current[LockPath]), textBytes(previous[LockPath]))
}

// undoDataSteps is a failed apply's way back for the database: after the files are restored, the renames the new
// lock's versions ran are reversed with the change set's after-registry (which knows them). Its error goes into the
// change set's note: the files are back, but the database may still have the new names.
func (s *Service) undoDataSteps(ctx context.Context, ops []Op, after *meta.Registry, files, prev map[string]*string) error {
	if !touchesLock(ops) {
		return nil
	}
	return s.reverseDataSteps(ctx, after, textBytes(files[LockPath]), textBytes(prev[LockPath]))
}
