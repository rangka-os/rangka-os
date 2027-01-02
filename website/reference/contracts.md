# Contracts

Changes that cross repositories (schema, validator, kernel contracts, connector format) start as a numbered contract
in `docs/contracts/` ([how contracts change](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0000-how-contracts-change.md)).
"Proposed" contracts may already be built in part; each file says what shipped.

| No. | Contract | Status |
| --- | --- | --- |
| [0000](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0000-how-contracts-change.md) | How contracts change | proposed |
| [0001](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0001-modules-and-apps.md) | Modules and apps | accepted |
| [0002](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0002-connector-runtime-and-ports.md) | Connector runtime and ports | proposed |
| [0003](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0003-edge-and-devices.md) | Edge agent and devices | proposed |
| [0004](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0004-app-packages-and-upgrades.md) | App packages and upgrades | accepted in principle |
| [0005](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0005-pilot-readiness.md) | Pilot readiness | accepted |
| [0006](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0006-edge-sync.md) | Edge sync (`edge-sync/v1`) | proposed |
| [0007](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0007-document-approvals.md) | Document approvals | proposed |
| [0008](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0008-print-formats.md) | Print formats | proposed |
| [0009](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0009-number-schemes.md) | Number schemes | proposed |
| [0010](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0010-multi-org-and-row-scope.md) | Multi-org and row scope | proposed |
| [0011](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0011-attachments.md) | Attachments | proposed |
| [0012](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0012-imports.md) | Imports | proposed |
| [0013](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0013-money-and-currency.md) | Money and currency | proposed |
| [0014](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0014-process-canvas.md) | Process canvas | proposed |
| [0015](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0015-ubah-mode-and-live-preview.md) | Ubah mode and live preview | proposed |
| [0016](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0016-site-company-module.md) | Site company module | proposed |
| [0017](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0017-connector-secrets.md) | Connector secrets | proposed |
| [0018](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0018-list-aggregates.md) | List aggregates | accepted |
| [0019](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0019-frappe-shell-default.md) | Default shell: side-only | accepted |
| [0020](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0020-ai-assistant-relay.md) | AI assistant relay | proposed |
| [0021](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0021-declarative-stock-moves.md) | Declarative stock moves | implemented |
| [0022](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0022-unit-conversion-and-returned-qty.md) | Unit conversion and returned quantities | implemented |
| [0024](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0024-list-and-dashboard-export.md) | List and dashboard export | proposed |
| [0025](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0025-flow-read-locks.md) | Check-then-write in flows | accepted |
| [0026](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0026-append-only-ledgers.md) | Append-only ledgers | accepted |
| [0027](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0027-field-visibility-and-dashboard-roles.md) | Field visibility (hidden_for) and dashboard roles | accepted |
| [0028](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0028-plan-limits.md) | Plan limits | accepted |
| [0029](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0029-xml-file-formats.md) | XML file formats | proposed |
| [0030](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0030-work-screens.md) | Work screens (staff tools declared in `.rk`) | accepted |
| [0031](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0031-recurring-documents.md) | Recurring documents: month arithmetic and for_each | accepted |
| [0032](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0032-free-module-composition.md) | Free module composition | proposed |
| [0033](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0033-ai-drafted-company-pieces-and-connectors.md) | AI-drafted company pieces and connectors | proposed |
| [0034](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0034-counter-compute-and-summary.md) | Counter: dry compute, summary and availability | proposed |
| [0035](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0035-raka-skills.md) | Rangka skills: one Agent Skills library for Zafdoz and any other harness | accepted |
| [0036](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0036-catalogue-in-the-platform.md) | Catalogue in the platform: modules and connectors | proposed |
| [0037](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0037-nested-navigation.md) | Nested navigation: sub-levels in menus and nav.side | accepted and implemented |
| [0038](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0038-responsive-layout.md) | Responsive behaviour in layout.rk | accepted and implemented |
| [0039](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0039-counter-stock-per-outlet.md) | Counter: stock per outlet on the catalogue | proposed |
| [0099](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0099-password-policy-and-login-protection.md) | Password policy and login protection | as built |
| [0100](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0100-two-factor-sign-in.md) | Two-factor sign-in (TOTP) with recovery codes | as built |
| [0101](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0101-record-history.md) | Record history: field-level before and after on every write | implemented |
| [0102](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0102-saved-views.md) | Saved views: personal and shared list views | implemented |
| [0103](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0103-record-comments.md) | Record comments and @mentions | implemented |
| [0104](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0104-restore-bin.md) | Sampah: deleted records go to a restore bin | implemented |
| [0105](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0105-record-timeline.md) | Record timeline: one live list of what happened to a record | implemented |
| [0106](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0106-link-on-delete.md) | Relations: `on_delete` on link fields, and what links to a record | implemented |
| [0108](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0108-sandboxed-scripts.md) | Sandboxed scripts: one JavaScript runtime for the server and the form | accepted; as built for server scripts (#364) and form scripts (#365) |
| [0110](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0110-action-calls.md) | Action calls: a button that asks a connector and writes the answer back | proposed |
| [0111](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0111-field-types-and-field-checks.md) | More field types, and checks on a field | implemented |
| [0112](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0112-tree-and-single-models.md) | Tree models (hierarchies) and single (settings) models | implemented |
| [0113](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0113-assignments-and-tugas-saya.md) | Assignments: hand a record to a person, and the Tugas saya inbox | implemented |
| [0114](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0114-sessions-and-ip-allowlist.md) | Session management and IP allowlist | as built |
| [0082](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0082-connector-account-hosts.md) | Connector account hosts: a host per customer account | proposed |
| [0084](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0084-connector-oauth-grants.md) | Connector OAuth2 grants: client credentials, JWT bearer, scopes and token request shapes | proposed |
| [0085](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0085-connector-composed-signatures.md) | Connector composed signatures (HTTP-date, query in the target, signature inside a header) | proposed |
| [0086](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0086-connector-webhook-bodies-and-verify.md) | Connector webhook bodies, signed messages, freshness, replay and handshakes | proposed |
| [0087](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0087-connector-small-gaps.md) | Connector small gaps (text and hash functions, answer headers, epoch and body placeholders, per-action signing, Basic with a password) | proposed |
| [0089](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0089-connector-sdk-cli.md) | Connector SDK CLI: `rangka connector new`, `test`, `pack` | proposed |
| [0090](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0090-connector-oauth-consent.md) | Connector OAuth consent: app registry and the authorization code flow | proposed |
| [0095](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0095-connector-edi.md) | Connector EDI: EDIFACT and X12 messages as a payload format | proposed |
| [0097](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0097-s3-storage.md) | S3-compatible storage for attachments and backups | proposed |
| [0098](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0098-push-notifications.md) | Push notifications (Web Push and FCM) with per-device subscriptions | proposed |
| [0115](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0115-many-to-many-fields.md) | Many-to-many fields: `multilink`, its join table, `has` / `has_any` | implemented |
| [0116](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0116-notification-rules-and-message-files.md) | Notification rules (value changed, days before or after a date, recipients) and message files | implemented |
| [0117](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0117-flow-steps.md) | Flow steps: `delete`, `set`, `run_flow` and early `return` | implemented |
| [0118](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0118-calendar-and-gantt-views.md) | Calendar and Gantt views | implemented |
| [0119](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0119-inline-and-bulk-edit.md) | Inline list editing and bulk field edit | implemented |
| [0120](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0120-pivot-and-query-reports.md) | Pivot, saved and query reports | implemented |
| [0121](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0121-scheduled-delivery.md) | Scheduled report and dashboard delivery (e-mail and WhatsApp, as each recipient) | implemented |
| [0122](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0122-dashboard-widgets-filters-and-drill-down.md) | Dashboard widgets (pie, area, stacked bar, heatmap, percent bar, table), filters (date range, outlet) and drill-down | implemented |
| [0123](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0123-access-log-and-audit-export.md) | Access log for sensitive models, audit screen and export | implemented |
| [0124](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0124-rename-and-merge-records.md) | Rename and merge records: `allow_rename`, the `rename` grant and owner approval | implemented |
| [0125](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0125-person-language-timezone-and-translations.md) | Language, time zone and formats per person, and translation files | implemented |
| [0126](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0126-overlay-field-overrides.md) | Overlays override properties of the app's fields | implemented |
| [0127](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0127-passkeys.md) | Passkeys | implemented |
| [0128](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0128-personal-data-requests.md) | Personal data requests (UU PDP): access, correction and erasure | implemented |
| [0129](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0129-public-web-forms.md) | Public web forms: forms a business makes, attachments, consent and notices | implemented |
| [0130](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0130-booking-portal-pages.md) | Booking portal pages: slots, resources and no double booking | implemented |
| [0131](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0131-error-log-job-monitor-and-telemetry.md) | Error log, job monitor, Prometheus metrics and OTLP export | as built |
| [0132](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0132-import-updates-child-rows-and-link-values.md) | Imports that update records (`mode: update`, `upsert`), child rows and link values, with a diff preview | implemented |
| [0133](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0133-openapi-from-models.md) | OpenAPI document generated from the models, and its docs page | implemented |
| [0134](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0134-module-data-patches.md) | Data patches in modules: ordered, run-once data changes inside the migration | implemented |
| [0135](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0135-visual-print-format-designer.md) | Visual print format designer: designs kept in the template file, site print formats in change sets, 58 mm paper | implemented |
| [0136](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0136-valkey-drivers-and-sms.md) | Valkey cache and realtime drivers, and SMS through a connector | implemented |
| [0137](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0137-app-tests.md) | App tests: `tests/<name>.rk` and `rangka test` on a throwaway database, with JUnit output | implemented |
| [0138](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0138-edge-scanners-scales-and-self-update.md) | rangka-edge scanners, scales and self-update in the kernel: `via: device` connectors, `device.read` starts flows, `/edge/config` connectors and update per outlet, heartbeat devices, the counter's scanner and scale | implemented |
| [0139](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0139-action-calls.md) | Action calls: a flow's `call` waits for the connector's answer (`answer:`, `on_fail:`, `timeout:`), also in a top-level `for_each`; flow actions, a button that runs a flow while the person waits | implemented |
| [0107](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0107-workflows.md) | Workflows: declared state machines on a model | implemented |
| [0140](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0140-audit-retention.md) | Audit log retention and purge | implemented |
| [0141](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0141-document-cost-from-valuation.md) | Document cost from a valuation record: `valuation:` on a model, `cogs` and `cogs_total` from the record that values each move | implemented |
| [0149](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0149-scaffolding-and-dev-watch.md) | Scaffolding and a dev loop: `rangka new` (module, model, flow, report) writes commented files that validate; `rangka serve --watch` reloads metadata on change in dev, keeping the last good one on errors | implemented |
| [0142](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0142-dynamic-link-model-field.md) | Dynamic links with a select model field: the select lists real models, and each row links, peeks, titles and searches in the model it picks | implemented |
| [0143](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0143-field-masking.md) | Field masking: `mask_for: [roles]` and `mask: {first, last}` send those roles `****1234`, never the value, in REST, MCP, exports, prints, history and webhooks | implemented |
| [0144](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0144-auto-repeat-on-a-record.md) | Auto-repeat on a record: "Ulangi" copies a submittable record on a calendar cycle, anchored to its day, driven by the scheduler | implemented |
| [0145](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0145-personal-reminders-on-records.md) | Personal reminders on records: "Ingatkan saya" at a time in the member's zone, a notice and optional WhatsApp, exactly once | implemented |
| [0146](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0146-gallery-view.md) | Gallery view: `views.gallery: {image, title, sub}` cards with lazy photos, pages of 48 as you scroll, saved as `view_type: gallery` | implemented |
| [0147](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0147-filter-panel-and-keyboard-shortcuts.md) | Filter panel with counts from the list aggregate (row scope kept), and keyboard shortcuts with a `?` map | implemented |
| [0148](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0148-print-formats-for-lists-and-reports.md) | Print formats for lists and reports: `format=html\|pdf` on a list, pivot or report export prints it on A4 with the letterhead, the filters worded, the header row on every page and the totals | implemented |
| [0152](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0152-impersonation-for-support.md) | Impersonation for support: an owner, or the host's support team under the owner's grant, views the app as a member, read only unless writes are asked for, time-boxed, with a banner, a notice to the member and every audit entry naming who was there | implemented |
| [0150](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0150-assignment-rules.md) | Assignment rules: `assign:` on a model hands new records to a role or people in turn (round-robin or least open), inside the write | implemented |
| [0151](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0151-follow-tags-and-share.md) | Follow a record, free tags with a list filter, and share one record with one person | implemented |
| [0154](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0154-background-reports.md) | Background reports: a report or pivot run as a job, kept 24 hours, cached by its input and the person's scope, announced when ready | implemented |
| [0153](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0153-ldap-sign-in-and-saml-group-gate.md) | LDAP and Active Directory sign-in: search-then-bind over LDAPS or StartTLS with a sealed service account, groups to roles, the password throttle and two-factor; `require_group` refuses and deprovisions on SAML and LDAP; SAML certificate view for rotation | implemented |
| [0156](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0156-extension-points-between-apps.md) | Extension points between apps: a flow or a script declares `extends: <model>.<event>` on a model of a unit it requires, ordered by `after:`/`before:` between units, shown in the process canvas and the catalogue | implemented |
| [0155](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0155-request-profiler.md) | Request profiler: an owner records one organisation's requests with their SQL statements and timings for up to 30 minutes | implemented |
| [0158](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0158-web-pages-and-blog.md) | Web pages and a blog: `type: page` portal pages of blocks (hero, Markdown, gallery, a menu read from a catalogue, map, contact through an intake form) rendered as cacheable HTML on the server, posts with categories, pictures, sitemap and robots, edited from Halaman publik as change sets | implemented |
| [0157](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0157-virtual-models.md) | Virtual models: `virtual:` (source `connector` or `query`) reads a model's records from a connector action or a read-only statement over the organisation's own models, with no table; grants, row scope and filters apply after the fetch; read-only, every write path refused | implemented |
| [0159](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0159-base-currencies-and-exchange-rates.md) | Base currencies other than IDR: `config.currency` per org (29 codes), base amounts as whole minor units (IDR unchanged), rounding per currency, exchange rates by hand and from connectors (`fx_rate` flow step), rupiah-only features refused or adapted | implemented |
| [0160](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0160-tenant-isolation-modes.md) | Tenant isolation modes: `db.isolation: schema` keeps each organisation's records in its own schema, `database` in its own database (partitions on `org_id`, `postgres_fdw`); recorded at first boot, changed only by `rangka isolation move` with the kernel stopped | implemented |
| [0161](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0161-secret-in-the-url-path.md) | A secret in the URL path: an action names the one secret auth field it sends in its path (`secret_in_path: auth.<field>`, Telegram Bot API), on a fixed https host listed in `hosts:`; the kernel redacts it from every URL it records | implemented |
| [0162](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0162-printer-status-and-fresh-locks.md) | Printers' real-time status from rangka-edge (paper, cover, online) kept, shown and a paper-out notice once per transition; find-or-create behind a lock is race-safe in database isolation mode (a start snapshot and a retry that takes the lock first) | implemented |
| [0163](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0163-settings-in-dashboards-and-body-secrets.md) | `settings.<model>` in a dashboard widget's `if:` and a work screen's `if:` and `set:`, checked by both validators; a secret in the request body: an action names the secret auth fields it sends there (`secret_in_body: [auth.<field>]`, Telegram `setWebhook`), each the whole value of one key of a JSON or form body | implemented |
| [0164](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0164-app-keys.md) | App keys: an integration key limited per installed app (read, write, submit), which may also propose a change of the installed apps | proposed |

The base contract (v0) follows.

<!--@include: ../../docs/contracts.md{2,}-->
