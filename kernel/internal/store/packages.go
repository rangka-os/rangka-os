package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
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

// stepID is the pattern of a data step id (rkpkg-manifest.json $defs/dataStep id).
var stepID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// stepName is the pattern of a model or field name a data step may use (rkpkg-manifest.json $defs/name).
var stepName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// PendingStep is a declared data step of an installed package unit that rk_package_steps does not list yet.
type PendingStep struct {
	Unit string
	Step meta.DataStep
}

// StepsDone maps a package unit to a version: its data steps with since at or below that version count as applied
// though rk_package_steps does not list them yet. An adopted copy (contract 0004 §10) already runs that version's
// schema, so its steps are recorded at apply (RecordStepsDone) rather than run.
type StepsDone map[string]string

func (d StepsDone) covers(unit string, s meta.DataStep) bool {
	v, ok := d[unit]
	return ok && meta.CompareVersions(s.Since, v) <= 0
}

// PendingDataSteps lists the installed package units' data steps not yet in rk_package_steps, in version then id
// order (then unit, for steps of two units with the same version and id).
func PendingDataSteps(ctx context.Context, q pg.Querier, reg *meta.Registry) ([]PendingStep, error) {
	return PendingDataStepsExcept(ctx, q, reg, nil)
}

// RecordStepsDone records the steps done covers as applied, with no reverse, in q, and returns the step ids it
// inserted per unit (a row already there is left alone), so a failed apply can forget them (ForgetSteps).
func RecordStepsDone(ctx context.Context, q pg.Querier, reg *meta.Registry, done StepsDone) (map[string][]string, error) {
	out := map[string][]string{}
	for _, unit := range slices.Sorted(maps.Keys(done)) {
		a := reg.App[unit]
		if a == nil {
			continue
		}
		for _, st := range a.DataSteps {
			if !done.covers(unit, st) {
				continue
			}
			r, err := q.Query(ctx, "insert into rk_package_steps (unit, step_id, reverse_sql) values ($1, $2, '') on conflict do nothing returning step_id", unit, st.ID)
			if err != nil {
				return out, fmt.Errorf("package steps: %w", err)
			}
			if len(r.Rows) > 0 {
				out[unit] = append(out[unit], st.ID)
			}
		}
	}
	return out, nil
}

// ForgetSteps deletes the rk_package_steps rows RecordStepsDone inserted.
func ForgetSteps(ctx context.Context, q pg.Querier, ids map[string][]string) error {
	for unit, steps := range ids {
		if _, err := q.Exec(ctx, "delete from rk_package_steps where unit = $1 and step_id = any($2)", unit, pg.Array(steps)); err != nil {
			return err
		}
	}
	return nil
}

