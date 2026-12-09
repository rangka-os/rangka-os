package api

import (
	"context"
	"net/http"

	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Contract 0125: a person's language and time zone, and the translation report.

// localeView is the answer of GET/PUT /api/v1/me/locale and /meta.locale: the person's own choice (null = follow the
// business), the business's, and the effective pair the app renders with.
func (s *Server) localeView(ctx context.Context, userID int64) map[string]any {
	var saved store.UserLocale
	if userID != 0 && s.DB != nil {
		saved, _, _ = store.LoadUserLocale(ctx, s.DB, userID)
	}
	biz := s.Engine.BusinessLocale()
	eff := s.Engine.EffectiveLocale(saved)
	nullable := func(v string) any {
		if v == "" {
			return nil
		}
		return v
	}
	langs := make([]map[string]string, 0, len(locale.Languages))
	for _, l := range locale.Languages {
		langs = append(langs, map[string]string{"code": l, "name": locale.LanguageNames[l]})
	}
	return map[string]any{
		"language": eff.Language(), "timezone": eff.Zone().String(),
		"personal":  map[string]any{"language": nullable(locale.Lang(saved.Language)), "timezone": nullable(saved.Timezone)},
		"business":  map[string]any{"language": biz.Language(), "timezone": biz.Zone().String()},
		"languages": langs,
	}
}

// getLocale is GET /api/v1/me/locale.
func (s *Server) getLocale(w http.ResponseWriter, r *http.Request, c *caller) {
	writeJSON(w, http.StatusOK, s.localeView(r.Context(), c.p.User.ID))
}

// putLocale is PUT /api/v1/me/locale {language: "id"|"en"|null, timezone: "<IANA zone>"|null}: the person's own
// choice, no approval (it changes only what this person reads). A key left out or null follows the business. Their
// other tabs get event locale.
func (s *Server) putLocale(w http.ResponseWriter, r *http.Request, c *caller) {
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	var in store.UserLocale
	for k, v := range body {
		switch k {
		case "language":
			if v == nil {
				continue
			}
			lang, isStr := v.(string)
			if !isStr || len(lang) > 8 || locale.Lang(lang) == "" {
				writeError(w, http.StatusBadRequest, "bad_language", "Bahasa harus id atau en")
				return
			}
			in.Language = locale.Lang(lang)
		case "timezone":
			if v == nil {
				continue
			}
			tz, isStr := v.(string)
			if !isStr {
				writeError(w, http.StatusBadRequest, "bad_timezone", "Zona waktu harus nama zona IANA, misalnya Asia/Makassar")
				return
			}
			loc, ok := locale.Zone(tz)
			if !ok {
				writeError(w, http.StatusBadRequest, "bad_timezone", "Zona waktu \""+clip(tz, locale.MaxZoneLen)+"\" tidak dikenal")
				return
			}
			in.Timezone = loc.String()
		default:
			writeError(w, http.StatusBadRequest, "bad_request", "kunci tidak dikenal: "+clip(k, 40))
			return
		}
	}
	if c.p.User.ID == 0 {
		writeError(w, http.StatusConflict, "no_user", "this session has no user to keep the language for")
		return
	}
	if err := store.SaveUserLocale(r.Context(), s.DB, c.p.User.ID, in); err != nil {
		fail(w, err)
		return
	}
	_ = store.Notify(r.Context(), s.DB, store.Event{Type: "locale", Org: c.actor.Org, ID: c.actor.ID})
	writeJSON(w, http.StatusOK, s.localeView(r.Context(), c.p.User.ID))
}

// deleteLocale is DELETE /api/v1/me/locale: forget the person's choice, so the business's language and time zone
// apply again. 204.
func (s *Server) deleteLocale(w http.ResponseWriter, r *http.Request, c *caller) {
	if c.p.User.ID != 0 {
		if err := store.DeleteUserLocale(r.Context(), s.DB, c.p.User.ID); err != nil {
			fail(w, err)
			return
		}
		_ = store.Notify(r.Context(), s.DB, store.Event{Type: "locale", Org: c.actor.Org, ID: c.actor.ID})
	}
	w.WriteHeader(http.StatusNoContent)
}

// metaLocale adds locale (the caller's effective language and zone) to /meta, and translations (the installed
// translation files' texts for that language) when it is not the source language, so the app shows every label in
// the person's language: a label's own en:, else the translation, else the Indonesian text.
func (s *Server) metaLocale(ctx context.Context, m map[string]any, reg *meta.Registry, userID int64) {
	lv := s.localeView(ctx, userID)
	m["locale"] = lv
	lang, _ := lv["language"].(string)
	tab := reg.TranslationTable(lang)
	if tab == nil {
		tab = map[string]string{}
	}
	m["translations"] = tab
}

// missingTranslations is GET /api/v1/translations/missing?language=en: the Indonesian texts of the installed units
// and the site that have no translation (contract 0125 §5). Owner only: it lists every label, hidden models' too.
func (s *Server) missingTranslations(w http.ResponseWriter, r *http.Request, c *caller) {
	if !isOwner(c) {
		writeError(w, http.StatusForbidden, "forbidden", "Hanya pemilik usaha yang bisa melihat laporan terjemahan")
		return
	}
	lang := r.URL.Query().Get("language")
	if lang == "" {
		lang = locale.EN
	}
	if locale.Lang(lang) != locale.EN || len(lang) > 8 {
		writeError(w, http.StatusBadRequest, "bad_language", "Laporan terjemahan hanya untuk en (Bahasa Indonesia adalah bahasa sumber)")
		return
	}
	reg := s.Engine.Reg()
	missing := reg.MissingTranslations(locale.EN)
	files := []string{}
	for _, t := range reg.TranslationFiles() {
		if t.Language == locale.EN && t.Stem == locale.EN && (t.App == "" || reg.Installed[t.App]) {
			files = append(files, t.Key)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"language": locale.EN, "missing": missing, "count": len(missing),
		"translated": len(reg.TranslationTable(locale.EN)), "files": files, "site_file": "translations/en.rk"})
}
