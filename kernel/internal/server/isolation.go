package server

import (
	"context"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// SiteString is a string value of system.rk ("" when unset).
func SiteString(reg *meta.Registry, path string) string {
	v, _ := reg.SystemConfig(path).(string)
	return v
}

func sysString(reg *meta.Registry, path string) string { return SiteString(reg, path) }

// isolationEvery is how often rangka serve provisions organisations created since the last pass (contract 0160 §5).
const isolationEvery = 30 * time.Second

// isolationLoop provisions new organisations (a sign-up, a sandbox) in schema and database mode: every
// isolationEvery, each organisation of rk_orgs without its partitions gets them and its rows move in. In shared mode
// it reads the mode once a pass and does nothing.
func (s *Server) isolationLoop(ctx context.Context) {
	if s.Cfg.RequestOnly { // a request-only kernel writes nothing outside requests (contract 0040 §2)
		return
	}
	t := time.NewTicker(isolationEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.provisionNewOrgs(ctx)
		}
	}
}

// provisionNewOrgs is one pass of isolationLoop.
func (s *Server) provisionNewOrgs(ctx context.Context) {
	ctx = pg.WithOrg(ctx, "")
	st, err := store.IsolationOf(ctx, s.DB)
	if err != nil || !st.Partitioned() {
		return
	}
	r, err := s.DB.Query(ctx, "select count(*) from rk_orgs o where o.id <> '' and not exists (select 1 from rk_isolation_orgs i where i.org_id = o.id)")
	if err != nil || r.Rows[0][0].(int64) == 0 {
		return
	}
	if err := store.ReconcileIsolation(ctx, s.DB, s.Engine.Reg()); err != nil && ctx.Err() == nil {
		s.Cfg.Logf("isolation: %v", err)
	}
}
