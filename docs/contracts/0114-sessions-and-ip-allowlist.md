# 0114: Session management and IP allowlist

Status: as built (10 Dec 2026) · Owner of the change: rangka-os (kernel, CLI, web app) · Affects: rangka-cloud (a host
that calls the kernel for an owner whose role has an allowlist must be inside it, §5.3), operators (`rangka
ip-allowlist`) · Builds on: 0043 §4 (role changes end sessions), 0055 (system sessions), 0058 (PIN sessions on paired
devices), 0066 (notices), 0096 (identity settings an owner keeps per organisation), 0098 §2 (push devices tied to a
session), 0099 (throttle, `rk_known`, sign out everywhere), 0100 (pending and held sessions) · Issue: rangka-os#382
(part of #337).

## Context

- A session is a row of `rk_sessions` (the sha256 of the `rk_session` cookie, the account, the organisation it is in,
  how it was opened, when it ends). Nobody can see their sessions: a phone that is lost stays signed in until
  `auth.session_ttl` runs out, unless the person signs out everywhere (0099 §3), which also ends the session they are
  using.
- An owner can end a member's sessions only as a side effect: changing their role (0043 §4), removing them, or
  resetting their two-factor (0100 §7).
- Nothing limits where a role may be used from. A business that keeps its owner and finance work in the office cannot
  say so.
- `GET /api/v1/events` (the SSE stream) checks the credential once, when it opens: a session ended while a stream is
  open keeps receiving events until the browser disconnects.

## Decision

### 1. What a session records

`rk_sessions` gets three columns:

| Column | What | Written |
| --- | --- | --- |
| `ip` | the last client address that used the session (`RANGKA_TRUSTED_PROXIES` aware, 0099 §3), at most 64 characters | when the session is opened by a sign-in route, and by a request whose address differs |
| `user_agent` | the browser's `User-Agent`, its first 400 characters | idem, when it differs |
| `last_seen_at` | the last request that used the session | by a request when the stored value is more than 60 seconds old (or the address or browser changed) |

- Every request that resolves a session (REST, MCP, SSE, `/auth/me`) keeps them current; the write is skipped while
  nothing changed and the minute has not passed, so a busy page writes at most once a minute. A failure to write never
  fails the request.
- The sign-in routes that open a session (`POST /auth/login`, `POST /auth/two-factor/verify` and `/confirm`, `POST
  /auth/link`) record the address and browser at once, also for a pending session (0100 §4), so a half-finished
  sign-in with the person's password shows where it came from. Upstream, SAML and PIN sessions record them at their
  first request.
- The kernel reads the browser and the system out of `User-Agent` for the list (§2): `browser` is one of `Edge`,
  `Opera`, `Samsung Internet`, `Chrome`, `Firefox`, `Safari`, `curl`, or `""`; `os` one of `Android`, `iPhone`,
  `iPad`, `Windows`, `macOS`, `ChromeOS`, `Linux`, or `""`. The web app makes the words ("Chrome di Android").

### 2. My sessions

For a person signed in fully with a browser (the guard of Pengaturan → Keamanan, 0100 §6; a PIN session, a token or a
device gets 403 `forbidden`):

| Route | What |
| --- | --- |
| `GET /api/v1/me/sessions` | `{sessions: [...]}`: every session of the account that has not expired, in every organisation, this one first, then by `last_seen_at`, newest first; at most 200 |
| `DELETE /api/v1/me/sessions/{id}` | ends one → `204`; this session too (the answer clears the cookie, as `POST /auth/logout`). `404 not_found` when the account has no such session |
| `POST /api/v1/me/sessions/end-others` | ends every other session of the account → `200 {ended}`; this one stays |
| `POST /api/v1/me/sign-out-everywhere` | unchanged (0099 §3): every session, this one too, and every `rk_known` |

A session in the list:

```json
{"id": "3f9a0c1d2b4e5f60", "current": true, "method": "password", "system": false, "pending": false,
 "two_factor": true, "browser": "Chrome", "os": "Android", "device": null, "ip": "203.0.113.7",
 "created_at": "…", "last_seen_at": "…", "expires_at": "…", "org": {"id": "kopi-senja", "name": "Kopi Senja"}}
```

- `id` is the first 16 hex characters of the stored id (itself a sha256 of the cookie): enough to name a session of
  one account, and it gives nothing toward the cookie.
- `method` is how it was opened (`password`, `link`, `upstream`, `saml`, `pin`); `device` is `{id, name}` of the paired
  device of a PIN session (0058 §2), else `null`; `pending` marks a sign-in waiting for its second step (0100 §4).
- Ending sessions is audited: `auth.session_ended` (`{method, current}`) and `auth.sessions_ended` (`{count}`).

### 3. An owner ends a member's sessions

`DELETE /api/v1/members/{user_id}/sessions` (an owner with a browser session, as the other member security routes of
0100 §7; not their own account: 403 `forbidden`, they use §2) → `200 {ended}`:

- ends **every** session of the account, in every organisation, and forgets its known browsers (`rk_known`, 0099 §3),
  so the person signs in again with their password from every device;
- leaves API tokens and paired devices as they are (removing the member, or changing their role, revokes the tokens;
  0043 §4); the push devices registered by those sessions go with them (0098 §2, `on delete cascade`);
- is audited `auth.member_sessions_ended` (`{count}`, actor the owner, target `user/<email>`), and the person gets the
  notice `kernel.auth.sessions_ended` (severity `high`, link `/app/#/pengaturan/keamanan`): "Semua sesimu diakhiri oleh
  <who>. Masuk lagi dengan kata sandimu. Kalau kamu tidak memintanya, hubungi pemilik usaha."
- It is **not** refused when the account belongs to another business (unlike the two-factor reset, 0100 §7): ending
  sessions weakens nothing, and a lost phone signed in to another business could switch back into this one (`POST
  /auth/org`). The other business's owners see the notice's effect, not a change to anything they set.

`GET /api/v1/team` and `GET /api/v1/orgs/{id}/members` add `sessions`: how many full sessions the account has open now.

### 4. An ended session ends now, also its event stream

- The next request with an ended session's cookie gets **401** `unauthenticated`: the row is gone (every route reads
  the row; nothing caches a session).
