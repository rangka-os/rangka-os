# 0125 Language, time zone and formats per person, and translation files

Status: implemented in rangka-os (10 Dec 2026) · Owner of the change: rangka-os (store, engine notices and messages,
REST, MCP, CLI, schema, `.rk` validator and its Python twin, change sets, web app and design system) · Affects:
rangka-apps (modules, apps and sites may ship `translations/en.rk`; nothing else changes), rangka-cloud (private: the
host event keeps the business's words, §3) · Builds on: 0008 (print formats), 0010 (`config.timezone`, `today()`), 0049
(company overlays), 0066 (notices), 0067 (the person's own appearance), 0098 (push), 0116 (message files) · Issue:
rangka-os/rangka-os#401 (epic #339)

## Context

- **Labels already carry two languages, the app shows one.** `.rk` labels are `{id, en}`, but every screen reads `id`
  (the web app has some thirty copies of `v.id || v.en`), and 89% of the labels in rangka-apps have no `en` at all.
- **UI strings are hard-coded Indonesian** across the web app and the design system: there is no catalogue to translate
  them into.
- **Time is the business's.** `config.timezone` decides `today()`, the scheduler and numbering; the app shows instants
  (a comment's time, history, a datetime field) in the browser's zone, or raw (`2026-12-10T07:05:00Z` in a list cell).
  A member in Makassar reading a Jakarta business has no say.
- **Server-written words are Indonesian for everyone**: notices (the inbox, push, the kernel's mail), a notify step's
  e-mail and its message file (0116) render once, in Indonesian, with Indonesian dates (`10 Desember 2026`), whoever
  reads them.
- Prints (0008) render the business's document with the print format's own words and the business's dates.

## Decision

### 1. Languages

Two languages: `id` (Bahasa Indonesia, the source) and `en` (English). Every text is written in Indonesian first;
English is a translation of it, and a text without a translation stays Indonesian (never empty). `config.locale` (for
example `id-ID`, `en-US`) names the **business language**; absent or another language reads as `id`.

### 2. The person's choice

```sql
create table if not exists rk_user_locale (
  user_id    bigint primary key references rk_users(id) on delete cascade,
  language   text check (language in ('id', 'en')),   -- null = follow the business
  timezone   text check (length(timezone) <= 64),     -- an IANA zone; null = follow the business
  updated_at timestamptz not null default now()
);
```

- Per person, not per organisation, like `rk_user_appearance` (0067 §4). Language and zone fall back separately: a
  member may keep the business language and read times in Asia/Makassar.
- No approval, no change set: it changes only what this person reads.
- In organisation archives with the org's people (a table with `user_id`, filtered to the org's members), and in
  whole-database archives.

| Method | Path | Body / answer |
| --- | --- | --- |
| GET | `/api/v1/me/locale` | `{language, timezone, personal: {language, timezone}, business: {language, timezone}, languages: [{code, name}]}`; `language` and `timezone` are the effective pair |
| PUT | `/api/v1/me/locale` | `{language: "id"\|"en"\|null, timezone: "<IANA>"\|null}`; a key left out or `null` follows the business. 400 `bad_language`, `bad_timezone` (unknown zone, `Local`, longer than 64), `bad_request` (another key). Answers as GET. Event `locale` to the person's own connections |
| DELETE | `/api/v1/me/locale` | forget the choice; 204 |

`/meta` carries `locale` (the GET answer) and `translations`: the translation files' texts for the effective language
(`{}` for Indonesian), so the app shows every label in the person's language (§4).

### 3. What the kernel writes for a reader

The kernel writes in the **reader's** language and zone what a member reads, and in the **business's** what leaves
the business:

| Text | Language and zone |
| --- | --- |
| an inbox notice, its push and the kernel's notice mail (0066, 0098) | the member's |
| a notify step's e-mail to a member, its subject and body | the member's |
| a notify step's notice title: its `title:`, else the message's subject, else the notice declaration's label, else the flow's label | the member's |
| the kernel's own notices (approvals, change sets, connector keys, exceptions, mentions, assignments, account and webhook notices) | the member's (kernel catalogue, `internal/locale`) |
| WhatsApp to a phone number (0116 §10), the host event (0066 §3), the audit entry and the log | the business's |
| a message preview (0116 §9) | the business's, or `language` when the request names one |
| prints (0008) | unchanged: the print format's words and the business's dates |

- **A label in a language**: `id` reads `id` (else `en`); `en` reads the label's own `en:`, else the translation files'
  text for its `id` (§4), else `id`. A plain text (a step's `template: '...'`) goes through the translation files the
  same way.
- **Message placeholders** (0116 §5) keep their rules and gain the reader's: a whole `date` placeholder in their
  language (`10 Desember 2026` / `10 December 2026`), a `datetime` in their zone and language (`10 Des 2026 14.05` /
  `10 Dec 2026 15:05`), `check` as `Ya`/`Tidak` or `Yes`/`No`, `select` as the option's label in their language.
  `currency` and `money` keep the rupiah notation (`Rp 1.500.000`) in every language. `clock()` reads the reader's
  zone; `today()` stays the business's day.
- Each event is rendered at most once per distinct (language, zone) among its recipients.

### 4. Translation files: `translations/<language>.rk`

```yaml
# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/translation.json
language: en
texts:
  Pelanggan: Customer
  Sudah masuk: Checked in
  'Tagihan {record.name} jatuh tempo {record.due_date}': 'Invoice {record.name} is due on {record.due_date}'
```

- In a module, an app (legacy kind) or the site. Each key is an Indonesian text exactly as a label, an option, a
  section, a message or a notice writes it; the value is that text in the file's language. One entry translates every
  label with that text.
- Only `en` (the schema's enum); `language` must equal the file name.
- **Resolution**: a label's own `en:` wins; then the site's file (the company's words); then the installed units' files
  in unit order (the first unit that translates a text keeps it). A file of a unit that is not installed counts for
  nothing; a file whose language does not match its name is left out.
- The keys of a translation keep the placeholders of its text: `translation_placeholders` otherwise (a reminder in
  English that dropped `{record.due_date}` would send a date-less reminder).
- **Change sets**: a site `translations/<language>.rk` is **low** risk (words in another language, presentation layer
  6); a unit's file is an app file (high), as every unit file.

### 5. Missing-translation reports

- `GET /api/v1/translations/missing?language=en` (owner): `{language, missing: [{text, where}], count, translated,
  files, site_file}`: every `{id: ...}` label of the installed units and the site (connectors excluded) that has neither
  its own `en:` nor a translation, sorted by text, with up to five files that use it. 403 for others; 400 for `id`.
- `rangka translations missing [--json] [--strict] [--apps] [--site]`: the same from the command line; `--strict` exits
  1 when something is missing.
- `tools/i18n_report.py [--strict] [--json] [--merge file.json]`: the web app's UI strings (§6) without English, unused
  catalogue entries and placeholder mismatches. The web app's node tests run it strict.

### 6. The web app and the design system

- **Catalogue.** Every UI string goes through `T("<Indonesian text>", vars)`; `web/app/i18n/en.js` holds the English
  words keyed by the Indonesian text. `{name}` placeholders are filled after the lookup. A string without an entry shows
  in Indonesian. `web/app/i18n.js` (loaded before the design system) is the one place that knows the language, the
  zone and the formats (`RangkaI18n`); the design system's default texts (buttons, pickers, filters, status chips) use
  it too.
- **Labels** go through `RangkaI18n.L` (the shell's `RA.L`, which every screen already called).
- **Formats**: a date reads `10 Des 2026` / `10 Dec 2026` (a day is never moved between zones); an instant (a datetime
  field in lists and read-only forms, comments, history, sessions, notices, Mulai di sini) shows in the person's zone,
  `14.05` in Indonesian and `14:05` in English. Numbers and money keep the Indonesian notation (`Rp 1.250.000`) in
  every language.
- **Pengaturan › Bahasa dan zona waktu** (`#/pengaturan/bahasa`, in the account menu beside Tema dan tampilan): the
  language (follow the business, Bahasa Indonesia, English), the zone (follow the business, Indonesia's three zones
  first, then every zone the browser knows), a live example of a time, Simpan and Ikuti usaha lagi. Saving reloads the
  app. An owner also sees the missing-translation report (§5) with the file to add words to.
- The choice is cached in `localStorage` (`rk.app.locale`) so the sign-in screen and the first paint already speak it;
  another tab that changes it (event `locale`) reloads the others. Before anyone picks, the app speaks Indonesian.

## Decisions

Made while implementing, with the option most consistent with the existing contracts:

1. **Two languages, Indonesian the source.** Labels already carry `{id, en}`; a third language would need the schema of
   every label to grow. The kernel, the catalogue and the files take the language as a key, so adding one later is
   data, not code.
2. **Per person, not per member.** Like the appearance (0067 §4), a person reads one language in every organisation.
3. **Formats follow the language; numbers do not.** Dates and times change with the language; money and numbers keep
   `Rp 1.250.000`: inputs parse that notation and a document must read the same for everyone. No separate "format"
   setting.
4. **The business's day stays the business's.** `today()`, date flows (0116 §3), due dates, numbering periods and the
   scheduler keep `config.timezone`; only how an instant is shown moves to the person's zone. A due date is a day, not
   an instant.
5. **Translation files are keyed by the Indonesian text**, not by a label's path: one entry covers every label with
   those words, a company can translate an app without an overlay per model, and the file survives an app upgrade that
   moves a field.
6. **A label's own `en:` wins over a file**, so an app author's English is never overridden by accident; a company that
   wants other words writes an overlay label (0049), as for Indonesian.
7. **What leaves the business keeps its language**: a customer's WhatsApp, the host event and prints are the business's
   documents. Prints are not touched: their words are the print format's own HTML.
8. **Kernel strings live in a Go catalogue** (`internal/locale`), keyed by the Indonesian source like the web app's, so a
   missing English entry still sends the Indonesian text.
9. **The web app reloads after a change** instead of re-rendering in place: module-level tables (status chips, month
   names) are built at load, and a reload is the one way every screen agrees.
10. **The UI catalogue was extracted mechanically** (every prose string literal at a render, toast, label, title or
    placeholder position) and translated once; strings built by concatenation were rewritten as templates where they
    are visible (due dates, session times, payment lines). The report (§5) is the check that keeps it whole.
11. **Connector labels are not in the missing report**: the connector catalogue is not the business's metadata.
12. **Time zones are IANA names validated by the kernel** (`time/tzdata` embedded, so a host without zoneinfo still
    loads a member's zone); `Local` is refused.
13. **The views of 0118-0124 follow the person too (integration).** Their UI strings go through `T()` with English in
    `i18n/en.js` (calendar and Gantt, inline and bulk edit, pivot and reports, dashboard filters and drill-down,
    rename and merge), templates replacing concatenations. The calendar and the Gantt lay out a datetime on the
    person's wall clock (`RangkaI18n.wall`) and write a moved or edited time back as that instant (`instant`), so a
    person in Jayapura sees and drags 10.00 WIT whatever the device says; their month and day names follow the
    language ("Minggu" as a week is written by the views, the catalogue's "Minggu" being Sunday). A pivot names its
    date buckets and yes/no keys in the person's language, and a query report shows a datetime in their zone; the
    buckets themselves, overdue tasks, date flows and dashboard ranges stay on the business's zone and days. Tugas
    saya's "today" is the person's day. The bulk edit end notice (`bulk_edit.finished`) is written per reader like the
    other kernel notices, its model and field labels in their language.

## Limits

- Languages: `id`, `en`. A zone name is at most 64 characters. A translation file holds at most 5000 texts of at most
  4000 characters each.
- The missing-translation report lists up to five files per text; the app shows the first 30 texts.
- UI strings assembled at run time from fragments that the catalogue does not hold stay Indonesian until rewritten as
  a template; the console (`/console/`) and the public portal pages are outside this contract and stay Indonesian.

## Consequences

- An English-speaking member switches once and reads menus, buttons, labels (with translations), notices and mail in
  English, with times in their own zone; nobody else changes.
- App authors and companies translate labels with one file instead of editing every `{id}`; owners see what is left.
- New UI strings must go through `T()`; the node tests fail when one has no English.

## Tests

- **Go unit:** `internal/locale` (languages, zones, formats, catalogue placeholders); `meta` (resolution order, `In`,
  missing report, placeholders, golden `broken-translations` with `make compare-python` identical, valid
  `translations`); change-set risk of a site and a unit translation file; message field formatting per locale.
- **Go DB:** an in-app notice in each member's language; a kernel notice (change set) in each member's language; a
  notify step's e-mail per member; REST `/me/locale` (default, save, zone only, bad input, delete), `/meta.locale` and
  `translations`, a message preview in English, the missing report (owner, 403, 400); the locale row in both archives;
  the CLI report.
- **Web:** node tests for `i18n.js` (t, L, dates in a zone, cache), the catalogue (placeholders, `i18n_report.py
  --strict`), `bahasa.js` helpers and the shell's `L`; Playwright switches to English at 400 and 1280 px, sees the menu,
  labels and a time in English, and back.
- **Integration (waves 3-4):** `engine` `TestBulkEditNoticeInMemberLanguage`; node `test/locale-views.test.js` (wall
  and instant, the calendar and the Gantt in the person's zone and language, pivot keys and report cells, the new
  strings in English, Tugas saya's today).
