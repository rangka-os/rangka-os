package locale

import (
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestLang(t *testing.T) {
	for in, want := range map[string]string{"id": "id", "id-ID": "id", "EN": "en", "en_US": "en", "en-GB": "en", "fr": "", "": "", "indonesia": ""} {
		if got := Lang(in); got != want {
			t.Errorf("Lang(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestZone(t *testing.T) {
	for _, ok := range []string{"Asia/Jakarta", "Asia/Makassar", "Asia/Jayapura", "UTC", "Europe/Amsterdam"} {
		if _, good := Zone(ok); !good {
			t.Errorf("%s refused", ok)
		}
	}
	for _, bad := range []string{"", "Local", "Mars/Olympus", "../../etc/passwd", strings.Repeat("A", 65)} {
		if _, good := Zone(bad); good {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestFormats(t *testing.T) {
	at := time.Date(2026, 12, 10, 7, 5, 0, 0, time.UTC)
	mks, _ := Zone("Asia/Makassar")
	cases := map[string]string{
		Date(ID, at, true):         "10 Desember 2026",
		Date(EN, at, true):         "10 December 2026",
		Date(ID, at, false):        "10 Des 2026",
		Date(EN, at, false):        "10 Dec 2026",
		DateTime(ID, at, mks):      "10 Des 2026 15.05",
		DateTime(EN, at, mks):      "10 Dec 2026 15:05",
		DateTime(EN, at, nil):      "10 Dec 2026 07:05",
		YesNo(EN, false):           "No",
		YesNo(ID, true):            "Ya",
		Month(EN, time.May, false): "May",
		Month(ID, time.May, true):  "Mei",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
	if Month(ID, 13, true) != "" {
		t.Error("month 13")
	}
	for _, s := range []string{"2026-12-10T07:05:00Z", "2026-12-10T07:05:00.123+07:00", "2026-12-10 07:05:00", "2026-12-10T07:05"} {
		if _, ok := ParseInstant(s); !ok {
			t.Errorf("ParseInstant(%q)", s)
		}
	}
	if _, ok := ParseInstant("kemarin"); ok {
		t.Error("ParseInstant(kemarin)")
	}
}

func TestT(t *testing.T) {
	if got := T(EN, "{what} disetujui", map[string]string{"what": "INV-1"}); got != "INV-1 approved" {
		t.Errorf("got %q", got)
	}
	if got := T(ID, "{what} disetujui", map[string]string{"what": "INV-1"}); got != "INV-1 disetujui" {
		t.Errorf("got %q", got)
	}
	if got := T(EN, "Belum ada terjemahan", nil); got != "Belum ada terjemahan" {
		t.Errorf("a missing entry stays Indonesian: %q", got)
	}
	// an argument holding a placeholder is not expanded again
	if got := T(EN, "{who}: {title}", map[string]string{"who": "{title}", "title": "x"}); got != "{title}: x" {
		t.Errorf("got %q", got)
	}
}

var ph = regexp.MustCompile(`\{[^{}]*\}`)

// Every English entry keeps the placeholders of its Indonesian source.
func TestCatalogueKeepsPlaceholders(t *testing.T) {
	for id, en := range english {
		a, b := ph.FindAllString(id, -1), ph.FindAllString(en, -1)
		sort.Strings(a)
		sort.Strings(b)
		if strings.Join(a, " ") != strings.Join(b, " ") {
			t.Errorf("%q → %q: placeholders %v vs %v", id, en, a, b)
		}
		if strings.TrimSpace(en) == "" {
			t.Errorf("%q has an empty translation", id)
		}
	}
	if !Has("Ya") || Has("tidak ada") {
		t.Error("Has")
	}
}
