# 0127: Passkeys

Status: implemented (10 Dec 2026) · Owner of the change: rangka-os (kernel, web app) · Affects: rangka-cloud (a kernel
behind more than one host name lists the extra origins in `RANGKA_PASSKEY_ORIGINS`; `withOwnerSession` may now meet
`{"step": "two_factor", "methods": ["passkey"]}`), operators (`rangka user two-factor-reset` also removes passkeys),
backups · Builds on: 0042 §6 (`auth.password` leaves passkeys alone), 0055 (system sessions), 0066 (notices), 0096 §4
(an organisation that requires SSO), 0099 (throttle, `rk_known`), 0100 (pending and held sessions, the enrolment proof,
the owner's reset), 0114 (sessions, IP allowlist) · Issue: rangka-os#380 (part of #337).

## Context

- Phones are where staff work, and a phone already holds a key that only its owner's fingerprint, face or screen PIN
  unlocks. A password typed on a phone is the weakest step of signing in.
- `system.rk` has had `auth.passkeys: true` since the first schema; nothing read it. Contract 0100 left "passkeys as a
  second factor" as a follow-up, and 0042 §6 already says `auth.password` does not limit passkeys.
- Two-factor (0100) is TOTP only: a person who must use it needs an authenticator app and types six digits at every
  password sign-in.

## Decision

### 1. What `system.rk` decides

```yaml
auth:
  issuer: https://kopi.example   # the relying party: its host is the WebAuthn RP ID, its origin the page origin
  passkeys: true                 # default true; false: no ceremony runs, stored passkeys are kept and count for nothing
```

- **Relying party.** The kernel is the relying party. Its id is the host of `auth.issuer` (`kopi.example`), its name
  "Rangka". An issuer whose host is an IP address cannot be one (browsers refuse WebAuthn there): passkeys are then
  *unavailable*, every ceremony answers 409 `passkeys_unavailable`, `rangka serve` logs it at start, and nothing else
  changes.
- **Origins.** A ceremony runs only for a page at the issuer's origin; at an origin of `RANGKA_PASSKEY_ORIGINS` (exact
  origins, separated by commas or spaces) whose host is the relying party's host or below it (`https://app.kopi.example`);
  or, when the issuer host is `localhost`, at any `localhost` port (a development or test kernel listens on another port
  than its issuer names). The origin is taken from the request's `Origin` header when the ceremony begins (no header or
  another origin: 403 `passkey_origin`), kept with the challenge, and checked again in the signed client data when it
  ends. The kernel's cross-origin guard (`RANGKA_CORS_ORIGINS`) runs first, so a foreign page is refused before this.
- `auth.passkeys: false` (or unavailable): passkeys are no sign-in and no second factor. A person whose only second
  factor was a passkey and who must use two-factor is sent to TOTP enrolment at the next password sign-in.

### 2. Ceremonies

Every ceremony is two calls. The first answers `{challenge_id, options: {publicKey: …}}` for `navigator.credentials`;
the second sends `{challenge_id, credential}` (the `PublicKeyCredential` as WebAuthn JSON). The kernel keeps the
WebAuthn session data server-side in `rk_passkey_challenges` under the sha256 of `challenge_id`, bound to the ceremony
kind and to the session that began it; it is used once (deleted when read) and lasts **5 minutes**. A spent, foreign,
or expired challenge answers 409 `passkey_expired`.

| Route | Who | What |
| --- | --- | --- |
| `POST /auth/passkey/sign-in/options` | anyone | discoverable sign-in: no account named, user verification **required** |
| `POST /auth/passkey/sign-in {challenge_id, credential, org?}` | anyone | a full session (§4), answered as `POST /auth/login` |
| `POST /auth/two-factor/passkey/options` | a pending session at stage `two_factor` | the account's passkeys allowed, user verification **preferred** |
| `POST /auth/two-factor/passkey {challenge_id, credential}` | the same | the pending session becomes full (§3) |
| `POST /auth/passkey/register/options {password? enrol_code? email_code?}` | a full browser session, or a pending session at stage `enrol` | a discoverable credential, user verification **required**, attestation `none`, the account's passkeys excluded |
| `POST /auth/passkey/register {challenge_id, credential, name}` | the same | the passkey is stored; from the pending enrolment the session becomes full |
| `GET /api/v1/me/passkeys` | a full browser session | `{available, max, passkeys: [{id, name, created_at, last_used_at, synced}]}` |
| `DELETE /api/v1/me/passkeys/{id} {password}` | a full browser session | removes it and ends the sessions it opened |

