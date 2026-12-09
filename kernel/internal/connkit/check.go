package connkit

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/rangka-os/rangka-os/kernel/internal/connectors"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/secrets"
)

// TestOptions are the choices of `rangka connector test`.
type TestOptions struct {
	Fixture string // only this fixture file (its base name); validation, references and requests still run
	// Auth replaces the placeholder of auth fields when requests are rendered (--auth name=value)
	Auth map[string]string
}

// Result is what `rangka connector test` found in one folder.
type Result struct {
	Name     string    `json:"name"`
	Dir      string    `json:"dir"`
	Checks   int       `json:"checks"`
	Failures []string  `json:"failures"`
	Warnings []string  `json:"warnings"`
	Requests []Request `json:"requests"`
	// Fixtures are what each fixture evaluated to, in file order
	Fixtures []Fixture `json:"fixtures"`
}

// Fixture is one fixture file evaluated for a trigger or an action.
type Fixture struct {
	File   string        `json:"file"`
	Unit   string        `json:"unit"` // trigger <name> or action <name>
	Events []EventResult `json:"events"`
}

// EventResult is one event (or an action's output): its values, and the error of each expression that failed.
type EventResult struct {
	Values map[string]any    `json:"values"`
	Errors map[string]string `json:"errors,omitempty"`
}

func (r *Result) record(file, unit string, values map[string]any, errs map[string]error) {
	ev := EventResult{Values: values}
	if len(errs) > 0 {
		ev.Errors = map[string]string{}
		for k, e := range errs {
			ev.Errors[k] = e.Error()
		}
	}
	if n := len(r.Fixtures); n > 0 && r.Fixtures[n-1].File == file && r.Fixtures[n-1].Unit == unit {
		r.Fixtures[n-1].Events = append(r.Fixtures[n-1].Events, ev)
		return
	}
	r.Fixtures = append(r.Fixtures, Fixture{File: file, Unit: unit, Events: []EventResult{ev}})
}

// Request is an action's request as the kernel would send it, with placeholder keys and inputs, secrets masked.
type Request struct {
	Action  string            `json:"action"`
	Method  string            `json:"method,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`
	Error   string            `json:"error,omitempty"`
}

// OK reports whether nothing failed.
func (r *Result) OK() bool { return len(r.Failures) == 0 }

func (r *Result) fail(format string, a ...any) {
	r.Failures = append(r.Failures, fmt.Sprintf(format, a...))
}
func (r *Result) warn(format string, a ...any) {
	r.Warnings = append(r.Warnings, fmt.Sprintf(format, a...))
}

// Test checks one connector folder (contract 0089 §3). An error means the folder could not be read at all.
func Test(dir string, o TestOptions) (*Result, error) {
	l, err := Load(dir)
	if err != nil {
		return nil, err
	}
	res := &Result{Name: l.Name, Dir: l.Dir, Failures: []string{}, Warnings: []string{}, Requests: []Request{}, Fixtures: []Fixture{}}
	for _, it := range l.Problems {
		msg := fmt.Sprintf("%s:%s %s %s: %s", it.File, it.Pos, it.Code, it.Where, it.Message)
		if it.Level == "error" {
			res.Checks++
			res.fail("validate: %s", msg)
		} else {
			res.warn("validate: %s", msg)
		}
	}
	if l.Data == nil {
		res.fail("connector.rk does not load; fix the validator's errors first")
		return res, nil
	}
	if n := meta.Str(l.Data, "name"); n != l.Name {
		res.fail("connector.rk: name %q is not the folder name %q (the kernel names a connector by its folder)", n, l.Name)
	}
	checkReferences(l.Data, res)
	if err := checkFixtures(l, o, res); err != nil {
		return nil, err
	}
	renderRequests(l, o.Auth, res)
	return res, nil
}

var refRe = map[string]*regexp.Regexp{
	"input":    regexp.MustCompile(`input\.([a-z_][a-z0-9_]*)`),
	"auth":     regexp.MustCompile(`auth\.([a-z_][a-z0-9_]*)`),
	"settings": regexp.MustCompile(`settings\.([a-z_][a-z0-9_]*)`),
}

