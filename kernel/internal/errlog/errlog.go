// Package errlog is the kernel's error log (contract 0131 §1): what failed in an organisation, kept in
// rk_error_groups and rk_errors so the owner sees it in the Console, grouped by where it failed and what it said.
//
// Four places capture: the HTTP middleware (a 5xx answer or a panic), the engine (a flow run that failed, inline in
// a request or in a queued job, and a script run that threw or hit a limit) and the queue (a job that failed). Each capture names the request id of the request
// it belongs to; a job carries the id of the request that queued it. Every message passes logx.RedactString before
// it is stored, so registered secrets, URL passwords, credentials and e-mail addresses never reach the table.
//
// A capture marks the request (or job run) it belongs to (Track), so the layer above it does not capture the same
// failure a second time: a failing flow inside a request is one flow entry, not a flow entry and an HTTP entry.
package errlog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/logx"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Sources of an entry.
const (
	SourceHTTP = "http" // a request answered 5xx or panicked
	SourceFlow = "flow" // a flow run failed
	SourceJob  = "job"  // a queued job failed (other than a flow job, which is a flow entry)
	// SourceScript is a sandboxed script's run that threw or hit a limit (contract 0108), inline or queued
	SourceScript = "script"
)

// Levels of an entry.
const (
	LevelError = "error"
	LevelWarn  = "warn"
)

// Limits (contract 0131 §1.3).
const (
	MaxMessage       = 2000 // characters of a stored message
	maxField         = 200  // characters of kind, code, flow, model, record, actor
	KeepPerGroup     = 100  // occurrences kept per group
	KeepDays         = 30   // days an occurrence is kept
	GroupDays        = 90   // days a group is kept after it was last seen
	perGroupMinute   = 10   // occurrence rows per group and minute; beyond, only the group's count moves
	perProcessMinute = 600  // captures per process and minute; beyond, captures are dropped (and counted)
)

// Entry is one failure.
type Entry struct {
	Org       string
	Source    string
	Kind      string // route pattern, flow name or job kind
	Level     string
	Code      string // the API error code, when there is one
	Message   string
	RequestID string // default: the request id on the context
	TraceID   string // default: the trace id on the context
	JobID     int64  // default: job_id on the context
	Attempt   int
	Flow      string
	Model     string
	Record    string
	Actor     string // default: the actor Track was told
	Status    int    // the HTTP status, for http entries
}

// Recorder writes entries. A nil Recorder captures nothing.
type Recorder struct {
	DB  *pg.Pool
	Now func() time.Time
	Log func(format string, args ...any)
	// OnCapture is told the source of each stored entry, OnDrop each dropped one (metrics); nil = nobody.
	OnCapture func(source string)
	OnDrop    func()

	mu        sync.Mutex
	minute    int64
	inMinute  int
	perGroup  map[string]int
	lastPrune time.Time
}

func (r *Recorder) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// track is what Track puts on a context: who the request acts for, and whether something already captured.
type track struct {
	mu       sync.Mutex
	org      string
	actor    string
	captured bool
}

type trackKey struct{}

// Track returns ctx with a fresh capture mark (a request, a job run). A context already tracked is returned as is.
func Track(ctx context.Context) context.Context {
	if _, ok := ctx.Value(trackKey{}).(*track); ok {
		return ctx
	}
	return context.WithValue(ctx, trackKey{}, &track{})
}

// SetCaller tells the tracked request whom it acts for, once the API resolved the caller: an HTTP failure is entered
// in that organisation's log.
func SetCaller(ctx context.Context, org, actor string) {
	if t, ok := ctx.Value(trackKey{}).(*track); ok {
		t.mu.Lock()
		t.org, t.actor = org, actor
		t.mu.Unlock()
	}
}

// Captured reports whether something was captured for the tracked request or job run of ctx.
func Captured(ctx context.Context) bool {
	if t, ok := ctx.Value(trackKey{}).(*track); ok {
		t.mu.Lock()
		defer t.mu.Unlock()
		return t.captured
	}
	return false
}

