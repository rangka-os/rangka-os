// Package connectors runs connector.rk files (contract 0002 §A, with contract 0017 §5–§8 for secrets): outbound
// actions rendered in memory at send time, inbound webhooks verified against the org's secrets, and a scrubber that
// removes every active secret value of an (org, connector) before anything is written.
//
// Deterministic only: no LLM is in this path. A job stores the action, input, org and connector, never the rendered
// request.
package connectors

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/secrets"
)

// Error codes (contract 0017 §2, §5).
var (
	ErrNeedsAuth    = errors.New("connector_needs_auth")
	ErrHostRefused  = errors.New("secret_host_refused")
	ErrUnknown      = errors.New("unknown_connector_action")
	ErrNotInstalled = errors.New("connector_not_installed")
	// ErrKeyInvalid is a signing key or client certificate that does not parse; ErrKeySent is a request that would
	// carry a key that only signs (contract 0077 §4, §6). Neither is retried.
	ErrKeyInvalid = errors.New("connector_key_invalid")
	ErrKeySent    = errors.New("private_key_sent")
	// ErrSignValueInvalid is a value filled into auth.sign.value that would break its quoting (contract 0085 §2)
	ErrSignValueInvalid = errors.New("sign_value_invalid")
	// ErrSignBodyTooLarge is a body above maxSignBody that {request.body} would sign (contract 0087 §3)
	ErrSignBodyTooLarge = errors.New("sign_body_too_large")
	// ErrBasicInvalid is an auth.basic user name or password that cannot be sent (contract 0087 §5)
	ErrBasicInvalid = errors.New("basic_invalid")
	// ErrEnvironmentHost refuses a request to a host that only another environment of the connector names (contract
	// 0079 §2): a run in the sandbox never reaches production. Never retried.
	ErrEnvironmentHost = errors.New("connector_environment_host_refused")
	// ErrEnvironmentGone refuses a call pinned to an environment the connector no longer declares (contract 0079 §2):
	// it is never sent to another environment instead. Never retried.
	ErrEnvironmentGone = errors.New("connector_environment_gone")
	// ErrUntested and ErrWritesUnconfirmed are the send-time refusals of contract 0033 §3, §4 (never retried)
	ErrUntested          = errors.New("Penghubung ini belum diuji untuk isinya yang sekarang. Uji dulu di Pengaturan → Penghubung.")
	ErrWritesUnconfirmed = errors.New("Penghubung ini menyentuh uang dan pemilik usaha belum mengonfirmasi pengirimannya. Konfirmasi dulu di Pengaturan → Penghubung.")
)

// Rendered is one request, in memory only. It is dropped after the call.
type Rendered struct {
	Method  string
	URL     string
	Headers map[string]string
	Body    any // the rendered body tree before it is encoded (nil = none)
	// BodyBytes is the body exactly as sent when it is held in memory (nil = none or streamed). A signed request
	// (auth.sign) hashes the bytes sent, so Call sends them as they are and never encodes the body again.
	BodyBytes []byte
	// ContentType is the body's Content-Type, set from request.encoding (contract 0083 §6).
	ContentType string
	// stream is a body with file parts (multipart, raw file): read through OpenBody, files opened as they are reached.
	stream []bodySeg
	Secret bool
	Host   string
	// AnyDomain: the host came from an any_domain pattern (contract 0082 §4), so the request dials through the public
	// egress policy whatever the platform's policy is
	AnyDomain bool
	scrub     *Scrubber
	// cert is the connector's client certificate (auth.tls, contract 0077 §3)
	cert *clientCertRef
	// http1: the request is sent over HTTP/1.1 only, because its signature names the version (contract 0085 §3)
	http1 bool
	// Environment is the connector environment the request was rendered for (contract 0079 §2); "" without any.
	Environment string
	// token is the OAuth2 access token the request carries, so a 401 refreshes only that token (contract 0084 §4)
	token string
	// pathSecret is the escaped value of the secret the action sends in its URL path (secret_in_path, contract 0161);
	// SafeURL redacts it from the path. "" for every other action.
	pathSecret, pathField string
	// bodySecrets maps the value of each secret the action names in secret_in_body (contract 0163) to its field, so
	// Masked redacts it from the body whatever its length. nil for every other action.
	bodySecrets map[string]string
}

// Resolver reads a connector's settings and auth values for an org.
type Resolver struct {
	Reg     func() *meta.Registry
	Secrets *secrets.Service
	// ActiveEnv reads the stored active environment of a connector for an org (contract 0079 §2; "" = none stored);
	// nil = every connector runs in its default environment.
	ActiveEnv func(ctx context.Context, org, connector string) (string, error)
	// Attachments opens an attachment of an org that a file input names (contract 0083 §7); nil = file inputs fail
	// with request_file.
	Attachments func(ctx context.Context, org, id string) (*File, error)
}

// pinnedEnvKey carries the environment a call job was queued under (contract 0079 §2) into Render.
type pinnedEnvKey struct{}