**What the kernel checks** (with `github.com/go-webauthn/webauthn`, §10): the challenge; the client data type and
origin (§1); the relying party id hash; user presence always, and user verification where required; the signature
with the stored public key (ES256, EdDSA, RS256 and the other algorithms the library accepts); the attestation
statement of whatever format the authenticator sends (with `none` requested, almost always `none`); the backup flags
(backup eligibility never changes; backed up without eligible is refused); and the **sign counter**: it must move
forward, unless the authenticator keeps none (stored and new both 0, as synced passkeys do). The counter column moves
with a conditional update, so two answers racing with one counter value cannot both pass. A counter that went back is
a cloned authenticator: 401 `passkey_cloned`, audited `auth.passkey_cloned`, and the person is told
(`kernel.auth.passkey_cloned`, high) to remove that passkey.

A refused passkey answers 401 `passkey_invalid` at sign-in and in the second step, 422 when adding one. The library's
reason goes to the log, never to the answer.

### 3. A passkey is a second factor

- **It answers the second step.** A password (or sign-in link) sign-in of a person who has a TOTP enrolment *or a
  passkey* opens the pending session of 0100 §4 at stage `two_factor`. The answer lists what can answer it:
  `{"step": "two_factor", "methods": ["totp", "recovery", "passkey"]}` (the subset the account has). A held session's
  401 `two_factor_required` carries the same `methods`.
- **It satisfies "must use two-factor".** 0100 §1's roles that must use it are covered by a TOTP enrolment *or* a
  passkey. The held-session rule (0100 §4) applies to a person with neither.
- **Enrolling with a passkey.** From the pending `enrol` state, `POST /auth/passkey/register/options` asks for the same
  proof as a TOTP enrolment (0100 §5a: the enrolment code after a reset, else a mailed code when the kernel mails, else
  the password again for a held session) and answers 202 `{step: "email_code", to}` when it just mailed one. The
  confirmed registration spends the enrolment code, makes the session full (audited `auth.login` with `two_factor:
  passkey_enrol`) and needs no recovery codes: the person's way back is another passkey, TOTP added later, or an owner's
  reset.
- **The second step with a passkey** replaces the pending session by a full one with a new cookie
  (`rk_sessions.two_factor = true`, audited `auth.login` with `two_factor: passkey`). A refused passkey counts like a
  wrong code: on the throttle's keys of the account (0099 §3) and on the pending session's tries (the 5th ends it).
- **Turning TOTP off** (`DELETE /api/v1/me/two-factor`) is allowed to a person who must use two-factor while a passkey
  remains; removing the **last** second factor of such a person is refused with 403 `two_factor_required`.
- **The owner's reset** (0100 §7, `DELETE /api/v1/members/{id}/two-factor`, `rangka user two-factor-reset`) removes the
  account's passkeys with its TOTP secret.
- **Adding a passkey from a full session** counts as having passed a second step for that session (as confirming a TOTP
  enrolment does, 0100 §4).
- The kernel's OAuth sign-in page has no script for WebAuthn: when an account's only second factor is a passkey, it
  says to sign in with the passkey in the app and come back (the page then reuses that session).

### 4. Signing in without a password

- The browser offers the passkeys it holds for the relying party; the user handle names the account. User verification
  is required, so the session is **multi-factor** by itself: `rk_sessions.method = passkey`, `two_factor = true`, and the
  held-session rule never applies to it. It is a full sign-in for everything else: `rk_known` is set (0099 §3), it is the
  first sign-in of a new member (0056 §2), it counts as activity (0055), and it is "recent" for the PIN rule (0058 §2).
- **Organisation.** As a password sign-in: `org` from the body, else the browser's last organisation (`rk_org`, never the
  ruang coba), else the account's first. `auth.password` does not apply (0042 §6). An organisation that requires SSO
  (0096 §4) refuses a member who is not an owner, and another organisation of theirs is entered instead when one
  allows it (as for a password). The IP allowlist of 0114 §5 applies (403 `ip_not_allowed`). Switching organisation
  (`POST /auth/org`) follows the same rules.
