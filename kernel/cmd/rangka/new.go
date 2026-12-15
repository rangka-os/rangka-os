package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
	"github.com/rangka-os/rangka-os/kernel/internal/scaffold"
)

const newUsage = `usage: rangka new module <name> [--title <text>] [--category <group>] [--requires a,b@^1.2]
       rangka new model  <name> [--module <m>] [--label <text>] [--submittable]
       rangka new flow   <name> (--on <model>.<event> | --schedule '<cron>' [--model <m>]) [--module <m>] [--label <text>]
       rangka new report <name> --model <m> [--type pivot|query] [--module <m>] [--label <text>]
  every form also takes --apps, --site, --modules, --connectors and --schemas (default: RANGKA_* or .env)
  module  modules/<name>/module.rk
  model   a module's models/<name>.rk with --module, else the site's company model models/x_<name>.rk (contract 0016)
  flow    flows/<name>.rk, on a model event (` + "created, updated, changed, submitted, cancelled, deleted, date" + `) or a cron
  report  reports/<name>.rk over one model: pivot (default) or query
Nothing is overwritten (exit 1). The new file is validated with the project; exit 1 when it has errors.
Contract 0149.`

func newFail(err error) int {
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "rangka new:", err)
	}
	fmt.Fprintln(os.Stderr, newUsage)
	return 2
}

// newOpts are the flags of `rangka new` (contract 0149).
type newOpts struct {
	c                                 common
	module, label, title, category    string
	requires, on, schedule, model, ty string
	submittable                       bool
}

func cmdNew(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		if len(args) == 0 {
			return newFail(nil)
		}
		fmt.Fprintln(out(), newUsage)
		return 0
	}
	kind := args[0]
	if !slices.Contains(scaffold.Kinds, kind) {
		return newFail(fmt.Errorf("unknown kind %q: module, model, flow or report", kind))
	}
	fs := flag.NewFlagSet("new "+kind, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var o newOpts
	fs.StringVar(&o.c.apps, "apps", envOr("RANGKA_APPS", "apps"), "")
	fs.StringVar(&o.c.site, "site", os.Getenv("RANGKA_SITE"), "")
	fs.StringVar(&o.c.modules, "modules", os.Getenv("RANGKA_MODULES"), "")
	fs.StringVar(&o.c.connectors, "connectors", os.Getenv("RANGKA_CONNECTORS"), "")
	fs.StringVar(&o.c.schemas, "schemas", "", "")
	fs.StringVar(&o.c.packages, "packages", "", "")
	fs.StringVar(&o.module, "module", "", "")
	fs.StringVar(&o.label, "label", "", "")
	fs.StringVar(&o.title, "title", "", "")
	fs.StringVar(&o.category, "category", "", "")
	fs.StringVar(&o.requires, "requires", "", "")
	fs.StringVar(&o.on, "on", "", "")
	fs.StringVar(&o.schedule, "schedule", "", "")
	fs.StringVar(&o.model, "model", "", "")
	fs.StringVar(&o.ty, "type", "", "")
	fs.BoolVar(&o.submittable, "submittable", false, "")
	if err := fs.Parse(sdkArgs(args[1:], "submittable")); err != nil {
		return newFail(err)
	}
	if fs.NArg() != 1 {
		return newFail(fmt.Errorf("%s needs one name", kind))
	}
	name := fs.Arg(0)
	// flags that belong to another kind are a mistake, not something to ignore
	allowed := map[string][]string{
		"module": {"title", "category", "requires"},
		"model":  {"module", "label", "submittable"},
		"flow":   {"module", "label", "on", "schedule", "model"},
		"report": {"module", "label", "model", "type"},
	}[kind]
	var bad []string
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "apps", "site", "modules", "connectors", "schemas", "packages":
			return
		}
		if !slices.Contains(allowed, f.Name) {
			bad = append(bad, "--"+f.Name)
		}
	})
	if len(bad) > 0 {
		return newFail(fmt.Errorf("new %s does not take %s", kind, strings.Join(bad, ", ")))
	}
	reg, err := o.load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "rangka new:", err)
		return 2
	}
	path, files, unit, err := o.plan(reg, kind, name)
	if err != nil {
		fmt.Fprintln(os.Stderr, "rangka new:", err)
		return 2
	}
	if kind == "module" {
		err = scaffold.WriteModule(path, files)
	} else {
		err = scaffold.WriteFile(path, files[""])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "rangka new:", err)
		if errors.Is(err, scaffold.ErrExists) {
			return 1
		}
		return 2
	}
	w := out()
	var written []string
	if kind == "module" {
		for _, p := range sortedFiles(files) {
			written = append(written, filepath.Join(path, filepath.FromSlash(p)))
		}
	} else {
		written = []string{path}
	}
	for _, p := range written {
		fmt.Fprintln(w, "wrote "+p)
	}
	return o.check(w, kind, name, unit, written)
}

