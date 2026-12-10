package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/errlog"
	"github.com/rangka-os/rangka-os/kernel/internal/jsrt"
	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"github.com/rangka-os/rangka-os/kernel/internal/logx"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Sandboxed scripts (contract 0108): the server host of kernel/internal/jsrt. Event scripts run inside the record's
// unit of work as the person whose action triggered them; api and schedule scripts run in a unit of work of their
// own as their run_as role. Every rk.* call goes through the engine as that identity: grants, row scope (0010),
// field visibility (0027), rules and the record's transaction. A failed synchronous run fails the unit of work.

// ScriptsConfig is how this kernel runs scripts.
type ScriptsConfig struct {
	// CacheDir is wazero's compilation cache (0108 A3). "" or a directory that cannot be written: the module is
	// compiled in memory on each cold start, which is logged once.
	CacheDir string
	// Connector makes one connector call for rk.connector (the server sets it to the connector runtime's Call, with
	// its egress policy, 30 s timeout, 1 MiB cap and scrubbing); nil = rk.connector is refused.
	Connector func(ctx context.Context, org, connector, action string, input map[string]any) (any, error)
	// Scrubber returns the secret scrubber of connectors (0002) for the log and errors of a run that called them;
	// nil = only the kernel's own redaction applies.
	Scrubber func(ctx context.Context, org string, connectors []string) func(string) string
}

// Script error codes and the run log's size (contract 0108 §6, §7).
const (
	ScriptFailedCode   = "script_failed"
	ScriptLogMax       = 16 << 10
	ScriptAsyncRetries = 3 // after_* async: 1 min, 10 min, 1 h, then give up
	ScriptJobKind      = "script"
	ScriptFailingRuns  = 20 // a script that fails on more than half of its last 20 runs raises an owner notice
	ScriptFailingKind  = "kernel.script.failing"
	ScriptGaveUpKind   = "kernel.script.gave_up"
)

// ScriptRetryDelays are the waits before an async run's next attempt (contract 0108 §6).
var ScriptRetryDelays = []time.Duration{time.Minute, 10 * time.Minute, time.Hour}

// scriptRuntime is the engine's one jsrt.Runtime, built on first use.
type scriptRuntime struct {
	mu  sync.Mutex
	rt  *jsrt.Runtime
	err error
}

// ScriptRuntime returns the shared runtime, compiling the module on first use (a site without scripts never pays
// the compile). A compile that failed is tried again on the next call.
func (e *Engine) ScriptRuntime(ctx context.Context) (*jsrt.Runtime, error) {
	e.scripts.mu.Lock()
	defer e.scripts.mu.Unlock()
	if e.scripts.rt != nil {
		return e.scripts.rt, nil
	}
	dir := e.Scripts.CacheDir
	if dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil || !writable(dir) {
			e.Log("scripts: compilation cache %s is not writable (%v); compiling in memory, each cold start pays the compile (contract 0108 A3)", dir, err)
			dir = ""
		}
	} else {
		e.Log("scripts: no compilation cache directory; compiling in memory, each cold start pays the compile (contract 0108 A3)")
	}
	start := time.Now()
	rt, err := jsrt.New(context.WithoutCancel(ctx), jsrt.Options{CacheDir: dir})
	if err != nil {
		return nil, fmt.Errorf("scripts: %w", err)
	}
	e.Log("scripts: runtime ready in %v (cache %q)", time.Since(start).Round(time.Millisecond), dir)
	e.scripts.rt = rt
	return rt, nil
}

func writable(dir string) bool {
	f, err := os.CreateTemp(dir, ".rk-write-*")
	if err != nil {
		return false
	}
	name := f.Name()
	f.Close()
	os.Remove(name)
	return true
}

// DefaultScriptCacheDir is the compilation cache when RANGKA_SCRIPT_CACHE is not set: the user cache directory.
func DefaultScriptCacheDir() string {
	if d := os.Getenv("RANGKA_SCRIPT_CACHE"); d != "" {
		return d
	}
	if d, err := os.UserCacheDir(); err == nil {
		return filepath.Join(d, "rangka", "scripts")
	}
	return ""
}

