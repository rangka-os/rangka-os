// Package locale is a person's language, time zone and the formats that follow from them (contract 0125): the
// languages the kernel speaks, date and time texts in each, and the kernel's own strings in English.
//
// Indonesian is the source language: every text is written in Indonesian first, and English is a translation of it.
// A text without a translation falls back to the Indonesian one, never to nothing.
package locale

import (
	"fmt"
	"sort"
	"strings"
	"time"
	_ "time/tzdata" // a member's zone must load on a host without zoneinfo files
)

// The languages a person may pick (contract 0125 §1).
const (
	ID = "id" // Bahasa Indonesia, the source language
	EN = "en" // English
)

// Languages lists the supported languages, the source first.
var Languages = []string{ID, EN}

// LanguageNames names each language in itself, for a picker.
var LanguageNames = map[string]string{ID: "Bahasa Indonesia", EN: "English"}

// MaxZoneLen is the longest time zone name accepted (IANA names are at most about 30 characters).
const MaxZoneLen = 64

// Lang reads a language or a locale code ("id", "id-ID", "en", "en_US") as a supported language, or "".
func Lang(code string) string {
	c := strings.ToLower(strings.TrimSpace(code))
	if i := strings.IndexAny(c, "-_"); i >= 0 {
		c = c[:i]
	}
	if c == ID || c == EN {
		return c
	}
	return ""
}

// Zone loads an IANA time zone name ("Asia/Makassar"). "Local", "" and names longer than MaxZoneLen are refused:
// a zone is a place, never the server's own setting.
func Zone(name string) (*time.Location, bool) {
	name = strings.TrimSpace(name)
	if name == "" || name == "Local" || len(name) > MaxZoneLen {
		return nil, false
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, false
	}
	return loc, true
}

// Locale is the language and time zone a text is written for.
type Locale struct {
	Lang string
	Loc  *time.Location
}

// Key identifies a locale for a memo: "en|Asia/Makassar".
func (l Locale) Key() string {
	z := "UTC"
	if l.Loc != nil {
		z = l.Loc.String()
	}
	return l.Language() + "|" + z
}

// Language is l's language, Indonesian when unset.
func (l Locale) Language() string {
	if l.Lang == EN {
		return EN
	}
	return ID
}

// Zone is l's time zone, UTC when unset.
func (l Locale) Zone() *time.Location {
	if l.Loc == nil {
		return time.UTC
	}
	return l.Loc
}

var (
	shortMonths = map[string][12]string{
		ID: {"Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"},
		EN: {"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"},
	}
	longMonths = map[string][12]string{
		ID: {"Januari", "Februari", "Maret", "April", "Mei", "Juni", "Juli", "Agustus", "September", "Oktober", "November", "Desember"},
		EN: {"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"},
	}
)

func langOr(lang string) string {
	if lang == EN {
		return EN
	}
	return ID
}

// Month is the name of month m (1-12) in lang, long ("Desember") or short ("Des").
func Month(lang string, m time.Month, long bool) string {
	if m < 1 || m > 12 {
		return ""
	}
	if long {
		return longMonths[langOr(lang)][m-1]
	}
	return shortMonths[langOr(lang)][m-1]
}

// Date is a calendar day in lang: "10 Desember 2026" (long) or "10 Des 2026"; English writes "10 December 2026" and
// "10 Dec 2026". The day is t's own (no zone conversion): a date field is a day, not an instant.
func Date(lang string, t time.Time, long bool) string {
	return fmt.Sprintf("%d %s %d", t.Day(), Month(lang, t.Month(), long), t.Year())
}

// DateTime is an instant in zone loc and lang: "10 Des 2026 14.05" in Indonesian (a dot between hours and minutes,
// as Indonesian writes the time), "10 Dec 2026 14:05" in English. A nil loc is UTC.
func DateTime(lang string, t time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.UTC
	}
	t = t.In(loc)
	return Date(lang, t, false) + " " + Clock(lang, t)
}

// Clock is the time of day of t (already in its zone): "14.05" in Indonesian, "14:05" in English.
func Clock(lang string, t time.Time) string {
	sep := "."
	if lang == EN {
		sep = ":"
	}
	return fmt.Sprintf("%02d%s%02d", t.Hour(), sep, t.Minute())
}

// YesNo is a check value in lang: Ya / Tidak, Yes / No.
func YesNo(lang string, b bool) string {
	switch {
	case lang == EN && b:
		return "Yes"
	case lang == EN:
		return "No"
	case b:
		return "Ya"
	}
	return "Tidak"
}

// ParseInstant reads a stored datetime value: RFC 3339 (with or without fractional seconds), or "YYYY-MM-DD HH:MM:SS"
// / "YYYY-MM-DDTHH:MM" as UTC.
func ParseInstant(v any) (time.Time, bool) {
	switch x := v.(type) {
	case time.Time:
		return x, true
	case string:
		s := strings.TrimSpace(x)
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02T15:04", "2006-01-02 15:04"} {
			if t, err := time.Parse(layout, s); err == nil {
				return t, true
			}
		}
	}
	return time.Time{}, false
}

// T translates a kernel string (written in Indonesian) into lang and fills its {name} placeholders from args.
// A string without an English entry stays Indonesian.
func T(lang, src string, args map[string]string) string {
	out := src
	if lang == EN {
		if en, ok := english[src]; ok {
			out = en
		}
	}
	if len(args) == 0 {
		return out
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	pairs := make([]string, 0, 2*len(keys))
	for _, k := range keys {
		pairs = append(pairs, "{"+k+"}", args[k])
	}
	return strings.NewReplacer(pairs...).Replace(out)
}

// Has reports whether src has an English entry (tests and the missing-translation report).
func Has(src string) bool {
	_, ok := english[src]
	return ok
}
