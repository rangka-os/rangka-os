# MCP tools

The kernel is an MCP server at `POST /mcp` (JSON-RPC 2.0, Streamable HTTP with JSON responses, protocol revision
`2025-06-18`). Authenticate with an `rk_…` API token or
an OIDC access token with the `rangka.mcp` scope. Claude, Omilo, Rangka AI or any MCP client can connect.

| Tool | Arguments | Returns |
| --- | --- | --- |
| `rangka_meta` | — | The same as `GET /api/v1/meta` |
| `rangka_get_file` | `path` | `{path, kind, layer, text, parsed}` |
| `rangka_query` | `model`, `filter?`, `sort?`, `limit?` (1–500), `view?`, `descendants_of?`, `ancestors_of?`, `tag?` | Records; `tag` keeps the records carrying that tag (contract 0151); `view` applies a saved view as `GET /api/v1/r/{model}?view=` does (contract 0102), and the answer names it; on a tree model `descendants_of` / `ancestors_of` keep a subtree or a record's ancestors (contract 0112) |
| `rangka_message_preview` | `name`, `record?`, `subject?`, `body?`, `language?` | A message file rendered with a sample record, as `POST /api/v1/messages/{name}/preview` (contract 0116): `subject` and `body` try other words without saving them; `language` (`id`, `en`) renders a reader's words (contract 0125). Read only |
| `rangka_views` | `model` | The saved views of the model the caller sees, and their default, as `GET /api/v1/views/{model}` (contract 0102) |
| `rangka_schedules` | none | The delivery schedules the caller sees, as `GET /api/v1/schedules` (contract 0121); read only, a person creates schedules in the app |
| `rangka_get_record` | `model`, `name` | One record |
| `rangka_record_versions` | `model`, `name`, `limit?` (1–100), `before?` | The record's change history, newest first, as `GET /api/v1/r/{model}/{name}/versions` (contract 0101); fields hidden from the caller are left out |
| `rangka_links` | `model`, `name` | What links to a record, per linking model and field, as `GET /api/v1/r/{model}/{name}/links` (contract 0106): counts of records the caller can see, each field's `on_delete` and a filter for `rangka_query` |
| `rangka_trash` | `model?`, `q?`, `uid?`, `limit?` (1–100), `before?` | Deleted records in Sampah, newest first, as `GET /api/v1/trash`; with `model` and `uid` one entry with its record and file names, as `GET /api/v1/trash/{model}/{uid}` (contract 0104). Only entries the caller could have read; hidden fields left out. Restore and purge are not tools |
| `rangka_dashboard` | `name`, `period?`, `from?`, `to?`, `outlet?` | Computed widgets, each with `drill` (contract 0122) |
| `rangka_pivot` | `model`, `rows?`, `cols?`, `values?`, `filter?`, `view?`, `tag?` | A pivot of the model's records as `GET /api/v1/pivot/{model}` (contract 0120): row and column keys, cells and totals; a saved pivot view gives its axes when none is sent |
| `rangka_report` | `name?`, `params?` | Without `name` the reports the caller may open (`GET /api/v1/reports`); with it the report run as `GET /api/v1/reports/{name}`, `params` as text (contract 0120) |
| `rangka_system_status` | — | The same as `GET /api/v1/system/status` |
| `rangka_changeset_propose` | `title`, `reason?`, `ops` (`create`, `replace`, `patch`, `delete` on a change-set path) | The change set, `status: proposed`, with risk and layers |
| `rangka_changeset_validate` | `id` | Validation result |
| `rangka_changeset_preview` | `id` | Dry-run result |
| `rangka_changeset_status` | `id` | Current state and history |
| `rangka_scripts` | — | The sandboxed scripts the site runs, with their limits, version, whether the owner switched one off in this organisation and its run figures, as `GET /api/v1/scripts` (contract 0108). Owner and head office. Read only |
| `rangka_patches` | — | The data patches of the installed modules and apps, in run order, with this organisation's record (when each ran and what it changed, or null while pending), as `GET /api/v1/patches` (contract 0134). Read only |
| `rangka_catalogue` | — | Every app, module and connector with its state for the site (`installed`, `available`, `not_in_plan`); per app the installed modules it `shares` and the modules it `adds` (contract 0035); per app and module the `extends` it declares on other units' model events (contract 0156) |
| `rangka_skills` | — | Rangka skills for AI agents: `{skills: [{name, description, source}]}` |
| `rangka_skill` | `name` | One skill: `{name, description, metadata, source, instructions, files}` |
| `rangka_skill_file` | `name`, `path` | One file of a skill: `{name, path, text}` |
| `rangka_approvals_list` | `state?` (`pending`, `approved`, `rejected`, `void`), `model?`, `name?` | Document approval requests, newest first, each with `can_decide` |
| `rangka_notices` | `unread?` | The caller's own inbox of kernel notices (contract 0066), newest 50, and the unread count. No tool creates a notice except a mention in `rangka_comment_add` and a new assignee in `rangka_assign` |
| `rangka_record_timeline` | `model`, `name`, `limit?`, `before?` | Everything that happened to the record, newest first (contract 0105), as `GET /r/{model}/{name}/timeline`: versions, status changes, comments, approvals, attachments and the caller's own notices |
| `rangka_comments` | `model`, `name`, `before?` | The record's newest 50 comments (contract 0103), as `GET /r/{model}/{name}/comments`. Needs read permission on the record |
| `rangka_comment_add` | `model`, `name`, `body` | Adds a comment, as `POST …/comments`; a mention `@[Name](user:<id>)` of a member who may not read the record is refused, and each mentioned member gets a notice. From the embedded assistant the comment's `author.kind` is `assistant` |
| `rangka_tasks` | `state?` (`open`, `closed`) | Tugas saya: the caller's own newest 50 assignments (contract 0113), as `GET /assignments` |
| `rangka_assign` | `model`, `name`, `assignees`, `due_on?`, `note?` | Hands the record to members who may read it, as `POST …/assignments`; each new assignee gets a notice. From the embedded assistant `assigned_by.kind` is `assistant`, the notice is inbox only and at most 5 an hour per organisation |
| `rangka_task_done` | `model`, `name`, `id` | Marks an open assignment done, as `POST …/assignments/{id}/done` |
| `rangka_repeats` | none | The auto-repeats you may list (contract 0144), as `GET /api/v1/repeats`; read only, a person sets a repeat up in the app (Ulangi) |
| `rangka_reminders` | `state?` (`pending`, `done`) | Your own reminders (contract 0145), as `GET /reminders`, with the kernel's `now` and your time zone |
| `rangka_remind` | `model`, `name`, `at`, `note?`, `whatsapp?` | Sets a reminder for yourself on a record you may read, as `POST …/reminders`; `at` is a wall time in your zone or RFC 3339. It can only remind the person the assistant acts for |
| `rangka_shared` | — | The records shared with the caller (contract 0151), newest 50, as `GET /shared`. Read such a record with `rangka_get_record`; a share never opens the records it links to and is never in `rangka_query` or `rangka_pivot` |
| `rangka_follow` | `model`, `name`, `follow` | Follows or stops following a record the caller may read, as `PUT` / `DELETE …/follow` |
| `rangka_tags_set` | `model`, `name`, `tags` | Replaces the record's tags, as `PUT …/tags`; needs write on the record |
| `rangka_approve` | `id`, `decision` (`approve` or `reject`), `reason?` (needed to reject) | Decides a document approval. A person's browser session only: agent and API-token callers get `human_required` |

