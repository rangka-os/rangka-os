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
- This applies wherever the kernel parses CEL, including the validator. No expression in rangka-apps comes near.

### 2. A budgeted evaluation

An evaluation with a budget (`cel.Env.MaxSteps > 0`):

- counts one step per node evaluated, plus the size of each value a node yields: a text's length / 64, a list's or
  map's items;
- refuses any text over **1 MB** (`cel.MaxString`) or list or map over **100,000 items** (`cel.MaxItems`). A
  `replace`, a `join`, and the text of a list or map (`string()`, a map key, an index, `in` over a map) are checked
  before they are built, so an oversized one is never allocated;
- fails with `cel.ErrBudget` past `MaxSteps`. `Env.Steps` is the counter; several evaluations that share it share
  one budget. `Env.Ctx`, when set, stops the evaluation once it is cancelled (checked every 1,024 steps).

An evaluation without a budget (rules, computes, flows, permissions: expressions an app ships) is unchanged.

### 3. Client filters (refinement of `?filter=`, 28 Nov 2026)

- The filter of `GET /r/{model}`, `GET /aggregate/{model}`, `GET /export/r/{model}`, the MCP tool `rangka_query` and a
  print format's related lists is evaluated with **one budget per request**, shared by every row: **1,000,000 steps
  plus 1,000 per row the request loads**, and at most **1,000,000 on any one row**.
- An ordinary filter costs 5 to 50 steps a row (`docstatus == 1 && paid_amount < grand_total && outlet == 'OUT-01'`
  is 11); a list filter with a 500-value `in [...]` about 1,000. So the budget is never reached by a filter that
  only compares fields, at any table size. A filter that builds large texts or lists stops within 1,000,000 steps on
  a row: about 16 MB of list items or 64 MB of text built in all, in tens of milliseconds.
- Past the budget the request is **400 `filter_too_costly`**, with the numbers in the message. Before, a row whose
  filter failed was only left out; a budget failure is not a row's failure, so the whole request fails.
- The evaluation stops when the request's context is done (the caller went away, or a deadline set by a proxy or
  the host), and the row loop checks it before each row. There is no separate timer: the step budget already bounds
  the work, and a timer would also cut legitimate slow lists (link loads on a slow database).
- A syntax error, including §1's limits, stays a 400 `bad_request` as before.

### 4. A bounded parse cache (28 Nov 2026)

- The kernel memoises parsed expressions. The cache keeps at most **4,096** programs whose sources total at most
  **1 MB**, evicting the least recently used, and never keeps an expression longer than **8,192 characters** (it is
  parsed again each time). A parsed tree takes at most about 45 bytes per source byte, so the cache holds at most
  about 45 MB, however many distinct filters callers send. Before, it kept every distinct expression forever.
- App expressions are unaffected: the longest in rangka-apps is under 4 kB, and all of their definitions together
  are about 2 MB of text, of which expressions are a fraction.

## Consequences

- A caller can no longer take the kernel down with a short filter. A step costs about 30 ns, so the worst a filter
  does is about 30 ms plus 30 ms per 1,000 rows loaded (3 s on a 100,000-row table, which the request already loads
  whole into memory), and at most tens of MB live at a time.
- Dashboards (their widget filters ship with the app and take no caller input) and print `require:` checks are not
  budgeted; they are app code, like rules.

## Later

- A CEL→SQL translation of simple filters (named in `engine.List`) would make large tables cheaper; the budget then
  applies to what is still evaluated in memory.
