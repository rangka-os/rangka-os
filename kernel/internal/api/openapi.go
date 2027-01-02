package api

import (
	"math/big"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// openAPI is GET /api/v1/openapi.json (contracts 0106 §6, 0133): an OpenAPI 3.1 document of the data API, generated
// from the installed models, actions and flows and limited to what the caller may do. The document differs per
// caller, so it is never cached.
func (s *Server) openAPI(w http.ResponseWriter, r *http.Request, c *caller) {
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, s.callerOpenAPI(c))
}

// callerOpenAPI is the document for c: its role, and for an integration key its scopes and the routes a key reaches.
func (s *Server) callerOpenAPI(c *caller) map[string]any {
	key := c.p.IsIntegrationKey()
	return BuildOpenAPI(s.Engine, c.actor, OpenAPIOpts{Key: key, ScopeOK: func(action, model string) bool {
		return !key || c.p.APIAllows(action, model)
	}})
}

// OpenAPIOpts tune BuildOpenAPI for one caller.
type OpenAPIOpts struct {
	// ScopeOK says whether an integration key's scopes allow "read" or "write" on a model; nil allows everything
	// (a person, a plain token).
	ScopeOK func(action, model string) bool
	// Key marks an integration key: the document then lists only the routes a key may call (contract 0106 §4), so no
	// flow runs and no list of a record's transitions.
	Key bool
}

// The contract the document follows, in info.x-rangka-contract.
const openAPIContract = "0133"

// BuildOpenAPI builds the document for actor a (contract 0133). A model appears when a may read it or write it; its
// schemas leave out the fields hidden from a (0027) and mark what a may not set; each operation appears only when a's
// role (and an integration key's scopes) allow it. Encoding the maps sorts their keys, so the output is stable.
func BuildOpenAPI(e *engine.Engine, a engine.Actor, opts OpenAPIOpts) map[string]any {
	if opts.ScopeOK == nil {
		opts.ScopeOK = func(string, string) bool { return true }
	}
	b := &oaBuilder{e: e, a: a, reg: e.Reg(), opts: opts, paths: map[string]any{}, schemas: sharedSchemas()}
	for _, m := range b.reg.InstalledModels() {
		if !m.IsChild { // child rows travel inside their parent
			b.model(m)
		}
	}
	if !opts.Key {
		b.flows()
		b.scripts()
	}
	sort.Slice(b.tags, func(i, j int) bool { return b.tags[i]["name"].(string) < b.tags[j]["name"].(string) })
	tags := make([]any, len(b.tags))
	for i, t := range b.tags {
		tags[i] = t
	}
	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":   "Rangka API",
			"version": "1",
			"description": "The data API of this business: its records, their lifecycle verbs, workflow transitions and actions, " +
				"totals, and its flows. The document is generated for the caller: it lists only the models, fields and operations " +
				"the caller's role (and an integration key's scopes) allow, so two callers may get different documents. " +
				"Field values follow the kernel's rules: an unset text, date, time or link field reads as \"\", an unset number as 0, " +
				"an unset json, daterange or geo field as null; a password field reads as \"\" and is only written. " + moneyNote(e.Reg(), a.Org),
			"x-rangka-contract": openAPIContract,
		},
		"servers":  []any{map[string]any{"url": "/", "description": "This kernel"}},
		"tags":     tags,
		"paths":    b.paths,
		"security": []any{map[string]any{"bearerAuth": []any{}}, map[string]any{"sessionCookie": []any{}}},
		"components": map[string]any{
			"schemas":         b.schemas,
			"parameters":      sharedParameters(),
			"responses":       sharedResponses(),
			"securitySchemes": securitySchemes(),
		},
	}
}

type oaBuilder struct {
	e       *engine.Engine
	a       engine.Actor
	reg     *meta.Registry
	opts    OpenAPIOpts
	paths   map[string]any
	schemas map[string]any
	tags    []map[string]any
}

