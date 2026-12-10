package cache

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/valkey"
	"github.com/rangka-os/rangka-os/kernel/internal/valkey/valkeytest"
)

// Contract 0136 §2. These tests run against valkeytest, the in-repo RESP server: no valkey-server or redis-server
// binary is assumed on the machine that runs them.

type row map[string]any

func init() { Register(row{}) }

func newDriver(t *testing.T, srv *valkeytest.Server, fallback Cache) *Valkey {
	t.Helper()
	opt, err := valkey.ParseURL(srv.URL())
	if err != nil {
		t.Fatal(err)
	}
	opt.DialTimeout = 300 * time.Millisecond
	c := valkey.New(opt)
	t.Cleanup(c.Close)
	return NewValkey(c, "rangka:cache:", fallback)
}

// Two kernel instances share entries: what one stores the other reads, with the Go types it was stored with.
func TestValkeySharedAndTyped(t *testing.T) {
	srv := valkeytest.New(t)
	a, b := newDriver(t, srv, nil), newDriver(t, srv, nil)
	val := map[string]any{"name": "Penjualan", "period": 30, "total": int64(1250000), "ratio": 2.0, "none": nil,
		"widgets": []any{map[string]any{"value": int64(7)}, row{"name": "INV-1", "items": []any{}}, nil},
		"empty":   []any{}, "nilslice": []any(nil), "tags": []string{"a"}, "small": int8(-3), "big": uint64(1 << 63),
		"at": time.Date(2026, 12, 10, 7, 0, 0, 0, time.UTC)}
	a.Set("dash:kopi:sales:30", val, time.Minute)
	got, ok := b.Get("dash:kopi:sales:30")
	if !ok || !reflect.DeepEqual(got, val) {
		t.Fatalf("got %#v %v", got, ok)
	}
	if _, ok := b.Get("dash:kopi:other"); ok {
		t.Fatal("hit on a missing key")
	}
	st := b.Stats()
	if st.Driver != "valkey" || !st.OK || st.Hits != 1 || st.Misses != 1 {
		t.Fatalf("stats %+v", st)
	}
	for _, k := range srv.Keys() {
		if !strings.HasPrefix(k, "rangka:cache:") || strings.Contains(k, "kopi") {
			t.Fatalf("key %q: every key is under the prefix and names no org or dashboard in clear", k)
		}
	}
}

// DeletePrefix on one instance drops the entries under that prefix for every instance, and only those; a prefix that
// does not end at a segment drops a wider scope (never too little).
func TestValkeyDeletePrefix(t *testing.T) {
	srv := valkeytest.New(t)
	a, b := newDriver(t, srv, nil), newDriver(t, srv, nil)
	set := func() {
		for _, k := range []string{"dash:o1:x", "dash:o1:y:z", "dash:o2:x", "other:o1:x", "plain"} {
			a.Set(k, k, time.Minute)
		}
	}
	has := func(k string) bool { _, ok := a.Get(k); return ok }
	set()
	b.DeletePrefix("dash:o1:")
	if has("dash:o1:x") || has("dash:o1:y:z") || !has("dash:o2:x") || !has("other:o1:x") || !has("plain") {
		t.Fatal("dash:o1: dropped the wrong entries")
	}
	set()
	b.DeletePrefix("dash:")
	if has("dash:o1:x") || has("dash:o2:x") || !has("other:o1:x") {
		t.Fatal("dash: dropped the wrong entries")
	}
	set()
	b.DeletePrefix("dash:o") // not at a segment end: the whole dash: scope
	if has("dash:o1:x") || has("dash:o2:x") || !has("other:o1:x") {
		t.Fatal("dash:o dropped too little or too much")
	}
	set()
	b.DeletePrefix("dash:o1:y:z:deeper:") // deeper than the scopes: dropped through its ancestor
	if has("dash:o1:y:z") || !has("dash:o2:x") {
		t.Fatal("a deep prefix did not drop its entries")
	}
	set()
	b.DeletePrefix("")
	for _, k := range []string{"dash:o1:x", "dash:o2:x", "other:o1:x", "plain"} {
		if has(k) {
			t.Fatalf("%s survived DeletePrefix(\"\")", k)
		}
	}
	set()
	b.Delete("dash:o2:x")
	if has("dash:o2:x") || !has("dash:o1:x") {
		t.Fatal("Delete")
	}
}

func TestValkeyTTLAndLimits(t *testing.T) {
	srv := valkeytest.New(t)
	v := newDriver(t, srv, nil)
	v.Set("k", "v", 30*time.Millisecond)
	if _, ok := v.Get("k"); !ok {
		t.Fatal("not stored")
	}
	time.Sleep(60 * time.Millisecond)
	if _, ok := v.Get("k"); ok {
		t.Fatal("not expired")
	}
	v.Set("fn", func() {}, time.Minute) // not storable: skipped, never an error
	v.Set("struct", map[string]any{"x": struct{ A int }{1}}, time.Minute)
	v.Set("big", strings.Repeat("x", MaxValue+1), time.Minute)
	if st := v.Stats(); st.Skipped != 3 {
		t.Fatalf("skipped %+v", st)
	}
	if _, ok := v.Get("fn"); ok {
		t.Fatal("unencodable value cached")
	}
}

// While Valkey is unreachable the memory fallback serves (or nothing, with fallback none); when Valkey answers
// again the fallback is cleared and Valkey's entries serve.
func TestValkeyFallback(t *testing.T) {
	srv := valkeytest.New(t)
	mem := NewMemory(1 << 20)
	v := newDriver(t, srv, mem)
	v.RetryAfter = 50 * time.Millisecond
	v.Set("k", "from valkey", time.Minute)
	addr := srv.Addr()
	srv.Close()
	v.Set("k", "from memory", time.Minute)
	if got, ok := v.Get("k"); !ok || got != "from memory" {
		t.Fatalf("fallback got %v %v", got, ok)
	}
	st := v.Stats()
	if st.OK || !st.Fallback || st.Keys != 1 || st.Error != "unreachable: see the server log" || strings.Contains(st.Error, addr) {
		t.Fatalf("stats while down %+v", st)
	}
	// no fallback: nothing is cached while down
	none := newDriver(t, srv, nil)
	none.Set("k", 1, time.Minute)
	if _, ok := none.Get("k"); ok {
		t.Fatal("fallback none cached")
	}
	if st := none.Stats(); st.OK || st.Fallback {
		t.Fatalf("stats none %+v", st)
	}
}

func TestValkeyRecovers(t *testing.T) {
	srv := valkeytest.New(t)
	mem := NewMemory(1 << 20)
	v := newDriver(t, srv, mem)
	v.RetryAfter = 30 * time.Millisecond
	v.fail(errTest{})
	v.Set("k", "memory", time.Minute) // still inside RetryAfter: the fallback
	if mem.Stats().Keys != 1 {
		t.Fatal("fallback not used while down")
	}
	time.Sleep(50 * time.Millisecond)
	if _, ok := v.Get("k"); ok { // Valkey answers: a miss there, and the fallback is cleared
		t.Fatal("served a fallback entry after recovery")
	}
	if mem.Stats().Keys != 0 || !v.Stats().OK || v.Stats().Fallback {
		t.Fatalf("after recovery: mem %d, stats %+v", mem.Stats().Keys, v.Stats())
	}
}

type errTest struct{}

func (errTest) Error() string { return "test" }
