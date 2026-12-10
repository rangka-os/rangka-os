package server

import (
	"context"
	"errors"

	"github.com/rangka-os/rangka-os/kernel/internal/connectors"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/jsrt"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Sandboxed scripts (contract 0108): the server gives the engine its connector runtime and the queue its "script"
// jobs (async after_* runs and schedule slots).

// setScripts wires scripts into the engine and the queue. cacheDir is wazero's compilation cache (0108 A3).
func (s *Server) setScripts(cacheDir string) {
	e := s.Engine
	e.Scripts.CacheDir = cacheDir
	e.Scripts.Connector = func(ctx context.Context, org, connector, action string, input map[string]any) (any, error) {
		ctx = pg.WithOrg(ctx, org)
		if env, err := callEnvironment(ctx, s.DB, e.Reg(), org, connector); err == nil && env != "" {
			ctx = connectors.WithEnvironment(ctx, env)
		}
		return s.Connectors.Call(ctx, org, connector, action, input)
	}
	e.Scripts.Scrubber = func(ctx context.Context, org string, names []string) func(string) string {
		var all []*connectors.Scrubber
		for _, n := range names {
			sc, err := s.Connectors.Scrubber(pg.WithOrg(ctx, org), org, n)
			if err == nil && sc != nil {
				all = append(all, sc)
			}
		}
		return func(text string) string {
			for _, sc := range all {
				text = sc.String(text)
			}
			return text
		}
	}
	s.Queue.Handlers[engine.ScriptJobKind] = s.runScriptJob
	if s.Changes != nil { // the change-set preview compiles each changed script with this kernel's build
		s.Changes.ScriptCheck = func(ctx context.Context, src string) (int, string, error) {
			rt, err := e.ScriptRuntime(ctx)
			if err != nil {
				return 0, "", err
			}
			err = rt.Check(ctx, src)
			var se *jsrt.ScriptError
			if errors.As(err, &se) {
				return se.Line, se.Message, nil
			}
			return 0, "", err
		}
	}
}

// runScriptJob runs one queued script run. Inside a tick the run never outlives it (contract 0040 §3); an async
// run's retry waits 1 min, 10 min, then 1 h (contract 0108 §6).
func (s *Server) runScriptJob(ctx context.Context, j *jobs.Job) (any, error) {
	sj := engine.ScriptJob{ID: j.ID, Org: j.Org, Args: j.Args, Attempt: j.Attempt, MaxAttempts: j.MaxAttempts}
	if dl, ok := jobs.TickDeadline(ctx); ok {
		sj.Deadline = dl
	}
	out, err := s.Engine.RunScriptJob(ctx, sj)
	var retry *engine.ScriptRetry
	if errors.As(err, &retry) {
		return nil, &jobs.RetryAfter{After: retry.After, Err: retry.Err}
	}
	return out, err
}

// pruneScriptRuns drops script runs past their 14 days (contract 0108 §7), a batch per chore.
func (s *Server) pruneScriptRuns(ctx context.Context) {
	if _, err := store.PruneScriptRuns(pg.WithOrg(ctx, ""), s.DB, s.Engine.Now(), 5000); err != nil && ctx.Err() == nil {
		s.Cfg.Logf("scripts: prune runs: %v", err)
	}
}
