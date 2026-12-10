package server

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Contract 0134 §6: GET /api/v1/patches and MCP rangka_patches list the installed units' patches in run order with
// this org's record; whoever may propose changes reads them, the assistant too, a sales rep does not.
func TestPatchesAPI(t *testing.T) {
	e := newEnv(t, false, func(apps, site string) {
		writeTree(t, filepath.Join(apps, "crm", "patches"), map[string]string{
			"b_prospek.rk": patchHead + "name: b_prospek\nsince: 0.1.0\nlabel: {id: Rapikan prospek}\nsteps:\n  - {find_all: lead, where: \"lead_name == ''\", as: rows}\n",
			"a_peluang.rk": patchHead + "name: a_peluang\nsince: 0.1.0\nsteps:\n  - {find_all: deal, where: \"deal_name == ''\", as: rows}\n",
		})
	})
	e.login()
	// kopi-senja was seeded with both patches present: recorded as applied without running (baseline)
	list := e.must(200, "GET", "/api/v1/patches", nil).JSON["patches"].([]any)
	if len(list) != 2 || get(list, 0, "name") != "a_peluang" || get(list, 1, "name") != "b_prospek" || get(list, 1, "unit") != "crm" ||
		get(list, 1, "file") != "apps/crm/patches/b_prospek.rk" || get(list, 1, "label", "id") != "Rapikan prospek" || get(list, 0, "baseline") != true || get(list, 0, "applied_at") == nil {
		t.Fatalf("patches %v", list)
	}
	if _, err := e.s.DB.Exec(pg.WithOrg(context.Background(), ""), "delete from rk_data_patches where patch = 'b_prospek'"); err != nil {
		t.Fatal(err)
	}
	list = e.must(200, "GET", "/api/v1/patches", nil).JSON["patches"].([]any)
	if get(list, 1, "applied_at") != nil || get(list, 1, "baseline") != false {
		t.Fatalf("pending patch %v", get(list, 1))
	}
	rest := map[string]any{"patches": list}
	ai := assistantEnv(t, e, 10*time.Minute)
	for who, m := range map[string]*env{"assistant": ai, "person": e} {
		if got := call(m, "rangka_patches", nil); !sameJSON(t, got, rest) {
			t.Fatalf("%s: rangka_patches = %v\nGET /patches = %v", who, got, rest)
		}
	}
	if r := ai.do("GET", "/api/v1/patches", nil); r.Status != 200 {
		t.Fatalf("assistant GET /patches: %d %s", r.Status, r.Body)
	}
	rep := repEnv(t, e)
	if r := rep.do("GET", "/api/v1/patches", nil); r.Status != 403 || get(r.JSON, "error", "code") != "forbidden" {
		t.Fatalf("sales_rep: %d %s", r.Status, r.Body)
	}
	res := rpc(rep, 3, "tools/call", map[string]any{"name": "rangka_patches", "arguments": map[string]any{}})
	if res["isError"] != true || get(res, "structuredContent", "error", "code") != "forbidden" {
		t.Fatalf("sales_rep MCP: %v", res)
	}
	anon := &env{t: t, ts: e.ts}
	if r := anon.do("GET", "/api/v1/patches", nil); r.Status != 401 {
		t.Fatalf("anonymous: %d", r.Status)
	}
}