// model adds the schemas and operations of one model a may read or write.
func (b *oaBuilder) model(m *meta.Model) {
	can := b.e.Allowed(b.a, m.Name)
	read := can["read"] && b.opts.ScopeOK("read", m.Name)
	write := b.opts.ScopeOK("write", m.Name)
	may := func(action string) bool { return write && can[action] }
	transitions := engine.PersonTransitions(b.a, m)
	anyWrite := may("create") || may("write") || may("delete") || may("rename") ||
		(m.IsSubmittable && (may("submit") || may("cancel") || may("amend"))) || (write && len(transitions) > 0)
	if !read && !anyWrite {
		return
	}
	n := m.Name
	desc := m.Label.Text()
	if desc == "" {
		desc = n
	}
	tag := map[string]any{"name": n, "description": desc}
	if m.Single {
		tag["description"] = desc + " (one record per business, contract 0112)"
	}
	b.tags = append(b.tags, tag)
	b.schemas[n] = b.recordSchema(m)
	base := "/api/v1/r/" + n
	item := base + "/{name}"
	coll, one := map[string]any{}, map[string]any{}
	if m.Single { // contract 0112 §5: GET and PUT on the model's path, no list and no record path
		if read {
			coll["get"] = b.op(n, "get", "Get the "+n+" record", "Before the first save the answer is the record a save would start "+
				"from (its defaults), with _unsaved: true.", nil, nil, ok200("The record", ref(n)), "401", "403", "429")
		}
		if may("create") || may("write") {
			b.schemas[n+"Input"] = b.inputSchema(m, true, false)
			coll["put"] = b.op(n, "put", "Save the "+n+" record", "The first save creates the record (201, the create grant); later saves "+
				"update it (200, the write grant). Leave out a field to keep its value.", []any{pref("IdempotencyKey")}, ref(n+"Input"),
				both(ok200("The record, updated", ref(n)), map[string]any{"201": map[string]any{"description": "The record, created by this first save",
					"content": jsonBody(ref(n))}}), "400", "401", "403", "409", "422", "429")
		}
	} else {
		if read {
			coll["get"] = b.op(n, "list", "List "+n+" records", "Records the caller may read, filtered, searched, sorted and paged. "+
				"Table fields are empty lists unless children=true.", b.listParams(m), nil,
				ok200("A page of records", obj(map[string]any{"data": arr(ref(n)), "total": withDesc(typ("integer"), "Matching records before paging")},
					[]string{"data", "total"})), "400", "401", "403", "429")
			one["get"] = b.op(n, "get", "Get one "+n+" record", "", []any{pref("Name")}, nil, ok200("The record", ref(n)), "401", "403", "404", "429")
		}
		if may("create") {
			b.schemas[n+"Input"] = b.inputSchema(m, false, false)
			coll["post"] = b.op(n, "create", "Create a "+n+" record", "The kernel names the record and answers it with its computed fields "+
				"and any warnings (_warnings).", []any{pref("IdempotencyKey")}, ref(n+"Input"),
				map[string]any{"201": map[string]any{"description": "The new record", "headers": map[string]any{
					"Location": map[string]any{"description": "The record's path", "schema": typ("string")}}, "content": jsonBody(ref(n))}},
				"400", "401", "403", "409", "422", "429")
		}
		if may("write") {
			b.schemas[n+"Update"] = b.inputSchema(m, false, true)
			one["patch"] = b.op(n, "update", "Update a "+n+" record", "Only the fields sent change. _if makes the update conditional "+
				"(409 precondition_failed when a field holds another value).", []any{pref("Name")}, ref(n+"Update"),
				ok200("The record", ref(n)), "400", "401", "403", "404", "409", "422", "429")
		}
		if may("delete") {
			d := "The record goes to the restore bin when its model keeps one; records linking it block the delete (409 linked) or follow it, as their link fields say."
			one["delete"] = b.op(n, "delete", "Delete a "+n+" record", d, []any{pref("Name")}, nil,
				map[string]any{"204": map[string]any{"description": "Deleted"}}, "401", "403", "404", "409", "429")
		}
	}
	if len(coll) > 0 {
		b.paths[base] = coll
	}
	if len(one) > 0 {
		b.paths[item] = one
	}
	b.verbs(m, can, write, transitions)
	if read && !m.Single {
		b.aggregate(m)
	}
}

// verbs adds the lifecycle verbs, the workflow transition and the actions of m.
func (b *oaBuilder) verbs(m *meta.Model, can map[string]bool, write bool, transitions []meta.Transition) {
	n := m.Name
	item := "/api/v1/r/" + n + "/{name}"
	may := func(action string) bool { return write && can[action] }
	verb := func(path, id, summary, desc string, body any, responses map[string]any, errs ...string) {
		b.paths[path] = map[string]any{"post": b.op(n, id, summary, desc, []any{pref("Name"), pref("IdempotencyKey")}, body, responses, errs...)}
	}
	held := map[string]any{"202": map[string]any{"$ref": "#/components/responses/Held"}}
	if m.IsSubmittable && m.Workflow == nil { // contract 0107 §2: a workflow model moves only by its transitions
		if may("submit") {
			verb(item+"/submit", "submit", "Submit a "+n+" draft", "The draft gets its number and is final. A policy may hold it for approval (202).",
				optionalBody{obj(map[string]any{"force": withDesc(typ("boolean"), "Submit despite warnings (needs_force)")}, nil)},
				both(ok200("The submitted record", ref(n)), held), "400", "401", "403", "404", "409", "422", "429")
			b.paths["/api/v1/r/"+n+"/submit"] = map[string]any{"post": b.op(n, "submit_many", "Submit several "+n+" drafts",
				"Each draft is submitted on its own, as the single submit would; one refused draft does not stop the others.", nil,
				obj(map[string]any{"names": map[string]any{"type": "array", "items": typ("string"), "minItems": 1, "maxItems": maxSubmitMany},
					"force": typ("boolean")}, []string{"names"}),
				ok200("One result per name, in the order given", ref("SubmitManyResult")), "400", "401", "403", "429")}
		}
		if may("cancel") {
			verb(item+"/cancel", "cancel", "Cancel a submitted "+n, "A policy may hold it for approval (202).", nil,
				both(ok200("The cancelled record", ref(n)), held), "401", "403", "404", "409", "422", "429")
		}
	}
	if m.IsSubmittable && may("amend") {
		verb(item+"/amend", "amend", "Amend a cancelled "+n, "A new draft copied from the cancelled record (amended_from names it).", nil,
			map[string]any{"201": map[string]any{"description": "The new draft", "content": jsonBody(ref(n))}}, "401", "403", "404", "409", "422", "429")
	}
	if may("rename") { // contract 0124 §2
		verb(item+"/rename", "rename", "Rename a "+n+" record", "Links to the record follow the new name. merge: true merges it into an existing record of that name.",
			obj(map[string]any{"name": withDesc(typ("string"), "The new name"), "merge": typ("boolean")}, []string{"name"}),
			ok200("The renamed record (the target record after a merge)", ref(n)), "400", "401", "403", "404", "409", "422", "429")
	}
	if m.Workflow != nil && write && len(transitions) > 0 { // contract 0107 §6
		names := make([]any, 0, len(transitions))
		var lines []string
		for _, t := range transitions {
			names = append(names, t.Name)
			lines = append(lines, t.Name+" ("+t.Label+"): to "+t.To)
		}
		verb(item+"/transition", "transition", "Run a workflow transition on a "+n+" record",
			"Transitions this caller may run: "+strings.Join(lines, "; ")+". values sets the transition's own fields. "+
				"A transition behind an approval answers 202.",
			obj(map[string]any{"transition": map[string]any{"type": "string", "enum": names},
				"values": withDesc(obj(nil, nil), "Values of the fields the transition asks for")}, []string{"transition"}),
			both(ok200("The record in its new state", ref(n)), held), "400", "401", "403", "404", "409", "422", "429")
	}
	if m.Workflow != nil && !b.opts.Key && can["read"] {
		b.paths[item+"/transitions"] = map[string]any{"get": b.op(n, "transitions", "List the transitions open on a "+n+" record",
			"What the caller may run on the record now.", []any{pref("Name")}, nil,
			ok200("The transitions", obj(map[string]any{"data": arr(ref("AvailableTransition"))}, []string{"data"})), "401", "403", "404", "429")}
	}
	if may("write") { // an action runs with the write grant, then its if: (contract 0110)
		for _, act := range m.Actions {
			d := "Runs the action's hook on the record. A queued action answers 202 with its job; a policy may hold it for approval (202)."
			if act.Flow != "" { // contract 0139 §5
				d = "Runs flow " + act.Flow + " with the record as its event and answers {record, flow, message}; while a call it waits on has not answered, 202 with waiting_call. A policy may hold it for approval (202)."
			}
			if act.If != "" {
				d += " Only when " + act.If + " holds on the record."
			}
			label := act.Label.Text()
			if label == "" {
				label = act.Name
			}
			verb(item+"/actions/"+act.Name, "action."+act.Name, label+" ("+n+" action)", d,
				optionalBody{withDesc(obj(nil, nil), "The action's arguments, if it takes any")},
				both(ok200("The hook's result", obj(nil, nil)), map[string]any{"202": map[string]any{"description": "Queued (job_id) or held for approval",
					"content": jsonBody(map[string]any{"oneOf": []any{ref("Queued"), ref("Held")}})}}),
				"400", "401", "403", "404", "409", "422", "429")
		}
	}
}

