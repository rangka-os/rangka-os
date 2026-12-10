// Package telemetry is the kernel's metrics and traces (contract 0131 §3, §4): a small metrics registry that the
// Prometheus endpoint (GET /metrics) prints in the text exposition format, and an OTLP/HTTP exporter that pushes
// spans and the same metrics as OTLP JSON when the operator turns it on in the environment.
//
// It has no dependency outside the standard library. The OpenTelemetry Go SDK would bring a dozen modules (and
// gRPC through the OTLP exporters) into a kernel that needs a counter, a histogram and a span; OTLP/HTTP with JSON
// bodies is part of the OTLP specification and every collector accepts it.
package telemetry

import (
	"context"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Metric types.
const (
	TypeCounter   = "counter"
	TypeGauge     = "gauge"
	TypeHistogram = "histogram"
)

// DurationBuckets are the default histogram bounds for durations, in seconds.
var DurationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}

// Sample is one value of a collected (gauge or counter function) metric.
type Sample struct {
	Labels []string // values, in the order of the metric's label names
	Value  float64
}

// Registry holds the metrics of a kernel process.
type Registry struct {
	mu      sync.Mutex
	fams    []*family
	started time.Time
}

// NewRegistry makes an empty registry.
func NewRegistry() *Registry { return &Registry{started: time.Now()} }

type family struct {
	name, help, typ string
	labels          []string
	buckets         []float64
	collect         func(ctx context.Context) []Sample

	mu     sync.Mutex
	series map[string]*series
}

type series struct {
	labels []string
	value  float64  // counter
	counts []uint64 // histogram: per bucket (not cumulative), plus +Inf last
	sum    float64
	count  uint64
}

func (r *Registry) add(f *family) *family {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, x := range r.fams {
		if x.name == f.name {
			return x
		}
	}
	f.series = map[string]*series{}
	r.fams = append(r.fams, f)
	return f
}

// Counter is a monotonic counter with labels.
type Counter struct{ f *family }

// Counter registers (or returns the registered) counter name.
func (r *Registry) Counter(name, help string, labels ...string) *Counter {
	return &Counter{f: r.add(&family{name: name, help: help, typ: TypeCounter, labels: labels})}
}

// Add adds v (≥ 0) to the series of the label values. Missing values are "".
func (c *Counter) Add(v float64, values ...string) {
	if c == nil || v < 0 {
		return
	}
	s := c.f.get(values)
	c.f.mu.Lock()
	s.value += v
	c.f.mu.Unlock()
}

// Inc adds 1.
func (c *Counter) Inc(values ...string) { c.Add(1, values...) }

// Histogram counts observations into buckets.
type Histogram struct{ f *family }

// Histogram registers (or returns the registered) histogram name with upper bounds buckets (ascending).
func (r *Registry) Histogram(name, help string, buckets []float64, labels ...string) *Histogram {
	return &Histogram{f: r.add(&family{name: name, help: help, typ: TypeHistogram, labels: labels, buckets: buckets})}
}

// Observe records v in the series of the label values.
func (h *Histogram) Observe(v float64, values ...string) {
	if h == nil || math.IsNaN(v) {
		return
	}
	s := h.f.get(values)
	i := sort.SearchFloat64s(h.f.buckets, v) // the first bound ≥ v; len = +Inf
	h.f.mu.Lock()
	s.counts[i]++
	s.sum += v
	s.count++
	h.f.mu.Unlock()
}

// Gauge registers a gauge whose samples collect returns at each read (a scrape or an OTLP push).
func (r *Registry) Gauge(name, help string, labels []string, collect func(ctx context.Context) []Sample) {
	r.add(&family{name: name, help: help, typ: TypeGauge, labels: labels, collect: collect})
}

// CounterFunc registers a counter whose samples collect returns at each read.
func (r *Registry) CounterFunc(name, help string, labels []string, collect func(ctx context.Context) []Sample) {
	r.add(&family{name: name, help: help, typ: TypeCounter, labels: labels, collect: collect})
}

