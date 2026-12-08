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

// Retention settings whose lowering erases data at the next purge: the record history (contract 0101 §10) and Sampah
// (contract 0104 §7). A change set that lowers one is high risk (the owner approves it), and its apply or revert is
// audited (history.retention_changed, trash.retention_changed) with the old and new value per scope.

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
}

// days reads <section>.retention_days of a config map (nil or unset: unset, 0).
func (r retention) days(cfg any) int {
	h, _ := meta.AsMap(cfg)[r.section].(map[string]any)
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

// effective is the retention an org gets: its own value, else the site's, else the default; at least min.
func (r retention) effective(site, org int) int {
	d := org
	if d == 0 {
		d = site
	}
	if d == 0 {
		d = r.def
	}
	if d < r.min {
		d = r.min
	}
	return d
}

// retentionChange is one scope ("" = the site, else an org id) whose effective retention moves.
type retentionChange struct {
	retention
	Scope    string
	From, To int
}

// retentionChanges compares the effective retentions of the site and of every org between two config.rk maps.
func retentionChanges(old, nw map[string]any) []retentionChange {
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
		os, ns := r.days(old), r.days(nw)
		if f, t := r.effective(os, 0), r.effective(ns, 0); f != t {
			out = append(out, retentionChange{r, "", f, t})
		}
		for _, id := range sorted {
			f := r.effective(os, r.days(meta.AsMap(meta.AsMap(oo[id])["config"])))
			t := r.effective(ns, r.days(meta.AsMap(meta.AsMap(no[id])["config"])))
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
func assessRetention(a *Assessment, old, nw map[string]any) {
	for _, c := range retentionChanges(old, nw) {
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

// retentionLowered reports whether going from config.rk text from to text to lowers any effective retention.
func retentionLowered(from, to *string) bool {
	for _, c := range retentionChanges(configMap(from), configMap(to)) {
		if c.To < c.From {
			return true
		}
	}
	return false
}

// auditRetention writes <section>.retention_changed for every scope whose effective retention an applied config.rk
// change moved (an apply or a revert): who, the scope, old → new.
func (s *Service) auditRetention(ctx context.Context, org string, a Actor, csID string, prev, next *string) error {
	for _, c := range retentionChanges(configMap(prev), configMap(next)) {
		summary := fmt.Sprintf("%s: %d → %d hari (change set %s)", c.where(), c.From, c.To, csID)
		data := map[string]any{"scope": c.Scope, "from": c.From, "to": c.To, "changeset": csID, "lowered": c.To < c.From}
		if err := store.Audit(pg.WithOrg(ctx, ""), s.DB, org, a.ID, c.audit, "config.rk", summary, data); err != nil {
			return err
		}
	}
	return nil
}