// scriptTrigger is why a script runs, as the run log records it.
type scriptTrigger struct {
	kind     string // event, async, api, schedule
	model    string
	record   string
	caller   string // an api call's signed-in caller
	runID    string
	before   store.Record
	recordOf *meta.Model // the record's model, for an event script's notices
}

// scriptsRun reports whether o's writes run event scripts: a person's or a token's own write, not the kernel's, a
// flow's, a Go hook's or a script's (a script's writes never start scripts, so scripts cannot recurse).
func (o *op) scriptsRun() bool {
	return !o.actor.System && o.hook == "" && !o.inFlow && o.script == ""
}

// ScriptError is a failed synchronous run: 422 script_failed {script, message, field?, line?} (contract 0108 §6).
func scriptError(s *meta.Script, msg, field string, line int, issues []Issue, limit string) error {
	d := map[string]any{"script": s.Name}
	if field != "" {
		d["field"] = field
	}
	if line > 0 {
		d["line"] = line
	}
	if limit != "" {
		d["limit"] = limit
	}
	if len(issues) > 0 {
		d["errors"] = issues
	}
	return &StatusError{Status: 422, Code: ScriptFailedCode, Msg: msg, Detail: d}
}

// recordFor is rec as the script's identity reads it: computed status, then hidden fields and passwords dropped.
func (o *op) recordFor(m *meta.Model, rec store.Record) store.Record {
	if rec == nil {
		return nil
	}
	return o.e.Redact(o.actor, m, o.e.Output(m, cloneRecord(rec)))
}

// beforeSave runs m's before_save scripts on rec (a create when cur is nil) and applies each one's patch: the
// fields it sets, if the person may write them, then a recompute. A script that returns {error, field} fails the
// save.
func (o *op) beforeSave(m *meta.Model, rec, cur store.Record) (store.Record, error) {
	if !o.scriptsRun() {
		return rec, nil
	}
	for _, s := range o.registry().ScriptsOn(m.Name, meta.ScriptBeforeSave) {
		if !s.RunsOnServer() {
			continue
		}
		v, ran, err := o.runScript(s, o.recordFor(m, rec), scriptTrigger{kind: "event", model: m.Name, record: str(rec["name"]), before: cur, recordOf: m})
		if err != nil || !ran || v == nil {
			if err != nil {
				return nil, err
			}
			continue
		}
		patch, ok := v.(map[string]any)
		if !ok {
			return nil, scriptError(s, "before_save must return an object of field values, or {error, field}", "", 0, nil, "")
		}
		if msg, has := patch["error"]; has {
			field := str(patch["field"])
			return nil, scriptError(s, str(msg), field, 0, []Issue{{Field: field, Code: ScriptFailedCode, Message: str(msg)}}, "")
		}
		if err := o.patchAllowed(s, m, patch); err != nil {
			return nil, err
		}
		next, issues := o.e.normalizeIn(o.registry(), m, patch, rec, false)
		if len(issues) > 0 {
			return nil, scriptError(s, issues[0].Message, issues[0].Field, 0, issues, "")
		}
		rec = next
		o.prepare(m, rec, false)
		action := "write"
		if cur == nil {
			action = "create"
		}
		if err := o.authorize(m, action, o.e.Output(m, copyRecord(rec))); err != nil { // the grant holds after the patch too
			return nil, err
		}
	}
	return rec, nil
}

