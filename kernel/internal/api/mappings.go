package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Connector field mappings (contract 0081 §5): read the mappings, and preview one on a sample without writing. For
// callers who may propose change sets: the Console edits a mapping as a change set to mappings/<name>.rk.

func (s *Server) mayMap(c *caller) bool {
	return s.mayReadCatalogue(c.actor, c.p.Human() || c.p.Via == "ai")
}

const mappingForbidden = "Pemetaan data hanya untuk yang boleh mengusulkan perubahan"

// mappingUsedBy are the flows (sorted) with a map: step naming name, at any depth.
func mappingUsedBy(reg *meta.Registry, name string) []string {
	var walk func(steps any) bool
	walk = func(steps any) bool {
		for _, sv := range meta.AsList(steps) {
			st := meta.AsMap(sv)
			if st == nil {
				continue
			}
			if st["map"] == name {
				return true
			}
			for _, k := range []string{"then", "else", "do", "on_fail"} {
				if walk(st[k]) {
					return true
				}
			}
		}
		return false
	}
	out := []string{}
	for _, fn := range sortedNames(reg.Flows) {
		if f := reg.Flows[fn]; f != nil && reg.IsInstalled(f.App) && walk(f.Raw["steps"]) {
			out = append(out, fn)
		}
	}
	return out
}

