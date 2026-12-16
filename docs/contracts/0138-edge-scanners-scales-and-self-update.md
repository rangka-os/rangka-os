# 0138 rangka-edge scanners, scales and self-update in the kernel

Status: implemented in rangka-os (10 Dec 2026) · Owner of the change: rangka-os (connector schema 0.5 `via: device`,
both validators, `/edge/config`, `device.read`, the heartbeat, the update setting per outlet, the web app's counter,
device page and Perangkat outlet) · Affects: rangka-connectors (`barcode_scanner`, `weighing_scale`), rangka-edge (it
already reads all of this: rangka-edge#9 and #10, `c073b43`) · Builds on: 0002 (connectors), 0003 (edge and devices:
devices are connectors), 0006 (edge-sync: §3 `device.read`, §4 `connectors`), 0030 (counter screen), 0058 (offline
outlet: §2 pairing, §4 events, §7 config, §11 heartbeat) · Issue: rangka-edge#9, rangka-edge#10

## Context

- **rangka-edge runs scanners and scales now.** Since rangka-edge#10 `rangka-edge serve` reads barcode scanners and
  weighing scales on the outlet's PC, answers the cashier screen on the same PC (`/v1/devices`, a long poll of
  `/v1/devices/events`, `POST /v1/devices/<scale>/read`) and queues every scan and every weight taken into a sale as
  a `device.read` event `{device, connector, trigger, data}`. The kernel only acknowledged `device.read`
  (`edgeAckKinds`): nothing started.
- **Devices are connectors (0003 §1), but the schema had no device trigger.** `via` knew `webhook`, `poll` and `mqtt`,
  and a trigger name could not carry a dot, so the connectors 0003 names (`scanner.scanned`, `rfid.tag_read`) could
  not be written.
- **rangka-edge waits for two keys of `/edge/config`.** It runs a scanner only when the site's device connectors
  (`connectors`, 0006 §4) list `barcode_scanner`, a scale only when they list `weighing_scale`, and a config without
  the list runs every device. Since rangka-edge#9 it updates itself from signed releases and holds an outlet at the
  version `update: {manifest_url, version}` names. The kernel sent neither.
- **The heartbeat already carries devices and update** (`devices[]`, `update`), and the kernel dropped both.
- **The cashier screen knew no scanner but the keyboard wedge and the camera**, and no scale.

## Decision

### 1. Device connectors (connector schema 0.5)

```yaml
name: weighing_scale
auth: {type: none}
triggers:
  - name: scale.weighed
    via: device
    emit: {mg: int(mg), value: value, unit: unit, stable: stable == true, item: item, qty: double(qty), uom: uom}
```

- `via: device` beside `webhook | poll | mqtt`: rangka-edge runs the trigger at the outlet. A trigger name may be
  `<device>.<event>` (one dot, each part snake_case) on a device trigger only.
