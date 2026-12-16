package engine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/rangka-os/rangka-os/kernel/internal/locale"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/telemetry"
)

// Notification is what a notify step produced. Every step writes the audit entry notify.<channel> and a kernel log
// line. With system.rk notify.email driver smtp, an email step also queues one notify_email job per member address
// (notify.go); with push configured (contract 0098), a push step queues one notice_push job per recipient of its
// notice; every other channel, and email without smtp or push without configuration, stays on the "log" driver.
type Notification struct {
	Channel    string   `json:"channel"`
	To         string   `json:"to"`
	Recipients []string `json:"recipients"`
	Text       string   `json:"text"`
	// Message is the message file the step sent (contract 0116 §6), Subject its rendered subject
	Message string  `json:"message,omitempty"`
	Subject string  `json:"subject,omitempty"`
	Driver  string  `json:"driver"`            // log, smtp, push or connector (whatsapp, contract 0116 §10; sms, contract 0136 §4)
	Jobs    []int64 `json:"jobs,omitempty"`    // smtp: the queued notify_email jobs, one per address; push: notice_push jobs, one per member; connector: call jobs, one per number
	Dropped int     `json:"dropped,omitempty"` // smtp: targets that matched no member of the organisation; connector: values that are no phone number
	// PushSkipped counts recipients past the per-notice push cap (contract 0098 §3): they still have the inbox
	PushSkipped int `json:"push_skipped,omitempty"`
}

// FlowResult summarises a flow run.
type FlowResult struct {
	Flow            string         `json:"flow"`
	Skipped         bool           `json:"skipped,omitempty"`
	Steps           []string       `json:"steps"`
	Created         []string       `json:"created"`
	Updated         []string       `json:"updated"`
	Deleted         []string       `json:"deleted,omitempty"` // delete steps: the records deleted (contract 0117 §2)
	Calls           []string       `json:"calls"`
	Notifications   []Notification `json:"notifications"`
	WaitingJob      int64          `json:"waiting_job,omitempty"`      // a wait: step put the rest on the queue
	WaitingApproval string         `json:"waiting_approval,omitempty"` // an approve: step waits for this request
	TimedOut        bool           `json:"timed_out,omitempty"`        // a wait: {until, timeout} step reached its deadline: the run ended there
	// Returned is the value a top-level return step gave (contract 0117 §5); nil when the run ended without one
	Returned any `json:"returned,omitempty"`
	// WaitingCall is the call job a call with answer: waits for (contract 0139 §2): the steps after it run once the
	// answer is in; CallFailed says the run's on_fail steps ran because that call failed for good (§4)
	WaitingCall int64 `json:"waiting_call,omitempty"`
	CallFailed  bool  `json:"call_failed,omitempty"`
}

// RunFlow runs a flow from its first step for a caller (REST). event is the trigger payload (flows with on:).
// Flow steps are not row-scoped, so a member with a row scope may not start a flow directly (contract 0010
// §5); the scheduler goes through RunFlowFrom and queued jobs through RunFlowResume, both unguarded. A run started
// here is manual (contract 0026): it may not create append_only ledger rows, also after a wait or an approval.
func (e *Engine) RunFlow(ctx context.Context, a Actor, flowName string, event map[string]any) (*FlowResult, error) {
	if e.RowScope(a) != nil {
		return nil, Denied("flow", "run")
	}
	if f := e.Reg().Flows[flowName]; f != nil && !e.MayRunFlow(a, f) {
		return nil, Denied("flow", "run")
	}
	// a flow on <model>.<event> trusts its event as what the kernel saw happen to a record: run by hand by someone
	// other than the owner, the event is rebuilt from the stored record event.name names (read with the caller's
	// rights), never taken from the body, so a member cannot feed a flow values the record does not hold
	if m, op, ok := e.FlowRecordEvent(a, e.Reg().Flows[flowName]); ok {
		ev, err := e.manualRecordEvent(ctx, a, m, op, event)
		if err != nil {
			return nil, err
		}
		event = ev
	}
	// a person waits for this run: its calls with answer: are sent within the request (contract 0139 §2)
	out, err := e.runFlowFrom(withHandRun(ctx), a, flowName, event, 0, nil, true, nil, FlowResume{})
	if err != nil {
		return out, err
	}
	return e.driveCalls(ctx, a.Org, out)
}

// MayRunFlow reports whether a may start flow f by hand (POST /api/v1/flows/{name}/run): not with a row scope, since
// flow steps are not row-scoped (contract 0010 §5), and a flow a connector event starts only as the owner or the
// kernel. RunFlow refuses what this refuses; the OpenAPI document lists what it allows (contract 0133).
func (e *Engine) MayRunFlow(a Actor, f *meta.Flow) bool {
	if f == nil || e.RowScope(a) != nil {
		return false
	}
	// a flow a connector event starts records what a gateway or a vendor said happened (a payment, a sale): run by
	// hand, its event is whatever the caller writes, so only the owner may (audit rel uang B, temuan 6)
	return flowConnector(e, f) == "" || a.System || hasAnyRole(a, []string{"owner"})
}

// FlowRecordEvent is the model and event of a flow on <model>.<event> whose run started by hand by a takes its event
// from a stored record (body {name}) instead of the body: ok false when the body is the event as sent (contract 0133).
func (e *Engine) FlowRecordEvent(a Actor, f *meta.Flow) (model, event string, ok bool) {
	if f == nil || a.System || hasAnyRole(a, []string{"owner"}) {
		return "", "", false
	}
	return flowModelEvent(e, f)
}

// flowModelEvent splits a flow's on: <model>.<event> (ok false for connector events and flows without on:).
func flowModelEvent(e *Engine, f *meta.Flow) (model, op string, ok bool) {
	head, tail, cut := strings.Cut(f.On, ".")
	if !cut || e.Reg().Models[head] == nil {
		return "", "", false
	}
	return head, tail, true
}

// manualRecordEvent is the event a hand-started run of a <model>.<op> flow gets for a non-owner: the shape
// recordFlows gives (fields at top level, model, name, op, record) built from the record body's name names, with
// before null. Any other key in the body is dropped. An empty body stays empty; a body without name is 422.
func (e *Engine) manualRecordEvent(ctx context.Context, a Actor, model, op string, body map[string]any) (map[string]any, error) {
	if len(body) == 0 {
		return map[string]any{}, nil // no event at all claims nothing: the flow sees what any run without on: sees
	}
	name, _ := body["name"].(string)
	if name == "" {
		return nil, &StatusError{Status: 422, Code: "event_name", Msg: "flow " + model + "." + op + ": event.name (nama " + model + ") wajib diisi"}
	}
	rec, err := e.Get(ctx, a, model, name)
	if err != nil {
		return nil, err
	}
	// the record must be in the state the event says happened: a .cancelled flow for a live document, or a
	// .submitted one for a draft, would act on an event that did not happen (audit kernel-aman 2)
	if m := e.Reg().Model(model); m != nil && m.IsSubmittable {
		want := map[string]int64{"submitted": 1, "cancelled": 2}
		if ds, ok := want[op]; ok && toInt(rec["docstatus"]) != ds {
			return nil, conflict("event_state", fmt.Sprintf("flow %s.%s: %s %s tidak dalam keadaan %s", model, op, model, name, op))
		}
	}
	ev := map[string]any{}
	for k, v := range rec {
		ev[k] = v
	}
	ev["model"], ev["name"], ev["op"] = model, str(rec["name"]), op
	ev["record"], ev["before"] = map[string]any(copyRecord(rec)), nil
	return ev, nil
}

