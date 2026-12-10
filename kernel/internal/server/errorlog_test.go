package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/errlog"
	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/logx"
)

// A flow that waits, then writes a ledger row: a run started by hand may not create ledger rows (contract 0026), so
// the queued rest fails when the worker resumes it.
const waitLedgerFlow = "# yaml-language-server: $schema=https://rangka-os.github.io/rangka-os/schema/0.5/flow.json\n" +
	"name: crew_ledger_wait\nlabel: {id: Catat setelah menunggu}\nsteps:\n" +
	"  - wait: 1m\n  - create: crew_ledger\n    set: {amount: \"event.amount\"}\n"

func newErrorLogEnv(t *testing.T, mutateSite func(site string)) (*env, *httptest.Server) {
	t.Helper()
	e := newEnv(t, false, func(apps, site string) {
		for p, c := range map[string]string{
			filepath.Join(apps, "crm", "models", "crew_ledger.rk"):      ledgerModel,
			filepath.Join(apps, "crm", "flows", "crew_ledger_later.rk"): ledgerFlow,
			filepath.Join(apps, "crm", "flows", "crew_ledger_wait.rk"):  waitLedgerFlow,
		} {
			if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if mutateSite != nil {
			mutateSite(site)
		}
	})
	e.login()
	// the served handler, as rangka serve has it: logx.HTTP gives each request its id, telemetry enters 5xx answers
	full := httptest.NewServer(e.s.httpHandler())
	t.Cleanup(full.Close)
	return e, full
}

// doFull sends a request through the full handler with e's cookies and an X-Request-Id.
func (e *env) doFull(ts *httptest.Server, method, path, requestID string, body any) *resp {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, ts.URL+path, rd)
	req.Header.Set("Content-Type", "application/json")
	if requestID != "" {
		req.Header.Set(logx.RequestIDHeader, requestID)
	}
	res, err := (&http.Client{Jar: e.jar}).Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	r := &resp{Status: res.StatusCode, Header: res.Header, Body: b}
	_ = json.Unmarshal(b, &r.JSON)
	return r
}

// errorGroups lists the error log with a query string.
func (e *env) errorGroups(query string) []any {
	e.t.Helper()
	return e.must(200, "GET", "/api/v1/system/errors"+query, nil).JSON["data"].([]any)
}

