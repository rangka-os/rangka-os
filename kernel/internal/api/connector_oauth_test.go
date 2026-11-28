package api

import "testing"

// The post-callback target stays on this site, in the Console or the web app (contract 0090 §4: no open redirect).
func TestConsentReturn(t *testing.T) {
	for in, want := range map[string]string{
		"":                           consentReturnDefault,
		"/console/#/connectors":      "/console/#/connectors",
		"/app/#/pengaturan":          "/app/#/pengaturan",
		"https://evil.example/":      consentReturnDefault,
		"//evil.example/console/":    consentReturnDefault,
		"/\\evil.example":            consentReturnDefault,
		"/api/v1/meta":               consentReturnDefault,
		"/console/\x00":              consentReturnDefault,
		"/consolex/":                 consentReturnDefault,
		"javascript:alert(1)":        consentReturnDefault,
		"/console/../api/v1/secrets": consentReturnDefault,
		"/console/%2e%2e/api":        consentReturnDefault,
	} {
		if got := consentReturn(in); got != want {
			t.Errorf("consentReturn(%q) = %q, want %q", in, got, want)
		}
	}
}