// RunFlowFrom runs a flow (never manual, contract 0026) in one transaction from top-level step start with vars (the
// scheduler and record events; a queued job resumes through RunFlowResume). Steps: find, find_all, create, update, for_each (the steps under do: once per item of a list), notify (log driver, or queued mail with notify.email smtp), call (connector action, queued as a
// call job when the runtime is wired, else only recorded), if/then/else, wait (the remaining steps are
// queued for later), approve (the remaining steps wait for a decision), and since contract 0117 delete (into Sampah,
// on_delete applied), set (variables of the run), run_flow (another flow's steps, nested at most MaxFlowDepth deep) and
// return (ends the flow, giving a value back). Every step may have if:, and those that produce a value as:.
//
// A flow runs as its actor: find, create and update steps are authorized like the public entry points
// (read, create, write), so a person running a flow can do no more than they could by hand. Flows the
// kernel starts (schedules, events) run as a System actor; a wait: resumes as the actor that started the run.
// A transition: step is the exception (contract 0107 §5): whoever the flow runs as, it runs the transition as the
// system, which may run auto transitions only.
func (e *Engine) RunFlowFrom(ctx context.Context, a Actor, flowName string, event map[string]any, start int, vars map[string]any) (*FlowResult, error) {
	return e.runFlowFrom(ctx, a, flowName, event, start, vars, false, nil, FlowResume{})
}

// RunFlowResume is RunFlowFrom for a queued flow job resuming after wait:; manual is the job's "manual" arg, so a
// run a caller started by hand stays manual after the wait (contract 0026), and flowKey its "flow_key" arg (the
// idempotency key the run holds, nil when none), and res what else the job says about the run it continues
// (FlowJobResume of the job's args).
func (e *Engine) RunFlowResume(ctx context.Context, a Actor, flowName string, event map[string]any, start int, vars map[string]any, manual bool, flowKey map[string]any, res FlowResume) (*FlowResult, error) {
	return e.runFlowFrom(ctx, a, flowName, event, start, vars, manual, flowKey, res)
}

// FlowResume is what a queued flow job says about the run it continues.
type FlowResume struct {
	// Resumed marks a run continued after a wait: (or an approval), not a fresh start. It is separate from the
	// start step: a wait: {until} at step 1 is re-checked from index 0, which must not claim the idempotency key
	// again or re-check the flow's if:. A start above 0 is always a resume.
	Resumed bool
	// WaitDeadline is the deadline of the wait: {until, timeout} step the job re-checks (zero when none).
	WaitDeadline time.Time
	// CallFailed marks a run resumed at its call with answer: (at position FailAt) because the call failed for good
	// (contract 0139 §4): that step runs its on_fail steps in place of the rest of its list
	CallFailed bool
	FailAt     string
	// Loop is where a top-level for_each at the start step goes on after a call's answer: {k, do, items} (§2)
	Loop map[string]any
}

// resumedArg marks a flow job queued by a wait: step (true). Jobs queued before it existed are recognised by
// their resume arg, which only a wait: step sets (event and schedule jobs start a flow without it).
const resumedArg = "resumed"

// FlowJobResume reads a flow job's args: whether it continues a waiting run, and the wait's deadline.
func FlowJobResume(args map[string]any) FlowResume {
	_, hasResume := args["resume"]
	return FlowResume{Resumed: args[resumedArg] == true || hasResume, WaitDeadline: WaitDeadline(args), CallFailed: args[callFailedArg] == true,
		FailAt: str(args[failAtArg]), Loop: meta.AsMap(args[loopArg])}
}

// waitDeadlineArg is the flow job arg holding the deadline of a wait: {until, timeout} step (RFC 3339, UTC). It is
// set once, when the wait starts, and copied to every re-check job, so the timeout counts from the start of the
// wait and survives a restart.
const waitDeadlineArg = "wait_deadline"