// The acceptance of rangka-os#397: a failing flow shows up in the error log with the request id, whether it failed
// inside the request or in a queued job that request started.
func TestFailingFlowInErrorLogWithRequestID(t *testing.T) {
	e, full := newErrorLogEnv(t, nil)

	// inline: the run fails in the request itself
	r := e.doFull(full, "POST", "/api/v1/flows/crew_ledger_later/run", "req-flow-inline-1", map[string]any{"amount": 5})
	if r.Status < 400 {
		t.Fatalf("manual ledger run = %d %s, want a failure", r.Status, r.Body)
	}
	if r.Header.Get(logx.RequestIDHeader) != "req-flow-inline-1" {
		t.Fatalf("request id echoed %q", r.Header.Get(logx.RequestIDHeader))
	}
	groups := e.errorGroups("?request_id=req-flow-inline-1")
	if len(groups) != 1 {
		t.Fatalf("groups for the request = %v", groups)
	}
	g := groups[0].(map[string]any)
	if g["source"] != "flow" || g["kind"] != "crew_ledger_later" || g["last_request_id"] != "req-flow-inline-1" || g["state"] != "open" {
		t.Fatalf("group %v", g)
	}
	detail := e.must(200, "GET", fmt.Sprintf("/api/v1/system/errors/%v", g["id"]), nil).JSON
	occ := detail["occurrences"].([]any)[0].(map[string]any)
	if occ["request_id"] != "req-flow-inline-1" || occ["flow"] != "crew_ledger_later" || occ["actor"] != "ceo@saga.co.id" {
		t.Fatalf("occurrence %v", occ)
	}
	if n := len(e.errorGroups("?source=http")); n != 0 {
		t.Fatalf("the failed flow is also an http entry (%d)", n)
	}

	// queued: the run waits, its job fails later under the id of the request that started it
	r = e.doFull(full, "POST", "/api/v1/flows/crew_ledger_wait/run", "req-flow-wait-1", map[string]any{"amount": 7})
	if r.Status != 200 {
		t.Fatalf("run = %d %s", r.Status, r.Body)
	}
	jobID := int64(r.JSON["waiting_job"].(float64))
	list := e.must(200, "GET", "/api/v1/system/jobs?request_id=req-flow-wait-1", nil).JSON["data"].([]any)
	if len(list) != 1 || int64(list[0].(map[string]any)["id"].(float64)) != jobID || list[0].(map[string]any)["request_id"] != "req-flow-wait-1" {
		t.Fatalf("jobs of the request = %v (job %d)", list, jobID)
	}
	e.sql("update rk_jobs set scheduled_at = now() where id = $1", jobID)
	deadline := time.Now().Add(10 * time.Second)
	for {
		if groups = e.errorGroups("?request_id=req-flow-wait-1"); len(groups) > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(groups) != 1 || groups[0].(map[string]any)["kind"] != "crew_ledger_wait" {
		t.Fatalf("groups after the job ran = %v", groups)
	}
	detail = e.must(200, "GET", fmt.Sprintf("/api/v1/system/errors/%v", groups[0].(map[string]any)["id"]), nil).JSON
	occ = detail["occurrences"].([]any)[0].(map[string]any)
	if occ["request_id"] != "req-flow-wait-1" || int64(occ["job_id"].(float64)) != jobID {
		t.Fatalf("job occurrence %v (job %d)", occ, jobID)
	}
	if n := len(e.errorGroups("?source=job")); n != 0 {
		t.Fatalf("the flow job's failure is also a job entry (%d)", n)
	}
	job := e.must(200, "GET", "/api/v1/system/jobs/"+strconv.FormatInt(jobID, 10), nil).JSON
	if job["request_id"] != "req-flow-wait-1" || len(job["errors"].([]any)) == 0 {
		t.Fatalf("job detail %v", job)
	}
}

// A request that answers 5xx or panics is an http entry in the organisation it acted for, with its request id; the
// error log never holds a registered secret, neither from a 5xx body nor from a job's error.
func TestHTTPFailuresAndSecretsInErrorLog(t *testing.T) {
	e, _ := newErrorLogEnv(t, nil)
	secret := "sk_live_errorlog_9f2c71d0a4"
	logx.RegisterSecret(secret)
	inner := http.NewServeMux()
	inner.HandleFunc("GET /x/fail", func(w http.ResponseWriter, r *http.Request) {
		errlog.SetCaller(r.Context(), "kopi-senja", "ceo@saga.co.id")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(502)
		_, _ = w.Write([]byte(`{"error":{"code":"upstream","message":"gateway refused key ` + secret + ` for budi@example.com"}}`))
	})
	inner.HandleFunc("GET /x/panic", func(w http.ResponseWriter, r *http.Request) {
		errlog.SetCaller(r.Context(), "kopi-senja", "")
		panic("nil map in " + secret)
	})
	inner.HandleFunc("GET /x/anon", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) })
	var logs bytes.Buffer
	ts := httptest.NewServer(logx.HTTP(e.s.Tel.HTTP(inner, e.s.Errors), logx.NewJSON(&logs, slog.LevelInfo)))
	defer ts.Close()
	for path, rid := range map[string]string{"/x/fail": "req-5xx-1", "/x/panic": "req-panic-1", "/x/anon": "req-anon-1"} {
		req, _ := http.NewRequest("GET", ts.URL+path, nil)
		req.Header.Set(logx.RequestIDHeader, rid)
		if res, err := http.DefaultClient.Do(req); err == nil {
			res.Body.Close()
		}
	}
	groups := e.errorGroups("?source=http")
	if len(groups) != 2 {
		t.Fatalf("http groups %v (a request with no organisation is not stored)", groups)
	}
	byKind := map[string]map[string]any{}
	for _, g := range groups {
		byKind[g.(map[string]any)["kind"].(string)] = g.(map[string]any)
	}
	fail, pan := byKind["GET /x/fail"], byKind["GET /x/panic"]
	if fail == nil || fail["code"] != "upstream" || fail["last_request_id"] != "req-5xx-1" || pan == nil || pan["code"] != "panic" || pan["last_request_id"] != "req-panic-1" {
		t.Fatalf("groups %v", byKind)
	}
	occ := e.must(200, "GET", fmt.Sprintf("/api/v1/system/errors/%v", fail["id"]), nil).JSON["occurrences"].([]any)[0].(map[string]any)
	if int(occ["status"].(float64)) != 502 || occ["request_id"] != "req-5xx-1" {
		t.Fatalf("occurrence %v", occ)
	}

	// a job whose error carries the secret: the queue, the job monitor and the error log keep it redacted
	e.s.Queue.Handlers["test_secret"] = func(ctx context.Context, j *jobs.Job) (any, error) {
		return nil, &jobs.Permanent{Err: errors.New("upstream answered 401 for api_key=" + secret + " and " + secret)}
	}
	id, err := e.s.Queue.Enqueue(context.Background(), nil, "test_secret", "kopi-senja", nil, engine.EnqueueOpts{})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for e.scalar("select state from rk_jobs where id = $1", id) != "discarded" && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	jg := e.errorGroups("?source=job")
	if len(jg) != 1 || jg[0].(map[string]any)["kind"] != "test_secret" || jg[0].(map[string]any)["level"] != "error" {
		t.Fatalf("job groups %v", jg)
	}
	occ = e.must(200, "GET", fmt.Sprintf("/api/v1/system/errors/%v", jg[0].(map[string]any)["id"]), nil).JSON["occurrences"].([]any)[0].(map[string]any)
	if occ["request_id"] == "" || int64(occ["job_id"].(float64)) != id {
		t.Fatalf("a job queued by no request still has a request id: %v", occ)
	}
	stored := fmt.Sprint(e.scalar("select errors::text from rk_jobs where id = $1", id))
	all := fmt.Sprint(e.scalar("select string_agg(message, ' ') from rk_errors")) + fmt.Sprint(e.scalar("select string_agg(message, ' ') from rk_error_groups"))
	job := string(e.must(200, "GET", "/api/v1/system/jobs/"+strconv.FormatInt(id, 10), nil).Body)
	for where, text := range map[string]string{"rk_jobs.errors": stored, "error log": all, "job monitor": job} {
		if strings.Contains(text, secret) || strings.Contains(text, "budi@example.com") {
			t.Errorf("%s holds a secret: %s", where, text)
		}
	}
	if !strings.Contains(all, logx.Redacted) {
		t.Errorf("nothing was redacted: %s", all)
	}
}

