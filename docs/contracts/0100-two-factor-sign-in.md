# 0100: Two-factor sign-in (TOTP) with recovery codes

Status: as built (29 Nov 2026) · Owner of the change: rangka-os (schema, validators, kernel, CLI, web app, Console) ·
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
| PIN on a paired device (0058 §2) | no | the device was paired by someone signed in fully, and owners and desk roles cannot use a PIN |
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
  organisation where the person's role must use it: 403 `two_factor_required`. A full session whose person confirms an
  enrolment (Pengaturan → Keamanan) counts as having passed it from then on.

### 5. Recovery codes

- **10** codes, made when enrolment is confirmed and on request (`POST /api/v1/me/two-factor/recovery-codes {code}`,
  a current TOTP code required). Each is 16 characters from `abcdefghjkmnpqrstuvwxyz23456789` in groups of four
  (`abcd-efgh-jkmn-pqrs`, about 78 bits). Shown **once**; stored as SHA-256 (the codes are long random strings, so a
  slow hash adds nothing). Making new ones voids the old ones.
- Each works once (conditional update on `used_at`). Spaces, dashes and case are ignored when typed.

### 6. Pengaturan → Keamanan, and turning it off

`GET /api/v1/me/security` → `{two_factor: {mode, available, enabled, required, confirmed_at, recovery_left},
password: {min_length, can_change, breached_check}}`. The page enrols (QR, secret to type by hand, first code, the
codes to save), makes new recovery codes, turns two-factor off (`DELETE /api/v1/me/two-factor {code}`; 403
`two_factor_required` when the person must use it) and changes the password (0099 §6). Audit `auth.two_factor_enabled`,
`auth.two_factor_disabled`, `auth.recovery_codes_created`.

### 7. Reset by an owner or the operator

- `DELETE /api/v1/members/{user_id}/two-factor` (an owner with a browser session, not their own account: they use a
  recovery code or the operator) removes the member's secret and recovery codes and ends every session of the account,
  so the person signs in again and, if they must use it, enrols again. Refused with 403 `two_factor_reset_elsewhere`
  when the account belongs to an organisation where the caller is not an owner: an owner of one business must not
  weaken another business's member.
- On the server: `rangka user two-factor-reset <email>` (no organisation check: the operator runs the installation).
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
- **Follow-ups:** an `amr`/`acr` check of upstream id_tokens for businesses that want proof of the provider's second
  factor; passkeys (`auth.passkeys`) as a second factor.
