// Package mcp serves the Model Context Protocol endpoint (POST /mcp, JSON-RPC 2.0, Streamable HTTP with
// JSON responses) with the tools fixed in CONTRACTS.md. There are no apply tools: a person approves change sets
// in the Console or the app. Agents can list document approvals, but rangka_approve refuses non-person callers.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/changeset"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/skills"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// ProtocolVersion is the newest MCP revision this server speaks.
const ProtocolVersion = "2025-06-18"

var supported = map[string]bool{"2025-06-18": true, "2025-03-26": true, "2024-11-05": true}

// Caller is an authenticated MCP client.
type Caller struct {
	Actor  engine.Actor
	Change changeset.Actor
	// Principal is auth.Principal.Kind: chat for the token the chat relay minted (contract 0020 §2). It is
	// reported as _meta "rangka/principal" on initialize and tools/list, so the assistant can refuse a token
	// that is not a chat the kernel admitted and counted.
	Principal string
	// UserID is the person's rk_users id (0 for dev-open): rangka_notices reads their own inbox.
	UserID int64
	// Source attributes the caller's writes in the record history (via mcp, contract 0101 §5).
	Source engine.Source
	// Impersonation is set while the caller views the app as a member (contract 0152 §4.2): only the read-only tools
	// are listed and callable, and every audit entry names who is behind it.
	Impersonation *store.Impersonation
	// AppKey is set for an app key (contract 0164): only appKeyTools are listed and callable, on its own change sets.
	AppKey bool
	// SensitiveApps are the apps whose sensitive data the app key gets (contract 0164 §6).
	SensitiveApps map[string]bool
}

