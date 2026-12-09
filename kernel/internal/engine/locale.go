package engine

import (
	"context"

	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Contract 0125: a person's language and time zone. What a member reads (the inbox, push, the kernel's mail to
// them, a notify step's e-mail to a member) is written in their language and their zone; what leaves the business
// (WhatsApp to a customer, the host event, a print) is written in the business's.

// BusinessLocale is the business's language (config.locale, Indonesian when absent or not supported) and time zone
// (Location).
func (e *Engine) BusinessLocale() locale.Locale {
	lang := ""
	if s, ok := e.Reg().SiteConfig("locale").(string); ok {
		lang = locale.Lang(s)
	}
	if lang == "" {
		lang = locale.ID
	}
	return locale.Locale{Lang: lang, Loc: e.Location()}
}

// EffectiveLocale is a person's saved choice over the business's: each of language and time zone falls back on its
// own (a saved zone that no longer loads falls back too).
func (e *Engine) EffectiveLocale(u store.UserLocale) locale.Locale {
	l := e.BusinessLocale()
	if lang := locale.Lang(u.Language); lang != "" {
		l.Lang = lang
	}
	if loc, ok := locale.Zone(u.Timezone); ok {
		l.Loc = loc
	}
	return l
}

// PersonLocale is the effective locale of a person (the business's when userID is 0 or nothing is saved).
func (e *Engine) PersonLocale(ctx context.Context, q pg.Querier, userID int64) locale.Locale {
	if userID == 0 || q == nil {
		return e.BusinessLocale()
	}
	u, _, err := store.LoadUserLocale(ctx, q, userID)
	if err != nil {
		return e.BusinessLocale()
	}
	return e.EffectiveLocale(u)
}

// localTexts memoises a notice's title and text per locale: a notice to 30 members in two languages renders twice.
type localTexts struct {
	fn   func(locale.Locale) (string, string)
	memo map[string][2]string
}

func (lt *localTexts) get(l locale.Locale) (string, string) {
	k := l.Key()
	if v, ok := lt.memo[k]; ok {
		return v[0], v[1]
	}
	t, x := lt.fn(l)
	if lt.memo == nil {
		lt.memo = map[string][2]string{}
	}
	lt.memo[k] = [2]string{t, x}
	return t, x
}

// kernelNotice builds the Local of a kernel notice from Indonesian templates and their arguments (locale.T): args
// is called per locale, so an argument that is itself a label or a date can be written in that locale.
func kernelNotice(title, text string, args func(locale.Locale) map[string]string) func(locale.Locale) (string, string) {
	return func(l locale.Locale) (string, string) {
		var a map[string]string
		if args != nil {
			a = args(l)
		}
		return locale.T(l.Language(), title, a), locale.T(l.Language(), text, a)
	}
}
