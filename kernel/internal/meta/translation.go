package meta

import (
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// Translation files (contract 0125 §4): translations/<language>.rk in a module, an app or the site. Each maps an
// Indonesian text, exactly as a label, an option, a message or a notice writes it, to the same text in the file's
// language. Indonesian is the source language: a label's own en: wins over a translation file, a site file wins over
// a unit's, and a text nobody translated stays Indonesian.

// TranslationLanguages are the languages a translation file may translate into.
var TranslationLanguages = map[string]bool{"en": true}

// Translation is one translation file. App is "" for the site's.
type Translation struct {
	App, Stem, Key string
	Language       string
	Texts          map[string]string
	Doc            *rk.Doc
}

func parseTranslation(app, stem, key string, doc *rk.Doc) *Translation {
	raw := asMap(doc.Data)
	t := &Translation{App: app, Stem: stem, Key: key, Doc: doc, Language: str(raw, "language"), Texts: map[string]string{}}
	for k, v := range asMap(raw["texts"]) {
		if s, ok := v.(string); ok && strings.TrimSpace(k) != "" && strings.TrimSpace(s) != "" {
			t.Texts[k] = s
		}
	}
	return t
}

// loadTranslations reads dir/translations/*.rk of a unit (app "" for the site).
func (r *Registry) loadTranslations(ld *loader, app, root, docPrefix string) {
	for _, e := range rk.ListDir(filepath.Join(root, "translations")) {
		if d := ld.load(e.Path); d != nil {
			key := docPrefix + "translations/" + e.Stem + ".rk"
			r.translationFiles = append(r.translationFiles, parseTranslation(app, e.Stem, key, d))
			r.Docs[key] = d
		}
	}
}

// resolveTranslations fills Translations from the files of installed units (in unit order: the first unit that
// translates a text keeps it) and then the site's (which replaces any unit's). A file whose language is not its file
// name, or not a translation language, is left out (the validator reports it).
func (r *Registry) resolveTranslations() {
	r.Translations = map[string]map[string]string{}
	add := func(t *Translation, replace bool) {
		if !TranslationLanguages[t.Language] || t.Language != t.Stem {
			return
		}
		tab := r.Translations[t.Language]
		if tab == nil {
			tab = map[string]string{}
			r.Translations[t.Language] = tab
		}
		for k, v := range t.Texts {
			if _, ok := tab[k]; !ok || replace {
				tab[k] = v
			}
		}
	}
	for _, t := range r.translationFiles {
		if t.App != "" && r.Installed[t.App] {
			add(t, false)
		}
	}
	for _, t := range r.translationFiles {
		if t.App == "" {
			add(t, true)
		}
	}
}

// TranslationFiles lists the loaded translation files, units first, then the site.
func (r *Registry) TranslationFiles() []*Translation { return r.translationFiles }

// TranslationTable returns the texts translated into lang (nil for Indonesian or a language without files). The map
// is the registry's: callers must not change it.
func (r *Registry) TranslationTable(lang string) map[string]string {
	if r == nil || r.Translations == nil {
		return nil
	}
	return r.Translations[lang]
}

// In returns label l in lang: Indonesian for "id" (else English); for "en" the label's own en:, else the translation
// of its Indonesian text, else the Indonesian text.
func (r *Registry) In(lang string, l Label) string {
	if l == nil {
		return ""
	}
	if lang != "en" {
		return l.Text()
	}
	if v := l["en"]; v != "" {
		return v
	}
	return r.TranslateText(lang, l["id"])
}

// TranslateText returns an Indonesian text in lang through the translation files, or the text itself.
func (r *Registry) TranslateText(lang, text string) string {
	if text == "" || lang == "" || lang == "id" {
		return text
	}
	if v, ok := r.TranslationTable(lang)[text]; ok && v != "" {
		return v
	}
	return text
}

// placeholderRE matches a {expr} placeholder of a label, a message or a notice text.
var placeholderRE = regexp.MustCompile(`\{[^{}]*\}`)

// Placeholders lists the {expr} placeholders of a text, spaces inside the braces removed, sorted and without repeats
// (rangka_validate.py text_placeholders).
func Placeholders(s string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range placeholderRE.FindAllString(s, -1) {
		k := strings.Join(strings.Fields(m), "")
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// MissingText is an Indonesian text of the installed metadata that has no translation in a language: where it is
// (the file key and the place in it) and the text.
type MissingText struct {
	Text  string   `json:"text"`
	Where []string `json:"where"`
}

// MissingTranslations lists the Indonesian texts of the installed units and the site (labels, titles, summaries,
// options, sections, menu groups, messages and notice texts: every {id: ...} label) that have neither their own en:
// nor a translation into lang, sorted by text, each with the files that use it (at most 5). Only files of installed
// units and of the site count.
func (r *Registry) MissingTranslations(lang string) []MissingText {
	if lang == "id" || lang == "" {
		return []MissingText{}
	}
	tab := r.TranslationTable(lang)
	by := map[string]map[string]bool{}
	keys := make([]string, 0, len(r.Docs))
	for k := range r.Docs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !r.docCounts(k) {
			continue
		}
		walkLabels(r.Docs[k].Data, func(l map[string]any) {
			id, _ := l["id"].(string)
			if strings.TrimSpace(id) == "" {
				return
			}
			if en, _ := l[lang].(string); strings.TrimSpace(en) != "" {
				return
			}
			if _, ok := tab[id]; ok {
				return
			}
			if by[id] == nil {
				by[id] = map[string]bool{}
			}
			by[id][k] = true
		})
	}
	out := make([]MissingText, 0, len(by))
	for text, files := range by {
		where := make([]string, 0, len(files))
		for f := range files {
			where = append(where, f)
		}
		sort.Strings(where)
		if len(where) > 5 {
			where = where[:5]
		}
		out = append(out, MissingText{Text: text, Where: where})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Text < out[j].Text })
	return out
}

// docCounts reports whether a docs key belongs to an installed unit or to the site (not a translation file itself,
// nor a connector: the connector catalogue is not the business's metadata).
func (r *Registry) docCounts(key string) bool {
	if strings.Contains(key, "translations/") || strings.HasPrefix(key, "connectors/") {
		return false
	}
	for _, name := range r.order {
		a := r.App[name]
		if a != nil && a.Prefix != "" && strings.HasPrefix(key, a.Prefix+"/") {
			return r.Installed[name]
		}
	}
	return !strings.HasPrefix(key, "apps/") && !strings.HasPrefix(key, "modules/")
}

// walkLabels calls fn with every label-shaped map under v: a map with a text id and no keys other than languages.
func walkLabels(v any, fn func(map[string]any)) {
	switch x := v.(type) {
	case map[string]any:
		if isLabelMap(x) {
			fn(x)
			return
		}
		for _, c := range x {
			walkLabels(c, fn)
		}
	case []any:
		for _, c := range x {
			walkLabels(c, fn)
		}
	}
}

func isLabelMap(m map[string]any) bool {
	if _, ok := m["id"].(string); !ok {
		return false
	}
	for k, v := range m {
		if _, ok := v.(string); !ok || (k != "id" && k != "en") {
			return false
		}
	}
	return true
}
