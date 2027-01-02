package mcp

import "testing"

func TestChangesAppsOnly(t *testing.T) {
	op := func(path string, patch ...any) any {
		return map[string]any{"op": "patch", "path": path, "patch": patch}
	}
	add := map[string]any{"op": "add", "path": "/apps/-", "value": "x"}
	for name, c := range map[string]struct {
		ops  any
		want bool
	}{
		"add":            {[]any{op("config.rk", add)}, true},
		"remove":         {[]any{op("config.rk", map[string]any{"op": "remove", "path": "/apps/0"})}, true},
		"nothing":        {[]any{}, false},
		"no patch":       {[]any{op("config.rk")}, false},
		"another file":   {[]any{op("system.rk", add)}, false},
		"another key":    {[]any{op("config.rk", add, map[string]any{"op": "add", "path": "/ai/auto_apply", "value": "low_risk"})}, false},
		"the whole list": {[]any{op("config.rk", map[string]any{"op": "replace", "path": "/apps", "value": []any{}})}, false},
		"whole file":     {[]any{map[string]any{"op": "replace", "path": "config.rk", "content": "apps: []"}}, false},
	} {
		if got := changesAppsOnly(c.ops); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