// patchAllowed checks a before_save patch when the script runs (contract 0108 §2): only the model's own fields, not
// a system key, the workflow field, a table, a computed, read-only or money-twin field, or one the person may not
// write.
func (o *op) patchAllowed(s *meta.Script, m *meta.Model, patch map[string]any) error {
	locked := o.e.lockedFields(o.actor, m)
	keys := make([]string, 0, len(patch))
	for k := range patch {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		f := m.Field(k)
		why := ""
		switch {
		case SystemKeys[k]:
			why = "is kept by the kernel"
		case f == nil:
			why = "is not a field of " + m.Name
		case k == workflowField(m):
			why = "is the workflow field; only a transition moves it"
		case f.Type == "table":
			why = "is a table; a patch sets the document's own fields"
		case f.ReadOnly || f.Compute != "" || f.MoneyOf() != "":
			why = "is read-only or computed"
		case locked[k]:
			why = "may not be written by " + o.actor.ID
		}
		if why != "" {
			return scriptError(s, "before_save patch: "+k+" "+why, k, 0, nil, "")
		}
	}
	return nil
}

// validateScripts runs m's validate scripts on rec, the record as it will be saved. Every error they return fails
// the save, field by field.
func (o *op) validateScripts(m *meta.Model, rec, cur store.Record) error {
	if !o.scriptsRun() {
		return nil
	}
	for _, s := range o.registry().ScriptsOn(m.Name, meta.ScriptValidate) {
		if !s.RunsOnServer() {
			continue
		}
		v, ran, err := o.runScript(s, o.recordFor(m, rec), scriptTrigger{kind: "event", model: m.Name, record: str(rec["name"]), before: cur, recordOf: m})
		if err != nil {
			return err
		}
		if !ran || v == nil {
			continue
		}
		var list []any
		switch x := v.(type) {
		case []any:
			list = x
		case map[string]any:
			list = []any{x}
		default:
			return scriptError(s, "validate must return nothing, {error, field} or a list of them", "", 0, nil, "")
		}
		var issues []Issue
		for _, it := range list {
			im, ok := it.(map[string]any)
			if !ok || str(im["error"]) == "" {
				continue
			}
			issues = append(issues, Issue{Field: str(im["field"]), Code: ScriptFailedCode, Message: str(im["error"])})
		}
		if len(issues) > 0 {
			return scriptError(s, issues[0].Message, issues[0].Field, 0, issues, "")
		}
	}
	return nil
}

// afterScripts runs (or queues, async: true) m's scripts of on (after_save, after_submit, after_cancel) on the saved
// record, with ctx.before.
func (o *op) afterScripts(m *meta.Model, rec, before store.Record, on string) error {
	if !o.scriptsRun() {
		return nil
	}
	for _, s := range o.registry().ScriptsOn(m.Name, on) {
		if s.Async {
			if err := o.queueScript(s, m, rec, before); err != nil {
				return err
			}
			continue
		}
		if _, _, err := o.runScript(s, o.recordFor(m, rec), scriptTrigger{kind: "event", model: m.Name, record: str(rec["name"]), before: before, recordOf: m}); err != nil {
			return err
		}
	}
	return nil
}

// queueScript writes an async run's queue row in the triggering transaction (contract 0108 §6): the next tick runs
// it as the person, at least once.
func (o *op) queueScript(s *meta.Script, m *meta.Model, rec, before store.Record) error {
	if o.e.Queue == nil {
		return &StatusError{Status: 503, Code: "no_queue", Msg: "script " + s.Name + " runs in the background but the queue is not running"}
	}
	if disabled, err := store.IsScriptDisabled(o.ctx, o.tx, o.actor.Org, s.Name); err != nil || disabled {
		return err
	}
	args := map[string]any{"script": s.Name, "version": s.Version, "model": m.Name, "name": str(rec["name"]), "event": s.On,
		"actor": o.actor.JobArgs()}
	if before != nil {
		args["before"] = map[string]any(o.recordFor(m, before))
	}
	_, err := o.e.Queue.Enqueue(o.ctx, o.tx, ScriptJobKind, o.actor.Org, args, EnqueueOpts{MaxAttempts: ScriptAsyncRetries + 1})
	return err
}

// newRunID is a fresh id for a synchronous run.
func newRunID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "run_" + hex.EncodeToString(b)
}

