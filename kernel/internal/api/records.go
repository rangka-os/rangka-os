package api

import (
	"net/http"
	"strconv"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
)

func (s *Server) listRecords(w http.ResponseWriter, r *http.Request, c *caller) {
	if s.Engine.IsSingle(r.PathValue("model")) { // contract 0112 §5: a single model answers its one record
		s.getSingle(w, r, c)
		return
	}
	opts, _, ok := s.withView(w, r, c, listOptsOf(r), true)
	if !ok {
		return
	}
	rows, total, err := s.Engine.List(r.Context(), c.actor, r.PathValue("model"), opts)
	if err != nil {
		fail(w, err)
		return
	}
	q := r.URL.Query()
	if !s.access(w, r, c, engine.Access{Action: "list", Model: r.PathValue("model"),
		Data: map[string]any{"rows": len(rows), "total": total, "filter": q.Get("filter"), "q": q.Get("q"), "view": q.Get("view")}}) {
		return
	}
	out := map[string]any{"data": rows, "total": total}
	if q.Get("tags") == "1" || q.Get("tags") == "true" { // the page's tags (contract 0151 §3)
		tags, err := s.Engine.TagsOfRows(r.Context(), c.actor, r.PathValue("model"), rows)
		if err != nil {
			fail(w, err)
			return
		}
		out["tags"] = tags
	}
	writeJSON(w, 200, out)
}

// aggregateRecords answers GET /api/v1/aggregate/{model}: totals and group summaries over the rows the list
// matches for the same q and filter (contract 0018).
func (s *Server) aggregateRecords(w http.ResponseWriter, r *http.Request, c *caller) {
	q := r.URL.Query()
	fn := q.Get("fn")
	if fn == "" {
		fn = "count"
	}
	fns, err := engine.ParseAggFns(fn)
	if err != nil {
		fail(w, err)
		return
	}
	opts, _, ok := s.withView(w, r, c, engine.ListOpts{Filter: q.Get("filter"), Q: q.Get("q"), AssignedTo: q.Get("assigned_to"), Tag: q.Get("tag"),
		DescendantsOf: q.Get("descendants_of"), AncestorsOf: q.Get("ancestors_of")}, false)
	if !ok {
		return
	}
	aggregate := s.Engine.Aggregate
	if q.Get("rollup") == "1" || q.Get("rollup") == "true" { // contract 0112 §4: totals rolled up a tree
		aggregate = s.Engine.AggregateTree
	}
	res, err := aggregate(r.Context(), c.actor, r.PathValue("model"), opts, q.Get("group"), fns)
	if err != nil {
		fail(w, err)
		return
	}
	if !s.access(w, r, c, engine.Access{Action: "report", Model: r.PathValue("model"),
		Data: map[string]any{"fn": fn, "group": q.Get("group"), "filter": q.Get("filter"), "q": q.Get("q")}}) {
		return
	}
	writeJSON(w, 200, res)
}

// listOptsOf reads the list query parameters.
func listOptsOf(r *http.Request) engine.ListOpts {
	q := r.URL.Query()
	return engine.ListOpts{
		Filter: q.Get("filter"), Sort: q.Get("sort"), Limit: intParam(r, "limit", 50), Offset: intParam(r, "offset", 0), Q: q.Get("q"),
		Children:      q.Get("children") == "1" || q.Get("children") == "true",
		AssignedTo:    q.Get("assigned_to"), // contract 0113 §7
		Tag:           q.Get("tag"),         // contract 0151 §3
		DescendantsOf: q.Get("descendants_of"), AncestorsOf: q.Get("ancestors_of"),
	}
}

// getSingle answers GET /api/v1/r/{model} of a single (settings) model (contract 0112 §5): its one record, or before
// the first save the record as a save would start it, with _unsaved: true.
func (s *Server) getSingle(w http.ResponseWriter, r *http.Request, c *caller) {
	rec, saved, err := s.Engine.Single(r.Context(), c.actor, r.PathValue("model"))
	if err != nil {
		fail(w, err)
		return
	}
	if name, _ := rec["name"].(string); saved && !s.access(w, r, c, engine.Access{Action: "view", Model: r.PathValue("model"), Name: name}) {
		return
	}
	out := map[string]any{}
	for k, v := range rec {
		out[k] = v
	}
	if !saved {
		out["_unsaved"] = true
	}
	writeJSON(w, 200, out)
}

