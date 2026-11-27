# Connectors

Plug-and-play integrations with outside services, each declared in one `connector.rk`: authentication, triggers
(webhooks, polling), actions, field mapping, retries and idempotency. Deterministic — no LLM in the data path.
Repository: [rangka-os/rangka-connectors](https://github.com/rangka-os/rangka-connectors).
Reference: [connector.rk](/reference/schema/connector).

| Connector | Triggers | Actions | Status |
| --- | --- | --- | --- |
| WhatsApp Business (Meta Cloud API) | `message_received` (signature checked) | `send_template` | Spec; runtime not built |

Planned: QRIS (Xendit, Midtrans), bank statements, e-Faktur / Coretax, Tokopedia, Shopee, TikTok Shop, GoFood /
GrabFood, Accurate / Jurnal import.

Apps use connectors from flows (`on: whatsapp_business.message_received`, `call:` steps). Secrets come from `${ENV}`
values in the site, never from the connector file.

## Request bodies

An action sends JSON unless its `request.encoding` says otherwise ([contract 0083](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0083-connector-request-bodies.md)).
The kernel sets `Content-Type` from the encoding, and a signed request (`auth.sign`) hashes the exact bytes sent.

| `encoding` | Sent as | Body |
| --- | --- | --- |
| `json` (default) | `application/json` | any value |
| `form` | `application/x-www-form-urlencoded` | a map; nested maps as `a[b]`, lists by `arrays` (`indexed`, `brackets`, `repeat`), `json_fields` as JSON text |
| `multipart` | `multipart/form-data` | the same map; a `type: file` input (an attachment id) becomes a file part |
| `raw` | the file's own type, or the action's `Content-Type` | `'{input.file}'`, or a text template |
| `xml` | `application/xml`, or the action's `Content-Type` | a text template, every value XML-escaped |

```yaml
- name: create_payment_intent
  request:
    method: POST
    url: https://api.stripe.com/v1/payment_intents
    encoding: form
    body:
      amount: '{input.amount}'
      currency: '{input.currency}'
      metadata: {external_id: '{input.external_id}'}   # metadata[external_id]=...
- name: upload
  request:
    method: POST
    url: https://content.dropboxapi.com/2/files/upload
    encoding: raw
    headers:
      Dropbox-API-Arg: {path: '{input.path}', mode: add}  # sent as JSON
    body: '{input.file}'
  input:
    - {name: file, type: file, required: true}
    - {name: path, type: data, required: true}
```

Files come only from the org's attachments, at most 50 MB per request, streamed. Validator codes:
`request_encoding`, `request_content_type`, `file_input_misplaced`.
