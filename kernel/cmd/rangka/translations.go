package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

const translationsUsage = `usage: rangka translations missing [--language en] [--json] [--apps <dir>] [--site <dir>] [--modules <dir>]
The Indonesian texts of the installed apps, modules and the site that have no English yet: neither their own en:
nor an entry in a translations/en.rk (contract 0125 §5). Each line names the files that use the text. The exit code
is 0 either way; --strict exits 1 when something is missing.`

// cmdTranslations is rangka translations missing (contract 0125 §5).
func cmdTranslations(args []string) int {
	if len(args) == 0 || args[0] != "missing" {
		fmt.Fprintln(os.Stderr, translationsUsage)
		return 2
	}
	var c common
	fs := flag.NewFlagSet("translations", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	c.flags(fs)
	lang := fs.String("language", "en", "the language to report (en)")
	asJSON := fs.Bool("json", false, "print JSON")
	strict := fs.Bool("strict", false, "exit 1 when a text has no translation")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() > 0 || *lang != "en" {
		fmt.Fprintln(os.Stderr, translationsUsage)
		return 2
	}
	reg, err := c.registry()
	if err != nil {
		return fail(err)
	}
	missing := reg.MissingTranslations(*lang)
	if *asJSON {
		enc := json.NewEncoder(out())
		enc.SetIndent("", "  ")
		if err := enc.Encode(map[string]any{"language": *lang, "count": len(missing), "translated": len(reg.TranslationTable(*lang)), "missing": missing}); err != nil {
			return fail(err)
		}
	} else {
		w := out()
		for _, m := range missing {
			fmt.Fprintf(w, "%s\t%s\n", m.Text, strings.Join(m.Where, ", "))
		}
		fmt.Fprintf(w, "\n%d text(s) without %s, %d translated by translation files\n", len(missing), *lang, len(reg.TranslationTable(*lang)))
	}
	if *strict && len(missing) > 0 {
		return 1
	}
	return 0
}