Results come as `content: [{type: "text", text: <json>}]` plus `structuredContent`; errors set `isError: true` with
`{error: {code, message}}`.

On a model with `sensitive: true`, `rangka_get_record`, `rangka_query`, `rangka_record_versions`,
`rangka_record_timeline`, `rangka_trash` (with a `uid`) and `rangka_dashboard` (over a sensitive model) are written to
the owner's audit log with `via: mcp`, like the same reads over REST
([contract 0123](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0123-access-log-and-audit-export.md)).
When the entry cannot be written the tool answers `audit_failed`.

Tools follow the caller's model permissions, like REST.

There is deliberately **no tool to approve or apply a change set**: a person does that in the Console or the app.
`rangka_approve` is for document approvals only (contract 0007). The embedded assistant Zafdoz gets a narrower set:
the read tools, the change-set tools up to preview, `rangka_approvals_list`, `rangka_notices`, `rangka_comments`, `rangka_comment_add`, `rangka_tasks`, `rangka_assign`, `rangka_task_done`, `rangka_shared`, `rangka_follow`, `rangka_message_preview`, the catalogue and the skills; any other
tool is refused with `ai_forbidden`.

A browser session that views the app as a member
([contract 0152](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0152-impersonation-for-support.md))
gets only the tools annotated `readOnlyHint`, with the member's rights; any other tool answers JSON-RPC error `-32001`
with `data.code` `impersonation_read_only`, even when the view may save changes over REST.

The skills are the folders under [`skills/`](https://github.com/rangka-os/rangka-os/tree/main/skills) plus each app's
and module's `skills/`, in the Agent Skills format. Any harness can install them: see [Skills](/skills/).
