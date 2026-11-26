package api

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// The connector entries of GET /api/v1/catalogue carry experimental.risk in the same shape as meta.Catalogue
// (reason a {id, en} label), and no risk key without a level.
func TestCatalogueConnectorRiskShape(t *testing.T) {
	conn := func(exp map[string]any) *rk.Doc {
		return &rk.Doc{Data: map[string]any{"label": map[string]any{"id": "Gerbang"}, "experimental": exp}}
	}
	reg := &meta.Registry{Connectors: map[string]*rk.Doc{
		"gw_risky": conn(map[string]any{"risk": map[string]any{"level": "unofficial", "reason": map[string]any{"id": "Tidak resmi.", "en": "Unofficial."}}}),
		"gw_empty": conn(map[string]any{"risk": map[string]any{"reason": map[string]any{"en": "x"}}}),
		"gw_plain": conn(nil),
	}}
	out := (&Server{}).catalogueConnectorList(context.Background(), reg, nil)
	got := map[string]map[string]any{}
	for _, x := range out {
		e := x.(map[string]any)
		b, _ := json.Marshal(e)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		got[e["name"].(string)] = m
	}
	risk, ok := got["gw_risky"]["risk"].(map[string]any)
	if !ok || risk["level"] != "unofficial" || risk["reason"].(map[string]any)["en"] != "Unofficial." || risk["reason"].(map[string]any)["id"] != "Tidak resmi." {
		t.Errorf("risky: %v", got["gw_risky"])
	}
	for _, n := range []string{"gw_empty", "gw_plain"} {
		if _, has := got[n]["risk"]; has {
			t.Errorf("%s has risk: %v", n, got[n]["risk"])
		}
	}
}