// WithEnvironment pins the environment a call runs in: the one active when its job was queued, so a retry after a
// switch still goes where the call was meant to go. A name the connector no longer declares refuses the call
// (ErrEnvironmentGone).
func WithEnvironment(ctx context.Context, name string) context.Context {
	if name == "" {
		return ctx
	}
	return context.WithValue(ctx, pinnedEnvKey{}, name)
}

// EnvironmentFor resolves a stored (or pinned) environment name against the connector: that environment while the
// connector declares it, else its default. nil for a connector without environments.
func EnvironmentFor(c map[string]any, name string) *meta.Environment {
	envs := meta.ConnectorEnvironments(c)
	if e := meta.FindEnvironment(envs, name); e != nil {
		return e
	}
	return meta.FindEnvironment(envs, meta.DefaultEnvironment(envs))
}

// Environment is the environment a connector runs in for an org: the environment pinned on ctx (WithEnvironment),
// which the connector must still declare (else ErrEnvironmentGone), or else the stored choice while the connector
// still declares it, else its default (the first test environment, else the first listed). nil for a connector
// without environments.
func (r *Resolver) Environment(ctx context.Context, org, connector string, c map[string]any) (*meta.Environment, error) {
	envs := meta.ConnectorEnvironments(c)
	if pin, _ := ctx.Value(pinnedEnvKey{}).(string); pin != "" {
		if e := meta.FindEnvironment(envs, pin); e != nil {
			return e, nil
		}
		return nil, fmt.Errorf("%w: %s no longer has environment %s; the call was queued for it", ErrEnvironmentGone, connector, pin)
	}
	if len(envs) == 0 {
		return nil, nil
	}
	name := ""
	if r.ActiveEnv != nil {
		n, err := r.ActiveEnv(ctx, org, connector)
		if err != nil {
			return nil, err
		}
		name = n
	}
	return EnvironmentFor(c, name), nil
}

// EnvironmentName is the name of Environment, "" without environments or when it cannot be read (for audit rows).
func (r *Resolver) EnvironmentName(ctx context.Context, org, connector string) string {
	c, ok := r.connector(connector)
	if !ok {
		return ""
	}
	if e, err := r.Environment(ctx, org, connector, c); err == nil && e != nil {
		return e.Name
	}
	return ""
}

// envRefusal is the redirect check of a request rendered for the named environment: nil without one.
func envRefusal(c map[string]any, envName string) func(string) bool {
	if envName == "" {
		return nil
	}
	env := meta.FindEnvironment(meta.ConnectorEnvironments(c), envName)
	if env == nil {
		return nil
	}
	return func(h string) bool { return foreignHost(c, env, h) }
}

// foreignHost reports whether host is named by another environment of the connector and not by env (contract 0079 §2).
// Hosts compare without case and without a trailing dot (api.example.com. is api.example.com).
func foreignHost(c map[string]any, env *meta.Environment, host string) bool {
	host = meta.NormHost(host)
	if env == nil || env.Hosts()[host] {
		return false
	}
	for _, e := range meta.ConnectorEnvironments(c) {
		if e.Name != env.Name && e.Hosts()[host] {
			return true
		}
	}
	return false
}

var placeholder = regexp.MustCompile(`\{([a-z_][a-z0-9_]*(?:\.[a-z_][a-z0-9_]*)?)\}`)

// connector returns the connector's data and whether it exists.
func (r *Resolver) connector(name string) (map[string]any, bool) {
	c := r.Reg().Connectors[name]
	if c == nil {
		return nil, false
	}
	return meta.AsMap(c.Data), true
}

// Action returns an action's definition.
func (r *Resolver) Action(connector, action string) (map[string]any, map[string]any, error) {
	c, ok := r.connector(connector)
	if !ok {
		return nil, nil, fmt.Errorf("%w: %s.%s", ErrUnknown, connector, action)
	}
	for _, x := range meta.AsList(c["actions"]) {
		if a := meta.AsMap(x); meta.Str(a, "name") == action {
			return c, a, nil
		}
	}
	return nil, nil, fmt.Errorf("%w: %s.%s", ErrUnknown, connector, action)
}

// settings evaluates the connector's settings defaults (CEL).
func settings(c map[string]any) map[string]any {
	out := map[string]any{}
	for _, x := range meta.AsList(c["settings"]) {
		s := meta.AsMap(x)
		n := meta.Str(s, "name")
		src, ok := s["default"].(string)
		if n == "" || !ok {
			continue
		}
		if v, err := cel.Eval(src, &cel.Env{Vars: func(string) (any, bool) { return nil, false }}); err == nil {
			out[n] = cel.Unwrap(v)
		}
	}
	return out
}

func secretFields(c map[string]any) map[string]bool {
	out := map[string]bool{}
	for _, x := range meta.AsList(meta.AsMap(c["auth"])["fields"]) {
		f := meta.AsMap(x)
		if f["secret"] == true {
			out[meta.Str(f, "name")] = true
		}
	}
	return out
}

