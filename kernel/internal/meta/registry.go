package meta

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// Registry is the loaded metadata of an installation: apps (models, dashboards, flows, roles) and a site.
type Registry struct {
	AppsDir, SiteDir string
	ModulesDir       string
	Apps             []*App // modules sorted by name, then apps and legacy units sorted by name
	App              map[string]*App
	Models           map[string]*Model
	Dashboards       map[string]*Dashboard
	BaseDashboards   map[string]*Dashboard // the apps' own dashboards, before a site dashboard replaces one in Dashboards
	Flows            map[string]*Flow
	Imports          map[string]*Import // by name; a site import replaces an app's of the same name
	Site             *Site
	Installed        map[string]bool // config.apps (else the plan's apps, else every app)
	Docs             map[string]*rk.Doc
	Roles            map[string]*rk.Doc           // by role name
	Connectors       map[string]*rk.Doc           // by connector name (directory)
	Overlays         map[string]*rk.Doc           // <site>/custom/<model>.rk by file stem
	AppOverlays      map[string]*rk.Doc           // <site>/custom/app.<app>.rk by app name: the company's menu words (0049)
	Prints           map[string]*Print            // print formats by name; a site format replaces an app's one
	Processes        map[string]*Process          // processes by name (contract 0014); a site process replaces a unit's one
	Screens          map[string]*Screen           // work screens by name (contract 0030); the first unit that ships a name keeps it
	Portals          map[string]*Portal           // portal pages by name (contract 0073); the first unit that ships a name keeps it
	Mappings         map[string]*Mapping          // connector field mappings by name (contract 0081); a site mapping replaces a unit's one
	Messages         map[string]*Message          // message files by name (contract 0116 §5); the first unit keeps a name, then the site
	MessageOverlays  map[string]*rk.Doc           // <site>/custom/message.<name>.rk by message name: the company's words (0116 §7)
	Reports          map[string]*ReportDef        // reports by name (contract 0120); a site report replaces a unit's one
	Orgs             map[string]*OrgDoc           // config.rk orgs: by org id
	Translations     map[string]map[string]string // language -> Indonesian text -> translation (contract 0125 §4)
	ConnectorsDir    string
	connectorFiles   map[string]string // connector name -> absolute path of the loaded file
	connectorShared  map[string]bool   // connector names found in the shared connectors directory
	connectorSite    map[string]bool   // connector names found in <site>/connectors (the site copy wins)
	connectorDup     map[string]bool   // names found in both places: duplicate_connector
	order            []string
	printFiles       []*Print     // every loaded print file, apps first (validation)
	processFiles     []*Process   // every loaded process file, units first (validation)
	screenFiles      []*Screen    // every loaded screen file, in unit order (validation)
	portalFiles      []*Portal    // every loaded portal page file, in unit order (validation)
	mappingFiles     []*Mapping   // every loaded mapping file, units first, then the site (validation)
	messageFiles     []*Message   // every loaded message file, units first, then the site (validation)
	reportFiles      []*ReportDef // every loaded report file, units first, then the site (validation)
	// Tests are the test files of every unit, then the site's (contract 0137): read by `rangka test` and the
	// validators, never by the running kernel.
	Tests            []*TestDef
	translationFiles []*Translation // every loaded translation file, units first, then the site (contract 0125 §4)
	patchFiles       []*Patch       // every loaded patch file of a module or an app (contract 0134 §1)
	scriptFiles      []*Script      // every loaded script manifest (contract 0108 §2)
	strayScripts     []string       // scripts/<name>.js files without a manifest beside them
}

// AppOrder returns installed app names in a stable order (dependencies first).
func (r *Registry) AppOrder() []string { return r.order }

// IsPackage reports whether unit was loaded from the package cache (contract 0004 §3), detached or not.
func (r *Registry) IsPackage(unit string) bool {
	a := r.App[unit]
	return a != nil && a.Source != "" && a.Source != SourceDirectory
}

