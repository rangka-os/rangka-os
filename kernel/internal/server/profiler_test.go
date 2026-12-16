package server

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// flushProfiler waits until the profiler stored every recorded request.
func (e *env) flushProfiler() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	e.s.API.Profiler.Flush(ctx)
}

// Contract 0155: the owner records the organisation's requests; a member's requests are recorded too, with their
// route, status and statements, never a value; the profiler's own routes are not.
func TestProfilerRecordsRequests(t *testing.T) {
	e := newEnv(t, false, nil)
	e.login()
	if e.s.API.Profiler.Active() {
		t.Fatal("nothing records before a start")
	}
	// another instance hears of a start through the realtime channel
	told := make(chan store.Event, 4)
	prev := e.s.Hub.OnProfile
	e.s.Hub.OnProfile = func(ev store.Event) { told <- ev; prev(ev) }

	e.must(400, "POST", "/api/v1/system/profiles", map[string]any{"minutes": 31})
	e.must(400, "POST", "/api/v1/system/profiles", map[string]any{"minutes": 2.5})
	e.must(400, "POST", "/api/v1/system/profiles", map[string]any{"minutes": "5"})
	rec := e.must(201, "POST", "/api/v1/system/profiles", map[string]any{"minutes": 5}).JSON
	id := fmt.Sprint(rec["id"])
	if rec["state"] != "running" || rec["started_by"] != "ceo@saga.co.id" || !e.s.API.Profiler.Active() {
		t.Fatalf("started %v", rec)
	}
	select {
	case ev := <-told:
		if ev.Type != "profile" || ev.Org != "kopi-senja" || ev.ID != id {
			t.Fatalf("event %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no profile event reached the hub")
	}
	e.must(409, "POST", "/api/v1/system/profiles", nil)

	const secret = "Molen-Rahasia-9137"
	e.must(201, "POST", "/api/v1/r/sales_invoice", map[string]any{"customer": "CUST-0012", "outlet": "OUT-01", "buyer_name": secret,
		"items": []any{map[string]any{"item": "BRG-0044", "qty": 1}}})
	e.must(200, "GET", "/api/v1/r/sales_invoice?limit=5", nil)
	if _, err := auth.EnsureUser(context.Background(), e.s.DB, "rep@kopisenja.id", "Sales", "rahasia-123", "kopi-senja", "sales_rep", "USR-003"); err != nil {
		t.Fatal(err)
	}
	rep := e.userEnv("rep@kopisenja.id", "rahasia-123")
	rep.must(200, "GET", "/api/v1/meta", nil)
	e.must(404, "GET", "/api/v1/r/sales_invoice/NOPE-1", nil)
	e.flushProfiler()

	// the member is no owner: every route is refused
	rep.must(403, "GET", "/api/v1/system/profiles", nil)
	rep.must(403, "POST", "/api/v1/system/profiles", nil)
	rep.must(403, "GET", "/api/v1/system/profiles/"+id, nil)
	rep.must(403, "POST", "/api/v1/system/profiles/"+id+"/stop", nil)

	g := e.must(200, "GET", "/api/v1/system/profiles/"+id, nil).JSON
	routes := map[string]map[string]any{}
	for _, r := range g["routes"].([]any) {
		m := r.(map[string]any)
		routes[fmt.Sprint(m["method"], " ", m["route"])] = m
	}
	for _, want := range []string{"POST POST /api/v1/r/{model}", "GET GET /api/v1/r/{model}", "GET GET /api/v1/meta", "GET GET /api/v1/r/{model}/{name}"} {
		if routes[want] == nil {
			t.Errorf("route %s not recorded: %v", want, routes)
		}
	}
	for k := range routes {
		if strings.Contains(k, "/system/profiles") || strings.Contains(k, "/auth/login") {
			t.Errorf("recorded %s", k)
		}
	}
	if len(g["statements"].([]any)) == 0 {
		t.Fatal("no statements")
	}
	// no value reaches the stored rows; the statements are there, with their placeholders
	all := fmt.Sprint(e.scalar("select string_agg(statements::text || route || actor, ' ') from rk_profile_requests"))
	if strings.Contains(all, secret) || strings.Contains(all, "rahasia-123") || !strings.Contains(all, "$1") {
		t.Fatalf("stored rows: %.2000s", all)
	}
	reqs := e.must(200, "GET", "/api/v1/system/profiles/"+id+"/requests?sort=newest&limit=50", nil).JSON
	data := reqs["data"].([]any)
	if int(reqs["total"].(float64)) != len(data) || len(data) < 4 {
		t.Fatalf("requests %v", reqs)
	}
	var created, notFound, member map[string]any
	for _, r := range data {
		m := r.(map[string]any)
		switch {
		case m["route"] == "POST /api/v1/r/{model}":
			created = m
		case m["route"] == "GET /api/v1/r/{model}/{name}":
			notFound = m
		case m["actor"] == "rep@kopisenja.id":
			member = m
		}
	}
	if created == nil || created["status"] != float64(201) || created["sql_count"].(float64) < 2 || created["duration_ms"].(float64) <= 0 || created["statements"] != nil {
		t.Fatalf("created %v", created)
	}
	if notFound == nil || notFound["status"] != float64(404) || member == nil {
		t.Fatalf("404 %v, member %v", notFound, member)
	}
	one := e.must(200, "GET", fmt.Sprintf("/api/v1/system/profiles/%s/requests/%v", id, created["id"]), nil).JSON
	stmts := one["statements"].([]any)
	if len(stmts) == 0 || float64(len(stmts)) > created["sql_count"].(float64) {
		t.Fatalf("statements %v", stmts)
	}
	hasBegin := false
	for i, s := range stmts {
		m := s.(map[string]any)
		if m["seq"].(float64) <= 0 || (i > 0 && m["seq"].(float64) <= stmts[i-1].(map[string]any)["seq"].(float64)) {
			t.Fatalf("order %v", stmts)
		}
		if m["sql"] == "begin" {
			hasBegin = true
		}
	}
	if !hasBegin {
		t.Error("a create runs in a transaction: begin is a statement")
	}
	got := e.must(200, "GET", "/api/v1/system/profiles/"+id+"/requests?route="+strings.ReplaceAll("POST /api/v1/r/{model}", " ", "%20"), nil).JSON
	if len(got["data"].([]any)) != 1 {
		t.Fatalf("route filter %v", got)
	}
	e.must(400, "GET", "/api/v1/system/profiles/"+id+"/requests?sort=random", nil)
	e.must(400, "GET", "/api/v1/system/profiles/"+id+"/requests?limit=0", nil)
	e.must(400, "GET", "/api/v1/system/profiles/"+id+"/requests?min_ms=x", nil)
	e.must(404, "GET", "/api/v1/system/profiles/999999", nil)
	e.must(404, "GET", "/api/v1/system/profiles/abc/requests", nil)
	e.must(404, "GET", "/api/v1/system/profiles/"+id+"/requests/999999", nil)

	// a running recording is not deleted; stop, then delete
	e.must(409, "DELETE", "/api/v1/system/profiles/"+id, nil)
	st := e.must(200, "POST", "/api/v1/system/profiles/"+id+"/stop", nil).JSON
	if st["state"] != "ended" || st["stop_reason"] != "stopped" || e.s.API.Profiler.Active() {
		t.Fatalf("stopped %v", st)
	}
	n := e.scalar("select requests from rk_profiles where id = " + id)
	e.must(200, "GET", "/api/v1/r/sales_invoice?limit=1", nil)
	e.flushProfiler()
	if e.scalar("select requests from rk_profiles where id = "+id) != n {
		t.Fatal("recorded after the stop")
	}
	list := e.must(200, "GET", "/api/v1/system/profiles", nil).JSON
	if list["running"] != nil || len(list["data"].([]any)) != 1 || list["limits"].(map[string]any)["max_minutes"] != float64(30) {
		t.Fatalf("list %v", list)
	}
	kinds := fmt.Sprint(e.scalar("select string_agg(kind, ',' order by id) from rk_audit where kind like 'profile.%'"))
	if kinds != "profile.started,profile.stopped" {
		t.Fatalf("audit %s", kinds)
	}
	e.must(204, "DELETE", "/api/v1/system/profiles/"+id, nil)
	if e.scalar("select count(*) from rk_profile_requests") != int64(0) {
		t.Fatal("requests left after delete")
	}
	e.must(404, "DELETE", "/api/v1/system/profiles/"+id, nil)
}

// Another organisation's recording does not record this one's requests, and this organisation cannot see it.
func TestProfilerOtherOrg(t *testing.T) {
	e := newEnv(t, false, nil)
	e.login()
	r, err := e.s.API.Profiler.Start(context.Background(), "toko-lain", "boss@toko.id", 5)
	if err != nil {
		t.Fatal(err)
	}
	if !e.s.API.Profiler.Active() {
		t.Fatal("toko-lain records")
	}
	e.must(200, "GET", "/api/v1/r/sales_invoice?limit=1", nil)
	e.flushProfiler()
	if n := e.scalar("select count(*) from rk_profile_requests"); n != int64(0) {
		t.Fatalf("kopi-senja's requests recorded under toko-lain: %v", n)
	}
	e.must(404, "GET", fmt.Sprintf("/api/v1/system/profiles/%d", r.ID), nil)
	e.must(404, "POST", fmt.Sprintf("/api/v1/system/profiles/%d/stop", r.ID), nil)
	if l := e.must(200, "GET", "/api/v1/system/profiles", nil).JSON; len(l["data"].([]any)) != 0 || l["running"] != nil {
		t.Fatalf("list %v", l)
	}
}
