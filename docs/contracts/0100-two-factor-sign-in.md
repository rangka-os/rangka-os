# 0100: Two-factor sign-in (TOTP) with recovery codes

Status: as built (29 Nov 2026; fix round 1 the same day) · Owner of the change: rangka-os (schema, validators, kernel, CLI, web app, Console) ·
Affects: rangka-cloud (`withOwnerSession` signs in as an owner, who now has a second step), operators
(`rangka user two-factor-reset`), backups · Builds on: 0017 (secrets: envelope encryption), 0042 (upstream sign-in),
0055 (system sessions), 0056 (team, sign-in links), 0058 (PIN, paired devices), 0066 (notices), 0099 (throttle) ·
Issue: rangka-os#379 (part of #337).

## Context

- `system.rk` has had `auth.two_factor: off | optional | owners | everyone` (default `owners`) since the first schema,
  and every site template sets `owners`. Nothing reads it: `GET /api/v1/orgs/{id}/members` answers `two_factor:
  false` for everyone (`api/system.go`) and the Console shows owners in red.
- Owners and finance roles reach payroll, bank details and payment connectors with a password alone.

## Decision

### 1. What `system.rk` decides

```yaml
auth:
  two_factor: owners            # off | optional | owners | everyone; default owners
  two_factor_roles: [finance]   # new: more roles that must use it (under optional and owners)
```

| `two_factor` | Who may turn it on | Who must have it |
| --- | --- | --- |
| `off` | nobody; enrolment answers 403 `two_factor_off` and sign-in never asks (stored enrolments are kept, unused) | nobody |
| `optional` | everyone | the roles in `two_factor_roles` |
| `owners` (default) | everyone | `owner` and the roles in `two_factor_roles` |
| `everyone` | everyone | every member |

- "Must have it" is decided per account: the account must use two-factor when **any** of its memberships has such a
  role. A person who is a cashier in one organisation and owner in another uses it everywhere.
- A person who has turned it on is asked for it at every password sign-in, whatever their role, unless `off`.
- `two_factor_roles` entries must be roles of the installed modules and apps: both validators report an unknown one
  as `unknown_role` (error).
- An absent key means `owners`, as the schema says.

### 2. Which sign-in paths it covers

| Path | Second step | Why |
| --- | --- | --- |
| password (`POST /auth/login`, also `system: true`) | yes | the case this contract is for; a system session (0055) is a password session like any other, so it is no way around the second step |
| sign-in link (`POST /auth/link`, 0056 §4) | yes | it ends in a password session: when the person must use two-factor the link opens enrolment, never a full session |
| kernel as OIDC provider (`/oauth/authorize` form) | yes | the code is issued only after the second step; with a session the kernel already trusts, the session was full |
| password change (`POST /api/v1/me/password`) | needs a full session | a full session already passed the second step |
| upstream sign-in (0042) | no | the identity provider owns the second factor; the kernel cannot see whether it asked |
| SAML sign-in (0096) | no | as upstream sign-in: the organisation's identity provider owns the second factor; the session is pinned to that organisation |
| PIN on a paired device (0058 §2) | no | a PIN is set only from a recent full session, which passed the second step when the person needed one (a session that should have and did not is held, §4); the device was paired by someone signed in fully; owners cannot use a PIN. Under `everyone` or with `two_factor_roles`, a role allowed a PIN unlocks without a code: the PIN on that paired device is its second factor |
| paired device alone, API token, OIDC access token | no | made by a full session (or the device pairing); they act as that credential, not as a sign-in |

**No path around it.** Every path that ends in a full password session goes through the same decision
(`auth.Service.openSignIn`): password login, the OAuth form, a system session and the sign-in link. There is no
self-service password reset: the operator's `rangka user add --reset-password` sets a password and the second step
still applies at the next sign-in. A session in a pending state (§4) is refused by everything that reads a session
(`Resolve`, the OAuth session check, switching organisation, PIN setup), so it opens nothing but the second step.

### 3. TOTP

