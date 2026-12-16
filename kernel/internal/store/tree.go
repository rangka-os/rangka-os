package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Tree models (contract 0112 §2). The parent link field is the truth; the materialised path in meta.TreePath (the
// record uids from the root down to the record, each followed by "/") is derived from it on every write, so subtree
// and ancestor queries are one indexed prefix match. Record uids never change, so a rename never touches a path.

// MaxTreeDepth bounds how deep a tree may be and how far a path walk goes, so stored data that loops (written behind
// the kernel's back) cannot make a query recurse for ever.
const MaxTreeDepth = 64

// ErrTreeCycle is a write that makes a record its own ancestor: the parent is the record itself or one of the
// records below it.
var ErrTreeCycle = errors.New("store: the parent is the record itself or one of its descendants")

// ErrTreeDepth is a write that puts a record deeper than MaxTreeDepth levels.
var ErrTreeDepth = fmt.Errorf("store: a tree is at most %d levels deep", MaxTreeDepth)

// LockTree serialises structure changes of one tree in one organisation for the rest of the transaction, so two
// concurrent re-parents cannot close a loop between them. Re-entrant within a transaction.
// In database mode it also checks the lock's last holder (MarkFresh), so the cycle walk sees its re-parent.
func LockTree(ctx context.Context, q pg.Querier, org, model string) error {
	lock := func(ctx context.Context, q pg.Querier) error {
		_, err := q.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, 112))", "rk_tree|"+org+"|"+model)
		return err
	}
	if err := lock(ctx, q); err != nil {
		return err
	}
	return MarkFresh(ctx, q, "tree|"+org+"|"+model, lock)
}

// TreeCycle reports whether making parent the parent of record name would close a loop: parent is name itself, or
// walking up the parent links from parent reaches name. A walk deeper than MaxTreeDepth is ErrTreeDepth.
func TreeCycle(ctx context.Context, q pg.Querier, org string, m *meta.Model, name, parent string) (bool, error) {
	if parent == "" || name == "" {
		return false, nil
	}
	if parent == name {
		return true, nil
	}
	t, p := pg.QuoteIdent(TableName(m.Name)), pg.QuoteIdent(m.Tree.Parent)
	res, err := q.Query(ctx, fmt.Sprintf(`with recursive up(name, depth) as (
	  select $2::text, 1
	  union all
	  select r.%[2]s, up.depth + 1 from %[1]s r join up on r.name = up.name
	   where r.org_id = $1 and r.%[2]s is not null and r.%[2]s <> '' and up.depth <= %[3]d
	) select coalesce(bool_or(name = $3), false), max(depth) from up`, t, p, MaxTreeDepth), org, parent, name)
	if err != nil {
		return false, err
	}
	if len(res.Rows) == 0 {
		return false, nil
	}
	if b, _ := res.Rows[0][0].(bool); b {
		return true, nil
	}
	if d := toInt(res.Rows[0][1]); d > MaxTreeDepth {
		return false, ErrTreeDepth
	}
	return false, nil
}

// treeRepath recomputes the path of record name and of every record below it from the parent links. A parent that is
// missing (or not pathed yet, as during a restore that brings a child back before its parent) makes the record a
// root; the parent's own repath fixes it later. Rows deeper than MaxTreeDepth keep their old path.
func treeRepath(ctx context.Context, q pg.Querier, org string, m *meta.Model, name string) error {
	t, p := pg.QuoteIdent(TableName(m.Name)), pg.QuoteIdent(m.Tree.Parent)
	// a row the uid backfill has not reached gets its uid now: the path is made of uids (contract 0101 §1a)
	if _, err := q.Exec(ctx, fmt.Sprintf("update %s set _rid = gen_random_uuid() where org_id = $1 and _rid is null", t), org); err != nil {
		return err
	}
	_, err := q.Exec(ctx, fmt.Sprintf(`with recursive sub(name, path, depth) as (
	  select n.name, coalesce((select pp.%[3]s from %[1]s pp where pp.org_id = n.org_id and pp.name = n.%[2]s and pp.name <> n.name), '') || n._rid::text || '/', 1
	    from %[1]s n where n.org_id = $1 and n.name = $2
	  union all
	  select c.name, sub.path || c._rid::text || '/', sub.depth + 1
	    from %[1]s c join sub on c.%[2]s = sub.name
	   where c.org_id = $1 and c.name <> sub.name and sub.depth < %[4]d
	) update %[1]s r set %[3]s = sub.path from sub where r.org_id = $1 and r.name = sub.name and r.%[3]s is distinct from sub.path`,
		t, p, pg.QuoteIdent(meta.TreePath), MaxTreeDepth), org, name)
	return err
}

