package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/jsrt"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Sandboxed scripts (contract 0108): api scripts at POST /api/v1/m/{name}, and the scripts' pages for the owner and
// head office: the list, one script with its code, its run log (GET /api/v1/scripts/{name}/runs) and the owner's
// disable switch.

const (
	scriptMaxBody       = 256 << 10 // §3: the request body of an api script
	msgScriptCall       = "Kamu tidak punya hak memanggil skrip ini."
	msgScriptScope      = "Token ini tidak bisa memanggil skrip."
	msgScriptNotFound   = "Skrip tidak ditemukan."
	msgScriptsForbidden = "Hanya pemilik atau kantor pusat yang bisa melihat skrip."
	msgScriptDisableBy  = "Hanya pemilik usaha yang masuk lewat browser yang bisa mematikan skrip."
	msgScriptTooLarge   = "Isi permintaan paling besar 256 KiB."
)

// mayReadScripts: owner or head office, signed in as a person or with an unscoped token (never a PIN session or a
// device), as for exceptions (contract 0108 §7).
func mayReadScripts(c *caller) bool {
	return c.p.Via != "device" && c.p.Via != "pin" && mayPairDevices(c)
}

// POST /api/v1/m/{name}: the caller must be signed in and hold call on the script (system.rk scripts.grants); the body
// is at most 256 KiB of JSON and the answer at most 1 MiB. The script runs as its run_as role; the caller's e-mail is
// logged beside it.
func (s *Server) callScript(w http.ResponseWriter, r *http.Request, c *caller) {
	if c.p.IsIntegrationKey() || (c.p.Via == "token" || c.p.Via == "ai" || c.p.Via == "oidc") && c.p.Scope != "" {
		writeError(w, http.StatusForbidden, "scope_limited", msgScriptScope)
		return
	}
	if c.p.Via == "device" || c.p.Via == "pin" || c.actor.Org == "" {
		writeError(w, http.StatusForbidden, "forbidden", msgScriptCall)
		return
	}
	name := r.PathValue("name")
	reg := s.Engine.Reg()
	sc := reg.Script(name)
	if sc == nil || sc.On != meta.ScriptAPI {
		writeError(w, http.StatusNotFound, "not_found", msgScriptNotFound)
		return
	}
	allowed := false
	for _, role := range reg.ScriptCallRoles(name) {
		if slices.Contains(c.actor.Roles, role) {
			allowed = true
		}
	}
	if !allowed {
		writeError(w, http.StatusForbidden, "forbidden", msgScriptCall)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, scriptMaxBody))
	if isTooLarge(err) {
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", msgScriptTooLarge)
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", "could not read the body")
		return
	}
	var body any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			writeError(w, http.StatusBadRequest, "bad_json", "body must be JSON: "+err.Error())
			return
		}
	}
	out, err := s.Engine.CallScript(r.Context(), c.actor.Org, name, c.actor.ID, body)
	if err != nil {
		fail(w, err)
		return
	}
	b, err := json.Marshal(out)
	if err != nil || len(b) > jsrt.MaxResultBytes {
		writeError(w, http.StatusUnprocessableEntity, engine.ScriptFailedCode, "script_limit payload: the answer is over 1 MiB")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	w.Write(b) //nolint:errcheck // the client went away
}

// ScriptInfo is one script as its page lists it.
type ScriptInfo struct {
	Name     string                `json:"name"`
	Label    meta.Label            `json:"label,omitempty"`
	Unit     string                `json:"unit"`
	Model    string                `json:"model,omitempty"`
	On       string                `json:"on"`
	Extends  string                `json:"extends,omitempty"` // <model>.<event> of an extension script (contract 0156)
	Runs     []string              `json:"runs"`
	Async    bool                  `json:"async,omitempty"`
	RunAs    string                `json:"run_as,omitempty"`
	Schedule string                `json:"schedule,omitempty"`
	Fields   []string              `json:"fields,omitempty"` // form_change
	Button   *meta.ScriptButton    `json:"button,omitempty"` // form_button
	Path     string                `json:"path,omitempty"`   // POST /api/v1/m/<name> for an api script
	Callers  []string              `json:"callers,omitempty"`
	Limits   meta.ScriptLimit      `json:"limits"`
	Version  string                `json:"version"`
	File     string                `json:"file"`
	Code     string                `json:"code,omitempty"`
	Disabled *store.ScriptDisabled `json:"disabled"`
	Stats    store.ScriptRunStats  `json:"stats"`
	Manifest map[string]any        `json:"manifest,omitempty"`
}

