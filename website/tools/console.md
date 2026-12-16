# Rangka Console

The control pane of Rangka OS: one place that knows every mapping of an installation, for maintenance and for
reviewing changes. It ships in `rangka-os/web/console` and is served by the kernel at `/console/`.

| Screen | Shows |
| --- | --- |
| Ringkasan | Health of every layer as a stack (OK / warning / off), version, uptime, recent change sets and audit entries, live events |
| Kapabilitas sistem | One card per capability — database, cache hit rate, queue (jobs by state), scheduler (next and last run), realtime connections, Rangka ID and OIDC clients, notify channels, files, search — plus `system.rk` source |
| App & model | Apps → models, dashboards, flows, roles; fields, views with a form preview, rules, permissions, which capabilities a model uses, the company-layer overlay, and the `.rk` source with line numbers |
| Proses | The [process canvas](/guide/process-canvas) of each process; an edit in the side panel becomes a change set |
| Change set | Lifecycle steps, a readable diff of every file, validation, preview SQL and affected records, risk and layers, history; validate, preview, approve, reject, apply and revert buttons per state. **Usulkan perubahan** proposes a change to any layer 2–6 file |
| Konektor | Installed connectors (and, from the catalogue, the ones not installed yet): health, triggers, actions, where they are used. **Kunci** sets or removes each auth field with the `db` secrets driver; it shows set or not, the last 4 characters of long values and who set them, never a value ([contract 0017](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0017-connector-secrets.md)) |
| Organisasi & member | Plan with usage bars, config defaults, members with roles and two-factor status |
| Tampilan | Theme tokens in light and dark (overrides marked, derived dark values noted), a preview of the layout shell |
| Audit log | Every write and change-set transition, filterable by kind, actor and organisation; kept for `audit.retention_days` ([Audit log](/concepts/capabilities#audit-log)) |
| Monitor job | Every queue job with counts per state, filters (state, kind, queue) and a search; a job's attempts and errors, its arguments and result, the request that queued it; **Ulangi job** replays a dead-lettered job ([contract 0131](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0131-error-log-job-monitor-and-telemetry.md)) |
| Log galat | What failed in the organisation, grouped by cause: requests that answered 5xx, flows that failed, jobs that failed, each with its request id; search by message, flow, route or request id; **Tandai selesai**. Owner only |
| Profil permintaan | **Mulai merekam** for 5 to 30 minutes, then open the slow screen: every signed-in request of the organisation is recorded with its route, status, time and SQL statements (values are never recorded). Per recording: the routes, the heaviest statements across requests, and each request with its statements in order and the ones that ran many times (the N+1 sign). Owner only ([contract 0155](https://github.com/rangka-os/rangka-os/blob/main/docs/contracts/0155-request-profiler.md)) |

The screens sit in a Frappe-style sidebar grouped by layer, with ⌘K search. When the kernel runs the AI sidecar,
**Tanya Zafdoz** (⌘J) opens [Zafdoz](/guide/assistant) here too; a change Zafdoz proposes opens on the Change set screen,
where a person approves it.

Run it against a kernel (sign in with your Rangka ID), or with no kernel at all in demo mode:

```bash
cd rangka-os/web/console && python3 build_demo.py     # regenerate demo data from the real .rk files
cd .. && python3 -m http.server 8000                   # http://localhost:8000/console/?demo=1
```
