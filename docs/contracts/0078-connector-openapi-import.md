# 0078 Connector from an OpenAPI document

Status: proposed (27 Nov 2026) · Owner of the change: rangka-os (kernel CLI, Go package `internal/openapi`) ·
Affects: rangka-ai (may call the same rules through the kernel later, see §7), rangka-connectors (authors may start a
catalogue connector from it) · Builds on: 0002 (connector runtime), 0017 (secrets, hosts), 0033 (company connectors),
0062 §4 and §5 (spec to skeleton, provenance)

## Context

- Business and enterprise customers run in-house and vendor REST APIs that no catalogue connector covers. Most of
  them publish an OpenAPI document. Today a person or Zafdoz writes `connector.rk` by hand from it.
- 0062 §4 describes a deterministic spec-to-skeleton step inside rangka-ai (`integration_spec`). Nothing in the
  kernel does it, so a developer or an operator without rangka-ai has no tool, and the rules for what the kernel can
  run (JSON bodies only, secrets only in headers or an allowed query, literal hosts, which OAuth2 flows) live in prose.
- The kernel is the one that knows what it can send. The generator belongs next to it and is checked against the
  same validator.

## Decision

### 1. Command

```text
rangka connector import-openapi <file|https-url> [--name x_<slug>] [--tags a,b] [--ops id,"GET /path",...]
                                [--server <url>] [--max 25] [--list] [-o <connectors dir>]
```

- Reads an OpenAPI 3.0 or 3.1 document, JSON or YAML, from a file or an `https://` URL. Swagger 2.0 is refused
  (`openapi_version`): convert it first.
- `--list` prints the operations (method, path, operationId, tags, summary) and the auth schemes, and writes nothing.
- Without `-o` the draft goes to stdout. With `-o dir` it is written to `dir/<name>/connector.rk`, the layout of a
  site's `connectors/` directory; an existing file is not overwritten (exit 1).
- Notes (what was skipped or needs a person) go to stderr and into the draft (§5). Exit 0 with a draft, 1 when no
  draft can be made, 2 on a usage error.
- The draft is checked before it is written: it parses as a strict `.rk` file and passes the embedded
  `connector.json` schema. Tests run the full validator over it (§8).

### 2. Which operations

- No filter selects every operation. `--tags` keeps operations with one of the tags; `--ops` keeps operations by
  `operationId` or `METHOD /path`; both given, an operation must match both. An `--ops` entry that matches nothing is an
  error.
- At most `--max` operations (default 25, at most 200). More than that is an error that says how many matched, so a
  draft is never cut silently.
- Methods: `GET`, `POST`, `PUT`, `PATCH`, `DELETE`. `HEAD`, `OPTIONS` and `TRACE` are skipped with a note.

### 3. What each part becomes

| OpenAPI | `connector.rk` |
| --- | --- |
| `info.title` | `label` (id and en, cut to 140 characters); `name` is `x_<slug of title>` unless `--name` |
| `info.description` (first sentence) | `summary`; `externalDocs.url` → `docs` |
| `servers[0]` (or `--server`) | `hosts: [<host>]` and the base of every action URL |
| operation | one action, named from `operationId` in snake_case, else `<method>_<path>`; a repeated name gets `_2`, `_3`, ... in order of appearance, never a name another operation has as its own |
| `summary` / `description` | action `label`; input `help` from the parameter or property description |
| path parameter `{petId}` | URL `{input.pet_id}`, input `required: true` |
| query parameter | `request.query: {name: '{input.x}'}`; optional ones are left out when empty (kernel behaviour) |
| header parameter | `request.headers`; `Authorization`, `Content-Type` and `Accept` parameters are skipped |
| JSON request body, object | one input per top-level property, `request.body: {prop: '{input.prop}'}`, `required` from the schema |
| JSON request body, not an object | one input `body` (type `json`), `request.body: '{input.body}'` |
| 2xx JSON response, object | `output: {snake_prop: prop}` for each top-level property (`response["a-b"]` for names CEL cannot read) |
| 2xx JSON response, array | `output: {items: response}` |

- Input types: `string` → `data` (`date` → `date`, `date-time` → `datetime`, `email` → `email`), `integer` → `int`,
  `number` → `float`, `boolean` → `check`, `object` and `array` → `json`. 3.1 type lists drop `null`.