func (f *family) get(values []string) *series {
	vals := make([]string, len(f.labels))
	copy(vals, values)
	key := strings.Join(vals, "\xff")
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.series[key]
	if s == nil {
		s = &series{labels: vals}
		if f.typ == TypeHistogram {
			s.counts = make([]uint64, len(f.buckets)+1)
		}
		f.series[key] = s
	}
	return s
}

// point is one series as read: a counter or gauge value, or a histogram's buckets.
type point struct {
	labels []string
	value  float64
	counts []uint64 // histogram, not cumulative, +Inf last
	sum    float64
	count  uint64
}

type snapshot struct {
	name, help, typ string
	labels          []string
	buckets         []float64
	points          []point
}

// read copies every family's current values, collecting the function metrics, in registration order and with the
// series of each family sorted by label values.
func (r *Registry) read(ctx context.Context) []snapshot {
	r.mu.Lock()
	fams := append([]*family(nil), r.fams...)
	r.mu.Unlock()
	out := make([]snapshot, 0, len(fams))
	for _, f := range fams {
		sn := snapshot{name: f.name, help: f.help, typ: f.typ, labels: f.labels, buckets: f.buckets}
		if f.collect != nil {
			for _, s := range f.collect(ctx) {
				vals := make([]string, len(f.labels))
				copy(vals, s.Labels)
				sn.points = append(sn.points, point{labels: vals, value: s.Value})
			}
		} else {
			f.mu.Lock()
			for _, s := range f.series {
				p := point{labels: s.labels, value: s.value, sum: s.sum, count: s.count}
				if s.counts != nil {
					p.counts = append([]uint64(nil), s.counts...)
				}
				sn.points = append(sn.points, p)
			}
			f.mu.Unlock()
		}
		sort.Slice(sn.points, func(i, j int) bool {
			return strings.Join(sn.points[i].labels, "\xff") < strings.Join(sn.points[j].labels, "\xff")
		})
		out = append(out, sn)
	}
	return out
}

// WritePrometheus writes every metric in the Prometheus text exposition format (version 0.0.4).
func (r *Registry) WritePrometheus(ctx context.Context, w io.Writer) error {
	var b strings.Builder
	for _, f := range r.read(ctx) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", f.name, escapeHelp(f.help), f.name, f.typ)
		for _, p := range f.points {
			if f.typ != TypeHistogram {
				fmt.Fprintf(&b, "%s%s %s\n", f.name, labelText(f.labels, p.labels, "", ""), num(p.value))
				continue
			}
			var cum uint64
			for i, bound := range f.buckets {
				cum += p.counts[i]
				fmt.Fprintf(&b, "%s_bucket%s %d\n", f.name, labelText(f.labels, p.labels, "le", num(bound)), cum)
			}
			cum += p.counts[len(f.buckets)]
			fmt.Fprintf(&b, "%s_bucket%s %d\n", f.name, labelText(f.labels, p.labels, "le", "+Inf"), cum)
			fmt.Fprintf(&b, "%s_sum%s %s\n", f.name, labelText(f.labels, p.labels, "", ""), num(p.sum))
			fmt.Fprintf(&b, "%s_count%s %d\n", f.name, labelText(f.labels, p.labels, "", ""), p.count)
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func labelText(names, values []string, extraName, extraValue string) string {
	if len(names) == 0 && extraName == "" {
		return ""
	}
	parts := make([]string, 0, len(names)+1)
	for i, n := range names {
		parts = append(parts, n+`="`+escapeLabel(values[i])+`"`)
	}
	if extraName != "" {
		parts = append(parts, extraName+`="`+extraValue+`"`)
	}
	return "{" + strings.Join(parts, ",") + "}"
}

var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
var helpEscaper = strings.NewReplacer(`\`, `\\`, "\n", `\n`)

func escapeLabel(s string) string { return labelEscaper.Replace(s) }
func escapeHelp(s string) string  { return helpEscaper.Replace(s) }

func num(v float64) string {
	switch {
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	case math.IsNaN(v):
		return "NaN"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}
