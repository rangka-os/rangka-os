package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPrometheusText(t *testing.T) {
	r := NewRegistry()
	c := r.Counter("rangka_x_total", "Things done.\nTwo lines.", "kind")
	c.Inc("a")
	c.Add(2, `we"ird\`)
	c.Add(-1, "a") // ignored
	h := r.Histogram("rangka_d_seconds", "Durations.", []float64{0.1, 1}, "route")
	h.Observe(0.05, "GET /x")
	h.Observe(0.1, "GET /x") // a bound is ≤
	h.Observe(3, "GET /x")
	r.Gauge("rangka_g", "A gauge.", nil, func(context.Context) []Sample { return []Sample{{Value: 7}} })
	if r.Counter("rangka_x_total", "again").f != c.f {
		t.Fatal("registering a name twice returns the first")
	}
	var b bytes.Buffer
	if err := r.WritePrometheus(context.Background(), &b); err != nil {
		t.Fatal(err)
	}
	want := `# HELP rangka_x_total Things done.\nTwo lines.
# TYPE rangka_x_total counter
rangka_x_total{kind="a"} 1
rangka_x_total{kind="we\"ird\\"} 2
# HELP rangka_d_seconds Durations.
# TYPE rangka_d_seconds histogram
rangka_d_seconds_bucket{route="GET /x",le="0.1"} 2
rangka_d_seconds_bucket{route="GET /x",le="1"} 2
rangka_d_seconds_bucket{route="GET /x",le="+Inf"} 3
rangka_d_seconds_sum{route="GET /x"} 3.15
rangka_d_seconds_count{route="GET /x"} 3
# HELP rangka_g A gauge.
# TYPE rangka_g gauge
rangka_g 7
`
	if b.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", b.String(), want)
	}
}

func TestTraceparent(t *testing.T) {
	tid, pid, sampled, ok := ParseTraceparent("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	if !ok || !sampled || tid[0] != 0x4b || pid[7] != 0xb7 {
		t.Fatalf("valid header: %x %x %v %v", tid, pid, sampled, ok)
	}
	if _, _, s, ok := ParseTraceparent("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-00"); !ok || s {
		t.Fatal("not sampled")
	}
	for _, bad := range []string{"", "00-xyz-00f067aa0ba902b7-01", "00-00000000000000000000000000000000-00f067aa0ba902b7-01",
		"00-4bf92f3577b34da6a3ce929d0e0e4736-0000000000000000-01", "ff-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01-extra"} {
		if _, _, _, ok := ParseTraceparent(bad); ok {
			t.Errorf("accepted %q", bad)
		}
	}
	var lo, hi [16]byte
	for i := range hi {
		hi[i] = 0xff
	}
	if !keep(lo, 0.5) || keep(hi, 0.5) || !keep(hi, 1) || keep(lo, 0) {
		t.Fatal("ratio sampling")
	}
}

func TestConfigFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if _, ok, note, err := ConfigFromEnv(env(nil), ""); ok || err != nil || note != "" {
		t.Fatal("off by default")
	}
	cfg, ok, _, err := ConfigFromEnv(env(map[string]string{EnvEndpoint: "https://otel.example.test:4318/", EnvHeaders: "x-api-key=abc%20def, x-team = ops"}), "")
	if !ok || err != nil || cfg.Endpoint != "https://otel.example.test:4318" || cfg.Headers["x-api-key"] != "abc def" || cfg.Headers["x-team"] != "ops" ||
		!cfg.Traces || !cfg.Metrics || cfg.Sample != 1 {
		t.Fatalf("%+v %v %v", cfg, ok, err)
	}
	cfg, ok, _, _ = ConfigFromEnv(env(map[string]string{EnvOTel: "http://collector:4318", EnvSignals: "metrics", EnvSample: "0.25"}), "")
	if !ok || cfg.Endpoint != "http://collector:4318" || cfg.Traces || !cfg.Metrics || cfg.Sample != 0.25 {
		t.Fatalf("OTEL_ fallback: %+v", cfg)
	}
	// system.rk counts only as a ${VAR} reference
	cfg, ok, _, _ = ConfigFromEnv(env(map[string]string{"MY_OTLP": "http://c:4318"}), "${MY_OTLP}")
	if !ok || cfg.Endpoint != "http://c:4318" {
		t.Fatalf("system.rk reference: %+v %v", cfg, ok)
	}
	if _, ok, note, _ := ConfigFromEnv(env(nil), "http://literal:4318"); ok || !strings.Contains(note, "literal") {
		t.Fatalf("a literal turned export on: %v %q", ok, note)
	}
	for _, bad := range []map[string]string{
		{EnvEndpoint: "ftp://x"}, {EnvEndpoint: "http://u:p@x"}, {EnvEndpoint: "http://x?q=1"},
		{EnvEndpoint: "http://x", EnvSample: "2"}, {EnvEndpoint: "http://x", EnvSignals: "logs"}, {EnvEndpoint: "http://x", EnvHeaders: "novalue"},
	} {
		if _, ok, _, err := ConfigFromEnv(env(bad), ""); ok || err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

type collector struct {
	mu     sync.Mutex
	bodies map[string][]map[string]any
	hdr    http.Header
}

func (c *collector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	c.mu.Lock()
	c.bodies[r.URL.Path] = append(c.bodies[r.URL.Path], m)
	c.hdr = r.Header.Clone()
	c.mu.Unlock()
	w.WriteHeader(200)
}

// The exporter speaks OTLP/HTTP JSON: spans with hex ids under resourceSpans, metrics under resourceMetrics, the
// configured headers on every request.
func TestExporterSendsOTLPJSON(t *testing.T) {
	col := &collector{bodies: map[string][]map[string]any{}}
	ts := httptest.NewServer(col)
	defer ts.Close()
	tel := New("v-test")
	x := NewExporter(Config{Endpoint: ts.URL, Headers: map[string]string{"x-api-key": "k"}, Traces: true, Metrics: true, Sample: 1, Version: "v-test"}, tel.Reg)
	tel.UseExporter(x)
	x.Start(context.Background())
	ctx, parent := tel.StartSpan(context.Background(), "GET /x", KindServer, "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	parent.Set("http.response.status_code", 500)
	parent.Fail("Internal Server Error")
	_, child := tel.StartSpan(ctx, "flow kirim", KindInternal, "")
	child.End()
	parent.End()
	parent.End() // a second End is ignored
	tel.JobDone("call", "completed", 20*time.Millisecond)
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	x.Shutdown(sctx)
	cancel()

	col.mu.Lock()
	defer col.mu.Unlock()
	if col.hdr.Get("x-api-key") != "k" || col.hdr.Get("Content-Type") != "application/json" {
		t.Fatalf("headers %v", col.hdr)
	}
	traces := col.bodies["/v1/traces"]
	if len(traces) != 1 {
		t.Fatalf("trace posts %d", len(traces))
	}
	rs := traces[0]["resourceSpans"].([]any)[0].(map[string]any)
	attrs, _ := json.Marshal(rs["resource"])
	if !strings.Contains(string(attrs), `"service.name"`) || !strings.Contains(string(attrs), `"v-test"`) {
		t.Fatalf("resource %s", attrs)
	}
	spans := rs["scopeSpans"].([]any)[0].(map[string]any)["spans"].([]any)
	if len(spans) != 2 {
		t.Fatalf("spans %v", spans)
	}
	c, p := spans[0].(map[string]any), spans[1].(map[string]any)
	if p["traceId"] != "4bf92f3577b34da6a3ce929d0e0e4736" || p["parentSpanId"] != "00f067aa0ba902b7" || p["kind"].(float64) != KindServer ||
		p["status"].(map[string]any)["code"].(float64) != 2 {
		t.Fatalf("parent span %v", p)
	}
	if c["traceId"] != p["traceId"] || c["parentSpanId"] != p["spanId"] || len(c["spanId"].(string)) != 16 {
		t.Fatalf("child span %v / %v", c, p)
	}
	metrics := col.bodies["/v1/metrics"]
	if len(metrics) != 1 {
		t.Fatalf("metric posts %d", len(metrics))
	}
	mb, _ := json.Marshal(metrics[0])
	for _, want := range []string{`"rangka_job_runs_total"`, `"isMonotonic":true`, `"aggregationTemporality":2`, `"explicitBounds"`, `"rangka_build_info"`, `"gauge"`} {
		if !strings.Contains(string(mb), want) {
			t.Errorf("metrics body lacks %s: %s", want, mb)
		}
	}
}

// A full buffer drops spans and counts them; it never blocks the caller. A failing collector is counted too.
func TestExporterDropsAndCountsFailures(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer ts.Close()
	tel := New("v")
	x := NewExporter(Config{Endpoint: ts.URL, Traces: true, Sample: 1}, tel.Reg)
	tel.UseExporter(x)
	for i := 0; i < spanBuffer+3; i++ { // not started: nothing drains the buffer
		_, s := tel.StartSpan(context.Background(), "s", KindInternal, "")
		s.End()
	}
	x.Flush(context.Background())
	var b bytes.Buffer
	_ = tel.Reg.WritePrometheus(context.Background(), &b)
	if !strings.Contains(b.String(), "rangka_otlp_spans_dropped_total 3") || !strings.Contains(b.String(), `rangka_otlp_export_failures_total{signal="traces"}`) {
		t.Fatalf("counters:\n%s", b.String())
	}
}

func TestOffIsSilent(t *testing.T) {
	var tel *Telemetry
	ctx, s := tel.StartSpan(context.Background(), "x", KindServer, "")
	s.Set("k", 1)
	s.Fail("x")
	s.End()
	tel.JobDone("k", "completed", time.Second)
	if s != nil || TraceID(ctx) != "" {
		t.Fatal("no telemetry, no span")
	}
	on := New("v")
	if _, s := on.StartSpan(context.Background(), "x", KindServer, ""); s != nil {
		t.Fatal("no exporter, no span")
	}
	var x *Exporter
	x.Start(context.Background())
	x.Shutdown(context.Background())
	x.Flush(context.Background())
}

// The middleware counts by route pattern (never the raw path), puts the pattern back on the request logx.HTTP sees,
// and skips the duration of event streams.
func TestHTTPMiddleware(t *testing.T) {
	tel := New("v")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/r/{model}/{name}", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	mux.HandleFunc("GET /boom", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(500)
		_, _ = w.Write([]byte(`{"error":{"code":"internal","message":"db down"}}`))
	})
	var outerPattern string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tel.HTTP(mux, nil).ServeHTTP(w, r)
		outerPattern = r.Pattern
	})
	ts := httptest.NewServer(h)
	defer ts.Close()
	for _, p := range []string{"/api/v1/r/sales.order/SO-0001", "/boom", "/nowhere"} {
		res, err := http.Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if p == "/api/v1/r/sales.order/SO-0001" && outerPattern != "GET /api/v1/r/{model}/{name}" {
			t.Fatalf("outer request pattern %q", outerPattern)
		}
	}
	var b bytes.Buffer
	_ = tel.Reg.WritePrometheus(context.Background(), &b)
	out := b.String()
	for _, want := range []string{
		`rangka_http_requests_total{method="GET",route="GET /api/v1/r/{model}/{name}",code="204"} 1`,
		`rangka_http_requests_total{method="GET",route="GET /boom",code="500"} 1`,
		`rangka_http_requests_total{method="GET",route="unmatched",code="404"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}
	if strings.Contains(out, "SO-0001") {
		t.Fatal("raw path in the metrics")
	}
	rec := &recorder{ResponseWriter: httptest.NewRecorder()}
	rec.WriteHeader(502)
	_, _ = rec.Write([]byte(`{"error":{"code":"upstream","message":"gateway"}}`))
	if c, m := rec.errorBody(); c != "upstream" || m != "gateway" {
		t.Fatalf("error body %q %q", c, m)
	}
}
