package rk

import "testing"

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
