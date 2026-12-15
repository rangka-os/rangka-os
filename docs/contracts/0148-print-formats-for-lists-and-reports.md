# 0148 Print formats for lists and reports

Status: implemented in rangka-os (16 Dec 2026) · Owner of the change: rangka-os (kernel docprint and REST, web app) ·
Affects: nothing in rangka-apps (no `.rk` key, no schema change; a site's existing `letterhead.rk` heads the pages) ·
Builds on: 0008 (print formats, letterheads, Chromium PDF), 0024 (list export), 0018 (list totals), 0027
(`hidden_for`), 0010 (row scope), 0057 (`pdf_month`), 0102 (saved views), 0120 (pivots and reports), 0123 (access
log) · Issue: rangka-os/rangka-os#391 (part of #338)

## Context

- A list downloads as CSV or Excel (0024); a pivot or a report also as `html` and `pdf` (0120 §6), but that page is
  a bare table: no letterhead, no word on which rows it holds, `Per <date>` as the only line under the title.
- Managers print a receivables list or a sales report to sign, file or hand to a bank. They want the company's
  letterhead on it, the filters that chose the rows (otherwise a printed "Piutang" is ambiguous), the totals, and
  on a long list the column names on every page.
- Documents already print through the kernel's Chromium with the org's letterhead (0008); the export endpoints
  already apply every read rule (export grant, row scope, conditional grants, hidden fields, limits). This contract
  joins the two: no new data path and no new permission.

## Decision

### 1. Endpoints

| Method | Path | New |
| --- | --- | --- |
| GET | `/api/v1/export/r/{model}?…&format=html\|pdf` | `format` gains `html` (the printed page) and `pdf` (that page through Chromium) |
| GET | `/api/v1/export/pivot/{model}?…&format=html\|pdf` | the page of §2 instead of 0120's bare table |
| GET | `/api/v1/export/reports/{name}?…&format=html\|pdf` | the page of §2 instead of 0120's bare table |

Every other query parameter is the one the CSV takes (`q`, `filter`, `sort`, `view`, `assigned_to`,
`descendants_of`, `ancestors_of`, `columns`; a pivot's axes; a report's `p.<param>`), and chooses exactly the same
rows and columns. `format=csv` and `format=xlsx` are unchanged byte for byte. An unknown `format` is
`400 bad_request` before any row is read.

### 2. The page

One HTML document, the PDF's source, rendered by `docprint.SheetPage`:

1. **Letterhead.** The caller's org letterhead (`Registry.Letterhead`, the same block, logo and fallback to the
   org's legal name as a document print, 0008 §2). An org with neither a legal name nor a logo prints none.
2. **Title.** The model's label (a list), `Pivot <label>` (a pivot), the report's label.
3. **Filters** (§3), as label and value pairs under the title.
4. **Notes**, one line: how many rows; a pivot's date (`Per 2026-12-16`) and `Dari <n> data`; every cut (§5).
5. **The table.** `thead` holds the header row(s) and is `display: table-header-group`, so Chromium (and a browser's
   own print) repeats it at the top of every page. `tfoot` holds the totals line and is `display: table-row-group`, so
   the grand total prints once, after the last row, not at the foot of every page. A row never splits across pages.
6. **Footer line.** `Dicetak 16 Des 2026 14.05`, in the org's time zone.

A4 landscape, 10 mm margins; the document print's tokens and fonts (0008 §3). Cells read as the list shows them:
an option's label, a link's title (0024 §5, its code when the caller may not read the linked record), `Ya`/`Tidak`,
the computed status in the list's words, numbers grouped the Indonesian way (`1.250.000`), `Rp` on currency columns,
`%` on percent columns of a list. The page carries the print CSP (`default-src 'none'; img-src data:; style-src
'unsafe-inline'`) as a header and as a meta tag (the PDF is rendered from a `file://` copy): no script, the logo as a
`data:` URI. Every text is HTML-escaped.

### 3. Filters shown

Each filter is worded, one line per clause of a top-level `&&` (the shape the web app's quick filters, view rows and
drills write):

| Clause | Printed |
| --- | --- |
| `f == v` | `<label>` `<value>` |
| `f != v` | `<label>` `bukan <value>` |
| `f > v`, `>=`, `<`, `<=` | `<label>` `> <value>`, `≥`, `<`, `≤` |
| `f in [a, b]` / `!(f in [a, b])` | `<label>` `a, b` / `bukan a, b` |
| `f.has_any([a, b])` | `<label>` `salah satu dari a, b` |
| `f.contains('x')` | `<label>` `memuat “x”` |
| `f == null` / `f != null` | `<label>` `(kosong)` / `terisi` |

`f` is a field of the model (not a table or password) or a system column (`name` → Nomor, `status`, `docstatus` →
Status dokumen, `created_at`, `modified_at`, `created_by`); values as in §2. A filter with any other clause (an `||`, a
path such as `customer.city`, a function, a comparison of two fields) is printed **as written**, whole, as one
`Filter` line (cut at 300 characters with `…`), so nothing that chose the rows is ever left off the page.

Besides `filter`: a saved view prints `Tampilan <name>` and its own filter rows and filter (worded the same); `q`
prints `Cari`; `assigned_to=me` prints `Hanya: Ditugaskan ke saya`; `descendants_of` / `ancestors_of` print `Di bawah` /
`Di atas` with the record's title; a list's `sort` (or the view's) prints `Urutan: <label> (naik|turun)`. A pivot adds
`Baris`, `Kolom` (with the grain: `Tanggal per bulan`) and `Nilai` (`Jumlah Upah, Jumlah data`); a query report prints
each parameter it ran with (`Per tanggal 2027-12-31`).

### 4. Totals

- **List.** The totals line sums every column of type `currency`, `int`, `float` or `percent` (the web list's report
  footer sums the same, contract 0018; a `money` Decimal is not summed) over **every exported row**, also past the
  print cut of §5. Its first cell reads `Total semua <n> baris`; when the first column is itself summed, that cell
  keeps the sum and the notes say `Total menghitung semua <n> baris`. No summable column, or no row: no totals line.
- **Pivot.** The column totals and the grand total (0120 §2), unchanged.
- **Query report.** The report's totals line (0120 §3), unchanged.

The list's CSV and XLSX gain no totals line (0024 §4 unchanged: a spreadsheet sums for itself).

### 5. Permissions and limits

Exactly those of the CSV, because the page is built from the same call:

- A list needs the model's `export` grant on top of `read`; a conditional export grant (`if:`) is evaluated per row
  (0024 §2). A pivot and a report need an export grant without `if:` on every model they read (0120 §6).
- Row scope (0010), the read grant's `if:` and `hidden_for` (0027) apply: a column hidden from the caller is not on
  the page and is not summed.
- Each download writes the access-log entry the CSV writes (0123), with `format: "html"` or `"pdf"`.
- A list holds at most 50 000 rows (0024 §1, `X-Export-Truncated`); the **printed** list holds the first 10 000 of
  them (`ListPrintMax`, as a query report's 10 000 rows, 0120 §9) and says so (`Yang dicetak hanya 10.000 baris
  pertama; unduh Excel untuk semuanya`); a cut at 50 000 also says so (`Data dipotong pada 50.000 baris; persempit
  filternya`).
- A PDF counts toward the plan's `pdf_month` (0057 §1) like a document's print, the pivot's and the report's too:
  past the limit `429 pdf_slowed` with `Retry-After`; the HTML page is never limited.
- Without Chromium (or `RANGKA_CHROMIUM=off`), `format=pdf` answers `501 pdf_unavailable` with `hint`, the same
  request with `format=html` (0120 §6), before counting a PDF.
- A Chromium that fails (or passes its 60 s) answers `500 pdf_failed` with the same `hint`, as a document's print
  does; the web app then opens the printed page too.
- `HEAD` with `format=pdf` answers the PDF's headers without starting Chromium or counting a PDF (as a document's
  print, 0008).

### 6. Web app

The list toolbar gets **Unduh** on the Daftar and Laporan (Rincian) views when `meta` says `can.export` and no change
set is previewed: Excel (.xlsx), CSV, CSV untuk Excel Indonesia (;), PDF, the same menu as the pivot's (0120 §10). It
sends the search, the filters (quick filters, the view's, a drill's), the sort, the visible columns and "Ditugaskan
ke saya". PDF saves the kernel's file; on `501 pdf_unavailable` or `500 pdf_failed` the printed page opens in a new tab
(print it from the browser). The pivot's and report's menu does the same. This is the list button 0024 §7 left for later.

## Decisions made while writing this contract

1. **No `.rk` key and no designer.** The issue asks for a printable list with the letterhead, not per-list layouts.
   The page is one kernel-owned template; a site changes it through its letterhead. A per-model list print format
   can come later as a `print/` kind without breaking this.
2. **Letterhead from 0008, not a new file.** The same `Registry.Letterhead` a document uses, logo inlined.
3. **Filters worded by the kernel, not sent by the client.** A client-sent description could misstate what the rows
   are; the kernel words the filter it actually ran and prints anything it cannot word as written.
4. **Totals over every exported row**, not only the printed ones, so a cut never changes the total; the note tells.
5. **`tfoot` as a row group.** The default `table-footer-group` would repeat the grand total at the foot of every page,
   where it reads like a page subtotal.
6. **The pivot and report pages switch to the new page.** 0120's bare page had the same data; the pivot/report
   download from the web app now gets the letterhead and filters too. Scheduled deliveries (0121, 0125) keep their own
   page: their reader is outside the org and their layout is that contract's.
7. **`pdf_month` now counts the pivot's and report's PDFs** too (0120 did not). The limit is about Chromium work, and
   these are the heaviest renders.
8. **10 000 printed rows.** About 250 A4 pages; past that Chromium approaches its 60 s timeout on a small node, and
   nobody reads it on paper. Excel has every row.
9. **A4 landscape always.** A list's default columns rarely fit portrait; one fixed paper keeps the template simple.
10. **No MCP tool.** No export has one (a file is for a person); the assistant reads the same rows with
    `rangka_query`, `rangka_pivot` and `rangka_report`.

## Not in this change

- Page numbers (`Halaman 2 dari 9`): Chromium's `@page` margin boxes are not in every build the kernel finds.
- Group subtotals on a printed list (the group-by view), a printed board, calendar or Gantt.
- A dashboard as PDF.
- Choosing the paper or orientation.

## Consequences

- A list prints from the browser and from the API with the same rules as its CSV; nothing new to grant.
- The pivot/report HTML and PDF look different (letterhead, filters, `Dicetak` line); their data and the CSV/XLSX are
  unchanged.
- A site's PDF usage counts list, pivot and report PDFs.

## Tests

- `kernel/internal/docprint/sheet_test.go`: the page (CSP meta, `thead{display:table-header-group}`,
  `tfoot{display:table-row-group}`, letterhead, escaped filters, totals after the rows, no letterhead without a name or
  logo, portrait, logo inlined); `TestSheetPDFRepeatsHeader` prints 300 rows through the real Chromium, checks the PDF
  has several pages and, with `pdftotext`, that every page starts with the header row and the totals line prints once.
  (Under heavy machine load a cold Chromium can take most of its 60 s timeout; rerun alone before calling it a fail.)
- `kernel/internal/api/printsheet_test.go`: filter wording for every clause shape, view rows, what falls back to the
  written filter, the 300-character cut; the list table (labels, the 10 000-row cut, totals over every row, no
  totals without number columns or rows, a summed first column); cells (a phone number in a text column is not
  grouped, money with Rp, percent with %).
- `kernel/internal/server/export_print_test.go` (DB): the printed list with letterhead, worded filters (select labels,
  a link's title), sort, money cells and totals; a filter printed as written; outlet staff see only their outlet and
  no hidden pay column or total; head office without the export grant gets 403 for html and pdf; `format=doc` 400;
  501 with the `format=html` hint; a saved view's name and rows; CSV unchanged. A fake Chromium checks the list and
  pivot PDFs (`application/pdf`, filename), that each counts one `pdf_month` and that a `HEAD` counts none; a failing
  one answers `500 pdf_failed` with the hint. The pivot page names the view, axes,
  values and count; the report page has the letterhead.
- `web/app/test/api.test.js`: `exportList` and `listPageUrl` build the list's query; 501 surfaces as `pdf_unavailable`.
- `web/app/test_app.py` `test_list_download_pdf`: Unduh on the invoice list offers Excel, CSV and PDF; PDF downloads a
  real `%PDF-` when the server has Chromium; with a forced 501 the printed page opens with `thead` as
  `table-header-group`.