// WaitDeadline reads the wait_deadline arg of a flow job (zero when absent or unreadable).
func WaitDeadline(args map[string]any) time.Time {
	s, _ := args[waitDeadlineArg].(string)
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// runFlowFrom is RunFlowFrom; manual marks a run a caller started with an event they wrote (REST), which may not
// create append_only ledger rows (contract 0026): those come only from real events, hooks and seed.
func (e *Engine) runFlowFrom(ctx context.Context, a Actor, flowName string, event map[string]any, start int, vars map[string]any, manual bool, key map[string]any, res FlowResume) (*FlowResult, error) {
	f := e.Reg().Flows[flowName]
	if f == nil || !e.Reg().IsInstalled(f.App) {
		return nil, notFound("flow " + flowName)
	}
	if start == 0 && !res.Resumed && len(event) == 0 && f.IsDateFlow(e.Reg()) { // the day's sweep (contract 0116 §3)
		return e.runDateSweep(ctx, a, flowName)
	}
	out := newFlowResult(flowName)
	err := e.run(ctx, a, func(o *op) error {
		o.manualRun = manual
		// a fresh result and copy of the variables per attempt: a retried run (contract 0025) must not report the
		// steps of the rolled-back attempt
		out = newFlowResult(flowName)
		v := make(map[string]any, len(vars))
		for k, x := range vars {
			v[k] = x
		}
		// the flow as the unit of work's registry has it (a reload between the check above and here swaps it)
		pf := o.registry().Flows[flowName]
		if pf == nil || !o.registry().IsInstalled(pf.App) {
			return notFound("flow " + flowName)
		}
		return e.flowIn(o, pf, event, start, v, key, res, out)
	})
	if c := flowConnector(e, f); err != nil && c != "" {
		store.Audit(context.WithoutCancel(ctx), e.DB, a.Org, a.ID, "connector.error", "connector/"+c, "flow "+flowName+": "+err.Error(), nil)
	}
	return out, err
}

// lockFlowRead takes the transaction-scoped advisory lock of model m in the actor's org (contract 0025); taking it
// again in the same transaction is a no-op wait-free re-entry.
func (o *op) lockFlowRead(m string) error {
	return store.LockKey(o.ctx, o.tx, "flowread:"+o.actor.Org+"/"+m)
}

func newFlowResult(flow string) *FlowResult {
	return &FlowResult{Flow: flow, Steps: []string{}, Created: []string{}, Updated: []string{}, Calls: []string{}, Notifications: []Notification{}}
}

// flowConnector is the connector a flow's on: names ("" for model events and flows without on:).
func flowConnector(e *Engine, f *meta.Flow) string {
	if head, _, ok := strings.Cut(f.On, "."); ok && e.Reg().Models[head] == nil {
		return head
	}
	return ""
}

// flowIn runs f's steps inside o's transaction, as o's actor, from top-level step start. res says whether the run
// continues a waiting one (a start above 0 always does) and the deadline of the wait: {until, timeout} step at start.
// A failure comes back as a *FlowError naming the flow (flowerrors.go), which the unit of work enters in the error log.
func (e *Engine) flowIn(o *op, f *meta.Flow, event map[string]any, start int, vars map[string]any, fk map[string]any, res FlowResume, out *FlowResult) error {
	_, span := e.Tel.StartSpan(o.ctx, "flow "+f.Name, telemetry.KindInternal, "")
	span.Set("rangka.flow", f.Name)
	err := e.flowRunIn(o, f, event, start, vars, fk, res, out)
	if err != nil {
		span.Fail("flow failed")
	}
	span.End()
	return flowError(f.Name, o.eventRecord, err)
}

func (e *Engine) flowRunIn(o *op, f *meta.Flow, event map[string]any, start int, vars map[string]any, fk map[string]any, res FlowResume, out *FlowResult) error {
	resumed := res.Resumed || start > 0
	a := o.actor
	if event == nil {
		event = map[string]any{}
	}
	if vars == nil {
		vars = map[string]any{}
	}
	vars["event"] = event
	if b, isRecordEvent := event["before"]; isRecordEvent && event["model"] != nil && event["op"] != nil {
		if _, set := vars["before"]; !set { // the stored record before the write (contract 0116 §2)
			vars["before"] = b
		}
	}
	prevInFlow := o.inFlow
	o.inFlow = true
	defer func() { o.inFlow = prevInFlow }()
	r := &flowRun{o: o, e: e, a: a, f: f, vars: vars, out: out, reg: o.registry(), runID: newFlowToken(), start: start, startDeadline: res.WaitDeadline,
		callFailed: res.CallFailed, failAt: res.FailAt, resumeLoop: res.loop()}
	prevFlow, prevRun := o.flow, o.flowRun // the record history names the run behind its writes (contract 0101 §5)
	o.flow, o.flowRun = f.Name, r.runID
	defer func() { o.flow, o.flowRun = prevFlow, prevRun }()
	if c := flowConnector(e, f); !resumed && c != "" && len(event) > 0 {
		if err := store.Audit(o.ctx, o.tx, a.Org, a.ID, "connector.event", "connector/"+c, f.On+" → flow "+f.Name, nil); err != nil {
			return err
		}
	}
	if !resumed && f.If != "" {
		v, err := cel.Eval(f.If, r.env())
		if err != nil || !cel.Truthy(v) {
			out.Skipped = true
			return nil
		}
	}
	if !resumed && f.Idempotency != "" {
		dup, err := r.claimKey()
		if err != nil || dup {
			return err
		}
	}
	if resumed { // a resumed run adds its documents to the key it claimed when it started
		r.key, r.token = resumedFlowKey(fk, vars)
		if r.key != "" {
			held, err := store.FlowKeyHeld(o.ctx, o.tx, a.Org, f.Name, r.key, flowKeyMarker(r.token))
			if err != nil {
				return err
			}
			if !held { // released (its job was dead-lettered): a replay must not record the event a second time
				out.Skipped = true
				return store.Audit(o.ctx, o.tx, a.Org, a.ID, "flow.key_released", "flow/"+f.Name, "run tidak dilanjutkan: idempotency key sudah dilepas", nil)
			}
		}
	}
	var list []any
	for _, st := range f.Steps {
		list = append(list, map[string]any(st))
	}
	if err := r.steps(list, "", start); err != nil {
		return err
	}
	out.Returned = r.returned
	if r.key != "" { // the documents this run made: the key is free again once none of them is alive
		docs := append([]string{}, out.Created...)
		waiting := out.WaitingJob != 0 || out.WaitingApproval != "" || out.WaitingCall != 0
		// a run that timed out on a wait will never finish: it is recorded as waiting, then released below like a
		// rejected approval, so the same event can run again unless documents it made (or flow:acted) hold the key
		held := waiting || out.TimedOut
		if held && (len(out.Updated) > 0 || len(out.Calls) > 0 || len(out.Deleted) > 0) {
			// the run changed records or called out before it waits: releasing it later must not free the key,
			// or the same event would apply those again (audit kernel-aman 1)
			docs = append(docs, flowKeyActed)
		}
		if err := store.AddFlowKeyDocs(o.ctx, o.tx, a.Org, f.Name, r.key, docs, !resumed, held, flowKeyMarker(r.token)); err != nil {
			return err
		}
		if out.TimedOut {
			if err := store.ReleaseFlowKey(o.ctx, o.tx, a.Org, f.Name, r.key, flowKeyMarker(r.token)); err != nil {
				return err
			}
		}
	}
	return store.Audit(o.ctx, o.tx, a.Org, a.ID, "flow.run", "flow/"+f.Name, fmt.Sprintf("%d step(s), %d created, %d notification(s)", len(out.Steps), len(out.Created), len(out.Notifications)), nil)
}

// claimKey enforces the flow's idempotency: (contract 0002 §A.2): the same key never runs the flow twice in an org.
// dup is true (the run is skipped) when a committed run holds the key. A key is a non-empty string or a whole
// number. An empty string or null means the event has no key: the run goes on without dedupe, and the flow
// handles it (a payment notification without its gateway id tells the owner and records nothing). Anything else
// (a list, a map, a fraction, true/false, an expression error) fails the run: a flow that dedupes money must not
// skip a payment because two different events gave the same text.
func (r *flowRun) claimKey() (dup bool, err error) {
	v, err := cel.Eval(r.f.Idempotency, r.env())
	if err == nil && (v == nil || v == "") {
		return false, nil
	}
	key := ""
	if err == nil {
		key = flowKey(v)
	}
	if key == "" {
		msg := "flow " + r.f.Name + ": idempotency: harus berupa teks atau bilangan bulat"
		if err != nil {
			msg += " (" + err.Error() + ")"
		}
		return false, &StatusError{Status: 422, Code: "idempotency_key", Msg: msg}
	}
	fresh, docs, err := store.ClaimFlowKey(r.o.ctx, r.o.tx, r.a.Org, r.f.Name, key)
	if err != nil {
		return false, err
	}
	if !fresh {
		alive, err := r.anyAlive(docs)
		if err != nil {
			return false, err
		}
		if len(docs) == 0 || alive {
			r.out.Skipped = true
			return true, store.Audit(r.o.ctx, r.o.tx, r.a.Org, r.a.ID, "flow.duplicate", "flow/"+r.f.Name, "idempotency key sudah dipakai: "+key, nil)
		}
		// every document the earlier run made was deleted or cancelled: the event is recorded again
		if err := store.Audit(r.o.ctx, r.o.tx, r.a.Org, r.a.ID, "flow.key_reused", "flow/"+r.f.Name, "idempotency key "+key+" dipakai lagi: dokumen run sebelumnya sudah dihapus atau dibatalkan ("+strings.Join(docs, ", ")+")", nil); err != nil {
			return false, err
		}
	}
	r.key, r.token = key, newFlowToken()
	return false, nil
}

// flowKeyPending stands in a key's documents while its run waits (wait:, approve:): the run is not finished, so the
// key is held whatever its documents so far (audit flowkey-release 1). The marker is flowKeyPending + ":" + the
// run's token; a bare flowKeyPending is a run that waited before tokens (also held, released by a legacy run).
const flowKeyPending = "flow:pending"

// flowKeyVar carried the claimed key in the run's saved variables before the key moved to the job's or the
// request's "flow_key" arg, where an as: cannot overwrite it (audit flowkey-release N2). Runs that waited before
// that still resume with it.
const flowKeyVar = "_idempotency_key"

// flowKeyActed stays in a key's documents once a run updated records or made calls before it waited: the key is
// then held for good, whatever becomes of its run (a release only drops the pending marker).
const flowKeyActed = "flow:acted"

// flowKeyArg is the job and approval arg holding a waiting run's key: {"key": ..., "token": ...}.
const flowKeyArg = "flow_key"

func flowKeyMarker(token string) string {
	if token == "" {
		return flowKeyPending
	}
	return flowKeyPending + ":" + token
}

func newFlowToken() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// keyArgs is the flow_key arg of a job or request the run waits on (nil when the run holds no key).
func (r *flowRun) keyArgs() map[string]any {
	if r.key == "" {
		return nil
	}
	return map[string]any{"key": r.key, "token": r.token}
}

// resumedFlowKey reads the key and token a waiting run holds from its flow_key arg, else (a run that waited
// before the arg existed) from its saved variables, with no token.
func resumedFlowKey(fk, vars map[string]any) (key, token string) {
	if k := str(fk["key"]); k != "" {
		return k, str(fk["token"])
	}
	k, _ := vars[flowKeyVar].(string)
	return k, ""
}

// releaseFlowKey frees the key of a run that will never finish (its approval was rejected, its job dead-lettered):
// the run's pending marker goes, and a key left with no documents is removed, so the same event is recorded again
// (audit flowkey-release N1). Documents the run made before it stopped keep holding the key while alive.
func releaseFlowKey(ctx context.Context, q pg.Querier, org, flow string, fk, vars map[string]any) error {
	key, token := resumedFlowKey(fk, vars)
	if key == "" {
		return nil
	}
	return store.ReleaseFlowKey(ctx, q, org, flow, key, flowKeyMarker(token))
}

// ReleaseFlowJob releases the key of a flow job that failed for good (dead-lettered): args are the job's.
func (e *Engine) ReleaseFlowJob(ctx context.Context, org string, args map[string]any) error {
	flow := str(args["flow"])
	if flow == "" {
		return nil
	}
	err := releaseFlowKey(ctx, e.DB, org, flow, meta.AsMap(args[flowKeyArg]), meta.AsMap(args["vars"]))
	if err == nil {
		_ = store.Audit(ctx, e.DB, org, "system", "flow.key_released", "flow/"+flow, "job flow gagal permanen: idempotency key dilepas", nil)
	}
	return err
}

// anyAlive reports whether the documents of a key hold it: the submittable ones among docs (all of docs when none
// is), alive while one exists and is not cancelled, or cancelled with a live amended copy (one document, contract
// 0009). A run still waiting holds its key, and so does a document of a model this site no longer has (fail closed).
func (r *flowRun) anyAlive(docs []string) (bool, error) {
	var sub []string
	for _, d := range docs {
		if strings.HasPrefix(d, "flow:") { // a waiting run, or a run that acted before it waited
			return true, nil
		}
		mn, _, _ := strings.Cut(d, "/")
		m := r.registry().Model(mn)
		if m == nil {
			return true, nil
		}
		if m.IsSubmittable {
			sub = append(sub, d)
		}
	}
	if len(sub) > 0 {
		docs = sub
	}
	for _, d := range docs {
		mn, name, _ := strings.Cut(d, "/")
		alive, err := r.docAlive(r.registry().Model(mn), name, 0)
		if err != nil || alive {
			return alive, err
		}
	}
	return false, nil
}

// docAlive: the record exists and is not cancelled, or a copy amended from it is alive.
func (r *flowRun) docAlive(m *meta.Model, name string, depth int) (bool, error) {
	rec, err := store.Get(r.o.ctx, r.o.tx, r.registry(), r.a.Org, m, name)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !m.IsSubmittable || toInt(rec["docstatus"]) != 2 {
		return true, nil
	}
	if depth > 50 {
		return true, nil
	}
	copies, err := store.Find(r.o.ctx, r.o.tx, r.registry(), r.a.Org, m, map[string]any{"amended_from": name}, store.FindOpts{})
	if err != nil {
		return false, err
	}
	for _, c := range copies {
		alive, err := r.docAlive(m, str(c["name"]), depth+1)
		if err != nil || alive {
			return alive, err
		}
	}
	return false, nil
}

// flowKey is the stored form of an idempotency value, typed so that 5 and "5" never meet: "s:<text>" or
// "i:<integer>", and "h:<sha256>" of the typed form when it is longer than 200 characters. "" when v is no key.
func flowKey(v any) string {
	var k string
	switch x := v.(type) {
	case string:
		if x == "" {
			return ""
		}
		k = "s:" + x
	case int64:
		k = "i:" + strconv.FormatInt(x, 10)
	case int:
		k = "i:" + strconv.Itoa(x)
	case float64:
		if x != math.Trunc(x) || math.IsInf(x, 0) || math.Abs(x) > 1<<53 {
			return ""
		}
		k = "i:" + strconv.FormatInt(int64(x), 10)
	default:
		return ""
	}
	if len(k) > 200 {
		sum := sha256.Sum256([]byte(k))
		k = "h:" + hex.EncodeToString(sum[:])
	}
	return k
}

// maxForEach bounds one for_each step (one flow run is one transaction).
var maxForEach = 2000 // a var so a test can lower it

type flowRun struct {
	o *op
	e *Engine
	a Actor
	f *meta.Flow
	// reg is the registry the run started on: every step sees the same installed apps and models, even when a
	// reload swaps the engine's registry between two steps (audit 14 Nov, I3: a find_all skipped by
	// app_installed while a later step's app_installed already saw the new registry)
	reg  *meta.Registry
	vars map[string]any
	out  *FlowResult
	stop bool
	key  string // the idempotency key this run claimed
	// token names this run in the key's pending marker (flowKeyPending + ":" + token), so releasing a run that will
	// never finish frees the key only from that run, and a replay of its job sees it was released
	token string
	// runID names this run in the ids of its implicit notices (contract 0066 §2); noticeSeen counts the notices of
	// each step index, so a notify step under for_each makes one event per item
	runID      string
	noticeSeen map[string]int
	// start is the top-level step the run started or resumed at; startDeadline the deadline a queued re-check of a
	// wait: {until, timeout} step at start carries (zero when none)
	start         int
	startDeadline time.Time
	// callFailed: the run resumed at the call with answer: at position failAt ("3", or "3.2.1" in a for_each), which
	// failed for good (contract 0139 §4); resumeLoop: the top-level for_each at start goes on from an item; loop: the
	// top-level for_each being run, where a call with answer: may wait (§2)
	callFailed bool
	failAt     string
	resumeLoop *loopResume
	loop       *loopPos
	// depth is how many run_flow steps this run is nested in (0 for the flow the event or caller started, contract
	// 0117 §4); returned is the value of the return step that ended it, given back to the run_flow step's as:
	depth    int
	returned any
	// msgSubject is the rendered subject of the message the notify step being run sends (contract 0116 §6)
	msgSubject string
	// refSeen counts the connector notify steps of each step index, so a step under for_each gives each item its own
	// message id (contract 0136 §4)
	refSeen map[string]int
}

// registry is the run's pinned registry (the engine's current one for a run built without it, as tests do).
func (r *flowRun) registry() *meta.Registry {
	if r.reg != nil {
		return r.reg
	}
	if r.o != nil {
		return r.o.registry()
	}
	return r.e.Reg()
}

func (r *flowRun) env() *cel.Env {
	today, now := r.e.Today, r.e.Now
	if r.o != nil && deviceWriteOf(r.o.ctx) != nil { // a flow of a device write runs at its occurred_at (contract 0058 §10)
		ctx := r.o.ctx
		today, now = func() string { return r.e.todayIn(ctx) }, func() time.Time { return r.e.nowIn(ctx) }
	}
	var set map[string]any // settings, built once per expression and read when used (contract 0112 §6)
	return &cel.Env{Today: today, Now: now, Loc: r.e.Location(), Apps: r.registry().IsInstalled, Vars: func(n string) (any, bool) {
		if v, ok := r.vars[n]; ok {
			return v, true
		}
		if n == "device" && r.o != nil {
			return deviceVarIn(r.o.ctx, r.a), true
		}
		if n == "settings" && r.e != nil {
			if set == nil {
				set = r.settingsVar()
			}
			return set, true
		}
		return GlobalVar(r.registry(), r.a, n)
	}}
}

// settingsVar is the settings global of a flow's expressions (contract 0112 §6), as rules and computes read it:
// settings.<model> is the run's organisation's single record, read in the run's transaction (so a step sees what an
// earlier step saved), its defaults while it is not saved. A step variable named settings wins (r.vars first).
func (r *flowRun) settingsVar() map[string]any {
	ctx, q := context.Background(), pg.Querier(r.e.DB)
	if r.o != nil {
		ctx, q = r.o.ctx, r.o.tx
	}
	return r.e.newScope(ctx, q, r.a, nil, nil, nil).settingsVar()
}

func (r *flowRun) setValues(st map[string]any, i string) (map[string]any, error) {
	input := map[string]any{}
	set := meta.AsMap(st["set"])
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		src, isStr := set[k].(string)
		if !isStr {
			input[k] = set[k]
			continue
		}
		v, err := cel.Eval(src, r.env())
		if err != nil {
			return nil, fmt.Errorf("step %s set %s: %w", i, k, err)
		}
		input[k] = cel.Unwrap(v)
	}
	return input, nil
}

