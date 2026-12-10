package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/errlog"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Action calls (contract 0139): a flow's call step with answer: waits for the connector action's answer. The run
// commits at the step with the call queued (the vendor is never called inside a transaction); the call job sends it
// after the commit and, once it has the answer, queues a flow job that resumes the run at the next step with the
// answer in the variable. A call that fails for good resumes the run at the call itself, which runs its on_fail
// steps and ends the run, or, without on_fail, fails the run. A run a person started (POST /flows/{name}/run, a flow
// action's button) runs both jobs in the request, waiting at most the step's timeout for the answer.

const (
	// answerArg is the call job arg that holds what resumes the run: flow, step, var, event, vars, actor, manual,
	// flow_key, keys (the declared output fields), on_fail, call and wait_ms
	answerArg = "answer"
	// callFailedArg marks a flow job resuming a run at a call with answer: that failed for good, failAtArg names
	// that call's position ("3", "3.2.1"); loopArg is where a top-level for_each goes on ({k, do, items})
	callFailedArg = "call_failed"
	failAtArg     = "fail_at"
	loopArg       = "loop"
	// maxAnsweredItems bounds a for_each whose steps wait for answers: its items travel in the resuming jobs
	maxAnsweredItems = 200
	// MaxAnswerBytes bounds an answer as JSON (contract 0139 §3): it travels in the resuming job's args
	MaxAnswerBytes = 64 << 10
	// defaultAnswerWait is how long a person's run waits for an answer without timeout: (§2)
	defaultAnswerWait = 8 * time.Second
	// maxHandWait bounds all the answers one request waits for, chained calls included
	maxHandWait = 30 * time.Second
	// handGrace is how much later than its wait a job queued for a person's run becomes due for the workers: the
	// request runs it first, and the workers take it over only when the request is gone
	handGrace = 5 * time.Second
)

// JobOutcome is where a job stands after Engine.RunJob: its state, its result when completed, its last error.
type JobOutcome struct {
	State  string
	Result map[string]any
	Error  string
}

// CallFailure is how a call with answer: failed for good (contract 0139 §4): the audit code, the scrubbed message and
// the vendor's HTTP status (0 when none).
type CallFailure struct {
	Code    string
	Message string
	Status  int
}

type handRunKey struct{}

// withHandRun marks ctx as a run a person waits for (contract 0139 §2).
func withHandRun(ctx context.Context) context.Context {
	return context.WithValue(ctx, handRunKey{}, true)
}

func isHandRun(ctx context.Context) bool { v, _ := ctx.Value(handRunKey{}).(bool); return v }

// queueNow is the clock a job's due time is set on: the real one, as the queue compares scheduled_at with the
// database's now(). Never Engine.Now: the business clock may run from another date (serve --today, a test's fixed
// clock), and a job due on it would be due at once (a date in the past) or not for days. Dates a run gives records
// (today(), now(), defaults) and a wait's deadline stay on Engine.Now; both clocks tick at the same pace.
var queueNow = time.Now

// handRunAt is when a job queued in ctx becomes due for the workers: now, or for a person's run its wait plus
// handGrace from now (queueNow).
func handRunAt(ctx context.Context, wait time.Duration) time.Time {
	if !isHandRun(ctx) {
		return time.Time{}
	}
	return queueNow().Add(wait + handGrace)
}

// callInput evaluates a call step's with: (CEL text, or a literal kept as written).
func (r *flowRun) callInput(st map[string]any, i string) (map[string]any, error) {
	input := map[string]any{}
	with := meta.AsMap(st["with"])
	for _, k := range sortedKeys(with) {
		if src, ok := with[k].(string); ok {
			v, err := cel.Eval(src, r.env())
			if err != nil {
				return nil, fmt.Errorf("step %s with %s: %w", i, k, err)
			}
			input[k] = cel.Unwrap(v)
		} else {
			input[k] = with[k]
		}
	}
	return input, nil
}

