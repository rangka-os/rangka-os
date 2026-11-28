# 0095: Connector EDI: EDIFACT and X12 messages as a payload format

Status: proposed (28 Nov 2026) · Owner: rangka-os (kernel, schema, validators) · Affects: rangka-connectors,
rangka-apps (flows and mappings that read EDI events) · Builds on: 0002 (connector runtime, webhooks, polls), 0017
(secrets, the 1 MB hook body), 0081 (field mappings), 0083 (raw request bodies), 0086 (webhook bodies), 0093 (SFTP,
response formats)

## Context
- Modern retail chains, distributors, 3PLs and forwarders exchange orders, dispatch advices and invoices as EDI:
  UN/EDIFACT (`ORDERS`, `ORDRSP`, `DESADV`, `INVOIC`, often in the GS1 EANCOM subset) or ANSI ASC X12 (`850`, `855`,
  `856`, `810`). The files travel over SFTP (0093), AS2, a VAN, or an HTTPS POST of the raw text.
- Indonesian customs (CEISA 4.0) does not use EDIFACT on its host-to-host API: it takes JSON documents over HTTPS
  (rangka-connectors `ceisa/README.md`). The older CEISA PIB/PEB EDI flat files are not covered here.
- The formats are small and stable: a few separators, a release (escape) character in EDIFACT, fixed-width ISA in
  X12, and control envelopes with counts. A third-party library is not needed; one that is wrong about a count or an
  escape silently corrupts a trading partner's order.
- No transport is new here. EDI is a **payload format** that the existing transports carry: a webhook body, an SFTP
  file, an HTTP request or answer. Mapping a message to records stays with flows and 0081 mappings.

## Decision

### 1. One tree for both standards
The kernel parses an interchange into a generic tree (a map, so CEL and `emit:` read it like JSON):

```yaml
standard: edifact                     # edifact | x12
syntax: {charset: UNOC, version: '3'} # EDIFACT: UNB S001; X12: {charset: '', version: '00401'} (ISA12)
separators: {component: ':', element: '+', decimal: '.', release: '?', repetition: '', segment: "'", una: true, suffix: "\n"}
interchange:
  segment: {tag: UNB, elements: [[UNOC, '3'], ['8712423020597', '14'], ...]}   # the header as sent
  sender: '8712423020597'
  sender_qualifier: '14'
  receiver: '8713386784113'
  receiver_qualifier: '14'
  date: '160704'
  time: '0511'
  control: '2050194'
  test: false
groups: []                            # UNG/UNE (EDIFACT, optional) or GS/GE (X12): {segment, type, sender, receiver, date, time, control, version}
messages:
  - group: null                       # index into groups (always set for X12)
    segment: {tag: UNH, elements: ['1', [ORDERS, D, 96A, UN, EAN008]]}
    type: ORDERS                      # UNH S009 0065 / ST01
    version: 'D:96A:UN:EAN008'        # the rest of S009 joined with ':' / X12: ST03 (empty when not sent)
    ref: '1'                          # UNH 0062 / ST02
    segments:                         # the body: no UNH/UNT, ST/SE
      - {tag: BGM, elements: ['220', '2050194', '9']}
      - {tag: DTM, elements: [['137', '20160704', '102']]}
```

- A **segment** is `{tag, elements}`. An element is a text (one component), a list of texts (a composite: its
  components), or `{repeats: [<element>, ...]}` when the repetition separator splits it (X12 ISA11, EDIFACT syntax
  version 4). An empty element is `''`. Values are text exactly as sent with the release characters removed; nothing
  is trimmed, converted or dropped, so the tree renders back to the same bytes.
- Positions follow the standards: element 1 is the first after the tag (`BGM01`, `BEG03`), component 1 the first of a
  composite.
- Envelope segments (UNA, UNB/UNZ, UNG/UNE, UNH/UNT, ISA/IEA, GS/GE, ST/SE) are not in `segments`: their values are
  in `interchange`, `groups` and each message, the header as sent in `segment`.

### 2. Parsing (`kernel/internal/edi`)
**EDIFACT.** An optional `UNA` gives the six service characters (component, element, decimal mark, release,
repetition or space, terminator); without it the defaults are `: + . ? <space> '`, with repetition `*` when UNB says
syntax version 4. The release character makes the next character literal; a release at the very end is
`edi_syntax`. Whitespace (CR, LF) right after a terminator is the line suffix and is kept in `separators.suffix`
(first one seen). `UNB` must come first, `UNZ` last; `UNH`...`UNT` frame each message, optionally inside
`UNG`...`UNE`. Service characters must be six different characters, none a letter, digit or space (except the
repetition position); the decimal mark is `.` or `,`.

