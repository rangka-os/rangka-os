package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/packages"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/server"
)

// Package commands (contract 0004 §5, §7, §8). install, upgrade and uninstall go through packages.Planner, stop at
// previewed and print the plan and the Console link: the CLI never approves (owner decision, 2 Dec 2026), so there
// is no --yes. rollback prints the last applied package change set's link, because reverting needs a signed-in
// person. The one thing the CLI applies is an owner-approved purge, as the operator (purge --changeset).

// pkgHTTPClient is the client package downloads use; tests set it to trust their catalogue's TLS certificate. Nil
// is the default client.
var pkgHTTPClient *http.Client

// cmdErr is where the package commands report errors (tests swap it; nil is stderr).
var cmdErr io.Writer

func errw() io.Writer {
	if cmdErr != nil {
		return cmdErr
	}
	return os.Stderr
}

const packagesUsage = `usage: rangka install <name ...> [--offline]
       rangka install --allow-unsigned <dir|file.rkpkg> [--deploy-target dev|desktop]
       rangka install --adopt [--offline]
       rangka install --adopt --clean
       rangka upgrade [name ...] [--to <range>] [--offline]
       rangka uninstall <name ...>
       rangka rollback
       rangka purge <name> --confirm <name>
       rangka purge --changeset <id>
       rangka packages list [--json]
       rangka packages verify [--refresh-signatures] [--offline]
       rangka packages fetch [--all] [name@version ...]
       rangka packages gc [--all]
       rangka package build <srcdir> [--out <dir>] [--repo r] [--tag t] [--commit c]
       rangka package sign <file.rkpkg> --key-file <file> --key-id <id>
Flag situs: --site <dir> --apps <dir> [--modules <dir>] [--packages <dir>] --db <url> [--org <id>]
install, upgrade, uninstall dan purge <nama> mengusulkan change set lalu berhenti di previewed: pemilik
menyetujuinya di Console (risiko tinggi). Tidak ada --yes. purge --changeset menerapkan hapus data yang sudah
disetujui pemilik, sebagai operator, setelah cadangan seluruh instalasi terverifikasi. install --adopt memindahkan
folder unit yang sama persis dengan paket resmi ke rangka.lock lewat change set; --adopt --clean menghapus sisanya
setelah change set itu diterapkan. Paket lokal tanpa tanda
tangan hanya untuk deploy target dev dan desktop. gc hanya mengenal lock situs ini: jangan bagi cache dengan situs
lain.`

// pkgArgs are the flags every package command shares, plus the positional arguments.
type pkgArgs struct {
	c             common
	org           string
	deploy        string
	filesDir      string
	requestOnly   bool
	allowUnsigned bool // --allow-unsigned-packages: load the lock's unsigned local units (dev, desktop)
	pos           []string
}

// parsePkg reads flags anywhere among the positional arguments. extra adds the command's own flags.
func parsePkg(name string, args []string, extra func(fs *flag.FlagSet)) (*pkgArgs, error) {
	pa := &pkgArgs{}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	pa.c.flags(fs)
	fs.StringVar(&pa.org, "org", os.Getenv("RANGKA_ORG"), "organisation the change set belongs to (default $RANGKA_ORG, else the site directory name)")
	fs.StringVar(&pa.deploy, "deploy-target", envOr("RANGKA_DEPLOY_TARGET", "dev"), "dev, docker, helm, desktop, cloud or partner")
	fs.StringVar(&pa.filesDir, "files-dir", os.Getenv("RANGKA_FILES_DIR"), "attachments directory (the purge backup archives it)")
	fs.BoolVar(&pa.requestOnly, "request-only", envBool("RANGKA_REQUEST_ONLY"), "the kernel runs request-only (contract 0040): plan from the cache only, no fetch, no purge apply")
	fs.BoolVar(&pa.allowUnsigned, "allow-unsigned-packages", false, "load unsigned local packages named in rangka.lock (deploy target dev or desktop only)")
	if extra != nil {
		extra(fs)
	}
	rest := args
	for len(rest) > 0 {
		if err := fs.Parse(rest); err != nil {
			return nil, usageError{err.Error()}
		}
		rest = fs.Args()
		if len(rest) > 0 {
			pa.pos = append(pa.pos, rest[0])
			rest = rest[1:]
		}
	}
	return pa, nil
}

func devTarget(deploy string) bool { return deploy == "" || deploy == "dev" || deploy == "desktop" }

func (pa *pkgArgs) config() (server.Config, error) {
	set, err := loadSchemas(pa.c.schemas)
	if err != nil {
		return server.Config{}, err
	}
	if pa.c.db == "" {
		return server.Config{}, errPkgNoDB
	}
	if pa.c.site == "" {
		return server.Config{}, errNoSite
	}
	if pa.allowUnsigned && (pa.requestOnly || !devTarget(pa.deploy)) {
		return server.Config{}, fmt.Errorf("paket tanpa tanda tangan hanya untuk --deploy-target dev atau desktop, tanpa --request-only (sekarang %s)", pa.deploy)
	}
	return server.Config{AppsDir: pa.c.apps, SiteDir: pa.c.site, DatabaseURL: pa.c.db, Org: pa.org, Schemas: set, Version: Version,
		ConnectorsDir: pa.c.connectorsDir(), ModulesDir: pa.c.modules, DeployTarget: pa.deploy, FilesDir: pa.filesDir,
		RequestOnly: pa.requestOnly, PackagesDir: pa.c.packagesDir(), AllowUnsignedPackages: pa.allowUnsigned}, nil
}

// The package commands speak Indonesian to the operator (constraints: copy).
var (
	errNoSite  = errors.New("tidak ada situs: pakai --site atau atur RANGKA_SITE (rangka.lock ada di situs)")
	errPkgNoDB = errors.New("tidak ada basis data: pakai --db atau atur DATABASE_URL")
)

// withTools builds serve's change-set service and planner, without HTTP, and runs f.
func (pa *pkgArgs) withTools(f func(ctx context.Context, tl *server.Tools) (int, error)) (int, error) {
	cfg, err := pa.config()
	if err != nil {
		return 1, err
	}
	ctx := context.Background()
	tl, err := server.NewTools(ctx, cfg)
	if err != nil {
		return 1, err
	}
	defer tl.Close()
	if tl.Planner == nil {
		return 1, errNoSite
	}
	if pkgHTTPClient != nil {
		tl.Planner.Sources.Client = pkgHTTPClient
	}
	// a purge backs up first: with the s3 driver the attachment blobs are read from the bucket (contract 0097 §6)
	if tl.Blobs, err = blobStore(tl.Reg(), cfg.DatabaseURL); err != nil {
		return 1, err
	}
	return f(ctx, tl)
}

// cliActor proposes: no role and not a person, so it can never approve or revert (mayApprove needs a person).
func cliActor(org string) changeset.Actor { return changeset.Actor{ID: "cli", Org: org, Kind: "cli"} }

// operatorActor applies an owner-approved purge. It is built here and only here, never from a flag, the
// environment or a file: whoever runs this command on the host has shell access, which is installation control
// (contract 0004 §7 step 1a).
func operatorActor(org string) changeset.Actor {
	return changeset.Actor{ID: "operator", Org: org, Kind: "operator"}
}

// finish turns a command's result into its exit code: 2 for a usage error, 1 for any other error.
func finish(name string, code int, err error) int {
	var ue usageError
	switch {
	case err == nil:
		return code
	case errors.As(err, &ue):
		fmt.Fprintf(errw(), "rangka %s: %v\n%s\n", name, err, packagesUsage)
		return 2
	default:
		printErr(err)
		return 1
	}
}

