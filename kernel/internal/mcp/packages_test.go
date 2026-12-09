package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
)

// Contract 0004 §5: the assistant reads packages through rangka_packages only; no MCP tool plans, refreshes or
// purges packages.
func TestPackagesToolReadOnly(t *testing.T) {
	if !assistantTools["rangka_packages"] {
		t.Fatal("the assistant cannot call rangka_packages")
	}
	found := false
	for _, x := range tools() {
		tl := x.(map[string]any)
		name := tl["name"].(string)
		if name == "rangka_packages" {
			found = true
			if ro, _ := tl["annotations"].(map[string]any)["readOnlyHint"].(bool); !ro {
				t.Fatalf("rangka_packages is not read-only: %v", tl)
			}
			continue
		}
		if strings.Contains(name, "package") || strings.Contains(name, "purge") || strings.Contains(name, "install") {
			t.Fatalf("a package-writing tool: %s", name)
		}
	}
	if !found {
		t.Fatal("rangka_packages is not listed")
	}
	// the assistant counts as the person it acts for: the read rule sees human true
	var gotHuman bool
	h := &Handler{Engine: func() *engine.Engine { return nil }, Packages: func(_ context.Context, _ engine.Actor, human bool) (any, error) {
		gotHuman = human
		return map[string]any{"installed": []any{}}, nil
	}}
	c := &Caller{Change: changeset.Actor{Assistant: true, Kind: "ai"}}
	if _, err := h.call(context.Background(), c, "rangka_packages", nil); err != nil || !gotHuman {
		t.Fatalf("assistant call: human %v, %v", gotHuman, err)
	}
}
