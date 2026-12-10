package apptest

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// maxJobs bounds one run_jobs step (a job that keeps queueing jobs must not loop forever).
const maxJobs = 1000

// step runs one step; nil when it did what it says (or failed the way error: expects).
func (x *fileRun) step(ctx context.Context, s map[string]any) error {
	verb, _ := meta.StepVerb(s)
	switch verb {
	case "create", "update", "submit", "cancel", "amend", "delete", "action", "transition", "assign":
		err := x.write(ctx, verb, s)
		want, expect := s["error"]
		if want == false {
			expect = false // error: false is a step that must succeed, as without error:
		}
		switch {
		case expect && err == nil:
			return fmt.Errorf("want an error, but the step succeeded")
		case expect && !errMatches(err, want):
			return fmt.Errorf("want an error containing %q, got: %s", want, errText(err))
		case expect:
			return nil
		case err != nil:
			return fmt.Errorf("%s", errText(err))
		}
		return nil
	case "run_jobs":
		return x.runJobs(ctx)
	case "check":
		return x.check(ctx, s)
	case "count":
		rows, err := x.rows(ctx, s)
		if err != nil {
			return err
		}
		want, _ := toFloat(s["equals"])
		if !numEqual(float64(len(rows)), want) {
			return fmt.Errorf("want %s record(s), got %d", num(want), len(rows))
		}
		return nil
	case "ledger":
		return x.ledger(ctx, s)
	case "notice":
		return x.notice(ctx, s)
	}
	return fmt.Errorf("a step needs exactly one verb")
}

// actor is the person a step runs as: user:, else the owner.
func (x *fileRun) actor(s map[string]any) (engine.Actor, error) {
	u, _ := s["user"].(string)
	key := strings.ToLower(strings.TrimSpace(u))
	if key == "" {
		key = "owner"
	}
	a, ok := x.users[key]
	if !ok {
		return engine.Actor{}, fmt.Errorf("%q is not a member of this test", u)
	}
	return a, nil
}

// lookup resolves a reference: a name bound by as:, or <model>/<name>.
func (x *fileRun) lookup(v any) (ref, string, error) {
	s, _ := v.(string)
	if model, name, ok := strings.Cut(s, "/"); ok {
		return ref{model, name}, "", nil
	}
	r, ok := x.vars[s]
	if !ok {
		return ref{}, "", fmt.Errorf("%q is not bound (an earlier step that binds it failed or did not run)", s)
	}
	return r, s, nil
}

// get reads a record fresh, as the system, as plain data.
func (x *fileRun) get(ctx context.Context, r ref) (map[string]any, error) {
	rec, err := x.s.Engine.Get(ctx, x.system(), r.model, r.name)
	if err != nil {
		return nil, fmt.Errorf("%s/%s: %s", r.model, r.name, errText(err))
	}
	m, _ := plain(rec).(map[string]any)
	return m, nil
}