// printErr writes "rangka: <code>: <message>" and the lists a refusal carries (references to fix, links).
func printErr(err error) {
	var ce *changeset.Error
	var pe *pkg.Error
	switch {
	case errors.As(err, &ce):
		fmt.Fprintf(errw(), "rangka: %s: %s\n", ce.Code, ce.Msg)
		printDetail(ce.Detail)
	case errors.As(err, &pe):
		fmt.Fprintf(errw(), "rangka: %s: %s\n", pe.Code, err.Error())
	default:
		fmt.Fprintln(errw(), "rangka:", err)
	}
}

func printDetail(d any) {
	m, ok := d.(map[string]any)
	if !ok {
		return
	}
	if inner, ok := m["error"].(map[string]any); ok {
		printDetail(inner)
	}
	for _, k := range []string{"references", "links"} {
		for _, s := range meta.StrList(m[k]) {
			fmt.Fprintln(errw(), "  "+s)
		}
	}
	if items, ok := m["errors"].([]meta.Item); ok {
		for _, it := range items {
			fmt.Fprintf(errw(), "  %s %s: %s\n", it.File, it.Where, it.Message)
		}
	}
}

// consoleLink is the change set's page in the Console: auth.issuer (or http://localhost:8080) + /console/#/changesets/<id>.
func consoleLink(reg *meta.Registry, id string) string {
	base := "http://localhost:8080"
	if reg != nil {
		if s, _ := reg.SystemConfig("auth.issuer").(string); strings.TrimSpace(s) != "" {
			base = strings.TrimRight(strings.TrimSpace(s), "/")
		}
	}
	return base + "/console/#/changesets/" + url.PathEscape(id)
}

// planAndPrint runs Planner.Plan as the CLI actor a and prints the plan and the Console link; it never approves.
// An invalid plan (conflicts in company files) is printed with each conflict and exits 1.
func planAndPrint(ctx context.Context, p *packages.Planner, a changeset.Actor, r packages.Request, out io.Writer) (exit int) {
	cs, err := p.Plan(ctx, a, r)
	if err != nil {
		printErr(err)
		return 1
	}
	return printPlan(out, cs, p.Reg())
}

var changeWords = map[string]string{"install": "pasang", "upgrade": "perbarui", "uninstall": "lepas", "reattach": "pasang lagi", "purge": "hapus data"}

// printPlan prints a package change set as the Console's "Rencana paket" panel shows it, then the link.
func printPlan(out io.Writer, cs *changeset.ChangeSet, reg *meta.Registry) int {
	fmt.Fprintf(out, "Rencana paket %s: %s\n", cs.ID, cs.Title)
	fmt.Fprintf(out, "Status: %s, risiko %s, disetujui oleh: %s\n", cs.Status, cs.Risk, strings.Join(cs.ApprovableBy, ", "))
	var pd *changeset.PackagesDiff
	if cs.Preview != nil {
		pd = cs.Preview.Packages
	}
	item := func(it meta.Item) string {
		s := fmt.Sprintf("  %s %s: %s", it.File, it.Where, it.Message)
		if it.Unit != "" {
			s += fmt.Sprintf(" (%s %s)", it.Unit, it.Change)
		}
		return s
	}
	purge := false
	if pd != nil {
		if len(pd.Units) > 0 {
			fmt.Fprintln(out, "Unit:")
		}
		for _, u := range pd.Units {
			ver := u.To
			switch {
			case u.From != "" && u.To != "" && u.From != u.To:
				ver = u.From + " → " + u.To
			case ver == "":
				ver = u.From
			}
			extra := []string{}
			if u.Source != "" {
				extra = append(extra, u.Source)
			}
			if u.Key != "" {
				extra = append(extra, "kunci "+u.Key)
			}
			line := fmt.Sprintf("  %-11s %s %s", changeWords[u.Change], u.Name, ver)
			if len(extra) > 0 {
				line += " (" + strings.Join(extra, ", ") + ")"
			}
			fmt.Fprintln(out, line)
			if t := u.Changelog["id"]; t != "" {
				fmt.Fprintf(out, "              %s\n", t)
			}
			purge = purge || u.Change == "purge"
		}
		if len(pd.Steps) > 0 {
			fmt.Fprintln(out, "Langkah DDL:")
			for _, s := range pd.Steps {
				d := ""
				if s.Destructive {
					d = ", merusak"
				}
				fmt.Fprintf(out, "  [%s%s] %s\n", s.Risk, d, strings.ReplaceAll(strings.TrimSpace(s.SQL), "\n", "\n      "))
			}
		}
		if len(pd.DataSteps) > 0 {
			fmt.Fprintln(out, "Langkah data:")
			for _, s := range pd.DataSteps {
				fmt.Fprintf(out, "  %s (sejak %s)%s\n", s.ID, s.Since, describeStep(s))
			}
		}
		if len(pd.Rows) > 0 {
			fmt.Fprintln(out, "Baris tersimpan (semua organisasi):")
			for _, m := range slices.Sorted(maps.Keys(pd.Rows)) {
				fmt.Fprintf(out, "  %s: %d\n", m, pd.Rows[m])
			}
		}
		if len(pd.Conflicts) > 0 {
			fmt.Fprintln(out, "Konflik (perbaiki dulu di berkas usaha):")
			for _, it := range pd.Conflicts {
				fmt.Fprintln(out, item(it))
			}
		}
		if len(pd.Changed) > 0 {
			fmt.Fprintln(out, "Peringatan:")
			for _, it := range pd.Changed {
				fmt.Fprintln(out, item(it))
			}
		}
		if len(pd.Dormant) > 0 {
			fmt.Fprintln(out, "Perubahan usaha yang ditidurkan:")
			for _, it := range pd.Dormant {
				fmt.Fprintln(out, item(it))
			}
		}
		for _, r := range pd.Risks {
			fmt.Fprintf(out, "Risiko: %s\n", r)
		}
	}
	if cs.Preview != nil && len(cs.Preview.Patches) > 0 { // contract 0134 §5: the rehearsal of the data patches
		fmt.Fprintln(out, "Perbaikan data (uji coba, tidak ada yang berubah):")
		for _, r := range cs.Preview.Patches {
			line := fmt.Sprintf("  %s/%s (sejak %s) di %s: ", r.Unit, r.Name, r.Since, r.Org)
			switch {
			case r.Error != "":
				line += "gagal: " + r.Error
			case !r.Ran:
				line += "dijalankan saat diterapkan"
			default:
				line += fmt.Sprintf("%d dibuat, %d diubah, %d dihapus", r.Created, r.Updated, r.Deleted)
				if !r.Idempotent {
					line += "; kalau dijalankan lagi masih mengubah data"
				}
			}
			fmt.Fprintln(out, line)
		}
	}
	if cs.Status == "invalid" && (pd == nil || len(pd.Conflicts) == 0) && cs.Validation != nil {
		fmt.Fprintln(out, "Galat validasi:")
		for _, it := range cs.Validation.Errors {
			fmt.Fprintln(out, item(it))
		}
	}
	if cs.Preview != nil {
		for _, n := range cs.Preview.Notes {
			fmt.Fprintf(out, "Catatan: %s\n", n)
		}
	}
	link := consoleLink(reg, cs.ID)
	if cs.Status == "invalid" {
		fmt.Fprintln(out, "Rencana ini tidak valid; perbaiki konflik di atas, lalu buat rencana lagi.")
		fmt.Fprintf(out, "Lihat di Console: %s\n", link)
		return 1
	}
	fmt.Fprintf(out, "Setujui di Console: %s\n", link)
	if purge {
		fmt.Fprintf(out, "Setelah pemilik menyetujui, operator menerapkannya di host: rangka purge --changeset %s\n", cs.ID)
		fmt.Fprintln(out, "Data dihapus untuk semua organisasi; cadangan seluruh instalasi diambil dulu.")
	}
	return 0
}

