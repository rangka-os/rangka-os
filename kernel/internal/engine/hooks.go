package engine

import (
	"context"
	"fmt"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Hook is a named kernel function an action, automation or on_submit/on_cancel calls. It runs inside the
// caller's transaction and can create and update records through HookCtx.
type Hook func(h *HookCtx) (map[string]any, error)

// HookCtx gives a hook the record and transactional record operations.
type HookCtx struct {
	op     *op
	Model  *meta.Model
	Record store.Record
	Args   map[string]any
}

// Actor returns who runs the hook.
func (h *HookCtx) Actor() Actor { return h.op.actor }

// Context returns the request context.
func (h *HookCtx) Context() context.Context { return h.op.ctx }

// Create creates a record in the hook's transaction.
func (h *HookCtx) Create(model string, input map[string]any) (store.Record, []Issue, error) {
	r, err := h.op.create(model, input, CreateOpts{})
	if err != nil {
		return nil, nil, err
	}
	return r.Record, r.Warnings, nil
}

// Update updates a record in the hook's transaction.
func (h *HookCtx) Update(model, name string, patch map[string]any) (store.Record, error) {
	r, err := h.op.update(model, name, patch, false, false)
	if err != nil {
		return nil, err
	}
	return r.Record, nil
}

func registerBuiltinHooks(e *Engine) {
	e.Hooks["crm.convert_lead"] = convertLead
	e.Hooks["crm.mark_won"] = markWon
	registerLedgerHooks(e)
	registerConversionHooks(e)
	registerStockHooks(e)
}

func or(a, b any) any {
	if s := str(a); s != "" {
		return s
	}
	return str(b)
}

// convertLead ports the prototype's crm.convert_lead: a customer and a qualified deal from a lead, and the
// lead marked qualified with links to both.
func convertLead(h *HookCtx) (map[string]any, error) {
	lead := h.Record
	c, _, err := h.Create("customer", map[string]any{
		"customer_name": or(lead["company_name"], lead["lead_name"]), "city": str(lead["city"]),
		"phone": str(lead["phone"]), "npwp": "",
	})
	if err != nil {
		return nil, err
	}
	d, _, err := h.Create("deal", map[string]any{
		"deal_name": "Peluang " + str(or(lead["company_name"], lead["lead_name"])), "customer": c["name"],
		"contact_person": str(lead["lead_name"]), "stage": "qualified", "value": 0, "expected_close": "",
		"owner": str(lead["owner"]), "source": str(lead["source"]), "lost_reason": "", "notes": str(lead["notes"]),
	})
	if err != nil {
		return nil, err
	}
	l, err := h.Update(h.Model.Name, str(lead["name"]), map[string]any{"status": "qualified", "converted_customer": c["name"], "converted_deal": d["name"]})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"record":  l,
		"message": "Pelanggan " + str(c["name"]) + " dan peluang " + str(d["name"]) + " dibuat",
		"open":    map[string]any{"model": "deal", "name": d["name"]},
	}, nil
}

// ActionOpts tune RunAction.
type ActionOpts struct {
	FromQueue bool // the job worker runs a queued action
}

// ActionResult is a hook's result, or the job that will run it, or (Held) the approvals it waits for.
type ActionResult struct {
	Queued    bool             `json:"queued,omitempty"`
	JobID     int64            `json:"job_id,omitempty"`
	Result    map[string]any   `json:"result,omitempty"`
	Held      bool             `json:"held,omitempty"`
	Approvals []store.Approval `json:"approvals,omitempty"`
	Record    store.Record     `json:"record,omitempty"`
	// Flow is what a flow action's run did (contract 0139 §5), before the calls it waits on are driven
	Flow *FlowResult `json:"-"`
}

// ActionAllowed evaluates an action's if: on a record.
func (e *Engine) ActionAllowed(ctx context.Context, a Actor, m *meta.Model, act *meta.Action, rec store.Record) bool {
	if act.If == "" {
		return true
	}
	v, err := e.newScope(ctx, e.DB, a, m, rec, nil).eval(act.If)
	return err == nil && v == true
}

