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

// Record history retention (contract 0101 §10): lowering config.rk history.retention_days erases the older history at
// the next purge, so a change set that lowers it is high risk (the owner approves it) and its apply is audited as
// history.retention_changed with the old and new value per scope.

// historyDefaultDays is config.rk history.retention_days when it is not set (engine.historyKeepDays).
const historyDefaultDays = 3650

// retentionDays reads history.retention_days of a config map (nil or unset: unset, 0).
func retentionDays(cfg any) int {
	h, _ := meta.AsMap(cfg)["history"].(map[string]any)
	switch v := h["retention_days"].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}

// effectiveDays is the retention an org gets: its own value, else the site's, else the default; at least 30.
func effectiveDays(site, org int) int {
	d := org
	if d == 0 {
		d = site
	}
	if d == 0 {
		d = historyDefaultDays
	}
	if d < 30 {
		d = 30
	}
	return d
}

// retentionChange is one scope ("" = the site, else an org id) whose effective retention moves.
type retentionChange struct {
	Scope    string
	From, To int
}

// retentionChanges compares the effective retention of the site and of every org between two config.rk maps.
func retentionChanges(old, nw map[string]any) []retentionChange {
	os, ns := retentionDays(old), retentionDays(nw)
	var out []retentionChange
	if f, t := effectiveDays(os, 0), effectiveDays(ns, 0); f != t {
		out = append(out, retentionChange{"", f, t})
	}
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
	for _, id := range sorted {
		f := effectiveDays(os, retentionDays(meta.AsMap(meta.AsMap(oo[id])["config"])))
		t := effectiveDays(ns, retentionDays(meta.AsMap(meta.AsMap(no[id])["config"])))
		if f != t {
			out = append(out, retentionChange{id, f, t})
		}
	}
	return out
}

func (c retentionChange) where() string {
	if c.Scope == "" {
		return "config.history.retention_days"
	}
	return "orgs." + c.Scope + ".config.history.retention_days"
}

// assessRetention raises the change set's risk for a lowered retention: high, with the reason that says what is lost.
func assessRetention(a *Assessment, old, nw map[string]any) {
	for _, c := range retentionChanges(old, nw) {
		if c.To < c.From {
			a.raise("high", fmt.Sprintf("lowers %s from %d to %d days: record history older than that is erased at the next purge", c.where(), c.From, c.To))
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

// retentionLowered reports whether going from config.rk text from to text to lowers any effective retention.
func retentionLowered(from, to *string) bool {
	for _, c := range retentionChanges(configMap(from), configMap(to)) {
		if c.To < c.From {
			return true
		}
	}
	return false
}

// auditRetention writes history.retention_changed for every scope whose effective retention an applied config.rk
// change moved (an apply or a revert): who, the scope, old → new.
func (s *Service) auditRetention(ctx context.Context, org string, a Actor, csID string, prev, next *string) error {
	for _, c := range retentionChanges(configMap(prev), configMap(next)) {
		summary := fmt.Sprintf("%s: %d → %d hari (change set %s)", c.where(), c.From, c.To, csID)
		data := map[string]any{"scope": c.Scope, "from": c.From, "to": c.To, "changeset": csID, "lowered": c.To < c.From}
		if err := store.Audit(pg.WithOrg(ctx, ""), s.DB, org, a.ID, "history.retention_changed", "config.rk", summary, data); err != nil {
			return err
		}
	}
	return nil
}