- `$ref` is resolved only inside the document (`#/...`, percent-decoded, list indexes allowed). A remote or broken `$ref` leaves the schema unknown, with a
  note. `allOf` members are merged for their properties; `oneOf` and `anyOf` are not expanded (the input becomes
  `json`).
- Names that collide (a query parameter and a body property both called `id`) keep the first; the later one is
  prefixed `body_`.
- A parameter that is where the credential goes (the apiKey header, query key or cookie, any case) stays the auth
  field and is never an input (note `auth_param`). A header parameter whose name is not an HTTP header name is
  skipped (note `header_name`); a parameter name with a control character is skipped (note `name_control`).
- Names and keys with control characters (CR, NUL, DEL, ...) are written escaped in double quotes; an output name CEL
  cannot read is written `response["..."]` with `\n`, `\r`, `\t` and `\uXXXX` escapes.

### 4. Hosts and servers

- `hosts:` holds the server's literal host, and the OAuth2 token URL's host when it differs (note `token_host`; the
  kernel sends the refresh only to a declared host). A relative server URL (`/api/v3`), no server, or a server that is not `http(s)` needs
  `--server https://host/base` (error `server_missing`).
- Server variables (`https://{tenant}.example.com`): per-account hosts are not supported (0033 §2). The draft uses each
  variable's `default`, keeps the original template and variables under `experimental.openapi.server`, and adds the note
  `server_variables`. The owner or the author writes the real host before the test.
- More than one server: the first is used and the others are listed in a note; `--server` picks another.
- A server that is not `https` while the draft carries a secret is changed to `https` with a note (the kernel sends a
  secret over https only, 0017 §5). A host the validator calls private (`localhost`, an IP, `*.local`, ...) is kept and
  reported: the validator then fails with `connector_host_private`, as it should for a company connector.

### 5. Auth

The first entry of the document's `security` list is used (else the first security requirement of the selected
operations; without either, no auth). All schemes of that entry are applied together where the kernel allows it; two
schemes never share one secret field (the second gets `_2`).

| Scheme | Draft |
| --- | --- |
| `http bearer` | `auth.type: token`, secret field `access_token`, header `Authorization: 'Bearer {auth.access_token}'` |
| `apiKey` in header | `auth.type: token`, secret field named after the header (snake_case), that header on every action |
| `apiKey` in query | as above, in `request.query`, with `allow_secret_in: [query]` (the validator's warning stays visible) |
| `apiKey` in cookie | as above, header `Cookie: '<name>={auth.x}'`, with a note |
| `http basic` | `auth.type: basic`, one secret field `username`; the kernel sends it as the user name with an empty password, so an API that also needs a password gets the note `basic_password` |
| `oauth2` with `authorizationCode` | `auth.type: oauth2`, `token_url` from the flow (`refreshUrl` first), fields `client_id`, `client_secret`, `access_token`, `refresh_token`; the owner pastes the first tokens (the kernel only refreshes, 0017 §8), note `oauth2_first_token` |
| `oauth2` other flows, `openIdConnect` | `auth.type: token` with a pasted `access_token` as bearer, `experimental.openapi.auth` keeps the scheme, note `auth_unsupported` (the kernel cannot obtain or refresh this token) |
| `http` other schemes (digest, ...), `mutualTLS` | `auth.type: none`, `experimental.openapi.auth` keeps the scheme, note `auth_unsupported` |

- Every credential field is `secret: true` with no `default:` (0017 §1).
- An operation with `security: []` gets no auth headers. An operation whose security names only another scheme gets
  the chosen one anyway, with a note.

### 6. Refused or flagged, never guessed

| Case | Result |
| --- | --- |
| request body that is not JSON (`application/x-www-form-urlencoded`, `multipart/form-data`, ...) | operation skipped, note `body_not_json`: the kernel sends JSON bodies only |
| request body on a `GET`, or an optional non-JSON body without fields (some generators declare one everywhere) | not sent, the operation is kept (note `body_ignored` for a required `GET` body) |
| path parameter that looks like a secret (`token`, `key`, `secret`, `password`, `apikey` in its name) | operation skipped, note `secret_in_path`: a secret goes only in a header or an allowed query (0017 §5) |
| path that does not start with one `/`, or has `?`, `#`, `@`, `\`, whitespace, a control character, a `.` or `..` segment (also percent-encoded), an unmatched brace, or a `{segment}` that is not a declared path parameter (a literal `{input.x}` included) | operation skipped, note `path_invalid`; literal text is percent-escaped, and every action URL is checked to call the server's host |
| cookie parameter | not an input, note `cookie_param` |
| array or object query parameter | kept as `json` input, note `query_array`: the kernel sends `fmt` text, the flow must join it |
| response that is not JSON | no `output` (the kernel keeps the whole answer), note `response_not_json` |

Notes live in `experimental.openapi.notes` (a list of `"<code> <operation>: <text>"`) and as `#` comments at the top,
so they survive a review and a change set. `experimental.source` is `{kind: openapi, url, sha256, fetched_at}` (0062
§5); for a file, `url` is left out and `sha256` is of the file.

### 7. Safety of the import itself

- **Fetch**: `https` only; the connection goes through the connector egress policy with public addresses only (the
  same check as a company connector, 0033 §2, after DNS and on every redirect; `RANGKA_CONNECTOR_EGRESS_ALLOW` is
  honoured); at most 3 redirects, all `https`; 30 s; no cookies, no auth headers. A spec on a private address is read
  from a file instead.
- **Size**: 5 MB (file or response), refused above it (`spec_too_large`). Nesting deeper than 64 levels is refused
  (`spec_too_deep`): JSON while it is decoded; YAML by the `.rk` reader itself, which refuses any collection nested
  deeper than 256 levels (block or flow) before it can exhaust the stack. YAML anchors and aliases are refused (the
  `.rk` reader's rule), so an alias bomb cannot expand.
- **`$ref`**: local pointers only; a cycle is cut, and resolution stops at 32 hops. An `allOf` walk visits each schema
  once, and one draft visits at most 200 000 schema nodes (`spec_too_complex`).
- **Validator**: `token_url_host_undeclared` (Go and Python, same text): an `oauth2` connector whose `auth.token_url`
  host is not in its declared `hosts` (the kernel would refuse its refresh at runtime). A `token_url` whose host
  the kernel cannot read (a template, a port that is not a number, a backslash) is reported under the same code; Go
  and Python read the host with the same helper (`meta.TokenURLHost`, `token_url_host`). An error for a company
  connector (`x_`); a warning for a catalogue connector. Four catalogue connectors had it (bigquery, docusign,
  google_ads, google_data_manager; fixed in rangka-connectors 8438459). It becomes an error for catalogue connectors
  once rangka-connectors pins a rangka-os release that has the rule (contract 0000 §3).
- **No code runs**: the document is data. Descriptions are copied as plain text into labels and help, cut to 140
  characters; nothing in them changes hosts, auth or paths.
- The draft is a company connector like any other: the validator, the `untested` state, the owner's test and the
  write confirmation for money (0033) all still apply.

### 8. Where else it is used

- The Console has no connector creation screen today (company connectors arrive in change sets, 0033). A later
  `POST /api/v1/connectors/import-openapi` (owner only, returns the draft as a change-set file, never applies it) or
  rangka-ai's `integration_spec` can call `openapi.Load` and `openapi.Generate` directly. Not in this contract's PR.

## Later (not in this contract)

- Poll trigger stubs for list operations with a cursor or `updated_since` filter (0062 §4).
- Swagger 2.0 input, `oneOf` expansion, per-operation auth variants.
- The Console screen and API of §8.

## Tests

- `internal/openapi`: a petstore-like 3.0 YAML and a 3.1 JSON document in `testdata/`: hosts, auth schemes (bearer,
  apiKey header/query/cookie, basic, oauth2 authorization code and client credentials), path, query, header and body
  inputs, output, `$ref` and `allOf`, refusals (form body, secret in path, Swagger 2.0, remote `$ref`, size, depth,
  anchors), selection and the cap. A golden `connector.rk` per fixture, and both drafts pass the full validator
  (`meta.ValidateOpts`) with 0 errors as a company connector in a site.
- Fetch: `http://` refused, a loopback address refused by the egress policy, the size limit.
- CLI: `rangka connector import-openapi` writes `<dir>/<name>/connector.rk`, refuses to overwrite, `--list`.
