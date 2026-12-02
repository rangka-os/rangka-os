package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Package data steps and purge (contract 0004 §6.4, §7). A package never brings SQL: the three declared moves are
// compiled here, with every identifier checked against the name pattern, the registry and the live schema, and
// quoted.

// stepName is the pattern of a model or field name a data step may use (rkpkg-manifest.json $defs/name).
var stepName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// PendingStep is a declared data step of an installed package unit that rk_package_steps does not list yet.
type PendingStep struct {
	Unit string
	Step meta.DataStep
}

// PendingDataSteps lists the installed package units' data steps not yet in rk_package_steps, in version then id
// order (then unit, for steps of two units with the same version and id).
func PendingDataSteps(ctx context.Context, q pg.Querier, reg *meta.Registry) ([]PendingStep, error) {
	var units []string
	for _, a := range reg.Apps {
		if len(a.DataSteps) > 0 && !a.Detached && reg.IsPackage(a.Name) && reg.IsInstalled(a.Name) {
			units = append(units, a.Name)
		}
	}
	if len(units) == 0 {
		return nil, nil
	}
	r, err := q.Query(ctx, "select unit, step_id from rk_package_steps where unit = any($1)", pg.Array(units))
	if err != nil {
		return nil, fmt.Errorf("package steps: %w", err)
	}
	done := map[[2]string]bool{}
	for _, row := range r.Rows {
		done[[2]string{row[0].(string), row[1].(string)}] = true
	}
	var out []PendingStep
	for _, u := range units {
		for _, s := range reg.App[u].DataSteps {
			if !done[[2]string{u, s.ID}] {
				out = append(out, PendingStep{Unit: u, Step: s})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if c := meta.CompareVersions(a.Step.Since, b.Step.Since); c != 0 {
			return c < 0
		}
		if a.Step.ID != b.Step.ID {
			return a.Step.ID < b.Step.ID
		}
		return a.Unit < b.Unit
	})
	return out, nil
}

// checkStepShape refuses a step that is not exactly one move or names anything outside the name pattern, or a base
// or company column.
func checkStepShape(s meta.DataStep) error {
	n := 0
	var names []string
	var fieldNames []string
	if s.RenameField != nil {
		n++
		names = append(names, s.RenameField.Model)
		fieldNames = append(fieldNames, s.RenameField.From, s.RenameField.To)
	}
	if s.RenameModel != nil {
		n++
		names = append(names, s.RenameModel.From, s.RenameModel.To)
	}
	if s.CopyField != nil {
		n++
		names = append(names, s.CopyField.Model)
		fieldNames = append(fieldNames, s.CopyField.From, s.CopyField.To)
	}
	if s.ID == "" {
		return fmt.Errorf("data step has no id")
	}
	if n != 1 {
		return fmt.Errorf("data step %s: declare exactly one of rename_field, rename_model, copy_field", s.ID)
	}
	for _, x := range append(names, fieldNames...) {
		if !stepName.MatchString(x) {
			return fmt.Errorf("data step %s: %q is not a model or field name", s.ID, x)
		}
	}
	for _, f := range fieldNames {
		if reserved[f] || strings.HasPrefix(f, "x_") {
			return fmt.Errorf("data step %s: %q is a base or company column, which data steps never move", s.ID, f)
		}
	}
	return nil
}

// unitModel returns the model name of unit (one of its own, or of a module an app unit lists), or nil.
func unitModel(reg *meta.Registry, unit, name string) *meta.Model {
	m := reg.Models[name]
	a := reg.App[unit]
	if m == nil || a == nil {
		return nil
	}
	if m.App == unit {
		return m
	}
	if _, ok := a.Modules[m.App]; ok {
		return m
	}
	return nil
}

func columnField(m *meta.Model, name string) bool {
	f := m.Field(name)
	return f != nil && IsColumn(f)
}

// checkStepRegistry checks a step of unit against the registry: the model and the target field are the unit's (in
// the version being installed), and the name a rename moves away from is no longer there.
func checkStepRegistry(reg *meta.Registry, unit string, s meta.DataStep) error {
	if err := checkStepShape(s); err != nil {
		return fmt.Errorf("%s: %w", unit, err)
	}
	fieldMove := func(kind string, mv *meta.FieldMove, fromGone bool) error {
		m := unitModel(reg, unit, mv.Model)
		if m == nil {
			return fmt.Errorf("%s data step %s: %s names model %q, which %s does not have", unit, s.ID, kind, mv.Model, unit)
		}
		if !columnField(m, mv.To) {
			return fmt.Errorf("%s data step %s: %s target %q is not a field of %s", unit, s.ID, kind, mv.To, mv.Model)
		}
		if fromGone && m.Field(mv.From) != nil {
			return fmt.Errorf("%s data step %s: %s source %q is still a field of %s", unit, s.ID, kind, mv.From, mv.Model)
		}
		return nil
	}
	switch {
	case s.RenameField != nil:
		return fieldMove("rename_field", s.RenameField, true)
	case s.CopyField != nil:
		return fieldMove("copy_field", s.CopyField, false)
	default:
		mv := s.RenameModel
		if unitModel(reg, unit, mv.To) == nil {
			return fmt.Errorf("%s data step %s: rename_model target %q is not a model of %s", unit, s.ID, mv.To, unit)
		}
		if reg.Models[mv.From] != nil {
			return fmt.Errorf("%s data step %s: rename_model source %q is still a model", unit, s.ID, mv.From)
		}
	}
	return nil
}

// DataStepSQL is the forward and reverse SQL of one step and its risk (medium). A rename whose source is not in the
// live schema (a fresh install, or a step already done by hand) has nothing to do: its Step has no SQL. A rename
// whose source and target both exist, or a copy without its target column, is an error for an operator.
func DataStepSQL(s meta.DataStep, live *Live) (Step, error) {
	return dataStep(s, live, false)
}

// dataStep compiles a step; with apply it also renames in live what the step renames, so the model diff is planned
// against the schema as it will be after the step.
func dataStep(s meta.DataStep, live *Live, apply bool) (Step, error) {
	if err := checkStepShape(s); err != nil {
		return Step{}, err
	}
	var fwd, rev []string
	type rename struct{ table, from, to string }
	var ixRenames []rename // table (after the step) → index from → to
	switch {
	case s.RenameField != nil:
		mv := s.RenameField
		t := TableName(mv.Model)
		cols := live.Columns[t]
		if cols == nil || cols[mv.From] == "" {
			return Step{}, nil
		}
		if cols[mv.To] != "" {
			return Step{}, fmt.Errorf("data step %s: %s has both %s and %s; an operator merges them first", s.ID, t, mv.From, mv.To)
		}
		tq, fq, toq := pg.QuoteIdent(t), pg.QuoteIdent(mv.From), pg.QuoteIdent(mv.To)
		fwd = append(fwd, fmt.Sprintf("alter table %s rename column %s to %s", tq, fq, toq))
		rev = append(rev, fmt.Sprintf("alter table %s rename column %s to %s", tq, toq, fq))
		// the column's own indexes (ModelTable's <table>_<field>_idx and _uniq) follow it, so the model diff finds them
		for _, suffix := range []string{"_idx", "_uniq"} {
			from, to := identName(t+"_"+mv.From+suffix), identName(t+"_"+mv.To+suffix)
			if _, ok := live.TableIndexes[t][from]; ok && !live.Indexes[to] {
				if _, taken := live.TableIndexes[t][to]; !taken {
					ixRenames = append(ixRenames, rename{t, from, to})
				}
			}
		}
		if apply {
			renameColumn(live, t, mv.From, mv.To)
		}
	case s.RenameModel != nil:
		mv := s.RenameModel
		from, to := TableName(mv.From), TableName(mv.To)
		if live.Columns[from] == nil {
			return Step{}, nil
		}
		if live.Columns[to] != nil {
			return Step{}, fmt.Errorf("data step %s: both %s and %s exist; an operator merges them first", s.ID, from, to)
		}
		fq, toq := pg.QuoteIdent(from), pg.QuoteIdent(to)
		// the policy rk_org and row-level security belong to the table and move with it
		fwd = append(fwd, fmt.Sprintf("alter table %s rename to %s", fq, toq))
		rev = append(rev, fmt.Sprintf("alter table %s rename to %s", toq, fq))
		var ixs []string
		for ix := range live.TableIndexes[from] {
			if strings.HasPrefix(ix, from+"_") {
				ixs = append(ixs, ix)
			}
		}
		sort.Strings(ixs)
		for _, ix := range ixs {
			ixRenames = append(ixRenames, rename{to, ix, identName(to + ix[len(from):])})
		}
		if apply {
			renameTable(live, from, to)
		}
	default:
		mv := s.CopyField
		t := TableName(mv.Model)
		cols := live.Columns[t]
		if cols == nil || cols[mv.From] == "" {
			return Step{}, nil
		}
		typ := live.Types[t][mv.To]
		if typ == "" {
			typ = cols[mv.To]
		}
		if typ == "" {
			return Step{}, fmt.Errorf("data step %s: %s has no column %s to copy into", s.ID, t, mv.To)
		}
		if !typeRe.MatchString(typ) {
			return Step{}, fmt.Errorf("data step %s: %s.%s has type %q, which a copy does not cast to", s.ID, t, mv.To, typ)
		}
		tq, fq, toq := pg.QuoteIdent(t), pg.QuoteIdent(mv.From), pg.QuoteIdent(mv.To)
		fwd = append(fwd, fmt.Sprintf("update %s set %s = %s::%s", tq, toq, fq, typ))
		rev = append(rev, fmt.Sprintf("update %s set %s = null", tq, toq))
	}
	for _, r := range ixRenames {
		fq, toq := pg.QuoteIdent(r.from), pg.QuoteIdent(r.to)
		fwd = append(fwd, fmt.Sprintf("alter index %s rename to %s", fq, toq))
		rev = append(rev, fmt.Sprintf("alter index %s rename to %s", toq, fq))
		if apply {
			renameIndex(live, r.table, r.from, r.to)
		}
	}
	slices.Reverse(rev)
	return Step{SQL: strings.Join(fwd, ";\n"), Reverse: strings.Join(rev, ";\n"), Risk: RiskMedium}, nil
}

// typeRe is a column type a copy may cast to: one or more lowercase words, with an optional (precision[,scale]).
var typeRe = regexp.MustCompile(`^[a-z][a-z ]*(\([0-9]+(,[0-9]+)?\))?$`)

func renameColumn(live *Live, table, from, to string) {
	for _, m := range []map[string]map[string]string{live.Columns, live.Types} {
		if cols := m[table]; cols != nil {
			if v, ok := cols[from]; ok {
				cols[to] = v
				delete(cols, from)
			}
		}
	}
	for _, cols := range live.TableIndexes[table] {
		for i, c := range cols {
			if c == from {
				cols[i] = to
			}
		}
	}
}

func renameTable(live *Live, from, to string) {
	if v, ok := live.Columns[from]; ok {
		live.Columns[to] = v
		delete(live.Columns, from)
	}
	if v, ok := live.Types[from]; ok {
		live.Types[to] = v
		delete(live.Types, from)
	}
	if v, ok := live.TableIndexes[from]; ok {
		live.TableIndexes[to] = v
		delete(live.TableIndexes, from)
	}
	if live.RLS != nil {
		if v, ok := live.RLS[from]; ok {
			live.RLS[to] = v
			delete(live.RLS, from)
		}
	}
}

func renameIndex(live *Live, table, from, to string) {
	if ixs := live.TableIndexes[table]; ixs != nil {
		if v, ok := ixs[from]; ok {
			ixs[to] = v
			delete(ixs, from)
		}
	}
	if live.Indexes[from] {
		live.Indexes[to] = true
		delete(live.Indexes, from)
	}
}

// plannedDataStep is a pending step compiled for a migration: Step has no SQL when there was nothing to do; it is
// still recorded so it never runs.
type plannedDataStep struct {
	PendingStep
	Step Step
}

// record is the rk_package_steps row of a planned step.
func (p plannedDataStep) record(ctx context.Context, q pg.Querier) error {
	_, err := q.Exec(ctx, "insert into rk_package_steps (unit, step_id, reverse_sql) values ($1, $2, $3)", p.Unit, p.PendingStep.Step.ID, p.Step.Reverse)
	return err
}

// migrationStep is the step as the migration records it: rolling it back also forgets that it ran, so a later
// migrate runs it again.
func (p plannedDataStep) migrationStep() Step {
	s := p.Step
	s.Reverse += ";\ndelete from rk_package_steps where unit = " + pg.QuoteLiteral(p.Unit) + " and step_id = " + pg.QuoteLiteral(p.PendingStep.Step.ID)
	return s
}

// planDataSteps compiles the pending steps of reg against live: renames first (applied to live, so the model diff
// sees their result), copies after desired's columns exist. It returns the renames and the copies.
func planDataSteps(ctx context.Context, q pg.Querier, reg *meta.Registry, live *Live, desired []Table) (renames, copies []plannedDataStep, err error) {
	pending, err := PendingDataSteps(ctx, q, reg)
	if err != nil {
		return nil, nil, err
	}
	for _, p := range pending {
		if err := checkStepRegistry(reg, p.Unit, p.Step); err != nil {
			return nil, nil, err
		}
		if p.Step.CopyField != nil {
			continue
		}
		st, err := dataStep(p.Step, live, true)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", p.Unit, err)
		}
		renames = append(renames, plannedDataStep{p, st})
	}
	for _, p := range pending {
		if p.Step.CopyField == nil {
			continue
		}
		// the target column may be new in this migration: its type is the model's
		t := TableName(p.Step.CopyField.Model)
		after := &Live{Columns: map[string]map[string]string{}, Types: map[string]map[string]string{}}
		if cols := live.Columns[t]; cols != nil {
			after.Columns[t] = map[string]string{}
			after.Types[t] = map[string]string{}
			for c, v := range cols {
				after.Columns[t][c] = v
			}
			for c, v := range live.Types[t] {
				after.Types[t][c] = v
			}
			for _, d := range desired {
				if d.Name != t {
					continue
				}
				for _, c := range d.Columns {
					if after.Types[t][c.Name] == "" {
						after.Types[t][c.Name] = c.Type
					}
				}
			}
		}
		st, err := dataStep(p.Step, after, false)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", p.Unit, err)
		}
		copies = append(copies, plannedDataStep{p, st})
	}
	return renames, copies, nil
}