**Character sets** (UNB S001 0001). `UNOA` (level A: `A-Z 0-9 space . , - ( ) / = ' + : ? ! " % & * ; < >`) and
`UNOB` (level B: level A plus `a-z`) are checked character by character, strictly: lower case under `UNOA`, which
some real traffic sends, is refused; `UNOC`...`UNOK` and `UNOL` are ISO 8859-1, -2, -5, -7, -3, -4, -6, -8, -9, -15,
decoded to UTF-8; `UNOW` and `UNOY` are UTF-8 and must be valid; the IATA identifiers `IATA` and `IATB` (the example
below) carry levels A and B. `UNOX` (ISO 2022 code extension) and any other identifier (a typo such as `UNOZ`) are
refused rather than guessed. A character outside the set is `edi_charset`. Control characters (below 0x20, and 0x7F) are refused everywhere except CR/LF after a terminator.

**X12.** The interchange starts with `ISA`, which is fixed width (106 characters): the element separator is the
character after `ISA`, the component separator is ISA16 (position 105), the segment terminator the character after
it, and the repetition separator ISA11 when ISA12 is `00402` or later (before that ISA11 is the standards id `U`).
Every ISA element must have its fixed width (`edi_syntax` names the element). X12 has no release character: data
cannot contain a delimiter.

**Envelope checks** (`edi_envelope`): every trailer is present and its control reference equals its header's
(UNT/UNH, UNE/UNG, UNZ/UNB, SE/ST, GE/GS, IEA/ISA); UNT and SE count the segments of their message including header
and trailer; UNE and GE count their messages; UNZ counts messages (or groups when UNG is used) and IEA counts groups.
Nothing may follow the last trailer except line breaks: one interchange per text (a file holding several is
refused, a follow-up). The envelope's mandatory values must be present: UNB syntax identifier and version, sender,
recipient, date, time and control reference; UNH reference and type; ISA06/ISA08, ISA09, ISA10 and ISA13 as digits
where the standard says so; GS01, GS04-GS06, GS08; ST01 and ST02. A separator inside an ISA value is refused.

**Limits** (`edi_limit`): 8 MiB of input for a file (`edi.DefaultLimits`), 1 MiB for a webhook body and for
`edi_parse` (`edi.TextLimits`, the hook body limit of 0017 §7 and the text-argument limit of 0087), 100,000
segments, 10,000 messages, 64 KiB per segment, 512 elements per segment, 2,048 values (components) per segment, 99
components per element, 99 repetitions; per interchange at most 200,000 elements and 400,000 values. Every limit is
checked while tokenizing, before the value is kept, so the tree's memory is bounded whatever its shape (a file of
segments holding hundreds of empty elements stops at the totals). The tree's depth is fixed by its shape. Parsing is
one pass over the bytes, linear in the input. Render (and the CEL map form it reads) refuses a tree over the same
limits, so whatever it writes reads back.

**Errors** carry a code, the 1-based segment number, its tag and the byte offset: `edi_syntax: segment 7 (DTM) at
byte 214: release character at the end of the input`. They never echo more than the tag of the input.

### 3. Rendering
`Render(tree)` writes the tree back:
- Header segments come from `segment` when present (the values as received), with the convenience fields written
  over their positions when set (`control`, `ref`, `sender`, `receiver`, `date`, `time`, `type`, `version`, `test`);
  without `segment` they are built from the fields alone.
- Trailers are always computed: UNT/SE counts and references, UNE/GE message counts, UNZ/IEA counts. Counts in the
  tree are never trusted.
- EDIFACT values are escaped with the release character (every service character and the release itself). An X12
  value holding a delimiter, a control character, or a character outside the declared EDIFACT set is `edi_render`.
- `UNA` is written when the tree says `una: true` or the separators are not the defaults. ISA fields are padded to
  their widths (ISA13 with zeros); a value too long for its width is `edi_render`.
- Control references are **not invented**: `interchange.control` is required (`edi_render`), message references
  default to `1, 2, ...` (EDIFACT) and `0001, 0002, ...` (X12), group controls to `1, 2, ...`. A partner-unique
  counter is the flow's job (a number scheme, 0009). A missing date or time takes the render clock (CEL: `now()` in
  the site's zone), so the output is deterministic for a given clock.
- X12 without groups gets one GS whose functional id comes from the first message type (`850 PO`, `855 PR`,
  `856 SH`, `810 IN`, `997 FA`, `846 IB`, `940 OW`, `945 SW`, `820 RA`, `204 SM`, `214 QM`; another type is
  `edi_render` unless the group is given).
- A header's composites stay component lists: `version` (UNH S009 after the type, UNG S008) is written over the
  header only when it differs from the header's own components, so an escaped `:` inside a component is kept as a
  character. A tree built without a header segment splits `version` on `:`; a component holding a literal `:` needs
  the header `segment`.
