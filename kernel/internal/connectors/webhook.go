package connectors

import (
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"math/rand/v2"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// maxHookBody is the inbound body limit (contract 0017 §7).
const maxHookBody = 1 << 20

// HookResult is what the webhook route answers.
type HookResult struct {
	Status int
	Body   string // the challenge echo, or a short message
	Events int    // events emitted
	Dupes  int    // events dropped as duplicates
	// RetryAfter, in seconds, is sent as the Retry-After header when set (an untested company connector).
	RetryAfter int
	// ContentType and Headers are a handshake's answer (contract 0086 §6); empty = text/plain.
	ContentType string
	Headers     http.Header
}

// untestedRetryAfter is the Retry-After hint for a webhook of an untested company connector: long enough for the
// owner to set keys and run the test, short enough that most vendors still deliver the event.
const untestedRetryAfter = 3600

// trigger returns a webhook trigger's definition.
func (rt *Runtime) trigger(connector, name string) (map[string]any, map[string]any, bool) {
	return rt.triggerVia(connector, name, "webhook")
}

// triggerVia returns a trigger's definition when it is received via (webhook or poll).
func (rt *Runtime) triggerVia(connector, name, via string) (map[string]any, map[string]any, bool) {
	c, ok := rt.connector(connector)
	if !ok {
		return nil, nil, false
	}
	for _, x := range meta.AsList(c["triggers"]) {
		t := meta.AsMap(x)
		if meta.Str(t, "name") == name && meta.Str(t, "via") == via {
			return c, t, true
		}
	}
	return nil, nil, false
}

// authAccepted reads auth.<field> from a verify expression and returns every accepted version (§8). An empty value
// is never accepted: it would match an empty token or key an HMAC anyone can compute.
func (rt *Runtime) authAccepted(ctx context.Context, org, connector, ref string) ([]string, error) {
	field := strings.TrimPrefix(strings.TrimSpace(ref), "auth.")
	if rt.Secrets == nil {
		return nil, nil
	}
	vals, err := rt.Secrets.Accepted(ctx, org, connector, field)
	out := vals[:0:0]
	for _, v := range vals {
		if v != "" {
			out = append(out, v)
		}
	}
	return out, err
}

// HandleHook serves POST (and GET) /hooks/<org>/<connector>/<trigger>. The body is read once under the 1 MB limit
// as the trigger's body: declares (json, form, text, none: contract 0086 §1). A declared handshake is answered first
// (0086 §6; verify.challenge is the GET shape of Meta). The org's secrets verify the request: a signature over the raw
// body, canonical lines or a message, a token, or a body value, against every accepted key in constant time; a
// declared check that fails is 401. Each emitted event starts the flows with on: <connector>.<trigger> once: a
// duplicate (the same emitted event) creates nothing. A company connector whose current content is not tested starts
// nothing (503 connector_untested with Retry-After, so the vendor retries and the event arrives after the test); a
// handshake is answered regardless, so the vendor subscription can be set up before the test.
func (rt *Runtime) HandleHook(ctx context.Context, org, connector, trigger string, r *http.Request) HookResult {
	_, t, ok := rt.trigger(connector, trigger)
	if !ok {
		return HookResult{Status: 404, Body: "no webhook trigger " + connector + "." + trigger}
	}
	verify := meta.AsMap(t["verify"])
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxHookBody+1))
	if err != nil {
		return HookResult{Status: 400, Body: "could not read the body"}
	}
	if len(raw) > maxHookBody {
		return HookResult{Status: 413, Body: "body over 1 MB"}
	}
	h := newHookReq(r, raw, bodyKind(t), rt.PublicURL, rt.now())
	hs := meta.AsMap(t["handshake"])
	onMethod := hs != nil && handshakeMethod(hs) == r.Method
	if onMethod && hs["signed"] != true {
		res, matched, needsAuth := rt.handshake(ctx, org, connector, hs, h, nil)
		if needsAuth && r.Method == http.MethodGet {
			return HookResult{Status: 401, Body: "connector_needs_auth"}
		}
		if matched {
			return res
		}
	}
	if r.Method == http.MethodGet {
		if onMethod {
			return HookResult{Status: 401, Body: "handshake refused"}
		}
		return rt.challenge(ctx, org, connector, verify, r)
	}
	refused := func(res HookResult) HookResult {
		store.Audit(context.WithoutCancel(ctx), rt.DB, org, "connector:"+connector, "connector.error", "connector/"+connector,
			trigger+": webhook refused ("+res.Body+")", map[string]any{"trigger": trigger, "code": "webhook_refused"})
		return res
	}
	// a trigger with no verify: key is unverified (the confirm: connectors); a verify: key always runs, and fails
	// closed when it declares no usable check
	if _, present := t["verify"]; present {
		if res, ok := rt.verify(ctx, org, connector, trigger, verify, h); !ok {
			return refused(res)
		}
	}
	body, err := h.data()
	if err != nil && !(onMethod && hs["signed"] == true) {
		return HookResult{Status: 400, Body: err.Error()}
	}
	if onMethod && hs["signed"] == true {
		// a signed handshake (Slack url_verification) is verified first and may read the body
		if res, matched, _ := rt.handshake(ctx, org, connector, hs, h, body); matched {
			return res
		}
		if err != nil {
			return HookResult{Status: 400, Body: err.Error()}
		}
	}
	// a company connector starts flows only while its current content is tested (contract 0033 §3), as Call and Poll:
	// the event is audited and answered like the needs_auth refusals, and no flow starts
	if meta.IsCompanyConnector(connector) {
		_, tested, _, err := rt.checked(ctx, org, connector)
		if err != nil {
			return HookResult{Status: 500, Body: err.Error()}
		}
		if !tested {
			store.Audit(context.WithoutCancel(ctx), rt.DB, org, "connector:"+connector, "connector.error", "connector/"+connector,
				trigger+": webhook skipped (connector_untested)", map[string]any{"trigger": trigger, "code": "connector_untested"})
			return HookResult{Status: 503, Body: "connector_untested", RetryAfter: untestedRetryAfter}
		}
	}
	// emit sees the request's headers, query and the time it was read next to the body (0086 §2)
	extra := map[string]any{"headers": h.headerMap(), "query": h.queryMap(), "received_at": h.received.UTC().Format(time.RFC3339Nano)}
	if _, _, ok := confirmSpec(t); ok {
		// the vendor's own answer, read after the signature matched (Midtrans): emit takes what flows act on from it
		out, res := rt.confirm(ctx, org, connector, trigger, t, body)
		if res != nil {
			return *res
		}
		extra["confirmed"] = out
	}
	ev, dupes, err := rt.dispatch(ctx, org, connector, trigger, t, body, extra)
	if err != nil {
		return HookResult{Status: 500, Body: err.Error()}
	}
	return HookResult{Status: 200, Body: "ok", Events: ev, Dupes: dupes}
}

