package edi

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// FuzzParse: the parser never panics, stays fast, and whatever it accepts renders and parses back to the same tree.
func FuzzParse(f *testing.F) {
	names, _ := filepath.Glob(filepath.Join("testdata", "*.edi"))
	for _, n := range names {
		b, _ := os.ReadFile(n)
		f.Add(b)
	}
	f.Add([]byte("UNA:+.? 'UNB+UNOB:3+S+R+1:1+1'UNH+1+X:D:96A:UN'FTX+a?'b:c+d'UNT+3+1'UNZ+1+1'"))
	f.Add([]byte("UNB+UNOW:4+S+R+20261128:0930+9'UNH+1+ORDERS:D:01B:UN'RFF+ON:1*ON:2'UNT+3+1'UNZ+1+9'"))
	lim := DefaultLimits
	lim.MaxBytes = 1 << 16
	f.Fuzz(func(t *testing.T, data []byte) {
		start := time.Now()
		tr, err := Parse(data, lim)
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("parse took %v for %d bytes", d, len(data))
		}
		if err != nil {
			if _, ok := err.(*Error); !ok {
				t.Fatalf("error of type %T: %v", err, err)
			}
			return
		}
		out, err := Render(tr, clock)
		if err != nil {
			t.Fatalf("accepted input does not render: %v", err)
		}
		back, err := Parse(out, lim)
		if err != nil {
			t.Fatalf("rendered output does not parse: %v\n%q", err, out)
		}
		a, b := ToMap(tr), ToMap(back)
		a["separators"], b["separators"] = nil, nil // a dropped needless release or a mixed line break is not a difference
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("tree changed through render:\n%v\n%v", a, b)
		}
		if _, err := FromMap(ToMap(tr)); err != nil {
			t.Fatalf("map form does not read back: %v", err)
		}
	})
}