// pageURLKey carries the next page's URL (a poll following next:) into Render.
type pageURLKey struct{}

func varsEnv(vars map[string]any) *cel.Env {
	return &cel.Env{Vars: func(n string) (any, bool) { v, ok := vars[n]; return v, ok }}
}

// Render builds the request of an action for one org. Every {auth.x} is read from the secrets driver; a required
// auth field that is unset is ErrNeedsAuth. A request that carries a secret must use https and go to a declared host
// (hosts:, else the hosts the connector's own URLs name), or it is ErrHostRefused (contract 0017 §5).
func (r *Resolver) Render(ctx context.Context, org, connector, action string, input map[string]any) (*Rendered, error) {
	c, a, err := r.Action(connector, action)
	if err != nil {
		return nil, err
	}
	if ctx, _, err = r.withAccount(ctx, org, connector); err != nil {
		return nil, err
	}
	if op := mailOp(a); op != "" {
		// a mail action (contract 0068): the servers and the password, checked as Call will use them
		setup, err := r.renderMail(ctx, org, connector, c)
		if err != nil {
			return nil, err
		}
		srv, err := setup.server(c, connector, op)
		if err != nil {
			return nil, err
		}
		return &Rendered{Method: "MAIL", URL: srv.Addr(), Headers: map[string]string{}, Secret: true, Host: srv.Host, scrub: setup.scrub}, nil
	}
	if sftpOp(a) != "" {
		// an sftp action (contract 0093 §6): the server and the credential, checked as Call will use them
		setup, err := r.renderSFTP(ctx, org, connector, c)
		if err != nil {
			return nil, err
		}
		return &Rendered{Method: "SFTP", URL: setup.addr(), Headers: map[string]string{}, Secret: true, Host: setup.host, scrub: setup.scrub}, nil
	}
	if dbOp(a) != nil { // a database read (contract 0094 §1): the server and the password, checked as Call will use them
		s, err := r.renderDB(ctx, org, connector, c)
		if err != nil {
			return nil, err
		}
		return &Rendered{Method: "DB", URL: net.JoinHostPort(s.host, strconv.Itoa(s.port)), Headers: map[string]string{}, Secret: true, Host: s.host, scrub: s.scrub}, nil
	}
	if mqttOp(a) != nil { // an MQTT publish (contract 0094 §2.2)
		s, err := r.renderMQTT(ctx, org, connector, c)
		if err != nil {
			return nil, err
		}
		return &Rendered{Method: "MQTT", URL: net.JoinHostPort(s.host, strconv.Itoa(s.port)), Headers: map[string]string{}, Secret: true, Host: s.host, scrub: s.scrub}, nil
	}
	req := meta.AsMap(a["request"])
	set := settings(c)
	in := map[string]any{}
	for k, v := range input {
		in[k] = v
	}
	// input defaults (CEL over settings and input)
	for _, x := range meta.AsList(a["input"]) {
		f := meta.AsMap(x)
		n := meta.Str(f, "name")
		if _, ok := in[n]; ok || n == "" {
			continue
		}
		if src, ok := f["default"].(string); ok {
			if v, err := cel.Eval(src, varsEnv(map[string]any{"settings": set, "input": in})); err == nil {
				in[n] = cel.Unwrap(v)
			}
		} else if f["required"] == true {
			return nil, fmt.Errorf("input %s is required", n)
		}
	}
	scrub, err := r.Scrubber(ctx, org, connector)
	if err != nil {
		return nil, err
	}
	env, err := r.Environment(ctx, org, connector, c)
	if err != nil {
		return nil, err
	}
	sec := secretFields(c)
	never := neverSent(c)
	// the assertion's private key never leaves the kernel (contract 0084 §2)
	privateKey := strings.TrimPrefix(meta.Str(meta.AsMap(meta.AsMap(c["auth"])["assertion"]), "key"), "auth.")
	authVals := map[string]string{}
	carries := false
	pathField := meta.PathSecretField(c, a) // contract 0161
	pathSecret := ""
	bodyFields := meta.BodySecretFields(c, a) // contract 0163
	if len(bodyFields) > 0 {
		if err := bodySecretRefusal(connector, action, c, req, bodyFields); err != nil {
			return nil, err
		}
	}
	var lookupErr error
	lookup := func(name string, inURL, inQuery bool) (any, bool) {
		head, rest, dotted := strings.Cut(name, ".")
		var v any
		var ok bool
		switch {
		case dotted && head == "auth" && never[rest]:
			lookupErr = fmt.Errorf("%w: auth.%s signs requests and is never sent (%s.%s)", ErrKeySent, rest, connector, action)
			return nil, false
		case dotted && head == "auth" && privateKey != "" && rest == privateKey:
			lookupErr = fmt.Errorf("%w: %s.%s would send the assertion key %s", ErrKeySent, connector, action, rest)
			return nil, false
		case dotted && head == "auth":
			val, have, err := r.authValue(ctx, org, connector, rest)
			if err != nil {
				lookupErr = err
				return nil, false
			}
			if !have {
				if fieldRequired(c, rest) {
					lookupErr = fmt.Errorf("%w: %s.%s is not set", ErrNeedsAuth, connector, rest)
				}
				return nil, false
			}
			if sec[rest] {
				carries = true
			}
			authVals[rest] = val
			v, ok = val, true
		case dotted && head == "env":
			// a value the connector file fixes (a host, a base URL): inserted as it is, never escaped
			if env == nil {
				return nil, false
			}
			val, have := env.Values[rest]
			return val, have
		case dotted && head == "input":
			v, ok = in[rest]
		case dotted && head == "settings":
			v, ok = set[rest]
		case !dotted:
			v, ok = set[name]
		}
		if !ok || v == nil {
			return nil, false
		}
		if inURL {
			text := fmt.Sprint(v)
			if inQuery {
				return url.QueryEscape(text), true
			}
			if pathField != "" && name == "auth."+pathField {
				pathSecret = url.PathEscape(text)
			}
			return url.PathEscape(text), true
		}
		return v, true
	}
	render := func(x any, inURL bool) any { return template(x, inURL, lookup) }
	rawURL, _ := req["url"].(string)
	out := &Rendered{Method: strings.ToUpper(meta.Str(req, "method")), Headers: map[string]string{}, scrub: scrub}
	out.URL, _ = render(rawURL, true).(string)
	if pathField != "" {
		if err := pathSecretRefusal(connector, action, rawURL); err != nil {
			return nil, err
		}
		out.pathField, out.pathSecret = pathField, pathSecret
		if v, ok := authVals[pathField]; ok {
			scrub.addValue(pathField, v) // scrubbed by value too, even when the driver lists it under another version
		}
	}
	hdrs := meta.AsMap(req["headers"])
	hkeys := make([]string, 0, len(hdrs))
	for k := range hdrs {
		hkeys = append(hkeys, k)
	}
	sort.Strings(hkeys)
	for _, k := range hkeys {
		v := render(hdrs[k], false)
		switch v.(type) {
		case map[string]any, []any:
			// a map header is sent as JSON the kernel builds (contract 0083 §6: Dropbox-API-Arg)
			text, err := headerJSON(v)
			if err != nil {
				return nil, fmt.Errorf("header %s: %w", k, err)
			}
			out.Headers[k] = text
			continue
		}
		if v != nil && fmt.Sprint(v) != "" {
			out.Headers[k] = fmt.Sprint(v)
		}
	}
	if q := meta.AsMap(req["query"]); len(q) > 0 {
		u, err := url.Parse(out.URL)
		if err != nil {
			return nil, fmt.Errorf("url: %w", err)
		}
		vals := u.Query()
		keys := make([]string, 0, len(q))
		for k := range q {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if v := render(q[k], false); v != nil && fmt.Sprint(v) != "" {
				vals.Set(k, fmt.Sprint(v))
			}
		}
		u.RawQuery = vals.Encode()
		out.URL = u.String()
	}
	if next, ok := ctx.Value(pageURLKey{}).(string); ok && next != "" {
		// a poll following the answer's next page (next_url): the vendor's URL replaces the rendered one, on the
		// same host only; its scheme stays the action's (a vendor that links http:// keeps https)
		orig, err1 := url.Parse(out.URL)
		nu, err2 := url.Parse(next)
		if err1 == nil && err2 == nil && nu.Host == "" && strings.HasPrefix(next, "/") && !strings.HasPrefix(next, "//") {
			nu = orig.ResolveReference(nu) // a path on the action's host
		}
		if err1 != nil || err2 != nil || nu.Host == "" {
			return nil, fmt.Errorf("next page %q is not a URL", scrub.String(next))
		}
		if !strings.EqualFold(nu.Hostname(), orig.Hostname()) || nu.Port() != orig.Port() {
			return nil, fmt.Errorf("%w: next page of %s.%s on %s, not %s", ErrHostRefused, connector, action, nu.Hostname(), orig.Hostname())
		}
		nu.Scheme = orig.Scheme
		nu.User = nil
		out.URL = nu.String()
	}
	var body pendingBody
	if b, ok := req["body"]; ok {
		var err error
		body, err = renderBody(encodingOf(req), b, fileInputs(a), in, out.Headers, render, lookup)
		if err != nil {
			return nil, err
		}
		out.Body = body.rendered
		for _, f := range bodyFields { // contract 0163: scrubbed in every form, and masked as a whole value
			if v, ok := authVals[f]; ok {
				scrub.addValue(f, v)
				if out.bodySecrets == nil {
					out.bodySecrets = map[string]string{}
				}
				out.bodySecrets[v] = f
			}
		}
	}
	if g := meta.AsMap(req["graphql"]); g != nil {
		// GraphQL (contract 0093 §4): the query as written, the variables rendered like a JSON body
		out.Body = graphqlBody(g, render)
		// a JSON body for 0083's encoder (contract 0093 §8): request.body and request.encoding are not allowed here
		body = pendingBody{enc: encJSON, rendered: out.Body, present: true}
		setDefault(out.Headers, "Accept", "application/graphql-response+json, application/json")
	}
	if sp := meta.AsMap(req["soap"]); sp != nil {
		// SOAP (contract 0093 §3): the kernel builds the envelope; the WS-Security password is put in here, never by
		// a template
		var creds *soapCreds
		if ws := meta.AsMap(sp["security"]); ws != nil {
			pw, _ := ws["password"].(string)
			m := placeholder.FindStringSubmatch(pw)
			field, isAuth := "", false
			if m != nil && m[0] == pw {
				field, isAuth = strings.CutPrefix(m[1], "auth.")
			}
			if !isAuth || !sec[field] {
				return nil, fmt.Errorf("%w: soap.security.password of %s.%s must be {auth.<secret field>}", ErrRequestBody, connector, action)
			}
			val, have, err := r.authValue(ctx, org, connector, field)
			if err != nil {
				return nil, err
			}
			if !have {
				return nil, fmt.Errorf("%w: %s.%s is not set", ErrNeedsAuth, connector, field)
			}
			carries = true
			scrub.Add(field, val)
			user := ""
			if u := template(ws["username"], false, lookup); u != nil {
				user = fmt.Sprint(u)
			}
			creds = &soapCreds{username: user, password: val, kind: orDefault(meta.Str(ws, "password_type"), "text")}
		}
		if lookupErr == nil {
			env, err := buildSOAP(sp, lookup, creds)
			if err != nil {
				return nil, err
			}
			out.Body = nil
			out.BodyBytes = env.body
			out.ContentType = env.contentType
			for k := range out.Headers {
				if strings.EqualFold(k, "SOAPAction") || strings.EqualFold(k, "Content-Type") {
					delete(out.Headers, k)
				}
			}
			if env.soapAction != "" {
				out.Headers["SOAPAction"] = env.soapAction
			}
			setDefault(out.Headers, "Accept", env.accept)
		}
	} else if format, _ := responseSpec(a); format == "xml" {
		setDefault(out.Headers, "Accept", "application/xml")
	} else if format == "soap" {
		setDefault(out.Headers, "Accept", "text/xml, application/soap+xml")
	}
	if lookupErr != nil {
		return nil, lookupErr
	}
	// auth.type basic: auth.basic's user name and password (contract 0087 §5); without it, the first secret field is
	// the user name (Xendit: the secret key, empty password)
	if bs := meta.AsMap(meta.AsMap(c["auth"])["basic"]); bs != nil && meta.Str(meta.AsMap(c["auth"]), "type") == "basic" && out.Headers["Authorization"] == "" {
		cred, err := r.renderBasic(ctx, org, connector, c, bs, set, never, scrub)
		if err != nil {
			return nil, err
		}
		out.Headers["Authorization"] = "Basic " + cred
		scrub.Add("basic", cred)
		carries = true
	} else if meta.Str(meta.AsMap(c["auth"]), "type") == "basic" && out.Headers["Authorization"] == "" {
		for _, x := range meta.AsList(meta.AsMap(c["auth"])["fields"]) {
			f := meta.AsMap(x)
			if f["secret"] != true {
				continue
			}
			n := meta.Str(f, "name")
			if never[n] {
				return nil, fmt.Errorf("%w: auth.type basic would send auth.%s, which signs requests (%s)", ErrKeySent, n, connector)
			}
			v, have, err := r.authValue(ctx, org, connector, n)
			if err != nil {
				return nil, err
			}
			if !have {
				return nil, fmt.Errorf("%w: %s.%s is not set", ErrNeedsAuth, connector, n)
			}
			basic := base64.StdEncoding.EncodeToString([]byte(v + ":"))
			out.Headers["Authorization"] = "Basic " + basic
			scrub.Add(n, basic)
			carries = true
			break
		}
	}
	// oauth2: the access token goes in the Authorization header unless the action sets one
	if meta.Str(meta.AsMap(c["auth"]), "type") == "oauth2" && out.Headers["Authorization"] == "" {
		v, have, err := r.authValue(ctx, org, connector, "access_token")
		if err != nil {
			return nil, err
		}
		if !have {
			return nil, fmt.Errorf("%w: %s.access_token is not set", ErrNeedsAuth, connector)
		}
		out.Headers["Authorization"] = "Bearer " + v
		out.token = v
		carries = true
	}
	// auth.tls: the client certificate goes on the TLS connection (contract 0077 §3)
	if spec := meta.AsMap(meta.AsMap(c["auth"])["tls"]); spec != nil {
		cert, id, err := r.clientCert(ctx, org, connector, spec)
		if err != nil {
			return nil, err
		}
		out.cert = &clientCertRef{cert: cert, id: id, slot: org + "|" + connector}
		carries = true
	}
	if v, ok := authVals["access_token"]; ok && out.token == "" {
		out.token = v // the action names the token itself (Authorization: Zoho-oauthtoken {auth.access_token})
	}
	hosts, err := r.hostsFor(ctx, org, connector, c)
	if err != nil {
		return nil, err
	}
	// a URL that writes an account host pattern goes only to the host the org's value resolves to, secret or not
	// (contract 0082 §6): a value that fails its pattern sends nothing
	account := hosts.pattern(meta.URLHost(rawURL))
	u, err := url.Parse(out.URL)
	if err != nil || u.Host == "" {
		if account {
			return nil, hosts.refuse(connector, action, "")
		}
		return nil, fmt.Errorf("url %q does not render to an absolute URL", out.SafeURL())
	}
	if body.present && out.BodyBytes == nil && out.Method != "GET" {
		if err := r.encode(ctx, org, req, body, out); err != nil {
			return nil, err
		}
	}
	// auth.sign: an HMAC over canonical lines (DOKU Non-SNAP), contract 0002 refinement of 11 Nov 2026; AWS SigV4 and
	// RSA-SHA256, contract 0077
	// an action with sign: false is not signed (contract 0087 §4), but a connector with auth.sign keeps https and its
	// declared hosts on every action, signed or not
	spec := parseSign(meta.AsMap(c["auth"])["sign"])
	if spec != nil {
		carries = true
	}
	if spec != nil && a["sign"] != false {
		spec.never = never
		spec.secret = sec
		authFn := func(field string) (string, bool, error) {
			if privateKey != "" && field == privateKey && field != strings.TrimPrefix(spec.key, "auth.") {
				return "", false, fmt.Errorf("%w: auth.sign would send the assertion key %s", ErrKeySent, field)
			}
			v, have, err := r.authValue(ctx, org, connector, field)
			if err != nil || !have {
				return "", false, err
			}
			if sec[field] || field == spec.key || field == spec.sessionToken {
				scrub.Add(field, v)
			}
			return v, true, nil
		}
		if err := signRequest(spec, out, u.EscapedPath(), authFn, set); err != nil {
			return nil, err
		}
		// a signed request carries a secret whether or not its key field is marked secret (contract 0077 §4)
		carries = true
	}
	out.Host = strings.ToLower(u.Hostname())
	out.Secret = carries
	if env != nil {
		out.Environment = env.Name
		if foreignHost(c, env, out.Host) {
			return nil, fmt.Errorf("%w: %s.%s runs in environment %s and may not call %s", ErrEnvironmentHost, connector, action, env.Name, out.Host)
		}
	}
	out.AnyDomain = hosts.anyDomain[out.Host]
	if carries || account {
		if carries && u.Scheme != "https" {
			return nil, fmt.Errorf("%w: %s.%s sends a secret over %s", ErrHostRefused, connector, action, u.Scheme)
		}
		if !hosts.allowed[out.Host] {
			return nil, hosts.refuse(connector, action, out.Host)
		}
	}
	if account && u.Host != strings.ToLower(u.Host) {
		u.Host = strings.ToLower(u.Host) // the request goes to the resolved host as it is written (contract 0082 §2)
		out.URL = u.String()
	}
	return out, nil
}