// answerWait is a call step's timeout: (2s to 15s, schema), else defaultAnswerWait.
func answerWait(st map[string]any) time.Duration {
	if s := str(st["timeout"]); s != "" {
		if d, err := time.ParseDuration(s); err == nil && d >= 2*time.Second && d <= 15*time.Second {
			return d
		}
	}
	return defaultAnswerWait
}

// ActionOutputKeys are the output fields a connector action declares, sorted (none when it declares none or is unknown).
func ActionOutputKeys(reg *meta.Registry, connector, action string) []string {
	d := reg.Connectors[connector]
	if d == nil {
		return nil
	}
	for _, x := range meta.AsList(meta.AsMap(d.Data)["actions"]) {
		a := meta.AsMap(x)
		if str(a["name"]) == action {
			return sortedKeys(meta.AsMap(a["output"]))
		}
	}
	return nil
}

// answeredCall runs a call step with answer: (contract 0139 §2): it queues the call job with what resumes the run and
// stops the run, which commits here.
func (r *flowRun) answeredCall(st map[string]any, i string, idx int, label string) error {
	o, e, a := r.o, r.e, r.a
	call, ans := str(st["call"]), str(st["answer"])
	// where the run goes on: the next top-level step, or the next step of the item of a top-level for_each; after a
	// failure, this step (its on_fail)
	var ok, failed map[string]any
	switch {
	case r.depth > 0:
	case label == "":
		ok, failed = map[string]any{"resume": idx + 1}, map[string]any{"resume": idx, failAtArg: i}
	case r.loop != nil && label == r.loop.label:
		lp := r.loop
		ok = map[string]any{"resume": lp.top, loopArg: map[string]any{"k": lp.k, "do": idx + 1, "items": lp.items}}
		failed = map[string]any{"resume": lp.top, loopArg: map[string]any{"k": lp.k, "do": idx, "items": lp.items}, failAtArg: i}
	}
	if ok == nil {
		return badRequest(fmt.Sprintf("flow %s step %s: a call with answer is only allowed at the top level of a flow or directly in the do: of a top-level for_each", r.f.Name, i))
	}
	if ans == "" || ans == "event" {
		return badRequest(fmt.Sprintf("flow %s step %s: answer needs a variable name other than event", r.f.Name, i))
	}
	if e.Queue == nil || e.CallTarget == nil {
		return &StatusError{Status: 503, Code: "no_queue", Msg: "a call with answer needs the queue and the connector runtime"}
	}
	input, err := r.callInput(st, i)
	if err != nil {
		return err
	}
	c, act, opts, err := e.CallTarget(r.registry(), call, input)
	if err != nil {
		return fmt.Errorf("step %s call %s: %w", i, call, err)
	}
	keys := ActionOutputKeys(r.registry(), c, act)
	if len(keys) == 0 {
		return badRequest(fmt.Sprintf("flow %s step %s: %s.%s declares no output, so it has no answer to wait for", r.f.Name, i, c, act))
	}
	wait := answerWait(st)
	resume := map[string]any{"flow": r.f.Name, "step": i, "var": ans, "event": r.vars["event"], "vars": r.saved(), "actor": a.JobArgs(),
		"manual": o.manualRun, flowKeyArg: r.keyArgs(), "keys": keys, "on_fail": hasKey(st, "on_fail"), "call": call, "wait_ms": wait.Milliseconds(),
		"ok": ok, "failed": failed}
	args := map[string]any{"connector": c, "action": act, "input": input, "flow": r.f.Name, answerArg: resume}
	if e.CallEnvironment != nil { // pinned at enqueue, as for any call (contract 0079 §2)
		env, err := e.CallEnvironment(o.ctx, o.tx, r.registry(), a.Org, c)
		if err != nil {
			return err
		}
		if env != "" {
			args["environment"] = env
		}
	}
	// no unique key: a retried unit of work rolls its enqueue back, and the vendor's own idempotency (the action's
	// idempotency: input) guards a resend of the call job (§6)
	id, err := e.Queue.Enqueue(o.ctx, o.tx, "call", a.Org, args, EnqueueOpts{MaxAttempts: opts.MaxAttempts, RunAt: handRunAt(o.ctx, wait)})
	if err != nil {
		return err
	}
	if err := store.Audit(o.ctx, o.tx, a.Org, a.ID, "connector.queued", "connector/"+c, act+" from flow "+r.f.Name,
		map[string]any{"job": id, "answer": ans, "step": i}); err != nil {
		return err
	}
	r.out.WaitingCall = id
	r.out.Calls = append(r.out.Calls, call)
	r.out.Steps = append(r.out.Steps, fmt.Sprintf("%s: call %s (waiting for the answer, job %d)", i, call, id))
	r.stop = true
	return nil
}

