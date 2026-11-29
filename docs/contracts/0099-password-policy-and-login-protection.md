# 0099: Password policy and login protection

Status: draft (29 Nov 2026) · Owner of the change: rangka-os (schema, validators, kernel, CLI, web app) · Affects:
rangka-cloud (the owner sign-in of `withOwnerSession` meets the throttle and, with contract 0100, the second step),
operators (`rangka user unlock`) · Builds on: 0017 (secrets, platform variables), 0042 (upstream sign-in), 0043
(member API), 0055 (system sessions), 0056 (team and sign-in links), 0058 (PIN and paired devices), 0066 (notices) ·
Issue: rangka-os#381 (part of #337). Contract 0100 (two-factor sign-in) uses the throttle defined here.

## Context

- `POST /auth/login` and the kernel's own OAuth form (`POST /oauth/authorize`) check a password with bcrypt and audit
  a failure (`auth.login_failed`). Nothing limits how often anyone may try: a script can guess an owner's password
  as fast as bcrypt answers. The traffic shaping of 0040 §9 delays bursts per IP in one process's memory; it is not
  a lockout, it forgets on restart and every replica has its own.
- The only password rule is a minimum of 8 characters when a sign-in link sets the first password (0056 §4). The
  CLI and the seed accept anything. Nothing refuses a password that is known to be leaked.
- PINs (0058 §2) already have a per-member lock and a per-device cap, stored in Postgres. This contract gives
  passwords the same kind of protection.

## Decision

### 1. Where a password is set, and what it must be

A password is set or changed in three places:

| Where | Who | Rules |
| --- | --- | --- |
| `POST /auth/link` (0056 §4) | a new member, first password | minimum length, breached check |
| `POST /api/v1/me/password` (new, §6) | the person, with their current password | minimum length, breached check |
| `rangka user add` (new account, `--reset-password`), `rangka seed` | the operator | minimum length only as a warning on stderr |

- **Minimum length** `auth.password_min_length` in `system.rk`, default **12**, allowed 8 to 64. Counted in
  characters (runes). bcrypt reads 72 bytes, so a password longer than 72 bytes stays refused as today.
  The answer is 422 `weak_password` with the length in the message ("Kata sandi minimal 12 karakter.").
