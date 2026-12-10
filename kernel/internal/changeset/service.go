// Package changeset implements change sets (changeset.json): the only way Rangka AI and the Console change
// a running installation. A change set is proposed, validated on a temporary copy of the metadata,
// previewed (DDL that would run, records affected), approved by a person, applied (files written, database
// migrated, metadata reloaded live, audited, announced over SSE) and can be reverted.
package changeset

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Op is one file operation.
type Op struct {
	Op      string           `json:"op"`
	Path    string           `json:"path"`
	Content string           `json:"content,omitempty"`
	Patch   []map[string]any `json:"patch,omitempty"`
	// Base is store.FileHash of the file text the op was computed from (contract 0014 §5). When set, the op
	// only runs while the file still has that text: otherwise validate, preview and apply answer stale_base.
	Base string `json:"base,omitempty"`
}

// Author proposed the change set.
type Author struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Model string `json:"model,omitempty"`
}

// Event is one status change.
type Event struct {
	Status string `json:"status"`
	At     string `json:"at"`
	By     string `json:"by"`
	Note   string `json:"note,omitempty"`
}

// Validation holds validator output for the changed metadata.
type Validation struct {
	Errors   []meta.Item `json:"errors"`
	Warnings []meta.Item `json:"warnings"`
}

// Preview is a dry run on a copy.
type Preview struct {
	Files      []FileDiff       `json:"files"`
	Migrations []string         `json:"migrations"`
	Affected   map[string]int64 `json:"affected"`
	Reversible bool             `json:"reversible"`
	Notes      []string         `json:"notes,omitempty"`
	// Modules is the difference in installed units a config.rk change makes (contract 0032 §3); nil otherwise.
	Modules *ModulesDiff `json:"modules,omitempty"`
	// Requires lists the auth fields still unset for the connectors this change installs (contract 0017 §4). The
	// change can be applied; each connector stays needs_auth until a person sets them. Never a value.
	Requires []Requirement `json:"requires,omitempty"`
	// LockedFlows lists installed company flows that write a field this change newly locks for some roles
	// (read_only_for/hidden_for; audit flow-locked F4). The change is at least medium.
	LockedFlows []LockedFlowWrite `json:"locked_flows,omitempty"`
	// Packages is the upgrade plan of a change set that writes rangka.lock (contract 0004 §6); nil otherwise.
	Packages *PackagesDiff `json:"packages,omitempty"`
	// Patches are the data patches the apply would run in the change set's org, with the rehearsal's numbers
	// (contract 0134 §5); nil when none is pending.
	Patches []store.PatchRun `json:"patches,omitempty"`
}

// Requirement is one auth field a newly installed connector still needs.
type Requirement struct {
	Connector string `json:"connector"`
	Field     string `json:"field"`
	Label     any    `json:"label,omitempty"`
	Secret    bool   `json:"secret"`
	// Source is "host" for a host connector's field (contract 0063 §2): the host sets it, never the owner
	Source string `json:"source,omitempty"`
}

// ModulesDiff lists the units a change installs (the whole closure) and removes, the rows each removed model holds
// in all organisations, and the units that leave config but stay installed because another unit requires them.
type ModulesDiff struct {
	Added   []string         `json:"added"`
	Removed []string         `json:"removed"`
	Rows    map[string]int64 `json:"rows"`
	Kept    []KeptUnit       `json:"kept"`
	// Submitted counts the submitted documents (docstatus 1) of each removed model that has any: the apps still
	// installed no longer see them once the unit is removed (audit 14 Nov L1).
	Submitted map[string]int64 `json:"submitted,omitempty"`
}

// KeptUnit is a unit config no longer names that stays installed.
type KeptUnit struct {
	Name       string   `json:"name"`
	RequiredBy []string `json:"required_by"`
}

// FileDiff is a file's full text before and after (null when absent), for diffs.
type FileDiff struct {
	Path   string  `json:"path"`
	Before *string `json:"before"`
	After  *string `json:"after"`
}