// RunAction runs a model action's hook on a record; the actor needs write on it. Actions with queue: are put on the queue unless the
// worker is running them. A matching approval policy holds the action instead (ActionResult.Held). A flow action
// (contract 0139 §5) runs its flow with the record as the event; its calls with answer: are sent within the request,
// and the result is {record: the record as it is now, flow: the run, message: the flow's returned text, waiting_call}.
func (e *Engine) RunAction(ctx context.Context, a Actor, model, name, action string, args map[string]any, opts ActionOpts) (*ActionResult, error) {
	if err := e.VirtualRefusal(model, true); err != nil { // contract 0157 §5
		return nil, err
	}
	var out *ActionResult
	rctx := ctx
	if m := e.Reg().Model(model); m != nil {
		if act := m.Action(action); act != nil && act.Flow != "" {
			rctx = withHandRun(ctx) // the person waits for this run's calls (contract 0139 §2)
		}
	}
	err := e.run(rctx, a, func(o *op) error {
		var err error
		out, err = o.runAction(model, name, action, args, opts)
		return err
	})
	if err == nil && out != nil && out.Flow != nil {
		return e.flowActionResult(ctx, a, model, name, out)
	}
	if out != nil {
		e.redactActionResult(a, model, out.Result)
	}
	return out, err
}

// flowActionResult drives the calls a flow action's run waits on (contract 0139 §2) and answers with the pressed
// record as the person may now see it.
func (e *Engine) flowActionResult(ctx context.Context, a Actor, model, name string, out *ActionResult) (*ActionResult, error) {
	run, err := e.driveCalls(ctx, a.Org, out.Flow)
	if err != nil {
		return nil, err
	}
	res := map[string]any{"flow": run}
	if msg, ok := run.Returned.(string); ok && msg != "" {
		res["message"] = msg
	}
	if run.WaitingCall != 0 {
		res["waiting_call"] = run.WaitingCall
	}
	if rec, err := e.Get(ctx, a, model, name); err == nil { // a flow that deleted it, or took the read away, leaves it out
		stripRID(rec)
		res["record"] = rec
	}
	return &ActionResult{Result: res, Flow: run}, nil
}

// redactActionResult makes a hook's result leave like a GET: the record it returns under "record" (the action's own
// record, by the hooks' convention) through Redact, and no record's incarnation id anywhere in it.
func (e *Engine) redactActionResult(a Actor, model string, res map[string]any) {
	if res == nil {
		return
	}
	if r, ok := res["record"].(store.Record); ok {
		e.Redact(a, e.Reg().Model(model), r)
	}
	stripRID(res)
}

// stripRID deletes the incarnation id from every map inside v.
func stripRID(v any) {
	switch x := v.(type) {
	case store.Record:
		delete(x, store.RIDKey)
		for _, y := range x {
			stripRID(y)
		}
	case []any:
		for _, y := range x {
			stripRID(y)
		}
	case []store.Record:
		for _, y := range x {
			stripRID(y)
		}
	}
}