// Only the owner reads and resolves the error log; resolving is audited and a new occurrence opens the group again.
func TestErrorLogOwnerOnlyAndResolve(t *testing.T) {
	e, full := newErrorLogEnv(t, nil)
	e.doFull(full, "POST", "/api/v1/flows/crew_ledger_later/run", "req-own-1", map[string]any{"amount": 1})
	groups := e.errorGroups("")
	if len(groups) != 1 {
		t.Fatalf("groups %v", groups)
	}
	id := fmt.Sprint(groups[0].(map[string]any)["id"])
	if _, err := auth.EnsureUser(context.Background(), e.s.DB, "rep@kopisenja.id", "Sales", "rahasia-123", "kopi-senja", "sales_rep", "USR-003"); err != nil {
		t.Fatal(err)
	}
	rep := e.userEnv("rep@kopisenja.id", "rahasia-123")
	rep.must(403, "GET", "/api/v1/system/errors", nil)
	rep.must(403, "GET", "/api/v1/system/errors/"+id, nil)
	rep.must(403, "POST", "/api/v1/system/errors/"+id+"/resolve", nil)
	e.must(400, "GET", "/api/v1/system/errors?source=nope", nil)
	e.must(404, "GET", "/api/v1/system/errors/999999", nil)
	e.must(404, "GET", "/api/v1/system/errors/abc", nil)

	g := e.must(200, "POST", "/api/v1/system/errors/"+id+"/resolve", nil).JSON
	if g["state"] != "resolved" || g["resolved_by"] != "ceo@saga.co.id" {
		t.Fatalf("resolved %v", g)
	}
	if n := len(e.errorGroups("?state=open")); n != 0 {
		t.Fatalf("open after resolve %d", n)
	}
	audit := string(e.must(200, "GET", "/api/v1/system/audit?kind=error.", nil).Body)
	if !strings.Contains(audit, "error.resolved") {
		t.Fatalf("audit %s", audit)
	}
	if g = e.must(200, "POST", "/api/v1/system/errors/"+id+"/reopen", nil).JSON; g["state"] != "open" {
		t.Fatalf("reopened %v", g)
	}
	e.must(200, "POST", "/api/v1/system/errors/"+id+"/resolve", nil)
	e.doFull(full, "POST", "/api/v1/flows/crew_ledger_later/run", "req-own-2", map[string]any{"amount": 2})
	g = e.must(200, "GET", "/api/v1/system/errors/"+id, nil).JSON
	if g["state"] != "open" || g["count"].(float64) != 2 || g["last_request_id"] != "req-own-2" {
		t.Fatalf("after a new occurrence %v", g)
	}
	st := e.must(200, "GET", "/api/v1/system/status", nil).JSON
	obs := get(st, "capabilities", "observability").(map[string]any)
	if obs["errors_open"].(float64) != 1 || obs["log_level"] != "info" || obs["metrics"] != false || get(obs, "otlp", "enabled") != false {
		t.Fatalf("observability %v", obs)
	}
}

