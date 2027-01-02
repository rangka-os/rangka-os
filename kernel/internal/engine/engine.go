// Package engine runs the document lifecycle on top of the store: defaults, computed fields, rules, naming
// at submit, immutability, cancel and amend, actions and hooks, list queries and dashboards. Its semantics
// follow the browser prototype (rangka-os/web/app/engine.js).
package engine

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/cache"
	"github.com/rangka-os/rangka-os/kernel/internal/errlog"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/plan"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/telemetry"
)

// Actor is who performs an operation.
type Actor struct {
	Org      string   // organisation id
	ID       string   // email of the person, or "system"/"seed"/"flow:<name>"
	UserName string   // the user record the person is (USR-001); user.name in CEL
	Roles    []string // member roles (owner, sales_manager, …)
	Human    bool     // signed in with a browser session (not a token)
	Outlets  []string // the member's outlets in Org (user.outlets in CEL; row scope, contract 0010 §5)
	// System marks kernel-internal actors (seed, flows and automations the kernel starts): they bypass
	// permission checks. Queue jobs replaying a person's action keep that person's roles and System=false.
	System bool
	// Device is the paired device the request came from (contract 0058 §2); nil otherwise. CEL reads it as device.
	Device *DeviceRef
	// Key narrows an app key (contract 0164); nil for every other actor.
	Key *KeyReach
}

// KeyReach is what an app key may read beyond what its roles allow: models, and models whose sensitive fields it gets.
type KeyReach struct{ Reads, Sensitive map[string]bool }

// DeviceRef is a paired device as the engine sees it: the CEL device object {id, code, outlet} (contract 0030 §4,
// 0058 §2).
type DeviceRef struct{ ID, Code, Outlet string }

// Enqueuer puts background jobs on the queue (implemented by package jobs).
type Enqueuer interface {
	Enqueue(ctx context.Context, q pg.Querier, kind, org string, args map[string]any, opts EnqueueOpts) (int64, error)
}

// EnqueueOpts tune a job.
type EnqueueOpts struct {
	MaxAttempts int
	UniqueKey   string
	RunAt       time.Time
}

