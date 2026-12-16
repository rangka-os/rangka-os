package profiler

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Errors of the API (contract 0155 §6).
var (
	ErrRunning   = errors.New("profiler: a recording is running")
	ErrNotFound  = errors.New("profiler: no such recording")
	ErrBadFilter = errors.New("profiler: bad filter")
)

// Recording is a row of rk_profiles as the API shows it.
type Recording struct {
	ID         int64      `json:"id"`
	StartedBy  string     `json:"started_by"`
	StartedAt  time.Time  `json:"started_at"`
	EndsAt     time.Time  `json:"ends_at"`
	StoppedAt  *time.Time `json:"stopped_at"`
	StoppedBy  string     `json:"stopped_by"`
	StopReason string     `json:"stop_reason"` // stopped, expired; "" while running
	State      string     `json:"state"`       // running, ended
	Requests   int64      `json:"requests"`
	Dropped    int64      `json:"dropped"`

	Routes     []RouteStat     `json:"routes,omitempty"`
	Statements []StatementStat `json:"statements,omitempty"`
}

// RouteStat is one route of a recording's summary.
type RouteStat struct {
	Method      string  `json:"method"`
	Route       string  `json:"route"`
	Count       int64   `json:"count"`
	AvgMs       float64 `json:"avg_ms"`
	P95Ms       float64 `json:"p95_ms"`
	MaxMs       float64 `json:"max_ms"`
	AvgSQLCount float64 `json:"avg_sql_count"`
	AvgSQLMs    float64 `json:"avg_sql_ms"`
	Errors      int64   `json:"errors"` // answers 5xx
}

// StatementStat is one statement text across a recording's requests.
type StatementStat struct {
	SQL      string  `json:"sql"`
	Count    int64   `json:"count"`
	Requests int64   `json:"requests"`
	TotalMs  float64 `json:"total_ms"`
	AvgMs    float64 `json:"avg_ms"`
	MaxMs    float64 `json:"max_ms"`
}

// Request is a recorded request.
type Request struct {
	ID         int64       `json:"id"`
	At         time.Time   `json:"at"`
	RequestID  string      `json:"request_id"`
	Actor      string      `json:"actor"`
	Method     string      `json:"method"`
	Route      string      `json:"route"`
	Status     int64       `json:"status"`
	DurationMs float64     `json:"duration_ms"`
	SQLCount   int64       `json:"sql_count"`
	SQLMs      float64     `json:"sql_ms"`
	Trimmed    int64       `json:"trimmed"`
	Statements []Statement `json:"statements,omitempty"`
}

// Statement is one kept statement of a request.
type Statement struct {
	Seq    int64   `json:"seq"`
	SQL    string  `json:"sql"`
	Ms     float64 `json:"ms"`
	Rows   int64   `json:"rows"`
	Params int64   `json:"params"`
	Error  string  `json:"error,omitempty"`
}

// ms is d in milliseconds to the microsecond.
func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func usMs(us float64) float64 { return math.Round(us) / 1000 }

// orgCtx is ctx with rangka.org set to org (row-level security).
func orgCtx(ctx context.Context, org string) context.Context { return pg.WithOrg(ctx, org) }

// write stores a finished request, within the recording's cap (kept by the database, so instances together never
// pass it); a request past the cap is counted in dropped.
func (p *Profiler) write(f *finished) {
	ctx, cancel := context.WithTimeout(orgCtx(context.Background(), f.org), 10*time.Second)
	defer cancel()
	stmts := make([]map[string]any, len(f.stmts))
	for i, s := range f.stmts {
		m := map[string]any{"seq": s.seq, "sql": RedactSQL(s.sql), "ms": ms(s.d), "rows": s.rows, "params": s.params}
		if s.state != "" {
			m["error"] = s.state
		}
		stmts[i] = m
	}
	res, err := p.DB.Query(ctx, `with p as (update rk_profiles set requests = requests + 1 where id = $1 and org_id = $2 and requests < $3 returning id)
		insert into rk_profile_requests (org_id, profile_id, at, request_id, actor, method, route, status, duration_us, sql_count, sql_us, statements, trimmed)
		select $2, p.id, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14 from p`,
		f.id, f.org, MaxRequests, f.at, clip(f.requestID, 128), clip(f.actor, 200), f.method, clip(f.route, 300), f.status,
		f.d.Microseconds(), f.count, f.sqlTime.Microseconds(), pg.JSON{V: stmts}, f.trimmed)
	if err != nil {
		p.Log("profiler: store a request of recording %d: %v", f.id, err)
		return
	}
	if res.RowsAffected() == 0 {
		if _, err := p.DB.Query(ctx, "update rk_profiles set dropped = dropped + 1 where id = $1 and org_id = $2", f.id, f.org); err != nil {
			p.Log("profiler: count a dropped request of recording %d: %v", f.id, err)
		}
	}
	p.pruneHourly()
}

