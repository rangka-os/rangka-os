package connectors

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Handshakes (contract 0086 §6): a subscription check with its own answer.
//
//	handshake:
//	  method: POST                         # GET (default) | POST
//	  when: "has(query.validationToken)"   # CEL over query, headers, empty, auth.<field>; body with signed: true
//	  signed: false                        # true: the request is verified first (Slack url_verification)
//	  respond:
//	    status: 200
//	    content_type: text/plain           # text/plain (default) | application/json
//	    body: '{query.validationToken}'
//	    headers: {Cache-Control: no-store}
//
// A handshake never answers a secret: respond takes {query.<name>}, {header.<Name>} and, signed, {body.<path>}.

const maxHandshakeBody = 4 << 10

var respondPlaceholder = regexp.MustCompile(`\{(query|header|body)\.([^{}]+)\}`)

// handshakeMethod is the method a handshake answers.
func handshakeMethod(hs map[string]any) string {
	return strings.ToUpper(orDefault(meta.Str(hs, "method"), "GET"))
}

// handshake evaluates a handshake for a request of its method. matched is false when when: is false (or cannot be
// evaluated); needsAuth is true when an auth field it names is unset.
func (rt *Runtime) handshake(ctx context.Context, org, connector string, hs map[string]any, h *hookReq, body any) (res HookResult, matched, needsAuth bool) {
	expr := meta.Str(hs, "when")
	if expr == "" {
		return HookResult{}, false, false
	}
	base := map[string]any{"query": h.queryMap(), "headers": h.headerMap(), "empty": len(h.raw) == 0}
	if hs["signed"] == true {
		base["body"] = body
	}
	combos := []map[string]any{{}}
	for _, f := range placeholderAuth(expr) {
		vals, err := rt.authAccepted(ctx, org, connector, f)
		if err != nil || len(vals) == 0 {
			return HookResult{}, false, true
		}
		next := []map[string]any{}
		for _, c := range combos {
			for _, v := range vals {
				m := map[string]any{f: v}
				for k, x := range c {
					m[k] = x
				}
				next = append(next, m)
			}
		}
		combos = next
	}
	for _, a := range combos {
		vars := map[string]any{"auth": a}
		for k, v := range base {
			vars[k] = v
		}
		if ok, err := cel.Eval(expr, varsEnv(vars)); err == nil && cel.Unwrap(ok) == true {
			return respond(meta.AsMap(hs["respond"]), h), true, false
		}
	}
	return HookResult{}, false, false
}

// RespondHeaderAllowed reports whether a handshake may set a response header: a custom X- header, but none that
// changes how a browser treats the answer (contract 0086 §6). The validators apply the same rule.
func RespondHeaderAllowed(name string) bool {
	if !respondHeaderName.MatchString(name) {
		return false
	}
	n := strings.ToLower(name)
	for _, d := range []string{"x-frame-options", "x-xss-protection", "x-content-type-options", "x-permitted-cross-domain-policies", "x-dns-prefetch-control", "x-download-options", "x-real-ip"} {
		if n == d {
			return false
		}
	}
	return !strings.HasPrefix(n, "x-forwarded-")
}

var respondHeaderName = regexp.MustCompile(`^[Xx]-[A-Za-z0-9-]+$`)

// respond fills a handshake's answer. Only text/plain and application/json answer, and only allowed headers are set,
// whatever the connector file says: the body echoes values the caller chose.
func respond(spec map[string]any, h *hookReq) HookResult {
	ct := orDefault(meta.Str(spec, "content_type"), "text/plain")
	if ct != "text/plain" && ct != "application/json" {
		return HookResult{Status: 500, Body: "handshake content type not allowed"}
	}
	for k := range meta.AsMap(spec["headers"]) {
		if !RespondHeaderAllowed(k) {
			return HookResult{Status: 500, Body: "handshake header not allowed"}
		}
	}
	isJSON := ct == "application/json"
	status := 200
	switch n := spec["status"].(type) {
	case int:
		status = n
	case int64:
		status = int(n)
	case float64:
		status = int(n)
	}
	if status < 200 || status > 299 {
		status = 200
	}
	bad := false
	fill := func(tpl string, jsonEscape bool) string {
		return respondPlaceholder.ReplaceAllStringFunc(tpl, func(s string) string {
			m := respondPlaceholder.FindStringSubmatch(s)
			var v string
			ok := false
			switch m[1] {
			case "query":
				vs := h.r.URL.Query()[m[2]]
				if len(vs) > 0 {
					v, ok = vs[0], vs[0] != ""
				}
			case "header":
				v = h.r.Header.Get(m[2])
				ok = v != ""
			case "body":
				var err error
				v, ok, err = h.bodyPath(m[2])
				ok = ok && err == nil && v != ""
			}
			if !ok || strings.IndexFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
				bad = true
				return ""
			}
			if jsonEscape {
				b, _ := json.Marshal(v)
				return string(b[1 : len(b)-1])
			}
			return v
		})
	}
	out := HookResult{Status: status, ContentType: ct, Body: fill(meta.Str(spec, "body"), isJSON)}
	for k, x := range meta.AsMap(spec["headers"]) {
		if out.Headers == nil {
			out.Headers = http.Header{}
		}
		s, _ := x.(string)
		out.Headers.Set(k, fill(s, false))
	}
	if bad || len(out.Body) > maxHandshakeBody {
		return HookResult{Status: 400, Body: "handshake value refused"}
	}
	return out
}