// runScript runs s in o's transaction as o.actor. ran is false when the owner disabled s. A failure is the
// script_failed error of contract 0108 §6, and the run is logged either way.
func (o *op) runScript(s *meta.Script, arg any, t scriptTrigger) (v any, ran bool, err error) {
	if disabled, err := store.IsScriptDisabled(o.ctx, o.tx, o.actor.Org, s.Name); err != nil {
		return nil, false, err
	} else if disabled {
		return nil, false, nil
	}
	rt, err := o.e.ScriptRuntime(o.ctx)
	if err != nil {
		return nil, false, err
	}
	if t.runID == "" {
		t.runID = newRunID()
	}
	lim := s.Limit()
	cpu := time.Duration(lim.CPUMs) * time.Millisecond
	if dl, ok := o.ctx.Deadline(); ok && time.Until(dl) < cpu {
		cpu = max(time.Until(dl), time.Millisecond)
	}
	now := o.e.Now()
	h := &scriptHost{o: o, s: s, t: t, now: now, maxRows: lim.Rows}
	sctx := map[string]any{"run_id": t.runID, "script": s.Name, "on": s.On}
	if t.model != "" {
		sctx["model"] = t.model
	}
	if s.IsAfter() || s.On == meta.ScriptBeforeSave || s.On == meta.ScriptValidate {
		if t.before != nil && t.recordOf != nil {
			sctx["before"] = map[string]any(o.recordFor(t.recordOf, t.before))
		} else {
			sctx["before"] = nil
		}
	}
	if t.caller != "" {
		sctx["caller"] = t.caller
	}
	prev := o.script
	o.script = s.Name
	res, rerr := rt.Run(o.ctx, jsrt.Run{Source: s.Source, Func: s.On, Arg: arg, Ctx: sctx, Mode: jsrt.Server,
		Host:   jsrt.Host{Call: h.call, Log: h.log, Now: now, Seed: seedOf(t.runID)},
		Limits: jsrt.Limits{CPU: cpu, MemoryMB: lim.MemoryMB, Calls: lim.Calls}})
	o.script = prev
	run := store.ScriptRun{Org: o.actor.Org, Script: s.Name, Version: s.Version, Trigger: t.kind, Event: s.On, Model: t.model,
		Record: t.record, Caller: t.caller, Actor: o.actor.ID, RunID: t.runID, Started: now, CPUus: res.Stats.ScriptTime.Microseconds(),
		Memory: int64(res.Stats.Memory), Calls: res.Stats.Calls, Outcome: store.ScriptOK, Log: h.logText()}
	var out error
	if rerr != nil {
		var le *jsrt.LimitError
		var se *jsrt.ScriptError
		switch {
		case errors.As(rerr, &le):
			run.Outcome, run.Error = store.ScriptLimit, le.Error()
			out = scriptError(s, "Skrip "+s.Name+" berhenti: "+le.Error(), "", 0, nil, le.Kind)
		case errors.As(rerr, &se):
			run.Outcome, run.Error, run.Line = store.ScriptFailed, se.Message, se.Line
			out = scriptError(s, se.Message, "", se.Line, nil, "")
		case o.ctx.Err() != nil:
			run.Outcome, run.Error = store.ScriptFailed, "the request ended before the script did: "+o.ctx.Err().Error()
			out = scriptError(s, "Skrip "+s.Name+" tidak selesai sebelum permintaan berakhir", "", 0, nil, "")
		default:
			run.Outcome, run.Error = store.ScriptFailed, rerr.Error()
			out = scriptError(s, "Skrip "+s.Name+" gagal dijalankan", "", 0, nil, "")
		}
	}
	h.scrub(&run)
	if out != nil {
		var se *StatusError
		if errors.As(out, &se) { // the error that leaves is scrubbed like the log (contract 0108 §7)
			se.Msg = h.scrubText(se.Msg)
		}
	}
	o.scriptRuns = append(o.scriptRuns, run)
	if out != nil {
		return nil, true, out
	}
	return res.Value, true, nil
}

// seedOf seeds Math.random from the run id, so a run replays with the same id.
func seedOf(id string) uint64 {
	var h uint64 = 1469598103934665603
	for i := 0; i < len(id); i++ {
		h ^= uint64(id[i])
		h *= 1099511628211
	}
	if h == 0 {
		h = 1
	}
	return h
}