// hostSet is where a request of a connector may go for one org (contract 0017 §5, 0082 §6): the fixed hosts, and each
// account host pattern resolved with the org's value.
type hostSet struct {
	allowed   map[string]bool
	anyDomain map[string]bool // resolved from an any_domain pattern (contract 0082 §4)
	templates map[string]bool // the patterns' host templates ({auth.subdomain}.zendesk.com)
	invalid   []string        // why a value did not resolve, for the refusal
}

// pattern reports whether a URL's host template is one of the connector's account host patterns.
func (h hostSet) pattern(template string) bool {
	return strings.Contains(template, "{") && h.templates[template]
}

func (h hostSet) refuse(connector, action, host string) error {
	if host == "" {
		host = "an account host that does not render"
	}
	if len(h.invalid) > 0 {
		return fmt.Errorf("%w: %s.%s may not send to %s (%s)", ErrHostRefused, connector, action, host, strings.Join(h.invalid, "; "))
	}
	return fmt.Errorf("%w: %s.%s may not send a secret to %s", ErrHostRefused, connector, action, host)
}

// hostsFor resolves the connector's hosts: for one org. Without hosts: it is the hosts the connector's own URLs name
// (allowedHosts). A pattern whose field is unset or whose value fails the pattern adds nothing (contract 0082 §2).
func (r *Resolver) hostsFor(ctx context.Context, org, connector string, c map[string]any) (hostSet, error) {
	out := hostSet{allowed: map[string]bool{}, anyDomain: map[string]bool{}, templates: map[string]bool{}}
	if _, declared := meta.HostsDeclared(c); !declared {
		out.allowed = allowedHosts(c)
		return out, nil
	}
	for _, rule := range meta.HostRules(c) {
		switch {
		case !rule.Usable():
		case rule.Fixed != "":
			out.allowed[rule.Fixed] = true
		default:
			out.templates[rule.Template()] = true
			val, have, err := r.authValue(ctx, org, connector, rule.Field)
			if err != nil {
				return out, err
			}
			if !have {
				continue
			}
			host, err := rule.Resolve(val)
			if err != nil {
				out.invalid = append(out.invalid, err.Error())
				continue
			}
			out.allowed[host] = true
			if rule.AnyDomain {
				out.anyDomain[host] = true
			}
		}
	}
	return out, nil
}

