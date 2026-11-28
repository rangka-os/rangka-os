package engine

import (
	"context"
	"encoding/json"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/webhooks"
)

// Outbound webhooks (contract 0092): every record event, and every emit step, is offered to the org's active
// subscriptions in the write's own transaction. A match becomes a delivery row and a "webhook" job holding only the
// delivery id; the server's job sends it.

// WebhookJob is the job kind that sends one delivery.
const WebhookJob = "webhook"

// WebhookJobAttempts is the job's own attempt cap: the job decides retries itself (contract 0092 §7, 8 attempts per
// delivery) and waits out the rate limit without counting, so the queue's cap only stops a runaway.
const WebhookJobAttempts = 1000

// WebhookSub is one active subscription as the engine matches it.
type WebhookSub struct {
	ID, Source, Name string
	Events           []string
	Filter           string
	Role             string
}

// wants reports whether the subscription names the event type (<model>.<op> or custom:<name>).
func (s WebhookSub) wants(model, op, custom string) bool {
	for _, e := range s.Events {
		switch {
		case custom != "":
			if e == webhooks.CustomPrefix+custom {
				return true
			}
		case e == model+"."+op || e == model+".*":
			return true
		}
	}
	return false
}

// SiteWebhook is a declaration of system.rk webhooks by name (nil when there is none).
func SiteWebhook(reg *meta.Registry, name string) map[string]any {
	for _, x := range meta.AsList(reg.SystemConfig("webhooks")) {
		if w := meta.AsMap(x); w != nil && meta.Str(w, "name") == name {
			return w
		}
	}
	return nil
}

// ActiveWebhooks lists the org's active subscriptions: enabled, with a secret, and (declared ones) still declared,
// with a declared one's settings read from reg.
func ActiveWebhooks(ctx context.Context, q pg.Querier, reg *meta.Registry, org string) ([]WebhookSub, error) {
	res, err := q.Query(ctx, `select id, source, name, events, filter, role from rk_webhooks
		where org_id = $1 and enabled and secret_ct is not null order by id`, org)
	if err != nil {
		return nil, err
	}
	out := []WebhookSub{}
	for _, r := range res.Rows {
		s := WebhookSub{ID: str(r[0]), Source: str(r[1]), Name: str(r[2]), Events: meta.StrList(r[3]), Filter: str(r[4]), Role: str(r[5])}
		if s.Source == "site" {
			w := SiteWebhook(reg, s.Name)
			if w == nil {
				continue // the declaration was removed: its deliveries stop (§1)
			}
			s.Events, s.Filter, s.Role = meta.StrList(w["events"]), meta.Str(w, "filter"), meta.Str(w, "role")
		}
		out = append(out, s)
	}
	return out, nil
}

// webhookSubs is ActiveWebhooks once per unit of work; none when the kernel has no queue (CLI tools, seed).
func (o *op) webhookSubs() ([]WebhookSub, error) {
	if o.e.Queue == nil || !o.e.Webhooks {
		return nil, nil
	}
	if o.hooks == nil {
		subs, err := ActiveWebhooks(o.ctx, o.tx, o.registry(), o.actor.Org)
		if err != nil {
			return nil, err
		}
		o.hooks = &subs
	}
	return *o.hooks, nil
}

// webhookRecord offers a record event to the subscriptions (§2, §4, §5).
func (o *op) webhookRecord(m *meta.Model, rec store.Record, opName string) error {
	subs, err := o.webhookSubs()
	if err != nil || len(subs) == 0 {
		return err
	}
	reg := o.registry()
	for _, s := range subs {
		if !s.wants(m.Name, opName, "") {
			continue
		}
		ra := Actor{Org: o.actor.Org, ID: "webhook:" + s.ID, Roles: []string{s.Role}}
		if o.e.authorizeIn(reg, o.ctx, o.tx, nil, ra, m.Name, "read", rec) != nil {
			continue // the role may not read the record (§4)
		}
		out := store.Record(deepCopy(map[string]any(rec)).(map[string]any))
		o.e.Output(m, out)
		o.e.Redact(ra, m, out)
		dropPasswords(reg, m, out)
		if s.Filter != "" {
			vars := map[string]any{}
			for k, v := range out {
				vars[k] = v
			}
			vars["record"], vars["op"], vars["model"] = map[string]any(out), opName, m.Name
			if !webhookFilter(s.Filter, vars) {
				continue
			}
		}
		data := map[string]any{"model": m.Name, "name": str(rec["name"]), "op": opName, "record": map[string]any(out)}
		if err := o.webhookDeliver(s, m.Name+"."+opName, m.Name, str(rec["name"]), data, "record"); err != nil {
			return err
		}
	}
	return nil
}

