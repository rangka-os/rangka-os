package meta

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// Sandboxed scripts (contract 0108 §2): scripts/<name>.rk (the manifest) and scripts/<name>.js (the code) in a
// module, an app or the site's company module. The engine runs them (kernel/internal/engine/scripts.go) in the
// JavaScript runtime of kernel/internal/jsrt.

// Script events (the manifest's on:).
const (
	ScriptBeforeSave  = "before_save"
	ScriptValidate    = "validate"
	ScriptAfterSave   = "after_save"
	ScriptAfterSubmit = "after_submit"
	ScriptAfterCancel = "after_cancel"
	ScriptAPI         = "api"
	ScriptSchedule    = "schedule"
	// Form events (contract 0108, as built for #365): they run in the web app's form only, never on the server.
	ScriptFormLoad   = "form_load"   // the form opened
	ScriptFormChange = "form_change" // the person changed a field (fields: narrows which)
	ScriptFormButton = "form_button" // the person pressed the script's button (button:)
)

// ScriptEvents lists every on: in the order of contract 0108 §2, the form events last.
var ScriptEvents = []string{ScriptBeforeSave, ScriptValidate, ScriptAfterSave, ScriptAfterSubmit, ScriptAfterCancel, ScriptAPI, ScriptSchedule,
	ScriptFormLoad, ScriptFormChange, ScriptFormButton}

// ScriptFormEvents are the on: values that run in the form only.
var ScriptFormEvents = []string{ScriptFormLoad, ScriptFormChange, ScriptFormButton}

// ScriptMaxSource is the most bytes a script's .js may have (contract 0108 §5).
const ScriptMaxSource = 256 << 10

// ScriptLimit is one row of contract 0108 §5.
type ScriptLimit struct {
	CPUMs, MemoryMB, Calls, Rows int
}

// ScriptKernelLimits are the kernel limits of each kind (contract 0108 §5). A manifest may lower CPU and memory,
// never raise them.
var ScriptKernelLimits = map[string]ScriptLimit{
	ScriptBeforeSave:  {200, 16, 50, 2000},
	ScriptValidate:    {200, 16, 50, 2000},
	ScriptAfterSave:   {1000, 32, 200, 10000},
	ScriptAfterSubmit: {1000, 32, 200, 10000},
	ScriptAfterCancel: {1000, 32, 200, 10000},
	ScriptAPI:         {2000, 32, 200, 10000},
	ScriptSchedule:    {10000, 64, 1000, 50000},
	ScriptFormLoad:    {100, 16, 20, 1000},
	ScriptFormChange:  {100, 16, 20, 1000},
	ScriptFormButton:  {100, 16, 20, 1000},
}

// ScriptFormLimit is the form's limit per event (contract 0108 §5): a form event's own limit, and what a runs:
// [form, server] script gets in the form (FormLimit).
var ScriptFormLimit = ScriptLimit{100, 16, 20, 1000}

// ScriptCalls are the rk.* calls a server script may make; ScriptSharedCalls the ones a runs: [form, server]
// script may make (contract 0108 §3); ScriptFormCalls the form.* calls of the form realm.
var (
	ScriptCalls       = []string{"get", "find", "create", "update", "transition", "notify", "connector", "now", "user", "org", "tz", "log"}
	ScriptSharedCalls = []string{"get", "find", "now", "user", "org", "tz", "log"}
	ScriptFormCalls   = []string{"set", "hide", "require", "readonly", "options", "message"}
)

// ScriptRoleRefused are the roles a run_as role may not be or inherit (contract 0108 §2): owner and head-office
// standing, which carry the members and secrets rights.
var ScriptRoleRefused = []string{"owner", "head_office"}

// ScriptButton is a form_button script's button: its label, and the api script or the model action it calls
// with the handler's answer (at most one of them).
type ScriptButton struct {
	Label  Label  `json:"label"`
	Icon   string `json:"icon,omitempty"`
	Call   string `json:"call,omitempty"`
	Action string `json:"action,omitempty"`
}

