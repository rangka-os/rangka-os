# Change sets

A change set is the only way a running installation changes. The Console, the web app's **Ubah** mode, Rangka AI and
any REST or MCP client all propose the same thing — a diff of `.rk` files — and only a person can approve it. Reference: [changeset.rk](/reference/schema/changeset).

```json
{
  "title": "Nomor PO wajib untuk pelanggan grosir",
  "reason": "Pelanggan grosir mengirim purchase order",
  "ops": [
    {"op": "create", "path": "custom/customer.rk", "content": "model: customer\nfields: …"},
    {"op": "create", "path": "custom/sales_invoice.rk", "content": "model: sales_invoice\nfields: …"}
  ]
}
```

## Lifecycle

1. **Propose** — `POST /api/v1/changesets`. Ops are `create`, `replace`, `patch` (JSON Patch on the parsed file) or
   `delete` on paths such as `custom/<m>.rk`, `models/x_<m>.rk`, `flows/<f>.rk`, `dashboards/<d>.rk`,
   `themes/<t>.rk`, `layouts/<l>.rk`, `print/<p>.rk` and `print/<p>.html` (a site print format and its template; `patch`
   works on `.rk` files only), `config.rk`, `features.rk`, `system.rk`, `modules/**` or `apps/**`. The kernel computes the layers touched and the risk.
2. **Validate** — on a temporary copy, with the same checks as `rangka validate`. Failure ends as `invalid`.
3. **Preview** — a dry run: the SQL that would run, affected record counts, and the full before/after text of every file.
   When the change brings data patches (below), the kernel rehearses them and shows what each would change.
4. **Approve or reject** — only from `previewed`, by a person (a browser session) whose role is in
   `config.ai.approvers` (the owner always is). High risk needs the owner (403 `owner_required`). API tokens and AI
   tokens can never approve.
5. **Apply** — write the files, migrate, reload metadata live, audit, push a `changeset` event. Low-risk changes may
   auto-apply when `config.ai.auto_apply: low_risk`.
6. **Revert** — restore the previous file versions the same way.

## Risk

| Risk | When |
| --- | --- |
| High — owner only | `system.rk`, roles and permissions, `config.tax`, `config.ai`, money or stock fields, existing fields of document models, edits to existing module or app files, any delete |
| Medium | New overlay fields and rules, overlay approvals, overlay select `options` (high on a document model), new tables, flows, `features.rk`, `config.apps`, a site print format that adds or changes `related` or makes an XML file |
| Low | Themes, layouts, labels, dashboards (app and site `dashboards/<d>.rk`), overlays that only change `views` (form layout, list columns, kanban order), site print formats and templates (`print/`) |

A new table (model) without `permissions` stays medium but its reasons say so: every role has full access to it.
Ubah's "Tambah tabel" copies `permissions` from a sibling model to avoid that.

A company's own tables and automations live in the site company module (contract 0016): `models/x_<name>.rk` and
`flows/<name>.rk` in the site folder, layer 4. Ubah writes them there, never into `apps/` or a catalogue module, so a
module upgrade never touches them. Changing a company table is judged field by field, like an overlay.

## Data patches

A module or app version that needs its old records changed (a field split in two, a new link filled from a lookup)
ships `patches/<name>.rk`: flow steps with a `since` version
([contract 0134](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0134-module-data-patches.md)).

```yaml
# modules/contacts/patches/isi_panggilan.rk
name: isi_panggilan
since: 1.3.0
label: {id: Isi nama panggilan kontak lama}
steps:
  - {find_all: contact, where: "panggilan == ''", as: rows}
  - for_each: rows
    as: c
    do:
      - {update: c, set: {panggilan: "c.nama.split(' ')[0]"}}
```

- They run inside the migration that applies the change (or a package upgrade, or `rangka migrate`), once per
  organisation, in order (units after the units they require, then `since`, then name), and are recorded per
  organisation. A failing patch rolls the whole migration back; the old version keeps running.
- A patch writes only its own unit's models, never creates ledger or stock rows, and may not notify, call, wait or
  run another flow. Write its `find` so it selects only records it has not fixed yet: the preview runs it twice and
  warns when the second run still writes.
- Adding or editing a patch file is high risk (owner only). The preview's **Perbaikan data** panel shows what each
  patch would create, update and delete in this organisation, and a patch that fails there makes the change set
  invalid. Paket in the Console lists every patch and when it ran here.

Every transition is written to the audit log and shown in the Console with the diff.

## Scripts

A script is two files, `scripts/<name>.rk` and `scripts/<name>.js` (contract 0108, [Scripts](/concepts/scripts)). A
change set that adds, changes or removes either is high risk, and the code is replaced whole (`replace`, never
`patch`). Validation runs the validators' checks of the manifest and the code, then compiles each changed script with
the kernel's own engine; a script that does not compile is `script_compile`. Applying a change set that touches a
script the owner had switched off switches it on again in that organisation (audited `script.enabled`).

