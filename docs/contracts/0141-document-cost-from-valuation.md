# 0141 Document cost from a valuation record

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (kernel engine stock hook, meta,
change-set risk, schema 0.5 and both validators) · Affects: sites whose catalogue declares `valuation:` on a model (none before this
contract; nothing changes without it) · Builds on: 0021 (declarative stock moves, `cogs`, `cogs_total`), 0026
(append_only ledgers), record-event flows on `stock_move.created` (rangka-os#34)

## Context

- `stock.post_moves` values every stock move at the location's moving average and writes the value taken out by a
  line to its `cogs` field and the sum to `cogs_total`, with one `SetSubmitted` on the submitted document.
- A catalogue can value some items another way (rangka-apps keeps FIFO layers in `.rk`: a `stock_move.created` flow
  writes one `stock_valuation` row per move with its FIFO value). Its journals follow that value, but the documents
  (delivery notes, cashier receipts, days of outlet sales, production batches) still showed the moving-average cost:
  a submitted document is immutable to flows, and a computed field cannot read another model's rows.

## Decision

### 1. `valuation:` on a model

```yaml
name: stock_valuation
valuation: {move: stock_move, value: fifo_value}
fields:
  - {name: stock_move, type: link, to: stock_move, unique: true}
  - {name: fifo_value, type: currency}
```

A record of the model is the value of the stock move its `move` field names, for the document that made the move.
`value` is signed as `stock_move.value`: negative for a move going out. Both validators check (in this order):

| Code | When |
| --- | --- |
| `valuation_shape` | `valuation:` is not a map with `move:` and `value:` field names |
| `valuation_child` | the model is a child model |
| `unknown_field` | `move` or `value` names no field of the model |
| `valuation_move` | `move` is not a `unique: true` link to `stock_move` (one record values one move) |
| `valuation_value` | `value` is not a currency field |
| `valuation_twice` | a model whose name sorts earlier already declares a usable `valuation:` (one per site) |

### 2. The document's cost

When `stock.post_moves` takes stock out for a line (declared `stock:` rules with `cogs`, and the built-in
`outlet_sales` rule), it looks up, for each move it wrote, the valuation record that names the move. The line's
cost is the sum over its moves of `-value` of the record when there is one, else `-stock_move.value` (as before).
`cogs` and `cogs_total` are written from that cost, still with one `SetSubmitted`.

The record must exist when the move does: it is written by a flow on `stock_move.created`, which runs inside the
move's creation, in the document's transaction. A record written later does not change a submitted document.

### 3. What does not change

- `stock_move.value`, `unit_cost`, `stock_balance.value` and `avg_cost`: the kernel's moving average, as before.
- The value a `consumed` rule shares over its outputs (0021): the kernel's value taken, not the document cost, so an
  output's incoming move stays the kernel's.
- A transfer line's `unit_cost`, return costs read from a source document's moves (`cost: source`).
- `stock.reverse_moves`: moves reversed at their own value; `cogs` stays as history.
- A site with no model declaring `valuation:`, or a move with no record: exactly the moving-average cost.

## Consequences

- A change set that adds, changes or drops `valuation:` on a model is high risk (0045): it decides the cost every
  stock document is submitted with.
- A catalogue that adds `valuation:` changes the cost on documents submitted from then on. Documents already
  submitted keep the cost they were submitted with, and their reversal journals mirror their own posting.
- A journal that corrected `cogs_total` by the valuation difference must stop doing so when it starts declaring
  `valuation:` (rangka-apps accounting, `docs/stock-valuation.md`).
- Tests: `kernel/internal/engine/stock_valuation_test.go` (delivery note, outlet sales, moves and balances
  unchanged, cancel), validator fixtures in `kernel/testdata/broken-apps/crm/models/nilai_mutasi*.rk` and
  `history_line.rk`.