// ErrPurgeRefused is returned (wrapped) when a unit cannot be purged: it is not detached, or an installed model links
// to one of its models.
var ErrPurgeRefused = errors.New("purge refused")

// PurgeTables drops r_<model> and every _del_*_r_<model> twin for each model, in the caller's transaction. Each name
// is checked against the name pattern, and only tables named TableName(model) or its soft-delete pattern are dropped.
// It returns the dropped tables, sorted.
func PurgeTables(ctx context.Context, tx pg.Querier, models []string) (dropped []string, err error) {
	keep := map[string]bool{}
	var names []string
	for _, m := range models {
		if !stepName.MatchString(m) {
			return nil, fmt.Errorf("purge: %q is not a model name", m)
		}
		keep[TableName(m)] = true
		names = append(names, TableName(m))
	}
	if len(names) == 0 {
		return nil, nil
	}
	r, err := tx.Query(ctx, `select tablename::text from pg_tables where schemaname = current_schema()
		and (tablename = any($1) or tablename like '\_del\_%')`, pg.Array(names))
	if err != nil {
		return nil, err
	}
	for _, row := range r.Rows {
		if t := row[0].(string); keptTable(t, keep) != "" {
			dropped = append(dropped, t)
		}
	}
	sort.Strings(dropped)
	for _, t := range dropped {
		if _, err := tx.Exec(ctx, "drop table "+pg.QuoteIdent(t)); err != nil {
			return nil, fmt.Errorf("drop table %s: %w", t, err)
		}
	}
	return dropped, nil
}