// callFailedStep runs at a call with answer: whose call failed for good (contract 0139 §4): its on_fail steps, with
// the answer variable holding {error}. The caller then ends the list the call is in: the flow at the top level, the
// item at a for_each (whose next item goes on).
func (r *flowRun) callFailedStep(st map[string]any, i string) error {
	if !hasKey(st, "answer") || str(st["call"]) == "" {
		return badRequest(fmt.Sprintf("flow %s step %s: resumed after a failed call, but the step is no call with answer (the flow changed meanwhile)", r.f.Name, i))
	}
	r.out.CallFailed = true
	r.out.Steps = append(r.out.Steps, fmt.Sprintf("%s: call %s failed", i, str(st["call"])))
	return r.steps(meta.AsList(st["on_fail"]), i+".on_fail.", 0)
}

// loopPos is the top-level for_each a run is in: its index, the item and its label prefix ("3.2."), all its items.
type loopPos struct {
	top, k int
	label  string
	items  []any
}

// loopResume is where a resumed top-level for_each goes on: item k from its do: step do, over the saved items.
type loopResume struct {
	k, do int
	items []any
}

func (res FlowResume) loop() *loopResume {
	if res.Loop == nil {
		return nil
	}
	return &loopResume{k: int(toInt(res.Loop["k"])), do: int(toInt(res.Loop["do"])), items: meta.AsList(res.Loop["items"])}
}

// loopItems runs a for_each's do: for items from item k, the first of them from its step from. At the top level a
// call with answer: directly in do: may wait there (contract 0139 §2): its for_each then holds at most
// maxAnsweredItems, which the resuming job carries.
func (r *flowRun) loopItems(st map[string]any, i string, idx int, label, as string, items []any, k, from int) error {
	do := meta.AsList(st["do"])
	top := label == "" && r.depth == 0
	if top && len(items) > maxAnsweredItems && stepsAnswer(do) {
		return badRequest(fmt.Sprintf("flow %s step %s: for_each over %d items waits for answers (at most %d)", r.f.Name, i, len(items), maxAnsweredItems))
	}
	prev := r.loop
	defer func() { r.loop = prev }()
	for ; k < len(items) && !r.stop; k++ {
		r.vars[as] = items[k]
		lbl := fmt.Sprintf("%s.%d.", i, k+1)
		r.loop = nil
		if top {
			r.loop = &loopPos{top: idx, k: k, label: lbl, items: items}
		}
		if err := r.steps(do, lbl, from); err != nil {
			return err
		}
		from = 0
	}
	return nil
}

// stepsAnswer reports a call with answer: among steps (not nested).
func stepsAnswer(steps []any) bool {
	for _, x := range steps {
		st := meta.AsMap(x)
		if st["call"] != nil && hasKey(st, "answer") {
			return true
		}
	}
	return false
}

var callCodeRe = regexp.MustCompile(`^([a-z][a-z0-9_]*): (.*)$`)

// SplitCallError reads the audit code from a scrubbed call error message ("<code>: <message>", as the connector
// runtime words it); code is "call_failed" when the message has none.
func SplitCallError(msg string) (code, rest string) {
	if m := callCodeRe.FindStringSubmatch(msg); m != nil {
		return m[1], m[2]
	}
	return "call_failed", msg
}