// PendingDataStepsExcept is PendingDataSteps without the steps done covers.
func PendingDataStepsExcept(ctx context.Context, q pg.Querier, reg *meta.Registry, skip StepsDone) ([]PendingStep, error) {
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
			if !done[[2]string{u, s.ID}] && !skip.covers(u, s) {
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
	if !stepID.MatchString(s.ID) {
		return fmt.Errorf("data step id %q is not lowercase letters, digits, '.', '_' and '-'", s.ID)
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

// modelKeyed are the kernel tables whose rows name a model in their model column (attachments, approvals, portal
// links, record history, Sampah entries, comments, assignments, bulk edits, saved views and their role defaults, and the
// delivery schedules of saved views, contract 0121 §3; repeats and their runs, 0144 §2; reminders, 0145 §2): rename_model moves those rows
// with the table, and a purge deletes them. Other kernel rows that mention a model keep the old name on purpose:
// rk_audit (the audit log), rk_idempotency and rk_flow_keys (short-lived dedupe keys of <model>/<name>), rk_notices
// (links already sent).
var modelKeyed = []string{"rk_approvals", "rk_attachments", "rk_portal_links", "rk_record_versions", "rk_deleted_records",
	"rk_comments", "rk_assignments", "rk_bulk_edits", "rk_views", "rk_view_defaults", "rk_delivery_schedules",
	"rk_repeats", "rk_repeat_runs", "rk_reminders",
	"rk_assign_turns", "rk_follows", "rk_record_tags", "rk_shares"} // contracts 0150, 0151

// modelRenamed are modelKeyed plus the tables a rename_model moves but a purge keeps: the register of personal data
// requests (contract 0128 §2) is kept for good, whatever happens to the model.
var modelRenamed = append(append([]string{}, modelKeyed...), "rk_data_requests")

// DataStepSQL is the forward and reverse SQL of one step and its risk (medium), compiled against the live schema and
// the desired tables (Tables of the version being installed). A step whose source is not in the live schema (a fresh
// install, or a step already done by hand) has nothing to do: its Step has no SQL. A rename whose source and target
// both exist, a copy into a column that already exists, and a copy between types that do not cast are errors for an
// operator.
func DataStepSQL(s meta.DataStep, live *Live, desired []Table) (Step, error) {
	return dataStep(s, live, desired, false)
}

func desiredTable(desired []Table, name string) *Table {
	for i := range desired {
		if desired[i].Name == name {
			return &desired[i]
		}
	}
	return nil
}

// typeClass groups column types whose values a copy may cast between.
func typeClass(t string) string {
	t = strings.TrimSpace(t)
	if i := strings.IndexByte(t, '('); i >= 0 {
		t = strings.TrimSpace(t[:i])
	}
	switch t {
	case "text", "character varying", "character":
		return "text"
	case "bigint", "integer", "smallint", "numeric", "double precision", "real":
		return "number"
	case "date", "timestamp with time zone", "timestamptz", "timestamp without time zone":
		return "time"
	}
	return t
}

// castable reports whether a copy from a column of type from into one of type to is allowed: the same class, into
// text, or out of text (a value that does not parse fails the migration, which then changes nothing).
func castable(from, to string) bool {
	f, t := typeClass(from), typeClass(to)
	return f == t || t == "text" || f == "text"
}

// dataStep compiles a step; with apply it also renames in live what the step renames, so the model diff is planned
// against the schema as it will be after the step.
func dataStep(s meta.DataStep, live *Live, desired []Table, apply bool) (Step, error) {
	if err := checkStepShape(s); err != nil {
		return Step{}, err
	}
	var fwd, rev []string
	type rename struct{ table, from, to string }
	var ixRenames []rename // table (after the step), index from → to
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
		// both names passed stepName, so the literals hold only [a-z0-9_]
		fl, tl := pg.QuoteLiteral(mv.From), pg.QuoteLiteral(mv.To)
		for _, kt := range modelRenamed {
			fwd = append(fwd, fmt.Sprintf("update %s set model = %s where model = %s", kt, tl, fl))
			rev = append(rev, fmt.Sprintf("update %s set model = %s where model = %s", kt, fl, tl))
		}
		// the indexes the model's table has (its primary key and ModelTable's indexes, named <table>_<suffix>) take
		// the new table's names, so the model diff finds them instead of building them twice
		suffixes := []string{"pkey"}
		if d := desiredTable(desired, to); d != nil {
			for _, ix := range d.Indexes {
				if ix.suffix != "" {
					suffixes = append(suffixes, ix.suffix)
				}
			}
		}
		for _, suf := range suffixes {
			old, nu := identName(from+"_"+suf), identName(to+"_"+suf)
			if _, ok := live.TableIndexes[from][old]; ok && !live.Indexes[nu] {
				ixRenames = append(ixRenames, rename{to, old, nu})
			}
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
		if cols[mv.To] != "" {
			return Step{}, fmt.Errorf("data step %s: %s already has a column %s; a copy only fills a column this migration adds, so an operator moves the data", s.ID, t, mv.To)
		}
		typ := ""
		if d := desiredTable(desired, t); d != nil {
			for _, c := range d.Columns {
				if c.Name == mv.To {
					typ = c.Type
				}
			}
		}
		if typ == "" || !typeRe.MatchString(typ) {
			return Step{}, fmt.Errorf("data step %s: the model adds no column %s to %s to copy into", s.ID, mv.To, t)
		}
		src := live.Types[t][mv.From]
		if src == "" {
			src = cols[mv.From]
		}
		if !castable(src, typ) {
			return Step{}, fmt.Errorf("data step %s: %s.%s is %s and %s is %s; a copy does not cast between them", s.ID, t, mv.From, src, mv.To, typ)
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

// cloneLive is a deep copy of live, for previews that must not change the caller's.
func cloneLive(live *Live) *Live {
	cp := func(m map[string]map[string]string) map[string]map[string]string {
		out := make(map[string]map[string]string, len(m))
		for k, v := range m {
			out[k] = maps.Clone(v)
		}
		return out
	}
	out := &Live{Columns: cp(live.Columns), Types: cp(live.Types), Indexes: maps.Clone(live.Indexes), RLS: maps.Clone(live.RLS),
		TableIndexes: make(map[string]map[string][]string, len(live.TableIndexes))}
	if out.Indexes == nil {
		out.Indexes = map[string]bool{}
	}
	for t, ixs := range live.TableIndexes {
		m := make(map[string][]string, len(ixs))
		for ix, cols := range ixs {
			m[ix] = slices.Clone(cols)
		}
		out.TableIndexes[t] = m
	}
	return out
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

// DataStepError is a pending data step that does not compile against the registry or the live schema: it needs an
// operator. Database errors are not wrapped in it.
type DataStepError struct{ Err error }

func (e *DataStepError) Error() string { return e.Err.Error() }

func (e *DataStepError) Unwrap() error { return e.Err }

// planDataSteps compiles the pending steps of reg against live: renames first (applied to live, so the model diff
// sees their result), then copies, checked against live after the renames (their target must be a column this
// migration adds) and desired. It returns the renames and the copies.
func planDataSteps(ctx context.Context, q pg.Querier, reg *meta.Registry, live *Live, desired []Table, skip StepsDone) (renames, copies []plannedDataStep, err error) {
	pending, err := PendingDataStepsExcept(ctx, q, reg, skip)
	if err != nil {
		return nil, nil, err
	}
	for _, p := range pending {
		if err := checkStepRegistry(reg, p.Unit, p.Step); err != nil {
			return nil, nil, &DataStepError{err}
		}
		if p.Step.CopyField != nil {
			continue
		}
		st, err := dataStep(p.Step, live, desired, true)
		if err != nil {
			return nil, nil, &DataStepError{fmt.Errorf("%s: %w", p.Unit, err)}
		}
		renames = append(renames, plannedDataStep{p, st})
	}
	for _, p := range pending {
		if p.Step.CopyField == nil {
			continue
		}
		st, err := dataStep(p.Step, live, desired, false)
		if err != nil {
			return nil, nil, &DataStepError{fmt.Errorf("%s: %w", p.Unit, err)}
		}
		copies = append(copies, plannedDataStep{p, st})
	}
	return renames, copies, nil
}

// PreviewDataSteps compiles reg's pending data steps against live as MigrateWith would run them, without changing
// live or the database: the steps in their order (renames, then copies; the model diff runs between them, and a
// migration records each one with a reverse that also forgets it ran), and the schema after the renames, which is
// what PlanSteps should diff against (contract 0004 §6, for the upgrade plan and change-set checks).
func PreviewDataSteps(ctx context.Context, q pg.Querier, reg *meta.Registry, live *Live) (steps []Step, after *Live, err error) {
	return PreviewDataStepsExcept(ctx, q, reg, live, nil)
}

// PreviewDataStepsExcept is PreviewDataSteps without the steps skip covers (an adopt's, recorded at apply).
func PreviewDataStepsExcept(ctx context.Context, q pg.Querier, reg *meta.Registry, live *Live, skip StepsDone) (steps []Step, after *Live, err error) {
	after = cloneLive(live)
	renames, copies, err := planDataSteps(ctx, q, reg, after, Tables(reg), skip)
	if err != nil {
		return nil, nil, err
	}
	for _, p := range append(renames, copies...) {
		if p.Step.SQL != "" {
			steps = append(steps, p.Step)
		}
	}
	return steps, after, nil
}

// ErrPurgeRefused is returned (wrapped) when a unit cannot be purged: it is not detached, or an installed model links
// to one of its models.
var ErrPurgeRefused = errors.New("purge refused")

// purgeTables drops r_<model> and every _del_*_r_<model> twin for each model, in the caller's transaction. Each name
// is checked against the name pattern, and only tables named TableName(model) or its soft-delete pattern are dropped.
// Unexported: PurgeUnit is the entry point, which checks the models are a detached unit's and no installed table.
// It returns the dropped tables, sorted.
func purgeTables(ctx context.Context, tx pg.Querier, models []string, installed map[string]bool) (dropped []string, err error) {
	keep := map[string]bool{}
	var names, joins []string
	for _, m := range models {
		if !stepName.MatchString(m) {
			return nil, fmt.Errorf("purge: %q is not a model name", m)
		}
		keep[TableName(m)] = true
		names = append(names, TableName(m))
		joins = append(joins, strings.ReplaceAll(TableName(m), "_", "\\_")+"\\_\\_%") // its multilink join tables (contract 0115)
	}
	if len(names) == 0 {
		return nil, nil
	}
	r, err := tx.Query(ctx, `select tablename::text from pg_tables where schemaname = current_schema()
		and (tablename = any($1) or tablename like any($2) or tablename like '\_del\_%')`, pg.Array(names), pg.Array(joins))
	if err != nil {
		return nil, err
	}
	for _, row := range r.Rows {
		if t := row[0].(string); keptTable(t, keep) != "" && !installed[t] { // never an installed model's or join table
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

// PurgeRefusal is why a unit cannot be purged; errors.Is(err, ErrPurgeRefused) holds. Links lists the installed
// fields that point at the unit's models (model.field → target), sorted; empty when the refusal is another one.
type PurgeRefusal struct {
	Unit, Reason string
	Links        []string
}

func (e *PurgeRefusal) Error() string { return e.Reason + ": " + ErrPurgeRefused.Error() }

func (e *PurgeRefusal) Unwrap() error { return ErrPurgeRefused }

// PurgeCheck refuses (*PurgeRefusal) a purge of unit unless it is detached in reg, none of its models is also an
// installed model or table, and no installed model links to one of them. PurgeUnit runs it again before it drops.
func PurgeCheck(reg *meta.Registry, unit string) ([]string, error) {
	a := reg.App[unit]
	if a == nil || !a.Detached {
		return nil, &PurgeRefusal{Unit: unit, Reason: unit + " is not a detached unit"}
	}
	models := slices.Clone(a.Models)
	sort.Strings(models)
	// a model name the installed site also has (another unit's model of the same name) shares its table: refuse
	installedTables := map[string]bool{}
	for _, t := range Tables(reg) {
		installedTables[t.Name] = true
	}
	own := map[string]bool{}
	var shared []string
	for _, m := range models {
		own[m] = true
		if reg.Model(m) != nil || installedTables[TableName(m)] {
			shared = append(shared, m)
		}
	}
	if len(shared) > 0 {
		return nil, &PurgeRefusal{Unit: unit, Reason: fmt.Sprintf("%s shares model(s) %s with the installed site, whose tables a purge would drop", unit, strings.Join(shared, ", "))}
	}
	var links []string
	for _, m := range reg.InstalledModels() {
		if own[m.Name] {
			continue
		}
		for _, f := range m.Fields {
			if (f.Type == "link" || f.Type == "multilink" || f.Type == "table") && own[f.To] {
				links = append(links, m.Name+"."+f.Name+" → "+f.To)
			}
		}
	}
	if len(links) > 0 {
		sort.Strings(links)
		return nil, &PurgeRefusal{Unit: unit, Reason: fmt.Sprintf("installed models link to %s: %s", unit, strings.Join(links, ", ")), Links: links}
	}
	return models, nil
}

// PurgeUnit drops the tables of a detached unit's models (contract 0004 §7, step 4), deletes the kernel rows keyed by
// those models (modelKeyed: attachments, approvals, portal links, history, Sampah, comments, saved views) and writes
// the audit row package.purged, in one transaction. It refuses (PurgeCheck) unless the unit is detached and no installed model links to one of its models.
// The backup before it is the caller's (the change-set apply); this is the primitive. Attachment blobs stay in the
// files dir: rows of other models may share a blob, and the backup holds them.
// backup is the archive taken before the purge; the audit row names it. The purge runs installation-wide (pg.WithOrg
// ""), whatever org the caller's context carries: row-level security would otherwise limit the row deletes to one org.
func PurgeUnit(ctx context.Context, db *pg.Pool, reg *meta.Registry, unit, actor, backup string) ([]string, error) {
	ctx = pg.WithOrg(ctx, "")
	models, err := PurgeCheck(reg, unit)
	if err != nil {
		return nil, err
	}
	a := reg.App[unit]
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	installed := map[string]bool{}
	for _, t := range Tables(reg) {
		installed[t.Name] = true
	}
	dropped, err := purgeTables(ctx, tx, models, installed)
	if err != nil {
		return nil, err
	}
	rows := map[string]int64{}
	for _, t := range modelKeyed {
		r, err := tx.Exec(ctx, "delete from "+pg.QuoteIdent(t)+" where model = any($1)", pg.Array(models))
		if err != nil {
			return nil, fmt.Errorf("purge %s rows: %w", t, err)
		}
		rows[t] = r.RowsAffected()
	}
	if err := Audit(ctx, tx, "", actor, "package.purged", unit, fmt.Sprintf("dropped %d table(s) of detached unit %s", len(dropped), unit),
		map[string]any{"unit": unit, "version": a.Version, "models": models, "tables": dropped, "kernel_rows": rows, "backup": backup}); err != nil {
		return nil, err
	}
	return dropped, tx.Commit(ctx)
}

// ReverseDataSteps undoes the recorded renames (rename_field, rename_model) of unit that a version above version
// introduced (since > version), newest first, and forgets them in rk_package_steps, in one transaction, so a later
// upgrade runs them again (contract 0004 §5: a package revert). copy_field steps are kept as they are, recorded: their
// target column stays (a removed field keeps its column) and holds the copied values, and a copy never runs into an
// existing column, so running it again would block the next upgrade. reg is the registry that has the newer version,
// whose manifest says when each step came. A reverse that would drop a kept table (keep, KeepTables) is refused. It
// runs installation-wide (pg.WithOrg ""): a rename_model reverse moves kernel rows of every org. It returns the
// reversed step ids.
func ReverseDataSteps(ctx context.Context, db *pg.Pool, reg *meta.Registry, unit, version string, keep map[string]bool) ([]string, error) {
	ctx = pg.WithOrg(ctx, "")
	a := reg.App[unit]
	if a == nil || len(a.DataSteps) == 0 {
		return nil, nil
	}
	newer := map[string]meta.DataStep{}
	var ids []string
	for _, s := range a.DataSteps {
		if s.CopyField != nil {
			continue
		}
		if version == "" || meta.CompareVersions(s.Since, version) > 0 {
			newer[s.ID] = s
			ids = append(ids, s.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	r, err := tx.Query(ctx, "select step_id, reverse_sql from rk_package_steps where unit = $1 and step_id = any($2) for update", unit, pg.Array(ids))
	if err != nil {
		return nil, fmt.Errorf("package steps: %w", err)
	}
	type rec struct {
		step    meta.DataStep
		reverse string
	}
	var recs []rec
	for _, row := range r.Rows {
		recs = append(recs, rec{newer[row[0].(string)], row[1].(string)})
	}
	// migrate runs renames by since, then id: undo them newest first
	sort.SliceStable(recs, func(i, j int) bool {
		a, b := recs[i].step, recs[j].step
		if c := meta.CompareVersions(a.Since, b.Since); c != 0 {
			return c > 0
		}
		return a.ID > b.ID
	})
	var done []string
	for _, x := range recs {
		if t := dropsKept(x.reverse, keep); t != "" {
			return nil, fmt.Errorf("reverse of %s/%s would drop %s, which belongs to a detached unit and is kept", unit, x.step.ID, t)
		}
		if strings.TrimSpace(x.reverse) != "" {
			if _, err := tx.Exec(ctx, x.reverse); err != nil {
				return nil, fmt.Errorf("reverse of %s/%s: %w", unit, x.step.ID, err)
			}
		}
		if _, err := tx.Exec(ctx, "delete from rk_package_steps where unit = $1 and step_id = $2", unit, x.step.ID); err != nil {
			return nil, err
		}
		done = append(done, x.step.ID)
	}
	return done, tx.Commit(ctx)
}