// load reads the project's metadata as validate does, to find units and models; its errors do not stop a scaffold.
func (o *newOpts) load() (*meta.Registry, error) {
	set, err := loadSchemas(o.c.schemas)
	if err != nil {
		return nil, err
	}
	units, _, _ := pkg.SitePackages(o.c.site, o.c.packagesDir(), set, pkg.UnitsOpts{})
	reg, _ := meta.ValidateOpts(meta.Options{AppsDir: o.c.apps, SiteDir: o.c.site, ConnectorsDir: o.c.connectorsDir(), ModulesDir: o.c.modules, Packages: units}, nil, set)
	return reg, nil
}

// plan answers where the new file goes and its text (module: the folder and its files; else files[""]), and the unit
// it belongs to ("site" for the company module).
func (o *newOpts) plan(reg *meta.Registry, kind, name string) (string, map[string]string, string, error) {
	if kind == "module" {
		if err := scaffold.CheckName("module", name); err != nil {
			return "", nil, "", err
		}
		if a := reg.App[name]; a != nil {
			return "", nil, "", fmt.Errorf("%q is already a unit (%s); modules and apps share one namespace", name, a.File)
		}
		mo := scaffold.ModuleOptions{Title: o.title, Category: o.category, Versions: map[string]string{}}
		reqs := splitList(o.requires)
		sort.Strings(reqs)
		for _, r := range reqs {
			n, v, _ := strings.Cut(r, "@")
			if a := reg.App[n]; a == nil || a.Kind != meta.KindModule {
				return "", nil, "", fmt.Errorf("--requires: %q is not a module of this project", n)
			} else if v == "" {
				v = "^" + majorMinor(a.Version)
			}
			mo.Requires = append(mo.Requires, n)
			mo.Versions[n] = v
		}
		files, err := scaffold.Module(name, mo)
		if err != nil {
			return "", nil, "", err
		}
		dir := o.c.modules
		if dir == "" {
			dir = filepath.Join(filepath.Dir(filepath.Clean(o.c.apps)), "modules")
		}
		return filepath.Join(dir, name), files, name, nil
	}
	root, unit, err := o.unitDir(reg)
	if err != nil {
		return "", nil, "", err
	}
	var text string
	sub := kind + "s"
	switch kind {
	case "model":
		if err := scaffold.CheckName("model", name); err != nil {
			return "", nil, "", err
		}
		if prev := reg.Models[name]; prev != nil {
			return "", nil, "", fmt.Errorf("%q is already a model of %s; a model needs its own name", name, prev.App)
		}
		text, err = scaffold.Model(name, scaffold.ModelOptions{Label: o.label, Site: unit == meta.SiteUnit, Submittable: o.submittable})
	case "flow":
		fo := scaffold.FlowOptions{Label: o.label, On: o.on, Schedule: o.schedule}
		m := o.model
		if o.on != "" {
			if o.model != "" {
				return "", nil, "", fmt.Errorf("--model goes with --schedule; --on names the model already")
			}
			m, _, _ = strings.Cut(o.on, ".")
		}
		if m != "" {
			if fo.Model = reg.Models[m]; fo.Model == nil {
				return "", nil, "", fmt.Errorf("model %q not found in the project (apps, modules, site)", m)
			}
		}
		text, err = scaffold.Flow(name, fo)
	case "report":
		ro := scaffold.ReportOptions{Label: o.label, Type: o.ty}
		if o.model != "" {
			if ro.Model = reg.Models[o.model]; ro.Model == nil {
				return "", nil, "", fmt.Errorf("model %q not found in the project (apps, modules, site)", o.model)
			}
		}
		text, err = scaffold.Report(name, ro)
	}
	if err != nil {
		return "", nil, "", err
	}
	return filepath.Join(root, sub, name+".rk"), map[string]string{"": text}, unit, nil
}

