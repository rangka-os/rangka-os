package store

import (
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// DynamicLinkRefs lists every dynamic link of an installed document model (or of its table fields' child rows) whose
// select model field lists model to (contract 0142 §2), in model then field order, as LinkRefs with Dyn set. They feed
// GET /r/{model}/{name}/links only: a delete does not follow dynamic links (contract 0106's limit stands), so they
// are kept out of LinkRefs.
func DynamicLinkRefs(reg *meta.Registry, to string) []LinkRef {
	var out []LinkRef
	dyn := func(m *meta.Model) []*meta.Field {
		var fs []*meta.Field
		for _, f := range m.Fields {
			if f.Type != "dynamic_link" || !IsColumn(f) {
				continue
			}
			if mf := m.Field(f.ModelField()); mf == nil || !IsColumn(mf) {
				continue
			}
			for _, t := range m.DynamicTargets(f) {
				if t == to {
					fs = append(fs, f)
					break
				}
			}
		}
		return fs
	}
	for _, m := range reg.InstalledModels() {
		if m.IsChild || m.IsVirtual() { // contract 0157 §5
			continue
		}
		for _, f := range dyn(m) {
			out = append(out, LinkRef{Model: m, Field: f, Dyn: to})
		}
		for _, t := range m.Fields {
			if t.Type != "table" {
				continue
			}
			if cm := reg.Model(t.Of); cm != nil {
				for _, f := range dyn(cm) {
					out = append(out, LinkRef{Model: m, Table: t, Child: cm, Field: f, Dyn: to})
				}
			}
		}
	}
	return out
}

// dynPred is the extra condition of a dynamic link ref on alias a (the referrer or its child row): its model field
// holds r.Dyn. "" for any other ref.
func dynPred(a string, r LinkRef) string {
	if r.Dyn == "" {
		return ""
	}
	m := r.Model
	if r.Child != nil {
		m = r.Child
	}
	return " and " + linkValue(a, m.Field(r.Field.ModelField())) + " = " + pg.QuoteLiteral(r.Dyn)
}