// flushOverflow counts in the database the requests dropped because the queue was full.
func (p *Profiler) flushOverflow() {
	p.overMu.Lock()
	if len(p.overflow) == 0 {
		p.overMu.Unlock()
		return
	}
	over := p.overflow
	p.overflow = map[running]int{}
	p.overMu.Unlock()
	for k, n := range over {
		ctx, cancel := context.WithTimeout(orgCtx(context.Background(), k.org), 5*time.Second)
		if _, err := p.DB.Query(ctx, "update rk_profiles set dropped = dropped + $3 where id = $1 and org_id = $2", k.id, k.org, n); err != nil {
			p.Log("profiler: count dropped requests of recording %d: %v", k.id, err)
		}
		cancel()
	}
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// Load makes this process record the recordings running now (a kernel starting), and purges old ones.
func (p *Profiler) Load(ctx context.Context) error {
	if p == nil {
		return nil
	}
	ctx = orgCtx(ctx, "")
	res, err := p.DB.Query(ctx, "select org_id, id, ends_at from rk_profiles where stopped_at is null and ends_at > $1", p.Now())
	if err != nil {
		return err
	}
	for _, r := range res.Rows {
		p.set(r[0].(string), r[1].(int64), r[2].(time.Time))
	}
	return p.Purge(ctx)
}

// Changed reloads org's running recording from the database: another instance started or stopped one.
func (p *Profiler) Changed(ctx context.Context, org string) {
	if p == nil || org == "" {
		return
	}
	res, err := p.DB.Query(orgCtx(ctx, org), "select id, ends_at from rk_profiles where org_id = $1 and stopped_at is null and ends_at > $2 order by id desc limit 1", org, p.Now())
	if err != nil {
		p.Log("profiler: reload recording of %s: %v", org, err)
		return
	}
	if len(res.Rows) == 0 {
		p.clear(org, 0)
		return
	}
	p.set(org, res.Rows[0][0].(int64), res.Rows[0][1].(time.Time))
}

// Purge deletes recordings that ended more than KeepDays ago and those beyond an organisation's newest KeepPerOrg,
// with their requests. ctx's rangka.org scopes it ("" = every organisation).
func (p *Profiler) Purge(ctx context.Context) error {
	p.lastPrune.Store(p.Now().Unix())
	_, err := p.DB.Query(ctx, `with gone as (
			delete from rk_profiles where id in (
				select id from (select id, coalesce(stopped_at, ends_at) as ended, ends_at,
					row_number() over (partition by org_id order by started_at desc, id desc) as n from rk_profiles) x
				where (x.ended < $1 and x.ends_at < $2) or x.n > $3)
			returning id)
		delete from rk_profile_requests where profile_id in (select id from gone)`,
		p.Now().AddDate(0, 0, -KeepDays), p.Now(), KeepPerOrg)
	return err
}

// pruneHourly purges at most once an hour per process, while requests are being stored.
func (p *Profiler) pruneHourly() {
	last := p.lastPrune.Load()
	now := p.Now().Unix()
	if now-last < 3600 || !p.lastPrune.CompareAndSwap(last, now) {
		return
	}
	ctx, cancel := context.WithTimeout(orgCtx(context.Background(), ""), 30*time.Second)
	defer cancel()
	if err := p.Purge(ctx); err != nil {
		p.Log("profiler: purge: %v", err)
	}
}

const recCols = "id, started_by, started_at, ends_at, stopped_at, stopped_by, stop_reason, requests, dropped"

func (p *Profiler) recordingOf(row []any) *Recording {
	r := &Recording{ID: row[0].(int64), StartedBy: row[1].(string), StartedAt: row[2].(time.Time), EndsAt: row[3].(time.Time),
		StoppedBy: row[5].(string), StopReason: row[6].(string), Requests: row[7].(int64), Dropped: row[8].(int64)}
	if t, ok := row[4].(time.Time); ok {
		r.StoppedAt = &t
	}
	switch {
	case r.StoppedAt == nil && r.EndsAt.After(p.Now()):
		r.State = "running"
	case r.StoppedAt == nil:
		r.State, r.StopReason = "ended", "expired"
	default:
		r.State = "ended"
	}
	return r
}

// Start starts a recording of org for minutes, by an owner: ErrRunning when one runs.
func (p *Profiler) Start(ctx context.Context, org, by string, minutes int) (*Recording, error) {
	ctx = orgCtx(ctx, org)
	now := p.Now()
	tx, err := p.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// a recording whose time ran out is closed first, so the one-running index lets the new one in
	if _, err := tx.Query(ctx, "update rk_profiles set stopped_at = ends_at, stop_reason = 'expired' where org_id = $1 and stopped_at is null and ends_at <= $2", org, now); err != nil {
		return nil, err
	}
	res, err := tx.Query(ctx, "insert into rk_profiles (org_id, started_by, started_at, ends_at) values ($1, $2, $3, $4) returning "+recCols,
		org, by, now, now.Add(time.Duration(minutes)*time.Minute))
	if pg.IsCode(err, "23505") {
		return nil, ErrRunning
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		if pg.IsCode(err, "23505") {
			return nil, ErrRunning
		}
		return nil, err
	}
	rec := p.recordingOf(res.Rows[0])
	p.set(org, rec.ID, rec.EndsAt)
	p.notify(ctx, org, rec.ID)
	if err := p.Purge(ctx); err != nil {
		p.Log("profiler: purge: %v", err)
	}
	return rec, nil
}

func (p *Profiler) notify(ctx context.Context, org string, id int64) {
	if p.Notify != nil {
		p.Notify(context.WithoutCancel(ctx), org, id)
	}
}

// Stop stops org's recording id; one already over is returned as it is.
func (p *Profiler) Stop(ctx context.Context, org string, id int64, by string) (*Recording, error) {
	ctx = orgCtx(ctx, org)
	res, err := p.DB.Query(ctx, `update rk_profiles set stopped_at = $3, stopped_by = $4, stop_reason = 'stopped'
		where org_id = $1 and id = $2 and stopped_at is null and ends_at > $3 returning `+recCols, org, id, p.Now(), by)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return p.get(ctx, org, id)
	}
	p.clear(org, id)
	p.notify(ctx, org, id)
	return p.recordingOf(res.Rows[0]), nil
}