// Script is one script of a unit.
type Script struct {
	Unit, Name string
	Model, On  string
	Runs       []string // [server] when absent; [form] for a form event
	Fields     []string // form_change: the fields whose change runs it; empty = every field
	Button     *ScriptButton
	Async      bool
	RunAs      string
	Schedule   string
	CPUMs      int // 0 = the kernel limit
	MemoryMB   int // 0 = the kernel limit
	Label      Label
	Key        string // the registry docs key: <unit prefix>/scripts/<name>.rk
	JSKey      string // <unit prefix>/scripts/<name>.js
	Path       string // the manifest's file
	JSPath     string // the code's file
	Source     string // the code; "" when HasSource is false
	HasSource  bool
	Version    string // sha256 (hex) of both files: the manifest, a NUL, the code (contract 0108 §2)
	Extends    string // <model>.<event> of a script that extends another unit's model (contract 0156); Model and On hold its parts
	Doc        *rk.Doc
	Raw        map[string]any
}

// IsEvent reports whether the script runs on a record event (a form event included).
func (s *Script) IsEvent() bool { return s.On != ScriptAPI && s.On != ScriptSchedule }

// IsForm reports a form event (form_load, form_change, form_button): it runs in the form only.
func (s *Script) IsForm() bool { return contains(ScriptFormEvents, s.On) }

// RunsInForm reports whether the web app's form runs the script: a form event, or a validate or before_save
// script whose runs: names form.
func (s *Script) RunsInForm() bool {
	return s.IsForm() || (s.On == ScriptValidate || s.On == ScriptBeforeSave) && contains(s.Runs, "form")
}

// IsAfter reports an after_save, after_submit or after_cancel script.
func (s *Script) IsAfter() bool { return strings.HasPrefix(s.On, "after_") }

// RunsOnServer reports whether the server runs the script (runs: absent or naming server).
func (s *Script) RunsOnServer() bool { return contains(s.Runs, "server") }

// Shared reports a script that also runs in the form (runs names form): on the server it may make only the shared
// calls.
func (s *Script) Shared() bool { return contains(s.Runs, "form") }

// FormLimit is the script's limit in the form, per event: the form's (contract 0108 §5), lowered by the manifest.
func (s *Script) FormLimit() ScriptLimit {
	l := ScriptFormLimit
	if s.CPUMs > 0 && s.CPUMs < l.CPUMs {
		l.CPUMs = s.CPUMs
	}
	if s.MemoryMB > 0 && s.MemoryMB < l.MemoryMB {
		l.MemoryMB = s.MemoryMB
	}
	return l
}

// Limit is the script's limit: the kernel's for its kind, lowered by the manifest.
func (s *Script) Limit() ScriptLimit {
	l := ScriptKernelLimits[s.On]
	if s.CPUMs > 0 && s.CPUMs < l.CPUMs {
		l.CPUMs = s.CPUMs
	}
	if s.MemoryMB > 0 && s.MemoryMB < l.MemoryMB {
		l.MemoryMB = s.MemoryMB
	}
	return l
}

func parseScript(unit, stem, key, jsKey, path string, doc *rk.Doc) *Script {
	raw := asMap(doc.Data)
	if raw == nil {
		raw = map[string]any{}
	}
	s := &Script{Unit: unit, Name: stem, Model: str(raw, "model"), On: str(raw, "on"), RunAs: str(raw, "run_as"),
		Schedule: str(raw, "schedule"), Label: label(raw["label"]), Key: key, JSKey: jsKey, Path: path, Doc: doc, Raw: raw,
		JSPath: strings.TrimSuffix(path, filepath.Ext(path)) + ".js"}
	if m, e := extendsOf(raw, ExtendScriptEvents, "model", "on"); m != "" { // contract 0156
		s.Extends, s.Model, s.On = m+"."+e, m, e
	}
	s.Async, _ = raw["async"].(bool)
	for _, r := range asList(raw["runs"]) {
		if x, ok := r.(string); ok {
			s.Runs = append(s.Runs, x)
		}
	}
	if raw["runs"] == nil {
		s.Runs = []string{"server"}
		if s.IsForm() {
			s.Runs = []string{"form"}
		}
	}
	for _, f := range asList(raw["fields"]) {
		if x, ok := f.(string); ok {
			s.Fields = append(s.Fields, x)
		}
	}
	if bm := asMap(raw["button"]); bm != nil {
		s.Button = &ScriptButton{Label: label(bm["label"]), Icon: str(bm, "icon"), Call: str(bm, "call"), Action: str(bm, "action")}
	}
	if lm := asMap(raw["limits"]); lm != nil {
		s.CPUMs, s.MemoryMB = intOf(lm["cpu_ms"]), intOf(lm["memory_mb"])
	}
	manifest, _ := os.ReadFile(path)
	if b, err := os.ReadFile(s.JSPath); err == nil {
		s.Source, s.HasSource = string(b), true
	}
	h := sha256.New()
	h.Write(manifest)
	h.Write([]byte{0})
	h.Write([]byte(s.Source))
	s.Version = hex.EncodeToString(h.Sum(nil))
	return s
}