- A message without a type is `edi_render`, whatever else it holds.
- Rendering a parsed tree gives the input bytes back when its counts were right and its line breaks are the same
  after every segment (tested on every sample). A release character before a character that needs none is dropped.
  The fuzz test checks that whatever Parse accepts renders and parses back to the same tree.
- Separators must be printable ASCII marks (not letters, digits or spaces); a line break as the X12 segment
  terminator is not supported.

### 4. CEL helpers
Six functions, in every CEL scope of connectors and flows (`emit:`, `output:`, flow steps, mappings):

| Function | Gives |
| --- | --- |
| `edi_parse(text)` | the tree (§1) of a text interchange, or an error (§2) |
| `edi_render(tree)` | the interchange as text (§3); the tree may be built in CEL |
| `edi_segments(msg_or_list, 'TAG')` | the segments with that tag, in order (a message, a list of segments, or a loop) |
| `edi_loops(msg, 'TAG')` / `edi_loops(msg, 'TAG', ['STOP', ...])` | the body cut into lists of segments, each starting at a `TAG` segment and running to the next one or to a stop tag: line items (`LIN` until `UNS`, `PO1` until `CTT`). Default stops: `UNS`, `CNT` (EDIFACT) and `CTT` (X12) |
| `edi_value(segment, e)` / `edi_value(segment, e, c)` / `edi_value(segment, e, c, r)` | element `e`, component `c` (1), repetition `r` (1), 1-based; null when absent or empty |
| `edi_ack(tree, control)` | the acknowledgement tree, sender and receiver swapped: `CONTRL` (UCI accepted `7`, one UCM per message) or `997` (AK1, AK2/AK5 `A` per transaction, AK9 `A` with counts) under interchange control `control` |

```yaml
# an ORDERS message to an order event
emit:
  order_ref: edi_value(edi_segments(item, 'BGM')[0], 2)
  ordered_on: edi_segments(item, 'DTM').filter(s, edi_value(s, 1, 1) == '137').map(s, edi_value(s, 1, 2))[0]
  buyer_gln: edi_segments(item, 'NAD').filter(s, edi_value(s, 1) == 'BY').map(s, edi_value(s, 2, 1))[0]
  lines: >-
    edi_loops(item, 'LIN').map(l, {'gtin': edi_value(edi_segments(l, 'LIN')[0], 3, 1),
      'qty': double(edi_value(edi_segments(l, 'QTY')[0], 1, 2))})
```

Acknowledgements are **positive only**: a message that does not parse is refused (400 on a webhook, a failed step in
a flow), so a CONTRL/997 with rejections is a follow-up. The ack is rendered and sent like any outbound message (§5).

The helpers are pure. A model's field or rule may not call them (`flow_only_function`): devices compute model
expressions offline with `engine.js`, which does not carry EDI.

**Client filters and budgets.** A records list filter (`?filter=`, engine `matching`) is written by the client and
runs on every row; the kernel refuses any `edi_*` call there (400 `filter: edi_parse() is not available in a list
filter`), as 0087 does for `split()`. The helpers stay in connectors and flows, whose expressions come from reviewed
files. When the CEL evaluation budget of 0088 lands, whichever branch merges second makes the helpers charge it:
`edi_parse` costs its input size / 64 plus one step per element of the tree it builds, `edi_render` its output size
/ 64, the query helpers one step per segment they walk; the list-filter refusal stays until a budgeted filter has
been measured on a 1 MiB interchange. A 0081 mapping preview evaluates the mapping's own reviewed expressions, so
the helpers are allowed there and charged by the same budget. A helper never panics: the shapes that did are render
errors, and the helper boundary recovers any other as an evaluation error.

### 5. How EDI enters and leaves
**Built now:**
- **Webhook raw body.** `body: edi` on a webhook trigger parses the raw body (§2) after `verify:` passed (signatures
  are over the raw bytes, as always). A body that does not parse is 400 with the error (code, segment, offset); the
  body itself is not echoed. `emit` and `for_each` see the tree: `for_each: 'messages[]'` gives one event per
  message (`item`), and `interchange`, `groups`, `standard` are visible beside it. The usual dedupe of the emitted
  event (0002) drops a resent message.
- **Flows.** `edi_parse` and `edi_render` work on any text a flow holds.

**With the other transport contracts** (each lands in the later merge, same codes):
- **0086 webhook bodies.** `body:` becomes `json | form | text | none | edi`; `edi` keeps the meaning above. `{body.raw}`
  signs the bytes; `{body.<path>}` is refused with `body: edi` (`verify_message`), as for `text`.