func scriptInfo(reg *meta.Registry, sc *meta.Script, off map[string]store.ScriptDisabled, stats map[string]store.ScriptRunStats) ScriptInfo {
	in := ScriptInfo{Name: sc.Name, Label: sc.Label, Unit: sc.Unit, Model: sc.Model, On: sc.On, Extends: sc.Extends, Runs: sc.Runs, Async: sc.Async, RunAs: sc.RunAs,
		Schedule: sc.Schedule, Fields: sc.Fields, Button: sc.Button, Limits: sc.Limit(), Version: sc.Version, File: sc.Key, Stats: stats[sc.Name]}
	if sc.On == meta.ScriptAPI {
		in.Path = "/api/v1/m/" + sc.Name
		in.Callers = reg.ScriptCallRoles(sc.Name)
	}
	if d, ok := off[sc.Name]; ok {
		in.Disabled = &d
	}
	return in
}

// Scripts lists the installed scripts with this org's switch and run figures.
func Scripts(ctx context.Context, db pg.Querier, reg *meta.Registry, org string) ([]ScriptInfo, error) {
	ctx = pg.WithOrg(ctx, org)
	off, err := store.DisabledScripts(ctx, db, org)
	if err != nil {
		return nil, err
	}
	stats, err := store.ScriptStats(ctx, db, org)
	if err != nil {
		return nil, err
	}
	out := []ScriptInfo{}
	for _, sc := range reg.Scripts() {
		out = append(out, scriptInfo(reg, sc, off, stats))
	}
	return out, nil
}

// GET /api/v1/scripts
func (s *Server) listScripts(w http.ResponseWriter, r *http.Request, c *caller) {
	if !mayReadScripts(c) {
		writeError(w, http.StatusForbidden, "forbidden", msgScriptsForbidden)
		return
	}
	list, err := Scripts(r.Context(), s.DB, s.Engine.Reg(), c.actor.Org)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"scripts": list})
}

// GET /api/v1/scripts/{name}: one script with its code and manifest.
func (s *Server) getScript(w http.ResponseWriter, r *http.Request, c *caller) {
	if !mayReadScripts(c) {
		writeError(w, http.StatusForbidden, "forbidden", msgScriptsForbidden)
		return
	}
	reg := s.Engine.Reg()
	sc := reg.Script(r.PathValue("name"))
	if sc == nil {
		writeError(w, http.StatusNotFound, "not_found", msgScriptNotFound)
		return
	}
	ctx := pg.WithOrg(r.Context(), c.actor.Org)
	off, err := store.DisabledScripts(ctx, s.DB, c.actor.Org)
	if err != nil {
		fail(w, err)
		return
	}
	stats, err := store.ScriptStats(ctx, s.DB, c.actor.Org)
	if err != nil {
		fail(w, err)
		return
	}
	in := scriptInfo(reg, sc, off, stats)
	in.Code, in.Manifest = sc.Source, sc.Raw
	writeJSON(w, http.StatusOK, in)
}

// GET /api/v1/scripts/{name}/runs?before=<id>&limit=: the run log, newest first (contract 0108 §7).
func (s *Server) listScriptRuns(w http.ResponseWriter, r *http.Request, c *caller) {
	if !mayReadScripts(c) {
		writeError(w, http.StatusForbidden, "forbidden", msgScriptsForbidden)
		return
	}
	name := r.PathValue("name")
	if s.Engine.Reg().Script(name) == nil {
		writeError(w, http.StatusNotFound, "not_found", msgScriptNotFound)
		return
	}
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := store.ListScriptRuns(pg.WithOrg(r.Context(), c.actor.Org), s.DB, c.actor.Org, name, before, limit)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

// POST /api/v1/scripts/{name}/disable: the owner's switch, from the script's page, without a change set (contract
// 0108 §6). Turning it on again takes a change set that touches the script.
func (s *Server) disableScript(w http.ResponseWriter, r *http.Request, c *caller) {
	if !c.p.Human() || !isOwner(c) {
		writeError(w, http.StatusForbidden, "forbidden", msgScriptDisableBy)
		return
	}
	name := r.PathValue("name")
	changed, err := s.Engine.DisableScript(r.Context(), c.actor.Org, name, c.actor.ID)
	if engine.IsNotFound(err) {
		writeError(w, http.StatusNotFound, "not_found", msgScriptNotFound)
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"script": name, "disabled": true, "changed": changed, "at": time.Now().UTC().Format(time.RFC3339)})
}

