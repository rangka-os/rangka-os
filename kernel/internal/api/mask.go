package api

import "github.com/rangka-os/rangka-os/kernel/internal/meta"

// maskedSchema is p, field f's schema, as it applies to a caller for whom f is masked (contract 0143): a record holds
// the masked text, a string whatever the field's type; a body may still fill an empty field.
func (b *oaBuilder) maskedSchema(m *meta.Model, f *meta.Field, p map[string]any, input bool) map[string]any {
	if !b.e.FieldMasked(b.a, m, f) {
		return p
	}
	if input {
		p["description"] = joinDesc(p["description"], "Masked for you (contract 0143): a value holding **** is dropped, and an update keeps a value already stored.")
		return p
	}
	return map[string]any{"type": "string",
		"description": joinDesc(p["description"], "Masked for you (contract 0143): its value with the middle replaced by ****, never the value.")}
}

// roleLimited reports whether f is kept from some roles whole or in part (hidden_for, mask_for): a portal customer,
// who holds no role, gets neither (contracts 0073 §2, 0143).
func roleLimited(f *meta.Field) bool {
	return len(meta.StrList(f.Raw["hidden_for"])) > 0 || len(meta.StrList(f.Raw["mask_for"])) > 0
}