// basicPlaceholder is any {...} in an auth.basic template; only {auth.<field>} and {settings.<field>} fill.
var basicPlaceholder = regexp.MustCompile(`\{[^{}]*\}`)

// renderBasic is base64(username ":" password) of auth.basic (contract 0087 §5). An unset field is ErrNeedsAuth, a key
// that only signs is ErrKeySent, and a user name with ':' or a control character (or a password with a control
// character) is ErrBasicInvalid: it would change the credential or the header.
func (r *Resolver) renderBasic(ctx context.Context, org, connector string, c, spec, set map[string]any, never map[string]bool, scrub *Scrubber) (string, error) {
	sec := secretFields(c)
	var parts [2]string
	for i, k := range []string{"username", "password"} {
		tpl, ok := spec[k].(string)
		if !ok {
			return "", fmt.Errorf("%w: auth.basic.%s is not text (%s)", ErrBasicInvalid, k, connector)
		}
		var ferr error
		parts[i] = basicPlaceholder.ReplaceAllStringFunc(tpl, func(ph string) string {
			if ferr != nil {
				return ""
			}
			scope, name, _ := strings.Cut(ph[1:len(ph)-1], ".")
			switch scope {
			case "auth":
				if never[name] {
					ferr = fmt.Errorf("%w: auth.basic names auth.%s, which signs requests and is never sent (%s)", ErrKeySent, name, connector)
					return ""
				}
				v, have, err := r.authValue(ctx, org, connector, name)
				if err != nil {
					ferr = err
					return ""
				}
				if !have || v == "" {
					ferr = fmt.Errorf("%w: %s.%s is not set", ErrNeedsAuth, connector, name)
					return ""
				}
				if sec[name] {
					scrub.Add(name, v)
				}
				return v
			case "settings":
				if v, ok := set[name]; ok && v != nil {
					return fmt.Sprint(v)
				}
				ferr = fmt.Errorf("%w: auth.basic names %s, which has no value (%s)", ErrBasicInvalid, ph, connector)
				return ""
			}
			ferr = fmt.Errorf("%w: auth.basic takes {auth.<field>} and {settings.<field>}, not %s (%s)", ErrBasicInvalid, ph, connector)
			return ""
		})
		if ferr != nil {
			return "", ferr
		}
	}
	ctl := func(r rune) bool { return r < 0x20 || r == 0x7f }
	if strings.ContainsRune(parts[0], ':') || strings.ContainsFunc(parts[0], ctl) || strings.ContainsFunc(parts[1], ctl) {
		return "", fmt.Errorf("%w: the user name holds ':' or a control character, or the password a control character (%s)", ErrBasicInvalid, connector)
	}
	return base64.StdEncoding.EncodeToString([]byte(parts[0] + ":" + parts[1])), nil
}

