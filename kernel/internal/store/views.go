package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// View is one saved view (contract 0102 §2): rk_views as stored. The engine checks and resolves it for a viewer.
type View struct {
	ID         string          `json:"id"`
	Model      string          `json:"model"`
	Owner      string          `json:"owner"`
	FilterBy   string          `json:"-"` // who wrote the current filter and rows (contract 0102 §4.3)
	Name       string          `json:"name"`
	ViewType   string          `json:"view_type"`
	Filter     string          `json:"filter"`
	FilterRows json.RawMessage `json:"filter_rows"`
	Columns    []string        `json:"columns"`
	Sort       string          `json:"sort"`
	GroupBy    string          `json:"group_by"`
	Board      string          `json:"board"`
	PageSize   int             `json:"page_size"`
	SharedWith []string        `json:"shared_with"`
	Pivot      json.RawMessage `json:"pivot"` // {rows, cols, values} of a pivot view (contract 0120 §4)
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

// ErrViewNameTaken: the owner already has a view of that model with that name (letter case ignored).
var ErrViewNameTaken = errors.New("store: view name taken")

// NewViewID is vw_<random>.
func NewViewID() string {
	b := make([]byte, 10)
	rand.Read(b)
	return "vw_" + hex.EncodeToString(b)
}

const viewCols = `id, model, owner, name, view_type, filter, filter_rows, columns, sort, group_by, board, page_size, shared_with, created_at, updated_at, filter_by, pivot`

func viewOf(r []any) View {
	v := View{ID: str(r[0]), Model: str(r[1]), Owner: str(r[2]), Name: str(r[3]), ViewType: str(r[4]), Filter: str(r[5]),
		Sort: str(r[8]), GroupBy: str(r[9]), Board: str(r[10])}
	if b, err := json.Marshal(r[6]); err == nil && r[6] != nil {
		v.FilterRows = b
	} else {
		v.FilterRows = json.RawMessage("[]")
	}
	v.Columns = strList(r[7])
	switch n := r[11].(type) {
	case int32:
		v.PageSize = int(n)
	case int64:
		v.PageSize = int(n)
	}
	v.SharedWith = strList(r[12])
	v.CreatedAt, _ = r[13].(time.Time)
	v.UpdatedAt, _ = r[14].(time.Time)
	v.FilterBy = str(r[15])
	if b, err := json.Marshal(r[16]); err == nil && r[16] != nil {
		v.Pivot = b
	} else {
		v.Pivot = json.RawMessage("{}")
	}
	return v
}

func strList(v any) []string {
	out := []string{}
	switch l := v.(type) {
	case []string:
		out = append(out, l...)
	case []any:
		for _, x := range l {
			out = append(out, str(x))
		}
	}
	return out
}

func rowsJSON(b json.RawMessage) pg.JSON {
	var v any = []any{}
	if len(b) > 0 {
		var x any
		if json.Unmarshal(b, &x) == nil && x != nil {
			v = x
		}
	}
	return pg.JSON{V: v}
}

// pivotJSON is a view's pivot as stored: an object, {} when it has none.
func pivotJSON(b json.RawMessage) pg.JSON {
	var v any = map[string]any{}
	if len(b) > 0 {
		var x map[string]any
		if json.Unmarshal(b, &x) == nil && x != nil {
			v = x
		}
	}
	return pg.JSON{V: v}
}

func orEmpty(l []string) pg.Array {
	if l == nil {
		return pg.Array{}
	}
	return pg.Array(l)
}

// ListViews returns every view of model in org that owner owns or that is shared (empty shared_with = personal), in
// name order. The engine narrows the shared ones to what the viewer may see.
func ListViews(ctx context.Context, q pg.Querier, org, model, owner string) ([]View, error) {
	res, err := q.Query(ctx, `select `+viewCols+` from rk_views where org_id = $1 and model = $2
		and (owner = $3 or cardinality(shared_with) > 0) order by lower(name), id`, org, model, owner)
	if err != nil {
		return nil, err
	}
	out := []View{}
	for _, r := range res.Rows {
		out = append(out, viewOf(r))
	}
	return out, nil
}

// GetView returns one view of model, or ErrNotFound.
func GetView(ctx context.Context, q pg.Querier, org, model, id string) (View, error) {
	res, err := q.Query(ctx, `select `+viewCols+` from rk_views where org_id = $1 and model = $2 and id = $3`, org, model, id)
	if err != nil {
		return View{}, err
	}
	if len(res.Rows) == 0 {
		return View{}, ErrNotFound
	}
	return viewOf(res.Rows[0]), nil
}

// CountViews returns how many views of model owner owns, and how many views of model are shared.
func CountViews(ctx context.Context, q pg.Querier, org, model, owner string) (own, shared int64, err error) {
	res, err := q.Query(ctx, `select count(*) filter (where owner = $3), count(*) filter (where cardinality(shared_with) > 0)
		from rk_views where org_id = $1 and model = $2`, org, model, owner)
	if err != nil || len(res.Rows) == 0 {
		return 0, 0, err
	}
	own, _ = res.Rows[0][0].(int64)
	shared, _ = res.Rows[0][1].(int64)
	return own, shared, nil
}

// InsertView writes a new view; a name the owner already uses for the model (letter case ignored) is
// ErrViewNameTaken.
func InsertView(ctx context.Context, q pg.Querier, org string, v View, at time.Time) error {
	_, err := q.Exec(ctx, `insert into rk_views (id, org_id, model, owner, name, view_type, filter, filter_rows, columns, sort,
		group_by, board, page_size, shared_with, created_at, updated_at, filter_by, pivot) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $15, $16, $17)`,
		v.ID, org, v.Model, v.Owner, v.Name, v.ViewType, v.Filter, rowsJSON(v.FilterRows), orEmpty(v.Columns), v.Sort, v.GroupBy, v.Board,
		v.PageSize, orEmpty(v.SharedWith), at, v.FilterBy, pivotJSON(v.Pivot))
	if pg.IsCode(err, "23505") {
		return ErrViewNameTaken
	}
	return err
}

// UpdateView rewrites every stored key of v (by org, model and id) except created_at.
func UpdateView(ctx context.Context, q pg.Querier, org string, v View, at time.Time) error {
	res, err := q.Exec(ctx, `update rk_views set owner = $4, name = $5, view_type = $6, filter = $7, filter_rows = $8, columns = $9,
		sort = $10, group_by = $11, board = $12, page_size = $13, shared_with = $14, updated_at = $15, filter_by = $16, pivot = $17 where org_id = $1 and model = $2 and id = $3`,
		org, v.Model, v.ID, v.Owner, v.Name, v.ViewType, v.Filter, rowsJSON(v.FilterRows), orEmpty(v.Columns), v.Sort, v.GroupBy, v.Board,
		v.PageSize, orEmpty(v.SharedWith), at, v.FilterBy, pivotJSON(v.Pivot))
	if pg.IsCode(err, "23505") {
		return ErrViewNameTaken
	}
	if err == nil && res.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// DeleteView removes a view and its role defaults; it returns the roles whose default it was.
func DeleteView(ctx context.Context, q pg.Querier, org, model, id string) ([]string, error) {
	res, err := q.Query(ctx, `delete from rk_view_defaults where org_id = $1 and model = $2 and view_id = $3 returning role`, org, model, id)
	if err != nil {
		return nil, err
	}
	gone, err := q.Exec(ctx, `delete from rk_views where org_id = $1 and model = $2 and id = $3`, org, model, id)
	if err == nil && gone.RowsAffected() == 0 {
		return nil, ErrNotFound
	}
	return roleList(res), err
}

func roleList(res *pg.Result) []string {
	var out []string
	for _, r := range res.Rows {
		out = append(out, str(r[0]))
	}
	sort.Strings(out)
	return out
}

// ViewDefaults returns role → view id of model's role defaults.
func ViewDefaults(ctx context.Context, q pg.Querier, org, model string) (map[string]string, error) {
	res, err := q.Query(ctx, `select role, view_id from rk_view_defaults where org_id = $1 and model = $2`, org, model)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, r := range res.Rows {
		out[str(r[0])] = str(r[1])
	}
	return out, nil
}

// SetViewDefault makes view the default of role for model.
func SetViewDefault(ctx context.Context, q pg.Querier, org, model, role, view, by string, at time.Time) error {
	_, err := q.Exec(ctx, `insert into rk_view_defaults (org_id, model, role, view_id, set_by, at) values ($1, $2, $3, $4, $5, $6)
		on conflict (org_id, model, role) do update set view_id = excluded.view_id, set_by = excluded.set_by, at = excluded.at`,
		org, model, role, view, by, at)
	return err
}

// ClearViewDefault removes role's default for model; it returns the view that was the default ("" when none).
func ClearViewDefault(ctx context.Context, q pg.Querier, org, model, role string) (string, error) {
	res, err := q.Query(ctx, `delete from rk_view_defaults where org_id = $1 and model = $2 and role = $3 returning view_id`, org, model, role)
	if err != nil || len(res.Rows) == 0 {
		return "", err
	}
	return str(res.Rows[0][0]), nil
}

// DropViewDefaultsExcept removes the defaults of view whose role is not in keep ('*' in keep keeps them all); it
// returns the roles it removed.
func DropViewDefaultsExcept(ctx context.Context, q pg.Querier, org, model, view string, keep []string) ([]string, error) {
	for _, r := range keep {
		if r == "*" {
			return nil, nil
		}
	}
	res, err := q.Query(ctx, `delete from rk_view_defaults where org_id = $1 and model = $2 and view_id = $3 and not (role = any($4)) returning role`,
		org, model, view, orEmpty(keep))
	if err != nil {
		return nil, err
	}
	return roleList(res), nil
}

// MoveViewOwner hands every view and default set by from to the address to, when a member's e-mail changes (contract
// 0102 §2). Personal views the new address already owns are left over from a former member with that address and are
// dropped first; a shared one whose name a moving view also uses gets its id added to its name.
func MoveViewOwner(ctx context.Context, q pg.Querier, org, from, to string) error {
	for _, sql := range []string{
		`delete from rk_views where org_id = $1 and owner = $3 and cardinality(shared_with) = 0 and $2::text <> $3`,
		`update rk_views v set name = left(v.name, 80 - length(v.id) - 3) || ' (' || v.id || ')' where v.org_id = $1 and v.owner = $3 and exists (select 1 from rk_views o
			where o.org_id = v.org_id and o.model = v.model and o.owner = $2 and lower(o.name) = lower(v.name))`,
		`update rk_views set owner = $3 where org_id = $1 and owner = $2`,
		`update rk_views set filter_by = $3 where org_id = $1 and filter_by = $2`,
		`update rk_view_defaults set set_by = $3 where org_id = $1 and set_by = $2`,
	} {
		if _, err := q.Exec(ctx, sql, org, from, to); err != nil {
			return err
		}
	}
	return nil
}

// DeleteMemberViews removes the personal views of a member leaving org (contract 0102 §2), so a later member given
// the same address never finds them. Their shared views stay, managed by the owner and head office.
// The filters they wrote in shared views are marked as written by someone who left, so whoever later holds the
// address is not their author.
func DeleteMemberViews(ctx context.Context, q pg.Querier, org string, userID int64) error {
	if _, err := q.Exec(ctx, `delete from rk_views where org_id = $1 and cardinality(shared_with) = 0
		and owner = (select email from rk_users where id = $2)`, org, userID); err != nil {
		return err
	}
	_, err := q.Exec(ctx, `update rk_views set filter_by = 'left:' || (select email from rk_users where id = $2) where org_id = $1
		and (filter_by = (select email from rk_users where id = $2) or filter_by = '' and owner = (select email from rk_users where id = $2))`, org, userID)
	return err
}
