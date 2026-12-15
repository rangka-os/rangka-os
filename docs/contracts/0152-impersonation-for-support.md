# 0152 Impersonation for support

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (kernel auth, REST, MCP, engine, audit,
record history, notices, web app) · Affects: owners (Tim, Keamanan), members (a notice and a list on Keamanan), the
hosting side (new `/_rangka/` endpoints; the staff console that calls them is a follow-up in the host's repository) ·
Builds on: 0040 §1 (`/_rangka/` endpoints), 0055 (activity), 0056 (Tim), 0066 (notices), 0101 (record history), 0114
(sessions, IP allowlist), 0123 (audit and access log) · Issue: rangka-os/rangka-os#383 (part of #337)

## Context

- Support cannot see what a member sees without their password. Owners asked "Rani says she has no Ajukan button" and
  had no way to check other than sitting next to her, or giving out her password.
- The kernel's principal is one person (`auth.Principal.User`): every permission, row scope, outlet scope and field
  rule reads it. A view "as Rani" that runs through the same principal shows exactly what Rani sees and cannot show
  more.
- The dangerous parts of impersonation in other products are known: writes that look like the member's, tokens
  minted in the member's name that outlive the session, chains (an impersonated admin impersonating someone else),
  impersonating someone with more rights than the impersonator, and audit trails that lose who was really there.

## Decision

### 1. Words

- **Impersonation** (UI: *Lihat sebagai*): a time-boxed view of the app as one member of one organisation. A row of
  `rk_impersonations` names the member (`user_id`), who is behind it (`by_kind` `owner` or `support`, `by_email`,
  `by_name`, `by_user_id` for an owner), the `reason`, whether `writes` were asked for, and when it started, expires
  and ended (`ended_at`, `ended_by`, `end_reason`). It is never deleted when it ends: it is the record of the view.
- **Impersonator**: the person at the keyboard: an owner of the organisation, or the host's support person.
- **Support grant**: an owner's approval that lets the host's support team open impersonations for a while
  (`rk_support_grants`).

### 2. An owner views as a member

`POST /api/v1/impersonations {user_id, reason, minutes?, writes?}` → `201 {impersonation}`.

1. **Who may.** An owner of the organisation with a full browser session (`Via session`, not a system session, a PIN
   session, dev-open, an API token, an OIDC or assistant token): `403 impersonation_needs_session` otherwise, `403
   owner_only` for a member who is not an owner.
2. **As whom.** A member of the same organisation who is not an owner and not the owner themselves: `403
   impersonation_target` for an owner (any owner: an owner never views as another owner) or oneself, `404 not_found`
   for anyone else. Only owners impersonate and owners are never the target, so the member viewed as never has rights
   the impersonator lacks.
3. **How long.** `minutes` 5 to 120 (default 30; `400 invalid` outside), and never past the owner's own session. A
   `reason` of 1 to 500 characters is required.
4. **Where it lives.** The owner's own session row carries it (`rk_sessions.impersonation_id`): every tab of that
   browser views as the member, and when it ends the same session is the owner's again. A session carries at most one
   (`409 impersonation_chain`; the update is conditional, so two tabs starting at once cannot both win).
5. **Resolving.** Each request resolves the session, then the impersonation: the principal's `User` is the member
   (their roles, outlets, record), `Impersonation` says who is behind it. It ends by itself (`end_reason`), and the
   session answers as the owner again, when:
   - its time is up (`expired`);
   - the member left the organisation or became an owner, or the impersonator is no longer an owner
     (`member_changed`);
   - the session signed out or was ended (`signed_out`; the owner's other session ends do the same through the row);
   - the owner ended it (`ended`, `POST /api/v1/impersonations/{id}/end`), or the impersonator did (`DELETE
     /api/v1/impersonation`).
   An open event stream re-checks it at its heartbeat (0114 §4) and closes when it is over.
6. **Not the member's activity.** The view never stamps the member's `last_active_at` (0055), never counts as their
   first sign-in and never ends their sign-in links. The IP allowlist (0114 §5) applied is the impersonator's: the
   owner's own role for an owner; none for support, which the owner's grant vouches for.

### 3. The host's support team

The kernel holds the approval and the sessions; the host's staff console only asks.

1. **The owner approves.** `POST /api/v1/support-grants {hours?, writes?, note?}` (owner, browser session; `hours` 1
   to 168, default 24; `note` up to 500 characters) → `201 {grant}`. `GET /api/v1/support-grants` lists the grants
   (`host: true` when the kernel has `/_rangka/` endpoints, so the app offers the button only where a host can use
   it). `DELETE /api/v1/support-grants/{id}` revokes one and ends every support impersonation open under it
   (`grant_revoked`). Audited `support.granted` and `support.revoked`.
2. **The host asks** (only with `X-Rangka-Internal`, contract 0040 §1; without `RANGKA_INTERNAL_TOKEN` these routes do
   not exist):
   - `GET /_rangka/support-grants?org=<id>` → `{data}`: the active grants.
   - `POST /_rangka/impersonations {org, grant, user_id | email, by_email, by_name?, reason, minutes?, writes?}` →
     `201 {impersonation, code, code_expires_at, link}`. The grant must be active (`403 support_not_granted`) and allow
     writes when they are asked for (`403 support_writes_not_granted`); the member follows §2.2 (`403
     impersonation_target` for an owner); the time follows §2.3 and never passes the grant's end. `by_email` names
     the support person (the host's own staff identity; the kernel records it as given). Audited
     `impersonation.issued`.
   - `DELETE /_rangka/impersonations/{id}?org=<id>` → `204`: the host ends one.
3. **The support person's browser** opens `link` (`<issuer>/app/#/masuk/dukungan?k=<code>`); the app posts `POST
   /auth/impersonation {code}` and gets a session cookie of method `support` whose user is the member and whose life
   is the impersonation's. The code is 32 random bytes, stored hashed, used once, and dies after **5 minutes**
   (`401 impersonation_code_invalid`). A session that came with the request is signed out first (no fixation). The
   member's own session list (`GET /api/v1/me/sessions`) and the Tim session count leave support sessions out: they
   are not the member's. When the impersonation ends, the support session is deleted (`401` next).

### 4. What a session viewing as a member may do

The REST guard (`impersonationGuard`, run for every authenticated request, MCP included) decides before any handler:

1. **Reads** (`GET`, `HEAD`) of `/api/v1/...`, `/auth/me` and `/mcp` pass, with the member's rights only.
2. **Always allowed writes:** ending the view (`DELETE /api/v1/impersonation`), computing a form's values (`POST
   /api/v1/compute/{model}`, nothing stored) and `POST /mcp`, whose tools the MCP handler limits to the read-only
   ones (annotated `readOnlyHint`): `tools/list` lists only those and any other tool answers JSON-RPC error `-32001`
   with `data.code impersonation_read_only`. MCP stays read only even when writes were asked for.
3. **Read only (the default):** every other write answers **`403 impersonation_read_only`**. This is the acceptance of
   #383.
4. **With writes asked for:** only the member's work passes: records (`/api/v1/r/...`: create, change, delete, submit,
   cancel, actions, comments, assignments, attachments), `DELETE /api/v1/attachments/{id}`, saved views, bulk edits,
   imports, restoring from Sampah, `POST /api/v1/flows/{name}/run` and `POST /api/v1/m/{name}`. The rest answers
   **`403 impersonation_forbidden`**: approval decisions, change sets, purging Sampah, tokens and integration keys,
   devices and PINs, team and members, settings, connectors and webhooks, push devices, the assistant chat (it mints
   a token for the member), switching organisation and the member's own preferences.
5. **Never, whatever was asked:** the member's account, credentials and tokens. Besides §4.4, the guard refuses the
   GETs of `/api/v1/me/security`, `/api/v1/me/sessions`, `/api/v1/me/passkeys`, `/api/v1/me/two-factor`,
   `/api/v1/me/push`, `/api/v1/integration-keys` and the connector consent callback (a GET that stores credentials),
   and anything outside `/api/v1`, `/auth/me` and `/mcp` (`403 impersonation_forbidden`). `POST /auth/saml/{org}/link`
   refuses too, the OAuth authorize page does not take such a session (no OIDC token is minted for the member), and
   `POST /auth/org` refuses to move it (`/auth/me` lists only the current organisation). No API token, OIDC token or
   assistant token can start an impersonation (§2.1), so nothing chains through them.
6. **The engine's backstop.** A unit of work that wrote a record under a read-only impersonation is rolled back with
   `403 impersonation_read_only`, whatever route started it.

Every refusal is counted on the impersonation (`refused`) and audited `impersonation.refused` (method, path, code).

### 5. Audit and history: who was really there

- Every request of an impersonating session runs with the impersonation in its context. **Every audit entry** written
  for it (record changes, access log entries, exports, refusals: all of `rk_audit`) gets `data.impersonation: {id,
  by, kind}`; data that was not an object is kept under `data.value`. The entry's `actor` stays the member, as the
  rights were theirs.
- Each write let through (§4.4) is audited `impersonation.write` (method, path, the status it answered) and counted
  (`writes_made`).
- A record version written under it stores `impersonator` (`rk_record_versions.impersonator`), shown by `GET
  .../versions` as `impersonator` next to `actor`.
- `impersonation.started`, `.issued` and `.ended` have the impersonator as `actor`, the member as target (`user/<email>`)
  and the reason, kind, grant, writes and end in `data`.
- The audit log's actor filter (`GET /api/v1/audit?actor=`, `GET /api/v1/system/audit?actor=`) also matches
  `data.impersonation.by`: filtering by the owner or the support person shows what they did as anyone.

### 6. Limits

| What | Limit |
| --- | --- |
| A view (owner or support) | 5 to 120 minutes, default 30; never past the owner's session or the support grant |
| A support grant | 1 hour to 7 days, default 1 day |
| A support code | 5 minutes, once |
| Reason / note | 500 characters |
| Views per session | 1 (no chain) |

### 7. Telling the member

- When a view starts (for support: when the code is used), the member gets the notice
  `kernel.auth.impersonation_started` ("{by} melihat aplikasi sebagai kamu", with the end time, read only or not, and
  the reason); when it ends, `kernel.auth.impersonation_ended` with the number of changes saved in their name. Both
  through 0066 (in-app, e-mail and push as the member's preferences say), in the member's language.
- For support, the owner who gave the grant gets the same two notices about the member.
- `GET /api/v1/me/impersonations` lists who viewed as the caller in this organisation (newest 50). Keamanan shows it as
  "Dilihat sebagai kamu".

### 8. Web app

- **Tim** (`#/pengaturan/tim`, owners): "Lihat sebagai" on every row that is not an owner and not the owner's own
  (also when the host manages the team). The dialog asks the reason, the length (15, 30, 60 or 120 minutes) and, only
  when ticked, "Boleh menyimpan perubahan atas namanya". Starting reloads the app as the member.
- **Akses dukungan** card on Tim: the active grants (Cabut), "Beri akses" where a host is present (1 hour, 1, 3 or 7
  days; writes; note), and the views open now (Akhiri).
- **The banner**, on every page and in both shells while viewing as a member: "Kamu melihat sebagai Rani · hanya baca
  · berakhir 14.30 (25 menit lagi)" and "Selesai". Yellow when read only, red when writes are on. At the end time the
  app reloads (the owner's own view, or the sign-in screen for support).
- While read only the app is in its read-only mode (no save buttons, as in a preview); the assistant is off; Keamanan
  says the account's security is the member's own.
- `#/masuk/dukungan?k=<code>`: the support person's page that trades the code (§3.3).

## Decisions made while building (the issue left them open)

1. **Only owners impersonate, inside their organisation; owners are never the target.** Roles are site-defined, so
   the kernel cannot rank two non-owner roles; making the owner the only impersonator and never a target is the rule
   that guarantees no escalation without ranking. A head-office or manager role that wants to help a cashier asks the
   owner.
2. **The view rides on the owner's own session** rather than a second cookie: no second credential exists, it cannot
   outlive the owner's session, signing out ends it, and "Selesai" returns to the owner without signing in again.
3. **Support is an owner's grant plus a host request**, not a standing staff right: the kernel never trusts the host
   to open a view of an organisation whose owner did not say yes, and the grant bounds time and writes. The host's
   staff identity (`by_email`) is taken as given; the host authenticates its own staff.
4. **The write allowlist is by route** (records and the member's day-to-day work) instead of by method: new routes are
   refused while impersonating until someone decides otherwise. Approval decisions are refused even with writes: an
   approval is a person's sign-off and must not be forged.
5. **MCP is read only** during a view whatever was asked: the browser is the support surface, and each MCP write tool
   would need its own audit story.
6. **`actor` stays the member** in audit entries and versions, with the impersonator alongside (`data.impersonation`,
   `impersonator`), and the actor filter matches both. Permission-shaped readers of the log (hiding record entries by
   model for row-scoped members, the access log's 5-minute collapse) keep working unchanged.
7. **No `.rk` key.** The feature is on for every owner; a site that never uses it behaves exactly as before. An
   opt-out (`auth.impersonation: false`) can be added later if a customer asks.
8. **Address limits are the impersonator's** (§2.6): an owner at home can view as a cashier whose role is limited to
   the shop's network, and support is not blocked by the member's network.
9. **Refused GETs count** in `refused` as well as refused writes: the number is "requests refused".

## What stays out

- **The staff console** that lists grants, asks for a code and opens the link lives in the host's repository and is a
  follow-up there (`GET /_rangka/support-grants`, `POST /_rangka/impersonations`, `DELETE /_rangka/impersonations/{id}`
  are what it calls).
- **Async work** started by an allowed write (queued actions, flows that run later) runs as the member without the
  impersonation in its context; its start is audited as `impersonation.write`.
- **A member ending a view** themselves: the owner decides; the member is told and sees the list.
- Personal data request exports (0128) do not include `rk_impersonations` yet.

## Consequences

- New tables `rk_impersonations` and `rk_support_grants` (org data under RLS, carried by backups like `rk_sessions`),
  `rk_sessions.impersonation_id`, `rk_record_versions.impersonator`. Additive; existing rows read `''`.
- `auth.Principal` gains `Impersonation`; every place that trusted "a browser session is the person" now gets the
  member with the guard in front.
- `GET /auth/me` answers `impersonation` (null outside a view).

## Tests

- `kernel/internal/server/impersonation_test.go` (database): read only by default (writes refused with
  `impersonation_read_only`, nothing changed, account and tokens refused, no chain, the member's rights only, refusals
  audited with the owner, notices, `/auth/me`, end); who may start and as whom (self, another owner, unknown, no
  reason, too long, a non-owner, an API token); writes asked for (allowed within the member's rights, `permission_denied`
  beyond them, approvals and change sets refused, version `impersonator`, `impersonation.write`, the record's audit
  entry tagged); expiry, member becoming owner, sign-out, the event stream's check; MCP read tools only; support under a
  grant (no grant, writes beyond it, the owner as target, the public 404, one-time code, the member's sessions, owner
  notice, revoke ends the session).
- `kernel/internal/api/impersonation_guard_test.go`: the guard's table for read only and writes.
- `kernel/internal/store/impersonation_test.go`: the audit tag on every data shape.
- `web/app/test/impersonate.test.js`: banner text, read-only flag, dialog and grant bodies, who can be viewed as, the
  support code.
- `web/app/test_app.py` `test_impersonate_view_as`: Tim → Lihat sebagai → banner, refused save, Keamanan closed,
  Selesai, and the member's "Dilihat sebagai kamu", at 1280 and 400 px.