// ChangeSet follows changeset.json.
type ChangeSet struct {
	ID         string      `json:"id"`
	Title      string      `json:"title"`
	Reason     string      `json:"reason,omitempty"`
	Author     Author      `json:"author"`
	Source     string      `json:"source,omitempty"` // "ai" from the embedded assistant (contract 0020), "catalogue" from the catalogue (0036)
	Org        string      `json:"org,omitempty"`
	Ops        []Op        `json:"ops"`
	Layers     []int       `json:"layers"`
	Risk       string      `json:"risk"`
	Status     string      `json:"status"`
	Validation *Validation `json:"validation,omitempty"`
	Preview    *Preview    `json:"preview,omitempty"`
	History    []Event     `json:"history"`
	// ApprovableBy lists the roles that may approve this change set; computed on every return, not stored.
	ApprovableBy []string `json:"approvable_by"`
	CreatedAt    string   `json:"created_at,omitempty"`
	UpdatedAt    string   `json:"updated_at,omitempty"`
	previous     map[string]*string
	applied      map[string]string // path -> store.FileHash of the text Apply wrote, "" when it deleted the file
	// loaded is the status as read from the database: a step saves only while the row still has it, so a step that
	// loaded the change set before another one moved it on does not write its status back (apply-rows audit note 2)
	loaded string
	// restore marks the change set checkRevert validates: the ops put back a revert's files (sandbox restore)
	restore bool
}

// Actor is who acts on a change set.
type Actor struct {
	ID    string
	Org   string
	Roles []string
	Human bool   // a person with a browser session (approval needs one)
	Kind  string // user, ai, console, cli (author kind for proposals)
	// Assistant is the embedded assistant acting for the person (auth Via ai): it proposes, never applies
	Assistant bool
	// Pin is a cashier's PIN session on a paired device (contract 0058 §2): it approves and applies nothing
	Pin bool
}

// Error carries an HTTP status.
type Error struct {
	Status int
	Code   string
	Msg    string
	Detail any
}

func (e *Error) Error() string { return e.Msg }

// Service runs change sets against the installation's directories.
type Service struct {
	DB                              *pg.Pool
	AppsDir, SiteDir, ConnectorsDir string
	ModulesDir                      string // default: modules next to AppsDir (contract 0001)
	Schemas                         *schema.Set
	Reg                             func() *meta.Registry
	Reload                          func(ctx context.Context) error // re-read dirs, migrate, swap the registry
	Now                             func() time.Time
	// Requires lists the unset auth fields of the connectors a change installs (contract 0017 §4); nil = none.
	// before is the live registry, after the change's copy (which has no connector files of its own).
	Requires func(ctx context.Context, org string, before, after *meta.Registry) []Requirement
	// ReadOnly says why a person may not decide (contract 0028 §4: past the plan's people limit a person is
	// read-only and decides nothing); "" when they may. Nil = no plan check.
	ReadOnly func(personID string) string
	// ConnectorState is a connector's effective state in an org (contract 0033 §3: needs_auth, untested or
	// tested); Apply refuses flows that use a company connector that is not tested. Nil = no check.
	ConnectorState func(ctx context.Context, org, connector string) (string, error)
	// HostUnavailable lists the host connectors (contract 0063 §2) the change installs (installed in after, not in
	// before) that this kernel does not serve (RANGKA_HOST_CONNECTORS does not name them); validate refuses each
	// with connector_host_unavailable. Nil = no check.
	HostUnavailable func(before, after *meta.Registry) []string
	// OnProposed runs after a change set is saved as proposed (contract 0066 as built: kernel.changeset.proposed). It
	// cannot fail the proposal. Nil = nothing.
	OnProposed func(ctx context.Context, cs *ChangeSet, a Actor)
	// Packages loads a site's rangka.lock and returns the loader's units from the read-only package cache, trusting the
	// site's system.rk packages.keys (pkg.SitePackages; contract 0004 §3, §4). check calls it on the sandbox's site, so
	// a change set is validated with the lock and keys it writes. Nil = no packages.
	Packages PackageUnits
	// Backup writes a verified archive of the whole installation and returns its path; a purge takes one before it
	// drops anything (contract 0004 §7). Nil = purge is refused.
	Backup func(ctx context.Context) (string, error)
	// RequestOnly is a kernel run with --request-only (contract 0040 §1). Purge apply needs an operator in every mode
	// (ApplyPurge); package planning reads it (contract 0004 §11).
	RequestOnly bool
	// KernelVersion is this kernel's version, checked against each package's rangka range (kernel_too_old); "" or
	// "dev" meets every range.
	KernelVersion string
	// Hooks reports whether this kernel registers a hook (engine.Hooks), checked against each package's manifest
	// hooks (hook_unavailable). Nil = no check.
	Hooks func(name string) bool
	// UsedConnectors lists the connectors a registry uses (a flow triggers or calls it, notify or config.connectors
	// names it), for the unofficial-connector risk rule (contract 0079 §1); nil = none known.
	UsedConnectors func(reg *meta.Registry) []string
	// ScriptCheck compiles a script with the kernel's QuickJS build (contract 0108 §2): line and message of a syntax
	// error, both zero when it compiles; err when the check itself could not run. nil = not checked.
	ScriptCheck func(ctx context.Context, src string) (line int, msg string, err error)
	mu          sync.Mutex
}