// Delete deletes org's recording id and its requests: ErrRunning while it runs.
func (p *Profiler) Delete(ctx context.Context, org string, id int64) error {
	ctx = orgCtx(ctx, org)
	r, err := p.get(ctx, org, id)
	if err != nil {
		return err
	}
	if r.State == "running" {
		return ErrRunning
	}
	_, err = p.DB.Query(ctx, `with gone as (delete from rk_profiles where org_id = $1 and id = $2 returning id)
		delete from rk_profile_requests where org_id = $1 and profile_id in (select id from gone)`, org, id)
	return err
}

// List is org's recordings, newest first, and the running one (nil when none).
func (p *Profiler) List(ctx context.Context, org string) ([]*Recording, *Recording, error) {
	res, err := p.DB.Query(orgCtx(ctx, org), "select "+recCols+" from rk_profiles where org_id = $1 order by started_at desc, id desc limit $2", org, KeepPerOrg)
	if err != nil {
		return nil, nil, err
	}
	out := make([]*Recording, 0, len(res.Rows))
	var run *Recording
	for _, row := range res.Rows {
		r := p.recordingOf(row)
		if r.State == "running" && run == nil {
			run = r
		}
		out = append(out, r)
	}
	return out, run, nil
}

func (p *Profiler) get(ctx context.Context, org string, id int64) (*Recording, error) {
	res, err := p.DB.Query(orgCtx(ctx, org), "select "+recCols+" from rk_profiles where org_id = $1 and id = $2", org, id)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, ErrNotFound
	}
	return p.recordingOf(res.Rows[0]), nil
}

func f64(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int64:
		return float64(x)
	}
	return 0
}

// Get is org's recording id with its summary: the routes (most total time first, at most 50) and the statements that
// took the most time across its requests (at most 20).
func (p *Profiler) Get(ctx context.Context, org string, id int64) (*Recording, error) {
	ctx = orgCtx(ctx, org)
	r, err := p.get(ctx, org, id)
	if err != nil {
		return nil, err
	}
	res, err := p.DB.Query(ctx, `select method, route, count(*), avg(duration_us)::float8, percentile_cont(0.95) within group (order by duration_us),
			max(duration_us)::float8, avg(sql_count)::float8, avg(sql_us)::float8, count(*) filter (where status >= 500)
		from rk_profile_requests where org_id = $1 and profile_id = $2
		group by method, route order by sum(duration_us) desc, route limit 50`, org, id)
	if err != nil {
		return nil, err
	}
	r.Routes = make([]RouteStat, 0, len(res.Rows))
	for _, row := range res.Rows {
		r.Routes = append(r.Routes, RouteStat{Method: row[0].(string), Route: row[1].(string), Count: row[2].(int64), AvgMs: usMs(f64(row[3])),
			P95Ms: usMs(f64(row[4])), MaxMs: usMs(f64(row[5])), AvgSQLCount: math.Round(f64(row[6])*10) / 10, AvgSQLMs: usMs(f64(row[7])), Errors: row[8].(int64)})
	}
	res, err = p.DB.Query(ctx, `select s->>'sql', count(*), count(distinct r.id), sum((s->>'ms')::float8), max((s->>'ms')::float8)
		from rk_profile_requests r, jsonb_array_elements(r.statements) s
		where r.org_id = $1 and r.profile_id = $2
		group by 1 order by 4 desc, 1 limit 20`, org, id)
	if err != nil {
		return nil, err
	}
	r.Statements = make([]StatementStat, 0, len(res.Rows))
	for _, row := range res.Rows {
		st := StatementStat{SQL: fmt.Sprint(row[0]), Count: row[1].(int64), Requests: row[2].(int64), TotalMs: round3(f64(row[3])), MaxMs: round3(f64(row[4]))}
		if st.Count > 0 {
			st.AvgMs = round3(st.TotalMs / float64(st.Count))
		}
		r.Statements = append(r.Statements, st)
	}
	return r, nil
}

