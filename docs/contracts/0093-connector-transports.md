# 0093: Connector transports: XML and SOAP answers, GraphQL, SFTP file drops

Status: proposed (28 Nov 2026) · Owner: rangka-os (kernel, schema, validators) · Affects: rangka-connectors ·
Builds on: 0002 (connector runtime, polls), 0011 (attachments), 0017 (connector secrets), 0033 (company connectors),
0068 (mail connectors), 0083 (request bodies), 0087 (small gaps)

## Context
- An action is a JSON request over HTTP (0002) or a mail operation (0068). 0083 sends form, multipart, raw and XML
  bodies, and leaves reading XML answers, SOAP and anything that is not HTTP to this contract.
- The catalogue (rangka-connectors, 28 Nov 2026) has connectors waiting on three transports:
  - **XML and SOAP answers.** Azure Blob List Blobs answers XML only. SAP S/4HANA Cloud posts journal entries over
    SOAP 1.1 only (`JournalEntryCreateRequestConfirmation_In`). SiteMinder pmsXchange is SOAP with a WS-Security
    UsernameToken. Today a non-JSON answer stays one scrubbed text in `response`, and a SOAP fault is an HTTP 500
    whose reason nobody reads.
  - **GraphQL.** Shopify Admin, SEEK (JobStreet) and SIRCLO Store are GraphQL only. A GraphQL call is a JSON POST,
    so Shopify works today, with three workarounds: every `{` in a query is followed by a space so the renderer does
    not read it as a placeholder; `errors` at HTTP 200 (a bad query, `THROTTLED`) is not a failure and is never
    retried; and the next page's `endCursor` could be read as a URL path or a number by a poll's `next:`.
  - **SFTP.** Bank host-to-host links (payment files up, statements down), Pajakku's tax-data exchange, and CEISA
    and many logistics partners exchange files in an SFTP folder. There is no transport for it.

## Decision

### 1. `response:` on an HTTP action
```yaml
response: xml                  # json (default) | xml | soap
response: {format: xml, lists: [EnumerationResults.Blobs.Blob]}
```
- `json` is today's behaviour: the answer is read as JSON when it parses, else it is the scrubbed text in `response`.
- `xml` parses the answer as XML (§2); `output:` sees it as `response`, and its top-level keys as variables, as for
  JSON. Without `output:` the parsed value is kept whole.
- `soap` parses a SOAP envelope (§3): `response` is the content of `Body`, and a `Fault` fails the call.
- `lists` names element paths that are always lists (§2). Paths are dotted local names from the top of `response`.
- An answer that does not parse is `response_xml` (not retried: a write the vendor accepted must not be sent again).
  The answer's Content-Type is not checked (vendors label XML `text/html`).
- `Accept` is `application/xml` for `xml`, and the SOAP version's media type for `soap` (§3), unless the action
  declares `Accept`.
- `response` applies to HTTP actions only (validator `response_format`).

### 2. XML into values
| XML | Value |
| --- | --- |
| the document | a map with one key, the root element's local name |
| an element with no attributes and no child elements | its text; `""` when it is empty or whitespace only |
| an element with attributes or child elements | a map: `@<name>` per attribute, each child element under its local name, `#text` for its own text when that is not whitespace only |
| sibling elements with the same local name | a list in document order |
| an element with `xsi:nil="true"` | null |

```xml
<EnumerationResults ContainerName="docs"><Blobs><Blob><Name>a.pdf</Name>
  <Properties><Content-Length>1024</Content-Length></Properties></Blob></Blobs><NextMarker/></EnumerationResults>
```
gives `{EnumerationResults: {'@ContainerName': docs, Blobs: {Blob: {Name: a.pdf, Properties: {Content-Length: '1024'}}}, NextMarker: ''}}`;
with `lists: [EnumerationResults.Blobs.Blob]`, `Blob` is a one-item list, so `for_each` reads the same shape for one
blob as for many. CEL reads odd names with brackets: `response.EnumerationResults['@ContainerName']`,
`item.Properties['Content-Length']`.
- **Namespaces** are dropped: only local names are kept, prefixes and `xmlns` declarations are not values, and two
  siblings with the same local name in different namespaces are one list. Real answers rarely mix them; an action
  that must tell them apart is out of scope.
