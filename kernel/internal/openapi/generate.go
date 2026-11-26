package openapi

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Caps on how many operations one draft holds (contract 0078 §2).
const (
	DefaultMax = 25
	HardMax    = 200
)

const schemaURL = "https://rangka-os.github.io/rangka-os/schema/0.5/connector.json"

// Options selects what goes into the draft.
type Options struct {
	Name      string   // connector name; x_<slug of the title> when empty
	Tags      []string // keep operations with one of these tags
	Ops       []string // keep operations by operationId or "METHOD /path"
	Max       int      // at most this many operations (DefaultMax when 0, never above HardMax)
	Server    string   // base URL instead of servers[0]
	SourceURL string   // where the document came from (https URL), for experimental.source
	FetchedAt string   // when it was read (RFC 3339), for experimental.source
}

// Note is something the draft could not do as the document says, or that a person must check.
type Note struct {
	Code string
	Op   string // the operation (operationId or METHOD /path), empty for the whole draft
	Msg  string
}

func (n Note) String() string {
	if n.Op == "" {
		return n.Code + ": " + n.Msg
	}
	return n.Code + " " + n.Op + ": " + n.Msg
}

// Draft is a generated connector.rk.
type Draft struct {
	Name    string
	Text    string // the .rk file
	Actions int
	Notes   []Note
}

// Operation is one operation of the document.
type Operation struct {
	Method  string // upper case
	Path    string
	ID      string // operationId, may be empty
	Tags    []string
	Summary string
	node    *Obj
	shared  []any // path-level parameters
}

// Ref is the operation's operationId, else "METHOD /path".
func (op Operation) Ref() string {
	if op.ID != "" {
		return op.ID
	}
	return op.Method + " " + op.Path
}

var methods = map[string]bool{"get": true, "post": true, "put": true, "patch": true, "delete": true, "head": true, "options": true, "trace": true}

// Operations lists the document's operations in document order.
func (d *Doc) Operations() []Operation {
	var out []Operation
	paths := d.Root.Obj("paths")
	if paths == nil {
		return nil
	}
	for _, p := range paths.Keys {
		item, _ := d.resolve(paths.M[p])
		if item == nil {
			continue
		}
		for _, m := range item.Keys {
			if !methods[m] {
				continue
			}
			o, _ := item.M[m].(*Obj)
			if o == nil {
				continue
			}
			op := Operation{Method: strings.ToUpper(m), Path: p, ID: o.Str("operationId"), Summary: oneLine(o.Str("summary"), 140), node: o, shared: item.List("parameters")}
			for _, t := range o.List("tags") {
				if s, ok := t.(string); ok {
					op.Tags = append(op.Tags, s)
				}
			}
			out = append(out, op)
		}
	}
	return out
}

// Schemes lists the security schemes as "name: type (detail)", for --list.
func (d *Doc) Schemes() []string {
	var out []string
	ss := d.Root.Obj("components").Obj("securitySchemes")
	if ss == nil {
		return nil
	}
	for _, k := range ss.Keys {
		s, _ := d.resolve(ss.M[k])
		detail := s.Str("scheme")
		if s.Str("type") == "apiKey" {
			detail = s.Str("in") + " " + s.Str("name")
		}
		if fl := s.Obj("flows"); fl != nil {
			detail = strings.Join(fl.Keys, ", ")
		}
		out = append(out, fmt.Sprintf("%s: %s (%s)", k, s.Str("type"), detail))
	}
	return out
}

// Select applies the tag and operation filters and the cap.
func (d *Doc) Select(o Options) ([]Operation, error) {
	max := o.Max
	if max <= 0 {
		max = DefaultMax
	}
	if max > HardMax {
		return nil, fail("usage", "--max is at most %d", HardMax)
	}
	tags := map[string]bool{}
	for _, t := range o.Tags {
		tags[strings.TrimSpace(t)] = true
	}
	want := map[string]bool{}
	for _, x := range o.Ops {
		want[normRef(x)] = true
	}
	found := map[string]bool{}
	var out []Operation
	for _, op := range d.Operations() {
		if len(tags) > 0 {
			hit := false
			for _, t := range op.Tags {
				hit = hit || tags[t]
			}
			if !hit {
				continue
			}
		}
		if len(want) > 0 {
			k1, k2 := normRef(op.ID), normRef(op.Method+" "+op.Path)
			if !(op.ID != "" && want[k1]) && !want[k2] {
				continue
			}
			found[k1], found[k2] = true, true
		}
		out = append(out, op)
	}
	var missing []string
	for _, x := range o.Ops {
		if !found[normRef(x)] {
			missing = append(missing, x)
		}
	}
	if len(missing) > 0 {
		return nil, fail("ops_unknown", "no operation %s in the document (rangka connector import-openapi --list shows them)", strings.Join(missing, ", "))
	}
	if len(out) == 0 {
		return nil, fail("ops_none", "no operation matches")
	}
	if len(out) > max {
		return nil, fail("ops_too_many", "%d operations match, more than %d: narrow them with --tags or --ops, or raise --max (at most %d)", len(out), max, HardMax)
	}
	return out, nil
}

