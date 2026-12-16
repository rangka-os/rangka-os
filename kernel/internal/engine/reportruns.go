package engine

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/sqlcheck"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Background report runs (contract 0154): a report or a pivot computed by a report_run job as the person who asked,
// kept 24 hours, cached by its resolved input and the person's scope fingerprint, announced by a notice when ready.

const (
	// ReportRunJob is the queue job kind; its args carry only {"report_run": id}.
	ReportRunJob = "report_run"
	// ReportRunReadyKind and ReportRunFailedKind tell the person who started a run that it ended (§6).
	ReportRunReadyKind  = "kernel.report_run.ready"
	ReportRunFailedKind = "kernel.report_run.failed"
	// ReportRunMaxRows is the most rows a query report's run keeps (§1).
	ReportRunMaxRows = 1000000
	// ReportRunMaxBytes is the largest stored (compressed) result (§5).
	ReportRunMaxBytes = 64 << 20
	// ReportRunPageMax is the most rows one result page answers (§7).
	ReportRunPageMax = 1000
	// reportRunsPerPerson and reportRunsPerOrg bound the queued or running runs (§5).
	reportRunsPerPerson, reportRunsPerOrg = 2, 5
	reportRunAttempts                     = 3
)

// ReportRunTimeout is how long a run's query report statement may take (§1); a variable for tests.
var ReportRunTimeout = 10 * time.Minute

// ReportRun is a run as the API answers it (§7).
type ReportRun struct {
	ID         string         `json:"id"`
	Source     string         `json:"source"`
	Name       string         `json:"name"`
	Label      string         `json:"label"`
	State      string         `json:"state"`
	Cached     bool           `json:"cached"`
	Params     map[string]any `json:"params"`
	RowCount   int64          `json:"row_count"`
	Truncated  bool           `json:"truncated"`
	Size       int64          `json:"size"`
	Error      map[string]any `json:"error"`
	CreatedAt  string         `json:"created_at"`
	StartedAt  *string        `json:"started_at"`
	FinishedAt *string        `json:"finished_at"`
	ExpiresAt  string         `json:"expires_at"`
}

// ReportRunInput is what a run computes (§1): a report with its parameters (and a pivot report's filter and q in
// Opts), or the pivot of Model with Spec and the list options after a saved view is applied.
type ReportRunInput struct {
	Report string
	Params map[string]string
	Model  string
	Spec   PivotSpec
	Opts   ListOpts
	// Fresh skips a ready run with the same key (§3).
	Fresh bool
	// Via is the caller's principal kind (session, token, dev): the dev-open user, who is no member, runs as captured.
	Via string
}