// The job monitor's filters: state, kind, a search, paging with before, and the facets for the filter menus.
func TestJobMonitorFilters(t *testing.T) {
	e, _ := newErrorLogEnv(t, nil)
	ctx := context.Background()
	var ids []int64
	for i := 0; i < 5; i++ {
		kind := "monitor_a"
		if i%2 == 1 {
			kind = "monitor_b"
		}
		id, err := e.s.Queue.Enqueue(ctx, nil, kind, "kopi-senja", map[string]any{"n": i}, engine.EnqueueOpts{RunAt: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	e.sql("update rk_jobs set state = 'discarded', errors = '[{\"attempt\": 1, \"error\": \"gateway timeout xyz\"}]' where id = $1", ids[4])
	data := func(q string) (list []any, body map[string]any) {
		body = e.must(200, "GET", "/api/v1/system/jobs"+q, nil).JSON
		return body["data"].([]any), body
	}
	if l, _ := data("?kind=monitor_b"); len(l) != 2 {
		t.Fatalf("kind filter %v", l)
	}
	if l, _ := data("?state=discarded&kind=monitor_a"); len(l) != 1 || l[0].(map[string]any)["error"] != "gateway timeout xyz" {
		t.Fatalf("state filter %v", l)
	}
	if l, _ := data("?q=TIMEOUT"); len(l) != 1 {
		t.Fatalf("search %v", l)
	}
	l, body := data("?kind=monitor_a&limit=2")
	if len(l) != 2 || body["next"] == nil {
		t.Fatalf("page 1 %v next %v", l, body["next"])
	}
	l2, body2 := data(fmt.Sprintf("?kind=monitor_a&limit=2&before=%v", body["next"]))
	if len(l2) != 1 || body2["next"] != nil || int64(l2[0].(map[string]any)["id"].(float64)) != ids[0] {
		t.Fatalf("page 2 %v next %v", l2, body2["next"])
	}
	_, f := data("?facets=1&limit=1")
	counts := f["counts"].(map[string]any)
	if counts["discarded"].(float64) < 1 || counts["available"].(float64) < 4 || !strings.Contains(fmt.Sprint(f["kinds"]), "monitor_b") {
		t.Fatalf("facets %v", f)
	}
	e.must(400, "GET", "/api/v1/system/jobs?state=dead", nil)
	e.must(400, "GET", "/api/v1/system/jobs?before=x", nil)
	e.must(400, "GET", "/api/v1/system/jobs?since=yesterday", nil)
	if l, _ := data("?since=" + time.Now().Add(time.Hour).UTC().Format(time.RFC3339)); len(l) != 0 {
		t.Fatalf("since in the future %v", l)
	}
}

// GET /metrics: 404 without the scraper token configured, 401 without the bearer, the Prometheus text with it; and
// 404 again when system.rk turns metrics off.
func TestMetricsEndpoint(t *testing.T) {
	e, full := newErrorLogEnv(t, nil)
	e.doFull(full, "GET", "/api/v1/meta", "", nil)
	scrape := func(token string) *resp {
		req, _ := http.NewRequest("GET", full.URL+"/metrics", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return &resp{Status: res.StatusCode, Header: res.Header, Body: b}
	}
	if r := scrape(""); r.Status != 404 {
		t.Fatalf("no token configured = %d", r.Status)
	}
	e.s.API.MetricsToken = "metrics-token-1234567"
	if r := scrape(""); r.Status != 401 {
		t.Fatalf("no bearer = %d", r.Status)
	}
	if r := scrape("wrong-token-1234567"); r.Status != 401 {
		t.Fatalf("wrong bearer = %d", r.Status)
	}
	r := scrape("metrics-token-1234567")
	if r.Status != 200 || !strings.HasPrefix(r.Header.Get("Content-Type"), "text/plain; version=0.0.4") {
		t.Fatalf("scrape = %d %s", r.Status, r.Header.Get("Content-Type"))
	}
	for _, want := range []string{`rangka_http_requests_total{method="GET",route="GET /api/v1/meta",code="200"}`, "# TYPE rangka_jobs gauge",
		`rangka_build_info{version="test"`, "rangka_db_pool_connections", "rangka_http_request_duration_seconds_bucket"} {
		if !strings.Contains(string(r.Body), want) {
			t.Errorf("metrics lack %s", want)
		}
	}
	st := e.must(200, "GET", "/api/v1/system/status", nil).JSON
	if get(st, "capabilities", "observability", "metrics") != true {
		t.Fatalf("status %v", get(st, "capabilities", "observability"))
	}

	off, offFull := newErrorLogEnv(t, func(site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, bytes.Replace(b, []byte("metrics: true"), []byte("metrics: false"), 1), 0o644)
	})
	off.s.API.MetricsToken = "metrics-token-1234567"
	req, _ := http.NewRequest("GET", offFull.URL+"/metrics", nil)
	req.Header.Set("Authorization", "Bearer metrics-token-1234567")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 404 {
		t.Fatalf("metrics: false = %d", res.StatusCode)
	}
}