// DetachedModels maps each model of a detached unit to its unit (contract 0004 §7). Empty without packages.
func (r *Registry) DetachedModels() map[string]string {
	out := map[string]string{}
	for _, a := range r.Apps {
		if a.Detached {
			for _, m := range a.Models {
				out[m] = a.Name
			}
		}
	}
	return out
}

// IsInstalled reports whether app is installed.
func (r *Registry) IsInstalled(app string) bool { return r.Installed[app] }

// Model returns an installed model.
func (r *Registry) Model(name string) *Model {
	m := r.Models[name]
	if m == nil || !r.Installed[m.App] {
		return nil
	}
	return m
}

// Dashboard returns a dashboard of an installed app.
func (r *Registry) Dashboard(name string) *Dashboard {
	d := r.Dashboards[name]
	if d == nil || !r.Installed[d.App] {
		return nil
	}
	return d
}

// ValuationModel returns the installed model that declares valuation: (contract 0141), the first by name when the
// validator's valuation_twice was ignored; nil when none does.
func (r *Registry) ValuationModel() *Model {
	for _, n := range sortedKeysM(r.Models) {
		if m := r.Model(n); m != nil && m.Valuation != nil {
			return m
		}
	}
	return nil
}

// InstalledModels returns installed models sorted by name.
func (r *Registry) InstalledModels() []*Model {
	var out []*Model
	for _, n := range sortedKeysM(r.Models) {
		if m := r.Model(n); m != nil {
			out = append(out, m)
		}
	}
	return out
}