func describeStep(s meta.DataStep) string {
	switch {
	case s.RenameField != nil:
		return fmt.Sprintf(": ganti nama kolom %s.%s → %s", s.RenameField.Model, s.RenameField.From, s.RenameField.To)
	case s.CopyField != nil:
		return fmt.Sprintf(": salin kolom %s.%s → %s", s.CopyField.Model, s.CopyField.From, s.CopyField.To)
	case s.RenameModel != nil:
		return fmt.Sprintf(": ganti nama model %s → %s", s.RenameModel.From, s.RenameModel.To)
	}
	return ""
}

// ---------- install, upgrade, uninstall

func cmdInstall(args []string) int {
	var offline, adopt, clean bool
	var local string
	pa, err := parsePkg("install", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&offline, "offline", false, "never use the network: the cache and the bundle only")
		fs.StringVar(&local, "allow-unsigned", "", "dev mode: install an unsigned local unit from a folder or a .rkpkg file")
		fs.BoolVar(&adopt, "adopt", false, "move directory units that equal an official version into rangka.lock (contract 0004 §10)")
		fs.BoolVar(&clean, "clean", false, "with --adopt, after the adopt change set is applied: remove what is left of the copies")
	})
	if err != nil {
		return finish("install", 0, err)
	}
	if clean && !adopt {
		return finish("install", 0, usageError{"--clean hanya bersama --adopt"})
	}
	if adopt {
		if len(pa.pos) > 0 || local != "" {
			return finish("install", 0, usageError{"--adopt memeriksa semua folder unit; jangan sebut nama paket atau --allow-unsigned"})
		}
		code, err := pa.withTools(func(ctx context.Context, tl *server.Tools) (int, error) {
			if clean {
				return adoptClean(tl.Planner, out())
			}
			if offline {
				tl.Planner.Sources.Offline = true
			}
			return adoptAndPrint(ctx, tl.Planner, cliActor(tl.Cfg.Org), out()), nil
		})
		return finish("install", code, err)
	}
	if local != "" {
		if len(pa.pos) > 0 {
			return finish("install", 0, usageError{"--allow-unsigned mengambil unit dari path-nya; jangan sebut nama paket"})
		}
		code, err := installLocal(pa, local)
		return finish("install", code, err)
	}
	if len(pa.pos) == 0 {
		return finish("install", 0, usageError{"sebut paket yang mau dipasang"})
	}
	code, err := pa.withTools(func(ctx context.Context, tl *server.Tools) (int, error) {
		return planAndPrint(ctx, tl.Planner, cliActor(tl.Cfg.Org), packages.Request{Install: pa.pos, Offline: offline}, out()), nil
	})
	return finish("install", code, err)
}

func cmdUpgrade(args []string) int {
	var offline bool
	var to string
	pa, err := parsePkg("upgrade", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&offline, "offline", false, "never use the network: the cache and the bundle only")
		fs.StringVar(&to, "to", "", "with one name: move its config.rk range (^2.0) and upgrade into it")
	})
	if err != nil {
		return finish("upgrade", 0, err)
	}
	names := append([]string{}, pa.pos...) // empty, not nil: every locked unit
	code, err := pa.withTools(func(ctx context.Context, tl *server.Tools) (int, error) {
		return planAndPrint(ctx, tl.Planner, cliActor(tl.Cfg.Org), packages.Request{Upgrade: names, To: to, Offline: offline}, out()), nil
	})
	return finish("upgrade", code, err)
}

func cmdUninstall(args []string) int {
	pa, err := parsePkg("uninstall", args, nil)
	if err != nil {
		return finish("uninstall", 0, err)
	}
	if len(pa.pos) == 0 {
		return finish("uninstall", 0, usageError{"sebut paket yang mau dilepas"})
	}
	code, err := pa.withTools(func(ctx context.Context, tl *server.Tools) (int, error) {
		return planAndPrint(ctx, tl.Planner, cliActor(tl.Cfg.Org), packages.Request{Uninstall: pa.pos}, out()), nil
	})
	return finish("uninstall", code, err)
}

// adoptAndPrint runs Planner.Adopt as the CLI actor and prints what it found: the copies that move into the lock
// (with the change set, which stops at previewed, and its Console link) and the edited copies, file by file, with the
// overlay that would carry each edit. An invalid change set exits 1; nothing to adopt exits 0.
func adoptAndPrint(ctx context.Context, p *packages.Planner, a changeset.Actor, out io.Writer) int {
	rep, cs, err := p.Adopt(ctx, a)
	if err != nil {
		printErr(err)
		return 1
	}
	leftovers := false
	if len(rep.Adopted) > 0 {
		fmt.Fprintln(out, "Salinan yang sama persis dengan paket resmi (pindah ke rangka.lock, foldernya dihapus):")
		for _, u := range rep.Adopted {
			fmt.Fprintf(out, "  %s %s (%s, %s)\n", u.Name, u.Version, u.Kind, u.Tree)
			if len(u.Leftovers) > 0 {
				leftovers = true
				fmt.Fprintf(out, "    berkas yang tidak bisa dihapus change set: %s\n", strings.Join(u.Leftovers, ", "))
			}
		}
	}
	if len(rep.Edited) > 0 {
		fmt.Fprintln(out, "Salinan yang sudah diubah (tetap folder unit; pindahkan perubahannya ke custom/ lalu jalankan --adopt lagi):")
		for _, u := range rep.Edited {
			if u.Nearest != "" {
				fmt.Fprintf(out, "  %s, versi resmi terdekat %s:\n", u.Name, u.Nearest)
			} else {
				fmt.Fprintf(out, "  %s:\n", u.Name)
			}
			if u.Note != "" {
				fmt.Fprintf(out, "    %s\n", u.Note)
			}
			for _, f := range u.Files {
				fmt.Fprintf(out, "    %s %s: %s\n", map[string]string{"added": "tambah", "removed": "hapus", "changed": "ubah"}[f.Change], f.Path, f.Suggest)
				if f.Diff != "" {
					fmt.Fprintln(out, "      "+strings.ReplaceAll(strings.TrimRight(f.Diff, "\n"), "\n", "\n      "))
				}
			}
		}
	}
	if cs == nil {
		if len(rep.Adopted)+len(rep.Edited) == 0 {
			fmt.Fprintln(out, "Tidak ada folder unit yang berasal dari paket resmi; tidak ada yang dipindahkan.")
		}
		return 0
	}
	code := printPlan(out, cs, p.Reg())
	if code == 0 && leftovers {
		fmt.Fprintln(out, "Setelah pemilik menerapkannya, hapus sisa salinan di host: rangka install --adopt --clean")
	}
	return code
}

