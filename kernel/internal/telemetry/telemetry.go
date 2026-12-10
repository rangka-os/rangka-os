package telemetry

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/errlog"
	"github.com/rangka-os/rangka-os/kernel/internal/logx"
)

// Telemetry is a kernel process's metrics registry, its kernel instruments and, when OTLP is on, its exporter and
// tracer. A nil *Telemetry records nothing.
type Telemetry struct {
	Reg      *Registry
	Exporter *Exporter // nil = OTLP off
	Tracer   *Tracer   // nil = traces off

	httpRequests *Counter
	httpDuration *Histogram
	jobRuns      *Counter
	jobDuration  *Histogram
	errors       *Counter
	errorsDrop   *Counter
	scriptRuns   *Counter
	scriptCPU    *Histogram
}

// New makes the registry with the kernel's own instruments and the process gauges (version is build info).
func New(version string) *Telemetry {
	r := NewRegistry()
	t := &Telemetry{Reg: r,
		httpRequests: r.Counter("rangka_http_requests_total", "HTTP requests served, by method, route pattern and status code.", "method", "route", "code"),
		httpDuration: r.Histogram("rangka_http_request_duration_seconds", "Time to answer an HTTP request (event streams and upgraded connections left out).", DurationBuckets, "method", "route"),
		jobRuns:      r.Counter("rangka_job_runs_total", "Queue job runs, by kind and outcome (completed, retryable, discarded, deferred).", "kind", "outcome"),
		jobDuration:  r.Histogram("rangka_job_duration_seconds", "Time a queue job run took, by kind.", DurationBuckets, "kind"),
		errors:       r.Counter("rangka_errors_total", "Entries written to the error log, by source (http, flow, job, script).", "source"),
		errorsDrop:   r.Counter("rangka_errors_dropped_total", "Error log entries dropped by the per-process budget."),
		scriptRuns:   r.Counter("rangka_script_runs_total", "Sandboxed script runs (contract 0108), by trigger (event, async, api, schedule) and outcome (ok, failed, limit).", "trigger", "outcome"),
		scriptCPU:    r.Histogram("rangka_script_cpu_seconds", "Script time of a sandboxed script run, by trigger.", DurationBuckets, "trigger"),
	}
	r.Gauge("rangka_build_info", "The kernel's version; the value is always 1.", []string{"version", "go_version"}, func(context.Context) []Sample {
		return []Sample{{Labels: []string{version, runtime.Version()}, Value: 1}}
	})
	r.Gauge("process_start_time_seconds", "Start time of the process since the Unix epoch, in seconds.", nil, func(context.Context) []Sample {
		return []Sample{{Value: float64(r.started.UnixNano()) / 1e9}}
	})
	r.Gauge("go_goroutines", "Number of goroutines that currently exist.", nil, func(context.Context) []Sample {
		return []Sample{{Value: float64(runtime.NumGoroutine())}}
	})
	r.Gauge("go_memstats_heap_alloc_bytes", "Bytes of allocated heap objects.", nil, func(context.Context) []Sample {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return []Sample{{Value: float64(m.HeapAlloc)}}
	})
	return t
}

// UseExporter turns OTLP export on with x.
func (t *Telemetry) UseExporter(x *Exporter) {
	if t == nil || x == nil {
		return
	}
	t.Exporter, t.Tracer = x, x.Tracer()
}

// ErrorCaptured counts an error log entry (errlog.Recorder.OnCapture).
func (t *Telemetry) ErrorCaptured(source string) {
	if t != nil {
		t.errors.Inc(source)
	}
}

// ErrorDropped counts a dropped error log entry (errlog.Recorder.OnDrop).
func (t *Telemetry) ErrorDropped() {
	if t != nil {
		t.errorsDrop.Inc()
	}
}

// ScriptRun records a sandboxed script run's outcome and script time (contract 0108).
func (t *Telemetry) ScriptRun(trigger, outcome string, cpu time.Duration) {
	if t == nil {
		return
	}
	t.scriptRuns.Inc(trigger, outcome)
	t.scriptCPU.Observe(cpu.Seconds(), trigger)
}