// flushScriptRuns writes the runs a unit of work logged, after it ended (a failed run's transaction rolled back, so
// its row is written on its own), then raises the owner notice of a script that fails too often.
func (o *op) flushScriptRuns() {
	if len(o.scriptRuns) == 0 || o.dryRun {
		return
	}
	ctx := pg.WithOrg(context.WithoutCancel(o.ctx), o.actor.Org)
	runs := o.scriptRuns
	o.scriptRuns = nil
	if err := store.InsertScriptRuns(ctx, o.e.DB, runs); err != nil {
		o.e.Log("scripts: log %d runs: %v", len(runs), err)
		return
	}
	seen := map[string]bool{}
	for _, r := range runs {
		o.e.Tel.ScriptRun(r.Trigger, r.Outcome, time.Duration(r.CPUus)*time.Microsecond)
		if r.Outcome != store.ScriptFailed && r.Outcome != store.ScriptLimit {
			continue
		}
		o.e.captureScript(ctx, r)
		if seen[r.Script] {
			continue
		}
		seen[r.Script] = true
		o.e.scriptFailing(ctx, r.Org, r.Script)
	}
}

// captureScript enters a run that threw or hit a limit in the error log (contract 0131 x 0108), source script, kind
// the script, with the request id (or the job id) of what ran it. A script's own refusal ({error, field}) is an answer,
// not a failure, and is not entered. An async run that may still be retried is a warning, as the queue's job entries
// are; the capture marks the job run, so the queue does not enter the same failure again.
func (e *Engine) captureScript(ctx context.Context, r store.ScriptRun) {
	if e.Errors == nil {
		return
	}
	level := errlog.LevelError
	if r.Trigger == "async" {
		level = errlog.LevelWarn
	}
	e.Errors.Capture(ctx, errlog.Entry{Org: r.Org, Source: errlog.SourceScript, Kind: r.Script, Level: level, Code: ScriptFailedCode,
		Message: r.Error, Model: r.Model, Record: r.Record, Actor: r.Actor})
}

// scriptFailing raises kernel.script.failing when more than half of a script's last 20 runs failed or hit a limit
// (contract 0108 §6): once per script, org and day. The kernel never disables a script on its own.
func (e *Engine) scriptFailing(ctx context.Context, org, script string) {
	day := e.Now().In(e.Location()).Format("2006-01-02")
	memo := org + "|" + script
	if e.scriptNotices.seen(day, memo) {
		return
	}
	outs, err := store.ScriptOutcomes(ctx, e.DB, org, script, ScriptFailingRuns)
	if err != nil || len(outs) < ScriptFailingRuns {
		return
	}
	bad := 0
	for _, x := range outs {
		if x == store.ScriptFailed || x == store.ScriptLimit {
			bad++
		}
	}
	if bad*2 <= len(outs) {
		return
	}
	e.scriptNotices.mark(day, memo)
	args := func(_ locale.Locale) map[string]string {
		return map[string]string{"script": script, "bad": fmt.Sprint(bad)}
	}
	err = e.KernelNotice(ctx, org, NoticeEvent{
		ID: ScriptFailingKind + ":" + script + ":" + day, Kind: ScriptFailingKind, Severity: "warn", To: NoticeTo{Owner: true},
		Title: "Skrip " + script + " sering gagal", Text: fmt.Sprintf("%d dari %d jalannya yang terakhir gagal. Pertimbangkan mematikannya dari halaman skrip.", bad, len(outs)),
		Link: "/console/#/scripts/" + script, Data: map[string]any{"script": script, "failed": bad, "runs": len(outs)},
		Local: kernelNotice("Skrip {script} sering gagal", "{bad} dari 20 jalannya yang terakhir gagal. Pertimbangkan mematikannya dari halaman skrip.", args),
	})
	if err != nil {
		e.Log("scripts: failing notice for %s in %s: %v", script, org, err)
	}
}

