package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Notification rules (contract 0116): on: <model>.changed (§1), before in CEL (§2), on: <model>.date (§3), link-path
// recipients (§4) and WhatsApp through a connector action (§10); SMS the same way (contract 0136 §4).

// changedOn are the record events after which a <model>.changed flow may run: writes to a stored record.
var changedOn = map[string]bool{"updated": true, "submitted": true, "cancelled": true, "transitioned": true}

// recordEvent is the event of a record-event flow (0002 §A.2): the record's fields at top level, then model, name,
// op, record and before (null when nil). Password fields are "" in all of them (contract 0111 §2): a flow, and so
// before, a message or whatever it sends out, never reads a password's hash.
func recordEvent(reg *meta.Registry, m *meta.Model, before, rec store.Record, op string) map[string]any {
	secrets := HasSecrets(reg, m)
	clean := func(r store.Record) map[string]any {
		if secrets {
			return withoutSecrets(reg, m, r)
		}
		return map[string]any(copyRecord(r))
	}
	ev := map[string]any{}
	for k, v := range clean(rec) {
		ev[k] = v
	}
	var prev any
	if before != nil {
		prev = clean(before)
	}
	ev["model"], ev["name"], ev["op"] = m.Name, str(rec["name"]), op
	ev["record"], ev["before"] = clean(rec), prev
	return ev
}

// sameWatchedValue compares a field's value before and after a write (§1): an absent value, null and "" are equal;
// datetimes compare as instants (sameValue); anything else by its JSON form, numbers normalised, so 1 and 1.0 are equal.
func sameWatchedValue(fd *meta.Field, a, b any) bool {
	if isEmptyValue(a) && isEmptyValue(b) {
		return true
	}
	if sameValue(fd, a, b) {
		return true
	}
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return false
	}
	var va, vb any // a second pass through any: map keys sorted, every number a float64
	if json.Unmarshal(ja, &va) != nil || json.Unmarshal(jb, &vb) != nil {
		return false
	}
	ja, _ = json.Marshal(va)
	jb, _ = json.Marshal(vb)
	return string(ja) == string(jb)
}

func isEmptyValue(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	}
	return false
}