// adoptClean is the operator step after an adopt change set is applied: the files a change set cannot delete
// (README.md, print templates, imports, data_steps.rk) are removed when they are byte-equal to the locked package's
// own files; any other file is the company's and is kept and named.
func adoptClean(p *packages.Planner, out io.Writer) (int, error) {
	left, err := p.Leftovers()
	if err != nil {
		return 1, err
	}
	if len(left) == 0 {
		fmt.Fprintln(out, "Tidak ada sisa salinan unit paket.")
		return 0, nil
	}
	fmt.Fprintln(out, "Perhatian: mengembalikan (rollback) change set adopsi nanti tidak memulihkan berkas yang dihapus di sini;")
	fmt.Fprintln(out, "salinannya tetap ada di folder unit/ paket itu di cache (disebut di bawah).")
	for _, l := range left {
		if err := packages.RemoveLeftovers(l); err != nil {
			return 1, err
		}
		fmt.Fprintf(out, "%s: %d berkas dihapus (%s)\n", l.Dir, len(l.Remove), strings.Join(l.Remove, ", "))
		fmt.Fprintf(out, "  salinan berkas paket: %s\n", l.Cache)
		if len(l.Keep) > 0 {
			fmt.Fprintf(out, "  disimpan, tidak sama dengan berkas paket: %s\n", strings.Join(l.Keep, ", "))
		}
	}
	return 0, nil
}

// installLocal is dev mode (contract 0004 §8): an unsigned unit from a folder (built here) or a .rkpkg file is read,
// verified file by file, stored in the cache and proposed as source local, signed: false. Deploy targets dev and
// desktop only, never request-only; rangka serve then needs --allow-unsigned-packages to load it.
func installLocal(pa *pkgArgs, path string) (int, error) {
	if pa.requestOnly {
		return 1, &pkg.Error{Code: pkg.CodeUnsigned, Msg: "mode request-only tidak pernah menerima paket lokal tanpa tanda tangan"}
	}
	if !devTarget(pa.deploy) {
		return 1, &pkg.Error{Code: pkg.CodeUnsigned, Msg: fmt.Sprintf("paket lokal tanpa tanda tangan hanya untuk --deploy-target dev atau desktop (sekarang %s)", pa.deploy)}
	}
	archive, err := localArchive(path)
	if err != nil {
		return 1, err
	}
	m, err := peekManifest(archive)
	if err != nil {
		return 1, err
	}
	p, err := pkg.Read(bytes.NewReader(archive), pkg.ReadOpts{Expect: pkg.Expect{Name: m.Name, Local: true}, AllowUnsigned: true})
	if err != nil {
		return 1, err
	}
	pa.allowUnsigned = true // the sandbox validates the lock this change writes
	return pa.withTools(func(ctx context.Context, tl *server.Tools) (int, error) {
		no := false
		u := pkg.LockUnit{Kind: p.Manifest.Kind, Version: p.Manifest.Version, Tree: p.Manifest.Tree,
			Manifest: pkg.ManifestDigest(p.ManifestBytes), Source: pkg.SourceLocal, Signed: &no}
		// the cached folder of a unit the live lock pins is never touched: a different manifest or other signatures
		// would quarantine it, and the next start would refuse with package_tampered
		if err := pinnedRefusal(tl.Cfg, p.Manifest.Name, u); err != nil {
			return 1, err
		}
		c := pkg.NewCache(pa.c.packagesDir())
		if c.Keys, err = pkg.SiteKeys(tl.Cfg.SiteDir); err != nil {
			return 1, err
		}
		if _, err := c.Put(p, archive); err != nil {
			return 1, err
		}
		cs, err := tl.Planner.PlanLocal(ctx, cliActor(tl.Cfg.Org), p.Manifest.Name, u)
		if err != nil {
			return 1, err
		}
		code := printPlan(out(), cs, tl.Reg())
		fmt.Fprintln(out(), "Paket lokal tanpa tanda tangan: rangka serve memuatnya hanya dengan --allow-unsigned-packages (deploy dev atau desktop).")
		return code, nil
	})
}

// pinnedRefusal refuses a local unit whose cache folder (same name, version and tree) the live lock pins, installed
// or detached: that unit is already there, and re-extracting another manifest or signatures over it would break it.
func pinnedRefusal(cfg server.Config, name string, u pkg.LockUnit) error {
	l, err := pkg.ReadLock(cfg.SiteDir, cfg.Schemas)
	if err != nil {
		return err
	}
	pinned, ok := l.Units[name]
	if !ok {
		d, det := l.Detached[name]
		pinned, ok = d.LockUnit, det
	}
	if !ok || pinned.Version != u.Version || pinned.Tree != u.Tree {
		return nil
	}
	local := pinned.Source == pkg.SourceLocal && pinned.Signed != nil && !*pinned.Signed
	if local && pinned.Manifest == u.Manifest {
		return &pkg.Error{Code: "bad_request", Path: name, Msg: fmt.Sprintf("%s %s yang sama sudah terpasang; tidak ada yang berubah", name, u.Version)}
	}
	return &pkg.Error{Code: pkg.CodeMismatch, Path: name, Msg: fmt.Sprintf("%s %s sudah terpasang (source %s) dengan manifes atau tanda tangan lain untuk isi yang sama; naikkan versinya, atau lepas lalu hapus datanya dulu", name, u.Version, pinned.Source)}
}

// localBuiltAt is built.at of every folder built by install --allow-unsigned: a fixed time, so an unchanged folder
// always builds to the same manifest bytes.
var localBuiltAt = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// localArchive is a .rkpkg file's bytes, or a folder built into an unsigned archive.
func localArchive(path string) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if fi.IsDir() {
		_, b, err := buildArchive(path, pkg.Built{Repo: "local", At: localBuiltAt})
		return b, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, pkg.MaxArchive+1))
	if err != nil {
		return nil, err
	}
	if len(b) > pkg.MaxArchive {
		return nil, &pkg.Error{Code: pkg.CodeBadEntry, Path: path, Msg: fmt.Sprintf("arsip paket lebih dari %d byte", pkg.MaxArchive)}
	}
	return b, nil
}

// buildArchive builds srcDir into an unsigned .rkpkg in memory.
func buildArchive(srcDir string, b pkg.Built) (*pkg.Manifest, []byte, error) {
	m, files, err := pkg.Build(srcDir, b)
	if err != nil {
		return nil, nil, err
	}
	var buf bytes.Buffer
	if err := pkg.Pack(&buf, m.Bytes(), nil, files); err != nil {
		return nil, nil, err
	}
	return m, buf.Bytes(), nil
}

// peekManifest reads only the first entry of an archive, the manifest, to learn the unit's name for pkg.Read's
// Expect; pkg.Read then checks everything, the manifest included.
func peekManifest(archive []byte) (*pkg.Manifest, error) {
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, &pkg.Error{Code: pkg.CodeBadEntry, Msg: "arsip paket rusak: " + err.Error()}
	}
	tr := tar.NewReader(zr)
	h, err := tr.Next()
	if err != nil || h.Name != "rkpkg/manifest.json" || h.Typeflag != tar.TypeReg || h.Size > pkg.MaxManifest {
		return nil, &pkg.Error{Code: pkg.CodeBadEntry, Msg: "arsip paket harus diawali rkpkg/manifest.json"}
	}
	mb, err := io.ReadAll(io.LimitReader(tr, pkg.MaxManifest+1))
	if err != nil || len(mb) > pkg.MaxManifest {
		return nil, &pkg.Error{Code: pkg.CodeBadEntry, Msg: "manifes paket tidak terbaca"}
	}
	return pkg.ParseManifest(mb)
}

