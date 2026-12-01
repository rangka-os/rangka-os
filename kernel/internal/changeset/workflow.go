package changeset

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// StateInUse is one group of records a workflow change would strand (contract 0107 §8), in the detail of a
// workflow_state_in_use refusal: Count records of Model, in every organisation, hold Value with Docstatus.
type StateInUse struct {
	Model     string `json:"model"`
	Value     string `json:"value"`
	Docstatus int    `json:"docstatus"`
	Count     int    `json:"count"`
	// Reason: "removed" (the value is no state and no migrate entry maps it), "docstatus" (the state's docstatus is
	// not the records'), "migrate_docstatus" (migrate maps it to a state of another docstatus), "unmapped" (a
	// workflow added to a model with records, and migrate does not map these)
	Reason string `json:"reason"`
}

// workflowInUse refuses (422 workflow_state_in_use) a change whose workflows would strand records, counted in every
// organisation now: a value that is no longer a state and that migrate does not map, a state whose docstatus is not
// that of the records in it, a mapping that would change a record's docstatus, and a workflow added to a model whose
// records migrate does not map. The rules follow the load step (engine.MigrateWorkflows): a value rule first, then
// migrate.docstatus for a value that is empty or no state.
func (s *Service) workflowInUse(ctx context.Context, after *meta.Registry) error {
	if s.DB == nil || s.Reg == nil || s.Reg() == nil || after == nil {
		return nil
	}
	before := s.Reg()
	var names []string
	for n, m := range after.Models {
		if m.Workflow != nil && !m.IsChild {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	var out []StateInUse
	for _, n := range names {
		m1 := after.Models[n]
		w1 := m1.Workflow
		var w0 *meta.Workflow
		if m0 := before.Models[n]; m0 != nil {
			w0 = m0.Workflow
		}
		if w0 != nil && workflowsEqual(w0, w1) {
			continue
		}
		added := w0 == nil || w0.Field != w1.Field
		counts, err := store.StatesInUseBy(ctx, s.DB, n, w1.Field)
		if err != nil {
			return err
		}
		out = append(out, strandedStates(n, w1, added, counts)...)
	}
	if len(out) == 0 {
		return nil
	}
	var parts []string
	for _, x := range out {
		v := x.Value
		if v == "" {
			v = "(kosong)"
		}
		var why string
		switch x.Reason {
		case "docstatus":
			why = fmt.Sprintf("docstatus tahap %s berubah, padahal %d dokumen ada di tahap itu dengan docstatus %d", v, x.Count, x.Docstatus)
		case "migrate_docstatus":
			why = fmt.Sprintf("migrate memindahkan %d dokumen bernilai %s (docstatus %d) ke tahap dengan docstatus lain", x.Count, v, x.Docstatus)
		case "unmapped":
			why = fmt.Sprintf("%d dokumen bernilai %s (docstatus %d) belum dipetakan; tambahkan migrate: {docstatus: {%d: <tahap>}} atau migrate: {%s: <tahap>}", x.Count, v, x.Docstatus, x.Docstatus, v)
		default:
			why = fmt.Sprintf("tahap %s masih dipakai %d dokumen; tambahkan migrate: {%s: <tahap>}", v, x.Count, v)
		}
		parts = append(parts, x.Model+": "+why)
	}
	msg := "Perubahan alur kerja ini meninggalkan dokumen tanpa tahap. " + strings.Join(parts, "; ") + "."
	// a 422 detail map is written as the whole body (the API's csFail): the error envelope with the groups
	return &Error{422, "workflow_state_in_use", msg, map[string]any{"error": map[string]any{"code": "workflow_state_in_use", "message": msg, "states": out}}}
}

// strandedStates applies the rules of workflowInUse to one model's counts (value → docstatus → records).
func strandedStates(model string, w *meta.Workflow, added bool, counts map[string]map[int]int) []StateInUse {
	ds := map[string]int{}
	for _, st := range w.States {
		ds[st.Name] = st.Docstatus
	}
	var values []string
	for v := range counts {
		values = append(values, v)
	}
	sort.Strings(values)
	var out []StateInUse
	for _, v := range values {
		var docs []int
		for d := range counts[v] {
			docs = append(docs, d)
		}
		sort.Ints(docs)
		for _, d := range docs {
			n := counts[v][d]
			if n == 0 {
				continue
			}
			miss := StateInUse{Model: model, Value: v, Docstatus: d, Count: n}
			if sd, ok := ds[v]; ok {
				if sd != d {
					miss.Reason = "docstatus"
					out = append(out, miss)
				}
				continue
			}
			if to, ok := w.Migrate[v]; ok {
				if td, ok := ds[to]; ok && td == d {
					continue
				}
				miss.Reason = "migrate_docstatus"
			}
			if to, ok := w.MigrateDocstatus[d]; ok {
				if td, ok := ds[to]; ok && td == d {
					continue
				}
				miss.Reason = "migrate_docstatus"
			}
			if miss.Reason == "" {
				switch {
				case added:
					miss.Reason = "unmapped"
				case v == "":
					continue // empty values the workflow already had: not this change's doing
				default:
					miss.Reason = "removed"
				}
			}
			out = append(out, miss)
		}
	}
	return out
}

// workflowsEqual reports whether a change leaves a workflow's states, their docstatus, its field and its mapping as
// they were: then no record can be stranded by it.
func workflowsEqual(a, b *meta.Workflow) bool {
	if a.Field != b.Field || len(a.States) != len(b.States) || len(a.Migrate) != len(b.Migrate) || len(a.MigrateDocstatus) != len(b.MigrateDocstatus) {
		return false
	}
	for i := range a.States {
		if a.States[i].Name != b.States[i].Name || a.States[i].Docstatus != b.States[i].Docstatus {
			return false
		}
	}
	for k, v := range a.Migrate {
		if b.Migrate[k] != v {
			return false
		}
	}
	for k, v := range a.MigrateDocstatus {
		if b.MigrateDocstatus[k] != v {
			return false
		}
	}
	return true
}
