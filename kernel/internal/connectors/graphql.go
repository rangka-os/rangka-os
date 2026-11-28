package connectors

import (
	"fmt"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// GraphQL (contract 0093 §4): request.graphql sends {query, variables, operationName} as JSON. The query is sent as
// written (braces are GraphQL, never placeholders); variables are rendered like a JSON body. A non-empty errors in
// the answer fails the call, retried only for the codes in retry.codes.

// graphqlSpec is an action's request.graphql, nil for any other action.
func graphqlSpec(a map[string]any) map[string]any {
	return meta.AsMap(meta.AsMap(a["request"])["graphql"])
}

// graphqlBody is the JSON body of a GraphQL request: the query as written, the variables rendered.
func graphqlBody(g map[string]any, render func(x any, inURL bool) any) map[string]any {
	body := map[string]any{"query": meta.Str(g, "query")}
	if v, ok := g["variables"]; ok {
		if r := render(v, false); r != nil {
			body["variables"] = r
		}
	}
	if op := meta.Str(g, "operation_name"); op != "" {
		body["operationName"] = op
	}
	return body
}

// graphqlCheck reads a 2xx GraphQL answer (contract 0093 §4): nil when it is kept, else the call's error.
func graphqlCheck(a map[string]any, parsed any, scrub *Scrubber) *CallError {
	g := graphqlSpec(a)
	obj := meta.AsMap(parsed)
	_, hasData := obj["data"]
	_, hasErrors := obj["errors"]
	if obj == nil || (!hasData && !hasErrors) {
		return &CallError{Code: "graphql_error", Message: "graphql_error: the answer is not a GraphQL response"}
	}
	errs := meta.AsList(obj["errors"])
	if len(errs) == 0 {
		return nil
	}
	if meta.Str(g, "partial") == "allow" && obj["data"] != nil {
		return nil
	}
	codes := retryCodes(a)
	retry := false
	for _, e := range errs {
		code := fmt.Sprint(meta.AsMap(meta.AsMap(e)["extensions"])["code"])
		for _, c := range codes {
			if code == c {
				retry = true
			}
		}
	}
	first := meta.AsMap(errs[0])
	msg := "graphql_error: " + meta.Str(first, "message")
	if msg == "graphql_error: " {
		msg += "an error without a message"
	}
	if c, ok := meta.AsMap(first["extensions"])["code"].(string); ok && c != "" {
		msg += " [" + c + "]"
	}
	if len(errs) > 1 {
		msg += fmt.Sprintf(" (+%d more)", len(errs)-1)
	}
	return &CallError{Code: "graphql_error", Retryable: retry, Message: cut(scrub.String(msg))}
}
