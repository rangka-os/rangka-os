# 0083: Connector request bodies: form, multipart, raw and XML

Status: proposed (28 Nov 2026) · Owner: rangka-os (kernel, schema, validators) · Affects: rangka-connectors ·
Builds on: 0002 (connector runtime, canonical-line signatures), 0011 (attachments), 0017 (connector secrets), 0068 (mail
attachments)

## Context
- The kernel JSON-marshals every non-GET body and always sends `Content-Type: application/json`.
- Many vendors take something else, so their actions sit under `experimental.actions` in rangka-connectors:
  - **`application/x-www-form-urlencoded`**: Stripe (bracket keys `metadata[external_id]`, `items[0][price]`),
    Twilio (repeated `MediaUrl`), Vonage, Mailgun, Gupshup, Fonnte, Espay, Kirim.Email (`fields[name]`).
  - **`multipart/form-data` with files**: VIDA document upload, Box upload (an `attributes` JSON part before the
    `file` part), Mailgun attachments, Talenta live attendance (a selfie), Fonnte media.
  - **A raw body** (the file bytes, the file's own Content-Type): Google Cloud Storage `uploadType=media`, Google
    Drive `uploadType=media`, Dropbox `files/upload` (its arguments as JSON in the `Dropbox-API-Arg` header).
  - **XML**: some bank and government APIs.
- File bytes already live in the kernel: attachments (0011) of records, and the files a mail connector receives
  (0068 §2, model `_connector`). A mail `send` already attaches them by id.
- A signed request (`auth.sign`, 0002) hashes the body bytes as sent, so whatever the encoding, the digest must be
  over the exact bytes on the wire.

## Decision

### 1. `request.encoding`
```yaml
request:
  method: POST
  url: https://api.stripe.com/v1/payment_intents
  encoding: form          # json (default) | form | multipart | raw | xml
  arrays: indexed         # form and multipart: indexed (default) | brackets | repeat
  json_fields: [attributes]   # form and multipart: top-level body keys sent as one JSON text
  headers: {Idempotency-Key: '{input.idem_key}'}
  body: {...}
```
- `json` is today's behaviour and the default. The body is sent only when the method is not GET (as today); an
  encoding other than `json` on a GET is a validator error (`request_encoding`).
- The body is rendered with the usual placeholders first (a placeholder without a value drops its key, a value that
  is exactly one placeholder keeps its type), then encoded.

### 2. `form`
- `body` is a map. Its entries become `name=value` pairs:
  - a top-level key is used as written: `metadata[external_id]` and `src.name` stay literal keys;
  - a nested map adds `[key]`: `{metadata: {order_id: A1}}` is `metadata[order_id]=A1`; a nested key (from the
    file or from an input's map) that contains `[` or `]` is refused (`request_body`, not retried), so input cannot
    address another path;
  - a list of scalars follows `arrays`: `indexed` gives `a[0]=x&a[1]=y`, `brackets` gives `a[]=x&a[]=y`, `repeat`
    gives `a=x&a=y` (Twilio `MediaUrl`, Mailgun `to`);
  - a list item that is a map or a list is always indexed: `items[0][price]=p1`;
  - null items of a list are dropped and the rest numbered without gaps (`[a, null, c]` is `a[0]=a&a[1]=c`);
  - a key in `json_fields` is sent as one compact JSON text instead (Gupshup `message`, Twilio `ContentVariables`).
    Its value must be a map, a list or a `type: json` input: a `data` input that already holds JSON text would be
    quoted again (validator `request_encoding`).
- Scalars: a string as it is; `true` / `false`; a whole number in decimal (a whole float such as `2500.0`, which a
  job's JSON input gives, is `2500`); other numbers in the shortest decimal form without an exponent; a time in RFC
  3339 UTC. A null or a
  missing value drops the pair; an empty string stays (`a=`); an empty map or list gives no pair.
- Order is deterministic: map keys sorted (byte order) at every level, list items in order, so the same input always
  gives the same bytes (a signed form signs the same text the vendor reads).
- Names and values are escaped as Go's `url.QueryEscape` (RFC 3986 unreserved characters stay, a space is `+`,
  everything else `%XX`; `[` and `]` are `%5B` `%5D`, which form readers decode).
- `Content-Type: application/x-www-form-urlencoded`.

### 3. `multipart`
- `body` is a map, flattened into part names exactly as a form (§2), `arrays` and `json_fields` included. A
  `json_fields` part carries `Content-Type: application/json` (Box `attributes`, VIDA `envelope_details`); other text
  parts carry no Content-Type.
- **File parts.** An action input with `type: file` holds an attachment of the org: its id (`att_...`), an object
  with `id` (the items of a mail event's `attachments`, 0068), or for multipart a list of these. A body value that is
  exactly `{input.<file input>}` becomes a file part: `Content-Disposition: form-data; name="<name>";
  filename="<attachment filename>"` and `Content-Type: <attachment content type>` (sniffed at upload, 0011; the
  kernel parses and re-formats it, and an unparsable value is `application/octet-stream`, so a bad row cannot add a
  header line). A list
  gives one part per file, named by `arrays` (Mailgun: `arrays: repeat`, `attachment: '{input.files}'`).
- Text parts come first, in flattening order, then the file parts in flattening order (Box reads `attributes`
  before `file`).
- `Content-Type: multipart/form-data; boundary=<random>`; the boundary is chosen once per call.
- `multipart/related` (Google Drive `uploadType=multipart`) is not covered: Drive uploads with `raw` (§4) and a
  JSON PATCH for the metadata.

### 4. `raw`
- `body` is either exactly `{input.<file input>}` (one attachment: its bytes are the body) or a text template (a
  placeholder without a value is empty text). Text placeholders are filled as they are, except when the action
  declares a JSON Content-Type (each value is escaped for the inside of a JSON string) or an XML one (`*/xml`,
  `+xml`: XML-escaped), so input cannot change the document's structure. Prefer `json` or `xml` encoding for those.
- `Content-Type`: the action's `Content-Type` header (it may be a template), else the attachment's content type, else
  `application/octet-stream` for a file and `text/plain; charset=utf-8` for text.
- Dropbox's `Dropbox-API-Arg` uses a map header (§6).

### 5. `xml`
- `body` is a text template; every placeholder value is XML-escaped (`&`, `<`, `>`, `"`, `'`, tab, CR and LF as
  character references), so input cannot break out of an element or attribute; a placeholder without a value is
  empty text. Do not put placeholders inside `<![CDATA[...]]>`: values are escaped there too, so the vendor would
  read `&lt;` literally (safe, but not the text meant).
- In `raw` and `xml` text, a placeholder whose value is a map or a list is refused (`request_body`, not retried):
  text has no shape for it.
- `Content-Type`: the action's `Content-Type` header (SOAP 1.1 `text/xml; charset=utf-8`), else
  `application/xml; charset=utf-8`.
- SOAP itself (envelope helpers, `SOAPAction`, faults, WS-Security) and reading XML answers into fields are left to
  the SOAP task (18.10). Until then a non-JSON answer stays what it is today: the scrubbed text in `response`.

### 6. Headers, Content-Type and Accept
- **Map headers.** A header whose value is a map (or a value that is exactly one placeholder holding a map or a list)
  is sent as compact JSON with every non-ASCII character and DEL (0x7F) escaped as `\uXXXX`, so it is safe in an HTTP header and the
  kernel, not string concatenation, builds the JSON:
  ```yaml
  headers:
    Dropbox-API-Arg: {path: '{input.path}', mode: add, autorename: true, mute: false}
  ```
- **Content-Type** comes from the encoding. An action may declare it only where it adds nothing or is the point:
  - `json`: a JSON media type (`application/json`, `application/*+json`) is sent as declared, else
    `application/json`;
  - `form`, `multipart`: only the encoding's own media type may be declared (the kernel adds the boundary);
  - `raw`, `xml`: any type, as above.
  - A literal Content-Type that contradicts the encoding is validator error `request_content_type` (the experimental
    actions that declare `application/x-www-form-urlencoded` over a JSON body today).
- **Accept** is `application/json` unless the action declares `Accept`. The answer is read as today: JSON when it
  parses, else the scrubbed text in `response`. A binary answer (a signed PDF) is not stored as an attachment yet.

### 7. Files: where the bytes come from
- Only attachments of the call's org, looked up by id in `rk_attachments` (0011) and read from the files store by
  their SHA-256. Never a path, a URL or another org's file.
- **An attachment id is a capability within the org.** The kernel checks the org only, not whether whoever started
  the flow may read the attachment's record (flow steps are not row-scoped, 0010). Ids are 80 random bits, but a flow
  that feeds a file input from something a member controls (an event built from a record field a member can edit,
  a value typed into a manual run, a vendor's event) lets that member send any org attachment whose id they know to
  the vendor. Flows take file ids from the record the flow is about (its own attachments) or from a mail event, never
  from free input. A validator or flow warning for a file input fed from such values is a follow-up: today every
  source is an `event.*` expression, so the validator cannot tell a safe one from an unsafe one.
- An unknown id, a value that is not an id, or a site with files off is `request_file` (not retried). A body the
  kernel will not encode (§2, §5) is `request_body` (not retried).
- At most **50 MB** of file bytes per request (each attachment is already within `files.max_upload_mb`); more is
  `request_file`.
- The bytes are streamed from the store, never held whole in memory; `Content-Length` is exact. A redirect that
  resends the body (307/308) re-opens the files, on the same host only: a file body is never sent on to another
  host, with or without a secret (`request_file`).
- A file that cannot be read while the body is sent (a blob missing after a restore) is `request_file` too, not a
  retried network error.
- File bytes never reach the audit trail, a job, a log or a stored response; the audit keeps the action and status as
  today.

### 8. Signing and secrets
- `auth.sign` (0002, 0077) hashes the exact bytes sent for every encoding: the form text, the whole multipart body
  with its boundaries, the raw file bytes (read once to hash, then streamed again; the blob is content-addressed, so
  the bytes are the same). `{request.digest}` is left out only when there is no body, as today.
- When `{request.body}` lands (0077 follow-up) it is the encoded text for `json`, `form`, `xml` and raw text; a
  body with a file part cannot use it.
- Secrets: unchanged. `{auth.<secret field>}` in a body is `secret_misplaced` under every encoding (0017 §5); a map
  header is a header and may carry one. Rendered bodies are never stored; errors are scrubbed as today.

### Merging with 0077
0077 (`feat/connector-signing`) hashes `out.BodyBytes` for `{request.digest}`, `{request.digest_hex}` and the SigV4
payload hash, and treats `BodyBytes != nil` as "has a body". A multipart or raw-file body is streamed and has no
`BodyBytes`, so after both land it would be signed as an empty payload. Whichever branch merges second:
- routes every body hash through `Rendered.bodySum()` (`bodyDigest()` base64, `bodyDigestHex()` hex) and every
  "has a body" test through `HasBody()`;
- considers `UNSIGNED-PAYLOAD` (or streaming SigV4) for large S3-style uploads instead of reading the file twice;
- adds a test: a SigV4-signed raw file upload whose payload hash equals the hash of the bytes sent (this branch's
  `TestStreamedBodyDigestIsHashOfSentBytes` is the target for the digest itself).

### 9. Validator (Go and Python, identical reports)
- `request_encoding` (error): an encoding other than `json` on a GET; `arrays` or `json_fields` without `form` or
  `multipart`; a `form` or `multipart` body that is not a map; a `raw` or `xml` body that is not text; a `json_fields`
  entry that is not a body key, or whose value is an input of a type other than `json`.
- `request_content_type` (error): a literal Content-Type header that contradicts the encoding (§6). Before this
  contract such a header on a JSON body was silently replaced, so on a company connector (`x_...`) it is a warning
  for one release, then an error; release notes say so.
- `file_input_misplaced` (error): a `{input.<file input>}` placeholder anywhere but a `multipart` body value (top
  level or a top-level list item) or a whole `raw` body: the URL, query, headers, a `json`, `form` or `xml` body, a
  nested map, or inside other text.
- Schema 0.5: `request.encoding`, `request.arrays`, `request.json_fields`; a header value may be a map.

## Out of scope
- Reading form or multipart **webhook** bodies (Twilio, Espay, Mailgun routes, SendGrid Inbound Parse): a separate
  inbound contract.
- `multipart/related`, resumable and chunked uploads (a `Location` response header), GET with a body (Brick).
- Writing a vendor's binary answer to an attachment; base64 of a file inside a JSON body (Evolution API media).
- Rendering a print format to a PDF attachment inside a flow (VIDA): today the PDF must already be an attachment.

## Build order
1. Contract (this file).
2. Kernel: encoders with golden tests (Stripe and Twilio forms), multipart parsed back with `mime/multipart`, a
   streamed raw upload, a signature over a form body.
3. Schema 0.5 and both validators (`make compare-python`), the connector skill and the website.
4. rangka-connectors moves the experimental actions once a release carries this.
