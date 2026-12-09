package cel

import (
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// Contract 0088: the parse cache is bounded, so a caller sending many distinct filters cannot grow it without limit.
func TestCompileCacheBounded(t *testing.T) {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	pad := strings.Repeat("x", 1_000)
	for i := 0; i < 100_000; i++ {
		if _, err := Compile("title == '" + pad + strconv.Itoa(i) + "'"); err != nil {
			t.Fatal(err)
		}
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	if n, b := cacheLen(); n > CacheSize || b > CacheBytes {
		t.Fatalf("cache holds %d programs, %d bytes of source; want at most %d and %d", n, b, CacheSize, CacheBytes)
	}
	// 100,000 programs of about 1 kB stay over 100 MB in an unbounded cache; bounded, about 1 MB of source is kept
	if grew := int64(after.HeapAlloc) - int64(before.HeapAlloc); grew > 32<<20 {
		t.Fatalf("heap grew %d MB after 100,000 distinct expressions", grew>>20)
	}
	// a long expression is parsed each time and never kept
	long := "title == '" + strings.Repeat("y", CacheMaxSource) + "'"
	if _, err := Compile(long); err != nil {
		t.Fatal(err)
	}
	if cached(long) {
		t.Fatal("an expression over CacheMaxSource was cached")
	}
	// a recently used program survives newer entries (least recently used goes first); a cache of short
	// expressions keeps CacheSize of them
	hot := "amount > 1"
	p1, _ := Compile(hot)
	for i := 0; i < 2*CacheSize; i++ {
		Compile("amount > " + strconv.Itoa(i+2))
		if i%100 == 0 {
			Compile(hot)
		}
	}
	if p2, _ := Compile(hot); p1 != p2 {
		t.Fatal("a hot program was evicted")
	}
	if n, _ := cacheLen(); n != CacheSize {
		t.Fatalf("short expressions: %d cached, want %d", n, CacheSize)
	}
}
