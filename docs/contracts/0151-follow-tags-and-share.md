# 0151 Follow, tags and share a record with a person

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (store, engine, REST, MCP, web app form,
list and Dibagikan screen) · Affects: rangka-apps (none: no `.rk` key changes), rangka-ai (the assistant may list what
is shared with the person, follow a record and set its tags over MCP), rangka-cloud (private: two new built-in notice
kinds reach the host as any other, 0066 §3) · Builds on: 0010 (permissions, row scope), 0027 (field visibility), 0066
(notices), 0103 (comments: per-record side tables and the member picker), 0104 (delete steps), 0113 (assignments: the
`assigned_to=me` list filter), 0124 (rename and merge) · Issue: rangka-os/rangka-os#356 (epic #333)

## Context

- Nobody can keep an eye on one record. A buyer who wants to know when a purchase order changes opens it every day.
- Records cannot be labelled. "VIP", "garansi", "follow up Senin" end up in a notes field that no list can filter on.
- Access is all or nothing per model and row scope: a sales rep who must see one deal of a colleague gets either every
  deal (another role) or none. The owner sends a screenshot instead.

## Decision

### 1. Storage

```sql
create table rk_follows (            -- one row per follower and record
  org_id text not null, model text not null, record text not null,
  user_id bigint not null, created_at timestamptz not null default now(),
  primary key (org_id, model, record, user_id)
);
create table rk_record_tags (        -- one row per tag on a record
  org_id text not null, model text not null, record text not null, tag text not null,
  created_by text not null, created_at timestamptz not null default now(),
  primary key (org_id, model, record, tag)
);
create table rk_shares (             -- one row per grant; revoked rows stay as the record of who had access
  id text primary key,               -- shr_<random>
  org_id text not null, model text not null, record text not null,
  user_id bigint not null,           -- the member it is shared with
  access text not null,              -- read | write
  shared_by text not null, created_at timestamptz not null default now(),
  revoked_at timestamptz, revoked_by text not null default '', seq bigserial
);
create unique index rk_shares_live_uq on rk_shares (org_id, model, record, user_id) where revoked_at is null;
```

- Row-level security per org (`rk_org_ok(org_id)`) on all three, like `rk_assignments`.
- Keyed like comments and assignments (0103 §1, 0113 §1): by the record's current name, moved by a submit or a rename,
  merged with a merge, removed with the record. `rename_model` moves the rows, a model purge deletes them.
- `user_id` is the member, so an org archive keeps the rows of current members only, like every per-member table.
- Only document models (not child models) take follows, tags and shares.

### 2. Follow

- Anyone who may read the record (§4.3 included) may follow it; following is personal: `PUT` and `DELETE
  /r/{model}/{name}/follow`. At most 20 followers per record (422 `too_many_followers`).
- **Changes.** After a write to the record (`updated`, `submitted`, `cancelled`, `transitioned`; not `created` or a
  delete), its followers get `kernel.follow.changed`: title "<name> mengubah <record>" ("mengajukan", "membatalkan",
  "mengubah status" for the other writes; "Sistem" for a write by the kernel or a flow run as the system), text "Buka
  <record> untuk melihat perubahannya.", link to the record. No field names or values: a follower reads what changed on
  the record itself, with their own field visibility (0027). One notice per record per unit of work (a transition that
  also submits tells once).
- **Comments.** A new comment tells the followers with `kernel.follow.commented`: title "<name> berkomentar di
  <record>", text the comment's first 140 characters as plain text (an assistant's: inbox only and without links, 0103
  §5). Members the comment mentions get the mention notice instead, not both.
- Never to the person who wrote; never to a follower who may no longer read the record (0066 §4.1, checked again per
  follower). Both kinds are info, mail off by default, and count against the **auto** budget (60 a minute per
  organisation, shared with assignment rules, 0150 §4).
- A member who leaves the organisation stops following everything there (same transaction).

### 3. Tags

- A tag is a free label of the organisation: trimmed, inner whitespace made one space, lowercased; 1 to 32
  characters of letters, digits, spaces, `-` and `_` (422 `bad_tag`). At most 10 tags per record (422
  `too_many_tags`) and 1000 distinct tags per organisation (422 `too_many_org_tags`).
- Reading a record's tags needs read on the record; setting them needs **write** on it (the role's grant with its
  `if:` and row scope, or a write share, §4) and is refused while the plan makes the record read-only (action `tag`).
- `PUT /r/{model}/{name}/tags {"tags": [...]}` sets the whole list in one transaction, audited as `tags.changed` with the
  tags added and removed.
- **Filter.** `tag=<a>` on `GET /r/{model}`, `GET /aggregate/{model}`, `GET /export/{model}` and the pivot (`GET
  /pivot/{model}`, MCP `rangka_query`, `rangka_pivot`) keeps the records carrying that tag, and-ed with every other
  filter; `tag=a,b` keeps those with both. It is a filter like `assigned_to=me` (0113 §7): totals, groups and sums count
  only the tagged records.
