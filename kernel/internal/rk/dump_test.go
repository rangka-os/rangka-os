package rk

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// siblingsEnv opts in to the cross-repo checks: with RANGKA_ROUNDTRIP_SIBLINGS=1 the tests also read every .rk
// file in the sibling rangka-apps and rangka-connectors checkouts. Off by default, so this repo's own test result
// never depends on the state of another repo (rangka-os#420); the catalogue's CI turns it on.
const siblingsEnv = "RANGKA_ROUNDTRIP_SIBLINGS"

// siblingRoots returns the sibling checkouts to read when siblingsEnv is 1, and skips the test otherwise.
func siblingRoots(t *testing.T) []string {
	t.Helper()
	if os.Getenv(siblingsEnv) != "1" {
		t.Skipf("cross-repo check is opt-in: set %s=1 (and RANGKA_WORKSPACE when the siblings are not next to this repo)", siblingsEnv)
	}
	return []string{testdb.Sibling(t, "rangka-apps"), testdb.Sibling(t, "rangka-connectors")}
}

// roundTripTree checks that every .rk file under root that loads survives Load, Dump, Parse with the same data,
// and returns how many it checked. Files that do not load (the broken-* fixtures) are not Dump's concern.
func roundTripTree(t *testing.T, root string) int {
	t.Helper()
	n := 0
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && testdb.SkipHidden(d) {
			return filepath.SkipDir
		}
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".rk") {
			return nil
		}
		doc, err := Load(p)
		if err != nil {
			return nil
		}
		out := Dump(doc.Data, doc.Root, "https://rangka-os.github.io/rangka-os/schema/0.4/x.json")
		back, perr := LoadBytes(p, []byte(out))
		if perr != nil {
			t.Errorf("%s: dumped text does not parse: %v\n%s", p, perr, out)
			return nil
		}
		if !reflect.DeepEqual(back.Data, doc.Data) {
			t.Errorf("%s: round trip changed data\n%s", p, out)
		}
		n++
		return nil
	})
	return n
}

// Every .rk file in this repo (kernel/testdata included) that loads survives Load → Dump → Parse with the same data.
// kernel/testdata/roundtrip holds the string shapes a block scalar cannot carry (CR LF signing templates and more).
func TestDumpRoundTrip(t *testing.T) {
	n := roundTripTree(t, testdb.RepoRoot())
	if n < 20 {
		t.Fatalf("only %d files", n)
	}
	if _, err := Load("../../testdata/roundtrip/connector.rk"); err != nil {
		t.Fatalf("the round-trip fixture must load: %v", err)
	}
	tricky := map[string]any{"a": "yes", "b": "0812", "c": "08:30", "d": "x: y", "e": "- z", "f": "", "g": "multi\nline\n", "h": []any{"on", "1", int64(1), 1.5, true, nil},
		"i": "#hash", "j": "it's", "k": map[string]any{"x": "a,b"}, "l": "trailing ", "m": "-5", "n": "a\tb",
		"o": "{time}\r\n{method}\r\n{path}\r\n\r\n{body}", "p": "a\rb", "q": "  lead\nnext", "r": "\n", "s": "\n\n", "t": "\n  x",
		"u": "  \nx", "v": "a b", "w": "a\u0085b", "x": "del\x7f", "y": "bell\x07\nz", "z": []any{map[string]any{"sig": "a\r\nb", "k1": "1", "k2": "2", "k3": "3", "k4": "4"}}}
	out := Dump(tricky, nil, "")
	back, err := LoadBytes("x.rk", []byte(out))
	if err != nil || !reflect.DeepEqual(back.Data, tricky) {
		t.Errorf("tricky values: %v\n%s\n%v", err, out, back)
	}
}

// TestDumpRoundTripSiblings is the cross-repo round trip over rangka-apps and rangka-connectors (opt-in, see
// siblingsEnv). A failure here points at a catalogue file that Dump cannot write back unchanged.
func TestDumpRoundTripSiblings(t *testing.T) {
	n := 0
	for _, root := range siblingRoots(t) {
		n += roundTripTree(t, root)
	}
	if n < 20 {
		t.Fatalf("only %d files", n)
	}
}

func TestScalar(t *testing.T) {
	for _, c := range []struct {
		v      any
		inFlow bool
		want   string
	}{
		{"plain", false, "plain"}, {"a, b", false, "a, b"}, {"a, b", true, "'a, b'"}, {"'won'", false, "'''won'''"},
		{"", false, "''"}, {"true", false, "'true'"}, {"x # y", false, "'x # y'"}, {true, false, "true"}, {int64(3), true, "3"},
		{"a\rb", false, `"a\rb"`}, {"del\x7f", false, `"del\u007f"`}, {"a\u0085b", true, `"a\u0085b"`},
	} {
		if got := Scalar(c.v, c.inFlow); got != c.want {
			t.Errorf("Scalar(%#v, %v) = %s, want %s", c.v, c.inFlow, got, c.want)
		}
	}
}
