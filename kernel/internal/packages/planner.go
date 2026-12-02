// Package packages plans package operations (contract 0004 §5): install, upgrade, uninstall, reinstall and purge each
// become one change set with source "package" (a replace of rangka.lock, plus a config.rk patch when the selection
// changes), proposed and previewed through changeset.Service. CLI, REST and Console all go through Planner.
package packages

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Planner builds package change sets. Every method runs synchronously in the caller's request or command: fetch,
// verify and extract happen inside it, and nothing is left running (contract 0004 §11).
type Planner struct {
	Changes *changeset.Service
	// Sources is the template for each call: its Cache, Client and Offline are kept; an empty IndexURL is read from
	// RANGKA_PACKAGE_INDEX, else system.rk packages.index, else the official index (normalised), and the site's
	// system.rk packages.keys are trusted beside Extra.
	Sources     *pkg.Sources
	Schemas     *schema.Set
	SiteDir     string
	Kernel      string // this kernel's version, for rangka ranges
	RequestOnly bool   // --request-only: plan from the cache and the bundle only; refresh refused (§11)
	Reg         func() *meta.Registry
	Now         func() time.Time // nil = time.Now
}

// Request is a plan: names to install (a detached name is reinstalled), to upgrade and to uninstall.
type Request struct {
	Install   []string `json:"install,omitempty"`
	Upgrade   []string `json:"upgrade,omitempty"` // empty slice (not nil) = every unit
	Uninstall []string `json:"uninstall,omitempty"`
	To        string   `json:"to,omitempty"` // with one upgrade name: move its config range (0032 §8)
	Offline   bool     `json:"-"`
}

// Status is GET /api/v1/packages.
type Status struct {
	Installed []InstalledUnit `json:"installed"`
	Detached  []DetachedUnit  `json:"detached"`
	Updates   []Update        `json:"updates"`
	Index     IndexStatus     `json:"index"`
}

// InstalledUnit is a locked unit. Check is "ok" or the package error code its cached copy fails with.
type InstalledUnit struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Version string `json:"version"`
	Source  string `json:"source"`
	Key     string `json:"key"`
	Check   string `json:"check"`
	// InstalledBy names what brings the unit in (meta.Registry.InstalledBy): "config" and/or installed apps; a unit
	// only required by others has an empty list. Uninstall is offered only when it holds "config".
	InstalledBy []string `json:"installed_by"`
}

// DetachedUnit is an uninstalled unit whose tables are kept, with the rows each model holds in the caller's org.
type DetachedUnit struct {
	Name       string           `json:"name"`
	Kind       string           `json:"kind"`
	Version    string           `json:"version"`
	DetachedAt time.Time        `json:"detached_at"`
	Rows       map[string]int64 `json:"rows"`
}

// Update is a newer version of an installed unit. Major means it is outside the config range, so planning it needs
// to (a range change).
type Update struct {
	Name      string            `json:"name"`
	From      string            `json:"from"`
	To        string            `json:"to"`
	Major     bool              `json:"major"`
	Changelog map[string]string `json:"changelog,omitempty"`
}

// IndexStatus is the index line of the Console's Paket screen.
type IndexStatus struct {
	URL         string    `json:"url"`
	Serial      int64     `json:"serial"`
	RefreshedAt time.Time `json:"refreshed_at"`
	Offline     bool      `json:"offline"`
	RequestOnly bool      `json:"request_only"`
}