- **Breached check** `auth.breached_passwords` in `system.rk`, off by default:

  ```yaml
  auth:
    password_min_length: 12
    breached_passwords:
      online: true                      # default false
      list: /srv/rangka/pwned-sha1.txt  # optional
  ```

  - `online: true` asks the k-anonymity range API of the public breached-password corpus
    (`GET https://api.pwnedpasswords.com/range/<first 5 hex of SHA-1>` with `Add-Padding: true`). Only the 5-character
    prefix leaves the kernel; the kernel compares the returned suffixes itself and ignores padding rows (count 0).
    It is off by default because it contacts an outside service; the address is fixed in the kernel (no `system.rk`
    key), so a company that controls `system.rk` cannot point the kernel's request somewhere else.
  - `list` names a file of upper- or lower-case SHA-1 hex hashes, one per line, optionally `HASH:count`, **sorted by
    hash** (the corpus's "ordered by hash" download). The kernel binary-searches it on disk, so a file of any size
    works without loading it. A missing or unreadable file logs a warning and checks nothing.
  - **Fail open.** When the service does not answer within 3 seconds, answers an error, or the file cannot be read,
    the password is accepted and the kernel logs `breached-password check unavailable: …` (never the password or its
    hash). Refusing every new password while a third party is down would lock new members out.
  - A hit answers 422 `breached_password`: "Kata sandi ini pernah bocor di internet. Pilih kata sandi lain."
  - The check runs when a password is set or changed, **never at sign-in**: sign-in sends nothing outside.
- `GET /auth/providers` adds `password_min_length`, so the sign-in link page and Pengaturan → Keamanan say the rule
  before the person types.

### 2. Which sign-in paths the throttle covers

| Path | Covered | Why |
| --- | --- | --- |
| `POST /auth/login` (also `system: true`, 0055) | yes | the password path |
| `POST /oauth/authorize` with email and password (kernel as OIDC provider) | yes | the same check as `/auth/login` |
| the second step of contract 0100 (TOTP or recovery code) | yes | wrong codes count on the same keys |
| `POST /api/v1/me/password` (wrong current password) | yes | a stolen session must not guess the password |
| `POST /auth/link` | no | the token is 32 random bytes, single use, 72 hours |
| `POST /auth/device/unlock` (PIN) | no | it has its own locks (0058 §2: 5 per member, 20 per device) |
| paired devices, API tokens, OIDC access tokens | no | bearer secrets of 32 random bytes or signed tokens: nothing to guess |
| upstream sign-in (0042) | no | the identity provider checks the password and owns its own lockout |

### 3. The throttle

Counters live in Postgres (`rk_auth_throttle`), so they hold across replicas and restarts. Every try is counted
under up to three **keys**, all made from what the caller typed, never from whether the account exists:

| Key | Made of | Rule |
| --- | --- | --- |
| **pair** | `sha256(lower(email))` and the client address | after 3 failures in a row, the next try waits 1 s, then 2, 4, 8, 16, 32, at most 60 s; the **5th** failure locks the pair |
| **address** | the client address (IPv4 as is, IPv6 by its /64) | the **30th** failure within 15 minutes, across any accounts, locks the address |
| **account** | `sha256(lower(email))` | the **10th** failure locks the account; a failure counts here only while its pair has not locked in the last 24 hours |

- A **lock** lasts 15 minutes; each further lock of the same key while it still carries earlier locks doubles it
  (15 min, 30 min, 1 h, 2 h, at most **4 hours**). Locks are forgotten 24 hours after the last one; failures are
  forgotten 24 hours (pair, account) or 15 minutes (address) after the last failure. When a lock ends the key's
  failure count starts again from 0.
- A try **reserves its place before the password is compared**: in one transaction it checks the three keys, adds
  a failure to each and sets a lock when a threshold is reached. A right password gives the place back. So parallel
  requests cannot pass a limit, as with PINs.
- A **full sign-in** (password, and the second step when contract 0100 asks for one) clears the pair and the account
  keys. It never clears the address key: one good account behind an address must not wipe a spray from it.
- The client address is the connection's, or the right-most untrusted `X-Forwarded-For` hop when the connection
  comes from `RANGKA_TRUSTED_PROXIES` (0040 §9). A caller without an address (an internal call) uses the account key
  only.

**What an attacker cannot do with it: lock the owner out for good.**

- From one address, the pair lock acts before the account lock: a pair adds to the account key only until it locks
  once (at most 5 failures in 24 hours), and the pair's delays and doubling locks slow it further. The account lock
  needs failures from at least two addresses: only a spread attack reaches it.
- Every lock is temporary (at most 4 hours) and the account lock is released by a full sign-in from a **known
  browser**: a browser where this account finished a full password sign-in before carries `rk_known`, an HttpOnly
  cookie (180 days, a token the kernel signs with its OIDC key, `typ: known`, the account id). A try from it skips
  the account key (not the pair or address keys) and still counts as a failure when wrong.
- **Owner unlock** clears the account key and every pair key of that account: `DELETE /api/v1/members/{user_id}/lock`
  (an owner with a browser session; audited `auth.unlocked`), the Tim page's "Buka kunci", and on the server
  `rangka user unlock <email> [--ip <address>]` (`--ip` also clears that address's key).

### 4. Answers that do not tell whether an account exists

- A wrong password and an unknown email: 401 `bad_login` "email atau kata sandi salah", as today. For an unknown email
  the kernel still runs a bcrypt compare of the same cost.
- A try refused by any key: **429 `too_many_attempts`** with `Retry-After` (seconds) and one message for every key:
  "Terlalu banyak percobaan masuk. Coba lagi dalam beberapa menit." The keys are made from the typed email, so an
  unknown email is delayed and locked exactly like a real one; the refused path reads only `rk_auth_throttle`, never
  `rk_users`, and runs no bcrypt, so its timing does not depend on the account either. `Retry-After` comes from the
  key's own lock, the same for a real and an unknown email.
- The try that reaches a lock is answered like any wrong password (401); the next one gets 429.
- The OAuth form shows the same 429 text on the page with status 429.

### 5. Audit and the notice after a lockout

- Audit (org `''` when no organisation is known): `auth.login_failed` as today; `auth.locked` when a pair or account
  key locks (`data: {key: pair|account, until, locks}`, the target is `user/<typed email>`, never a hash); `auth.ip_locked`
  when an address key locks (`data: {address, until}`); `auth.unlocked` (actor the owner or `cli`).
- **Notice** `kernel.auth.locked` (0066 §5 gains it) when a pair or account key of an **existing** account locks:
  to that person only (`to.emails`), in every organisation they belong to, severity `high` (so it is mailed when the
  kernel mails, 0066 §4.2), link `/app/#/pengaturan/keamanan`. Title "Akunmu dikunci sementara", text "Ada beberapa
  percobaan masuk yang gagal ke akunmu. Kalau itu bukan kamu, ganti kata sandimu dan aktifkan verifikasi dua
  langkah." The event id is `kernel.auth.locked:<user id>:<hour>`, so one hour tells once. The notice is raised after
  the answer is decided and does not delay it.

### 6. `POST /api/v1/me/password`

`{current, password}` from a person signed in fully with a browser session (not a token, assistant or PIN session).
A wrong `current` counts on the throttle and answers 401 `bad_login`; then §1's rules. On success the hash changes,
every other session of the account ends (the current one stays), audit `auth.password_changed`. An account without a
password (upstream only) gets 409 `no_password`.

### 7. Storage

```sql
rk_auth_throttle (
  key text primary key,        -- p:<sha256 email>|<address>, i:<address>, a:<sha256 email>
  fails int, last_fail_at timestamptz,
  locked_until timestamptz, locks int, last_lock_at timestamptz
)
```

Rows untouched for 2 days are pruned by `rangka serve`. The table is in **no backup archive**, org or whole database
(`backup.neverTables`, listed in the manifest's `excluded`): counters are short-lived state, and a restore that
brought back a lock would lock people out of a new copy for no reason.

## Consequences

- rangka-cloud: `withOwnerSession` gets 429 after repeated failures like anyone; it should keep its owner password
  right and back off on `Retry-After`.
- Members whose password is shorter than the new minimum keep signing in with it; the rule applies when a password
  is next set.
- A spread attack can still keep an account locked for up to 4 hours at a time when the owner is on a new browser;
  the owner, another owner or the operator unlocks it.

## As built

To be filled in when built.
