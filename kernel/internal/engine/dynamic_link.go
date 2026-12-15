package engine

import (
	"fmt"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// dynamicLinkIssue checks the value of dynamic link f in rec (a record or a child row) when its model field is a
// select (contract 0142 §2): a value needs a model picked, the picked model must be installed, and the record must
// exist in it. The target is held for key share like a link's (contract 0106 §6). A dynamic link with a data model
// field, or none, is a text column as before and is not checked. A model the select does not list is the select's
// own bad_option, so it raises nothing here.
func (o *op) dynamicLinkIssue(m *meta.Model, rec store.Record, f *meta.Field, path string) (*Issue, error) {
	v := str(rec[f.Name])
	targets := m.DynamicTargets(f)
	if v == "" || targets == nil {
		return nil, nil
	}
	mf := m.Field(f.ModelField())
	picked := str(rec[mf.Name])
	if picked == "" {
		return &Issue{Field: path, Code: "dynamic_model_missing", Message: fmt.Sprintf("%s: pilih %s dulu", labelOr(f), lowerFirst(labelOr(mf)))}, nil
	}
	to := m.DynamicTo(f, rec)
	if to == "" {
		return nil, nil
	}
	tm := o.registry().Model(to)
	if tm == nil || tm.IsChild {
		return &Issue{Field: path, Code: "dynamic_model_unknown", Message: fmt.Sprintf("%s: %s tidak terpasang di usaha ini", labelOr(f), optionLabel(mf, to))}, nil
	}
	ok, err := store.LockForKey(o.ctx, o.tx, o.actor.Org, tm.Name, v)
	if err != nil {
		return nil, err
	}
	if !ok {
		return &Issue{Field: path, Code: "link_not_found", Message: fmt.Sprintf("%s: %s %s tidak ditemukan", labelOr(f), tm.Label.Text(), v)}, nil
	}
	return nil, nil
}

// dynamicField is f as a link into the model row picks (contract 0142): a copy with Type link and To set, so code
// that follows links (titles, search, print) treats it as one. Nil when f is not a dynamic link with a select model
// field, or row picks no installed document model.
func (e *Engine) dynamicField(m *meta.Model, f *meta.Field, row map[string]any) *meta.Field {
	if f.Type != "dynamic_link" {
		return nil
	}
	to := m.DynamicTo(f, row)
	if to == "" {
		return nil
	}
	if tm := e.Reg().Model(to); tm == nil || tm.IsChild {
		return nil
	}
	lf := *f
	lf.Type, lf.To = "link", to
	return &lf
}

// DynamicTo is the installed document model dynamic link f of m points at in rec, "" when none (contract 0142): for
// callers outside the engine that resolve link titles (exports).
func (e *Engine) DynamicTo(m *meta.Model, f *meta.Field, rec map[string]any) string {
	if lf := e.dynamicField(m, f, rec); lf != nil {
		return lf.To
	}
	return ""
}

// optionLabel is the label of option value of select f, or the value when f does not list it.
func optionLabel(f *meta.Field, value string) string {
	if o := f.Option(value); o != nil && o.Label.Text() != "" {
		return o.Label.Text()
	}
	return value
}