// CallAnswered goes on with the run a call with answer: paused (contract 0139 §2, §4), from the call job jobID's args.
// out is the action's mapped, scrubbed output, or fail how it failed for good. Only the declared output fields go
// into the answer, at most MaxAnswerBytes as JSON (else the call counts as failed with answer_too_large). It queues
// the flow job that resumes the run (unique per call job, so a handler that runs twice resumes once) and returns its
// id; a failed call without on_fail fails the run instead: flow.call_failed in the audit log, a flow entry in the
// error log, the run's idempotency key released. A call job without the answer arg (a plain call) is no-op.
func (e *Engine) CallAnswered(ctx context.Context, org string, jobID int64, args, out map[string]any, fail *CallFailure) (int64, error) {
	res := meta.AsMap(args[answerArg])
	if res == nil {
		return 0, nil
	}
	ctx = context.WithoutCancel(ctx) // the call may have used up the request's time; the run must still go on
	flow, ans, call, step := str(res["flow"]), str(res["var"]), str(res["call"]), str(res["step"])
	actor := JobActor(org, res["actor"])
	vars := map[string]any{}
	for k, v := range meta.AsMap(res["vars"]) {
		vars[k] = v
	}
	if fail == nil {
		answer := map[string]any{}
		for _, k := range meta.StrList(res["keys"]) {
			if v, ok := out[k]; ok {
				answer[k] = v
			} else {
				answer[k] = nil
			}
		}
		if b, err := json.Marshal(answer); err != nil || len(b) > MaxAnswerBytes {
			fail = &CallFailure{Code: "answer_too_large", Message: fmt.Sprintf("jawaban %s lebih dari %d KB", call, MaxAnswerBytes>>10)}
		} else {
			vars[ans] = answer
		}
	}
	data := map[string]any{"flow": flow, "step": step, "call": call, "job": jobID}
	if fail != nil {
		data["code"], data["status"] = fail.Code, fail.Status
		if res["on_fail"] != true {
			if err := store.Audit(ctx, e.DB, org, actor.ID, "flow.call_failed", "flow/"+flow,
				fmt.Sprintf("langkah %s: %s gagal (%s), run dihentikan", step, call, fail.Code), data); err != nil {
				return 0, err
			}
			if e.Errors != nil {
				e.Errors.Capture(ctx, errlog.Entry{Org: org, Source: errlog.SourceFlow, Kind: flow, Flow: flow, Code: fail.Code,
					Message: fmt.Sprintf("flow %s step %s: %s: %s", flow, step, call, fail.Message), Actor: actor.ID})
			}
			return 0, releaseFlowKey(ctx, e.DB, org, flow, meta.AsMap(res[flowKeyArg]), vars)
		}
		vars[ans] = map[string]any{"error": map[string]any{"code": fail.Code, "message": fail.Message, "status": fail.Status}}
	}
	jargs := map[string]any{"flow": flow, "event": res["event"], resumedArg: true, "vars": vars, "actor": res["actor"],
		"manual": res["manual"] == true, flowKeyArg: res[flowKeyArg]}
	at := meta.AsMap(res["ok"])
	if fail != nil {
		at = meta.AsMap(res["failed"])
		jargs[callFailedArg] = true
	}
	for k, v := range at {
		jargs[k] = v
	}
	id, err := e.Queue.Enqueue(ctx, e.DB, "flow", org, jargs, EnqueueOpts{UniqueKey: answerKey(org, jobID), RunAt: handRunAt(ctx, 0)})
	if err != nil {
		return 0, err
	}
	data["resume_job"] = id
	kind, text := "flow.call_answered", fmt.Sprintf("langkah %s: jawaban %s diterima, run dilanjutkan", step, call)
	if fail != nil {
		kind, text = "flow.call_failed", fmt.Sprintf("langkah %s: %s gagal (%s), langkah on_fail dijalankan", step, call, fail.Code)
	}
	return id, store.Audit(ctx, e.DB, org, actor.ID, kind, "flow/"+flow, text, data)
}