func caller(ctx context.Context) (org, actor string) {
	if t, ok := ctx.Value(trackKey{}).(*track); ok {
		t.mu.Lock()
		defer t.mu.Unlock()
		return t.org, t.actor
	}
	return "", ""
}

func markCaptured(ctx context.Context) {
	if t, ok := ctx.Value(trackKey{}).(*track); ok {
		t.mu.Lock()
		t.captured = true
		t.mu.Unlock()
	}
}

// Capture stores e in its organisation's error log and marks ctx captured. The organisation is e.Org, else the
// caller SetCaller named, else the context's row-level security org; an entry without one (a request that failed
// before anyone signed in) is not stored: the log line has it. A failure to store is logged, never returned.
func (r *Recorder) Capture(ctx context.Context, e Entry) {
	if r == nil || r.DB == nil {
		return
	}
	markCaptured(ctx)
	org, actor := caller(ctx)
	if e.Org == "" {
		e.Org = org
	}
	if e.Org == "" {
		e.Org = pg.OrgFrom(ctx)
	}
	if e.Org == "" {
		return
	}
	if e.Actor == "" {
		e.Actor = actor
	}
	for _, a := range logx.Fields(ctx) {
		switch a.Key {
		case "request_id":
			if e.RequestID == "" {
				e.RequestID = a.Value.String()
			}
		case "trace_id":
			if e.TraceID == "" {
				e.TraceID = a.Value.String()
			}
		case "job_id":
			if e.JobID == 0 && a.Value.Kind() == slog.KindInt64 {
				e.JobID = a.Value.Int64()
			}
		}
	}
	e = clean(e)
	fp := Fingerprint(e)
	keep, ok := r.admit(e.Org + "/" + fp)
	if !ok {
		if r.OnDrop != nil {
			r.OnDrop()
		}
		return
	}
	wctx, cancel := context.WithTimeout(pg.WithOrg(context.WithoutCancel(ctx), e.Org), 3*time.Second)
	defer cancel()
	if err := r.write(wctx, e, fp, keep); err != nil {
		if r.Log != nil {
			r.Log("errlog: store %s entry: %v", e.Source, err)
		}
		return
	}
	if r.OnCapture != nil {
		r.OnCapture(e.Source)
	}
	r.prune(ctx)
}

// clean redacts every text of e but the actor and cuts it to its limit.
func clean(e Entry) Entry {
	if e.Level != LevelWarn {
		e.Level = LevelError
	}
	e.Message = cut(logx.RedactString(strings.TrimSpace(e.Message)), MaxMessage)
	if e.Message == "" {
		e.Message = "(no message)"
	}
	for _, p := range []*string{&e.Kind, &e.Code, &e.Flow, &e.Model, &e.Record} {
		*p = cut(logx.RedactString(*p), maxField)
	}
	// the actor is the member's id (an e-mail address), kept as rk_audit keeps it: the owner sees who it was
	e.Actor = cut(e.Actor, maxField)
	for _, p := range []*string{&e.RequestID, &e.TraceID} {
		*p = cut(*p, 128)
	}
	return e
}

func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

var (
	uuid   = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	hexRun = regexp.MustCompile(`\b[0-9a-fA-F]{8,}\b`)
	digits = regexp.MustCompile(`[0-9]+`)
	spaces = regexp.MustCompile(`\s+`)
)

// Normalize is the message as its group sees it: UUIDs and hexadecimal ids of 8 characters or more that hold a digit
// become "#", every run of digits "0" (record names, amounts, job ids, durations), and white space one space. Words
// and quoted names stay, so "field \"amount\"" and "field \"total\"" are two groups.
func Normalize(msg string) string {
	msg = uuid.ReplaceAllString(msg, "#")
	msg = hexRun.ReplaceAllStringFunc(msg, func(m string) string {
		if strings.ContainsAny(m, "0123456789") {
			return "#"
		}
		return m
	})
	msg = digits.ReplaceAllString(msg, "0")
	return strings.TrimSpace(spaces.ReplaceAllString(msg, " "))
}