// mcpScripts serves MCP rangka_scripts: GET /api/v1/scripts for the caller, read only.
func (s *Server) mcpScripts(ctx context.Context, a engine.Actor, human bool) (any, error) {
	if !slices.Contains(a.Roles, "owner") && !slices.Contains(a.Roles, "head_office") {
		return nil, &changeset.Error{Status: 403, Code: "forbidden", Msg: msgScriptsForbidden}
	}
	list, err := Scripts(ctx, s.DB, s.Engine.Reg(), a.Org)
	if err != nil {
		return nil, err
	}
	return map[string]any{"scripts": list}, nil
}

// formScriptsOff is the set of scripts the owner turned off in the caller's org: the form does not run them either.
func (s *Server) formScriptsOff(ctx context.Context, a engine.Actor) (map[string]store.ScriptDisabled, error) {
	if s.DB == nil || a.Org == "" || len(s.Engine.Reg().Scripts()) == 0 {
		return nil, nil
	}
	return store.DisabledScripts(pg.WithOrg(ctx, a.Org), s.DB, a.Org)
}

// FormScript is one script as the web app's form receives it in /meta (contract 0108, #365): enough to run it in the
// form's Worker. Its code goes to everyone who may read the model, as any code the browser runs does.
type FormScript struct {
	Name    string             `json:"name"`
	Label   meta.Label         `json:"label,omitempty"`
	On      string             `json:"on"`
	Runs    []string           `json:"runs"`
	Fields  []string           `json:"fields,omitempty"`
	Button  *meta.ScriptButton `json:"button,omitempty"`
	Code    string             `json:"code"`
	Version string             `json:"version"`
	Limits  FormScriptLimits   `json:"limits"`
}

// FormScriptLimits is a form script's limit per event (contract 0108 §5, lowered by its manifest).
type FormScriptLimits struct {
	CPUMs    int `json:"cpu_ms"`
	MemoryMB int `json:"memory_mb"`
	Calls    int `json:"calls"`
	Rows     int `json:"rows"`
}

// formScriptsMeta lists the scripts model's form runs (form events and runs: [form, server] validate and
// before_save), without the ones turned off.
func formScriptsMeta(reg *meta.Registry, model string, off map[string]store.ScriptDisabled) []FormScript {
	var out []FormScript
	for _, sc := range reg.FormScripts(model) {
		if _, disabled := off[sc.Name]; disabled || !sc.HasSource || sc.On == meta.ScriptFormButton && sc.Button == nil {
			continue // a button script without its button has nothing to press (the validator says so)
		}
		l := sc.FormLimit()
		out = append(out, FormScript{Name: sc.Name, Label: sc.Label, On: sc.On, Runs: sc.Runs, Fields: sc.Fields, Button: sc.Button,
			Code: sc.Source, Version: sc.Version, Limits: FormScriptLimits{CPUMs: l.CPUMs, MemoryMB: l.MemoryMB, Calls: l.Calls, Rows: l.Rows}})
	}
	return out
}

// scriptsEnv is what rk.user, rk.org and rk.tz answer in the form: the caller as the server's host describes them,
// and the org's time zone (its offset is taken at each run's time).
func scriptsEnv(e *engine.Engine, a engine.Actor) map[string]any {
	roles, outlets := append([]string{}, a.Roles...), append([]string{}, a.Outlets...)
	return map[string]any{"user": map[string]any{"id": a.ID, "name": a.UserName, "roles": roles, "outlets": outlets},
		"org": a.Org, "timezone": e.Location().String()}
}

// serveScriptWasm serves /app/rkqjs.wasm: the engine's own bytes (jsrt.WASM), so the form's Worker always runs the
// build the server runs (contract 0108 §1). It is revalidated by its hash; the service worker keeps it for offline.
func serveScriptWasm(w http.ResponseWriter, r *http.Request) {
	b := jsrt.WASM()
	etag := `"` + store.FileHash(string(b))[:32] + `"`
	w.Header().Set("Content-Type", "application/wasm")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", etag)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	http.ServeContent(w, r, "rkqjs.wasm", time.Time{}, bytes.NewReader(b))
}

// FormScriptWorkerCSP is the Content-Security-Policy of the form scripts' Worker (/app/formscripts-worker.js): it
// may load its one helper file and compile WebAssembly, and reach nothing else, so even the Worker realm around the
// script's sandbox has no network.
const FormScriptWorkerCSP = "default-src 'none'; script-src 'self' 'wasm-unsafe-eval'"