- **Throttle.** A passkey cannot be guessed, and before it verifies no account is named: failures count on the
  **address key only** (0099 §3), never on an account's keys, so passkey failures lock no account. A sign-in that
  succeeds clears the account's pair and account keys, as a password sign-in does.
- Audit: `auth.login` with `{passkey: <name>}`; a refusal `auth.login_failed` when the passkey named an account.

### 5. Pengaturan → Keamanan

- **Passkey** card: the list (name, made, last used, "Tersinkron" when the authenticator says the passkey may be copied
  to the person's other devices), **Tambah passkey** (a name, prefilled from the device: "HP Android", "iPhone", "Mac";
  the current password; then the browser's prompt) and **Hapus** per passkey (the current password again). An account
  without a password (upstream or SAML only) proves itself by a sign-in in the last 15 minutes instead (403
  `recent_sign_in_required` otherwise).
- Removing a passkey ends every session it opened or passed the second step of (`rk_sessions.passkey_id`): a lost
  phone's session goes with its passkey.
- Every added passkey raises **`kernel.auth.passkey_added`** (high, so it is mailed when the kernel mails) to the person,
  with the time and address, and to the other owners when the person is an owner; every removal raises
  `kernel.auth.passkey_removed` to the person. A stolen session that adds its own passkey does not go unseen. Audit
  `auth.passkey_added` (name, address, attestation format, synced) and `auth.passkey_removed` (name, address, sessions
  ended).
- The two-factor card reads "Aktif lewat passkey" for a person whose second factor is a passkey.
- The card explains instead of offering a button when passkeys are unavailable on the server, when the page is open on
  another host than the relying party (an IP address, another name: "Buka Rangka lewat kopi.example …"), or when the
  browser has no WebAuthn.

### 6. Limits

| What | Limit |
| --- | --- |
| Passkeys per account | 20 (409 `passkey_limit`; checked under a row lock, so racing registrations cannot pass it) |
| Passkey name | 60 characters, control characters dropped, empty becomes "Passkey" |
| A ceremony's challenge | 5 minutes, one use |
| A credential answer | 128 KiB of request body (413 `too_large`) |
| The same credential twice | 409 `passkey_exists` (the options also exclude the account's passkeys, so the authenticator refuses first) |

### 7. Storage and backups

```sql
rk_users + passkey_handle bytea unique   -- the WebAuthn user handle: 32 random bytes made with the first passkey
rk_passkeys (id text primary key,        -- the credential id, unpadded base64url
             user_id → rk_users on delete cascade, name text, credential jsonb, sign_count bigint,
             created_at timestamptz, last_used_at timestamptz)
rk_passkey_challenges (id text primary key, kind text, user_id → rk_users, session_id text, data jsonb, expires_at)
rk_sessions + passkey_id text not null default ''
```

- The user handle is never the account id or the email: the authenticator keeps it and may show it.
- `credential` is the verified credential record of the library (public key, flags, AAGUID, transports, attestation
  type and format); `sign_count` is the authority for the counter. No secret is stored: a passkey's private key never
  leaves the authenticator.
- **Whole-database archive:** keeps `rk_passkeys` (and the users' handles), so a restored kernel with the same issuer
  host keeps everyone's passkeys. **Organisation archive:** leaves `rk_passkeys` out (listed in `excluded`), as it does
  the TOTP tables (0100 §9): a passkey belongs to the account across all its organisations, and one organisation's
  restore must not bring back a passkey the person removed since. `rk_passkey_challenges` is in no archive.
- Changing the host of `auth.issuer` orphans every passkey (they are bound to the old relying party id): people sign in
  with their password and add new ones.

### 8. What the API reports

- `GET /auth/providers` adds `passkeys` (available) and, when they are, `passkey_rp_id`: the sign-in page offers
  "Masuk dengan passkey" only on that host or below it.
- `GET /api/v1/me/security` adds `two_factor.passkey` (a passkey answers the second step) and `passkeys: {on,
  available, rp_id}`.
- `GET /api/v1/orgs/{id}/members` and `GET /api/v1/team`: `two_factor` is also true for an account with a passkey
  while passkeys are available.
- `GET /api/v1/system/status` `capabilities.auth` adds `passkeys` (available).
- `GET /api/v1/me/sessions`: a passkey session has `method: passkey` ("lewat passkey").

### 9. Web app

- The sign-in screen (and the expired-session dialog) shows **Masuk dengan passkey** under the password form when the
  kernel offers passkeys on this host and the browser can use them.
- The second step shows **Pakai passkey** when `methods` lists it; with a passkey alone it is the only action (no code
  field), and a browser without WebAuthn says where to go instead.
- The enrolment at sign-in starts with a choice: **Buat passkey** (a name, then the browser's prompt) or **Pakai aplikasi
  autentikator** (0100 as before). The proof steps of 0100 §5a come first for either.
- Pengaturan → Keamanan: §5.
- The ceremonies turn the kernel's base64url fields into bytes for `navigator.credentials` and the answer back into
  WebAuthn JSON in `security.js`; no new JS dependency.

### 10. Dependencies

`github.com/go-webauthn/webauthn` v0.18.2 (BSD-3-Clause), the maintained Go WebAuthn library (a fork of
duo-labs/webauthn kept by the go-webauthn organisation; release 19 Sep 2026; no advisory open against it). It pulls in
`github.com/fxamacker/cbor/v2` (MIT, the CBOR decoder with depth and size limits), `github.com/go-webauthn/x`
(BSD-3-Clause), `github.com/golang-jwt/jwt/v5` (MIT, metadata statements; unused here), `github.com/google/go-tpm`
(Apache-2.0, the `tpm` attestation format), `github.com/google/uuid` (BSD-3-Clause), `github.com/go-viper/mapstructure/v2`
(MIT), `github.com/tinylib/msgp` with `github.com/philhofer/fwd` (MIT) and `github.com/x448/float16` (MIT). All
permissive; none needs a line in `docs/third-party.md`. The kernel uses the relying-party side only, with no metadata
service (attestation `none`, §11).

## Decisions

1. **The library, not our own CBOR and COSE.** WebAuthn verification has many small rules (flags, counters, backup
   bits, attestation formats, COSE algorithms); a maintained library that follows the spec is safer than a kernel copy.
   The dependency policy is "deliberate and recorded in the contract" (0096 §10); §10 records it.
2. **Attestation `none`.** The kernel does not judge authenticator makers: there is no metadata service, and an
   allowlist of authenticator models is not a small-business concern. It checks the key, the signature, presence,
   verification and the counter. A statement the authenticator sends anyway is still verified by the library.
3. **User verification required for a sign-in without a password, preferred for the second step.** Without a password,
   the passkey is both factors, so the authenticator must verify its user; after a password, possession is the second
   factor, so a security key without a PIN still works there. Registration requires it, so every stored passkey can
   sign in alone.
4. **Discoverable credentials only.** A sign-in without typing an email needs the authenticator to hold the account;
   every platform that offers passkeys does.
5. **A passkey satisfies "must use two-factor".** The issue says it counts as a second factor; making the TOTP app a
   requirement for a person with a passkey would defeat the point on phones. Recovery codes stay with TOTP: a person with
   a passkey alone recovers with another passkey, TOTP, or an owner's reset.
6. **Passkey failures count on the address key only.** Nobody guesses a passkey, and the account is not known before
   it verifies; counting them on an account would let anyone lock a person out by sending garbage.
7. **SSO-required organisations still refuse non-owners with a passkey.** The organisation wants its identity provider to
   vouch for its staff (and to deprovision them); a kernel passkey would go around it. `auth.password` does not apply,
   as 0042 §6 says.
8. **Adding needs the password (or a fresh sign-in); removing too.** A passkey is a way in without the password, so a
   stolen session must not bind its own (as 0100 §3 asks the password before showing a TOTP secret). Removing asks again
   so a stolen session cannot strip the person's second factor or end their sessions.
9. **Removing a passkey ends its sessions** (`rk_sessions.passkey_id`): the usual reason to remove one is a lost device.
10. **Passkeys stay out of organisation archives** (§7), like the TOTP tables, so a restore never revives a removed one.
11. **`localhost` accepts any port.** A test or development kernel names `http://localhost:8080` as issuer and listens
    elsewhere; browsers bind the passkey to the RP ID `localhost`, not to the port, so nothing weaker is accepted than
    the browser already allows. Real hosts are exact origins.
12. **The challenge lives in the database, not in a cookie.** Ceremonies run before a session exists (sign-in) or
    inside a pending one, across several kernels behind a load balancer; a row read once is simpler than a signed
    cookie and cannot be replayed.

## Not in this contract (follow-ups)

- Renaming a passkey (remove and add again for now).
- Conditional mediation (passkeys offered in the email field's autofill) and the WebAuthn Signal API (telling the
  authenticator that a passkey was removed).
- Passkeys on the kernel's OAuth sign-in page (it needs a script; today it points to the app, §3).
- An authenticator allowlist by AAGUID with a metadata service, for businesses that want only company security keys.
- A cashier PIN replaced by a passkey on a paired device (0058).

## Consequences

- With the default `auth.passkeys: true` and an issuer with a host name, every person can add passkeys from Keamanan,
  and an owner who must use two-factor can enrol with a passkey instead of an authenticator app.
- A kernel whose `auth.issuer` is an IP address offers no passkeys and logs why.
- rangka-cloud: a tenant kernel reached under more than one host name lists the others in `RANGKA_PASSKEY_ORIGINS`
  (below the issuer's host); `withOwnerSession` may get `{"step": "two_factor", "methods": ["passkey"]}` for an owner who
  enrolled with a passkey and should use an API token instead.

## Tests

- `kernel/internal/auth/passkeys_test.go` (with the software authenticator of `auth/passkeytest`: ES256, `none`
  attestation): registration and a sign-in without a password (the stored record, a random 32-byte user handle, the
  session's method, `two_factor` and `passkey_id`, the counter after use), several passkeys and the exclusion list;
  origins (another origin at the start, an answer signed for another origin, another RP ID, a forged signature,
  `RANGKA_PASSKEY_ORIGINS` only below the RP ID, the localhost rule, an IP issuer) and failures on the address key only;
  user verification (required to register and to sign in alone, not for the second step); the sign counter (a cloned
  authenticator refused, audited and told; an authenticator without a counter accepted every time; synced flagged); the
  challenge (once, 5 minutes, its own session and ceremony); the second factor (enrolment with a passkey from the
  pending state, `methods`, the second step, a TOTP code refused without TOTP, the 5th refused passkey ending the
  pending session, a held session's methods, passkeys off counting for nothing); removing (its sessions end, the last
  second factor stays, TOTP off while a passkey remains, the owner's reset removes them); the limit, `auth.password`
  false, the IP allowlist.
- `kernel/internal/server/passkeys_e2e_test.go` `TestPasskeysEndToEnd`: over HTTP against a real kernel, the owner
  under `two_factor: owners` enrols with a passkey, answers the second step with it, signs in without a password (a
  replay refused, the session listed as `passkey`, `rk_known` set), adds a second passkey (password required and
  checked), lists, removes (its session ends, the last one stays, an unknown id 404, the removed passkey no longer
  signs in); `/auth/providers`, `/api/v1/me/security`, the members list and `/api/v1/system/status` report passkeys; a
  foreign origin and a missing one are refused.
- `kernel/internal/backup`: `TestTwoFactorAndSignInCountersInArchives` (passkeys in a whole-database archive, not in an
  organisation's; challenges in none), the excluded lists.
- `web/app/test/security.test.js` (base64url, the options and credential JSON, support, the host rule, messages, names,
  the list line, methods, labels) and `web/app/test/api.test.js` (the calls, `/auth/providers`).
- `web/app/test_app.py` `test_passkeys_virtual_authenticator`: Chromium with a CDP virtual authenticator
  (`WebAuthn.addVirtualAuthenticator`, CTAP2, internal, resident key, user verification) at 1280 and 400 px: add a
  passkey in Keamanan, sign in with "Masuk dengan passkey", answer the second step with "Pakai passkey", remove it (its
  session ends); the authenticator's credential and the kernel's sign counter agree.
