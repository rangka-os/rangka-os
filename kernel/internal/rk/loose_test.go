package rk

import (
	"strings"
	"testing"
	"time"
)

func TestParseLoose(t *testing.T) {
	root, err := ParseLoose("a: yes\nb: 1\nb: 2\nc: 08:30\n", "x.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m := root.Data().(map[string]any)
	if m["a"] != "yes" || m["b"] != int64(2) || m["c"] != "08:30" {
		t.Fatalf("got %#v", m)
	}
	if _, err := Parse("a: yes\n", "x.rk"); err == nil {
		t.Fatal("strict Parse must still refuse yes")
	}
	for _, src := range []string{"a: &x [1]\nb: *x\n", "a:\n\tb: 1\n", "a: [1\n"} {
		if _, err := ParseLoose(src, "x.yaml"); err == nil {
			t.Fatalf("ParseLoose(%q) must fail", src)
		}
	}
}

// TestNestingLimit: a deeply nested document is an error, not a stack overflow (which no recover catches), for the
// strict reader of .rk files and the loose one alike. A million levels in 2 MB must fail fast.
func TestNestingLimit(t *testing.T) {
	const n = 1_000_000
	deep := map[string]string{
		"block seq":        "x:\n" + strings.Repeat("- ", n) + "a\n",
		"flow":             "x: " + strings.Repeat("[", n) + strings.Repeat("]", n) + "\n",
		"flow after quote": "x: [a', " + strings.Repeat("[", n) + strings.Repeat("]", n) + "]\n",
		"flow map":         "x: " + strings.Repeat("{a: ", n) + "1" + strings.Repeat("}", n) + "\n",
	}
	for name, src := range deep {
		for _, parse := range []func(string, string) (*Node, *Error){Parse, ParseLoose} {
			start := time.Now()
			_, err := parse(src, "deep.rk")
			if err == nil || !strings.Contains(err.Msg, "nested deeper than") {
				t.Errorf("%s: %v", name, err)
			}
			if d := time.Since(start); d > 5*time.Second {
				t.Errorf("%s: took %v", name, d)
			}
		}
	}
	ok := "x:\n" + strings.Repeat("- ", MaxNesting-2) + "a\n"
	if _, err := Parse(ok, "ok.rk"); err != nil {
		t.Errorf("%d levels must parse: %v", MaxNesting-2, err)
	}
}

// TestDumpControlChars: CR, NUL, DEL and other control characters in keys and values are written escaped and read
// back unchanged.
func TestDumpControlChars(t *testing.T) {
	data := map[string]any{"a\rb": "c\r\nd", "g\x00h": "x\x7fy", "t\tk": []any{"\x1b[0m"}, "e\u2028f": "n\u0085l"}
	out := Dump(data, nil, "")
	for _, c := range []string{"\r", "\x00", "\x7f", "\x1b", "\u2028", "\u0085"} {
		if strings.Contains(out, c) {
			t.Errorf("raw %q in\n%s", c, out)
		}
	}
	root, err := Parse(out, "c.rk")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := root.Data().(map[string]any); got["a\rb"] != "c\r\nd" || got["g\x00h"] != "x\x7fy" || got["t\tk"].([]any)[0] != "\x1b[0m" || got["e\u2028f"] != "n\u0085l" {
		t.Errorf("round trip: %#v\n%s", got, out)
	}
}

// TestDumpMultiline: multi-line strings round-trip, including those a | block cannot hold (a first line that starts
// with a space, NEL or a Unicode separator inside, only newlines), which are double-quoted instead; NEL and the
// separators are never written raw.
func TestDumpMultiline(t *testing.T) {
	cases := []string{
		"a\nb", "a\nb\n", "a\nb\n\n", " lead\nx", "\tlead\nx", "\n lead\nx", "\n\nx", "\n", "\n\n", "  \nx",
		"a\nb\u0085c", "a\nb\u2028c", "a\nb\u2029c", "a\n\tb", "x\n  indented\nback",
	}
	for _, v := range cases {
		data := map[string]any{"k": v, "l": []any{v}}
		out := Dump(data, nil, "")
		root, err := Parse(out, "m.rk")
		if err != nil {
			t.Errorf("%q: %v\n%s", v, err, out)
			continue
		}
		got := root.Data().(map[string]any)
		if got["k"] != v || got["l"].([]any)[0] != v {
			t.Errorf("%q read back as %q / %q\n%s", v, got["k"], got["l"], out)
		}
		for _, c := range []string{"\u0085", "\u2028", "\u2029"} {
			if strings.Contains(out, c) {
				t.Errorf("%q: raw %q in\n%s", v, c, out)
			}
		}
	}
}
