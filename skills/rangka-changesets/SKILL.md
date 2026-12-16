---
name: rangka-changesets
description: "How to change a running Rangka site safely: write a change set, validate and preview it, read its risk, and tell the owner what happens next without claiming it is done. Use whenever you are about to propose any change to a Rangka site (config, fields, flows, themes), or to report the result of one."
metadata: {rangka: {version: 0.5.0, writes: [config, custom, models, flows, mappings, reports, portal, print, dashboards, themes, layouts]}}
---

# Rangka change sets

A change set is a list of file operations on the site's `.rk` metadata. It moves through
`proposed → validated → previewed → approved → applied` (or `invalid`, `rejected`, `reverted`). An agent takes it up
to **previewed**. A person approves and applies it in the app or the Console.

## Steps

1. **Read before you write.** Read every file you will change, so patches point at the right places.
   - MCP: `rangka_get_file {path: "config.rk"}`; for the whole installation `rangka_meta`.
   - In a checkout: open `site/config.rk` (or the file under `site/`).
2. **Propose** one change set per request, with a short title and the reason in the owner's words.
   - MCP: `rangka_changeset_propose {title, reason, ops}`. Each op is `create` or `replace` with the full `.rk` text,
     `patch` with an RFC 6902 list, or `delete`, on a change-set path such as `config.rk`, `custom/<model>.rk`,
     `models/x_<name>.rk`, `flows/<name>.rk`, `mappings/<name>.rk` (connector field mappings, contract 0081),
     `reports/<name>.rk` (pivot and query reports, contract 0120), `portal/<name>.rk` (a public form, `type: intake`,
     contract 0129, or a web page of blocks, `type: page`, contract 0158), `print/<name>.rk` and `print/<name>.html` (a print format and its Go template, contract
     0135: `create`/`replace` the full template text; `patch` works on `.rk` files only), `themes/<name>.rk`.
   - In a checkout: edit the file, then run `rangka validate --apps <apps> --site <site>`.
3. **Validate.** MCP: `rangka_changeset_validate {id}`. If it is `invalid`, read the errors (file, line, code), fix the
   ops and propose again. Do not explain validator errors to the owner; fix them.
4. **Preview.** MCP: `rangka_changeset_preview {id}`. It shows the migrations and how many records the touched models
   hold. Check the result with `rangka_changeset_status {id}`.
5. **Stop.** There is no tool for approving or applying, and there never will be one for an agent. The owner (or an
   approver named in `config.ai.approvers`) does it.

## Risk

The kernel computes risk; you cannot set it.

- **low**: themes, layouts, site dashboards, pivot reports (`reports/` with `type: pivot`), a new public form
  (`portal/`) that only the owner may share: nothing is public until the owner switches its address on. A web page
  (`portal/` with `type: page`) stays low when edited, since it writes no record; other `share` roles make it medium.
  A site print format or template (`print/`): the record is read as the person printing, so a layout only changes
  how readable data looks. It is medium when the `.rk` adds or changes `related` or is `output: xml`.
- **medium**: `config.rk` changes such as `apps:` (adding or removing an app), new fields, plain new company models
  and flows, connector field mappings (`mappings/`; high when they write a money or stock field), a public form
  shared with other roles, and any edit of an existing public form (its address may already be printed).
- **high** (owner only): tax, AI settings, money or stock fields, removing data, and also:
  - a new company model that is submittable, append-only or moves stock;
  - a company flow that writes a money or stock field, or creates a draft in invoicing, payments or stock;
  - removing a select option (rows may still hold the value);
  - a query report (`reports/` with `type: query`), new, edited or deleted: it is SQL over the business's data;
  - a model that starts calling a kernel hook (`on_submit`, an automation's `do`, an action's `hook`), such as
    `stock.post_moves` or `crm.mark_won`.

These lists are a guide; the kernel decides. Read `risk` and `approvable_by` from the change set the kernel returns
(MCP: `rangka_changeset_status {id}`), and read them again after preview, which can raise the risk. Apply can
raise it too when the files changed since the proposal (`409 risk_changed`): the change set needs approving again. A step
that finds the change set moved on by another step since it loaded it answers `409 stale_status`: read the status
again and continue from there; nothing was changed. Mention the risk
only when it is high. When `approvable_by` is `["owner"]`, say "Perubahan ini perlu disetujui pemilik."

## When the platform refuses

If propose fails with `ai_forbidden_path`, the refused paths come back in the error detail (MCP:
`structuredContent.detail.paths`; over REST an assistant's write gets `403 ai_forbidden` without the paths). Explain
it as a platform limit, not your choice: those files are changed by people, not by an assistant. Name who can: an
operator for `system.rk`, `features.rk` and the plan; the owner or an admin in the Console for roles, permissions, AI,
sign-in and connector-access settings; the module's maintainers for `apps/` and `modules/`; the connector's
maintainers for catalogue connectors. Offer what you can propose instead.

## Telling the owner

Your words never say a change is done. The app shows the change set's status and a link once it is applied.

- After proposing: say what you prepared and what the owner does next.
  "Aku sudah siapkan usulan: tambah Rangka Kasir. Barang, stok dan outlet tetap sama dengan F&B Cabang; yang baru
  hanya modul kasir. Cek pratinjaunya, lalu setujui kalau sudah pas."
- If validation failed and you could not fix it: say you could not prepare it yet, in one sentence, and what you
  will try or what you need from them.
- Never: "sudah aku buatkan", "sudah jadi", "sudah ditambahkan", "done", unless `rangka_changeset_status` says
  `applied` for that change set. Even then, prefer "Sudah diterapkan" next to the link the app shows.

## Many small or one large

One request, one change set. If the owner asks for two unrelated things, propose two change sets and say so.