// aggregate adds GET /api/v1/aggregate/{model} (contract 0018; roll-up on trees, 0112 §4).
func (b *oaBuilder) aggregate(m *meta.Model) {
	params := []any{
		map[string]any{"name": "fn", "in": "query", "schema": map[string]any{"type": "string", "default": "count"},
			"description": "Comma-separated: count, sum:<field>, avg:<field>, min:<field>, max:<field>", "example": "count"},
		map[string]any{"name": "group", "in": "query", "schema": b.fieldEnum(m, false), "description": "A field to group by"},
		pref("Filter"), pref("Q"), pref("View"), pref("AssignedTo"), pref("Tag"),
	}
	if m.Tree != nil {
		params = append(params, pref("DescendantsOf"), pref("AncestorsOf"))
	}
	params = append(params, map[string]any{"name": "rollup", "in": "query", "schema": typ("boolean"),
		"description": "With group naming a link to a tree model (or name on a tree model): each group also sums the records below it"})
	b.paths["/api/v1/aggregate/"+m.Name] = map[string]any{"get": b.op(m.Name, "aggregate", "Totals of "+m.Name+" records",
		"Counts and sums over the records the list would match.", params, nil, ok200("The totals", ref("AggResult")), "400", "401", "403", "429")}
}

// flows adds POST /api/v1/flows/{flow}/run for every installed flow a may start by hand.
func (b *oaBuilder) flows() {
	names := make([]string, 0, len(b.reg.Flows))
	for n, f := range b.reg.Flows {
		if b.reg.IsInstalled(f.App) && b.e.MayRunFlow(b.a, f) {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return
	}
	sort.Strings(names)
	b.tags = append(b.tags, map[string]any{"name": "flows", "description": "Flows this caller may start by hand"})
	for _, n := range names {
		f := b.reg.Flows[n]
		label := f.Label.Text()
		if label == "" {
			label = n
		}
		var d string
		var body any = withDesc(obj(nil, nil), "The event the flow runs with (or {event: {...}})")
		switch model, ev, ok := b.e.FlowRecordEvent(b.a, f); {
		case ok:
			d = "Runs on " + f.On + ". Started by hand, the event is the stored " + model + " record the body names, read with the caller's rights " +
				"(" + ev + " event)."
			body = obj(map[string]any{"name": withDesc(typ("string"), "Name of a "+model+" record")}, nil)
		case f.On != "":
			d = "Runs on " + f.On + "; started by hand, the body is its event."
		case f.Schedule != "":
			d = "Runs on the schedule " + f.Schedule + "; started by hand, the body is its event."
		default:
			d = "Started by hand, the body is its event."
		}
		o := map[string]any{"operationId": "flows." + n + ".run", "summary": label, "description": d, "tags": []any{"flows"},
			"requestBody": map[string]any{"required": false, "content": jsonBody(body)},
			"responses":   both(ok200("What the run did", ref("FlowResult")), errRefs("400", "401", "403", "404", "409", "422", "429"))}
		b.paths["/api/v1/flows/"+n+"/run"] = map[string]any{"post": o}
	}
}

// scripts adds POST /api/v1/m/{name} for every api script a holds the call grant on (contract 0108 §3).
func (b *oaBuilder) scripts() {
	var names []string
	for _, sc := range b.reg.Scripts() {
		if sc.On != meta.ScriptAPI {
			continue
		}
		for _, role := range b.reg.ScriptCallRoles(sc.Name) {
			if slices.Contains(b.a.Roles, role) {
				names = append(names, sc.Name)
				break
			}
		}
	}
	if len(names) == 0 {
		return
	}
	sort.Strings(names)
	b.tags = append(b.tags, map[string]any{"name": "scripts", "description": "api scripts this caller may call (contract 0108)"})
	for _, n := range names {
		sc := b.reg.Script(n)
		label := sc.Label.Text()
		if label == "" {
			label = n
		}
		o := map[string]any{"operationId": "scripts." + n + ".call", "summary": label,
			"description": "Runs the api script " + n + " as its role " + sc.RunAs + " with the JSON body (at most 256 KiB); the answer is the " +
				"script's JSON value (at most 1 MiB). A script that throws, refuses or hits a limit answers 422 script_failed.",
			"tags":        []any{"scripts"},
			"requestBody": map[string]any{"required": false, "content": jsonBody(withDesc(map[string]any{}, "Any JSON value"))},
			"responses":   both(ok200("The script's value", withDesc(map[string]any{}, "Any JSON value")), errRefs("400", "401", "403", "404", "409", "422", "429"))}
		b.paths["/api/v1/m/"+n] = map[string]any{"post": o}
	}
}

// op is one operation of model n: operationId <model>.<id>.
func (b *oaBuilder) op(n, id, summary, desc string, params []any, body any, responses map[string]any, errs ...string) map[string]any {
	o := map[string]any{"operationId": n + "." + id, "summary": summary, "tags": []any{n}, "responses": both(responses, errRefs(errs...))}
	if desc != "" {
		o["description"] = desc
	}
	if len(params) > 0 {
		o["parameters"] = params
	}
	switch x := body.(type) {
	case nil:
	case optionalBody:
		o["requestBody"] = map[string]any{"required": false, "content": jsonBody(x.schema)}
	default:
		o["requestBody"] = map[string]any{"required": true, "content": jsonBody(body)}
	}
	return o
}

// optionalBody is a request body a client may leave out (an empty body reads as {}).
type optionalBody struct{ schema any }

// listParams are the query parameters of a list (contract 0112 §4 adds the subtree ones on a tree model).
func (b *oaBuilder) listParams(m *meta.Model) []any {
	params := []any{pref("Limit"), pref("Offset"), pref("Q"), pref("Filter"),
		map[string]any{"name": "sort", "in": "query", "schema": b.fieldEnum(m, true),
			"description": "A field to sort by, ascending; -field sorts descending. Hidden and password fields do not sort."},
		pref("View"), pref("Children"), pref("AssignedTo"), pref("Tag")}
	if m.Tree != nil {
		params = append(params, pref("DescendantsOf"), pref("AncestorsOf"))
	}
	return params
}

// fieldEnum is a string schema whose enum is the fields of m a may see and order by (and with desc each as -field).
func (b *oaBuilder) fieldEnum(m *meta.Model, desc bool) map[string]any {
	names := []string{"name"}
	if !m.IsChild {
		names = append(names, "created_at", "modified_at", "created_by")
	}
	if m.IsSubmittable {
		names = append(names, "docstatus")
	}
	for _, f := range m.Fields {
		if f.Type == "table" || f.Type == "multilink" || f.IsPassword() || b.e.FieldConcealed(b.a, m, f) {
			continue
		}
		names = append(names, f.Name)
	}
	vals := make([]any, 0, 2*len(names))
	for _, nm := range names {
		vals = append(vals, nm)
		if desc {
			vals = append(vals, "-"+nm)
		}
	}
	return map[string]any{"type": "string", "enum": vals}
}

// recordSchema describes a record of m as a reads it: system fields, then the fields a may see; read-only ones are
// marked readOnly.
func (b *oaBuilder) recordSchema(m *meta.Model) map[string]any {
	props := map[string]any{
		"name":      map[string]any{"type": "string", "readOnly": true, "description": "The record's name, its key in paths and links"},
		"status":    map[string]any{"type": "string", "readOnly": true, "description": "The status the model computes, when it has one"},
		"_warnings": map[string]any{"type": "array", "items": ref("Issue"), "readOnly": true, "description": "On the answer of a write: warnings the save passed"},
	}
	props["created_by"] = map[string]any{"type": "string", "readOnly": true}
	props["created_at"] = map[string]any{"type": "string", "format": "date-time", "readOnly": true}
	props["modified_at"] = map[string]any{"type": "string", "format": "date-time", "readOnly": true}
	if m.IsSubmittable {
		props["docstatus"] = map[string]any{"type": "integer", "enum": []any{0, 1, 2}, "readOnly": true, "description": "0 draft, 1 submitted, 2 cancelled"}
		props["amended_from"] = map[string]any{"type": "string", "readOnly": true, "description": "The cancelled record this one amends"}
	}
	if m.Single {
		props["_unsaved"] = map[string]any{"type": "boolean", "readOnly": true, "description": "True before the record's first save: the values are its defaults"}
	}
	for _, f := range m.Fields {
		if b.e.FieldHidden(b.a, m, f) {
			continue
		}
		p := b.maskedSchema(m, f, b.fieldSchema(m, f, false), false)
		if f.ReadOnly || f.Compute != "" || b.e.FieldReadOnlyFor(b.a, m, f) {
			p["readOnly"] = true
		}
		props[f.Name] = p
	}
	out := obj(props, []string{"name"})
	if l := m.Label.Text(); l != "" {
		out["title"] = l
	}
	if m.Sensitive { // contract 0123, also when an overlay turns it on
		out["x-rangka-sensitive"] = true
		out["description"] = "Sensitive: every read of these records is entered in the access log (contract 0123)."
	}
	return out
}

// inputSchema describes a body that writes a record of m: the fields a may set (not computed, read-only or
// read-only-for a, not hidden from a). A create (neither single nor update) requires the required fields without a
// default; an update and a single model's save require nothing.
func (b *oaBuilder) inputSchema(m *meta.Model, single, update bool) map[string]any {
	props := map[string]any{}
	var required []string
	for _, f := range m.Fields {
		if b.e.FieldHidden(b.a, m, f) || f.ReadOnly || f.Compute != "" || b.e.FieldReadOnlyFor(b.a, m, f) {
			continue
		}
		p := b.maskedSchema(m, f, b.fieldSchema(m, f, true), true)
		if update && f.SetOnce {
			p["description"] = joinDesc(p["description"], "Set once: a value already stored is kept.")
		}
		props[f.Name] = p
		if !single && !update && f.Required && f.Default == "" && f.Checks.RequiredIf == "" {
			required = append(required, f.Name)
		}
	}
	if update {
		props["_if"] = map[string]any{"type": "object", "writeOnly": true,
			"description": "field: value pairs the stored record must hold, else 409 precondition_failed (contract 0030 §2)"}
	} else {
		props["_occurred_at"] = map[string]any{"type": "string", "format": "date-time", "writeOnly": true,
			"description": "When the person pressed the button, for a write that waited in a queue: at most 5 minutes ahead and 30 days back"}
	}
	out := obj(props, required)
	if l := m.Label.Text(); l != "" {
		out["title"] = l
	}
	return out
}

// fieldSchema is the schema of field f of m, as read or (input) as written.
func (b *oaBuilder) fieldSchema(m *meta.Model, f *meta.Field, input bool) map[string]any {
	p := b.typeSchema(m, f, input)
	if l := f.Label.Text(); l != "" {
		p["title"] = l
	}
	if input {
		checks(f, p)
	}
	if f.IsSensitive() { // contract 0164 §6
		p["x-rangka-sensitive"] = true
	}
	if in := f.KeptIn(); in != "" { // contract 0164 §7
		p["x-rangka-kept-in"] = in
		p["description"] = joinDesc(p["description"], "Not kept here: read it from "+in+".")
	}
	if f.IsPersonal() { // contract 0128, also when an overlay turns it on (0126)
		p["x-rangka-personal"] = true
		p["description"] = joinDesc(p["description"], "Personal data: a personal data request copies, corrects and erases it (contract 0128).")
	}
	return p
}

// typeSchema maps a field type to JSON Schema (contract 0111 §1 and the store's values).
func (b *oaBuilder) typeSchema(m *meta.Model, f *meta.Field, input bool) map[string]any {
	if f.MoneyOf() != "" { // the IDR twin of a money field: whole rupiah (whole minor units of another base, contract 0159)
		return withDesc(typ("integer"), "The amount of "+f.MoneyOf()+" in "+b.baseUnits())
	}
	switch f.Type {
	case "int":
		return typ("integer")
	case "rating":
		return withDesc(typ("integer"), "A rating, 0 when unset")
	case "float", "percent":
		return typ("number")
	case "currency":
		if !b.reg.IsRupiahOrg(b.a.Org) {
			return withDesc(typ("number"), "Whole "+b.baseUnits())
		}
		return withDesc(typ("number"), "Rupiah")
	case "money":
		p := map[string]any{"type": "string", "pattern": `^-?[0-9]+(\.[0-9]{1,4})?$`, "example": "1250.5"}
		d := "A decimal amount with at most 4 decimals, as text"
		if c := f.CurrencyField(); c != "" {
			d += ", in the currency " + c + " names"
		}
		if input {
			p = map[string]any{"type": []any{"string", "number"}, "pattern": `^-?[0-9]+(\.[0-9]{1,4})?$`}
			d += " (a JSON number is read as well)"
		}
		return withDesc(p, d)
	case "check":
		return typ("boolean")
	case "date":
		return map[string]any{"type": "string", "format": "date", "description": "YYYY-MM-DD"}
	case "datetime":
		return map[string]any{"type": "string", "format": "date-time", "description": "RFC 3339, UTC"}
	case "time": // contract 0111 §1
		return map[string]any{"type": "string", "pattern": "^(([01][0-9]|2[0-3]):[0-5][0-9](:[0-5][0-9])?)?$", "example": "08:30", "description": "HH:MM or HH:MM:SS"}
	case "email":
		return map[string]any{"type": "string", "format": "email", "maxLength": 254}
	case "url":
		return map[string]any{"type": "string", "format": "uri", "maxLength": 2048, "description": "An http or https address"}
	case "password": // contract 0111 §2: stored as a hash, never answered
		if !input {
			return map[string]any{"type": "string", "const": "", "description": "Write-only: every read answers \"\""}
		}
		return map[string]any{"type": []any{"string", "null"}, "format": "password", "writeOnly": true, "maxLength": 72,
			"description": "A new password, hashed when saved; \"\" or leaving it out keeps the stored one, null clears it"}
	case "richtext":
		return map[string]any{"type": "string", "contentMediaType": "text/html", "maxLength": 100000,
			"description": "HTML; the kernel keeps p br strong b em i u s ul ol li a h2 h3 h4 blockquote code pre"}
	case "markdown":
		return map[string]any{"type": "string", "contentMediaType": "text/markdown"}
	case "barcode":
		if sym, _ := f.Raw["symbology"].(string); sym == "qr" {
			return map[string]any{"type": "string", "maxLength": 1024}
		}
		return map[string]any{"type": "string", "maxLength": 80, "pattern": "^[ -~]*$", "description": "Printable ASCII"}
	case "duration":
		if input {
			return map[string]any{"type": []any{"string", "number"}, "description": "A duration (a number is read as its text)"}
		}
		return withDesc(typ("string"), "A duration, as text")
	case "json":
		return map[string]any{"description": "Any JSON value"}
	case "daterange":
		return map[string]any{"type": []any{"object", "null"}, "description": "{from, to} dates; null when unset"}
	case "geo":
		return map[string]any{"type": []any{"object", "null"}, "description": "A position; null when unset",
			"properties": map[string]any{"lat": map[string]any{"type": "number", "minimum": -90, "maximum": 90},
				"lng": map[string]any{"type": "number", "minimum": -180, "maximum": 180}, "accuracy_m": typ("number"),
				"at": map[string]any{"type": "string", "format": "date-time"}}}
	case "multiselect":
		items := typ("string")
		if len(f.Options) > 0 {
			items["enum"] = optionValues(f, false)
		}
		return arr(items)
	case "multilink": // the names of the linked records (contract 0115 §3)
		p := arr(typ("string"))
		p["maxItems"] = store.MultilinkMax
		if !input {
			p["uniqueItems"] = true
		}
		d := "Names of " + f.To + " records"
		if input {
			d += "; repeats are dropped (a text of names separated by commas is read as well)"
			p["type"] = []any{"array", "string"}
		}
		return withDesc(p, d)
	case "select":
		p := typ("string")
		if len(f.Options) > 0 {
			p["enum"] = optionValues(f, input && f.Required)
		}
		return p
	case "table":
		return b.tableSchema(f, input)
	case "link":
		p := typ("string")
		if f.To != "" {
			p["description"] = "Name of a " + f.To + " record"
		}
		return p
	case "dynamic_link":
		p := withDesc(typ("string"), "Name of a record of the model another field names")
		if mf := f.ModelField(); mf != "" {
			p["description"] = "Name of a record of the model " + mf + " names"
		}
		return p
	case "attach":
		return withDesc(typ("string"), "An attachment of the record")
	case "image", "signature":
		return withDesc(typ("string"), "The id of an image attachment of the record")
	case "color":
		return map[string]any{"type": "string", "description": "A CSS color, such as #1a73e8"}
	}
	return typ("string") // data, text, phone, npwp
}

// tableSchema is a table field's rows: each a row of its child model, with the child fields a may see.
func (b *oaBuilder) tableSchema(f *meta.Field, input bool) map[string]any {
	child := b.reg.Model(f.Of)
	if child == nil {
		return arr(obj(nil, nil))
	}
	props := map[string]any{}
	var required []string
	if !input {
		props["name"] = map[string]any{"type": "string", "readOnly": true}
		props["idx"] = map[string]any{"type": "integer", "readOnly": true, "description": "The row's position, from 1"}
		props["parent"] = map[string]any{"type": "string", "readOnly": true, "description": "On a write's answer: the record the row belongs to"}
		props["parent_field"] = map[string]any{"type": "string", "readOnly": true, "description": "On a write's answer: the table field of the row"}
	}
	for _, cf := range child.Fields {
		if b.e.FieldHidden(b.a, child, cf) {
			continue
		}
		ro := cf.ReadOnly || cf.Compute != "" || b.e.FieldReadOnlyFor(b.a, child, cf)
		if input && ro {
			continue
		}
		p := b.maskedSchema(child, cf, b.fieldSchema(child, cf, input), input)
		if ro {
			p["readOnly"] = true
		}
		props[cf.Name] = p
		if input && cf.Required && cf.Default == "" && cf.Checks.RequiredIf == "" {
			required = append(required, cf.Name)
		}
	}
	p := arr(obj(props, required))
	if input && f.MinRows > 0 {
		p["minItems"] = f.MinRows
	}
	if input {
		p["description"] = "The rows replace the stored ones"
	}
	return p
}

// checks adds a field's value checks (contract 0111 §5) to a written field's schema. An empty text is never checked,
// so pattern and min_length allow "".
func checks(f *meta.Field, p map[string]any) {
	c := f.Checks
	var notes []string
	if meta.TextCheckTypes[f.Type] && f.Type != "password" {
		if c.MaxLen >= 0 {
			p["maxLength"] = c.MaxLen
		}
		if c.PatternText != "" || c.MinLen > 0 {
			alt := map[string]any{}
			if c.PatternText != "" {
				alt["pattern"] = "^(?:" + c.PatternText + ")$"
			}
			if c.MinLen > 0 {
				alt["minLength"] = c.MinLen
			}
			p["anyOf"] = []any{map[string]any{"const": ""}, alt}
		}
	}
	if f.Type == "password" {
		if c.PatternText != "" {
			notes = append(notes, "Must match ^(?:"+c.PatternText+")$")
		}
		if c.MinLen > 0 {
			notes = append(notes, "At least "+strconv.Itoa(c.MinLen)+" characters")
		}
		if c.MaxLen >= 0 {
			p["maxLength"] = c.MaxLen
		}
	}
	switch meta.BoundTypes[f.Type] {
	case "number":
		if f.Type == "money" {
			if c.Min != nil {
				notes = append(notes, "At least "+ratText(c.Min))
			}
			if c.Max != nil {
				notes = append(notes, "At most "+ratText(c.Max))
			}
			break
		}
		if r, ok := c.Min.(*big.Rat); ok {
			p["minimum"] = ratNumber(r)
		}
		if r, ok := c.Max.(*big.Rat); ok {
			p["maximum"] = ratNumber(r)
		}
	case "date", "time":
		if s, ok := c.Min.(string); ok {
			notes = append(notes, "From "+s)
		}
		if s, ok := c.Max.(string); ok {
			notes = append(notes, "Until "+s)
		}
	}
	if c.RequiredIf != "" {
		notes = append(notes, "Required when "+c.RequiredIf)
	}
	if c.ReadOnlyIf != "" {
		notes = append(notes, "Kept as stored when "+c.ReadOnlyIf)
	}
	if msg := c.Message.Text(); msg != "" && c.Any() {
		notes = append(notes, "Message: "+msg)
	}
	if len(notes) > 0 {
		p["description"] = joinDesc(p["description"], strings.Join(notes, ". ")+".")
	}
}

func optionValues(f *meta.Field, required bool) []any {
	vals := make([]any, 0, len(f.Options)+1)
	if !required {
		vals = append(vals, "") // an unset select reads (and may be written) as ""
	}
	for _, o := range f.Options {
		vals = append(vals, o.Value)
	}
	return vals
}

func ratNumber(r *big.Rat) any {
	if r.IsInt() && r.Num().IsInt64() {
		return r.Num().Int64()
	}
	f, _ := r.Float64()
	return f
}

func ratText(v any) string {
	if r, ok := v.(*big.Rat); ok {
		return r.FloatString(4)
	}
	return ""
}

func joinDesc(prev any, s string) string {
	if p, _ := prev.(string); p != "" {
		return p + ". " + s
	}
	return s
}

// sharedSchemas are the schemas every document carries: errors, approvals, totals and flow results.
func sharedSchemas() map[string]any {
	str := typ("string")
	issue := obj(map[string]any{"field": withDesc(typ("string"), "The field, or table.row.field"), "rule": typ("string"),
		"code": typ("string"), "message": typ("string")}, []string{"code", "message"})
	approval := obj(map[string]any{
		"id": str, "model": str, "name": str, "verb": str, "policy": str, "label": typ("object"),
		"approvers": arr(typ("string")), "state": map[string]any{"type": "string", "enum": []any{"pending", "approved", "rejected", "void"}},
		"snapshot": str, "requested_by": str, "requested_at": map[string]any{"type": "string", "format": "date-time"},
		"decided_by": str, "decided_at": map[string]any{"type": "string", "format": "date-time"}, "reason": str,
		"used_at": map[string]any{"type": "string", "format": "date-time"}, "can_decide": typ("boolean"),
	}, []string{"id", "model", "name", "verb", "state", "can_decide"})
	group := obj(map[string]any{"key": map[string]any{"description": "The group's value; null for the rows without one"}, "label": str,
		"parent": withDesc(typ("string"), "A roll-up's group: the key of its parent group"), "depth": typ("integer"),
		"count": typ("integer"), "values": withDesc(typ("object"), "fn: value, such as sum:grand_total")}, []string{"key", "label", "count", "values"})
	return map[string]any{
		"Error": withDesc(obj(map[string]any{"error": obj(map[string]any{
			"code":     withDesc(typ("string"), "A stable code, such as not_found, permission_denied, linked or precondition_failed"),
			"message":  withDesc(typ("string"), "A message for people, in Indonesian"),
			"model":    withDesc(typ("string"), "permission_denied: the model"),
			"action":   withDesc(typ("string"), "permission_denied: the action"),
			"blockers": withDesc(typ("array"), "linked: the records that block the delete, as the caller may see them"),
			"hidden":   withDesc(typ("integer"), "linked: how many blocking records the caller may not see"),
			"address":  withDesc(typ("string"), "ip_not_allowed: the address the kernel saw"),
		}, []string{"code", "message"})}, []string{"error"}), "Every refusal except a validation failure; error may carry more keys"),
		"Issue": issue,
		"ValidationError": obj(map[string]any{"errors": arr(ref("Issue")), "warnings": map[string]any{"type": []any{"array", "null"}, "items": ref("Issue")},
			"needs_force": withDesc(typ("boolean"), "Only warnings stand: send force: true (submit) to go on")}, []string{"errors"}),
		"Approval": approval,
		"Held": withDesc(obj(map[string]any{"approval": ref("Approval"), "approvals": arr(ref("Approval")),
			"record": withDesc(typ("object"), "The record as it stands, unchanged until the request is approved")}, []string{"approval", "approvals", "record"}),
			"The verb waits for an approval"),
		"Queued": obj(map[string]any{"job_id": typ("integer"), "status": map[string]any{"type": "string", "const": "queued"}}, []string{"job_id", "status"}),
		"SubmitManyResult": obj(map[string]any{
			"results": arr(obj(map[string]any{"name": str, "status": withDesc(typ("integer"), "200 submitted, 202 held, else the error's status"),
				"new_name": str, "warnings": arr(ref("Issue")), "approval": ref("Approval"), "error": typ("object")}, []string{"name", "status"})),
			"submitted": typ("integer"), "held": typ("integer"), "failed": typ("integer"),
		}, []string{"results", "submitted", "held", "failed"}),
		"AvailableTransition": obj(map[string]any{"name": str, "label": str, "to": withDesc(typ("string"), "Left out when the workflow field is hidden"),
			"fields": arr(typ("string")), "require": arr(typ("string")), "held": typ("boolean"), "primary": typ("boolean")},
			[]string{"name", "label", "fields", "require", "held", "primary"}),
		"AggGroup": group,
		"AggResult": obj(map[string]any{"count": typ("integer"), "values": typ("object"), "groups": arr(ref("AggGroup")), "other": ref("AggGroup"),
			"truncated": withDesc(typ("boolean"), "A roll-up had more groups than it returns")}, []string{"count", "values", "groups"}),
		"FlowResult": obj(map[string]any{"flow": str, "skipped": typ("boolean"), "steps": arr(typ("string")), "created": arr(typ("string")),
			"updated": arr(typ("string")), "deleted": arr(typ("string")), "calls": arr(typ("string")),
			"notifications": arr(obj(map[string]any{"channel": str, "to": str, "recipients": arr(typ("string")), "text": str,
				"message": str, "subject": str, "driver": str}, nil)),
			"waiting_job": typ("integer"), "waiting_approval": str, "timed_out": typ("boolean"), "returned": map[string]any{"description": "The value a return step gave"}},
			[]string{"flow", "steps", "created", "updated", "calls", "notifications"}),
	}
}

func sharedParameters() map[string]any {
	q := func(name, desc string, schema map[string]any) map[string]any {
		return map[string]any{"name": name, "in": "query", "description": desc, "schema": schema}
	}
	return map[string]any{
		"Name":   map[string]any{"name": "name", "in": "path", "required": true, "description": "The record's name", "schema": typ("string")},
		"Limit":  q("limit", "Records per page", map[string]any{"type": "integer", "minimum": 1, "default": 50}),
		"Offset": q("offset", "Records to skip", map[string]any{"type": "integer", "minimum": 0, "default": 0}),
		"Q":      q("q", "Text search over the text fields", typ("string")),
		"Filter": both(q("filter", "A CEL expression over the record's fields that each record must satisfy, such as "+
			"status == 'Open' && grand_total > 1000000 (400 when it does not compile)", typ("string")), map[string]any{"example": "grand_total > 1000000"}),
		"View":          q("view", "A saved view's id: its filter, sort and page size apply (contract 0102)", typ("string")),
		"Children":      q("children", "true answers the rows of table fields too", typ("boolean")),
		"AssignedTo":    q("assigned_to", "me keeps the records with an open assignment of the caller (contract 0113)", map[string]any{"type": "string", "enum": []any{"me"}}),
		"Tag":           q("tag", "Only the records carrying this tag; several separated by commas must all be there (contract 0151)", typ("string")),
		"DescendantsOf": q("descendants_of", "Only the records strictly below this record of the tree (contract 0112 §4)", typ("string")),
		"AncestorsOf":   q("ancestors_of", "Only the records strictly above this record of the tree (contract 0112 §4)", typ("string")),
		"IdempotencyKey": map[string]any{"name": "Idempotency-Key", "in": "header", "description": "A retry with the same key and body answers the " +
			"first answer again (Idempotency-Replayed: true) instead of writing twice; kept 7 days (contract 0030 §6)",
			"schema": map[string]any{"type": "string", "minLength": 1, "maxLength": maxIdemKey, "pattern": "^[!-~]+$"}},
	}
}

func sharedResponses() map[string]any {
	e := func(desc string) map[string]any {
		return map[string]any{"description": desc, "content": jsonBody(ref("Error"))}
	}
	return map[string]any{
		"BadRequest":   e("The request is malformed: a body that is not a JSON object (bad_json), a filter that does not compile, a bad parameter"),
		"Unauthorized": e("No valid credential (unauthenticated)"),
		"Forbidden": e("The role, a field's visibility or an integration key's scopes do not allow it (permission_denied, scope_limited), " +
			"or the caller's address is outside the organisation's IP allowlist (ip_not_allowed, contract 0114)"),
		"NotFound": e("No such record, or one the caller may not read (not_found)"),
		"Conflict": e("The record's state does not allow it: linked records block a delete (linked), a condition did not hold " +
			"(precondition_failed), an idempotency key is in use (idempotency_in_progress, idempotency_conflict), not a draft"),
		"ValidationFailed": map[string]any{"description": "The record breaks its rules or field checks", "content": jsonBody(map[string]any{
			"oneOf": []any{ref("ValidationError"), ref("Error")}})},
		"RateLimited": map[string]any{"description": "Too many requests (rate_limited)", "content": jsonBody(ref("Error")),
			"headers": map[string]any{"Retry-After": map[string]any{"description": "Seconds to wait", "schema": typ("integer")}}},
		"Held": map[string]any{"description": "Held for approval: the verb runs when the request is approved", "content": jsonBody(ref("Held"))},
	}
}

func securitySchemes() map[string]any {
	return map[string]any{
		"bearerAuth": map[string]any{"type": "http", "scheme": "bearer", "description": "An rk_ API token or integration key (contract 0106), " +
			"or an access token from this kernel's OpenID provider (/oauth/token)."},
		"sessionCookie": map[string]any{"type": "apiKey", "in": "cookie", "name": "rk_session",
			"description": "The web app's session after signing in (POST /auth/login); for browsers on this kernel's origin."},
	}
}

var errResponse = map[string]string{"400": "BadRequest", "401": "Unauthorized", "403": "Forbidden", "404": "NotFound", "409": "Conflict",
	"422": "ValidationFailed", "429": "RateLimited"}

func errRefs(codes ...string) map[string]any {
	out := map[string]any{}
	for _, c := range codes {
		out[c] = map[string]any{"$ref": "#/components/responses/" + errResponse[c]}
	}
	return out
}

func ok200(desc string, schema any) map[string]any {
	return map[string]any{"200": map[string]any{"description": desc, "content": jsonBody(schema)}}
}

func both(a, b map[string]any) map[string]any {
	out := make(map[string]any, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

func typ(t string) map[string]any { return map[string]any{"type": t} }
func withDesc(p map[string]any, d string) map[string]any {
	p["description"] = d
	return p
}
func ref(name string) map[string]any {
	return map[string]any{"$ref": "#/components/schemas/" + name}
}
func pref(name string) map[string]any {
	return map[string]any{"$ref": "#/components/parameters/" + name}
}
func arr(items any) map[string]any { return map[string]any{"type": "array", "items": items} }
func obj(props map[string]any, required []string) map[string]any {
	o := map[string]any{"type": "object"}
	if props != nil {
		o["properties"] = props
	}
	if len(required) > 0 {
		o["required"] = required
	}
	return o
}
func jsonBody(schema any) map[string]any {
	return map[string]any{"application/json": map[string]any{"schema": schema}}
}