func sortedNames[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func mappingEntry(reg *meta.Registry, m *meta.Mapping) map[string]any {
	src := map[string]any{"connector": m.Connector}
	if m.SourceIsTrigger {
		src["trigger"] = m.Trigger
	} else {
		src["action"] = m.Action
	}
	app := m.App
	if app == "" {
		app = "site"
	}
	return map[string]any{"name": m.Name, "label": m.Label, "description": meta.LabelOf(m.Raw["description"]), "file": m.File, "app": app, "source": src, "target": m.Target,
		"key": m.Key, "fields": m.Fields, "used_by": mappingUsedBy(reg, m.Name)}
}

// listMappings is GET /mappings[?connector=].
func (s *Server) listMappings(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.mayMap(c) {
		writeError(w, 403, "permission_denied", mappingForbidden)
		return
	}
	reg, conn := s.Engine.Reg(), r.URL.Query().Get("connector")
	out := []any{}
	for _, m := range reg.MappingList() {
		if conn == "" || m.Connector == conn {
			out = append(out, mappingEntry(reg, m))
		}
	}
	writeJSON(w, 200, map[string]any{"data": out})
}

// mappingTargetFields are the fields of the target a mapping may write: not tables, not computed (§3).
func mappingTargetFields(reg *meta.Registry, model string) []any {
	out := []any{}
	m := reg.Model(model)
	if m == nil {
		return out
	}
	for _, f := range m.Fields {
		if f.Type == "table" || f.Compute != "" {
			continue
		}
		e := map[string]any{"name": f.Name, "label": f.Label, "type": f.Type, "required": f.Required && f.Default == "",
			"unique": f.Unique, "money": meta.SensitiveField(f.Raw)}
		if f.To != "" {
			e["to"] = f.To
		}
		if len(f.Options) > 0 {
			var opts []any
			for _, o := range f.Options {
				opts = append(opts, map[string]any{"value": o.Value, "label": o.Label})
			}
			e["options"] = opts
		}
		out = append(out, e)
	}
	return out
}

// lastSourceEvent is the newest event the org received from a mapping's trigger (the connector.event audit entry
// the webhook and poll paths write), or nil.
func (s *Server) lastSourceEvent(ctx context.Context, org string, m *meta.Mapping) map[string]any {
	if !m.SourceIsTrigger || s.DB == nil {
		return nil
	}
	res, err := s.DB.Query(ctx, `select at, data->'event' from rk_audit where org_id = $1 and kind = 'connector.event'
		and target = $2 and data->>'trigger' = $3 and jsonb_typeof(data->'event') = 'object' order by id desc limit 1`, org, "connector/"+m.Connector, m.Trigger)
	if err != nil || len(res.Rows) == 0 {
		return nil
	}
	ev := meta.AsMap(res.Rows[0][1])
	if ev == nil {
		return nil
	}
	return map[string]any{"at": res.Rows[0][0], "event": ev}
}

// getMapping is GET /mappings/{name}: the entry, the source's declared fields, the target's writable fields, the
// file's text and sha (a change set's base) and the last event of the source as a sample.
func (s *Server) getMapping(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.mayMap(c) {
		writeError(w, 403, "permission_denied", mappingForbidden)
		return
	}
	reg := s.Engine.Reg()
	m := reg.Mapping(r.PathValue("name"))
	if m == nil {
		writeError(w, 404, "not_found", "no mapping "+r.PathValue("name"))
		return
	}
	out := mappingEntry(reg, m)
	fields, declared := reg.MappingSourceFields(m)
	if fields == nil {
		fields = []string{}
	}
	out["source_fields"], out["source_declared"] = fields, declared
	if d := reg.Connectors[m.Connector]; d != nil {
		out["connector_label"] = meta.LabelOf(meta.AsMap(d.Data)["label"])
	}
	if tm := reg.Model(m.Target); tm != nil {
		out["target_label"] = tm.Label
	}
	out["target_fields"] = mappingTargetFields(reg, m.Target)
	out["site_path"] = "mappings/" + m.Name + ".rk"
	out["site_file"] = m.App == ""
	if m.Doc != nil {
		out["text"], out["sha"] = m.Doc.Text, store.FileHash(m.Doc.Text)
	}
	if ev := s.lastSourceEvent(r.Context(), c.actor.Org, m); ev != nil {
		out["sample"] = ev
	} else {
		out["sample"] = nil
	}
	writeJSON(w, 200, out)
}

// sampleTooLarge says why a preview sample is refused: a list over previewMaxItems items, a text over
// previewMaxText bytes, or nesting over 32 levels; "" when it is fine.
func sampleTooLarge(v any, depth int) string {
	if depth > 32 {
		return "contoh data bersarang lebih dari 32 tingkat"
	}
	switch t := v.(type) {
	case string:
		if len(t) > previewMaxText {
			return fmt.Sprintf("teks di contoh data lebih dari %d KB", previewMaxText>>10)
		}
	case []any:
		if len(t) > previewMaxItems {
			return fmt.Sprintf("daftar di contoh data lebih dari %d isi", previewMaxItems)
		}
		for _, x := range t {
			if why := sampleTooLarge(x, depth+1); why != "" {
				return why
			}
		}
	case map[string]any:
		for _, x := range t {
			if why := sampleTooLarge(x, depth+1); why != "" {
				return why
			}
		}
	}
	return ""
}

// previewMaxItems and previewMaxText cap a preview sample's lists and texts.
const (
	previewMaxItems = 1_000
	previewMaxText  = 64 << 10
)

// previewMaxBody caps a preview request: a draft mapping and one sample event.
const previewMaxBody = 256 << 10

var mappingDraftName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// previewMapping is POST /mappings/preview {name?, mapping?, sample?}: the mapping applied to the sample in a
// transaction that is rolled back (§5).
func (s *Server) previewMapping(w http.ResponseWriter, r *http.Request, c *caller) {
	if !s.mayMap(c) {
		writeError(w, 403, "permission_denied", mappingForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, previewMaxBody)
	var body struct {
		Name    string         `json:"name"`
		Mapping map[string]any `json:"mapping"`
		Sample  map[string]any `json:"sample"`
	}
	if err := readJSON(r, &body); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, 413, "body_too_large", fmt.Sprintf("a preview takes at most %d KB (the mapping and its sample)", previewMaxBody>>10))
			return
		}
		writeError(w, 400, "bad_request", err.Error())
		return
	}
	reg := s.Engine.Reg()
	out := map[string]any{"problems": []any{}}
	var m *meta.Mapping
	if body.Mapping != nil {
		stem, _ := body.Mapping["name"].(string)
		if !mappingDraftName.MatchString(stem) {
			stem = "draft"
		}
		draft, items := meta.CheckMapping(reg, schema.Embedded(), body.Mapping, stem)
		problems, errs := []any{}, 0
		for _, it := range items {
			problems = append(problems, it)
			if it.Level == "error" {
				errs++
			}
		}
		out["problems"] = problems
		if errs > 0 {
			writeJSON(w, 200, out)
			return
		}
		m = draft
	} else if m = reg.Mapping(body.Name); m == nil {
		writeError(w, 404, "not_found", "no mapping "+body.Name)
		return
	}
	if why := sampleTooLarge(body.Sample, 0); why != "" {
		writeError(w, 422, "sample_too_large", why)
		return
	}
	sample, from := body.Sample, "body"
	if sample == nil {
		sample, from = map[string]any{}, "none"
		if ev := s.lastSourceEvent(r.Context(), c.actor.Org, m); ev != nil {
			sample, from = ev["event"].(map[string]any), "last_event"
		}
	}
	p, err := s.Engine.PreviewMapping(r.Context(), c.actor, m, sample)
	if err != nil {
		fail(w, err)
		return
	}
	out["sample"], out["sample_from"] = sample, from
	out["values"], out["unmapped"], out["action"], out["match"] = p.Values, p.Unmapped, p.Action, nil
	if p.Match != "" {
		out["match"] = p.Match
	}
	out["record"], out["errors"], out["warnings"] = nil, p.Errors, p.Warnings
	if p.Record != nil {
		out["record"] = p.Record
	}
	writeJSON(w, 200, out)
}