// ---------- rollback

// cmdRollback prints the last applied package change set and its Console link. Reverting needs a person (mayApprove),
// so the owner presses Kembalikan there; the CLI changes nothing.
func cmdRollback(args []string) int {
	pa, err := parsePkg("rollback", args, nil)
	if err == nil && len(pa.pos) > 0 {
		err = usageError{"rollback tidak menerima argumen"}
	}
	if err != nil {
		return finish("rollback", 0, err)
	}
	code, err := pa.withTools(func(ctx context.Context, tl *server.Tools) (int, error) {
		res, err := tl.DB.Query(ctx, `select id from rk_changesets where source = 'package' and status = 'applied'
			and (org_id = $1 or org_id = '') order by updated_at desc limit 1`, tl.Cfg.Org)
		if err != nil {
			return 1, err
		}
		if len(res.Rows) == 0 {
			fmt.Fprintf(out(), "Belum ada perubahan paket yang diterapkan di %s.\n", tl.Cfg.Org)
			return 1, nil
		}
		last, err := tl.Changes.Get(ctx, tl.Cfg.Org, fmt.Sprint(res.Rows[0][0]))
		if err != nil {
			return 1, err
		}
		lastAt := appliedAt(last)
		fmt.Fprintf(out(), "Perubahan paket terakhir yang diterapkan: %s: %s (diterapkan %s)\n", last.ID, last.Title, lastAt)
		link := consoleLink(tl.Reg(), last.ID)
		if last.Preview != nil && !last.Preview.Reversible {
			backup := ""
			if last.Preview.Packages != nil {
				backup = last.Preview.Packages.Backup
			}
			fmt.Fprintf(out(), "Perubahan ini tidak bisa dikembalikan (hapus data). Cadangannya: %s\n", backup)
			fmt.Fprintf(out(), "Lihat di Console: %s\n", link)
			return 1, nil
		}
		if installed := installedBy(last, tl.Reg()); len(installed) > 0 {
			// reverting an install is refused (contract 0004 §5): it would drop units without detaching them
			fmt.Fprintln(out(), "Pemasangan tidak dikembalikan dengan Kembalikan; lepas paketnya, tabelnya tetap disimpan:")
			fmt.Fprintf(out(), "  rangka uninstall %s\n", strings.Join(installed, " "))
			fmt.Fprintf(out(), "Lihat di Console: %s\n", link)
			return 0, nil
		}
		fmt.Fprintln(out(), "Mengembalikan perlu orang yang masuk ke Console: pemilik menekan Kembalikan di halaman ini.")
		fmt.Fprintf(out(), "Kembalikan di Console: %s\n", link)
		return 0, nil
	})
	return finish("rollback", code, err)
}

// installedBy are the units a package change set installed fresh (change install) that config.rk still selects,
// sorted; the dependencies it brought along are detached with them. With none selected, every installed unit.
func installedBy(cs *changeset.ChangeSet, reg *meta.Registry) []string {
	if cs.Preview == nil || cs.Preview.Packages == nil {
		return nil
	}
	selected := map[string]bool{}
	if reg != nil && reg.Site != nil {
		for _, a := range meta.StrList(reg.Site.Config["apps"]) {
			selected[a] = true
		}
		for m := range meta.AsMap(reg.Site.Config["modules"]) {
			selected[m] = true
		}
	}
	var all, roots []string
	for _, u := range cs.Preview.Packages.Units {
		if u.Change != "install" {
			continue
		}
		all = append(all, u.Name)
		if selected[u.Name] {
			roots = append(roots, u.Name)
		}
	}
	if len(roots) == 0 {
		roots = all
	}
	sort.Strings(roots)
	return roots
}

func appliedAt(cs *changeset.ChangeSet) string {
	at := ""
	for _, ev := range cs.History {
		if ev.Status == "applied" && ev.At > at {
			at = ev.At
		}
	}
	return at
}

// ---------- purge

// cmdPurge proposes a purge (purge <name> --confirm <name>), or applies an owner-approved one as the operator
// (purge --changeset <id>).
func cmdPurge(args []string) int {
	var confirm, id string
	pa, err := parsePkg("purge", args, func(fs *flag.FlagSet) {
		fs.StringVar(&confirm, "confirm", "", "the package name again: its data is dropped for every organisation")
		fs.StringVar(&id, "changeset", "", "apply this owner-approved purge change set (the operator)")
	})
	if err != nil {
		return finish("purge", 0, err)
	}
	if id != "" {
		if len(pa.pos) > 0 || confirm != "" {
			return finish("purge", 0, usageError{"--changeset tidak memakai nama paket atau --confirm"})
		}
		code, err := applyPurge(pa, id)
		return finish("purge", code, err)
	}
	switch {
	case len(pa.pos) != 1:
		return finish("purge", 0, usageError{"sebut satu paket yang sudah dilepas, atau pakai --changeset <id>"})
	case confirm != pa.pos[0]:
		return finish("purge", 0, usageError{fmt.Sprintf("ketik nama paket sekali lagi: --confirm %s", pa.pos[0])})
	}
	code, err := pa.withTools(func(ctx context.Context, tl *server.Tools) (int, error) {
		cs, err := tl.Planner.Purge(ctx, cliActor(tl.Cfg.Org), pa.pos[0], confirm)
		if err != nil {
			return 1, err
		}
		return printPlan(out(), cs, tl.Reg()), nil
	})
	return finish("purge", code, err)
}

// applyPurge is the operator's apply (contract 0004 §7 step 1a): Service.ApplyPurge takes a verified backup of the
// whole installation, then drops the detached unit's tables. Request-only kernels never purge.
func applyPurge(pa *pkgArgs, id string) (int, error) {
	if pa.requestOnly {
		return 1, &changeset.Error{Status: 409, Code: "purge_needs_operator",
			Msg: "Mode request-only tidak menerapkan hapus data paket: jalankan rangka purge --changeset di host yang punya akses shell, tanpa --request-only."}
	}
	return pa.withTools(func(ctx context.Context, tl *server.Tools) (int, error) {
		cs, err := tl.Changes.ApplyPurge(ctx, operatorActor(tl.Cfg.Org), id)
		if err != nil {
			return 1, err
		}
		backup := ""
		if cs.Preview != nil && cs.Preview.Packages != nil {
			backup = cs.Preview.Packages.Backup
		}
		fmt.Fprintf(out(), "Hapus data diterapkan: %s: %s\n", cs.ID, cs.Title)
		fmt.Fprintf(out(), "Cadangan sebelum hapus: %s\n", backup)
		fmt.Fprintln(out(), "Mulai ulang rangka serve yang sedang berjalan agar memuat rangka.lock yang baru.")
		return 0, nil
	})
}

// ---------- packages list|verify|fetch|gc

func cmdPackages(args []string) int {
	if len(args) == 0 {
		return finish("packages", 0, usageError{"pilih list, verify, fetch atau gc"})
	}
	sub, rest := args[0], args[1:]
	var code int
	var err error
	switch sub {
	case "list":
		code, err = packagesList(rest)
	case "verify":
		code, err = packagesVerify(rest)
	case "fetch":
		code, err = packagesFetch(rest)
	case "gc":
		code, err = packagesGC(rest)
	default:
		err = usageError{fmt.Sprintf("subperintah %q tidak dikenal (pilih list, verify, fetch atau gc)", sub)}
	}
	return finish("packages "+sub, code, err)
}

