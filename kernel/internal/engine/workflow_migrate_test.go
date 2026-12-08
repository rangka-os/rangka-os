package engine

import (
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Contract 0107 §8: the load step moves records whose value is a migrate key, or (migrate.docstatus) whose value is
// empty or no state, org by org, with one history entry each and no event or flow.

// migrateFixture is the §1 example with migrate: {lama: draft, docstatus: {1: disetujui}} set after validation, and
// a flow on every transition and update that would log if it ran.
func migrateFixture(t *testing.T) *wfFixture {
	return setupWorkflowFiles(t, wfModel, map[string]string{
		"keu/models/wf_log.rk": wfLogModel,
		"keu/flows/catat.rk": unitHead + `flow.json
name: catat
label: {id: Catat}
on: pembayaran.transitioned
steps:
  - {create: wf_log, set: {ke: event.to, lewat: event.transition}}
`,
		"keu/flows/ubah.rk": unitHead + `flow.json
name: ubah
label: {id: Ubah}
on: pembayaran.updated
steps:
  - {create: wf_log, set: {ke: "x", lewat: "updated"}}
`,
	}, func(reg *meta.Registry) {
		w := reg.Models["pembayaran"].Workflow
		w.Migrate = map[string]string{"lama": "draft"}
		w.MigrateDocstatus = map[int]string{1: "disetujui"}
	})
}

func (f *wfFixture) versionCount(t *testing.T) int {
	t.Helper()
	res, err := f.e.DB.Query(f.ctx, "select count(*) from rk_record_versions where model = 'pembayaran'")
	if err != nil {
		t.Fatal(err)
	}
	return int(toInt(res.Rows[0][0]))
}

func TestMigrateWorkflowsMoves(t *testing.T) {
	f := migrateFixture(t)
	other := Actor{Org: "wf2", ID: "staf@wf2.test", UserName: "staf@wf2.test", Roles: []string{"staff"}, Human: true}
	a := f.create(t, f.staff, map[string]any{"total": 1})
	b := f.create(t, f.staff, map[string]any{"total": 2})
	c := f.create(t, f.staff, map[string]any{"total": 3})
	d := f.create(t, f.staff, map[string]any{"total": 4})
	res, err := f.e.Create(f.ctx, other, "pembayaran", map[string]any{"total": 5})
	if err != nil {
		t.Fatal(err)
	}
	x := str(res.Record["name"])
	f.force(t, a, "lama", 0)
	f.force(t, b, "", 1)      // empty, submitted: migrate.docstatus
	f.force(t, c, "draft", 0) // a state: untouched
	f.force(t, d, "lama", 1)  // lama → draft would unsubmit it: migrate.docstatus decides instead
	if _, err := f.e.DB.Exec(f.ctx, "update r_pembayaran set state = 'lama' where org_id = 'wf2' and name = $1", x); err != nil {
		t.Fatal(err)
	}
	if err := f.e.MigrateWorkflows(f.ctx); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{a: "draft", b: "disetujui", c: "draft", d: "disetujui"}
	for n, st := range want {
		if got := f.get(t, n); got["state"] != st {
			t.Errorf("%s: state %v, want %s", n, got["state"], st)
		}
	}
	got, err := f.e.Get(f.ctx, Actor{Org: "wf2", ID: "system", System: true}, "pembayaran", x)
	if err != nil || got["state"] != "draft" {
		t.Fatalf("other org: %v %v", got["state"], err)
	}
	for n, from := range map[string]string{a: "lama", b: "", d: "lama"} {
		tr := f.transitions(t, n)
		if len(tr) != 1 {
			t.Fatalf("%s: %d transition entries, want 1", n, len(tr))
		}
		if v := tr[0]; v.By != "workflow migration" || v.Transition.From != from || v.Transition.To != want[n] || v.ActorKind != "system" || v.Flow != "" {
			t.Errorf("%s: entry %+v %+v", n, v, v.Transition)
		}
	}
	if tr := f.transitions(t, c); len(tr) != 0 {
		t.Errorf("untouched record has %d transition entries", len(tr))
	}
	if n := len(f.logs(t)); n != 0 {
		t.Errorf("a flow ran: %d logs", n)
	}
}

func TestMigrateIdempotent(t *testing.T) {
	f := migrateFixture(t)
	a := f.create(t, f.staff, map[string]any{"total": 1})
	f.force(t, a, "lama", 0)
	if err := f.e.MigrateWorkflows(f.ctx); err != nil {
		t.Fatal(err)
	}
	n := f.versionCount(t)
	before := f.get(t, a)
	if err := f.e.MigrateWorkflows(f.ctx); err != nil { // done for this registry: skipped
		t.Fatal(err)
	}
	// run the step itself again, as a new load of the same files would
	if moved, done, err := f.e.migrateWorkflows(f.ctx, time.Time{}, workflowMigrateBatch, 0); err != nil || !done || moved != 0 {
		t.Fatalf("second run: moved %d done %v err %v", moved, done, err)
	}
	if got := f.versionCount(t); got != n {
		t.Fatalf("versions %d → %d on the second run", n, got)
	}
	if after := f.get(t, a); after["state"] != "draft" || after["modified_at"] != before["modified_at"] {
		t.Fatalf("second run changed the record: %v → %v", before, after)
	}
}

// A run past its deadline stops between batches and the next run finishes (the step resumes on the next load).
func TestMigrateResumes(t *testing.T) {
	f := migrateFixture(t)
	var names []string
	for i := 0; i < 5; i++ {
		n := f.create(t, f.staff, map[string]any{"total": i + 1})
		f.force(t, n, "lama", 0)
		names = append(names, n)
	}
	moved, done, err := f.e.migrateWorkflows(f.ctx, time.Time{}, 2, 1)
	if err != nil || done || moved != 2 {
		t.Fatalf("first run: moved %d done %v err %v", moved, done, err)
	}
	if err := f.e.MigrateWorkflows(f.ctx); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if got := f.get(t, n); got["state"] != "draft" {
			t.Fatalf("%s: %v", n, got["state"])
		}
	}
}

