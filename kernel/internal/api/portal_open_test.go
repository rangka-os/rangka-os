package api

import (
	"strings"
	"testing"
)

func TestPortalSlugify(t *testing.T) {
	for in, want := range map[string]string{
		"Kopi Senja — Blok M":     "kopi-senja-blok-m",
		"  ":                      "alamat",
		strings.Repeat("ab ", 30): "ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-ab-a",
		"--Pusat!!":               "pusat",
	} {
		if got := portalSlugify(in); got != want {
			t.Errorf("portalSlugify(%q) = %q, want %q", in, got, want)
		}
	}
}
