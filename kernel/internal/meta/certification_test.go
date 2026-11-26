package meta

import (
	"reflect"
	"testing"
)

// Contract 0079 §1: the tier is certification.tier, else unofficial from experimental.risk, else community.
func TestConnectorCertification(t *testing.T) {
	reason := map[string]any{"id": "Tidak resmi.", "en": "Unofficial."}
	for _, tc := range []struct {
		name string
		c    map[string]any
		want Certification
	}{
		{"none", map[string]any{}, Certification{Tier: TierCommunity}},
		{"verified", map[string]any{"certification": map[string]any{"tier": "verified", "verified_at": "2026-11-20", "verified_by": "rangka"}},
			Certification{Tier: TierVerified, VerifiedAt: "2026-11-20", VerifiedBy: "rangka"}},
		{"unofficial", map[string]any{"certification": map[string]any{"tier": "unofficial", "reason": reason}},
			Certification{Tier: TierUnofficial, Reason: Label{"id": "Tidak resmi.", "en": "Unofficial."}}},
		{"legacy risk", map[string]any{"experimental": map[string]any{"risk": map[string]any{"level": "unofficial", "reason": reason}}},
			Certification{Tier: TierUnofficial, Reason: Label{"id": "Tidak resmi.", "en": "Unofficial."}}},
		{"risk without level", map[string]any{"experimental": map[string]any{"risk": map[string]any{"reason": reason}}}, Certification{Tier: TierCommunity}},
		{"unofficial takes the legacy reason", map[string]any{"certification": map[string]any{"tier": "unofficial"},
			"experimental": map[string]any{"risk": map[string]any{"level": "unofficial", "reason": reason}}},
			Certification{Tier: TierUnofficial, Reason: Label{"id": "Tidak resmi.", "en": "Unofficial."}}},
	} {
		if got := ConnectorCertification(tc.c); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
	// the catalogue's risk entry follows the tier, from either key
	if r := ConnectorRisk(map[string]any{"certification": map[string]any{"tier": "unofficial", "reason": reason}}); r == nil || r.Level != "unofficial" || r.Reason["en"] != "Unofficial." {
		t.Errorf("risk from certification: %+v", r)
	}
	if r := ConnectorRisk(map[string]any{"certification": map[string]any{"tier": "verified", "verified_at": "2026-11-20"}}); r != nil {
		t.Errorf("verified has risk: %+v", r)
	}
}

// Contract 0079 §2: environments in order; the default is the first test one, else the first listed.
func TestConnectorEnvironments(t *testing.T) {
	c := map[string]any{"environments": []any{
		map[string]any{"name": "production", "label": map[string]any{"en": "Production"}, "values": map[string]any{"api_host": "https://api.example.com/v2"}},
		map[string]any{"name": "sandbox", "test": true, "values": map[string]any{"api_host": "api.sandbox.example.com"}},
	}}
	envs := ConnectorEnvironments(c)
	if len(envs) != 2 || envs[0].Name != "production" || envs[1].Name != "sandbox" || !envs[1].Test || envs[0].Label["en"] != "Production" {
		t.Fatalf("envs: %+v", envs)
	}
	if got := DefaultEnvironment(envs); got != "sandbox" {
		t.Errorf("default = %q, want sandbox", got)
	}
	if got := DefaultEnvironment(envs[:1]); got != "production" {
		t.Errorf("default without a test environment = %q", got)
	}
	if got := DefaultEnvironment(nil); got != "" {
		t.Errorf("default without environments = %q", got)
	}
	if h := envs[0].Hosts(); !reflect.DeepEqual(h, map[string]bool{"api.example.com": true}) {
		t.Errorf("hosts of a base URL: %v", h)
	}
	if h := envs[1].Hosts(); !reflect.DeepEqual(h, map[string]bool{"api.sandbox.example.com": true}) {
		t.Errorf("hosts of a host: %v", h)
	}
	if e := FindEnvironment(envs, "sandbox"); e == nil || e.Values["api_host"] != "api.sandbox.example.com" {
		t.Errorf("find: %+v", e)
	}
	if FindEnvironment(envs, "staging") != nil {
		t.Error("found an undeclared environment")
	}
}