// treeBefore is what an update needs of the stored row of a tree model: its parent and whether it has a path.
func treeBefore(ctx context.Context, q pg.Querier, org string, m *meta.Model, name string) (parent string, pathed, found bool, err error) {
	res, err := q.Query(ctx, fmt.Sprintf("select coalesce(%s, ''), %s is not null from %s where org_id = $1 and name = $2",
		pg.QuoteIdent(m.Tree.Parent), pg.QuoteIdent(meta.TreePath), pg.QuoteIdent(TableName(m.Name))), org, name)
	if err != nil || len(res.Rows) == 0 {
		return "", false, false, err
	}
	b, _ := res.Rows[0][1].(bool)
	return str(res.Rows[0][0]), b, true, nil
}

// TreeRelatives returns the names of the records strictly below record name (descendants) or strictly above it
// (ancestors, nearest last is not promised). A name that is not a record has none.
func TreeRelatives(ctx context.Context, q pg.Querier, org string, m *meta.Model, name string, descendants bool) (map[string]bool, error) {
	t, tp := pg.QuoteIdent(TableName(m.Name)), pg.QuoteIdent(meta.TreePath)
	var sql string
	if descendants {
		sql = fmt.Sprintf(`select d.name from %[1]s x join %[1]s d on d.org_id = x.org_id and d.%[2]s like x.%[2]s || '%%' and d.name <> x.name
		  where x.org_id = $1 and x.name = $2 and x.%[2]s is not null`, t, tp)
	} else {
		sql = fmt.Sprintf(`select a.name from %[1]s x join %[1]s a on a.org_id = x.org_id and a._rid::text = any(string_to_array(rtrim(x.%[2]s, '/'), '/')) and a.name <> x.name
		  where x.org_id = $1 and x.name = $2 and x.%[2]s is not null`, t, tp)
	}
	res, err := q.Query(ctx, sql, org, name)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(res.Rows))
	for _, row := range res.Rows {
		out[str(row[0])] = true
	}
	return out, nil
}

// TreeNode is one record of a tree as roll-ups read it: its parent and the names from the root down to it.
type TreeNode struct {
	Name, Parent string
	Line         []string // root first, the record itself last
}

// TreeNodes returns every record of a tree model in the organisation with its line from the root, ordered so that a
// record comes after its parent. Records without a path (not written since the model became a tree, before the
// migration's backfill) are their own root.
func TreeNodes(ctx context.Context, q pg.Querier, org string, m *meta.Model) ([]TreeNode, error) {
	t, tp := pg.QuoteIdent(TableName(m.Name)), pg.QuoteIdent(meta.TreePath)
	res, err := q.Query(ctx, fmt.Sprintf("select name, coalesce(%s, ''), coalesce(_rid::text, ''), coalesce(%s, '') from %s where org_id = $1 order by length(coalesce(%s, '')), name",
		pg.QuoteIdent(m.Tree.Parent), tp, t, tp), org)
	if err != nil {
		return nil, err
	}
	byRID := make(map[string]string, len(res.Rows))
	for _, row := range res.Rows {
		byRID[str(row[2])] = str(row[0])
	}
	out := make([]TreeNode, 0, len(res.Rows))
	for _, row := range res.Rows {
		n := TreeNode{Name: str(row[0]), Parent: str(row[1])}
		for _, rid := range strings.Split(strings.TrimSuffix(str(row[3]), "/"), "/") {
			if nm, ok := byRID[rid]; ok {
				n.Line = append(n.Line, nm)
			}
		}
		if len(n.Line) == 0 || n.Line[len(n.Line)-1] != n.Name {
			n.Line = []string{n.Name}
		}
		out = append(out, n)
	}
	return out, nil
}

