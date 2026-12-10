package telemetry

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"sync"
	"time"
)

// Span kinds (OTLP SpanKind).
const (
	KindInternal = 1
	KindServer   = 2
	KindConsumer = 5
)

// Span is one timed operation. A nil *Span (tracing off, or not sampled) ignores every call.
type Span struct {
	traceID [16]byte
	spanID  [8]byte
	parent  [8]byte
	name    string
	kind    int
	start   time.Time
	end     time.Time

	mu        sync.Mutex
	attrs     []attr
	errored   bool
	statusMsg string
	ended     bool
	exp       *Exporter
}

type attr struct {
	key string
	val any // string, int64, float64 or bool
}

type spanKey struct{}

// SpanFrom returns the span on ctx, or nil.
func SpanFrom(ctx context.Context) *Span {
	s, _ := ctx.Value(spanKey{}).(*Span)
	return s
}

// TraceID is the hex trace id of the span on ctx, or "".
func TraceID(ctx context.Context) string {
	if s := SpanFrom(ctx); s != nil {
		return hex.EncodeToString(s.traceID[:])
	}
	return ""
}

// TraceID is the span's hex trace id ("" for nil).
func (s *Span) TraceID() string {
	if s == nil {
		return ""
	}
	return hex.EncodeToString(s.traceID[:])
}

// Set adds an attribute: a string, an integer, a float or a bool (anything else is printed as a string).
func (s *Span) Set(key string, v any) {
	if s == nil {
		return
	}
	switch x := v.(type) {
	case int:
		v = int64(x)
	case int64, float64, bool, string:
	default:
		return
	}
	s.mu.Lock()
	s.attrs = append(s.attrs, attr{key, v})
	s.mu.Unlock()
}

// Fail marks the span failed with a message (already redacted by the caller when it may hold data).
func (s *Span) Fail(msg string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.errored, s.statusMsg = true, msg
	s.mu.Unlock()
}

// End ends the span and hands it to the exporter; a second End does nothing.
func (s *Span) End() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended, s.end = true, time.Now()
	s.mu.Unlock()
	s.exp.enqueue(s)
}

// Tracer starts spans for an exporter. A nil Tracer (OTLP off) starts none.
type Tracer struct {
	exp    *Exporter
	sample float64 // 0 < sample ≤ 1: the share of new traces kept
}

// Start begins a span under the span on ctx, else under the W3C traceparent (an incoming request's), else a new
// trace. It returns ctx carrying the span. A new trace is kept with the tracer's sample ratio; a child follows its
// parent's decision.
func (t *Tracer) Start(ctx context.Context, name string, kind int, traceparent string) (context.Context, *Span) {
	if t == nil || t.exp == nil {
		return ctx, nil
	}
	s := &Span{name: name, kind: kind, start: time.Now(), exp: t.exp}
	if p := SpanFrom(ctx); p != nil {
		s.traceID, s.parent = p.traceID, p.spanID
	} else if tid, pid, sampled, ok := ParseTraceparent(traceparent); ok {
		if !sampled {
			return ctx, nil
		}
		s.traceID, s.parent = tid, pid
	} else {
		_, _ = rand.Read(s.traceID[:])
		if !keep(s.traceID, t.sample) {
			return ctx, nil
		}
	}
	_, _ = rand.Read(s.spanID[:])
	return context.WithValue(ctx, spanKey{}, s), s
}

// keep is the TraceIdRatioBased decision: the trace's low 8 bytes below the ratio's share of the range.
func keep(id [16]byte, ratio float64) bool {
	if ratio >= 1 {
		return true
	}
	if ratio <= 0 {
		return false
	}
	return binary.BigEndian.Uint64(id[8:])>>1 < uint64(ratio*float64(uint64(1)<<63))
}

// ParseTraceparent reads a W3C traceparent header (version 00): trace id, parent span id and the sampled flag.
func ParseTraceparent(h string) (trace [16]byte, parent [8]byte, sampled bool, ok bool) {
	parts := strings.Split(strings.TrimSpace(h), "-")
	if len(parts) < 4 || len(parts[0]) != 2 || parts[0] == "ff" || len(parts[1]) != 32 || len(parts[2]) != 16 || len(parts[3]) != 2 {
		return trace, parent, false, false
	}
	if parts[0] == "00" && len(parts) != 4 {
		return trace, parent, false, false
	}
	t, err1 := hex.DecodeString(parts[1])
	p, err2 := hex.DecodeString(parts[2])
	f, err3 := hex.DecodeString(parts[3])
	if err1 != nil || err2 != nil || err3 != nil || strings.Trim(parts[1], "0") == "" || strings.Trim(parts[2], "0") == "" {
		return trace, parent, false, false
	}
	copy(trace[:], t)
	copy(parent[:], p)
	return trace, parent, f[0]&1 == 1, true
}