// Handler serves /mcp.
type Handler struct {
	Version string
	Resolve func(r *http.Request) (*Caller, error)
	// Forbidden reports a Resolve error that is a refusal of a known credential (403) rather than a missing or bad
	// one (401). Nil: every error is a 401.
	Forbidden func(err error) bool
	Engine    func() *engine.Engine
	Changes   *changeset.Service
	Meta      func(ctx context.Context, a engine.Actor) (any, error)
	File      func(ctx context.Context, path string) (any, error)
	Status    func(ctx context.Context, org string) any
	// Catalogue and Skills serve contract 0035: what exists for this site, and the skills agents load.
	Catalogue func() any
	// Packages serves rangka_packages (contract 0004 §5): GET /api/v1/packages for the caller, read only. human is
	// whether the caller counts as a person for meta.changesets.propose (a person, or the assistant acting for one).
	Packages func(ctx context.Context, a engine.Actor, human bool) (any, error)
	// Patches serves rangka_patches (contract 0134 §6): GET /api/v1/patches for the caller, read only.
	Patches func(ctx context.Context, a engine.Actor, human bool) (any, error)
	// Scripts serves rangka_scripts (contract 0108 §7): GET /api/v1/scripts for the caller, read only.
	Scripts func(ctx context.Context, a engine.Actor, human bool) (any, error)
	Skills  func() *skills.Library
	// Onboarding serves rangka_onboarding (contract 0053 §6): GET /api/v1/onboarding for the caller.
	Onboarding func(ctx context.Context, a engine.Actor) (any, error)
	// Notices serves rangka_notices (contract 0066 §4.1): the caller's own inbox, newest 50.
	Notices func(ctx context.Context, a engine.Actor, userID int64, unread bool) (any, error)
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		w.Header().Set("Allow", "POST")
		http.Error(w, "this MCP server answers POST requests with JSON (no server-initiated stream)", http.StatusMethodNotAllowed)
		return
	}
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	caller, err := h.Resolve(r)
	if err != nil && h.Forbidden != nil && h.Forbidden(err) {
		code := "scope_limited"
		var coded interface{ Code() string }
		if errors.As(err, &coded) { // e.g. ip_not_allowed (contract 0114 §5.2)
			code = coded.Code()
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": code, "message": err.Error()})
		return
	}
	if err != nil || caller == nil {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="/.well-known/openid-configuration"`)
		http.Error(w, `{"error":"unauthorized","message":"send Authorization: Bearer <rk_ token or OIDC access token with scope rangka.mcp>"}`, http.StatusUnauthorized)
		return
	}
	// queries made while serving this request run with rangka.org set (row-level security backstop)
	r = r.WithContext(pg.WithOrg(r.Context(), caller.Actor.Org))
	if caller.Impersonation != nil {
		r = r.WithContext(store.WithImpersonation(r.Context(), *caller.Impersonation))
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	var reqs []request
	batch := len(body) > 0 && body[0] == '['
	if batch {
		err = json.Unmarshal(body, &reqs)
	} else {
		var one request
		err = json.Unmarshal(body, &one)
		reqs = []request{one}
	}
	if err != nil {
		writeJSON(w, response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error: " + err.Error(), nil}})
		return
	}
	var out []response
	for _, req := range reqs {
		res := h.handle(r.Context(), caller, req)
		if res != nil {
			out = append(out, *res)
		}
	}
	if len(out) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if batch {
		writeJSON(w, out)
		return
	}
	writeJSON(w, out[0])
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
}

func (h *Handler) handle(ctx context.Context, c *Caller, req request) *response {
	notification := len(req.ID) == 0 || string(req.ID) == "null"
	res := &response{JSONRPC: "2.0", ID: req.ID}
	if req.JSONRPC != "2.0" {
		res.Error = &rpcError{-32600, "jsonrpc must be \"2.0\"", nil}
		return res
	}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(req.Params, &p)
		v := ProtocolVersion
		if supported[p.ProtocolVersion] {
			v = p.ProtocolVersion
		}
		res.Result = map[string]any{
			"protocolVersion": v,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "rangka-os", "title": "Rangka OS kernel", "version": h.Version},
			"_meta":           map[string]any{"rangka/principal": c.Principal},
			"instructions": "Rangka OS: read metadata (rangka_meta, rangka_get_file), query records (rangka_query, rangka_get_record), their history (rangka_record_versions), what links to them (rangka_links) and deleted records in Sampah (rangka_trash), " +
				"pivot records and run reports (rangka_pivot, rangka_report), read dashboards and system status, and propose metadata changes as change sets (propose → validate → preview). " +
				"A person approves and applies change sets in the Console; there is no tool for that. " +
				"Agents can list document approvals (rangka_approvals_list); approving or rejecting one needs a person.",
		}
	case "notifications/initialized", "notifications/cancelled":
		return nil
	case "ping":
		res.Result = map[string]any{}
	case "tools/list":
		list := tools()
		if c.Impersonation != nil {
			list = readOnlyTools(list)
		}
		if c.AppKey {
			list = slices.DeleteFunc(list, func(t any) bool { return !appKeyTools[t.(map[string]any)["name"].(string)] })
		}
		if c.Change.Assistant {
			kept := []any{}
			for _, t := range list {
				if m, ok := t.(map[string]any); ok {
					if name, ok := m["name"].(string); ok && assistantTools[name] {
						kept = append(kept, t)
					}
				}
			}
			list = kept
		}
		res.Result = map[string]any{"tools": list, "_meta": map[string]any{"rangka/principal": c.Principal}}
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			res.Error = &rpcError{-32602, "invalid params: " + err.Error(), nil}
			break
		}
		if p.Arguments == nil {
			p.Arguments = map[string]any{}
		}
		if c.Change.Assistant && !assistantTools[p.Name] {
			res.Error = &rpcError{-32001, auth.AIForbiddenMessage, map[string]any{"code": "ai_forbidden", "tool": p.Name}}
			break
		}
		if c.Impersonation != nil && !readOnlyTool(p.Name) {
			res.Error = &rpcError{-32001, ImpersonationReadOnlyMessage, map[string]any{"code": "impersonation_read_only", "tool": p.Name}}
			break
		}
		if c.AppKey {
			if err := h.appKeyCall(ctx, c, p.Name, p.Arguments); err != nil {
				res.Result = toolResult(nil, err)
				break
			}
		}
		out, err := h.call(ctx, c, p.Name, p.Arguments)
		if errors.Is(err, errUnknownTool) {
			res.Error = &rpcError{-32602, "unknown tool " + p.Name, nil}
			break
		}
		res.Result = toolResult(out, err)
	default:
		if notification {
			return nil
		}
		res.Error = &rpcError{-32601, "method not found: " + req.Method, nil}
	}
	if notification {
		return nil
	}
	return res
}

// toolResult follows CONTRACTS v0.1 decision 9: content [{type: text, text: <json>}] plus structuredContent;
// errors set isError and carry {error: {code, message}}; a refused permission adds model and action, as the
// REST 403 body does.
func toolResult(out any, err error) map[string]any {
	if err != nil {
		code, msg := "internal", err.Error()
		body := map[string]any{}
		var ve *engine.ValidationError
		var ce *changeset.Error
		var se *engine.StatusError
		var pe *engine.PermissionError
		errBody := map[string]any{}
		switch {
		case errors.As(err, &pe):
			code, msg = "permission_denied", pe.Error()
			errBody["model"], errBody["action"] = pe.Model, pe.Action
		case errors.As(err, &ve):
			code = "invalid"
			body["errors"], body["warnings"] = ve.Errors, ve.Warnings
		case errors.As(err, &ce):
			code = ce.Code
			if ce.Detail != nil {
				body["detail"] = ce.Detail
			}
		case errors.As(err, &se):
			code = se.Code
		}
		errBody["code"], errBody["message"] = code, msg
		body["error"] = errBody
		b, _ := json.Marshal(body)
		var sc map[string]any
		json.Unmarshal(b, &sc)
		return map[string]any{"content": []any{map[string]any{"type": "text", "text": string(b)}}, "structuredContent": sc, "isError": true}
	}
	b, _ := json.Marshal(out)
	var sc map[string]any
	if json.Unmarshal(b, &sc) != nil {
		sc = map[string]any{"result": out}
	}
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": string(b)}}, "structuredContent": sc, "isError": false}
}

var errUnknownTool = errors.New("unknown tool")

// assistantTools are the tools the embedded assistant (auth Via ai) may call: read, and propose change sets
// up to preview. Anything else, rangka_approve included, is a JSON-RPC error with data.code ai_forbidden.
var assistantTools = map[string]bool{
	"rangka_meta": true, "rangka_get_file": true, "rangka_query": true, "rangka_get_record": true, "rangka_record_versions": true, "rangka_links": true, "rangka_trash": true, "rangka_record_timeline": true, "rangka_dashboard": true,
	"rangka_system_status": true, "rangka_changeset_propose": true, "rangka_changeset_validate": true,
	"rangka_changeset_preview": true, "rangka_changeset_status": true, "rangka_approvals_list": true,
	"rangka_catalogue": true, "rangka_skills": true, "rangka_skill": true, "rangka_skill_file": true,
	"rangka_onboarding": true, "rangka_notices": true, "rangka_comments": true, "rangka_comment_add": true, "rangka_tasks": true, "rangka_assign": true, "rangka_task_done": true, "rangka_transitions": true, "rangka_views": true, "rangka_packages": true, "rangka_patches": true, "rangka_scripts": true, "rangka_pivot": true, "rangka_report": true,
	"rangka_message_preview": true, "rangka_schedules": true, "rangka_repeats": true, "rangka_reminders": true, "rangka_remind": true, "rangka_shared": true, "rangka_follow": true,
}

// ToolNames returns the names of every tool this server lists (rangka skills check rejects others).
func ToolNames() map[string]bool {
	out := map[string]bool{}
	for _, t := range tools() {
		out[t.(map[string]any)["name"].(string)] = true
	}
	return out
}

func obj(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func tools() []any {
	strp := func(d string) map[string]any { return map[string]any{"type": "string", "description": d} }
	strList := func(d string) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": d}
	}
	ro := map[string]any{"readOnlyHint": true, "openWorldHint": false}
	return []any{
		map[string]any{"name": "rangka_meta", "title": "Installation metadata", "description": "Apps, models (fields, rules, views), dashboards, theme and layout of this installation (GET /api/v1/meta).", "inputSchema": obj(map[string]any{}), "annotations": ro},
		map[string]any{"name": "rangka_get_file", "title": "Read a .rk file", "description": "Raw .rk text and parsed JSON of a metadata file by change-set path, e.g. apps/crm/models/deal.rk, system.rk, themes/kopi_senja.rk.", "inputSchema": obj(map[string]any{"path": strp("change-set path")}, "path"), "annotations": ro},
		map[string]any{"name": "rangka_query", "title": "Query records", "description": "List records of a model with an optional CEL filter (stage != 'won'), sort (-field) and limit. view applies a saved view (an id from rangka_views): its filter and-ed with filter, its sort and page size when none is given; evaluated as the caller (contract 0102). On a tree model (contract 0112) descendants_of or ancestors_of keeps the records strictly below or above one record; filters can also call descendant_of(link, 'NAME') and ancestor_of(link, 'NAME'). A single (settings) model has one record named after the model: read it with rangka_get_record.", "inputSchema": obj(map[string]any{
			"model": strp("model name"), "filter": strp("CEL expression"), "sort": strp("field or -field"), "limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 500},
			"view": strp("saved view id (vw_…)"), "descendants_of": strp("tree models: a record name; keeps the records below it"),
			"ancestors_of": strp("tree models: a record name; keeps the records above it"),
			"tag":          strp("only records carrying this tag; several separated by commas must all be there (contract 0151)")}, "model"), "annotations": ro},
		map[string]any{"name": "rangka_message_preview", "title": "Preview a message", "description": "Render a message file (messages/<name>.rk, contract 0116) with a sample record: the record named, else the newest record of its model the caller can read, else a made-up one (sample: true). subject and body, when given, replace the message's texts for this preview only (text with {record.<field>} placeholders), so a proposed wording can be seen before a change set. Answers subject, body, language and problems (placeholders that failed). Sends and stores nothing. The installed messages are in rangka_meta messages.",
			"inputSchema": obj(map[string]any{"name": strp("message name"), "record": strp("record name (optional)"), "subject": strp("subject text to try (optional)"), "body": strp("body text to try (optional)"),
				"language": map[string]any{"type": "string", "enum": []string{"id", "en"}, "description": "render in this language (optional; the business's by default, contract 0125)"}}, "name"), "annotations": ro},
		map[string]any{"name": "rangka_views", "title": "Saved views", "description": "The saved views of a model the caller sees (contract 0102): their own and the team's, each with filter, filter_rows, columns, sort, group_by, view_type, usable and problems, plus the caller's default view. Apply one with rangka_query view.",
			"inputSchema": obj(map[string]any{"model": strp("model name")}, "model"), "annotations": ro},
		map[string]any{"name": "rangka_schedules", "title": "Scheduled deliveries", "description": "The delivery schedules the caller sees (contract 0121): those they own or receive (every one for the owner and head office). Each sends a dashboard, report or saved view on a cron (scheduler time zone) by email or WhatsApp as PDF, XLSX or a summary text, to members, each recipient's copy computed with that recipient's own rights. Read only: a person creates and changes schedules in the app (Kiriman terjadwal).",
			"inputSchema": obj(map[string]any{}), "annotations": ro},
		map[string]any{"name": "rangka_get_record", "title": "Read a record", "description": "One record with its child rows. A single (settings) model's record is named after the model (contract 0112).", "inputSchema": obj(map[string]any{"model": strp("model name"), "name": strp("record name")}, "model", "name"), "annotations": ro},
		map[string]any{"name": "rangka_record_versions", "title": "Record history", "description": "Who changed a record, when, through what, and each field's old and new value, newest first (contract 0101). Fields hidden from the caller are left out. Page with before = the next of the previous answer.", "inputSchema": obj(map[string]any{
			"model": strp("model name"), "name": strp("record name"), "limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 100}, "before": strp("cursor: next of the previous page")}, "model", "name"), "annotations": ro},
		map[string]any{"name": "rangka_links", "title": "What links to a record", "description": "Per linking model and field, how many records the caller can see link this record, with each field's on_delete and a CEL filter for rangka_query (contract 0106). Models the caller cannot read and fields hidden from them are left out.", "inputSchema": obj(map[string]any{
			"model": strp("model name"), "name": strp("record name")}, "model", "name"), "annotations": ro},
		map[string]any{"name": "rangka_trash", "title": "Sampah (deleted records)", "description": "Deleted records waiting in Sampah, the restore bin (contract 0104): who deleted each and when, and when it is purged. With model and uid: that entry with its record (fields hidden from the caller left out) and file names. Only entries the caller could have read are listed. Restoring and purging are done by a person in the app.", "inputSchema": obj(map[string]any{
			"model": strp("model name (filter, or with uid: the entry's model)"), "q": strp("search the record name or title"), "uid": strp("the entry's uid from the list"),
			"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 100}, "before": strp("cursor: next of the previous page")}), "annotations": ro},
		map[string]any{"name": "rangka_record_timeline", "title": "Record timeline", "description": "Everything that happened to a record, newest first, in one list (contract 0105): versions and status changes (fields hidden from the caller left out), comments, approval requests and decisions, attachments, and the caller's own notices about it. Each entry has kind (version, status, comment, approval, attachment, notice) and that payload. Page with before = the next of the previous answer; a page can hold fewer than limit entries and still have next.", "inputSchema": obj(map[string]any{
			"model": strp("model name"), "name": strp("record name"), "limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 100}, "before": strp("cursor: next of the previous page")}, "model", "name"), "annotations": ro},
		map[string]any{"name": "rangka_pivot", "title": "Pivot records", "description": "Group the records of a model into rows and columns with totals (contract 0120): rows (up to 3) and cols (up to 2) are fields, a date field with a grain as posting_date:month (day, week, month, quarter, year); values (1 to 6) are count or sum|avg|min|max:<number field>. The same records as rangka_query with filter and view (a saved pivot view supplies its rows, cols and values when none is given); evaluated as the caller. Answers row_keys, col_keys, cells[row][col], row_totals, col_totals, total and count.",
			"inputSchema": obj(map[string]any{"model": strp("model name"), "rows": strList("axes: field or field:grain"), "cols": strList("axes: field or field:grain"),
				"values": strList("count or sum|avg|min|max:<field>"), "filter": strp("CEL expression"), "view": strp("saved view id (vw_…)"),
				"tag": strp("only records carrying this tag (contract 0151)")}, "model"), "annotations": ro},
		map[string]any{"name": "rangka_report", "title": "Reports", "description": "Without name: the reports the caller may open (contract 0120), each a pivot (model, rows, cols, values) or a query report (params, columns). With name: run it as the caller; params are a query report's parameter values as text (dates YYYY-MM-DD), defaults apply to the rest. A query report answers columns, rows (arrays in column order), labels (link titles by column index), totals and truncated.",
			"inputSchema": obj(map[string]any{"name": strp("report name"), "params": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}}}), "annotations": ro},
		map[string]any{"name": "rangka_dashboard", "title": "Dashboard numbers", "description": "Computed widgets of a dashboard over the last period days, or a date range from..to (inclusive) and one outlet when the dashboard lists those filters (contract 0122). Each widget carries drill: the list filter of the records it counted.", "inputSchema": obj(map[string]any{"name": strp("dashboard name"), "period": map[string]any{"type": "integer", "minimum": 1},
			"from": strp("first day YYYY-MM-DD (with to)"), "to": strp("last day YYYY-MM-DD (with from)"), "outlet": strp("outlet record name")}, "name"), "annotations": ro},
		map[string]any{"name": "rangka_system_status", "title": "System status", "description": "Kernel version, capabilities (db, cache, queue, scheduler, realtime …), apps and counts.", "inputSchema": obj(map[string]any{}), "annotations": ro},
		map[string]any{"name": "rangka_changeset_propose", "title": "Propose a change set", "description": "Propose metadata changes. ops: [{op: create|replace|patch|delete, path: modules/<module>/models/<m>.rk | apps/<app>/app.rk | system.rk | config.rk | themes/<t>.rk | print/<format>.rk | print/<format>.html | …, content: full file text (create/replace), patch: RFC 6902 list (patch, .rk only)}]. Returns the change set with layers and risk; a person must approve it.",
			"inputSchema": obj(map[string]any{"title": strp("short title"), "reason": strp("why"), "ops": map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"type": "object",
				"properties": map[string]any{"op": map[string]any{"enum": []string{"create", "replace", "patch", "delete"}}, "path": strp("change-set path"), "content": strp(".rk text"), "patch": map[string]any{"type": "array", "items": map[string]any{"type": "object"}}},
				"required":   []string{"op", "path"}}}}, "title", "ops"), "annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "openWorldHint": false}},
		map[string]any{"name": "rangka_changeset_validate", "title": "Validate a change set", "description": "Run the validator on a copy of the metadata with the change applied.", "inputSchema": obj(map[string]any{"id": strp("change set id (cs_…)")}, "id")},
		map[string]any{"name": "rangka_changeset_preview", "title": "Preview a change set", "description": "Dry run: the SQL migrations that would run and how many records the touched models hold.", "inputSchema": obj(map[string]any{"id": strp("change set id")}, "id")},
		map[string]any{"name": "rangka_changeset_status", "title": "Change set status", "description": "The change set with its status and history.", "inputSchema": obj(map[string]any{"id": strp("change set id")}, "id"), "annotations": ro},
		map[string]any{"name": "rangka_approvals_list", "title": "List approvals", "description": "Document approval requests of this organisation, newest first, each with can_decide for the caller. Filter by state (pending, approved, rejected, void), model and record name.",
			"inputSchema": obj(map[string]any{"state": map[string]any{"enum": []string{"pending", "approved", "rejected", "void"}}, "model": strp("model name"), "name": strp("record name")}), "annotations": ro},
		map[string]any{"name": "rangka_notices", "title": "My notices", "description": "The caller's own inbox of kernel notices (contract 0066): newest 50 with kind, severity, title, text, link and read, plus the unread count. Read only. The tools that raise a notice are rangka_comment_add, when its body mentions a member (contract 0103), and rangka_assign, which tells each new assignee (contract 0113).",
			"inputSchema": obj(map[string]any{"unread": map[string]any{"type": "boolean", "description": "only unread notices"}}), "annotations": ro},
		map[string]any{"name": "rangka_comments", "title": "Comments on a record", "description": "The record's newest 50 comments (contract 0103), newest first, each with author {id, name, kind}, body (markdown subset; mentions as @[Name](user:<id>)), edited, deleted, can_edit and can_delete; next is the id to pass as before for older ones. Needs read permission on the record.",
			"inputSchema": obj(map[string]any{"model": strp("model name"), "name": strp("record name"), "before": strp("comment id: list comments older than it")}, "model", "name"), "annotations": ro},
		map[string]any{"name": "rangka_comment_add", "title": "Add a comment", "description": "Add a comment to a record the caller may read (contract 0103). body: up to 4000 characters of **bold**, *italic*, `code`, [text](https://…), - lists. Mention a member with @[Name](user:<id>) (ids from rangka_comments mentions or the people the user names); a member who cannot read the record is refused, and each mentioned member gets an in-app notice. Comments the embedded assistant adds show as the assistant's; their mentions are inbox only (no e-mail), carry no links in the excerpt, and are limited to 5 an hour per organisation, so mention people only when the user asks for it.",
			"inputSchema": obj(map[string]any{"model": strp("model name"), "name": strp("record name"), "body": strp("the comment")}, "model", "name", "body"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "openWorldHint": false}},
		map[string]any{"name": "rangka_tasks", "title": "My tasks", "description": "Tugas saya (contract 0113): the caller's own assignments, newest 50 of state open (overdue first, then by due date) or closed, each with model, record, title, assignee, assigned_by, due_on, overdue, note, state, can_done, can_cancel and can_edit, plus the counts open and overdue. Read only.",
			"inputSchema": obj(map[string]any{"state": map[string]any{"enum": []string{"open", "closed"}}}), "annotations": ro},
		map[string]any{"name": "rangka_assign", "title": "Assign a record", "description": "Hand a record the caller may read to members who may read it (contract 0113): assignees are 1 to 10 member ids (from rangka_comments mentions or the people the user names), due_on an optional YYYY-MM-DD not before today, note up to 500 characters of plain text. One open assignment per person and record; someone who already has one gets it back unchanged. Each new assignee gets an in-app notice. Assignments the embedded assistant makes show as the assistant's, are inbox only and are limited to 5 an hour per organisation, so assign only when the user asks for it.",
			"inputSchema": obj(map[string]any{"model": strp("model name"), "name": strp("record name"),
				"assignees": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "member user ids"},
				"due_on":    strp("due date, YYYY-MM-DD"), "note": strp("what to do, plain text")}, "model", "name", "assignees"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "openWorldHint": false}},
		map[string]any{"name": "rangka_task_done", "title": "Mark a task done", "description": "Mark an open assignment done (contract 0113): the assignee, the person who assigned it or the owner may. id is the assignment id (asg_…) from rangka_tasks.",
			"inputSchema": obj(map[string]any{"model": strp("model name"), "name": strp("record name"), "id": strp("assignment id")}, "model", "name", "id"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "openWorldHint": false}},
		map[string]any{"name": "rangka_repeats", "title": "Auto-repeats", "description": "The auto-repeats the caller may list (contract 0144): their own, every one for the owner. Each copies one submittable record (the template) on a cycle (daily, weekly, monthly, quarterly, half_yearly, yearly) anchored to start_on, so a 31st stays the 31st, as its owner, submitting each copy or keeping it a draft; with next_on, upcoming days and the last outcome. Read only: a person sets a repeat up in the app (Ulangi on the record).",
			"inputSchema": obj(map[string]any{}), "annotations": ro},
		map[string]any{"name": "rangka_reminders", "title": "My reminders", "description": "The caller's own reminders on records (contract 0145), state pending (soonest first) or done (newest first), each with model, record, at (UTC), local (the wall time in its timezone), note, whatsapp and state, plus the kernel's now, the caller's timezone and whether WhatsApp can be sent. Read only.",
			"inputSchema": obj(map[string]any{"state": map[string]any{"enum": []string{"pending", "done"}}}), "annotations": ro},
		map[string]any{"name": "rangka_remind", "title": "Remind me", "description": "Set a reminder for the caller themselves on a record they may read (contract 0145): at is a wall time YYYY-MM-DDTHH:MM read in the caller's own time zone (rangka_reminders answers it and the kernel's now) or an RFC 3339 instant, after now and at most a year ahead; note up to 500 characters of plain text; whatsapp also sends it to the WhatsApp number of their member record. At that time they get a notice once. It can only ever remind the person the assistant acts for, so set one only when the user asks for it.",
			"inputSchema": obj(map[string]any{"model": strp("model name"), "name": strp("record name"), "at": strp("when: YYYY-MM-DDTHH:MM in the caller's zone, or RFC 3339"),
				"note": strp("what to remember, plain text"), "whatsapp": map[string]any{"type": "boolean", "description": "also send it on WhatsApp"}}, "model", "name", "at"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "openWorldHint": false}},
		map[string]any{"name": "rangka_shared", "title": "Shared with me", "description": "The records shared with the caller one by one (contract 0151), newest 50: model, record, title, access (read or write) and who shared them. Read such a record with rangka_get_record; a share opens exactly that record, never the records it links to, and it is never in rangka_query or rangka_pivot. Read only.",
			"inputSchema": obj(map[string]any{}), "annotations": ro},
		map[string]any{"name": "rangka_follow", "title": "Follow a record", "description": "Follow (follow: true) or stop following (false) a record the caller may read (contract 0151): a follower gets an in-app notice when someone else changes or comments on it. At most 20 followers per record. Answers following and the number of followers.",
			"inputSchema": obj(map[string]any{"model": strp("model name"), "name": strp("record name"), "follow": map[string]any{"type": "boolean"}}, "model", "name", "follow"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false}},
		map[string]any{"name": "rangka_tags_set", "title": "Set a record's tags", "description": "Replace a record's tags (contract 0151): up to 10 labels of up to 32 letters, digits, spaces, - or _, stored lowercased; [] removes them all. Needs write permission on the record. Filter by tag with rangka_query tag.",
			"inputSchema": obj(map[string]any{"model": strp("model name"), "name": strp("record name"), "tags": strList("labels")}, "model", "name", "tags"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false}},
		map[string]any{"name": "rangka_catalogue", "title": "Catalogue", "description": "Every app, module and connector this site can use, with state (installed, available, not_in_plan); per app the installed modules it shares and the modules it adds. Read it before naming an app (contract 0035).", "inputSchema": obj(map[string]any{}), "annotations": ro},
		map[string]any{"name": "rangka_packages", "title": "App packages", "description": "Installed and detached app packages (version, source, signing key, cache check, rows kept), the updates the index offers (major when the config range must move) and the index line (GET /api/v1/packages, contract 0004). Read only: no tool plans, refreshes or purges packages; the owner does that in the Console.", "inputSchema": obj(map[string]any{}), "annotations": ro},
		map[string]any{"name": "rangka_scripts", "title": "Scripts", "description": "The sandboxed scripts the site runs (scripts/<name>.rk and .js: before_save, validate, after_save, after_submit, after_cancel, api, schedule), with their limits, version, whether the owner turned one off in this organisation and its run figures (GET /api/v1/scripts, contract 0108). Owner and head office. Read only.", "inputSchema": obj(map[string]any{}), "annotations": ro},
		map[string]any{"name": "rangka_patches", "title": "Data patches", "description": "The data patches the installed modules and apps ship (patches/<name>.rk: flow steps run once per organisation inside the migration), in run order, with this organisation's record: when each ran and how many records it created, updated and deleted, or null while pending (GET /api/v1/patches, contract 0134). Read only.", "inputSchema": obj(map[string]any{}), "annotations": ro},
		map[string]any{"name": "rangka_onboarding", "title": "Mulai di sini", "description": "The owner's first steps (contract 0053): the business process stages with state done, open or locked, what each locked one needs, the current step and the locked menus (GET /api/v1/onboarding). Read only: suggest the current step and prepare a draft or an import preview; saving stays the owner's action.", "inputSchema": obj(map[string]any{}), "annotations": ro},
		map[string]any{"name": "rangka_skills", "title": "List skills", "description": "Rangka skills (Agent Skills): name, description and source of each. Load one with rangka_skill before working in its area.", "inputSchema": obj(map[string]any{}), "annotations": ro},
		map[string]any{"name": "rangka_skill", "title": "Load a skill", "description": "One skill's SKILL.md instructions and the list of its other files.", "inputSchema": obj(map[string]any{"name": strp("skill name, e.g. rangka-compose")}, "name"), "annotations": ro},
		map[string]any{"name": "rangka_skill_file", "title": "Read a skill file", "description": "One file of a skill (a reference), by its path inside the skill.", "inputSchema": obj(map[string]any{"name": strp("skill name"), "path": strp("path inside the skill, e.g. references/apps.md")}, "name", "path"), "annotations": ro},
		map[string]any{"name": "rangka_approve", "title": "Approve or reject", "description": "Decide an approval request. Needs a person (browser session): agent and API-token callers get human_required. A reject needs a reason.",
			"inputSchema": obj(map[string]any{"id": strp("approval id (apr_…)"), "decision": map[string]any{"enum": []string{"approve", "reject"}}, "reason": strp("why (required for reject)")}, "id", "decision"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "openWorldHint": false}},
		map[string]any{"name": "rangka_transitions", "title": "Transitions of a record", "description": "The workflow transitions the caller may run on a record now (contract 0107): name, label, to, fields the transition may set, require (fields that must be filled), and held (it waits for approval). Needs read permission on the record.",
			"inputSchema": obj(map[string]any{"model": strp("model name"), "name": strp("record name")}, "model", "name"), "annotations": ro},
		map[string]any{"name": "rangka_transition", "title": "Run a transition", "description": "Move a record along its workflow (contract 0107): the same checks as the button in the app (state, role, condition, fields, grants). Answers the record, or held: true with the approval request when the transition waits for approval. Needs a person's grants; the embedded assistant cannot call it.",
			"inputSchema": obj(map[string]any{"model": strp("model name"), "name": strp("record name"), "transition": strp("transition name, from rangka_transitions"),
				"values": map[string]any{"type": "object", "description": "fields to set, only those the transition lists in fields"}}, "model", "name", "transition"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "openWorldHint": false}},
	}
}

// approvalItem is a request as MCP shows it: the stored fields plus whether the caller may decide it now.
func approvalItem(a engine.Actor, ap *store.Approval) map[string]any {
	b, _ := json.Marshal(ap)
	out := map[string]any{}
	json.Unmarshal(b, &out)
	if ap.Label == nil {
		out["label"] = map[string]any{}
	}
	out["can_decide"] = engine.CanDecide(a, ap)
	return out
}

func sarg(args map[string]any, k string) string {
	if v, ok := args[k].(string); ok {
		return v
	}
	return ""
}

// versionCursor reads the before cursor of rangka_record_versions ("" = from the newest).
func versionCursor(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0, &engine.StatusError{Status: 400, Code: "bad_request", Msg: "before must be the next of the previous page"}
	}
	return n, nil
}

// larg reads a list of strings, or one comma-separated string.
func larg(args map[string]any, k string) []string {
	switch v := args[k].(type) {
	case string:
		return engine.ParsePivotSpec(v, "", "").Rows
	case []any:
		var out []string
		for _, x := range v {
			if s, ok := x.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func iarg(args map[string]any, k string) int {
	if v, ok := args[k].(float64); ok {
		return int(v)
	}
	return 0
}

// virtualRefused are the tools that act on one record beyond reading it, refused on a virtual model (true: a write).
var virtualRefused = map[string]bool{"rangka_comment_add": true, "rangka_assign": true, "rangka_follow": true, "rangka_tags_set": true,
	"rangka_remind": true, "rangka_transition": true, "rangka_comments": false, "rangka_transitions": false, "rangka_links": false,
	"rangka_record_versions": false, "rangka_record_timeline": false}

func (h *Handler) call(ctx context.Context, c *Caller, name string, args map[string]any) (any, error) {
	e := h.Engine()
	if c.Source.Via != "" {
		ctx = engine.WithSource(ctx, c.Source)
	}
	if w, ok := virtualRefused[name]; ok { // contract 0157 §5: a virtual record keeps nothing and takes no write
		if err := e.VirtualRefusal(sarg(args, "model"), w); err != nil {
			return nil, err
		}
	}
	switch name {
	case "rangka_meta":
		return h.Meta(ctx, c.Actor)
	case "rangka_get_file":
		return h.File(ctx, sarg(args, "path"))
	case "rangka_query":
		limit := iarg(args, "limit")
		if limit == 0 {
			limit = 50
		}
		opts := engine.ListOpts{Filter: sarg(args, "filter"), Sort: sarg(args, "sort"), Limit: limit, Tag: sarg(args, "tag"),
			DescendantsOf: sarg(args, "descendants_of"), AncestorsOf: sarg(args, "ancestors_of")}
		var view *engine.ViewOut
		if id := sarg(args, "view"); id != "" {
			var err error
			if opts, view, err = e.ApplyView(ctx, c.Actor, sarg(args, "model"), id, opts, iarg(args, "limit") > 0); err != nil {
				return nil, err
			}
		}
		rows, total, err := e.List(ctx, c.Actor, sarg(args, "model"), opts)
		if err != nil {
			return nil, err
		}
		if err := e.RecordAccess(ctx, c.Actor, engine.Access{Action: "list", Model: sarg(args, "model"),
			Data: map[string]any{"rows": len(rows), "total": total, "filter": sarg(args, "filter"), "view": sarg(args, "view")}}); err != nil {
			return nil, err
		}
		out := map[string]any{"data": rows, "total": total}
		if view != nil {
			out["view"] = map[string]any{"id": view.ID, "name": view.Name, "columns": view.Columns, "problems": view.Problems}
		}
		return out, nil
	case "rangka_views":
		return e.ListViews(ctx, c.Actor, sarg(args, "model"))
	case "rangka_schedules":
		return e.ListSchedules(ctx, c.Actor)
	case "rangka_get_record":
		if model := sarg(args, "model"); e.IsSingle(model) && sarg(args, "name") == model { // contract 0112 §5: defaults before the first save
			rec, saved, err := e.Single(ctx, c.Actor, model)
			if err == nil && saved {
				name, _ := rec["name"].(string)
				err = e.RecordAccess(ctx, c.Actor, engine.Access{Action: "view", Model: model, Name: name})
			}
			if err != nil {
				return nil, err
			}
			return rec, nil
		}
		rec, err := e.GetShared(ctx, c.Actor, sarg(args, "model"), sarg(args, "name")) // a share too (contract 0151 §4.2)
		if err == nil {
			err = e.RecordAccess(ctx, c.Actor, engine.Access{Action: "view", Model: sarg(args, "model"), Name: sarg(args, "name")})
		}
		if err != nil {
			return nil, err
		}
		return rec, nil
	case "rangka_record_versions":
		before, err := versionCursor(sarg(args, "before"))
		if err != nil {
			return nil, err
		}
		page, err := e.Versions(ctx, c.Actor, sarg(args, "model"), sarg(args, "name"), before, iarg(args, "limit"))
		if err == nil {
			err = e.RecordAccess(ctx, c.Actor, engine.Access{Action: "view", What: "versions", Model: sarg(args, "model"), Name: sarg(args, "name")})
		}
		if err != nil {
			return nil, err
		}
		return page, nil
	case "rangka_links":
		groups, err := e.Links(ctx, c.Actor, sarg(args, "model"), sarg(args, "name"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"data": groups}, nil
	case "rangka_trash":
		if uid := sarg(args, "uid"); uid != "" {
			item, err := e.TrashGet(ctx, c.Actor, sarg(args, "model"), uid)
			if err == nil {
				err = e.RecordAccess(ctx, c.Actor, engine.Access{Action: "view", What: "trash", Model: sarg(args, "model"), Name: item.Name})
			}
			if err != nil {
				return nil, err
			}
			return item, nil
		}
		before, err := versionCursor(sarg(args, "before"))
		if err != nil {
			return nil, err
		}
		return e.TrashList(ctx, c.Actor, engine.TrashQuery{Model: sarg(args, "model"), Q: sarg(args, "q"), Before: before, Limit: iarg(args, "limit")})
	case "rangka_record_timeline":
		page, err := e.Timeline(ctx, c.Actor, sarg(args, "model"), sarg(args, "name"), engine.TimelineOpts{Limit: iarg(args, "limit"), Before: sarg(args, "before"), User: c.UserID})
		if err == nil {
			err = e.RecordAccess(ctx, c.Actor, engine.Access{Action: "view", What: "timeline", Model: sarg(args, "model"), Name: sarg(args, "name")})
		}
		if err != nil {
			return nil, err
		}
		return page, nil
	case "rangka_dashboard":
		name := sarg(args, "name")
		d, _, reg, err := e.DashboardWith(ctx, c.Actor, name, engine.DashFilter{Period: iarg(args, "period"), From: sarg(args, "from"), To: sarg(args, "to"), Outlet: sarg(args, "outlet")})
		if err == nil {
			err = e.RecordAccess(ctx, c.Actor, engine.Access{Action: "report", Dashboard: name, Models: engine.SensitiveWidgets(reg, name, d),
				Data: engine.DashAccessData(d)})
		}
		if err != nil {
			return nil, err
		}
		return d, nil
	case "rangka_pivot":
		model := sarg(args, "model")
		opts := engine.ListOpts{Filter: sarg(args, "filter"), Tag: sarg(args, "tag")}
		spec := engine.PivotSpec{Rows: larg(args, "rows"), Cols: larg(args, "cols"), Values: larg(args, "values")}
		if id := sarg(args, "view"); id != "" {
			o, view, err := e.ApplyView(ctx, c.Actor, model, id, opts, true)
			if err != nil {
				return nil, err
			}
			opts = o
			if spec.Empty() {
				spec = view.Pivot
			}
		}
		res, err := e.Pivot(ctx, c.Actor, model, opts, spec)
		if err == nil {
			err = e.RecordAccess(ctx, c.Actor, engine.Access{Action: "report", Model: model, What: "pivot",
				Data: map[string]any{"pivot": map[string]any{"rows": spec.Rows, "cols": spec.Cols, "values": spec.Values}, "filter": sarg(args, "filter"), "view": sarg(args, "view")}})
		}
		if err != nil {
			return nil, err
		}
		return res, nil
	case "rangka_report":
		name := sarg(args, "name")
		if name == "" {
			return map[string]any{"data": e.Reports(c.Actor)}, nil
		}
		r, err := e.Report(c.Actor, name)
		if err != nil {
			return nil, err
		}
		var res any
		data := map[string]any{}
		if r.Type == "pivot" {
			res, err = e.RunPivotReport(ctx, c.Actor, r, engine.ListOpts{})
		} else {
			params := map[string]string{}
			if m, ok := args["params"].(map[string]any); ok {
				for k, v := range m {
					params[k] = fmt.Sprint(v)
				}
				data["params"] = m
			}
			res, err = e.RunQueryReport(ctx, c.Actor, r, params)
		}
		if err == nil {
			err = e.RecordAccess(ctx, c.Actor, engine.Access{Action: "report", Report: r.Name, Models: engine.SensitiveModels(e.Reg(), r.ReadModels()), Data: data})
		}
		if err != nil {
			return nil, err
		}
		return res, nil
	case "rangka_system_status":
		return h.Status(ctx, c.Actor.Org), nil
	case "rangka_catalogue":
		if h.Catalogue == nil {
			return nil, errors.New("no catalogue on this server")
		}
		out := h.Catalogue()
		if c.AppKey {
			out = appKeyCatalogue(c, out)
		}
		return out, nil
	case "rangka_packages":
		if h.Packages == nil {
			return nil, errors.New("no packages on this server")
		}
		return h.Packages(ctx, c.Actor, c.Change.Human || c.Change.Assistant)
	case "rangka_scripts":
		if h.Scripts == nil {
			return nil, errors.New("no scripts on this server")
		}
		return h.Scripts(ctx, c.Actor, c.Change.Human || c.Change.Assistant)
	case "rangka_patches":
		if h.Patches == nil {
			return nil, errors.New("no data patches on this server")
		}
		return h.Patches(ctx, c.Actor, c.Change.Human || c.Change.Assistant)
	case "rangka_onboarding":
		if h.Onboarding == nil {
			return nil, errors.New("no onboarding on this server")
		}
		return h.Onboarding(ctx, c.Actor)
	case "rangka_skills":
		list := []any{}
		for _, sk := range h.library().Skills {
			list = append(list, map[string]any{"name": sk.Name, "description": sk.Description, "source": sk.Source})
		}
		return map[string]any{"skills": list}, nil
	case "rangka_skill":
		sk := h.library().Get(sarg(args, "name"))
		if sk == nil {
			return nil, fmt.Errorf("no skill %q (rangka_skills lists them)", sarg(args, "name"))
		}
		files := sk.Served()
		return map[string]any{"name": sk.Name, "description": sk.Description, "metadata": sk.Metadata, "source": sk.Source, "instructions": sk.Body, "files": files}, nil
	case "rangka_skill_file":
		sk := h.library().Get(sarg(args, "name"))
		if sk == nil {
			return nil, fmt.Errorf("no skill %q (rangka_skills lists them)", sarg(args, "name"))
		}
		text, err := sk.ReadFile(sarg(args, "path"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"name": sk.Name, "path": sarg(args, "path"), "text": text}, nil
	case "rangka_changeset_propose":
		a := c.Change
		a.Kind = "ai" // proposals through MCP come from an agent unless the arguments name another author
		body := map[string]any{"title": args["title"], "ops": args["ops"]}
		if r, ok := args["reason"]; ok {
			body["reason"] = r
		}
		if au, ok := args["author"]; ok {
			body["author"] = au
		}
		if org, ok := args["org"]; ok {
			body["org"] = org // checked against the caller's organisation (org_mismatch)
		}
		return h.Changes.Propose(ctx, a, body)
	case "rangka_changeset_validate":
		return h.Changes.Validate(ctx, c.Change, sarg(args, "id"))
	case "rangka_changeset_preview":
		return h.Changes.Preview(ctx, c.Change, sarg(args, "id"))
	case "rangka_changeset_status":
		return h.Changes.Get(ctx, c.Change.Org, sarg(args, "id"))
	case "rangka_approvals_list":
		rows, total, err := e.ListApprovals(ctx, c.Actor, store.ApprovalFilter{State: sarg(args, "state"), Model: sarg(args, "model"), Name: sarg(args, "name"), Limit: 50})
		if err != nil {
			return nil, err
		}
		items := make([]map[string]any, 0, len(rows))
		for i := range rows {
			items = append(items, approvalItem(c.Actor, &rows[i]))
		}
		return map[string]any{"data": items, "total": total}, nil
	case "rangka_notices":
		if h.Notices == nil {
			return map[string]any{"data": []any{}, "unread": 0}, nil
		}
		unread, _ := args["unread"].(bool)
		return h.Notices(ctx, c.Actor, c.UserID, unread)
	case "rangka_comments":
		return e.ListComments(ctx, c.Actor, sarg(args, "model"), sarg(args, "name"), 50, sarg(args, "before"))
	case "rangka_comment_add":
		return e.AddComment(ctx, c.Actor, sarg(args, "model"), sarg(args, "name"), sarg(args, "body"), engine.CommentOpts{Assistant: c.Change.Assistant})
	case "rangka_tasks":
		return e.MyTasks(ctx, c.Actor, sarg(args, "state"), 50, 0)
	case "rangka_assign":
		in := engine.AssignInput{DueOn: sarg(args, "due_on"), Note: sarg(args, "note")}
		list, _ := args["assignees"].([]any)
		for _, v := range list {
			n, ok := v.(float64)
			if !ok || n != float64(int64(n)) {
				return nil, &engine.StatusError{Status: 400, Code: "bad_json", Msg: "assignees must be member ids (integers)"}
			}
			in.Assignees = append(in.Assignees, int64(n))
		}
		return e.Assign(ctx, c.Actor, sarg(args, "model"), sarg(args, "name"), in, engine.AssignOpts{Assistant: c.Change.Assistant})
	case "rangka_task_done":
		return e.CloseAssignment(ctx, c.Actor, sarg(args, "model"), sarg(args, "name"), sarg(args, "id"), true)
	case "rangka_repeats":
		return e.ListRepeats(ctx, c.Actor)
	case "rangka_reminders":
		return e.MyReminders(ctx, c.Actor, sarg(args, "state"), 50, 0)
	case "rangka_remind":
		wa, _ := args["whatsapp"].(bool)
		return e.SetReminder(ctx, c.Actor, sarg(args, "model"), sarg(args, "name"), engine.ReminderInput{At: sarg(args, "at"), Note: sarg(args, "note"), WhatsApp: wa})
	case "rangka_shared": // contract 0151 §5
		return e.SharedWithMe(ctx, c.Actor, 50, 0)
	case "rangka_follow":
		on, ok := args["follow"].(bool)
		if !ok {
			return nil, &engine.StatusError{Status: 400, Code: "bad_json", Msg: "follow must be true or false"}
		}
		return e.SetFollow(ctx, c.Actor, sarg(args, "model"), sarg(args, "name"), on)
	case "rangka_tags_set":
		list, ok := args["tags"].([]any)
		if !ok {
			return nil, &engine.StatusError{Status: 400, Code: "bad_json", Msg: "tags must be a list of labels"}
		}
		tags := make([]string, 0, len(list))
		for _, v := range list {
			s, ok := v.(string)
			if !ok {
				return nil, &engine.StatusError{Status: 400, Code: "bad_json", Msg: "tags must be a list of labels"}
			}
			tags = append(tags, s)
		}
		return e.SetTags(ctx, c.Actor, sarg(args, "model"), sarg(args, "name"), tags)
	case "rangka_message_preview":
		in := engine.MessagePreviewInput{Record: sarg(args, "record"), Subject: meta.MessageText(args["subject"]), Body: meta.MessageText(args["body"]),
			Language: sarg(args, "language")}
		p, err := e.PreviewMessage(ctx, c.Actor, sarg(args, "name"), in)
		if err == nil {
			err = e.RecordAccess(ctx, c.Actor, engine.PreviewAccess(p))
		}
		if err != nil {
			return nil, err
		}
		return p, nil
	case "rangka_transitions":
		list, err := e.Transitions(ctx, c.Actor, sarg(args, "model"), sarg(args, "name"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"data": list}, nil
	case "rangka_transition":
		values, isObject := args["values"].(map[string]any)
		if v, sent := args["values"]; sent && v != nil && !isObject { // as REST answers it
			return nil, &engine.StatusError{Status: 400, Code: "bad_json", Msg: "values must be an object of field: value"}
		}
		res, err := e.Transition(ctx, c.Actor, sarg(args, "model"), sarg(args, "name"), sarg(args, "transition"), values)
		if err != nil {
			return nil, err
		}
		out := map[string]any{"record": res.Record, "held": len(res.Held) > 0}
		if len(res.Warnings) > 0 {
			out["warnings"] = res.Warnings
		}
		if len(res.Held) > 0 {
			items := make([]map[string]any, 0, len(res.Held))
			for i := range res.Held {
				items = append(items, approvalItem(c.Actor, &res.Held[i]))
			}
			out["approvals"] = items
		}
		return out, nil
	case "rangka_approve":
		var d *engine.Decision
		var err error
		switch sarg(args, "decision") {
		case "approve":
			d, err = e.Approve(ctx, c.Actor, sarg(args, "id"))
		case "reject":
			d, err = e.Reject(ctx, c.Actor, sarg(args, "id"), sarg(args, "reason"))
		default:
			return nil, &engine.StatusError{Status: 400, Code: "bad_request", Msg: "decision must be approve or reject"}
		}
		if err != nil {
			return nil, err
		}
		out := map[string]any{"approval": approvalItem(c.Actor, &d.Approval)}
		if d.Record != nil {
			out["record"] = d.Record
		}
		if d.Action != nil {
			out["action"] = d.Action
		}
		if d.Flow != nil {
			out["flow"] = d.Flow
		}
		return out, nil
	}
	return nil, fmt.Errorf("%w %s", errUnknownTool, name)
}

// RequireScope is used by the API to accept OIDC and assistant tokens on /mcp only with the rangka.mcp scope. An
// assistant token (Via "ai") may instead carry the assistant scope, which is its MCP credential; that scope opens
// /mcp for no other principal, so an OIDC client given it still needs rangka.mcp (contract 0045 §3).
func RequireScope(p *auth.Principal) bool {
	if p == nil {
		return false
	}
	if p.Via != "oidc" && p.Via != "ai" {
		return true
	}
	for _, s := range splitFields(p.Scope) {
		if s == "rangka.mcp" || (s == auth.ScopeAssistant && p.Via == "ai") {
			return true
		}
	}
	return false
}

func splitFields(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == ' ' {
			if cur != "" {
				out = append(out, cur)
			}
			cur = ""
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

// library returns the served skills, the embedded platform ones when the server was given none.
func (h *Handler) library() *skills.Library {
	if h.Skills != nil {
		if l := h.Skills(); l != nil {
			return l
		}
	}
	return skills.Load("", "")
}

// ImpersonationReadOnlyMessage refuses a tool that is not read only while viewing the app as a member (contract 0152
// §4.2).
const ImpersonationReadOnlyMessage = "Saat melihat sebagai anggota, MCP hanya untuk membaca."

// readOnlyTools keeps the tools annotated readOnlyHint.
func readOnlyTools(list []any) []any {
	kept := []any{}
	for _, t := range list {
		if m, ok := t.(map[string]any); ok {
			if a, ok := m["annotations"].(map[string]any); ok && a["readOnlyHint"] == true {
				kept = append(kept, t)
			}
		}
	}
	return kept
}

// readOnlyTool reports whether the tool name is annotated readOnlyHint.
func readOnlyTool(name string) bool {
	for _, t := range readOnlyTools(tools()) {
		if t.(map[string]any)["name"] == name {
			return true
		}
	}
	return false
}