func (s *Service) now() string {
	t := time.Now()
	if s.Now != nil {
		t = s.Now()
	}
	return t.UTC().Format(time.RFC3339)
}

func newID() string {
	const al = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 10)
	rand.Read(b)
	for i := range b {
		b[i] = al[int(b[i])%len(al)]
	}
	return "cs_" + string(b)
}

// ---------- paths and files

type roots struct {
	apps, site, connectors, modules string
	// pkgs are the units the live registry loads from the package cache: their files are read-only (contract 0004 §5)
	pkgs map[string]bool
}

// live are the roots apply, propose and revert write through. Their pkgs are the live registry's package units, never
// narrowed with pinnedAfter: whatever lock a change set writes, the files of a unit the live site loads from the cache
// stay read-only here (contract 0004 §5), which is what refuses a change set that swaps a package for a fork of it.
// Only Revert narrows them, with pinnedBy and the lock it restores.
func (s *Service) live() roots {
	return roots{apps: s.AppsDir, site: s.SiteDir, connectors: s.ConnectorsDir, modules: s.modulesDir(), pkgs: s.packageNames()}
}

// packageNames are the units the live registry loaded from the package cache, installed or detached.
func (s *Service) packageNames() map[string]bool {
	if s.Reg == nil || s.Reg() == nil {
		return nil
	}
	reg := s.Reg()
	var out map[string]bool
	for _, a := range reg.Apps {
		if reg.IsPackage(a.Name) {
			if out == nil {
				out = map[string]bool{}
			}
			out[a.Name] = true
		}
	}
	return out
}

// lockAfter is the text of rangka.lock the ops leave: the last create or replace (nil after a delete); found is false
// when no op touches the lock.
func lockAfter(ops []Op) (text *string, found bool) {
	for _, op := range ops {
		if op.Path != LockPath {
			continue
		}
		switch op.Op {
		case "create", "replace":
			c := op.Content
			text, found = &c, true
		case "delete":
			text, found = nil, true
		}
	}
	return text, found
}