// resolve replaces the $ references inside a value: $x (the bound record's name), $x.field (its field, read fresh),
// $today; $$ starts a literal $.
func (x *fileRun) resolve(ctx context.Context, v any) (any, error) {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, y := range t {
			r, err := x.resolve(ctx, y)
			if err != nil {
				return nil, err
			}
			out[k] = r
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, y := range t {
			r, err := x.resolve(ctx, y)
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	case string:
		if strings.HasPrefix(t, "$$") {
			return t[1:], nil
		}
		if !strings.HasPrefix(t, "$") {
			return t, nil
		}
		name, field, hasField := strings.Cut(t[1:], ".")
		if name == "today" && !hasField {
			return x.today, nil
		}
		r, ok := x.vars[name]
		if !ok {
			return nil, fmt.Errorf("%s: %q is not bound", t, name)
		}
		if !hasField {
			return r.name, nil
		}
		rec, err := x.get(ctx, r)
		if err != nil {
			return nil, err
		}
		return rec[field], nil
	}
	return v, nil
}

func (x *fileRun) values(ctx context.Context, s map[string]any, key string) (map[string]any, error) {
	v, err := x.resolve(ctx, meta.AsMap(s[key]))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	m, _ := v.(map[string]any)
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

func recName(rec map[string]any) string { return fmt.Sprint(rec["name"]) }

// write runs a create, update, submit, cancel, amend, delete, action, transition or assign step as its person.
func (x *fileRun) write(ctx context.Context, verb string, s map[string]any) error {
	a, err := x.actor(s)
	if err != nil {
		return err
	}
	e := x.s.Engine
	force := s["force"] == true
	as, _ := s["as"].(string)
	switch verb {
	case "create":
		model, _ := s["create"].(string)
		in, err := x.values(ctx, s, "set")
		if err != nil {
			return err
		}
		var res *engine.Result
		if s["submit"] == true {
			res, err = e.CreateAndSubmit(ctx, a, model, in, force)
		} else {
			res, err = e.Create(ctx, a, model, in)
		}
		if err != nil {
			return err
		}
		if as != "" {
			x.vars[as] = ref{model, recName(res.Record)}
		}
		return nil
	case "action":
		r, _, err := x.lookup(s["on"])
		if err != nil {
			return err
		}
		args, err := x.values(ctx, s, "args")
		if err != nil {
			return err
		}
		_, err = e.RunAction(ctx, a, r.model, r.name, fmt.Sprint(s["action"]), args, engine.ActionOpts{})
		return err
	case "transition":
		r, bound, err := x.lookup(s["on"])
		if err != nil {
			return err
		}
		in, err := x.values(ctx, s, "set")
		if err != nil {
			return err
		}
		res, err := e.Transition(ctx, a, r.model, r.name, fmt.Sprint(s["transition"]), in)
		if err != nil {
			return err
		}
		if bound != "" && res != nil && res.Record != nil { // a transition into a submitted state names the draft
			x.vars[bound] = ref{r.model, recName(res.Record)}
		}
		return nil
	}
	r, bound, err := x.lookup(s[verb])
	if err != nil {
		return err
	}
	switch verb {
	case "update":
		in, err := x.values(ctx, s, "set")
		if err != nil {
			return err
		}
		_, err = e.Update(ctx, a, r.model, r.name, in)
		return err
	case "submit":
		res, err := e.Submit(ctx, a, r.model, r.name, force)
		if err != nil {
			return err
		}
		if bound != "" && res != nil && res.Record != nil { // a draft takes its real name on submit
			x.vars[bound] = ref{r.model, recName(res.Record)}
		}
		return nil
	case "cancel":
		_, err := e.Cancel(ctx, a, r.model, r.name)
		return err
	case "amend":
		res, err := e.Amend(ctx, a, r.model, r.name)
		if err != nil {
			return err
		}
		if as != "" {
			x.vars[as] = ref{r.model, recName(res.Record)}
		}
		return nil
	case "delete":
		_, err := e.DeleteRecord(ctx, a, r.model, r.name)
		return err
	case "assign": // contract 0113: as the person who presses Tugaskan; the assignee gets kernel.assignment.assigned
		to, _ := s["to"].(string)
		key := strings.ToLower(strings.TrimSpace(to))
		id, ok := x.ids[key]
		if !ok {
			return fmt.Errorf("to: %q is not a member of this test", to)
		}
		due, _ := s["due"].(string)
		note, _ := s["note"].(string)
		_, err := e.Assign(ctx, a, r.model, r.name, engine.AssignInput{Assignees: []int64{id}, DueOn: due, Note: note}, engine.AssignOpts{})
		return err
	}
	return fmt.Errorf("unknown verb %s", verb)
}

// runJobs runs the queued jobs that are due, until none is left.
func (x *fileRun) runJobs(ctx context.Context) error {
	jctx := pg.WithOrg(ctx, "") // the queue is installation-wide; each job sets its own org
	for i := 0; i < maxJobs; i++ {
		did, err := x.s.Queue.RunOne(jctx)
		if err != nil {
			return fmt.Errorf("queue: %w", err)
		}
		if !did {
			return nil
		}
	}
	return fmt.Errorf("more than %d jobs: a job keeps queueing jobs", maxJobs)
}

func (x *fileRun) check(ctx context.Context, s map[string]any) error {
	r, _, err := x.lookup(s["check"])
	if err != nil {
		return err
	}
	want, err := x.values(ctx, s, "fields")
	if err != nil {
		return err
	}
	got, err := x.get(ctx, r)
	if err != nil {
		return err
	}
	var bad []string
	for _, k := range sortedKeys(want) {
		if why := match(want[k], got[k]); why != "" {
			bad = append(bad, k+": "+why)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%s/%s: %s", r.model, r.name, strings.Join(bad, "; "))
	}
	return nil
}

// rows are the records of a count or ledger step: the where: filter, then match:, read as the system.
func (x *fileRun) rows(ctx context.Context, s map[string]any) ([]map[string]any, error) {
	model, _ := s["count"].(string)
	if model == "" {
		model, _ = s["ledger"].(string)
	}
	where, _ := s["where"].(string)
	recs, _, err := x.s.Engine.List(ctx, x.system(), model, engine.ListOpts{Filter: where, Limit: 1 << 30})
	if err != nil {
		return nil, fmt.Errorf("%s: %s", model, errText(err))
	}
	want, err := x.values(ctx, s, "match")
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	for _, rec := range recs {
		m, _ := plain(rec).(map[string]any)
		ok := true
		for k, w := range want {
			if match(w, m[k]) != "" {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, m)
		}
	}
	return out, nil
}

func (x *fileRun) ledger(ctx context.Context, s map[string]any) error {
	rows, err := x.rows(ctx, s)
	if err != nil {
		return err
	}
	sum, _ := s["sum"].(string)
	by, _ := s["by"].(string)
	got := map[string]float64{}
	total := 0.0
	for _, r := range rows {
		v, _ := toFloat(r[sum])
		total += v
		if by != "" {
			got[groupKey(r[by])] += v
		}
	}
	if by == "" {
		want, _ := toFloat(s["equals"])
		if !numEqual(want, total) {
			return fmt.Errorf("sum of %s over %d record(s): want %s, got %s", sum, len(rows), num(want), num(total))
		}
		return nil
	}
	if why := ledgerDiff(meta.AsMap(s["equals"]), got); why != "" {
		return fmt.Errorf("%s per %s over %d record(s): %s", sum, by, len(rows), why)
	}
	return nil
}

// notice counts the notice events of a kind in the test organisation that match record:, to: and text:.
func (x *fileRun) notice(ctx context.Context, s map[string]any) error {
	kind, _ := s["notice"].(string)
	res, err := x.s.DB.Query(pg.WithOrg(ctx, x.org), `select n.event_id, n.title, n.text, n.data, u.email
		from rk_notices n join rk_users u on u.id = n.user_id where n.org_id = $1 and n.kind = $2 order by n.seq`, x.org, kind)
	if err != nil {
		return fmt.Errorf("notices: %w", err)
	}
	var rec *ref
	if v, ok := s["record"]; ok {
		r, _, err := x.lookup(v)
		if err != nil {
			return err
		}
		rec = &r
	}
	to := ""
	if v, ok := s["to"].(string); ok {
		to = strings.ToLower(strings.TrimSpace(v))
		if to == "owner" {
			to = meta.TestOwner
		}
	}
	text, _ := s["text"].(string)
	events := map[string]bool{}
	for _, row := range res.Rows {
		ev, _ := row[0].(string)
		title, _ := row[1].(string)
		body, _ := row[2].(string)
		email, _ := row[4].(string)
		if to != "" && strings.ToLower(email) != to {
			continue
		}
		if text != "" && !strings.Contains(title, text) && !strings.Contains(body, text) {
			continue
		}
		if rec != nil {
			data := noticeData(row[3])
			if fmt.Sprint(data["model"]) != rec.model || fmt.Sprint(data["name"]) != rec.name {
				continue
			}
		}
		events[ev] = true
	}
	if want, ok := toFloat(s["equals"]); ok {
		if !numEqual(float64(len(events)), want) {
			return fmt.Errorf("want %s notice(s) of %s, got %d", num(want), kind, len(events))
		}
		return nil
	}
	if len(events) == 0 {
		return fmt.Errorf("no notice of %s matched", kind)
	}
	return nil
}

func noticeData(v any) map[string]any {
	switch t := v.(type) {
	case map[string]any:
		return t
	case []byte:
		var m map[string]any
		_ = json.Unmarshal(t, &m)
		return m
	case string:
		var m map[string]any
		_ = json.Unmarshal([]byte(t), &m)
		return m
	}
	return nil
}
