package engine

import (
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Contract 0157 §1: the values a list filter pins for filter.<field>, only from field == literal joined by &&.
func TestVirtualPinnedValues(t *testing.T) {
	for src, want := range map[string]map[string]any{
		"status == 'aktif'":                   {"status": "aktif"},
		"'aktif' == status && gudang == 'G1'": {"status": "aktif", "gudang": "G1"},
		"status == 'aktif' || stok > 0":       {},
		"stok > 0":                            {},
		"status != 'aktif'":                   {},
		"status == other":                     {},
		"(":                                   {},
		"":                                    {},
	} {
		got := pinnedValues(src)
		if len(got) != len(want) {
			t.Errorf("%q: %v, want %v", src, got, want)
			continue
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%q: %s = %v, want %v", src, k, got[k], v)
			}
		}
	}
}

// Contract 0157 §1: a source's value converted to the field's type; what does not convert is null.
func TestVirtualValue(t *testing.T) {
	f := func(typ string) *meta.Field { return &meta.Field{Name: "x", Type: typ} }
	cases := []struct {
		typ  string
		in   any
		want any
	}{
		{"int", float64(12), int64(12)}, {"int", "7", int64(7)}, {"int", 2.5, nil}, {"int", "x", nil},
		{"currency", float64(25000), int64(25000)}, {"currency", 12500.5, nil},
		{"float", "1.5", 1.5}, {"percent", float64(10), float64(10)},
		{"check", true, true}, {"check", "ya", true}, {"check", float64(0), false}, {"check", "mungkin", nil},
		{"date", "2026-12-15T08:00:00Z", "2026-12-15"}, {"date", "15/12/2026", nil}, {"date", float64(1), nil},
		{"data", float64(42), "42"}, {"data", "teks", "teks"}, {"data", map[string]any{"a": float64(1)}, `{"a":1}`},
		{"json", map[string]any{"a": float64(1)}, map[string]any{"a": float64(1)}},
		{"data", nil, nil},
	}
	for _, c := range cases {
		got := virtualValue(f(c.typ), c.in)
		if m, ok := c.want.(map[string]any); ok {
			if g, ok := got.(map[string]any); !ok || g["a"] != m["a"] {
				t.Errorf("%s %v: %v", c.typ, c.in, got)
			}
			continue
		}
		if got != c.want {
			t.Errorf("%s %#v: %#v, want %#v", c.typ, c.in, got, c.want)
		}
	}
}

// Rows become records: fields at their paths, the name from key (or the row's name), rows without a name and repeated
// names left out.
func TestVirtualRecords(t *testing.T) {
	m := &meta.Model{Name: "stok", Fields: []*meta.Field{{Name: "sku", Type: "data"}, {Name: "stok", Type: "int"}},
		Virtual: &meta.Virtual{Source: "connector", Key: "sku", Fields: map[string]string{"stok": "stock.available"}}}
	e := &Engine{}
	recs := e.virtualRecords(m, []map[string]any{
		{"sku": "A", "stock": map[string]any{"available": float64(3)}},
		{"sku": "", "stock": map[string]any{"available": float64(1)}},
		{"sku": "A", "stock": map[string]any{"available": float64(9)}},
		{"sku": float64(12)},
	})
	if len(recs) != 2 || recs[0]["name"] != "A" || recs[0]["stok"] != int64(3) || recs[1]["name"] != "12" || recs[1]["stok"] != nil {
		t.Fatalf("records: %v", recs)
	}
	m.Virtual.Key = ""
	recs = e.virtualRecords(m, []map[string]any{{"name": "N1", "sku": "A"}, {"sku": "B"}})
	if len(recs) != 1 || recs[0]["name"] != "N1" {
		t.Fatalf("records by name: %v", recs)
	}
}

// The cache keeps an answer for its time, per key, drops the oldest past its size, and keeps nothing at 0 s.
func TestVirtualCache(t *testing.T) {
	var c virtualCache
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	rows := []map[string]any{{"sku": "A"}}
	c.put("org1|m", 30*time.Second, now, rows)
	if got, ok := c.get("org1|m", 30*time.Second, now.Add(29*time.Second)); !ok || len(got) != 1 {
		t.Fatal("kept within its time")
	}
	if _, ok := c.get("org1|m", 30*time.Second, now.Add(30*time.Second)); ok {
		t.Fatal("expired")
	}
	if _, ok := c.get("org2|m", 30*time.Second, now); ok {
		t.Fatal("another key")
	}
	c.put("zero", 0, now, rows)
	if _, ok := c.get("zero", 0, now); ok {
		t.Fatal("cache 0s keeps nothing")
	}
	for i := 0; i < virtualCacheMax+5; i++ {
		c.put(time.Duration(i).String(), time.Minute, now.Add(time.Duration(i+1)*time.Millisecond), rows)
	}
	if len(c.entries) != virtualCacheMax {
		t.Fatalf("size %d", len(c.entries))
	}
	if _, ok := c.entries["0s"]; ok {
		t.Fatal("the oldest is dropped first")
	}
}