// Engine is the lifecycle runtime. The registry can be swapped while serving (change sets reload it).
type Engine struct {
	// cursorKey seals timeline cursors (contract 0105 §4), loaded from rk_keys on first use
	cursorMu  sync.Mutex
	cursorKey []byte
	reg       atomic.Pointer[meta.Registry]
	gate      regGate        // a reload waits for running units of work (reggate.go)
	isolation isolationCache // the recorded tenant isolation mode (contract 0162 §2)
	DB        *pg.Pool
	Now       func() time.Time
	Hooks     map[string]Hook
	Cache     cache.Cache
	Queue     Enqueuer
	// Notices is how notices leave the kernel beyond its inbox (contract 0066 §3, §4.2).
	Notices NoticeConfig
	// NextRun is the first time after t a cron spec matches, in system.rk scheduler.timezone (the server sets it from
	// the scheduler); nil = schedules cannot be saved (contract 0121 §4).
	NextRun func(spec string, t time.Time) (time.Time, error)
	// CallTarget resolves a flow's call: (connector.action or a port) to the connector, the action and the job
	// options (retry.max, idempotency); nil = calls are only recorded (no connector runtime).
	CallTarget func(reg *meta.Registry, call string, input map[string]any) (connector, action string, opts EnqueueOpts, err error)
	// RunJob runs a queued job in the caller's goroutine, its handler bounded by timeout when above zero, or waits
	// for the worker that holds it, and reports where it stands (contract 0139 §2: a run a person started goes on
	// with a call's answer within the request); nil = such runs answer waiting_call and the workers go on.
	RunJob func(ctx context.Context, id int64, timeout time.Duration) (JobOutcome, error)
	// CallEnvironment is the connector environment a queued call is pinned to (contract 0079 §2): the one active for
	// the org when the flow ran, read in the flow's transaction; "" = none (nil = calls are not pinned).
	CallEnvironment func(ctx context.Context, q pg.Querier, reg *meta.Registry, org, connector string) (string, error)
	OnWrite         func(org, model string)
	Log             func(format string, args ...any)
	// DropAttachments removes the blobs of atts that nothing points at any more, after the commit of a flow whose
	// delete step removed records without a bin (contract 0117 §2); nil = the blobs stay (no files store wired).
	DropAttachments func(ctx context.Context, org string, atts []store.Attachment)
	// Webhooks offers record events and emit steps to the org's outbound webhook subscriptions (contract 0092); the
	// server turns it on. Off: no subscription is read and no delivery is made.
	Webhooks bool
	// Errors is the error log a failed flow run is entered in (contract 0131 §1); nil = none.
	Errors *errlog.Recorder
	// Tel traces flow runs when OTLP traces are on (contract 0131 §4); nil = none.
	Tel *telemetry.Telemetry

	// TolerateMissingTables makes a dashboard widget over a table that does not exist yet carry an error
	// instead of failing the dashboard (live preview of a change set, contract 0015 §4).
	TolerateMissingTables bool

	// Plan caches the tenant's plan snapshot for the read-only check (contract 0028).
	Plan plan.Guard

	// Scripts is how sandboxed scripts run (contract 0108); the runtime itself is built on first use (scripts.go)
	Scripts       ScriptsConfig
	scripts       scriptRuntime
	scriptNotices dayMemo // the kernel.script.failing events of the current day

	permCache   sync.Map // *meta.Model → *modelPerms
	dashGens    sync.Map // org → *atomic.Uint64, the write generation of its dashboards (dashboard.go)
	dashGenAll  atomic.Uint64
	parentCache sync.Map                      // child *meta.Model → parent *meta.Model
	wfMigrated  atomic.Pointer[meta.Registry] // the registry whose workflow migration finished (workflow_migrate.go)
	// connectorNotices remembers the kernel.connector.needs_auth events of the current day (contract 0080 §8)
	connectorNotices dayMemo

	// VirtualCall sends one connector action within the request for a virtual model's source (contract 0157 §3): the
	// connector runtime's Call (scrubbed, audited, never retried); nil = connector sources answer 502.
	VirtualCall func(ctx context.Context, org, connector, action string, input map[string]any) (map[string]any, error)
	virtual     virtualCache // the rows of recent connector source calls (contract 0157 §3)
}

// New makes an engine with the built-in hooks.
func New(db *pg.Pool, reg *meta.Registry) *Engine {
	e := &Engine{DB: db, Now: time.Now, Hooks: map[string]Hook{}, Cache: cache.NewMemory(64 << 20), Log: func(string, ...any) {}}
	e.reg.Store(reg)
	registerBuiltinHooks(e)
	return e
}

// Reg returns the current registry.
func (e *Engine) Reg() *meta.Registry { return e.reg.Load() }

// SetRegistry swaps the registry (live metadata reload). It waits until no unit of work is running and holds new
// ones back while it swaps, so none sees two registries (reggate.go). It must not be called inside a unit of work.
func (e *Engine) SetRegistry(r *meta.Registry) {
	e.gate.swap(func() {
		e.reg.Store(r)
		e.permCache.Clear()
		e.parentCache.Clear()
		if e.Cache != nil {
			e.bumpDashGen("")
			e.Cache.DeletePrefix("dash:")
		}
	})
}

// Location is the organisation time zone (config.timezone, else scheduler.timezone, else UTC).
func (e *Engine) Location() *time.Location {
	r := e.Reg()
	for _, tz := range []any{r.SiteConfig("timezone"), r.SystemConfig("scheduler.timezone")} {
		if s, ok := tz.(string); ok && s != "" {
			if loc := loadLocation(s); loc != nil {
				return loc
			}
		}
	}
	return time.UTC
}

// locations caches time.LoadLocation by name: it reads the zoneinfo file on every call, and Location runs for
// every record a request creates or computes (card t_58a60f6b: 16% of a submit's CPU, all file syscalls).
var locations sync.Map

// loadLocation is time.LoadLocation through the cache; nil when the name is unknown (not cached, so a zoneinfo
// installed later is found).
func loadLocation(name string) *time.Location {
	if v, ok := locations.Load(name); ok {
		return v.(*time.Location)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil
	}
	locations.Store(name, loc)
	return loc
}

