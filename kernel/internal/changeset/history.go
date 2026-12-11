package changeset

import (
	"context"
	"fmt"
	"sort"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Retention settings whose lowering erases data at the next purge: the record history (contract 0101 §10), Sampah
// (contract 0104 §7) and the audit log (contract 0140). A change set that lowers one is high risk (the owner approves it), and its apply or revert is
// audited (history.retention_changed, trash.retention_changed, audit.retention_changed) with the old and new value
// per scope.

// retention is one config.rk retention_days setting.
type retention struct {
	section  string // the config.rk key: history, trash
	def, min int    // the default when unset, the lowest value the kernel uses
	lost     string // what the next purge removes when it is lowered
	audit    string // the audit kind of an applied change
}

var retentions = []retention{
	{"history", 3650, 30, "record history older than that is erased at the next purge", "history.retention_changed"},       // engine.historyKeepDays
	{"trash", 30, 1, "deleted records older than that leave Sampah for good at the next purge", "trash.retention_changed"}, // engine.trashKeepDays
	// the default is system.rk audit.retention_days when set (auditRetention passes it), else 365; at most 36500
	{"audit", store.AuditRetentionDefaultDays, store.AuditRetentionFloorDays, "audit entries older than that are deleted at the next hourly purge", "audit.retention_changed"},
}

// days reads <section>.retention_days of a config map (nil or unset: unset, 0).
func (r retention) days(cfg any) int {
	h, _ := meta.AsMap(cfg)[r.section].(map[string]any)
	return intOf(h["retention_days"])
}

// intOf reads a whole number of a parsed .rk value (anything else: 0).
func intOf(v any) int {
	switch v := v.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}

// effective is the retention an org gets: its own value, else the site's, else def; at least min.
func (r retention) effective(site, org, def int) int {
	d := org
	if d <= 0 {
		d = site
	}
	if d <= 0 {
		d = def
	}
	if d < r.min {
		d = r.min
	}
	if r.section == "audit" && d > store.AuditRetentionMaxDays {
		d = store.AuditRetentionMaxDays
	}
	return d
}

// retentionChange is one scope ("" = the site, else an org id) whose effective retention moves.
type retentionChange struct {
	retention
	Scope    string
	From, To int
}

// retentionChanges compares the effective retentions of the site and of every org between two config.rk maps. defs
// overrides a section's default (the audit default comes from system.rk); nil keeps the built-in ones.
func retentionChanges(old, nw map[string]any, defs map[string]int) []retentionChange {
	oo, _ := old["orgs"].(map[string]any)
	no, _ := nw["orgs"].(map[string]any)
	ids := map[string]bool{}
	for id := range oo {
		ids[id] = true
	}
	for id := range no {
		ids[id] = true
	}
	sorted := make([]string, 0, len(ids))
	for id := range ids {
		sorted = append(sorted, id)
	}
	sort.Strings(sorted)
	var out []retentionChange
	for _, r := range retentions {
		def := r.def
		if d := defs[r.section]; d > 0 {
			def = d
		}
		os, ns := r.days(old), r.days(nw)
		if f, t := r.effective(os, 0, def), r.effective(ns, 0, def); f != t {
			out = append(out, retentionChange{r, "", f, t})
		}
		for _, id := range sorted {
			f := r.effective(os, r.days(meta.AsMap(meta.AsMap(oo[id])["config"])), def)
			t := r.effective(ns, r.days(meta.AsMap(meta.AsMap(no[id])["config"])), def)
			if f != t {
				out = append(out, retentionChange{r, id, f, t})
			}
		}
	}
	return out
}

func (c retentionChange) where() string {
	if c.Scope == "" {
		return "config." + c.section + ".retention_days"
	}
	return "orgs." + c.Scope + ".config." + c.section + ".retention_days"
}

// assessRetention raises the change set's risk for a lowered retention: high, with the reason that says what is lost.
// defs are the defaults system.rk sets (retentionDefaults).
func assessRetention(a *Assessment, old, nw map[string]any, defs map[string]int) {
	for _, c := range retentionChanges(old, nw, defs) {
		if c.To < c.From {
			a.raise("high", fmt.Sprintf("lowers %s from %d to %d days: %s", c.where(), c.From, c.To, c.lost))
		}
	}
}

// configMap reads config.rk text (nil or unreadable: empty).
func configMap(t *string) map[string]any {
	if t == nil {
		return map[string]any{}
	}
	d, err := rk.LoadBytes("config.rk", []byte(*t))
	if err != nil {
		return map[string]any{}
	}
	return meta.AsMap(d.Data)
}

// retentionLowered reports whether going from config.rk text from to text to lowers any effective retention, with the
// defaults system.rk sets (retentionDefaults).
func retentionLowered(from, to *string, defs map[string]int) bool {
	for _, c := range retentionChanges(configMap(from), configMap(to), defs) {
		if c.To < c.From {
			return true
		}
	}
	return false
}

// auditRetention writes <section>.retention_changed for every scope whose effective retention an applied config.rk
// change moved (an apply or a revert): who, the scope, old → new.
func (s *Service) auditRetention(ctx context.Context, org string, a Actor, csID string, prev, next *string) error {
	defs := s.retentionDefaults()
	for _, c := range retentionChanges(configMap(prev), configMap(next), defs) {
		summary := fmt.Sprintf("%s: %d → %d hari (change set %s)", c.where(), c.From, c.To, csID)
		data := map[string]any{"scope": c.Scope, "from": c.From, "to": c.To, "changeset": csID, "lowered": c.To < c.From}
		if err := store.Audit(pg.WithOrg(ctx, ""), s.DB, org, a.ID, c.audit, "config.rk", summary, data); err != nil {
			return err
		}
	}
	return nil
}

// retentionDefaults are the retention defaults a system.rk map sets: audit.retention_days (contract 0140 §1) for the
// audit section. nil when it sets none (the built-in defaults apply).
func retentionDefaults(system map[string]any) map[string]int {
	a, _ := meta.AsMap(system)["audit"].(map[string]any)
	if d := intOf(a["retention_days"]); d > 0 {
		return map[string]int{"audit": store.ClampAuditRetention(d)}
	}
	return nil
}

// retentionDefaults of the live registry's system.rk.
func (s *Service) retentionDefaults() map[string]int {
	if s.Reg == nil {
		return nil
	}
	reg := s.Reg()
	if reg == nil {
		return nil
	}
	if d := intOf(reg.SystemConfig("audit.retention_days")); d > 0 {
		return map[string]int{"audit": store.ClampAuditRetention(d)}
	}
	return nil
}
