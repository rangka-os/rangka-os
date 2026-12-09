package changeset

import (
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Message files in change sets (contract 0116 §8): the company overlay custom/message.<name>.rk and site messages
// messages/<name>.rk.

// messageOverlayName reports whether p is custom/message.<name>.rk, and the message it names.
func messageOverlayName(p string) (string, bool) {
	stem, ok := strings.CutPrefix(p, "custom/"+meta.MessageOverlayPrefix)
	if !ok {
		return "", false
	}
	name, ok := strings.CutSuffix(stem, ".rk")
	if !ok || name == "" || name[0] < 'a' || name[0] > 'z' {
		return "", false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return "", false
		}
	}
	return name, true
}

// isMessageOverlay reports whether p is custom/message.<name>.rk.
func isMessageOverlay(p string) bool {
	_, ok := messageOverlayName(p)
	return ok
}

// messageFieldRefs are the record fields the {expr} parts of texts read (a text or a label each).
func messageFieldRefs(texts ...any) map[string]bool {
	out := map[string]bool{}
	for _, t := range texts {
		for _, s := range meta.MessageText(t) {
			for {
				i := strings.IndexByte(s, '{')
				if i < 0 {
					break
				}
				j := strings.IndexByte(s[i:], '}')
				if j < 0 {
					break
				}
				for _, r := range meta.MessageRefs(s[i+1 : i+j]) {
					if r.Kind == "field" {
						out[r.Name] = true
					}
				}
				s = s[i+j+1:]
			}
		}
	}
	return out
}

// assessMessageOverlay rates the company's words for a message (§8): low when its texts read only fields the unit's
// message or the company's current words already read; medium when they read more of the record, since the text
// leaves the kernel.
func assessMessageOverlay(a *Assessment, p string, old, nw map[string]any, env Env) {
	name, _ := messageOverlayName(p)
	var base map[string]any
	if env.Message != nil {
		base = env.Message(name)
	}
	before := messageFieldRefs(base["subject"], base["body"], old["subject"], old["body"])
	var extra []string
	for f := range messageFieldRefs(nw["subject"], nw["body"]) {
		if !before[f] {
			extra = append(extra, f)
		}
	}
	sort.Strings(extra)
	if len(extra) > 0 {
		a.raise("medium", "message "+name+" reads more of the record ("+strings.Join(extra, ", ")+"): "+p)
		return
	}
	a.raise("low", "changes the words of message "+name+" ("+p+")")
}