// PurgeUnit drops the tables of a detached unit's models (contract 0004 §7, step 4) and writes the audit row
// package.purged, in one transaction. It refuses (ErrPurgeRefused) unless the unit is detached and no installed model
// links to one of its models. The backup before it is the caller's (Task 7's apply); this is the primitive.
func PurgeUnit(ctx context.Context, db *pg.Pool, reg *meta.Registry, unit, actor string) ([]string, error) {
	a := reg.App[unit]
	if a == nil || !a.Detached {
		return nil, fmt.Errorf("%s is not a detached unit: %w", unit, ErrPurgeRefused)
	}
	models := slices.Clone(a.Models)
	sort.Strings(models)
	own := map[string]bool{}
	for _, m := range models {
		own[m] = true
	}
	var links []string
	for _, m := range reg.InstalledModels() {
		if own[m.Name] {
			continue
		}
		for _, f := range m.Fields {
			if (f.Type == "link" || f.Type == "table") && own[f.To] {
				links = append(links, m.Name+"."+f.Name+" → "+f.To)
			}
		}
	}
	if len(links) > 0 {
		sort.Strings(links)
		return nil, fmt.Errorf("installed models link to %s: %s: %w", unit, strings.Join(links, ", "), ErrPurgeRefused)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	dropped, err := PurgeTables(ctx, tx, models)
	if err != nil {
		return nil, err
	}
	if err := Audit(ctx, tx, "", actor, "package.purged", unit, fmt.Sprintf("dropped %d table(s) of detached unit %s", len(dropped), unit),
		map[string]any{"unit": unit, "version": a.Version, "models": models, "tables": dropped}); err != nil {
		return nil, err
	}
	return dropped, tx.Commit(ctx)
}