func sortedKeysM[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// loader loads files and records syntax problems in the report in rangka_validate.py order.
type loader struct {
	rep   *Report
	extra bool
}

func (l *loader) load(path string) *rk.Doc {
	d, err := rk.Load(path)
	if err != nil {
		if l.rep != nil {
			if e, ok := err.(*rk.Error); ok {
				for _, x := range e.All {
					l.rep.addAt("error", path, x.Line, x.Col, "(syntax)", x.Code, x.Msg, l.extra)
				}
			} else {
				l.rep.addAt("error", path, 1, 1, "(syntax)", "io", err.Error(), l.extra)
			}
		}
		return nil
	}
	if l.rep != nil {
		l.rep.docs[path] = d
	}
	return d
}

// Load reads every app in appsDir and, when siteDir is set, the site. Problems that stop a file from
// loading are recorded in rep (which may be nil).
func Load(appsDir, siteDir string, rep *Report) *Registry {
	return LoadOpts(Options{AppsDir: appsDir, SiteDir: siteDir}, rep)
}

// Options name the metadata directories. ModulesDir defaults to the modules directory next to AppsDir
// when it exists (DefaultModulesDir).
type Options struct {
	AppsDir, SiteDir, ConnectorsDir, ModulesDir string
	// Packages are the units of rangka.lock, read from the package cache (pkg.Units, contract 0004 §3). A name that
	// is also a directory unit is package_shadowed and the package unit is loaded. Nil means no packages.
	Packages []PackageUnit
}

// DefaultModulesDir is <parent of appsDir>/modules when that directory exists, else "".
func DefaultModulesDir(appsDir string) string {
	d := filepath.Join(filepath.Dir(filepath.Clean(appsDir)), "modules")
	if st, err := os.Stat(d); err == nil && st.IsDir() {
		return d
	}
	return ""
}

func sortedDir(dir string) []string {
	ents, _ := os.ReadDir(dir)
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

// LoadOpts is Load with connectors and modules directories.
func LoadOpts(o Options, rep *Report) *Registry {
	appsDir, siteDir := o.AppsDir, o.SiteDir
	if o.ModulesDir == "" {
		o.ModulesDir = DefaultModulesDir(appsDir)
	}
	r := &Registry{AppsDir: appsDir, SiteDir: siteDir, ConnectorsDir: o.ConnectorsDir, ModulesDir: o.ModulesDir, App: map[string]*App{}, Models: map[string]*Model{},
		Dashboards: map[string]*Dashboard{}, BaseDashboards: map[string]*Dashboard{}, Flows: map[string]*Flow{}, Imports: map[string]*Import{}, Installed: map[string]bool{}, Docs: map[string]*rk.Doc{},
		Roles: map[string]*rk.Doc{}, Connectors: map[string]*rk.Doc{}, Overlays: map[string]*rk.Doc{}, AppOverlays: map[string]*rk.Doc{}, MessageOverlays: map[string]*rk.Doc{}, Prints: map[string]*Print{}, Processes: map[string]*Process{}, Screens: map[string]*Screen{}}
	ld := &loader{rep: rep}
	// modules first, then apps (rangka_validate.py order); a name in both is reported on the app. Package units
	// (contract 0004 §3) take their place by name among the modules or the apps; a directory unit of the same name
	// is package_shadowed and not loaded.
	type unit struct {
		name, dir, stem, prefix string
		pkg                     *PackageUnit
	}
	pkgs := map[string]*PackageUnit{}
	for i := range o.Packages {
		pkgs[o.Packages[i].Name] = &o.Packages[i]
	}
	var units []unit
	dirUnits := func(root, stem, prefix string) {
		var list []unit
		for _, n := range sortedDir(root) {
			dir := filepath.Join(root, n)
			if pkgs[n] != nil {
				if f := rk.Find(dir, stem); f != "" && rep != nil {
					rep.add("error", f, "(root)", "package_shadowed", fmt.Sprintf(`"%s" is in rangka.lock and also on disk (%s); remove the copy so the package is the only one (contract 0004 §3)`, n, rep.rel(dir)))
				}
				continue
			}
			list = append(list, unit{name: n, dir: dir, stem: stem, prefix: prefix + n})
		}
		for _, p := range o.Packages {
			if p.Kind == stem {
				pp := pkgs[p.Name]
				list = append(list, unit{name: p.Name, dir: p.Dir, stem: stem, prefix: prefix + p.Name, pkg: pp})
				if rep != nil {
					rep.prefix(p.Dir, prefix+p.Name)
				}
			}
		}
		sort.SliceStable(list, func(i, j int) bool { return list[i].name < list[j].name })
		units = append(units, list...)
	}
	dirUnits(o.ModulesDir, "module", "modules/") // no modules directory: package modules only
	dirUnits(appsDir, "app", "apps/")
	for _, u := range units {
		name, dir := u.name, u.dir
		ap := rk.Find(dir, u.stem)
		if ap == "" {
			if old := rk.Find(dir, "app"); u.stem == "module" && old != "" && rep != nil {
				rep.add("warn", old, "(root)", "module_manifest_name", fmt.Sprintf("modules/%s has app.rk, which is not read; rename to module.rk (contract 0001)", name))
			}
			continue
		}
		a := &App{Name: name, Dir: dir, Prefix: u.prefix, File: ap, Source: SourceDirectory}
		if p := u.pkg; p != nil {
			a.Source, a.Tree, a.Key, a.Detached, a.DataSteps = p.Source, p.Tree, p.Key, p.Detached, p.DataSteps
		}
		if d := ld.load(ap); d != nil {
			a.Doc, a.Raw = d, asMap(d.Data)
		}
		if a.Raw == nil {
			a.Raw = map[string]any{}
		}
		_, hasModules := a.Raw["modules"]
		switch {
		case u.stem == "module":
			a.Kind = KindModule
		case hasModules:
			a.Kind = KindApp
		default:
			a.Kind = KindLegacy
		}
		if prev := r.App[name]; prev != nil {
			if rep != nil {
				rep.add("error", ap, "name", "duplicate_unit", fmt.Sprintf(`"%s" is already a module (%s); modules and apps share one namespace`, name, rep.rel(prev.File)))
			}
			continue
		}
		if a.Doc != nil {
			r.Docs[u.prefix+"/"+u.stem+".rk"] = a.Doc
		}
		a.Version, a.Title = str(a.Raw, "version"), label(a.Raw["title"])
		a.Requires, a.Optional, a.Modules = asMap(a.Raw["requires"]), asMap(a.Raw["optional"]), asMap(a.Raw["modules"])
		a.Hooks, a.Dashboards = strList(a.Raw["hooks"]), strList(a.Raw["dashboards"])
		if a.Kind != KindApp { // an app defines no models (app_defines_model)
			for _, e := range rk.ListDir(filepath.Join(dir, "models")) {
				if d := ld.load(e.Path); d != nil {
					m := parseModel(name, d)
					m.Name = e.Stem // registry key is the file name; name_mismatch is reported by validate
					r.Models[e.Stem] = m
					a.Models = append(a.Models, e.Stem)
					r.Docs[u.prefix+"/models/"+e.Stem+".rk"] = d
				}
			}
		}
		for _, e := range rk.ListDir(filepath.Join(dir, "roles")) {
			a.Roles = append(a.Roles, e.Stem)
		}
		for _, e := range rk.ListDir(filepath.Join(dir, "dashboards")) {
			if d := ld.load(e.Path); d != nil {
				db := parseDashboard(name, d)
				db.Name = e.Stem
				r.Dashboards[e.Stem] = db
				r.BaseDashboards[e.Stem] = db
				r.Docs[u.prefix+"/dashboards/"+e.Stem+".rk"] = d
			}
		}
		r.Apps = append(r.Apps, a)
		r.App[name] = a
	}
	if siteDir != "" {
		r.loadSiteUnit(ld, siteDir)
	}
	// kernel extensions to the Python reference: flows, roles as documents, the site
	ld.extra = true
	for _, a := range r.Apps {
		for _, e := range rk.ListDir(filepath.Join(a.Dir, "flows")) {
			if d := ld.load(e.Path); d != nil {
				f := parseFlow(a.Name, d)
				f.Name = e.Stem
				r.Flows[e.Stem] = f
				a.Flows = append(a.Flows, e.Stem)
				r.Docs[a.DocKey("flows/"+e.Stem+".rk")] = d
			}
		}
		if a.Kind == KindSite { // the rest of the site is loaded by loadSite
			continue
		}
		for _, e := range rk.ListDir(filepath.Join(a.Dir, "imports")) {
			if d := ld.load(e.Path); d != nil {
				im := parseImport(d, a.Name)
				im.Name = e.Stem
				r.Imports[e.Stem] = im
				r.Docs[a.Prefix+"/imports/"+e.Stem+".rk"] = d
			}
		}
		for _, e := range rk.ListDir(filepath.Join(a.Dir, "roles")) {
			if d := ld.load(e.Path); d != nil {
				r.Docs[a.Prefix+"/roles/"+e.Stem+".rk"] = d
				r.Roles[e.Stem] = d
			}
		}
		r.loadPrints(ld, a.Name, a.Dir, a.Prefix+"/")
		r.loadProcesses(ld, a.Name, a.Dir, a.Prefix+"/")
		r.loadScreens(ld, a.Name, a.Dir, a.Prefix+"/")
		r.loadPortals(ld, a.Name, a.Dir, a.Prefix+"/")
		r.loadMappings(ld, a.Name, a.Dir, a.Prefix+"/")
		r.loadMessages(ld, a.Name, a.Dir, a.Prefix+"/")
		r.loadReports(ld, a.Name, a.Dir, a.Prefix+"/")
		r.loadTranslations(ld, a.Name, a.Dir, a.Prefix+"/")
		r.loadPatches(ld, a) // contract 0134 §1
		r.loadTests(ld, a.Name, a.Dir, a.Prefix+"/")
		r.loadScripts(ld, a.Name, a.Dir, a.Prefix+"/") // contract 0108 §2
	}
	if siteDir != "" {
		r.Site = loadSite(siteDir, ld, r)
	}
	r.loadOrgs()
	if o.ConnectorsDir != "" {
		ents, _ := os.ReadDir(o.ConnectorsDir)
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		sort.Strings(names)
		for _, n := range names {
			if p := rk.Find(filepath.Join(o.ConnectorsDir, n), "connector"); p != "" {
				if d := ld.load(p); d != nil {
					r.addConnector(n, p, d)
					r.connectorShared = markName(r.connectorShared, n)
				}
			}
		}
	}
	// Company connectors (contract 0033 §2): <site>/connectors/<x_name>/connector.rk, after the shared directory.
	if siteDir != "" {
		ents, _ := os.ReadDir(filepath.Join(siteDir, "connectors"))
		var names []string
		for _, e := range ents {
			// os.Stat follows a symlink to a directory, like Python's os.path.isdir
			if st, err := os.Stat(filepath.Join(siteDir, "connectors", e.Name())); err == nil && st.IsDir() {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, n := range names {
			if p := rk.Find(filepath.Join(siteDir, "connectors", n), "connector"); p != "" {
				if d := ld.load(p); d != nil {
					if r.Connectors[n] != nil && r.connectorShared[n] {
						r.connectorDup = markName(r.connectorDup, n)
					}
					r.addConnector(n, p, d)
					r.connectorSite = markName(r.connectorSite, n)
				}
			}
		}
	}
	r.resolveInstalled()
	r.resolvePrints()
	r.resolveProcesses()
	r.resolveMappings()
	r.resolveMessages()
	r.resolveReports()
	r.resolveTranslations()
	return r
}

func (r *Registry) addConnector(name, path string, d *rk.Doc) {
	if r.connectorFiles == nil {
		r.connectorFiles = map[string]string{}
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	r.Connectors[name] = d
	r.Docs["connectors/"+name+".rk"] = d
	r.connectorFiles[name] = abs
}

func markName(m map[string]bool, n string) map[string]bool {
	if m == nil {
		m = map[string]bool{}
	}
	m[n] = true
	return m
}

// ConnectorPath is the absolute path of the file a connector was loaded from, or "" when it is not loaded.
func (r *Registry) ConnectorPath(name string) string { return r.connectorFiles[name] }

// IsCompanyConnector reports whether a connector name belongs to the company (prefix x_), not the catalogue.
func IsCompanyConnector(name string) bool { return strings.HasPrefix(name, "x_") }

// loadSiteUnit adds the site company module (contract 0016): <site>/models/<m>.rk and <site>/flows/<f>.rk as the
// unit "site", when either folder holds a file. A model named like a unit's model is duplicate_model and not loaded.
func (r *Registry) loadSiteUnit(ld *loader, dir string) {
	models, flows := rk.ListDir(filepath.Join(dir, "models")), rk.ListDir(filepath.Join(dir, "flows"))
	if len(models) == 0 && len(flows) == 0 {
		return
	}
	if prev := r.App[SiteUnit]; prev != nil {
		if ld.rep != nil {
			first := append(models, flows...)[0].Path
			ld.rep.add("error", first, "(root)", "duplicate_unit", fmt.Sprintf(`"%s" is already a unit (%s); the site company module is named %s (contract 0016)`, SiteUnit, ld.rep.rel(prev.File), SiteUnit))
		}
		return
	}
	a := &App{Name: SiteUnit, Dir: dir, Kind: KindSite, Raw: map[string]any{}, Title: Label{"id": "Perusahaan", "en": "Company"}}
	for _, e := range models {
		d := ld.load(e.Path)
		if d == nil {
			continue
		}
		if prev := r.Models[e.Stem]; prev != nil {
			if ld.rep != nil {
				ld.rep.add("error", e.Path, "name", "duplicate_model", fmt.Sprintf(`"%s" is already a model of %s; a company model needs its own name (x_…), contract 0016`, e.Stem, prev.App))
			}
			continue
		}
		m := parseModel(SiteUnit, d)
		m.Name = e.Stem
		r.Models[e.Stem] = m
		a.Models = append(a.Models, e.Stem)
		r.Docs["models/"+e.Stem+".rk"] = d
	}
	r.Apps = append(r.Apps, a)
	r.App[SiteUnit] = a
}

func loadSite(dir string, ld *loader, r *Registry) *Site {
	s := &Site{Dir: dir, Name: filepath.Base(dir), Themes: map[string]*rk.Doc{}, Layouts: map[string]*rk.Doc{}, Docs: map[string]*rk.Doc{},
		Letterheads: map[string]*rk.Doc{}, Dashboards: map[string]*Dashboard{}}
	for _, stem := range []string{"system", "features", "config"} {
		p := rk.Find(dir, stem)
		if p == "" {
			continue
		}
		d := ld.load(p)
		if d == nil {
			continue
		}
		s.Docs[stem+".rk"] = d
		r.Docs[stem+".rk"] = d
		switch stem {
		case "system":
			s.System = asMap(d.Data)
		case "features":
			s.Features = asMap(d.Data)
		case "config":
			s.Config = asMap(d.Data)
		}
	}
	for _, sub := range []string{"themes", "layouts"} {
		for _, e := range rk.ListDir(filepath.Join(dir, sub)) {
			if d := ld.load(e.Path); d != nil {
				key := sub + "/" + e.Stem + ".rk"
				s.Docs[key] = d
				r.Docs[key] = d
				if sub == "themes" {
					s.Themes[e.Stem] = d
				} else {
					s.Layouts[e.Stem] = d
				}
			}
		}
	}
	for _, e := range rk.ListDir(filepath.Join(dir, "imports")) {
		if d := ld.load(e.Path); d != nil {
			im := parseImport(d, "")
			im.Name = e.Stem
			r.Imports[e.Stem] = im
			r.Docs["imports/"+e.Stem+".rk"] = d
		}
	}
	for _, e := range rk.ListDir(filepath.Join(dir, "custom")) {
		if d := ld.load(e.Path); d != nil {
			if app, ok := strings.CutPrefix(e.Stem, "app."); ok { // a model name has no dot (model.json#/$defs/name)
				r.AppOverlays[app] = d
			} else if msg, ok := MessageOverlayName(e.Stem); ok { // contract 0116 §7
				r.MessageOverlays[msg] = d
			} else {
				r.Overlays[e.Stem] = d
			}
			r.Docs["custom/"+e.Stem+".rk"] = d
		}
	}
	for _, e := range rk.ListDir(filepath.Join(dir, "dashboards")) {
		if d := ld.load(e.Path); d != nil {
			key := "dashboards/" + e.Stem + ".rk"
			s.Docs[key] = d
			r.Docs[key] = d
			app := ""
			if base := r.BaseDashboards[e.Stem]; base != nil {
				app = base.App
			}
			db := parseDashboard(app, d)
			db.Name = e.Stem
			s.Dashboards[e.Stem] = db
			if app != "" { // a site dashboard replaces the installed one of its name (contract 0015 §3)
				r.Dashboards[e.Stem] = db
			}
		}
	}
	r.loadPrints(ld, "", dir, "")
	r.loadProcesses(ld, "", dir, "")
	loadLetterheads(dir, ld, s, r)
	r.loadMappings(ld, "", dir, "")
	r.loadMessages(ld, "", dir, "")
	r.loadReports(ld, "", dir, "")
	r.loadPortals(ld, "", dir, "") // site forms (contract 0129 §1)
	r.loadTranslations(ld, "", dir, "")
	r.loadTests(ld, "", dir, "")
	r.loadScripts(ld, SiteUnit, dir, "") // contract 0108 §2: the site company module's scripts
	return s
}

// PlanApps returns the apps of the site's plan (following extends), or nil when the site names no plan.
func (r *Registry) PlanApps() []string {
	if r.Site == nil || r.Site.Config == nil {
		return nil
	}
	return r.planApps(str(r.Site.Config, "plan"))
}

func (r *Registry) planApps(plan string) []string {
	if r.Site == nil || r.Site.Features == nil || plan == "" {
		return nil
	}
	plans := map[string]map[string]any{}
	for _, p := range asList(r.Site.Features["plans"]) {
		pm := asMap(p)
		plans[str(pm, "name")] = pm
	}
	seen := map[string]bool{}
	var out []string
	for name, depth := plan, 0; name != "" && depth < 10; depth++ {
		pm := plans[name]
		if pm == nil {
			break
		}
		for _, a := range strList(pm["apps"]) {
			if !seen[a] {
				seen[a] = true
				out = append(out, a)
			}
		}
		name = str(pm, "extends")
	}
	return out
}

// Capabilities returns the capabilities of the site's plan (following extends).
func (r *Registry) Capabilities() map[string]bool {
	out := map[string]bool{}
	if r.Site == nil || r.Site.Features == nil {
		return out
	}
	plans := map[string]map[string]any{}
	for _, p := range asList(r.Site.Features["plans"]) {
		pm := asMap(p)
		plans[str(pm, "name")] = pm
	}
	for name, depth := str(r.Site.Config, "plan"), 0; name != "" && depth < 10; depth++ {
		pm := plans[name]
		if pm == nil {
			break
		}
		for _, c := range strList(pm["capabilities"]) {
			out[c] = true
		}
		name = str(pm, "extends")
	}
	return out
}

// resolveInstalled installs config.apps and config.modules (else the plan's apps, else every unit) plus,
// transitively, each app's modules and every unit's requires, dependencies first (contracts 0001, 0032). Apps come
// in config.apps order, then the modules config.modules names, by name.
func (r *Registry) resolveInstalled() {
	var cfg map[string]any
	var mods []string
	if r.Site != nil {
		cfg, mods = r.Site.Config, r.ConfigModules()
	}
	want := r.selected(cfg, mods)
	if r.App[SiteUnit] != nil && r.App[SiteUnit].Kind == KindSite {
		defer func() { // after every app: nothing depends on it (contract 0016)
			r.Installed[SiteUnit] = true
			r.order = append(r.order, SiteUnit)
		}()
	}
	var visit func(string, int)
	visit = func(name string, depth int) {
		a := r.App[name]
		if a == nil || a.Detached || r.Installed[name] || depth > 20 { // a detached unit is never installed (0004 §7)
			return
		}
		r.Installed[name] = true // before the dependencies, so a cycle ends
		for _, dep := range sortedKeys(a.Modules) {
			visit(dep, depth+1)
		}
		for _, dep := range sortedKeys(a.Requires) {
			visit(dep, depth+1)
		}
		r.order = append(r.order, name)
	}
	for _, n := range want {
		visit(n, 0)
	}
}

// Closure returns names plus, transitively, each app's modules and every unit's requires (units that exist),
// in rangka_validate.py closure() order.
func (r *Registry) Closure(names []string) []string {
	var out []string
	seen := map[string]bool{}
	todo := append([]string{}, names...)
	for len(todo) > 0 {
		n := todo[0]
		todo = todo[1:]
		a := r.App[n]
		if a == nil || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
		todo = append(append(todo, orderedKeys(a, "modules")...), orderedKeys(a, "requires")...)
	}
	return out
}

// SiteConfig returns a value from config.rk by dotted path ("ai.approvers").
func (r *Registry) SiteConfig(path string) any {
	if r.Site == nil {
		return nil
	}
	var cur any = r.Site.Config
	for _, p := range strings.Split(path, ".") {
		cur = asMap(cur)[p]
	}
	return cur
}

// SystemConfig returns a value from system.rk by dotted path ("auth.issuer").
func (r *Registry) SystemConfig(path string) any {
	if r.Site == nil {
		return nil
	}
	var cur any = r.Site.System
	for _, p := range strings.Split(path, ".") {
		cur = asMap(cur)[p]
	}
	return cur
}

// AsMap and helpers are exported for other packages reading raw metadata.
func AsMap(v any) map[string]any            { return asMap(v) }
func DeepCopy(v any) any                    { return deepCopy(v) }
func AsList(v any) []any                    { return asList(v) }
func Str(m map[string]any, k string) string { return str(m, k) }
func StrList(v any) []string                { return strList(v) }
func LabelOf(v any) Label                   { return label(v) }
