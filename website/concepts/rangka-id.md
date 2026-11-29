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
Upstream sign-in leaves the second factor to the identity provider.

Not built yet: passkeys, OIDC refresh tokens, and per-domain upstream routing (`config.rk sso` is in the schema but the
kernel does not act on it yet).
