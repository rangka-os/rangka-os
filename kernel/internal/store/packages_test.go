package store

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0004 §6.4 (data steps) and §7 (detached tables are kept, purge).

const pkgConfig = "locale: id-ID\ncurrency: IDR\ntimezone: Asia/Jakarta\n"

var pipelineV1 = map[string]string{
	"module.rk":          "name: pipeline\nversion: 1.0.0\ntitle: {id: Pipa, en: Pipeline}\nrequires: {rangka: '>=0.5'}\n",
	"models/lead.rk":     "name: lead\nlabel: {id: Prospek}\nfields:\n  - {name: title, type: data, label: {id: Judul}}\n",
	"models/deal.rk":     "name: deal\nlabel: {id: Peluang}\nfields:\n  - {name: title, type: data, label: {id: Judul}}\n  - {name: amount, type: currency, label: {id: Nilai}, index: true}\n  - {name: stage, type: data, label: {id: Tahap}}\n",
	"models/activity.rk": "name: activity\nlabel: {id: Kegiatan}\nfields:\n  - {name: subject, type: data, label: {id: Hal}, index: true}\n",
}

var pipelineV2 = map[string]string{
	"module.rk":      "name: pipeline\nversion: 2.0.0\ntitle: {id: Pipa, en: Pipeline}\nrequires: {rangka: '>=0.5'}\n",
	"models/lead.rk": "name: lead\nlabel: {id: Prospek}\nfields:\n  - {name: title, type: data, label: {id: Judul}}\n",
	"models/deal.rk": "name: deal\nlabel: {id: Peluang}\nfields:\n  - {name: title, type: data, label: {id: Judul}}\n  - {name: value, type: currency, label: {id: Nilai}, index: true}\n  - {name: stage, type: data, label: {id: Tahap}}\n  - {name: stage_name, type: data, label: {id: Nama tahap}}\n",
	"models/task.rk": "name: task\nlabel: {id: Tugas}\nfields:\n  - {name: subject, type: data, label: {id: Hal}, index: true}\n",
}

var pipelineSteps = []meta.DataStep{
	{ID: "deal-amount-value", Since: "2.0.0", RenameField: &meta.FieldMove{Model: "deal", From: "amount", To: "value"}},
	{ID: "activity-task", Since: "2.0.0", RenameModel: &meta.ModelMove{From: "activity", To: "task"}},
	{ID: "deal-stage-name", Since: "2.0.0", CopyField: &meta.FieldMove{Model: "deal", From: "stage", To: "stage_name"}},
}

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// pkgRegistry loads a site whose only unit is the package pipeline read from files; extra are site company models
// (models/<name>.rk).
func pkgRegistry(t *testing.T, files map[string]string, detached bool, steps []meta.DataStep, extra map[string]string) *meta.Registry {
	t.Helper()
	reg, rep := loadPkg(t, files, detached, steps, extra)
	if rep.Errors() > 0 {
		t.Fatalf("metadata errors: %v", rep.All())
	}
	return reg
}

func loadPkg(t *testing.T, files map[string]string, detached bool, steps []meta.DataStep, extra map[string]string) (*meta.Registry, *meta.Report) {
	t.Helper()
	root := t.TempDir()
	apps, modules := filepath.Join(root, "apps"), filepath.Join(root, "modules")
	for _, d := range []string{apps, modules} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	siteFiles := map[string]string{"config.rk": pkgConfig}
	for k, v := range extra {
		siteFiles[k] = v
	}
	site := writeTree(t, siteFiles)
	version := "1.0.0"
	if strings.Contains(files["module.rk"], "2.0.0") {
		version = "2.0.0"
	}
	u := meta.PackageUnit{Name: "pipeline", Kind: meta.KindModule, Version: version, Tree: "sha256:test", Dir: writeTree(t, files),
		Source: meta.SourceIndex, Key: "rk-test", Detached: detached, DataSteps: steps}
	return meta.ValidateOpts(meta.Options{AppsDir: apps, ModulesDir: modules, SiteDir: site, Packages: []meta.PackageUnit{u}}, nil, schema.Embedded())
}

