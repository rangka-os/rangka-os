# Expressions (CEL)

Defaults, computed fields, rules, `depends_on`, dashboard filters and flow conditions are written in a dialect of
[CEL](https://cel.dev). The same dialect runs in the kernel, the Python validator and the browser.

```yaml
compute: round(value * option('stage', 'probability') / 100)
check: stage != 'lost' || lost_reason != ''
default: posting_date + duration(customer.payment_days)
filter: docstatus == 1 && paid_amount < grand_total
if: app_installed('invoicing')
```

| Item | Meaning |
| --- | --- |
| `== != < <= > >= && \|\| !` `+ - * / %`, `? :`, `in` | Operators |
| `customer.payment_days` | Member access through a link loads the linked record (overlay fields too) |
| `today()`, `now()` | ISO date / datetime in the organisation's timezone |
| `duration('7d')`, `duration(n)` (n days), date ± duration | Date arithmetic; result is an ISO date |
| `add_months(date, n)`, `days_between(a, b)` | Calendar months (day clamped to the month's end: `2026-01-31` + 1 = `2026-02-28`) and whole days from a to b |
| `distance_m(a, b)` | Metres between two `geo` positions (`{lat, lng}`), `1e9` when either has none (a radius check fails without a position) |
| `epoch(t)`, `timestamp(n)` | Datetime (or date, midnight UTC) to whole Unix seconds, and back to an RFC 3339 UTC datetime; null stays null (poll cursors) |
| `round(x)`, `max(…)`, `min(…)`, `size(x)`, `sum(list)`, `list.map(x, expr)`, `list.map(x, cond, expr)`, `list.filter(x, cond)`, `list.all(x, cond)`, `list.exists(x, cond)`, `list.exists_one(x, cond)`, `list.sum()`, `list.join(sep)` | Numbers and lists. `join` writes the items as text with `sep` between them (`users.map(u, u.full_name).join(', ')`). `x` is a loop variable bound only inside the macro: `items.all(l, l.qty > 0)` |
| `list.has(x)`, `list.has_any(xs)` | Whether the list holds `x`, or any of `xs`: the filters of a `multilink` (`tags.has('kopi')`, `tags.has_any(['kopi', 'promo'])`); a null list holds nothing ([contract 0115](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0115-many-to-many-fields.md)) |
| `int(x)`, `double(x)`, `string(x)` | Conversions |
| `option('field', 'attr')` | An attribute of the selected option of a select field (e.g. `probability`) |
| `app_installed('invoicing')` | Whether a module or app is installed |
| `truncate(s, n)`, `s.contains(t)`, `startsWith`, `endsWith`, `matches`, `trim()`, `lowerAscii()`, `upperAscii()` | Text |
| `s.split(sep)`, `s.split(sep, n)`, `s.substring(start, end)`, `s.indexOf(t)`, `s.lastIndexOf(t)` | Text as a list, a slice of characters, a position (`-1` when absent). Kernel only (flows, connectors); `split` is refused in list filters (`?filter=`) |
| `sha256(s)`, `sha512(s)`, `sha1(s)`, `md5(s)`, `base64_encode(s)`, `base64url_encode(s)`, `base64_decode(s)`, `url_encode(s)`, `url_decode(s)`, `url_query(url, name)` | Hashes (lower-case hex, or `sha256(s, 'base64')`), base64 and URL encoding, one query parameter of a URL. Kernel only (flows, connectors); contract 0087 |
| `edi_parse(text)`, `edi_render(tree)`, `edi_segments(msg, 'TAG')`, `edi_loops(msg, 'TAG', stops?)`, `edi_value(seg, e, c?, r?)`, `edi_ack(tree, control)` | EDIFACT and X12 interchanges as a tree of segments and back, with envelope counts computed ([contract 0095](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0095-connector-edi.md)). Connectors and flows only: a model field or rule that calls one is `flow_only_function`, and a records list filter (`?filter=`) refuses them |
| `user.name`, `user.email`, `user.roles`, `user.outlets`, `event.*` | The current user; the triggering event in flows |
| `org.id`, `org.code`, `org.name`, `org.legal_name`, `org.npwp`, `tax.pkp`, `tax.ppn_rate`, `tax.dpp_num`, `tax.dpp_den` | The current org and its PPN settings, e.g. `tax.pkp ? tax.ppn_rate : 0` |
| `settings.<model>.<field>` | The organisation's record of a single (settings) model, its defaults before the first save: `nilai_stok <= settings.pengaturan_gudang.batas_nilai` ([contract 0112](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0112-tree-and-single-models.md)). Rules, computes, defaults, flows, list filters, and a dashboard widget's or work screen's `if:` and a screen's `set:` ([contract 0163](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0163-settings-in-dashboards-and-body-secrets.md)) |
| `descendant_of(x, 'ROOT')`, `ancestor_of(x, 'NODE')` | Whether `x` (a link to a tree model, or `name` on the tree model itself) is strictly below, or above, that record of the tree: `kategori == 'K1' \|\| descendant_of(kategori, 'K1')` keeps a whole subtree (contract 0112) |

Dates are ISO strings and compare as strings. Missing values are `''` for text, date and link, `0` for numbers and
`false` for checks. String literals inside YAML need both quotes: `default: "'new'"`.

The validator checks every identifier against the model's fields (and linked models' fields) and suggests the closest
name when one is wrong. Inside a macro over a table field it checks the loop variable's members against the child
model: `items.all(l, l.qtty > 0)` reports that the line has no field `qtty`. A method the evaluator does not have (`name.lower()`) is reported as
`unknown_method`, in expressions and in the `{…}` parts of notice texts. `settings.<model>` must name a single model
(`unknown_settings`), and a model a paired device computes offline (`naming_on: device`) may not read `settings` or the
tree functions in a `default` or `compute` (`device_server_only`): put them in a rule or a flow.