// putSingle answers PUT /api/v1/r/{model} of a single (settings) model (contract 0112 §5): the first save creates
// its record (201), later ones update it (200).
func (s *Server) putSingle(w http.ResponseWriter, r *http.Request, c *caller) {
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	res, created, err := s.Engine.PutSingle(r.Context(), c.actor, r.PathValue("model"), body)
	if err != nil {
		fail(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, recordOut(res))
}

func (s *Server) createRecord(w http.ResponseWriter, r *http.Request, c *caller) {
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	res, err := s.Engine.Create(r.Context(), c.actor, r.PathValue("model"), body)
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Location", "/api/v1/r/"+r.PathValue("model")+"/"+res.Record["name"].(string))
	writeJSON(w, http.StatusCreated, recordOut(res))
}

// computeRecord answers the record as the model would save it, without saving (contract 0034).
func (s *Server) computeRecord(w http.ResponseWriter, r *http.Request, c *caller) {
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	res, err := s.Engine.Compute(r.Context(), c.actor, r.PathValue("model"), body)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// listVersions answers GET /api/v1/r/{model}/{name}/versions: the record's history for the caller (contract 0101
// §7), newest first, ?limit= (1-100) and ?before=<next of the previous page>.
func (s *Server) listVersions(w http.ResponseWriter, r *http.Request, c *caller) {
	before, ok := versionCursor(w, r)
	if !ok {
		return
	}
	page, err := s.Engine.Versions(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"), before, intParam(r, "limit", 50))
	if err != nil {
		fail(w, err)
		return
	}
	if !s.access(w, r, c, engine.Access{Action: "view", What: "versions", Model: r.PathValue("model"), Name: r.PathValue("name")}) {
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// recordTimeline answers GET /api/v1/r/{model}/{name}/timeline?limit=&before= (contract 0105 §4): the record's
// entries newest first, each filtered by its source's rule; notices are the caller's own (none for a token minted for
// the member API or the host's secrets, which hold no inbox).
func (s *Server) recordTimeline(w http.ResponseWriter, r *http.Request, c *caller) {
	user := inboxUser(c.p)
	page, err := s.Engine.Timeline(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"),
		engine.TimelineOpts{Limit: intParam(r, "limit", engine.TimelineDefaultLimit), Before: r.URL.Query().Get("before"), User: user})
	if err != nil {
		fail(w, err)
		return
	}
	if !s.access(w, r, c, engine.Access{Action: "view", What: "timeline", Model: r.PathValue("model"), Name: r.PathValue("name")}) {
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// versionCursor reads ?before= of a history page (0 when absent); ok false after a 400.
func versionCursor(w http.ResponseWriter, r *http.Request) (int64, bool) {
	b := r.URL.Query().Get("before")
	if b == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(b, 10, 64)
	if err != nil || n <= 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "before must be the next of the previous page")
		return 0, false
	}
	return n, true
}

// listIncarnations answers GET /api/v1/versions/{model}?name=: the owner's list of the record incarnations ever called
// name, deleted ones included (contract 0101 §7a).
func (s *Server) listIncarnations(w http.ResponseWriter, r *http.Request, c *caller) {
	name := r.URL.Query().Get("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "name is required")
		return
	}
	list, err := s.Engine.Incarnations(r.Context(), c.actor, r.PathValue("model"), name)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

// versionsByUID answers GET /api/v1/versions/{model}/{uid}: the owner's view of one incarnation's history.
func (s *Server) versionsByUID(w http.ResponseWriter, r *http.Request, c *caller) {
	before, ok := versionCursor(w, r)
	if !ok {
		return
	}
	page, err := s.Engine.VersionsByUID(r.Context(), c.actor, r.PathValue("model"), r.PathValue("uid"), before, intParam(r, "limit", 50))
	if err != nil {
		fail(w, err)
		return
	}
	if !s.access(w, r, c, engine.Access{Action: "view", What: "versions", Model: r.PathValue("model"), Name: r.PathValue("uid")}) {
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// eraseVersions answers DELETE /api/v1/versions/{model}/{uid}: the owner erases one incarnation's history, audited
// (contract 0101 §10a).
func (s *Server) eraseVersions(w http.ResponseWriter, r *http.Request, c *caller) {
	if !c.p.Human() { // a browser session: not a token, a paired device or a cashier PIN session
		writeError(w, http.StatusForbidden, "human_required", "Menghapus riwayat hanya bisa dilakukan pemilik lewat aplikasi")
		return
	}
	n, err := s.Engine.EraseVersions(r.Context(), c.actor, r.PathValue("model"), r.PathValue("uid"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"erased": n})
}

func (s *Server) getRecord(w http.ResponseWriter, r *http.Request, c *caller) {
	// a live share of exactly this record lets a person read it whom their role refuses (contract 0151 §4.2)
	rec, err := s.Engine.GetShared(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	if !s.access(w, r, c, engine.Access{Action: "view", Model: r.PathValue("model"), Name: r.PathValue("name")}) {
		return
	}
	writeJSON(w, 200, rec)
}

// recordLinks answers which records link a record, per linking model and field, counted as the caller sees them
// (contract 0106 §7).
func (s *Server) recordLinks(w http.ResponseWriter, r *http.Request, c *caller) {
	groups, err := s.Engine.Links(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"data": groups})
}

func (s *Server) patchRecord(w http.ResponseWriter, r *http.Request, c *caller) {
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	// _if: {field: value} makes the update conditional (contract 0030 §2): 409 precondition_failed on a mismatch
	expect, hasIf := body["_if"].(map[string]any)
	if _, present := body["_if"]; present && !hasIf {
		writeError(w, http.StatusBadRequest, "bad_json", "_if must be an object of field: value")
		return
	}
	delete(body, "_if")
	res, err := s.Engine.UpdateIf(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"), body, expect)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, recordOut(res))
}

func (s *Server) deleteRecord(w http.ResponseWriter, r *http.Request, c *caller) {
	model, name := r.PathValue("model"), r.PathValue("name")
	gone, err := s.Engine.DeleteRecord(r.Context(), c.actor, model, name)
	if err != nil {
		fail(w, err)
		return
	}
	// a record in Sampah keeps its attachments until it is purged (contract 0104 §3); one deleted for good (its own
	// model without a bin, or a record its delete cascaded to, contract 0106 §4) loses them now
	for _, g := range gone {
		s.removeRecordAttachments(r.Context(), c.actor.Org, g.Model, g.Name)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) lifecycle(w http.ResponseWriter, r *http.Request, c *caller) {
	model, name := r.PathValue("model"), r.PathValue("name")
	var res *engine.Result
	var err error
	merged := false
	switch r.PathValue("verb") {
	case "submit":
		body, ok := readObject(w, r)
		if !ok {
			return
		}
		force, _ := body["force"].(bool)
		res, err = s.Engine.Submit(r.Context(), c.actor, model, name, force)
	case "transition":
		s.transitionRecord(w, r, c)
		return
	case "rename": // contract 0124 §2: {name, merge?}
		body, ok := readObject(w, r)
		if !ok {
			return
		}
		to, isStr := body["name"].(string)
		if !isStr {
			writeError(w, http.StatusBadRequest, "bad_request", "name is required: the record's new name")
			return
		}
		merge, isBool := body["merge"].(bool)
		if v, present := body["merge"]; present && v != nil && !isBool {
			writeError(w, http.StatusBadRequest, "bad_request", "merge must be true or false")
			return
		}
		res, err = s.Engine.Rename(r.Context(), c.actor, model, name, to, merge)
		merged = merge
	case "cancel":
		res, err = s.Engine.Cancel(r.Context(), c.actor, model, name)
	case "amend":
		res, err = s.Engine.Amend(r.Context(), c.actor, model, name)
		if err == nil {
			writeJSON(w, http.StatusCreated, recordOut(res))
			return
		}
	default:
		writeError(w, 404, "not_found", "unknown operation "+r.PathValue("verb")+" (submit, cancel, amend, rename, actions/<name>)")
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	if res.Held {
		writeHeld(w, c.actor, res.Approvals, res.Record)
		return
	}
	// a merge answers the target record, which the caller may not have opened (contract 0123 x 0124)
	if merged {
		if to, _ := res.Record["name"].(string); !s.access(w, r, c, engine.Access{Action: "view", Model: model, Name: to, What: "merge",
			Data: map[string]any{"merged": name}}) {
			return
		}
	}
	writeJSON(w, 200, recordOut(res))
}

// transitionRecord answers POST /api/v1/r/{model}/{name}/transition with {transition, values?} (contract 0107 §6):
// the record on 200 (with _warnings, as a save), the held request on 202 (as a held submit), the engine's refusals
// through fail.
func (s *Server) transitionRecord(w http.ResponseWriter, r *http.Request, c *caller) {
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	name, _ := body["transition"].(string)
	if name == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "transition is required")
		return
	}
	values, hasValues := body["values"].(map[string]any)
	if _, present := body["values"]; present && body["values"] != nil && !hasValues {
		writeError(w, http.StatusBadRequest, "bad_json", "values must be an object of field: value")
		return
	}
	res, err := s.Engine.Transition(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"), name, values)
	if err != nil {
		fail(w, err)
		return
	}
	if len(res.Held) > 0 {
		writeHeld(w, c.actor, res.Held, res.Record)
		return
	}
	writeJSON(w, 200, recordOut(&engine.Result{Record: res.Record, Warnings: res.Warnings}))
}

// recordTransitions answers GET /api/v1/r/{model}/{name}/transitions: what the caller may run on the record now.
func (s *Server) recordTransitions(w http.ResponseWriter, r *http.Request, c *caller) {
	list, err := s.Engine.Transitions(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"data": list})
}

func (s *Server) runAction(w http.ResponseWriter, r *http.Request, c *caller) {
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	out, err := s.Engine.RunAction(r.Context(), c.actor, r.PathValue("model"), r.PathValue("name"), r.PathValue("action"), body, engine.ActionOpts{})
	if err != nil {
		fail(w, err)
		return
	}
	if out.Queued {
		w.Header().Set("Location", "/api/v1/system/jobs/"+strconv.FormatInt(out.JobID, 10))
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": out.JobID, "status": "queued"})
		return
	}
	if out.Held {
		writeHeld(w, c.actor, out.Approvals, out.Record)
		return
	}
	if out.Flow != nil && out.Flow.WaitingCall != 0 { // a flow action still waiting for a call's answer (contract 0139 §5)
		w.Header().Set("Location", "/api/v1/system/jobs/"+strconv.FormatInt(out.Flow.WaitingCall, 10))
		writeJSON(w, http.StatusAccepted, out.Result)
		return
	}
	writeJSON(w, 200, out.Result)
}

// dashFilter reads a dashboard's filters from the query (contract 0122 §4): period, from, to, outlet.
func dashFilter(r *http.Request) engine.DashFilter {
	q := r.URL.Query()
	return engine.DashFilter{Period: intParam(r, "period", 0), From: q.Get("from"), To: q.Get("to"), Outlet: q.Get("outlet")}
}

func (s *Server) getDashboard(w http.ResponseWriter, r *http.Request, c *caller) {
	name := r.PathValue("name")
	d, cached, reg, err := s.Engine.DashboardWith(r.Context(), c.actor, name, dashFilter(r))
	if err != nil {
		fail(w, err)
		return
	}
	if !s.access(w, r, c, engine.Access{Action: "report", Dashboard: name, Models: engine.SensitiveWidgets(reg, name, d),
		Data: engine.DashAccessData(d)}) {
		return
	}
	if cached {
		w.Header().Set("X-Cache", "hit")
	} else {
		w.Header().Set("X-Cache", "miss")
	}
	writeJSON(w, 200, d)
}

// runFlow runs a flow now (an event flow with the request body as its event).
func (s *Server) runFlow(w http.ResponseWriter, r *http.Request, c *caller) {
	body, ok := readObject(w, r)
	if !ok {
		return
	}
	event, _ := body["event"].(map[string]any)
	if event == nil {
		event = body
	}
	res, err := s.Engine.RunFlow(r.Context(), c.actor, r.PathValue("name"), event)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, res)
}

// access records a read of sensitive data before the answer leaves (contract 0123 §2); false after answering 500
// audit_failed when it could not be recorded.
func (s *Server) access(w http.ResponseWriter, r *http.Request, c *caller, x engine.Access) bool {
	if err := s.Engine.RecordAccess(r.Context(), c.actor, x); err != nil {
		fail(w, err)
		return false
	}
	return true
}