func record(model string, rec store.Record) map[string]any {
	m := map[string]any(rec)
	m["_model"] = model
	return m
}

// record is a flow variable holding rec, with its password fields "" (contract 0111 §2): what a flow found or wrote
// never carries a hash into a message, a notify recipient or a connector call (contract 0116 §4, §6).
func (r *flowRun) record(model string, rec store.Record) map[string]any {
	reg := r.registry()
	if m := reg.Model(model); m != nil && HasSecrets(reg, m) {
		rec = withoutSecrets(reg, m, rec)
	}
	return record(model, rec)
}

// steps runs a step list; label is the position prefix ("2.then.").
func (r *flowRun) steps(list []any, label string, start int) error {
	o, e, a := r.o, r.e, r.a
	for idx := start; idx < len(list) && !r.stop; idx++ {
		st := meta.AsMap(list[idx])
		i := fmt.Sprintf("%s%d", label, idx+1)
		as, _ := st["as"].(string)
		if r.callFailed && i == r.failAt { // resumed at the call that failed (contract 0139 §4)
			r.callFailed = false
			// its on_fail steps take the place of the rest of its list: the item's at a for_each, else the flow's
			return r.callFailedStep(st, i)
		}
		resumingLoop := r.resumeLoop != nil && label == "" && idx == r.start // its if: held when the loop started
		if cond, ok := st["if"].(string); ok && cond != "" && !resumingLoop {
			v, err := cel.Eval(cond, r.env())
			if err != nil {
				return fmt.Errorf("step %s if: %w", i, err)
			}
			if _, isIfStep := st["then"]; isIfStep {
				branch := "then"
				if !cel.Truthy(v) {
					branch = "else"
				}
				r.out.Steps = append(r.out.Steps, i+": if → "+branch)
				if err := r.steps(meta.AsList(st[branch]), i+"."+branch+".", 0); err != nil {
					return err
				}
				continue
			}
			if !cel.Truthy(v) {
				r.out.Steps = append(r.out.Steps, i+": skipped")
				continue
			}
		}
		switch {
		case st["find"] != nil || st["find_all"] != nil:
			all := st["find_all"] != nil
			mn := str(st["find"])
			if all {
				mn = str(st["find_all"])
			}
			m, err := r.o.model(mn)
			if err != nil {
				return err
			}
			readable := e.decide(a, e.permModelIn(r.registry(), m.Name), "read")
			if !readable.maybe() {
				return e.denyIn(r.registry(), e.permModelIn(r.registry(), m.Name).Name, "read")
			}
			// contract 0025: a flow that reads a model holds that model's lock (per org) until its unit of work ends, so
			// two flows that check the same model and then write ("is this retainer month billed yet?") run one after
			// the other, and the second reads the first one's commit; other orgs and other models are not held up
			if err := o.lockFlowRead(m.Name); err != nil {
				return err
			}
			srt, _ := st["sort"].(string)
			limit := int(toInt(st["limit"]))
			where, _ := st["where"].(string)
			// the where:'s plain conditions (field == value, field in list, docstatus) narrow the rows in SQL; the whole
			// expression is still checked on every row read, so SQL only ever reads more than where: keeps
			conds, args := flowFindSQL(o, m, where, r.vars)
			var found []any
			keep := func(rec store.Record) (bool, error) {
				e.Output(m, rec)
				if !e.recordAllowed(o.ctx, o.tx, a, m, readable, rec, o.links) {
					return false, nil
				}
				if where != "" {
					sc := o.scope(m, rec)
					sc.extra = r.vars
					v, err := sc.eval(where)
					if err != nil || !cel.Truthy(v) {
						return false, nil
					}
				}
				// a matched row carries its child rows (rangka-apps#122: a merge reads the lines of the bill it
				// folds); rows that do not match never cost the extra queries
				if err := store.LoadChildren(o.ctx, o.tx, r.registry(), a.Org, m, []store.Record{rec}); err != nil {
					return false, err
				}
				return true, nil
			}
			if srt == "" {
				// newest first, as before; reading stops at the first match (find) or at limit:
				err = store.Scan(o.ctx, o.tx, m, a.Org, conds, args, 200, func(rec store.Record) (bool, error) {
					ok, err := keep(rec)
					if err != nil || !ok {
						return false, err
					}
					found = append(found, r.record(mn, rec))
					return !all || (limit > 0 && len(found) >= limit), nil
				})
			} else {
				var recs []store.Record
				err = store.Scan(o.ctx, o.tx, m, a.Org, conds, args, 1000, func(rec store.Record) (bool, error) {
					recs = append(recs, e.Output(m, rec))
					return false, nil
				})
				desc := strings.HasPrefix(srt, "-")
				k := strings.TrimPrefix(srt, "-")
				sort.SliceStable(recs, func(x, y int) bool {
					c := compareValues(recs[x][k], recs[y][k])
					if desc {
						return c > 0
					}
					return c < 0
				})
				for _, rec := range recs {
					if err != nil {
						break
					}
					ok, kerr := keep(rec)
					if kerr != nil {
						err = kerr
						break
					}
					if !ok {
						continue
					}
					found = append(found, r.record(mn, rec))
					if !all || (limit > 0 && len(found) >= limit) {
						break
					}
				}
			}
			if err != nil {
				return err
			}
			var val any
			if all {
				if found == nil {
					found = []any{}
				}
				val = found
			} else if len(found) > 0 {
				val = found[0]
			}
			if as != "" {
				r.vars[as] = val
			}
			kind := "find"
			if all {
				kind = "find_all"
			}
			r.out.Steps = append(r.out.Steps, fmt.Sprintf("%s: %s %s → %d", i, kind, mn, len(found)))
		case st["create"] != nil:
			mn := str(st["create"])
			if err := r.patchWrite(mn, i); err != nil {
				return err
			}
			input, err := r.setValues(st, i)
			if err != nil {
				return err
			}
			res, err := o.create(mn, input, CreateOpts{authorize: true})
			if err != nil {
				return fmt.Errorf("step %s create %s: %w", i, mn, err)
			}
			if as != "" {
				r.vars[as] = r.record(mn, res.Record)
			}
			r.out.Created = append(r.out.Created, mn+"/"+str(res.Record["name"]))
			r.out.Steps = append(r.out.Steps, fmt.Sprintf("%s: create %s %s", i, mn, res.Record["name"]))
		case st["update"] != nil:
			target := meta.AsMap(r.vars[str(st["update"])])
			mn, name := str(target["_model"]), str(target["name"])
			if mn == "" || name == "" {
				return badRequest(fmt.Sprintf("flow %s step %s: update needs a variable holding a record found or created earlier", r.f.Name, i))
			}
			if err := r.patchWrite(mn, i); err != nil {
				return err
			}
			input, err := r.setValues(st, i)
			if err != nil {
				return err
			}
			res, err := o.update(mn, name, input, true, false)
			if err != nil {
				return fmt.Errorf("step %s update %s %s: %w", i, mn, name, err)
			}
			r.vars[str(st["update"])] = r.record(mn, res.Record)
			r.out.Updated = append(r.out.Updated, mn+"/"+name)
			r.out.Steps = append(r.out.Steps, fmt.Sprintf("%s: update %s %s", i, mn, name))
		case st["transition"] != nil:
			if err := r.transitionStep(st, i, as); err != nil {
				return err
			}
		case st["notify"] != nil:
			to := str(st["notify"])
			ch := str(st["channel"])
			var msg *meta.Message
			var rendered RenderedMessage
			if str(st["message"]) != "" { // a message file (contract 0116 §6)
				var err error
				if msg, rendered, err = r.stepMessage(st); err != nil {
					return fmt.Errorf("step %s notify: %w", i, err)
				}
				if ch == "" {
					ch = msg.Channel
				}
			}
			if ch == "" {
				ch = "email"
			}
			// the step's subject and text in a locale (contract 0125 §3): members read their language and zone; the
			// business's version is what WhatsApp, the audit and the log carry, and an SMS to a number that is no
			// member's phone
			texts := &localTexts{fn: func(l locale.Locale) (string, string) {
				if msg != nil {
					rm := e.RenderMessageIn(r.registry(), l, a, msg, r.messageRecord(st), nil, nil)
					return rm.Subject, rm.Body
				}
				switch t := st["template"].(type) {
				case string:
					return "", cel.Interpolate(r.registry().TranslateText(l.Language(), t), r.env())
				case map[string]any:
					return "", cel.Interpolate(r.registry().In(l.Language(), meta.LabelOf(t)), r.env())
				}
				return "", ""
			}}
			var subject, text string
			if msg != nil { // stepMessage rendered the business's words
				subject, text = rendered.Subject, rendered.Body
				texts.memo = map[string][2]string{e.BusinessLocale().Key(): {subject, text}}
			} else {
				subject, text = texts.get(e.BusinessLocale())
			}
			n := Notification{Channel: ch, To: to, Recipients: r.recipients(to), Text: text, Driver: "log"}
			if msg != nil {
				n.Message, n.Subject = msg.Name, subject
			}
			if ch == "email" {
				if err := r.notifyEmail(&n, r.attachment(msg, st), texts); err != nil {
					return fmt.Errorf("step %s notify: %w", i, err)
				}
			}
			if ch == "whatsapp" || ch == "sms" { // contract 0116 §10, 0136 §4
				if err := r.notifyConnector(&n, st, i, texts); err != nil {
					return fmt.Errorf("step %s notify: %w", i, err)
				}
			}
			var push *pushTally
			if ch == "push" && r.pushOn() { // each recipient of the notice also gets a notice_push job (contract 0098 §3)
				push = &pushTally{}
			}
			// the message's subject is the notice's title unless the step has title: (contract 0116 §6)
			r.msgSubject = n.Subject
			dropped, err := r.flowNotice(st, i, to, n.Recipients, n.Text, push, texts) // contract 0066 §1.3
			r.msgSubject = ""
			if err != nil {
				return fmt.Errorf("step %s notify: %w", i, err)
			}
			if push != nil {
				n.Driver, n.Jobs, n.PushSkipped = "push", push.jobs, push.skipped
			}
			r.out.Notifications = append(r.out.Notifications, n)
			var data any = n
			if n.Driver == "connector" { // sent to phone numbers, not members (contract 0116 §10, 0136 §4): what is dropped is a value that is no number
				dropped = n.Dropped
			}
			if dropped > 0 { // values that name no member of the organisation (§1.3)
				data = map[string]any{"channel": n.Channel, "to": n.To, "recipients": n.Recipients, "text": n.Text, "dropped": dropped,
					"driver": n.Driver, "jobs": n.Jobs, "push_skipped": n.PushSkipped, "message": n.Message, "subject": n.Subject}
			}
			if err := store.Audit(o.ctx, o.tx, a.Org, a.ID, "notify."+ch, "flow/"+r.f.Name, n.Text, data); err != nil {
				return err
			}
			o.tx.AfterCommit(func() { e.Log("notify[%s/%s] %s %v: %s", ch, n.Driver, to, n.Recipients, n.Text) }) // once, not per retried attempt
			r.out.Steps = append(r.out.Steps, fmt.Sprintf("%s: notify %s via %s", i, to, ch))
		case st["map"] != nil: // contract 0081 §2
			if err := r.mapStep(st, i, as); err != nil {
				return err
			}
		case st["call"] != nil && hasKey(st, "answer"): // contract 0139
			if err := r.answeredCall(st, i, idx, label); err != nil {
				return err
			}
		case st["call"] != nil:
			call := str(st["call"])
			conn, action, _ := strings.Cut(call, ".")
			input, err := r.callInput(st, i)
			if err != nil {
				return err
			}
			// the call runs as a queued job after commit (contract 0002 §A.3): the job holds the action, input, org and
			// connector, never a rendered request (contract 0017 §6)
			if e.Queue != nil && e.CallTarget != nil {
				c, act, opts, err := e.CallTarget(r.registry(), call, input)
				if err != nil {
					return fmt.Errorf("step %s call %s: %w", i, call, err)
				}
				if opts.UniqueKey != "" {
					opts.UniqueKey = "call:" + a.Org + ":" + c + "." + act + ":" + opts.UniqueKey
				}
				args := map[string]any{"connector": c, "action": act, "input": input, "flow": r.f.Name}
				if e.CallEnvironment != nil { // pinned at enqueue: a retry after a switch goes where the call was meant to go
					env, err := e.CallEnvironment(o.ctx, o.tx, r.registry(), a.Org, c)
					if err != nil {
						return err
					}
					if env != "" {
						args["environment"] = env
					}
				}
				id, err := e.Queue.Enqueue(o.ctx, o.tx, "call", a.Org, args, opts)
				if err != nil {
					return err
				}
				if err := store.Audit(o.ctx, o.tx, a.Org, a.ID, "connector.queued", "connector/"+c, act+" from flow "+r.f.Name, map[string]any{"job": id}); err != nil {
					return err
				}
				if as != "" {
					r.vars[as] = map[string]any{"status": "queued", "connector": c, "action": act, "job": id}
				}
				r.out.Calls = append(r.out.Calls, call)
				r.out.Steps = append(r.out.Steps, fmt.Sprintf("%s: call %s (queued, job %d)", i, call, id))
				continue
			}
			if err := store.Audit(o.ctx, o.tx, a.Org, a.ID, "connector.call", "connector/"+conn, action+" from flow "+r.f.Name, input); err != nil {
				return err
			}
			if as != "" {
				r.vars[as] = map[string]any{"status": "recorded", "connector": conn, "action": action}
			}
			r.out.Calls = append(r.out.Calls, call)
			r.out.Steps = append(r.out.Steps, fmt.Sprintf("%s: call %s (recorded)", i, call))
		case st["emit"] != nil:
			// emit: <name>, values: {field: CEL}: offers custom:<name> to the org's outbound webhook subscriptions in the
			// flow's transaction (contract 0092 §6); it sends nothing itself
			name := str(st["emit"])
			values := map[string]any{}
			vals := meta.AsMap(st["values"])
			for _, k := range sortedKeys(vals) {
				if src, ok := vals[k].(string); ok {
					v, err := cel.Eval(src, r.env())
					if err != nil {
						return fmt.Errorf("step %s values %s: %w", i, k, err)
					}
					values[k] = cel.Unwrap(v)
				} else {
					values[k] = vals[k]
				}
			}
			n, err := o.webhookCustom(name, r.f.Name, values)
			if err != nil {
				return fmt.Errorf("step %s emit %s: %w", i, name, err)
			}
			r.out.Steps = append(r.out.Steps, fmt.Sprintf("%s: emit %s → %d deliveries", i, name, n))
		case st["for_each"] != nil:
			// for_each: <list expression>, as: <var>, do: [steps]. The steps run once per item with the item in the
			// variable, in the flow's one transaction (a failing item rolls the whole run back); wait and approve are
			// not allowed inside. A list longer than maxForEach fails the run instead of holding locks for minutes.
			src, _ := st["for_each"].(string)
			if as == "" {
				return badRequest(fmt.Sprintf("flow %s step %s: for_each needs as:", r.f.Name, i))
			}
			if rl := r.resumeLoop; rl != nil && label == "" && idx == r.start { // back after a call's answer (contract 0139 §2)
				r.resumeLoop = nil
				r.out.Steps = append(r.out.Steps, fmt.Sprintf("%s: for_each resumed at item %d", i, rl.k+1))
				if err := r.loopItems(st, i, idx, label, as, rl.items, rl.k, rl.do); err != nil {
					return err
				}
				delete(r.vars, as) // the item the run saved when it paused
				continue
			}
			v, err := cel.Eval(src, r.env())
			if err != nil {
				return fmt.Errorf("step %s for_each: %w", i, err)
			}
			items, ok := cel.Unwrap(v).([]any)
			if !ok && cel.Unwrap(v) != nil {
				return fmt.Errorf("step %s for_each: needs a list, got %T", i, cel.Unwrap(v))
			}
			if len(items) > maxForEach {
				return badRequest(fmt.Sprintf("flow %s step %s: for_each over %d items (at most %d per run)", r.f.Name, i, len(items), maxForEach))
			}
			prev, had := r.vars[as]
			r.out.Steps = append(r.out.Steps, fmt.Sprintf("%s: for_each → %d", i, len(items)))
			if err := r.loopItems(st, i, idx, label, as, items, 0, 0); err != nil {
				return err
			}
			if had {
				r.vars[as] = prev
			} else {
				delete(r.vars, as)
			}
		case st["wait"] != nil:
			if label != "" {
				return badRequest(fmt.Sprintf("flow %s step %s: wait is only allowed at the top level of a flow", r.f.Name, i))
			}
			d, err := r.waitFor(st["wait"])
			if err != nil {
				return fmt.Errorf("step %s wait: %w", i, err)
			}
			if d == 0 {
				r.out.Steps = append(r.out.Steps, i+": wait over")
				continue
			}
			next := idx + 1
			var deadline time.Time
			if spec, isUntil := st["wait"].(map[string]any); isUntil {
				next = idx // check the condition again
				if deadline, err = r.waitDeadline(spec, idx); err != nil {
					return fmt.Errorf("step %s wait: %w", i, err)
				}
				if !deadline.IsZero() {
					now := e.Now()
					if !now.Before(deadline) {
						// the condition did not hold in time: the run ends here, as after a rejected approval
						// (flowIn releases its idempotency key); the steps after the wait never run
						if err := store.Audit(o.ctx, o.tx, a.Org, a.ID, "flow.timed_out", "flow/"+r.f.Name,
							fmt.Sprintf("langkah %s: syarat wait belum terpenuhi sampai batas waktu %s, run dihentikan", i, str(spec["timeout"])),
							map[string]any{"step": i, "until": str(spec["until"]), "timeout": str(spec["timeout"]), "deadline": deadline.UTC().Format(time.RFC3339Nano)}); err != nil {
							return err
						}
						r.out.TimedOut = true
						r.out.Steps = append(r.out.Steps, i+": wait timed out")
						r.stop = true
						continue
					}
					if left := deadline.Sub(now); left < d {
						d = left // the last check falls on the deadline
					}
				}
			}
			if e.Queue == nil {
				return &StatusError{Status: 503, Code: "no_queue", Msg: "wait needs the queue"}
			}
			args := map[string]any{"flow": r.f.Name, "event": r.vars["event"], "resume": next, resumedArg: true, "vars": r.saved(), "actor": a.JobArgs(), "manual": o.manualRun, flowKeyArg: r.keyArgs()}
			if !deadline.IsZero() {
				args[waitDeadlineArg] = deadline.UTC().Format(time.RFC3339Nano)
			}
			id, err := e.Queue.Enqueue(o.ctx, o.tx, "flow", a.Org, args,
				EnqueueOpts{RunAt: queueNow().Add(d)}) // the queue's clock, not the business one (serve --today)
			if err != nil {
				return err
			}
			r.out.WaitingJob = id
			r.out.Steps = append(r.out.Steps, fmt.Sprintf("%s: wait %s (job %d)", i, d, id))
			r.stop = true
		case st["approve"] != nil:
			if label != "" {
				return badRequest(fmt.Sprintf("flow %s step %s: approve is only allowed at the top level of a flow", r.f.Name, i))
			}
			spec := meta.AsMap(st["approve"])
			if when, _ := spec["when"].(string); when != "" {
				v, err := cel.Eval(when, r.env())
				if err == nil && !cel.Truthy(v) {
					r.out.Steps = append(r.out.Steps, i+": skipped")
					continue
				} // a when that cannot be evaluated requires approval (fail closed, as for model policies)
			}
			id, err := r.requestApproval(spec, i, idx+1, as)
			if err != nil {
				return err
			}
			r.out.WaitingApproval = id
			r.out.Steps = append(r.out.Steps, fmt.Sprintf("%s: approve (%s)", i, id))
			r.stop = true
		case st["delete"] != nil: // contract 0117 §2
			if err := r.deleteStep(st, i); err != nil {
				return err
			}
		case st["run_flow"] != nil: // contract 0117 §4
			if err := r.runFlowStep(st, i, as); err != nil {
				return err
			}
		case st["fx_rate"] != nil: // contract 0159 §4
			if err := r.fxRateStep(st, i); err != nil {
				return err
			}
		case hasKey(st, "return"): // contract 0117 §5
			v, err := r.returnValue(st["return"], i)
			if err != nil {
				return err
			}
			r.returned = v
			r.out.Steps = append(r.out.Steps, i+": return")
			r.stop = true
		case st["set"] != nil: // contract 0117 §3; after create and update, whose set: is their fields
			if err := r.setStep(st, i); err != nil {
				return err
			}
		default:
			return badRequest(fmt.Sprintf("flow %s step %s: unknown step", r.f.Name, i))
		}
	}
	return nil
}

