package connectors

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// Contract 0093 §4: the query is sent as written, variables rendered; errors fail the call.
func TestGraphQLBody(t *testing.T) {
	g := map[string]any{
		"query":          "query Q($id: ID!) {order(id: $id) {id}}",
		"variables":      map[string]any{"id": "{input.id}", "first": "{input.first}", "after": "{input.after}"},
		"operation_name": "Q",
	}
	vals := map[string]any{"input.id": "gid://shopify/Order/1", "input.first": float64(50)}
	render := func(x any, inURL bool) any { return template(x, inURL, lookupOf(vals)) }
	got := graphqlBody(g, render)
	want := map[string]any{"query": "query Q($id: ID!) {order(id: $id) {id}}", "operationName": "Q",
		"variables": map[string]any{"id": "gid://shopify/Order/1", "first": float64(50)}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v", got)
	}
	b, _ := json.Marshal(got)
	if strings.Contains(string(b), `"after"`) {
		t.Fatal("a placeholder without a value drops its variable")
	}
}

func TestGraphQLErrors(t *testing.T) {
	a := map[string]any{"request": map[string]any{"graphql": map[string]any{"query": "{shop {name}}"}}}
	parse := func(s string) any {
		var v any
		json.Unmarshal([]byte(s), &v)
		return v
	}
	if e := graphqlCheck(a, parse(`{"data": {"shop": {"name": "x"}}}`), nil); e != nil {
		t.Fatalf("clean answer: %v", e)
	}
	throttled := `{"data": null, "errors": [{"message": "Throttled", "extensions": {"code": "THROTTLED"}}, {"message": "two"}]}`
	e := graphqlCheck(a, parse(throttled), nil)
	if e == nil || e.Code != "graphql_error" || e.Retryable || e.Message != "graphql_error: Throttled [THROTTLED] (+1 more)" {
		t.Fatalf("errors without retry.codes: %#v", e)
	}
	a["retry"] = map[string]any{"codes": []any{"THROTTLED"}}
	if e = graphqlCheck(a, parse(throttled), nil); e == nil || !e.Retryable {
		t.Fatalf("THROTTLED in retry.codes must be retried: %#v", e)
	}
	partial := `{"data": {"shop": null}, "errors": [{"message": "field failed"}]}`
	if e = graphqlCheck(a, parse(partial), nil); e == nil {
		t.Fatal("partial data fails by default")
	}
	a["request"].(map[string]any)["graphql"].(map[string]any)["partial"] = "allow"
	if e = graphqlCheck(a, parse(partial), nil); e != nil {
		t.Fatalf("partial: allow keeps the answer: %v", e)
	}
	if e = graphqlCheck(a, parse(`{"data": null, "errors": [{"message": "x"}]}`), nil); e == nil {
		t.Fatal("partial: allow still fails when data is null")
	}
	for _, s := range []string{`[1]`, `{"ok": true}`, `"text"`} {
		if e = graphqlCheck(a, parse(s), nil); e == nil || e.Code != "graphql_error" {
			t.Fatalf("%s is not a GraphQL response: %#v", s, e)
		}
	}
	// readAnswer applies it to a 2xx GraphQL answer only
	if _, cerr := readAnswer(a, 200, []byte(`{"errors": [{"message": "bad"}]}`), nil, "c.a"); cerr == nil || cerr.Status != 200 {
		t.Fatalf("readAnswer: %#v", cerr)
	}
}