// ScopeFingerprint is what decides a's rows and fields, hashed (§2): the person, their user record, roles and outlets.
func ScopeFingerprint(a Actor) string {
	roles := append([]string{}, a.Roles...)
	outlets := append([]string{}, a.Outlets...)
	sort.Strings(roles)
	sort.Strings(outlets)
	b, _ := json.Marshal([]any{strings.ToLower(a.ID), a.UserName, roles, outlets})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func reportRunOut(x *store.ReportRun, label string, cached bool) *ReportRun {
	params := map[string]any{}
	for k, v := range x.Input {
		if k != "actor" {
			params[k] = v
		}
	}
	return &ReportRun{ID: x.ID, Source: x.Source, Name: x.Name, Label: label, State: x.State, Cached: cached, Params: params,
		RowCount: x.RowCount, Truncated: x.Truncated, Size: x.Size, Error: x.Error, CreatedAt: x.CreatedAt.UTC().Format(time.RFC3339),
		StartedAt: tsOut(x.StartedAt), FinishedAt: tsOut(x.FinishedAt), ExpiresAt: x.ExpiresAt.UTC().Format(time.RFC3339)}
}

// reportRunLabel is the label of a run's source: the report's, the pivot's "Pivot <model>".
func (e *Engine) reportRunLabel(source, name string) string {
	reg := e.Reg()
	if source == "report" {
		if r := reg.Report(name); r != nil && r.Label.Text() != "" {
			return r.Label.Text()
		}
		return name
	}
	if m := reg.Model(name); m != nil && m.Label.Text() != "" {
		return "Pivot " + m.Label.Text()
	}
	return "Pivot " + name
}

var errDeviceRun = &StatusError{Status: 403, Code: "session_required", Msg: "Laporan di latar hanya untuk orang yang masuk, bukan perangkat kasir."}

func optsInput(o ListOpts) map[string]any {
	return map[string]any{"filter": o.Filter, "q": o.Q, "assigned_to": o.AssignedTo, "descendants_of": o.DescendantsOf, "ancestors_of": o.AncestorsOf}
}

func optsOf(m map[string]any) ListOpts {
	return ListOpts{Filter: meta.Str(m, "filter"), Q: meta.Str(m, "q"), AssignedTo: meta.Str(m, "assigned_to"),
		DescendantsOf: meta.Str(m, "descendants_of"), AncestorsOf: meta.Str(m, "ancestors_of")}
}

// reportRunSource checks that a may compute in now (every refusal of the request path, synchronously, §2) and
// resolves it: the source, its name, the resolved input and a hash of the definition it runs.
func (e *Engine) reportRunSource(a Actor, in ReportRunInput) (source, name string, input map[string]any, def string, err error) {
	if in.Report != "" {
		r, err := e.Report(a, in.Report)
		if err != nil {
			return "", "", nil, "", err
		}
		b, _ := json.Marshal(r)
		sum := sha256.Sum256(b)
		def = hex.EncodeToString(sum[:])
		if r.Type == "query" {
			bind, _, err := e.reportParamValues(r, in.Params)
			if err != nil {
				return "", "", nil, "", err
			}
			params := map[string]any{}
			for k, v := range bind {
				if v != nil {
					params[k] = v
				}
			}
			return "report", r.Name, map[string]any{"params": params}, def, nil
		}
		m := e.Reg().Model(r.Model)
		if m == nil {
			return "", "", nil, "", errReportNotFound
		}
		if _, _, err := e.checkPivot(a, m, PivotSpec{Rows: r.Rows, Cols: r.Cols, Values: r.Values}); err != nil {
			return "", "", nil, "", err
		}
		return "report", r.Name, optsInput(in.Opts), def, nil
	}
	m, err := e.model(in.Model)
	if err != nil {
		return "", "", nil, "", err
	}
	if m.IsChild {
		return "", "", nil, "", badRequest(m.Name + " rows are read through their parent document")
	}
	if !e.decide(a, m, "read").maybe() {
		return "", "", nil, "", e.Deny(m.Name, "read")
	}
	if _, _, err := e.checkPivot(a, m, in.Spec); err != nil {
		return "", "", nil, "", err
	}
	input = optsInput(in.Opts)
	input["rows"], input["cols"], input["values"] = orEmptyList(in.Spec.Rows), orEmptyList(in.Spec.Cols), orEmptyList(in.Spec.Values)
	return "pivot", m.Name, input, "", nil
}

// StartReportRun answers the run of in for a (§3): a ready run with the same key that has not expired (cached), an
// open one with the same key, or a new queued run with its job (created true).
func (e *Engine) StartReportRun(ctx context.Context, a Actor, in ReportRunInput) (*ReportRun, bool, error) {
	ctx = pg.WithOrg(ctx, a.Org)
	if a.Device != nil {
		return nil, false, errDeviceRun
	}
	source, name, input, def, err := e.reportRunSource(a, in)
	if err != nil {
		return nil, false, err
	}
	if e.Queue == nil {
		return nil, false, &StatusError{Status: 503, Code: "queue_unavailable", Msg: "Antrean tugas latar tidak berjalan di server ini."}
	}
	scope := ScopeFingerprint(a)
	kb, _ := json.Marshal([]any{a.Org, strings.ToLower(a.ID), scope, source, name, def, input})
	sum := sha256.Sum256(kb)
	key := hex.EncodeToString(sum[:])
	label := e.reportRunLabel(source, name)
	var out *ReportRun
	created := false
	err = e.run(ctx, a, func(o *op) error {
		out, created = nil, false
		// one person's starts never race each other; the organisation's open runs are bounded (§5)
		if _, err := o.tx.Query(o.ctx, "select pg_advisory_xact_lock(hashtext('rk_report_runs:' || $1))", a.Org); err != nil {
			return err
		}
		now := e.Now()
		got, err := store.FindReportRun(o.ctx, o.tx, a.Org, a.ID, key, !in.Fresh, now)
		if err != nil {
			return err
		}
		if got != nil {
			out = reportRunOut(got, label, got.State == store.ReportRunReady)
			return nil
		}
		all, mine, err := store.OpenReportRuns(o.ctx, o.tx, a.Org, a.ID, now)
		if err != nil {
			return err
		}
		if mine >= reportRunsPerPerson {
			return conflict("report_run_busy", fmt.Sprintf("Masih ada %d laporan milikmu yang sedang disiapkan. Tunggu salah satunya selesai.", reportRunsPerPerson))
		}
		if all >= reportRunsPerOrg {
			return conflict("report_run_busy", fmt.Sprintf("Masih ada %d laporan yang sedang disiapkan di organisasi ini. Coba lagi sebentar lagi.", reportRunsPerOrg))
		}
		stored := map[string]any{}
		for k, v := range input {
			stored[k] = v
		}
		actor := a.JobArgs()
		actor["via"] = in.Via
		stored["actor"] = actor
		x := &store.ReportRun{Org: a.Org, Source: source, Name: name, Input: stored, CacheKey: key, Scope: scope, CreatedBy: a.ID, CreatedAt: now}
		if err := store.InsertReportRun(o.ctx, o.tx, x); err != nil {
			return err
		}
		job, err := e.Queue.Enqueue(o.ctx, o.tx, ReportRunJob, a.Org, map[string]any{"report_run": x.ID}, EnqueueOpts{MaxAttempts: reportRunAttempts})
		if err != nil {
			return err
		}
		x.JobID = job
		if err := store.SetReportRunJob(o.ctx, o.tx, a.Org, x.ID, job); err != nil {
			return err
		}
		out, created = reportRunOut(x, label, false), true
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return out, created, nil
}

// ReportRunFor reads one of a's runs for reading its result (§2): someone else's, or an expired one, is 404; one
// computed under another scope fingerprint is 409 report_run_stale; a source a may no longer open is refused as the
// request path refuses it.
func (e *Engine) ReportRunFor(ctx context.Context, a Actor, id string) (*store.ReportRun, error) {
	if a.Device != nil {
		return nil, errDeviceRun
	}
	x, err := e.ownReportRun(ctx, a, id)
	if err != nil {
		return nil, err
	}
	if x.Scope != ScopeFingerprint(a) {
		return nil, conflict("report_run_stale", "Peran atau cakupan datamu berubah sejak laporan ini disiapkan. Jalankan ulang.")
	}
	if x.Source == "report" {
		if _, err := e.Report(a, x.Name); err != nil {
			return nil, err
		}
		return x, nil
	}
	m := e.Reg().Model(x.Name)
	if m == nil {
		return nil, notFound("model " + x.Name)
	}
	if !e.decide(a, m, "read").maybe() {
		return nil, e.Deny(m.Name, "read")
	}
	return x, nil
}

func (e *Engine) ownReportRun(ctx context.Context, a Actor, id string) (*store.ReportRun, error) {
	x, err := store.GetReportRun(pg.WithOrg(ctx, a.Org), e.DB, a.Org, id, e.Now())
	if err != nil {
		return nil, err
	}
	if x == nil || !strings.EqualFold(x.CreatedBy, a.ID) {
		return nil, notFound("report run")
	}
	return x, nil
}

// GetReportRun answers one of a's runs (§7). It states where the run stands even when it could not be read now; the
// result routes check ReportRunFor.
func (e *Engine) GetReportRun(ctx context.Context, a Actor, id string) (*ReportRun, error) {
	if a.Device != nil {
		return nil, errDeviceRun
	}
	x, err := e.ownReportRun(ctx, a, id)
	if err != nil {
		return nil, err
	}
	return reportRunOut(x, e.reportRunLabel(x.Source, x.Name), false), nil
}

// ListReportRuns lists a's runs that have not expired, newest first (§7).
func (e *Engine) ListReportRuns(ctx context.Context, a Actor, source, name string, limit int) ([]*ReportRun, error) {
	if a.Device != nil {
		return nil, errDeviceRun
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	rows, err := store.ListReportRuns(pg.WithOrg(ctx, a.Org), e.DB, a.Org, a.ID, source, name, limit, e.Now())
	if err != nil {
		return nil, err
	}
	out := make([]*ReportRun, 0, len(rows))
	for _, x := range rows {
		out = append(out, reportRunOut(x, e.reportRunLabel(x.Source, x.Name), false))
	}
	return out, nil
}

// ---------- the job (§6)

// reportRunActor is the person a run computes as: the starter with their membership as it is now. ok is false when
// they are no longer a member (the dev-open user, who is none, runs as captured).
func (e *Engine) reportRunActor(ctx context.Context, x *reportRunResult) (Actor, bool, error) {
	captured := meta.AsMap(x.Input["actor"])
	b := &store.BulkEdit{Org: x.Org, CreatedBy: x.CreatedBy, Actor: captured}
	return e.bulkActor(ctx, b)
}

// reportRunFailure is a run's failure that a retry cannot fix (what the request path answers with a 4xx): its code
// and message; ok is false for an error worth retrying.
func reportRunFailure(err error) (code, msg string, ok bool) {
	var se *StatusError
	var pe *PermissionError
	var ve *ValidationError
	switch {
	case errors.As(err, &se) && se.Status >= 400 && se.Status < 500:
		return se.Code, se.Msg, true
	case errors.As(err, &pe):
		return "permission_denied", pe.Error(), true
	case errors.As(err, &ve):
		msg := "Laporan ini tidak bisa dijalankan."
		if len(ve.Errors) > 0 {
			msg = ve.Errors[0].Message
		}
		return "validation", msg, true
	}
	return "", "", false
}

// RunReportRun computes run id of org (the report_run job, §6). A failure the request path would answer fails the
// run at once; another error is returned for the queue to retry (last is true on the last attempt: the run fails).
func (e *Engine) RunReportRun(ctx context.Context, org, id string, last bool) error {
	ctx = pg.WithOrg(ctx, org)
	x, err := store.GetReportRun(ctx, e.DB, org, id, e.Now())
	if err != nil || x == nil {
		return err
	}
	ok, err := store.StartReportRun(ctx, e.DB, org, id, e.Now())
	if err != nil || !ok {
		return err
	}
	rr := &reportRunResult{ReportRun: x}
	err = e.computeReportRun(ctx, rr)
	if err == nil {
		if err := store.FinishReportRun(ctx, e.DB, x, rr.data, e.Now()); err != nil {
			return err
		}
		e.reportRunEnded(ctx, x)
		return nil
	}
	code, msg, permanent := reportRunFailure(err)
	if !permanent {
		if !last {
			return err
		}
		code, msg = "report_run_failed", "Laporan ini gagal disiapkan. Coba lagi sebentar lagi."
	}
	return e.failReportRun(ctx, x, code, msg)
}

// FailReportRun ends an open run whose job gave up (a panic, a kernel stopped mid-run on its last attempt).
func (e *Engine) FailReportRun(ctx context.Context, org, id string) error {
	ctx = pg.WithOrg(ctx, org)
	x, err := store.GetReportRun(ctx, e.DB, org, id, e.Now())
	if err != nil || x == nil {
		return err
	}
	return e.failReportRun(ctx, x, "report_run_failed", "Laporan ini gagal disiapkan. Coba lagi sebentar lagi.")
}

func (e *Engine) failReportRun(ctx context.Context, x *store.ReportRun, code, msg string) error {
	ok, err := store.FailReportRun(ctx, e.DB, x.Org, x.ID, code, msg, e.Now())
	if err != nil || !ok {
		return err
	}
	x.State, x.Error = store.ReportRunFailed, map[string]any{"code": code, "message": msg}
	e.reportRunEnded(ctx, x)
	return nil
}

// reportRunResult is a run being computed and its compressed result until it is stored.
type reportRunResult struct {
	*store.ReportRun
	data []byte
}

// computeReportRun computes x as its person now and keeps the compressed result on x.
func (e *Engine) computeReportRun(ctx context.Context, x *reportRunResult) error {
	a, member, err := e.reportRunActor(ctx, x)
	if err != nil {
		return err
	}
	if !member {
		return &StatusError{Status: 403, Code: "not_member", Msg: "Yang meminta laporan ini sudah bukan anggota tim."}
	}
	if ScopeFingerprint(a) != x.Scope {
		return &StatusError{Status: 409, Code: "scope_changed", Msg: "Peran atau cakupan datamu berubah sejak laporan ini diminta. Jalankan ulang."}
	}
	label := e.reportRunLabel(x.Source, x.Name)
	if x.Source == "pivot" {
		spec := PivotSpec{Rows: meta.StrList(x.Input["rows"]), Cols: meta.StrList(x.Input["cols"]), Values: meta.StrList(x.Input["values"])}
		res, err := e.Pivot(ctx, a, x.Name, optsOf(x.Input), spec)
		if err != nil {
			return err
		}
		return x.storePivot(res, map[string]any{"name": x.Name, "label": label, "type": "pivot", "model": x.Name})
	}
	r, err := e.Report(a, x.Name)
	if err != nil {
		return err
	}
	if r.Type == "pivot" {
		res, err := e.RunPivotReport(ctx, a, r, optsOf(x.Input))
		if err != nil {
			return err
		}
		return x.storePivot(res, map[string]any{"name": r.Name, "label": label, "type": "pivot", "model": r.Model})
	}
	in := map[string]string{}
	for k, v := range meta.AsMap(x.Input["params"]) {
		in[k] = fmt.Sprint(v)
	}
	return e.streamQueryRun(ctx, a, r, in, x, label)
}

// storePivot keeps a pivot's answer as the result.
func (x *reportRunResult) storePivot(res *PivotResult, m map[string]any) error {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if err := json.NewEncoder(gz).Encode(res); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if buf.Len() > ReportRunMaxBytes {
		return errRunTooLarge
	}
	x.Meta, x.RowCount, x.Truncated, x.data = m, res.Count, res.Truncated, buf.Bytes()
	return nil
}

var errRunTooLarge = &StatusError{Status: 422, Code: "report_run_too_large",
	Msg: fmt.Sprintf("Hasil laporan ini lebih dari %d MB setelah dipadatkan. Persempit parameternya lalu coba lagi.", ReportRunMaxBytes>>20)}

// countingWriter counts the bytes written through it.
type countingWriter struct {
	w io.Writer
	n int
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += n
	return n, err
}

// streamQueryRun runs a query report's statement for the run with its own limits and streams every row into the
// compressed result: the declared columns in order, one JSON array per line (§4), totals and link codes on the way.
func (e *Engine) streamQueryRun(ctx context.Context, a Actor, r *meta.ReportDef, in map[string]string, x *reportRunResult, label string) error {
	timeout := ReportRunTimeout
	if d, ok := ctx.Deadline(); ok {
		if left := time.Until(d); left < timeout {
			timeout = max(left, time.Second)
		}
	}
	cols := reportColumns(r)
	var buf bytes.Buffer
	cw := &countingWriter{w: &buf}
	gz := gzip.NewWriter(cw)
	bw := bufio.NewWriterSize(gz, 64<<10)
	enc := json.NewEncoder(bw)
	sums := make([]float64, len(cols))
	codes := make([]map[string]bool, len(cols))
	for j, c := range cols {
		if c.Format == "link" && c.To != "" {
			codes[j] = map[string]bool{}
		}
	}
	var idx []int
	var count int64
	truncated := false
	line := make([]any, len(cols))
	shown, err := e.execQuery(ctx, a, r, in, sqlcheck.CheckReport, ReportRunMaxRows, timeout, func(tx *pg.Tx, sql string, args []any) error {
		return tx.Each(ctx, sql, args, func(names []string) error {
			at := map[string]int{}
			for i, n := range names {
				if _, dup := at[n]; !dup {
					at[n] = i
				}
			}
			idx = make([]int, len(cols))
			for j, c := range cols {
				i, ok := at[c.Name]
				if !ok {
					return &StatusError{Status: 422, Code: "report_failed", Msg: "Laporan ini gagal dijalankan: the statement returns no column " + c.Name}
				}
				idx[j] = i
			}
			return nil
		}, func(row []any) error {
			if count >= ReportRunMaxRows {
				truncated = true
				return nil
			}
			for j, c := range cols {
				v := reportValue(row[idx[j]])
				line[j] = v
				if c.Total {
					sums[j] += num(v)
				}
				if codes[j] != nil && len(codes[j]) < reportMaxLinkTitles {
					if s := str(v); s != "" {
						codes[j][s] = true
					}
				}
			}
			if err := enc.Encode(line); err != nil {
				return err
			}
			count++
			if count%4096 == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
				if cw.n > ReportRunMaxBytes {
					return errRunTooLarge
				}
			}
			return nil
		})
	})
	if err != nil {
		return err
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if buf.Len() > ReportRunMaxBytes {
		return errRunTooLarge
	}
	totals := map[string]any{}
	for j, c := range cols {
		if c.Total {
			totals[c.Name] = sums[j]
		}
	}
	rs := e.RowScope(a)
	titles, links := map[string]string{}, map[string]map[string]any{}
	labels := map[string]map[string]string{}
	for j, c := range cols {
		if codes[j] == nil {
			continue
		}
		got := map[string]string{}
		for code := range codes[j] {
			if t := e.linkTitle(ctx, a, rs, c.To, code, titles, links); t != "" {
				got[code] = t
			}
		}
		labels[strconv.Itoa(j)] = got
	}
	x.Meta = map[string]any{"name": r.Name, "label": label, "type": "query", "params": shown, "columns": cols, "labels": labels, "totals": totals}
	x.RowCount, x.Truncated, x.data = count, truncated, buf.Bytes()
	return nil
}

// reportRunEnded tells the person who started a run that it is ready or failed (§6). It never fails its caller.
func (e *Engine) reportRunEnded(ctx context.Context, x *store.ReportRun) {
	label := e.reportRunLabel(x.Source, x.Name)
	kind, severity := ReportRunReadyKind, "info"
	if x.State == store.ReportRunFailed {
		kind, severity = ReportRunFailedKind, "warn"
	}
	text := func(l locale.Locale) (string, string) { return reportRunEndedText(x, label, l) }
	title, body := text(e.BusinessLocale())
	err := e.run(ctx, Actor{Org: x.Org, ID: "system", System: true}, func(o *op) error {
		return o.notice(NoticeEvent{ID: kind + ":" + x.ID, Kind: kind, Severity: severity,
			To: NoticeTo{Emails: []string{strings.ToLower(x.CreatedBy)}}, Title: title, Text: body, Local: text,
			Link: "/app/#/laporan-latar/" + x.ID, Data: map[string]any{"report_run": x.ID, "source": x.Source, "name": x.Name}}, noticeOpts{})
	})
	if err != nil {
		e.Log("report run %s: end notice: %v", x.ID, err)
	}
}

// reportRunEndedText is the end notice of a run in l's language and time zone (contract 0125 §3).
func reportRunEndedText(x *store.ReportRun, label string, l locale.Locale) (string, string) {
	lang := l.Language()
	args := map[string]string{"report": label}
	if x.State == store.ReportRunFailed {
		msg := meta.Str(x.Error, "message")
		return locale.T(lang, "Laporan {report} gagal disiapkan", args), msg
	}
	args["rows"] = thousands(int(min(x.RowCount, math.MaxInt32)))
	args["time"] = x.ExpiresAt.In(l.Zone()).Format("2006-01-02 15:04")
	return locale.T(lang, "Laporan {report} siap", args), locale.T(lang, "{rows} baris. Tersimpan sampai {time}.", args)
}

// ---------- reading a result (§7)

// ReportRunPage is one page of a query report's result.
type ReportRunPage struct {
	*QueryResult
	Total  int64 `json:"total"`
	Offset int   `json:"offset"`
}

// ReportRunQuery is the head of a ready query report run (its rows left empty): columns, labels, totals, parameters.
func ReportRunQuery(x *store.ReportRun) *QueryResult {
	q := &QueryResult{Name: meta.Str(x.Meta, "name"), Label: meta.Str(x.Meta, "label"), Type: "query", Params: meta.AsMap(x.Meta["params"]),
		Rows: [][]any{}, Labels: map[string]map[string]string{}, Totals: meta.AsMap(x.Meta["totals"]), Truncated: x.Truncated}
	if q.Params == nil {
		q.Params = map[string]any{}
	}
	if q.Totals == nil {
		q.Totals = map[string]any{}
	}
	for _, c := range meta.AsList(x.Meta["columns"]) {
		m := meta.AsMap(c)
		total, _ := m["total"].(bool)
		q.Columns = append(q.Columns, ReportColumn{Name: meta.Str(m, "name"), Label: meta.Str(m, "label"), Format: meta.Str(m, "format"),
			To: meta.Str(m, "to"), Total: total})
	}
	for k, v := range meta.AsMap(x.Meta["labels"]) {
		got := map[string]string{}
		for code, t := range meta.AsMap(v) {
			got[code] = fmt.Sprint(t)
		}
		q.Labels[k] = got
	}
	return q
}

// ReportRunReady refuses a run whose result cannot be read yet: 409 report_run_not_ready, or report_run_failed with
// its reason.
func ReportRunReady(x *store.ReportRun) error {
	switch x.State {
	case store.ReportRunReady:
		return nil
	case store.ReportRunFailed:
		return conflict("report_run_failed", meta.Str(x.Error, "message"))
	}
	return conflict("report_run_not_ready", "Laporan ini masih disiapkan.")
}

// EachReportRunRow calls fn with every row of a ready query report run, in order, from row offset on, until fn
// answers false.
func (e *Engine) EachReportRunRow(ctx context.Context, x *store.ReportRun, offset int, fn func(row []any) bool) error {
	if err := ReportRunReady(x); err != nil {
		return err
	}
	if x.Source == "pivot" || meta.Str(x.Meta, "type") != "query" {
		return badRequest("a pivot run has no rows; read its pivot")
	}
	data, err := store.ReportRunResult(pg.WithOrg(ctx, x.Org), e.DB, x.Org, x.ID)
	if err != nil {
		return err
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer gz.Close()
	sc := bufio.NewScanner(gz)
	sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
	i := 0
	for sc.Scan() {
		if i < offset {
			i++
			continue
		}
		i++
		dec := json.NewDecoder(bytes.NewReader(sc.Bytes()))
		dec.UseNumber()
		var row []any
		if err := dec.Decode(&row); err != nil {
			return err
		}
		for j, v := range row {
			if n, ok := v.(json.Number); ok {
				if k, err := n.Int64(); err == nil {
					row[j] = k
				} else if f, err := n.Float64(); err == nil {
					row[j] = f
				}
			}
		}
		if !fn(row) {
			return nil
		}
	}
	return sc.Err()
}

// ReportRunRows is one page of a ready query report run: limit rows (1 to ReportRunPageMax, 200 by default) from offset.
func (e *Engine) ReportRunRows(ctx context.Context, x *store.ReportRun, offset, limit int) (*ReportRunPage, error) {
	if err := ReportRunReady(x); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 200
	}
	limit = min(limit, ReportRunPageMax)
	offset = max(offset, 0)
	q := ReportRunQuery(x)
	err := e.EachReportRunRow(ctx, x, offset, func(row []any) bool {
		q.Rows = append(q.Rows, row)
		return len(q.Rows) < limit
	})
	if err != nil {
		return nil, err
	}
	return &ReportRunPage{QueryResult: q, Total: x.RowCount, Offset: offset}, nil
}

// ReportRunPivot is the pivot of a ready pivot run.
func (e *Engine) ReportRunPivot(ctx context.Context, x *store.ReportRun) (*PivotResult, error) {
	if err := ReportRunReady(x); err != nil {
		return nil, err
	}
	if meta.Str(x.Meta, "type") != "pivot" {
		return nil, badRequest("a query report run has no pivot; read its rows")
	}
	data, err := store.ReportRunResult(pg.WithOrg(ctx, x.Org), e.DB, x.Org, x.ID)
	if err != nil {
		return nil, err
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	var p PivotResult
	if err := json.NewDecoder(gz).Decode(&p); err != nil {
		return nil, err
	}
	return &p, nil
}
