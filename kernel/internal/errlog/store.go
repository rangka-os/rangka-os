package errlog

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Filter narrows a group list (GET /api/v1/system/errors, contract 0131 §1.4).
type Filter struct {
	Source    string // http, flow, job, script; "" = every source
	State     string // open, resolved; "" = both
	Level     string // error, warn; "" = both
	Query     string // a case-insensitive substring of the message, kind or code
	RequestID string // only groups with an occurrence of this request
	Limit     int    // default 50, at most 200
}

// ErrBadFilter is a filter value the list does not know.
var ErrBadFilter = errors.New("bad filter")

func ts(v any) any {
	if t, ok := v.(time.Time); ok {
		return t.UTC().Format(time.RFC3339)
	}
	return nil
}

const groupCols = `id, source, kind, level, code, message, count, first_seen, last_seen, last_request_id, resolved_at, resolved_by`

func groupOut(m map[string]any) map[string]any {
	state := "open"
	if m["resolved_at"] != nil {
		state = "resolved"
	}
	return map[string]any{"id": m["id"], "source": m["source"], "kind": m["kind"], "level": m["level"], "code": m["code"],
		"message": m["message"], "count": m["count"], "first_seen": ts(m["first_seen"]), "last_seen": ts(m["last_seen"]),
		"last_request_id": m["last_request_id"], "state": state, "resolved_at": ts(m["resolved_at"]), "resolved_by": m["resolved_by"]}
}

// List returns org's groups, the most recently seen first, with the counts of open groups per source.
func List(ctx context.Context, db pg.Querier, org string, f Filter) (groups []map[string]any, open map[string]int64, err error) {
	switch f.Source {
	case "", SourceHTTP, SourceFlow, SourceJob, SourceScript:
	default:
		return nil, nil, ErrBadFilter
	}
	switch f.State {
	case "", "open", "resolved":
	default:
		return nil, nil, ErrBadFilter
	}
	switch f.Level {
	case "", LevelError, LevelWarn:
	default:
		return nil, nil, ErrBadFilter
	}
	if f.Limit <= 0 {
		f.Limit = 50
	}
	if f.Limit > 200 {
		f.Limit = 200
	}
	q := strings.TrimSpace(f.Query)
	if len(q) > 200 {
		q = q[:200]
	}
	like := ""
	if q != "" {
		like = "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(strings.ToLower(q)) + "%"
	}
	res, err := db.Query(ctx, `select `+groupCols+` from rk_error_groups g where org_id = $1
		and ($2 = '' or source = $2) and ($3 = '' or level = $3)
		and ($4 = '' or ($4 = 'open') = (resolved_at is null))
		and ($5 = '' or lower(message) like $5 or lower(kind) like $5 or lower(code) like $5)
		and ($6 = '' or exists (select 1 from rk_errors o where o.org_id = $1 and o.request_id = $6 and o.group_id = g.id))
		order by last_seen desc, id desc limit $7`, org, f.Source, f.Level, f.State, like, f.RequestID, f.Limit)
	if err != nil {
		return nil, nil, err
	}
	groups = []map[string]any{}
	for _, m := range res.Maps() {
		groups = append(groups, groupOut(m))
	}
	open = map[string]int64{SourceHTTP: 0, SourceFlow: 0, SourceJob: 0, SourceScript: 0}
	cr, err := db.Query(ctx, "select source, count(*) from rk_error_groups where org_id = $1 and resolved_at is null group by source", org)
	if err != nil {
		return nil, nil, err
	}
	for _, r := range cr.Rows {
		open[r[0].(string)] = r[1].(int64)
	}
	return groups, open, nil
}

// Get returns one group of org with its newest occurrences (at most 50), or nil.
func Get(ctx context.Context, db pg.Querier, org string, id int64) (map[string]any, error) {
	res, err := db.Query(ctx, "select "+groupCols+" from rk_error_groups where org_id = $1 and id = $2", org, id)
	if err != nil || len(res.Rows) == 0 {
		return nil, err
	}
	g := groupOut(res.Maps()[0])
	or, err := db.Query(ctx, `select id, at, level, message, request_id, trace_id, job_id, attempt, flow, model, record, actor, status
		from rk_errors where org_id = $1 and group_id = $2 order by at desc, id desc limit 50`, org, id)
	if err != nil {
		return nil, err
	}
	occ := []map[string]any{}
	for _, m := range or.Maps() {
		occ = append(occ, map[string]any{"id": m["id"], "at": ts(m["at"]), "level": m["level"], "message": m["message"],
			"request_id": m["request_id"], "trace_id": m["trace_id"], "job_id": m["job_id"], "attempt": m["attempt"], "flow": m["flow"],
			"model": m["model"], "record": m["record"], "actor": m["actor"], "status": m["status"]})
	}
	g["occurrences"] = occ
	return g, nil
}

// SetResolved marks a group of org resolved by actor, or open again; false when org has no such group.
func SetResolved(ctx context.Context, db pg.Querier, org string, id int64, resolved bool, actor string, now time.Time) (bool, error) {
	var at any
	by := ""
	if resolved {
		at, by = now.UTC(), actor
	}
	res, err := db.Query(ctx, "update rk_error_groups set resolved_at = $3, resolved_by = $4 where org_id = $1 and id = $2 returning id", org, id, at, by)
	if err != nil {
		return false, err
	}
	return len(res.Rows) == 1, nil
}

// OpenCount is how many groups of org are open (the Console's badge).
func OpenCount(ctx context.Context, db pg.Querier, org string) (int64, error) {
	res, err := db.Query(ctx, "select count(*) from rk_error_groups where org_id = $1 and resolved_at is null", org)
	if err != nil {
		return 0, err
	}
	return res.Rows[0][0].(int64), nil
}
