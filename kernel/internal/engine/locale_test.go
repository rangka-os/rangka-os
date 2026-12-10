package engine

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Contract 0125 §3: what a member reads is written in their language and time zone.

func TestFormatFieldLocale(t *testing.T) {
	reg, rep := meta.ValidateOpts(meta.Options{AppsDir: "../../testdata/translations/apps", SiteDir: "../../testdata/translations/site"}, nil, schema.Embedded())
	if rep.Errors() > 0 {
		t.Fatal(rep.All())
	}
	mks, _ := locale.Zone("Asia/Makassar")
	jkt, _ := locale.Zone("Asia/Jakarta")
	en := locale.Locale{Lang: "en", Loc: mks}
	id := locale.Locale{Lang: "id", Loc: jkt}
	at := &meta.Field{Name: "at", Type: "datetime"}
	day := &meta.Field{Name: "day", Type: "date"}
	ok := &meta.Field{Name: "ok", Type: "check"}
	city := &meta.Field{Name: "city", Type: "select", Options: []meta.Option{{Value: "kt", Label: meta.Label{"id": "Kota"}}, {Value: "x", Label: meta.Label{"id": "Desa", "en": "Village"}}}}
	rec := map[string]any{"at": "2026-12-10T07:05:00Z", "day": "2026-12-10", "ok": true, "city": "kt"}
	cases := []struct {
		l    locale.Locale
		f    *meta.Field
		want string
	}{
		{en, at, "10 Dec 2026 15:05"}, // the reader's zone: Makassar is UTC+8
		{id, at, "10 Des 2026 14.05"}, // Jakarta is UTC+7
		{en, day, "10 December 2026"}, // a day is never converted
		{id, day, "10 Desember 2026"},
		{en, ok, "Yes"},
		{id, ok, "Ya"},
		{en, city, "City"}, // the option's label through the translation file
		{id, city, "Kota"},
	}
	for _, c := range cases {
		if got := formatField(reg, c.l, nil, c.f, rec); got != c.want {
			t.Errorf("%s %s: %q, want %q", c.l.Key(), c.f.Name, got, c.want)
		}
	}
	rec["city"] = "x"
	if got := formatField(reg, en, nil, city, rec); got != "Village" {
		t.Errorf("own en: %q", got)
	}
}

