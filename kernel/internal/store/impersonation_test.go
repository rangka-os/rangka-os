package store

import (
	"context"
	"reflect"
	"testing"
)

// Contract 0152 §5: an audit entry written while impersonating carries who is behind it, whatever its data was.
func TestWithImpersonation(t *testing.T) {
	ctx := context.Background()
	if got := withImpersonation(ctx, map[string]any{"a": 1}); !reflect.DeepEqual(got, map[string]any{"a": 1}) {
		t.Fatalf("outside: %v", got)
	}
	ctx = WithImpersonation(ctx, Impersonation{ID: "imp_1", By: "ceo@x.id", Kind: "owner", ReadOnly: true})
	tag := map[string]any{"id": "imp_1", "by": "ceo@x.id", "kind": "owner"}
	for _, c := range []struct {
		in   any
		want map[string]any
	}{
		{nil, map[string]any{"impersonation": tag}},
		{map[string]any{"a": 1.0}, map[string]any{"a": 1.0, "impersonation": tag}},
		{struct {
			B string `json:"b"`
		}{"x"}, map[string]any{"b": "x", "impersonation": tag}},
		{[]string{"x"}, map[string]any{"value": []string{"x"}, "impersonation": tag}},
		{"teks", map[string]any{"value": "teks", "impersonation": tag}},
	} {
		if got := withImpersonation(ctx, c.in); !reflect.DeepEqual(got, c.want) {
			t.Fatalf("%v: %v", c.in, got)
		}
	}
	if _, ok := ImpersonationFrom(WithImpersonation(context.Background(), Impersonation{})); ok {
		t.Fatal("an empty impersonation counts")
	}
}