// setDefault sets a header unless the action declares it (in any case).
func setDefault(h map[string]string, name, value string) {
	if _, ok := headerIn(h, name); !ok {
		h[name] = value
	}
}

func headerIn(h map[string]string, name string) (string, bool) {
	for k, v := range h {
		if strings.EqualFold(k, name) {
			return v, true
		}
	}
	return "", false
}

// missingAuth lists the auth fields the connector needs that are not set for the org: every required field, and the
// access token of an oauth2 connector whose owner brings it (grant refresh_token; with client_credentials and
// jwt_bearer the kernel obtains it, contract 0084 §3). Render treats the same fields as ErrNeedsAuth when a request
// uses them.
func (r *Resolver) missingAuth(ctx context.Context, org, connector string, c map[string]any) ([]string, error) {
	var out []string
	for _, x := range meta.AsList(meta.AsMap(c["auth"])["fields"]) {
		n := meta.Str(meta.AsMap(x), "name")
		if n == "" || !fieldRequired(c, n) {
			continue
		}
		if _, have, err := r.authValue(ctx, org, connector, n); err != nil {
			return nil, err
		} else if !have {
			out = append(out, n)
		}
	}
	if meta.Str(meta.AsMap(c["auth"]), "type") == "oauth2" && !kernelObtains(c) {
		if _, have, err := r.authValue(ctx, org, connector, "access_token"); err != nil {
			return nil, err
		} else if !have {
			out = append(out, "access_token")
		}
	}
	return out, nil
}