func intOf(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		if x == float64(int(x)) {
			return int(x)
		}
	}
	return 0
}

// loadScripts reads dir/scripts/*.rk of a unit (prefix is its docs key prefix, "" for the site) and notes the
// .js files that have no manifest.
func (r *Registry) loadScripts(ld *loader, unit, dir, prefix string) {
	sdir := filepath.Join(dir, "scripts")
	stems := map[string]bool{}
	for _, e := range rk.ListDir(sdir) {
		stems[e.Stem] = true
		if d := ld.load(e.Path); d != nil {
			key := prefix + "scripts/" + e.Stem + ".rk"
			r.scriptFiles = append(r.scriptFiles, parseScript(unit, e.Stem, key, prefix+"scripts/"+e.Stem+".js", e.Path, d))
			r.Docs[key] = d
		}
	}
	ents, _ := os.ReadDir(sdir)
	var names []string
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".js") && !stems[strings.TrimSuffix(e.Name(), ".js")] {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, n := range names {
		r.strayScripts = append(r.strayScripts, filepath.Join(sdir, n))
	}
}

// ScriptFiles lists every loaded script manifest, installed or not, in load order.
func (r *Registry) ScriptFiles() []*Script { return r.scriptFiles }

// Scripts lists the scripts the kernel runs: those of installed units (the site's always) whose manifest names
// its own file, with a known on:, and not shadowed by an earlier script of the same name. The validator reports
// the others.
func (r *Registry) Scripts() []*Script {
	var out []*Script
	seen := map[string]bool{}
	for _, s := range r.scriptFiles {
		if s.Unit != SiteUnit && !r.IsInstalled(s.Unit) {
			continue
		}
		if got, _ := s.Raw["script"].(string); got != s.Name || !contains(ScriptEvents, s.On) || seen[s.Name] {
			continue
		}
		seen[s.Name] = true
		out = append(out, s)
	}
	return out
}

// Script returns a running script by name, or nil.
func (r *Registry) Script(name string) *Script {
	for _, s := range r.Scripts() {
		if s.Name == name {
			return s
		}
	}
	return nil
}

// FormScripts lists the scripts a model's form runs (RunsInForm), by name.
func (r *Registry) FormScripts(model string) []*Script {
	var out []*Script
	for _, s := range r.Scripts() {
		if s.Model == model && s.RunsInForm() && s.Extends == "" {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	for _, on := range []string{ScriptBeforeSave, ScriptValidate} { // contract 0156: extensions after, in declared order
		for _, s := range r.extensionScripts(model, on) {
			if s.RunsInForm() {
				out = append(out, s)
			}
		}
	}
	return out
}

// ScriptsOn lists the running scripts of a model and event, by name.
func (r *Registry) ScriptsOn(model, on string) []*Script {
	var out []*Script
	for _, s := range r.Scripts() {
		if s.Model == model && s.On == on && s.Extends == "" {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return append(out, r.extensionScripts(model, on)...) // contract 0156: extensions after, in declared order
}

// ScriptCallRoles lists the roles system.rk grants call on an api script (scripts.grants, contract 0108 §3).
func (r *Registry) ScriptCallRoles(name string) []string {
	var out []string
	for _, g := range asList(asMap(r.SystemConfig("scripts"))["grants"]) {
		gm := asMap(g)
		role := str(gm, "role")
		for _, c := range asList(gm["call"]) {
			if c == name && role != "" && !contains(out, role) {
				out = append(out, role)
			}
		}
	}
	sort.Strings(out)
	return out
}

// RoleInherits reports whether role is target or inherits it, through the roles' inherits: lists.
func (r *Registry) RoleInherits(role, target string) bool {
	seen := map[string]bool{}
	var walk func(n string) bool
	walk = func(n string) bool {
		if n == target {
			return true
		}
		if seen[n] {
			return false
		}
		seen[n] = true
		d := r.Roles[n]
		if d == nil {
			return false
		}
		for _, p := range asList(asMap(d.Data)["inherits"]) {
			if ps, ok := p.(string); ok && walk(ps) {
				return true
			}
		}
		return false
	}
	return walk(role)
}