func (p *Planner) now() time.Time {
	if p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

func refuse(status int, code, format string, a ...any) *changeset.Error {
	return &changeset.Error{Status: status, Code: code, Msg: fmt.Sprintf(format, a...)}
}

// fail maps a package error to its status from the contract's table (Error codes); other errors pass through.
func (p *Planner) fail(err error) error {
	var pe *pkg.Error
	if !errors.As(err, &pe) {
		return err
	}
	status := 422
	switch pe.Code {
	case pkg.CodeNotCached, pkg.CodeMissing:
		status = 409
	case pkg.CodeFetch:
		status = 502
		if p.RequestOnly {
			status = 409
		}
	}
	msg := pe.Msg
	if pe.Path != "" && !strings.Contains(msg, pe.Path) {
		msg = pe.Path + ": " + msg
	}
	return &changeset.Error{Status: status, Code: pe.Code, Msg: msg}
}

// sources is this call's Sources: the template with the configured index URL and the site's keys.
func (p *Planner) sources() (*pkg.Sources, error) {
	if p.Sources == nil || p.Sources.Cache == nil {
		return nil, errors.New("packages: planner without a package cache")
	}
	s := *p.Sources
	var err error
	if s.IndexURL == "" {
		s.IndexURL, err = pkg.SiteIndexURL(p.SiteDir)
	} else {
		s.IndexURL, err = pkg.NormalizeIndexURL(s.IndexURL)
	}
	if err != nil {
		return nil, p.fail(err)
	}
	keys, err := pkg.SiteKeys(p.SiteDir)
	if err != nil {
		return nil, err
	}
	s.Extra = append(append([]pkg.Key(nil), s.Extra...), keys...)
	s.RequestOnly = s.RequestOnly || p.RequestOnly
	return &s, nil
}

// cacheOf is the source's cache trusting its extra keys too.
func cacheOf(s *pkg.Sources) *pkg.Cache {
	c := *s.Cache
	c.Keys = append(append([]pkg.Key(nil), s.Cache.Keys...), s.Extra...)
	return &c
}

// liveLock reads the site's lock and its file hash ("" without a lock).
func (p *Planner) liveLock() (*pkg.Lock, string, error) {
	b, err := os.ReadFile(filepath.Join(p.SiteDir, pkg.LockFile))
	if errors.Is(err, fs.ErrNotExist) {
		return &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{}, Detached: map[string]pkg.DetachedUnit{}}, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	l, err := pkg.ParseLock(b, p.Schemas)
	if err != nil {
		return nil, "", refuse(422, "bad_lock", "%v", err)
	}
	if l.Units == nil {
		l.Units = map[string]pkg.LockUnit{}
	}
	if l.Detached == nil {
		l.Detached = map[string]pkg.DetachedUnit{}
	}
	return l, store.FileHash(string(b)), nil
}

// ---------- Status

// Status lists the locked units with their cache check, the detached units with their rows, the updates the index
// offers and the index line. It never uses the network.
func (p *Planner) Status(ctx context.Context) (*Status, error) {
	src, err := p.sources()
	if err != nil {
		return nil, err
	}
	l, _, err := p.liveLock()
	if err != nil {
		return nil, err
	}
	cache := cacheOf(src)
	off := *src
	off.Offline = true
	idx, err := off.Index()
	if err != nil {
		return nil, p.fail(err)
	}
	st := &Status{Installed: []InstalledUnit{}, Detached: []DetachedUnit{}, Updates: []Update{},
		Index: IndexStatus{URL: src.IndexURL, Offline: p.Sources.Offline || p.RequestOnly, RequestOnly: p.RequestOnly}}
	if idx != nil {
		st.Index.Serial = idx.Serial
	}
	st.Index.RefreshedAt = p.RefreshedAt()
	reg := p.reg()
	for _, name := range sortedKeys(l.Units) {
		u := l.Units[name]
		check := "ok"
		if _, _, err := cache.Check(name, u); err != nil {
			if check = pkg.CodeOf(err); check == "" {
				check = "error"
			}
		}
		by := []string{}
		if reg != nil {
			by = append(by, reg.InstalledBy(name)...)
		}
		st.Installed = append(st.Installed, InstalledUnit{Name: name, Kind: u.Kind, Version: u.Version, Source: u.Source, Key: u.Key, Check: check, InstalledBy: by})
		st.Updates = append(st.Updates, p.updates(cache, idx, reg, name, u)...)
	}
	org := pg.OrgFrom(ctx)
	for _, name := range sortedKeys(l.Detached) {
		d := l.Detached[name]
		du := DetachedUnit{Name: name, Kind: d.Kind, Version: d.Version, DetachedAt: d.DetachedAt, Rows: map[string]int64{}}
		for _, m := range d.Models {
			n, err := p.rows(ctx, org, m)
			if err != nil {
				return nil, err
			}
			du.Rows[m] = n
		}
		st.Detached = append(st.Detached, du)
	}
	return st, nil
}

// rows counts a detached model's rows in org (every org when org is ""); 0 when its table does not exist.
func (p *Planner) rows(ctx context.Context, org, model string) (int64, error) {
	if p.Changes == nil || p.Changes.DB == nil {
		return 0, nil
	}
	res, err := p.Changes.DB.Query(ctx, "select to_regclass($1) is not null", store.TableName(model))
	if err != nil {
		return 0, err
	}
	if ok, _ := res.Rows[0][0].(bool); !ok {
		return 0, nil
	}
	if org == "" {
		return store.CountAllOrgs(ctx, p.Changes.DB, model)
	}
	return store.Count(ctx, p.Changes.DB, org, model)
}

// updates is the newest version within the config range (a minor update) and, when newer still, the newest outside
// it (a major one), skipping yanked versions and those this kernel cannot run.
func (p *Planner) updates(cache *pkg.Cache, idx *pkg.Index, reg *meta.Registry, name string, u pkg.LockUnit) []Update {
	if idx == nil {
		return nil
	}
	iu, ok := idx.Units[name]
	if !ok {
		return nil
	}
	rng := configRange(reg, name)
	var minor, major *pkg.IndexVersion
	for i := range iu.Versions {
		v := &iu.Versions[i]
		if v.Yanked || meta.CompareVersions(v.Version, u.Version) <= 0 {
			continue
		}
		if ok, err := pkg.KernelFits(p.Kernel, v.Rangka); err != nil || !ok {
			continue
		}
		fits := true
		if rng != "" {
			fits, _ = pkg.MatchRange(v.Version, rng)
		}
		if fits && (minor == nil || meta.CompareVersions(v.Version, minor.Version) > 0) {
			minor = v
		}
		if !fits && (major == nil || meta.CompareVersions(v.Version, major.Version) > 0) {
			major = v
		}
	}
	changelog := func(v *pkg.IndexVersion) map[string]string {
		if m, _, err := cache.Check(name, pkg.LockUnit{Kind: iu.Kind, Version: v.Version, Tree: v.Tree}); err == nil {
			return m.Changelog
		}
		return nil
	}
	var out []Update
	if minor != nil {
		out = append(out, Update{Name: name, From: u.Version, To: minor.Version, Changelog: changelog(minor)})
	}
	if major != nil && (minor == nil || meta.CompareVersions(major.Version, minor.Version) > 0) {
		out = append(out, Update{Name: name, From: u.Version, To: major.Version, Major: true, Changelog: changelog(major)})
	}
	return out
}

func (p *Planner) reg() *meta.Registry {
	if p.Reg == nil {
		return nil
	}
	return p.Reg()
}

// configRange is config.modules[name] when it is a range the resolver reads, else "".
func configRange(reg *meta.Registry, name string) string {
	if reg == nil || reg.Site == nil {
		return ""
	}
	mods, _ := reg.Site.Config["modules"].(map[string]any)
	r, _ := mods[name].(string)
	if r == "" || pkg.CheckRange(r) != nil {
		return ""
	}
	return r
}

// ---------- Refresh

// Refresh downloads and verifies the index. Request-only answers package_fetch_unavailable (409).
func (p *Planner) Refresh(ctx context.Context) (*pkg.Index, error) {
	src, err := p.sources()
	if err != nil {
		return nil, err
	}
	idx, err := src.Refresh(ctx)
	if err != nil {
		return nil, p.fail(err)
	}
	return idx, nil
}

// ---------- Plan

// plan is one Plan call's state: the lock as it will be written and the config.rk edit.
type plan struct {
	p      *Planner
	ctx    context.Context
	src    *pkg.Sources
	cache  *pkg.Cache
	reg    *meta.Registry
	idx    *pkg.Index
	cur    *pkg.Lock
	next   *pkg.Lock
	cfg    *configEdit
	titles []string
}

// Plan builds the lock and config.rk ops for r, proposes them with source "package" and previews the change set.
// Preview validates; an invalid plan (an overlay conflict, a company model that links to an uninstalled one) is
// returned with status invalid and its conflicts in preview.packages, so the owner sees what to fix.
func (p *Planner) Plan(ctx context.Context, a changeset.Actor, r Request) (*changeset.ChangeSet, error) {
	if len(r.Install)+len(r.Uninstall) == 0 && r.Upgrade == nil {
		return nil, refuse(422, "bad_request", "Pilih paket yang mau dipasang, diperbarui atau dilepas")
	}
	if len(r.Install) > 0 && len(r.Uninstall) > 0 {
		// what an uninstall detaches is computed from the live registry, which does not know this plan's installs
		return nil, refuse(422, "bad_request", "Pasang dan lepas paket dalam dua rencana terpisah")
	}
	if err := checkOverlap(r); err != nil {
		return nil, err
	}
	// the cheap refusals first: nothing is fetched or extracted for a caller who cannot propose
	if err := p.canPropose(ctx, a); err != nil {
		return nil, err
	}
	src, err := p.sources()
	if err != nil {
		return nil, err
	}
	if r.Offline {
		src.Offline = true
	}
	cur, base, err := p.liveLock()
	if err != nil {
		return nil, err
	}
	reg := p.reg()
	if reg == nil {
		return nil, errors.New("packages: no registry")
	}
	idx, err := src.Index()
	if err != nil {
		return nil, p.fail(err)
	}
	cfgText, hasCfg := configText(reg)
	if !hasCfg && (len(r.Install)+len(r.Uninstall) > 0 || r.To != "") {
		return nil, refuse(422, "catalogue_no_config", "Situs ini tidak punya config.rk")
	}
	pl := &plan{p: p, ctx: ctx, src: src, cache: cacheOf(src), reg: reg, idx: idx, cur: cur, next: cur.Clone(), cfg: newConfigEdit(reg)}
	if pl.next.Units == nil {
		pl.next.Units = map[string]pkg.LockUnit{}
	}
	if pl.next.Detached == nil {
		pl.next.Detached = map[string]pkg.DetachedUnit{}
	}
	if err := pl.install(r.Install); err != nil {
		return nil, err
	}
	if r.Upgrade != nil {
		if err := pl.upgrade(r.Upgrade, r.To); err != nil {
			return nil, err
		}
	} else if r.To != "" {
		return nil, refuse(422, "bad_request", "to hanya berlaku bersama satu nama di upgrade")
	}
	if err := pl.uninstall(r.Uninstall); err != nil {
		return nil, err
	}
	if idx != nil && (len(pl.titles) > 0) {
		pl.next.Index = pkg.LockIndex{URL: src.IndexURL, Serial: idx.Serial}
	}
	if err := pl.next.Validate(); err != nil {
		return nil, refuse(422, "bad_lock", "%v", err)
	}
	ops := []any{lockOp(pl.next, base)}
	if patch := pl.cfg.patch(); len(patch) > 0 {
		ops = append(ops, configOp(patch, cfgText))
	}
	return p.propose(ctx, a, strings.Join(pl.titles, "; "), "Dari halaman Paket", ops)
}

// PlanLocal proposes installing an unsigned local unit the caller has already stored in the cache (contract 0004 §8
// dev mode, CLI only: `rangka install --allow-unsigned <dir|file.rkpkg>`). The lock records u as source local,
// signed: false, and config.rk selects the unit. Nothing else builds such an entry: REST and the Console never
// install unsigned packages, and request-only refuses it. What the unit requires must already be installed; the
// preview's validation says what is missing.
func (p *Planner) PlanLocal(ctx context.Context, a changeset.Actor, name string, u pkg.LockUnit) (*changeset.ChangeSet, error) {
	if p.RequestOnly {
		return nil, refuse(409, pkg.CodeUnsigned, "Mode request-only tidak menerima paket lokal tanpa tanda tangan")
	}
	if u.Source != pkg.SourceLocal || u.Signed == nil || *u.Signed {
		return nil, refuse(422, "bad_request", "%s: entri paket lokal wajib source local, signed: false", name)
	}
	if err := p.canPropose(ctx, a); err != nil {
		return nil, err
	}
	cur, base, err := p.liveLock()
	if err != nil {
		return nil, err
	}
	reg := p.reg()
	if reg == nil {
		return nil, errors.New("packages: no registry")
	}
	cfgText, hasCfg := configText(reg)
	if !hasCfg {
		return nil, refuse(422, "catalogue_no_config", "Situs ini tidak punya config.rk")
	}
	if app := reg.App[name]; app != nil && !reg.IsPackage(name) {
		return nil, refuse(422, "bad_request", "%s sudah ada sebagai folder unit di situs ini", name)
	}
	next := cur.Clone()
	if next.Units == nil {
		next.Units = map[string]pkg.LockUnit{}
	}
	if next.Detached == nil {
		next.Detached = map[string]pkg.DetachedUnit{}
	}
	if old, ok := next.Units[name]; ok && old.Tree == u.Tree && old.Manifest == u.Manifest && old.Source == u.Source {
		return nil, refuse(422, "bad_request", "%s %s yang sama sudah ada di lock", name, u.Version)
	}
	next.Units[name] = u
	delete(next.Detached, name)
	if err := next.Validate(); err != nil {
		return nil, refuse(422, "bad_lock", "%v", err)
	}
	ce := newConfigEdit(reg)
	ce.add(name, u.Kind, u.Version)
	ops := []any{lockOp(next, base)}
	if patch := ce.patch(); len(patch) > 0 {
		ops = append(ops, configOp(patch, cfgText))
	}
	title := "Pasang " + name + " " + u.Version + " (lokal, tanpa tanda tangan)"
	return p.propose(ctx, a, title, "Dari rangka install --allow-unsigned", ops)
}

// checkOverlap refuses a name asked for twice in one plan.
func checkOverlap(r Request) error {
	seen := map[string]string{}
	for verb, names := range map[string][]string{"install": r.Install, "upgrade": r.Upgrade, "uninstall": r.Uninstall} {
		for _, n := range names {
			if v, ok := seen[n]; ok && v != verb {
				return refuse(422, "bad_request", "%s tidak bisa di-%s dan di-%s sekaligus", n, v, verb)
			}
			seen[n] = verb
		}
	}
	return nil
}

// configText is the live config.rk text, which a config.rk patch is pinned to (base), so a selection change made
// between the plan and its apply answers stale_base instead of being lost.
func configText(reg *meta.Registry) (string, bool) {
	if reg == nil || reg.Site == nil || reg.Site.Docs["config.rk"] == nil {
		return "", false
	}
	d := reg.Site.Docs["config.rk"]
	if b, err := os.ReadFile(d.Path); err == nil {
		return string(b), true
	}
	return d.Text, true
}

func configOp(patch []any, text string) map[string]any {
	return map[string]any{"op": "patch", "path": "config.rk", "patch": patch, "base": store.FileHash(text)}
}

// canPropose runs the change-set service's cheap refusals (a sandbox org, a read-only person) before any fetch.
func (p *Planner) canPropose(ctx context.Context, a changeset.Actor) error {
	if p.Changes == nil {
		return errors.New("packages: planner without a change-set service")
	}
	return p.Changes.CanPropose(ctx, a)
}

func lockOp(l *pkg.Lock, base string) map[string]any {
	if base == "" {
		return map[string]any{"op": "create", "path": changeset.LockPath, "content": string(l.Bytes())}
	}
	return map[string]any{"op": "replace", "path": changeset.LockPath, "content": string(l.Bytes()), "base": base}
}

// propose stores the ops as a package change set and previews it.
func (p *Planner) propose(ctx context.Context, a changeset.Actor, title, reason string, ops []any) (*changeset.ChangeSet, error) {
	if p.Changes == nil {
		return nil, errors.New("packages: planner without a change-set service")
	}
	cs, err := p.Changes.ProposeFrom(ctx, a, map[string]any{"title": title, "reason": reason, "ops": ops}, "package")
	if err != nil {
		return nil, err
	}
	got, err := p.Changes.Preview(ctx, a, cs.ID)
	var ce *changeset.Error
	if errors.As(err, &ce) && ce.Code == "invalid" {
		if inv, ok := ce.Detail.(*changeset.ChangeSet); ok {
			return inv, nil
		}
	}
	if err != nil {
		// a preview that broke (not an invalid plan) leaves nothing behind for the owner to clear up
		if derr := p.Changes.Discard(ctx, a, cs.ID); derr != nil {
			return nil, fmt.Errorf("%w (and the proposed change set %s could not be removed: %v)", err, cs.ID, derr)
		}
		return nil, err
	}
	return got, nil
}

// title is a unit's Indonesian title: from the live registry, else the cached unit file, else its name.
func (pl *plan) title(name string, u pkg.LockUnit) string {
	if a := pl.reg.App[name]; a != nil {
		if t := a.Title.Text(); t != "" {
			return t
		}
	}
	if u.Tree != "" {
		dir := filepath.Join(pl.cache.UnitDir(name, u.Version, u.Tree), "unit")
		for _, f := range []string{"module", "app"} {
			if fn := rk.Find(dir, f); fn != "" {
				if d, err := rk.Load(fn); err == nil {
					l := meta.Label{}
					for k, v := range meta.AsMap(meta.AsMap(d.Data)["title"]) {
						if s, ok := v.(string); ok {
							l[k] = s
						}
					}
					if t := l.Text(); t != "" {
						return t
					}
				}
			}
		}
	}
	return name
}

// ensure makes name@version available (cache, bundle, then the network unless offline) and returns its entry.
func (pl *plan) ensure(name, version string) (*pkg.Manifest, pkg.LockUnit, error) {
	m, u, err := pl.src.Ensure(pl.ctx, name, version)
	if err != nil {
		return nil, pkg.LockUnit{}, pl.p.fail(err)
	}
	return m, u, nil
}

func (pl *plan) install(names []string) error {
	var wants []pkg.Want
	wanted := map[string]bool{}
	for _, n := range names {
		if wanted[n] {
			continue
		}
		wanted[n] = true
		if d, ok := pl.cur.Detached[n]; ok { // reinstall: the same version comes back with its tables
			if err := pl.reattach(n); err != nil {
				return err
			}
			pl.cfg.add(n, d.Kind, d.Version)
			pl.titles = append(pl.titles, "Pasang lagi "+pl.title(n, d.LockUnit))
			continue
		}
		if u, ok := pl.cur.Units[n]; ok {
			if pl.reg.IsInstalled(n) {
				return refuse(422, "bad_request", "%s sudah terpasang", pl.title(n, u))
			}
			pl.cfg.add(n, u.Kind, u.Version) // locked as a dependency until now: only the selection changes
			pl.titles = append(pl.titles, "Pasang "+pl.title(n, u))
			continue
		}
		if a := pl.reg.App[n]; a != nil && !pl.reg.IsPackage(n) {
			return refuse(422, "bad_request", "%s sudah ada sebagai folder unit di situs ini; pindahkan dulu (rangka install --adopt)", pl.title(n, pkg.LockUnit{}))
		}
		wants = append(wants, pkg.Want{Name: n})
	}
	if len(wants) == 0 {
		return nil
	}
	res, err := pkg.Resolve(pl.idx, pl.next, wants, pl.p.Kernel)
	if err != nil {
		return pl.p.fail(err)
	}
	for _, name := range sortedKeys(res.Units) {
		u := res.Units[name]
		if old, ok := pl.next.Units[name]; ok && old.Version == u.Version {
			continue
		}
		m, lu, err := pl.ensure(name, u.Version)
		if err != nil {
			return err
		}
		pl.next.Units[name] = lu
		delete(pl.next.Detached, name)
		if wanted[name] {
			pl.cfg.add(name, m.Kind, m.Version)
			pl.titles = append(pl.titles, "Pasang "+pl.title(name, lu))
		}
	}
	return nil
}

// reattach moves a detached unit back to units, with the detached units its manifest requires (an uninstall
// detached them together).
func (pl *plan) reattach(n string) error {
	d, ok := pl.next.Detached[n]
	if !ok {
		return nil
	}
	pl.next.Units[n] = d.LockUnit
	delete(pl.next.Detached, n)
	m, _, err := pl.cache.Check(n, d.LockUnit)
	if err != nil {
		return pl.p.fail(err)
	}
	for _, dep := range sortedKeys(m.Requires) {
		if err := pl.reattach(dep); err != nil {
			return err
		}
	}
	return nil
}

func (pl *plan) upgrade(names []string, to string) error {
	all := len(names) == 0
	if all {
		names = sortedKeys(pl.cur.Units)
	}
	if to != "" {
		if len(names) != 1 || all {
			return refuse(422, "bad_request", "to hanya berlaku bersama satu nama di upgrade")
		}
		if err := pkg.CheckRange(to); err != nil {
			return refuse(422, "bad_request", "rentang %q tidak didukung (pakai x.y.z, =x.y.z, ^x.y atau >=x.y)", to)
		}
	}
	if len(names) == 0 {
		return refuse(422, "bad_request", "Belum ada paket yang terpasang")
	}
	base := pl.next.Clone()
	for _, n := range names {
		if _, ok := pl.cur.Units[n]; !ok {
			return refuse(422, "bad_request", "%s bukan paket yang terpasang", n)
		}
		delete(base.Units, n)
	}
	var wants []pkg.Want
	for _, n := range sortedKeys(pl.next.Units) {
		rng := configRange(pl.reg, n)
		if to != "" && n == names[0] {
			rng = to
		}
		wants = append(wants, pkg.Want{Name: n, Range: rng})
	}
	res, err := pkg.Resolve(pl.idx, base, wants, pl.p.Kernel)
	if err != nil {
		return pl.p.fail(err)
	}
	changed := false
	for _, name := range sortedKeys(res.Units) {
		u := res.Units[name]
		old, had := pl.next.Units[name]
		if had && old.Version == u.Version {
			continue
		}
		_, lu, err := pl.ensure(name, u.Version)
		if err != nil {
			return err
		}
		pl.next.Units[name] = lu
		changed = true
		if had {
			pl.titles = append(pl.titles, fmt.Sprintf("Perbarui %s %s → %s", pl.title(name, lu), old.Version, lu.Version))
		} else {
			pl.titles = append(pl.titles, "Pasang "+pl.title(name, lu))
		}
	}
	if to != "" && pl.cfg.setRange(names[0], to) {
		changed = true
		if len(pl.titles) == 0 {
			pl.titles = append(pl.titles, fmt.Sprintf("Perbarui %s ke %s", pl.title(names[0], pl.next.Units[names[0]]), to))
		}
	}
	if !changed {
		return refuse(422, "bad_request", "Paket sudah versi terbaru yang cocok dengan rentangnya")
	}
	return nil
}

func (pl *plan) uninstall(names []string) error {
	if len(names) == 0 {
		return nil
	}
	named := map[string]bool{}
	for _, n := range names {
		u, ok := pl.cur.Units[n]
		if !ok {
			return refuse(422, "bad_request", "%s bukan paket yang terpasang", n)
		}
		if named[n] {
			continue
		}
		named[n] = true
		if !pl.cfg.names(n) {
			by := neededBy(pl.reg, n)
			if len(by) == 0 {
				return refuse(422, "bad_request", "%s tidak dipilih di config.rk", pl.title(n, u))
			}
			return refuse(422, "bad_request", "%s dipasang karena dibutuhkan %s; lepas itu dulu", pl.title(n, u), strings.Join(by, ", "))
		}
		pl.cfg.remove(n)
	}
	needed := map[string]bool{}
	for _, n := range pl.reg.Closure(pl.cfg.roots()) {
		needed[n] = true
	}
	for n := range named {
		if needed[n] {
			return refuse(422, "bad_request", "%s masih dibutuhkan %s", pl.title(n, pl.cur.Units[n]), strings.Join(neededBy(pl.reg, n), ", "))
		}
	}
	at := pl.p.now().Truncate(time.Second)
	for _, name := range sortedKeys(pl.cur.Units) {
		if needed[name] || !(named[name] || pl.reg.IsInstalled(name)) {
			continue
		}
		u, ok := pl.next.Units[name]
		if !ok {
			continue
		}
		models, err := pl.models(name, u)
		if err != nil {
			return err
		}
		pl.next.Detached[name] = pkg.DetachedUnit{LockUnit: u, DetachedAt: at, Models: models}
		delete(pl.next.Units, name)
		pl.titles = append(pl.titles, "Lepas "+pl.title(name, u))
	}
	return nil
}

// models are a unit's models from its cached manifest (the live registry's list when the manifest has none).
func (pl *plan) models(name string, u pkg.LockUnit) ([]string, error) {
	m, _, err := pl.cache.Check(name, u)
	if err != nil {
		return nil, pl.p.fail(err)
	}
	out := append([]string{}, m.Models...)
	if len(out) == 0 && pl.reg.App[name] != nil {
		out = append(out, pl.reg.App[name].Models...)
	}
	sort.Strings(out)
	return out, nil
}

// neededBy lists the titles of the installed units whose modules or requires name n.
func neededBy(reg *meta.Registry, n string) []string {
	var out []string
	for _, b := range reg.Apps {
		if b.Name == n || !reg.IsInstalled(b.Name) {
			continue
		}
		_, inModules := b.Modules[n]
		_, inRequires := b.Requires[n]
		if inModules || inRequires {
			t := b.Title.Text()
			if t == "" {
				t = b.Name
			}
			out = append(out, t)
		}
	}
	return out
}

// ---------- Purge

// Purge proposes "Hapus data <unit>": the lock without the detached entry, with every reference the purge would
// break removed in the same change set: the dormant overlays of its models (custom/<model>.rk, by file stem or by
// their model key), its app overlay (custom/app.<unit>.rk) and its config.rk numbering keys. Layout entries that
// point at its models are not rewritten (a JSON Patch remove shifts list indexes and a menu may hold more than the
// entry), and an overlay in a legacy extension cannot be deleted by a change set (changeset.json paths are .rk);
// either refuses the plan with 422 purge_refused listing them, so the owner clears them first. Only an operator
// applies a purge (changeset.Service.ApplyPurge, contract 0004 §7 1a).
func (p *Planner) Purge(ctx context.Context, a changeset.Actor, name, confirm string) (*changeset.ChangeSet, error) {
	if name == "" || confirm != name {
		return nil, refuse(422, "bad_request", "Ketik nama paket persis (%s) untuk menghapus datanya", name)
	}
	if err := p.canPropose(ctx, a); err != nil {
		return nil, err
	}
	cur, base, err := p.liveLock()
	if err != nil {
		return nil, err
	}
	d, ok := cur.Detached[name]
	if !ok {
		if _, inst := cur.Units[name]; inst {
			return nil, refuse(409, "purge_refused", "%s masih terpasang; lepas dulu, baru hapus datanya", name)
		}
		return nil, refuse(409, "purge_refused", "%s bukan paket yang dilepas", name)
	}
	reg := p.reg()
	if reg == nil {
		return nil, errors.New("packages: no registry")
	}
	models := map[string]bool{}
	for _, m := range d.Models {
		models[m] = true
	}
	// overlays to delete: a change set deletes only .rk files (changeset.json paths), so an overlay in a legacy
	// extension (.json, .rk.yaml) is left to the owner, like a layout entry
	del, manual := map[string]bool{}, layoutRefs(reg, models)
	overlay := func(doc *rk.Doc) {
		if rel := p.siteRel(doc.Path); strings.HasSuffix(rel, ".rk") {
			del[rel] = true
		} else if rel != "" {
			manual = append(manual, rel)
		}
	}
	for _, stem := range sortedKeys(reg.Overlays) {
		doc := reg.Overlays[stem]
		mn, _ := meta.AsMap(doc.Data)["model"].(string)
		if models[stem] || models[mn] {
			overlay(doc)
		}
	}
	if doc := reg.AppOverlays[name]; doc != nil {
		overlay(doc)
	}
	if len(manual) > 0 {
		msg := fmt.Sprintf("Masih ada yang menunjuk model %s dan tidak bisa dihapus lewat change set; hapus atau ubah dulu, lalu rencanakan lagi: %s", name, strings.Join(manual, "; "))
		// a 422 Detail map is the whole body (api.csFail): the same {error: {code, message}} shape plus the list
		return nil, &changeset.Error{Status: 422, Code: "purge_refused", Msg: msg,
			Detail: map[string]any{"error": map[string]any{"code": "purge_refused", "message": msg, "references": manual}}}
	}
	next := cur.Clone()
	delete(next.Detached, name)
	ops := []any{lockOp(next, base)}
	for _, rel := range sortedKeys(del) {
		ops = append(ops, map[string]any{"op": "delete", "path": rel})
	}
	if text, ok := configText(reg); ok {
		numbering := meta.AsMap(reg.Site.Config["numbering"])
		var patch []any
		for _, m := range sortedKeys(numbering) {
			if models[m] {
				patch = append(patch, map[string]any{"op": "remove", "path": "/numbering/" + m})
			}
		}
		if len(patch) > 0 {
			ops = append(ops, configOp(patch, text))
		}
	}
	title := name
	if reg.App[name] != nil && reg.App[name].Title.Text() != "" {
		title = reg.App[name].Title.Text()
	}
	return p.propose(ctx, a, "Hapus data "+title, "Dari halaman Paket: hapus permanen tabel paket yang dilepas", ops)
}

// siteRel is a site file's change-set path ("" when it is outside the site).
func (p *Planner) siteRel(fn string) string {
	rel, err := filepath.Rel(p.SiteDir, fn)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return ""
	}
	return filepath.ToSlash(rel)
}