func packagesList(args []string) (int, error) {
	var asJSON bool
	pa, err := parsePkg("packages list", args, func(fs *flag.FlagSet) { fs.BoolVar(&asJSON, "json", false, "print JSON") })
	if err != nil {
		return 0, err
	}
	return pa.withTools(func(ctx context.Context, tl *server.Tools) (int, error) {
		st, err := tl.Planner.Status(pg.WithOrg(ctx, tl.Cfg.Org))
		if err != nil {
			return 1, err
		}
		if asJSON {
			b, _ := json.MarshalIndent(st, "", "  ")
			fmt.Fprintln(out(), string(b))
			return 0, nil
		}
		w := out()
		if len(st.Installed) == 0 && len(st.Detached) == 0 {
			fmt.Fprintln(w, "Belum ada paket di rangka.lock.")
		}
		for _, u := range st.Installed {
			fmt.Fprintf(w, "terpasang  %-16s %-7s %-10s %-8s %-12s %s\n", u.Name, u.Kind, u.Version, u.Source, u.Key, u.Check)
		}
		for _, d := range st.Detached {
			var rows []string
			for _, m := range slices.Sorted(maps.Keys(d.Rows)) {
				rows = append(rows, fmt.Sprintf("%s %d", m, d.Rows[m]))
			}
			fmt.Fprintf(w, "dilepas    %-16s %-7s %-10s sejak %s; baris: %s\n", d.Name, d.Kind, d.Version, d.DetachedAt.Format(time.RFC3339), strings.Join(rows, ", "))
		}
		for _, u := range st.Updates {
			tag := ""
			if u.Major {
				tag = " (mayor: rangka upgrade " + u.Name + " --to <range>)"
			}
			fmt.Fprintf(w, "pembaruan  %-16s %s → %s%s\n", u.Name, u.From, u.To, tag)
		}
		ix := st.Index
		fmt.Fprintf(w, "indeks     %s serial %d", ix.URL, ix.Serial)
		if !ix.RefreshedAt.IsZero() {
			fmt.Fprintf(w, ", dimuat %s", ix.RefreshedAt.UTC().Format(time.RFC3339))
		}
		if ix.RequestOnly {
			fmt.Fprint(w, ", request-only")
		} else if ix.Offline {
			fmt.Fprint(w, ", offline")
		}
		fmt.Fprintln(w)
		return 0, nil
	})
}

// siteCache is the package cache of the site with the site's own trusted keys, and the site's lock. It needs no
// database and no registry, so verify and fetch work before the kernel can start.
func (pa *pkgArgs) siteCache() (*pkg.Cache, *pkg.Lock, []pkg.Key, error) {
	if pa.c.site == "" {
		return nil, nil, nil, errNoSite
	}
	set, err := loadSchemas(pa.c.schemas)
	if err != nil {
		return nil, nil, nil, err
	}
	l, err := pkg.ReadLock(pa.c.site, set)
	if err != nil {
		return nil, nil, nil, err
	}
	keys, err := pkg.SiteKeys(pa.c.site)
	if err != nil {
		return nil, nil, nil, err
	}
	c := pkg.NewCache(pa.c.packagesDir())
	c.Keys = keys
	return c, l, keys, nil
}

func (pa *pkgArgs) sources(c *pkg.Cache, keys []pkg.Key, offline bool) (*pkg.Sources, error) {
	iu, err := pkg.SiteIndexURL(pa.c.site)
	if err != nil {
		return nil, err
	}
	return &pkg.Sources{Cache: c, IndexURL: iu, Client: pkgHTTPClient, Offline: offline || pa.requestOnly, RequestOnly: pa.requestOnly, Extra: keys}, nil
}

// lockEntries are the lock's units and detached units, sorted, installed first.
func lockEntries(l *pkg.Lock) (names []string, units []pkg.LockUnit) {
	for _, n := range slices.Sorted(maps.Keys(l.Units)) {
		names, units = append(names, n), append(units, l.Units[n])
	}
	for _, n := range slices.Sorted(maps.Keys(l.Detached)) {
		names, units = append(names, n), append(units, l.Detached[n].LockUnit)
	}
	return names, units
}

// packagesVerify re-checks every locked and detached unit in the cache: signature, manifest pin, every file's size
// and hash, the tree. --refresh-signatures first re-signs cached units in place with the signatures the index lists
// for the same tree (contract 0004 §1 rotation step 4), refreshing the index unless offline.
func packagesVerify(args []string) (int, error) {
	var refresh, offline bool
	pa, err := parsePkg("packages verify", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&refresh, "refresh-signatures", false, "re-sign cached packages with the signatures the index lists (key rotation); no package is downloaded")
		fs.BoolVar(&offline, "offline", false, "with --refresh-signatures: use the cached index, do not download it")
	})
	if err != nil {
		return 0, err
	}
	if len(pa.pos) > 0 {
		return 0, usageError{"verify tidak menerima argumen"}
	}
	c, l, keys, err := pa.siteCache()
	if err != nil {
		return 1, err
	}
	names, units := lockEntries(l)
	w := out()
	if len(names) == 0 {
		fmt.Fprintln(w, "Belum ada paket di rangka.lock.")
		return 0, nil
	}
	if refresh {
		if err := refreshSignatures(pa, c, keys, offline, names, units); err != nil {
			return 1, err
		}
	}
	failed := 0
	for i, name := range names {
		u := units[i]
		_, key, err := c.Check(name, u)
		if err != nil {
			code := pkg.CodeOf(err)
			if code == "" {
				code = "error"
			}
			fmt.Fprintf(w, "%-22s %s %s: %v\n", code, name, u.Version, err)
			failed++
			continue
		}
		note := ""
		switch {
		case u.Source == pkg.SourceLocal:
			note = " (lokal, tanpa tanda tangan)"
		case key != u.Key:
			note = fmt.Sprintf(" (kunci %s; lock mencatat %s)", key, u.Key)
		case key != "":
			note = " (kunci " + key + ")"
		}
		fmt.Fprintf(w, "%-22s %s %s%s\n", "ok", name, u.Version, note)
	}
	if failed > 0 {
		fmt.Fprintf(w, "%d paket gagal diperiksa; rangka packages fetch mengambilnya lagi dari indeks.\n", failed)
		return 1, nil
	}
	return 0, nil
}

func refreshSignatures(pa *pkgArgs, c *pkg.Cache, keys []pkg.Key, offline bool, names []string, units []pkg.LockUnit) error {
	src, err := pa.sources(c, keys, offline)
	if err != nil {
		return err
	}
	w := out()
	var idx *pkg.Index
	if !src.Offline {
		if idx, err = src.Refresh(context.Background()); err != nil {
			fmt.Fprintf(errw(), "rangka: indeks tidak bisa dimuat ulang (%v); memakai indeks di cache\n", err)
			idx = nil
		}
	}
	if idx == nil {
		if idx, err = src.Index(); err != nil {
			return err
		}
	}
	if idx == nil {
		return &pkg.Error{Code: pkg.CodeMissing, Msg: "tidak ada indeks paket; jalankan rangka packages fetch"}
	}
	for i, name := range names {
		u := units[i]
		if u.Source == pkg.SourceLocal {
			continue
		}
		_, entry := idx.Find(name, u.Version)
		if entry == nil || entry.Tree != u.Tree || len(entry.Signatures) == 0 {
			continue
		}
		key, changed, err := c.Resign(name, u, entry.Signatures)
		switch {
		case err != nil:
			fmt.Fprintf(w, "%-22s %s %s: tanda tangan indeks tidak dipakai: %v\n", pkg.CodeOf(err), name, u.Version, err)
		case changed:
			fmt.Fprintf(w, "%-22s %s %s (kunci %s)\n", "ditandatangani ulang", name, u.Version, key)
		}
	}
	return nil
}

