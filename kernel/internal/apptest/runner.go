// Package apptest runs app test files (contract 0137): tests/<name>.rk of modules, apps and the site, each on its own
// throwaway database, through the same kernel `rangka serve` builds.
package apptest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/api"
	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
	"github.com/rangka-os/rangka-os/kernel/internal/server"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Options of a run.
type Options struct {
	// Registry is the validated metadata (errors already refused); Config the kernel every file runs on (its
	// directories, schemas and org). DatabaseURL, Now, FilesDir, Logf and Registry are set per file.
	Registry *meta.Registry
	Config   server.Config
	// DB is a Postgres server whose role may create databases; "" starts a throwaway cluster.
	DB string
	// Units keeps the files of these units ("site" for the site's own); empty = all. Run keeps the files whose path,
	// and the cases whose name, contain it.
	Units []string
	Run   string
	// Timeout bounds one file (default 10 minutes).
	Timeout time.Duration
	Out     io.Writer // the report (default os.Stdout)
	Verbose bool      // the kernel's log lines too
}

// Case statuses.
const (
	StatusOK    = "ok"
	StatusFail  = "fail"
	StatusSkip  = "skip"
	StatusError = "error" // the file could not be set up (fixtures, members, the database)
)

// CaseResult is one case's outcome.
type CaseResult struct {
	Name    string
	Status  string
	Message string // why it failed, errored or was skipped
	Time    time.Duration
}

// FileResult is one test file's outcome.
type FileResult struct {
	File  string // display path (modules/<m>/tests/<name>.rk)
	Label string
	Cases []CaseResult
	Time  time.Duration
}

// Result is a run's outcome.
type Result struct {
	Files                []FileResult
	OK, Failed, Skipped  int
	Errored              int
	TemplateTime, Elapse time.Duration
}

// Failed reports whether the run must exit non-zero: a case failed or errored, or no test was found.
func (r *Result) Bad() bool { return r.Failed > 0 || r.Errored > 0 || len(r.Files) == 0 }

// Run collects the test files and runs them.
func Run(ctx context.Context, o Options) (*Result, error) {
	if o.Out == nil {
		o.Out = os.Stdout
	}
	if o.Timeout <= 0 {
		o.Timeout = 10 * time.Minute
	}
	reg := o.Registry
	if o.Config.Org == "" {
		o.Config.Org = "default"
		if o.Config.SiteDir != "" {
			o.Config.Org = filepath.Base(filepath.Clean(o.Config.SiteDir))
		}
	}
	files := selectFiles(reg, o.Units, o.Run)
	res := &Result{}
	start := time.Now()
	if len(files) == 0 {
		fmt.Fprintln(o.Out, "no test files found (tests/<name>.rk in a module, an app or the site)")
		return res, nil
	}
	server := o.DB
	if server == "" {
		c, err := StartCluster(ctx)
		if err != nil {
			return nil, err
		}
		defer c.Stop()
		server = c.URL
	}
	adm, err := newAdmin(ctx, server)
	if err != nil {
		return nil, err
	}
	defer adm.close()
	r := &runner{o: o, adm: adm, reg: reg}
	t0 := time.Now()
	if err := r.template(ctx); err != nil {
		return nil, err
	}
	defer adm.drop(context.WithoutCancel(ctx), r.base) //nolint:errcheck // best effort at the end
	res.TemplateTime = time.Since(t0)
	for _, f := range files {
		if ctx.Err() != nil {
			break
		}
		fr := r.file(ctx, f.def, f.cases)
		res.Files = append(res.Files, fr)
		for _, c := range fr.Cases {
			switch c.Status {
			case StatusOK:
				res.OK++
			case StatusFail:
				res.Failed++
			case StatusSkip:
				res.Skipped++
			case StatusError:
				res.Errored++
			}
			printCase(o.Out, fr.File, c)
		}
	}
	res.Elapse = time.Since(start)
	fmt.Fprintf(o.Out, "%d ok · %d skipped · %d failed", res.OK, res.Skipped, res.Failed+res.Errored)
	fmt.Fprintf(o.Out, " (%s)\n", res.Elapse.Round(10*time.Millisecond))
	return res, ctx.Err()
}

func printCase(w io.Writer, file string, c CaseResult) {
	tag := map[string]string{StatusOK: "ok   ", StatusFail: "FAIL ", StatusSkip: "skip ", StatusError: "ERROR"}[c.Status]
	line := fmt.Sprintf("%s %s › %s", tag, file, c.Name)
	if c.Status == StatusOK {
		line += fmt.Sprintf(" (%s)", c.Time.Round(time.Millisecond))
	}
	if c.Message != "" {
		line += ": " + c.Message
	}
	fmt.Fprintln(w, line)
}