// Today is the ISO date in the organisation time zone.
func (e *Engine) Today() string { return e.Now().In(e.Location()).Format("2006-01-02") }

// ---------- errors

// Issue is one validation problem or warning.
type Issue struct {
	Field   string `json:"field,omitempty"`
	Rule    string `json:"rule,omitempty"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ValidationError is returned with HTTP 422.
type ValidationError struct {
	Errors     []Issue `json:"errors"`
	Warnings   []Issue `json:"warnings"`
	NeedsForce bool    `json:"needs_force,omitempty"`
}

func (v *ValidationError) Error() string {
	var parts []string
	for _, i := range v.Errors {
		parts = append(parts, i.Message)
	}
	if len(parts) == 0 {
		for _, i := range v.Warnings {
			parts = append(parts, i.Message)
		}
		return "confirm warnings: " + strings.Join(parts, "; ")
	}
	return strings.Join(parts, "; ")
}

// StatusError carries an HTTP status (404, 409, 400, 501). Detail, when set, adds keys to the error body beside code
// and message (state_locked carries state and field, contract 0107 §4).
type StatusError struct {
	Status int
	Code   string
	Msg    string
	Detail map[string]any
}

func (s *StatusError) Error() string { return s.Msg }

func notFound(what string) error {
	return &StatusError{Status: 404, Code: "not_found", Msg: what + " not found"}
}
func conflict(code, msg string) error {
	return &StatusError{Status: 409, Code: code, Msg: msg}
}
func badRequest(msg string) error { return &StatusError{Status: 400, Code: "bad_request", Msg: msg} }

// ---------- transactions

// op is one unit of work: a transaction plus the actor and the models it touched.
type op struct {
	ctx   context.Context
	tx    *pg.Tx
	e     *Engine
	actor Actor
	// fresh is the unit of work's start snapshot in database isolation mode (contract 0162 §2), nil otherwise
	fresh *store.FreshLocks
	// reg is the registry the unit of work started on: every model, flow and rule it reads comes from it, even when a
	// reload swaps the engine's registry meanwhile (audit 14 Nov, rangka-os#185 N3)
	reg     *meta.Registry
	touched map[string]bool
	links   map[string]map[string]any
	// approving is set while Approve runs the approved verb: earlier approved requests then satisfy hold.
	approving bool
	// inFlow is set while a flow runs: its own writes do not start record-event flows again.
	inFlow bool
	// eventRecord is "<model>/<name>" of the record whose save runs its record flows right now (recordFlowsWith): a
	// delete step of such a flow may not remove it (contract 0117 §2)
	eventRecord string
	// changedSeen holds <flow>\x00<record> for each <model>.changed flow the unit of work ran: once per record (contract
	// 0116 §1)
	changedSeen map[string]bool
	// manualRun is set for a flow a caller started through REST with an event of their own (contract 0026).
	manualRun bool
	// patchUnit is the unit whose data patch the unit of work runs (contract 0134 §3): its steps write only that unit's
	// models
	patchUnit string
	// dryRun: the unit of work is always rolled back (a mapping preview, contract 0081 §5); nothing it does may leave a
	// trace outside the transaction, so notices are not sent and take no rate slot
	dryRun bool
	// first is the first record the unit of work wrote (<model>/<name>); primary the first document it submitted or
	// cancelled (the verb's own document, written after its hooks). The target of an idempotency key is primary, else
	// first.
	first, primary string
	// expect is UpdateIf's precondition, checked once by the update it guards
	expect map[string]any
	// draftOnly is UpdateDraft's: the update it guards refuses a record that is not a draft (contract 0119 §3)
	draftOnly bool
	// stamp is an import update's: the record's modified_at as previewed; a different stored value is 409
	// import_stale (contract 0132 §5)
	stamp string
	// counters are the v0 counters this attempt took a name from (nextName): if a write then finds that name
	// taken, run moves them past the existing names and starts again (staleCounter)
	counters []counterRef
	// deviceCreate and deviceSubmit mark the device write's own document (contract 0058 §3): the record the unit's
	// Engine.Create makes, or <model>/<draft> that its Engine.Submit submits; only it takes the device's name
	deviceCreate bool
	deviceSubmit string
	// insertCheck is WithInsertCheck's check for the record Engine.Create makes (contract 0130 §4); create takes it
	// once, so records a flow of the unit creates are not checked
	insertCheck InsertCheck
	// pins are the device's computed money for the next prepare of the device write's own document (contract 0058
	// §10); drift marks that prepare to record edge_price_drift, driftDone that the unit already did
	pins             map[string]any
	drift, driftDone bool
	// override is set while check runs over the device write's own paid document: its rule failures become
	// rule_overridden exceptions (overrideRules)
	override bool
	// exceptions are the head-office exceptions of a device write, written when the unit commits
	exceptions []pendingException
	// hist is the record history of the unit (contract 0101), shared by every op of it and written just before it
	// commits; flow, flowRun and hook attribute its versions to the flow run or hook writing at the time
	hist                *historyBuf
	flow, flowRun, hook string
	// cascadeOf is the uid of the record whose delete is cascading while a cascaded record's delete steps run (its
	// Sampah entry is tied to it, contract 0106 §4); unbinned the cascaded records deleted without a bin, whose
	// attachments the caller removes after the commit
	cascadeOf string
	unbinned  []RecordRef
	// mergeInto maps <model>/<name> of a merge's source to its target while the merge deletes it (contract 0124 §5)
	mergeInto map[string]string
	// inTransition is set while a workflow transition writes its own record (contract 0107 §3): the write passes
	// the workflow field lock and the per-state edit rights
	inTransition bool
	// transitionNote is the transition the next version of its record records; overlay the state and values a
	// transition hands to the submit or cancel it runs (workflow.go)
	transitionNote *transitionNote
	overlay        *verbOverlay
	// noticeDrops are the notice drop rows this attempt wrote (store.TakeNoticeSlot)
	noticeDrops store.NoticeDrops
	// hooks are the org's active outbound webhook subscriptions, read once per unit of work (contract 0092)
	hooks *[]WebhookSub
	// hookCount is how many webhook deliveries this unit of work made (WebhookMaxPerUnit)
	hookCount int
	// script is the script running now (contract 0108): its writes start no scripts; scriptRuns are the runs the
	// unit of work logged, written after it ends (flushScriptRuns)
	script     string
	scriptRuns []store.ScriptRun
	// followTold holds <model>/<name> of each record whose followers this unit of work told of a write (contract 0151 §2)
	followTold map[string]bool
}

// counterRef is one v0 counter (rk_naming) and the model whose names it numbers.
type counterRef struct{ model, prefix string }

// staleCounter is an attempt that failed because a name a v0 counter gave is already taken: rows written outside
// the counter after it started (SQL, a partial restore). err is what the attempt returned.
type staleCounter struct {
	refs []counterRef
	err  error
}

func (s *staleCounter) Error() string { return s.err.Error() }
func (s *staleCounter) Unwrap() error { return s.err }

// nameTaken: err is the unique violation of a record's name (the table's primary key), as store or dbIssue
// reports it.
func nameTaken(err error) bool {
	var pe *pg.Error
	if errors.As(err, &pe) && pe.Code == "23505" && strings.HasSuffix(pe.Constraint, "_pkey") {
		return true
	}
	var ve *ValidationError
	if errors.As(err, &ve) {
		for _, is := range ve.Errors {
			if is.Field == "name" && is.Code == "unique" {
				return true
			}
		}
	}
	return false
}

// writeAttempts bounds how often run starts a unit of work again after it lost a race (contract 0025).
const writeAttempts = 8

// run executes fn as one unit of work in one transaction (READ COMMITTED; flows that read a model hold its lock, see
// lockFlowRead). When the transaction fails because a concurrent one won (a deadlock, SQLSTATE 40P01, or a
// serialization failure, 40001), run rolls back and runs fn again from current data, up to writeAttempts times
// (contract 0025). fn must build its results inside the attempt.
//
// A v0 counter reads only its own row, so a name written outside it after it started (rows loaded by SQL, a
// partial restore) is not seen until the counter gives that name: the write then fails on the name, and run moves
// the counters the attempt used past the existing names (store.SyncCounter, the one read of the model's table)
// and runs fn again, once (contract 0009 §4, card t_32af87a2).
func (e *Engine) run(ctx context.Context, a Actor, fn func(o *op) error) error {
	var err error
	synced := false
	relocks := &freshRelocks{}
	for attempt := 1; ; attempt++ {
		var retry bool
		retry, err = e.runOnce(ctx, a, fn, relocks)
		var sc *staleCounter
		if errors.As(err, &sc) {
			if synced || attempt >= writeAttempts || ctx.Err() != nil {
				err = sc.err
				break
			}
			if serr := e.syncCounters(ctx, a.Org, sc.refs); serr != nil {
				err = serr
				break
			}
			synced = true
			continue
		}
		if !retry || attempt >= writeAttempts || ctx.Err() != nil {
			break
		}
		// back off a little, longer each time, with jitter so the two losers do not collide again
		d := time.Duration(attempt*attempt)*5*time.Millisecond + time.Duration(rand.Int63n(int64(10*time.Millisecond)))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
		}
	}
	if err != nil && errors.Is(err, errConflict) {
		err = conflict("write_conflict", "Data ini sedang diubah orang lain bersamaan. Coba simpan lagi.")
	}
	if err != nil {
		e.captureFlow(ctx, a, err)
	}
	return err
}

// syncCounters moves each counter past the existing names of its model, in a transaction of its own (the failed
// attempt has rolled back and released the counter rows).
func (e *Engine) syncCounters(ctx context.Context, org string, refs []counterRef) error {
	tx, err := e.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// one pass per counter, in a fixed order, so two catching up at once do not lock rows in opposite orders
	refs = slices.Clone(refs)
	slices.SortFunc(refs, func(a, b counterRef) int { return strings.Compare(a.prefix+"\x00"+a.model, b.prefix+"\x00"+b.model) })
	refs = slices.Compact(refs)
	for _, r := range refs {
		if err := store.SyncCounter(ctx, tx, org, r.model, r.prefix); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// errConflict marks a unit of work that still lost its race after writeAttempts.
var errConflict = errors.New("engine: concurrent write conflict")

// runOnce is one attempt of run; retry reports a lost race (the transaction is rolled back).
func (e *Engine) runOnce(ctx context.Context, a Actor, fn func(o *op) error, relocks *freshRelocks) (retry bool, err error) {
	ctx, leave, err := e.gate.enter(ctx) // per attempt: a retry after a reload runs whole on the new registry
	if err != nil {
		return false, err
	}
	defer leave()
	tx, err := e.DB.Begin(ctx)
	if err != nil {
		return false, err
	}
	fresh, err := e.startFresh(ctx, tx, relocks) // contract 0162 §2: database mode only
	if err != nil {
		tx.Rollback(ctx)
		return tx.Conflicted(), err
	}
	if fresh != nil {
		ctx = store.WithFreshLocks(ctx, fresh)
	}
	o := &op{ctx: ctx, tx: tx, e: e, actor: a, reg: e.Reg(), touched: map[string]bool{}, links: map[string]map[string]any{}, hist: &historyBuf{}, fresh: fresh}
	defer o.flushScriptRuns() // after the rollback below: a failed run is logged although its transaction is gone
	defer tx.Rollback(ctx)
	if err := fn(o); err != nil {
		if tx.Conflicted() {
			relocks.add(fresh)
			return true, fmt.Errorf("%w: %v", errConflict, err)
		}
		var sc *staleCounter
		if errors.As(err, &sc) {
			return false, err
		}
		if len(o.counters) > 0 && nameTaken(err) {
			return false, &staleCounter{refs: o.counters, err: err}
		}
		return false, err
	}
	if err := o.refuseImpersonatedWrite(); err != nil { // contract 0152 §4: the backstop behind the REST guard
		return false, err
	}
	if err := o.flushVersions(); err != nil { // contract 0101 §2: the unit's history, one statement
		if tx.Conflicted() {
			return true, fmt.Errorf("%w: %v", errConflict, err)
		}
		return false, err
	}
	if k, ok := idemFrom(ctx); ok { // contract 0030 §6: the key is committed with the write
		target := o.primary
		if target == "" {
			target = o.first
		}
		if err := store.CommitIdempotency(ctx, tx, k.Org, k.Actor, k.Key, k.Claim, target); err != nil {
			if errors.Is(err, store.ErrIdemLost) {
				return false, conflict("idempotency_in_progress", "A later request with this Idempotency-Key took it over; this one was not saved")
			}
			return false, err
		}
	}
	if dw := deviceWriteOf(ctx); dw != nil { // contract 0058 §4, §10: the exceptions and the edge event with the write
		target := o.primary
		if target == "" {
			target = o.first
		}
		if err := o.flushExceptions(target); err != nil {
			return false, err
		}
		if dw.Commit != nil {
			if err := dw.Commit(ctx, tx, target); err != nil {
				return false, err
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		if tx.Conflicted() {
			return true, fmt.Errorf("%w: %v", errConflict, err)
		}
		return false, err
	}
	for m := range o.touched {
		if e.Cache != nil {
			e.bumpDashGen(a.Org)
			e.Cache.DeletePrefix("dash:" + a.Org + ":")
		}
		if e.OnWrite != nil {
			e.OnWrite(a.Org, m)
		}
	}
	return false, nil
}

func (o *op) event(m *meta.Model, rec store.Record, opName string) error {
	return o.eventWas(m, rec, opName, "")
}

// eventWas is event for a write that renamed the record from was ("" when it kept its name).
func (o *op) eventWas(m *meta.Model, rec store.Record, opName, was string) error {
	o.touched[m.Name] = true
	if o.first == "" {
		o.first = m.Name + "/" + fmt.Sprint(rec["name"])
	}
	if o.primary == "" && (opName == "submitted" || opName == "cancelled") {
		o.primary = m.Name + "/" + fmt.Sprint(rec["name"])
	}
	ev := store.Event{Type: "record", Org: o.actor.Org, Model: m.Name, Name: fmt.Sprint(rec["name"]), Op: opName}
	if was != ev.Name {
		ev.Was = was
	}
	if m.IsSubmittable {
		d := toInt(rec["docstatus"])
		ev.Docstatus = &d
	}
	ev.Fields = o.e.eventFieldsIn(o.registry(), m, rec)
	if err := store.Notify(o.ctx, o.tx, ev); err != nil {
		return err
	}
	if err := o.followChanged(m, rec, opName); err != nil { // the record's followers (contract 0151 §2)
		return err
	}
	summary := fmt.Sprintf("%s %s %s", m.Name, rec["name"], opName)
	var data any
	if (opName == "renamed" || opName == "merged") && was != "" { // contract 0124 §3, §5: the old and the new name
		summary += " from " + was
		data = map[string]any{"was": was}
	}
	if t, ok := occurredFrom(o.ctx); ok { // contract 0030 §7: when the user pressed the button (a queued write)
		dm, _ := data.(map[string]any)
		if dm == nil {
			dm = map[string]any{}
		}
		dm["occurred_at"] = t.UTC().Format(time.RFC3339)
		data = dm
	}
	if d := o.actor.Device; d != nil && deviceWriteOf(o.ctx) != nil { // contract 0058 §10: audited "via device K1"
		m, _ := data.(map[string]any)
		if m == nil {
			m = map[string]any{}
		}
		m["via"], m["device"] = "device", d.Code
		data = m
	}
	if err := store.Audit(o.ctx, o.tx, o.actor.Org, o.actor.ID, "record."+opName, m.Name+"/"+fmt.Sprint(rec["name"]), summary, data); err != nil {
		return err
	}
	return o.webhookRecord(m, rec, opName) // outbound webhooks (contract 0092 §2)
}

func (e *Engine) model(name string) (*meta.Model, error) {
	m := e.Reg().Model(name)
	if m == nil {
		return nil, notFound("model " + name)
	}
	return m, nil
}

// IsNotFound reports a 404 error.
func IsNotFound(err error) bool {
	var se *StatusError
	return errors.Is(err, store.ErrNotFound) || (errors.As(err, &se) && se.Status == 404)
}

func toInt(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	}
	return 0
}

func str(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}