- **0093 SFTP.** `get` takes `as: edi`: the file's bytes are parsed with the charset of its own UNB (so ISO 8859
  files work, which `as: text` refuses as not UTF-8) and the answer is `{path, name, size, modified, edi: <tree>}`;
  a file that does not parse is `sftp_input` with the EDI error. A poll lists the folder (`pattern: '*.edi'`), a
  flow gets each file `as: edi`, iterates `edi.messages`, then `move`s the file to `done/`. `put` takes `edi:` (a
  tree) instead of `text`/`file`: rendered (§3) and encoded to the UNB charset.
- **0093 response formats.** `response: edi` reads an HTTP answer as an interchange (`response` is the tree); one
  that does not parse is `response_edi`, not retried.
- **0083 request bodies.** `request.encoding: edi` takes a `body` that is exactly one placeholder holding a tree
  (`'{input.interchange}'`), rendered and encoded; `Content-Type` defaults to `application/EDIFACT` or
  `application/EDI-X12` (RFC 1767).
- **0081 mappings.** A mapping's source is the trigger's emitted fields, so an EDI trigger maps like any other: the
  header fields (`order_ref`, `buyer_gln`, dates) go through a mapping; the lines (`event.lines`) are created by a
  flow `for_each` until 0081 covers child rows.

### 6. Validator (Go and `tools/rangka_validate.py`, identical reports)
- Schema 0.5: trigger `body` (`json | edi`).
- `trigger_body` (error): `body` on a poll trigger; `body: edi` with `verify.signature.field` (a value inside the
  body can be read only from JSON).
- `flow_only_function` (error, existing code): an `edi_*` function in a model field's `default`, `compute` or
  `depends_on`, or a model rule.
- `unknown_function` knows the six helpers.

## Samples used by the tests (`kernel/internal/edi/testdata`)
- `wikipedia_paores.edi`: the IATA PAORES example of the Wikipedia "EDIFACT" article (https://en.wikipedia.org/wiki/EDIFACT).
- `bol_orders.edi`: EANCOM D.96A ORDERS from the bol.com supplier guide "ORDERS Edifact bol.com V4.0", example message
  (https://leveranciers.bol.com/content/uploads/2023/03/ORDERS-Edifact-bol.com-V4.0.pdf).
- `kion_orders_latin1.edi`: ORDERS D.96A from the KION "EDI Guideline EDIFACT ORDERS D.96A CM V1.08", page 4
  (https://www.linde-mh.com/media/Global-Content/08_Downloads/EDI/KION-EDI-Guideline-EDIFACT-ORDERS-D.96A-CM-V1.08.pdf),
  stored in ISO 8859-1 (UNOC) with its printed line wraps joined, the terminator its `RFF+ACF` line lacks added, and
  UNT corrected from 41 to the 43 segments the example holds.
- `orderful_850.edi`, `orderful_810.edi`, `orderful_856.edi`: the X12 4010 850, 4010 810 and 5010 856 examples of the
  Orderful API reference (https://docs.orderful.com/v3.0/reference/purchase-order-850, `invoice-810`,
  `ship-noticemanifest-856`). As published, the 850's GE02 (`1234321`) differs from its GS06 (`123432`) and the
  810's `ITD` segment has no terminator (its line break lands inside the segment): the tests keep both as
  published (refused: `edi_envelope` names segment 20 (GE), `edi_charset` the control character in ITD) and use
  corrected copies for round trips.

## Out of scope (follow-ups)
- AS2 (RFC 4130: S/MIME signing and encryption, MDN receipts) and VAN mailboxes: a transport contract of its own.
- Negative acknowledgements (CONTRL with UCS/UCD errors, 997/999 with AK3/AK4 codes) and TA1.
- Message-level validation against a directory (D.96A segment tables, X12 4010 implementation guides): mandatory
  segments, code lists, lengths. The parser checks syntax and envelopes only.
- CEISA 4.0 is JSON over HTTPS (a connector, not EDI); the legacy CEISA EDI flat files, TRADACOMS, VDA, ODETTE,
  HL7 v2, and EDIFACT syntax version 4 interactive messages (UIH).
- Partner-unique control number counters kept by the kernel, duplicate-interchange detection by control number.
- Binary data segments (`UNO`/`UNP`, X12 `BIN`).

## Build order
1. Contract (this file).
2. Kernel: `internal/edi` (tokenizer, EDIFACT and X12 envelopes, charsets, renderer, ack) with sample, round-trip,
   refusal and fuzz tests; CEL helpers; webhook `body: edi`.
3. Schema 0.5 and both validators (`make compare-python`), the connectors and flows skills, the website.
4. With 0083, 0086 and 0093 merged: `as: edi`, `put edi:`, `response: edi`, `encoding: edi` (§5).
5. rangka-connectors: a partner template (SFTP folder + ORDERS/850 in, DESADV/856 and INVOIC/810 out) once a
   partner's implementation guide is in hand.
