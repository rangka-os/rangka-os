package meta

import (
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

func TestPatternProblem(t *testing.T) {
	ok := []string{"", "08[0-9]{8,11}", `[A-Z]{3}-\d{4}`, `(?:ab|cd)+`, `a*?b+?c??`, `\.\-\_`, `[]a]`, `[^]a]`, `\x41`,
		`[\d\s]`, `a{1000}`, `a{2,1000}`, `\bword\b`, `a{`, `a{}`, `[{,5}]`, `[a(?=]`, `\t\n\r\f\v`}
	for _, p := range ok {
		if why := PatternProblem(p); why != "" {
			t.Errorf("PatternProblem(%q) = %q, want portable", p, why)
		}
	}
	bad := map[string]string{
		`a(?=b)`:      "(? may only start (?: (no look-around, inline flags or named groups)",
		`(?i)abc`:     "(? may only start (?: (no look-around, inline flags or named groups)",
		`(?P<n>a)`:    "(? may only start (?: (no look-around, inline flags or named groups)",
		`(a)\1`:       `\1 is not portable (no back-references, \A \z \Z \G \K \p \P or other escapes)`,
		`\Aabc`:       `\A is not portable (no back-references, \A \z \Z \G \K \p \P or other escapes)`,
		`\p{L}`:       `\p is not portable (no back-references, \A \z \Z \G \K \p \P or other escapes)`,
		`abc\z`:       `\z is not portable (no back-references, \A \z \Z \G \K \p \P or other escapes)`,
		`[[:alpha:]]`: "POSIX classes ([[:...:]]) are not portable",
		`a{1001}`:     "repeat counts above 1000 are not portable",
		`a{2,99999}`:  "repeat counts above 1000 are not portable",
		`a{,5}`:       "{,n} is not portable: write {0,n}",
		`a*+`:         "possessive quantifiers (*+ ++ ?+) are not portable",
		`a{2}+`:       "possessive quantifiers (*+ ++ ?+) are not portable",
		`[\b]`:        `\b inside [...] is not portable`,
		`\x4`:         `\x needs exactly two hex digits`,
		`\x{41}`:      `\x needs exactly two hex digits`,
		`abc\`:        "it ends with a lone backslash",
		`\é`:          `\é is not portable: escape only ASCII punctuation`,
		`(abc`:        "it does not compile as a regular expression",
		`*a`:          "it does not compile as a regular expression",
		`[z-a]`:       "it does not compile as a regular expression",
	}
	for p, want := range bad {
		if got := PatternProblem(p); got != want {
			t.Errorf("PatternProblem(%q) = %q, want %q", p, got, want)
		}
	}
}

func TestParseClock(t *testing.T) {
	cases := map[string]int{"00:00": 0, "08:30": 8*3600 + 30*60, "23:59:59": 86399, "12:00:01": 43201}
	for s, want := range cases {
		if got, ok := ParseClock(s); !ok || got != want {
			t.Errorf("ParseClock(%q) = %d, %v; want %d", s, got, ok, want)
		}
	}
	for _, s := range []string{"", "8:30", "24:00", "08:60", "08:30:60", "08.30", "08:30:5", "08:30:00:00", " 08:30"} {
		if _, ok := ParseClock(s); ok {
			t.Errorf("ParseClock(%q) accepted", s)
		}
	}
}

func TestParseDay(t *testing.T) {
	for _, s := range []string{"2026-12-09", "2024-02-29", "0001-01-01"} {
		if !ParseDay(s) {
			t.Errorf("ParseDay(%q) refused", s)
		}
	}
	for _, s := range []string{"", "2026-1-09", "2026-02-30", "2025-02-29", "20261209", "2026-12-09T00:00", "2026/12/09", "2026-13-01"} {
		if ParseDay(s) {
			t.Errorf("ParseDay(%q) accepted", s)
		}
	}
}

func TestCheckTypeSets(t *testing.T) {
	for _, typ := range []string{"richtext", "color", "heading", "int"} {
		if TextCheckTypes[typ] {
			t.Errorf("%s is a text check type", typ)
		}
	}
	for typ, kind := range map[string]string{"money": "number", "rating": "number", "date": "date", "time": "time"} {
		if BoundTypes[typ] != kind {
			t.Errorf("BoundTypes[%s] = %q, want %q", typ, BoundTypes[typ], kind)
		}
	}
	if BoundTypes["datetime"] != "" || BoundTypes["duration"] != "" {
		t.Error("datetime and duration take no bounds (contract 0111: what stays out)")
	}
	if len(CheckKeys) != 8 {
		t.Errorf("CheckKeys = %v", CheckKeys)
	}
}

// Every new field type and check key, used correctly in a module and a company overlay, raises no problem
// (contract 0111; also in make compare-python).
func TestFieldTypesValid(t *testing.T) {
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/field-types/apps", SiteDir: "../../testdata/field-types/site"}, nil, schema.Embedded())
	if all := rep.All(); len(all) != 0 {
		t.Fatalf("expected no problems, got %v", all)
	}
}

// The broken fixtures carry every validator code of contract 0111 §11, on a model and on an overlay's checks.
func TestFieldChecksBroken(t *testing.T) {
	_, rep := ValidateOpts(Options{AppsDir: "../../testdata/broken-apps", SiteDir: "../../testdata/broken-site", ConnectorsDir: "../../testdata/broken-connectors"}, nil, schema.Embedded())
	model, overlay := map[string]bool{}, map[string]bool{}
	for _, it := range rep.All() {
		switch {
		case strings.HasSuffix(it.File, "crm/models/field_checks.rk"):
			model[it.Code] = true
		case strings.Contains(it.File, "custom/field_checks.rk"):
			overlay[it.Code] = true
		}
	}
	for _, code := range []string{"check_type", "bad_pattern", "bad_bound", "heading_key", "password_key", "no_value_field"} {
		if !model[code] {
			t.Errorf("crm/models/field_checks.rk raises no %s", code)
		}
	}
	for _, code := range []string{"check_type", "bad_pattern", "bad_bound", "heading_key", "password_key", "no_value_field", "check_redefined", "unknown_field"} {
		if !overlay[code] {
			t.Errorf("broken-site/custom/field_checks.rk raises no %s", code)
		}
	}
}
