package server

import (
	"context"
	"strconv"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/profiler"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// setupProfiler wires the request profiler (contract 0155): the API records with it, a start or stop is told to every
// instance over the realtime channel, and the recordings running now are loaded.
func (s *Server) setupProfiler(ctx context.Context, logf func(string, ...any)) {
	p := profiler.New(s.DB, s.Cfg.Now, logf)
	p.Notify = func(ctx context.Context, org string, id int64) {
		if err := store.Notify(pg.WithOrg(ctx, org), s.DB, store.Event{Type: "profile", Org: org, ID: strconv.FormatInt(id, 10)}); err != nil {
			logf("profiler: tell the other instances: %v", err)
		}
	}
	s.Hub.OnProfile = func(ev store.Event) {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			p.Changed(ctx, ev.Org)
		}()
	}
	s.API.Profiler = p
	lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := p.Load(lctx); err != nil {
		logf("profiler: load running recordings: %v", err)
	}
}

// closeProfiler stores what is queued (at most 5 seconds) and shuts the process's gate.
func (s *Server) closeProfiler() {
	if s.API == nil || s.API.Profiler == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.API.Profiler.Flush(ctx)
	s.API.Profiler.Close()
}
