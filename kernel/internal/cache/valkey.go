package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/valkey"
)

// Valkey driver limits (contract 0136 §2).
const (
	// MaxValue is the largest encoded value stored; a larger one is not cached (counted in Stats.Skipped).
	MaxValue = 8 << 20
	// MaxTTL bounds an entry set without a TTL, so no entry outlives every generation that could drop it.
	MaxTTL = time.Hour
	// scopeDepth is how many ':'-separated segments of a key have their own generation ("dash:", "dash:<org>:",
	// "dash:<org>:<name>:"), besides the root.
	scopeDepth = 3
)

// Valkey is the cache in a Valkey (or Redis) server, shared by every kernel instance (contract 0136 §2). Values are
// stored in a typed JSON form (codec.go), so a value comes back with the Go types it was stored with. DeletePrefix bumps a
// generation instead of scanning keys: every key reads the generations of its first segments, and a bumped
// generation makes the entries under it unreachable (they expire with their TTL). While Valkey cannot be reached the
// fallback (system.rk cache.fallback: memory, or none) serves, and is cleared when Valkey answers again, since other
// instances' writes did not reach it.
type Valkey struct {
	c        *valkey.Client
	prefix   string
	fallback Cache // nil: no cache while Valkey is down
	// OpTimeout bounds one cache operation (default 500 ms): a slow cache must not slow every request.
	OpTimeout time.Duration
	// RetryAfter is how long the driver keeps to the fallback after a failure before it tries Valkey again (default
	// 5 s), so a down server costs one timeout per interval, not one per request.
	RetryAfter time.Duration
	Log        func(format string, args ...any)

	hits, misses, skipped atomic.Int64
	downUntil             atomic.Int64 // unix nanoseconds; 0 = up
	down                  atomic.Bool
	skipLogged            atomic.Bool
}

// NewValkey makes the driver; prefix starts every key (RANGKA_VALKEY_PREFIX + "cache:" in the server).
func NewValkey(c *valkey.Client, prefix string, fallback Cache) *Valkey {
	return &Valkey{c: c, prefix: prefix, fallback: fallback, OpTimeout: 500 * time.Millisecond, RetryAfter: 5 * time.Second,
		Log: func(string, ...any) {}}
}

func (v *Valkey) ctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), v.OpTimeout)
}

// up reports whether Valkey is to be used now (not inside a failure's RetryAfter).
func (v *Valkey) up() bool {
	d := v.downUntil.Load()
	return d == 0 || time.Now().UnixNano() >= d
}

func (v *Valkey) fail(err error) {
	v.downUntil.Store(time.Now().Add(v.RetryAfter).UnixNano())
	if !v.down.Swap(true) {
		mode := "no cache"
		if v.fallback != nil {
			mode = "the memory fallback serves"
		}
		v.Log("cache: valkey unreachable (%v); %s until it answers", err, mode)
	}
}

func (v *Valkey) ok() {
	if !v.down.Load() {
		return
	}
	v.downUntil.Store(0)
	if v.down.Swap(false) {
		if v.fallback != nil {
			v.fallback.DeletePrefix("") // it missed the other instances' writes
		}
		v.Log("cache: valkey answers again")
	}
}

// scopes are the generation keys of key: the root and its first scopeDepth ':'-terminated prefixes.
func (v *Valkey) scopes(key string) []string {
	out := []string{v.prefix + "g:"}
	end := 0
	for i := 0; i < scopeDepth; i++ {
		j := strings.IndexByte(key[end:], ':')
		if j < 0 {
			break
		}
		end += j + 1
		out = append(out, v.prefix+"g:"+key[:end])
	}
	return out
}

// scopeOf is the generation key DeletePrefix(p) bumps: the longest ':'-terminated prefix of p within scopeDepth
// segments (the root when none). Every key starting with p has it among its scopes.
func (v *Valkey) scopeOf(p string) string {
	s := v.scopes(p)
	return s[len(s)-1]
}

