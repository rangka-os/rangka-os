package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg/pkgtest"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/server"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Contract 0004 §5, §7, §8: the CLI plans package change sets and stops at previewed; it applies only an
// owner-approved purge, as the operator.

const cliBaseCfg = "locale: id-ID\ncurrency: IDR\ntimezone: Asia/Jakarta\n"

// cliUnit writes the source of a test unit into a fresh folder:
//   - pipeline 1.0.0: lead, deal (title, amount);
//   - pipeline 1.1.0: deal gains source;
//   - pipeline 2.0.0: deal loses amount.
func cliUnit(t *testing.T, name, version string) string {
	t.Helper()
	dir := t.TempDir()
	model := func(n string, fields ...string) string {
		s := "name: " + n + "\nlabel: {id: " + n + "}\nfields:\n  - {name: title, type: data, label: {id: Judul}}\n"
		for _, f := range fields {
			s += "  - {name: " + f + ", type: data, label: {id: " + f + "}}\n"
		}
		return s
	}
	files := map[string]string{"module.rk": "name: " + name + "\nversion: " + version + "\ntitle: {id: Pipeline}\nrequires: {rangka: '>=0.4'}\n"}
	switch name + "@" + version {
	case "pipeline@1.0.0":
		files["models/lead.rk"], files["models/deal.rk"] = model("lead"), model("deal", "amount")
	case "pipeline@1.1.0":
		files["models/lead.rk"], files["models/deal.rk"] = model("lead"), model("deal", "amount", "source")
	case "pipeline@2.0.0":
		files["models/lead.rk"], files["models/deal.rk"] = model("lead"), model("deal", "source")
	case "catatan@0.1.0":
		files["module.rk"] = "name: catatan\nversion: 0.1.0\ntitle: {id: Catatan}\nrequires: {rangka: '>=0.4'}\n"
		files["models/catatan_item.rk"] = model("catatan_item")
	default:
		t.Fatalf("no test unit %s@%s", name, version)
	}
	for rel, body := range files {
		writeCLI(t, filepath.Join(dir, rel), body)
	}
	return dir
}