// pinnedAfter narrows the sandbox's pkgs to the units the lock the ops leave still pins, for a unit no op writes:
// package_read_only guards a unit the lock pins before and after the change, so a change set that moves a unit into
// the lock may delete its directory copy (adopt, contract 0004 §10). A unit any op creates, replaces or patches a file
// of stays guarded, so the sandbox may only delete: a change set cannot drop a package and write a fork of it in its
// place. (The live roots already refuse that, because they are never narrowed; this is a second guard.) A revert,
// which restores the copy the restored lock no longer pins, narrows with pinnedBy instead (sandbox, restore).
func pinnedAfter(pkgs map[string]bool, ops []Op) map[string]bool {
	if len(pkgs) == 0 {
		return pkgs
	}
	text, found := lockAfter(ops)
	if !found {
		return pkgs
	}
	out := pinnedBy(pkgs, text)
	for n := range pkgs {
		if out[n] {
			continue
		}
		for _, op := range ops {
			if op.Op != "delete" && unitPath(op.Path) && strings.SplitN(op.Path, "/", 3)[1] == n {
				out[n] = true
				break
			}
		}
	}
	return out
}

// pinnedBy keeps the names of pkgs the lock text pins, installed or detached; an unreadable lock keeps them all.
func pinnedBy(pkgs map[string]bool, text *string) map[string]bool {
	l, err := parseLock(textBytes(text))
	if err != nil {
		return pkgs
	}
	out := map[string]bool{}
	for n := range pkgs {
		_, u := l.Units[n]
		_, d := l.Detached[n]
		if u || d {
			out[n] = true
		}
	}
	return out
}

// modulesDir is ModulesDir, else the modules directory next to the apps directory (created by the first
// change set that adds a module).
func (s *Service) modulesDir() string {
	if s.ModulesDir != "" {
		return s.ModulesDir
	}
	return filepath.Join(filepath.Dir(filepath.Clean(s.AppsDir)), "modules")
}

// file maps a change-set path to a file under the roots. A file of a package unit is refused (package_read_only):
// it lives in the read-only cache, and the company changes its models through custom/<model>.rk.
func (r roots) file(p string) (string, error) {
	if err := r.readOnly(p); err != nil {
		return "", err
	}
	switch {
	case strings.HasPrefix(p, "apps/"):
		return filepath.Join(r.apps, filepath.FromSlash(strings.TrimPrefix(p, "apps/"))), nil
	case strings.HasPrefix(p, "modules/"):
		if r.modules == "" {
			return "", fmt.Errorf("no modules directory configured for %s", p)
		}
		return filepath.Join(r.modules, filepath.FromSlash(strings.TrimPrefix(p, "modules/"))), nil
	case strings.HasPrefix(p, "connectors/x_"): // a company connector lives in the site (contract 0033 §2)
		if r.site == "" {
			return "", fmt.Errorf("no site directory configured for %s", p)
		}
		stem := strings.TrimSuffix(strings.TrimPrefix(p, "connectors/"), ".rk")
		return filepath.Join(r.site, "connectors", stem, "connector.rk"), nil
	case strings.HasPrefix(p, "connectors/"):
		if r.connectors == "" {
			return "", fmt.Errorf("no connectors directory configured for %s", p)
		}
		stem := strings.TrimSuffix(strings.TrimPrefix(p, "connectors/"), ".rk")
		if alt := filepath.Join(r.connectors, stem, "connector.rk"); fileExists(alt) {
			return alt, nil
		}
		return filepath.Join(r.connectors, stem+".rk"), nil
	}
	if r.site == "" {
		return "", fmt.Errorf("no site directory configured for %s", p)
	}
	return filepath.Join(r.site, filepath.FromSlash(p)), nil
}