// unitDir is the folder of --module (a module folder of this project, never an app or a cached package), else the
// site (the company module).
func (o *newOpts) unitDir(reg *meta.Registry) (string, string, error) {
	if o.module == "" {
		if o.c.site == "" {
			return "", "", fmt.Errorf("no site: pass --site <dir> (or set RANGKA_SITE) for a company file, or --module <m> for a module's")
		}
		return o.c.site, meta.SiteUnit, nil
	}
	a := reg.App[o.module]
	if a == nil {
		return "", "", fmt.Errorf("--module %q: no such module in %s (rangka new module %s makes one)", o.module, o.modulesDirShown(), o.module)
	}
	if a.Kind != meta.KindModule {
		return "", "", fmt.Errorf("--module %q is an app; an app defines no models, flows or reports of its own (contract 0001): put them in a module", o.module)
	}
	if a.Source != "" && a.Source != meta.SourceDirectory {
		return "", "", fmt.Errorf("--module %q is a package from the cache (%s): it is replaced as a whole on upgrade; add to the site or to a module folder of your own", o.module, a.Source)
	}
	return a.Dir, a.Name, nil
}

func (o *newOpts) modulesDirShown() string {
	if d := o.c.modulesDir(); d != "" {
		return d
	}
	return "the modules directory"
}

// check validates the project with the new files and prints what concerns them; exit 1 when they have errors.
func (o *newOpts) check(w io.Writer, kind, name, unit string, written []string) int {
	set, err := loadSchemas(o.c.schemas)
	if err != nil {
		fmt.Fprintln(os.Stderr, "rangka new:", err)
		return 2
	}
	units, _, _ := pkg.SitePackages(o.c.site, o.c.packagesDir(), set, pkg.UnitsOpts{})
	reg, rep := meta.ValidateOpts(meta.Options{AppsDir: o.c.apps, SiteDir: o.c.site, ConnectorsDir: o.c.connectorsDir(), ModulesDir: o.c.modules, Packages: units}, nil, set)
	mine := map[string]bool{}
	for _, p := range written {
		if abs, err := filepath.Abs(p); err == nil {
			mine[abs] = true
		}
	}
	root, _ := filepath.Abs(rep.Root)
	var errs, warns int
	for _, it := range rep.All() {
		p := it.File
		if !filepath.IsAbs(p) {
			p = filepath.Join(root, p)
		}
		if !mine[filepath.Clean(p)] {
			continue
		}
		lvl := "error"
		if it.Level == "error" {
			errs++
		} else {
			lvl = "warn "
			warns++
		}
		fmt.Fprintf(w, "%s:%s  %s  %s  %s  %s\n", it.File, it.Pos, lvl, it.Code, it.Where, it.Message)
	}
	fmt.Fprintf(w, "checked: %d error(s), %d warning(s) in the new file(s)\n", errs, warns)
	if unit != meta.SiteUnit && !reg.IsInstalled(unit) {
		fmt.Fprintf(w, "note: %s is not installed on the site yet, so only part of the checks ran: add %s: ^0.1 to modules: in config.rk and to the plan's modules: in features.rk (or to an app's modules:), then rangka validate\n", unit, unit)
	}
	switch kind {
	case "module":
		fmt.Fprintf(w, "next: rangka new model <name> --module %s\n", name)
	case "model":
		fmt.Fprintf(w, "next: show it in a menu (an app's menu: or the site layout's nav.side), then rangka migrate to create its table\n")
	case "flow":
		fmt.Fprintf(w, "next: edit the steps and labels, then rangka validate\n")
	case "report":
		fmt.Fprintf(w, "next: edit the rows, values or query, then rangka validate; it shows under Laporan for the roles that may read its models\n")
	}
	if errs > 0 {
		return 1
	}
	return 0
}

// majorMinor is "1.2" of a version "1.2.3" (the caret range a module requires a sibling at).
func majorMinor(v string) string {
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return "1.0"
	}
	return parts[0] + "." + parts[1]
}
