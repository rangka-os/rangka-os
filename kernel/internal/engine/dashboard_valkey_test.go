package engine

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/cache"
	"github.com/rangka-os/rangka-os/kernel/internal/valkey"
	"github.com/rangka-os/rangka-os/kernel/internal/valkey/valkeytest"
)

// Contract 0136 §2: a dashboard served from the Valkey cache is the dashboard computed, with the same Go types (the
// export and the PDF read them with type assertions), and a write on another instance drops it. valkeytest is the
// in-repo RESP server.
func TestDashboardValkeyCache(t *testing.T) {
	e, owner := approvalSetupFiles(t, map[string]string{"sales/dashboards/saringan.rk": strings.Replace(filtersDash, "filters:", "cache: 5m\nfilters:", 1)}, "")
	srv := valkeytest.New(t)
	opt, _ := valkey.ParseURL(srv.URL())
	c := valkey.New(opt)
	defer c.Close()
	vc := cache.NewValkey(c, "rangka:cache:", nil)
	vc.Log = t.Logf
	e.Cache = vc
	other := cache.NewValkey(c, "rangka:cache:", nil) // a second kernel instance on the same Valkey
	ctx := context.Background()
	f := DashFilter{Period: 90, Outlet: "OUT-01"}
	first, cached, err := e.DashboardFiltered(ctx, owner, "saringan", f)
	if err != nil || cached {
		t.Fatalf("first: cached=%v %v", cached, err)
	}
	second, cached, err := e.DashboardFiltered(ctx, owner, "saringan", f)
	if err != nil || !cached {
		t.Fatalf("second: cached=%v %v (skipped %d)", cached, err, e.Cache.Stats().Skipped)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("the cached dashboard differs:\n%#v\n%#v", first, second)
	}
	if st := e.Cache.Stats(); st.Skipped != 0 || st.Hits != 1 {
		t.Fatalf("stats %+v", st)
	}
	// a write on the other instance drops this org's dashboards for both
	other.DeletePrefix("dash:" + owner.Org + ":")
	if _, cached, _ := e.DashboardFiltered(ctx, owner, "saringan", f); cached {
		t.Fatal("served after another instance's write")
	}
	// and a write through the engine does too
	if _, cached, _ := e.DashboardFiltered(ctx, owner, "saringan", f); !cached {
		t.Fatal("not cached again")
	}
	if _, err := e.Create(ctx, owner, "customer", map[string]any{"customer_name": "Baru"}); err != nil {
		t.Fatal(err)
	}
	if _, cached, _ := e.DashboardFiltered(ctx, owner, "saringan", f); cached {
		t.Fatal("served after a write")
	}
}
