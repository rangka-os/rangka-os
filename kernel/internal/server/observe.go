package server

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/api"
	"github.com/rangka-os/rangka-os/kernel/internal/errlog"
	"github.com/rangka-os/rangka-os/kernel/internal/logx"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/telemetry"
)

// setupObservability wires the error log, the metrics and, when the operator turned it on in the environment, OTLP
// export (contract 0131). It runs in New once the engine, the queue and the hub exist.
func (s *Server) setupObservability(reg *meta.Registry, logf func(string, ...any)) {
	tel := telemetry.New(s.Cfg.Version)
	s.Tel = tel
	s.Errors = &errlog.Recorder{DB: s.DB, Log: logf, OnCapture: tel.ErrorCaptured, OnDrop: tel.ErrorDropped}
	s.Engine.Errors, s.Engine.Tel = s.Errors, tel
	s.Queue.Errors, s.Queue.Tel = s.Errors, tel

	tel.Reg.Gauge("rangka_jobs", "Queue jobs by state, in the whole installation.", []string{"state"}, func(ctx context.Context) []telemetry.Sample {
		ctx, cancel := context.WithTimeout(pg.WithOrg(ctx, ""), 2*time.Second)
		defer cancel()
		counts, err := s.Queue.Counts(ctx)
		if err != nil {
			return nil
		}
		out := make([]telemetry.Sample, 0, len(counts))
		for st, n := range counts {
			out = append(out, telemetry.Sample{Labels: []string{st}, Value: float64(n)})
		}
		return out
	})
	tel.Reg.Gauge("rangka_db_pool_connections", "Database pool connections, open and idle.", []string{"state"}, func(context.Context) []telemetry.Sample {
		open, idle := s.DB.Stats()
		return []telemetry.Sample{{Labels: []string{"open"}, Value: float64(open)}, {Labels: []string{"idle"}, Value: float64(idle)}}
	})
	tel.Reg.Gauge("rangka_realtime_connections", "Open realtime (event stream) connections.", nil, func(context.Context) []telemetry.Sample {
		return []telemetry.Sample{{Value: float64(s.Hub.Connections())}}
	})

	if tok := os.Getenv(api.MetricsTokenEnv); tok != "" {
		logx.RegisterSecret(tok)
		s.API.MetricsToken = tok
	}
	s.API.Telemetry = tel

	cfg, on, note, err := telemetry.ConfigFromEnv(os.Getenv, strCfg(reg, "observability.otlp_endpoint", ""))
	if note != "" {
		logf("observability: %s", note)
	}
	if err != nil {
		logf("observability: %v; OTLP export stays off", err)
		return
	}
	if !on {
		return
	}
	for _, v := range cfg.Headers {
		logx.RegisterSecret(v) // an ingest key in the headers never reaches a log line or the error log
	}
	cfg.Version = s.Cfg.Version
	cfg.Instance, _ = os.Hostname()
	x := telemetry.NewExporter(cfg, tel.Reg)
	tel.UseExporter(x)
	signals := []string{}
	if cfg.Traces {
		signals = append(signals, "traces")
	}
	if cfg.Metrics {
		signals = append(signals, "metrics")
	}
	logf("observability: OTLP export of %s on (sample %.2f)", strings.Join(signals, " and "), cfg.Sample)
	if s.Cfg.RequestOnly { // no Start: the exporter runs on its own and Close flushes it
		x.Start(context.Background())
	}
}

// applyLogLevel sets the structured logger's level from system.rk observability.log_level (contract 0131 §5).
func (s *Server) applyLogLevel(reg *meta.Registry) {
	if s.Cfg.LogLevel == nil {
		return
	}
	switch strCfg(reg, "observability.log_level", "info") {
	case "debug":
		s.Cfg.LogLevel.Set(slog.LevelDebug)
	case "warn":
		s.Cfg.LogLevel.Set(slog.LevelWarn)
	case "error":
		s.Cfg.LogLevel.Set(slog.LevelError)
	default:
		s.Cfg.LogLevel.Set(slog.LevelInfo)
	}
}

// shutdownTelemetry flushes the OTLP exporter (at most 5 seconds).
func (s *Server) shutdownTelemetry() {
	if s.Tel == nil || s.Tel.Exporter == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.Tel.Exporter.Shutdown(ctx)
}