- **Values are text**, entity-decoded, CDATA as text, never trimmed (only whitespace-only text is empty). Convert with
  `int()`, `double()`. The order of mixed children is not kept; comments and processing instructions are ignored.
- **Safety.** A document with a `<!DOCTYPE` (or any other `<!` declaration) is refused: there are no DTDs, so no
  external entities (XXE) and no entity expansion (billion laughs). Only the five predefined entities and character
  references are decoded. The declared encoding must be UTF-8, US-ASCII or ISO-8859-1. At most 1 MiB of answer is
  read (as today), 64 levels of nesting and 20,000 elements and attributes in all; more is `response_xml`. One leading
  UTF-8 byte order mark is skipped (some SOAP stacks send one).

### 3. SOAP
```yaml
- name: post_journal_entry
  request:
    method: POST
    url: https://{settings.api_host}/sap/bc/srt/scs_ext/sap/journalentrycreaterequestconfi
    soap:
      version: '1.1'                         # 1.1 (default) | 1.2
      action: http://sap.com/xi/SAPSCORE/SFIN/JournalEntryCreateRequestConfirmation_In/JournalEntryCreateRequestConfirmation_InRequest
      namespaces: {sfin: http://sap.com/xi/SAPSCORE/SFIN}
      body: |
        <sfin:JournalEntryBulkCreateRequest><MessageHeader><CreationDateTime>{input.now}</CreationDateTime></MessageHeader>
        ...</sfin:JournalEntryBulkCreateRequest>
      security: {username: '{auth.username}', password: '{auth.password}', password_type: text}
  output:
    accounting_document: response.JournalEntryBulkCreateConfirmation.JournalEntryCreateConfirmation.JournalEntryCreateConfirmation.AccountingDocument
```
- The kernel builds the envelope: `<?xml version="1.0" encoding="utf-8"?><soap:Envelope xmlns:soap="…">`, the
  declared `namespaces` on it, `<soap:Header>` (the WS-Security header, then `header`; left out when both are empty)
  and `<soap:Body>` with `body`. The prefixes `soap`, `wsse`, `wsu` and any starting with `xml` are reserved.
- `body` and `header` are XML text templates with the escaping of 0083 §5: every placeholder value is XML-escaped, a
  placeholder without a value is empty text, a map or list value is `request_body` (not retried). The built envelope
  is parsed back (§2 rules) before it is sent: a template that is not well-formed is `request_body`.
- SOAP 1.1 sends `Content-Type: text/xml; charset=utf-8` and `SOAPAction: "<action>"` (`""` without one). SOAP 1.2
  sends `Content-Type: application/soap+xml; charset=utf-8; action="<action>"`. `action` is literal or
  `{settings.x}`; a `"`, CR or LF in it fails the call (`request_body`).
- With `soap`, `request.body` and `request.encoding` are not allowed, the method is POST, and `response` is `soap`
  (implied; anything else is `soap_invalid`). `response: soap` also works without `request.soap`, for an envelope
  written whole with 0083's `encoding: xml`.
- **The answer** must be an `Envelope` in a SOAP envelope namespace (`http://schemas.xmlsoap.org/soap/envelope/`
  for 1.1, `http://www.w3.org/2003/05/soap-envelope` for 1.2; the declared version's when the action has
  `request.soap`), with exactly one `Body` in the same namespace; `response` is the map of `Body`'s child elements.
- **Faults.** A `Body` holding a `Fault` in the envelope's namespace as a direct child (a vendor's own `Fault`
  element, one nested in data or in the Header is data), at any HTTP status, fails the call with `soap_fault: <code>: <reason>`
  (scrubbed, cut to 4 KB). The code is SOAP 1.1 `faultcode`, or SOAP 1.2 `Code/Value` with its `Subcode/Value`s
  joined with `/`; the reason is `faultstring` or the first `Reason/Text`; the text of `detail` (`Detail`) follows,
  cut to 500 characters. A fault is retried, within the action's `retry.max`, when its code's local name is
  `Server` (1.1) or `Receiver` (1.2) and the action has no `retry.codes`, or when the local name of its code or a
  subcode is in `retry.codes` (§5). Every other fault (`Client`, `Sender`, `VersionMismatch`, `MustUnderstand`) is
  not retried. A non-2xx answer without a fault is handled as today (`HTTP <status>: <text>`).
- **WS-Security UsernameToken** (OASIS UsernameToken Profile 1.0), `security:`
  - `username`: a template over `{auth.x}` (a field that is not secret) and `{settings.x}`, or a literal;
  - `password`: exactly `{auth.<secret field>}`;
  - `password_type: text` (default) sends `wsse:Password` of type `#PasswordText`; `digest` sends
    `Base64(SHA-1(nonce + created + password))` of type `#PasswordDigest` with a 16-byte random `wsse:Nonce` and
    `wsu:Created` (UTC, milliseconds).
  - The `wsse:Security` header carries `soap:mustUnderstand="1"`.
  - The password is put in the envelope by the kernel, so it is not a secret in a body template (0017 §5 still
    refuses `{auth.<secret>}` in `body`, `header`, `action`, `namespaces` and `username`). An action with
    `security` carries a secret: https and a declared host apply (0017 §5). Rendered bodies are never stored.
  - Timestamps (`wsu:Timestamp`), X.509 tokens, XML signatures and encryption are out of scope.

### 4. GraphQL
```yaml
- name: list_orders
  request:
    method: POST
    url: https://{auth.shop_domain}/admin/api/2026-10/graphql.json
    headers: {X-Shopify-Access-Token: '{auth.access_token}'}
    graphql:
      query: >-
        query ListOrders($first: Int!, $after: String) { orders(first: $first, after: $after) {
        nodes {id name updatedAt} pageInfo {hasNextPage endCursor} } }
      variables: {first: '{input.first}', after: '{input.after}'}
      operation_name: ListOrders           # optional
  output:
    orders: data.orders.nodes
    end_cursor: "data.orders.pageInfo.hasNextPage ? data.orders.pageInfo.endCursor : null"
  retry: {max: 3, backoff: exponential, on: [429, 502, 503], codes: [THROTTLED]}
triggers:
  - {name: order_changed, via: poll, action: list_orders, input: {first: '50', after: page}, next: end_cursor,
     for_each: 'orders[]', emit: {order_ref: item.id, updated_at: item.updatedAt}}
```
- The kernel sends `{"query", "variables", "operationName"}` as JSON (`operationName` only when set), with
  `Accept: application/graphql-response+json, application/json` unless the action declares `Accept`.
- **The query is sent as written.** Nothing in it is filled: braces are GraphQL. Values go in `variables`, a map
  rendered like a JSON body (a placeholder without a value drops its key, so GraphQL reads the variable as absent; a
  value that is exactly one placeholder keeps its type). A `{input.x}`, `{auth.x}` or `{settings.x}` in the query is
  `graphql_invalid`, and so is a `subscription`.
- With `graphql`, `request.body` and `request.encoding` are not allowed and the method is POST (`graphql_invalid`).
- **Errors.** A JSON answer with a non-empty `errors` fails the call with `graphql_error: <first message> [<code>]
  (+<n> more)` (scrubbed), at any 2xx status. With `partial: allow` under `graphql`, an answer that also has `data`
  (not null) is kept instead, and `output:` reads `errors` next to `data`. The call is retried, within `retry.max`,
  only when an error's `extensions.code` is in `retry.codes` (Shopify `THROTTLED`); otherwise it is not retried. A
  2xx answer that is not a JSON object with `data` or `errors` is `graphql_error` too. A non-2xx answer is handled as
  today (`retry.on`).
- **Pages.** A poll's `next:` over a GraphQL action is always a page value bound as `page` for `input:`: never read
  as a URL or path, never turned into a number (a cursor such as `/xyz=` or `12` stays text).
- **Reads and writes.** For 0033 §4 a GraphQL action is a read only when every top-level operation of its document is
  clearly a `query` (named, or the `{...}` shorthand; fragments may sit beside them). A mutation, a subscription, or
  anything the scanner cannot read with certainty (an unterminated string, unbalanced brackets, a type definition,
  an empty document) is a write: the scanner fails closed. Comments end at LF or CR, as GraphQL's line terminators
  do, so `# list\rmutation {...}` is a mutation. A SOAP action is always a write.