// physical is where key lives under the current generations.
func (v *Valkey) physical(ctx context.Context, key string) (string, error) {
	sc := v.scopes(key)
	args := make([]any, 0, len(sc)+1)
	args = append(args, "MGET")
	for _, s := range sc {
		args = append(args, s)
	}
	rep, err := v.c.Do(ctx, args...)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, g := range rep.Array {
		h.Write([]byte(g.Str)) // "" for a scope never bumped
		h.Write([]byte{0})
	}
	h.Write([]byte(key))
	return v.prefix + "c:" + hex.EncodeToString(h.Sum(nil)[:20]), nil
}

func (v *Valkey) Get(key string) (any, bool) {
	if !v.up() {
		return v.fallbackGet(key)
	}
	ctx, cancel := v.ctx()
	defer cancel()
	pk, err := v.physical(ctx, key)
	if err != nil {
		v.fail(err)
		return v.fallbackGet(key)
	}
	rep, err := v.c.Do(ctx, "GET", pk)
	if err != nil {
		v.fail(err)
		return v.fallbackGet(key)
	}
	v.ok()
	if rep.Nil {
		v.misses.Add(1)
		return nil, false
	}
	out, err := decodeValue([]byte(rep.Str))
	if err != nil {
		v.misses.Add(1) // stored by a kernel with other types (an upgrade): a miss, overwritten by the next Set
		return nil, false
	}
	v.hits.Add(1)
	return out, true
}

func (v *Valkey) fallbackGet(key string) (any, bool) {
	if v.fallback == nil {
		v.misses.Add(1)
		return nil, false
	}
	val, ok := v.fallback.Get(key)
	if ok {
		v.hits.Add(1)
	} else {
		v.misses.Add(1)
	}
	return val, ok
}

func (v *Valkey) Set(key string, val any, ttl time.Duration) {
	if !v.up() {
		if v.fallback != nil {
			v.fallback.Set(key, val, ttl)
		}
		return
	}
	buf, err := encodeValue(val)
	if err != nil || len(buf) > MaxValue {
		v.skipped.Add(1)
		if err != nil && !v.skipLogged.Swap(true) {
			v.Log("cache: a value is not stored in valkey (%v); register its type with cache.Register", err)
		}
		return
	}
	if ttl <= 0 || ttl > MaxTTL {
		ttl = MaxTTL
	}
	ctx, cancel := v.ctx()
	defer cancel()
	pk, err := v.physical(ctx, key)
	if err == nil {
		_, err = v.c.Do(ctx, "SET", pk, buf, "PX", max(ttl.Milliseconds(), 1))
	}
	if err != nil {
		v.fail(err)
		if v.fallback != nil {
			v.fallback.Set(key, val, ttl)
		}
		return
	}
	v.ok()
}

func (v *Valkey) Delete(key string) {
	if v.fallback != nil {
		v.fallback.Delete(key)
	}
	if !v.up() {
		return
	}
	ctx, cancel := v.ctx()
	defer cancel()
	pk, err := v.physical(ctx, key)
	if err == nil {
		_, err = v.c.Do(ctx, "DEL", pk)
	}
	if err != nil {
		v.fail(err)
		return
	}
	v.ok()
}

func (v *Valkey) DeletePrefix(prefix string) {
	if v.fallback != nil {
		v.fallback.DeletePrefix(prefix)
	}
	if !v.up() {
		return
	}
	ctx, cancel := v.ctx()
	defer cancel()
	if _, err := v.c.Do(ctx, "INCR", v.scopeOf(prefix)); err != nil {
		v.fail(err)
		return
	}
	v.ok()
}

func (v *Valkey) Stats() Stats {
	st := Stats{Driver: "valkey", OK: v.up(), Hits: v.hits.Load(), Misses: v.misses.Load(), Skipped: v.skipped.Load()}
	if v.down.Load() {
		st.OK = false
		st.Error = "unreachable: see the server log"
		if v.fallback != nil {
			st.Fallback = true
			st.Keys = v.fallback.Stats().Keys
		}
	}
	return st
}

// Check pings Valkey now (start-up and the status page), updating the state.
func (v *Valkey) Check(ctx context.Context) error {
	if err := v.c.Ping(ctx); err != nil {
		v.fail(err)
		return err
	}
	v.ok()
	return nil
}
