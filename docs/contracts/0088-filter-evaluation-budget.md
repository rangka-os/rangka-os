# 0088 Filter evaluation budget

Status: implemented (28 Nov 2026) · Owner of the change: rangka-os (kernel) · Affects: rangka-apps (none: every
filter they ship or the web app builds stays far inside the budget), rangka-connectors (none) · Refines:
`contracts.md` "CEL dialect" and `GET /r/{model}` `?filter=`, 0018 (aggregates), 0024 (export), the MCP tool
`rangka_query` · Builds on: 0027 (a client filter reads hidden fields as zero)

## Context

- A list filter is CEL that the caller writes. Before this contract the kernel evaluated it on every row it loaded,
  with no limit on work or memory. `f.replace('a', f.replace('a', f))` over a 10 kB text builds about 1 TB: the
  first `replace` alone is 100 MB, and the process runs out of memory. Nested comprehensions over a list literal
  (`[1,…,1].map(a, [1,…,1].map(b, b))`) cost millions of steps per row. Some 40,000 nested parentheses overflow the
  parser's stack, which is a fatal error in Go, not a recoverable panic.
- Exposure is not the concern: the client scope already reads fields hidden from the caller as zero (0027). Cost is.

## Decision

### 1. Every CEL expression (refinement of the CEL dialect, 28 Nov 2026)

- An expression longer than **100,000 characters** (`cel.MaxSource`) is a syntax error.
- Nesting deeper than **256 levels** (`cel.MaxDepth`) is a syntax error. A level is each nested expression (the whole
  expression, a parenthesis, a list or map element, a call or method argument, an index, the branch of a
  conditional) and each unary operator, so `((1))` is three levels and `!!x` two.