// RepathTrees recomputes the path of every record of every installed tree model, in every organisation: the
// migration runs it, so a model that just became a tree (or whose parent field changed) gets its paths, and rows
// written behind the kernel's back are put right. Records in a loop keep no path.
func RepathTrees(ctx context.Context, q pg.Querier, reg *meta.Registry) error {
	for _, m := range reg.InstalledModels() {
		if m.Tree == nil || m.IsChild {
			continue
		}
		t, p, tp := pg.QuoteIdent(TableName(m.Name)), pg.QuoteIdent(m.Tree.Parent), pg.QuoteIdent(meta.TreePath)
		if _, err := q.Exec(ctx, fmt.Sprintf("update %s set _rid = gen_random_uuid() where _rid is null", t)); err != nil {
			return fmt.Errorf("tree %s: %w", m.Name, err)
		}
		if _, err := q.Exec(ctx, fmt.Sprintf(`with recursive sub(org_id, name, path, depth) as (
		  select n.org_id, n.name, n._rid::text || '/', 1 from %[1]s n
		   where n.%[2]s is null or n.%[2]s = '' or not exists (select 1 from %[1]s pp where pp.org_id = n.org_id and pp.name = n.%[2]s and pp.name <> n.name)
		  union all
		  select c.org_id, c.name, sub.path || c._rid::text || '/', sub.depth + 1
		    from %[1]s c join sub on c.org_id = sub.org_id and c.%[2]s = sub.name
		   where c.name <> sub.name and sub.depth < %[4]d
		), fresh as (
		  select r.org_id, r.name, sub.path from %[1]s r left join sub on sub.org_id = r.org_id and sub.name = r.name
		) update %[1]s r set %[3]s = fresh.path from fresh
		   where r.org_id = fresh.org_id and r.name = fresh.name and r.%[3]s is distinct from fresh.path`, t, p, tp, MaxTreeDepth)); err != nil {
			return fmt.Errorf("tree %s: %w", m.Name, err)
		}
	}
	return nil
}

// treeAfterInsert gives a new record of a tree model its path, and the records below it theirs (a restore brings a
// record back whose children may already be there).
func treeAfterInsert(ctx context.Context, q pg.Querier, org string, m *meta.Model, r Record) error {
	if m.Tree == nil || m.IsChild {
		return nil
	}
	if err := LockTree(ctx, q, org, m.Name); err != nil {
		return err
	}
	if str(r[m.Tree.Parent]) == str(r["name"]) && str(r["name"]) != "" {
		return ErrTreeCycle
	}
	return treeRepath(ctx, q, org, m, str(r["name"]))
}

// treeBeforeUpdate locks the tree and refuses a parent that would close a loop; repath tells the caller to recompute
// the subtree's paths after the write.
func treeBeforeUpdate(ctx context.Context, q pg.Querier, org string, m *meta.Model, oldName string, r Record) (repath bool, err error) {
	if m.Tree == nil || m.IsChild {
		return false, nil
	}
	if err := LockTree(ctx, q, org, m.Name); err != nil {
		return false, err
	}
	parent, pathed, found, err := treeBefore(ctx, q, org, m, oldName)
	if err != nil || !found {
		return false, err
	}
	np := str(r[m.Tree.Parent])
	if np != parent {
		// a rename moves the record's children with it only if they are renamed too; the loop is checked on the old
		// name, which the stored children still point at
		cyc, err := TreeCycle(ctx, q, org, m, oldName, np)
		if err != nil {
			return false, err
		}
		if cyc || np == str(r["name"]) {
			return false, ErrTreeCycle
		}
	}
	return np != parent || !pathed || str(r["name"]) != oldName, nil
}

// TreeIsGroup reports whether record name of tree model m is a group (its leaf_field is true). A missing record is not.
func TreeIsGroup(ctx context.Context, q pg.Querier, org string, m *meta.Model, name string) (bool, error) {
	if m.Tree == nil || m.Tree.LeafField == "" {
		return false, nil
	}
	res, err := q.Query(ctx, fmt.Sprintf("select coalesce(%s, false) from %s where org_id = $1 and name = $2",
		pg.QuoteIdent(m.Tree.LeafField), pg.QuoteIdent(TableName(m.Name))), org, name)
	if err != nil || len(res.Rows) == 0 {
		return false, err
	}
	b, _ := res.Rows[0][0].(bool)
	return b, nil
}

// TreeHasChildren reports whether any record of tree model m has record name as its parent.
func TreeHasChildren(ctx context.Context, q pg.Querier, org string, m *meta.Model, name string) (bool, error) {
	res, err := q.Query(ctx, fmt.Sprintf("select 1 from %s where org_id = $1 and %s = $2 and name <> $2 limit 1",
		pg.QuoteIdent(TableName(m.Name)), pg.QuoteIdent(m.Tree.Parent)), org, name)
	if err != nil {
		return false, err
	}
	return len(res.Rows) > 0, nil
}