// localeSetup is the catalogue with a deal message, a flow that sends it to the owners, an English translation file,
// and two owners: one who follows the business (Indonesian, Jakarta) and one who reads English in Makassar.
func localeSetup(t *testing.T, channel string) (e *Engine, a Actor, idUser, enUser int64) {
	t.Helper()
	e, a = approvalSetupFiles(t, map[string]string{
		"crm/messages/deal_won.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/message.json
name: deal_won
model: deal
channel: ` + channel + `
subject: {id: 'Peluang {record.deal_name} menang', en: 'Deal {record.deal_name} won'}
body: 'Tahap {record.stage}, closing {record.expected_close}'
`,
		"crm/translations/en.rk": `# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/translation.json
language: en
texts:
  Menang: Won
  'Tahap {record.stage}, closing {record.expected_close}': 'Stage {record.stage}, closing {record.expected_close}'
`,
		"crm/flows/deal_won_note.rk": flowHead + `name: deal_won_note
label: {id: Peluang menang}
on: deal.changed
fields: [stage]
if: event.stage == 'won'
steps:
  - {notify: owner, message: deal_won}
`}, "")
	ctx := context.Background()
	if err := auth.EnsureOrg(ctx, e.DB, a.Org, "Kopi Senja"); err != nil {
		t.Fatal(err)
	}
	var err error
	if idUser, err = auth.EnsureUser(ctx, e.DB, "budi@toko.test", "Budi", "rangka-demo", a.Org, "owner", ""); err != nil {
		t.Fatal(err)
	}
	if enUser, err = auth.EnsureUser(ctx, e.DB, "anna@toko.test", "Anna", "rangka-demo", a.Org, "owner", ""); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveUserLocale(ctx, e.DB, enUser, store.UserLocale{Language: "en", Timezone: "Asia/Makassar"}); err != nil {
		t.Fatal(err)
	}
	return e, a, idUser, enUser
}

func inboxOf(t *testing.T, e *Engine, org string, user int64) [][2]string {
	t.Helper()
	res, err := e.DB.Query(context.Background(), "select title, text from rk_notices where org_id = $1 and user_id = $2 order by seq", org, user)
	if err != nil {
		t.Fatal(err)
	}
	var out [][2]string
	for _, r := range res.Rows {
		out = append(out, [2]string{r[0].(string), r[1].(string)})
	}
	return out
}

func TestNoticeInMemberLanguage(t *testing.T) {
	e, a, idUser, enUser := localeSetup(t, "in_app")
	ctx := context.Background()
	name := newDeal(t, e, a, map[string]any{"expected_close": "2026-11-20"})
	if _, err := e.Update(ctx, a, "deal", name, map[string]any{"stage": "won"}); err != nil {
		t.Fatal(err)
	}
	if got := inboxOf(t, e, a.Org, idUser); len(got) != 1 || got[0][0] != "Peluang Uji menang" || got[0][1] != "Tahap Menang, closing 20 November 2026" {
		t.Fatalf("Indonesian inbox %v", got)
	}
	if got := inboxOf(t, e, a.Org, enUser); len(got) != 1 || got[0][0] != "Deal Uji won" || got[0][1] != "Stage Won, closing 20 November 2026" {
		t.Fatalf("English inbox %v", got)
	}
	// the audit keeps the business's words
	if in := notifyAudits(t, e, a, "notify.in_app"); len(in) != 1 || in[0].Summary != "Tahap Menang, closing 20 November 2026" {
		t.Fatalf("audit %+v", in)
	}
}

// A kernel notice (a change set waiting for a decision) reaches each owner in their language.
func TestKernelNoticeInMemberLanguage(t *testing.T) {
	e, a, idUser, enUser := localeSetup(t, "in_app")
	e.NoticeChangesetProposed(context.Background(), a.Org, ChangesetNotice{ID: "cs_1", Title: "Tambah kolom", Risk: "medium", Source: "ai", Author: "x@toko.test"})
	if got := inboxOf(t, e, a.Org, idUser); len(got) != 1 || got[0] != [2]string{"Perubahan sistem menunggu keputusanmu", "Raka mengusulkan perubahan: Tambah kolom"} {
		t.Fatalf("Indonesian %v", got)
	}
	if got := inboxOf(t, e, a.Org, enUser); len(got) != 1 || got[0] != [2]string{"A system change is waiting for your decision", "Raka proposes a change: Tambah kolom"} {
		t.Fatalf("English %v", got)
	}
}

// A notify step's e-mail goes to each member in their language; WhatsApp and the business keep config.locale.
func TestNotifyEmailInMemberLanguage(t *testing.T) {
	e, a, _, _ := localeSetup(t, "email")
	q := &fakeQueue{}
	e.Queue = q
	e.Reg().Site.System["notify"] = map[string]any{"email": map[string]any{"driver": "smtp", "host": "smtp.example.test"}}
	ctx := context.Background()
	name := newDeal(t, e, a, map[string]any{"expected_close": "2026-11-20"})
	if _, err := e.Update(ctx, a, "deal", name, map[string]any{"stage": "won"}); err != nil {
		t.Fatal(err)
	}
	mails := map[string][2]string{}
	for _, j := range q.jobs {
		if j["kind"] == NotifyEmailJob {
			args := meta.AsMap(j["args"])
			mails[str(args["to"])] = [2]string{str(args["subject"]), str(args["text"])}
		}
	}
	if mails["budi@toko.test"] != [2]string{"Peluang Uji menang", "Tahap Menang, closing 20 November 2026"} {
		t.Fatalf("Indonesian mail %v", mails)
	}
	if mails["anna@toko.test"] != [2]string{"Deal Uji won", "Stage Won, closing 20 November 2026"} {
		t.Fatalf("English mail %v", mails)
	}
}

func TestEffectiveLocale(t *testing.T) {
	reg, _ := meta.ValidateOpts(meta.Options{AppsDir: "../../testdata/translations/apps", SiteDir: "../../testdata/translations/site"}, nil, schema.Embedded())
	e := New(nil, reg)
	biz := e.BusinessLocale()
	if biz.Language() != "id" || biz.Zone().String() != "Asia/Jakarta" {
		t.Fatalf("business %s", biz.Key())
	}
	if l := e.EffectiveLocale(store.UserLocale{Language: "en"}); l.Key() != "en|Asia/Jakarta" {
		t.Errorf("language only: %s", l.Key())
	}
	if l := e.EffectiveLocale(store.UserLocale{Timezone: "Asia/Jayapura"}); l.Key() != "id|Asia/Jayapura" {
		t.Errorf("zone only: %s", l.Key())
	}
	if l := e.EffectiveLocale(store.UserLocale{Language: "fr", Timezone: "Mars/Olympus"}); l.Key() != biz.Key() {
		t.Errorf("unknown values fall back: %s", l.Key())
	}
	reg.Site.Config["locale"] = "en-US"
	if l := e.BusinessLocale(); l.Language() != "en" {
		t.Errorf("config.locale en-US: %s", l.Key())
	}
}

func TestLocalTextsMemo(t *testing.T) {
	n := 0
	lt := &localTexts{fn: func(l locale.Locale) (string, string) { n++; return l.Language(), "" }}
	en := locale.Locale{Lang: "en", Loc: time.UTC}
	for i := 0; i < 3; i++ {
		if a, _ := lt.get(en); a != "en" {
			t.Fatal(a)
		}
	}
	lt.get(locale.Locale{Lang: "id"})
	if n != 2 {
		t.Fatalf("rendered %d times", n)
	}
	if !strings.Contains(locale.T("en", "{n} pengecualian baru", map[string]string{"n": "3"}), "3 new") {
		t.Fatal("catalogue")
	}
}

// Contract 0125 §3 over 0119 §4 (integration): the end notice of a bulk edit reaches the person who started it in
// their language, with the model and field labels in that language (a label without en: or a translation stays
// Indonesian); an Indonesian reader keeps the source words.
func TestBulkEditNoticeInMemberLanguage(t *testing.T) {
	e, a, idUser, enUser := localeSetup(t, "in_app")
	for i, who := range []string{"budi@toko.test", "anna@toko.test"} {
		e.bulkEnded(context.Background(), &store.BulkEdit{ID: fmt.Sprintf("blk_%d", i), Org: a.Org, Model: "deal", Field: "deal_name",
			State: store.BulkDone, Updated: 1200, Failed: 3, CreatedBy: who})
	}
	if got := inboxOf(t, e, a.Org, idUser); len(got) != 1 || got[0] != [2]string{"Ubah massal peluang selesai", "Judul peluang diubah di 1.200 data, 3 gagal."} {
		t.Fatalf("Indonesian %v", got)
	}
	if got := inboxOf(t, e, a.Org, enUser); len(got) != 1 || got[0] != [2]string{"Bulk edit of deal finished", "Judul peluang changed on 1.200 records, 3 failed."} {
		t.Fatalf("English %v", got)
	}
}