// readOnly refuses a path under apps/<u>/ or modules/<u>/ when <u> is a package unit.
func (r roots) readOnly(p string) error {
	if !unitPath(p) || len(r.pkgs) == 0 {
		return nil
	}
	parts := strings.SplitN(p, "/", 3)
	if len(parts) < 2 || !r.pkgs[parts[1]] {
		return nil
	}
	model := "<model>"
	if len(parts) == 3 && strings.HasPrefix(parts[2], "models/") {
		model = strings.TrimSuffix(pathBase(parts[2]), ".rk")
	}
	return &Error{422, "package_read_only", "Berkas paket hanya-baca; ubah model lewat custom/" + model + ".rk (" + p + " milik paket " + parts[1] + ").",
		map[string]any{"path": p, "unit": parts[1]}}
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func readFile(p string) (*string, error) {
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s := string(b)
	return &s, nil
}

// writeFile writes atomically (temp file + rename); nil content deletes the file.
func writeFile(p string, content *string) error {
	if content == nil {
		err := os.Remove(p)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".rk-tmp"
	if err := os.WriteFile(tmp, []byte(*content), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func copyDir(src, dst string) error { return copyDirSkip(src, dst, nil) }

// siteSkip are the site's top-level folders a sandbox never copies, as backup.Write leaves them out of an archive:
// uploads and backup archives are not metadata and can be large.
var siteSkip = map[string]bool{"data": true, "backups": true}

// copyDirSkip is copyDir without the top-level entries named in skip.
func copyDirSkip(src, dst string, skip map[string]bool) error {
	if src == "" {
		return nil
	}
	root, err := filepath.EvalSymlinks(src)
	if err != nil {
		return err
	}
	return copyTree(root, dst, map[string]bool{}, skip)
}

// copyTree copies the directory dir into dst, following symlinks to files and directories. active holds the
// resolved directories on the current path, so a link back to an ancestor is skipped instead of looping.
// skip names entries of dir itself (not of its subfolders) to leave out.
func copyTree(dir, dst string, active map[string]bool, skip map[string]bool) error {
	if active[dir] {
		return nil
	}
	active[dir] = true
	defer delete(active, dir)
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if skip[e.Name()] {
			continue
		}
		p := filepath.Join(dir, e.Name())
		target := filepath.Join(dst, e.Name())
		st, err := os.Stat(p) // follows a symlink
		if err != nil {
			return err
		}
		if st.IsDir() {
			if e.Name() == ".git" || e.Name() == "node_modules" {
				continue
			}
			real, err := filepath.EvalSymlinks(p)
			if err != nil {
				return err
			}
			if err := copyTree(real, target, active, nil); err != nil {
				return err
			}
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.WriteFile(target, b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// result computes the new text of every op's file under r (nil = deleted). An op whose base no longer matches
// its file on disk answers stale_base (*Error, 409).
func (r roots) result(ops []Op) (map[string]*string, error) {
	out := map[string]*string{}
	for i, op := range ops {
		f, err := r.file(op.Path)
		if err != nil {
			return nil, err
		}
		cur, err := readFile(f)
		if err != nil {
			return nil, err
		}
		if op.Base != "" && (cur == nil || store.FileHash(*cur) != op.Base) {
			return nil, staleBase(op.Path)
		}
		if prev, ok := out[op.Path]; ok {
			cur = prev
		}
		switch op.Op {
		case "create":
			if cur != nil && op.Path == LockPath { // another package change set wrote the lock first
				return nil, staleBase(op.Path)
			}
			if cur != nil {
				return nil, fmt.Errorf("op %d: %s already exists; use replace or patch", i, op.Path)
			}
			c := op.Content
			out[op.Path] = &c
		case "replace":
			if cur == nil {
				return nil, fmt.Errorf("op %d: %s does not exist; use create", i, op.Path)
			}
			c := op.Content
			out[op.Path] = &c
		case "delete":
			if cur == nil {
				return nil, fmt.Errorf("op %d: %s does not exist", i, op.Path)
			}
			out[op.Path] = nil
		case "patch":
			if cur == nil {
				return nil, fmt.Errorf("op %d: %s does not exist; use create", i, op.Path)
			}
			if isScriptCode(op.Path) { // contract 0108 §2: code is replaced whole
				return nil, fmt.Errorf("op %d: %s is a script's code; use replace", i, op.Path)
			}
			doc, err := rk.LoadBytes(f, []byte(*cur))
			if err != nil {
				return nil, fmt.Errorf("op %d: %s does not parse: %v", i, op.Path, err)
			}
			data, err := ApplyPatch(doc.Data, op.Patch)
			if err != nil {
				return nil, fmt.Errorf("op %d: %v", i, err)
			}
			url := headerURL(doc.Kind(), data)
			text := rk.Dump(data, doc.Root, url)
			out[op.Path] = &text
		default:
			return nil, fmt.Errorf("op %d: unknown op %q", i, op.Op)
		}
	}
	return out, nil
}

// staleBase is the 409 an op answers when its file changed after the op was computed: applying it would
// silently undo that change (a lost update).
func staleBase(path string) *Error {
	return &Error{409, "stale_base", "Berkas " + path + " sudah berubah sejak perubahan ini dibuat; buat ulang dari kanvas.", map[string]any{"path": path}}
}

// headerURL is the schema URL a re-dumped document declares: 0.5, except an app without modules, which is a
// 0.4 app (contract 0001) and keeps the 0.4 app.json it is checked against.
func headerURL(kind string, data any) string {
	if kind == "" {
		return ""
	}
	if m, ok := data.(map[string]any); kind == "app" && ok {
		if _, has := m["modules"]; !has {
			return schema.Legacy + "app.json"
		}
	}
	return schema.Base + kind + ".json"
}

// sandbox copies the installation into a temp dir and applies the ops there. restore is a revert's restore: its
// read-only units are the ones the restored lock still pins (pinnedBy), as in Revert's live roots.
func (s *Service) sandbox(ops []Op, restore bool) (roots, func(), map[string]*string, error) {
	dir, err := os.MkdirTemp("", "rangka-cs-*")
	if err != nil {
		return roots{}, nil, nil, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	// the package cache is not copied: the sandbox's lock names units in the read-only cache, and a sandbox op can no
	// more write into a package unit than a live one
	r := roots{apps: filepath.Join(dir, "apps"), pkgs: pinnedAfter(s.packageNames(), ops)}
	if text, found := lockAfter(ops); restore && found {
		r.pkgs = pinnedBy(s.packageNames(), text)
	}
	if err := copyDir(s.AppsDir, r.apps); err != nil {
		cleanup()
		return roots{}, nil, nil, err
	}
	r.modules = filepath.Join(dir, "modules") // next to apps, where the validator looks by default
	if st, err := os.Stat(s.modulesDir()); err == nil && st.IsDir() {
		if err := copyDir(s.modulesDir(), r.modules); err != nil {
			cleanup()
			return roots{}, nil, nil, err
		}
	}
	if s.SiteDir != "" {
		r.site = filepath.Join(dir, "site", filepath.Base(s.SiteDir))
		if err := copyDirSkip(s.SiteDir, r.site, siteSkip); err != nil {
			cleanup()
			return roots{}, nil, nil, err
		}
	}
	if s.ConnectorsDir != "" {
		r.connectors = filepath.Join(dir, "connectors")
		if err := copyDir(s.ConnectorsDir, r.connectors); err != nil {
			cleanup()
			return roots{}, nil, nil, err
		}
	}
	files, err := r.result(ops)
	if err != nil {
		cleanup()
		if e, ok := err.(*Error); ok {
			return roots{}, nil, nil, e
		}
		return roots{}, nil, nil, &Error{422, "bad_ops", err.Error(), nil}
	}
	for p, c := range files {
		f, _ := r.file(p)
		if err := writeFile(f, c); err != nil {
			cleanup()
			return roots{}, nil, nil, err
		}
	}
	return r, cleanup, files, nil
}

// ---------- persistence

func (s *Service) save(ctx context.Context, q pg.Querier, cs *ChangeSet, insert bool) error {
	var prev, applied any
	if cs.previous != nil {
		prev = pg.JSON{V: cs.previous}
	}
	if cs.applied != nil {
		applied = pg.JSON{V: cs.applied}
	}
	var val, pre any
	if cs.Validation != nil {
		val = pg.JSON{V: cs.Validation}
	}
	if cs.Preview != nil {
		pre = pg.JSON{V: cs.Preview}
	}
	if insert {
		_, err := q.Query(ctx, `insert into rk_changesets (id, org_id, title, reason, author, ops, layers, risk, status, validation, preview, history, previous, source)
			values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`, cs.ID, cs.Org, cs.Title, cs.Reason, pg.JSON{V: cs.Author}, pg.JSON{V: cs.Ops},
			pg.JSON{V: cs.Layers}, cs.Risk, cs.Status, val, pre, pg.JSON{V: cs.History}, prev, cs.Source)
		if err == nil {
			cs.loaded = cs.Status
		}
		return err
	}
	// risk and layers are saved on every step: preview may raise the risk (a removed unit still holds rows) and apply
	// assesses again, and approve reads the stored risk. The risk only rises in SQL: a step that loaded the change set
	// before a parallel preview raised it does not write the lower risk back (audit changeset-followups 3)
	// and only while the row still has the status this step loaded (apply-rows audit note 2): a preview that loaded
	// before an approve and apply and commits after them would otherwise set applied back to previewed
	res, err := q.Query(ctx, `update rk_changesets set status = $2, validation = $3, preview = $4, history = $5, previous = coalesce($6, previous),
		applied = coalesce($7, applied), layers = $9, updated_at = now(),
		risk = case when array_position(array['low','medium','high'], $8::text) > coalesce(array_position(array['low','medium','high'], risk), 0) then $8::text else risk end
		where id = $1 and ($10::text = '' or status = $10::text) returning id`, cs.ID, cs.Status, val, pre, pg.JSON{V: cs.History}, prev, applied, cs.Risk, pg.JSON{V: cs.Layers}, cs.loaded)
	if err != nil {
		return err
	}
	if len(res.Rows) == 0 {
		return &Error{409, "stale_status", "Change set ini sudah diproses langkah lain sejak dimuat; muat ulang lalu coba lagi.", nil}
	}
	cs.loaded = cs.Status
	return nil
}

func fromRow(m map[string]any) *ChangeSet {
	cs := &ChangeSet{ID: str(m["id"]), Org: str(m["org_id"]), Title: str(m["title"]), Reason: str(m["reason"]), Risk: str(m["risk"]), Status: str(m["status"]), Source: str(m["source"])}
	cs.loaded = cs.Status
	remarshal(m["author"], &cs.Author)
	remarshal(m["ops"], &cs.Ops)
	remarshal(m["layers"], &cs.Layers)
	remarshal(m["history"], &cs.History)
	if m["validation"] != nil {
		cs.Validation = &Validation{}
		remarshal(m["validation"], cs.Validation)
	}
	if m["preview"] != nil {
		cs.Preview = &Preview{}
		remarshal(m["preview"], cs.Preview)
	}
	if m["previous"] != nil {
		remarshal(m["previous"], &cs.previous)
	}
	if m["applied"] != nil {
		remarshal(m["applied"], &cs.applied)
	}
	if cs.Layers == nil {
		cs.Layers = []int{}
	}
	for k, dst := range map[string]*string{"created_at": &cs.CreatedAt, "updated_at": &cs.UpdatedAt} {
		if t, ok := m[k].(time.Time); ok {
			*dst = t.UTC().Format(time.RFC3339)
		}
	}
	return cs
}

func str(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// getByID loads a change set of any org (the operator's purge apply).
func (s *Service) getByID(ctx context.Context, id string) (*ChangeSet, error) {
	res, err := s.DB.Query(ctx, "select * from rk_changesets where id = $1", id)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, &Error{404, "not_found", "change set " + id + " not found", nil}
	}
	cs := fromRow(res.Maps()[0])
	cs.ApprovableBy = s.ApprovableBy(cs)
	return cs, nil
}

// Get loads a change set.
func (s *Service) Get(ctx context.Context, org, id string) (*ChangeSet, error) {
	res, err := s.DB.Query(ctx, "select * from rk_changesets where id = $1 and (org_id = $2 or org_id = '')", id, org)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, &Error{404, "not_found", "change set " + id + " not found", nil}
	}
	cs := fromRow(res.Maps()[0])
	cs.ApprovableBy = s.ApprovableBy(cs)
	return cs, nil
}

// List returns change sets, newest first, optionally by status.
func (s *Service) List(ctx context.Context, org, status string, limit int) ([]*ChangeSet, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	res, err := s.DB.Query(ctx, `select * from rk_changesets where (org_id = $1 or org_id = '') and ($2 = '' or status = $2) order by created_at desc limit $3`, org, status, limit)
	if err != nil {
		return nil, err
	}
	out := []*ChangeSet{}
	for _, m := range res.Maps() {
		cs := fromRow(m)
		cs.ApprovableBy = s.ApprovableBy(cs)
		out = append(out, cs)
	}
	return out, nil
}

func (s *Service) transition(ctx context.Context, cs *ChangeSet, a Actor, status, note string, insert bool) error {
	cs.Status = status
	cs.History = append(cs.History, Event{Status: status, At: s.now(), By: a.ID, Note: note})
	// a step may change the risk (preview raises it when a removed unit still holds rows), so who may approve is
	// recomputed from the risk being saved, never carried over from the load
	cs.ApprovableBy = s.ApprovableBy(cs)
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// approve decides owner_required from the risk it loaded; a parallel preview may have raised it since. The row is
	// locked and checked again in this transaction (audit changeset-followups 3)
	if status == "approved" && !insert {
		res, err := tx.Query(ctx, "select risk, status, history, preview, validation from rk_changesets where id = $1 for update", cs.ID)
		if err != nil {
			return err
		}
		if len(res.Rows) == 1 {
			// the row as it is now, not as this step loaded it: a preview that ran in between wrote its preview and
			// history, and the approval adds to them instead of writing the older ones back (apply-rows audit note 1)
			row := res.Rows[0]
			ev := cs.History[len(cs.History)-1]
			var hist []Event
			remarshal(row[2], &hist)
			cs.History = append(hist, ev)
			cs.Preview, cs.Validation = nil, nil
			if row[3] != nil {
				cs.Preview = &Preview{}
				remarshal(row[3], cs.Preview)
			}
			if row[4] != nil {
				cs.Validation = &Validation{}
				remarshal(row[4], cs.Validation)
			}
			if r := str(res.Rows[0][0]); riskRank[r] > riskRank[cs.Risk] {
				cs.Risk = r
				cs.ApprovableBy = s.ApprovableBy(cs)
			}
			if st := str(res.Rows[0][1]); st != "previewed" {
				return &Error{409, "bad_status", "approve a change set after its preview (it is " + st + ")", nil}
			}
		}
		if cs.Risk == "high" && !hasRole(a, "owner") {
			return &Error{403, "owner_required", "a high-risk change set needs the owner's approval", nil}
		}
	}
	if err := s.save(ctx, tx, cs, insert); err != nil {
		return err
	}
	summary := cs.Title
	if note != "" {
		summary += " — " + note
	}
	if err := store.Audit(ctx, tx, cs.Org, a.ID, "changeset."+status, cs.ID, summary, map[string]any{"risk": cs.Risk, "layers": cs.Layers}); err != nil {
		return err
	}
	if err := store.Notify(ctx, tx, store.Event{Type: "changeset", Org: cs.Org, ID: cs.ID, Status: status}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if fresh, err := s.Get(ctx, cs.Org, cs.ID); err == nil {
		cs.CreatedAt, cs.UpdatedAt = fresh.CreatedAt, fresh.UpdatedAt
	}
	return nil
}