func fieldRequired(c map[string]any, field string) bool {
	for _, x := range meta.AsList(meta.AsMap(c["auth"])["fields"]) {
		f := meta.AsMap(x)
		if meta.Str(f, "name") == field {
			return f["required"] != false
		}
	}
	return true
}

// allowedHosts is the fixed hosts of hosts: (account host patterns need the org's values: hostsFor), else the hosts
// the connector's own action URLs name after templating with the settings' defaults (an input- or auth-templated host
// is never allowed to carry a secret).
func allowedHosts(c map[string]any) map[string]bool {
	out := map[string]bool{}
	if _, ok := meta.HostsDeclared(c); ok {
		for _, rule := range meta.HostRules(c) {
			if rule.Usable() && rule.Fixed != "" {
				out[rule.Fixed] = true
			}
		}
		return out
	}
	set := settings(c)
	for _, x := range meta.AsList(c["actions"]) {
		raw := meta.Str(meta.AsMap(meta.AsMap(x)["request"]), "url")
		for k, v := range set {
			raw = strings.ReplaceAll(raw, "{"+k+"}", fmt.Sprint(v))
		}
		h := meta.URLHost(raw)
		if h != "" && !strings.ContainsAny(h, "{$") {
			out[h] = true
		}
	}
	return out
}

