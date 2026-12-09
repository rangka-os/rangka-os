package meta

import (
	"reflect"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Contract 0125 §4: translation files of units and the site.

func TestTranslationsResolve(t *testing.T) {
	reg, rep := ValidateOpts(Options{AppsDir: "../../testdata/translations/apps", SiteDir: "../../testdata/translations/site"}, nil, schema.Embedded())
	if rep.Errors() != 0 {
		t.Fatalf("valid fixture has errors: %+v", rep.All())
	}
	en := reg.TranslationTable("en")
	cases := map[string]string{
		"Pelanggan":                   "Customer",     // a module's
		"Ringkasan CRM":               "CRM overview", // an app's
		"Telepon":                     "Phone number", // the site replaces the module's "Phone"
		"Kota":                        "City",         // pipeline/contacts load before crm: the first unit keeps a text
		"Catatan untuk {record.name}": "Note for {record.name}",
	}
	for id, want := range cases {
		if got := en[id]; got != want {
			t.Errorf("en[%q] = %q, want %q", id, got, want)
		}
	}
	if reg.TranslationTable("id") != nil {
		t.Error("Indonesian is the source: no table")
	}
}

func TestLabelIn(t *testing.T) {
	reg, _ := ValidateOpts(Options{AppsDir: "../../testdata/translations/apps", SiteDir: "../../testdata/translations/site"}, nil, schema.Embedded())
	cases := []struct {
		lang string
		l    Label
		want string
	}{
		{"id", Label{"id": "Pelanggan", "en": "Client"}, "Pelanggan"},
		{"en", Label{"id": "Pelanggan", "en": "Client"}, "Client"}, // the label's own en: wins
		{"en", Label{"id": "Pelanggan"}, "Customer"},               // else the translation file
		{"en", Label{"id": "Belum diterjemahkan"}, "Belum diterjemahkan"},
		{"en", Label{"en": "Only English"}, "Only English"},
		{"id", Label{"en": "Only English"}, "Only English"},
		{"en", nil, ""},
	}
	for _, c := range cases {
		if got := reg.In(c.lang, c.l); got != c.want {
			t.Errorf("In(%s, %v) = %q, want %q", c.lang, c.l, got, c.want)
		}
	}
}

func TestMissingTranslations(t *testing.T) {
	reg, _ := ValidateOpts(Options{AppsDir: "../../testdata/translations/apps", SiteDir: "../../testdata/translations/site"}, nil, schema.Embedded())
	miss := reg.MissingTranslations("en")
	texts := map[string][]string{}
	for _, m := range miss {
		texts[m.Text] = m.Where
	}
	for _, done := range []string{"Pelanggan", "Telepon", "Ringkasan CRM", "Kontak"} {
		if _, ok := texts[done]; ok {
			t.Errorf("%q is translated (file or own en:) but listed", done)
		}
	}
	if w := texts["Catatan pelanggan"]; !reflect.DeepEqual(w, []string{"messages/site_note.rk"}) {
		t.Errorf("site message label: %v", w)
	}
	if _, ok := texts["Kelola pelanggan dan peluang sampai closing."]; !ok {
		t.Error("the app summary has no translation and must be listed")
	}
	for i := 1; i < len(miss); i++ {
		if miss[i-1].Text >= miss[i].Text {
			t.Fatalf("not sorted at %d: %q, %q", i, miss[i-1].Text, miss[i].Text)
		}
	}
	if len(reg.MissingTranslations("id")) != 0 {
		t.Error("nothing is missing in the source language")
	}
}

func TestPlaceholders(t *testing.T) {
	if got := Placeholders("Halo { record.name }, {org.name} {record.name}"); !reflect.DeepEqual(got, []string{"{org.name}", "{record.name}"}) {
		t.Errorf("got %v", got)
	}
	if got := Placeholders("tanpa"); got != nil {
		t.Errorf("got %v", got)
	}
}

func TestBrokenTranslationsMatchPython(t *testing.T) {
	golden(t, "testdata/broken-translations.expected.txt", Options{AppsDir: "testdata/broken-translations/apps", SiteDir: "testdata/broken-translations/site"})
}

// Every contract 0125 code is in the broken fixture, and a broken file is left out of the table.
func TestBrokenTranslationsCodes(t *testing.T) {
	reg, rep := ValidateOpts(Options{AppsDir: "../../testdata/broken-translations/apps", SiteDir: "../../testdata/broken-translations/site"}, nil, schema.Embedded())
	got := map[string]bool{}
	for _, it := range rep.All() {
		got[it.Code] = true
	}
	for _, c := range []string{"translation_placeholders", "name_mismatch", "schema"} {
		if !got[c] {
			t.Errorf("no %s", c)
		}
	}
	en := reg.TranslationTable("en")
	if en["Peluang"] != "" {
		t.Errorf("english.rk and fr.rk do not count: %q", en["Peluang"])
	}
	if en["Telepon"] != "" {
		t.Errorf("a site file of language id does not count: %q", en["Telepon"])
	}
	if en["Pelanggan"] != "Customer" {
		t.Errorf("en.rk counts: %q", en["Pelanggan"])
	}
}
