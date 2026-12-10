package telemetry

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Environment of the OTLP exporter (contract 0131 §4). Export is off unless an endpoint is set.
const (
	EnvEndpoint   = "RANGKA_OTLP_ENDPOINT"        // base URL; /v1/traces and /v1/metrics are appended
	EnvHeaders    = "RANGKA_OTLP_HEADERS"         // key=value,key2=value2 (values percent-decoded)
	EnvSample     = "RANGKA_OTLP_TRACES_SAMPLE"   // 0..1, the share of new traces exported; default 1
	EnvSignals    = "RANGKA_OTLP_SIGNALS"         // traces,metrics (default both)
	EnvOTel       = "OTEL_EXPORTER_OTLP_ENDPOINT" // read when RANGKA_OTLP_ENDPOINT is unset
	EnvOTelHeader = "OTEL_EXPORTER_OTLP_HEADERS"  // read when RANGKA_OTLP_HEADERS is unset
)

// Config is the exporter's settings.
type Config struct {
	Endpoint        string // base URL, no trailing slash
	Headers         map[string]string
	Sample          float64
	Traces, Metrics bool
	Service         string // service.name
	Version         string // service.version
	Instance        string // service.instance.id
	Interval        time.Duration
	Client          *http.Client
}

var envRef = regexp.MustCompile(`^\$\{([A-Z][A-Z0-9_]*)\}$`)

// ConfigFromEnv reads the exporter's settings. systemValue is system.rk observability.otlp_endpoint: it counts only as
// a ${VAR} reference, read from the environment, so export stays something the operator turns on; a literal is
// ignored and reported in note. ok is false when export is off (no endpoint).
func ConfigFromEnv(getenv func(string) string, systemValue string) (cfg Config, ok bool, note string, err error) {
	ep := strings.TrimSpace(getenv(EnvEndpoint))
	if ep == "" {
		ep = strings.TrimSpace(getenv(EnvOTel))
	}
	if ep == "" && systemValue != "" {
		if m := envRef.FindStringSubmatch(systemValue); m != nil {
			ep = strings.TrimSpace(getenv(m[1]))
		} else {
			note = "system.rk observability.otlp_endpoint is a literal; the kernel reads it only as a ${VAR} reference, so OTLP export stays off"
		}
	}
	if ep == "" {
		return cfg, false, note, nil
	}
	u, perr := url.Parse(ep)
	if perr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return cfg, false, note, fmt.Errorf("%s: an http or https base URL without credentials, query or fragment is needed", EnvEndpoint)
	}
	cfg.Endpoint = strings.TrimRight(u.String(), "/")
	hv := getenv(EnvHeaders)
	if hv == "" {
		hv = getenv(EnvOTelHeader)
	}
	if cfg.Headers, err = parseHeaders(hv); err != nil {
		return cfg, false, note, err
	}
	cfg.Sample = 1
	if s := strings.TrimSpace(getenv(EnvSample)); s != "" {
		f, perr := strconv.ParseFloat(s, 64)
		if perr != nil || f < 0 || f > 1 {
			return cfg, false, note, fmt.Errorf("%s: a number from 0 to 1 is needed", EnvSample)
		}
		cfg.Sample = f
	}
	cfg.Traces, cfg.Metrics = true, true
	if s := strings.TrimSpace(getenv(EnvSignals)); s != "" {
		cfg.Traces, cfg.Metrics = false, false
		for _, p := range strings.Split(s, ",") {
			switch strings.TrimSpace(p) {
			case "traces":
				cfg.Traces = true
			case "metrics":
				cfg.Metrics = true
			case "":
			default:
				return cfg, false, note, fmt.Errorf("%s: %q is not traces or metrics", EnvSignals, p)
			}
		}
	}
	return cfg, cfg.Traces || cfg.Metrics, note, nil
}

// parseHeaders reads key=value pairs separated by commas (the OTEL_EXPORTER_OTLP_HEADERS format).
func parseHeaders(s string) (map[string]string, error) {
	out := map[string]string{}
	for _, p := range strings.Split(s, ",") {
		if strings.TrimSpace(p) == "" {
			continue
		}
		k, v, ok := strings.Cut(p, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" || strings.ContainsAny(k, " \t\r\n:") {
			return nil, fmt.Errorf("%s: %q is not key=value", EnvHeaders, strings.TrimSpace(k))
		}
		dv, err := url.PathUnescape(strings.TrimSpace(v))
		if err != nil || strings.ContainsAny(dv, "\r\n") {
			return nil, fmt.Errorf("%s: the value of %s is not valid", EnvHeaders, k)
		}
		out[k] = dv
	}
	return out, nil
}