// transitionStep runs a transition: step as the system (contract 0107 §5). Only auto transitions run; to: picks the
// one auto transition from the record's state to that state. A transition held for approval is not an error: the
// request stands and the flow goes on, with the record as it is.
func (r *flowRun) transitionStep(st map[string]any, i, as string) error {
	spec := meta.AsMap(st["transition"])
	m, err := r.o.model(str(spec["model"]))
	if err != nil {
		return err
	}
	if m.Workflow == nil {
		return badRequest(fmt.Sprintf("flow %s step %s: %s has no workflow", r.f.Name, i, m.Name))
	}
	v, err := cel.Eval(str(spec["name"]), r.env())
	if err != nil {
		return fmt.Errorf("step %s transition name: %w", i, err)
	}
	name := str(cel.Unwrap(v))
	if name == "" {
		return badRequest(fmt.Sprintf("flow %s step %s: transition needs the name of a record", r.f.Name, i))
	}
	var t *meta.Transition
	if tn := str(spec["transition"]); tn != "" {
		if t = m.Workflow.Transition(tn); t == nil {
			return &StatusError{Status: 422, Code: "unknown_transition", Msg: "Tombol tahap " + tn + " tidak ada di " + m.Name,
				Detail: map[string]any{"transition": tn}}
		}
	} else {
		cur, err := r.o.load(m, name)
		if err != nil {
			return err
		}
		from, to := str(cur[m.Workflow.Field]), str(spec["to"])
		n := 0
		for k := range m.Workflow.Transitions {
			c := &m.Workflow.Transitions[k]
			if c.Auto && c.To == to && slices.Contains(c.From, from) {
				t, n = c, n+1
			}
		}
		if n != 1 {
			return badRequest(fmt.Sprintf("flow %s step %s: %d auto transitions of %s go from %q to %q, want exactly 1", r.f.Name, i, n, m.Name, from, to))
		}
	}
	res, err := r.o.transition(m, name, t, nil, true)
	if err != nil {
		return fmt.Errorf("step %s transition %s %s %s: %w", i, m.Name, name, t.Name, err)
	}
	if as != "" {
		r.vars[as] = r.record(m.Name, res.Record)
	}
	if len(res.Held) > 0 {
		r.out.Steps = append(r.out.Steps, fmt.Sprintf("%s: transition %s %s %s held for approval", i, m.Name, name, t.Name))
		return nil
	}
	r.out.Updated = append(r.out.Updated, m.Name+"/"+name)
	r.out.Steps = append(r.out.Steps, fmt.Sprintf("%s: transition %s %s %s", i, m.Name, name, t.Name))
	return nil
}