func pkgDB(t *testing.T) (context.Context, *pg.Pool) {
	t.Helper()
	ctx := context.Background()
	db, err := pg.NewPool(ctx, testdb.New(t), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return ctx, db
}

func mustExec(t *testing.T, ctx context.Context, q pg.Querier, sql string, args ...any) {
	t.Helper()
	if _, err := q.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func scalar(t *testing.T, ctx context.Context, q pg.Querier, sql string, args ...any) any {
	t.Helper()
	r, err := q.Query(ctx, sql, args...)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	if len(r.Rows) == 0 {
		return nil
	}
	return r.Rows[0][0]
}

func tableExists(t *testing.T, ctx context.Context, q pg.Querier, name string) bool {
	return scalar(t, ctx, q, "select count(*) from pg_tables where schemaname = current_schema() and tablename = $1", name).(int64) == 1
}

func columnExists(t *testing.T, ctx context.Context, q pg.Querier, table, col string) bool {
	return scalar(t, ctx, q, `select count(*) from information_schema.columns where table_schema = current_schema()
		and table_name = $1 and column_name = $2`, table, col).(int64) == 1
}

func TestPlanStepsKeepsDetachedTables(t *testing.T) {
	live := &Live{
		Columns: map[string]map[string]string{
			"r_lead":               {"org_id": "text", "name": "text", "title": "text"},
			"_del_20261001_r_lead": {"org_id": "text", "name": "text"},
		},
		TableIndexes: map[string]map[string][]string{"r_lead": {"r_lead_pkey": {"org_id", "name"}}},
	}
	keep := map[string]bool{"r_lead": true}
	later := day0.AddDate(0, 0, 40)
	steps, notes := PlanSteps(nil, live, later, true, keep)
	for _, s := range steps {
		if strings.Contains(s.SQL, "r_lead") || strings.Contains(s.Reverse, "r_lead") {
			t.Errorf("a step touches a kept table: %s", s.SQL)
		}
	}
	found := false
	for _, n := range notes {
		found = found || (strings.Contains(n, "r_lead") && strings.Contains(n, "detached"))
	}
	if !found {
		t.Errorf("no note says r_lead is kept for a detached unit: %v", notes)
	}
}

func TestPlanStepsKeepIgnoresOthers(t *testing.T) {
	live := &Live{Columns: map[string]map[string]string{
		"r_old":  {"org_id": "text", "name": "text"},
		"r_lead": {"org_id": "text", "name": "text"},
	}}
	steps, _ := PlanSteps(nil, live, day0, true, map[string]bool{"r_lead": true})
	if len(steps) != 1 || !strings.HasPrefix(steps[0].SQL, `alter table "r_old" rename to "_del_20261103_r_old"`) {
		t.Fatalf("steps: %+v", steps)
	}
}

func TestKeepTables(t *testing.T) {
	reg := pkgRegistry(t, pipelineV1, true, nil, nil)
	want := map[string]bool{"r_lead": true, "r_deal": true, "r_activity": true}
	if got := KeepTables(reg); !reflect.DeepEqual(got, want) {
		t.Fatalf("KeepTables = %v, want %v", got, want)
	}
}

func TestMigrateWithKeepsDetached(t *testing.T) {
	ctx, db := pkgDB(t)
	if _, err := MigrateWith(ctx, db, pkgRegistry(t, pipelineV1, false, nil, nil), MigrateOpts{Now: func() time.Time { return day0 }}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, ctx, db, "insert into r_lead (org_id, name, title) values ('o1', 'L-1', 'Toko Maju')")
	mustExec(t, ctx, db, "create table _del_20261001_r_lead (org_id text, name text)")
	detached := pkgRegistry(t, pipelineV1, true, nil, nil)
	for _, days := range []int{0, 40} {
		now := day0.AddDate(0, 0, days)
		res, err := MigrateWith(ctx, db, detached, MigrateOpts{AllowDestructive: true, Now: func() time.Time { return now }})
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range res.Statements {
			if strings.Contains(s, "r_lead") || strings.Contains(s, "r_deal") || strings.Contains(s, "r_activity") {
				t.Errorf("day %d: statement touches a detached table: %s", days, s)
			}
		}
	}
	if n := scalar(t, ctx, db, "select count(*) from r_lead"); n.(int64) != 1 {
		t.Fatalf("r_lead has %v rows", n)
	}
	for _, tb := range []string{"r_lead", "r_deal", "r_activity", "_del_20261001_r_lead"} {
		if !tableExists(t, ctx, db, tb) {
			t.Errorf("%s was renamed or dropped", tb)
		}
	}
}

// migrateV1toV2 migrates pipeline 1.0.0, fills rows, then migrates 2.0.0 with steps.
func migrateV1toV2(t *testing.T, steps []meta.DataStep) (context.Context, *pg.Pool, *MigrateResult) {
	t.Helper()
	ctx, db := pkgDB(t)
	if _, err := MigrateWith(ctx, db, pkgRegistry(t, pipelineV1, false, nil, nil), MigrateOpts{}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, ctx, db, "insert into r_deal (org_id, name, title, amount, stage) values ('o1', 'D-1', 'Kopi', 1500000, 'won'), ('o2', 'D-2', 'Teh', 250, 'lost')")
	mustExec(t, ctx, db, "insert into r_activity (org_id, name, subject) values ('o1', 'A-1', 'Telepon')")
	res, err := MigrateWith(ctx, db, pkgRegistry(t, pipelineV2, false, steps, nil), MigrateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	return ctx, db, res
}

func TestDataStepRenameField(t *testing.T) {
	ctx, db, res := migrateV1toV2(t, pipelineSteps[:1])
	if columnExists(t, ctx, db, "r_deal", "amount") {
		t.Error("r_deal still has amount")
	}
	if v := scalar(t, ctx, db, "select value::text from r_deal where name = 'D-1'"); v != "1500000" {
		t.Errorf("value = %v", v)
	}
	if !strings.Contains(strings.Join(res.Statements, "\n"), `rename column "amount" to "value"`) {
		t.Errorf("statements do not show the rename: %v", res.Statements)
	}
	r, err := db.Query(ctx, "select unit, step_id, reverse_sql from rk_package_steps")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Rows) != 1 || r.Rows[0][0] != "pipeline" || r.Rows[0][1] != "deal-amount-value" ||
		!strings.Contains(r.Rows[0][2].(string), `alter table "r_deal" rename column "value" to "amount"`) {
		t.Fatalf("rk_package_steps: %v", r.Rows)
	}
	// the index on amount follows the column, so no second index is made on value
	if n := scalar(t, ctx, db, "select count(*) from pg_indexes where schemaname = 'public' and tablename = 'r_deal' and indexdef like '%(org_id, value)%'"); n.(int64) != 1 {
		t.Errorf("%v indexes on r_deal.value", n)
	}
}

func TestDataStepRenameModel(t *testing.T) {
	ctx, db, _ := migrateV1toV2(t, pipelineSteps[1:2])
	if tableExists(t, ctx, db, "r_activity") {
		t.Error("r_activity still exists")
	}
	if v := scalar(t, ctx, db, "select subject from r_task where name = 'A-1'"); v != "Telepon" {
		t.Errorf("r_task row: %v", v)
	}
	if n := scalar(t, ctx, db, "select count(*) from pg_policies where schemaname = 'public' and tablename = 'r_task' and policyname = 'rk_org'"); n.(int64) != 1 {
		t.Error("r_task lost its rk_org policy")
	}
	if v := scalar(t, ctx, db, "select relforcerowsecurity from pg_class where relnamespace = 'public'::regnamespace and relname = 'r_task'"); v != true {
		t.Error("r_task has no forced row-level security")
	}
	if n := scalar(t, ctx, db, "select count(*) from pg_indexes where tablename = 'r_task' and indexname like 'r_activity%'"); n.(int64) != 0 {
		t.Errorf("%v indexes keep the old table name", n)
	}
}

func TestDataStepCopyField(t *testing.T) {
	ctx, db, res := migrateV1toV2(t, pipelineSteps)
	if v := scalar(t, ctx, db, "select stage_name from r_deal where name = 'D-2'"); v != "lost" {
		t.Errorf("stage_name = %v", v)
	}
	// the copy runs after the column is added, in the same migration
	var add, copyAt = -1, -1
	for i, s := range res.Statements {
		if strings.Contains(s, `add column "stage_name"`) {
			add = i
		}
		if strings.HasPrefix(s, `update "r_deal" set "stage_name"`) {
			copyAt = i
		}
	}
	if add < 0 || copyAt < add {
		t.Errorf("copy at %d, add column at %d: %v", copyAt, add, res.Statements)
	}
	if n := scalar(t, ctx, db, "select count(*) from rk_migrations"); n.(int64) != 2 {
		t.Errorf("%v migrations, want the steps in one", n)
	}
}

func TestDataStepOnce(t *testing.T) {
	ctx, db, _ := migrateV1toV2(t, pipelineSteps)
	reg := pkgRegistry(t, pipelineV2, false, pipelineSteps, nil)
	pending, err := PendingDataSteps(ctx, db, reg)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending after migrate: %v %v", pending, err)
	}
	res, err := MigrateWith(ctx, db, reg, MigrateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Statements) != 0 {
		t.Errorf("second migrate ran %v", res.Statements)
	}
	if n := scalar(t, ctx, db, "select count(*) from rk_package_steps"); n.(int64) != 3 {
		t.Errorf("%v step rows", n)
	}
	if v := scalar(t, ctx, db, "select value::text from r_deal where name = 'D-1'"); v != "1500000" {
		t.Errorf("value = %v", v)
	}
}

func TestDataStepFreshInstall(t *testing.T) {
	ctx, db := pkgDB(t)
	res, err := MigrateWith(ctx, db, pkgRegistry(t, pipelineV2, false, pipelineSteps, nil), MigrateOpts{})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range res.Statements {
		if strings.Contains(s, "rename") || strings.HasPrefix(s, "update ") {
			t.Errorf("fresh install ran a data step: %s", s)
		}
	}
	if n := scalar(t, ctx, db, "select count(*) from rk_package_steps"); n.(int64) != 3 {
		t.Errorf("%v step rows, want every step recorded as done", n)
	}
}

func TestDataStepDryRun(t *testing.T) {
	ctx, db := pkgDB(t)
	if _, err := MigrateWith(ctx, db, pkgRegistry(t, pipelineV1, false, nil, nil), MigrateOpts{}); err != nil {
		t.Fatal(err)
	}
	res, err := MigrateWith(ctx, db, pkgRegistry(t, pipelineV2, false, pipelineSteps, nil), MigrateOpts{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(res.Statements, "\n")
	for _, want := range []string{`rename column "amount" to "value"`, `alter table "r_activity" rename to "r_task"`, `update "r_deal" set "stage_name"`} {
		if !strings.Contains(all, want) {
			t.Errorf("dry run does not show %q: %v", want, res.Statements)
		}
	}
	if strings.Contains(all, `add column "value"`) || strings.Contains(all, `create table "r_task"`) {
		t.Errorf("dry run plans as if the renames had not run: %v", res.Statements)
	}
	if !columnExists(t, ctx, db, "r_deal", "amount") || tableExists(t, ctx, db, "rk_package_steps") && scalar(t, ctx, db, "select count(*) from rk_package_steps").(int64) != 0 {
		t.Error("dry run changed the database")
	}
}

func TestDataStepRollback(t *testing.T) {
	ctx, db, _ := migrateV1toV2(t, pipelineSteps[:1])
	if _, err := Rollback(ctx, db, RollbackOpts{N: 1, AllowDestructive: true}); err != nil {
		t.Fatal(err)
	}
	if !columnExists(t, ctx, db, "r_deal", "amount") {
		t.Error("rollback did not rename value back to amount")
	}
	if n := scalar(t, ctx, db, "select count(*) from rk_package_steps"); n.(int64) != 0 {
		t.Errorf("rollback left %v step rows, so the step would never run again", n)
	}
}

func TestDataStepRiskMedium(t *testing.T) {
	live := &Live{Columns: map[string]map[string]string{
		"r_deal":     {"org_id": "text", "name": "text", "amount": "numeric", "stage": "text"},
		"r_activity": {"org_id": "text", "name": "text"},
	}}
	desired := Tables(pkgRegistry(t, pipelineV2, false, nil, nil))
	for _, s := range pipelineSteps {
		st, err := DataStepSQL(s, live, desired)
		if err != nil {
			t.Fatalf("%s: %v", s.ID, err)
		}
		if st.SQL == "" || st.Risk != RiskMedium || st.Destructive || st.Reverse == "" {
			t.Errorf("%s: %+v", s.ID, st)
		}
	}
}

func TestDataStepCopyRefusesExistingColumn(t *testing.T) {
	desired := Tables(pkgRegistry(t, pipelineV2, false, nil, nil))
	live := &Live{Columns: map[string]map[string]string{"r_deal": {"org_id": "text", "name": "text", "stage": "text", "stage_name": "text"}}}
	if _, err := DataStepSQL(pipelineSteps[2], live, desired); err == nil || !strings.Contains(err.Error(), "already has a column stage_name") {
		t.Errorf("a copy into an existing column: %v", err)
	}
	// in a migration: stage_name exists from an earlier version, so the copy is refused and nothing is applied
	ctx, db := pkgDB(t)
	v1 := maps.Clone(pipelineV1)
	v1["models/deal.rk"] = strings.Replace(v1["models/deal.rk"], "  - {name: stage, ", "  - {name: stage_name, type: data, label: {id: Nama}}\n  - {name: stage, ", 1)
	if _, err := MigrateWith(ctx, db, pkgRegistry(t, v1, false, nil, nil), MigrateOpts{}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, ctx, db, "insert into r_deal (org_id, name, stage, stage_name) values ('o1', 'D-1', 'won', 'Menang')")
	_, err := MigrateWith(ctx, db, pkgRegistry(t, pipelineV2, false, pipelineSteps[2:], nil), MigrateOpts{})
	if err == nil || !strings.Contains(err.Error(), "already has a column") {
		t.Fatalf("migrate: %v", err)
	}
	if v := scalar(t, ctx, db, "select stage_name from r_deal"); v != "Menang" {
		t.Errorf("stage_name = %v", v)
	}
}

func TestDataStepCopyRefusesIncompatibleTypes(t *testing.T) {
	v2 := maps.Clone(pipelineV2)
	v2["models/deal.rk"] = strings.Replace(v2["models/deal.rk"], "{name: stage_name, type: data,", "{name: stage_name, type: date,", 1)
	desired := Tables(pkgRegistry(t, v2, false, nil, nil))
	live := &Live{Columns: map[string]map[string]string{"r_deal": {"org_id": "text", "name": "text", "amount": "numeric"}}}
	s := meta.DataStep{ID: "c", Since: "2.0.0", CopyField: &meta.FieldMove{Model: "deal", From: "amount", To: "stage_name"}}
	if _, err := DataStepSQL(s, live, desired); err == nil || !strings.Contains(err.Error(), "does not cast") {
		t.Errorf("numeric into date: %v", err)
	}
	for _, ok := range [][2]string{{"numeric", "bigint"}, {"bigint", "text"}, {"text", "numeric(20,4)"}, {"date", "timestamptz"}} {
		if !castable(ok[0], ok[1]) {
			t.Errorf("%s → %s refused", ok[0], ok[1])
		}
	}
	if castable("boolean", "date") || castable("jsonb", "bigint") {
		t.Error("castable allows an unrelated pair")
	}
}

func TestDataStepCopyBeforeDestructive(t *testing.T) {
	// stage leaves the model in the version that copies it: the copy runs before the column is soft-deleted
	v2 := maps.Clone(pipelineV2)
	v2["models/deal.rk"] = strings.Replace(v2["models/deal.rk"], "  - {name: stage, type: data, label: {id: Tahap}}\n", "", 1)
	ctx, db := pkgDB(t)
	if _, err := MigrateWith(ctx, db, pkgRegistry(t, pipelineV1, false, nil, nil), MigrateOpts{Now: func() time.Time { return day0 }}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, ctx, db, "insert into r_deal (org_id, name, stage) values ('o1', 'D-1', 'won')")
	if _, err := MigrateWith(ctx, db, pkgRegistry(t, v2, false, pipelineSteps[2:], nil), MigrateOpts{AllowDestructive: true, Now: func() time.Time { return day0 }}); err != nil {
		t.Fatal(err)
	}
	if v := scalar(t, ctx, db, "select stage_name from r_deal"); v != "won" {
		t.Errorf("stage_name = %v", v)
	}
	if !columnExists(t, ctx, db, "r_deal", "_del_20261103_stage") {
		t.Error("stage was not soft-deleted after the copy")
	}
}

func TestDataStepRenameModelKernelRows(t *testing.T) {
	ctx, db := pkgDB(t)
	if _, err := MigrateWith(ctx, db, pkgRegistry(t, pipelineV1, false, nil, nil), MigrateOpts{}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, ctx, db, "insert into r_activity (org_id, name, subject) values ('o1', 'A-1', 'Telepon')")
	mustExec(t, ctx, db, `insert into rk_attachments (id, org_id, model, record, filename, content_type, size, sha256)
		values ('att1', 'o1', 'activity', 'A-1', 'a.pdf', 'application/pdf', 1, 'x'), ('att2', 'o1', 'deal', 'D-1', 'b.pdf', 'application/pdf', 1, 'y')`)
	mustExec(t, ctx, db, `insert into rk_approvals (id, org_id, model, name, verb, policy, approvers, state, snapshot, requested_by, requester)
		values ('apr1', 'o1', 'activity', 'A-1', 'submit', 'p', '{}', 'pending', 'x', 'u', '{}')`)
	mustExec(t, ctx, db, `insert into rk_portal_links (id, org_id, page, model, record, token_hash, expires_at, created_by)
		values ('pl1', 'o1', 'p', 'activity', 'A-1', 'h', now(), 'u')`)
	// record history, Sampah, comments, assignments and saved views key their rows by model too (contracts 0101-0104, 0113)
	mustExec(t, ctx, db, "insert into rk_record_versions (org_id, model, name, op) values ('o1', 'activity', 'A-1', 'created')")
	mustExec(t, ctx, db, `insert into rk_deleted_records (org_id, model, rid, name, record)
		values ('o1', 'activity', gen_random_uuid(), 'A-0', '{}')`)
	mustExec(t, ctx, db, "insert into rk_comments (id, org_id, model, record, author) values ('cmt1', 'o1', 'activity', 'A-1', 'u')")
	mustExec(t, ctx, db, "insert into rk_assignments (id, org_id, model, record, assignee, assigned_by) values ('asg1', 'o1', 'activity', 'A-1', 7, 'u')")  // contract 0113
	mustExec(t, ctx, db, `insert into rk_bulk_edits (id, org_id, model, field, actor, created_by) values ('blk1', 'o1', 'activity', 'subject', '{}', 'u')`) // contract 0119
	mustExec(t, ctx, db, "insert into rk_views (id, org_id, model, owner, name) values ('vw1', 'o1', 'activity', 'u', 'Semua')")
	mustExec(t, ctx, db, "insert into rk_view_defaults (org_id, model, role, view_id) values ('o1', 'activity', 'sales', 'vw1')")
	mustExec(t, ctx, db, `insert into rk_delivery_schedules (id, org_id, owner, name, kind, source, model, cron, channel, format)
		values ('dlv1', 'o1', 'u', 'Senin', 'view', 'vw1', 'activity', '0 7 * * 1', 'email', 'xlsx')`) // contract 0121
	mustExec(t, ctx, db, "insert into rk_repeats (id, org_id, model, record, owner, frequency, start_on) values ('rpt1', 'o1', 'activity', 'A-1', 7, 'monthly', '2027-01-31')") // contract 0144
	mustExec(t, ctx, db, "insert into rk_repeat_runs (org_id, repeat, seq, model, run_on, state) values ('o1', 'rpt1', 1, 'activity', '2027-02-28', 'made')")
	mustExec(t, ctx, db, "insert into rk_reminders (id, org_id, model, record, member, remind_at, timezone) values ('rem1', 'o1', 'activity', 'A-1', 7, now(), 'Asia/Jakarta')") // contract 0145
	// assignment rule turns (0150), follows, tags and shares (0151)
	mustExec(t, ctx, db, "insert into rk_assign_turns (org_id, model, rule, last_user) values ('o1', 'activity', 'r', 7)")
	mustExec(t, ctx, db, "insert into rk_follows (org_id, model, record, user_id) values ('o1', 'activity', 'A-1', 7)")
	mustExec(t, ctx, db, "insert into rk_record_tags (org_id, model, record, tag, created_by) values ('o1', 'activity', 'A-1', 'vip', 'u')")
	mustExec(t, ctx, db, "insert into rk_shares (id, org_id, model, record, user_id, access, shared_by) values ('shr1', 'o1', 'activity', 'A-1', 7, 'read', 'u')")
	if _, err := MigrateWith(ctx, db, pkgRegistry(t, pipelineV2, false, pipelineSteps[1:2], nil), MigrateOpts{}); err != nil {
		t.Fatal(err)
	}
	for _, kt := range modelKeyed {
		if n := scalar(t, ctx, db, "select count(*) from "+kt+" where model = 'activity'"); n.(int64) != 0 {
			t.Errorf("%s keeps %v rows of activity", kt, n)
		}
		if n := scalar(t, ctx, db, "select count(*) from "+kt+" where model = 'task'"); n.(int64) != 1 {
			t.Errorf("%s has %v rows of task", kt, n)
		}
	}
	if v := scalar(t, ctx, db, "select model from rk_attachments where id = 'att2'"); v != "deal" {
		t.Errorf("another model's attachment moved to %v", v)
	}
	if _, err := Rollback(ctx, db, RollbackOpts{N: 1, AllowDestructive: true}); err != nil {
		t.Fatal(err)
	}
	for _, kt := range modelKeyed {
		if n := scalar(t, ctx, db, "select count(*) from "+kt+" where model = 'activity'"); n.(int64) != 1 {
			t.Errorf("rollback left %s with %v rows of activity", kt, n)
		}
	}
}

func TestRollbackKeepsDetachedTables(t *testing.T) {
	ctx, db := pkgDB(t)
	if _, err := MigrateWith(ctx, db, pkgRegistry(t, pipelineV1, false, nil, nil), MigrateOpts{}); err != nil {
		t.Fatal(err)
	}
	keep := KeepTables(pkgRegistry(t, pipelineV1, true, nil, nil))
	_, err := Rollback(ctx, db, RollbackOpts{N: 1, AllowDestructive: true, Keep: keep})
	if err == nil || !strings.Contains(err.Error(), "detached") {
		t.Fatalf("rollback of the migration that made a detached table: %v", err)
	}
	if !tableExists(t, ctx, db, "r_lead") {
		t.Error("r_lead was dropped")
	}
}

func TestDataStepRefusesBadNames(t *testing.T) {
	live := &Live{Columns: map[string]map[string]string{"r_deal": {"org_id": "text", "name": "text", "amount": "numeric"}}}
	bad := []meta.DataStep{
		{ID: "x", RenameField: &meta.FieldMove{Model: "deal", From: "amount", To: `value"; drop table r_deal; --`}},
		{ID: "x", RenameField: &meta.FieldMove{Model: "deal", From: "amount", To: "org_id"}},
		{ID: "x", RenameModel: &meta.ModelMove{From: "deal", To: "Deal"}},
		{ID: "x"},
		{ID: "Bad ID", RenameModel: &meta.ModelMove{From: "deal", To: "d"}},
		{ID: "", RenameModel: &meta.ModelMove{From: "deal", To: "d"}},
		{ID: "x", RenameModel: &meta.ModelMove{From: "deal", To: "d"}, CopyField: &meta.FieldMove{Model: "deal", From: "amount", To: "v"}},
	}
	for _, s := range bad {
		if _, err := DataStepSQL(s, live, nil); err == nil {
			t.Errorf("accepted %+v", s)
		}
	}
	// a step naming a model the unit does not have is refused against the registry
	ctx, db := pkgDB(t)
	reg := pkgRegistry(t, pipelineV2, false, []meta.DataStep{{ID: "y", Since: "2.0.0", RenameField: &meta.FieldMove{Model: "lead", From: "old", To: "nope"}}}, nil)
	if _, err := MigrateWith(ctx, db, reg, MigrateOpts{}); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("migrate accepted a step to a field the model does not have: %v", err)
	}
}

func TestPurgeTables(t *testing.T) {
	ctx, db := pkgDB(t)
	// r_lead__tags and its soft-deleted twin are lead's multilink join tables (contract 0115); r_lead__owned is an
	// installed table and stays
	for _, tb := range []string{"r_lead", "_del_20261101_r_lead", "r_deal", "_del_20261101_r_deal", "r_leader", "r_lead__tags",
		"_del_20261101_r_lead__tags", "r_lead__owned", "r_leadx__tags"} {
		mustExec(t, ctx, db, "create table "+pg.QuoteIdent(tb)+" (org_id text)")
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	dropped, err := purgeTables(ctx, tx, []string{"lead"}, map[string]bool{"r_lead__owned": true})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if want := []string{"_del_20261101_r_lead", "_del_20261101_r_lead__tags", "r_lead", "r_lead__tags"}; !reflect.DeepEqual(dropped, want) {
		t.Errorf("dropped %v, want %v", dropped, want)
	}
	for _, tb := range []string{"r_deal", "_del_20261101_r_deal", "r_leader", "r_lead__owned", "r_leadx__tags"} {
		if !tableExists(t, ctx, db, tb) {
			t.Errorf("%s was dropped", tb)
		}
	}
	if _, err := purgeTables(ctx, db, []string{`lead"; drop table r_deal; --`}, nil); err == nil {
		t.Error("accepted a bad model name")
	}
}

func TestPurgeUnit(t *testing.T) {
	ctx, db := pkgDB(t)
	if _, err := MigrateWith(ctx, db, pkgRegistry(t, pipelineV1, false, nil, nil), MigrateOpts{}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, ctx, db, "alter table r_lead rename to _del_20261101_r_lead")
	if _, err := MigrateWith(ctx, db, pkgRegistry(t, pipelineV1, false, nil, nil), MigrateOpts{}); err != nil {
		t.Fatal(err)
	}
	// installed: refused
	if _, err := PurgeUnit(ctx, db, pkgRegistry(t, pipelineV1, false, nil, nil), "pipeline", "owner@x", ""); err == nil {
		t.Fatal("purged an installed unit")
	}
	// detached, but a company model links to lead (the validator's uses_uninstalled_model): refused, nothing dropped
	linked, _ := loadPkg(t, pipelineV1, true, nil, map[string]string{
		"models/visit.rk": "name: visit\nlabel: {id: Kunjungan}\nfields:\n  - {name: lead, type: link, to: lead, label: {id: Prospek}}\n",
	})
	_, err := PurgeUnit(ctx, db, linked, "pipeline", "owner@x", "")
	if err == nil || !strings.Contains(err.Error(), "visit") {
		t.Fatalf("purge with a link to lead: %v", err)
	}
	if !tableExists(t, ctx, db, "r_lead") {
		t.Fatal("a refused purge dropped r_lead")
	}
	dropped, err := PurgeUnit(ctx, db, pkgRegistry(t, pipelineV1, true, nil, nil), "pipeline", "owner@x", "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"_del_20261101_r_lead", "r_activity", "r_deal", "r_lead"}
	if !reflect.DeepEqual(dropped, want) {
		t.Errorf("dropped %v, want %v", dropped, want)
	}
	for _, tb := range want {
		if tableExists(t, ctx, db, tb) {
			t.Errorf("%s survived the purge", tb)
		}
	}
	r, err := db.Query(ctx, "select actor, kind, target from rk_audit where kind = 'package.purged'")
	if err != nil || len(r.Rows) != 1 || r.Rows[0][0] != "owner@x" || r.Rows[0][2] != "pipeline" {
		t.Fatalf("audit: %v %v", r, err)
	}
}

func TestKeptTableShortenedTwin(t *testing.T) {
	long := "r_" + strings.Repeat("a", 55)
	twin := softDeleteName(long, day0)
	if len(twin) != 63 {
		t.Fatalf("twin %q is not shortened", twin)
	}
	keep := map[string]bool{long: true}
	if keptTable(twin, keep) != long || keptTable("_del_20261103_r_other", keep) != "" || keptTable("r_other", keep) != "" {
		t.Error("keptTable does not match the shortened soft-deleted twin only")
	}
}

func TestPurgeUnitRefusesSharedModel(t *testing.T) {
	ctx, db := pkgDB(t)
	// the validator refuses a second model named lead (duplicate_model); the guard holds even so. Here the installed
	// site unit owns lead while the detached pipeline also lists it, so r_lead is an installed table
	reg := pkgRegistry(t, pipelineV1, true, nil, map[string]string{
		"models/x_visit.rk": "name: x_visit\nlabel: {id: Kunjungan}\nfields:\n  - {name: note, type: data, label: {id: Catatan}}\n",
	})
	if !reg.IsInstalled(meta.SiteUnit) {
		t.Fatal("the site unit is not installed")
	}
	m := *reg.Models["lead"]
	m.App = meta.SiteUnit
	reg.Models["lead"] = &m
	if _, err := MigrateWith(ctx, db, reg, MigrateOpts{}); err != nil {
		t.Fatal(err)
	}
	if KeepTables(reg)["r_lead"] {
		t.Error("KeepTables lists r_lead, an installed model's table")
	}
	_, err := PurgeUnit(ctx, db, reg, "pipeline", "owner@x", "")
	if !errors.Is(err, ErrPurgeRefused) || !strings.Contains(err.Error(), "lead") {
		t.Fatalf("purge of a unit sharing lead: %v", err)
	}
	if !tableExists(t, ctx, db, "r_lead") {
		t.Error("r_lead was dropped")
	}
}
