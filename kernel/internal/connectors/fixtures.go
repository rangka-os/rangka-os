package connectors

import (
	"errors"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// The bindings of output: and emit:, with each expression's error. The runtime (Call, webhooks, polls) and
// `rangka connector test` (contract 0089 §3) evaluate through these same functions, so a fixture passes exactly
// when the kernel would map or emit those values. The runtime drops the errors: a failed expression gives null.

// ErrNotExpression is the error of an output or emit value that is not a text: the kernel skips it, so the name
// never reaches a flow.
var ErrNotExpression = errors.New("not an expression (a YAML value that is not a text is skipped)")

// MapOutputChecked reads output: (name → CEL over the answer's fields and response, plus http when httpMeta is not nil,
// contract 0087 §2) and returns each output's evaluation error. Without output: the whole answer is kept.
func MapOutputChecked(a map[string]any, parsed any, httpMeta map[string]any) (map[string]any, map[string]error) {
	spec := meta.AsMap(a["output"])
	obj := meta.AsMap(parsed)
	if len(spec) == 0 {
		if obj != nil {
			return obj, nil
		}
		return map[string]any{"response": parsed}, nil
	}
	vars := map[string]any{"response": parsed}
	for k, v := range obj {
		vars[k] = v
	}
	if httpMeta != nil {
		vars["http"] = httpMeta
	}
	return evalMapping(spec, vars)
}

// EmitChecked evaluates each emit expression (CEL) over body, the body's fields, extra (confirmed, a poll's each:
// item), the for_each scope and item, and returns each name's evaluation error. Without emit: the item is the event.
func EmitChecked(spec map[string]any, body, itemValue any, scope, extra map[string]any) (map[string]any, map[string]error) {
	if len(spec) == 0 {
		if m := meta.AsMap(itemValue); m != nil {
			return m, nil
		}
		return map[string]any{"item": itemValue}, nil
	}
	vars := map[string]any{"body": body}
	for k, v := range meta.AsMap(body) {
		vars[k] = v
	}
	// the kernel's own variables (an each: item, confirmed, an MQTT topic, the request's headers) win over a body key
	// of the same name, so a sender cannot pose as them (contract 0094 §2.3)
	for k, v := range extra {
		vars[k] = v
	}
	for k, v := range scope {
		vars[k] = v
	}
	vars["item"] = itemValue
	return evalMapping(spec, vars)
}

// Event is one event a trigger emits from a body, with the errors of its expressions.
type Event struct {
	Values map[string]any
	Errs   map[string]error
}

// Events is what a webhook body or a poll answer becomes: the trigger's for_each walk, then emit for each item; a
// device read's data becomes one event (DeviceEmit).
func Events(t map[string]any, body any, extra map[string]any) []Event {
	if meta.Str(t, "via") == "device" { // one read, one event (contract 0138 §3)
		v, errs := DeviceEmit(t, meta.AsMap(body), extra)
		return []Event{{Values: v, Errs: errs}}
	}
	var out []Event
	for _, it := range forEach(body, meta.Str(t, "for_each")) {
		v, errs := EmitChecked(meta.AsMap(t["emit"]), body, it.value, it.scope, extra)
		out = append(out, Event{Values: v, Errs: errs})
	}
	return out
}

func evalMapping(spec, vars map[string]any) (map[string]any, map[string]error) {
	out := map[string]any{}
	errs := map[string]error{}
	env := varsEnv(vars)
	for k, x := range spec {
		src, ok := x.(string)
		if !ok {
			errs[k] = ErrNotExpression
			continue
		}
		if v, err := cel.Eval(src, env); err == nil {
			out[k] = cel.Unwrap(v)
		} else {
			out[k] = nil
			errs[k] = err
		}
	}
	return out, errs
}

// Masked is a copy of the request for display (`rangka connector test`): every secret value it carries, in each form
// the scrubber knows (plain, base64, URL-encoded, a Basic header the kernel built), is replaced by [redacted:<field>].
func (r *Rendered) Masked() *Rendered {
	out := *r
	out.URL = r.SafeURL()
	out.Headers = make(map[string]string, len(r.Headers))
	for k, v := range r.Headers {
		out.Headers[k] = r.scrub.String(v)
	}
	out.Body = r.scrub.Value(maskBodySecrets(r.Body, r.bodySecrets))
	if r.BodyBytes != nil {
		out.BodyBytes = []byte(r.scrub.String(string(maskBodyBytes(r.BodyBytes, r.ContentType, r.bodySecrets))))
	}
	return &out
}
