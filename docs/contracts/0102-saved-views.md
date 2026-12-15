# 0102 Saved views: personal and shared list views

Status: implemented in rangka-os (30 Nov 2026) · Owner of the change: rangka-os (kernel store and engine, REST, MCP,
web app list screen) · Affects: rangka-apps (none: no `.rk` key changes), rangka-ai (Zafdoz may list and apply views
over MCP) · Builds on: 0010 (row scope), 0018 (aggregates), 0024 (export), 0027 (field visibility), 0056 (members),
0088 (filter evaluation budget, rangka-os#415: this contract merges after it) · Issue: rangka-os/rangka-os#368 (epic #336)

## Context

- A list screen (`web/app/list.js`) keeps the view type, sort, columns, group field and board field in one
  `localStorage` entry per person and model (`rk.list.<org>.<model>`). Quick filters are not kept at all. Nobody can
  save "Piutang > 30 hari", come back to it on another device, or give it to the team.
- `views.list.columns` and `views.default` in a model (or its overlay, through a change set from Ubah) set the one
  default for everybody. They are metadata: they describe the model, not a person's question.
- A list's `?filter=` is CEL the caller writes. It is evaluated per row under the caller's read grants, row scope
  (0010) and field visibility (0027: a client filter reads a field hidden from its caller as the field type's zero).

## Decision

### 1. Plain data, not change sets

Saved views, shared ones and role defaults included, are **organisation data** in kernel tables, written through the
REST API. They are not `.rk` files and never go through a change set.

- A view changes nothing about the model, its permissions or its data. Applying one is a list request the viewer could
  type themselves (§4), so it cannot widen anybody's access. Change sets exist for what does (layer 4–6 metadata).
- People make, rename and share views many times a day, as they would a bookmark; an approval round per view would
  stop that.
- The model's own `views:` keys stay as they are: the fallback when a person has no saved view and their role has no
  default (§7), and "Jadikan bawaan untuk semua" in Ubah keeps writing `views.list.columns` by change set.

### 2. Storage

```sql
create table rk_views (
  id          text primary key,            -- vw_<random>
  org_id      text not null,
  model       text not null,
  owner       text not null,               -- the creator's e-mail (the actor id)
  name        text not null,
  view_type   text not null default 'list',
  filter      text not null default '',    -- CEL, and-ed with filter_rows
  filter_rows jsonb not null default '[]',
  columns     text[] not null default '{}',
  sort        text not null default '',    -- field or -field
  group_by    text not null default '',
  board       text not null default '',
  page_size   int not null default 0,      -- 0 = the list's own
  shared_with text[] not null default '{}',-- roles; '*' = every member; empty = personal
  filter_by   text not null default '',    -- who wrote the current filter and rows (§4.3)
  created_at, updated_at timestamptz
);
-- one name per person and model, letter case ignored
create unique index on rk_views (org_id, model, owner, lower(name));
create table rk_view_defaults (
  org_id text, model text, role text, view_id text, set_by text, at timestamptz,
  primary key (org_id, model, role)
);
```

- Both tables have row-level security per org (`rk_org_ok(org_id)`), like `rk_notices` and the model tables.
- **No foreign keys to people.** The owner is the member's e-mail, as `rk_tours` keeps it, and it follows the person
  the same way (below). A backup reads a `user_id`
  column as `rk_members.user_id` and would drop the rows of a member who left, and a reference to `rk_sessions` or
  `rk_users` breaks restores (0101 §1). `rk_view_defaults.view_id` has no foreign key either: the kernel deletes a
  view's defaults in the transaction that deletes or unshares the view.
- **An e-mail change** (the member API, 0043) moves `rk_views.owner` and `rk_view_defaults.set_by` to the new address
  in the transaction that changes the account and moves `rk_tours`. Personal views already under the new address
  (left by a former member who had it) are deleted first; a shared view under the new address whose name a moving
  view also uses gets its id added to its name (the name cut so the whole stays within 80 characters). `filter_by`
  moves too.
- **A member who leaves** (member API delete, Tim): their personal views in that org are deleted with the membership,
  in the same transaction, so whoever later holds the address never finds them. Their shared views stay, and a view
  manager (§5) can change or delete them; the filters they wrote there are marked `left:<e-mail>`, so whoever later
  holds the address is not their author.

### 3. A view

| Key | Value | Checked on save |
| --- | --- | --- |
| `name` | 1–80 characters after trimming | unique per person and model (409 `view_name_taken`) |
| `view_type` | `list`, `kanban`, `group` or `report` (contract 0118 adds `calendar`, `gantt`, and `tree` on a tree model, 0112; contract 0146 adds `gallery`) | one of these |
| `filter` | CEL | references (§4.2); traceable when shared (§4.4) |
| `filter_rows` | at most 20 `{field, op, value}`; `op` is `in`, `not_in` (a list of up to 100 values), `eq`, `ne`, `gt`, `gte`, `lt`, `lte` (a string, number or boolean) or `contains` (a string, on a text field); a string is at most 1,000 characters | field exists and is a field the saver sees; op and value types |
| `columns` | at most 50 field names, `name` and `status` (a submittable model's derived status) included | each exists, is not a table and is seen by the creator |
| `sort` | `field` or `-field` | as columns |
| `group_by` | the group field of `group` | a select, link or check field, or `status` |
| `board` | the select field of `kanban` | a select field |
| `page_size` | 0 (the list's own), or 1–200 | |
| `shared_with` | roles, or `["*"]` for every member; `[]` = personal | §5; each a role the installation knows (a role file, a role named in a model's permissions, `owner`, `head_office`) |

- The filter a view applies is `<rows> && (<filter>)`, at most **4,096 characters with the rows**, and it must
  compile on save (422 `too_long`, `bad_filter`). Each row compiles to one clause (`field in ['a', 'b']`,
  `!(field in [...])`, `field == 'x'`, `field > 10`, `field.contains('x')`), the clauses joined with `&&`. The web
  app writes its quick filters as rows; a hand-written filter (`days_between(due_date, today()) > 30`) goes in
  `filter`. MCP clients may use either. A row value becomes a CEL literal through one quoting rule: single quotes,
  `\\` and `'` escaped, `\n` `\r` `\t`, every other control character and U+2028/2029 as `\uXXXX`, so a value never
  ends the literal or the line (the web app quotes the same way).
- **Limits:** 50 views per person and model (shared ones count towards their creator), 200 shared views per model.
  Past them a create is 409 `view_limit`.

### 4. Applying a view never widens access

#### 4.1 Evaluated as the viewer

A view holds **no** access of its creator. `GET /r/{model}?view=<id>` is exactly `GET /r/{model}?filter=<the view's
filter>` sent by the viewer: their read grants with their `if:`, their row scope, their field visibility. A view
shared with two outlets' staff shows each of them their own outlet's rows. The view's filter goes through the client
filter path unchanged (`engine.ListOpts.Filter`), so it is charged against the same per-request evaluation budget as
a typed filter (0088, when it lands) and is parsed once per request.

#### 4.2 Hidden fields: no filter oracle

A filter on a field the viewer cannot see would be an oracle: a shared "Gaji > 10 jt" would tell a cashier who earns
that, even with the column hidden. 0027 already makes a viewer's filter read a hidden field as zero, so no row leaks,
but the list would then be silently wrong (empty, or everybody). So:

- **On save**, every field the filter, the rows, the columns, the sort and the group reference must exist and be
  visible to the saver: 422 `unknown_field` on the offending key. A field hidden from the saver and one that does not
  exist get the same code and words ("Filter memakai kolom yang tidak ada atau tidak bisa kamu lihat.", "Kolom ini
  tidak ada atau tidak bisa kamu lihat."), which never name the field, so a save is no oracle for hidden field names.
  A save checks only the keys it sends: a view manager may rename, unshare or share again a view whose filter reads
  a field hidden from them, and the untouched filter is not checked as theirs; changing the filter is. References are found in the parsed expression: top-level names that are fields of
  the model, `link.field` on every hop (checked against the linked model), and `table.all(r, r.field …)` style reads
  of a table's rows (checked against the child model). Kernel names (`name`, `status`, `docstatus`, `created_at`,
  `modified_at`, `created_by`, `amended_from`, `owner`) and globals (`user`, `device`, `org`, `tax`) are allowed.
- **On share** (create or update with roles), a role that cannot see a field the filter references gets a warning in
  the answer (`warnings: [{code: "field_hidden_for_role", role, message}]`); the view is saved.
- **On use**, a view whose filter or rows reference a field hidden from the viewer is **refused**:
  `GET /r/{model}?view=` (and aggregate and export) answer 409 `view_unusable`, "Tampilan ini memakai kolom yang
  tidak ada atau tidak bisa kamu lihat, jadi tidak bisa kamu pakai." It never names the field (meta does not show it
  to them either), and a field that is gone looks exactly the same to anyone but the view's author (§4.3).
  Refusing is better than ignoring the clause: ignoring would show more rows under the view's name, and reading the
  field as zero would show none.
- **Columns, sort and group** on a hidden field are dropped for that viewer (a column, a sort or a group would show or
  order by the value).
- `GET /views/{model}` lists such a view with `usable: false` and the problem `field_unavailable`, and without its
  `filter` and `filter_rows` (the viewer learns that the view exists, not what it tests).

#### 4.3 Fields that are gone

A field can disappear under a saved view (an overlay drops it, an app upgrade renames it).

- A column, the sort, the group field or the board field that is gone is dropped; whoever may edit the view gets a
  problem `column_missing` naming it. The view stays usable.
- A filter or row that references a field that is gone makes the view unusable and applying it is 409
  `view_unusable`. Its **author** (`filter_by`: whoever last wrote the filter or rows; a manager who only renames,
  unshares or shares the view does not become it; sending the filter or the rows checks both as the sender's, §4.2)
  gets the problem `field_missing` ("Kolom <name> sudah tidak ada. Ubah atau hapus
  tampilan ini.") with the filter shown, to fix it; anyone else gets the same `field_unavailable` as for a hidden
  field (§4.2). As with hidden fields, dropping the clause would show rows the view's name promises not to show.
- Nothing is rewritten in storage: if the field comes back, the view works again. Its owner (or a view manager for a
  shared view) fixes it by saving the filter again.

#### 4.4 Shared filters are traceable

A shared view's filter text is shown to every viewer who may use it, so it must not carry a field name or a threshold
a viewer may not see. The reference check (§4.2) proves that for the fields it can trace; a **shared** view's filter
must therefore pass an allowlist, closed by construction (anything it does not allow is refused):

- **Reads.** Every member or index read is traced to a field (names, link hops on every level, `items[i].f`, literal
  keys, macros over table fields), or is on a global chain (`user.roles`), a number into a table field's rows
  (`items[0]`), or a literal list or map of literals (`[1, 2][0]`).
- **Whole rows.** A record-derived value (a table field's rows, one row, a `map` or `filter` over rows, the loop
  variable of a macro over anything but a table field or a literal) may appear only as the base of a traced read, the
  range of a macro (`exists`, `all`, `exists_one`, `map`, `filter`), or the argument of `size()`. Any other use is
  refused: `string(r)`, `items.join(',')`, `'cost' in r`, `r == {…}`, `matches` or `contains` on it, an element of a
  list or map, a branch of `?:`, the argument or receiver of any other function, a macro over a row's or a record's
  keys (`x.exists(k, …)`), or a member read on a loop variable over values built at run time
  (`lines.map(r, r).exists(x, x.cost > 1)`).
- Links are values that read as the linked record's name (`string(co)`, `co == 'CUST-1'`), so they are allowed as
  values; a macro over a link (its keys) is not.
- A row value's `contains` type is checked only on a field the saver sees, so a hidden field answers exactly as one
  that does not exist.

Such a filter still reads hidden fields as zero (0027), so it never shows a value. So:

- a **shared** view's filter must pass: a create, a filter or rows change, or a share of such a view is 422
  `filter_untraceable`; a personal view may keep any filter (its author wrote it);
- a view stored before this rule with such a filter is unusable for anyone but its author, shows them its name only
  (no filter), and cannot be made a role default (422 `filter_untraceable`).

### 5. Who may do what

| Action | Who |
| --- | --- |
| List views of a model | anyone who may read the model (else 403 `permission_denied`, as the list) |
| Create, change, delete a **personal** view | its owner only. Nobody else sees it, the business owner included |
| Share a view (`shared_with` not empty), change or delete a **shared** view | a **view manager**: `owner` or `head_office`, the two roles that already run the business's team and devices (0058 §2, §10) |
| Set or clear a role's default | a view manager |

- A view manager sees every shared view of the model (to manage it), with `shared_with`; anyone else sees their own
  views and the shared views whose roles include one of theirs, or `*`.
- Unsharing a view (to `[]`) needs a view manager too; the view then becomes the personal view of whoever unshares it
  (owner set to them) so it never lands with someone who may not see it.
- An API token or an OIDC token acts as its person. The embedded assistant (Via `ai`) only reads (REST GET, MCP
  `rangka_views`), as for every other route.
- Shared view changes and role defaults are audited (`view.shared`, `view.updated`, `view.deleted`,
  `view.default_set`, `view.default_cleared`, all with target `view/<id>`); personal views are not. A default an
  unshare or a delete takes with it is audited as `view.default_cleared` with `data.reason` `unshared` or `deleted`
  and `data.roles`; a cleared one has reason `cleared`, and a default replaced by another view has reason `replaced`
  on the old view. Every default event carries `data.roles`.

### 6. REST (`/api/v1`)

| Method | Path | Body / answer |
| --- | --- | --- |
| GET | `/views/{model}` | `{data: [view], default: id or null, can_share}`; views in name order, the caller's own first |
| GET | `/views/{model}/{id}` | one view as the caller sees it |
| POST | `/views/{model}` | a view (§3) → 201 view, plus `warnings` when sharing (§4.2) |
| PATCH | `/views/{model}/{id}` | any keys of §3 → 200 view |
| DELETE | `/views/{model}/{id}` | 204; its role defaults go with it |
| PUT | `/views/{model}/defaults/{role}` | `{view: id}` → 200 `{role, view}`; the view must be shared with that role or `*` (422 `not_shared_with_role`) |
| DELETE | `/views/{model}/defaults/{role}` | 204 |

A view in an answer is the stored keys plus `mine`, `can_edit`, `usable`, `problems: [{code, field?, message}]` and
`default_for` (the roles it is the default of), all as seen by the caller (§4.2, §4.3: hidden and missing columns,
sort and group already removed). An unknown id, another model's id, or a view the caller cannot see is 404
`view_not_found`.

**Applying:** `GET /r/{model}`, `GET /aggregate/{model}` and `GET /export/r/{model}` take `?view=<id>`. The view's
filter is and-ed with any `filter` the request also sends (the request narrows the view, never widens it). On
`/r/{model}` the view's `sort` and `page_size` apply when the request sends no `sort` or `limit`. On export the view's
columns apply when the request sends no `columns`.

**The default view of a person** is resolved in `GET /views/{model}` (`default`): the default of the first of their
roles (in the order of their membership) that has one which they can use; else none, and the client falls back to the
model's `views:` keys.

### 7. MCP

- `rangka_views {model}`: the same as `GET /views/{model}` for the caller. Read only; the assistant may call it.
- `rangka_query` takes `view?` (an id): applied as on `GET /r/{model}?view=`.
- No MCP tool writes views: a person saves views in the app, or a client uses REST.

### 8. Web app

- The list bar shows a **view picker** beside the view-type tabs: "Tampilan: <name>" (or "Tampilan: Semua data"
  when none is picked), with the caller's own views under "Tampilan saya", shared ones under "Tampilan tim", and
  unusable ones disabled with their reason. Picking one loads its view type, rows, filter, columns, sort, group and
  board into the screen.
- Changing anything after picking a view marks the picker "(diubah)". The menu offers **"Simpan tampilan…"** (a new
  view from what is on screen: a name, and for a view manager "Bagikan ke" with role chips and "Semua anggota"),
  **"Simpan perubahan"** (the picked view, when the caller may edit it), **"Ganti nama…"**, **"Hapus tampilan"** (with
  a confirmation), and for a view manager **"Jadikan bawaan untuk peran…"**.
- The quick filters are saved as `filter_rows` (`in` rows); search text is not saved. Rows the screen has no quick
  filter for, and the view's CEL `filter`, are kept as they are and sent with the quick filters as the list's filter.
- While a change set is previewed (0015) the picker lists no views: views name the live fields.
- **The localStorage entry stays, as "terakhir dipakai".** It keeps what the person last had on screen in this
  browser (as today) plus the id of the view they picked (`saved`; `""` when they picked "Semua data"). A list opens
  with: the picked view when it is still listed and usable; else, unless they picked "Semua data", the role default;
  else the stored settings, else the model's `views:`. Existing entries are not
  turned into server views: every model a person ever opened would become a saved view nobody named, and the server
  would be written to on first load. The entry is read exactly as before, so nothing is lost.
- Indonesian copy: "Simpan tampilan", "Simpan perubahan", "Ganti nama", "Hapus tampilan", "Tampilan saya",
  "Tampilan tim", "Semua data", "Bagikan ke", "Semua anggota", "Jadikan bawaan untuk peran", "Bawaan untuk".

### 9. Backups and restore

`rk_views` and `rk_view_defaults` have `org_id`: a whole archive carries them, an org archive carries the org's rows
(`backup.table.filter`), and the ruang coba's rows are left out like every other org table (0052 §2). Owners are
e-mails, so a restore into a fresh database keeps every view with its owner and defaults, whatever order members are
restored in.

## Consequences

- Saving a view is cheap and private by default; sharing is deliberate and limited to the people who run the team.
- A shared view behaves for every viewer like their own typed filter. The only new refusal (409 `view_unusable`) is
  on views that would otherwise mislead.
- **Merge order:** this contract merges after 0088 (rangka-os#415). Saved filters take the same path as typed ones,
  so they are budgeted with no change here; before it, a shared view or role default applied on every list open would
  amplify an unbudgeted filter that only a view manager could save.

## Later

- Views for the calendar, gantt and gallery types (#369–#371): new `view_type` values; nothing else changes.
- A `views.share_roles` key in `config.rk` naming more view managers (a sales manager sharing with their reps).
- Cleaning up the personal views of a member who left (with Tim's member removal).
- Saved views for dashboards and reports (#373).