type selected struct {
	def   *meta.TestDef
	cases []int // indexes of the cases to run
}

// selectFiles are the test files of the named units (all when none), with the cases --run keeps.
func selectFiles(reg *meta.Registry, units []string, run string) []selected {
	want := map[string]bool{}
	for _, u := range units {
		want[u] = true
	}
	var out []selected
	for _, t := range reg.Tests {
		unit := t.App
		if unit == "" {
			unit = "site"
		}
		if len(want) > 0 && !want[unit] {
			continue
		}
		var idx []int
		for i, c := range meta.AsList(t.Raw["cases"]) {
			name, _ := meta.AsMap(c)["name"].(string)
			if run == "" || strings.Contains(t.File, run) || strings.Contains(name, run) {
				idx = append(idx, i)
			}
		}
		if len(idx) > 0 {
			out = append(out, selected{t, idx})
		}
	}
	return out
}

type runner struct {
	o    Options
	adm  *admin
	reg  *meta.Registry
	base string // the migrated and seeded template database
	pw   string // the owner's password (never used to sign in)
}

func randomToken() string {
	b := make([]byte, 18)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (r *runner) logf() func(string, ...any) {
	if r.o.Verbose {
		return func(f string, a ...any) { log.Printf("kernel: "+f, a...) }
	}
	return func(string, ...any) {}
}

// template migrates and seeds the database every file starts from: the org (a sandbox, contract 0052), the owner and
// the modules' default records.
func (r *runner) template(ctx context.Context) error {
	r.base = newDBName("base")
	url, err := r.adm.create(ctx, r.base, "")
	if err != nil {
		return err
	}
	db, err := pg.NewPool(ctx, url, 4)
	if err != nil {
		return err
	}
	defer db.Close()
	r.pw = randomToken()
	if _, err := server.Seed(ctx, db, r.reg, server.SeedOptions{Org: r.o.Config.Org, Email: meta.TestOwner, Password: r.pw, RecordOptional: true,
		PatchesPending: true}); err != nil {
		return fmt.Errorf("template database: %w", err)
	}
	if _, err := db.Exec(pg.WithOrg(ctx, ""), "update rk_orgs set sandbox = true where id = $1", r.o.Config.Org); err != nil {
		return fmt.Errorf("template database: %w", err)
	}
	return nil
}

// skipReason is why a file does not run on this site ("" when it runs).
func (r *runner) skipReason(t *meta.TestDef) string {
	if t.App != "" && !r.reg.IsInstalled(t.App) {
		return t.App + " is not installed on this site"
	}
	for _, x := range meta.AsList(t.Raw["needs"]) {
		if n, ok := x.(string); ok && !r.reg.IsInstalled(n) {
			return "needs " + n + ", which is not installed on this site"
		}
	}
	return ""
}

func caseName(t *meta.TestDef, i int) string {
	n, _ := meta.AsMap(meta.AsList(t.Raw["cases"])[i])["name"].(string)
	return n
}

// file runs one test file on a database of its own.
func (r *runner) file(ctx context.Context, t *meta.TestDef, cases []int) FileResult {
	start := time.Now()
	fr := FileResult{File: t.File, Label: t.Label()}
	all := func(status, msg string) FileResult {
		for _, i := range cases {
			fr.Cases = append(fr.Cases, CaseResult{Name: caseName(t, i), Status: status, Message: msg})
		}
		fr.Time = time.Since(start)
		return fr
	}
	if why := r.skipReason(t); why != "" {
		return all(StatusSkip, why)
	}
	ctx, cancel := context.WithTimeout(ctx, r.o.Timeout)
	defer cancel()
	name := newDBName("t")
	url, err := r.adm.create(ctx, name, r.base)
	if err != nil {
		return all(StatusError, err.Error())
	}
	defer r.adm.drop(context.WithoutCancel(ctx), name) //nolint:errcheck // best effort
	files, err := os.MkdirTemp("", "rangka-test-files-")
	if err != nil {
		return all(StatusError, err.Error())
	}
	defer os.RemoveAll(files)
	cfg := r.o.Config
	cfg.DatabaseURL, cfg.Registry, cfg.FilesDir, cfg.Logf = url, r.reg, files, r.logf()
	cfg.DevOpen, cfg.RequestOnly, cfg.AI = false, false, nil
	cfg.HoldPatches = true // the data patches run after the fixtures (setup)
	var today string
	if d, ok := t.Raw["today"].(string); ok && d != "" {
		day, err := time.Parse("2006-01-02", d)
		if err != nil {
			return all(StatusError, "today: "+err.Error())
		}
		at := day.Add(3 * time.Hour) // 10:00 WIB: the same date in every Indonesian time zone
		cfg.Now = func() time.Time { return at }
		today = d
	}
	s, err := server.New(ctx, cfg)
	if err != nil {
		return all(StatusError, "kernel: "+err.Error())
	}
	defer s.Close()
	x := &fileRun{r: r, t: t, s: s, org: cfg.Org, vars: map[string]ref{}, users: map[string]engine.Actor{}, ids: map[string]int64{}}
	if today == "" {
		today = s.Engine.Today()
	}
	x.today = today
	if err := x.setup(ctx); err != nil {
		return all(StatusError, err.Error())
	}
	steps := meta.AsList(t.Raw["cases"])
	// the cases before a kept one run first, since a case sees what the earlier ones left; they are reported only
	// when they fail
	kept := map[int]bool{}
	for _, i := range cases {
		kept[i] = true
	}
	for i := 0; i <= cases[len(cases)-1]; i++ {
		c := meta.AsMap(steps[i])
		cs := time.Now()
		cr := CaseResult{Name: caseName(t, i), Status: StatusOK}
		for j, st := range meta.AsList(c["steps"]) {
			if err := x.step(ctx, meta.AsMap(st)); err != nil {
				cr.Status, cr.Message = StatusFail, fmt.Sprintf("step %d (%s): %v", j+1, stepTitle(meta.AsMap(st)), err)
				break
			}
		}
		cr.Time = time.Since(cs)
		if kept[i] || cr.Status != StatusOK {
			fr.Cases = append(fr.Cases, cr)
		}
	}
	if fileDone != nil {
		fileDone(ctx, x)
	}
	fr.Time = time.Since(start)
	return fr
}

// fileDone, when set (tests only), sees a file's database after its cases ran and before it is dropped.
var fileDone func(ctx context.Context, x *fileRun)

// stepTitle is "verb target" for a failure message.
func stepTitle(s map[string]any) string {
	v, _ := meta.StepVerb(s)
	if v == "" {
		return "step"
	}
	if v == "run_jobs" {
		return v
	}
	return fmt.Sprintf("%s %v", v, s[v])
}

// ref is a record a test names.
type ref struct{ model, name string }

// fileRun is the state of one file's run.
type fileRun struct {
	r     *runner
	t     *meta.TestDef
	s     *server.Server
	org   string
	today string
	vars  map[string]ref
	users map[string]engine.Actor // by lower-case e-mail; "owner" too
	ids   map[string]int64        // the same keys: the account id (an assign step's to:)
}

func (x *fileRun) system() engine.Actor { return engine.Actor{Org: x.org, ID: "test", System: true} }

// setup seeds the fixtures and records and adds the members.
func (x *fileRun) setup(ctx context.Context) error {
	fx := map[string][]map[string]any{}
	dir := filepath.Dir(x.t.Path)
	for _, f := range meta.AsList(x.t.Raw["fixtures"]) {
		p, _ := f.(string)
		got, err := loadFixtures(filepath.Join(dir, p))
		if err != nil {
			return fmt.Errorf("fixtures %s: %w", p, err)
		}
		for m, rows := range got {
			fx[m] = append(fx[m], rows...)
		}
	}
	if len(fx) > 0 {
		if _, err := x.s.Engine.Seed(ctx, x.system(), fx); err != nil {
			return fmt.Errorf("fixtures: %w", err)
		}
	}
	recs := map[string][]map[string]any{}
	for m, rows := range meta.AsMap(x.t.Raw["records"]) {
		for _, row := range meta.AsList(rows) {
			if rm := meta.AsMap(row); rm != nil {
				recs[m] = append(recs[m], copyMap(rm))
			}
		}
	}
	if len(recs) > 0 {
		if _, err := x.s.Engine.Seed(ctx, x.system(), recs); err != nil {
			return fmt.Errorf("records: %w", err)
		}
	}
	ctxOrg := pg.WithOrg(ctx, x.org)
	owner, err := x.s.DB.Query(ctxOrg, "select id from rk_users where email = $1", meta.TestOwner)
	if err != nil || len(owner.Rows) == 0 {
		return fmt.Errorf("owner account missing: %v", err)
	}
	if err := x.addUser(ctxOrg, "owner", owner.Rows[0][0].(int64)); err != nil {
		return err
	}
	for _, mx := range meta.AsList(x.t.Raw["members"]) {
		m := meta.AsMap(mx)
		email := strings.ToLower(strings.TrimSpace(fmt.Sprint(m["email"])))
		role, _ := m["role"].(string)
		record, _ := m["record"].(string)
		name, _ := m["name"].(string)
		id, err := auth.EnsureUser(ctxOrg, x.s.DB, email, name, randomToken(), x.org, role, record)
		if err != nil {
			return fmt.Errorf("member %s: %w", email, err)
		}
		var outlets []string
		for _, o := range meta.AsList(m["outlets"]) {
			outlets = append(outlets, fmt.Sprint(o))
		}
		if len(outlets) > 0 {
			if err := auth.SetOutlets(ctxOrg, x.s.DB, x.org, id, outlets); err != nil {
				return fmt.Errorf("member %s: %w", email, err)
			}
		}
		if _, err := x.s.Engine.SyncMemberRecord(ctx, x.org, id); err != nil {
			return fmt.Errorf("member %s: member record: %w", email, err)
		}
		if err := x.addUser(ctxOrg, email, id); err != nil {
			return err
		}
	}
	// contract 0134 beside 0137: the template keeps the units' data patches pending; they run now, as `rangka migrate`
	// runs them on an upgraded site, so the fixtures and records stand for the data of the older version and the cases
	// see what the patches made of it
	if len(x.r.reg.Patches()) == 0 {
		return nil
	}
	if _, err := server.Migrate(ctx, x.s.DB, x.r.reg, store.MigrateOpts{Source: "test", PatchOrgs: []string{x.org}}, x.r.logf()); err != nil {
		return fmt.Errorf("data patches: %w", err)
	}
	return nil
}

// addUser loads a member as an engine actor, as a signed-in session of theirs would be.
func (x *fileRun) addUser(ctx context.Context, key string, id int64) error {
	u, err := auth.LoadUser(ctx, x.s.DB, id, x.org)
	if err != nil {
		return fmt.Errorf("member %s: %w", key, err)
	}
	x.users[key] = api.Actor(&auth.Principal{User: u, Via: "dev"})
	x.ids[key] = id
	if key == "owner" {
		x.ids[meta.TestOwner] = id
	}
	return nil
}

// loadFixtures reads a fixtures directory, or one fixture file.
func loadFixtures(p string) (map[string][]map[string]any, error) {
	st, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if st.IsDir() {
		return engine.LoadFixtures(p)
	}
	d, err := rk.Load(p)
	if err != nil {
		return nil, err
	}
	out := map[string][]map[string]any{}
	for m, v := range meta.AsMap(d.Data) {
		for _, row := range meta.AsList(v) {
			if rm := meta.AsMap(row); rm != nil {
				out[m] = append(out[m], rm)
			}
		}
	}
	return out, nil
}

func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// errMatches reports whether err fits a step's error: expectation: true, or text in its message, an issue's code, rule
// or message, the status code, or exactly an issue's field.
func errMatches(err error, want any) bool {
	if b, ok := want.(bool); ok {
		return b
	}
	text, _ := want.(string)
	if strings.Contains(err.Error(), text) {
		return true
	}
	var ve *engine.ValidationError
	if errors.As(err, &ve) {
		for _, i := range append(append([]engine.Issue{}, ve.Errors...), ve.Warnings...) {
			if strings.Contains(i.Code, text) || strings.Contains(i.Rule, text) || strings.Contains(i.Message, text) || (i.Field != "" && i.Field == text) {
				return true
			}
		}
	}
	var se *engine.StatusError
	if errors.As(err, &se) && (strings.Contains(se.Code, text) || (text != "" && fmt.Sprint(se.Detail["field"]) == text)) {
		return true
	}
	return false
}

// errText is an error as a failure message: its issue codes beside the message.
func errText(err error) string {
	var ve *engine.ValidationError
	if errors.As(err, &ve) {
		var parts []string
		for _, i := range ve.Errors {
			parts = append(parts, fmt.Sprintf("%s (%s)", i.Message, i.Code))
		}
		if len(parts) > 0 {
			return strings.Join(parts, "; ")
		}
	}
	var se *engine.StatusError
	if errors.As(err, &se) {
		return fmt.Sprintf("%s (%s)", se.Msg, se.Code)
	}
	return err.Error()
}
