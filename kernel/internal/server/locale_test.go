package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Contract 0125 over REST: a person's language and time zone (/me/locale, /meta.locale), the translation files'
// texts in /meta for an English reader, a message preview in English, and the owner's missing-translation report.

const localeTranslations = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/translation.json\n" +
	"language: en\ntexts:\n  Penawaran: Proposal\n  'Nilai {record.value}, tahap {record.stage}': 'Value {record.value}, stage {record.stage}'\n"

func localeEnv(t *testing.T) (owner, staff *env) {
	t.Helper()
	return scopedEnv(t, []string{"OUT-01"}, func(apps, site string) {
		for dir, files := range map[string]map[string]string{
			filepath.Join(apps, "crm", "messages"): {"deal_note.rk": dealNoteMessage},
			filepath.Join(site, "translations"):    {"en.rk": localeTranslations},
		} {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			for n, c := range files {
				if err := os.WriteFile(filepath.Join(dir, n), []byte(c), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
}

func TestPersonLocaleREST(t *testing.T) {
	owner, staff := localeEnv(t)
	l := owner.must(200, "GET", "/api/v1/me/locale", nil).JSON
	if l["language"] != "id" || l["timezone"] != "Asia/Jakarta" || get(l, "personal", "language") != nil || get(l, "personal", "timezone") != nil ||
		get(l, "business", "language") != "id" || get(l, "languages", 1, "code") != "en" {
		t.Fatalf("default %v", l)
	}
	if m := owner.must(200, "GET", "/api/v1/meta", nil).JSON; get(m, "locale", "language") != "id" || len(m["translations"].(map[string]any)) != 0 {
		t.Fatalf("meta default %v %v", m["locale"], m["translations"])
	}

	l = owner.must(200, "PUT", "/api/v1/me/locale", map[string]any{"language": "en", "timezone": "Asia/Makassar"}).JSON
	if l["language"] != "en" || l["timezone"] != "Asia/Makassar" || get(l, "personal", "language") != "en" {
		t.Fatalf("saved %v", l)
	}
	m := owner.must(200, "GET", "/api/v1/meta", nil).JSON
	if get(m, "locale", "language") != "en" || get(m, "locale", "timezone") != "Asia/Makassar" || get(m, "translations", "Penawaran") != "Proposal" {
		t.Fatalf("meta en %v %v", m["locale"], m["translations"])
	}
	// one person's choice is theirs alone
	if s := staff.must(200, "GET", "/api/v1/me/locale", nil).JSON; s["language"] != "id" {
		t.Fatalf("staff %v", s)
	}
	// only the zone: the language follows the business again
	if l = owner.must(200, "PUT", "/api/v1/me/locale", map[string]any{"timezone": "Asia/Jayapura"}).JSON; l["language"] != "id" || l["timezone"] != "Asia/Jayapura" {
		t.Fatalf("zone only %v", l)
	}
	for _, bad := range []map[string]any{{"language": "fr"}, {"language": 3}, {"timezone": "Mars/Olympus"}, {"timezone": "Local"},
		{"timezone": strings.Repeat("A", 80)}, {"timezone": 7}, {"mode": "dark"}} {
		owner.must(400, "PUT", "/api/v1/me/locale", bad)
	}
	owner.must(204, "DELETE", "/api/v1/me/locale", nil)
	if l = owner.must(200, "GET", "/api/v1/me/locale", nil).JSON; l["timezone"] != "Asia/Jakarta" || get(l, "personal", "timezone") != nil {
		t.Fatalf("after delete %v", l)
	}
}

func TestMessagePreviewLanguage(t *testing.T) {
	owner, _ := localeEnv(t)
	r := owner.must(200, "POST", "/api/v1/messages/deal_note/preview", map[string]any{"record": "DEAL-00012", "language": "en"}).JSON
	if r["language"] != "en" || !strings.HasPrefix(r["body"].(string), "Value Rp ") || !strings.HasSuffix(r["body"].(string), "stage Proposal") {
		t.Fatalf("en preview %v", r)
	}
	r = owner.must(200, "POST", "/api/v1/messages/deal_note/preview", map[string]any{"record": "DEAL-00012"}).JSON
	if r["language"] != "id" || !strings.HasSuffix(r["body"].(string), "tahap Penawaran") {
		t.Fatalf("business preview %v", r)
	}
	owner.must(400, "POST", "/api/v1/messages/deal_note/preview", map[string]any{"language": "fr"})
}

func TestMissingTranslationsREST(t *testing.T) {
	owner, staff := localeEnv(t)
	r := owner.must(200, "GET", "/api/v1/translations/missing", nil).JSON
	if r["language"] != "en" || r["count"].(float64) < 1 || r["site_file"] != "translations/en.rk" || get(r, "files", 0) != "translations/en.rk" {
		t.Fatalf("report %v", r)
	}
	for _, x := range r["missing"].([]any) {
		if get(x, "text") == "Penawaran" {
			t.Fatal("a translated text is listed")
		}
	}
	staff.must(403, "GET", "/api/v1/translations/missing", nil)
	owner.must(400, "GET", "/api/v1/translations/missing?language=id", nil)
}