// saved is the flow's variables without the event, as stored to resume a flow.
func (r *flowRun) saved() map[string]any {
	out := map[string]any{}
	for k, v := range r.vars {
		if k != "event" {
			out[k] = v
		}
	}
	return out
}

// requestApproval inserts the pending request of an approve step (contract 0007 §4). It always waits: the
// flow's actor never approves it in passing (ruling R2). Approve resumes at top-level step resume.
func (r *flowRun) requestApproval(spec map[string]any, i string, resume int, as string) (string, error) {
	o, a := r.o, r.a
	var label map[string]any
	if l := meta.AsMap(spec["label"]); len(l) > 0 {
		label = map[string]any{}
		for k, v := range l {
			label[k] = v
		}
	}
	policy := str(label["id"])
	if policy == "" {
		policy = "step " + i
	}
	approvers := []string{}
	for _, x := range meta.AsList(spec["approvers"]) {
		approvers = append(approvers, str(x))
	}
	vars, event := r.saved(), r.vars["event"]
	roles := append([]string{}, a.Roles...)
	ap := store.Approval{Org: a.Org, Verb: "flow:" + r.f.Name, Policy: policy, Label: label, Approvers: approvers,
		State: "pending", Snapshot: hashJSON(map[string]any{"event": event, "vars": vars}),
		Args:        map[string]any{"resume": resume, "vars": vars, "event": event, "as": as, "manual": o.manualRun, flowKeyArg: r.keyArgs()},
		RequestedBy: a.ID, Requester: a.requesterArgs(roles)}
	if err := store.InsertApproval(o.ctx, o.tx, &ap); err != nil {
		return "", err
	}
	if err := o.approvalEvent(&ap, "approval.requested", nil); err != nil {
		return "", err
	}
	return ap.ID, nil
}

