package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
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
// delivery) and waits out the rate limit with jobs.Defer, which is not an attempt, so the queue's cap only stops a
// runaway.
const WebhookJobAttempts = 100

// WebhookMaxPerUnit caps the deliveries one unit of work makes (§8): past it the rest are dropped and audited once
// (webhook.capped), so a bulk import or an emit inside for_each cannot flood the queue.
var WebhookMaxPerUnit = 1000

// WebhookSub is one active subscription as the engine matches it.
type WebhookSub struct {
	ID, Source, Name string
	Events           []string
	Filter           string
	Role             string
	DeclHash         string // a declared one: the hash of the declaration its org's owner activated (§1)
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

// DeclarationHash is the fingerprint of a system.rk webhooks declaration (§1): everything that decides what is sent
// where (url, events, filter, role, rate). "" for no declaration. An org's activation is bound to it: when the
// declaration changes, the subscription is inactive in that org until its owner confirms again.
func DeclarationHash(d map[string]any) string {
	if d == nil {
		return ""
	}
	events := append([]string{}, meta.StrList(d["events"])...)
	sort.Strings(events)
	rate := int64(webhooks.DefaultRate)
	switch n := d["rate_per_minute"].(type) {
	case int64:
		rate = n
	case int:
		rate = int64(n)
	case float64:
		rate = int64(n)
	}
	b, _ := json.Marshal([]any{meta.Str(d, "url"), events, meta.Str(d, "filter"), meta.Str(d, "role"), rate})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ActiveWebhooks lists the org's active subscriptions: enabled, with a secret, and (declared ones) still declared as
// the org's owner activated them, with a declared one's settings read from reg.
func ActiveWebhooks(ctx context.Context, q pg.Querier, reg *meta.Registry, org string) ([]WebhookSub, error) {
	res, err := q.Query(ctx, `select id, source, name, events, filter, role, decl_hash from rk_webhooks
		where org_id = $1 and enabled and secret_ct is not null order by id`, org)
	if err != nil {
		return nil, err
	}
	out := []WebhookSub{}
	for _, r := range res.Rows {
		s := WebhookSub{ID: str(r[0]), Source: str(r[1]), Name: str(r[2]), Events: meta.StrList(r[3]), Filter: str(r[4]), Role: str(r[5]), DeclHash: str(r[6])}
		if s.Source == "site" {
			w := SiteWebhook(reg, s.Name)
			if w == nil || s.DeclHash == "" || DeclarationHash(w) != s.DeclHash {
				continue // removed, never confirmed, or changed since the org's owner activated it (§1)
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
	o.hookCount++
	if o.hookCount > WebhookMaxPerUnit {
		if o.hookCount == WebhookMaxPerUnit+1 {
			return store.Audit(o.ctx, o.tx, o.actor.Org, o.actor.ID, "webhook.capped", "webhook/"+s.ID,
				fmt.Sprintf("lebih dari %d pengiriman webhook dalam satu penulisan; sisanya tidak dikirim", WebhookMaxPerUnit), map[string]any{"type": typ})
		}
		return nil
	}
	return EnqueueWebhookDelivery(o.ctx, o.tx, o.e.Queue, o.actor.Org, s.ID, id, typ, model, record, body, at, false, "", s.DeclHash)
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
// declHash is the declared subscription's activated declaration (§1), "" for an owner-made one; a redelivery keeps
// the row's own.
func EnqueueWebhookDelivery(ctx context.Context, q pg.Querier, queue Enqueuer, org, webhook, id, typ, model, record string, body []byte, at time.Time, test bool, key, declHash string) error {
	if _, err := q.Exec(ctx, `insert into rk_webhook_deliveries (id, org_id, webhook_id, type, model, record, body, test, event_at, decl_hash)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		on conflict (org_id, id) do update set status = 'pending', attempts = 0, next_at = null, finished_at = null`,
		id, org, webhook, typ, model, record, string(body), test, at, declHash); err != nil {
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