- `GET /r/{model}?tags=1` adds `"tags": {"<name>": ["vip", ...]}` for the rows of the page; without it the list answers
  as before.
- `GET /tags?model=&q=` lists the organisation's tags on models the caller may read (most used first, at most 50), for
  suggestions. Names only, no counts.

### 4. Share a record with a person

#### 4.1 Granting and revoking

| Act | Who |
| --- | --- |
| Share for **read** | A member whose role may **read** the record (grant `if:` and row scope; not through a share) and who may **write** it, or the owner |
| Share for **write** | Same: write by role, or the owner |
| List a record's shares, pick a person | Same |
| Revoke | The person who shared it, the owner, anyone who may write the record by role, or the person it is shared with (giving it back) |

- `POST /r/{model}/{name}/shares {"user": <id>, "access": "read" | "write"}` → 201 the share; a person who already has a
  live share gets its access changed (200). The person must be a member of the organisation who is not the caller and
  not an integration key's service user (422 `share_refused`, one answer that names nobody). At most 50 live shares
  per record (422 `too_many_shares`).
- `DELETE /r/{model}/{name}/shares/{id}` revokes: the row stays with `revoked_at` and `revoked_by`.
- Audit: `share.granted`, `share.changed`, `share.revoked`, target `<model>/<record>`, data `{id, user, access}`.
- The person gets `kernel.share.granted` (info, mail on, the person-to-person budget of 0103 §5): "<name> membagikan
  <record> denganmu", text "Kamu bisa melihat <record>." or "Kamu bisa melihat dan mengubah <record>.".
- A member who leaves the organisation loses every share there (`revoked_by` `system`, same transaction).

#### 4.2 What a share grants: exactly that record

A live share lets the person, on **that** `model` and `name` only:

| Through a read share | Through a write share, also |
| --- | --- |
| `GET /r/{model}/{name}` (the record and its own child rows), MCP `rangka_get_record` | `PATCH /r/{model}/{name}` (a draft, or a record that is not submittable) |
| Its comments and assignments as any reader of the record has them (0103 §2, 0113 §2), follow it, read its tags, receive notices about it | Set its tags |

Everything else keeps the role's grants and is **not** widened by a share:

- **No event stream.** Realtime record events keep the role's model-level read check (a share adds no events).
- **Nothing linked.** A link field shows the linked record's name as stored; opening it, its peek, its title lookup and
  the link picker read the linked record with the person's own grants. The child rows of any other record, the records
  that link to the shared one (Terkait, `rangka_links`) and the shared record's history, timeline, attachments and
  prints stay closed.
- **No set reads.** Lists, search (`q`), aggregates, pivots, dashboards, exports, imports, bulk edits, saved views and
  `assigned_to=me` never include a record only shared with the person: a share is not a row scope. The person finds
  the record in **Dibagikan denganku** (`GET /shared`) and through the notice.
- **No verbs.** Submit, cancel, amend, delete, rename, actions, workflow transitions and approvals need the role's
  grant.
- **Fields.** The person sees the record's fields as their role sees them (fields hidden from the role stay hidden,
  0027), and a write share changes only the fields their role may change.

#### 4.3 Enforcement

- **REST and MCP** reach records through the engine; the engine checks a share only where §4.2 allows it, after the
  role's grant or row scope refused, and only for the exact `(org, model, name, person)` of a live row. The check
  happens per request: a revoked share stops working on the next request.
- **The database** keeps every share, follow and tag behind the organisation's row-level security: no session of
  another organisation can read or write them, whatever the request.
- Plan limits (0028 §4) still apply to a write through a share.

### 5. API

Session or token of a person (`/api/v1`); a token for the member API or the host's secrets gets 403 `scope_limited`.

| Method | Path | Answer |
| --- | --- | --- |
| GET | `/r/{model}/{name}/follow` | `{following, followers}` |
| PUT, DELETE | `/r/{model}/{name}/follow` | `{following, followers}` |
| GET | `/r/{model}/{name}/tags` | `{data: ["vip"], can_edit}` |
| PUT | `/r/{model}/{name}/tags` | `{"tags": [...]}` → `{data, can_edit}` |
| GET | `/tags` | `?model=&q=` → `{data: ["vip", ...]}` |
| GET | `/r/{model}/{name}/shares` | `{data: [share], can_share, mine, mine_id}`: `data` only for who may share (else `[]`); `mine` is the caller's own live share's access or null, `mine_id` its id |
| POST | `/r/{model}/{name}/shares` | `{user, access}` → 201 or 200 the share |
| DELETE | `/r/{model}/{name}/shares/{id}` | the revoked share |
| GET | `/r/{model}/{name}/shares/candidates` | `?q=` → `{data: [{id, name}]}`: up to 20 members other than the caller |
| GET | `/shared` | `?limit=50&offset=0` → `{data: [share], next}`: what is shared with the caller, newest first |

