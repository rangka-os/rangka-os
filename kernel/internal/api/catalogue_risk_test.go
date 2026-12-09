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

// Contract 0079: every entry carries tier (community by default), a verified one verified_at, an unofficial one risk;
// a connector with environments lists them and its active one (the default without a database).
func TestCatalogueConnectorTierAndEnvironment(t *testing.T) {
	conn := func(extra map[string]any) *rk.Doc {
		d := map[string]any{"label": map[string]any{"id": "Gerbang"}}
		for k, v := range extra {
			d[k] = v
		}
		return &rk.Doc{Data: d}
	}
	reg := &meta.Registry{Connectors: map[string]*rk.Doc{
		"gw_verified": conn(map[string]any{"certification": map[string]any{"tier": "verified", "verified_at": "2026-11-20"},
			"environments": []any{
				map[string]any{"name": "production", "values": map[string]any{"h": "api.example.com"}},
				map[string]any{"name": "sandbox", "test": true, "label": map[string]any{"id": "Uji coba"}, "values": map[string]any{"h": "sb.example.com"}},
			}}),
		"gw_unofficial": conn(map[string]any{"certification": map[string]any{"tier": "unofficial", "reason": map[string]any{"en": "Unofficial."}}}),
		"gw_plain":      conn(nil),
	}}
	got := map[string]map[string]any{}
	for _, x := range (&Server{}).catalogueConnectorList(context.Background(), reg, nil) {
		b, _ := json.Marshal(x)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		got[m["name"].(string)] = m
	}
	v := got["gw_verified"]
	if v["tier"] != "verified" || v["verified_at"] != "2026-11-20" || v["environment"] != "sandbox" {
		t.Errorf("verified: %v", v)
	}
	if envs, _ := v["environments"].([]any); len(envs) != 2 || envs[1].(map[string]any)["test"] != true || envs[1].(map[string]any)["label"].(map[string]any)["id"] != "Uji coba" {
		t.Errorf("environments: %v", v["environments"])
	}
	if u := got["gw_unofficial"]; u["tier"] != "unofficial" || u["risk"].(map[string]any)["level"] != "unofficial" {
		t.Errorf("unofficial: %v", u)
	}
	p := got["gw_plain"]
	if p["tier"] != "community" || p["environment"] != nil || p["environments"] != nil {
		t.Errorf("plain: %v", p)
	}
	if _, has := p["verified_at"]; has {
		t.Errorf("plain has verified_at: %v", p)
	}
}