// ScriptActor is the identity of an api or schedule script (contract 0108 §4): its run_as role, recorded as
// script:<name> (run_as <role>).
func ScriptActor(org string, s *meta.Script) Actor {
	return Actor{Org: org, ID: "script:" + s.Name + " (run_as " + s.RunAs + ")", Roles: []string{s.RunAs}}
}

// CallScript runs api script name with body for caller (who holds the call grant; the server checked it) and
// returns its JSON value (contract 0108 §3).
func (e *Engine) CallScript(ctx context.Context, org, name, caller string, body any) (any, error) {
	s := e.Reg().Script(name)
	if s == nil || s.On != meta.ScriptAPI {
		return nil, notFound("script " + name)
	}
	var out any
	err := e.run(ctx, ScriptActor(org, s), func(o *op) error {
		v, ran, err := o.runScript(s, body, scriptTrigger{kind: "api", caller: caller})
		if err != nil {
			return err
		}
		if !ran {
			return &StatusError{Status: 409, Code: "script_disabled", Msg: "Skrip " + name + " sedang dimatikan oleh pemilik usaha."}
		}
		out = v
		return nil
	})
	return out, err
}

// ScriptJob is a queued script run: an async after_* (Event set) or a schedule slot.
type ScriptJob struct {
	ID          int64
	Org         string
	Args        map[string]any
	Attempt     int
	MaxAttempts int
	// Deadline is the end of the tick running the job (contract 0040): the run never outlives it; zero = none
	Deadline time.Time
}

// errScriptRetry wraps an async run's failure with the wait before its next attempt.
type ScriptRetry struct {
	After time.Duration
	Err   error
}

func (r *ScriptRetry) Error() string { return r.Err.Error() }
func (r *ScriptRetry) Unwrap() error { return r.Err }

// RunScriptJob runs one queued script run. An async run that fails is retried after ScriptRetryDelays (a
// *ScriptRetry), and its last failure raises kernel.script.gave_up to the owner. A disabled, removed or changed
// script is skipped; an async run whose person was removed fails with actor_gone.
func (e *Engine) RunScriptJob(ctx context.Context, j ScriptJob) (any, error) {
	ctx = pg.WithOrg(ctx, j.Org)
	if !j.Deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, j.Deadline)
		defer cancel()
	}
	name := meta.Str(j.Args, "script")
	s := e.Reg().Script(name)
	runID := fmt.Sprintf("job_%d", j.ID)
	if s == nil {
		return map[string]any{"skipped": "script " + name + " is not installed any more"}, nil
	}
	if meta.Str(j.Args, "event") == "" { // a schedule slot: one attempt; the next slot is the retry
		if s.On != meta.ScriptSchedule {
			return map[string]any{"skipped": "script " + name + " is not a schedule script any more"}, nil
		}
		err := e.run(ctx, ScriptActor(j.Org, s), func(o *op) error {
			_, _, err := o.runScript(s, nil, scriptTrigger{kind: "schedule", runID: runID})
			return err
		})
		return map[string]any{"script": name, "run_id": runID}, err
	}
	if !s.IsAfter() || !s.Async || s.On != meta.Str(j.Args, "event") {
		return map[string]any{"skipped": "script " + name + " is not an async " + meta.Str(j.Args, "event") + " script any more"}, nil
	}
	a, err := e.scriptPerson(ctx, j.Org, JobActor(j.Org, j.Args["actor"]))
	if err == nil {
		err = e.run(ctx, a, func(o *op) error {
			m, err := o.model(meta.Str(j.Args, "model"))
			if err != nil {
				return err
			}
			rec, err := o.load(m, meta.Str(j.Args, "name"))
			if err != nil {
				return err
			}
			before := store.Record(meta.AsMap(j.Args["before"]))
			_, _, err = o.runScript(s, o.recordFor(m, rec), scriptTrigger{kind: "async", model: m.Name, record: str(rec["name"]), runID: runID, before: before, recordOf: m})
			return err
		})
	}
	if err == nil {
		return map[string]any{"script": name, "run_id": runID}, nil
	}
	if j.Attempt >= j.MaxAttempts {
		e.scriptGaveUp(context.WithoutCancel(ctx), j.Org, name, runID, err)
		return nil, err
	}
	return nil, &ScriptRetry{After: ScriptRetryDelays[min(max(j.Attempt-1, 0), len(ScriptRetryDelays)-1)], Err: err}
}