- A device trigger has `name`, `label`, `via` and `emit`; `emit` is CEL over the read's `data`: its fields by name,
  `body` (all of it), and the kernel's own names, which win over a data key of the same name: `device` (the device's
  name on the PC), `outlet` (the paired device's outlet) and `edge` (its device code). There is no `for_each`, and
  `item` is not bound to the walk as on a webhook: a scale's `data.item` is the item it weighed. Without `emit` the
  data is the event.
- A connector with a device trigger is a **device connector**: every trigger is a device trigger, it has no actions
  and its `auth.type` is `none`. The kernel sends the whole file to the Edge and rangka-edge never holds the
  organisation's keys.
- Validator codes (both validators, same output):

| Code | When |
| --- | --- |
| `trigger_name_dotted` | a trigger that is not `via: device` has a dot in its name |
| `device_trigger_key` | a device trigger has another key (`every`, `action`, `for_each`, `verify`, `topic`, ...) |
| `device_connector_mixed` | a connector with a device trigger also has a webhook, poll or MQTT trigger, or actions |
| `device_connector_auth` | a connector with a device trigger has an `auth.type` other than `none` |

rangka-connectors ships the first two:

- `barcode_scanner`: `auth: none`, trigger `scanner.scanned` → `code`, `symbology` (the AIM identifier, else null).
- `weighing_scale`: `auth: none`, trigger `scale.weighed` → `mg` (a whole number), `value`, `unit`, `stable` (a check),
  and the sale line it went into: `item`, `qty` (a number in the item's selling unit), `uom` (null without an item).

`rangka connector test` and the repo's `tests/check_fixtures.py` read a device trigger's fixture as the read's data and
check it with the same emit.

### 2. `GET /edge/config`: `connectors` and `update`

```json
{"version": "cfg_…", "connectors": [{"name": "barcode_scanner", "version": "0.1.0", "rk": "…connector.rk text…"}],
 "update": {"manifest_url": "", "version": "v1.4.2"}, "outlet": {…}, "screens": […], "data_sets": […], …}
```

- `connectors`: the site's **installed** device connectors (installed as for every connector: a flow uses it, a
  notify channel names it, or `config.connectors` lists it), sorted, with their `version` and the file's text. It is
  always sent, empty when none is installed, so an outlet whose site installs neither connector runs no scanner and
  no scale (0006 §4, as rangka-edge reads it).
- `update`: present once the owner set the outlet's update setting (below). `version` empty = roll every signed
  release out as it comes; a version = hold the outlet at exactly that release. `manifest_url` empty = the Edge's own
  source (`update.json`, the release build's default). Both are part of the config `version`, so a change reaches
  the Edge on its next pull.
- The owner or head office sets it per outlet (`rk_edge_updates`, by org and outlet):

| Method | Path | |
| --- | --- | --- |
| GET | `/api/v1/devices/updates` | `{items: [{outlet, mode, manifest_url, version, updated_by, updated_at}]}`, owner or head office |
| PUT | `/api/v1/devices/updates/{outlet}` | `{mode: rollout \| hold, version?, manifest_url?}` → the setting; a person fully signed in as owner or head office (as pairing codes); 422 `unknown_outlet`, `update_invalid` (mode, a hold without a version like `1.4.2` / `v1.4.2` / `1.5.0-rc.1`, a version on a rollout, a manifest that is not `https://` or longer than 500); audited `device.update_set` |
| DELETE | `/api/v1/devices/updates/{outlet}` | 204: the outlet's devices follow their own source again; audited `device.update_cleared` |

### 3. `device.read` starts flows

`device.read {device, connector, trigger, data}` is mapped to the installed connector's device trigger: emit over
`data` (§1), then every installed flow with `on: <connector>.<trigger>` starts once, in the transaction that records
the event (`rk_hook_events`, audited `connector.event`, as a webhook event). The dedupe key is the edge event's own key:
a resend is `duplicate` and starts nothing, while the same code scanned twice is two reads. Refusals, stored like any
rejected event:

- `payload_invalid`: not `{device?, connector, trigger, data}`, `data` not an object or over 8 KB, `device` over 64;
- `unknown_connector`: the connector is not loaded, not a device connector, or not installed on the site;
- `unknown_trigger`: the connector has no device trigger of that name.

### 4. Heartbeat: `devices` and `update`

`POST /edge/heartbeat` keeps, beside the printers (0058 §11):

- `devices: [{name, driver, status, error, last_read_at}]`, at most 16: `driver` scanner | scale, `status` ok | error |
  disabled; anything else is kept as `unknown`; name cut to 64 bytes and error to 200 on a character boundary, as
  printers. 17 or more is `400 payload_invalid`.
- `update: {state, version, error, checked_at}`: `state` current | available | installed | committed | rolled_back |
  refused | error, anything else `unknown`; version 64, error 200.

Both are optional and stored only when sent (a browser sends neither); `GET /api/v1/devices` returns them in `status`.
Printers gain rangka-edge's real-time status (`paper`, `cover`, `online`, `checked_at`) in contract 0162 §1.
Pengaturan › **Perangkat outlet** (`#/pengaturan/perangkat`, owner and head office) shows the paired devices per outlet
with their last heartbeat (version, queue, printers, scanners and scales, update state) and the outlet's update form.

### 5. The cashier screen

- Pengaturan perangkat (`#/perangkat`, a paired device) gains **Pemindai dan timbangan**: on or off, rangka-edge's
  address and print token (the printer's: one rangka-edge per computer, shown here when the printer does not print
  through it), the devices rangka-edge runs (`GET /v1/devices`, name, kind, status, error) and the scale for items sold
  by weight. Kept in the browser (`rangka-devices`), like the printer.
- On, the counter long-polls `GET /v1/devices/events` (token header; the first poll takes the newest seq, so scans from
  before the screen opened never replay; a failure waits 1 s doubling to 15 s and the screen says rangka-edge is not
  connected). A `scanner.scanned` code goes the way of a typed or camera-scanned code (`findByBarcode`, add).
- An item **sold by weight** (its `sales_uom`, else `stock_uom`, is Kg, Gram or Ons, as rangka-edge reads it) tapped
  or scanned is weighed: `POST /v1/devices/<scale>/read {item, set: <catalogue model>}`; the answer's `qty` becomes a
  line of its own in that unit (never merged, never stepped; × removes it), priced `round(qty × price)` like any line.
  rangka-edge's refusal (its Indonesian message: weight not settled, scale offline, no reading, ...) shows as is and
  adds nothing.

## Decisions made while writing this contract

1. **Dotted trigger names, device triggers only.** rangka-edge already sends `scanner.scanned` / `scale.weighed` and
   0003 names `rfid.tag_read`; `on:` splits at the first dot, so `on: barcode_scanner.scanner.scanned` needs no new
   rule. Webhook paths and poll schedules keep plain names.
2. **A device connector is all-device, keyless and without actions.** The kernel sends the file to the Edge; a webhook
   trigger or an action in it would be run by nobody there, and a secret auth field would invite keys onto the PC.
   Device actions (printing, the cash drawer) are later work and will widen this rule when they come.
3. **`item` is not bound in a device emit.** On a webhook `item` is the `for_each` element; a device read is one event
   and the scale's data has its own `item`. Binding it would make `item: item` the whole read.
4. **Dedupe on the edge event key**, not on the emitted values as webhooks do: two scans of one code must start the flow
   twice, and the edge key already names one read exactly.
5. **No implicit outlet in the event.** A flow that needs the outlet maps `outlet` in its connector's emit; the two
   catalogue connectors keep exactly the outputs rangka-edge#10 names, so their fixtures are the reads as sent.
6. **`connectors` is always sent.** A site that installs neither connector gets `[]` and its Edges stop running
   scanners and scales: that is what 0006 §4 says the list means; "no list" stays the answer of older kernels only.
7. **The update setting lives per outlet in its own table**, not in `.rk`: it is an operational choice of the owner
   that changes between releases, not metadata. It is backed up with the org like the devices (`org_id`); no RLS, like
   its neighbours `rk_devices` and `rk_exceptions`. A row with an empty version is "rollout" (the mode is derived), so
   there is one source of truth.
8. **Only `https://` manifests from the kernel.** rangka-edge also reads `file:` (a USB stick), but that is a path on
   one PC and belongs in its own `update.json`, never in a setting for every device of an outlet.
9. **Weighing asks rangka-edge for the line**, so the qty is rangka-edge's own (whole grams, then Kg 3 decimals, Ons
   2, Gram whole). When rangka-edge has not pulled the item yet (`data_not_pulled`, `item_not_found`) and the screen
   knows the item's unit, it reads the weight alone and computes the qty the same way, so a fresh PC still sells.
10. **The scanner and scale settings sit on the paired device's page**, next to the printer, because the scale is a
    fact of that PC. The owner's per-outlet view (Perangkat outlet) shows status and the update setting only.
11. **The counter's scanner path needs no pairing.** Online without a paired device the counter still takes scans
    and weights from a rangka-edge on the same PC once the settings are on; the settings page itself is reached from
    a paired device, as the printer's.

## Limits

- 16 devices per heartbeat; 8 KB of read data; a manifest URL of 500 characters; a held version of the shape above.
- One scale per browser for items sold by weight.
- rangka-edge still decides every update itself: the signature, the version order (no downgrade, so a hold below the
  running version waits until a newer one is released) and its staged rollout percent.

## Consequences

- A site installs `barcode_scanner` and `weighing_scale` like any connector (a flow on them, or `config.connectors`);
  Edges then run their scanners and scales, and flows can count scans or weights per outlet.
- rangka-edge's config gains two keys; an older Edge ignores them.
- Owners see each outlet's devices for the first time in the app, with their scanners, scales and update state.

## Beside waves 1-10 (integration)

- **Scripts (0108).** A device read starts the device connector's flows, never a script: there is no `on:` for a
  device trigger, and the flow's writes run no event script (a flow's writes never do). A person's write of the same
  model runs it as usual. Test: `TestDeviceReadStartsFlowsNotScripts`.