// webhookCustom offers custom:<name> from an emit step (§6); it returns how many deliveries it made.
func (o *op) webhookCustom(name, flow string, values map[string]any) (int, error) {
	subs, err := o.webhookSubs()
	if err != nil || len(subs) == 0 {
		return 0, err
	}
	n := 0
	for _, s := range subs {
		if !s.wants("", "", name) {
			continue
		}
		// the filter is over records (§5): a custom event is chosen by name, and the emit step's if: decides when it fires
		data := map[string]any{"event": name, "flow": flow, "values": deepCopy(values)}
		if err := o.webhookDeliver(s, webhooks.CustomPrefix+name, "", "", data, "values"); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// webhookDeliver inserts the delivery and queues its job, in the unit of work's transaction.
func (o *op) webhookDeliver(s WebhookSub, typ, model, record string, data map[string]any, bulky string) error {
	at := o.e.Now().UTC()
	id := webhooks.NewID("msg_", 12)
	body, err := WebhookBody(id, typ, at, o.actor.Org, s.ID, data, bulky)
	if err != nil {
		return err
	}
	return EnqueueWebhookDelivery(o.ctx, o.tx, o.e.Queue, o.actor.Org, s.ID, id, typ, model, record, body, at, false, "")
}

// WebhookBody is the request body of §2. When it is over webhooks.MaxBody, data[bulky] is sent as null with
// "truncated": true.
func WebhookBody(id, typ string, at time.Time, org, webhook string, data map[string]any, bulky string) ([]byte, error) {
	payload := map[string]any{"id": id, "type": typ, "timestamp": at.UTC().Format(time.RFC3339), "org": org, "webhook": webhook, "data": data}
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if len(b) > webhooks.MaxBody && bulky != "" {
		trimmed := map[string]any{}
		for k, v := range data {
			trimmed[k] = v
		}
		trimmed[bulky], trimmed["truncated"] = nil, true
		payload["data"] = trimmed
		return json.Marshal(payload)
	}
	return b, nil
}

// EnqueueWebhookDelivery inserts one delivery and its job in q (a transaction or the pool). key makes the job's
// unique key distinct for a redelivery of the same id.
func EnqueueWebhookDelivery(ctx context.Context, q pg.Querier, queue Enqueuer, org, webhook, id, typ, model, record string, body []byte, at time.Time, test bool, key string) error {
	if _, err := q.Exec(ctx, `insert into rk_webhook_deliveries (id, org_id, webhook_id, type, model, record, body, test, event_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		on conflict (org_id, id) do update set status = 'pending', attempts = 0, next_at = null, finished_at = null`,
		id, org, webhook, typ, model, record, string(body), test, at); err != nil {
		return err
	}
	if queue == nil {
		return nil
	}
	uk := "webhook:" + org + ":" + id
	if key != "" {
		uk += ":" + key
	}
	_, err := queue.Enqueue(ctx, q, WebhookJob, org, map[string]any{"delivery": id}, EnqueueOpts{MaxAttempts: WebhookJobAttempts, UniqueKey: uk})
	return err
}

// webhookFilter evaluates a subscription's filter (§5); an error is no match.
func webhookFilter(src string, vars map[string]any) bool {
	v, err := cel.Eval(src, &cel.Env{Vars: func(n string) (any, bool) { x, ok := vars[n]; return x, ok }})
	return err == nil && cel.Truthy(v)
}

// dropPasswords removes password fields (§2), in table rows too.
func dropPasswords(reg *meta.Registry, m *meta.Model, rec map[string]any) {
	if m == nil {
		return
	}
	for _, f := range m.Fields {
		switch f.Type {
		case "password":
			delete(rec, f.Name)
		case "table":
			cm := reg.Model(f.Of)
			for _, x := range meta.AsList(rec[f.Name]) {
				if row, ok := x.(map[string]any); ok {
					dropPasswords(reg, cm, row)
				}
			}
		}
	}
}

// deepCopy copies maps and lists so redaction never changes the stored record's rows.
func deepCopy(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = deepCopy(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = deepCopy(e)
		}
		return out
	case []map[string]any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = deepCopy(e)
		}
		return out
	}
	return v
}

