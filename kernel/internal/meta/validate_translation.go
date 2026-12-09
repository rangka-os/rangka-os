package meta

import (
	"fmt"
	"sort"
	"strings"
)

// Contract 0125 §4: translation files. Mirrors rangka_validate.py check_translations.

// validateTranslations checks every translation file: its schema, its language against the file name, and that each
// translation keeps the placeholders of its Indonesian text.
func (v *validator) validateTranslations() {
	for _, t := range v.reg.translationFiles {
		if v.skip(t.App) {
			continue
		}
		p := t.Doc.Path
		v.schemaErr("translation", t.Doc)
		d, ok := t.Doc.Data.(map[string]any)
		if !ok {
			continue
		}
		if got, ok := d["language"].(string); !ok || got != t.Stem {
			v.rep.extra("error", p, "language", "name_mismatch", fmt.Sprintf(`translation language "%s" must match the file name "%s"`, pyStr(d["language"]), t.Stem))
		}
		texts, _ := d["texts"].(map[string]any)
		keys := make([]string, 0, len(texts))
		for k := range texts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			s, ok := texts[k].(string)
			if !ok {
				continue
			}
			want, got := Placeholders(k), Placeholders(s)
			if strings.Join(want, " ") != strings.Join(got, " ") {
				v.rep.extra("error", p, "texts", "translation_placeholders", fmt.Sprintf(`the translation of "%s" must keep its placeholders (%s), not (%s)`,
					k, placeholderList(want), placeholderList(got)))
			}
		}
	}
}

func placeholderList(ps []string) string {
	if len(ps) == 0 {
		return "none"
	}
	return strings.Join(ps, " ")
}