- **IP allowlist (0114).** `GET`, `PUT` and `DELETE /api/v1/devices/updates` are member routes behind the
  organisation's allowlist. rangka-edge reads `/edge/config`, sends `device.read` and its heartbeat on its device
  token, which is no member's session, so the outlet's own network needs no entry in the office's list. Test:
  `TestDeviceUpdatesBehindIPAllowlistEdgeNot`.
- **Languages (0125).** The Perangkat outlet page and the counter's scanner and scale words go through `T()` with
  their English entries; the kernel's refusals of an edge event stay Indonesian like every machine-facing reason.
- **Device connectors in rangka-connectors.** `barcode_scanner` and `weighing_scale` of the rangka-connectors branch
  that adds them validate with this kernel (`make validate` and `make compare-python` with `CONN` pointed at it).

## Tests

- Validators: `kernel/testdata/broken-connectors/device_bad` (every code) and `device_ok` (nothing), in
  `broken-site.expected.txt`, Go and Python identical (`make compare-python`); rangka-connectors validates with no
  report.
- Go: `internal/connectors` `TestDeviceEmit`; `internal/server/edge_devices_test.go`: device reads start the flow once
  per read and not on a resend, a weight is recorded with its integer mg and qty, every refusal; `/edge/config` lists
  the installed device connectors (not the uninstalled one) and the update setting through PUT/DELETE with refusals and
  roles; heartbeat devices and update trimmed and refused past 16; `TestEventsUnknownKind` now expects a bare
  `device.read` refused.
- rangka-connectors: `tests/check_fixtures.py` and `rangka connector test` for both connectors.
- Web: `test/devices.test.js` (settings, units, rounding, requests, weigh with fallback, the long poll),
  `test/outletdevices.test.js`, `cartAddWeighed` in `test/counter.test.js`, the nav entry in `test/shell.test.js`;
  Playwright `test_counter_scanner_and_scale_through_rangka_edge` in `web/app/test_screens.py` against a fake
  rangka-edge: pairing, the device page, a scan, a refused and a good weight → a 1,234 Kg line at Rp 14.808 and a sale
  of Rp 19.808 with that qty and amount, then Perangkat outlet's status and hold/clear.