func names(list any) map[string]bool {
	out := map[string]bool{}
	for _, x := range meta.AsList(list) {
		if n := meta.Str(meta.AsMap(x), "name"); n != "" {
			out[n] = true
		}
	}
	return out
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// checkReferences: every input.x, auth.x and settings.x a request, an idempotency key or an input default reads is
// declared, and so is every auth.x of mail: and of a trigger's verify (the validator does not check these).
func checkReferences(c map[string]any, res *Result) {
	auth := names(meta.AsMap(c["auth"])["fields"])
	settings := names(c["settings"])
	for _, x := range meta.AsList(c["actions"]) {
		a := meta.AsMap(x)
		inputs := names(a["input"])
		var defaults []any
		for _, f := range meta.AsList(a["input"]) {
			defaults = append(defaults, meta.AsMap(f)["default"])
		}
		text := jsonText(a["request"]) + " " + jsonText(a["idempotency"]) + " " + jsonText(defaults)
		for _, kind := range []string{"input", "auth", "settings"} {
			have := map[string]map[string]bool{"input": inputs, "auth": auth, "settings": settings}[kind]
			seen := map[string]bool{}
			var missing []string
			for _, m := range refRe[kind].FindAllStringSubmatch(text, -1) {
				if !have[m[1]] && !seen[m[1]] {
					seen[m[1]] = true
					missing = append(missing, m[1])
				}
			}
			sort.Strings(missing)
			for _, x := range missing {
				res.Checks++
				res.fail("action %s: %s.%s is not declared", meta.Str(a, "name"), kind, x)
			}
		}
	}
	seen := map[string]bool{}
	for _, m := range refRe["auth"].FindAllStringSubmatch(jsonText(c["mail"]), -1) {
		if !auth[m[1]] && !seen[m[1]] {
			seen[m[1]] = true
			res.Checks++
			res.fail("mail: auth.%s is not declared", m[1])
		}
	}
	for _, x := range meta.AsList(c["triggers"]) {
		t := meta.AsMap(x)
		seen := map[string]bool{}
		for _, m := range refRe["auth"].FindAllStringSubmatch(jsonText(t["verify"]), -1) {
			if !auth[m[1]] && !seen[m[1]] {
				seen[m[1]] = true
				res.Checks++
				res.fail("trigger %s: verify reads auth.%s, not declared", meta.Str(t, "name"), m[1])
			}
		}
	}
}

// unit is a trigger or an action a fixture belongs to.
type unit struct {
	kind string // trigger | action
	name string
	def  map[string]any
}

// owners finds what a fixture file belongs to: a trigger or an action of exactly that name, else the trigger or action
// whose name is the longest prefix before _<case> (get_status_pending.json is a case of get_status).
func owners(stem string, triggers, actions []unit) []unit {
	all := append(append([]unit{}, triggers...), actions...)
	var out []unit
	for _, u := range all {
		if u.name == stem {
			out = append(out, u)
		}
	}
	if len(out) > 0 {
		return out
	}
	best := 0
	for _, u := range all {
		if strings.HasPrefix(stem, u.name+"_") && len(u.name) >= best {
			if len(u.name) > best {
				out, best = nil, len(u.name)
			}
			out = append(out, u)
		}
	}
	return out
}

func readJSON(path string) (any, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("more than one JSON value")
	}
	return v, nil
}

