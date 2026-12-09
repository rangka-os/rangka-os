package openapi

import (
	"fmt"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
)

// TestOutputCEL: the kernel's CEL reads the output expressions the draft writes (connectors.mapOutput binds the
// answer as response and its top-level fields by name).
func TestOutputCEL(t *testing.T) {
	answer := map[string]any{"@odata.count": int64(3), "value": []any{"a"}, `we"ird`: "w"}
	vars := map[string]any{"response": answer}
	for k, v := range answer {
		vars[k] = v
	}
	env := &cel.Env{Vars: func(n string) (any, bool) { v, ok := vars[n]; return v, ok }}
	for expr, want := range map[string]string{celField("@odata.count"): "3", celField("value"): "[a]", celField(`we"ird`): "w"} {
		v, err := cel.Eval(expr, env)
		if err != nil {
			t.Fatalf("%s: %v", expr, err)
		}
		if got := fmt.Sprint(cel.Unwrap(v)); got != want {
			t.Errorf("%s = %s, want %s", expr, got, want)
		}
	}
}