// Exporter batches spans and pushes them, and the registry's metrics, to an OTLP/HTTP endpoint as JSON. Spans wait
// in a bounded buffer; when it is full a span is dropped and counted, so a slow collector never slows a request.
type Exporter struct {
	cfg     Config
	reg     *Registry
	spans   chan *Span
	dropped *Counter
	failed  *Counter
	sent    *Counter
	stop    chan struct{}
	done    chan struct{}
	once    sync.Once
	start   time.Time
	running atomic.Bool
}

const (
	spanBuffer = 4096
	spanBatch  = 512
	spanFlush  = 5 * time.Second
)

// NewExporter makes an exporter for cfg; reg holds the metrics it pushes and its own counters.
func NewExporter(cfg Config, reg *Registry) *Exporter {
	if cfg.Interval <= 0 {
		cfg.Interval = time.Minute
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: 10 * time.Second}
	}
	if cfg.Service == "" {
		cfg.Service = "rangka-kernel"
	}
	return &Exporter{cfg: cfg, reg: reg, spans: make(chan *Span, spanBuffer), stop: make(chan struct{}), done: make(chan struct{}), start: time.Now(),
		dropped: reg.Counter("rangka_otlp_spans_dropped_total", "Spans dropped because the export buffer was full."),
		failed:  reg.Counter("rangka_otlp_export_failures_total", "OTLP exports that failed, by signal.", "signal"),
		sent:    reg.Counter("rangka_otlp_spans_exported_total", "Spans the OTLP endpoint accepted.")}
}

// MetricsOn reports whether the exporter pushes metrics.
func (x *Exporter) MetricsOn() bool { return x != nil && x.cfg.Metrics }

// Tracer returns the tracer of the exporter (nil when traces are off).
func (x *Exporter) Tracer() *Tracer {
	if x == nil || !x.cfg.Traces {
		return nil
	}
	return &Tracer{exp: x, sample: x.cfg.Sample}
}

func (x *Exporter) enqueue(s *Span) {
	if x == nil {
		return
	}
	select {
	case x.spans <- s:
	default:
		x.dropped.Inc()
	}
}

// Start runs the exporter in a goroutine until ctx ends or Shutdown is called.
func (x *Exporter) Start(ctx context.Context) {
	if x == nil || !x.running.CompareAndSwap(false, true) {
		return
	}
	go x.run(ctx)
}

// run sends batches until ctx ends or Shutdown is called, then flushes what is left.
func (x *Exporter) run(ctx context.Context) {
	defer close(x.done)
	spanTick := time.NewTicker(spanFlush)
	defer spanTick.Stop()
	metricTick := time.NewTicker(x.cfg.Interval)
	defer metricTick.Stop()
	var batch []*Span
	flush := func(ctx context.Context) {
		if len(batch) > 0 {
			x.sendSpans(ctx, batch)
			batch = nil
		}
	}
	for {
		select {
		case s := <-x.spans:
			batch = append(batch, s)
			if len(batch) >= spanBatch {
				flush(ctx)
			}
		case <-spanTick.C:
			flush(ctx)
		case <-metricTick.C:
			if x.cfg.Metrics {
				x.sendMetrics(ctx)
			}
		case <-ctx.Done():
			x.drain(&batch)
			fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			flush(fctx)
			cancel()
			return
		case <-x.stop:
			x.drain(&batch)
			fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			flush(fctx)
			if x.cfg.Metrics {
				x.sendMetrics(fctx)
			}
			cancel()
			return
		}
	}
}

func (x *Exporter) drain(batch *[]*Span) {
	for {
		select {
		case s := <-x.spans:
			*batch = append(*batch, s)
		default:
			return
		}
	}
}

// Shutdown flushes the buffered spans and the metrics once more and stops Run; it waits at most until ctx ends.
func (x *Exporter) Shutdown(ctx context.Context) {
	if x == nil || !x.running.Load() {
		return
	}
	x.once.Do(func() { close(x.stop) })
	select {
	case <-x.done:
	case <-ctx.Done():
	}
}

// Flush sends the buffered spans now (a request-only kernel calls it after a tick, before its process is frozen).
func (x *Exporter) Flush(ctx context.Context) {
	if x == nil {
		return
	}
	var batch []*Span
	x.drain(&batch)
	for len(batch) > 0 {
		n := min(len(batch), spanBatch)
		x.sendSpans(ctx, batch[:n])
		batch = batch[n:]
	}
}

func kv(key string, v any) map[string]any {
	var val map[string]any
	switch x := v.(type) {
	case string:
		val = map[string]any{"stringValue": x}
	case int64:
		val = map[string]any{"intValue": strconv.FormatInt(x, 10)}
	case float64:
		val = map[string]any{"doubleValue": x}
	case bool:
		val = map[string]any{"boolValue": x}
	default:
		val = map[string]any{"stringValue": fmt.Sprint(x)}
	}
	return map[string]any{"key": key, "value": val}
}

