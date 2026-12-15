# {{NAME}}

A [Rangka OS](https://rangka-os.github.io/rangka-os/) project (template: {{TEMPLATE}}). Everything that
describes the business is a `.rk` file:

| Folder | What | Who changes it |
| --- | --- | --- |
| `modules/` | Building blocks (contacts, catalogue, pipeline, invoicing, stock, …): models, flows, roles | Upgraded as a whole; don't edit |
| `apps/` | Ready apps (CRM, jasa_proyek, fnb_cabang) that pick modules; `site/config.rk` installs them | Upgraded as a whole; don't edit |
| `site/` | Your company layer: `config.rk`, `features.rk`, `system.rk`, `themes/`, `layouts/`, `custom/` overlays | You, the Console or Rangka AI, through change sets |
| `connectors/` | Integrations such as WhatsApp Business | Upgraded as a whole |
| `fixtures/` | Data loaded by `npm run seed` | You |

## Run it

```bash
npm install
npm run db       # Postgres 16 in Docker on port 54329 (or point DATABASE_URL in .env at your own)
npm run setup    # validate, create tables, load fixtures, create the owner account
npm run dev      # http://localhost:8080/console/  ·  API /api/v1  ·  MCP /mcp
```

`npm run dev` uses `--dev-open`: every request acts as the owner, for your own machine only. It also uses
`--watch`: saving a `.rk` file reloads the app; a file with errors is refused and the last good version keeps running.
`npm start` serves with sign-in (Rangka ID): the owner account is in `.env`.

## Change things

Edit a file under `site/`, then `npm run validate`. Start a new file with `npx rangka new model x_<name>` (or
`new flow`, `new report`, `new module`): it writes a commented file that validates. To add a field to a model, write an overlay in
`site/custom/<model>.rk` (fields start with `x_`) rather than editing `modules/` or `apps/`. See the
[docs](https://rangka-os.github.io/rangka-os/concepts/organisation).

Rangka OS is a v0 preview: not for production data yet.