- What this guarantees: no nesting construct can overflow the parser's or the evaluator's stack. A flat
  left-associative chain (`1+1+…`, `a && b && …`, `x.trim().trim()…`) is not counted as depth, so long chains stay
  valid (an app's compute may add 60 terms). It is bounded only by the 100,000 characters: evaluating the longest
  possible chain recurses some 50,000 levels, which takes 32 to 48 MB of goroutine stack and 20 to 60 ms (measured),
  far below Go's 1 GB stack limit.
- This applies wherever the kernel parses CEL, including the validator. No expression in rangka-apps comes near.

### 2. A budgeted evaluation

An evaluation with a budget (`cel.Env.MaxSteps > 0`):

- counts one step per node evaluated, plus the size of each value a node yields: a text's length / 64, a list's or
  map's items;
- refuses any text over **1 MB** (`cel.MaxString`) or list or map over **100,000 items** (`cel.MaxItems`). A
  `replace`, a `join`, and the text of a list or map (`string()`, a map key, an index, `in` over a map) are checked
  before they are built, so an oversized one is never allocated;
- charges `s.matches(p)` by its regular expression: a pattern over **1,000 characters** (`cel.MaxPattern`) or with an
  estimated compiled size over **5,000** instructions (`cel.MaxRegexSize`, estimated before compiling; a counted repeat
  multiplies its body) is refused; compiling costs size / 4 steps and matching len(text) × size / 16 + len(text) / 64
  steps, charged before it runs. RE2 matching is linear in the text times the program size, and these rates keep a
  step at about 30 ns in the worst case. Compiled patterns are cached (§4);
- fails with `cel.ErrBudget` past `MaxSteps`. `Env.Steps` is the counter; several evaluations that share it share
  one budget. `Env.Ctx`, when set, stops the evaluation once it is cancelled (checked every 1,024 steps).

An evaluation without a budget (rules, computes, flows, permissions: expressions an app ships) is unchanged.

### 3. Client filters (refinement of `?filter=`, 28 Nov 2026)

- The filter of `GET /r/{model}`, `GET /aggregate/{model}`, `GET /export/r/{model}`, the MCP tool `rangka_query` and a
  print format's related lists is evaluated with **one budget per request**, shared by every row: **1,000,000 steps
  plus 1,000 per row the request loads**, and at most **1,000,000 on any one row**.
- What filters cost (measured; per row):

  | Filter | Steps | Time |
  |---|---|---|
  | `docstatus == 1 && paid_amount < grand_total && outlet == 'OUT-01'` | 11 | 0.3 µs |
  | `owner in [` 501 values `]` | 1,005 | 18 µs |
  | `name.matches('^INV-[0-9]{4}-[0-9]+$')` on a short field | 15 | 0.5 µs |
  | `notes.contains('x')`, `notes` 10 kB | 159 | 0.4 µs |
  | `notes.lowerAscii() == ''`, 10 kB | 316 | 11 µs |
  | `notes.replace('a', 'b').size() > 0`, 10 kB | 319 | 25 µs |
  | `notes.matches('z[0-9]+')`, 10 kB | about 2,800 | 0.5 µs |

  A filter that compares fields never comes near the budget, at any table size. A filter that reads a long text
  costs a step per 64 characters each time it reads it, so one that works on a 10 kB text field on every row fits
  1,000 steps a row only up to about 3 reads, and a regular expression over a long text is charged for its worst
  case: such filters work on tables of hundreds to a few thousand rows, then give `filter_too_costly`. Text
  functions cost up to about 80 ns a step (`replace`), comparisons about 30.
- A filter that builds large texts or lists stops within 1,000,000 steps on a row: about 16 MB of list items or 64 MB
  of text built in all, in at most about 80 ms.
- The filter is parsed once per request and that program is evaluated on every row (a filter over the cache's length
  limit, §4, would otherwise be parsed again on every row).
- A stored value is charged and capped like a built one: a row whose text field holds over 1 MB, or whose list or
  table holds over 100,000 items, makes any filter that reads that field a 400 `filter_too_costly` for the whole
  request. This keeps the semantics of the budgeted evaluation the same for every caller (the connector mapping
  preview shares it); such values are not expected in records. A filter that does not read the field is not
  affected.
- Past the budget the request is **400 `filter_too_costly`**, with the numbers in the message. Before, a row whose
  filter failed was only left out; a budget failure is not a row's failure, so the whole request fails.
- The evaluation stops when the request's context is done (the caller went away, or a deadline set by a proxy or
  the host), and the row loop checks it before each row; the request is then **503 `request_cancelled`**. There is no
  separate timer: the step budget already bounds
  the work, and a timer would also cut legitimate slow lists (link loads on a slow database).
- A syntax error, including §1's limits, stays a 400 `bad_request` as before.

### 4. A bounded parse cache (28 Nov 2026)

- The kernel memoises parsed expressions. The cache keeps at most **4,096** programs whose sources total at most
  **1 MB**, evicting the least recently used, and never keeps an expression longer than **8,192 characters** (it is
  parsed again each time). A parsed tree takes at most about 45 bytes per source byte, so the cache holds at most
  about 45 MB, however many distinct filters callers send. Before, it kept every distinct expression forever.
- App expressions are unaffected: the longest in rangka-apps is under 4 kB, and all of their definitions together
  are about 2 MB of text, of which expressions are a fraction.
- `matches()` keeps up to **256** compiled patterns of at most 1,000 characters, least recently used evicted first.
  Before, it compiled its pattern on every call.

## Consequences

- A caller can no longer take the kernel down with a filter. A step costs 30 to 80 ns, so the worst a filter does is
  about 80 ms plus 80 ms per 1,000 rows loaded (8 s on a 100,000-row table, which the request already loads whole
  into memory; it stops earlier if the caller goes away), with at most tens of MB live at a time.
- Dashboards (their widget filters ship with the app and take no caller input) and print `require:` checks are not
  budgeted; they are app code, like rules.

## Later

- A CEL→SQL translation of simple filters (named in `engine.List`) would make large tables cheaper; the budget then
  applies to what is still evaluated in memory.