func (x *Exporter) resource() map[string]any {
	attrs := []any{kv("service.name", x.cfg.Service), kv("telemetry.sdk.language", "go"), kv("telemetry.sdk.name", "rangka-kernel")}
	if x.cfg.Version != "" {
		attrs = append(attrs, kv("service.version", x.cfg.Version))
	}
	if x.cfg.Instance != "" {
		attrs = append(attrs, kv("service.instance.id", x.cfg.Instance))
	}
	return map[string]any{"attributes": attrs}
}

func (x *Exporter) scope() map[string]any {
	return map[string]any{"name": "github.com/rangka-os/rangka-os/kernel", "version": x.cfg.Version}
}

func nanos(t time.Time) string { return strconv.FormatInt(t.UnixNano(), 10) }

// spansBody is the ExportTraceServiceRequest of spans, in the OTLP JSON encoding (ids as hex).
func (x *Exporter) spansBody(spans []*Span) map[string]any {
	out := make([]any, 0, len(spans))
	for _, s := range spans {
		s.mu.Lock()
		attrs := make([]any, 0, len(s.attrs))
		for _, a := range s.attrs {
			attrs = append(attrs, kv(a.key, a.val))
		}
		m := map[string]any{"traceId": hex.EncodeToString(s.traceID[:]), "spanId": hex.EncodeToString(s.spanID[:]), "name": s.name,
			"kind": s.kind, "startTimeUnixNano": nanos(s.start), "endTimeUnixNano": nanos(s.end), "attributes": attrs}
		if s.parent != ([8]byte{}) {
			m["parentSpanId"] = hex.EncodeToString(s.parent[:])
		}
		if s.errored {
			m["status"] = map[string]any{"code": 2, "message": s.statusMsg}
		} else {
			m["status"] = map[string]any{"code": 0}
		}
		s.mu.Unlock()
		out = append(out, m)
	}
	return map[string]any{"resourceSpans": []any{map[string]any{"resource": x.resource(),
		"scopeSpans": []any{map[string]any{"scope": x.scope(), "spans": out}}}}}
}

// metricsBody is the ExportMetricsServiceRequest of the registry: counters as cumulative monotonic sums, gauges as
// gauges, histograms as cumulative explicit-bucket histograms.
func (x *Exporter) metricsBody(ctx context.Context) map[string]any {
	now, start := nanos(time.Now()), nanos(x.reg.started)
	var ms []any
	for _, f := range x.reg.read(ctx) {
		if len(f.points) == 0 {
			continue
		}
		pts := make([]any, 0, len(f.points))
		for _, p := range f.points {
			attrs := make([]any, 0, len(f.labels))
			for i, n := range f.labels {
				attrs = append(attrs, kv(n, p.labels[i]))
			}
			dp := map[string]any{"attributes": attrs, "timeUnixNano": now}
			switch f.typ {
			case TypeHistogram:
				counts := make([]string, len(p.counts))
				for i, c := range p.counts {
					counts[i] = strconv.FormatUint(c, 10)
				}
				dp["startTimeUnixNano"], dp["count"], dp["sum"], dp["bucketCounts"], dp["explicitBounds"] = start, strconv.FormatUint(p.count, 10), p.sum, counts, f.buckets
			case TypeCounter:
				dp["startTimeUnixNano"], dp["asDouble"] = start, p.value
			default:
				dp["asDouble"] = p.value
			}
			pts = append(pts, dp)
		}
		m := map[string]any{"name": f.name, "description": f.help}
		switch f.typ {
		case TypeHistogram:
			m["histogram"] = map[string]any{"aggregationTemporality": 2, "dataPoints": pts}
		case TypeCounter:
			m["sum"] = map[string]any{"aggregationTemporality": 2, "isMonotonic": true, "dataPoints": pts}
		default:
			m["gauge"] = map[string]any{"dataPoints": pts}
		}
		ms = append(ms, m)
	}
	return map[string]any{"resourceMetrics": []any{map[string]any{"resource": x.resource(),
		"scopeMetrics": []any{map[string]any{"scope": x.scope(), "metrics": ms}}}}}
}

func (x *Exporter) sendSpans(ctx context.Context, spans []*Span) {
	if err := x.post(ctx, "/v1/traces", x.spansBody(spans)); err != nil {
		x.failed.Inc("traces")
		return
	}
	x.sent.Add(float64(len(spans)))
}

func (x *Exporter) sendMetrics(ctx context.Context) {
	if err := x.post(ctx, "/v1/metrics", x.metricsBody(ctx)); err != nil {
		x.failed.Inc("metrics")
	}
}

// post sends one export request; a 2xx answer is success (a partial_success body is not inspected).
func (x *Exporter) post(ctx context.Context, path string, body any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, x.cfg.Endpoint+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range x.cfg.Headers {
		req.Header.Set(k, v)
	}
	res, err := x.cfg.Client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	if res.StatusCode/100 != 2 {
		return errors.New("otlp: " + res.Status)
	}
	return nil
}
