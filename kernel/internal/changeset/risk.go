package changeset

import (
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Layer returns the layer a change-set path belongs to (CONTRACTS "Layers").
func Layer(path string) int {
	switch {
	case path == "system.rk":
		return 2
	case strings.HasPrefix(path, "connectors/"):
		return 3
	case path == "features.rk" || path == "config.rk" || strings.HasPrefix(path, "custom/") || CompanyPath(path) || strings.HasPrefix(path, "mappings/") ||
		strings.HasPrefix(path, "messages/") ||
		strings.HasPrefix(path, "reports/") || // a site query report reads across models (contract 0120 §9)
		strings.HasPrefix(path, "portal/") || // a site form writes records of a model (contract 0129 §1)
		strings.HasPrefix(path, "scripts/"): // a site script runs as people and roles (contract 0108 §2)
		return 4
	case unitPath(path) || path == LockPath: // the lock says which unit versions load (contract 0004 §5)
		return 5
	}
	return 6 // themes, layouts, site processes
}

var riskRank = map[string]int{"low": 0, "medium": 1, "high": 2}

// Assessment explains the computed risk.
type Assessment struct {
	Layers  []int    `json:"layers"`
	Risk    string   `json:"risk"`
	Reasons []string `json:"reasons"`
}

func (a *Assessment) raise(level, why string) {
	if riskRank[level] > riskRank[a.Risk] {
		a.Risk = level
	}
	a.Reasons = append(a.Reasons, level+": "+why)
}

// sensitiveField is a money field (money: true; currency and money typed fields unless money: false) or a stock field (stock: true).
func sensitiveField(f map[string]any) bool { return meta.SensitiveField(f) }

// roleLimited is a field some roles may not write or see (read_only_for, hidden_for; contract 0027): the kernel drops
// it from those roles' saves, but a flow step writes it as the flow decides (0027 §6), so a company flow that writes
// it decides what those roles could not (audit tax-fields N1: a sales manager's own flow set the customer's VAT
// collector, which only finance may change).
func roleLimited(f map[string]any) bool {
	return !isEmpty(f["read_only_for"]) || !isEmpty(f["hidden_for"])
}

func layerOf(path string) int { return Layer(path) }

// CompanyPath reports whether a change-set path is a file of the site company module: models/<m>.rk or
// flows/<f>.rk in the site (layer 4, contract 0016).
func CompanyPath(p string) bool {
	return strings.HasPrefix(p, "models/") || strings.HasPrefix(p, "flows/")
}

// unitPath reports whether a change-set path is a file of a module or an app (layer 5, contract 0001).
func unitPath(p string) bool {
	return strings.HasPrefix(p, "apps/") || strings.HasPrefix(p, "modules/")
}

// unitKind is the kind of a module or app file: the folder after the unit's name (models, flows, screens,
// dashboards, roles), "" for app.rk / module.rk. Read from the path's third segment, so a unit named like a kind
// (modules/flows/models/x.rk) is not taken for one (audit changeset-set-once 2, 3).
func unitKind(p string) string {
	parts := strings.Split(p, "/")
	if len(parts) < 4 {
		return ""
	}
	return parts[2]
}

// Assess computes layers and risk (CONTRACTS v0.1 decisions 2 and 3). High: money/stock fields, system.rk,
// roles and permissions, config.tax (and config.ai and config.connector_auth, which decide approvals and connector
// secrets), deletions, existing fields of submittable models, and edits to existing app files (app files belong to
// app authors; organisations use custom/<model>.rk). Medium: features.rk, flows, new fields/rules/overlays, config.apps and other settings,
// connectors, new models. Low: themes, layouts, site processes, labels, dashboards, new work screens.
func Assess(ops []Op, before, after func(path string) (map[string]any, bool), model func(name string) map[string]any) *Assessment {
	return AssessWith(ops, before, after, Env{Model: model})
}

// Env is what Assess may look up besides the files: an installed model's own file, the units a config.rk
// would install (contract 0032 §3) and the unit a model belongs to ("" unknown, contract 0045 §2b). Any may be nil.
type Env struct {
	Model     func(name string) map[string]any
	Installed func(cfg map[string]any) map[string]bool
	ModuleOf  func(model string) string
	// Flows are the installed flows' files by name (the file's stem), for the money-touching rule of a company
	// connector (contract 0033 §4); flows in the change set replace or remove them by the same name. May be nil.
	Flows func() map[string]map[string]any
	// Connector returns a live connector's manifest by name (nil when unknown) and Used the connectors the site uses
	// now (a flow triggers or calls it, notify or config.connectors names it), for the unofficial-connector rule
	// (contract 0079 §1). Either may be nil.
	Connector func(name string) map[string]any
	Used      func() map[string]bool
	// Mapping is an installed connector field mapping's file by name (the site's when it replaces a unit's), and
	// UnitMapping the unit's own file of that name, without the site override (contract 0081 §4). Either may be nil.
	Mapping, UnitMapping func(name string) map[string]any
	// Message is an installed message file's data by name (contract 0116 §8), nil when unknown. May be nil.
	Message func(name string) map[string]any

	after func(path string) (map[string]any, bool) // the files after the change set, set by AssessWith
}

// coreDraftModules are the core modules a company flow may not fill with drafts without the owner (contract 0045 §2b).
var coreDraftModules = map[string]bool{"invoicing": true, "payments": true, "stock": true}

// AssessWith is Assess with an Env. With Installed set, a config.rk change to apps or modules is judged by the
// difference in installed units, not by which key changed.
func AssessWith(ops []Op, before, after func(path string) (map[string]any, bool), env Env) *Assessment {
	model := env.Model
	env.after = after
	a := &Assessment{Risk: "low"}
	layers := map[int]bool{}
	for _, op := range ops {
		p := op.Path
		layers[layerOf(p)] = true
		old, existed := before(p)
		nw, _ := after(p)
		if op.Op == "delete" {
			a.raise("high", "deletes "+p)
			continue
		}
		if name, ok := ScriptPath(p); ok { // contract 0108 §2: every script change is the owner's to review
			a.raise("high", "changes script "+name+" ("+p+"): code that runs inside the kernel as people and roles")
			continue
		}
		switch {
		case p == LockPath: // contract 0004 §5: every package operation is the owner's
			a.raise("high", "changes installed packages")
		case p == "system.rk":
			a.raise("high", "changes system capabilities (system.rk)")
		case strings.Contains(p, "/roles/"):
			a.raise("high", "changes roles ("+p+")")
		case isAppOverlay(p):
			// the company's words for an app's menu (0049): display only, like overlay labels
			if !reflect.DeepEqual(normalize(old["menu_labels"]), normalize(nw["menu_labels"])) || !existed {
				a.raise("low", "changes menu labels of "+p)
			}
		case isMessageOverlay(p): // the company's words for a message (contract 0116 §8)
			assessMessageOverlay(a, p, old, nw, env)
		case strings.HasPrefix(p, "custom/"):
			name := strings.TrimSuffix(strings.TrimPrefix(p, "custom/"), ".rk")
			var target map[string]any
			if model != nil {
				target = model(name)
			}
			assessOverlay(a, p, old, existed, nw, target)
			assessCopies(a, p, name, old, nw, env)
			assessOverrideCopies(a, p, name, old, nw, target, env) // contract 0126
		case strings.HasPrefix(p, "models/") && existed: // the company's own table: judged like an overlay
			assessModel(a, p, old, nw)
			assessCopies(a, p, strings.TrimSuffix(strings.TrimPrefix(p, "models/"), ".rk"), old, nw, env)
		case strings.HasPrefix(p, "connectors/x_"):
			assessCompanyConnector(a, p, existed, nw, ops, env)
		case strings.HasPrefix(p, "connectors/") && existed: // contract 0033 §2: an edit of any connector is high
			a.raise("high", "edits connector "+p)
		case strings.HasPrefix(p, "flows/"):
			a.raise("medium", "company automation "+p)
			assessCompanyFlow(a, p, nw, env)
		case unitPath(p) && existed:
			if unitKind(p) == "models" {
				assessModel(a, p, old, nw)
				assessCopies(a, p, strings.TrimSuffix(pathBase(p), ".rk"), old, nw, env)
			}
			what := "app"
			if strings.HasPrefix(p, "modules/") {
				what = "module"
			}
			a.raise("high", "edits "+what+" file "+p+" ("+what+" files belong to app authors; organisations change models through custom/<model>.rk)")
		case unitPath(p) || strings.HasPrefix(p, "models/"):
			kind := unitKind(p)
			if strings.HasPrefix(p, "models/") {
				kind = "models"
			}
			switch {
			case kind == "patches": // contract 0134 §5: runs once in every organisation, inside the migration
				a.raise("high", "new data patch "+p+" (changes the records of every organisation once)")
			case kind == "dashboards":
				a.raise("low", "new dashboard "+p)
			case kind == "reports": // contract 0120 §9
				assessReport(a, p, nil, nw)
			case kind == "mappings": // contract 0081 §4
				a.raise("medium", "new connector field mapping "+p)
				assessMapping(a, p, nw, env)
			case kind == "screens": // UI over the record API; offered only once an app binds it (contract 0030)
				a.raise("low", "new work screen "+p)
			case kind == "flows":
				// a new flow in an app or module runs like a company flow (unguarded writes): judged the same way
				a.raise("medium", "new flow "+p)
				assessCompanyFlow(a, p, nw, env)
			case kind == "models":
				newHooks(a, p, nil, nw)
				assessWorkflow(a, p, nil, nw)
				assessValuation(a, p, nil, nw)
				if strings.HasPrefix(p, "models/") && (nw["is_submittable"] == true || nw["append_only"] == true || nw["stock"] != nil) {
					a.raise("high", "new company model "+p+" is submittable, append-only or moves stock")
				}
				for _, f := range meta.AsList(nw["fields"]) {
					if sensitiveField(meta.AsMap(f)) {
						a.raise("high", "new model "+p+" with money/stock field "+meta.Str(meta.AsMap(f), "name"))
					}
				}
				a.raise("medium", "new model "+p)
				assessCopies(a, p, strings.TrimSuffix(pathBase(p), ".rk"), nil, nw, env) // company, app or module model (G4)
				if nw["permissions"] == nil {                                            // absent (or null): the engine grants everything (engine.perms)
					a.raise("medium", "new model "+p+" without permissions: every role has full access")
				}
			default:
				a.raise("medium", "new file "+p)
			}
		case strings.HasPrefix(p, "reports/"): // contract 0120 §9
			assessReport(a, p, old, nw)
		case strings.HasPrefix(p, "portal/"): // contract 0129 §1
			assessSitePortal(a, p, existed, nw)
		case strings.HasPrefix(p, "print/"): // contract 0135 §2
			assessSitePrint(a, p, old, nw)
		case strings.HasPrefix(p, "mappings/"): // contract 0081 §4: what vendor data writes into records, like a flow
			a.raise("medium", "connector field mapping "+p)
			assessMapping(a, p, nw, env)
		case strings.HasPrefix(p, "messages/"): // a company message (contract 0116 §8): text that leaves the kernel
			a.raise("medium", "company message "+p)
		case strings.HasPrefix(p, "dashboards/"):
			a.raise("low", "site dashboard ("+p+")")
		case strings.HasPrefix(p, "themes/") || strings.HasPrefix(p, "layouts/"):
			a.raise("low", "presentation ("+p+")")
		case strings.HasPrefix(p, "translations/"): // contract 0125 §4: words in another language, no data or rules
			a.raise("low", "translation ("+p+")")
		case strings.HasPrefix(p, "processes/"): // site process file (contract 0014): a view of the flow, no data or rules
			a.raise("low", "process ("+p+")")
		case p == "config.rk":
			sys, _ := before("system.rk") // the defaults the retentions fall back to (contract 0140 §5)
			assessConfig(a, old, nw, env.Installed, retentionDefaults(sys))
		case p == "features.rk":
			a.raise("medium", "changes plans (features.rk)")
		default:
			a.raise("medium", "changes "+p)
		}
	}
	unofficialUses(a, ops, before, env)
	for l := range layers {
		a.Layers = append(a.Layers, l)
	}
	sort.Ints(a.Layers)
	return a
}

func assessConfig(a *Assessment, old, nw map[string]any, installed func(map[string]any) map[string]bool, defs map[string]int) {
	assessRetention(a, old, nw, defs) // contracts 0101 §10, 0104 §7: a lower retention erases history or Sampah
	changed := changedKeys(old, nw)
	if len(changed) == 0 {
		a.raise("low", "config.rk unchanged")
	}
	composition := false
	for _, k := range changed {
		composition = composition || ((k == "apps" || k == "modules" || k == "plan") && installed != nil)
	}
	if composition {
		assessInstalledSet(a, old, nw, installed)
	}
	for _, k := range changed {
		if composition && (k == "apps" || k == "modules") {
			continue
		}
		if k == "orgs" {
			assessOrgs(a, old["orgs"], nw["orgs"])
			continue
		}
		a.raise(configKeyRisk(k), "changes config."+k)
	}
}

// unofficialUses rates high a change set after which the site uses an unofficial connector it did not use before
// (contract 0079 §1): config.connectors (the site's or an org's) names it, or a flow in the change set triggers on or
// calls it. A connector the site already uses (Env.Used) is no news. The manifest is the change set's own
// connectors/<name>.rk when it writes one, else the live one. Only the owner approves such a change set.
func unofficialUses(a *Assessment, ops []Op, before func(string) (map[string]any, bool), env Env) {
	added := map[string]bool{}
	for _, op := range ops {
		p := op.Path
		if op.Op == "delete" {
			continue
		}
		old, _ := before(p)
		nw, _ := env.after(p)
		var was, now map[string]bool
		switch {
		case p == "config.rk":
			was, now = configConnectors(old), configConnectors(nw)
		case strings.HasPrefix(p, "flows/") || unitPath(p) && unitKind(p) == "flows":
			was, now = setOf(flowConnectors(old)), setOf(flowConnectors(nw))
		default:
			continue
		}
		for n := range now {
			if !was[n] {
				added[n] = true
			}
		}
	}
	var used map[string]bool
	if env.Used != nil {
		used = env.Used()
	}
	names := make([]string, 0, len(added))
	for n := range added {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if used[n] {
			continue
		}
		m, ok := env.after("connectors/" + n + ".rk")
		if !ok && env.Connector != nil {
			m = env.Connector(n)
		}
		if m != nil && meta.ConnectorCertification(m).Tier == meta.TierUnofficial {
			a.raise("high", "installs unofficial connector "+n+" (the vendor may ban numbers or accounts)")
		}
	}
}

func setOf(names []string) map[string]bool {
	out := map[string]bool{}
	for _, n := range names {
		out[n] = true
	}
	return out
}

// configConnectors are the connectors a config.rk names: connectors:, and each org's config.connectors (contract 0010).
func configConnectors(cfg map[string]any) map[string]bool {
	out := map[string]bool{}
	for _, n := range meta.StrList(cfg["connectors"]) {
		out[n] = true
	}
	for _, o := range meta.AsMap(cfg["orgs"]) {
		for _, n := range meta.StrList(meta.AsMap(meta.AsMap(o)["config"])["connectors"]) {
			out[n] = true
		}
	}
	return out
}

// configKeyRisk is the risk of changing one config.rk key, of the site or of an org (orgs.<id>.config.<key>).
func configKeyRisk(k string) string {
	switch k {
	case "tax", "ai", "connector_auth": // connector_auth decides who sets connector secrets and replays jobs
		return "high"
	case "audit": // a lower audit.retention_days erases audit entries at the next hourly purge (rangka-os#418)
		return "high"
	case "theme", "layout", "locale":
		return "low"
	}
	return "medium"
}

// assessOrgs judges config.rk's orgs: map (contract 0010 §2) entry by entry (audit C3-1 F1). An org's config is
// merged over the site's (meta.OrgConfig), so the tax an org's documents use is orgs.<id>.config.tax: each key
// under an org's config is rated like the same key of the site. Adding or removing an org (a legal entity), or
// an entry or a config that is not a map, is high; its name and code are medium.
func assessOrgs(a *Assessment, old, nw any) {
	om, _ := old.(map[string]any)
	nm, _ := nw.(map[string]any)
	if (old != nil && om == nil) || (nw != nil && nm == nil) {
		a.raise("high", "replaces config.orgs with a value that is not a map")
		return
	}
	ids := map[string]bool{}
	for id := range om {
		ids[id] = true
	}
	for id := range nm {
		ids[id] = true
	}
	sorted := make([]string, 0, len(ids))
	for id := range ids {
		sorted = append(sorted, id)
	}
	sort.Strings(sorted)
	for _, id := range sorted {
		o, had := om[id]
		n, has := nm[id]
		switch {
		case !had:
			a.raise("high", "adds org "+id+" (a legal entity: its own tax and identity)")
			continue
		case !has:
			a.raise("high", "removes org "+id+" (a legal entity)")
			continue
		}
		oe, ok1 := o.(map[string]any)
		ne, ok2 := n.(map[string]any)
		if !ok1 || !ok2 {
			a.raise("high", "replaces orgs."+id+" with a value that is not a map")
			continue
		}
		for _, k := range changedKeys(oe, ne) {
			if k != "config" {
				a.raise("medium", "changes orgs."+id+"."+k)
				continue
			}
			oc, ok1 := oe["config"].(map[string]any)
			nc, ok2 := ne["config"].(map[string]any)
			if (oe["config"] != nil && !ok1) || (ne["config"] != nil && !ok2) {
				a.raise("high", "replaces orgs."+id+".config with a value that is not a map")
				continue
			}
			for _, ck := range changedKeys(oc, nc) {
				a.raise(configKeyRisk(ck), "changes orgs."+id+".config."+ck)
			}
		}
	}
}

// changedKeys lists the keys whose values differ between two maps, sorted.
func changedKeys(old, nw map[string]any) []string {
	var out []string
	for k := range old {
		if !reflect.DeepEqual(normalize(old[k]), normalize(nw[k])) {
			out = append(out, k)
		}
	}
	for k, v := range nw {
		if _, seen := old[k]; !seen && v != nil {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// assessInstalledSet judges config.apps / config.modules (and a plan change, which may change the fallback) by the
// units installed before and after (contract 0032 §3): adding is medium, a changed range is medium, removing is
// medium here and becomes high at preview when a removed model holds rows. A change that installs and removes
// nothing is low.
func assessInstalledSet(a *Assessment, old, nw map[string]any, installed func(map[string]any) map[string]bool) {
	if old == nil {
		old = map[string]any{}
	}
	if nw == nil {
		nw = map[string]any{}
	}
	before, after := installed(old), installed(nw)
	added, removed := setDiff(after, before), setDiff(before, after)
	if len(added) > 0 {
		a.raise("medium", "installs "+strings.Join(added, ", ")+" (with what they require)")
	}
	if len(removed) > 0 {
		a.raise("medium", "removes "+strings.Join(removed, ", ")+" (preview counts their rows; rows stay, tables are kept)")
	}
	om, nm := meta.AsMap(old["modules"]), meta.AsMap(nw["modules"])
	var ranges []string
	for k, v := range nm {
		if o, ok := om[k]; ok && !reflect.DeepEqual(o, v) {
			ranges = append(ranges, k)
		}
	}
	sort.Strings(ranges)
	for _, k := range ranges {
		a.raise("medium", fmt.Sprintf("changes the range of module %s (%v → %v)", k, om[k], nm[k]))
	}
	var kept []string
	for k := range om {
		if _, still := nm[k]; !still && after[k] {
			kept = append(kept, k)
		}
	}
	sort.Strings(kept)
	for _, k := range kept {
		a.raise("low", k+" leaves config.modules but stays installed (another unit requires it)")
	}
	if len(added) == 0 && len(removed) == 0 && len(ranges) == 0 {
		a.raise("low", "config.apps / config.modules: the installed units stay the same")
	}
}

// setDiff returns the names in a and not in b, sorted.
func setDiff(a, b map[string]bool) []string {
	var out []string
	for k := range a {
		if !b[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func fieldsByName(m map[string]any) (map[string]map[string]any, []string) {
	out := map[string]map[string]any{}
	var order []string
	for _, f := range meta.AsList(m["fields"]) {
		fm := meta.AsMap(f)
		if n, ok := fm["name"].(string); ok {
			out[n] = fm
			order = append(order, n)
		}
	}
	return out, order
}

// onlyLabels reports whether a and b differ only in label-like keys.
func onlyLabels(a, b map[string]any, extra ...string) bool {
	strip := func(m map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range m {
			skip := k == "label" || k == "help" || k == "description" || k == "icon"
			for _, e := range extra {
				skip = skip || k == e
			}
			if !skip {
				out[k] = v
			}
		}
		return out
	}
	return reflect.DeepEqual(normalize(strip(a)), normalize(strip(b)))
}

// assessFields compares field lists; submittable makes changes to existing fields high.
func assessFields(a *Assessment, p string, old, nw map[string]any, submittable bool) {
	of, _ := fieldsByName(old)
	nf, order := fieldsByName(nw)
	var removed []string
	for name := range of {
		if _, ok := nf[name]; !ok {
			removed = append(removed, name)
		}
	}
	sort.Strings(removed)
	for _, name := range removed {
		a.raise("high", fmt.Sprintf("removes field %s from %s (its data stays)", name, p))
	}
	for _, name := range order {
		f := nf[name]
		o, ok := of[name]
		if ok {
			removedOptions(a, p, name, o["options"], f["options"])
		}
		switch {
		case !ok && sensitiveField(f):
			a.raise("high", fmt.Sprintf("adds money/stock field %s to %s", name, p))
		case !ok:
			a.raise("medium", fmt.Sprintf("adds field %s to %s", name, p))
		case reflect.DeepEqual(normalize(o), normalize(f)):
		case !reflect.DeepEqual(normalize(o["read_only_for"]), normalize(f["read_only_for"])) ||
			!reflect.DeepEqual(normalize(o["hidden_for"]), normalize(f["hidden_for"])):
			// who may change or see the field is a permission (contract 0027), like the model's permissions
			a.raise("high", fmt.Sprintf("changes who may change or see field %s of %s (read_only_for/hidden_for)", name, p))
		case !reflect.DeepEqual(normalize(o["mask_for"]), normalize(f["mask_for"])) ||
			!reflect.DeepEqual(normalize(o["mask"]), normalize(f["mask"])):
			// who sees the field masked, and how much of it, is a permission too (contract 0143)
			a.raise("high", fmt.Sprintf("changes who sees field %s of %s masked, or how much of it (mask_for/mask)", name, p))
		case o["set_once"] == true && f["set_once"] != true:
			// a value written once (clock-in time, position, a signature) becomes editable: evidence could be rewritten
			a.raise("high", fmt.Sprintf("drops set_once from field %s of %s (a value meant to be written once becomes editable)", name, p))
		case onlyLabels(o, f):
			a.raise("low", fmt.Sprintf("relabels field %s of %s", name, p))
		case sensitiveField(o) || sensitiveField(f):
			a.raise("high", fmt.Sprintf("changes money/stock field %s of %s", name, p))
		case o["set_once"] == true:
			a.raise("high", fmt.Sprintf("changes set_once field %s of %s", name, p))
		case submittable:
			a.raise("high", fmt.Sprintf("changes field %s of a submittable model (%s)", name, p))
		default:
			a.raise("medium", fmt.Sprintf("changes field %s of %s", name, p))
		}
	}
	if !reflect.DeepEqual(normalize(old["rules"]), normalize(nw["rules"])) {
		a.raise("medium", "changes rules of "+p)
	}
}

func assessModel(a *Assessment, p string, old, nw map[string]any) {
	newHooks(a, p, old, nw)
	submittable, _ := old["is_submittable"].(bool)
	assessFields(a, p, old, nw, submittable)
	if !reflect.DeepEqual(normalize(old["permissions"]), normalize(nw["permissions"])) {
		a.raise("high", "changes permissions of "+p)
	}
	if ao, an := old["append_only"] == true, nw["append_only"] == true; ao != an {
		a.raise("high", "changes append_only of "+p+" (a ledger's rows become editable or stop being so, contract 0026)")
	}
	assessWorkflow(a, p, old, nw)
	assessSensitive(a, p, old, nw)
	assessValuation(a, p, old, nw)
}

// assessValuation raises high for adding, changing or dropping a model's valuation: (contract 0141): it decides the
// cost (cogs, cogs_total) every stock document is submitted with.
func assessValuation(a *Assessment, p string, old, nw map[string]any) {
	if !reflect.DeepEqual(normalize(old["valuation"]), normalize(nw["valuation"])) {
		a.raise("high", "changes valuation of "+p+" (the cost stock documents are submitted with, contract 0141)")
	}
}

// assessSensitive rates the sensitive key of a model or an overlay (contract 0123 §1): dropping it stops recording who
// reads the model's data (high, like a permission); adding it records more (low).
func assessSensitive(a *Assessment, p string, old, nw map[string]any) {
	switch o, n := old["sensitive"] == true, nw["sensitive"] == true; {
	case o && !n:
		a.raise("high", "stops recording reads of "+p+" (drops sensitive, contract 0123)")
	case !o && n:
		a.raise("low", "records reads of "+p+" in the audit log (sensitive, contract 0123)")
	}
}

// assessWorkflow raises high for any change to a model's workflow: (contract 0107 §8): like permissions, it decides who
// may change and submit documents. Labels too, and adding or removing one.
func assessWorkflow(a *Assessment, p string, old, nw map[string]any) {
	if !reflect.DeepEqual(normalize(old["workflow"]), normalize(nw["workflow"])) {
		a.raise("high", "changes workflow of "+p+" (who may change and submit documents, contract 0107)")
	}
}

// modelHooks are the kernel hooks a model file calls (on_submit, on_cancel, automations' do, actions' hook): named Go
// functions that run in the record's transaction and create or update other records (stock.post_moves posts stock,
// ledger.post_receivable money, crm.mark_won drafts an invoice), out of reach of the flow and field rules above.
func modelHooks(m map[string]any) map[string]bool {
	out := map[string]bool{}
	for _, k := range []string{"on_submit", "on_cancel"} {
		for _, h := range meta.AsList(m[k]) {
			if s, _ := h.(string); s != "" {
				out[s] = true
			}
		}
	}
	for _, k := range [][2]string{{"automations", "do"}, {"actions", "hook"}} {
		for _, it := range meta.AsList(m[k[0]]) {
			if s := meta.Str(meta.AsMap(it), k[1]); s != "" {
				out[s] = true
			}
		}
	}
	return out
}

// newHooks rates a model that starts calling a kernel hook high: whatever the model's own fields, the hook writes
// stock, money or core records (audit changeset-set-once, round 3: a new unit model with on_submit: [stock.post_moves]
// or automations crm.mark_won was medium).
func newHooks(a *Assessment, p string, old, nw map[string]any) {
	was, now := modelHooks(old), modelHooks(nw)
	var added []string
	for h := range now {
		if !was[h] {
			added = append(added, h)
		}
	}
	sort.Strings(added)
	for _, h := range added {
		a.raise("high", "model "+p+" calls kernel hook "+h+" (it writes records outside the change set's rules)")
	}
	// a model that calls a hook: what the hook posts and when it runs is in these keys (the stock: block it reads, a
	// trigger's when/if, cancelling's reversal), so changing any of them changes stock or money (audit
	// changeset-followups 1: doubling stock: qty or dropping on_cancel was low)
	if len(was) == 0 && len(now) == 0 {
		return
	}
	for _, k := range hookKeys {
		if !reflect.DeepEqual(normalize(old[k]), normalize(nw[k])) {
			a.raise("high", "changes "+k+" of "+p+", a model that calls a kernel hook")
		}
	}
}

// hookKeys are the model keys that decide what a model's kernel hooks write and when they run.
var hookKeys = []string{"stock", "is_submittable", "on_submit", "on_cancel", "automations", "actions"}

func assessOverlay(a *Assessment, p string, old map[string]any, existed bool, nw map[string]any, target map[string]any) {
	submittable, _ := target["is_submittable"].(bool)
	if !existed {
		old = map[string]any{}
		for _, k := range []string{"fields", "rules", "approvals", "options"} {
			if !isEmpty(nw[k]) {
				a.raise("medium", "new overlay "+p+" with "+k)
				break
			}
		}
	}
	assessFields(a, p, old, nw, submittable && existed)
	assessWorkflow(a, p, old, nw)
	assessSensitive(a, p, old, nw)
	// an overlay that names a set_once field of the model with set_once off: the loader keeps the model's own field
	// (applyOverlays skips names it has), so this is the intent to make evidence editable; rated high to be safe
	base, _ := fieldsByName(target)
	over, order := fieldsByName(nw)
	for _, name := range order {
		if bf, ok := base[name]; ok && bf["set_once"] == true {
			if v, set := over[name]["set_once"]; set && v != true {
				a.raise("high", fmt.Sprintf("overlay %s switches off set_once of field %s", p, name))
			}
		}
	}
	if !reflect.DeepEqual(normalize(old["approvals"]), normalize(nw["approvals"])) {
		a.raise("medium", "changes approvals of "+p)
	}
	if !reflect.DeepEqual(normalize(old["options"]), normalize(nw["options"])) {
		oo, no := meta.AsMap(old["options"]), meta.AsMap(nw["options"])
		var names []string
		for f := range oo {
			names = append(names, f)
		}
		sort.Strings(names)
		for _, f := range names {
			removedOptions(a, p, f, oo[f], no[f])
		}
		if submittable {
			a.raise("high", "changes select options of a submittable model ("+p+")")
		} else {
			a.raise("medium", "changes select options of "+p)
		}
	}
	if !reflect.DeepEqual(normalize(old["views"]), normalize(nw["views"])) {
		a.raise("low", "changes views of "+p)
	}
	// the company's words for the model and its fields (0049 §5): display only, like views; each change names the
	// field and its old and new word, so the change set's history reads what a total or a stock field is now called
	// (audit overlay label N3 a)
	relabels(a, p, old, nw, target)
	// the company's overrides of the app's field properties (contract 0126 §5)
	assessOverrides(a, p, old, nw, target, submittable)
}

// relabels raises low for each label an overlay changes: `relabels <model>: "old" -> "new"` for the model and
// `relabels <field> of <model>: "old" -> "new"` per field. The old word is the overlay's earlier one, else the app's.
func relabels(a *Assessment, p string, old, nw, target map[string]any) {
	model := strings.TrimSuffix(strings.TrimPrefix(p, "custom/"), ".rk")
	// a word is free text (it may come from Zafdoz); the reasons are joined with "; " in the change set's history note,
	// which the web splits into lines, so a ";" in a word could start a false reason line: it becomes ","
	// (audit overlay label followup A1)
	word := func(l any) string {
		s, _ := meta.AsMap(l)["id"].(string)
		return strings.ReplaceAll(s, ";", ",")
	}
	if !reflect.DeepEqual(normalize(old["label"]), normalize(nw["label"])) {
		was, now := word(old["label"]), word(nw["label"])
		if was == "" {
			was = word(target["label"])
		}
		if now == "" { // the overlay drops its word: the app's comes back
			now = word(target["label"])
		}
		a.raise("low", fmt.Sprintf("relabels %s: %q -> %q", model, was, now))
	}
	base, _ := fieldsByName(target)
	ol, nl := meta.AsMap(old["labels"]), meta.AsMap(nw["labels"])
	names := map[string]bool{}
	for k := range ol {
		names[k] = true
	}
	for k := range nl {
		names[k] = true
	}
	keys := make([]string, 0, len(names))
	for k := range names {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, f := range keys {
		if reflect.DeepEqual(normalize(ol[f]), normalize(nl[f])) {
			continue
		}
		was, now := word(ol[f]), word(nl[f])
		if was == "" {
			was = word(base[f]["label"])
		}
		if now == "" {
			now = word(base[f]["label"])
		}
		a.raise("low", fmt.Sprintf("relabels %s of %s: %q -> %q", f, model, was, now))
	}
}

func isEmpty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}

// optionValue is a select option's value: the option itself when it is text, else its value key.
func optionValue(o any) string {
	if v, ok := o.(string); ok {
		return v
	}
	return meta.Str(meta.AsMap(o), "value")
}

// removedOptions rates removing a select option high (contract 0045 §2b): rows may still hold the value.
func removedOptions(a *Assessment, p, field string, old, nw any) {
	kept := map[string]bool{}
	for _, o := range meta.AsList(nw) {
		kept[optionValue(o)] = true
	}
	for _, o := range meta.AsList(old) {
		if v := optionValue(o); v != "" && !kept[v] {
			a.raise("high", fmt.Sprintf("removes select option %s of %s (%s)", v, field, p))
		}
	}
}

// assessCompanyFlow rates a company flow (contract 0045 §2b): creating a draft in a core module, or writing a money or
// stock field of the created or updated record (or of its child-table rows), is high; so is an update whose record, or a write whose model, it
// cannot resolve. flow.json has no submit, cancel, amend or model-action step, and a call step's output reaches a
// record only through a set.
func assessCompanyFlow(a *Assessment, p string, flow map[string]any, env Env) {
	vars := map[string]map[string]bool{} // variable → every model it may hold
	if on, _ := flow["on"].(string); on != "" {
		// doc is the on: model only for a record event (flow.json: <model>.created|updated|submitted|cancelled); any
		// other event (a connector trigger, an unknown suffix) leaves it unbound, so update: doc rates high
		if m, ev, ok := strings.Cut(on, "."); ok && recordEvents[ev] && companyModelFields(env, m) != nil {
			vars["doc"] = map[string]bool{m: true}
			// the runtime's event carries the record's fields at its top level, plus event.record and event.before
			// (flows.go): reading event.npwp reads the record (audit copy-hidden G1)
			vars["event"] = map[string]bool{m: true}
		}
	}
	walkFlowSteps(a, p, meta.AsList(flow["steps"]), vars, env)
	if name := firstEmit(meta.AsList(flow["steps"])); name != "" {
		a.raise("high", "flow "+p+" emits webhook event "+name+": its values leave the kernel through the org's outbound webhooks (contract 0092 §11)")
	}
}

// firstEmit is the name of the first emit step in steps, nested ones included ("" when none).
func firstEmit(steps []any) string {
	for _, x := range steps {
		st := meta.AsMap(x)
		if n := meta.Str(st, "emit"); n != "" {
			return n
		}
		for _, k := range []string{"then", "else", "do", "on_fail"} {
			if n := firstEmit(meta.AsList(st[k])); n != "" {
				return n
			}
		}
	}
	return ""
}

// copyVars is a deep copy of a flow's variable bindings.
func copyVars(vars map[string]map[string]bool) map[string]map[string]bool {
	out := make(map[string]map[string]bool, len(vars))
	for k, ms := range vars {
		c := make(map[string]bool, len(ms))
		for m := range ms {
			c[m] = true
		}
		out[k] = c
	}
	return out
}

// recordEvents are the <model>.<event> suffixes flow.json names for a record's own event.
var recordEvents = map[string]bool{"created": true, "updated": true, "submitted": true, "cancelled": true, "transitioned": true}

// bind adds model to the models a variable may hold: a variable bound in both branches of an if, or bound twice,
// may hold either at runtime, so a write is judged against all of them.
func bind(vars map[string]map[string]bool, v, model string) {
	if v == "" {
		return
	}
	if vars[v] == nil {
		vars[v] = map[string]bool{}
	}
	vars[v][model] = true
}

func walkFlowSteps(a *Assessment, p string, steps []any, vars map[string]map[string]bool, env Env) {
	for _, s := range steps {
		st := meta.AsMap(s)
		as, _ := st["as"].(string)
		switch {
		case st["find"] != nil || st["find_all"] != nil:
			m, _ := st["find"].(string)
			if m == "" {
				m, _ = st["find_all"].(string)
			}
			bind(vars, as, m)
		case st["create"] != nil:
			m, _ := st["create"].(string)
			if env.ModuleOf != nil {
				if mod := env.ModuleOf(m); coreDraftModules[mod] {
					a.raise("high", "company automation "+p+" creates a draft in "+mod)
				}
			}
			flowWrites(a, p, m, st["set"], env, vars)
			bind(vars, as, m)
		case st["map"] != nil: // contract 0081: rated as the create: or update: it runs (any from: is flow-chosen data)
			name, _ := st["map"].(string)
			doc := mappingDoc(env, name)
			if doc == nil {
				a.raise("high", "company automation "+p+" applies mapping "+name+", which it cannot resolve")
				continue
			}
			mappingWrites(a, p, doc, env, vars)
			// from: is flow-chosen data and a source key may reach any mapped field: a hidden field it reads is copied
			// into fields the hiding roles may see (as a create: set: that reads it, audit copy-hidden)
			if from, ok := st["from"].(string); ok {
				for _, src := range hiddenReads(from, vars, "", env) {
					a.raise("high", fmt.Sprintf("company automation %s copies %s (hidden from some roles) through mapping %s", p, src.path, name))
				}
			}
			bind(vars, as, meta.Str(doc, "target"))
		case st["update"] != nil:
			v, _ := st["update"].(string)
			if len(vars[v]) == 0 {
				a.raise("high", "company automation "+p+" updates a record it cannot resolve")
				continue
			}
			for _, m := range sortedSet(vars[v]) {
				flowWrites(a, p, m, st["set"], env, vars)
			}
		case st["delete"] != nil: // contract 0117 §2: what it removes, and what its links cascade to, is the flow's choice
			v, _ := st["delete"].(string)
			a.raise("high", "company automation "+p+" deletes the record in "+v+" (and what its links cascade to)")
		case st["run_flow"] != nil: // contract 0117 §4
			name, _ := st["run_flow"].(string)
			a.raise("high", "company automation "+p+" runs flow "+name+", whose steps are not assessed with it")
			if as != "" {
				delete(vars, as) // what the other flow returns is unknown here: an update of it rates high
			}
		case st["set"] != nil: // contract 0117 §3: variables of the run
			set := meta.AsMap(st["set"])
			for _, v := range sortedKeysAny(set) {
				expr, _ := set[v].(string)
				if src := strings.TrimSpace(expr); len(vars[src]) > 0 {
					// another name for the same records: later steps that read it are judged as reading those
					vars[v] = copyVars(map[string]map[string]bool{"": vars[src]})[""]
					continue
				}
				// a value computed from a hidden field carries it to whatever a later step writes it into
				for _, src := range hiddenReads(expr, vars, "", env) {
					a.raise("high", fmt.Sprintf("company automation %s copies %s (hidden from some roles) into variable %s", p, src.path, v))
				}
				delete(vars, v) // not a record the assessment knows: an update of it rates high
			}
		case st["for_each"] != nil:
			// the runtime gives the loop variable back its earlier value once the loop ends (flows.go for_each), so the
			// binding before the loop is what a later step reads, whatever the body bound to that name (audit
			// flow-locked F5: a loop over an unknown source as v, v rebound to an item inside, then update: v)
			saved, had := vars[as]
			if had {
				saved = copyVars(map[string]map[string]bool{as: saved})[as]
			}
			// every pass starts with the loop variable set to the source's item (the runtime sets it per iteration):
			// a model the source holds, or unknown (audit flow-locked F6: v rebound to an item at the end of the body
			// is not what the next pass's update: v reads)
			src, _ := st["for_each"].(string)
			items := copyVars(map[string]map[string]bool{"": vars[strings.TrimSpace(src)]})[""]
			if len(items) == 0 { // a child table or an expression over a variable (audit copy-hidden G3: c.contact_persons)
				items = modelsOf(src, vars, env)
			}
			enter := func() {
				if as == "" {
					return
				}
				if len(items) > 0 {
					vars[as] = copyVars(map[string]map[string]bool{"": items})[""]
				} else {
					delete(vars, as)
				}
			}
			// the body runs once per item and a variable bound late in one pass is what an update reads in the next
			// (audit flow-locked F1: update: v before find customer as v): bind to a fixpoint first, then judge the
			// writes against every model a variable may hold
			body := meta.AsList(st["do"])
			for i := 0; i < 16; i++ {
				before := copyVars(vars)
				enter()
				walkFlowSteps(&Assessment{}, p, body, vars, env)
				after := copyVars(vars)
				delete(before, as)
				delete(after, as)
				if reflect.DeepEqual(before, after) {
					break
				}
			}
			enter()
			walkFlowSteps(a, p, body, vars, env)
			if as != "" {
				if had {
					vars[as] = saved
				} else {
					delete(vars, as)
				}
			}
		case st["if"] != nil:
			walkFlowSteps(a, p, meta.AsList(st["then"]), vars, env)
			walkFlowSteps(a, p, meta.AsList(st["else"]), vars, env)
		}
	}
}

// flowWrites raises high for each money or stock field of model that set names, and when model is unknown.
func flowWrites(a *Assessment, p, model string, set any, env Env, vars map[string]map[string]bool) {
	fields := companyModelFields(env, model)
	if fields == nil {
		a.raise("high", "company automation "+p+" writes to a model it cannot resolve")
		return
	}
	sm := meta.AsMap(set)
	names := make([]string, 0, len(sm))
	for f := range sm {
		names = append(names, f)
	}
	sort.Strings(names)
	for _, f := range names {
		fd, ok := fields[f]
		switch {
		case !ok:
		case sensitiveField(fd):
			a.raise("high", "company automation "+p+" writes money/stock field "+f)
		case fd["set_once"] == true:
			// the kernel lets a flow write a set_once field once; a company flow that writes it decides the evidence
			a.raise("high", "company automation "+p+" writes set_once field "+f)
		case roleLimited(fd):
			a.raise("high", "company automation "+p+" writes field "+f+", which some roles may not change or see (read_only_for/hidden_for)")
		case fd["type"] == "table":
			// a set value is a CEL expression and may fill the child table with whole rows (a list of maps, or another
			// record's rows), so any money or stock field of the child model counts as written
			childRowsWrites(a, p, f, meta.Str(fd, "of"), env, map[string]bool{})
		}
		if ok {
			if expr, isStr := sm[f].(string); isStr {
				for _, src := range hiddenReads(expr, vars, "", env) {
					if !coversHidden(fd, src.hidden) {
						a.raise("high", fmt.Sprintf("company automation %s copies %s (hidden from some roles) into field %s, which those roles see", p, src.path, f))
					}
				}
			}
		}
	}
}

// hiddenRef is a field an expression reads that some roles may not see (hidden_for), with the roles.
type hiddenRef struct {
	path   string
	hidden []string
}

// coversHidden reports whether field fd is hidden from every role in roles (a copy into it leaks nothing).
func coversHidden(fd map[string]any, roles []string) bool {
	in := map[string]bool{}
	for _, r := range meta.StrList(fd["hidden_for"]) {
		in[r] = true
	}
	for _, r := range roles {
		if !in[r] {
			return false
		}
	}
	return true
}

// assessCopies rates a company model's or overlay's computed and default values (audit flow-locked F2): a field whose
// compute or default reads a field hidden from some roles, while those roles may see the new field, is high.
func assessCopies(a *Assessment, p, model string, old, nw map[string]any, env Env) {
	if model == "" {
		return
	}
	of, _ := fieldsByName(old)
	nf, order := fieldsByName(nw)
	for _, name := range order {
		f := nf[name]
		if reflect.DeepEqual(normalize(of[name]), normalize(f)) {
			continue
		}
		for _, key := range []string{"compute", "default"} {
			expr, ok := f[key].(string)
			if !ok {
				continue
			}
			for _, src := range hiddenReadsIn(expr, nil, model, nf, env) {
				if src.path != name && !coversHidden(f, src.hidden) {
					a.raise("high", fmt.Sprintf("field %s of %s copies %s (hidden from some roles) through its %s", name, p, src.path, key))
				}
			}
		}
	}
}

// childRowsWrites raises high when the child model of table field f (or a table nested in it) has a money or stock
// field, or cannot be resolved.
func childRowsWrites(a *Assessment, p, f, child string, env Env, seen map[string]bool) {
	if seen[child] {
		return
	}
	seen[child] = true
	fields := companyModelFields(env, child)
	if fields == nil {
		a.raise("high", "company automation "+p+" writes rows of "+f+" whose model it cannot resolve")
		return
	}
	names := make([]string, 0, len(fields))
	for n := range fields {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		switch fd := fields[n]; {
		case sensitiveField(fd):
			a.raise("high", "company automation "+p+" writes rows of "+f+" with money/stock field "+n)
		case roleLimited(fd):
			a.raise("high", "company automation "+p+" writes rows of "+f+" with field "+n+", which some roles may not change or see")
		case fd["type"] == "table":
			childRowsWrites(a, p, f, meta.Str(fd, "of"), env, seen)
		}
	}
}

// companyModelFields is a model's fields after the change set: the installed model's own file (or the company model
// file models/<m>.rk) plus its overlay custom/<m>.rk. Nil when the model is unknown.
func companyModelFields(env Env, model string) map[string]map[string]any {
	if model == "" {
		return nil
	}
	// the loader's rule (applyOverlays): the model's own fields win, an overlay only adds names the model lacks.
	// The company model file after the change set replaces the installed one (audit changeset-set-once, note 1).
	var base map[string]any
	if env.Model != nil {
		base = env.Model(model)
	}
	var overlay map[string]any
	if env.after != nil {
		if doc, ok := env.after("models/" + model + ".rk"); ok && doc != nil {
			base = doc
		}
		if doc, ok := env.after("custom/" + model + ".rk"); ok {
			overlay = doc
		}
	}
	if base == nil && overlay == nil {
		return nil
	}
	out := map[string]map[string]any{}
	fs, _ := fieldsByName(base)
	for k, v := range fs {
		out[k] = v
	}
	ov, _ := fieldsByName(overlay)
	for k, v := range ov {
		if _, ok := out[k]; !ok {
			out[k] = v
		}
	}
	return out
}

// appOverlayPath reports whether p is a company app menu file custom/app.<app>.rk (contract 0049), and its app. A
// model overlay custom/<model>.rk never has a dot in its stem (model.json#/$defs/name), so custom/app.rk is the
// overlay of a model named app, not an app menu file.
func appOverlayPath(p string) (string, bool) {
	stem, ok := strings.CutPrefix(p, "custom/app.")
	if !ok {
		return "", false
	}
	name, ok := strings.CutSuffix(stem, ".rk")
	if !ok || name == "" || name[0] < 'a' || name[0] > 'z' {
		return "", false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return "", false
		}
	}
	return name, true
}

// isAppOverlay reports whether p is custom/app.<app>.rk (appOverlayPath).
func isAppOverlay(p string) bool {
	_, ok := appOverlayPath(p)
	return ok
}

// pathBase is the last segment of a change-set path.
func pathBase(p string) string { return p[strings.LastIndex(p, "/")+1:] }

// assessCompanyConnector rates a company connector (contract 0033 §2 table). A new connector with only GET actions, no
// triggers and no money is medium; any other method, any trigger, or money-touching (§4) is high, and so is an edit of
// an existing one. Money-touching is judged on the files after the change set, so a flow added in the same change set
// counts (contract 0033 §4).
func assessCompanyConnector(a *Assessment, p string, existed bool, c map[string]any, ops []Op, env Env) {
	if existed {
		a.raise("high", "edits company connector "+p)
		return
	}
	reason := ""
	switch {
	case len(meta.AsList(c["triggers"])) > 0:
		reason = "has triggers"
	case len(meta.WriteActions(c)) > 0:
		reason = "has write actions " + strings.Join(meta.WriteActions(c), ", ")
	case meta.MoneyTouchingOf(strings.TrimSuffix(pathBase(p), ".rk"), c, flowsAfter(ops, env), func(model string) bool { return sensitiveModel(env, model) },
		func(name string) string { return meta.Str(mappingDoc(env, name), "target") }):
		reason = "touches money or stock (contract 0033 §4)"
	}
	if reason != "" {
		a.raise("high", "new company connector "+p+" "+reason)
		return
	}
	a.raise("medium", "new company connector "+p+" (read-only)")
}

// flowsAfter are the flow files once the change set is applied: the installed ones (Env.Flows), with the change set's
// own created, replaced or deleted flows (company flows and flows of apps and modules) laid over them by name.
func flowsAfter(ops []Op, env Env) []map[string]any {
	byName := map[string]map[string]any{}
	if env.Flows != nil {
		for n, f := range env.Flows() {
			byName[n] = f
		}
	}
	for _, op := range ops {
		p := op.Path
		if !(strings.HasPrefix(p, "flows/") || unitPath(p) && unitKind(p) == "flows") {
			continue
		}
		name := strings.TrimSuffix(pathBase(p), ".rk")
		if f, ok := env.after(p); ok && op.Op != "delete" {
			byName[name] = f
		} else {
			delete(byName, name)
		}
	}
	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]map[string]any, 0, len(names))
	for _, n := range names {
		out = append(out, byName[n])
	}
	return out
}

// sensitiveModel reports whether model, as it is after the change set, has a money or stock field.
func sensitiveModel(env Env, model string) bool {
	for _, f := range companyModelFields(env, model) {
		if sensitiveField(f) {
			return true
		}
	}
	return false
}

// mappingDoc resolves a mapping by name after the change set: its site file mappings/<name>.rk, else the installed one.
func mappingDoc(env Env, name string) map[string]any {
	if name == "" {
		return nil
	}
	if env.after != nil {
		if doc, ok := env.after("mappings/" + name + ".rk"); ok && doc != nil {
			return doc
		}
	}
	if env.Mapping != nil {
		return env.Mapping(name)
	}
	return nil
}

// mappingWrites rates what a mapping writes exactly as the create: step it may run (contract 0081 §4, 0045 §2b): a
// draft in a core module, money, stock, set_once and role-limited fields of the target (company overlay fields
// included), and a target it cannot resolve, are high.
func mappingWrites(a *Assessment, p string, doc map[string]any, env Env, vars map[string]map[string]bool) {
	target := meta.Str(doc, "target")
	if env.ModuleOf != nil {
		if mod := env.ModuleOf(target); coreDraftModules[mod] {
			a.raise("high", "company automation "+p+" creates a draft in "+mod+" through a mapping")
		}
	}
	flowWrites(a, p, target, doc["fields"], env, vars)
}

// assessReport rates a report file (contract 0120 §9): a query report is high whether new or edited (SQL over the
// organisation's data, read-only and fenced by the view layer), and so is a pivot report that was one; a pivot report is
// low, like a dashboard.
func assessReport(a *Assessment, p string, old, nw map[string]any) {
	if meta.Str(nw, "type") == "query" || meta.Str(old, "type") == "query" {
		a.raise("high", "query report "+p+" reads records with SQL")
		return
	}
	a.raise("low", "pivot report "+p)
}

// assessSitePortal rates a site form (contract 0129 §1): new and shared only by the owner is low (nothing is public
// until an owner switches its address on, and it writes only the fields it lists under the model's rules); other
// share roles could open it without the owner, and an edit may change a form whose address is already printed:
// medium. A delete is high like every delete.
func assessSitePortal(a *Assessment, p string, existed bool, nw map[string]any) {
	if nw["type"] == "page" { // a web page writes nothing (contract 0158 §5): low, edited or new, unless others may publish it
		for _, r := range meta.AsList(nw["share"]) {
			if r != "owner" {
				a.raise("medium", "web page "+p+" that other roles may open to the public and post on")
				return
			}
		}
		a.raise("low", "web page "+p+" (closed until the owner opens it; writes no record)")
		return
	}
	if existed {
		a.raise("medium", "edits public form "+p+" (its address may already be open)")
		return
	}
	for _, r := range meta.AsList(nw["share"]) {
		if r != "owner" {
			a.raise("medium", "new public form "+p+" that other roles may open to the public")
			return
		}
	}
	a.raise("low", "new public form "+p+" (closed until the owner opens it)")
}

// assessSitePrint rates a site print format file (contract 0135 §2). A template or a format is low: the record, its
// links and its related lists are read as the person printing (contract 0008 §5), so a format only changes how data
// its reader may open looks. A format that loads other records (related added or changed) or makes a tax export file
// (output: xml, contract 0029) is medium. A delete is high like every delete.
func assessSitePrint(a *Assessment, p string, old, nw map[string]any) {
	if !strings.HasSuffix(p, ".rk") {
		a.raise("low", "print template "+p)
		return
	}
	switch {
	case nw["output"] == "xml":
		a.raise("medium", "XML export format "+p+" (a file for the tax office)")
	case !reflect.DeepEqual(normalize(old["related"]), normalize(nw["related"])):
		a.raise("medium", "print format "+p+" loads other records (related)")
	default:
		a.raise("low", "print format "+p)
	}
}

// assessMapping rates a mapping file (contract 0081 §4): as the create: it runs, and high when a site file replaces a
// unit's mapping with another target (the unit's flows that update the mapped record would write elsewhere).
func assessMapping(a *Assessment, p string, nw map[string]any, env Env) {
	mappingWrites(a, p, nw, env, map[string]map[string]bool{})
	if !strings.HasPrefix(p, "mappings/") || env.UnitMapping == nil {
		return
	}
	if base := env.UnitMapping(strings.TrimSuffix(strings.TrimPrefix(p, "mappings/"), ".rk")); base != nil && meta.Str(base, "target") != meta.Str(nw, "target") {
		a.raise("high", "mapping "+p+" replaces a module mapping and changes its target from "+meta.Str(base, "target")+" to "+meta.Str(nw, "target"))
	}
}
