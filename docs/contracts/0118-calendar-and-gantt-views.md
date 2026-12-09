# 0118 Calendar and Gantt views

Status: implemented in rangka-os (10 Dec 2026) · Owner of the change: rangka-os (`.rk` schema 0.5 and both validators,
saved views in the engine, web app list screen) · Affects: rangka-apps (models may add `views.calendar` or
`views.gantt`; nothing breaks without them: a model with a date field gets a calendar anyway), rangka-ai (Zafdoz may
write the new keys through change sets, and saved views over MCP may now have `view_type` `calendar` or `gantt`)
· Builds on: 0010 (row scope, row-level security), 0015 (change set preview), 0027 (field visibility), 0102 (saved
views), 0112 (the list screen's view kinds) · Issues: rangka-os/rangka-os#369 (calendar), #370 (Gantt), epic #336

## Context

- `views.default` already accepts `calendar` (schema 0.4 and 0.5, app and template `home.view`), but nothing reads a
  calendar: `web/app/list.js` has no renderer, the validators have no `views.calendar` key, and a saved view cannot be
  of that type (0102 "Later").
- Appointments (salon, clinic, workshop), bookings, rentals, deliveries and follow-ups are records with a date. Today
  they are a list sorted by date; nobody can see a week at a glance or move an appointment by dragging it.
- Projects, production orders and rentals need a timeline: bars from start to end, what waits for what, and moving or
  stretching a bar.

## Decision

### 1. `views.calendar`

```yaml
views:
  default: calendar
  calendar: {start: starts_at, end: ends_at, title: customer, color_by: service}
```

| Key | Meaning |
|---|---|
| `start` | Required. A `date` or `datetime` field: the day (and time) the record happens. |
| `end` | Optional. A field of the same type as `start`: the last day (date) or the end time (datetime). Without it a record is one day, or an hour long on a time grid. |
| `title` | Optional. The field shown on the event. Default: the model's title (`title_field`, else the name). |
| `color_by` | Optional. A `select`, `link` or `check` field: events with the same value share a colour. A select option's `tone` gives its colour; other values take one of eight colours by value. |

**Implicit calendar.** A model without `views.calendar` that has a visible `date` or `datetime` field gets the
calendar anyway, on the first such field in field order (no end, the model's title, no colours), unless it is a
submittable document (`is_submittable: true`): a document's dates (posting date, due date) are for the books, so it
shows a calendar only when it declares `views.calendar`. `views.calendar` picks another field, adds the end and the
colours.

### 2. `views.gantt`

```yaml
views:
  default: gantt
  gantt: {start: start_date, end: end_date, title: task_name, progress: done_pct, depends_on: after_task, group_by: project}
```

| Key | Meaning |
|---|---|
| `start`, `end` | Required. Two `date` or two `datetime` fields: the bar runs from start to end (a date end is the last day, inclusive). |
| `title` | Optional, as for the calendar. |
| `progress` | Optional. An `int`, `float` or `percent` field, 0 to 100: the filled part of the bar. |
| `depends_on` | Optional. A `link` field to this same model (the task this one waits for), or a `multilink` (0115) to this same model (each task it waits for). The chart draws an arrow from each such task's end to this task's start, and marks a task that starts before one it waits for ends. |
| `group_by` | Optional. A `select`, `link` or `check` field: rows are grouped in lanes under its values. |

There is no implicit Gantt: a timeline needs two dates and is a deliberate choice of the model.

`views.default` accepts `gantt` as well as `calendar` (model, app `home.view`, template `home.view`).

### 3. Validator (Go and Python alike, `make compare-python` identical)

| Code | Where | When |
|---|---|---|
| `unknown_field` | `views/calendar/<key>`, `views/gantt/<key>` | a key names no field of the model (with the usual "did you mean") |
| `not_date` | `views/calendar/start`, `…/end`, `views/gantt/start`, `…/end` | the field is not `date` or `datetime` |
| `date_mismatch` | `views/calendar/end`, `views/gantt/end` | start and end are of different types (one `date`, one `datetime`) |
| `bad_color_by` | `views/calendar/color_by` | not a `select`, `link` or `check` field |
| `not_numeric` | `views/gantt/progress` | not an `int`, `float` or `percent` field |
| `bad_depends_on` | `views/gantt/depends_on` | not a `link` or `multilink` field to this same model |
| `bad_group_by` | `views/gantt/group_by` | not a `select`, `link` or `check` field |
| `no_view` (warning) | `views/default` | `default: gantt` without `views.gantt`, or `default: calendar` on a model with neither `views.calendar` nor an implicit calendar (§1) (the list opens instead) |

The JSON schema requires `start` on `views.calendar` and `start` and `end` on `views.gantt`, and allows no other keys.

### 4. Moving a record is an ordinary update

Dragging an event or a bar, and the "Ubah jadwal" dialog, send `PATCH /api/v1/r/{model}/{name}` with the new start
(and end) values, exactly as the form would. Every check of an update applies: the caller's write grant and its `if:`,
row scope, read-only and computed fields, rules, workflow locks. A refusal puts the event back and shows the kernel's
message. The kernel has no calendar or Gantt endpoint.

- **Moving** keeps the length: the start goes to the new day (a datetime keeps its time of day, or takes the hour slot
  it was dropped on in the week and day views) and the end moves by the same amount.
- **Resizing** a Gantt bar changes only its start (left edge) or only its end (right edge), in whole days, never past
  the other edge.
- A `date` value is sent as `YYYY-MM-DD`, a `datetime` as RFC 3339 UTC (`2026-12-10T02:00:00Z`), which is how the kernel
  stores and answers it; the web app shows datetimes in the browser's time zone.
- The view is **read only** (no dragging, no "Ubah jadwal") while a change set is previewed (0015), when the caller may
  not write the model (`can.write` false in meta), when the start or the end is `read_only` or computed (the kernel would
  drop the value), and, for the Gantt, under 768px (#370 scope 2).

### 5. Reading: the list request the viewer could send

Both views load records through `GET /api/v1/r/{model}`, so row scope (0010), the read grant's `if:` and field
visibility (0027) apply as on the list. The calendar adds a clause for the visible range to the list's filter (quick
filters, the saved view's filter and a route filter are and-ed with it as on the list):

```
start != '' && start < '<day after the last visible day>' && (start >= '<first visible day>' || end >= '<first visible day>')
```

(the `end` part only when there is an end; dates compare as ISO strings). For a `datetime` start the
bounds are widened by a day each side, because stored values are UTC, and the browser keeps the events that fall in the
visible local days. The Gantt loads every matching record (the quick filters narrow it, a project for example). Both
ask for at most 500 records and say so when there are more ("Menampilkan 500 dari n data. Persempit dengan filter.").

A field hidden from the viewer is not in their meta, so a calendar or Gantt whose `start` (or the Gantt's `end`) is
hidden is not offered to them; a hidden `end`, `title`, `color_by`, `progress`, `depends_on` or `group_by` is left out
of what they see.

### 6. Web app

- The view switcher gets **Kalender** (when the model has `views.calendar` or an implicit calendar, §1) and **Gantt**
  (when it has `views.gantt`), after Papan. `views.default: calendar` or `gantt` opens there. Search, the quick filters,
  "Ditugaskan ke saya" and the saved view picker work as on the other views; Urutkan and Kolom are not shown.
- **Kalender:** Bulan, Minggu and Hari, with Sebelumnya, Hari ini and Berikutnya and the period as the heading. Bulan is
  a six-week grid from Monday; a day shows three events and "+n lainnya", which opens that day. Minggu and Hari show a
  time grid (hour rows) for datetime events, with date events in the "Sepanjang hari" row above it; for a date start
  they show the days only. Under 768px Minggu is a list of the week's days and Bulan shows a count per day (tapping a
  day opens it). The mode is kept per person with the list's settings (`cal`); the calendar opens on today.
- **Gantt:** a lane per `group_by` value (the person may pick another select, link or check field, or none, under
  "Kelompok: …"), rows by start then title, a day ruler with the scale Hari, Minggu or Bulan (kept as `scale`), today's
  line, progress fill, dependency arrows, and a mark and a screen reader note on a task that starts before the one it
  waits for ends. Records without a start or an end are listed under "Belum dijadwalkan" without a bar.
- **Keyboard and touch:** every event and bar is focusable; Enter opens the record. Where the view is not read only
  (§4), each one has a button "Ubah jadwal <title>" that opens a dialog with the start and end (date, or date and
  time) and saves the same `PATCH`. Arrow keys in the dialog's inputs work as in any date input.
- Event and bar labels carry the title, the dates (and the progress) for screen readers; colours are never the only cue
  (the legend names the `color_by` values).

### 7. Saved views

`rk_views.view_type` (0102 §3) takes `calendar` and `gantt` too; nothing else in the table changes.

- A **Gantt** view keeps its lane field in `group_by`, checked on save as for the group view (a select, link or check
  field, or `status`, seen by the saver; 0102 §4.2) and dropped for a viewer who cannot see it (0102 §4.3). An empty
  `group_by` on a Gantt view means the model's own `views.gantt.group_by`.
- A **calendar** view keeps no extra settings: its date field comes from the model, the mode (Bulan, Minggu, Hari) and
  the visible period are the person's.
- Applying a saved calendar or Gantt view on a model that no longer offers that view opens the list instead, as an
  unknown view type does today.
- **Tree** (0112 §7) is a `view_type` too: the tree view of a tree model can be saved like the others (its filter and
  sharing; it has no other settings). A `tree` view is refused (`bad_value` on `view_type`) on a model without
  `tree:`, and reads back as `list` once the model stops being a tree.
- REST, MCP (`rangka_views`, `rangka_query view`) and the web picker need no other change.

## Decisions made while implementing

1. **`title` is optional** although the issue lists it with the required keys: every model already has a title
   (`title_field`, else the name), and the kanban treats `title` the same way.
2. **The implicit calendar uses the first visible date or datetime field** in field order. Offering a "date field"
   picker would need a new saved view column for a choice `views.calendar.start` already makes.
3. **No implicit calendar on submittable documents.** An invoice's posting date is bookkeeping, not a schedule; giving
   every document list a Kalender tab crowded the list bar (it no longer fit one row at 1280 px) for little use. A
   document that is scheduled (a delivery order) declares `views.calendar`.
4. **`depends_on` is a link or a multilink to the same model.** Built as one link; once multilink fields landed
   (0115), a `multilink` to the same model is accepted too and draws one arrow per task it names (late when the task
   starts before any of them ends). Nothing else changes: the chart reads the list's value, a list of names.
5. **The calendar's mode and period, and the Gantt's scale, are personal settings** (localStorage, as the board field
   is), not saved view columns: 0102 promised "new `view_type` values; nothing else changes", and a shared "this week"
   view would show a different week tomorrow anyway.
6. **A Gantt view stores its lane in `group_by`**, the column the group view uses, because the kernel's check for it
   (select, link, check or status; seen by the saver) is the same.
7. **Moves keep the length; resizes are whole days.** Minutes are kept when a datetime moves by days; a drop on an hour
   slot sets the hour and keeps the minutes. Finer moves are typed in "Ubah jadwal".
8. **No range endpoint and no SQL push-down:** the calendar's range is a CEL clause on the ordinary list, so it is
   budgeted (0088) and scoped like every filter. A datetime range is widened by a day to stay correct across time zones.
9. **500 records at most per load**, against the board's 200: a month of appointments in a busy salon passes 200.
10. **Colours:** a select option's `tone` (ok, warn, bad, info, muted) when it has one, else one of eight palette colours
   chosen by the value's position (select) or by a hash of the value (link, check), so a value keeps its colour
   between months.
11. **The week starts on Monday**, as in Indonesian calendars and ISO 8601.
12. **`no_view` is a warning, not an error:** the web app falls back to the list, so nothing breaks; kanban keeps its
    current behaviour (no such check).

## What stays out

- Dependency types other than finish-to-start, critical path and automatic rescheduling of dependants (a flow can
  do that on the update).
- Recurring events, drag to create, and resizing calendar events (the end is changed in "Ubah jadwal").
- Calendar subscriptions (iCal feeds) and Gantt export to an image or PDF.
- Saving a "date field" or a mode in a saved view (decisions 2, 5).

## Consequences

- rangka-apps can declare `views.calendar` on appointments, bookings and visits and `views.gantt` on project tasks,
  production steps and rentals; models with a date field already get a calendar.
- Every drag is a normal update: approvals, workflows, rules and the change history (0101) see it like a form save.
- The view switcher shows one more tab (Kalender) on every model with a visible date field that is not a submittable
  document.

## Tests

- Validators: `testdata/calendar-gantt` (valid: both keys, an implicit calendar, a document with `views.calendar`) and
  `testdata/broken-calendar-gantt` (every new code) in `make compare-python` and the `meta` golden test.
- REST (`internal/server`, Postgres): an appointment model with outlet row scope: the calendar's range filter returns
  only the caller's outlet's appointments in the range (datetime and date), a reschedule `PATCH` of start and end
  succeeds on one's own and is refused on another outlet's; a project task model: a Gantt move and a resize, a
  read-only start dropped; saved views of type `calendar` and `gantt` (the lane in `group_by`, checked and dropped when
  hidden), and an unknown type still refused.
- Web: node tests for the calendar and Gantt helpers (specs, implicit calendar, ranges, the range clause, moves,
  resizes, layout, lanes, dependencies, colours, availability, prefs, saved view bodies); Playwright
  `test_calendar_appointments` (appointments show in Bulan, Minggu and Hari, a drag and "Ubah jadwal" reschedule, a
  sales rep sees only their own) and `test_gantt_project_tasks` (tasks render in lanes with arrows, a bar moves and
  resizes; read only at 400 px).