// layoutRefs lists "layouts/<file> <path>" for every layout value "model:<m>" naming one of models.
func layoutRefs(reg *meta.Registry, models map[string]bool) []string {
	if reg.Site == nil {
		return nil
	}
	var out []string
	var walk func(file, at string, v any)
	walk = func(file, at string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for _, k := range sortedKeys(x) {
				walk(file, at+"/"+k, x[k])
			}
		case []any:
			for i, e := range x {
				walk(file, fmt.Sprintf("%s/%d", at, i), e)
			}
		case string:
			if m, ok := strings.CutPrefix(x, "model:"); ok {
				if j := strings.IndexAny(m, "/?#"); j >= 0 {
					m = m[:j]
				}
				if models[m] {
					out = append(out, file+" "+strings.TrimPrefix(at, "/"))
				}
			}
		}
	}
	for _, ln := range sortedKeys(reg.Site.Layouts) {
		doc := reg.Site.Layouts[ln]
		file := "layouts/" + filepath.Base(doc.Path)
		walk(file, "", doc.Data)
		// nav.create names models bare
		for i, x := range meta.AsList(meta.AsMap(meta.AsMap(doc.Data)["nav"])["create"]) {
			if m, ok := x.(string); ok && models[m] {
				out = append(out, fmt.Sprintf("%s nav/create/%d", file, i))
			}
		}
	}
	return out
}

