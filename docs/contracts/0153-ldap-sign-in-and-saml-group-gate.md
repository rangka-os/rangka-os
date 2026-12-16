# 0153 LDAP and Active Directory sign-in; SAML group gate and certificate view

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (kernel sso, auth and API, web app
sign-in, Console) · Affects: businesses whose people sign in with a company directory (OpenLDAP, Active Directory,
FreeIPA, JumpCloud LDAP, Google Secure LDAP); rangka-cloud: none (hosted kernels keep the platform's connector egress
policy, §6) · Builds on: 0096 (enterprise identity: SAML, SCIM, SSO required; this contract replaces its §9),
0043 (member writes), 0099 (login protection), 0100 (two-factor sign-in), 0114 (sessions, IP allowlist), 0017 / 0092
(sealed kernel secrets) · Issue: rangka-os/rangka-os#384

## Context

- Issue #384 asks for "SAML SP with metadata import; LDAP bind with group → role mapping", accepted by tests against
  a local identity provider fixture.
- Contract 0096 built the SAML part and deferred LDAP (§9) because a bind makes the kernel see the person's
  directory password, the directory must be reachable from the kernel, and it needs its own design (TLS with a pinned
  certificate, a sealed service account, search-then-bind with escaping, no unauthenticated binds, nested groups, a
  lockout that does not lock the company's accounts).
- Audit of what 0096 shipped against #384, before this contract:

| Scope item | State before | This contract |
| --- | --- | --- |
| SP metadata (entityID, ACS, certificate) | built (0096 §2) | unchanged |
| Provider metadata import from a URL | built (0096 §1.1, public egress only) | unchanged |
| Provider metadata import from XML | built: pasted text or a chosen `.xml` file in the Console | unchanged |
| Signing certificate rotation | up to 4 certificates, any of them verifies | `GET /api/v1/sso` describes each certificate (subject, validity, fingerprint) so the owner sees which to drop (§7); tests sign with the new and the old key |
| Group / attribute → role mapping | built (`attr_groups`, `role_map`, first match) | `require_group`: no matching group refuses the sign-in and ends a linked member's membership (§5) |
| Assertion checks: signature, audience, NotOnOrAfter, replay | built and tested, except an explicit `NotOnOrAfter` case | tests for an expired `Conditions`/`SubjectConfirmationData` `NotOnOrAfter` with a fresh `IssueInstant` (§10) |
| LDAP bind, group → role | not built | §1–§6 |

## Decision

### 1. Directory settings per organisation

One row per organisation, `rk_org_ldap`, beside `rk_org_sso` and under the same rule: only an **owner of that
organisation with a browser session** reads or changes it (`403 forbidden` otherwise, for every API token and a PIN
session). Changes are audited (`ldap.updated`, `ldap.removed`) with the keys that changed, never the service password
or a certificate body.

| Field | Meaning |
| --- | --- |
| `enabled` | Directory sign-in is on. Requires `url`, `bind_dn`, a stored service password and `user_base`. Default `false`. |
| `label` | Button text after "Masuk dengan ". Default `LDAP`; at most 60 characters; never the organisation's name. |
| `url` | `ldaps://host[:port]` (default port 636) or `ldap://host[:port]` (389). No path, query or user part. |
| `start_tls` | With `ldap://`: upgrade with StartTLS before anything is sent. Ignored (stored `false`) with `ldaps://`. |
| `ca_cert` | PEM certificates the server's chain must lead to (the company CA, or the server's own self-signed certificate: a pin). Empty: the system roots. At most 16 KiB. The host name is always verified; there is no "skip verification". |
| `bind_dn` | The service account that searches (search-then-bind). Anonymous search is not supported. |
| `bind_password` | Write-only. Sealed with the organisation's data key (0092 §3, AAD `rk_org_ldap|<org>`); answers say only `bind_password_set`. A PUT without the key keeps it, `""` clears it. Needs the kernel's master key (`RANGKA_MASTER_KEY`): without it `422 secret_key_missing`. |
| `user_base` | DN under which people are searched (subtree). |
| `user_attr` | The attribute the typed user name is compared with. Default `uid`; Active Directory: `sAMAccountName` or `userPrincipalName`. |
| `user_filter` | Optional extra filter ANDed in, for example `(objectClass=person)` or `(!(userAccountControl:1.2.840.113556.1.4.803:=2))`. Must parse as an RFC 4515 filter; at most 1024 characters. |
| `attr_id` | The stable identifier of an entry, for the identity link (§4.1). Empty: the entry's DN (lower case). Active Directory `objectGUID`, OpenLDAP `entryUUID`. Binary values are stored as lower-case hex. |
| `attr_email`, `attr_name` | Default `mail`; `displayName`, then `cn`, then the `cn` of the entry's DN. |
| `attr_groups` | Attribute on the person's entry that lists group DNs. Default `memberOf` (also when a PUT leaves the key out); `""` turns it off. |
| `group_base` | Optional: also search groups under this DN whose `member` or `uniqueMember` is the person's DN or whose `memberUid` is the user name (OpenLDAP without the memberOf overlay, FreeIPA). |
| `nested` | Follow groups inside groups under `group_base`: at most 5 levels and 200 groups. Requires `group_base`. |
| `role_map` | Ordered `[{group, role}]`, first match wins (0096 §3.3). `group` matches a group's DN or its `cn`, case-insensitively. Roles exist and are never `owner`. At most 100 rows. |
| `require_group` | §5. Requires at least one `role_map` row. |
| `jit`, `jit_role`, `domains` | As in 0096 §1 and §3.4: creating a member at first sign-in needs `jit_role` and at least one domain, and the e-mail's domain in `domains`. |
| `required` | Like `sso_required` (0096 §4): password sign-in is refused for the organisation's non-owners. Requires `enabled`. |