// packagesFetch refreshes the index and brings packages into the cache, verified: the lock's units (default, each
// checked against the lock's tree), the named name@version, or with --all every version the index lists that is not
// yanked (Rangka Cloud's release job filling a shared store). Request-only never fetches.
func packagesFetch(args []string) (int, error) {
	var all bool
	pa, err := parsePkg("packages fetch", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&all, "all", false, "every version the index lists, not yanked")
	})
	if err != nil {
		return 0, err
	}
	if all && len(pa.pos) > 0 {
		return 0, usageError{"--all tidak memakai nama@versi"}
	}
	if pa.requestOnly {
		return 1, &pkg.Error{Code: pkg.CodeFetch, Msg: "mode request-only tidak mengunduh paket atau indeks"}
	}
	c, l, keys, err := pa.siteCache()
	if err != nil {
		return 1, err
	}
	src, err := pa.sources(c, keys, false)
	if err != nil {
		return 1, err
	}
	ctx := context.Background()
	idx, err := src.Refresh(ctx)
	if err != nil {
		return 1, err
	}
	w := out()
	fmt.Fprintf(w, "indeks %s serial %d\n", src.IndexURL, idx.Serial)
	type want struct {
		name, version string
		pin           *pkg.LockUnit
	}
	var wants []want
	switch {
	case all:
		for _, n := range slices.Sorted(maps.Keys(idx.Units)) {
			for _, v := range idx.Units[n].Versions {
				if !v.Yanked {
					wants = append(wants, want{name: n, version: v.Version})
				}
			}
		}
	case len(pa.pos) > 0:
		for _, nv := range pa.pos {
			n, v, ok := strings.Cut(nv, "@")
			if !ok || n == "" || v == "" {
				return 0, usageError{fmt.Sprintf("%q bukan nama@versi", nv)}
			}
			wants = append(wants, want{name: n, version: v})
		}
	default:
		names, units := lockEntries(l)
		for i := range names {
			u := units[i]
			wants = append(wants, want{name: names[i], version: u.Version, pin: &u})
		}
	}
	failed := 0
	for _, wt := range wants {
		if wt.pin != nil && wt.pin.Source == pkg.SourceLocal {
			if _, _, err := c.Check(wt.name, *wt.pin); err != nil {
				fmt.Fprintf(w, "%-22s %s %s: paket lokal tidak ada di indeks; pasang lagi dengan rangka install --allow-unsigned\n", pkg.CodeOf(err), wt.name, wt.version)
				failed++
			}
			continue
		}
		if wt.pin != nil {
			if _, _, err := c.Check(wt.name, *wt.pin); err == nil {
				fmt.Fprintf(w, "%-22s %s %s\n", "ok", wt.name, wt.version)
				continue
			}
		}
		_, u, err := src.Ensure(ctx, wt.name, wt.version)
		if err == nil && wt.pin != nil && (u.Tree != wt.pin.Tree || (wt.pin.Manifest != "" && u.Manifest != wt.pin.Manifest)) {
			err = &pkg.Error{Code: pkg.CodeMismatch, Path: wt.name, Msg: fmt.Sprintf("indeks memuat %s %s dengan tree %s, lock mengunci %s", wt.name, wt.version, u.Tree, wt.pin.Tree)}
		}
		if err != nil {
			fmt.Fprintf(w, "%-22s %s %s: %v\n", pkg.CodeOf(err), wt.name, wt.version, err)
			failed++
			continue
		}
		fmt.Fprintf(w, "%-22s %s %s (%s)\n", "diambil", wt.name, wt.version, u.Source)
	}
	if failed > 0 {
		return 1, nil
	}
	return 0, nil
}

// gcHistory is how many applied package change sets' previous locks GC keeps (contract 0004 §4).
const gcHistory = 20

// packagesGC removes the cached units and archives that neither the current lock nor the locks before and after
// the last 20 applied package change sets refer to. --all is needed to empty the cache when nothing is kept. The
// cache must not be shared with another site: GC only knows this site's locks.
func packagesGC(args []string) (int, error) {
	var all bool
	pa, err := parsePkg("packages gc", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&all, "all", false, "allow removing everything when no lock refers to any package")
	})
	if err != nil {
		return 0, err
	}
	if len(pa.pos) > 0 {
		return 0, usageError{"gc tidak menerima argumen"}
	}
	c, l, _, err := pa.siteCache()
	if err != nil {
		return 1, err
	}
	if pa.c.db == "" {
		return 1, errPkgNoDB
	}
	ctx := context.Background()
	db, err := pa.c.pool(ctx)
	if err != nil {
		return 1, err
	}
	defer db.Close()
	keep, err := historyLocks(ctx, db)
	if err != nil {
		return 1, err
	}
	keep = append([]*pkg.Lock{l}, keep...)
	removed, err := c.GC(keep, pkg.GCOpts{All: all})
	w := out()
	for _, r := range removed {
		fmt.Fprintf(w, "dihapus %s\n", r)
	}
	if err != nil {
		return 1, err
	}
	if len(removed) == 0 {
		fmt.Fprintln(w, "Tidak ada yang dihapus.")
	} else {
		fmt.Fprintf(w, "%d entri dihapus dari %s\n", len(removed), c.Dir)
	}
	return 0, nil
}

// historyLocks are the locks GC keeps besides the current one: before and after each of the last gcHistory applied
// package change sets, and the lock every pending (previewed or approved) package change set would write, so an
// apply after the GC still finds its units. Every org: the cache is the installation's.
func historyLocks(ctx context.Context, db *pg.Pool) ([]*pkg.Lock, error) {
	ctx = pg.WithOrg(ctx, "")
	var out []*pkg.Lock
	for _, q := range []struct {
		sql    string
		before bool
	}{
		{`select id, preview from rk_changesets where source = 'package' and status = 'applied' order by updated_at desc limit $1`, true},
		{`select id, preview from rk_changesets where source = 'package' and status in ('previewed', 'approved') and $1::int > 0`, false},
	} {
		res, err := db.Query(ctx, q.sql, gcHistory)
		if err != nil {
			return nil, err
		}
		for _, row := range res.Maps() {
			locks, err := previewLocks(row["id"], row["preview"], q.before)
			if err != nil {
				return nil, err
			}
			out = append(out, locks...)
		}
	}
	return out, nil
}

// previewLocks parses the rangka.lock texts a change set's preview shows: after, and before when asked.
func previewLocks(id, preview any, before bool) ([]*pkg.Lock, error) {
	var p changeset.Preview
	b, err := json.Marshal(preview)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("change set %v: preview: %w", id, err)
	}
	var out []*pkg.Lock
	for _, f := range p.Files {
		if f.Path != pkg.LockFile {
			continue
		}
		texts := []*string{f.After}
		if before {
			texts = append(texts, f.Before)
		}
		for _, t := range texts {
			if t == nil || strings.TrimSpace(*t) == "" {
				continue
			}
			l, err := pkg.ParseLock([]byte(*t), nil)
			if err != nil {
				return nil, fmt.Errorf("change set %v: %s: %w", id, pkg.LockFile, err)
			}
			out = append(out, l)
		}
	}
	return out, nil
}

