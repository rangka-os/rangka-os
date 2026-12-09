# 0099: Password policy and login protection

Status: as built (29 Nov 2026; fix round 1 the same day) · Owner of the change: rangka-os (schema, validators, kernel, CLI, web app) · Affects:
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
| `rangka user add` (new account, `--reset-password`) | the operator | a password under 12 characters is set with a warning on stderr |
| `rangka seed` | the operator | none: its default is the demo password |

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
    hash** (the corpus's "ordered by hash" download). It must be a **relative path inside the site directory**: an
    absolute path, `..`, or a symbolic link that leads out is refused (logged, and the list is not used). On a hosted
    kernel `system.rk` is the company's, and it must not make the kernel read files of the host. The kernel binary-searches it on disk, so a file of any size
    works without loading it. A missing or unreadable file logs a warning and checks nothing.
  - **Fail open.** When the service does not answer within 3 seconds, answers an error, or the file cannot be read,
    the password is accepted and the kernel logs `breached-password check unavailable: …` (never the password or its
    hash). Refusing every new password while a third party is down would lock new members out.
  - A hit answers 422 `breached_password`: "Kata sandi ini pernah bocor di internet. Pilih kata sandi lain."
  - The check runs when a password is set or changed, **never at sign-in**: sign-in sends nothing outside.
  - The online request uses its own HTTP client (3-second timeout), not the connector egress transport: it does not
    follow an operator's connector egress policy. The address is fixed, so it reaches nothing else.
- bcrypt reads 72 bytes, so with a high `password_min_length` a long password of non-ASCII characters can be refused as
  too long (`Kata sandi paling panjang 72 byte.`); minimums above 24 are not advised.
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
| SAML sign-in (0096) | no | the organisation's identity provider checks the password and owns its own lockout |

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

**What it guarantees about locking the owner out (corrected in fix round 1).**

- From one address, the pair lock acts before the account lock: a pair adds to the account key only until it locks
  once (at most 5 failures in 24 hours), and the pair's delays and doubling locks slow it further. The account lock
  needs failures from at least two addresses: only a spread attack reaches it.
- Every lock is temporary (at most 4 hours).
- **On a known browser no lock keeps the person out.** A browser where this account finished a full password sign-in
  carries `rk_known` (`__Host-rk_known` on an https issuer), an HttpOnly cookie (180 days, a token the kernel signs with
  its OIDC key: `typ: known`, the account id and the account's `known_gen`). A try from it with that account's email
  passes the **pair, address and account locks**. It still meets the pair's delays (at most 60 s between tries) and
  still counts its failures on every key. Its tries also count on a key of their own, `k:<user id>:<known_gen>`: the
  **5th wrong try carrying the cookie** locks that key (15 minutes, doubling like the others), and from then on the
  cookie passes no lock until a full sign-in clears the key. So a stolen cookie buys at most 5 guesses past the locks,
  whatever addresses it is sent from (minors after re-review, N3). Raising `rk_users.known_gen` revokes every
  `rk_known` of the account: a password change (`POST /api/v1/me/password` gives the asking browser a fresh one,
  `rangka user add --reset-password`), a two-factor reset (owner or CLI), and `POST /api/v1/me/sign-out-everywhere`
  ("Keluar dari semua perangkat" in Pengaturan → Keamanan, which also ends every session).
- **On a new browser** the person can be kept out for the length of a lock: by anyone who shares their address
  (office NAT, café, carrier NAT) through the address lock, and by anyone who knows their email through the pair lock
  from that address, or a spread attack through the account lock. Owner or CLI unlock ends it.
- **Behind a proxy the kernel was not told about**, every client has the proxy's address, so one client can keep the
  address lock on for everyone on a new browser. The first request that carries `X-Forwarded-For` or `Forwarded` while
  `RANGKA_TRUSTED_PROXIES` is empty logs "auth: requests carry X-Forwarded-For but RANGKA_TRUSTED_PROXIES is not set …"
  once, and `/system/status` reports `capabilities.auth.untrusted_forwarding: true`. It can be a false alarm: anyone
  who reaches the kernel directly can send such a header. Read it as "check whether a proxy sits in front", not as
  proof of one.
- **Owner unlock** clears the account key and every pair key of that account: `DELETE /api/v1/members/{user_id}/lock`
  (an owner with a browser session; audited `auth.unlocked`), the Tim page's "Buka kunci", and on the server
  `rangka user unlock <email> [--ip <address>]` (`--ip` also clears that address's key). An owner cannot unlock an
  account that belongs to an organisation where they are not an owner: 403 `unlock_elsewhere` (the same rule as the
  two-factor reset of 0100 §7); the operator can.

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

Rows untouched for 2 days are pruned by `rangka serve` every minute, and the table is held at **100 000 rows**
(`auth.ThrottleMaxRows`): past it rows are evicted in the order of the re-review section below (address and pair keys
first; never an account key with a real count or lock memory). IPv6 gives an
attacker as many /64 address keys as their bandwidth allows; locked keys are never dropped early. The table is in **no backup archive**, org or whole database
(`backup.neverTables`, listed in the manifest's `excluded`): counters are short-lived state, and a restore that
brought back a lock would lock people out of a new copy for no reason.

## Consequences

- rangka-cloud: `withOwnerSession` gets 429 after repeated failures like anyone; it should keep its owner password
  right and back off on `Retry-After`.
- Members whose password is shorter than the new minimum keep signing in with it; the rule applies when a password
  is next set.
- A spread attack can still keep an account locked for up to 4 hours at a time when the owner is on a new browser;
  the owner, another owner or the operator unlocks it.

## Fix round 1 (security review, 29 Nov 2026)

- **M2:** a known browser of the typed account passes the address and pair locks as well as the account lock (§3,
  above); `rk_known` carries `known_gen` and is revocable; untrusted forwarding is logged and reported. Test:
  `auth/fixround1_test.go` `TestKnownBrowserPassesAddressAndPairLocks` (31 junk logins and the owner's own pair locked
  from one address, then the owner on a known browser signs in; a revoked cookie no longer counts) and
  `server/twofactor_fix_test.go` `TestKnownBrowserAfterAddressLockHTTP` (the same over HTTP, plus
  `untrusted_forwarding`).
- **L1:** owner unlock refuses an account that is a member where the caller is not an owner (403 `unlock_elsewhere`).
  Test: `TestUnlockElsewhereRefusedHTTP`.
- **L2:** the breached-password list must be inside the site directory (`server.siteFile`). Test:
  `TestBreachListInsideSite` (absolute, `..`, an escaping symlink and a missing file refused).
- **I3, I5, I6:** the egress note, the 100 000-row cap (test `TestPruneThrottleBounds`) and the 72-byte note, above.

## Minors after re-review (29 Nov 2026)

- **N3:** the known browser's own key `k:<user id>:<known_gen>` (§3). Test `TestStolenKnownCookieLocks`: 200 wrong
  tries from 200 addresses with the cookie give at most 15 answers of 401 before 429, and the right password is then
  refused until an unlock.
- **N5:** past the 100 000-row cap the prune evicts address and pair keys first (those without recent lock memory
  first), then other keys with at most one failure and no lock memory, least recently touched first. A key locked
  now, and an account, known-browser or mail key with two or more failures or a lock in the last 24 hours, is never
  evicted. Test `TestPruneThrottleKeepsAccountCounts` (an account key with 9 failures and one with lock memory
  survive; one-failure junk goes before counted rows).

## As built

Built on `feat/auth-hardening` (29 Nov 2026) as decided above, with these specifics:

- **Code.** `kernel/internal/auth/throttle.go` (keys, `reserve` / `giveBack` / `failed` / `clearThrottle`, unlock,
  pruning), `auth/policy.go` (minimum length, `BreachCheck` with the range query and the on-disk binary search),
  `auth/service.go` (`SignIn`: throttle, then bcrypt, then the policy of 0042 §6, then `openSignIn` of contract 0100),
  `auth/oidc.go` (the OAuth form answers 429 on its page), `api/authz.go` (`POST /auth/login`), `api/twofactor_api.go`
  (`POST /api/v1/me/password`, `DELETE /api/v1/members/{user_id}/lock`), `cmd/rangka/user.go` (`rangka user unlock`).
- **Constants** (not `system.rk` keys): pair delay after 3 failures, 1 s doubling to 60 s, pair lock at 5; address lock
  at 30 within 15 minutes; account lock at 10; locks 15 minutes doubling to 4 hours; failures forgotten after 24 hours
  (15 minutes for an address), locks after 24 hours.
- **Known browser.** `rk_known` is signed with the OIDC RS256 key (`typ: known`, `uid`, 180 days); it never verifies as
  an access token. It is set by every full password sign-in (`POST /auth/login`, the second step, the OAuth form).
- **Notice.** `kernel.auth.locked` is raised in a goroutine after the answer, only for an existing account, through
  `engine.NoticeAccount` (one event per organisation the person belongs to, `to.emails` = the person). Event id
  `kernel.auth.locked:<user id>:<unix hour>`.
- **Where the client address comes from:** `api.Server.ClientIP` (`RANGKA_TRUSTED_PROXIES` aware) is wired into
  `auth.Service.ClientIP`, so the OAuth form uses the same address as `/auth/login`.
- `rk_auth_throttle` is pruned every minute by the notice chores of `rangka serve` (rows untouched for 48 hours) and is
  in `backup.neverTables`.
- **Tests.** `auth/throttle_test.go`: brute force throttled (delays, lock, the right password refused while locked,
  parallel bursts compare nothing), unknown and locked accounts answer the same (error, message, `Retry-After`), the pair
  lock acts before the account lock (60 failures from one address leave the account key under 5; ten addresses lock
  it; a known browser of that account gets in, another account's does not; owner unlock), the address lock and its
  /64, the lock notice (an unknown email tells nobody), the policy rules, the online check (5-character prefix,
  `Add-Padding`, padding rows, fail open with a log that holds neither the password nor its hash) and the sorted list.
  `server/twofactor_e2e_test.go` `TestLockoutAndOwnerActionsHTTP`: identical status, `Retry-After` and body over HTTP
  for an unknown and a real email; the owner sees `locked` in Tim and unlocks. `cmd/rangka/user_test.go`: unlock.
- **Test sites.** `kernel/testdata/catalogue-v0/sites/kopi-senja/system.rk` now says `two_factor: optional`, and the
  server test harness (`relaxTwoFactor`) reads an absent `auth.two_factor` as `optional`, so the existing suites keep
  signing the owner in with a password alone; the contract 0100 tests set `owners`.