// A row another transaction holds is skipped, the run is not done, and the next pass moves it once it is free.
func TestMigrateLockedRowRetried(t *testing.T) {
	f := migrateFixture(t)
	a := f.create(t, f.staff, map[string]any{"total": 1})
	b := f.create(t, f.staff, map[string]any{"total": 2})
	f.force(t, a, "lama", 0)
	f.force(t, b, "lama", 0)
	lockCtx := pg.WithOrg(f.ctx, "wf")
	tx, err := f.e.DB.Begin(lockCtx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(lockCtx) //nolint:errcheck // a no-op once released below
	if _, err := tx.Exec(lockCtx, "select 1 from r_pembayaran where org_id = 'wf' and name = $1 for update", a); err != nil {
		t.Fatal(err)
	}
	done, err := f.e.MigrateWorkflowsUntil(f.ctx, time.Now().Add(10*time.Second))
	if err != nil || done {
		t.Fatalf("with a held row: done %v err %v", done, err)
	}
	if got := f.get(t, b); got["state"] != "draft" {
		t.Fatalf("the free row did not move: %v", got["state"])
	}
	if err := tx.Rollback(lockCtx); err != nil {
		t.Fatal(err)
	}
	if got := f.get(t, a); got["state"] != "lama" {
		t.Fatalf("the held row moved: %v", got["state"])
	}
	done, err = f.e.MigrateWorkflowsUntil(f.ctx, time.Now().Add(10*time.Second))
	if err != nil || !done {
		t.Fatalf("next pass: done %v err %v", done, err)
	}
	if got := f.get(t, a); got["state"] != "draft" {
		t.Fatalf("the released row did not move on the next pass: %v", got["state"])
	}
}

// A person may not save a record whose workflow value is no current state (fail closed); the kernel still may.
func TestStrandedRecordLockedForPeople(t *testing.T) {
	f := setupWorkflow(t)
	name := f.create(t, f.staff, map[string]any{"total": 1})
	f.force(t, name, "lama", 0)
	_, err := f.e.Update(f.ctx, f.staff, "pembayaran", name, map[string]any{"catatan": "x"})
	se := wantWfStatus(t, err, 403, "state_locked")
	if se.Detail["state"] != "lama" {
		t.Fatalf("detail = %v", se.Detail)
	}
	f.force(t, name, "", 0)
	wantWfStatus(t, func() error {
		_, err := f.e.Update(f.ctx, f.owner, "pembayaran", name, map[string]any{"catatan": "x"})
		return err
	}(), 403, "state_locked")
	if _, err := f.e.Update(f.ctx, Actor{Org: "wf", ID: "system", System: true}, "pembayaran", name, map[string]any{"catatan": "y"}); err != nil {
		t.Fatalf("system save: %v", err)
	}
}