// ---------- package build|sign

func cmdPackage(args []string) int {
	if len(args) == 0 {
		return finish("package", 0, usageError{"pilih build atau sign"})
	}
	var code int
	var err error
	switch args[0] {
	case "build":
		code, err = packageBuild(args[1:])
	case "sign":
		code, err = packageSign(args[1:])
	default:
		err = usageError{fmt.Sprintf("subperintah %q tidak dikenal (pilih build atau sign)", args[0])}
	}
	return finish("package "+args[0], code, err)
}

// packageBuild builds a unit folder into <out>/<name>-<version>.rkpkg, unsigned (package sign signs it).
func packageBuild(args []string) (int, error) {
	var outDir, repo, tag, commit string
	pa, err := parsePkg("package build", args, func(fs *flag.FlagSet) {
		fs.StringVar(&outDir, "out", ".", "folder to write the .rkpkg into")
		fs.StringVar(&repo, "repo", "", "built.repo")
		fs.StringVar(&tag, "tag", "", "built.tag (default <name>-v<version>)")
		fs.StringVar(&commit, "commit", "", "built.commit")
	})
	if err != nil {
		return 0, err
	}
	if len(pa.pos) != 1 {
		return 0, usageError{"package build menerima satu folder unit"}
	}
	m, files, err := pkg.Build(pa.pos[0], pkg.Built{Repo: repo, Tag: tag, Commit: commit, At: time.Now()})
	if err != nil {
		return 1, err
	}
	if m.Built.Tag == "" {
		m.Built.Tag = m.Name + "-v" + m.Version
	}
	mb := m.Bytes()
	if _, err := pkg.ParseManifest(mb); err != nil {
		return 1, err
	}
	var buf bytes.Buffer
	if err := pkg.Pack(&buf, mb, nil, files); err != nil {
		return 1, err
	}
	fn := filepath.Join(outDir, m.Name+"-"+m.Version+".rkpkg")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return 1, err
	}
	if err := replaceFile(fn, buf.Bytes(), 0o644); err != nil {
		return 1, err
	}
	fmt.Fprintf(out(), "%s (%s %s %s, %d berkas, belum ditandatangani)\n", fn, m.Kind, m.Name, m.Version, len(m.Files))
	return 0, nil
}

// packageSign adds an ed25519 signature over the exact manifest bytes ("rangka-rkpkg-v1\0" || manifest.json) and
// rewrites the archive with the manifest and files unchanged. The private key comes from a file only (never argv or
// the environment), and a key file others can read is refused.
func packageSign(args []string) (int, error) {
	var keyFile, keyID string
	pa, err := parsePkg("package sign", args, func(fs *flag.FlagSet) {
		fs.StringVar(&keyFile, "key-file", "", "the ed25519 private key: PKCS#8 PEM, or base64 of the 32-byte seed or 64-byte key; mode 0600")
		fs.StringVar(&keyID, "key-id", "", "the key id the signature names (rk-2026-1)")
	})
	if err != nil {
		return 0, err
	}
	if len(pa.pos) != 1 || keyFile == "" || keyID == "" || strings.ContainsAny(keyID, " \t\r\n") {
		return 0, usageError{"pakai: package sign <berkas.rkpkg> --key-file <berkas> --key-id <id>"}
	}
	priv, err := readPrivateKey(keyFile)
	if err != nil {
		return 1, err
	}
	fn := pa.pos[0]
	archive, err := localArchive(fn)
	if err != nil {
		return 1, err
	}
	m, err := peekManifest(archive)
	if err != nil {
		return 1, err
	}
	p, err := pkg.Read(bytes.NewReader(archive), pkg.ReadOpts{Expect: pkg.Expect{Name: m.Name, Local: true}, AllowUnsigned: true})
	if err != nil {
		return 1, err
	}
	sig := pkg.Sign(pkg.PackagePrefix, p.ManifestBytes, keyID, priv)
	raw, _ := base64.StdEncoding.DecodeString(sig.Sig)
	pub := priv.Public().(ed25519.PublicKey)
	if !ed25519.Verify(pub, append([]byte(pkg.PackagePrefix), p.ManifestBytes...), raw) {
		return 1, errors.New("tanda tangan tidak terverifikasi dengan kunci publiknya sendiri")
	}
	sigs := []pkg.Signature{}
	for _, s := range p.Signatures {
		if s.KeyID != keyID {
			sigs = append(sigs, s)
		}
	}
	sigs = append(sigs, sig)
	var buf bytes.Buffer
	if err := pkg.Pack(&buf, p.ManifestBytes, sigs, p.Files); err != nil {
		return 1, err
	}
	if err := replaceFile(fn, buf.Bytes(), 0o644); err != nil {
		return 1, err
	}
	fmt.Fprintf(out(), "%s ditandatangani %s (sidik jari %s); %d tanda tangan\n", fn, keyID, pkg.Fingerprint(pub), len(sigs))
	return 0, nil
}

// readPrivateKey reads an ed25519 private key from a regular file that only its owner can read.
func readPrivateKey(fn string) (ed25519.PrivateKey, error) {
	li, err := os.Lstat(fn)
	if err != nil {
		return nil, err
	}
	if !li.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: kunci privat harus berkas biasa (bukan symlink atau folder)", fn)
	}
	if runtime.GOOS != "windows" && li.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s: kunci privat bisa dibaca orang lain (mode %04o); jalankan chmod 600 %s", fn, li.Mode().Perm(), fn)
	}
	f, err := os.Open(fn)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !os.SameFile(li, fi) {
		return nil, fmt.Errorf("%s: berkas kunci berubah saat dibuka", fn)
	}
	b, err := io.ReadAll(io.LimitReader(f, 16<<10))
	if err != nil {
		return nil, err
	}
	if blk, _ := pem.Decode(b); blk != nil {
		if blk.Type != "PRIVATE KEY" {
			return nil, fmt.Errorf("%s: PEM %q bukan PRIVATE KEY (PKCS#8)", fn, blk.Type)
		}
		k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", fn, err)
		}
		priv, ok := k.(ed25519.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("%s: kunci bukan ed25519", fn)
		}
		return priv, nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil {
		return nil, fmt.Errorf("%s: bukan PEM PKCS#8 atau base64: %w", fn, err)
	}
	switch len(raw) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(raw), nil
	case ed25519.PrivateKeySize:
		priv := ed25519.PrivateKey(raw)
		if !bytes.Equal(ed25519.NewKeyFromSeed(raw[:ed25519.SeedSize]), priv) {
			return nil, fmt.Errorf("%s: kunci ed25519 64 byte tidak konsisten", fn)
		}
		return priv, nil
	}
	return nil, fmt.Errorf("%s: kunci ed25519 harus 32 atau 64 byte (dapat %d)", fn, len(raw))
}

// replaceFile writes fn through a temp file beside it and a rename, so a failed write leaves the old file.
func replaceFile(fn string, b []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(fn), ".rkpkg-*")
	if err != nil {
		return err
	}
	_, werr := f.Write(b)
	cerr := f.Close()
	if err := errors.Join(werr, cerr, os.Chmod(f.Name(), mode)); err != nil {
		os.Remove(f.Name())
		return err
	}
	if err := os.Rename(f.Name(), fn); err != nil {
		os.Remove(f.Name())
		return err
	}
	return nil
}