- RFC 6238 with HMAC-SHA-1, **6 digits**, **30-second** steps, accepted **one step either side** (±30 s drift).
- The secret is 20 random bytes, shown as base32 without padding and as an `otpauth://totp/Rangka:<email>?secret=…
  &issuer=Rangka&algorithm=SHA1&digits=6&period=30` URI and a QR code (PNG data URI made by the kernel with the QR
  encoder it already uses for QRIS; the web app adds no dependency).
- **Replays are refused.** The kernel keeps the last accepted step per account (`last_step`) and accepts a code only
  for a step after it, with a conditional update, so a code works once even when two requests race.
- **Secret at rest.** Sealed with the secrets store's envelope encryption (0017 §2): AES-256-GCM under a data key in
  `rk_org_keys` for the reserved scope `_kernel`, the data key wrapped by the KEK (`RANGKA_MASTER_KEY`, the Vault
  transit key or the key file); the ciphertext is bound to `rk_two_factor|<user id>`. A kernel without a KEK cannot
  encrypt: it stores the secret unsealed (`key_id = ''`), warns at start ("two-factor secrets are stored without
  encryption: set RANGKA_MASTER_KEY") and seals each one the next time it is used after a KEK is set.
  `rangka secrets rewrap` moves the `_kernel` data key with the others.
- **Enrolment** (`POST /auth/two-factor/enrol` → secret, URI, QR; `POST /auth/two-factor/confirm {code}`): the secret
  waits unconfirmed until a valid code is confirmed; only then is two-factor on. Starting again replaces an
  unconfirmed secret. From a full session, starting needs the current password too (`{password}`), so a stolen session
  cannot bind its own phone; from the pending enrolment state (§4) the password was just checked.

### 4. Sign-in with a second step

- A password sign-in that needs the second step opens a **pending session** instead of a full one: the same
  `rk_session` cookie, `rk_sessions.stage` = `two_factor` (asks for a code) or `enrol` (must enrol first), valid
  **10 minutes**. `POST /auth/login` answers **200** `{"step": "two_factor"}` or `{"step": "two_factor_enrol"}` with no
  user; the OAuth form shows a code field (or, for `enrol`, a note to finish in the app).
- A pending session counts as no session everywhere except `POST /auth/two-factor/verify`, `POST
  /auth/two-factor/enrol`, `POST /auth/two-factor/confirm` and `POST /auth/logout`. It is not activity (0055), not
  the first sign-in (0056 §2) and does not end sign-in links.
- `POST /auth/two-factor/verify {code}` takes a 6-digit code or a recovery code. Right: the pending session is
  replaced by a full one with a **new** cookie value (`rk_sessions.two_factor = true`), audited `auth.login` with
  `{two_factor: "totp" | "recovery"}`; answer `{user}` (plus `recovery_left` after a recovery code). Wrong: 401
  `two_factor_invalid`; it counts on the throttle of 0099 (pair, address and account keys of the session's account),
  and the 5th wrong code ends the pending session (sign in again).
- Confirming enrolment from the `enrol` state turns two-factor on, answers the recovery codes and makes the session
  full in the same way.
- **Switching organisation** (`POST /auth/org`): a password session without the second step cannot move into an
  organisation where the person's role must use it: 403 `two_factor_required`.
- **A session the second step should have covered is held (fix round 1).** A password or link session that did not
  pass the second step, of a person who now must use two-factor, is turned into a pending session (stage `enrol`, or
  `two_factor` when the person has enrolled meanwhile, at most 10 minutes) by the first thing that reads it: `Resolve`
  (every API route, MCP, SSE), the OAuth session check and the PIN's recent sign-in. That covers the sessions open at
  the upgrade, a promotion to owner, and a role joining `two_factor_roles`. The API answers **401
  `two_factor_required`** with `error.step` (`two_factor_enrol` or `two_factor`); the web app opens the second step
  at once, from the same browser, without asking for the password again (the upgrade nudge: an owner signed in when
  the release arrives enrols from that session). The session can mint no token, authorize no OAuth client, set no
  PIN, pair no device and do no owner action until it passes.
- **Not held, by design.** API tokens minted before the rule applied keep working (they act as the token, never as a
  person: `Human()` is false, so they reach no owner action, mint no token and approve nothing); removing the member, or
  a role change, revokes them (0043 §4). OIDC access tokens are stateless, last an hour and take the current role at each use. PIN
  sessions (a paired device, §2) and upstream sessions (§2) are not held. `POST /api/v1/me/sign-out-everywhere` ends
  sessions and forgets known browsers but leaves API tokens working.
- **Role changes end sessions.** Every change of a member's role ends their sessions (and API tokens) in that
  organisation: through the member API and Tim as before (0043 §4), and now also `rangka user add` with a new role.
  Not only the changes that newly require two-factor: the rule is simpler to reason about, and a session never
  outlives the role it was opened under. A full session whose person confirms an
  enrolment (Pengaturan → Keamanan) counts as having passed it from then on.

### 5. Recovery codes

- **10** codes, made when enrolment is confirmed and on request (`POST /api/v1/me/two-factor/recovery-codes {code}`,
  a current TOTP code required). Each is 16 characters from `abcdefghjkmnpqrstuvwxyz23456789` in groups of four
  (`abcd-efgh-jkmn-pqrs`, about 78 bits). Shown **once**; stored as SHA-256 (the codes are long random strings, so a
  slow hash adds nothing). Making new ones voids the old ones.
- Each works once (conditional update on `used_at`). Spaces, dashes and case are ignored when typed.

### 5a. Enrolment from the pending state: proof and notices (fix round 1)

Whoever holds the password of a person who must use two-factor and has not enrolled reaches the pending `enrol`
state. Before the secret is shown (`POST /auth/two-factor/enrol` from that state):

1. **An enrolment code**, when one is owed by the account: after an owner's reset (`DELETE
   /api/v1/members/{user_id}/two-factor` answers `200 {enrol_code, expires_in}`, shown once in Tim) or the operator's
   (`rangka user two-factor-reset` prints it). `xxxx-xxxx-xxxx`, valid 72 hours, stored as SHA-256 in
   `rk_two_factor_grants`; the owner or operator hands it over in person or by phone. Without it: 403
   `enrol_code_required`; wrong: 422 `enrol_code_invalid`. The code is spent by the **confirmed enrolment**, not by
   being typed: a pending session that ran out after typing it leaves it owed, and the next session needs it again.
   Once its 72 hours are over the requirement stays: 403 `enrol_code_expired` ("minta pemilik usaha mereset lagi"),
   until an owner or the operator issues a new one.
2. Else, **when the kernel mails itself** (`notify.email` driver `smtp`), a 6-digit code mailed to the account's
   address: the first call answers `202 {step: "email_code", to: "c***@saga.co.id"}` (a second call within a minute
   sends no second mail), then `{email_code}`; 10 minutes, wrong: 422 `email_code_invalid`. When the mail server
   cannot be reached: 502 `mail_unavailable` (the person asks an owner for a reset and its enrolment code). At most
   **3 mails per account per hour**, whatever the sessions (the account's `m:` key of `rk_auth_throttle`); past it 429
   `too_many_attempts` with `Retry-After`. A kernel whose notices go to a host and that has no SMTP of its own asks
   for nothing here.
3. Else, for a session **held** by §4 (it never passed the second step and its password was checked long ago, if by
   this person at all), the **current password** again: 403 `password_required`, then `{password}`; wrong: 401
   `bad_login` (counted on the throttle like any password).
4. Else nothing more is asked: the session has just passed the password, and the kernel can neither mail nor holds a
   reset code.

Wrong codes (enrolment code, mailed code, the first TOTP code of the confirmation) count on the throttle's keys of the
account (contract 0099 §3), as second-step codes do, and on the pending session's tries; the 5th ends the session.
`auth.enrol_proven` is audited with how.

Every confirmed enrolment (from the pending state or Pengaturan → Keamanan) raises **`kernel.auth.two_factor_enabled`**
(severity high, so it is mailed when the kernel mails): to the person, "Verifikasi dua langkah untuk akunmu diaktifkan
pada <UTC time> dari alamat <client address>. Kalau bukan kamu, hubungi pemilik usaha sekarang."; and, when the person
is an owner, to the other owners of each such organisation, "<name> mengaktifkan verifikasi dua langkah pada … dari
alamat …", linking to Tim. No secret is in either. `auth.two_factor_enabled` audits the address.

### 6. Pengaturan → Keamanan, and turning it off

`GET /api/v1/me/security` → `{two_factor: {mode, available, enabled, required, confirmed_at, recovery_left},
password: {min_length, can_change, breached_check}}`. The page enrols (QR, secret to type by hand, first code, the
codes to save), makes new recovery codes, turns two-factor off (`DELETE /api/v1/me/two-factor {code}`; 403
`two_factor_required` when the person must use it) and changes the password (0099 §6). Audit `auth.two_factor_enabled`,
`auth.two_factor_disabled`, `auth.recovery_codes_created`.

### 7. Reset by an owner or the operator

- `DELETE /api/v1/members/{user_id}/two-factor` (an owner with a browser session, not their own account: they use a
  recovery code or the operator) removes the member's secret and recovery codes and ends every session of the account,
  so the person signs in again and, if they must use it, enrols again with the one-time enrolment code the answer
  carries (`200 {enrol_code, expires_in}`, §5a); it also revokes the account's `rk_known` cookies. Refused with 403 `two_factor_reset_elsewhere`
  when the account belongs to an organisation where the caller is not an owner: an owner of one business must not
  weaken another business's member.
- On the server: `rangka user two-factor-reset <email>` (no organisation check: the operator runs the installation); it
  prints the enrolment code.
- Audit `auth.two_factor_reset` (actor the owner or `cli`, target `user/<email>`) and notice
  `kernel.auth.two_factor_reset` to the person (severity `high`, link `/app/#/pengaturan/keamanan`): "Verifikasi dua
  langkahmu direset oleh <who>. Kalau kamu tidak memintanya, hubungi pemilik usaha."

### 8. What the API reports

- `GET /api/v1/orgs/{id}/members` and `GET /api/v1/team`: `two_factor` is true when the account has a confirmed
  enrolment; both add `locked` (0099 account key locked now).
- `/system/status` `capabilities.auth` adds `two_factor` (the mode), `two_factor_roles`, `password_min_length` and
  `breached_passwords: {online, list}` (`list` true when a file is set; never its path).

### 9. Backups

- **Whole-database archive:** keeps `rk_two_factor`, `rk_two_factor_recovery` and the `_kernel` data key (its KEK id in
  `kek_ids`), so a restored kernel with the same KEK keeps everyone's second factor.
- **Organisation archive:** leaves both tables out (listed in `excluded`). They are per-account and the `_kernel` data
  key is the installation's (like the SP keys of contract 0096 and the push devices of 0098), so one organisation's
  archive cannot carry them. After an organisation restore, people who must use two-factor enrol again at their next
  sign-in.
- `rk_auth_throttle` is in no archive (0099 §7).
- **Without a KEK** (fix round 1, decided: keep them, warn loudly). A whole-database archive written by a kernel with
  unsealed secrets counts them in the manifest (`unsealed_two_factor`) and `rangka backup` prints a warning on stderr
  that the archive holds that many two-factor secrets unencrypted. Leaving them out would make every enrolled person
  re-enrol after a restore and hide nothing the database itself does not already show.
- **Restored without the key.** A sealed secret this kernel cannot open (no `RANGKA_MASTER_KEY`, or another one)
  answers the second step with **503 `two_factor_key_missing`** ("Server belum bisa membaca verifikasi dua langkah:
  kunci server (RANGKA_MASTER_KEY) belum dipasang atau berbeda. Hubungi operator server.") and logs it, not a 500.

### 10. Storage

```sql
rk_two_factor (user_id primary key → rk_users, secret bytea, nonce bytea, key_id text, confirmed_at timestamptz,
               last_step bigint, created_at timestamptz)
rk_two_factor_recovery (user_id → rk_users, code_hash text, used_at timestamptz, primary key (user_id, code_hash))
rk_sessions + stage text not null default '', two_factor boolean not null default false, tries int not null default 0
```

## Consequences

- With the default `owners`, every owner who signs in with a password is sent to enrolment at their next sign-in.
  Sessions open when the setting arrives keep working until they end (`auth.session_ttl`). API tokens keep working.
- rangka-cloud: `withOwnerSession` gets `{"step": …}` instead of a user. It should keep the owner's TOTP secret it
  enrolled (and answer the second step) or move to an API token.
- Upstream sign-in carries no second factor from the kernel's side; a business that needs one asks its identity
  provider for it.

## Fix round 1 (security review, 29 Nov 2026)

- **M1 (held sessions), §4.** `auth.Service.holdStaleSession`, called from `resolve`, `sessionPrincipal` and
  `RecentSignIn`; `api.authed` answers 401 `two_factor_required` with the step; the web app opens the step at boot and
  in the expired-session dialog. `rangka user add` with a new role now ends the member's sessions and tokens there.
  Tests: `auth/fixround1_test.go` `TestStaleSessionIsHeld` (upgrade, `two_factor_roles`, promotion to owner, an enrolled
  person held for a code, upstream untouched) and `server/twofactor_fix_test.go` `TestStaleSessionHeldHTTP` (the review's
  probe: promoted while signed in, `POST /api/v1/tokens` → 401 `two_factor_required`, the same cookie enrols and then
  mints; the upgrade; a role joining `two_factor_roles`), `cmd/rangka` (a role change ends sessions).
- **M3 (enrolment takeover), §5a, §7.** Enrolment codes after a reset, mailed codes, notices to the person and the
  other owners. Tests: `TestEnrolmentIsTold`, `TestEnrolProofByMail`, `TestEnrolProofByEnrolCode` (auth) and
  `TestEnrolmentProofAndNoticesHTTP` (the mailed code, the notices in `rk_notices` with the address, the owner's reset
  with its code, no mail when a code is due).
- **L3, §9.** The manifest count and the warning; 503 `two_factor_key_missing`. Tests: `backup` `TestSealedTwoFactorRestores`
  (a sealed secret restored with its KEK opens, another KEK does not), the count in `TestTwoFactorAndSignInCountersInArchives`,
  `auth` `TestSealedSecretWithoutKey`, and the 503 over HTTP in `TestEnrolmentProofAndNoticesHTTP`.
- **I1:** the PIN row of §2 now says what holds. **I4:** a pending session can no longer replace an unconfirmed secret
  without the proof of §5a when one is asked. `POST /api/v1/me/sign-out-everywhere` ends every session and revokes
  `rk_known` (0099 §3).
- **Also fixed:** `POST /auth/org` answered a refused switch (`ErrSwitchNeedsTwoFactor`) with a 500; it is now 403
  `two_factor_required` as §4 says.

## Minors after re-review (29 Nov 2026)

- **N1:** a held session proves the password again (§5a, 3). Tests `TestHeldSessionReentersPassword` (auth) and
  `TestStaleSessionHeldHTTP` (403 `password_required`, 401 with a wrong password, 200 with the right one).
- **N2:** the enrolment code is deleted in the confirmation's transaction; an expired one answers 403
  `enrol_code_expired` until a new reset. Test `TestEnrolProofByEnrolCode` (owed again by a new session after being
  typed, gone after the confirmation, expired stays required, a new code works).
- **N4:** 3 enrolment code mails per account and hour; wrong enrolment, mailed and confirmation codes count on the
  account key. Test `TestEnrolMailsPerAccount`.
- **N6:** every 503 `two_factor_key_missing` carries the fixed message only; the detail (key ids, the underlying
  error) is logged. Test in `TestEnrolmentProofAndNoticesHTTP` (a full session renewing its codes under another KEK).
- **Info:** a pending session (held or from a sign-in) answers every request with 401 `two_factor_required` and its
  `step`, not only the first; the web app keeps an open second-step dialog when a plain 401 arrives alongside
  (`nextExpired`, `web/app/test/security.test.js`). What is not held is listed in §4.

## As built

Built on `feat/auth-hardening` (29 Nov 2026) as decided above, with these specifics:

- **Code.** `kernel/internal/auth/totp.go` (RFC 6238, recovery codes), `auth/twofactor.go` (modes, `secondStep` and
  `openSignIn`, pending sessions, verify, enrol and confirm, disable, renew, reset, the `rk_known` cookie),
  `auth/service.go` (`Resolve`, `SwitchOrg` and the OAuth session check ignore a pending session; `startSession`
  records `two_factor`), `auth/signin_link.go` (the link ends in `openSignIn`), `auth/oidc.go` (the code form and the
  enrolment note on the kernel's sign-in page), `secrets/kernel_seal.go` (`SealKernel` / `OpenKernel`, scope
  `_kernel`), `api/twofactor_api.go`, `api/system.go` (members `two_factor` and `locked`, `capabilities.auth`),
  `engine.NoticeAccount`, `cmd/rangka/user.go` (`rangka user two-factor-reset`, the notice only with `--apps`),
  `backup.kernelTables`.
- **Web.** `web/app/security.js`: the second step and enrolment inside the sign-in screen (also after a sign-in
  link), Pengaturan → Keamanan (`#/pengaturan/keamanan`, in the account menu for everyone), the recovery codes with
  Salin and Unduh and a "saved" check before Selesai. The QR is the kernel's PNG (the `rsc.io/qr` encoder already used for
  QRIS); no new JS dependency. Tim shows "2 langkah" and "Terkunci" with "Buka kunci" and "Reset 2 langkah"; the
  Console's member table shows a locked sign-in with "Buka kunci" for an owner in their own organisation.
- **`/system` reports the real value:** `GET /api/v1/orgs/{id}/members` (`two_factor` from `rk_two_factor`, no longer
  hard-coded `false`) and `capabilities.auth.two_factor`.
- **Audit kinds:** `auth.login` (data `two_factor: enrol | totp | recovery`), `auth.two_factor_failed`,
  `auth.two_factor_enabled`, `auth.two_factor_disabled`, `auth.recovery_codes_created`, `auth.two_factor_reset`.
- **Without a KEK** the secret is stored unsealed (`key_id = ''`), `rangka serve` logs "auth: two-factor secrets are
  stored without encryption: set RANGKA_MASTER_KEY (run rangka keygen)" when `two_factor` is not `off`, and the next
  accepted code seals it once a KEK is set.
- **Tests.** `auth/twofactor_test.go`: the RFC 6238 vectors, the ±1 drift window (±2 refused), replays (the same code,
  an older step after a newer one, two racing requests with one code, the enrolment's confirming code), recovery codes
  (stored as SHA-256 only, case and spacing ignored, once each, renewal voids the old ones), the secret sealed at rest
  and sealed later when stored without a KEK, a pending session refused by `Resolve`, the OAuth session check,
  `SwitchOrg` and `RecentSignIn` and expiring after 10 minutes, the 5th wrong code ending it and counting on the
  throttle, a new token on promotion, per-role enforcement for every mode and `two_factor_roles` (and an absent key
  as `owners`), every sign-in path (password, system session, the OAuth form, switching organisation, upstream
  without a step), the sign-in link opening enrolment instead of a session, the owner's reset.
  `server/twofactor_e2e_test.go` `TestTwoFactorEnrolAndSignInEndToEnd` drives it all over HTTP against a real kernel
  with a KEK. `web/app/test_app.py` `test_two_factor_enrol_and_sign_in` does it in Chromium at 1280 and 400 px.
  `secrets/kernel_seal_test.go`, `backup` (`TestTwoFactorAndSignInCountersInArchives`), `cmd/rangka`
  (`TestUserUnlockAndTwoFactorReset`) and `web/app/test/security.test.js`.
- **Dev-open (fix, 9 Dec 2026).** `Resolve` checked `--dev-open` before the pending session, so a person half-way
  through signing in (password passed, second step owed) was answered as the default org's owner (`via: dev`), in
  that org, even when they had signed in to another. The order is now: full session, paired device, pending session
  (401 `two_factor_required` with its `step`, as without dev-open), then dev-open. Dev-open stands in for anonymous
  requests only: a cookie naming a session row the kernel issued that no longer counts (expired, full or pending) is
  refused with 401 `unauthenticated`, so the person signs in again instead of silently landing in another
  organisation; a cookie naming no row (signed out, an earlier demo database) is anonymous and gets the dev
  principal. Test `server/multiorg_test.go` `TestDevOpenKeepsSessions`.
- **Follow-ups:** an `amr`/`acr` check of upstream id_tokens for businesses that want proof of the provider's second
  factor; passkeys (`auth.passkeys`) as a second factor: built in contract 0127.
