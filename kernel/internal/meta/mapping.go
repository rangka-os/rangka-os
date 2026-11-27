package meta

import (
	"path/filepath"
	"regexp"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// Connector field mappings (contract 0081): mappings/<name>.rk in a module, an app or the site. A mapping says which
// field of a connector's trigger event (or action output) goes into which field of a model, with value maps and an
// upsert key; a flow applies it with a map: step.

// Mapping is one mapping file.
type Mapping struct {
	Name, App       string // App is "" for a site mapping; Name is the file stem
	Label           Label
	Connector       string
	Trigger, Action string // exactly one is set in a valid file
	Target, Key     string
	Fields          map[string]any // target field -> CEL text, a literal, or a value map {from, values, default}
	Raw             map[string]any
	Doc             *rk.Doc
	File            string // the registry Docs key: <unit prefix>/mappings/<name>.rk or mappings/<name>.rk
	SourceIsTrigger bool
	SourceIsAction  bool
}

// ParseMapping reads a mapping from its parsed data (a file, or a draft the Console sends for a preview).
func ParseMapping(app, stem, file string, raw map[string]any, doc *rk.Doc) *Mapping {
	if raw == nil {
		raw = map[string]any{}
	}
	m := &Mapping{Name: stem, App: app, Label: label(raw["label"]), Target: str(raw, "target"), Key: str(raw, "key"),
		Fields: asMap(raw["fields"]), Raw: raw, Doc: doc, File: file}
	if src := asMap(raw["source"]); src != nil {
		m.Connector, m.Trigger, m.Action = str(src, "connector"), str(src, "trigger"), str(src, "action")
		m.SourceIsTrigger, m.SourceIsAction = m.Trigger != "", m.Trigger == "" && m.Action != ""
	}
	if m.Fields == nil {
		m.Fields = map[string]any{}
	}
	return m
}

// Source is "<connector>.<trigger or action>".
func (m *Mapping) Source() string {
	if m.SourceIsTrigger {
		return m.Connector + "." + m.Trigger
	}
	return m.Connector + "." + m.Action
}

// ValueMap is a value-map pair of a mapping.
type ValueMap struct {
	From    string
	Values  map[string]any
	Default any
	HasDef  bool
}

// AsValueMap returns the pair as a value map, or nil when it is an expression or a literal.
func AsValueMap(v any) *ValueMap {
	vm := asMap(v)
	if vm == nil {
		return nil
	}
	d, has := vm["default"]
	return &ValueMap{From: str(vm, "from"), Values: asMap(vm["values"]), Default: d, HasDef: has}
}

// loadMappings reads dir/mappings/*.rk of a unit (app set) or of the site (app "").
func (r *Registry) loadMappings(ld *loader, app, root, docPrefix string) {
	for _, e := range rk.ListDir(filepath.Join(root, "mappings")) {
		if d := ld.load(e.Path); d != nil {
			key := docPrefix + "mappings/" + e.Stem + ".rk"
			r.mappingFiles = append(r.mappingFiles, ParseMapping(app, e.Stem, key, asMap(d.Data), d))
			r.Docs[key] = d
		}
	}
}

// resolveMappings fills Mappings: a site mapping replaces a unit's of the same name; of two units the first keeps it
// (the second is duplicate_mapping).
func (r *Registry) resolveMappings() {
	r.Mappings = map[string]*Mapping{}
	for _, m := range r.mappingFiles {
		old := r.Mappings[m.Name]
		if old == nil || (m.App == "" && old.App != "") {
			r.Mappings[m.Name] = m
		}
	}
}

// Mapping returns a mapping of an installed unit or of the site whose target model is installed, or nil.
func (r *Registry) Mapping(name string) *Mapping {
	m := r.Mappings[name]
	if m == nil || (m.App != "" && !r.Installed[m.App]) || r.Model(m.Target) == nil {
		return nil
	}
	return m
}

// UnitMapping is the first module's or app's mapping file of that name, ignoring a site file that replaces it.
func (r *Registry) UnitMapping(name string) *Mapping {
	for _, m := range r.mappingFiles {
		if m.Name == name && m.App != "" {
			return m
		}
	}
	return nil
}

// MappingList returns the mappings Mapping returns, sorted by name.
func (r *Registry) MappingList() []*Mapping {
	var out []*Mapping
	for _, n := range sortedKeysM(r.Mappings) {
		if m := r.Mapping(n); m != nil {
			out = append(out, m)
		}
	}
	return out
}

// MappingSourceFields are the source's declared field names in file order: the trigger's emit: keys or the action's
// output: keys. ok is false when the connector, trigger or action is unknown or declares no fields (the raw payload).
func (r *Registry) MappingSourceFields(m *Mapping) ([]string, bool) {
	d := r.Connectors[m.Connector]
	if d == nil {
		return nil, false
	}
	return connectorSourceFields(d, m.Trigger, m.Action)
}

// connectorSourceFields reads the declared keys of a trigger's emit: or an action's output:, in file order.
func connectorSourceFields(d *rk.Doc, trigger, action string) ([]string, bool) {
	c := asMap(d.Data)
	list, key, name := "triggers", "emit", trigger
	if trigger == "" {
		list, key, name = "actions", "output", action
	}
	for i, x := range asList(c[list]) {
		if str(asMap(x), "name") != name {
			continue
		}
		decl, ok := asMap(x)[key].(map[string]any)
		if !ok {
			return nil, false
		}
		return docKeys(d, decl, list, i, key), true
	}
	return nil, false
}

// docKeys returns a map's keys in file order when the document keeps positions, else sorted.
func docKeys(d *rk.Doc, m map[string]any, path ...any) []string {
	if d != nil && d.Root != nil {
		if n := d.Root.Get(path...); n != nil && n.Kind == rk.MapNode && len(n.Keys) == len(m) {
			ks := make([]string, len(n.Keys))
			for i, k := range n.Keys {
				ks[i] = k.Value
			}
			return ks
		}
	}
	return sortedKeys(m)
}

// mappingSourceRef matches source.<field> in a mapping expression.
var mappingSourceRef = regexp.MustCompile(`\bsource\.([A-Za-z_][A-Za-z0-9_]*)`)

// MappingSourceRefs are the source fields an expression names (source.<f>), in order, without repeats.
func MappingSourceRefs(expr string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range mappingSourceRef.FindAllStringSubmatch(expr, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}