// waitDeadline is when a wait: {until, timeout} step at top-level step idx gives up: the deadline its queued
// re-check carries when the run resumes at this step, else now + timeout (the wait starts now). Zero without a
// timeout: the condition is checked every minute with no end.
func (r *flowRun) waitDeadline(spec map[string]any, idx int) (time.Time, error) {
	if idx == r.start && !r.startDeadline.IsZero() {
		return r.startDeadline, nil
	}
	t := str(spec["timeout"])
	if t == "" {
		return time.Time{}, nil
	}
	d, err := cel.ParseDuration(t)
	if err != nil {
		return time.Time{}, err
	}
	return r.e.Now().Add(d), nil
}

// waitFor returns how long to wait: a duration ('10m', '2d'), or for {until: cel} 0 when true and one
// minute otherwise (waitDeadline bounds the latter).
func (r *flowRun) waitFor(w any) (time.Duration, error) {
	switch x := w.(type) {
	case string:
		return cel.ParseDuration(x)
	case map[string]any:
		v, err := cel.Eval(str(x["until"]), r.env())
		if err != nil {
			return 0, err
		}
		if cel.Truthy(v) {
			return 0, nil
		}
		return time.Minute, nil
	}
	return 0, fmt.Errorf("wait needs a duration or {until: …}")
}