func (o *op) runAction(model, name, action string, args map[string]any, opts ActionOpts) (*ActionResult, error) {
	e, a := o.e, o.actor
	m, err := o.model(model)
	if err != nil {
		return nil, err
	}
	act := m.Action(action)
	if act == nil {
		return nil, notFound("action " + action + " of " + model)
	}
	rec, err := o.lockLoad(m, name)
	if err != nil {
		return nil, err
	}
	if err := o.authorize(m, "write", e.Output(m, copyRecord(rec))); err != nil {
		return nil, err
	}
	// a queued action was guarded when it was enqueued; the worker's actor carries no outlets
	if !opts.FromQueue {
		if err := o.guard(m, rec, "action:"+action); err != nil {
			return nil, err
		}
	}
	if act.If != "" {
		v, err := o.scope(m, rec).eval(act.If)
		if err != nil || v != true {
			return nil, conflict("action_not_allowed", "Aksi ini tidak bisa dijalankan pada status sekarang")
		}
	}
	if !opts.FromQueue { // the request was held, if at all, before it was queued
		held := args
		if held == nil {
			held = map[string]any{} // no args and empty args are the same call
		}
		pending, all, err := o.hold(m, rec, Snapshot(m, rec), action, map[string]any{"args": held})
		if err != nil {
			return nil, err
		}
		if len(pending) > 0 {
			return &ActionResult{Held: true, Approvals: all, Record: e.Redact(a, m, e.Output(m, copyRecord(rec)))}, nil
		}
	}
	if act.Flow != "" { // contract 0139 §5: no queue:, the run's answered calls queue themselves
		return o.runFlowAction(m, rec, act)
	}
	if act.Queue != nil && !opts.FromQueue {
		if e.Queue == nil {
			return nil, &StatusError{Status: 503, Code: "no_queue", Msg: "this action runs in the background but the queue is not running"}
		}
		attempts := 0
		if r, ok := act.Queue["retries"]; ok {
			attempts = int(toInt(r)) + 1
		}
		id, err := e.Queue.Enqueue(o.ctx, o.tx, "action", a.Org, map[string]any{"model": model, "name": name, "action": action, "args": args,
			"actor": a.JobArgs()}, EnqueueOpts{MaxAttempts: attempts})
		if err != nil {
			return nil, err
		}
		if err := store.Audit(o.ctx, o.tx, a.Org, a.ID, "action.queued", model+"/"+name, action+" queued as job "+itoa(id), nil); err != nil {
			return nil, err
		}
		return &ActionResult{Queued: true, JobID: id}, nil
	}
	hook := e.Hooks[act.Hook]
	if hook == nil {
		return nil, &StatusError{Status: 501, Code: "hook_not_implemented", Msg: "hook " + act.Hook + " is not implemented in this kernel"}
	}
	res, err := callHook(act.Hook, hook, &HookCtx{op: o, Model: m, Record: rec, Args: args})
	if err != nil {
		return nil, err
	}
	if err := store.Audit(o.ctx, o.tx, a.Org, a.ID, "action.run", model+"/"+name, action+" ("+act.Hook+")", nil); err != nil {
		return nil, err
	}
	return &ActionResult{Result: res}, nil
}

func itoa(n int64) string {
	return formatInt(n)
}

// runFlowAction runs a flow action's flow by hand as the actor (contract 0139 §5), in the action's unit of work: the
// record (as the actor may see it, passwords empty) is its event, with model, name, op "action" and action. Like a
// run by hand (RunFlow) it is manual (contract 0026) and refused to a member with a row scope, since flow steps are
// not row-scoped (contract 0010 §5).
func (o *op) runFlowAction(m *meta.Model, rec store.Record, act *meta.Action) (*ActionResult, error) {
	e, a := o.e, o.actor
	if e.RowScope(a) != nil {
		return nil, Denied("flow", "run")
	}
	reg := o.registry()
	f := reg.Flows[act.Flow]
	if f == nil || !reg.IsInstalled(f.App) {
		return nil, notFound("flow " + act.Flow)
	}
	if f.On != "" {
		return nil, badRequest(fmt.Sprintf("action %s: flow %s starts on %s; a flow action runs only flows without on:", act.Name, f.Name, f.On))
	}
	shown := map[string]any(e.Redact(a, m, e.Output(m, copyRecord(rec))))
	if HasSecrets(reg, m) {
		shown = withoutSecrets(reg, m, shown)
	}
	stripRID(store.Record(shown))
	event := map[string]any{}
	for k, v := range shown {
		event[k] = v
	}
	event["model"], event["name"], event["op"], event["action"] = m.Name, str(rec["name"]), "action", act.Name
	event["record"] = shown
	out := newFlowResult(f.Name)
	prev := o.manualRun
	o.manualRun = true
	defer func() { o.manualRun = prev }()
	if err := e.flowIn(o, f, event, 0, map[string]any{}, nil, FlowResume{}, out); err != nil {
		return nil, err
	}
	if err := store.Audit(o.ctx, o.tx, a.Org, a.ID, "action.run", m.Name+"/"+str(rec["name"]), act.Name+" (flow "+f.Name+")", nil); err != nil {
		return nil, err
	}
	return &ActionResult{Flow: out}, nil
}
