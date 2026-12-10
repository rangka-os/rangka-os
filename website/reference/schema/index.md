# .rk schemas

Every kind of `.rk` file, generated from `schema/0.5`.

| Kind | Lives in | What it is |
| --- | --- | --- |
| [app.rk](./app) | `apps/<app>/app.rk` | What a customer installs (apps/&lt;name&gt;/app.rk): the modules it uses, connectors, roles, menu, dashboards, home and onboarding |
| [app-overlay.rk](./app-overlay) | `<site>/custom/app.<app>.rk` | Company layer for an app's menu, in &lt;site&gt;/custom/app.&lt;app&gt;.rk (contract 0049): the company's words for the app's menu groups and sub-menus |
| [changeset.rk](./changeset) | `sent to /api/v1/changesets (not a file on disk)` | A proposed change to metadata: the only way Rangka AI (and the Console) changes a running installation |
| [config.rk](./config) | `<site>/config.rk` | Layer 4: defaults for an organisation (company) |
| [connector.rk](./connector) | `<connector>/connector.rk (rangka-connectors)` | Layer 3: an integration (rangka-connectors/&lt;name&gt;/connector.rk): how to authenticate, the events it triggers and the actions flows can call. |
| [dashboard.rk](./dashboard) | `apps/<app>/dashboards/<name>.rk` | A dashboard file: apps/&lt;app&gt;/dashboards/&lt;name&gt;.rk |
| [features.rk](./features) | `<site>/features.rk` | Layer 4: plans and the entitlements they grant (apps, capabilities, limits) |
| [flow.rk](./flow) | `modules/<module>/flows/<name>.rk (apps may add glue flows)` | Durable flow: steps run in order on an event or a schedule, through the queue. |
| [import.rk](./import) | `modules/<module>/imports/<name>.rk` | Turns the rows of an uploaded CSV or XLSX file into records of one model (contract 0012). |
| [layout.rk](./layout) | `<site>/layouts/<name>.rk` | Layer 6: the app shell and pages built from UI blocks |
| [letterhead.rk](./letterhead) | `<site>/letterhead.rk or <site>/letterheads/<org>.rk` | Rangka letterhead |
| [lock.rk](./lock) | `` | rangka.lock: which package versions this site may load, pinned by content tree (contract 0004 §3) |
| [mapping.rk](./mapping) | `modules/<module>/mappings/<name>.rk or <site>/mappings/<name>.rk (replaces the module one of that name)` | Which field of a connector's trigger event (or action output) goes into which field of a model, with value maps and an upsert key: mappings/&lt;name&gt;.rk in a module, an app or the site (contract 0081) |
| [message.rk](./message) | `modules/<module>/messages/<name>.rk or <site>/messages/<name>.rk` | A message a notify step sends (contract 0116 §5): messages/&lt;name&gt;.rk in a module, an app or the site |
| [message-overlay.rk](./message-overlay) | `<site>/custom/message.<name>.rk` | Company layer for a message, in &lt;site&gt;/custom/message.&lt;name&gt;.rk (contract 0116 §7): the company's words for its subject and body |
| [model.rk](./model) | `modules/<module>/models/<model>.rk` | Rangka model |
| [module.rk](./module) | `modules/<module>/module.rk` | A reusable business unit (modules/&lt;name&gt;/module.rk): models, rules, flows and roles |
| [overlay.rk](./overlay) | `<site>/custom/<model>.rk` | Company layer (layer 4): fields, rules and view tweaks an organisation adds to an app model, in &lt;site&gt;/custom/&lt;model&gt;.rk |
| [portal.rk](./portal) | `` | One customer-facing page of a module, portal/&lt;name&gt;.rk (contract 0073, 0109, 0130). Built types: document, order_page, catalogue, intake, booking. |
| [print.rk](./print) | `modules/<module>/print/<name>.rk or <site>/print/<name>.rk` | Rangka print format |
| [process.rk](./process) | `apps/<app>/processes/<name>.rk, modules/<module>/processes/<name>.rk or <site>/processes/<name>.rk` | Rangka process |
| [report.rk](./report) | `modules/<module>/reports/<name>.rk, apps/<app>/reports/<name>.rk or <site>/reports/<name>.rk (replaces the unit one of that name)` | A report: reports/&lt;name&gt;.rk in a module, an app or the site (contract 0120) |
| [rkpkg-manifest.rk](./rkpkg-manifest) | `` | rkpkg/manifest.json, the first entry of a .rkpkg archive (contract 0004 §1) |
| [role.rk](./role) | `modules/<module>/roles/<role>.rk or apps/<app>/roles/<role>.rk` | A role an app defines (apps/&lt;app&gt;/roles/&lt;role&gt;.rk) |
| [screen.rk](./screen) | `modules/<module>/screens/<name>.rk` | A work screen a module ships in screens/&lt;name&gt;.rk (contract 0030): one staff job on a phone or tablet, rendered by the web app from one of seven types |
| [system.rk](./system) | `<site>/system.rk` | Layer 2: which backend capabilities are on and which driver serves each |
| [template.rk](./template) | `templates/<name>/template.rk (0.4, deprecated: now apps/<app>/app.rk)` | A starting point for a new installation: the apps to install, connectors, roles, fixtures and onboarding questions. |
| [theme.rk](./theme) | `<site>/themes/<name>.rk` | Layer 6: colours, type and density for an installation or one organisation |
| [translation.rk](./translation) | `modules/<module>/translations/<language>.rk, apps/<app>/translations/<language>.rk or <site>/translations/<language>.rk` | The English words for a unit's or the company's Indonesian texts (contract 0125 §4): translations/&lt;language&gt;.rk in a module, an app or the site |