func checkFixtures(l *Loaded, o TestOptions, res *Result) error {
	c := l.Data
	fx := filepath.Join(l.Dir, "fixtures")
	var triggers, actions []unit
	for _, x := range meta.AsList(c["triggers"]) {
		t := meta.AsMap(x)
		triggers = append(triggers, unit{"trigger", meta.Str(t, "name"), t})
	}
	for _, x := range meta.AsList(c["actions"]) {
		a := meta.AsMap(x)
		actions = append(actions, unit{"action", meta.Str(a, "name"), a})
	}
	ents, err := os.ReadDir(fx)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var files []string
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") && e.Name() != "expect.json" {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)
	expect := map[string]any{}
	if v, err := readJSON(filepath.Join(fx, "expect.json")); err == nil {
		m, ok := v.(map[string]any)
		if !ok {
			res.fail("expect.json: an object of fixture file names")
		}
		expect = m
	} else if !errors.Is(err, os.ErrNotExist) {
		res.fail("expect.json: %v", err)
	}
	for _, k := range sortedKeys(expect) {
		if o.Fixture != "" && k != o.Fixture {
			continue
		}
		if _, err := os.Stat(filepath.Join(fx, k)); err != nil || k == "expect.json" || strings.ContainsAny(k, `/\`) {
			res.Checks++
			res.fail("expect.json: %s names no fixture file (keys are file names, e.g. %s.json)", k, strings.TrimSuffix(k, ".json"))
		}
	}
	byUnit := map[string][]string{}
	for _, f := range files {
		us := owners(strings.TrimSuffix(f, ".json"), triggers, actions)
		if len(us) == 0 {
			res.warn("fixtures/%s belongs to no trigger or action (name it <trigger>.json, <trigger>_<case>.json or <action>.json)", f)
		}
		for _, u := range us {
			byUnit[u.kind+" "+u.name] = append(byUnit[u.kind+" "+u.name], f)
		}
	}
	outputs := map[string]map[string]bool{}
	for _, a := range actions {
		outputs[a.name] = map[string]bool{}
		for k := range meta.AsMap(a.def["output"]) {
			outputs[a.name][k] = true
		}
	}
	keep := func(fs []string) []string {
		if o.Fixture == "" {
			return fs
		}
		for _, f := range fs {
			if f == o.Fixture {
				return []string{f}
			}
		}
		return nil
	}
	if o.Fixture != "" {
		if _, err := os.Stat(filepath.Join(fx, o.Fixture)); err != nil {
			return fmt.Errorf("--fixture %s: not in %s", o.Fixture, fx)
		}
	}
	for _, t := range triggers {
		all := byUnit["trigger "+t.name]
		if len(all) == 0 && o.Fixture == "" {
			res.Checks++
			res.fail("trigger %s: no fixture", t.name)
		}
		cf := meta.Str(meta.AsMap(t.def["confirm"]), "action")
		if cf != "" && outputs[cf] == nil {
			res.Checks++
			res.fail("trigger %s: confirm action %s is not declared", t.name, cf)
		}
		for _, f := range keep(all) {
			doc, err := readJSON(filepath.Join(fx, f))
			if err != nil {
				res.Checks++
				res.fail("%s: %v", f, err)
				continue
			}
			checkTrigger(t, cf, outputs[cf], f, doc, expect[f], res)
		}
	}
	for _, a := range actions {
		all := byUnit["action "+a.name]
		if len(meta.AsMap(a.def["output"])) > 0 && len(all) == 0 && o.Fixture == "" {
			res.Checks++
			res.fail("action %s: no fixture", a.name)
		}
		for _, f := range keep(all) {
			doc, err := readJSON(filepath.Join(fx, f))
			if err != nil {
				res.Checks++
				res.fail("%s: %v", f, err)
				continue
			}
			if meta.Str(a.def, "mail") == "fetch" {
				checkMailFetch(c, a.name, f, doc, res)
			}
			if len(meta.AsMap(a.def["output"])) > 0 {
				checkAction(a, f, doc, expect[f], res)
			} else if pin, _ := expect[f].(map[string]any); len(pin) > 0 {
				res.Checks++
				res.fail("%s: expect.json pins values, but action %s has no output:", f, a.name)
			}
		}
	}
	return nil
}

func checkTrigger(t unit, confirmAction string, confirmOutputs map[string]bool, file string, doc, want any, res *Result) {
	body := doc
	var extra map[string]any
	if confirmAction != "" {
		res.Checks++
		m := meta.AsMap(doc)
		got, ok := m["confirmed"].(map[string]any)
		if !ok {
			res.fail("%s: a confirmed trigger's fixture needs `confirmed` (%s's output)", file, confirmAction)
		} else {
			if !sameKeys(got, confirmOutputs) {
				res.fail("%s: confirmed keys %s are not %s's outputs %s", file, jsonText(sortedKeys(got)), confirmAction, jsonText(sortedKeys(confirmOutputs)))
			}
			// the kernel binds the confirm action's output next to the body, not inside it
			rest := make(map[string]any, len(m))
			for k, v := range m {
				if k != "confirmed" {
					rest[k] = v
				}
			}
			body = rest
			extra = map[string]any{"confirmed": got}
		}
	}
	spec := meta.AsMap(t.def["emit"])
	var events []connectors.Event
	m := meta.AsMap(body)
	if meta.Str(t.def, "for_each") != "" && m != nil && hasKey(m, "item") {
		// one event as for_each binds it: item, and the scope names next to it
		v, errs := connectors.EmitChecked(spec, body, m["item"], nil, extra)
		events = []connectors.Event{{Values: v, Errs: errs}}
	} else if as := meta.Str(meta.AsMap(t.def["each"]), "as"); as != "" && meta.Str(t.def, "for_each") == "" && m != nil &&
		hasKey(m, "item") && hasKey(m, as) && len(m) == 2 {
		// a per-item poll without for_each, written as its bindings: the answer is the body and the item, the each:
		// item is bound next to it under its name
		x := map[string]any{as: m[as]}
		for k, v := range extra {
			x[k] = v
		}
		v, errs := connectors.EmitChecked(spec, m["item"], m["item"], nil, x)
		events = []connectors.Event{{Values: v, Errs: errs}}
	} else {
		events = connectors.Events(t.def, body, extra)
	}
	for _, ev := range events {
		res.record(file, "trigger "+t.name, ev.Values, ev.Errs)
	}
	switch w := want.(type) {
	case nil:
		for i, ev := range events {
			compare(spec, label(file, i, len(events)), "trigger "+t.name, ev.Values, ev.Errs, nil, res)
		}
		if len(events) == 0 {
			res.warn("%s: trigger %s emits no event from this fixture", file, t.name)
		}
	case []any:
		res.Checks++
		if len(w) != len(events) {
			res.fail("%s: %d events, expect.json pins %d", file, len(events), len(w))
		}
		for i, ev := range events {
			var pin map[string]any
			if i < len(w) {
				pin, _ = w[i].(map[string]any)
			}
			compare(spec, label(file, i, len(events)), "trigger "+t.name, ev.Values, ev.Errs, pin, res)
		}
	case map[string]any:
		if len(events) != 1 {
			res.Checks++
			res.fail("%s: %d events from this fixture; pin a list in expect.json, one object per event", file, len(events))
			return
		}
		compare(spec, file, "trigger "+t.name, events[0].Values, events[0].Errs, w, res)
	default:
		res.Checks++
		res.fail("expect.json: %s is not an object", file)
	}
}

func label(file string, i, n int) string {
	if n <= 1 {
		return file
	}
	return fmt.Sprintf("%s[%d]", file, i)
}

func checkAction(a unit, file string, doc, want any, res *Result) {
	parsed := doc
	var httpMeta map[string]any
	if m := meta.AsMap(doc); m != nil && hasKey(m, "http") {
		// an envelope (contract 0087 §2): the answer and its status, headers and links
		res.Checks++
		h, ok := m["http"].(map[string]any)
		if !ok || !validHTTP(h) {
			res.fail("%s: `http` needs status (2xx), headers (lower-case names, text values, no set-cookie) and links (rel to URL)", file)
		}
		httpMeta = h
		if httpMeta == nil {
			httpMeta = map[string]any{}
		}
		r, ok := m["response"]
		if !ok {
			res.fail("%s: a fixture with `http` is an envelope: put the answer under `response`", file)
		}
		parsed = r
	}
	out, errs := connectors.MapOutputChecked(a.def, parsed, httpMeta)
	res.record(file, "action "+a.name, out, errs)
	pin, isMap := want.(map[string]any)
	if want != nil && !isMap {
		res.Checks++
		res.fail("expect.json: %s is not an object", file)
	}
	compare(meta.AsMap(a.def["output"]), file, "action "+a.name, out, errs, pin, res)
}

func validHTTP(h map[string]any) bool {
	st, ok := h["status"].(float64)
	if !ok || st != float64(int64(st)) || st < 200 || st > 299 {
		return false
	}
	if v, ok := h["headers"]; ok {
		hd, ok := v.(map[string]any)
		if !ok {
			return false
		}
		for k, x := range hd {
			if _, ok := x.(string); !ok || k != strings.ToLower(k) || k == "set-cookie" {
				return false
			}
		}
	}
	if v, ok := h["links"]; ok {
		if _, ok := v.(map[string]any); !ok {
			return false
		}
	}
	return true
}

// compare checks one event or output against its pins: each expression evaluates (or, absent, is pinned to null),
// each pinned name is produced with that value.
func compare(spec map[string]any, file, what string, got map[string]any, errs map[string]error, pin map[string]any, res *Result) {
	for _, k := range sortedKeys(spec) {
		res.Checks++
		err := errs[k]
		if err == nil {
			continue
		}
		p, pinned := pin[k]
		if pinned && p == nil && absent(err) {
			continue // the kernel emits null; the fixture says the field may be left out
		}
		res.fail("%s: %s = %s: %v", file, k, exprText(spec[k]), err)
	}
	for _, k := range sortedKeys(pin) {
		res.Checks++
		if len(spec) > 0 {
			if _, ok := spec[k]; !ok {
				res.fail("%s: expect.json names %s, which %s does not emit", file, k, what)
				continue
			}
		} else if _, ok := got[k]; !ok {
			res.fail("%s: expect.json names %s, which %s does not emit", file, k, what)
			continue
		}
		if errs[k] != nil {
			continue // reported above, or an absent field pinned to null
		}
		if !sameJSON(got[k], pin[k]) {
			res.fail("%s: %s = %s, want %s", file, k, jsonText(got[k]), jsonText(pin[k]))
		}
	}
}

func exprText(x any) string {
	if s, ok := x.(string); ok {
		return s
	}
	return jsonText(x)
}

// absent reports whether an evaluation failed only because a field is not in the payload.
func absent(err error) bool {
	m := err.Error()
	return strings.HasPrefix(m, "no such key") || strings.HasPrefix(m, "undeclared reference") ||
		(strings.HasPrefix(m, "cannot read '") && strings.Contains(m, "' of null"))
}

func sameJSON(a, b any) bool {
	return reflect.DeepEqual(normal(a), normal(b))
}

func normal(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%#v", v)
	}
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

func sameKeys(m map[string]any, want map[string]bool) bool {
	if len(m) != len(want) {
		return false
	}
	for k := range m {
		if !want[k] {
			return false
		}
	}
	return true
}

func hasKey(m map[string]any, k string) bool {
	_, ok := m[k]
	return ok
}

// checkMailFetch: the answer of a mail fetch action (contract 0068) holds messages and a cursor, and each message has
// every field its poll trigger emits from item.
func checkMailFetch(c map[string]any, action, file string, doc any, res *Result) {
	res.Checks++
	m := meta.AsMap(doc)
	msgs, ok := m["messages"].([]any)
	if _, isText := m["cursor"].(string); !ok || !isText {
		res.fail("%s: a fetch answer has messages (a list) and cursor (a text)", file)
		return
	}
	pathRe := regexp.MustCompile(`^item(\.[a-z_][a-z0-9_]*)+$`)
	for _, x := range meta.AsList(c["triggers"]) {
		t := meta.AsMap(x)
		if meta.Str(t, "action") != action {
			continue
		}
		emit := meta.AsMap(t["emit"])
		for i, msg := range msgs {
			for _, k := range sortedKeys(emit) {
				src, _ := emit[k].(string)
				if !pathRe.MatchString(src) {
					continue
				}
				res.Checks++
				cur, found := msg, true
				for _, p := range strings.Split(src, ".")[1:] {
					mm, ok := cur.(map[string]any)
					if !ok || !hasKey(mm, p) {
						found = false
						break
					}
					cur = mm[p]
				}
				if !found {
					res.fail("%s: messages[%d] has no %s (emit %s)", file, i, strings.TrimPrefix(src, "item."), k)
				}
			}
		}
	}
}

// renderRequests renders each action as the kernel would send it, with placeholder keys and inputs (§3.5).
func renderRequests(l *Loaded, override map[string]string, res *Result) {
	c := l.Data
	fields := map[string]any{}
	hostVals := hostPlaceholders(c)
	mailVals := mailPlaceholders(c)
	for _, x := range meta.AsList(meta.AsMap(c["auth"])["fields"]) {
		f := meta.AsMap(x)
		n := meta.Str(f, "name")
		if n == "" {
			continue
		}
		secret := f["secret"] == true
		switch {
		case override[n] != "":
			fields[n] = override[n]
		case secret && rsaKeyFields(c)[n]:
			// an RSA signing key gets a throwaway PEM key, so a request signed with rsa-sha256 renders (contract 0089
			// with 0077 §2); the signature it shows is not the vendor's
			pk, err := throwawayRSAKey()
			if err != nil {
				res.fail("auth %s: no throwaway RSA key: %v", n, err)
				continue
			}
			fields[n] = pk
		case secret:
			fields[n] = placeholderAuth(n, true)
		case hostVals[n] != "":
			fields[n] = hostVals[n]
		case mailVals[n] != "":
			fields[n] = mailVals[n]
		case f["required"] == false:
			// an optional field stays unset: the request shows what an owner who left it empty sends
		default:
			fields[n] = placeholderAuthTyped(n, meta.Str(f, "type"))
		}
	}
	if meta.Str(meta.AsMap(c["auth"]), "type") == "oauth2" && fields["access_token"] == nil {
		fields["access_token"] = placeholderAuth("access_token", true)
	}
	for _, k := range sortedKeys(override) {
		if _, ok := fields[k]; !ok {
			res.warn("--auth %s: the connector declares no such auth field", k)
		}
	}
	reg := l.Reg
	if reg.Site == nil {
		reg.Site = &meta.Site{System: map[string]any{}}
	}
	if reg.Site.System == nil {
		reg.Site.System = map[string]any{}
	}
	// the env driver reads a connector_auth value that is not a ${VAR} reference as it is: nothing from the
	// environment is read
	reg.Site.System["connector_auth"] = map[string]any{l.Name: fields}
	get := func() *meta.Registry { return reg }
	rv := &connectors.Resolver{Reg: get, Secrets: &secrets.Service{
		Platform: secrets.Platform{Driver: "env"},
		Reg:      get,
		Getenv:   func(string) (string, bool) { return "", false },
	}}
	for _, x := range meta.AsList(c["actions"]) {
		a := meta.AsMap(x)
		name := meta.Str(a, "name")
		input := map[string]any{}
		for _, y := range meta.AsList(a["input"]) {
			f := meta.AsMap(y)
			if _, hasDefault := f["default"]; hasDefault {
				continue
			}
			n := meta.Str(f, "name")
			input[n] = placeholderInput(n, meta.Str(f, "type"))
		}
		res.Checks++
		r, err := rv.Render(context.Background(), "org", l.Name, name, input)
		if err != nil && accountHostPending(c, a, err) {
			// temporary until contract 0082 (account hosts) merges: the connector already says it needs it
			res.warn("action %s: the request does not render until the kernel has account hosts (experimental.hosts_needed, contract 0082): %v", name, err)
			res.Requests = append(res.Requests, Request{Action: name, Error: err.Error()})
			continue
		}
		if err != nil {
			res.fail("action %s: the request does not render: %v", name, err)
			res.Requests = append(res.Requests, Request{Action: name, Error: err.Error()})
			continue
		}
		m := r.Masked()
		req := Request{Action: name, Method: m.Method, URL: m.URL, Headers: map[string]string{}}
		for k, v := range m.Headers {
			req.Headers[k] = v
		}
		if m.Method != "MAIL" {
			// Call adds these to every request: the body's Content-Type (contract 0083 §6), and Accept unless the action
			// asks for another answer type
			if m.HasBody() {
				req.Headers["Content-Type"] = m.ContentType
			}
			if !hasHeader(req.Headers, "Accept") {
				req.Headers["Accept"] = "application/json"
			}
		}
		if m.BodyBytes != nil {
			req.Body = string(m.BodyBytes)
		}
		res.Requests = append(res.Requests, req)
	}
}

// accountHostPending reports a secret_host_refused for an action whose URL host comes from an auth field, in a
// connector that lists experimental.hosts_needed: a known kernel gap (contract 0082), not a mistake in the file.
func accountHostPending(c, a map[string]any, err error) bool {
	if !errors.Is(err, connectors.ErrHostRefused) || meta.AsMap(c["experimental"])["hosts_needed"] == nil {
		return false
	}
	u := meta.Str(meta.AsMap(a["request"]), "url")
	_, rest, ok := strings.Cut(u, "://")
	if !ok {
		return false
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	return strings.Contains(rest, "{auth.")
}

// hostPlaceholders picks a value for an auth field that names the host of an action URL ({auth.api_host},
// {auth.store}.vendor.com), so that the host is one of hosts: as when an owner fills it in. A field with no
// matching declared host keeps its placeholder, and the kernel refuses the secret (as it would).
func hostPlaceholders(c map[string]any) map[string]string {
	var declared []string
	for _, h := range meta.AsList(c["hosts"]) {
		if s, ok := h.(string); ok && !strings.ContainsAny(s, "*{") {
			declared = append(declared, strings.ToLower(s))
		}
	}
	out := map[string]string{}
	field := regexp.MustCompile(`^\{auth\.([a-z_][a-z0-9_]*)\}(.*)$`)
	for _, x := range meta.AsList(c["actions"]) {
		u := meta.Str(meta.AsMap(meta.AsMap(x)["request"]), "url")
		_, rest, ok := strings.Cut(u, "://")
		if !ok {
			continue
		}
		authority := rest
		if i := strings.IndexAny(rest, "/?#"); i >= 0 {
			authority = rest[:i]
		}
		m := field.FindStringSubmatch(authority)
		if m == nil || out[m[1]] != "" {
			continue
		}
		suffix := strings.ToLower(m[2])
		for _, h := range declared {
			if suffix == "" {
				out[m[1]] = h
				break
			}
			if strings.HasSuffix(h, suffix) && len(h) > len(suffix) && strings.ContainsAny(suffix[:1], ".-") {
				out[m[1]] = strings.TrimSuffix(h, suffix)
				break
			}
		}
	}
	return out
}

// mailPlaceholders gives the auth fields a mail: block reads (contract 0068) values of the right shape: a server name,
// a port, true/false and a protocol.
func mailPlaceholders(c map[string]any) map[string]string {
	out := map[string]string{}
	field := regexp.MustCompile(`^\{auth\.([a-z_][a-z0-9_]*)\}$`)
	shape := map[string]string{"host": "mail.example.com", "port": "993", "tls": "tls", "mark_seen": "false", "protocol": "imap"}
	var walk func(k string, v any)
	walk = func(k string, v any) {
		switch t := v.(type) {
		case map[string]any:
			for kk, vv := range t {
				walk(kk, vv)
			}
		case string:
			if m := field.FindStringSubmatch(t); m != nil && shape[k] != "" {
				out[m[1]] = shape[k]
			}
		}
	}
	walk("", c["mail"])
	return out
}

// rsaKeyFields are the auth fields an rsa-sha256 auth.sign or token_sign signs with (contract 0077 §2).
func rsaKeyFields(c map[string]any) map[string]bool {
	out := map[string]bool{}
	auth := meta.AsMap(c["auth"])
	for _, k := range []string{"sign", "token_sign"} {
		sg := meta.AsMap(auth[k])
		if strings.EqualFold(meta.Str(sg, "alg"), "rsa-sha256") {
			if f := strings.TrimPrefix(strings.TrimSpace(meta.Str(sg, "key")), "auth."); f != "" {
				out[f] = true
			}
		}
	}
	return out
}

var (
	rsaOnce sync.Once
	rsaPEM  string
	rsaErr  error
)

// throwawayRSAKey is one PKCS#8 PEM key per run, made here and never stored.
func throwawayRSAKey() (string, error) {
	rsaOnce.Do(func() {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			rsaErr = err
			return
		}
		der, err := x509.MarshalPKCS8PrivateKey(k)
		if err != nil {
			rsaErr = err
			return
		}
		rsaPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	})
	return rsaPEM, rsaErr
}

func hasHeader(h map[string]string, name string) bool {
	for k := range h {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

func placeholderAuth(field string, secret bool) string {
	if secret {
		return "rk-placeholder-" + field + "-0123456789"
	}
	return "auth." + field
}

// placeholderAuthTyped is the text an auth field that is not secret gets: auth values are texts.
func placeholderAuthTyped(field, typ string) string {
	switch v := placeholderInput(field, typ).(type) {
	case bool, int64:
		return fmt.Sprint(v)
	}
	return placeholderAuth(field, false)
}

func placeholderInput(name, typ string) any {
	switch typ {
	case "int", "number", "float", "currency", "money", "decimal":
		return int64(1)
	case "check", "bool":
		return true
	case "datetime":
		return "2026-01-01T00:00:00Z"
	case "date":
		return "2026-01-01"
	case "json":
		return map[string]any{}
	}
	return "input." + name
}
