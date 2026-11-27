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
  - a nested map adds `[key]`: `{metadata: {order_id: A1}}` is `metadata[order_id]=A1`;
  - a list of scalars follows `arrays`: `indexed` gives `a[0]=x&a[1]=y`, `brackets` gives `a[]=x&a[]=y`, `repeat`
    gives `a=x&a=y` (Twilio `MediaUrl`, Mailgun `to`);
  - a list item that is a map or a list is always indexed: `items[0][price]=p1`;
  - a key in `json_fields` is sent as one compact JSON text instead (Gupshup `message`, Twilio `ContentVariables`).
- Scalars: a string as it is; `true` / `false`; a whole number in decimal (a whole float such as `2500.0`, which a
  job's JSON input gives, is `2500`); other numbers in the shortest decimal form without an exponent. A null or a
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
  filename="<attachment filename>"` and `Content-Type: <attachment content type>` (sniffed at upload, 0011). A list
  gives one part per file, named by `arrays` (Mailgun: `arrays: repeat`, `attachment: '{input.files}'`).
- Text parts come first, in flattening order, then the file parts in flattening order (Box reads `attributes`
  before `file`).
- `Content-Type: multipart/form-data; boundary=<random>`; the boundary is chosen once per call.
- `multipart/related` (Google Drive `uploadType=multipart`) is not covered: Drive uploads with `raw` (§4) and a
  JSON PATCH for the metadata.

### 4. `raw`
- `body` is either exactly `{input.<file input>}` (one attachment: its bytes are the body) or a text template
  (placeholders filled without escaping, a placeholder without a value is empty text).
- `Content-Type`: the action's `Content-Type` header (it may be a template), else the attachment's content type, else
  `application/octet-stream` for a file and `text/plain; charset=utf-8` for text.
- Dropbox's `Dropbox-API-Arg` uses a map header (§6).

### 5. `xml`
- `body` is a text template; every placeholder value is XML-escaped (`&`, `<`, `>`, `"`, `'`, tab, CR and LF as
  character references), so input cannot break out of an element or attribute; a placeholder without a value is
  empty text.
- `Content-Type`: the action's `Content-Type` header (SOAP 1.1 `text/xml; charset=utf-8`), else
  `application/xml; charset=utf-8`.
- SOAP itself (envelope helpers, `SOAPAction`, faults, WS-Security) and reading XML answers into fields are left to
  the SOAP task (18.10). Until then a non-JSON answer stays what it is today: the scrubbed text in `response`.

### 6. Headers, Content-Type and Accept
- **Map headers.** A header whose value is a map (or a value that is exactly one placeholder holding a map or a list)
  is sent as compact JSON with every non-ASCII character escaped as `\uXXXX`, so it is safe in an HTTP header and the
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
  their SHA-256. Never a path, a URL or another org's file. An attachment id is 80 random bits; a flow that passes an
  id taken from a vendor's event sends that org's file, so flows take ids from their own records or mail events.
- An unknown id, a value that is not an id, or a site with files off is `request_file` (not retried).
- At most **50 MB** of file bytes per request (each attachment is already within `files.max_upload_mb`); more is
  `request_file`.
- The bytes are streamed from the store, never held whole in memory; `Content-Length` is exact. A redirect that
  resends the body (307/308) re-opens the files.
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

### 9. Validator (Go and Python, identical reports)
- `request_encoding` (error): an encoding other than `json` on a GET; `arrays` or `json_fields` without `form` or
  `multipart`; a `form` or `multipart` body that is not a map; a `raw` or `xml` body that is not text; a `json_fields`
  entry that is not a body key.
- `request_content_type` (error): a literal Content-Type header that contradicts the encoding (§6).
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