// RefreshedAt is when this site's index was last accepted: the mtime of its cached current.json (zero when none),
// the same source Status reports.
func (p *Planner) RefreshedAt() time.Time {
	src, err := p.sources()
	if err != nil {
		return time.Time{}
	}
	fi, err := os.Stat(filepath.Join(src.IndexDir(), "current.json"))
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime().UTC().Truncate(time.Second)
}

// ---------- detached rows

// DetachedRows is the owner's read-only page of a detached model's rows in their org, through the cached model
// definition (contract 0004 §7). A model of no detached unit is 404 not_found.
func (p *Planner) DetachedRows(ctx context.Context, a engine.Actor, model string, limit, offset int) ([]store.Record, int64, error) {
	reg := p.reg()
	if reg == nil || p.Changes == nil || p.Changes.DB == nil {
		return nil, 0, errors.New("packages: no registry or database")
	}
	if _, ok := reg.DetachedModels()[model]; !ok {
		return nil, 0, refuse(404, "not_found", "%s bukan model paket yang dilepas", model)
	}
	m := reg.Models[model]
	if m == nil {
		return nil, 0, refuse(404, "not_found", "%s bukan model paket yang dilepas", model)
	}
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	gone := refuse(404, "not_found", "tabel %s tidak ada lagi", store.TableName(model))
	res, err := p.Changes.DB.Query(ctx, "select to_regclass($1) is not null", store.TableName(model))
	if err != nil {
		return nil, 0, err
	}
	if ok, _ := res.Rows[0][0].(bool); !ok {
		return nil, 0, gone
	}
	n, err := p.rows(ctx, a.Org, model)
	if pg.IsCode(err, "42P01") { // dropped since the check
		return nil, 0, gone
	}
	if err != nil || n == 0 {
		return []store.Record{}, n, err
	}
	rows, err := store.Page(ctx, p.Changes.DB, m, a.Org, limit, offset)
	if pg.IsCode(err, "42P01") {
		return nil, 0, gone
	}
	return rows, n, err
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
