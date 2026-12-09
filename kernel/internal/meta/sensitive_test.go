package meta

import (
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// Contract 0123 §1: sensitive comes from the model or from a company overlay (which can only turn it on); models
// without it are not sensitive.
func TestSensitiveFromModelAndOverlay(t *testing.T) {
	site := viewsSite(t, map[string]string{
		"custom/deal.rk": rkHint + "overlay.json\nmodel: deal\nsensitive: true\n",
		"models/x_slip.rk": rkHint + `model.json
name: x_slip
label: {id: Slip}
sensitive: true
fields:
  - {name: catatan, type: data, label: {id: Catatan}}
`,
	})
	reg, rep := validateViews(t, site)
	if rep.Errors() > 0 {
		t.Fatalf("errors: %v", rep.All())
	}
	if !reg.Model("deal").Sensitive || reg.Model("deal").Raw["sensitive"] != true {
		t.Error("an overlay's sensitive: true does not reach the model")
	}
	if !reg.Model("x_slip").Sensitive {
		t.Error("a company model's sensitive: true is lost")
	}
	if reg.Model("activity").Sensitive || reg.Model("lead").Sensitive {
		t.Error("a model without sensitive is sensitive")
	}
}

// A child model never counts as sensitive, even when the key is written on it (the validator reports it).
func TestSensitiveNeverOnChild(t *testing.T) {
	m := parseModel("x", &rk.Doc{Data: map[string]any{"name": "x_line", "is_child": true, "sensitive": true}})
	if m.Sensitive {
		t.Fatal("a child model is sensitive")
	}
	if !parseModel("x", &rk.Doc{Data: map[string]any{"name": "x_doc", "sensitive": true}}).Sensitive {
		t.Fatal("a document model with sensitive: true is not sensitive")
	}
}