**Plaintext.** `ldap://` without `start_tls` is refused (`422 bad_request`, field `url`: "Pakai ldaps:// atau
StartTLS.") unless the operator started the kernel with `RANGKA_LDAP_PLAINTEXT=dev`, for a development directory.
The check runs again at every connection, so settings saved under that variable stop working without it. An owner
can never turn it on.

Routes (JSON, owner with a browser session):

| Method | Path | Purpose |
| --- | --- | --- |
| GET | `/api/v1/sso/ldap` | `{saved, settings, roles, plaintext_allowed}`; `settings.bind_password_set` instead of the password. |
| PUT | `/api/v1/sso/ldap` | Replace the settings. `422 bad_request` with `field` for an invalid value. |
| DELETE | `/api/v1/sso/ldap` | Remove the settings and the sealed password. Identity links stay (§4.1). |
| POST | `/api/v1/sso/ldap/test` | `{username?}`: connect, bind as the service account and, with a user name, search the person and read their groups. Answers `{ok, user?: {dn, email, name, groups, role, disabled}}`, or `422 ldap_unavailable` with the failed step. Never binds as the person, never signs in. One per second per organisation (burst 10). |

### 2. Signing in

`POST /auth/ldap/{org}/login` with `Content-Type: application/json` (anything else `415`, so a cross-site form cannot
post it: no login CSRF) and `{username, password, to?}`. In order:

1. Per client address, 1 request per second (burst 30), else `429 rate_limited`.
2. Unknown organisation, no settings or `enabled` off: `404 sso_unavailable`.
3. `username` 1–256 characters without control characters; `password` 1–1024 bytes. An **empty password is refused
   before the directory is contacted** (`401 bad_login`): many servers treat a simple bind with a DN and no password
   as an anonymous bind that "succeeds".
4. The login throttle of 0099 §3 reserves the try under the account key `ldap:<org>:<lower-case user name>` and the
   client address (pair, address and account keys, locks, delays, `429 too_many_attempts` with `Retry-After`). The
   kernel's lock therefore stops guessing before it reaches the directory, so a spray through the kernel cannot lock
   the company's accounts; the directory's own lockout still applies to binds the kernel lets through.
5. Connect (10 s for the connection and each operation) over LDAPS or StartTLS (§1), bind as the service account,
   search `(&<user_filter>(<user_attr>=<user name>))` under `user_base` with the user name escaped (RFC 4515), size
   limit 2. No entry or two entries: `401 bad_login`. Read the groups (§3).
6. Active Directory accounts with `userAccountControl` bit `ACCOUNTDISABLE` (2) answer `401 bad_login` without a user
   bind, and a linked member is deprovisioned (§5).
7. Bind as the entry's DN with the password. Invalid credentials: `401 bad_login`, counted as a failure. Any other
   directory failure (unreachable, TLS refused, service account refused): `503 ldap_unavailable`, not counted.
8. The person is resolved in the organisation (§4), the group gate and role mapping run (§5), and the sign-in opens
   through the same step as a password sign-in (0100 §4): the organisation's IP allowlist (0114 §5.2), then a full
   session, or a pending one when the person's role must use two-factor. The answer is that of `POST /auth/login`
   (`{user, location}` with the session cookie, or `{step}`), `location` being `to` made safe (0042 §3).

Every refusal at steps 5–8 is audited in the organisation (`auth.login_failed` for a wrong password or unknown
user, `auth.sso_failed` with `via: ldap`, the code and a reason without values for the others). A successful sign-in
is audited `auth.login` with `via: ldap`. The password is never logged, stored or echoed.

**Sessions.** `rk_sessions.method = ldap`, lasting `auth.session_ttl` like a password session (a directory password
is one factor, so unlike SAML the second step of 0100 applies, also to a held session, 0100 §4). An LDAP session is
**pinned to its organisation** like a SAML one: `POST /auth/org` answers `403 sso_session_pinned`. With `required` on,
LDAP and SAML sessions are kept; password and sign-in-link sessions of non-owners end (0096 §4).

### 3. Groups

The person's groups are the DNs in `attr_groups` on their entry, plus, with `group_base`, the groups found there by
`(|(member=<dn>)(uniqueMember=<dn>)(memberUid=<user name>))` (values escaped), plus, with `nested`, the groups under
`group_base` whose `member` or `uniqueMember` is one of the groups already found, level by level (at most 5 levels,
200 groups; past either bound the search stops and keeps what it has). Each group is known by its DN and its `cn` (the
first RDN when it is `cn=`, else the `cn` attribute read from the group entry). A `role_map` row matches a group whose
DN or `cn` equals `group` case-insensitively.

### 4. Who the person is

**4.1 Identity link.** An LDAP identity is `("ldap:" + org + ":" + lower(user_base), subject)` in `rk_identities`,
the subject being the `attr_id` value or the entry DN. A link made through one organisation's directory is never
found through another organisation; changing `user_base` starts new links (the old ones stay, unused), and changing
the server URL (another domain controller of the same directory) keeps them.

**4.2 Resolution** is the SAML one of 0096 §3.1, shared code: a known link (the account must be a member here);
a person this organisation's SCIM provisioned (`userName` equals the user name or the e-mail) whose account belongs to
no other organisation; an e-mail in `domains` whose account is a non-owner member here and nowhere else; a new member
with `jit` (the checked member write of 0043 §2, plan limit included); otherwise `403 sso_link_required` or
`403 sso_not_member`. An owner is never linked automatically.

**4.3 Linking an existing account.** `POST /auth/ldap/{org}/link {username, directory_password, password?}` from a
signed-in member of `{org}`, under the rules of 0096 §3.2 (a password, sign-in-link or upstream session, never a SAML
or LDAP one; fresh within 10 minutes or the account password given; an owner always gives it; wrong account passwords
limited to 5 per 15 minutes per account and 10 per address). The directory password goes through §2 steps 4–7 (the
throttle and the bind). The subject is linked to the session's account (`409 sso_identity_conflict` when it is linked
to another account; `403 sso_link_required` when the account already has another subject at this directory) and the
answer is `204`. Audited `auth.identity_linked` with `via: ldap`. The group gate and the role from groups (§5) run as at
sign-in, so a role change revokes the account's other sessions in the organisation (0043 §4).

