package schema

import (
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

const tree = "sha256:0000000000000000000000000000000000000000000000000000000000000000"

const lockExample = `# rangka.lock — written by rangka; do not edit
lock: 1
index: {url: https://github.com/rangka-os/rangka-apps/releases/download/index/index.json, serial: 412}
units:
  contacts: {kind: module, version: 1.3.0, tree: "` + tree + `", manifest: "` + tree + `", source: bundled, key: rk-2026-1}
  crm:      {kind: app,    version: 0.2.0, tree: "` + tree + `", manifest: "` + tree + `", source: index,   key: rk-2026-1}
detached:
  pipeline: {kind: module, version: 1.1.0, tree: "` + tree + `", manifest: "` + tree + `", detached_at: "2026-12-02T03:00:00Z", models: [activity, deal, lead]}
`

func loadRK(t *testing.T, name, text string) *Inst {
	t.Helper()
	d, err := rk.LoadBytes(name, []byte(text))
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	return FromNode(d.Root)
}

func errPaths(errs []Error) string {
	var p []string
	for _, e := range errs {
		p = append(p, e.PathString()+": "+e.Message)
	}
	return strings.Join(p, " | ")
}

func TestLockSchemaValid(t *testing.T) {
	if errs := Embedded().Validate("lock", loadRK(t, "rangka.lock", lockExample)); len(errs) != 0 {
		t.Fatalf("valid lock: %s", errPaths(errs))
	}
}

func TestLockSchemaRefuses(t *testing.T) {
	cases := []struct{ name, from, to, path string }{
		{"lock 2", "lock: 1", "lock: 2", "lock"},
		{"source git", "source: bundled", "source: git", "units/contacts/source"},
		{"tree without prefix", `tree: "` + tree + `", manifest: "` + tree + `", source: index`, `tree: "abc", manifest: "` + tree + `", source: index`, "units/crm/tree"},
		{"unit without manifest", `manifest: "` + tree + `", source: index`, `source: index`, "units/crm"},
		{"manifest without prefix", `manifest: "` + tree + `", source: bundled`, `manifest: "abc", source: bundled`, "units/contacts/manifest"},
		{"detached without manifest", `manifest: "` + tree + `", detached_at`, `detached_at`, "detached/pipeline"},
		{"unknown key", "source: bundled, key", "source: bundled, extra: 1, key", "units/contacts"},
		{"detached without models", ", models: [activity, deal, lead]", "", "detached/pipeline"},
	}
	for _, c := range cases {
		text := strings.Replace(lockExample, c.from, c.to, 1)
		if text == lockExample {
			t.Fatalf("%s: replacement did not apply", c.name)
		}
		errs := Embedded().Validate("lock", loadRK(t, "rangka.lock", text))
		if len(errs) != 1 || errs[0].PathString() != c.path {
			t.Errorf("%s: want one error at %s, got %s", c.name, c.path, errPaths(errs))
		}
	}
}

func manifest() map[string]any {
	sha := strings.Repeat("a", 64)
	return map[string]any{
		"format": 1, "name": "crm", "kind": "app", "version": "0.2.0", "rangka": "^0.5", "schema": "0.5",
		"requires": map[string]any{"contacts": "^1.3"},
		"hooks":    []any{"send_email"},
		"models":   []any{"lead", "deal"},
		"data_steps": []any{
			map[string]any{"id": "a", "since": "0.2.0", "rename_field": map[string]any{"model": "lead", "from": "x", "to": "y"}},
			map[string]any{"id": "b", "since": "0.2.0", "rename_model": map[string]any{"from": "x", "to": "y"}},
			map[string]any{"id": "c", "since": "0.2.0", "copy_field": map[string]any{"model": "lead", "from": "x", "to": "y"}},
		},
		"files":     []any{map[string]any{"path": "unit/app.rk", "sha256": sha, "size": 10}},
		"tree":      tree,
		"built":     map[string]any{"repo": "rangka-os/rangka-apps", "tag": "crm-v0.2.0", "commit": "abc123", "at": "2026-12-02T03:00:00Z"},
		"changelog": map[string]any{"id": "Awal", "en": "First"},
	}
}

func TestManifestSchemaValid(t *testing.T) {
	if errs := Embedded().Validate("rkpkg-manifest", FromData(manifest())); len(errs) != 0 {
		t.Fatalf("valid manifest: %s", errPaths(errs))
	}
}

func TestManifestSchemaRefuses(t *testing.T) {
	cases := []struct {
		name string
		mut  func(m map[string]any)
	}{
		{"format 2", func(m map[string]any) { m["format"] = 2 }},
		{"two kinds", func(m map[string]any) {
			s := m["data_steps"].([]any)[0].(map[string]any)
			s["rename_model"] = map[string]any{"from": "a", "to": "b"}
		}},
		{"sql step", func(m map[string]any) {
			m["data_steps"] = []any{map[string]any{"id": "a", "since": "0.2.0", "sql": "drop table x"}}
		}},
		{"file without sha256", func(m map[string]any) {
			m["files"] = []any{map[string]any{"path": "unit/app.rk", "size": 10}}
		}},
	}
	for _, c := range cases {
		m := manifest()
		c.mut(m)
		if errs := Embedded().Validate("rkpkg-manifest", FromData(m)); len(errs) == 0 {
			t.Errorf("%s: accepted", c.name)
		}
	}
}

func TestSystemPackagesKey(t *testing.T) {
	ok := "db: {driver: postgres}\npackages:\n  keys: [{id: rk-site-1, pub: MCowBQYDK2VwAyEAabc=}]\n  index: https://example.com/index.json\n"
	if errs := Embedded().Validate("system", loadRK(t, "system.rk", ok)); len(errs) != 0 {
		t.Fatalf("valid: %s", errPaths(errs))
	}
	bad := "db: {driver: postgres}\npackages: {mirror: x}\n"
	errs := Embedded().Validate("system", loadRK(t, "system.rk", bad))
	if len(errs) != 1 || errs[0].Keyword != "additionalProperties" {
		t.Fatalf("mirror: %s", errPaths(errs))
	}
}

func TestChangesetSourcePackage(t *testing.T) {
	cs := map[string]any{
		"id": "cs_abc123", "title": "Pasang crm", "author": map[string]any{"kind": "cli", "id": "x"},
		"ops": []any{map[string]any{"op": "replace", "path": "config.rk"}}, "status": "draft", "source": "package",
	}
	if errs := Embedded().Validate("changeset", FromData(cs)); len(errs) != 0 {
		t.Fatalf("source package: %s", errPaths(errs))
	}
}

func TestChangesetOpPathLock(t *testing.T) {
	for path, ok := range map[string]bool{"rangka.lock": true, "rangka.lockx": false, "foo.json": false, "dir/rangka.lock": false, "config.rk": true} {
		cs := map[string]any{
			"id": "cs_abc123", "title": "Pasang crm", "author": map[string]any{"kind": "cli", "id": "x"},
			"ops": []any{map[string]any{"op": "replace", "path": path}}, "status": "draft",
		}
		errs := Embedded().Validate("changeset", FromData(cs))
		if ok != (len(errs) == 0) {
			t.Errorf("path %q: want ok=%v, got %s", path, ok, errPaths(errs))
		}
	}
}

func TestPackageSchemasEmbedded(t *testing.T) {
	s := Embedded()
	if !s.Has("lock") || !s.Has("rkpkg-manifest") {
		t.Fatal("lock or rkpkg-manifest missing")
	}
}