// changedFields lists, sorted, the fields f watches (§1: its fields:, else every field of m) whose value differs
// between before and rec. Table fields are never watched.
func changedFields(m *meta.Model, f *meta.Flow, before, rec store.Record) []string {
	watch := f.Fields
	if len(watch) == 0 {
		for _, fd := range m.Fields {
			watch = append(watch, fd.Name)
		}
	}
	var out []string
	for _, n := range watch {
		fd := m.Field(n)
		if fd == nil || fd.Type == "table" {
			continue
		}
		if !sameWatchedValue(fd, before[n], rec[n]) {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// changedFlows runs the installed <model>.changed flows whose watched fields the write changed (§1), each at most once
// per record in this unit of work. The event is the record event with op changed and changed: the fields.
func (o *op) changedFlows(m *meta.Model, before, rec store.Record) (ran bool, err error) {
	reg := o.registry()
	want := m.Name + ".changed"
	var names []string
	for n, f := range reg.Flows {
		if f.On == want && reg.IsInstalled(f.App) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for _, n := range names {
		f := reg.Flows[n]
		key := n + "\x00" + str(rec["name"])
		if o.changedSeen[key] {
			continue
		}
		fields := changedFields(m, f, before, rec)
		if len(fields) == 0 {
			continue
		}
		if o.changedSeen == nil {
			o.changedSeen = map[string]bool{}
		}
		o.changedSeen[key] = true
		ev := recordEvent(reg, m, before, rec, "changed")
		list := make([]any, len(fields))
		for i, x := range fields {
			list[i] = x
		}
		ev["changed"] = list
		out := newFlowResult(n)
		// the record being saved may not be deleted by its own changed flow, as by its updated flow (contract 0117 §2)
		prevEvent := o.eventRecord
		o.eventRecord = m.Name + "/" + str(rec["name"])
		err := o.e.flowIn(o, f, ev, 0, nil, nil, FlowResume{}, out)
		o.eventRecord = prevEvent
		if err != nil {
			return ran, fmt.Errorf("flow %s: %w", n, err)
		}
		ran = ran || !out.Skipped
	}
	return ran, nil
}

// dateTarget is the date a date flow's field must hold on day: day - offset_days (offset -3: three days before).
func dateTarget(day string, offset int) (string, error) {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return "", err
	}
	return t.AddDate(0, 0, -offset).Format("2006-01-02"), nil
}

// dateOf is the calendar date (YYYY-MM-DD) of a stored date value, "" when empty.
func dateOf(v any) string {
	switch x := v.(type) {
	case time.Time:
		return x.Format("2006-01-02")
	case string:
		if len(x) >= 10 {
			return x[:10]
		}
		return x
	}
	return ""
}

// runDateSweep runs a <model>.date flow once for every record whose field equals today - offset_days (§3), each in its
// own unit of work that first claims (org, flow, record, today) in rk_flow_date_runs: a record that ran today is
// skipped. Cancelled documents are skipped. A record whose run fails is logged and audited (flow.error); the others go
// on, and the first error is returned so the job retries the failed ones. Only the system and the owner may sweep.
func (e *Engine) runDateSweep(ctx context.Context, a Actor, flowName string) (*FlowResult, error) {
	if !a.System && !hasAnyRole(a, []string{"owner"}) {
		return nil, Denied("flow", "run")
	}
	reg := e.Reg()
	f := reg.Flows[flowName]
	mn, _ := f.Trigger(reg)
	m := reg.Model(mn)
	if m == nil {
		return nil, notFound("model " + mn)
	}
	fd := m.Field(f.DateField)
	if fd == nil {
		return nil, badRequest(fmt.Sprintf("flow %s: %s has no field %s", flowName, mn, f.DateField))
	}
	today := e.Today()
	target, err := dateTarget(today, f.OffsetDays)
	if err != nil {
		return nil, err
	}
	out := newFlowResult(flowName)
	var conds []string
	var args []any
	pushed := fd.Compute == "" && store.IsColumn(fd)
	if pushed {
		conds, args = []string{pg.QuoteIdent(fd.Name) + " = $2::date"}, []any{target}
	}
	var names []string
	err = store.Scan(ctx, e.DB, m, a.Org, conds, args, 200, func(rec store.Record) (bool, error) {
		if !pushed {
			rec = e.Output(m, rec)
		}
		if dateOf(rec[fd.Name]) == target && !(m.IsSubmittable && toInt(rec["docstatus"]) == 2) {
			names = append(names, str(rec["name"]))
		}
		return false, nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(names) // in name order, so a day's runs read the same in the log and the audit
	var firstErr error
	ran := 0
	for _, name := range names {
		var sub *FlowResult
		err := e.run(ctx, a, func(o *op) error {
			sub = nil
			fresh, err := store.ClaimDateRun(o.ctx, o.tx, a.Org, flowName, m.Name, name, today)
			if err != nil || !fresh {
				return err
			}
			rec, err := store.Get(o.ctx, o.tx, o.registry(), a.Org, m, name)
			if errors.Is(err, store.ErrNotFound) {
				return nil // deleted since the scan
			}
			if err != nil {
				return err
			}
			rec = e.Output(m, rec)
			if dateOf(rec[fd.Name]) != target || (m.IsSubmittable && toInt(rec["docstatus"]) == 2) {
				return nil // changed since the scan: no longer due today
			}
			pf := o.registry().Flows[flowName]
			if pf == nil || !o.registry().IsInstalled(pf.App) {
				return notFound("flow " + flowName)
			}
			sub = newFlowResult(flowName)
			return e.flowIn(o, pf, recordEvent(o.registry(), m, nil, rec, "date"), 0, nil, nil, FlowResume{}, sub)
		})
		if err != nil {
			e.Log("flow %s: %s %s: %v", flowName, mn, name, err)
			_ = store.Audit(context.WithoutCancel(ctx), e.DB, a.Org, a.ID, "flow.error", "flow/"+flowName, mn+" "+name+": "+err.Error(), nil)
			if firstErr == nil {
				firstErr = fmt.Errorf("flow %s: %s %s: %w", flowName, mn, name, err)
			}
			continue
		}
		if sub == nil {
			continue
		}
		if !sub.Skipped {
			ran++
		}
		for _, s := range sub.Steps {
			out.Steps = append(out.Steps, name+" "+s)
		}
		out.Created = append(out.Created, sub.Created...)
		out.Updated = append(out.Updated, sub.Updated...)
		out.Calls = append(out.Calls, sub.Calls...)
		out.Notifications = append(out.Notifications, sub.Notifications...)
	}
	if err := store.PruneDateRuns(ctx, e.DB, a.Org, flowName, today); err != nil {
		e.Log("flow %s: prune date runs: %v", flowName, err)
	}
	out.Steps = append([]string{fmt.Sprintf("date: %s = %s → %d record(s), %d ran", f.DateField, target, len(names), ran)}, out.Steps...)
	return out, firstErr
}

// linkPath is a notify target <a>.<b> (§4).
var linkPath = regexp.MustCompile(`^([a-z_][a-z0-9_]*)\.([a-z_][a-z0-9_]*)$`)

// recipients resolves a notify target (§4): <a>.<b> reads b from the record(s) variable a holds, else from the record
// the trigger record's link field a names (one hop; read with the actor's rights unless the flow runs as the system);
// any other target resolves as before (recipients).
func (r *flowRun) recipients(target string) []string {
	mt := linkPath.FindStringSubmatch(strings.TrimSpace(target))
	if mt == nil {
		return recipients(target, r.vars)
	}
	a, b := mt[1], mt[2]
	var out []string
	seen := map[string]bool{}
	add := func(rec map[string]any) {
		if s := str(rec[b]); s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	if v, ok := r.vars[a]; ok {
		switch x := v.(type) {
		case []any:
			for _, it := range x {
				add(meta.AsMap(it))
			}
		case map[string]any:
			add(x)
		}
		return out
	}
	ev := meta.AsMap(r.vars["event"])
	reg := r.registry()
	m := reg.Model(str(ev["model"]))
	if m == nil {
		return recipients(target, r.vars)
	}
	fd := m.Field(a)
	if fd == nil || fd.Type != "link" {
		return recipients(target, r.vars)
	}
	name := str(ev[a])
	lm := reg.Model(fd.To)
	if name == "" || lm == nil {
		return nil
	}
	var rec store.Record
	var err error
	if r.a.System {
		rec, err = store.Get(r.o.ctx, r.o.tx, reg, r.a.Org, lm, name)
		if err == nil {
			rec = r.e.Output(lm, rec)
			BlankSecrets(reg, lm, rec) // contract 0111 §2: a password is nobody's address
		}
	} else {
		rec, err = r.e.Get(r.o.ctx, r.a, lm.Name, name)
	}
	if err != nil {
		return nil // gone, or not the actor's to read: nobody to tell
	}
	add(rec)
	return out
}

// phoneDigits is the phone number a WhatsApp or SMS recipient value holds (digits with an optional leading +), "" when the
// value is not one: at least 8 digits, with spaces, dots, dashes and brackets allowed (§10).
func phoneDigits(v string) string {
	v = strings.TrimSpace(v)
	var b strings.Builder
	digits := 0
	for i, c := range v {
		switch {
		case c >= '0' && c <= '9':
			b.WriteRune(c)
			digits++
		case c == '+' && i == 0:
			b.WriteRune(c)
		case c == ' ' || c == '.' || c == '-' || c == '(' || c == ')':
		default:
			return ""
		}
	}
	if digits < 8 || digits > 15 {
		return ""
	}
	return b.String()
}

// notifyConnector queues one call job per phone number of a whatsapp or sms step when system.rk notify.<channel>
// names a connector action (contract 0116 §10, 0136 §4): input {<to>: number, <text>: text}, plus {<ref>: id} when
// ref names the action's input for a message id, as a call: step would. Without call, or without the queue, n stays
// on the log driver.
//
// An SMS to the phone of a member of the organisation (their member record's phone, contract 0056 §2) carries the
// text in that member's language and zone (contract 0125 §3); any other number, a customer's, gets the business's.
func (r *flowRun) notifyConnector(n *Notification, st map[string]any, index string, texts *localTexts) error {
	ch := n.Channel
	cfg := meta.AsMap(r.registry().SystemConfig("notify." + ch))
	call := str(cfg["call"])
	if call == "" || cfg["enabled"] == false || r.e.Queue == nil || r.e.CallTarget == nil {
		return nil
	}
	toKey, textKey, refKey := str(cfg["to"]), str(cfg["text"]), str(cfg["ref"])
	if toKey == "" {
		toKey = "to"
	}
	if textKey == "" {
		textKey = "text"
	}
	// the message id a ref input carries: from the step's id: when it has one (a rerun with the same id is the same
	// message, so an action whose idempotency reads the ref sends it once), else from this run and step
	base := ""
	if refKey != "" {
		if src := str(st["id"]); src != "" {
			v, err := cel.Eval(src, r.env())
			if err != nil {
				return fmt.Errorf("id: %w", err)
			}
			base = "id:" + fmt.Sprint(cel.Unwrap(v))
		} else {
			if r.refSeen == nil {
				r.refSeen = map[string]int{}
			}
			r.refSeen[index]++
			base = "run:" + r.runID + ":" + index + ":" + itoa(int64(r.refSeen[index]))
		}
	}
	o, a := r.o, r.a
	var members map[string]int64
	if ch == "sms" && texts != nil {
		var err error
		if members, err = r.memberPhones(); err != nil {
			return err
		}
	}
	n.Driver = "connector"
	seen := map[string]bool{}
	for _, v := range n.Recipients {
		num := phoneDigits(v)
		if num == "" {
			n.Dropped++
			continue
		}
		if seen[num] {
			continue
		}
		seen[num] = true
		text := n.Text
		if uid, ok := members[num]; ok {
			_, text = texts.get(r.e.PersonLocale(o.ctx, o.tx, uid))
		}
		input := map[string]any{toKey: num, textKey: text}
		if refKey != "" {
			input[refKey] = messageRef(a.Org, r.f.Name, ch, base, num)
		}
		c, act, opts, err := r.e.CallTarget(r.registry(), call, input)
		if err != nil {
			return fmt.Errorf("notify.%s %s: %w", ch, call, err)
		}
		if opts.UniqueKey != "" {
			opts.UniqueKey = "call:" + a.Org + ":" + c + "." + act + ":" + opts.UniqueKey
		}
		args := map[string]any{"connector": c, "action": act, "input": input, "flow": r.f.Name}
		if r.e.CallEnvironment != nil {
			env, err := r.e.CallEnvironment(o.ctx, o.tx, r.registry(), a.Org, c)
			if err != nil {
				return err
			}
			if env != "" {
				args["environment"] = env
			}
		}
		id, err := r.e.Queue.Enqueue(o.ctx, o.tx, "call", a.Org, args, opts)
		if err != nil {
			return fmt.Errorf("notify.%s: queue call: %w", ch, err)
		}
		n.Jobs = append(n.Jobs, id)
	}
	return nil
}

// memberPhones maps the phone numbers (as phoneDigits reads them) on the member records of the organisation's current
// members to their accounts; nil without a member record model or a phone field.
func (r *flowRun) memberPhones() (map[string]int64, error) {
	m := memberRecord(r.registry())
	if m == nil || m.Field("phone") == nil {
		return nil, nil
	}
	res, err := r.o.tx.Query(r.o.ctx, fmt.Sprintf(`select t.phone::text, t.account_id::bigint from %s t
		join rk_members mb on mb.org_id = t.org_id and mb.user_id = t.account_id::bigint
		where t.org_id = $1 and coalesce(t.account_id, 0) <> 0 and coalesce(t.phone::text, '') <> ''`, pg.QuoteIdent(store.TableName(m.Name))), r.a.Org)
	if err != nil {
		return nil, fmt.Errorf("member phones: %w", err)
	}
	out := map[string]int64{}
	for _, row := range res.Rows {
		if d := phoneDigits(str(row[0])); d != "" {
			if uid, ok := row[1].(int64); ok {
				out[d] = uid
			}
		}
	}
	return out, nil
}

// messageRef is the message id a notify step gives a connector's ref input (contract 0136 §4): 32 hex characters
// derived from the organisation, the flow, the channel, the step's id (or run and step) and the number, so the same
// message to the same number always has the same id and another message never does.
func messageRef(org, flow, ch, base, num string) string {
	h := sha256.Sum256([]byte(org + "\x00" + flow + "\x00" + ch + "\x00" + base + "\x00" + num))
	return hex.EncodeToString(h[:16])
}

// DeliveryMessageRef is the message id a scheduled delivery's text gives a connector's ref input (contract 0121, 0136
// §4): the same for the same schedule, slot and number, so a retried run of a slot sends the message once.
func DeliveryMessageRef(org, schedule, ch string, slot time.Time, num string) string {
	return messageRef(org, "delivery:"+schedule, ch, "slot:"+slot.UTC().Format(time.RFC3339), num)
}
