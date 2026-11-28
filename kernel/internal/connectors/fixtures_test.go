package connectors

import (
	"encoding/json"
	"strings"
	"testing"
)

func jsonValue(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestMapOutputCheckedBindsAsCall(t *testing.T) {
	a := map[string]any{"output": map[string]any{
		"id":      "data.id",
		"whole":   "size(response.data.tags)",
		"missing": "data.nope",
		"typed":   "data.id + 1",
		"literal": false, // not an expression: Call skips it
	}}
	out, errs := MapOutputChecked(a, jsonValue(t, `{"data": {"id": "A1", "tags": ["x", "y"]}}`), nil)
	if out["id"] != "A1" || out["whole"] != int64(2) {
		t.Fatalf("out = %#v", out)
	}
	if out["missing"] != nil || errs["missing"] == nil || !strings.Contains(errs["missing"].Error(), "no such key") {
		t.Fatalf("missing: %#v %v", out["missing"], errs["missing"])
	}
	if errs["typed"] == nil {
		t.Fatal("a type error is reported")
	}
	if _, ok := out["literal"]; ok {
		t.Fatal("a non-text output is skipped, as Call does")
	}
	if errs["literal"] == nil || !strings.Contains(errs["literal"].Error(), "not an expression") {
		t.Fatalf("literal: %v", errs["literal"])
	}
	// mapOutput is the same evaluation without the errors
	plain := mapOutput(a, jsonValue(t, `{"data": {"id": "A1", "tags": ["x", "y"]}}`), nil)
	if plain["id"] != "A1" || plain["missing"] != nil {
		t.Fatalf("mapOutput = %#v", plain)
	}
}

func TestMapOutputCheckedResponseFieldWins(t *testing.T) {
	a := map[string]any{"output": map[string]any{"r": "response"}}
	out, _ := MapOutputChecked(a, jsonValue(t, `{"response": "inner", "x": 1}`), nil)
	if out["r"] != "inner" {
		t.Fatalf("a field named response wins over the whole answer, got %#v", out["r"])
	}
}

func TestMapOutputCheckedHTTP(t *testing.T) {
	a := map[string]any{"output": map[string]any{"pages": "http.headers['x-total-pages']", "body_http": "response.http"}}
	meta := map[string]any{"status": int64(200), "headers": map[string]any{"x-total-pages": "3"}, "links": map[string]any{}}
	out, errs := MapOutputChecked(a, jsonValue(t, `{"http": "field"}`), meta)
	if out["pages"] != "3" || out["body_http"] != "field" {
		t.Fatalf("out = %#v errs = %v", out, errs)
	}
	_, errs = MapOutputChecked(a, jsonValue(t, `{"x": 1}`), nil)
	if errs["pages"] == nil {
		t.Fatal("without metadata http is not bound")
	}
}

func TestEventsForEachAndConfirmed(t *testing.T) {
	trig := map[string]any{
		"for_each": "entry[].changes[].value.messages[]",
		"emit": map[string]any{
			"id":    "item.id",
			"phone": "value.metadata.phone",
			"paid":  "confirmed.paid",
		},
	}
	body := jsonValue(t, `{"entry": [{"changes": [{"value": {"metadata": {"phone": "62"}, "messages": [{"id": "m1"}, {"id": "m2"}]}}]}]}`)
	evs := Events(trig, body, map[string]any{"confirmed": map[string]any{"paid": true}})
	if len(evs) != 2 {
		t.Fatalf("events = %d", len(evs))
	}
	if evs[1].Values["id"] != "m2" || evs[0].Values["phone"] != "62" || evs[0].Values["paid"] != true {
		t.Fatalf("event = %#v", evs[0].Values)
	}
	if len(evs[0].Errs) != 0 {
		t.Fatalf("errs = %v", evs[0].Errs)
	}
}

func TestEmitCheckedBoundItem(t *testing.T) {
	spec := map[string]any{"id": "item.id", "outlet": "outlet.name", "gone": "item.nope"}
	doc := jsonValue(t, `{"outlet": {"name": "Braga"}, "item": {"id": 7}}`).(map[string]any)
	out, errs := EmitChecked(spec, doc, doc["item"], nil, nil)
	if out["id"] != float64(7) || out["outlet"] != "Braga" || out["gone"] != nil || errs["gone"] == nil {
		t.Fatalf("out = %#v errs = %v", out, errs)
	}
	// emit (the runtime's) gives the same values
	plain := emit(spec, doc, item{value: doc["item"], scope: map[string]any{}}, nil)
	if plain["id"] != float64(7) || plain["outlet"] != "Braga" {
		t.Fatalf("emit = %#v", plain)
	}
}
