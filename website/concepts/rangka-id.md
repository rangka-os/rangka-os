# Rangka ID and access

Sign-in is built into the kernel; no separate identity server is needed.

- **Password login** with cookie sessions: `POST /auth/login {email, password}`, `POST /auth/logout`, `GET /auth/me`.
- **API tokens** (`rk_…`) for scripts and AI agents: `POST /api/v1/tokens`, then `Authorization: Bearer rk_…`.
- **OpenID Connect provider**, so Omilo and other apps sign in with the same account: discovery at
  `/.well-known/openid-configuration`, `/oauth/authorize` (authorization code + PKCE S256), `/oauth/token`,
  `/oauth/userinfo`, `/oauth/jwks` (RS256 key generated on first run). Clients are listed in `system.rk` under
  `auth.clients`; MCP access needs the `rangka.mcp` scope.
- **Several organisations per person**: `GET /auth/me` lists every membership, and `POST /auth/org {"org": "<id>"}`
  switches a browser session to another one. API and OIDC tokens are fixed to one organisation.
- **Company SSO per organisation** ([contract 0096](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0096-enterprise-identity.md)):
  the owner connects the company's SAML 2.0 identity provider (Entra ID, Okta, Google Workspace, ADFS, Keycloak) in the
  Console under **Masuk dengan SSO**. Each organisation is its own service provider
  (`/auth/saml/<org>/metadata`, ACS `/auth/saml/<org>/acs`); only sign-ins started from Rangka are accepted, every
  assertion must be signed, and a SAML session stays in its organisation. **Wajibkan SSO** turns password sign-in off
  for everyone but the owners. **SCIM 2.0** (`/scim/v2`, a token per organisation) creates, changes and deactivates
  members from the directory; deactivation ends the person's sessions and API tokens at once.
  Linking an existing account to the provider needs a recent password sign-in or the password (wrong passwords:
  5 per 15 minutes per account). A passwordless account (created by SSO or SCIM in one organisation) cannot be linked
  in a second organisation that adds it: add the person there with an address only that organisation uses, or let the
  account belong to one organisation again (that organisation's provider then links it), or have the site operator set
  a password with `rangka user add <email> --org <id> --role <role> --reset-password`. If the SP key pair is ever
  regenerated (an organisation restored from its archive), the Console shows **Sertifikat SP berubah**: give the
  provider the new SP metadata or certificate, then confirm.
  The Console lists each provider signing certificate with its validity, so a rotation is: add the new one (or reload
  metadata that lists both), try a sign-in, remove the old one. **Hanya anggota grup yang dipetakan** refuses a person
  whose groups match no group → role row, and ends the membership of a non-owner the provider is linked to.
- **LDAP and Active Directory per organisation** ([contract 0153](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0153-ldap-sign-in-and-saml-group-gate.md)):
  in the same Console screen the owner adds the directory (`ldaps://` or `ldap://` with StartTLS, an optional CA
  certificate, a service account whose password is stored encrypted, the user base and attribute: `uid`, or
  `sAMAccountName` for Active Directory). The sign-in page then shows **Masuk dengan LDAP** (or the owner's label): the
  person types the directory user name and password, the kernel finds them with the service account and checks the
  password with a bind (`POST /auth/ldap/<org>/login`). Groups come from `memberOf`, from a group base
  (`member`, `uniqueMember`, `memberUid`) and optionally nested groups, and map to roles like SAML groups. Members are
  found by an existing link, SCIM or their e-mail in the company domains, or created at first sign-in. A disabled
  Active Directory account ends the linked member's membership at its next try. Sign-in counts on the same throttle as
  a password, the IP allowlist and two-factor rules apply, and the session stays in its organisation. **Uji koneksi**
  checks the server, the service account and a user name without anyone's password. Plaintext `ldap://` works only
  when the operator starts the kernel with `RANGKA_LDAP_PLAINTEXT=dev`; on a hosted kernel the directory must be
  reachable under the connector egress policy.
- **Members** are added with `rangka user add <email> --org <id> --role <role>` ([CLI](/reference/cli)).

Roles come from `modules/<module>/roles/*.rk` (the shared ones from `modules/users/roles/`). A role with `scope:` limits
its members to the records of their own outlets. Owners and the roles in `config.ai.approvers` approve change sets, from
a browser session.

v0 status: passwords use bcrypt (PBKDF2 hashes from earlier builds are upgraded at the next sign-in). Model
`permissions:` are enforced for people, API tokens and MCP alike (see [CLI](/reference/cli#permissions)).

Sign-in is protected by a throttle in Postgres: per account and address, per address and per account, with delays,
temporary locks (at most 4 hours) and one answer whether the account exists or not; an owner unlocks from Tim or with
`rangka user unlock`. A new password needs `auth.password_min_length` characters (12) and can be checked against known
leaks with `auth.breached_passwords`
([contract 0099](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0099-password-policy-and-login-protection.md)).
Two-factor sign-in (TOTP with 10 recovery codes) follows `auth.two_factor`: with the default `owners`, owners and the
roles in `auth.two_factor_roles` enrol right after their password; anyone else may turn it on in Pengaturan → Keamanan
([contract 0100](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0100-two-factor-sign-in.md)).
Upstream and SAML sign-in leave the second factor and the password lockout to the identity provider; LDAP sign-in
does not (the directory only checks a password), so it goes through the throttle and the second step like a password.

Pengaturan → Keamanan lists every session of the account (browser and system, address, last use, organisation) and ends
one, every other one, or all of them; an owner ends every session of a member from Tim, for a lost phone. An ended
session gets 401 at its next request and its live event stream closes at once. An owner can also limit a role to the
addresses of the office network ("Jaringan yang diizinkan"): that role is then refused (403 `ip_not_allowed`) from
anywhere else, for sessions, API tokens and MCP alike, and an owner locked out by an address change is let back in by
another owner or by the operator with `rangka ip-allowlist clear`
([contract 0114](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0114-sessions-and-ip-allowlist.md)).

Passkeys sign a person in with the fingerprint, face or screen PIN of their phone or laptop, without a password, and
count as the second factor: after a password, "Pakai passkey" answers the second step, and an owner who must use
two-factor can enrol with a passkey instead of an authenticator app. Passkeys are added and removed in Pengaturan →
Keamanan; the relying party is the host of `auth.issuer`, so a kernel whose issuer is an IP address offers none
([contract 0127](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0127-passkeys.md)).

Not built yet: OIDC refresh tokens, SAML single logout, and per-domain upstream routing (`config.rk sso` is in
the schema but the kernel does not act on it yet; per-organisation SSO lives in the Console, contract 0096).
