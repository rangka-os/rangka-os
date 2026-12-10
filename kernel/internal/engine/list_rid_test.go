package engine

import (
	"context"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// A list never answers a row's incarnation id, also for a model without tables, hidden fields or passwords (found by
// the contract 0133 tests: such rows skipped Redact).
func TestListDropsRID(t *testing.T) {
	e, owner := setup(t)
	for _, model := range []string{"lead", "customer", "item"} {
		rows, _, err := e.List(context.Background(), owner, model, ListOpts{Limit: 5})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 0 {
			t.Fatalf("%s: no seed rows", model)
		}
		for _, r := range rows {
			if _, ok := r[store.RIDKey]; ok {
				t.Fatalf("%s: a row answers %s", model, store.RIDKey)
			}
		}
	}
}