// errActorGone is an async run whose person is no longer a member (contract 0108 §4).
var errActorGone = &StatusError{Status: 409, Code: "actor_gone", Msg: "Orang yang memicu skrip ini sudah bukan anggota usaha."}

// scriptPerson is the member an async run runs as, with their roles and outlets now (a member demoted meanwhile
// runs with the rights they have now), or actor_gone.
func (e *Engine) scriptPerson(ctx context.Context, org string, a Actor) (Actor, error) {
	if a.System || a.ID == "" {
		return Actor{}, errActorGone
	}
	res, err := e.DB.Query(pg.WithOrg(ctx, org), `select m.role, coalesce(m.record, ''), m.outlets from rk_members m join rk_users u on u.id = m.user_id
		where m.org_id = $1 and lower(u.email) = lower($2)`, org, a.ID)
	if err != nil {
		return Actor{}, err
	}
	if len(res.Rows) == 0 {
		return Actor{}, errActorGone
	}
	out := Actor{Org: org, ID: a.ID, UserName: a.UserName}
	for _, r := range res.Rows {
		if role := str(r[0]); role != "" && !slices.Contains(out.Roles, role) {
			out.Roles = append(out.Roles, role)
		}
		if rec := str(r[1]); rec != "" {
			out.UserName = rec
		}
		out.Outlets = append(out.Outlets, meta.StrList(r[2])...)
	}
	return out, nil
}

// scriptGaveUp tells the owner that an async run failed for the last time (contract 0108 §6).
func (e *Engine) scriptGaveUp(ctx context.Context, org, script, runID string, cause error) {
	msg := logx.RedactString(cause.Error())
	if len(msg) > 200 {
		msg = strings.ToValidUTF8(msg[:200], "") + "…"
	}
	args := func(_ locale.Locale) map[string]string { return map[string]string{"script": script, "error": msg} }
	err := e.KernelNotice(ctx, org, NoticeEvent{
		ID: ScriptGaveUpKind + ":" + runID, Kind: ScriptGaveUpKind, Severity: "high", To: NoticeTo{Owner: true},
		Title: "Skrip " + script + " menyerah", Text: "Skrip ini gagal empat kali dan tidak dicoba lagi: " + msg,
		Link: "/console/#/scripts/" + script, Data: map[string]any{"script": script, "run_id": runID},
		Local: kernelNotice("Skrip {script} menyerah", "Skrip ini gagal empat kali dan tidak dicoba lagi: {error}", args),
	})
	if err != nil {
		e.Log("scripts: gave-up notice for %s in %s: %v", script, org, err)
	}
}

// ScriptSchedules lists the installed schedule scripts by name, for the scheduler.
func ScriptSchedules(reg *meta.Registry) []*meta.Script {
	var out []*meta.Script
	for _, s := range reg.Scripts() {
		if s.On == meta.ScriptSchedule && s.Schedule != "" {
			out = append(out, s)
		}
	}
	return out
}

// DisableScript is the owner's switch (contract 0108 §6): the script is skipped from the next call on. Audited.
func (e *Engine) DisableScript(ctx context.Context, org, name, by string) (bool, error) {
	s := e.Reg().Script(name)
	if s == nil {
		return false, notFound("script " + name)
	}
	ctx = pg.WithOrg(ctx, org)
	changed, err := store.DisableScript(ctx, e.DB, org, name, by, s.Version)
	if err != nil || !changed {
		return changed, err
	}
	return true, store.Audit(ctx, e.DB, org, by, "script.disabled", "script/"+name, "script "+name+" disabled by the owner", map[string]any{"version": s.Version})
}
