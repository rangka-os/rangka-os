package rk

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// TestPythonCompat loads every .rk file in templates/ and kernel/testdata (plus the sibling rangka-apps and
// rangka-connectors checkouts when siblingsEnv is 1) with both this loader and rangka-os/tools/rkfile.py and
// compares data, node positions and error codes. Skips without python3+PyYAML.
func TestPythonCompat(t *testing.T) {
	tools := filepath.Join(testdb.RepoRoot(), "tools")
	if _, err := os.Stat(filepath.Join(tools, "rkfile.py")); err != nil {
		t.Skip("rkfile.py not found")
	}
	var files []string
	roots := []string{filepath.Join(testdb.RepoRoot(), "templates"), "../../testdata"}
	if os.Getenv(siblingsEnv) == "1" {
		roots = append(roots, siblingRoots(t)...)
	}
	for _, root := range roots {
		filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err == nil && testdb.SkipHidden(d) {
				return filepath.SkipDir
			}
			if err == nil && !d.IsDir() && strings.HasSuffix(p, ".rk") {
				files = append(files, p)
			}
			return nil
		})
	}
	if len(files) < 10 {
		t.Fatalf("expected the workspace .rk files, found %d", len(files))
	}
	args := append([]string{"../../scripts/rkdump.py", tools}, files...)
	out, err := exec.Command("python3", args...).Output()
	if err != nil {
		t.Skipf("python3/PyYAML unavailable: %v", err)
	}
	var want map[string]struct {
		Data  any               `json:"data"`
		Where map[string]string `json:"where"`
		Error [][3]any          `json:"error"`
	}
	if err := json.Unmarshal(out, &want); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		w := want[f]
		d, err := Load(f)
		if w.Error != nil {
			if err == nil {
				t.Errorf("%s: python refuses (%v), Go accepts", f, w.Error)
				continue
			}
			e := err.(*Error)
			var got [][3]any
			for _, x := range e.All {
				got = append(got, [3]any{float64(x.Line), float64(x.Col), x.Code})
			}
			if fmt.Sprint(got) != fmt.Sprint(w.Error) {
				t.Errorf("%s: errors\n got  %v\n want %v", f, got, w.Error)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: Go refuses: %v", f, err)
			continue
		}
		gotData := roundTrip(fixFloats(d.Data))
		if !reflect.DeepEqual(gotData, roundTrip(w.Data)) {
			gj, _ := json.Marshal(gotData)
			wj, _ := json.Marshal(w.Data)
			t.Errorf("%s: data differs\n got  %s\n want %s", f, gj, wj)
		}
		gotWhere := map[string]string{}
		if d.Root != nil {
			collectWhere(d.Root, nil, gotWhere)
		}
		for k, v := range w.Where {
			if gotWhere[k] != v && gotWhere[k] != emptyWhere {
				t.Errorf("%s: position of %q: got %s want %s", f, k, gotWhere[k], v)
			}
		}
	}
}

// emptyWhere marks the path of an empty value (key: with nothing after it), whose position is not compared.
const emptyWhere = "empty"

func collectWhere(n *Node, path []string, out map[string]string) {
	if n.Kind == ScalarNode && n.Tag == "null" && n.Value == "" && n.Style == 0 {
		// PyYAML places empty values at the next token; positions of empty values are not compared
		out[strings.Join(path, "/")] = emptyWhere
		return
	}
	out[strings.Join(path, "/")] = fmt.Sprintf("%d:%d", n.Line, n.Col)
	for i, k := range n.Keys {
		collectWhere(n.Vals[i], append(append([]string{}, path...), k.Value), out)
	}
	for i, it := range n.Items {
		collectWhere(it, append(append([]string{}, path...), fmt.Sprint(i)), out)
	}
}

func fixFloats(v any) any {
	switch x := v.(type) {
	case float64:
		if math.IsInf(x, 1) {
			return "inf"
		}
		if math.IsInf(x, -1) {
			return "-inf"
		}
		if math.IsNaN(x) {
			return "nan"
		}
	case map[string]any:
		m := map[string]any{}
		for k, vv := range x {
			m[k] = fixFloats(vv)
		}
		return m
	case []any:
		l := make([]any, len(x))
		for i, vv := range x {
			l[i] = fixFloats(vv)
		}
		return l
	}
	return v
}

func roundTrip(v any) any {
	b, _ := json.Marshal(v)
	var out any
	json.Unmarshal(b, &out)
	return out
}

// A bare 0 or true as a mapping key loads as text in rkfile.py, as the Go loader reads it (workflow migrate:
// docstatus: {0: draft}).
func TestPythonTextKeys(t *testing.T) {
	tools := filepath.Join(testdb.RepoRoot(), "tools")
	f := filepath.Join(t.TempDir(), "k.rk")
	if err := os.WriteFile(f, []byte("m: {0: a, true: b, 2: c}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code := "import sys, json; sys.path.insert(0, sys.argv[1]); import rkfile; print(json.dumps(sorted(rkfile.load(sys.argv[2])[0]['m'].items())))"
	out, err := exec.Command("python3", "-c", code, tools, f).Output()
	if err != nil {
		t.Skipf("python3/PyYAML unavailable: %v", err)
	}
	if got, want := strings.TrimSpace(string(out)), `[["0", "a"], ["2", "c"], ["true", "b"]]`; got != want {
		t.Errorf("python keys = %s, want %s", got, want)
	}
	d, err := Load(f)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := d.Data.(map[string]any)["m"].(map[string]any)
	if len(m) != 3 || m["0"] != "a" || m["true"] != "b" || m["2"] != "c" {
		t.Errorf("go keys = %v", m)
	}
}