// dispatch turns a webhook body or a poll answer into events (for_each, emit), scrubs them, drops duplicates and
// starts each listening flow once per event. extra (a poll's each: item) is visible to emit. It returns how many
// events were new and how many were duplicates.
func (rt *Runtime) dispatch(ctx context.Context, org, connector, trigger string, t map[string]any, body any, extra map[string]any) (int, int, error) {
	scrub, _ := rt.Scrubber(ctx, org, connector)
	flows := rt.flowsOn(connector + "." + trigger)
	events, dupes := 0, 0
	for _, it := range forEach(body, meta.Str(t, "for_each")) {
		ev := emit(meta.AsMap(t["emit"]), body, it, extra)
		ev = scrub.Value(ev).(map[string]any)
		key := eventKey(org, connector, trigger, ev)
		fresh, err := rt.record(ctx, org, connector, trigger, key, ev, flows)
		if err != nil {
			return events, dupes, err
		}
		if !fresh {
			dupes++
			continue
		}
		events++
	}
	return events, dupes, nil
}

// flowsOn lists the installed flows with on: <connector>.<trigger>, sorted.
func (rt *Runtime) flowsOn(on string) []string {
	reg := rt.Reg()
	out := []string{}
	for name, f := range reg.Flows {
		if f.On == on && reg.IsInstalled(f.App) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// challenge answers a subscription check such as Meta's hub.challenge: the expression (CEL) sees the query string
// as nested maps (hub.verify_token) and auth.<field>; true echoes the challenge value.
func (rt *Runtime) challenge(ctx context.Context, org, connector string, verify map[string]any, r *http.Request) HookResult {
	expr, _ := verify["challenge"].(string)
	if expr == "" {
		return HookResult{Status: 405, Body: "this trigger has no challenge"}
	}
	q := map[string]any{}
	for k, vs := range r.URL.Query() {
		cur := q
		parts := strings.Split(k, ".")
		for i, p := range parts {
			if i == len(parts)-1 {
				cur[p] = vs[0]
				break
			}
			next, ok := cur[p].(map[string]any)
			if !ok {
				next = map[string]any{}
				cur[p] = next
			}
			cur = next
		}
	}
	fields := placeholderAuth(expr)
	for _, f := range fields {
		vals, err := rt.authAccepted(ctx, org, connector, f)
		if err != nil || len(vals) == 0 {
			return HookResult{Status: 401, Body: "connector_needs_auth"}
		}
		for _, v := range vals { // any accepted version passes
			vars := map[string]any{}
			for k, x := range q {
				vars[k] = x
			}
			vars["auth"] = map[string]any{f: v}
			if ok, err := cel.Eval(expr, varsEnv(vars)); err == nil && cel.Unwrap(ok) == true {
				ch, _ := meta.AsMap(q["hub"])["challenge"].(string)
				if ch == "" {
					ch = r.URL.Query().Get("challenge")
				}
				return HookResult{Status: 200, Body: ch}
			}
		}
	}
	return HookResult{Status: 401, Body: "challenge refused"}
}

func placeholderAuth(expr string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, f := range strings.FieldsFunc(expr, func(r rune) bool { return !(r == '.' || r == '_' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9') }) {
		if strings.HasPrefix(f, "auth.") && !seen[f] {
			seen[f] = true
			out = append(out, strings.TrimPrefix(f, "auth."))
		}
	}
	return out
}

func hashOf(alg string) (func() hash.Hash, error) {
	switch strings.ToLower(alg) {
	case "", "hmac-sha256", "sha256":
		return sha256.New, nil
	case "hmac-sha1", "sha1":
		return sha1.New, nil
	case "hmac-sha512", "sha512":
		return sha512.New, nil
	case "md5":
		// a body-field plain hash only (Shipper, contract 0086 §8): a per-org constant, as strong as a shared token
		return md5.New, nil
	}
	return nil, errors.New("unsupported signature alg " + alg)
}

// item is one element of a for_each path, with the object each named segment passed through.
type item struct {
	value any
	scope map[string]any
}

// forEach walks a path such as entry[].changes[].value.messages[]: each [] flattens a list, and every segment's
// object is bound by its name (entry, changes, value, messages) for emit. An empty path is the body itself; a first
// segment [] walks a top-level array (contract 0086 §2).
func forEach(body any, path string) []item {
	if strings.TrimSpace(path) == "" {
		return []item{{value: body, scope: map[string]any{}}}
	}
	cur := []item{{value: body, scope: map[string]any{}}}
	for _, seg := range strings.Split(path, ".") {
		flat := strings.HasSuffix(seg, "[]")
		name := strings.TrimSuffix(seg, "[]")
		next := []item{}
		for _, it := range cur {
			v := it.value
			if name != "" {
				v = meta.AsMap(it.value)[name]
			}
			bind := func(x any) map[string]any {
				if name == "" {
					return it.scope
				}
				return with(it.scope, name, x)
			}
			if flat {
				for _, x := range meta.AsList(v) {
					next = append(next, item{value: x, scope: bind(x)})
				}
			} else if v != nil {
				next = append(next, item{value: v, scope: bind(v)})
			}
		}
		cur = next
	}
	return cur
}

func with(m map[string]any, k string, v any) map[string]any {
	out := make(map[string]any, len(m)+1)
	for a, b := range m {
		out[a] = b
	}
	out[k] = v
	return out
}

// emit evaluates each emit expression (CEL) over the body's fields, the for_each scope and item.
func emit(spec map[string]any, body any, it item, extra map[string]any) map[string]any {
	vars := map[string]any{"body": body}
	for k, v := range extra {
		vars[k] = v
	}
	for k, v := range meta.AsMap(body) {
		vars[k] = v
	}
	for k, v := range it.scope {
		vars[k] = v
	}
	vars["item"] = it.value
	out := map[string]any{}
	if len(spec) == 0 {
		if m := meta.AsMap(it.value); m != nil {
			return m
		}
		return map[string]any{"item": it.value}
	}
	for k, x := range spec {
		src, ok := x.(string)
		if !ok {
			continue
		}
		if v, err := cel.Eval(src, varsEnv(vars)); err == nil {
			out[k] = cel.Unwrap(v)
		} else {
			out[k] = nil
		}
	}
	return out
}

func eventKey(org, connector, trigger string, ev map[string]any) string {
	b, _ := json.Marshal(ev) // map keys are sorted
	sum := sha256.Sum256([]byte(org + "|" + connector + "|" + trigger + "|" + string(b)))
	return hex.EncodeToString(sum[:16])
}

// record remembers an event key and queues each listening flow in one transaction: false when the key was seen
// before (a vendor retry or a replay). A flow that cannot be queued rolls the key back, so the vendor's retry (or
// the next poll) brings the event again instead of it being taken for a duplicate forever.
func (rt *Runtime) record(ctx context.Context, org, connector, trigger, key string, ev map[string]any, flows []string) (bool, error) {
	env := rt.EnvironmentName(ctx, org, connector) // read before the transaction holds a connection
	tx, err := rt.DB.Begin(ctx)
	if err != nil {
		rt.logf("connectors: dedupe: %v", err)
		return false, errors.New("could not record the event")
	}
	defer tx.Rollback(ctx)
	res, err := tx.Query(ctx, `insert into rk_hook_events (org_id, connector, trigger, key) values ($1, $2, $3, $4)
		on conflict do nothing returning key`, org, connector, trigger, key)
	if err != nil {
		rt.logf("connectors: dedupe: hook events: %v", err)
		return false, errors.New("could not record the event")
	}
	if len(res.Rows) != 1 {
		return false, nil
	}
	data := map[string]any{"trigger": trigger, "event": ev}
	if env != "" { // contract 0079 §2
		data["environment"] = env
	}
	if err := store.Audit(ctx, tx, org, "connector:"+connector, "connector.event", "connector/"+connector, trigger, data); err != nil {
		rt.logf("connectors: audit: %v", err)
		return false, errors.New("could not record the event")
	}
	for _, f := range flows {
		if rt.StartFlow == nil {
			continue
		}
		if err := rt.StartFlow(ctx, tx, org, f, ev, "hook:"+key+":"+f); err != nil {
			rt.logf("connectors: start flow %s: %v", f, err)
			return false, errors.New("could not start the flow")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		rt.logf("connectors: dedupe: commit: %v", err)
		return false, errors.New("could not record the event")
	}
	if rand.IntN(200) == 0 { // now and then, forget events older than 30 days
		rt.DB.Exec(ctx, "delete from rk_hook_events where at < now() - interval '30 days'")
	}
	return true, nil
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}