// JobDone records a job run's outcome and duration.
func (t *Telemetry) JobDone(kind, outcome string, d time.Duration) {
	if t == nil {
		return
	}
	t.jobRuns.Inc(kind, outcome)
	t.jobDuration.Observe(d.Seconds(), kind)
}

// StartSpan starts a span when traces are on (else ctx, nil). The span's trace id is put on the context's log fields
// (trace_id), so log lines and error log entries name it.
func (t *Telemetry) StartSpan(ctx context.Context, name string, kind int, traceparent string) (context.Context, *Span) {
	if t == nil || t.Tracer == nil {
		return ctx, nil
	}
	ctx, s := t.Tracer.Start(ctx, name, kind, traceparent)
	if s != nil {
		ctx = logx.With(ctx, slog.String("trace_id", s.TraceID()))
	}
	return ctx, s
}

// HTTP measures every request (count and duration by route pattern), traces it when traces are on, and enters a
// request that answers 5xx or panics in the error log of the organisation it acted for (errlog.SetCaller), unless
// something below captured already. It must sit inside logx.HTTP, whose request id it reads.
func (t *Telemetry) HTTP(next http.Handler, errs *errlog.Recorder) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ctx := errlog.Track(r.Context())
		ctx, span := t.StartSpan(ctx, r.Method, KindServer, r.Header.Get("traceparent"))
		inner := r.WithContext(ctx)
		rec := &recorder{ResponseWriter: w}
		defer func() {
			p := recover()
			r.Pattern = inner.Pattern // ServeMux set it on the request it served; logx.HTTP reads it from ours
			route := inner.Pattern
			if route == "" {
				route = "unmatched"
			}
			status := rec.statusCode()
			if p != nil && p != http.ErrAbortHandler {
				status = http.StatusInternalServerError
			}
			if t != nil {
				t.httpRequests.Inc(r.Method, route, strconv.Itoa(status))
				if !rec.hijacked && !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
					t.httpDuration.Observe(time.Since(start).Seconds(), r.Method, route)
				}
			}
			if span != nil {
				span.name = r.Method + " " + strings.TrimPrefix(route, r.Method+" ")
				span.Set("http.request.method", r.Method)
				span.Set("http.route", route)
				span.Set("http.response.status_code", status)
				if id := logx.RequestID(ctx); id != "" {
					span.Set("rangka.request_id", id)
				}
				if status >= 500 {
					span.Fail(http.StatusText(status))
				}
				span.End()
			}
			if (status >= 500 || p != nil && p != http.ErrAbortHandler) && !errlog.Captured(ctx) {
				code, msg := rec.errorBody()
				if p != nil {
					code, msg = "panic", fmt.Sprintf("panic: %v", p)
				}
				if msg == "" {
					msg = http.StatusText(status)
				}
				errs.Capture(ctx, errlog.Entry{Source: errlog.SourceHTTP, Kind: route, Code: code, Message: msg, Status: status})
			}
			if p != nil {
				panic(p)
			}
		}()
		next.ServeHTTP(rec, inner)
	})
}

// recorder notes the status and keeps the start of a 5xx body (its error message); Flush and Hijack keep working.
type recorder struct {
	http.ResponseWriter
	status   int
	hijacked bool
	body     []byte
}

const keepBody = 4096

func (w *recorder) WriteHeader(code int) {
	if w.status == 0 && code >= 200 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *recorder) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if w.status >= 500 && len(w.body) < keepBody {
		w.body = append(w.body, b[:min(len(b), keepBody-len(w.body))]...)
	}
	return w.ResponseWriter.Write(b)
}

func (w *recorder) statusCode() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

// errorBody reads {"error": {"code", "message"}} from the kept body.
func (w *recorder) errorBody() (code, msg string) {
	var b struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(w.body, &b) == nil {
		return b.Error.Code, b.Error.Message
	}
	return "", strings.TrimSpace(string(w.body))
}

func (w *recorder) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *recorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("telemetry: the response writer does not support hijacking")
	}
	w.hijacked = true
	return h.Hijack()
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *recorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }
