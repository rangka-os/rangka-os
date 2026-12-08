# 0096 Enterprise identity: SAML 2.0 sign-in, SCIM 2.0 provisioning, SSO required

Status: proposed (28 Nov 2026) · Owner of the change: rangka-os (kernel auth and API, web app sign-in, Console) ·
Affects: self-hosters and businesses that bring a company identity provider (Microsoft Entra ID, Okta, Google
Workspace, Keycloak, Authentik, JumpCloud, ADFS); rangka-cloud (none required: hosted businesses can keep signing in
through Cloud's OpenID Provider, 0042) · Builds on: 0010 (organisations, members, roles), 0028 (plan limits), 0042
(upstream sign-in, identity links, `auth.password`), 0043 (member writes, revocation), 0056 (Tim, member records)

## Context

- The kernel is an OpenID Provider (Rangka ID, `/oauth/*`) and, since 0042, an OpenID Connect relying party of the
  providers `system.rk auth.upstream` names. Those are site-wide and set by whoever runs the kernel.
- Companies that buy a business system bring their own directory. Most of them speak SAML 2.0 (Entra ID, Okta, ADFS,
  Google Workspace "custom SAML app") and push people with SCIM 2.0 (Entra ID, Okta, JumpCloud, OneLogin). The owner of
  the business, not the operator of the kernel, sets this up, per organisation, from the browser.
- Two orgs on one kernel must never trust each other's provider. `rk_users` is installation-wide (0042 Open), so a
  link or a session made through organisation A's provider must not open organisation B.
- SAML has a long record of failures at relying parties: XML signature wrapping, unsigned or partly signed messages,
  replay, assertions for another audience, login CSRF through unsolicited responses, and account takeover when an
  assertion's e-mail is trusted to find an existing account. This contract fixes the rule for each.
- Rangka issue #384 asks for SAML, LDAP/Active Directory and SCIM. This contract does SAML and SCIM and defers LDAP
  (§9).

## Decision

### 1. Identity settings per organisation

One row per organisation, `rk_org_sso`, edited only by an **owner of that organisation with a browser session**
(`403 forbidden` for anyone else, for every API token and for a PIN session). Every change is audited
(`sso.updated`, `sso.removed`, `sso.scim_token_created`, `sso.scim_token_revoked`) with the keys that changed, never a
certificate body, a private key or a token.

| Field | Meaning |
| --- | --- |
| `enabled` | SAML sign-in is on. Requires `idp_entity_id`, `idp_sso_url` and at least one certificate. Default `false`. |
| `label` | Button text after "Masuk dengan ". Default `SSO` (never the organisation's name: `GET /auth/providers` answers anyone who guesses an organisation id, §7). At most 60 characters. |
| `idp_entity_id` | The provider's entityID. Compared exactly with the Response and Assertion `Issuer`. |
| `idp_sso_url` | The provider's SingleSignOnService for the HTTP-Redirect binding. `https` (http only on loopback). |
| `idp_certs` | PEM X.509 signing certificates of the provider (at most 4: one current, others for rotation). |
| `metadata_url` | Where the metadata came from, when fetched (§1.1). Informational; not refetched by itself. |
| `attr_email`, `attr_name`, `attr_groups` | Attribute names (Name or FriendlyName) for e-mail, display name and groups. Empty `attr_email` reads the NameID when it is an e-mail address, else the common names (`email`, `mail`, `emailaddress`, `http://schemas.xmlsoap.org/ws/2005/05/identity/claims/emailaddress`, `urn:oid:0.9.2342.19200300.100.1.3`). |
| `role_map` | Ordered list `[{group, role}]`: the first entry whose `group` is among the assertion's groups gives the role. Roles must exist in the registry and are never `owner`. |
| `jit` | Create a member at first sign-in (§3.4). Default `false`. |
| `jit_role` | Role for a person created by `jit` when no `role_map` entry matches. Required when `jit` is on; never `owner`. |
| `domains` | E-mail domains the provider speaks for (lower case hostnames). Required for linking by e-mail and for `jit` (§3). |
| `sso_required` | Password sign-in is refused for members of this organisation who are not `owner` (§4). Requires `enabled`. |
| `scim_role` | Role given to a person SCIM creates without a role (§5.4). Default: none, so such a create is refused. |

The kernel also keeps, per organisation, the SP key pair (RSA 2048, self-signed certificate valid 10 years) it creates
the first time the settings are saved. The private key decrypts encrypted assertions and signs AuthnRequests. It is
stored in plain PEM in `rk_sso_keys`, a table without an `org_id` column on purpose: like the OIDC signing key in
`rk_keys`, it is in a whole-database backup but never in an organisation's archive (0028 backups). When the pair is
missing (an organisation restored from its archive) the kernel makes a new one at the next read, audits
`sso.sp_key_regenerated` (actor `system`) and flags the pair (`rk_sso_keys.regenerated_at`): `GET /api/v1/sso` answers
`sp.certificate_regenerated_at`, and the Console shows "Sertifikat SP berubah" until the owner confirms with
`POST /api/v1/sso/sp-key/ack` (audited `sso.sp_key_acknowledged`) that the provider has the new SP metadata and
certificate. Until then a provider that encrypts assertions makes every sign-in fail with `sso_invalid`. Saving the
settings keeps the flag. Encrypting the key under the organisation key of the secrets store (0017) is a follow-up.

Routes (JSON, owner with a browser session):

| Method | Path | Purpose |
| --- | --- | --- |
| GET | `/api/v1/sso` | The settings, the SP values to give the provider (`sp_entity_id`, `acs_url`, `metadata_url`, `sp_certificate`), `scim_url`, and the SCIM tokens (id, name, created, last used, expiry; never the value). |
| PUT | `/api/v1/sso` | Replace the settings (fields above). `422 bad_request` with the field name for an invalid value. |
| DELETE | `/api/v1/sso` | Remove the settings; `sso_required` and SCIM tokens go with them. Identity links stay (an IdP with another entityID never matches them, §3.1). |
| POST | `/api/v1/sso/sp-key/ack` | The owner gave the provider the regenerated SP certificate (§1): clears `sp.certificate_regenerated_at`. `204`. |
| POST | `/api/v1/sso/metadata` | `{xml}` or `{url}`: read the provider's metadata and answer `{idp_entity_id, idp_sso_url, idp_certs}` for the form. Nothing is saved. |
| POST | `/api/v1/sso/scim-tokens` | `{name, expires_in_days?}` → `201 {id, token}`; the token is shown once. |
| DELETE | `/api/v1/sso/scim-tokens/{id}` | Revoke a token. |

**1.1 Metadata.** At most 1 MiB, parsed with the same well-formedness check the SAML library uses on responses
(round trip, no DTD). An `EntitiesDescriptor` with several entities is refused (`422 bad_request`, pick the one
entity). A URL must be `https`; it is fetched once with a 10 s timeout, at most 1 MiB, redirects only to the same host
over https, and through the platform's egress guard with public addresses only (as a company connector, 0033 §2),
whatever `RANGKA_CONNECTOR_EGRESS` says, so an owner on a hosted kernel cannot reach the platform's internal network.

### 2. SAML 2.0 service provider

Each organisation is its own service provider, so an assertion meant for one never fits another:

| What | Value |
| --- | --- |
| SP entityID and metadata | `{issuer}/auth/saml/{org}/metadata` (GET, public, XML) |
| AssertionConsumerService | `{issuer}/auth/saml/{org}/acs` (HTTP-POST only) |
| Start | `GET /auth/saml/{org}/login?to=<path>` (public) |
| Link (§3.2) | `POST /auth/saml/{org}/link` (browser session) |

`{issuer}` is the kernel's Rangka ID issuer. `{org}` is the organisation id.

**2.1 Start (SP-initiated only).** Unknown organisation or `enabled: false`: `404 sso_unavailable`. The kernel makes an
AuthnRequest (HTTP-Redirect binding, signed with RSA-SHA256 by the SP key, `NameIDPolicy` format unspecified,
`AllowCreate` true, `Destination` = `idp_sso_url`, `AssertionConsumerServiceURL` = the ACS), a RelayState of 32 random
bytes and a browser-binding value of 32 random bytes. It stores `rk_saml_requests` (request ID, organisation, sha256 of
the RelayState and of the binding value, `to`, an optional account to link (§3.2), expiry 10 minutes; one use), sets
the cookie `rk_saml` (HttpOnly, `Path=/auth/saml/{org}/`, Max-Age 600; `SameSite=None; Secure` when the kernel's issuer
is https or the request came over TLS, else `SameSite=Lax` for loopback development) and redirects (302) to the
provider. `to` follows 0042 §3 (same-site path, else `/app/`). The RelayState carries no URL: it is a lookup key, so it
can never be an open redirect. Starting (here and in §3.2) is rate limited per client address (1 per second, burst
60; past it `429 rate_limited` and nothing is stored), which bounds the rows one address can leave in
`rk_saml_requests` within their 10 minutes.

**2.2 Assertion consumer.** `POST /auth/saml/{org}/acs`, body at most 1 MiB. In order; any failure answers the sign-in
page with the error of §8, opens no session and writes nothing but the audit entry:

1. The `rk_saml_requests` row matching the organisation, the RelayState hash and the `rk_saml` cookie hash is deleted
   and read in one statement (one use), and the cookie is cleared. Missing, expired, used, another organisation's, or a
   missing or different cookie: `400 invalid_state`. **IdP-initiated (unsolicited) responses are therefore refused**:
   they are the login-CSRF vector and carry no request to bind.
2. `SAMLResponse` is base64 of the XML (whitespace ignored). The HTTP-Artifact and HTTP-POST-SimpleSign bindings are
   not accepted (the first makes the kernel call out to an address in the message).
3. The library (crewjam/saml, §10) parses the XML with its round-trip well-formedness check and validates:
   - **signature**: the Response or the Assertion carries an enveloped XML signature (goxmldsig) by one of `idp_certs`,
     and the kernel reads the Response and its Assertion **only from the element the signature covers**, never by
     searching the document. An unsigned Response must contain exactly one Assertion and that Assertion must be signed.
     A present but invalid signature refuses the whole message. Signatures and digests made with SHA-1 are refused.
     Certificates past their validity period are refused (the provider must rotate before expiry);
   - **who and where**: `Issuer` (Response and Assertion) = `idp_entity_id`; `Destination` (required when the Response is
     signed) = the ACS URL; `SubjectConfirmationData` method bearer with `Recipient` = the ACS URL and `NotOnOrAfter`
     in the future; `AudienceRestriction` present and listing this organisation's SP entityID;
   - **which request**: `InResponseTo` (Response and SubjectConfirmationData) = the request ID of the row from step 1;
   - **time**: `IssueInstant` not older than 90 s and not in the future, `NotBefore`/`NotOnOrAfter` of the Conditions,
     with 180 s clock skew;
   - **status**: `Success`;
   - **encryption** (optional): an `EncryptedAssertion` is decrypted with the SP key (RSA-OAEP, AES-GCM or AES-CBC) and
     then checked like a plain one, including its own signature when the Response is unsigned. AES-CBC (unauthenticated
     encryption, padding-oracle prone) is decrypted only inside a Response the provider signed; AES-GCM is accepted
     either way;
   - **no DTD**: a `<!DOCTYPE` or `<!ENTITY` anywhere in the message refuses it, used or not.
4. **Replay**: the Assertion ID is recorded in `rk_saml_assertions` (organisation, ID, until the assertion's latest
   `NotOnOrAfter`); an ID already recorded for the organisation refuses the message.
5. The NameID must be present and its format must not be `transient` (a transient ID cannot identify the person next
   time). The person is resolved (§3), a session is opened (§3.5) and the browser is redirected (303) to `to`. A session
   cookie that came with the request is ended first (no session fixation; a new value is always issued).

The ACS is outside the JSON API: it answers HTML. It is rate limited per client address (1 per second, burst 60, so an
office behind one address can sign in at nine) before anything else. The per-organisation limit (5 per second, burst
50) counts **only responses the library accepted** (step 3, which only the provider's key can produce): it is checked
before parsing (an organisation already over it gets `429 rate_limited` without its XML being read) and charged after
the response validated. Junk from strangers, even posted to requests they started themselves, never uses up an
organisation's sign-ins; the per-address limit, the start limit (§2.1) and the one-use request of step 1 bound the
parsing such junk costs.

### 3. Who the person is

**3.1 Identity link.** A SAML identity is the pair `("saml:" + org + ":" + idp_entity_id, NameID)` in `rk_identities`
(0042 §5). Because the organisation and the provider's entityID are part of the issuer, a link made through one
organisation's provider is never found through another organisation or another provider, and an owner who changes the
provider does not inherit the old provider's links.

Resolution at the ACS, in order:

1. **Known link**: that account. The e-mail attribute is ignored. The account must be a member of this organisation,
   else `403 no_membership`.
2. **Link requested** by a signed-in person (§3.2): the NameID is linked to that account, unless the NameID is already
   linked to another account (`409 sso_identity_conflict`).
3. **Provisioned by this organisation's SCIM** (§5): a non-owner member of this organisation whose SCIM `userName`
   equals the NameID (case-insensitive), or whose SCIM `userName` equals the e-mail attribute, is linked, **only when
   the account has no membership in any other organisation** (checked at sign-in, as rule 4). SCIM and SAML settings
   are both the owner's, so the directory that provisioned the person vouches for them inside this organisation, never
   for an account another organisation shares (that one gets `403 sso_link_required`).
4. **Matched by e-mail**, only when all hold: `domains` is not empty and the e-mail's domain is in it; an account with
   that e-mail is a member of this organisation and **not its owner**; that account has **no membership in any other
   organisation**; and it has no link yet at this issuer. An owner is the break-glass way in and links only
   explicitly (§3.2). Otherwise the account is not linked by e-mail and the person gets
   `403 sso_link_required` ("Akunmu sudah ada. Masuk dulu dengan cara biasa, lalu hubungkan SSO."). SAML has no
   "verified e-mail" claim, so an e-mail from the provider never reaches an account another organisation shares.
5. **Created** when `jit` is on (§3.4).
6. Otherwise `403 sso_not_member` ("Kamu belum terdaftar di usaha ini. Minta pemilik usaha menambahkanmu.").

**3.2 Linking an existing account.** `POST /auth/saml/{org}/link {to, password?}` from a person who is a member of
`{org}` stores that account with the request and answers `{location}`, the provider URL the page navigates to. The
caller must prove control of the account itself:

- the session was opened with a password, a sign-in link (0056) or an upstream provider (0042): **never a SAML
  session** (`403 reauth_required`), because another organisation's provider vouched for that one and must not be able
  to attach an identity of this organisation's provider to the person; PIN sessions and tokens are refused too;
- and either that session is at most 10 minutes old, or `password` is the account's password (a wrong one is
  `401 bad_login` and audited as `auth.sso_link_refused`). An **owner always gives the password**.
- Wrong passwords are limited: 5 per 15 minutes per account and 10 per 15 minutes per client address (the window of
  the cashier PIN lock, 0058; the kernel has no other password lockout). Only a wrong password costs a try. Past
  either limit the answer is `429 too_many_attempts` with `Retry-After`, even for the right password, and it is
  audited as `auth.sso_link_refused` (code `too_many_attempts`). A stolen session cookie therefore cannot be used to
  guess the account's password.

It is a POST, not a link, so a cross-site page cannot start it (the session cookie is `SameSite=Lax`). The session may
be in another organisation, so a person blocked from password sign-in in `{org}` by §4 can link from an organisation
where they still sign in with a password. Linking is audited (`auth.identity_linked`, via `saml`).

**Accounts that cannot link.** A consequence of the rules above, accepted on purpose:

- A **passwordless account** (created by `jit` or by SCIM in organisation A) has only SAML sessions, pinned to A. When
  organisation B adds the same person, B cannot link them: the SAML session gets `403 reauth_required`, a sign-in link
  (0056 §4) is refused because the account has an identity link and another membership, and rules 3–4 of §3.1 never
  link an account two organisations share (`403 sso_link_required`). If B has `sso_required` on, the person cannot
  enter B at all. Letting a sign-in link open such an account would give B's owner, who sees the link, a session that
  reaches A, so it stays refused. What the owners do instead, in order of preference: (1) B adds the person with a
  separate address that only B uses (the usual case: a person's work account belongs to one employer); (2) once the
  account belongs to one organisation again (A removes the person, or B removes them and A keeps them), that
  organisation's provider links it by e-mail or SCIM as usual; (3) the site operator sets a password
  (`rangka user add <email> --org B --role <role> --reset-password`, the password from `RANGKA_USER_PASSWORD`), after which the person signs in with it and links
  from that session.
- An **owner without a password** (only possible on a site that signs in through an upstream provider, 0042) can
  never link, because an owner always confirms with the password. The operator sets one the same way. Letting a fresh
  upstream session confirm an owner is a follow-up.

**3.3 Roles from groups.** When `attr_groups` and `role_map` are set, every SAML sign-in computes the role from the
first matching `role_map` entry. A different role than the member's is written as a member change (0043: revokes the
person's other sessions and tokens in the organisation, clears the cashier PIN, audits `member.upsert` with via
`saml`). No match keeps the member's role. An `owner` is never changed by a sign-in, and no sign-in makes anyone an
`owner`.

**3.4 Creating members (`jit`).** Off by default. When on, a person with no account whose e-mail's domain is in
`domains` becomes a passwordless account and a member with the mapped role (or `jit_role`), linked to the NameID, through
the same checked member write as the member API (0043 §2): the plan's `users` limit applies (`403 plan_limit` with its
owner-facing copy). An e-mail that already has an account is never created again: rules 3–4 decide, else
`403 sso_link_required`.

**3.5 Sessions.** A SAML session is stored in `rk_sessions` with `method = saml` and lasts 12 hours, or less when the
assertion's `SessionNotOnOrAfter` comes sooner. It is **pinned to its organisation**: `POST /auth/org` from a SAML
session is `403 sso_session_pinned`, because organisation A's provider must not vouch for anyone in organisation B. The
session cookie is the usual `rk_session`. Sign-in is audited (`auth.login`, via `saml`).

SAML sign-in is an identity-provider sign-in, like upstream sign-in (0042): the provider checks the password, owns its
own lockout and owns the second factor. So the login throttle of 0099 does not count it, and the second step of 0100
does not apply to it: a SAML session is never pending and never held (0100 §4 covers only `password` and `link`
sessions). An owner who signs in with a password as the break-glass way in (§4) goes through both as usual.

### 4. SSO required

With `sso_required` on, password sign-in is refused for members of that organisation whose role there is not `owner`:
`POST /auth/login`, the Rangka ID sign-in form (`POST /oauth/authorize`), setting a first password with a sign-in link
(0056 §4) and moving a password session into the organisation (`POST /auth/org`). The owners are the break-glass way in
(they keep their password; 0042 `auth.password` still applies on top). The check runs after the password verifies, so
the answer tells a stranger nothing; the answer is `403 password_disabled` with "Usaha ini mewajibkan masuk dengan SSO
perusahaan." When a person's first organisation refuses a password but another of their organisations allows it,
`POST /auth/login` enters that one instead.

Turning `sso_required` on ends the password, sign-in-link and upstream-less sessions of the organisation's non-owner
members at once (their `rk_sessions` with method `password` or `link` in that organisation are deleted; API tokens stay,
because a token is not a sign-in). SAML, upstream (0042) and PIN sessions are kept: a PIN session is a cashier on a
paired device (0058 §2), not a password sign-in.

### 5. SCIM 2.0 provisioning

**5.1 Token.** A SCIM token (`rks_` + 43 base64url characters) belongs to one organisation, not to a person, so it
survives owner changes. Only its sha256 is kept (`rk_scim_tokens`). It authenticates only `/scim/v2/*` (the rest of the
kernel does not know the prefix and answers `401`), and SCIM accepts nothing else (`401` with a SCIM error for a session
or an `rk_` token). Each request is rate limited per token (10 per second, burst 50) and answers `429` with
`Retry-After` past it. A token whose organisation has no settings row any more is refused.

**5.2 Endpoints** (RFC 7643/7644, `application/scim+json`, base `{issuer}/scim/v2`):

| Method | Path | Notes |
| --- | --- | --- |
| GET | `/ServiceProviderConfig`, `/ResourceTypes`, `/Schemas` | Static: patch yes, filter yes (max 200), bulk, sort, etag, changePassword no; auth scheme oauthbearertoken. |
| GET | `/Users` | `filter` supports `userName eq "…"`, `externalId eq "…"`, `emails.value eq "…"` (case-insensitive values); any other filter is `400 invalidFilter`. `startIndex` (1-based), `count` (default 100, max 200). |
| POST | `/Users` | Create (§5.3). `409 uniqueness` when the `userName` is taken here. |
| GET | `/Users/{id}` | `id` is the kernel account id. |
| PUT | `/Users/{id}` | Replace `userName`, `name`, `displayName`, `emails`, `active`, `externalId`, `roles`. |
| PATCH | `/Users/{id}` | `add`/`replace`/`remove` with or without `path`, case-insensitive op names, boolean strings (`"False"`) accepted for `active`. |
| DELETE | `/Users/{id}` | Ends the membership (§5.5) and forgets the SCIM record. `204`. |
| GET | `/Groups`, `/Groups/{id}` | One group per role of the organisation except `owner` (`id` and `displayName` = role name, plus the role label), `members` = SCIM-visible users with that role. `filter` `displayName eq "…"`. |
| PATCH, PUT | `/Groups/{id}` | Adding a member gives that person the role; removing a person from their current role gives `scim_role` (refused when unset). |
| POST, DELETE | `/Groups`, `/Groups/{id}` | `501`: roles come from the apps, not from the directory. |

**5.3 Mapping.** A SCIM user is a member of the token's organisation. `userName` is the e-mail unless `emails` has a
`primary` (else first) value, which then is the e-mail; the e-mail must be valid. `name.formatted`, else
`givenName familyName`, else `displayName`, sets the account's name only when it is empty (0043). The role is the first
of `roles[].value` that is a role here (not `owner`), else `scim_role`; none is `400 invalidValue`. `externalId` is
stored and returned. Writes go through the member API's checked write (0043 §2): an account that is an owner anywhere,
or that has a membership in another organisation, is never taken over by e-mail (`409 uniqueness`, detail "account
elsewhere"); a new person past the plan's `users` limit is `403` with the 0028 copy; a role change revokes (0043 §4).

**5.4 Visibility.** SCIM sees the people this organisation's SCIM provisioned (active or deactivated) and the
organisation's non-owner members that belong to no other organisation. A member another organisation shares, added
here by Tim or the member API, is invisible to SCIM (`404`), so a directory cannot claim them. Owners are invisible: a
filter for an owner's address finds nothing, and creating one is `409 uniqueness`. Another organisation's people are
never listed. A SCIM-provisioned person who later joined another organisation stays visible, but SCIM can no longer
change their `userName` or e-mail, nor reactivate them once deactivated (`409 uniqueness`, detail "account
elsewhere"); role changes while they are a member here still work.

**5.5 Deprovisioning.** `active: false` ends the membership like a removal (0043 §2): the person's sessions and API
tokens in this organisation are deleted in the same transaction, the cashier PIN and unused sign-in links go, and the
SCIM record stays with `active: false` and the last role, so `active: true` brings the person back with that role
(unless they joined another organisation meanwhile, §5.4).
`DELETE` does the same and forgets the record. Neither touches the account or other organisations. Audit:
`member.upsert` / `member.remove` with via `scim` and the token's id.

### 6. Audit

Every SAML sign-in (`auth.login`), refusal (`auth.sso_failed` with the error code and a reason without assertion
values), identity link, JIT creation and role change, every SCIM write, and every settings and token change is in the
organisation's audit log. A SAML Response, assertion value, certificate, key or token is never logged, audited or
echoed in an answer.

### 7. Console and sign-in

- **Console → Organisasi & member → Masuk dengan SSO** (owner): the SP values to copy (entityID, ACS URL, metadata
  URL, certificate), metadata by file or URL, the provider fields, attribute names, group → role rows, `domains`,
  "Buat anggota otomatis" with its role, "Wajibkan SSO" (with the owner break-glass note), a "Coba masuk" link
  (`/auth/saml/{org}/login`), and **Token SCIM** (base URL, create with the value shown once, list, revoke after a
  confirmation). Copy is
  Bahasa Indonesia, design system components only.
- **Sign-in**: `GET /auth/providers` gains `saml: [{org, label, href}]` with **at most one** organisation: the one
  named by `?org=`, else the last-used organisation (`rk_org` cookie), else the site's own; and only when its settings
  are `enabled`. It never lists every organisation, so the sign-in page reveals no tenant list. The label is the
  owner's `label` or `SSO`, never the organisation's name, and an organisation without SAML (unknown, no settings or
  `enabled` off) answers exactly like an unknown one (`saml: []`), so a guessed id reveals no name. (Whether an
  organisation has SAML on stays visible, as it is from its public SP metadata.) The web app shows the
  button as "Masuk dengan <label>" before the password form. The Console offers "Hubungkan akun SSO" (§3.2), asking
  for the password.

### 8. Errors

Browser routes (`/auth/saml/*`) render the sign-in page with the message; JSON routes answer `{error: {code, message}}`;
SCIM answers the SCIM error schema (`urn:ietf:params:scim:api:messages:2.0:Error`, `status` as a string, `scimType`
where RFC 7644 has one).

| Status | Code | Message | When |
| --- | --- | --- | --- |
| 404 | `sso_unavailable` | Masuk dengan SSO belum diaktifkan untuk usaha ini. | unknown org, no settings, `enabled` off |
| 400 | `invalid_state` | Sesi masuk sudah habis. Mulai lagi. | §2.2 step 1 |
| 401 | `sso_invalid` | Masuk dengan SSO belum berhasil. Coba lagi. | any §2.2 step 2–5 check, provider status not Success |
| 403 | `sso_link_required` | Akunmu sudah ada. Masuk dulu dengan cara biasa, lalu hubungkan SSO. | §3.1 rule 4 refused, §3.4 existing account |
| 403 | `sso_not_member` | Kamu belum terdaftar di usaha ini. Minta pemilik usaha menambahkanmu. | §3.1 rule 6 |
| 403 | `no_membership` | (existing copy) | known link, membership removed |
| 403 | `reauth_required` | Konfirmasi kata sandimu (atau masuk lagi dengan kata sandi) untuk menghubungkan SSO. | §3.2: a SAML session, a stale session without the password, an owner without the password |
| 409 | `sso_identity_conflict` | Akun SSO ini sudah terhubung ke akun lain. | §3.1 rule 2 |
| 403 | `sso_session_pinned` | Sesi SSO hanya berlaku di usaha tempatmu masuk. Masuk lagi di usaha lain. | `POST /auth/org` from a SAML session |
| 403 | `password_disabled` | Usaha ini mewajibkan masuk dengan SSO perusahaan. | §4 |
| 403 | `plan_limit` | (0028 copy) | §3.4, §5.3 |
| 429 | `rate_limited` | Terlalu banyak percobaan. Coba lagi sebentar. | §2.1 and §2.2 limits, §5.1 |
| 429 | `too_many_attempts` | Terlalu banyak kata sandi salah. Coba lagi 15 menit lagi. | §3.2 wrong-password limit |

The reason for the operator's log names the failed check (for example "audience does not match"), never a value from
the message.

### 9. LDAP and Active Directory: deferred

Not in this contract. Reasons:

- Binding to a directory makes the kernel receive and forward the person's directory password; SAML and OIDC never
  show it to the kernel. A compromised or misconfigured kernel would collect domain passwords.
- The directory must be reachable from the kernel. Hosted kernels run in Rangka Cloud and cannot reach an office domain
  controller without a VPN or an exposed LDAPS port, which is a larger risk for the company than SAML.
- Active Directory shops already have a SAML provider (Entra ID for synced directories, ADFS on premises), and
  SCIM covers provisioning from both.
- Doing it safely needs its own design: LDAPS or StartTLS with certificate pinning, a service account kept as a
  connector secret (0017), search-then-bind with RFC 4515 escaping, refusing empty passwords (unauthenticated bind),
  nested group resolution, and a lockout policy that does not lock the company's accounts through the kernel.

A later contract can add it as a provider kind beside SAML if a customer needs it.

### 10. Dependencies

- `github.com/crewjam/saml` v0.6.3 (BSD-2-Clause) for AuthnRequest, metadata and Response validation, with
  `github.com/russellhaering/goxmldsig` v1.6.1 (Apache-2.0) for XML signatures and `github.com/beevik/etree` v1.8.1
  (BSD-2-Clause). Past advisories were fixed long before these versions (crewjam: CVE-2020-27846 signature bypass,
  0.4.3; CVE-2022-41912 multiple assertions, 0.4.9; CVE-2023-28119 deflate bomb, 0.4.13; CVE-2023-45683 ACS URL
  scheme, 0.4.14. goxmldsig: CVE-2020-15216 signature validation bypass, 1.1.0; CVE-2020-7711 nil dereference on a
  malformed signature, 1.1.1; CVE-2026-33487 / GHSA-479m-364c-43vc signature bypass through loop-variable capture,
  1.6.0. crewjam: GO-2026-6909 nil dereference and namespace-blind NameID, 0.5.2). The kernel uses only the SP side
  (`ParseXMLResponse`), never the IdP side or the artifact binding.
- No LDAP or SCIM library: SCIM is plain JSON over the member writes the kernel already has.

## Not in this contract (follow-ups)

- Single logout (SAML SLO) and back-channel logout: a SAML session ends after its 12 hours or by SCIM deprovisioning.
- IdP-initiated sign-in (refused, §2.2), the artifact binding and SimpleSign.
- Scheduled metadata refresh from `metadata_url` (the owner reloads it in the Console) and certificate expiry notices.
- Domain ownership proof (DNS TXT) for `domains`: today `domains` is the owner's declaration, which only narrows the
  rules of §3 inside the owner's own organisation.
- SCIM bulk, sorting, ETags, `/Me`, password changes, Groups create/delete, and filters beyond §5.2.
- Gating by the plan capability `sso` (features.rk lists it; the kernel does not enforce capabilities today).
- `config.rk sso` (domains, upstream, required) stays as it is and is not read by this contract.
- Encrypting the SP private key with the organisation key of the secrets store (0017); today it is plain PEM in
  `rk_sso_keys`, kept out of organisation archives (§1).
- Letting a fresh upstream (0042) session confirm a link for an owner who has no password (§3.2).
- Keeping `/api/v1/sso*` and token minting away from SAML sessions (today an owner signs in through SAML only after an
  explicit, password-confirmed link).
- LDAP and Active Directory bind (§9).

## Compatibility

- Additive: new tables (`rk_org_sso`, `rk_sso_keys`, `rk_saml_requests`, `rk_saml_assertions`, `rk_scim_tokens`, `rk_scim_users`),
  new routes, a new session method `saml`, a new key in `GET /auth/providers`. An organisation without settings behaves
  exactly as before.
- 0042 is unchanged: `auth.upstream` and `auth.password` stay site-wide; `sso_required` is checked after them.
- The member API (0043) and Tim (0056) keep working beside SCIM; all three share one checked member write.
- No schema or validator change.

## Security notes

- Signature wrapping: the library returns only what the verified signature covers and checks the reference URI against
  the signed element's ID; tests replay the known wrapping shapes (a second unsigned Assertion before or after the
  signed one, the signed Assertion moved into an Extensions or Object element, a Response with a forged Assertion and
  the original signature) and every one is refused.
- Replay: one-use request rows, InResponseTo binding and the assertion ID cache. Login CSRF: the `rk_saml` cookie and
  no unsolicited responses. Session fixation: a fresh session value, the old one ended.
- Provider mix-up: an SP entityID, ACS URL, settings row and issuer string per organisation; sessions pinned to it.
- Account takeover: no link by e-mail or SCIM to an account another organisation shares, `domains` required, never a
  link across issuers, transient NameIDs refused, owners never linked by e-mail and never changed by SAML or SCIM.
- Cross-organisation pivot: a SAML session can neither switch organisation nor start a link; linking needs a fresh
  non-SAML sign-in or the password, and wrong passwords there are limited per account and per address.
- Denial of sign-in: only responses the provider signed count against an organisation's ACS limit; starts are limited
  per address.
- SCIM tokens: per organisation, hashed, scoped to `/scim/v2`, rate limited, revocable, audited; SCIM cannot see or
  touch owners or other organisations' people.
- Outbound: the only outbound call is the owner's metadata URL, through the public-only egress guard.

## Contract changes

- **rangka-os:** `kernel/internal/sso` (settings, SP, metadata, replay cache); `kernel/internal/auth` (per-org
  password policy, session method `saml`, pinned sessions, `GET /auth/providers` `saml`); `kernel/internal/api`
  (`/auth/saml/*`, `/api/v1/sso*`, `/scim/v2/*`); `store/system.sql`; web app sign-in buttons; Console screen; docs.
- **rangka-cloud, rangka-apps, rangka-connectors, rangka-ai, rangka-edge:** none.
