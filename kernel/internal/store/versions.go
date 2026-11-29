package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Record history (contract 0101): rk_record_versions holds one row per store write of a document with the diff of
// the fields it changed. The engine builds the rows; this file writes, lists and purges them.

// NewVersion is a version to write. Changes is the diff (contract 0101 §3), already encoded.
type NewVersion struct {
	Model     string          `json:"model"`
	Name      string          `json:"name"`
	Op        string          `json:"op"`
	Actor     string          `json:"actor"`
	ActorKind string          `json:"actor_kind"`
	Via       string          `json:"via"`
	Flow      string          `json:"flow"`
	RunID     string          `json:"run_id"`
	Hook      string          `json:"hook"`
	TokenID   *int64          `json:"token_id"`
	Device    string          `json:"device"`
	Changes   json.RawMessage `json:"changes"`
}

// VersionRename moves the stored versions of model/From to To (a submit numbering a draft).
type VersionRename struct {
	Model string `json:"model"`
	From  string `json:"from_name"`
	To    string `json:"to_name"`
}

// WriteVersions inserts vs for org in their order and applies renames to the versions already stored, in one
// statement (one round trip for a unit of work, contract 0101 §12). A plain multi-row VALUES list: kernel queries
// are planned on every call, and it plans in a fraction of the time a jsonb_to_recordset does.
func WriteVersions(ctx context.Context, q pg.Querier, org string, vs []NewVersion, renames []VersionRename) error {
	if len(vs) == 0 && len(renames) == 0 {
		return nil
	}
	var b strings.Builder
	args := make([]any, 0, 1+12*len(vs)+3*len(renames))
	args = append(args, org)
	arg := func(v any) string {
		args = append(args, v)
		return "$" + strconv.Itoa(len(args))
	}
	for i, r := range renames {
		if i == 0 {
			b.WriteString("with ")
		} else {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "ren%d as (update rk_record_versions set name = %s where org_id = $1 and model = %s and name = %s returning 1)",
			i, arg(r.To), arg(r.Model), arg(r.From))
	}
	if len(vs) == 0 {
		if len(renames) > 0 {
			b.WriteString(" select 1")
		}
		_, err := q.Exec(ctx, b.String(), args...)
		return err
	}
	b.WriteString(" insert into rk_record_versions (org_id, model, name, op, actor, actor_kind, via, flow, run_id, hook, token_id, device, changes) values ")
	for i, v := range vs {
		if i > 0 {
			b.WriteString(", ")
		}
		var tok any
		if v.TokenID != nil {
			tok = *v.TokenID
		}
		changes := string(v.Changes)
		if changes == "" {
			changes = "{}"
		}
		fmt.Fprintf(&b, "($1, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s::bigint, %s, %s::jsonb)", arg(v.Model), arg(v.Name), arg(v.Op), arg(v.Actor),
			arg(v.ActorKind), arg(v.Via), arg(v.Flow), arg(v.RunID), arg(v.Hook), arg(tok), arg(v.Device), arg(changes))
	}
	_, err := q.Exec(ctx, b.String(), args...)
	return err
}

// Version is one stored version.
type Version struct {
	ID        int64
	At        time.Time
	Op        string
	Actor     string
	ActorKind string
	Via       string
	Flow      string
	RunID     string
	Hook      string
	TokenID   *int64
	Device    string
	Changes   json.RawMessage
}

// ListVersions returns up to limit versions of model/name in org, newest first, with an id below before (0: from
// the newest).
func ListVersions(ctx context.Context, q pg.Querier, org, model, name string, before int64, limit int) ([]Version, error) {
	res, err := q.Query(ctx, `select id, at, op, actor, actor_kind, via, flow, run_id, hook, token_id, device, changes::text
		from rk_record_versions where org_id = $1 and model = $2 and name = $3 and ($4 = 0 or id < $4)
		order by id desc limit $5`, org, model, name, before, limit)
	if err != nil {
		return nil, err
	}
	out := make([]Version, 0, len(res.Rows))
	for _, r := range res.Rows {
		v := Version{ID: toInt(r[0]), Op: str(r[2]), Actor: str(r[3]), ActorKind: str(r[4]), Via: str(r[5]), Flow: str(r[6]),
			RunID: str(r[7]), Hook: str(r[8]), Device: str(r[10]), Changes: json.RawMessage(str(r[11]))}
		if t, ok := r[1].(time.Time); ok {
			v.At = t
		}
		if r[9] != nil {
			id := toInt(r[9])
			v.TokenID = &id
		}
		out = append(out, v)
	}
	return out, nil
}

// PruneVersions deletes the versions of org written before cutoff and reports how many went.
func PruneVersions(ctx context.Context, q pg.Querier, org string, cutoff time.Time) (int64, error) {
	res, err := q.Exec(ctx, "delete from rk_record_versions where org_id = $1 and at < $2", org, cutoff)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected(), nil
}

// VersionOrgs lists the organisations that have versions: a skip scan over the (org_id, at) index, so the purge
// never reads the whole table to find them.
func VersionOrgs(ctx context.Context, q pg.Querier) ([]string, error) {
	res, err := q.Query(ctx, `with recursive o as (
			select min(org_id) as org from rk_record_versions
			union all
			select (select min(org_id) from rk_record_versions where org_id > o.org) from o where o.org is not null)
		select org from o where org is not null`)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, str(r[0]))
	}
	return out, nil
}