- Persisted queries, batching, subscriptions and the multipart upload spec are out of scope.

### 5. `retry.codes`
`retry.codes: [<text>...]` lists vendor error codes that are retried: a GraphQL error's `extensions.code`, a SOAP
fault code's local name or subcode. It sits next to `retry.on` (HTTP statuses) and `retry.max`.

### 6. SFTP
A connector that exchanges files over SFTP declares the server once, in a top-level `sftp:` block, and its actions say
`sftp: put | get | list | move | delete` instead of `request:` (the pattern of 0068's `mail:`).
```yaml
auth:
  type: basic
  fields:
    - {name: host}
    - {name: port, required: false}
    - {name: username}
    - {name: private_key, secret: true}     # or a password
    - {name: host_key, label: {id: Sidik jari kunci server}}
sftp:
  host: '{auth.host}'
  port: '{auth.port}'                         # 22 when empty
  username: '{auth.username}'
  private_key: '{auth.private_key}'           # or password: '{auth.password}'
  host_key: '{auth.host_key}'                 # required: SHA256:... or "ssh-ed25519 AAAA..."
  root: /h2h                                  # optional: every path is inside it
actions:
  - {name: send_payment_file, sftp: put, input: [{name: path, required: true}, {name: file}], retry: {max: 3}}
  - {name: list_statements, sftp: list, input: [{name: dir}, {name: pattern}, {name: cursor}]}
  - {name: get_statement, sftp: get, input: [{name: path, required: true}, {name: as}]}
  - {name: archive_statement, sftp: move, input: [{name: from, required: true}, {name: to, required: true}]}
triggers:
  - {name: statement_arrived, via: poll, every: 5m, action: list_statements,
     input: {dir: "'outbox'", pattern: "'*.csv'", cursor: cursor}, cursor: cursor,
     for_each: 'files[]', emit: {path: item.path, size: item.size, modified: item.modified}}
```
Every value of `sftp:` is a template over `{auth.x}` and `{settings.x}`, or a literal.

**Operations** (the inputs a flow may pass; the action's `input:` declares them and their defaults, as for mail):

| op | inputs | answer |
| --- | --- | --- |
| `put` | `path` (required); `file` (an attachment id of the org or `{id}`, 0083 §7) or `text`, exactly one; `overwrite` (false); `atomic` (true) | `{path, size, sha256, already}` |
| `get` | `path` (required); `as`: `attachment` (default) or `text` | `{path, name, size, modified}` with `attachment: {id, filename, content_type, size, sha256, url}` or `text` |
| `list` | `dir` (`.`), `pattern` (a glob over the name), `cursor`, `limit` (1–100, default 100), `baseline` (false), `min_age` (seconds, 0) | `{files: [{name, path, size, modified}], cursor, baseline}` |
| `move` | `from`, `to` (required; a `to` ending in `/` keeps the name) | `{from, to, already}` |
| `delete` | `path` (required) | `{path, already}` |

- **put** writes to `.<name>.<8 hex>.part` in the target folder and renames it into place (`atomic: false` writes
  the target directly, for drop boxes that refuse renames). Without `overwrite` an existing target fails with
  `sftp_exists`, except when it has the same size and SHA-256 as the file being sent (a retry after a lost answer):
  then the answer says `already: true`. With `overwrite` the kernel uses `posix-rename@openssh.com` when the server
  offers it, else removes the target first. At most 50 MB from a file, 1 MiB of text.
- **get** stores the file as an attachment of model `_connector` (0068 §2), record `<connector>/<32 hex of
  sha256(path)>`, reused when the same file is fetched again; `as: text` gives the content as UTF-8 text (at most
  1 MiB; other bytes are `sftp_input`). At most 50 MB (`sftp_too_large`). Files off on the site is `sftp_input`.
- **list** reads regular files only (no folders or links), oldest `modified` first then by name, and gives the ones
  not in the cursor, at most `limit` per call; the rest come on the next poll. The cursor is `sftp:` and the sorted
  12-hex SHA-256 prefixes of `name|size|modified` of the files seen that are still there, so a file replaced with new
  content is new again. With `baseline: true` and no cursor the first poll records what is there and gives nothing.
  `min_age` skips files modified less than that many seconds ago (a vendor still writing). A folder with more than
  5,000 entries, or whose listing is over 8 MiB, is `sftp_too_large`: the listing is read as it streams and cut
  off there, never read to the end. Move processed files away (`move` after `get`).
- **move** fails when `to` exists (`sftp_exists`); when `from` is gone and `to` exists the answer is
  `already: true` (a retry). **delete** removes one file; a missing file answers `already: true`.

**Paths.** An input path is relative to `root` (the login folder when `root` is empty): 1–1024 bytes of text, no
control character (C0, DEL, C1) or bidi control (U+200E/F, U+202A–U+202E, U+2066–U+2069, U+061C), no `\`, not starting with `/`, no `..` segment; `.` only as a `list` folder. Anything else
is `sftp_path` (not retried). `root` comes from the connector, may be absolute, and may not hold `..`. The account's
chroot on the server is the real fence: the kernel cannot see the server's links. An attachment's file name is the
remote base name made safe (`files.SafeFilename`).

**Connection.**
- One SSH connection per call: TCP through the egress policy (0017 §5; a company connector always as `public`),
  30 s to connect, 30 s for the handshake, 5 minutes for the whole call (then it is closed and retried).
- Only the `sftp` subsystem is opened. The kernel never asks for a shell, exec, agent or port forwarding, and refuses
  channels the server opens.
- **Host key pinning is required.** `host_key` renders to one or more entries separated by commas or new lines:
  `SHA256:<base64>` fingerprints (as `ssh-keygen -lf` prints) or public key lines `<type> <base64> [comment]` (as
  `ssh-keyscan` prints). A key the server offers that matches none is `sftp_host_key` (not retried); the message
  names the type and fingerprint the server offered, so the owner can compare it with the one the provider publishes.
  There is no trust on first use. When public key lines are pinned, only their key types are negotiated. An MD5
  fingerprint or another form is `sftp_config`; an empty `host_key` from an unset auth field is
  `connector_needs_auth`.
- **Credentials.** Exactly one of `password` and `private_key`, each exactly `{auth.<secret field>}`; `passphrase`
  (same form) only with `private_key`. Keys are PEM (OpenSSH, PKCS#1, PKCS#8, SEC1): Ed25519, ECDSA, RSA of 2048
  bits or more. A key that does not parse is `sftp_config`. A refused login is `connector_needs_auth` with
  `sftp_auth` in the message, never retried (repeated wrong logins lock bank accounts): x/crypto gives no error type
  for it, so once the pinned host key was accepted, any failure of the handshake counts as the login.
  Keyboard-interactive is answered only when every prompt asks for a password with echo off; another prompt (a
  one-time code) is refused and never gets the password. A secret
  field anywhere else in `sftp:` is `secret_misplaced`.
- `hosts:` is optional, as for mail: when it is declared (a company connector must, 0033 §2) the rendered `host` must
  be in it, else `secret_host_refused`.

**Errors and retries.** `connector_needs_auth` (also a refused login), `sftp_config`, `sftp_host_key`, `sftp_path`,
`sftp_input`, `sftp_not_found`, `sftp_exists`, `sftp_permission`, `sftp_too_large`, `egress_refused` and
`secret_host_refused` are not retried. Network errors, timeouts and other server failures are `call_failed`,
retried by `retry:`. `put`, `move` and `delete` answer `already: true` on a retry that finds the work done, so a job
replayed after a lost answer succeeds instead of dead-lettering.

**Audit and secrets.** `connector.call` records `{action, op, path, size, files, cursor_moved}`, never file contents.
Errors are scrubbed (a server that echoes the password leaves `[redacted:password]`); a private key is never in a
message. For 0033 §4 `put`, `move` and `delete` are writes, `get` and `list` reads. The ruang coba (0052) sends
nothing: calls are simulated.

### 7. Validator (Go and `tools/rangka_validate.py`, identical reports)
- Schema 0.5: action `response` (text or `{format, lists}`); `request.soap`; `request.graphql`; `retry.codes`;
  top-level `sftp`; action `sftp` (`put | get | list | move | delete`); an action has exactly one of `request`,
  `mail`, `sftp`.
- `response_format` (error): `response` on a mail or sftp action; `lists` with `json`; a `lists` entry that is not a
  dotted path of names; `response` other than `soap` with `request.soap`.
- `soap_invalid` (error): a method other than POST; `body` or `encoding` next to `soap`; a version other than
  `1.1` and `1.2`; a reserved or malformed namespace prefix, or a namespace URI with a placeholder; an `action` with
  a placeholder other than `{settings.x}` or a `"`; `security.password` not exactly `{auth.<secret field>}`; a
  `password_type` other than `text` and `digest`.
- `graphql_invalid` (error): a method other than POST; `body` or `encoding` next to `graphql`; an empty or missing
  `query`; a placeholder in `query`; a `subscription`; `variables` that is not a map; `partial` other than `allow` and
  `fail`.
- `secret_misplaced` (error, 0017 §5): a secret field in `soap.body`, `header`, `action`, `namespaces` or
  `security.username`, in `graphql.query` or `variables`, or in `sftp:` outside `password`, `private_key` and
  `passphrase`.
- `sftp_missing` (error): an sftp action in a connector without `sftp:`.
- `sftp_auth` (error): neither or both of `password` and `private_key`; one of them, or `passphrase`, not exactly
  `{auth.<secret field>}`; `passphrase` without `private_key`.
- `sftp_host_key` (error): no `host_key`; a literal entry that is neither `SHA256:<43 base64 characters>` nor a
  public key line of a known type.
- `sftp_root` (error): a `..` segment in `sftp.root`.

### 8. Merging with 0083 and 0087
Merge order: 0083 (`feat/connector-request-bodies`), 0087 (`feat/connector-small-gaps`), then this branch, rebased.
- `Rendered.ContentType` exists on both branches with the same meaning; keep 0083's field and its `send()`. SOAP sets
  `BodyBytes` and `ContentType`, GraphQL leaves the body to the JSON encoder, so both go through `send()` unchanged.
  Both set `Accept` only when the action does not.
- 0083's `xmlText` and this branch's `xmlEscape` are the same escaper; keep one. 0083's `ErrRequestBody` replaces
  this branch's `errSOAPBody` (both report `request_body`).
- The validators here test the presence of `encoding`, so `soap_invalid` and `graphql_invalid` hold before and
  after 0083.
- 0087's `http` in `output:` reaches XML and SOAP answers too: `mapOutput` gets the answer's headers there.
  `{request.body}` (0087 §3) is the envelope text for SOAP and the JSON text for GraphQL.
- Schema: the new keys sit beside 0083's (`encoding`, `arrays`, `json_fields`) and 0087's (`sign`, `auth.basic`).

## Out of scope (follow-ups)
- Inbound XML and SOAP webhooks (Salesforce Outbound Messages and their SOAP `Ack`; SiteMinder reservation push):
  a separate inbound contract, with 0083's inbound forms.
- WSDL import, MTOM attachments, WS-Security timestamps, signatures and encryption; XML Schema validation.
- PGP encryption and signing of files (common on bank host-to-host links), EDI (X12, EDIFACT) and MT940 parsing
  into fields, FTP, FTPS and SCP, creating folders, recursive listings, SFTP push notifications.
- Trust on first use for SFTP host keys.
- GraphQL persisted queries, subscriptions, batching and uploads.

## Build order
1. Contract (this file).
2. Kernel: the XML reader with tests (mapping, `lists`, namespaces, `xsi:nil`, DOCTYPE, entity and size refusals);
   SOAP envelope and WS-Security with golden tests and fault mapping; GraphQL with an httptest vendor (errors,
   partial, `retry.codes`, a poll over `endCursor`); SFTP against an in-process SSH/SFTP server (host key mismatch,
   wrong password, put, get, list with cursor, move, delete, traversal refused, retries finding the work done).
3. Schema 0.5 and both validators (`make compare-python`), the connector skill and the website.
4. rangka-connectors: azure_blob (List Blobs), sap_s4hana (journal entry post, after the per-tenant host), siteminder
   (pmsXchange), shopify (queries without the brace workaround, `THROTTLED` retried), jobstreet and sirclo (GraphQL),
   and SFTP bank and tax links once a provider's file spec is in hand.