func normRef(s string) string {
	s = strings.TrimSpace(s)
	if m, p, ok := strings.Cut(s, " "); ok && methods[strings.ToLower(m)] {
		return strings.ToUpper(m) + " " + strings.TrimSpace(p)
	}
	return s
}

// gen holds one draft in progress.
type gen struct {
	d     *Doc
	notes []Note
	auth  authPlan
	base  string // scheme://host[:port]/base, no trailing slash
	work  int    // schema nodes visited, against maxWork
}

// maxWork caps the schema nodes one draft may visit (allOf members, properties), so a document whose allOf refers
// to itself several times cannot make the generator run for ever (contract 0078 §7).
const maxWork = 200_000

// spend counts one schema node; false once the draft is over maxWork.
func (g *gen) spend() bool {
	g.work++
	return g.work <= maxWork
}

func (g *gen) note(code, op, format string, a ...any) {
	g.notes = append(g.notes, Note{Code: code, Op: op, Msg: fmt.Sprintf(format, a...)})
}

// Generate makes the draft connector.rk for the selected operations. The result parses as a strict .rk file and
// passes the embedded connector schema; it is checked here before it is returned.
func Generate(d *Doc, o Options) (*Draft, error) {
	ops, err := d.Select(o)
	if err != nil {
		return nil, err
	}
	g := &gen{d: d}
	info := d.Root.Obj("info")
	title := oneLine(info.Str("title"), 140)
	name := o.Name
	if name == "" {
		slug := snake(title)
		if slug == "" {
			slug = "api"
		}
		name = cut("x_"+slug, 63)
	}
	if !regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`).MatchString(name) {
		return nil, fail("usage", "--name %q: use lower case letters, digits and _ (at most 63), starting with x_ for a company connector", name)
	}
	if !meta.IsCompanyConnector(name) {
		g.note("catalogue_name", "", "%s does not start with x_: it is a catalogue connector and belongs in rangka-connectors, not in a site", name)
	}
	if title == "" {
		title = name
	}

	host, serverExp, err := g.server(o.Server)
	if err != nil {
		return nil, err
	}
	g.planAuth(ops)
	if g.auth.secret && strings.HasPrefix(g.base, "http://") {
		g.base = "https://" + strings.TrimPrefix(g.base, "http://")
		g.note("server_https", "", "the server is http; the kernel sends a secret over https only, so the draft uses https")
	}

	c := newObj()
	c.Set("name", name)
	c.Set("label", label(title))
	if s := firstSentence(info.Str("description"), 140); s != "" {
		c.Set("summary", label(s))
	} else {
		c.Set("summary", label(title))
	}
	c.Set("category", "other")
	c.Set("icon", "plug-line")
	c.Set("version", "0.1.0")
	if v := oneLine(info.Obj("contact").Str("name"), 140); v != "" {
		c.Set("vendor", v)
	}
	if u := d.Root.Obj("externalDocs").Str("url"); strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://") {
		c.Set("docs", u)
	}
	hosts := []any{host}
	if th := g.auth.tokenHost; th != "" && th != host {
		hosts = append(hosts, th)
		g.note("token_host", "", "the OAuth2 token URL is on %s; it is in hosts so the kernel may send the refresh there", th)
		if meta.HostPrivate(th) {
			g.note("host_private", "", "%s is an IP address, localhost or a private name: a company connector may only call public domains (the validator reports connector_host_private)", th)
		}
	}
	c.Set("hosts", hosts)

	var actions []any
	names := actionNames(ops)
	for i, op := range ops {
		if a := g.action(op, names[i]); a != nil {
			actions = append(actions, a)
		}
		if g.work > maxWork {
			return nil, fail("spec_too_complex", "the schemas need more than %d steps to read (allOf or $ref that refer to themselves?); select fewer operations or simplify them", maxWork)
		}
	}
	// every action calls the server's host: a path can never move a request elsewhere
	for _, x := range actions {
		raw := x.(*Obj).Obj("request").Str("url")
		u, err := url.Parse(placeholderRe.ReplaceAllString(raw, "x"))
		if err != nil || !strings.EqualFold(u.Hostname(), host) {
			return nil, fail("draft_invalid", "action URL %s does not call %s", raw, host)
		}
	}
	if len(actions) == 0 {
		return nil, fail("ops_none", "none of the %d selected operations can be sent by the kernel: %s", len(ops), joinNotes(g.notes))
	}

	exp := newObj()
	src := newObj().Set("kind", "openapi")
	if o.SourceURL != "" {
		src.Set("url", o.SourceURL)
	}
	src.Set("sha256", d.SHA256)
	if o.FetchedAt != "" {
		src.Set("fetched_at", o.FetchedAt)
	}
	exp.Set("source", src)
	oa := newObj().Set("version", d.Version)
	if serverExp != nil {
		oa.Set("server", serverExp)
	}
	if g.auth.exp != nil {
		oa.Set("auth", g.auth.exp)
	}
	g.note("labels", "", "labels and help are copied from the document as written; translate them to Bahasa Indonesia")
	notes := make([]any, len(g.notes))
	for i, n := range g.notes {
		notes[i] = cut(oneLine(n.String(), 400), 400)
	}
	oa.Set("notes", notes)
	exp.Set("openapi", oa)
	c.Set("experimental", exp)
	c.Set("auth", g.auth.block())
	c.Set("actions", actions)

	var sb strings.Builder
	sb.WriteString("# yaml-language-server: $schema=" + schemaURL + "\n")
	from := "a file"
	if o.SourceURL != "" {
		from = o.SourceURL
	}
	sb.WriteString(comment(fmt.Sprintf("Drafted by rangka connector import-openapi (contract 0078) from %s, OpenAPI %s. Review before use:", from, d.Version)))
	sb.WriteString(comment("the owner sets the keys and runs the test; the notes below are things a person must check."))
	for _, n := range g.notes {
		sb.WriteString(comment("- " + n.String()))
	}
	emit(&sb, c, 0)
	text := sb.String()

	root, perr := rk.Parse(text, name+"/connector.rk")
	if perr != nil {
		return nil, fail("draft_invalid", "the draft does not read back: %v", perr)
	}
	if errs := schema.Embedded().Validate("connector", schema.FromNode(root)); len(errs) > 0 {
		return nil, fail("draft_invalid", "the draft does not pass connector.json at %s: %s", errs[0].PathString(), errs[0].Message)
	}
	return &Draft{Name: name, Text: text, Actions: len(actions), Notes: g.notes}, nil
}

func joinNotes(ns []Note) string {
	s := make([]string, len(ns))
	for i, n := range ns {
		s[i] = n.String()
	}
	return strings.Join(s, "; ")
}

func comment(s string) string {
	s = oneLine(s, 1000)
	var b strings.Builder
	for len(s) > 116 {
		i := strings.LastIndex(s[:116], " ")
		if i <= 0 {
			i = 116
		}
		b.WriteString("# " + s[:i] + "\n")
		s = "  " + strings.TrimLeft(s[i:], " ")
	}
	b.WriteString("# " + s + "\n")
	return b.String()
}

var serverVar = regexp.MustCompile(`\{([^{}]*)\}`)

// server picks the base URL and the one host (contract 0078 §4).
func (g *gen) server(override string) (string, *Obj, error) {
	raw := strings.TrimSpace(override)
	var exp *Obj
	if raw == "" {
		servers := g.d.Root.List("servers")
		if len(servers) == 0 {
			return "", nil, fail("server_missing", "the document has no servers: pass --server https://host/base")
		}
		s0, _ := servers[0].(*Obj)
		raw = s0.Str("url")
		if len(servers) > 1 {
			var others []string
			for _, x := range servers[1:] {
				if s, ok := x.(*Obj); ok {
					others = append(others, s.Str("url"))
				}
			}
			g.note("servers_other", "", "the first server is used; others: %s (pick one with --server)", strings.Join(others, ", "))
		}
		if serverVar.MatchString(raw) {
			vars := s0.Obj("variables")
			tmpl := raw
			raw = serverVar.ReplaceAllStringFunc(raw, func(m string) string {
				return fmt.Sprint(vars.Obj(m[1 : len(m)-1]).Get("default"))
			})
			exp = newObj().Set("url", tmpl)
			if vars != nil {
				vo := newObj()
				for _, k := range vars.Keys {
					vo.Set(k, fmt.Sprint(vars.Obj(k).Get("default")))
				}
				exp.Set("defaults", vo)
			}
			g.note("server_variables", "", "the server %s has variables; the draft uses their defaults (%s). A per-account host is not supported: write the real host in hosts and the action URLs", tmpl, raw)
		}
	} else if serverVar.MatchString(raw) {
		return "", nil, fail("usage", "--server %q still has {variables}: write the real URL", raw)
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
		return "", nil, fail("server_missing", "server %q is not an absolute http(s) URL: pass --server https://host/base", raw)
	}
	host := strings.ToLower(u.Hostname())
	if !regexp.MustCompile(`^[A-Za-z0-9.-]+$`).MatchString(host) {
		return "", nil, fail("server_missing", "server host %q is not a plain host name: pass --server https://host/base", host)
	}
	if meta.HostPrivate(host) {
		g.note("host_private", "", "%s is an IP address, localhost or a private name: a company connector may only call public domains (the validator reports connector_host_private)", host)
	}
	g.base = u.Scheme + "://" + strings.ToLower(u.Host) + strings.TrimRight(u.EscapedPath(), "/")
	return host, exp, nil
}

// actionNames names the operations' actions: operationId in snake_case, else method and path. The first operation
// with a name keeps it; a later one with the same name gets _2, _3, … in order of appearance, skipping every name an
// operation has as its own, so a real list_v_2 is never taken by a generated one.
func actionNames(ops []Operation) []string {
	base := make([]string, len(ops))
	own := map[string]bool{}
	for i, op := range ops {
		n := snake(op.ID)
		if n == "" {
			n = snake(strings.ToLower(op.Method) + "_" + op.Path)
		}
		if n = cut(n, 58); n == "" {
			n = "call"
		}
		base[i] = n
		own[n] = true
	}
	used := map[string]bool{}
	out := make([]string, len(ops))
	for i, n := range base {
		name := n
		for k := 2; used[name] || (name != n && own[name]); k++ {
			name = fmt.Sprintf("%s_%d", n, k)
		}
		used[name] = true
		out[i] = name
	}
	return out
}

// action builds one action, or nil when the kernel cannot send the operation (the reason is noted).
func (g *gen) action(op Operation, name string) *Obj {
	ref := op.Ref()
	switch op.Method {
	case "HEAD", "OPTIONS", "TRACE":
		g.note("method_skipped", ref, "%s is not a connector method; skipped", op.Method)
		return nil
	}
	// parameters: path-level first, an operation-level one with the same name and place replaces it
	var params []*Obj
	index := map[string]int{}
	for _, x := range append(append([]any{}, op.shared...), op.node.List("parameters")...) {
		p, why := g.d.resolve(x)
		if p == nil {
			g.note("ref_unresolved", ref, "a parameter is left out: %s", why)
			continue
		}
		k := p.Str("in") + "/" + p.Str("name")
		if i, ok := index[k]; ok {
			params[i] = p
			continue
		}
		index[k] = len(params)
		params = append(params, p)
	}
	for _, p := range params {
		if p.Str("in") == "path" && looksSecret(p.Str("name")) {
			g.note("secret_in_path", ref, "path parameter {%s} looks like a secret; a secret goes only in a header or an allowed query (contract 0017 §5); skipped", p.Str("name"))
			return nil
		}
	}
	// request body: JSON only
	var bodySchema *Obj
	bodyRequired := false
	if rb := op.node.Get("requestBody"); rb != nil && op.Method == "GET" {
		// the kernel sends no body with GET
		if b, _ := g.d.resolve(rb); b != nil && b.Get("required") == true {
			g.note("body_ignored", ref, "the GET request body is not sent (the kernel sends none with GET)")
		}
	} else if rb != nil {
		b, why := g.d.resolve(rb)
		if b == nil {
			g.note("ref_unresolved", ref, "the request body is unknown (%s); skipped", why)
			return nil
		}
		mt, ok := jsonMedia(b.Obj("content"))
		if !ok && b.Get("required") != true && g.emptyBody(b.Obj("content")) {
			// an optional form body without fields (declared on every operation by some generators): nothing to send
		} else if !ok {
			var types []string
			if ct := b.Obj("content"); ct != nil {
				types = ct.Keys
			}
			g.note("body_not_json", ref, "the request body is %s; the kernel sends JSON bodies only; skipped", strings.Join(types, ", "))
			return nil
		}
		if ok {
			bodyRequired = b.Get("required") == true
			bodySchema, why = g.d.resolve(b.Obj("content").Obj(mt).Get("schema"))
			if bodySchema == nil {
				if why != "" {
					g.note("ref_unresolved", ref, "the request body schema is unknown (%s); sent as one json input", why)
				}
				bodySchema = newObj()
			}
		}
	}

	a := newObj()
	a.Set("name", name)
	lbl := op.Summary
	if lbl == "" {
		lbl = firstSentence(op.node.Str("description"), 140)
	}
	if lbl == "" {
		lbl = cut(op.Method+" "+op.Path, 140)
	}
	a.Set("label", label(lbl))

	req := newObj()
	req.Set("method", op.Method)
	ins := &inputs{names: map[string]bool{}}
	addInput := ins.add

	headers := newObj()
	query := newObj()
	pathInputs := map[string]string{} // path parameter name → input name
	for _, p := range params {
		pn := p.Str("name")
		help := firstSentence(p.Str("description"), 140)
		s, _ := g.d.resolve(p.Get("schema"))
		typ := inputType(s)
		if hasControlChar(pn) {
			g.note("name_control", ref, "parameter %q has a control character in its name; skipped", pn)
			if p.Str("in") == "path" {
				return nil
			}
			continue
		}
		switch p.Str("in") {
		case "path":
			pathInputs[pn] = addInput(pn, typ, true, help)
		case "query":
			if g.auth.isQueryKey(pn) {
				g.note("auth_param", ref, "query parameter %s is the API key: it stays an auth field, not an input", pn)
				continue
			}
			if typ == "json" {
				g.note("query_array", ref, "query parameter %s is a list or an object; the kernel sends it as text, so the flow must join it", pn)
			}
			n := addInput(pn, typ, p.Get("required") == true, help)
			query.Set(pn, "{input."+n+"}")
		case "header":
			switch strings.ToLower(pn) {
			case "authorization", "content-type", "accept", "cookie":
				continue
			}
			if !headerToken.MatchString(pn) {
				g.note("header_name", ref, "header parameter %q is not a valid header name; skipped", pn)
				continue
			}
			if g.auth.isHeader(pn) {
				g.note("auth_param", ref, "header parameter %s is the API key: it stays an auth field, not an input", pn)
				continue
			}
			n := addInput(pn, typ, p.Get("required") == true, help)
			headers.Set(pn, "{input."+n+"}")
		case "cookie":
			if g.auth.isCookie(pn) {
				continue
			}
			g.note("cookie_param", ref, "cookie parameter %s is not an input; add it to a Cookie header if the API needs it", pn)
		}
	}
	path, why := pathTemplate(op.Path, pathInputs)
	if why != "" {
		g.note("path_invalid", ref, "%s; skipped", why)
		return nil
	}
	req.Set("url", g.base+path)

	if bodySchema != nil {
		req.Set("body", g.body(ref, bodySchema, bodyRequired, ins))
	}
	secure := g.opAuth(op)
	if secure {
		for _, h := range g.auth.headers.Keys {
			if headers.Get(h) == nil {
				headers.Set(h, g.auth.headers.M[h])
			}
		}
		for _, q := range g.auth.query.Keys {
			query.Set(q, g.auth.query.M[q])
		}
	}
	if len(headers.Keys) > 0 {
		req.Set("headers", headers)
	}
	if len(query.Keys) > 0 {
		req.Set("query", query)
	}
	// request keys in the order the schema lists them
	ordered := newObj()
	for _, k := range []string{"method", "url", "headers", "query", "body"} {
		if v := req.Get(k); v != nil {
			ordered.Set(k, v)
		}
	}
	a.Set("request", ordered)
	if len(ins.list) > 0 {
		a.Set("input", ins.list)
	}
	if out := g.output(ref, op.node); out != nil {
		a.Set("output", out)
	}
	if secure && len(g.auth.query.Keys) > 0 {
		a.Set("allow_secret_in", []any{"query"})
	}
	return a
}

// headerToken is an HTTP header name (RFC 9110 token).
var headerToken = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

var placeholderRe = regexp.MustCompile(`\{([^{}]*)\}`)

// pathTemplate checks an operation path and writes it as a URL path template (contract 0078 §6): it starts with one
// /, has no ?, #, @, \, whitespace or control characters, no . or .. segment, and every {name} is a declared path
// parameter, written {input.x}. Literal text is percent-escaped. It returns the reason when the path is refused.
func pathTemplate(p string, inputs map[string]string) (string, string) {
	switch {
	case !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//"):
		return "", fmt.Sprintf("path %q must start with a single /", p)
	case strings.ContainsAny(p, "?#@\\") || strings.IndexFunc(p, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0:
		return "", fmt.Sprintf("path %q has ?, #, @, \\, a space or a control character", p)
	}
	var out strings.Builder
	for _, seg := range strings.Split(p[1:], "/") {
		out.WriteByte('/')
		// checked after unescaping: %2e%2e is written back as .. (PathEscape keeps dots)
		if u, err := url.PathUnescape(seg); seg == "." || seg == ".." || (err == nil && (u == "." || u == "..")) {
			return "", fmt.Sprintf("path %q has a . or .. segment", p)
		}
		rest := seg
		for rest != "" {
			loc := placeholderRe.FindStringSubmatchIndex(rest)
			lit := rest
			if loc != nil {
				lit = rest[:loc[0]]
			}
			if strings.ContainsAny(lit, "{}") {
				return "", fmt.Sprintf("path %q has an unmatched { or }", p)
			}
			if u, err := url.PathUnescape(lit); err == nil {
				lit = u
			}
			out.WriteString(url.PathEscape(lit))
			if loc == nil {
				break
			}
			name := rest[loc[2]:loc[3]]
			in, ok := inputs[name]
			if !ok {
				if looksSecret(name) {
					return "", fmt.Sprintf("path segment {%s} looks like a secret; a secret goes only in a header or an allowed query (contract 0017 §5)", name)
				}
				return "", fmt.Sprintf("path segment {%s} is not a declared path parameter", name)
			}
			out.WriteString("{input." + in + "}")
			rest = rest[loc[1]:]
		}
	}
	return out.String(), ""
}

func hasControlChar(s string) bool { return strings.IndexFunc(s, unicode.IsControl) >= 0 }

// emptyBody reports whether every media type of a body declares no schema or an object without properties.
func (g *gen) emptyBody(ct *Obj) bool {
	if ct == nil {
		return true
	}
	for _, k := range ct.Keys {
		s, _ := g.d.resolve(ct.Obj(k).Get("schema"))
		if s == nil {
			continue
		}
		if t := typeOf(s); t != "" && t != "object" {
			return false // a file, text or list: there is something to send
		}
		if props, _, _ := g.properties("", s); props != nil && len(props.Keys) > 0 {
			return false
		}
	}
	return true
}

// inputs collects an action's inputs under unique snake_case names.
type inputs struct {
	list  []any
	names map[string]bool
}

// add adds an input named after raw (pet_id for petId) and returns its name; a taken name gets a number.
func (ins *inputs) add(raw, typ string, required bool, help string) string {
	n := snake(raw)
	if n == "" {
		n = "param"
	}
	base := n
	for i := 2; ins.names[n]; i++ {
		n = cut(fmt.Sprintf("%s_%d", cut(base, 59), i), 63)
	}
	ins.names[n] = true
	in := newObj().Set("name", n).Set("type", typ)
	if required {
		in.Set("required", true)
	}
	if help != "" {
		in.Set("help", label(help))
	}
	ins.list = append(ins.list, in)
	return n
}

// body maps a JSON request body to inputs: one per top-level property of an object, else one json input "body". A
// property whose name a path, query or header parameter already took is prefixed body_.
func (g *gen) body(ref string, s *Obj, required bool, ins *inputs) any {
	props, req, ok := g.properties(ref, s)
	if !ok || len(props.Keys) == 0 {
		return "{input." + ins.add("body", "json", required, firstSentence(s.Str("description"), 140)) + "}"
	}
	body := newObj()
	for _, k := range props.Keys {
		p, _ := props.M[k].(*Obj)
		if p.Get("readOnly") == true {
			continue
		}
		raw := k
		if ins.names[snake(k)] {
			raw = "body_" + k
		}
		body.Set(k, "{input."+ins.add(raw, inputType(p), required && req[k], firstSentence(p.Str("description"), 140))+"}")
	}
	return body
}

// properties returns the top-level properties of an object schema, with allOf members merged, and which are required.
func (g *gen) properties(ref string, s *Obj) (*Obj, map[string]bool, bool) {
	props := newObj()
	req := map[string]bool{}
	isObj := false
	var walk func(s *Obj, depth int)
	seen := map[*Obj]bool{}
	walk = func(s *Obj, depth int) {
		if s == nil || depth > maxHops || seen[s] || !g.spend() {
			return
		}
		seen[s] = true
		if t := typeOf(s); t == "object" || s.Obj("properties") != nil {
			isObj = true
		}
		if ps := s.Obj("properties"); ps != nil {
			for _, k := range ps.Keys {
				p, why := g.d.resolve(ps.M[k])
				if p == nil {
					if why != "" {
						g.note("ref_unresolved", ref, "property %s is unknown (%s)", k, why)
					}
					p = newObj()
				}
				props.Set(k, p)
			}
		}
		for _, r := range s.List("required") {
			if k, ok := r.(string); ok {
				req[k] = true
			}
		}
		for _, x := range s.List("allOf") {
			m, why := g.d.resolve(x)
			if m == nil && why != "" {
				g.note("ref_unresolved", ref, "an allOf member is unknown (%s)", why)
			}
			walk(m, depth+1)
		}
	}
	walk(s, 0)
	if typeOf(s) == "array" {
		return nil, nil, false
	}
	return props, req, isObj
}

// output maps the first 2xx JSON response: top-level properties of an object, or the whole list.
func (g *gen) output(ref string, op *Obj) *Obj {
	rs := op.Obj("responses")
	if rs == nil {
		return nil
	}
	var codes []string
	for _, k := range rs.Keys {
		if len(k) == 3 && k[0] == '2' {
			codes = append(codes, k)
		}
	}
	sort.Strings(codes)
	if len(codes) == 0 {
		return nil
	}
	r, why := g.d.resolve(rs.M[codes[0]])
	if r == nil {
		g.note("ref_unresolved", ref, "the %s response is unknown (%s)", codes[0], why)
		return nil
	}
	ct := r.Obj("content")
	if ct == nil {
		return nil
	}
	mt, ok := jsonMedia(ct)
	if !ok {
		g.note("response_not_json", ref, "the %s response is %s; no output mapping (the kernel keeps the whole answer)", codes[0], strings.Join(ct.Keys, ", "))
		return nil
	}
	s, why := g.d.resolve(ct.Obj(mt).Get("schema"))
	if s == nil {
		if why != "" {
			g.note("ref_unresolved", ref, "the %s response schema is unknown (%s)", codes[0], why)
		}
		return nil
	}
	if typeOf(s) == "array" {
		return newObj().Set("items", "response")
	}
	props, _, isObj := g.properties(ref, s)
	if !isObj || len(props.Keys) == 0 {
		return nil
	}
	out := newObj()
	for _, k := range props.Keys {
		n := snake(k)
		if n == "" {
			n = "field"
		}
		n = cut(n, 63)
		for i := 2; out.Get(n) != nil; i++ {
			n = cut(fmt.Sprintf("%s_%d", n, i), 63)
		}
		out.Set(n, celField(k))
	}
	return out
}

var celIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var celReserved = map[string]bool{"true": true, "false": true, "null": true, "in": true, "as": true, "break": true,
	"const": true, "continue": true, "else": true, "for": true, "function": true, "if": true, "import": true, "let": true,
	"loop": true, "package": true, "namespace": true, "return": true, "var": true, "void": true, "while": true,
	"response": true}

// celField reads a top-level field of the answer: its name when CEL can read it, else response["name"].
func celField(k string) string {
	if celIdent.MatchString(k) && !celReserved[k] {
		return k
	}
	var b strings.Builder
	for _, r := range k {
		switch {
		case r == '\\' || r == '"':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case unicode.IsControl(r):
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	return `response["` + b.String() + `"]`
}

func jsonMedia(ct *Obj) (string, bool) {
	if ct == nil {
		return "", false
	}
	for _, k := range ct.Keys {
		base := strings.ToLower(strings.TrimSpace(strings.Split(k, ";")[0]))
		if base == "application/json" || strings.HasSuffix(base, "+json") || base == "*/*" || base == "application/*" || strings.HasSuffix(base, "/json") {
			return k, true
		}
	}
	return "", false
}

// typeOf is the schema's type, with a 3.1 type list read without "null".
func typeOf(s *Obj) string {
	switch t := s.Get("type").(type) {
	case string:
		return t
	case []any:
		for _, x := range t {
			if v, ok := x.(string); ok && v != "null" {
				return v
			}
		}
	}
	return ""
}

func inputType(s *Obj) string {
	switch typeOf(s) {
	case "string":
		switch s.Str("format") {
		case "date":
			return "date"
		case "date-time":
			return "datetime"
		case "email":
			return "email"
		}
		return "data"
	case "integer":
		return "int"
	case "number":
		return "float"
	case "boolean":
		return "check"
	case "object", "array":
		return "json"
	}
	if s != nil && (s.Obj("properties") != nil || s.Get("allOf") != nil || s.Get("oneOf") != nil || s.Get("anyOf") != nil) {
		return "json"
	}
	return "data"
}

var secretWords = []string{"token", "secret", "password", "passwd", "apikey", "accesskey", "privatekey", "signature"}

func looksSecret(name string) bool {
	n := strings.ToLower(strings.NewReplacer("_", "", "-", "", ".", "").Replace(name))
	if n == "key" {
		return true
	}
	for _, w := range secretWords {
		if strings.Contains(n, w) {
			return true
		}
	}
	return false
}

// snake turns petId, X-Request-ID or /pets/{id} into pet_id, x_request_id, pets_id; "" when nothing is left.
func snake(s string) string {
	rs := []rune(s)
	var b strings.Builder
	for i, r := range rs {
		switch {
		case r < 128 && unicode.IsUpper(r):
			if i > 0 {
				prev := rs[i-1]
				nextLower := i+1 < len(rs) && rs[i+1] < 128 && unicode.IsLower(rs[i+1])
				if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
					b.WriteByte('_')
				}
			}
			b.WriteRune(unicode.ToLower(r))
		case r < 128 && (unicode.IsLower(r) || unicode.IsDigit(r)):
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := regexp.MustCompile(`_+`).ReplaceAllString(b.String(), "_")
	out = strings.Trim(out, "_")
	if out == "" {
		return ""
	}
	if out[0] < 'a' || out[0] > 'z' {
		out = "n_" + out
	}
	return cut(out, 63)
}

// cut shortens s to n bytes on a rune boundary, without a trailing _.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utfStart(s[n]) {
		n--
	}
	return strings.TrimRight(s[:n], "_ ")
}

func utfStart(b byte) bool { return b&0xC0 != 0x80 }

// oneLine collapses whitespace and drops control characters, then cuts to max runes (with an ellipsis).
func oneLine(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	rs := []rune(s)
	if len(rs) > max {
		return strings.TrimSpace(string(rs[:max-1])) + "…"
	}
	return s
}

// firstSentence is the first line or sentence of a description, as one line.
func firstSentence(s string, max int) string {
	// markdown: headings are left out when other text follows, and ** and ` marks are dropped
	var lines []string
	for _, l := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(l); strings.HasPrefix(t, "#") {
			continue
		}
		lines = append(lines, l)
	}
	if strings.TrimSpace(strings.Join(lines, "")) != "" {
		s = strings.Join(lines, "\n")
	} else {
		s = strings.TrimLeft(strings.TrimSpace(s), "# ")
	}
	s = strings.NewReplacer("**", "", "`", "").Replace(strings.TrimSpace(s))
	if i := strings.Index(s, "\n\n"); i > 0 {
		s = s[:i]
	}
	if i := strings.Index(s, ". "); i > 0 {
		s = s[:i+1]
	}
	return oneLine(s, max)
}

func label(s string) *Obj { return newObj().Set("id", s) }