// Fingerprint names e's group: 16 hex characters of the sha256 of its source, kind, code and normalised message.
func Fingerprint(e Entry) string {
	h := sha256.Sum256([]byte(e.Source + "\x00" + e.Kind + "\x00" + e.Code + "\x00" + Normalize(e.Message)))
	return hex.EncodeToString(h[:8])
}

// admit applies the per-process and per-group budgets of the current minute: ok false drops the entry, keep false
// moves only its group's count.
func (r *Recorder) admit(key string) (keep, ok bool) {
	m := r.now().Unix() / 60
	r.mu.Lock()
	defer r.mu.Unlock()
	if m != r.minute || r.perGroup == nil {
		r.minute, r.inMinute, r.perGroup = m, 0, map[string]int{}
	}
	if r.inMinute >= perProcessMinute {
		return false, false
	}
	r.inMinute++
	r.perGroup[key]++
	return r.perGroup[key] <= perGroupMinute, true
}

func (r *Recorder) write(ctx context.Context, e Entry, fp string, keep bool) error {
	at := r.now().UTC()
	var job, attempt, status any
	if e.JobID != 0 {
		job = e.JobID
	}
	if e.Attempt != 0 {
		attempt = e.Attempt
	}
	if e.Status != 0 {
		status = e.Status
	}
	res, err := r.DB.Query(ctx, `with g as (
			insert into rk_error_groups (org_id, fingerprint, source, kind, level, code, message, count, first_seen, last_seen, last_request_id)
			values ($1, $2, $3, $4, $5, $6, $7, 1, $8, $8, $9)
			on conflict (org_id, fingerprint) do update set level = excluded.level, code = excluded.code, message = excluded.message,
				count = rk_error_groups.count + 1, last_seen = greatest(rk_error_groups.last_seen, excluded.last_seen),
				last_request_id = case when excluded.last_request_id <> '' then excluded.last_request_id else rk_error_groups.last_request_id end,
				resolved_at = null, resolved_by = ''
			returning id),
		o as (
			insert into rk_errors (org_id, group_id, at, level, message, request_id, trace_id, job_id, attempt, flow, model, record, actor, status)
			select $1, g.id, $8, $5, $7, $9, $10, $11, $12, $13, $14, $15, $16, $17 from g where $18
			returning id)
		select g.id from g`,
		e.Org, fp, e.Source, e.Kind, e.Level, e.Code, e.Message, at, e.RequestID, e.TraceID, job, attempt, e.Flow, e.Model, e.Record, e.Actor, status, keep)
	if err != nil {
		return err
	}
	if !keep || len(res.Rows) == 0 {
		return nil
	}
	// at most KeepPerGroup occurrences per group: the oldest beyond go
	_, err = r.DB.Query(ctx, `delete from rk_errors where group_id = $1 and id < (
		select id from rk_errors where group_id = $1 order by id desc offset $2 limit 1)`, res.Rows[0][0], KeepPerGroup-1)
	return err
}

// prune removes occurrences older than KeepDays and groups not seen for GroupDays, at most once an hour per process.
func (r *Recorder) prune(ctx context.Context) {
	now := r.now()
	r.mu.Lock()
	due := now.Sub(r.lastPrune) >= time.Hour
	if due {
		r.lastPrune = now
	}
	r.mu.Unlock()
	if !due {
		return
	}
	pctx, cancel := context.WithTimeout(pg.WithOrg(context.WithoutCancel(ctx), ""), 30*time.Second)
	defer cancel()
	if err := Prune(pctx, r.DB, now); err != nil && r.Log != nil {
		r.Log("errlog: prune: %v", err)
	}
}

// Prune removes what the retention of contract 0131 §1.3 lets go, in every organisation.
func Prune(ctx context.Context, db *pg.Pool, now time.Time) error {
	if _, err := db.Query(ctx, "delete from rk_errors where at < $1", now.AddDate(0, 0, -KeepDays)); err != nil {
		return err
	}
	_, err := db.Query(ctx, `with gone as (delete from rk_error_groups where last_seen < $1 returning id)
		delete from rk_errors where group_id in (select id from gone)`, now.AddDate(0, 0, -GroupDays))
	return err
}
