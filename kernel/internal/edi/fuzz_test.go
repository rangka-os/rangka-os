package edi

import (
	"bytes"
	"fmt"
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

// FuzzParseLarge drives the 8 MiB size class (review fix round 1): the fuzzed body is repeated inside a valid
// envelope until the input reaches up to 8 MiB, so the limits, the totals and the time bound are exercised on
// inputs of the size an SFTP file can have. Whatever parses must render and parse back to the same tree.
func FuzzParseLarge(f *testing.F) {
	f.Add([]byte("REF*DP*210~"), uint16(1000), false)
	f.Add([]byte("REF*****~"), uint16(65535), false)
	f.Add([]byte("FTX+AAI+++a?'b:c'"), uint16(40000), true)
	f.Add([]byte("LIN+1++8710103563327:EN'QTY+21:1'"), uint16(65535), true)
	f.Fuzz(func(t *testing.T, body []byte, reps uint16, edifact bool) {
		if len(body) == 0 || len(body) > 4096 {
			return
		}
		head, tail := "ISA*00*          *00*          *ZZ*S              *ZZ*R              *261128*0930*U*00401*000000001*0*P*>~GS*PO*S*R*20261128*0930*1*X*004010~ST*850*0001~",
			"SE*%d*0001~GE*1*1~IEA*1*000000001~"
		if edifact {
			head, tail = "UNB+UNOC:3+S+R+261128:0930+1'UNH+1+ORDERS:D:96A:UN'", "UNT+%d+1'UNZ+1+1'"
		}
		n := int(reps)
		if max := (8<<20 - len(head) - 64) / len(body); n > max {
			n = max
		}
		var b bytes.Buffer
		b.Grow(len(head) + n*len(body) + 64)
		b.WriteString(head)
		for i := 0; i < n; i++ {
			b.Write(body)
		}
		// a count that is right when every repetition of body is exactly one segment
		fmt.Fprintf(&b, tail, n+2)
		start := time.Now()
		tr, err := Parse(b.Bytes(), DefaultLimits)
		if d := time.Since(start); d > 10*time.Second {
			t.Fatalf("parse took %v for %d bytes", d, b.Len())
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
		back, err := Parse(out, DefaultLimits)
		if err != nil {
			t.Fatalf("rendered output does not parse: %v", err)
		}
		a, c := ToMap(tr), ToMap(back)
		a["separators"], c["separators"] = nil, nil
		if !reflect.DeepEqual(a, c) {
			t.Fatal("tree changed through render")
		}
	})
}