### 5. Group gate and deprovisioning at sign-in (SAML and LDAP)

A new setting `require_group` on both `rk_org_sso` and `rk_org_ldap` (default `false`, requires at least one
`role_map` row; for SAML also `attr_groups`). When it is on and the person's groups match no `role_map` row:

- the sign-in is refused with `403 sso_no_group` ("Akunmu tidak termasuk grup yang boleh masuk ke usaha ini. Hubungi
  admin perusahaanmu.") and audited `auth.sso_failed`;
- if the subject is already linked to an account that is a **non-owner** member of the organisation, that membership
  ends at once through the checked removal of 0043 §2 (sessions and API tokens in the organisation revoked, cashier
  PIN cleared, unused sign-in links dropped), audited `member.remove` with `via: saml|ldap` and the reason
  `no group`. The account, its identity link and its other organisations are untouched. `jit` never re-creates a
  membership for an existing account (0096 §3.4), so the person comes back when the owner adds them again (Tim, the
  member API or SCIM), and the kept link signs them in;
- nothing is linked or created.

An **owner** is never refused or removed by the gate, as no sign-in ever changes an owner (0096 §3.3).

LDAP also deprovisions on a disabled Active Directory account (§2 step 6): the same removal for a linked non-owner
member, while the answer stays `401 bad_login`, so the directory's state is never revealed to the person typing.

Role changes from groups stay as in 0096 §3.3 (a member change that revokes; never to or from `owner`).

### 6. Network

The connection goes through the platform's connector egress policy (`RANGKA_CONNECTOR_EGRESS`, contract 0033): on a
self-hosted kernel (`any`) the directory may be on the office network; a hosted kernel (`public`) reaches only public
addresses and the CIDRs the operator allows, so an owner cannot make the kernel probe the platform's network. The
address is checked after DNS, on the connection itself.

### 7. SAML certificate view

`GET /api/v1/sso` gains `idp_cert_info: [{subject, issuer, not_before, not_after, sha256, expired}]`, one per
`idp_certs` entry, in order. The Console shows each with its validity, so during a rotation the owner adds the new
certificate (or re-imports metadata that lists both), checks a sign-in, then removes the old one. Any listed
certificate verifies (0096 §2.2); an expired one never does.

### 8. Console and sign-in page

- **Console → Masuk dengan SSO** gains a section **Direktori LDAP / Active Directory**: server URL, StartTLS, CA
  certificate, service account and password (shown as "tersimpan", replaced only when typed), base and attributes,
  groups (attribute, group base, nested), group → role rows, "Hanya anggota grup yang dipetakan" (`require_group`),
  "Buat anggota otomatis" with its role and domains, "Wajibkan LDAP" (`required`), **Uji koneksi** (§1 test, with an
  optional user name), "Hubungkan akun LDAP saya" (§4.3) and a confirmation before removal. The SAML section gains
  the certificate list of §7 and its own "Hanya anggota grup yang dipetakan" switch.
- **Sign-in page**: `GET /auth/providers` gains `ldap: [{org, label, href}]` chosen exactly like `saml` (0096 §7: at
  most the one organisation of `?org=`, the `rk_org` cookie or the site's own). The key is present only when that
  organisation has directory sign-in on, so every other answer stays byte for byte what it was, and an organisation
  without it answers like an unknown one. The web app shows "Masuk dengan <label>"; choosing it shows a form "Nama pengguna" and
  "Kata sandi" that posts to `href`, and continues to the second step when one is asked.
- The sessions list (0114) names the method "LDAP".

### 9. Errors

| Status | Code | Message | When |
| --- | --- | --- | --- |
| 404 | `sso_unavailable` | Masuk dengan SSO belum diaktifkan untuk usaha ini. | §2 step 2 |
| 401 | `bad_login` | (existing copy) | §2 steps 3, 5–7 |
| 429 | `too_many_attempts` | (0099 copy) | §2 step 4 |
| 429 | `rate_limited` | Terlalu banyak percobaan. Coba lagi sebentar. | §2 step 1, §1 test |
| 503 | `ldap_unavailable` | Direktori perusahaan tidak bisa dihubungi. Coba lagi nanti. | §2 step 7 |
| 403 | `sso_no_group` | Akunmu tidak termasuk grup yang boleh masuk ke usaha ini. Hubungi admin perusahaanmu. | §5 |
| 403 | `sso_link_required`, `sso_not_member`, `no_membership`, `plan_limit`, `reauth_required` | (0096 copy) | §4 |
| 409 | `sso_identity_conflict` | (0096 copy) | §4.3 |
| 415 | `unsupported_media_type` | Kirim sebagai JSON. | §2 |
| 422 | `secret_key_missing` | Kernel belum punya kunci rahasia (RANGKA_MASTER_KEY), jadi kata sandi akun layanan tidak bisa disimpan. | §1 |
| 422 | `ldap_unavailable` | (the failed step) | §1 test |

## Decisions made for this contract

- **LDAP lives beside SAML in package `sso`, not as a connector.** Sign-in is identity, owned by the organisation's
  owner in the same Console screen; a connector would put directory credentials in the hands of anyone who edits
  connectors and would not reach the sign-in routes.
- **Search-then-bind with a service account, no anonymous search, no direct DN templates.** A DN template
  (`uid={user},ou=…`) cannot express Active Directory's `sAMAccountName` and invites DN injection; search with an
  escaped filter covers every directory.
- **TLS always, verified, with an optional CA pin; plaintext only by the operator's `RANGKA_LDAP_PLAINTEXT=dev`.**
  The password crosses this connection; an owner's switch for plaintext would be a switch for leaking it.
- **The 0099 throttle, keyed by organisation and user name, not by e-mail.** The person types a directory user name;
  the kernel may not know the account yet. Same locks and answers as a password sign-in.
- **0100 applies to LDAP, unlike SAML.** A SAML provider owns the second factor; a directory bind is a bare password.
  Roles that must use two-factor keep that rule when the password comes from the directory.
- **LDAP sessions are pinned to the organisation**, as SAML ones: a directory of organisation A vouches for nobody in
  organisation B.
- **Identity issuer `ldap:<org>:<user_base>`**, so a change of domain controller keeps links while a different tree
  starts over; subject `attr_id` (stable GUID/UUID) or the DN.
- **Deprovisioning only on directory evidence at sign-in** (no group under `require_group`, or AD's disabled flag),
  and only for a member the directory itself is linked to. Unknown user names never remove anyone (a typo is not
  evidence), and owners are never removed. Continuous deprovisioning stays SCIM's job (0096 §5).
- **The disabled-account removal may be triggered by anyone typing that user name.** It only applies what the
  directory already says, and the answer stays `bad_login`, so it reveals nothing.
- **Test server: `github.com/jimlambrt/gldap` v0.1.14** (MIT, test-only import) runs an in-process LDAP server
  with LDAPS and StartTLS in `sso/ldaptest`; filters are evaluated from the BER the kernel sends, so escaping is
  tested end to end. Client: **`github.com/go-ldap/ldap/v3` v3.4.13** (MIT), the maintained Go LDAP client
  (search, StartTLS, RFC 4515 escaping, DN parsing). Both are widely used (Vault and Boundary test with gldap).
- **The owner's test endpoint never binds as a person** and returns at most DN, e-mail, name and groups of the user
  name asked for: the owner already decides who signs in, and it is rate limited.

## Limits

- One directory per organisation; one URL (no failover list: put a load-balanced name in DNS).
- Group search: 5 levels, 200 groups; user search size limit 2; 10 s per connection and per operation.
- `role_map` at most 100 rows; `user_filter` 1024 characters; `ca_cert` 16 KiB; user name 256 characters; password
  1024 bytes.
- No SASL/Kerberos/NTLM binds, no password change or expiry handling (AD "must change password" answers like a wrong
  password), no referral chasing, no paged results beyond the server's size limit for the group search.

## Consequences

- Additive: new table `rk_org_ldap` (org-scoped, in the organisation's archive like `rk_org_sso`, without RLS for the
  same reason: sign-in reads it before an organisation is chosen), new column `rk_org_sso.require_group`, new
  routes, a new session method `ldap`, a new key `ldap` in `GET /auth/providers`, a new key `idp_cert_info` in
  `GET /api/v1/sso`. An organisation without directory settings and with `require_group` off behaves exactly as
  before. No schema or validator change.
- `sso_required` and `required` are one rule: an organisation that requires SAML or LDAP refuses password sign-in to
  its non-owners (0096 §4 unchanged otherwise).
- 0096 §9 ("LDAP deferred") is replaced by this contract.

## Tests

- `sso`: the LDAP settings rules (TLS, plaintext only with the operator flag, filters, DNs, attributes, role rows,
  gate, jit), group matching by DN and `cn`, RFC 4515 escaping against an injection user name; against the
  in-process server (`ldaptest`, LDAPS and StartTLS with a test CA): sign-in, wrong password, empty password never
  reaching the server, unknown and ambiguous user, untrusted certificate, plaintext refused, `memberOf`, group search,
  nested groups with a cycle, AD disabled flag, binary `objectGUID` subject.
- `sso` SAML: assertions signed by the new and by the old certificate both verify while both are listed and the
  removed one stops verifying; expired `NotOnOrAfter` with a fresh `IssueInstant`; certificate info.
- `server` (database): LDAP settings API (owner only, password write-only and sealed, 422 fields, test endpoint),
  sign-in by e-mail match, JIT with mapped role, role change from groups, `require_group` refusing and deprovisioning
  (SAML and LDAP), owner untouched, AD disabled deprovisioning, throttle lock after repeated wrong passwords,
  pinned session, IP allowlist, two-factor step for a role that must use it, `required` refusing password sign-in,
  linking, providers listing, tenant isolation, audit entries without the password.
- `web/app`: providers parsing of `ldap`; the sign-in page offers the directory form (Playwright).