func writeCLI(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

type cliEnv struct {
	t                         *testing.T
	ctx                       context.Context
	url                       string
	root, apps, modules, site string
	backups                   string
	cache                     *pkg.Cache
	signer                    *pkgtest.Signer
	cat                       *pkgtest.Catalog
	units                     map[string]pkg.LockUnit
	ownerTools                *server.Tools
	stdout, stderr            bytes.Buffer
	lastID                    string
	ownerUnsigned             bool // the owner's kernel runs with --allow-unsigned-packages on dev
}

// newCLIEnv publishes pipeline 1.0.0, 1.1.0 and 2.0.0 in a catalogue, reads its index into a fresh cache, lays out
// site toko locking lock (name → version) with config.modules mods, writes files into the site, and migrates.
func newCLIEnv(t *testing.T, lock, mods, files map[string]string) *cliEnv {
	t.Helper()
	e := &cliEnv{t: t, ctx: context.Background(), root: t.TempDir(), units: map[string]pkg.LockUnit{}}
	e.apps, e.modules, e.site = filepath.Join(e.root, "apps"), filepath.Join(e.root, "modules"), filepath.Join(e.root, "toko")
	e.backups = filepath.Join(e.root, "backups")
	os.MkdirAll(e.apps, 0o755)
	os.MkdirAll(e.modules, 0o755)
	e.signer = pkgtest.Keys(t)
	e.cache = pkgtest.NewCache(t)
	e.cat = e.signer.NewCatalog(t)
	for _, v := range []string{"1.0.0", "1.1.0", "2.0.0"} {
		e.cat.Add(cliUnit(t, "pipeline", v), nil)
	}
	e.cat.Publish()
	if _, err := e.cat.Sources(e.cache).Refresh(e.ctx); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RANGKA_PACKAGE_INDEX", e.cat.URL())
	t.Setenv("RANGKA_PACKAGES", "")
	t.Setenv("RANGKA_BACKUP_DIR", e.backups)
	t.Setenv("RANGKA_ENV", "")
	t.Setenv("RANGKA_REQUEST_ONLY", "")
	t.Setenv("RANGKA_DEPLOY_TARGET", "")
	t.Setenv("RANGKA_ORG", "")
	t.Setenv("RANGKA_FILES_DIR", filepath.Join(e.root, "files"))
	pkgHTTPClient = e.cat.Srv.Client()
	t.Cleanup(func() { pkgHTTPClient = nil })
	l := &pkg.Lock{Lock: 1, Units: map[string]pkg.LockUnit{}, Detached: map[string]pkg.DetachedUnit{}}
	for n, v := range lock {
		l.Units[n] = e.ensure(n, v)
	}
	cfg := cliBaseCfg
	if len(mods) > 0 {
		var parts []string
		for n, r := range mods {
			parts = append(parts, n+": '"+r+"'")
		}
		cfg += "modules: {" + strings.Join(parts, ", ") + "}\n"
	}
	writeCLI(t, filepath.Join(e.site, "config.rk"), cfg)
	if len(l.Units) > 0 {
		writeCLI(t, filepath.Join(e.site, pkg.LockFile), string(l.Bytes()))
	}
	for rel, body := range files {
		writeCLI(t, filepath.Join(e.site, rel), body)
	}
	e.url = testdb.New(t)
	if code := cmdMigrate(e.base()); code != 0 {
		t.Fatalf("migrate exited %d", code)
	}
	return e
}

func (e *cliEnv) base() []string {
	return []string{"--db", e.url, "--apps", e.apps, "--modules", e.modules, "--site", e.site, "--packages", e.cache.Dir}
}

func (e *cliEnv) ensure(name, version string) pkg.LockUnit {
	e.t.Helper()
	if u, ok := e.units[name+"@"+version]; ok {
		return u
	}
	_, u, err := e.cat.Sources(e.cache).Ensure(e.ctx, name, version)
	if err != nil {
		e.t.Fatalf("ensure %s %s: %v", name, version, err)
	}
	e.units[name+"@"+version] = u
	return u
}

var linkRe = regexp.MustCompile(`/console/#/changesets/(cs_[a-z0-9]+)`)

// run runs one CLI command with the site flags appended and returns its exit code; the output is in e.stdout and
// e.stderr, and the change set id of the last Console link in e.lastID.
func (e *cliEnv) run(cmd func([]string) int, args ...string) int {
	e.t.Helper()
	e.stdout.Reset()
	e.stderr.Reset()
	cmdOut, cmdErr = &e.stdout, &e.stderr
	defer func() { cmdOut, cmdErr = nil, nil }()
	code := cmd(append(append([]string{}, args...), e.base()...))
	e.lastID = ""
	if m := linkRe.FindAllStringSubmatch(e.stdout.String(), -1); len(m) > 0 {
		e.lastID = m[len(m)-1][1]
	}
	return code
}

// owner is the Console owner's side: the same services, approving and applying as a signed-in person.
func (e *cliEnv) owner() *server.Tools {
	e.t.Helper()
	if e.ownerTools != nil {
		return e.ownerTools
	}
	tl, err := server.NewTools(e.ctx, server.Config{AppsDir: e.apps, ModulesDir: e.modules, SiteDir: e.site, DatabaseURL: e.url,
		Schemas: schema.Embedded(), Version: Version, PackagesDir: e.cache.Dir, Org: "toko",
		DeployTarget: "dev", AllowUnsignedPackages: e.ownerUnsigned})
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(tl.Close)
	e.ownerTools = tl
	return tl
}

var cliOwner = changeset.Actor{ID: "pemilik@toko.id", Org: "toko", Roles: []string{"owner"}, Human: true, Kind: "user"}

func (e *cliEnv) approve(id string) {
	e.t.Helper()
	if _, err := e.owner().Changes.Approve(e.ctx, cliOwner, id, ""); err != nil {
		e.t.Fatalf("approve %s: %v", id, err)
	}
}

func (e *cliEnv) approveApply(id string) {
	e.t.Helper()
	e.approve(id)
	if _, err := e.owner().Changes.Apply(e.ctx, cliOwner, id); err != nil {
		e.t.Fatalf("apply %s: %v", id, err)
	}
	// the owner's kernel reloaded; the CLI builds its own each run
}

func (e *cliEnv) get(id string) *changeset.ChangeSet {
	e.t.Helper()
	cs, err := e.owner().Changes.Get(e.ctx, "toko", id)
	if err != nil {
		e.t.Fatal(err)
	}
	return cs
}

func (e *cliEnv) lockText() string {
	b, _ := os.ReadFile(filepath.Join(e.site, pkg.LockFile))
	return string(b)
}

func TestCLIInstallStopsAtPreviewed(t *testing.T) {
	e := newCLIEnv(t, nil, nil, nil)
	before := e.lockText()
	if code := e.run(cmdInstall, "pipeline"); code != 0 {
		t.Fatalf("install exited %d\nstdout: %s\nstderr: %s", code, e.stdout.String(), e.stderr.String())
	}
	got := e.stdout.String()
	for _, want := range []string{"pipeline", "2.0.0", "Setujui di Console:"} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	if e.lastID == "" || !strings.Contains(got, "http://localhost:8080/console/#/changesets/"+e.lastID) {
		t.Fatalf("no Console link in:\n%s", got)
	}
	cs := e.get(e.lastID)
	if cs.Status != "previewed" || cs.Source != "package" || cs.Author.Kind != "cli" {
		t.Errorf("change set %s: status %s source %s author %+v", cs.ID, cs.Status, cs.Source, cs.Author)
	}
	if e.lockText() != before {
		t.Errorf("the lock on disk changed")
	}
}

func TestCLIHasNoYes(t *testing.T) {
	var out, errb bytes.Buffer
	cmdOut, cmdErr = &out, &errb
	defer func() { cmdOut, cmdErr = nil, nil }()
	if code := cmdInstall([]string{"pipeline", "--yes"}); code != 2 {
		t.Fatalf("install --yes exited %d, want 2", code)
	}
	if !strings.Contains(errb.String(), "flag provided but not defined") {
		t.Errorf("stderr: %s", errb.String())
	}
}

func TestCLIUpgradeConflictExit(t *testing.T) {
	e := newCLIEnv(t, map[string]string{"pipeline": "1.0.0"}, map[string]string{"pipeline": "^1.0"},
		map[string]string{"custom/deal.rk": "model: deal\nlabels: {amount: {id: Nilai kontrak}}\n"})
	code := e.run(cmdUpgrade, "pipeline", "--to", "^2.0")
	if code != 1 {
		t.Fatalf("upgrade exited %d, want 1\nstdout: %s\nstderr: %s", code, e.stdout.String(), e.stderr.String())
	}
	if !regexp.MustCompile(`custom/deal\.rk labels/amount: \S`).MatchString(e.stdout.String()) {
		t.Errorf("no conflict line in:\n%s", e.stdout.String())
	}
	if cs := e.get(e.lastID); cs.Status != "invalid" {
		t.Errorf("status %s, want invalid", cs.Status)
	}
}

func TestCLIPurgeConfirm(t *testing.T) {
	var out, errb bytes.Buffer
	cmdOut, cmdErr = &out, &errb
	defer func() { cmdOut, cmdErr = nil, nil }()
	if code := cmdPurge([]string{"pipeline"}); code != 2 {
		t.Errorf("purge without --confirm exited %d, want 2", code)
	}
	if code := cmdPurge([]string{"pipeline", "--confirm", "crm"}); code != 2 {
		t.Errorf("purge --confirm crm exited %d, want 2", code)
	}
	if code := cmdPurge([]string{"pipeline", "--changeset", "cs_x"}); code != 2 {
		t.Errorf("purge with a name and --changeset exited %d, want 2", code)
	}
}

func TestCLIPurgeChangeset(t *testing.T) {
	e := newCLIEnv(t, map[string]string{"pipeline": "1.0.0"}, map[string]string{"pipeline": "^1.0"}, nil)
	if code := e.run(cmdUninstall, "pipeline"); code != 0 {
		t.Fatalf("uninstall exited %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	e.approveApply(e.lastID)
	if code := e.run(cmdPurge, "pipeline", "--confirm", "pipeline"); code != 0 {
		t.Fatalf("purge proposal exited %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	id := e.lastID
	if cs := e.get(id); cs.Status != "previewed" {
		t.Fatalf("purge change set %s", cs.Status)
	}
	if code := e.run(cmdPurge, "--changeset", id); code != 1 || !strings.Contains(e.stderr.String(), "not_approved") {
		t.Fatalf("unapproved purge apply: exit %d\nstderr: %s", code, e.stderr.String())
	}
	e.approve(id)
	if code := e.run(cmdPurge, "--changeset", id, "--request-only"); code != 1 || !strings.Contains(e.stderr.String(), "purge_needs_operator") {
		t.Fatalf("request-only purge apply: exit %d\nstderr: %s", code, e.stderr.String())
	}
	if code := e.run(cmdPurge, "--changeset", id); code != 0 {
		t.Fatalf("purge apply exited %d\nstdout: %s\nstderr: %s", code, e.stdout.String(), e.stderr.String())
	}
	m, _ := filepath.Glob(filepath.Join(e.backups, "rangka-all-*-pre-purge.tar.gz"))
	if len(m) != 1 {
		t.Fatalf("pre-purge archives: %v", m)
	}
	if !strings.Contains(e.stdout.String(), m[0]) {
		t.Errorf("the backup path is not printed:\n%s", e.stdout.String())
	}
	if cs := e.get(id); cs.Status != "applied" {
		t.Errorf("purge change set %s, want applied", cs.Status)
	}
	if strings.Contains(e.lockText(), "pipeline") {
		t.Errorf("the lock still names pipeline:\n%s", e.lockText())
	}
	res, err := e.owner().DB.Query(e.ctx, "select to_regclass('r_deal') is null")
	if err != nil || res.Rows[0][0] != true {
		t.Errorf("r_deal still exists (%v)", err)
	}
}

func TestCLIRollbackPrintsLink(t *testing.T) {
	e := newCLIEnv(t, map[string]string{"pipeline": "1.0.0"}, map[string]string{"pipeline": "^1.0"}, nil)
	if code := e.run(cmdUpgrade, "pipeline"); code != 0 {
		t.Fatalf("upgrade exited %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	id := e.lastID
	e.approveApply(id)
	lock := e.lockText()
	if code := e.run(cmdRollback); code != 0 {
		t.Fatalf("rollback exited %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	if e.lastID != id || !strings.Contains(e.stdout.String(), id) {
		t.Errorf("rollback names %q, want %s:\n%s", e.lastID, id, e.stdout.String())
	}
	if cs := e.get(id); cs.Status != "applied" {
		t.Errorf("status %s, want applied", cs.Status)
	}
	if e.lockText() != lock {
		t.Errorf("rollback changed the lock")
	}
}

func TestCLIAllowUnsigned(t *testing.T) {
	e := newCLIEnv(t, nil, nil, nil)
	src := cliUnit(t, "catatan", "0.1.0")
	if code := e.run(cmdInstall, "--allow-unsigned", src, "--deploy-target", "docker"); code != 1 || e.lastID != "" ||
		!strings.Contains(e.stderr.String(), "package_unsigned") || !strings.Contains(e.stderr.String(), "dev atau desktop") {
		t.Fatalf("on docker: exit %d, change set %q, want 1 and none\n%s%s", code, e.lastID, e.stdout.String(), e.stderr.String())
	}
	if code := e.run(cmdInstall, "--allow-unsigned", src, "--deploy-target", "dev"); code != 0 {
		t.Fatalf("on dev: exit %d\nstdout: %s\nstderr: %s", code, e.stdout.String(), e.stderr.String())
	}
	checkLocal := func(id string) {
		t.Helper()
		cs := e.get(id)
		var lock string
		for _, op := range cs.Ops {
			if op.Path == pkg.LockFile {
				lock = op.Content
			}
		}
		l, err := pkg.ParseLock([]byte(lock), nil)
		if err != nil {
			t.Fatal(err)
		}
		u, ok := l.Units["catatan"]
		if !ok || u.Source != pkg.SourceLocal || u.Signed == nil || *u.Signed {
			t.Errorf("lock entry %+v (ok %v)", u, ok)
		}
		if cs.Status != "previewed" {
			t.Errorf("status %s", cs.Status)
		}
	}
	checkLocal(e.lastID)
	// a built .rkpkg file installs the same way
	out := t.TempDir()
	if code := e.run(cmdPackage, "build", src, "--out", out); code != 0 {
		t.Fatalf("build: %d %s", code, e.stderr.String())
	}
	if code := e.run(cmdInstall, "--allow-unsigned", filepath.Join(out, "catatan-0.1.0.rkpkg")); code != 0 {
		t.Fatalf("file on dev (default): exit %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	checkLocal(e.lastID)
	if code := e.run(cmdInstall, "--allow-unsigned", src, "--request-only"); code != 1 || e.lastID != "" {
		t.Errorf("request-only: exit %d, change set %q, want 1 and none", code, e.lastID)
	}
}

func TestCLIPackageBuildSign(t *testing.T) {
	s := pkgtest.Keys(t)
	src := cliUnit(t, "pipeline", "1.0.0")
	out := t.TempDir()
	var stdout, stderr bytes.Buffer
	cmdOut, cmdErr = &stdout, &stderr
	defer func() { cmdOut, cmdErr = nil, nil }()
	if code := cmdPackage([]string{"build", src, "--out", out}); code != 0 {
		t.Fatalf("build exited %d: %s", code, stderr.String())
	}
	fn := filepath.Join(out, "pipeline-1.0.0.rkpkg")
	b, err := os.ReadFile(fn)
	if err != nil {
		t.Fatal(err)
	}
	p, err := pkg.Read(bytes.NewReader(b), pkg.ReadOpts{Expect: pkg.Expect{Name: "pipeline", Local: true}, AllowUnsigned: true})
	if err != nil || p.Signed {
		t.Fatalf("built package: %v (signed %v)", err, p != nil && p.Signed)
	}
	keyFile := filepath.Join(t.TempDir(), "key")
	os.WriteFile(keyFile, []byte(base64.StdEncoding.EncodeToString(s.Priv.Seed())+"\n"), 0o644)
	if code := cmdPackage([]string{"sign", fn, "--key-file", keyFile, "--key-id", s.KeyID}); code != 1 {
		t.Fatalf("a world-readable key file: exit %d, want 1", code)
	}
	os.Chmod(keyFile, 0o600)
	if code := cmdPackage([]string{"sign", fn, "--key-file", keyFile, "--key-id", s.KeyID}); code != 0 {
		t.Fatalf("sign exited %d: %s", code, stderr.String())
	}
	b, _ = os.ReadFile(fn)
	m := p.Manifest
	got, err := pkg.Read(bytes.NewReader(b), pkg.ReadOpts{Expect: pkg.Expect{Name: m.Name, Kind: m.Kind, Version: m.Version, Tree: m.Tree}})
	if err != nil {
		t.Fatalf("signed package refused: %v", err)
	}
	if !got.Signed || got.KeyID != s.KeyID || !bytes.Equal(got.ManifestBytes, p.ManifestBytes) {
		t.Errorf("signed %v key %q; manifest bytes equal %v", got.Signed, got.KeyID, bytes.Equal(got.ManifestBytes, p.ManifestBytes))
	}
}

func TestCLIPackagesVerify(t *testing.T) {
	e := newCLIEnv(t, map[string]string{"pipeline": "1.0.0"}, map[string]string{"pipeline": "^1.0"}, nil)
	if code := e.run(cmdPackages, "verify"); code != 0 {
		t.Fatalf("verify exited %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	u := e.units["pipeline@1.0.0"]
	dir := e.cache.UnitDir("pipeline", u.Version, u.Tree)
	fn := filepath.Join(dir, "unit", "models", "deal.rk")
	os.Chmod(filepath.Dir(fn), 0o755)
	os.Chmod(fn, 0o644)
	if err := os.WriteFile(fn, []byte("name: deal\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := e.run(cmdPackages, "verify"); code != 1 || !strings.Contains(e.stdout.String()+e.stderr.String(), "package_tampered") {
		t.Fatalf("verify after a change: exit %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
}

// TestCLIPackagesVerifyRefreshSignatures: key rotation (§1 step 4). The cached unit is signed only by a key revoked
// since; the index lists the same tree signed by the new key, and --refresh-signatures re-signs the cache in place.
func TestCLIPackagesVerifyRefreshSignatures(t *testing.T) {
	e := newCLIEnv(t, map[string]string{"pipeline": "1.0.0"}, map[string]string{"pipeline": "^1.0"}, nil)
	pubB, privB, _ := ed25519.GenerateKey(nil)
	b := &pkgtest.Signer{KeyID: "rk-b", Priv: privB}
	pubA := e.signer.Priv.Public().(ed25519.PublicKey)
	t.Cleanup(pkg.SetKeysForTest([]pkg.Key{{ID: e.signer.KeyID, Pub: pubA}, {ID: "rk-b", Pub: pubB}}, nil))
	catB := b.NewCatalog(t)
	catB.Add(cliUnit(t, "pipeline", "1.0.0"), nil)
	catB.Publish()
	t.Setenv("RANGKA_PACKAGE_INDEX", catB.URL())
	pkgHTTPClient = catB.Srv.Client()
	t.Cleanup(pkg.SetKeysForTest([]pkg.Key{{ID: e.signer.KeyID, Pub: pubA}, {ID: "rk-b", Pub: pubB}}, []string{e.signer.KeyID}))
	if code := e.run(cmdPackages, "verify"); code != 1 || !strings.Contains(e.stdout.String(), "package_revoked_key") {
		t.Fatalf("verify with the old key revoked: exit %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	if code := e.run(cmdPackages, "verify", "--refresh-signatures"); code != 0 {
		t.Fatalf("verify --refresh-signatures exited %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	if !strings.Contains(e.stdout.String(), "rk-b") {
		t.Errorf("output does not name the new key:\n%s", e.stdout.String())
	}
	if code := e.run(cmdPackages, "verify"); code != 0 {
		t.Fatalf("verify after re-signing exited %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
}

func TestCLIPackagesGC(t *testing.T) {
	e := newCLIEnv(t, map[string]string{"pipeline": "1.0.0"}, map[string]string{"pipeline": "^1.0"}, nil)
	e.ensure("pipeline", "2.0.0") // in the cache, referenced by nothing
	if code := e.run(cmdUpgrade, "pipeline"); code != 0 {
		t.Fatalf("upgrade exited %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	e.approveApply(e.lastID) // the current lock pins 1.1.0; the change set's previous lock pins 1.0.0
	old := time.Now().Add(-2 * time.Hour)
	filepath.WalkDir(e.cache.Dir, func(fn string, d fs.DirEntry, err error) error {
		if err == nil {
			os.Chtimes(fn, old, old)
		}
		return nil
	})
	if code := e.run(cmdPackages, "gc"); code != 0 {
		t.Fatalf("gc exited %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	out := e.stdout.String()
	if !strings.Contains(out, "units/pipeline/2.0.0-") || !strings.Contains(out, "archives/pipeline-2.0.0-") {
		t.Errorf("gc did not report 2.0.0:\n%s", out)
	}
	for _, v := range []string{"1.0.0", "1.1.0"} {
		u := e.units["pipeline@"+v]
		if u.Tree == "" {
			u = e.ensureTree(v)
		}
		if _, err := os.Stat(e.cache.UnitDir("pipeline", v, u.Tree)); err != nil {
			t.Errorf("pipeline %s removed: %v", v, err)
		}
		if strings.Contains(out, "pipeline/"+v) {
			t.Errorf("gc reports %s:\n%s", v, out)
		}
	}
	if _, err := os.Stat(e.cache.UnitDir("pipeline", "2.0.0", e.units["pipeline@2.0.0"].Tree)); err == nil {
		t.Errorf("pipeline 2.0.0 is still cached")
	}
}

// ensureTree is the tree of a pipeline version as the catalogue lists it.
func (e *cliEnv) ensureTree(v string) pkg.LockUnit {
	for _, iv := range e.cat.Index.Units["pipeline"].Versions {
		if iv.Version == v {
			return pkg.LockUnit{Version: v, Tree: iv.Tree}
		}
	}
	e.t.Fatalf("no pipeline %s", v)
	return pkg.LockUnit{}
}

// ageCache sets every cache entry's times two hours back, past GC's grace period.
func (e *cliEnv) ageCache() {
	old := time.Now().Add(-2 * time.Hour)
	filepath.WalkDir(e.cache.Dir, func(fn string, d fs.DirEntry, err error) error {
		if err == nil {
			os.Chtimes(fn, old, old)
		}
		return nil
	})
}

func (e *cliEnv) cached(v string) bool {
	_, err := os.Stat(e.cache.UnitDir("pipeline", v, e.ensureTree(v).Tree))
	return err == nil
}

// TestCLIAllowUnsignedDesktop: dev mode also works on deploy target desktop.
func TestCLIAllowUnsignedDesktop(t *testing.T) {
	e := newCLIEnv(t, nil, nil, nil)
	if code := e.run(cmdInstall, "--allow-unsigned", cliUnit(t, "catatan", "0.1.0"), "--deploy-target", "desktop"); code != 0 || e.lastID == "" {
		t.Fatalf("on desktop: exit %d, change set %q\n%s%s", code, e.lastID, e.stdout.String(), e.stderr.String())
	}
}

// TestCLIAllowUnsignedKeepsPinnedUnit: a local unit the live lock pins is never re-extracted. An unchanged folder
// builds to the same bytes; a .rkpkg of the same tree built at another time (another manifest) is refused as already
// installed, and the cached unit still verifies.
func TestCLIAllowUnsignedKeepsPinnedUnit(t *testing.T) {
	e := newCLIEnv(t, nil, nil, nil)
	e.ownerUnsigned = true
	src := cliUnit(t, "catatan", "0.1.0")
	a, err := localArchive(src)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := localArchive(src); !bytes.Equal(a, b) {
		t.Fatalf("two builds of an unchanged folder differ")
	}
	if m, err := peekManifest(a); err != nil || !m.Built.At.Equal(localBuiltAt) {
		t.Fatalf("built.at of a local build: %v (%v), want the fixed time", m, err)
	}
	if code := e.run(cmdInstall, "--allow-unsigned", src); code != 0 {
		t.Fatalf("install: exit %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	e.approveApply(e.lastID)
	if code := e.run(cmdInstall, "--allow-unsigned", src); code != 1 || e.lastID != "" || !strings.Contains(e.stderr.String(), "sudah terpasang") {
		t.Fatalf("the same folder again: exit %d, change set %q\n%s%s", code, e.lastID, e.stdout.String(), e.stderr.String())
	}
	out := t.TempDir()
	if code := e.run(cmdPackage, "build", src, "--out", out); code != 0 {
		t.Fatalf("build: %d %s", code, e.stderr.String())
	}
	if code := e.run(cmdInstall, "--allow-unsigned", filepath.Join(out, "catatan-0.1.0.rkpkg")); code != 1 || e.lastID != "" ||
		!strings.Contains(e.stderr.String(), "sudah terpasang") {
		t.Fatalf("another manifest of the same tree: exit %d, change set %q\n%s%s", code, e.lastID, e.stdout.String(), e.stderr.String())
	}
	if code := e.run(cmdPackages, "verify"); code != 0 {
		t.Fatalf("verify after the refused installs: exit %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
}

// TestCLIAllowUnsignedNeverDowngradesSigned: a signed archive with its signatures stripped is refused, whether the
// lock pins the signed unit or it is only cached; the signed unit keeps its signatures.
func TestCLIAllowUnsignedNeverDowngradesSigned(t *testing.T) {
	e := newCLIEnv(t, map[string]string{"pipeline": "1.0.0"}, map[string]string{"pipeline": "^1.0"}, nil)
	u2 := e.ensure("pipeline", "2.0.0") // cached, signed, not locked
	strip := func(v string) string {
		t.Helper()
		m, _ := filepath.Glob(filepath.Join(e.cache.Dir, "archives", "pipeline-"+v+"-*.rkpkg"))
		if len(m) != 1 {
			t.Fatalf("archives of %s: %v", v, m)
		}
		b, _ := os.ReadFile(m[0])
		p, err := pkg.Read(bytes.NewReader(b), pkg.ReadOpts{Expect: pkg.Expect{Name: "pipeline", Local: true}})
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if err := pkg.Pack(&buf, p.ManifestBytes, nil, p.Files); err != nil {
			t.Fatal(err)
		}
		fn := filepath.Join(t.TempDir(), "pipeline-"+v+".rkpkg")
		os.WriteFile(fn, buf.Bytes(), 0o644)
		return fn
	}
	if code := e.run(cmdInstall, "--allow-unsigned", strip("1.0.0")); code != 1 || e.lastID != "" || !strings.Contains(e.stderr.String(), "sudah terpasang") {
		t.Fatalf("stripped copy of the pinned unit: exit %d, change set %q\n%s%s", code, e.lastID, e.stdout.String(), e.stderr.String())
	}
	if code := e.run(cmdInstall, "--allow-unsigned", strip("2.0.0")); code != 1 || e.lastID != "" || !strings.Contains(e.stderr.String(), "package_mismatch") {
		t.Fatalf("stripped copy of a cached unit: exit %d, change set %q\n%s%s", code, e.lastID, e.stdout.String(), e.stderr.String())
	}
	for _, u := range []pkg.LockUnit{e.units["pipeline@1.0.0"], u2} {
		if _, key, err := e.cache.Check("pipeline", u); err != nil || key != e.signer.KeyID {
			t.Errorf("pipeline %s after the refusal: key %q err %v", u.Version, key, err)
		}
	}
}

// TestCLIProposalNotifiesOwner: a change set the CLI proposes tells the owner, as one proposed in serve does.
func TestCLIProposalNotifiesOwner(t *testing.T) {
	e := newCLIEnv(t, nil, nil, nil)
	db := e.owner().DB
	if err := auth.EnsureOrg(e.ctx, db, "toko", "Toko"); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.EnsureUser(e.ctx, db, "pemilik@toko.id", "Pemilik", "rahasia-123", "toko", "owner", ""); err != nil {
		t.Fatal(err)
	}
	if code := e.run(cmdInstall, "pipeline"); code != 0 {
		t.Fatalf("install: exit %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	res, err := db.Query(e.ctx, "select event_id from rk_notices where kind = 'kernel.changeset.proposed'")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) == 0 || !strings.Contains(fmt.Sprint(res.Rows[0][0]), e.lastID) {
		t.Fatalf("notices %v, want one for %s", res.Rows, e.lastID)
	}
}

// TestCLIPackagesGCEmptyKeep: with nothing locked and no package change set, gc refuses to empty the cache unless
// --all is given.
func TestCLIPackagesGCEmptyKeep(t *testing.T) {
	e := newCLIEnv(t, nil, nil, nil)
	e.ensure("pipeline", "1.0.0")
	e.ageCache()
	if code := e.run(cmdPackages, "gc"); code != 1 || !e.cached("1.0.0") {
		t.Fatalf("gc with an empty keep set: exit %d, cached %v\n%s%s", code, e.cached("1.0.0"), e.stdout.String(), e.stderr.String())
	}
	if code := e.run(cmdPackages, "gc", "--all"); code != 0 || e.cached("1.0.0") {
		t.Fatalf("gc --all: exit %d, cached %v\n%s%s", code, e.cached("1.0.0"), e.stdout.String(), e.stderr.String())
	}
}

// TestCLIPackagesGCKeepsPending: the lock a previewed package change set would write is kept.
func TestCLIPackagesGCKeepsPending(t *testing.T) {
	e := newCLIEnv(t, map[string]string{"pipeline": "1.0.0"}, map[string]string{"pipeline": "^1.0"}, nil)
	e.ensure("pipeline", "1.1.0")
	if code := e.run(cmdUpgrade, "pipeline", "--to", "^2.0"); code != 0 {
		t.Fatalf("upgrade: exit %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	e.ageCache()
	if code := e.run(cmdPackages, "gc"); code != 0 {
		t.Fatalf("gc: exit %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	if !e.cached("1.0.0") || !e.cached("2.0.0") || e.cached("1.1.0") {
		t.Errorf("cached 1.0.0 %v, 2.0.0 %v (pending), 1.1.0 %v (unreferenced)\n%s", e.cached("1.0.0"), e.cached("2.0.0"), e.cached("1.1.0"), e.stdout.String())
	}
}

// TestCLIRollbackOfInstall: an install is undone by uninstalling it, so rollback says so instead of Kembalikan.
func TestCLIRollbackOfInstall(t *testing.T) {
	e := newCLIEnv(t, nil, nil, nil)
	if code := e.run(cmdInstall, "pipeline"); code != 0 {
		t.Fatalf("install: exit %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	e.approveApply(e.lastID)
	if code := e.run(cmdRollback); code != 0 {
		t.Fatalf("rollback: exit %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	if out := e.stdout.String(); !strings.Contains(out, "rangka uninstall pipeline") || strings.Contains(out, "Kembalikan di Console") {
		t.Errorf("rollback of an install:\n%s", out)
	}
}

// adoptCopy copies pipeline@version's source into modules/pipeline (edit may change its files), selects it in
// config.rk and migrates, so the site runs the copy as a directory unit.
func (e *cliEnv) adoptCopy(version string, edit func(dir string)) string {
	e.t.Helper()
	src := cliUnit(e.t, "pipeline", version)
	dir := filepath.Join(e.modules, "pipeline")
	if err := os.CopyFS(dir, os.DirFS(src)); err != nil {
		e.t.Fatal(err)
	}
	if edit != nil {
		edit(dir)
	}
	writeCLI(e.t, filepath.Join(e.site, "config.rk"), cliBaseCfg+"modules: {pipeline: '^1.0'}\n")
	if code := cmdMigrate(e.base()); code != 0 {
		e.t.Fatalf("migrate exited %d", code)
	}
	return dir
}

func TestCLIInstallAdopt(t *testing.T) {
	e := newCLIEnv(t, nil, nil, nil)
	dir := e.adoptCopy("1.1.0", func(dir string) {
		writeCLI(t, filepath.Join(dir, "data_steps.rk"), "data_steps: []\n") // not in the tree; a change set cannot delete it
	})
	if code := e.run(cmdInstall, "--adopt", "pipeline"); code != 2 {
		t.Fatalf("--adopt with a name exited %d", code)
	}
	if code := e.run(cmdInstall, "--clean"); code != 2 {
		t.Fatalf("--clean without --adopt exited %d", code)
	}
	if code := e.run(cmdInstall, "--adopt"); code != 0 {
		t.Fatalf("adopt exited %d\nstdout: %s\nstderr: %s", code, e.stdout.String(), e.stderr.String())
	}
	got := e.stdout.String()
	for _, want := range []string{"pipeline 1.1.0 (module,", "data_steps.rk", "Setujui di Console:", "rangka install --adopt --clean"} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	cs := e.get(e.lastID)
	if cs.Status != "previewed" || cs.Source != "package" || cs.Author.Kind != "cli" {
		t.Fatalf("change set %s: status %s source %s author %+v", cs.ID, cs.Status, cs.Source, cs.Author)
	}
	if _, err := os.Stat(filepath.Join(dir, "module.rk")); err != nil {
		t.Fatalf("the CLI changed the copy before approval: %v", err)
	}
	// before the owner applies it there is nothing to clean
	if code := e.run(cmdInstall, "--adopt", "--clean"); code != 0 || !strings.Contains(e.stdout.String(), "Tidak ada sisa") {
		t.Fatalf("early clean exited %d: %s %s", code, e.stdout.String(), e.stderr.String())
	}
	e.approveApply(cs.ID)
	if ents, _ := os.ReadDir(dir); len(ents) != 1 || ents[0].Name() != "data_steps.rk" {
		t.Fatalf("after apply the copy holds %v", ents)
	}
	if code := e.run(cmdInstall, "--adopt", "--clean"); code != 0 || !strings.Contains(e.stdout.String(), "1 berkas dihapus (data_steps.rk)") ||
		!strings.Contains(e.stdout.String(), "rollback") || !strings.Contains(e.stdout.String(), "salinan berkas paket: "+e.cache.Dir) {
		t.Fatalf("clean exited %d: %s %s", code, e.stdout.String(), e.stderr.String())
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("copy still there after clean: %v", err)
	}
	if code := e.run(cmdInstall, "--adopt"); code != 0 || !strings.Contains(e.stdout.String(), "Tidak ada folder unit") || e.lastID != "" {
		t.Fatalf("second adopt exited %d: %s", code, e.stdout.String())
	}
}

func TestCLIInstallAdoptEdited(t *testing.T) {
	e := newCLIEnv(t, nil, nil, nil)
	e.adoptCopy("1.1.0", func(dir string) {
		fn := filepath.Join(dir, "models", "deal.rk")
		b, _ := os.ReadFile(fn)
		writeCLI(t, fn, strings.Replace(string(b), "label: {id: amount}", "label: {id: Nilai}", 1))
	})
	if code := e.run(cmdInstall, "--adopt"); code != 0 {
		t.Fatalf("adopt exited %d\nstdout: %s\nstderr: %s", code, e.stdout.String(), e.stderr.String())
	}
	got := e.stdout.String()
	for _, want := range []string{"pipeline, versi resmi terdekat 1.1.0", "ubah models/deal.rk: pindahkan ke overlay custom/deal.rk (model: deal): labels.amount",
		"-  - {name: amount, type: data, label: {id: amount}}", "+  - {name: amount, type: data, label: {id: Nilai}}"} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	if e.lastID != "" {
		t.Fatalf("an edited copy proposed change set %s", e.lastID)
	}
}

// TestCLIEndToEnd (contract 0004 Tests): over the fixtures in kernel/testdata/packages, `rangka install pipeline`
// prints the Console link and stops at previewed; the owner approves and applies through the REST API of a running
// kernel, and the lock then pins pipeline 1.0.0 with its dependency contacts 1.0.0.
func TestCLIEndToEnd(t *testing.T) {
	ctx := context.Background()
	fixture := func(rel string) string {
		return filepath.Join(testdb.RepoRoot(), "kernel", "testdata", "packages", filepath.FromSlash(rel))
	}
	s := pkgtest.Keys(t)
	cache := pkgtest.NewCache(t)
	cat := s.NewCatalog(t)
	cat.Add(fixture("src/contacts-1.0.0"), nil)
	cat.Add(fixture("src/pipeline-1.0.0"), nil)
	cat.Publish()
	if _, err := cat.Sources(cache).Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	apps, modules, site := filepath.Join(root, "apps"), filepath.Join(root, "modules"), filepath.Join(root, "sites", "kopi-senja")
	for _, env := range [][2]string{{"RANGKA_PACKAGE_INDEX", cat.URL()}, {"RANGKA_PACKAGES", ""}, {"RANGKA_BACKUP_DIR", filepath.Join(root, "backups")},
		{"RANGKA_ENV", ""}, {"RANGKA_REQUEST_ONLY", ""}, {"RANGKA_DEPLOY_TARGET", ""}, {"RANGKA_ORG", ""}, {"RANGKA_FILES_DIR", filepath.Join(root, "files")}} {
		t.Setenv(env[0], env[1])
	}
	pkgHTTPClient = cat.Srv.Client()
	t.Cleanup(func() { pkgHTTPClient = nil })
	if err := os.MkdirAll(modules, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := copyDir(testdb.Catalogue("apps/core"), filepath.Join(apps, "core")); err != nil {
		t.Fatal(err)
	}
	cfg, err := os.ReadFile(fixture("site/config.rk"))
	if err != nil {
		t.Fatal(err)
	}
	// a fresh site: the fixture's config without the pipeline selection, and no overlays yet
	writeCLI(t, filepath.Join(site, "config.rk"), strings.Replace(string(cfg), "modules: {pipeline: '^1.0'}\n", "", 1))
	writeCLI(t, filepath.Join(root, "fixtures", "team.rk"), "user:\n  - {name: USR-001, full_name: Dede Kurniawan, role: Pemilik}\n")
	// the test site's system.rk: the owner signs in with a password alone below (auth.two_factor: optional; contract
	// 0100 tests cover the second step)
	sys, err := os.ReadFile(testdb.Catalogue("sites/kopi-senja/system.rk"))
	if err != nil {
		t.Fatal(err)
	}
	writeCLI(t, filepath.Join(site, "system.rk"), string(sys))

	url := testdb.New(t)
	auth.BcryptCost = 4
	scfg := server.Config{AppsDir: apps, ModulesDir: modules, SiteDir: site, DatabaseURL: url, Addr: ":0", Schemas: schema.Embedded(),
		Version: "dev", PackagesDir: cache.Dir, DeployTarget: "docker", FilesDir: filepath.Join(root, "files"), Logf: func(string, ...any) {}}
	reg, err := server.LoadRegistry(scfg)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pg.NewPool(ctx, url, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.Seed(ctx, pool, reg, server.SeedOptions{Org: "kopi-senja", FixturesDir: filepath.Join(root, "fixtures"),
		Email: "ceo@saga.co.id", Password: "rangka-demo", UserRecord: "USR-001"}); err != nil {
		t.Fatal(err)
	}
	pool.Close()
	sctx, cancel := context.WithCancel(ctx)
	srv, err := server.New(sctx, scfg)
	if err != nil {
		t.Fatal(err)
	}
	srv.Start(sctx)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() { ts.Close(); cancel(); srv.Wait(); srv.Close() })

	var stdout, stderr bytes.Buffer
	cmdOut, cmdErr = &stdout, &stderr
	code := cmdInstall([]string{"pipeline", "--db", url, "--apps", apps, "--modules", modules, "--site", site, "--packages", cache.Dir})
	cmdOut, cmdErr = nil, nil
	if code != 0 {
		t.Fatalf("install exited %d\nstdout: %s\nstderr: %s", code, stdout.String(), stderr.String())
	}
	m := linkRe.FindStringSubmatch(stdout.String())
	if m == nil || !strings.Contains(stdout.String(), "Setujui di Console:") {
		t.Fatalf("no Console link in:\n%s", stdout.String())
	}
	if _, err := os.Stat(filepath.Join(site, pkg.LockFile)); err == nil {
		t.Fatal("the CLI wrote the lock before approval")
	}

	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	call := func(method, path string, body any, want int) map[string]any {
		t.Helper()
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, ts.URL+path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		out, _ := io.ReadAll(res.Body)
		if res.StatusCode != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, res.StatusCode, want, out)
		}
		var v map[string]any
		json.Unmarshal(out, &v)
		return v
	}
	call("POST", "/auth/login", map[string]any{"email": "ceo@saga.co.id", "password": "rangka-demo"}, 200)
	call("POST", "/api/v1/changesets/"+m[1]+"/approve", map[string]any{"note": "ok"}, 200)
	if ap := call("POST", "/api/v1/changesets/"+m[1]+"/apply", nil, 200); ap["status"] != "applied" {
		t.Fatalf("apply: %v", ap)
	}
	b, err := os.ReadFile(filepath.Join(site, pkg.LockFile))
	if err != nil {
		t.Fatal(err)
	}
	l, err := pkg.ParseLock(b, schema.Embedded())
	if err != nil {
		t.Fatal(err)
	}
	if l.Units["pipeline"].Version != "1.0.0" || l.Units["contacts"].Version != "1.0.0" || l.Units["pipeline"].Key != "rk-test" {
		t.Fatalf("lock:\n%s", b)
	}
}

// copyDir copies the folder src to dst.
func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
}

// TestCLIAllowUnsignedUninstall: a dev site uninstalls an unsigned local unit; the detached entry still loads under
// the dev flag (its source local alone marks it unsigned) and counts as unsigned.
func TestCLIAllowUnsignedUninstall(t *testing.T) {
	e := newCLIEnv(t, nil, nil, nil)
	e.ownerUnsigned = true
	if code := e.run(cmdInstall, "--allow-unsigned", cliUnit(t, "catatan", "0.1.0")); code != 0 {
		t.Fatalf("install: exit %d\n%s%s", code, e.stdout.String(), e.stderr.String())
	}
	e.approveApply(e.lastID)
	if code := e.run(cmdUninstall, "catatan", "--allow-unsigned-packages"); code != 0 || e.lastID == "" {
		t.Fatalf("uninstall: exit %d, change set %q\n%s%s", code, e.lastID, e.stdout.String(), e.stderr.String())
	}
	e.approveApply(e.lastID)
	l, err := pkg.ReadLock(e.site, nil)
	if err != nil {
		t.Fatal(err)
	}
	d, ok := l.Detached["catatan"]
	if !ok || d.Source != pkg.SourceLocal {
		t.Fatalf("detached entry %+v (ok %v)\n%s", d, ok, e.lockText())
	}
	if got := l.Unsigned(); len(got) != 1 || got[0] != "catatan" {
		t.Errorf("Unsigned() = %v, want [catatan]", got)
	}
	if _, _, err := pkg.SitePackages(e.site, e.cache.Dir, nil, pkg.UnitsOpts{}); pkg.CodeOf(err) != pkg.CodeUnsigned {
		t.Errorf("without the dev flag: %v, want package_unsigned", err)
	}
	units, _, err := pkg.SitePackages(e.site, e.cache.Dir, nil, pkg.UnitsOpts{AllowUnsigned: true})
	if err != nil || len(units) != 1 || !units[0].Detached {
		t.Fatalf("detached local unit: %+v %v", units, err)
	}
}