func round3(f float64) float64 { return math.Round(f*1000) / 1000 }

// Filter selects a recording's requests.
type Filter struct {
	Route  string
	Sort   string // slowest (default), newest, sql
	MinMs  float64
	Limit  int
	Offset int
}

const reqCols = "id, at, request_id, actor, method, route, status, duration_us, sql_count, sql_us, trimmed"

func requestOf(row []any) *Request {
	return &Request{ID: row[0].(int64), At: row[1].(time.Time), RequestID: row[2].(string), Actor: row[3].(string), Method: row[4].(string),
		Route: row[5].(string), Status: row[6].(int64), DurationMs: usMs(f64(row[7])), SQLCount: row[8].(int64), SQLMs: usMs(f64(row[9])), Trimmed: row[10].(int64)}
}

// Requests lists org's recording id's requests without their statements, and how many match.
func (p *Profiler) Requests(ctx context.Context, org string, id int64, f Filter) ([]*Request, int64, error) {
	order := "duration_us desc, id"
	switch f.Sort {
	case "", "slowest":
	case "newest":
		order = "at desc, id desc"
	case "sql":
		order = "sql_us desc, id"
	default:
		return nil, 0, ErrBadFilter
	}
	if f.Limit <= 0 {
		f.Limit = 50
	}
	if f.Limit > 200 || f.Offset < 0 || f.MinMs < 0 || len(f.Route) > 300 {
		return nil, 0, ErrBadFilter
	}
	ctx = orgCtx(ctx, org)
	if _, err := p.get(ctx, org, id); err != nil {
		return nil, 0, err
	}
	where := "org_id = $1 and profile_id = $2 and duration_us >= $3 and ($4 = '' or route = $4)"
	args := []any{org, id, int64(f.MinMs * 1000), f.Route}
	res, err := p.DB.Query(ctx, "select "+reqCols+", count(*) over () from rk_profile_requests where "+where+" order by "+order+" limit $5 offset $6",
		append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	out := make([]*Request, 0, len(res.Rows))
	var total int64
	for _, row := range res.Rows {
		out = append(out, requestOf(row))
		total = row[len(row)-1].(int64)
	}
	if len(res.Rows) == 0 && f.Offset > 0 {
		n, err := p.DB.Query(ctx, "select count(*) from rk_profile_requests where "+where, args...)
		if err != nil {
			return nil, 0, err
		}
		total = n.Rows[0][0].(int64)
	}
	return out, total, nil
}

// Request is one of org's recording id's requests with its statements in order.
func (p *Profiler) Request(ctx context.Context, org string, id, rid int64) (*Request, error) {
	ctx = orgCtx(ctx, org)
	res, err := p.DB.Query(ctx, "select "+reqCols+", statements from rk_profile_requests where org_id = $1 and profile_id = $2 and id = $3", org, id, rid)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, ErrNotFound
	}
	r := requestOf(res.Rows[0])
	list, _ := res.Rows[0][11].([]any)
	r.Statements = make([]Statement, 0, len(list))
	for _, v := range list {
		m, _ := v.(map[string]any)
		if m == nil {
			continue
		}
		st := Statement{Seq: int64(f64(m["seq"])), SQL: fmt.Sprint(m["sql"]), Ms: f64(m["ms"]), Rows: int64(f64(m["rows"])), Params: int64(f64(m["params"]))}
		if e, ok := m["error"].(string); ok {
			st.Error = e
		}
		r.Statements = append(r.Statements, st)
	}
	sort.Slice(r.Statements, func(i, j int) bool { return r.Statements[i].Seq < r.Statements[j].Seq })
	return r, nil
}