// recipients resolves notify: <target>: a variable holding a record or list of records, or a field of the
// records found by earlier steps (notify: owner → the owners of the activities found).
func recipients(target string, vars map[string]any) []string {
	seen := map[string]bool{}
	var out []string
	add := func(v any) {
		if s := str(cel.Unwrap(v)); s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	if v, ok := vars[target]; ok {
		switch x := v.(type) {
		case []any:
			for _, r := range x {
				add(meta.AsMap(r)["name"])
			}
		case map[string]any:
			add(x["name"])
		default:
			add(x)
		}
		return out
	}
	names := make([]string, 0, len(vars))
	for k := range vars {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if l, ok := vars[k].([]any); ok {
			for _, r := range l {
				if rm := meta.AsMap(r); rm != nil {
					if v, ok := rm[target]; ok {
						add(v)
					}
				}
			}
		} else if rm := meta.AsMap(vars[k]); rm != nil {
			if v, ok := rm[target]; ok {
				add(v)
			}
		}
	}
	if out == nil {
		out = []string{target}
	}
	return out
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// recordFlows runs every installed flow whose on: is <model>.<event> (by name), then the flows that extend it (contract
// 0156, in declared order), in the write's transaction and as the writer. The event is a copy of the record's fields at top level (flows written for 0.4 read event.<field>),
// with model, name, op, record (the record) and before (the stored record before the write; null on created)
// on top. Writes made by a flow do not start flows again. ran reports whether a flow ran (not skipped by if:).
func (o *op) recordFlows(m *meta.Model, before, rec store.Record, event string) (ran bool, err error) {
	return o.recordFlowsWith(m, before, rec, event, nil)
}

// recordFlowsWith is recordFlows with extra keys on the event (transitioned: from, to and transition, contract 0107
// §5).
func (o *op) recordFlowsWith(m *meta.Model, before, rec store.Record, event string, extra map[string]any) (ran bool, err error) {
	// assignment rules run on every write, a flow's included, before the flows it starts (contract 0150 §2)
	if err := o.assignRules(m, before, rec, event); err != nil {
		return false, err
	}
	if o.inFlow {
		return false, nil
	}
	reg := o.registry()
	want := m.Name + "." + event
	names := make([]string, 0, len(reg.Flows))
	for n, f := range reg.Flows {
		if f.On == want && f.Extends == "" && reg.IsInstalled(f.App) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	// then the flows other units declare with extends: on this event, in their declared order (contract 0156)
	names = append(names, reg.ExtensionFlows(m.Name, event)...)
	for _, n := range names {
		ev := recordEvent(reg, m, before, rec, event)
		for k, v := range extra {
			ev[k] = v
		}
		out := newFlowResult(n)
		prevEvent := o.eventRecord
		o.eventRecord = m.Name + "/" + str(rec["name"])
		err := o.e.flowIn(o, reg.Flows[n], ev, 0, nil, nil, FlowResume{}, out)
		o.eventRecord = prevEvent
		if err != nil {
			return ran, fmt.Errorf("flow %s: %w", n, err)
		}
		ran = ran || !out.Skipped
	}
	if changedOn[event] && before != nil { // contract 0116 §1
		ch, err := o.changedFlows(m, before, rec)
		if err != nil {
			return ran, err
		}
		ran = ran || ch
	}
	return ran, nil
}
