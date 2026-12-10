package store

import (
	"context"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// EdgeUpdate is how an outlet's rangka-edge devices update themselves (contract 0138 §2): Version "" rolls every
// signed release out as it comes; a version holds the outlet at exactly that release. ManifestURL "" leaves the Edge's
// own release source.
type EdgeUpdate struct {
	Outlet      string    `json:"outlet"`
	ManifestURL string    `json:"manifest_url"`
	Version     string    `json:"version"`
	UpdatedBy   string    `json:"updated_by"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// EdgeUpdates lists the org's outlet settings, by outlet; outlet "" lists every outlet, else only that one.
func EdgeUpdates(ctx context.Context, q pg.Querier, org, outlet string) ([]EdgeUpdate, error) {
	res, err := q.Query(ctx, `select outlet, manifest_url, version, updated_by, updated_at from rk_edge_updates
		where org_id = $1 and ($2 = '' or outlet = $2) order by outlet`, org, outlet)
	if err != nil {
		return nil, err
	}
	out := []EdgeUpdate{}
	for _, r := range res.Rows {
		u := EdgeUpdate{Outlet: r[0].(string), ManifestURL: r[1].(string), Version: r[2].(string), UpdatedBy: r[3].(string)}
		u.UpdatedAt, _ = r[4].(time.Time)
		out = append(out, u)
	}
	return out, nil
}

// EdgeUpdateOf is one outlet's setting, nil when the owner never set one.
func EdgeUpdateOf(ctx context.Context, q pg.Querier, org, outlet string) (*EdgeUpdate, error) {
	list, err := EdgeUpdates(ctx, q, org, outlet)
	if err != nil || len(list) == 0 || outlet == "" {
		return nil, err
	}
	return &list[0], nil
}

// SetEdgeUpdate stores an outlet's setting.
func SetEdgeUpdate(ctx context.Context, q pg.Querier, org string, u EdgeUpdate) error {
	_, err := q.Query(ctx, `insert into rk_edge_updates (org_id, outlet, manifest_url, version, updated_by, updated_at)
		values ($1, $2, $3, $4, $5, now())
		on conflict (org_id, outlet) do update set manifest_url = excluded.manifest_url, version = excluded.version,
			updated_by = excluded.updated_by, updated_at = now()`, org, u.Outlet, u.ManifestURL, u.Version, u.UpdatedBy)
	return err
}

// DeleteEdgeUpdate forgets an outlet's setting: its devices follow their own source again.
func DeleteEdgeUpdate(ctx context.Context, q pg.Querier, org, outlet string) error {
	_, err := q.Query(ctx, `delete from rk_edge_updates where org_id = $1 and outlet = $2`, org, outlet)
	return err
}