A share: `{"id": "shr_…", "model": "deal", "record": "DEAL-00011", "title": "…", "user": {"id": 7, "name": "Budi"},
"access": "read", "shared_by": {"id": "rina@toko.id", "name": "Rina"}, "created_at": "…", "revoked_at": null,
"can_revoke": true}`.

**MCP:** `rangka_shared` (what is shared with the caller, read only), `rangka_follow` (`model`, `name`, `follow`
true/false), `rangka_tags_set` (`model`, `name`, `tags`), and `tag` on `rangka_query` and `rangka_pivot`. Granting and
revoking access is not a tool: a person does that in the app. `rangka_shared` and `rangka_follow` are open to the
embedded assistant.

### 6. Web app

- **Form header:** an "Ikuti" toggle (`aria-pressed`, "Mengikuti" when on) on a saved record, and the record's tags as
  chips under the title, with "Ubah label" for who may edit (a text box with suggestions from `GET /tags`, chips with
  a remove button).
- **Bagikan**, a section of the form's side panel for who may share: the live shares (person, "Bisa melihat" / "Bisa
  mengubah", "Cabut"), and "Bagikan" with a person search and the access choice. A person reading through a share
  sees "Dibagikan denganmu oleh <name>" there instead, with "Kembalikan akses".
- **List:** rows show their tags as chips; the toolbar has a "Label" filter (the org's tags) that adds `tag=`, kept
  with the list's preferences; totals and groups follow it.
- **Dibagikan denganku** (`#/dibagikan`) in the sidebar: the records shared with the person, with access and who shared
  them. A record opened from there is shown read-only unless the share is write.
- At 400 px wide every control fits and buttons are at least 40 px high; every control has a label for screen readers.

## Decisions made for this contract

1. **Side tables, no `.rk` key**, as comments and assignments: every document model takes follows, tags and shares.
2. **Notices without content.** A change notice names who and which record, never fields or values, so it cannot show
   a follower something their role hides.
3. **One auto budget** for follow notices and rule assignments (0150): kernel-written on behalf of everyone's writes,
   so a bulk import never crowds out mentions or approval requests.
4. **Tags are lowercased** so "VIP" and "vip" are one label; chips show them as stored.
5. **Tags are write-gated** because a tag changes what every list filter shows to everyone.
6. **Sharing needs write by role.** Giving someone else a door into a record is at least as strong as changing it; a
   share cannot be re-shared by its holder.
7. **A share is checked at the entry points of §4.2, not inside the permission evaluator**, so no list, aggregate or
   link lookup can pick it up by accident; tests walk every closed path (§Tests).
8. **"Enforced in RLS"** is the organisation boundary the database enforces on the three tables; the per-person rule is
   the engine's, as row scope is (0010 §5).
9. **Revoked shares are kept** (with who revoked them): "recorded and revocable".
10. **A share holder is a reader of that one record** for its conversation: comments, assignments, mentions and notices
    treat them as anyone who may read it (0103 §2, 0113 §2), so the person a record is shared with can be mentioned,
    assigned and told about it, and nothing else.
11. **Follow and tags have no MCP grant of access**: `rangka_follow` and `rangka_tags_set` go through the same checks as
    REST; granting access stays a person's act in the app.

## Not in this contract

- Sharing with a role or outside the organisation (portal links, 0109, do that); expiring shares.
- Following a model or a saved view; digest mails; tags on child rows; tag colours.
- A share that includes linked records or attachments.

## Consequences

- A person can watch, label and lend one record without a new role.
- Every write to a document reads its followers (an indexed lookup); a write to a record nobody follows does nothing
  more.

## Tests

- Kernel (DB, `internal/server/follow_share_test.go`): follow and the change and comment notices (not to the writer, not
  twice to a mentioned member, none after access is lost); tags input rules, write gate, `tag=` on list, aggregate
  (count and sum), export and pivot; shares: who may grant and revoke, the notice, read vs write, and that a share
  grants exactly the record: the list, search, aggregate, pivot, export, link picker and linked record, the child rows
  of another record, Terkait, history, timeline and print stay closed, over REST and MCP; revoke stops access; RLS keeps
  another organisation's rows out; submit rename, merge, delete and a member leaving.
- Backup (`internal/backup/follow_share_test.go`): whole and org archives carry the three tables.
- Web (`web/app/test/follow.test.js`): tag normalising, chip helpers, share texts; Playwright (`web/app/test_app.py`):
  follow, tag and filter a list by tag, share a record and open it as the other person.