- **Event streams close.** A trigger on `rk_sessions` (`after delete … for each row`) sends `{"type": "session_end",
  "id": <stored id>}` on the `rk_events` channel, and one on `rk_tokens` sends `{"type": "token_end", "id": <token id>}`.
  Every kernel instance listens there already (0040 §4): its hub closes each stream opened with that session or token
  at once, after writing `event: session_end` with `data: {}`. The trigger covers every way a session ends: signing
  out, §2, §3, sign out everywhere, a role change, removing a member, a two-factor reset, revoking a paired device, a
  deleted account.
- **A check per heartbeat.** Each stream also checks its credential every heartbeat (15 s): the session still exists,
  has not expired and is not pending, the token still exists, and the address is still allowed (§5). A stream on a
  kernel whose listener is down, or a session that ran out, closes within one heartbeat.
- The web app opens "Sesi kamu berakhir" when its stream says `session_end`, without waiting for the next request.

### 5. IP allowlist per role

#### 5.1 What the owner sets

Per organisation, for any role (the owner's included): a list of addresses and ranges the role may be used from. An
owner keeps it in Pengaturan → Keamanan (owner card "Jaringan yang diizinkan"), as SSO settings are kept (0096):

| Route | What |
| --- | --- |
| `GET /api/v1/ip-allowlist` | `{roles: [{role, ranges, updated_by, updated_at}], address}`: `address` is the caller's address as the kernel sees it |
| `PUT /api/v1/ip-allowlist` | `{roles: {"owner": ["203.0.113.0/24"], "finance": ["10.8.0.0/16", "198.51.100.7"]}}` replaces the whole list; a role absent or with `[]` has no limit → the new `GET` answer |

- Only an owner with a browser session (`c.p.Via == "session"`), like 0096 §1: no token of any scope reaches these
  routes, and neither does a PIN session or the assistant.
- An entry is an IPv4 or IPv6 address or a CIDR range (`10.0.0.0/8`, `2001:db8::/32`); host bits are masked
  (`10.1.2.3/8` is stored as `10.0.0.0/8`), an address is stored as typed (`198.51.100.7`), IPv4-mapped IPv6 is read
  as IPv4. A zone (`%eth0`), a netmask (`/255.0.0.0`) or anything else is **422 `bad_ip_range`** naming the entry.
  An entry longer than 64 characters is `bad_ip_range` too. At most **32 entries** per role (422 `too_many_ranges`);
  duplicates (after masking) are dropped.
- A role that is not `owner` or a role of the installed modules and apps is **422 `unknown_role`**.
- **No locking yourself out.** A list that would refuse the owner saving it, from the address they are saving from, is
  **409 `ip_allowlist_locks_out`** ("Alamatmu sekarang (…) tidak ada di daftar untuk peran owner. Tambahkan dulu supaya
  kamu tidak terkunci.").
- Audited `auth.ip_allowlist_changed` with the whole new list.
- Stored in `rk_ip_allowlist (org_id, role, ranges text[], updated_by, updated_at, primary key (org_id, role))`, under
  row-level security like the other per-organisation tables. It is in both archives (whole database and the
  organisation's): it is the business's own setting, as `rk_org_sso`.

#### 5.2 What it limits

- A member whose role in the organisation of the request has a list is served only from an address in it. A member
  with several roles must be inside the list of **every** role of theirs that has one. A role without a list has no
  limit. An organisation without rows has no limit.
- It applies to every credential that acts as a member: a full session, a PIN session, an API token (an integration
  key's service member too, 0106), an OIDC access token, an assistant token minted as an API token. The answer is
  **403 `ip_not_allowed`**: "Peranmu di usaha ini hanya bisa dipakai dari jaringan yang diizinkan pemilik usaha. Alamatmu
  sekarang: <address>." REST, MCP (403, not 401) and `GET /api/v1/events` (§4: an open stream closes when the check
  fails at a heartbeat) all answer it.
- **Password sign-in** from an address outside the list of the organisation it would open is refused with the same 403
  after the password is checked, before any session is opened; it is audited `auth.login_failed` ("address not in the
  organisation's IP allowlist"). The answer tells someone who typed the right password that it was right; the throttle
  (0099) still counts every wrong one, and the session they wanted is never opened.
- **Switching organisation** (`POST /auth/org`) into one whose list refuses the address is 403 `ip_not_allowed`.
- **Not limited:** dev-open's demo principal; a paired device alone (no member); the chat relay's per-chat token (0020
  §2): the relay calls the kernel from the server, and the chat was admitted by a request of the person that passed the
  check.
- A pending session (0100 §4) is not limited: it opens nothing but the second step, and the full session it becomes is.
- Upstream (0042) and SAML (0096) sign-ins end in a session the kernel opens after the provider's redirect; from an
  address outside the list that session opens but every request with it is refused, as above.

#### 5.3 Getting back in

An owner whose address changed (a new office line) is refused like anyone else. Another owner inside the list fixes
it, or the operator, on the server: `rangka ip-allowlist show --org <id>` and `rangka ip-allowlist clear --org <id>
[--role <role>]` (audited `auth.ip_allowlist_changed`, actor `cli`).

A host (rangka-cloud's `withOwnerSession`, its API tokens) calls the kernel from its own address: a business that
limits the owner role must list the host's address too, or the host's owner calls are refused. A system session (0055)
is not exempt: anyone with the password can ask for one.

### 6. What the API reports

- `GET /api/v1/me/security` adds `network: {restricted, address}`: whether a role of the caller has a list in this
  organisation, and the address the kernel sees.
- `/system/status` `capabilities.auth` adds `ip_allowlist: true` (the feature exists; never an organisation's list).

## Decisions

- **The allowlist is per organisation, in the database, set by its owner (0096), not a `system.rk` or `config.rk`
  key.** The limit is a business's office network: on a kernel that hosts many businesses one installation-wide list
  cannot fit them, and the owner must be able to change it the day their line changes, from the app, with the lockout
  check of §5.1 (a change set has no client address to check). It follows that no validator or schema changes.
- **Every restricted role must allow** the address (§5.2), not any one of them: a limit an owner put on a role is not
  undone by giving the same person a second role.
- **Ending a member's sessions is not limited to the owner's organisation** (§3), unlike the two-factor reset: it
  weakens nothing, and limiting it would leave a lost phone able to switch back.
- **The owner's own sessions are refused on the member route** (§3): they use My sessions, which keeps the one they
  are using.
- **Session ids in the API are a prefix of the stored hash** (§2), not a new column: no migration of existing rows, and
  a prefix of a hash of a 32-byte random value reveals nothing.
- **The kernel names browser and system, the web app makes the sentence** (§1): the API carries no Indonesian text
  that clients would have to parse, and the parse is a short fixed list, not a user-agent database.
- **A trigger, not Go code at each delete, tells streams** (§4): there are more than ten ways a session row goes, and
  `on delete cascade` from `rk_users` runs no Go. The per-heartbeat check backs it up for expiry and a lost listener.
- **API tokens stay** when an owner ends a member's sessions (§3), as with sign out everywhere (0099 §3): a token is
  revoked by removing the member, a role change, or the person.
- **No MCP tools**: like two-factor and sign out everywhere, these routes need a person with a browser session, which
  an MCP client never is.
- **No skill changes**: no skill covers sign-in settings; the assistant cannot reach these routes.

## Limits

| What | Limit |
| --- | --- |
| sessions listed | 200 per account |
| `user_agent` stored | 400 characters |
| `ip` stored | 64 characters |
| entries per role | 32, each at most 64 characters |
| `last_seen_at` written | at most once a minute per session, unless the address or browser changed |
| a stream after its session ends | at once through `rk_events`; at most one heartbeat (15 s) without it |

## Consequences

- People see where they are signed in and end a lost phone's session without signing out the device in their hand.
- An owner who limits the owner role and later works from home is refused until another owner or the operator adds
  the new address (§5.3).
- rangka-cloud: a tenant that limits the owner role must list Cloud's egress address; Cloud's owner calls are refused
  otherwise.

## As built

- **Kernel.** `store/system.sql` (the columns, `rk_sessions_user`, the triggers `rk_sessions_ended` and
  `rk_tokens_ended`, `rk_ip_allowlist` with RLS), `realtime/hub.go` (`Credential`, `SubscribeAs`, the end events,
  the heartbeat check), `auth/sessions.go` (`NoteSession`, `seen`, `Sessions`, `EndSession`, `EndOtherSessions`,
  `EndAllSessions`, `OpenSessionCounts`, `StillValid`, `ParseUserAgent`), `auth/ipallow.go` (`ParseIPRange`,
  `AllowedFor`, `SetAllowlist`, `ClearAllowlist`, `CheckAddress` with a 5-second per-organisation cache that the saving
  instance drops at once), `auth/service.go` (`Resolve` checks the address; `SwitchOrgFrom`), `auth/twofactor.go`
  (`openSignIn` refuses before any session), `api/sessions_api.go` (the routes), `api/authz.go` (`writeSignIn` notes
  the session; sign-in and switch answers), `api/server.go` (`403 ip_not_allowed`; the stream's credential; MCP's 403),
  `mcp/mcp.go` (the 403 body names the error's code), `cmd/rangka/ipallow.go`.
- **Web app.** `security.js`: "Sesi aktif" (each session with browser and system, address, last use, how it was
  opened, the organisation when there are several; Akhiri / Keluar; Akhiri semua sesi lain; Keluar dari semua
  perangkat) and, for an owner, "Jaringan yang diizinkan" (a box per limited role, "Batasi peran" to add one, the
  owner's own address offered first, the kernel's 422 and 409 messages shown as they come). `team.js`: "Akhiri sesi"
  with a confirmation while the member has sessions open, and "N sesi aktif". `events.js`: `onEnd`, a `session_end`
  closes the stream for good until `restart()`. `shell.js`: the stream's end opens "Sesi kamu berakhir" at once; a
  `403 ip_not_allowed` opens "Jaringan ini tidak diizinkan" (Coba lagi, Keluar), and at boot the same words with Keluar.

## Tests

- `auth/sessions_test.go`: the columns recorded at sign-in and kept current at most once a minute (a changed address
  writes at once); the list (this one first, other organisations, pending flagged, expired left out, the PIN device);
  ending one (404 for another account's), ending the others, the owner's end-all (every organisation, `rk_known`
  forgotten, tokens kept, the notice); the browser and system names.
- `auth/ipallow_test.go`: parsing (addresses, ranges, masking, IPv4-mapped, zones, netmasks and garbage refused); every
  restricted role must allow; a role without a list; the per-credential checks in `Resolve` (session, PIN session, API
  token, OIDC token refused; the chat token and dev-open not); password sign-in refused before a session opens and
  audited; switching organisation.
- `realtime/hub_test.go`: a `session_end` and a `token_end` event close the matching streams only, after the
  `session_end` frame; the heartbeat check closes a stream whose credential is gone.
- `server/sessions_test.go` (HTTP against a real kernel): `TestRevokedSessionGets401AndStreamCloses`, the issue's
  acceptance: a revoked session gets 401 on its next request and its open SSE stream closes with `session_end`, by
  `DELETE /api/v1/me/sessions/{id}`, by the owner's route (with the notice and the audit), by end-others and sign out
  everywhere, and a deleted API token's stream too, while other streams go on; `TestSessionRoutesGuards` (token,
  non-owner, anonymous, a stranger's id); `TestIPAllowlistHTTP` behind a trusted proxy: the routes (422s, 409 lockout),
  `network` and `capabilities`, 403 `ip_not_allowed` over REST, `/auth/me`, MCP and password sign-in (no cookie), an open
  stream closed at its heartbeat when the list changes, the operator's clear.
- `cmd/rangka/ipallow_test.go`: `rangka ip-allowlist show` and `clear` (one role, all), usage errors, the audit.
- `backup/sessions_test.go`: `rk_ip_allowlist` and the session columns in both archives.
- `web/app/test/security.test.js` (the session words, the allowlist form), `test/team.test.js` ("Akhiri sesi"),
  `test/events.test.js` (`session_end`), `test/shell.test.js` (the boot screen); `web/app/test_app.py`
  `test_sessions_and_ip_allowlist` at 1280 and 400 px: ending another session from Keamanan (that client gets 401), the
  owner ending a rep's sessions from Tim while the rep's app is open (it asks to sign in again by itself), the lockout
  409 and a limit on the sales rep role (the rep's sign-in is refused with 403 `ip_not_allowed`).