// template fills {placeholders}. A string that is exactly one placeholder takes the raw value (a list stays a
// list); a placeholder without a value makes the whole string (or map entry) absent.
func template(x any, inURL bool, lookup func(name string, inURL, inQuery bool) (any, bool)) any {
	switch t := x.(type) {
	case string:
		if m := placeholder.FindStringSubmatch(t); m != nil && m[0] == t && !inURL {
			v, ok := lookup(m[1], false, false)
			if !ok {
				return nil
			}
			return v
		}
		missing := false
		q := strings.Index(t, "?")
		out := placeholder.ReplaceAllStringFunc(t, func(s string) string {
			pos := strings.Index(t, s)
			v, ok := lookup(s[1:len(s)-1], inURL, inURL && q >= 0 && pos > q)
			if !ok {
				missing = missing || !inURL
				return ""
			}
			return fmt.Sprint(v)
		})
		if missing {
			return nil
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, v := range t {
			if r := template(v, false, lookup); r != nil {
				out[k] = r
			}
		}
		return out
	case []any:
		out := []any{}
		for _, v := range t {
			if r := template(v, false, lookup); r != nil {
				out = append(out, r)
			}
		}
		return out
	}
	return x
}

// authValue reads an auth field for one request. For a connector with account fields (contract 0082 §5) the
// request uses one snapshot of them, read uncached (withAccount), and a secret counts as set only when it was
// entered for that account: a secret of another account, a stale cache entry or a token an OAuth2 refresh stored for
// the old host is unset, so the call is connector_needs_auth and nothing is sent.
func (r *Resolver) authValue(ctx context.Context, org, connector, field string) (string, bool, error) {
	if r.Secrets == nil {
		return "", false, nil
	}
	c, _ := r.connector(connector)
	fields := meta.AccountFields(c)
	if len(fields) == 0 {
		return r.Secrets.Value(ctx, org, connector, field)
	}
	snap, ok := ctx.Value(accountKey{connector}).(*accountSnap)
	if !ok {
		var err error
		if snap, err = r.account(ctx, org, connector); err != nil {
			return "", false, err
		}
	}
	for _, f := range fields {
		if f == field {
			v, have := snap.vals[field]
			return v, have, nil
		}
	}
	v, account, have, err := r.Secrets.ValueAccount(ctx, org, connector, field)
	if err != nil || !have {
		return "", false, err
	}
	if secretFields(c)[field] && (!snap.complete || account != snap.account) {
		return "", false, nil // entered for another account (contract 0082 §5)
	}
	return v, true, nil
}

// accountSnap is one uncached read of a connector's account fields: the values a request uses, and the binding a
// secret must carry to go with it.
type accountSnap struct {
	vals     map[string]string
	account  string
	complete bool
}

type accountKey struct{ connector string }

func (r *Resolver) account(ctx context.Context, org, connector string) (*accountSnap, error) {
	vals, account, complete, err := r.Secrets.Account(ctx, org, connector)
	if err != nil {
		return nil, err
	}
	return &accountSnap{vals: vals, account: account, complete: complete}, nil
}

// withAccount pins one snapshot of the connector's account fields for everything one request reads.
func (r *Resolver) withAccount(ctx context.Context, org, connector string) (context.Context, *accountSnap, error) {
	if snap, ok := ctx.Value(accountKey{connector}).(*accountSnap); ok {
		return ctx, snap, nil
	}
	if r.Secrets == nil {
		return ctx, &accountSnap{vals: map[string]string{}, complete: true}, nil
	}
	c, _ := r.connector(connector)
	if len(meta.AccountFields(c)) == 0 {
		return ctx, &accountSnap{vals: map[string]string{}, complete: true}, nil
	}
	snap, err := r.account(ctx, org, connector)
	if err != nil {
		return ctx, nil, err
	}
	return context.WithValue(ctx, accountKey{connector}, snap), snap, nil
}