// answerKey is the unique key of the flow job resuming a run after call job id.
func answerKey(org string, id int64) string { return fmt.Sprintf("answer:%s:%d", org, id) }

// driveCalls goes on, within the request, with a run a person started while it waits for a call's answer (contract
// 0139 §2): it runs the call job, then the flow job resuming the run, as long as the run waits on calls, each answer
// waited for at most its step's timeout and all of them at most maxHandWait. A call still unanswered then goes on in
// the background (the result keeps waiting_call). A call that failed for good without on_fail is 502 call_failed;
// a resumed part of the run that failed is 422 flow_failed with its error (its job retries as any flow job).
func (e *Engine) driveCalls(ctx context.Context, org string, out *FlowResult) (*FlowResult, error) {
	if e.RunJob == nil || out == nil {
		return out, nil
	}
	ctx = withHandRun(ctx)
	end := time.Now().Add(maxHandWait)
	for out.WaitingCall != 0 {
		left := time.Until(end)
		if left <= 0 {
			return out, nil
		}
		callJob := out.WaitingCall
		wait := e.callJobWait(ctx, callJob)
		if wait > left {
			wait = left
		}
		oc, err := e.RunJob(ctx, callJob, wait)
		if err != nil {
			return out, err
		}
		if oc.State != "completed" && oc.State != "discarded" {
			return out, nil // the queue goes on with it; the answer reaches the run later
		}
		next, err := e.jobByKey(ctx, answerKey(org, callJob))
		if err != nil {
			return out, err
		}
		if next == 0 {
			if oc.State == "discarded" {
				_, msg := SplitCallError(oc.Error)
				return out, &StatusError{Status: 502, Code: "call_failed", Msg: msg, Detail: map[string]any{"job": callJob}}
			}
			return out, nil
		}
		rc, err := e.RunJob(ctx, next, 0)
		if err != nil {
			return out, err
		}
		switch rc.State {
		case "completed":
		case "retryable", "discarded":
			return out, &StatusError{Status: 422, Code: "flow_failed", Msg: rc.Error, Detail: map[string]any{"job": next}}
		default:
			return out, nil
		}
		var seg FlowResult
		if b, err := json.Marshal(rc.Result); err == nil {
			_ = json.Unmarshal(b, &seg)
		}
		out = mergeFlowResults(out, &seg)
	}
	return out, nil
}

// callJobWait is how long a person's run waits for call job id: its step's timeout (wait_ms of its answer arg).
func (e *Engine) callJobWait(ctx context.Context, id int64) time.Duration {
	res, err := e.DB.Query(ctx, "select (args->'answer'->>'wait_ms')::bigint from rk_jobs where id = $1", id)
	if err != nil || len(res.Rows) == 0 || res.Rows[0][0] == nil {
		return defaultAnswerWait
	}
	return time.Duration(toInt(res.Rows[0][0])) * time.Millisecond
}

// jobByKey is the id of the job with unique key k (0 when none).
func (e *Engine) jobByKey(ctx context.Context, k string) (int64, error) {
	res, err := e.DB.Query(ctx, "select id from rk_jobs where unique_key = $1", k)
	if err != nil || len(res.Rows) == 0 {
		return 0, err
	}
	return toInt(res.Rows[0][0]), nil
}

// mergeFlowResults is a run's answer across its parts: a's steps and records, then b's; where it stands is b's.
func mergeFlowResults(a, b *FlowResult) *FlowResult {
	out := *b
	out.Flow = a.Flow
	out.Steps = append(append([]string{}, a.Steps...), b.Steps...)
	out.Created = append(append([]string{}, a.Created...), b.Created...)
	out.Updated = append(append([]string{}, a.Updated...), b.Updated...)
	if d := append(append([]string{}, a.Deleted...), b.Deleted...); len(d) > 0 {
		out.Deleted = d
	}
	out.Calls = append(append([]string{}, a.Calls...), b.Calls...)
	out.Notifications = append(append([]Notification{}, a.Notifications...), b.Notifications...)
	out.Skipped = a.Skipped || b.Skipped
	return &out
}
