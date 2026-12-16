package connectors

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/files"
	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Runtime sends connector actions and serves connector webhooks.
type Runtime struct {
	Resolver
	DB   *pg.Pool
	HTTP *http.Client // nil = a client with a 30 s timeout
	// Egress is the platform's egress policy (RANGKA_CONNECTOR_EGRESS); the zero value allows every address
	Egress     Egress
	transports transportCache
	// companyTransports is the guarded pool of company connectors, kept apart from transports: its policy differs
	companyTransports transportCache
	Now               func() time.Time
	// PublicURL is the site's public address (system.rk auth.issuer): {request.url} of a signed webhook message is
	// PublicURL + the path and query as received (contract 0086 §3); "" = the request's own scheme and host.
	PublicURL string
	Log       func(format string, args ...any)
	// StartFlow queues a flow with an event in qr (the transaction that records the event key; the server wires the
	// queue); nil = events are only audited.
	StartFlow func(ctx context.Context, qr pg.Querier, org, flow string, event map[string]any, uniqueKey string) error
	// Files stores the attachments a mail connector receives (contract 0068 §2); nil = files capability off.
	Files files.Store
	// FilesFull says the plan's file storage is full (contract 0057 §1): received attachments are then listed, not kept.
	FilesFull func() bool
	// OnNeedsAuth tells the owner that a connector which worked before was refused for its keys (contract 0080 §8);
	// nil = no notice. It runs after the error is audited and must not fail the call.
	OnNeedsAuth func(ctx context.Context, org, connector string)
	// MailTLS is the base TLS configuration of mail connections (tests trust their own certificate); nil = system roots.
	MailTLS *tls.Config
	// certTransports present a connector's client certificate (auth.tls, contract 0077 §3)
	certTransports certCache
	// http1Transports speak HTTP/1.1 only, one per guarded transport (contract 0085 §3)
	http1Transports transportCache
	// tokens holds, per org|connector, the OAuth2 token this instance obtained and the account it is for (contract
	// 0084 §3): a token whose account changed is due at once
	tokens sync.Map
	// flights holds one mutex per org|connector: one OAuth2 token request at a time in this instance (contract 0084 §4)
	flights sync.Map
	// Apps is the OAuth app registry's environment (contract 0090 §3): installation apps and the host.
	Apps OAuthApps
	// Own are the kernel's own database and listening addresses: db: and mqtt: connections never reach them
	Own []netip.AddrPort
	// install is this installation's random id (rk_installation), read once
	install   string
	installMu sync.Mutex
	// subs are the MQTT subscriptions the kernel keeps open (contract 0094 §2.4)
	subs subs
}

// maxResponse is how much of a vendor's answer the kernel reads; stored responses are cut to 4 KB after scrubbing.
const (
	maxResponse = 1 << 20
	maxStored   = 4 << 10
)

// CallError is a failed call. Its message is already scrubbed.
type CallError struct {
	Status    int
	Message   string
	Retryable bool
	// Duration is how long the request took when one was sent (audited as duration_ms, contract 0080 §1)
	Duration time.Duration
	// Code is the audit code when it is not call_failed (soap_fault, graphql_error, response_xml: contract 0093)
	Code string
}

func (e *CallError) Error() string { return e.Message }

// client picks the transport: a company connector (contract 0033 §2) and a host from an any_domain pattern (contract
// 0082 §4) always dial through the public policy (public), any other request follows the platform's policy.
func (rt *Runtime) client(public, secret bool, host string) *http.Client {
	c, _ := rt.clientCert(public, secret, host, nil) // without a certificate it never fails
	return c
}

// clientCert is client with a client certificate on the TLS connection (nil: none). The egress guard comes first
// and the certificate is layered on the guarded transport, so the certificate's transport dials through the policy
// and certTransports is the only cache that holds a certificate.
func (rt *Runtime) clientCert(public, secret bool, host string, cert *clientCertRef) (*http.Client, error) {
	return rt.clientFor(public, secret, host, cert, false, nil)
}

// clientFor is clientCert, and with http1 a transport that speaks HTTP/1.1 only (contract 0085 §3), layered on the
// guarded (and certificate) transport like the certificate is. refuse says whether a redirect target is a host of
// another environment of the connector (contract 0079 §2): such a redirect is refused with ErrEnvironmentHost, with
// or without a secret.
func (rt *Runtime) clientFor(public, secret bool, host string, cert *clientCertRef, http1 bool, refuse func(host string) bool) (*http.Client, error) {
	base := rt.HTTP
	if base == nil {
		base = &http.Client{Timeout: 30 * time.Second}
	}
	var c http.Client
	if public {
		c = *rt.Egress.forCompany().guard(base, &rt.companyTransports)
	} else {
		c = *rt.Egress.guard(base, &rt.transports)
	}
	if cert != nil {
		withCert, err := rt.certTransports.with(&c, public, cert, http1)
		if err != nil {
			return nil, err
		}
		c = *withCert
	} else if http1 {
		pinned, err := rt.http1Transports.pin(&c)
		if err != nil {
			return nil, err
		}
		c = *pinned
	}
	// a request that carries a secret follows redirects only to the same host (§5)
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if secret && (req.URL.Hostname() != host || req.URL.Scheme != "https") {
			return fmt.Errorf("%w: redirect to %s", ErrHostRefused, req.URL.Hostname())
		}
		if refuse != nil && refuse(req.URL.Hostname()) {
			return fmt.Errorf("%w: redirect to %s", ErrEnvironmentHost, req.URL.Hostname())
		}
		return nil
	}
	return &c, nil
}

// Call renders and sends one action for an org, maps its output and audits it (scrubbed). The rendered request lives
// only in this call.
func (rt *Runtime) Call(ctx context.Context, org, connector, action string, input map[string]any) (map[string]any, error) {
	if sb, err := store.IsSandbox(ctx, rt.DB, org); err != nil {
		return nil, err
	} else if sb {
		return rt.simulate(ctx, org, connector, action, input)
	}
	c, a, err := rt.Action(connector, action)
	if err != nil {
		return nil, &jobs.Permanent{Err: err}
	}
	if err := currencyRefusal(rt.Reg(), org, connector, action, c, a); err != nil { // contract 0159 §5
		return nil, rt.fail(ctx, org, connector, action, nil, err)
	}
	if err := rt.gate(ctx, org, connector, action, c); err != nil {
		return nil, rt.fail(ctx, org, connector, action, nil, err)
	}
	if mailOp(a) != "" { // a mail action (contract 0068)
		return rt.callMail(ctx, org, connector, action, c, a, input)
	}
	if sftpOp(a) != "" { // an sftp action (contract 0093 §6)
		return rt.callSFTP(ctx, org, connector, action, c, a, input)
	}
	if dbOp(a) != nil { // a database read (contract 0094 §1)
		return rt.callDB(ctx, org, connector, action, c, a, input)
	}
	if mqttOp(a) != nil { // an MQTT publish (contract 0094 §2.2)
		return rt.callMQTT(ctx, org, connector, action, c, a, input)
	}
	oauth := meta.Str(meta.AsMap(c["auth"]), "type") == "oauth2"
	var req *Rendered
	var resp *http.Response
	var start time.Time
	for attempt := 0; ; attempt++ {
		if req, err = rt.Render(ctx, org, connector, action, input); err != nil {
			return nil, rt.fail(ctx, org, connector, action, nil, err)
		}
		start = time.Now()
		if resp, err = rt.send(ctx, connector, c, req); err != nil {
			return nil, rt.fail(ctx, org, connector, action, req, err)
		}
		// an OAuth2 token the vendor refuses is replaced once and the request sent again (contract 0084 §4); the
		// second answer stands
		if resp.StatusCode != http.StatusUnauthorized || !oauth || attempt > 0 || req.token == "" {
			break
		}
		resp.Body.Close()
		if err := rt.obtainToken(ctx, org, connector, req.token); err != nil && !errors.Is(err, errNoOAuth) {
			return nil, rt.fail(ctx, org, connector, action, req, err)
		}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	took := time.Since(start)
	parsed, cerr := readAnswer(a, resp.StatusCode, raw, req.scrub, connector+"."+action)
	if cerr != nil {
		cerr.Duration = took
		return nil, rt.fail(ctx, org, connector, action, req, cerr)
	}
	out := mapOutput(a, parsed, answerMeta(resp.StatusCode, resp.Header, resp.Request.URL))
	out = req.scrub.Value(out).(map[string]any)
	data := map[string]any{"action": action, "host": req.Host, "status": resp.StatusCode, "output": out, "duration_ms": took.Milliseconds()}
	if req.Environment != "" { // contract 0079 §2: the audit says which environment the call went to
		data["environment"] = req.Environment
	}
	if isTesting(ctx) { // the test endpoint audits connector.test; the answer stays out of the audit (contract 0033 §3)
		delete(data, "output")
	}
	if err := store.Audit(ctx, rt.DB, org, "connector:"+connector, "connector.call", "connector/"+connector,
		fmt.Sprintf("%s → HTTP %d", action, resp.StatusCode), data); err != nil {
		rt.logf("connectors: audit: %v", err)
	}
	return out, nil
}

// prepare builds the HTTP request of a rendered call and the client that sends it.
func (rt *Runtime) prepare(ctx context.Context, connector string, c map[string]any, req *Rendered) (*http.Request, *http.Client, error) {
	hr, err := http.NewRequestWithContext(ctx, req.Method, req.URL, nil)
	if err != nil {
		return nil, nil, err
	}
	for k, v := range req.Headers {
		hr.Header.Set(k, v)
	}
	if req.HasBody() {
		// the exact bytes rendered (and signed); a streamed body opens its files as it is sent, and again on a redirect
		hr.Body, hr.ContentLength = req.OpenBody(), req.BodyLength()
		hr.GetBody = func() (io.ReadCloser, error) { return req.OpenBody(), nil }
		if hr.ContentLength == 0 {
			hr.Body, hr.GetBody = http.NoBody, func() (io.ReadCloser, error) { return http.NoBody, nil }
		}
		hr.Header.Set("Content-Type", req.ContentType)
	}
	if hr.Header.Get("Accept") == "" { // contract 0083 §6: an action may ask for another answer type
		hr.Header.Set("Accept", "application/json")
	}
	cl, err := rt.clientFor(meta.IsCompanyConnector(connector) || req.AnyDomain, req.Secret, req.Host, req.cert, req.http1, envRefusal(c, req.Environment))
	if err != nil {
		return nil, nil, err
	}
	if req.stream != nil {
		// a streamed body opens its files again on a same-host redirect and is never sent to another host (contract 0083 §7)
		next := cl.CheckRedirect
		host := hr.URL.Hostname()
		cl.CheckRedirect = func(r *http.Request, via []*http.Request) error {
			if !strings.EqualFold(r.URL.Hostname(), host) {
				return fmt.Errorf("%w: a file body is not sent on to %s", ErrRequestFile, r.URL.Hostname())
			}
			return next(r, via)
		}
	}
	return hr, cl, nil
}

// send prepares and sends a rendered request. A transport failure comes back as the error the queue sees.
func (rt *Runtime) send(ctx context.Context, connector string, c map[string]any, req *Rendered) (*http.Response, error) {
	hr, cl, err := rt.prepare(ctx, connector, c, req)
	if err != nil {
		return nil, err // not retried: the request or transport will not change
	}
	start := time.Now()
	resp, err := cl.Do(hr)
	if err != nil {
		err = redactURLError(err, req)
		switch {
		case errors.Is(err, ErrRequestFile):
			// a file that could not be read while sending, or a file body redirected to another host: request_file,
			// not retried (contract 0083 §7)
			return nil, err
		case errors.Is(err, ErrEnvironmentHost): // a redirect into another environment (contract 0079 §2), never retried
			return nil, err
		case errors.Is(err, ErrEgressRefused) && (meta.IsCompanyConnector(connector) || req.AnyDomain):
			return nil, err // connector_host_private, not retried
		}
		return nil, &CallError{Message: req.scrub.String(err.Error()), Retryable: !errors.Is(err, ErrHostRefused) && !errors.Is(err, ErrEgressRefused),
			Duration: time.Since(start)}
	}
	return resp, nil
}

// gate runs before anything is sent, once per call. A catalogue connector only refreshes its OAuth2 token when due.
// A company connector (contract 0033 §3, §4) runs only while its current content is tested (the owner's test run
// excepted), so an edited file sends nothing, not even an OAuth2 refresh; it then needs every required key
// (connector_needs_auth even when the action uses none of the missing ones), and a write action (method not GET) of a
// money-touching connector is sent only after the owner confirmed the writes of that content. Content that is not
// tested and lacks keys answers connector_needs_auth: the keys come first, then the test.
func (rt *Runtime) gate(ctx context.Context, org, connector, action string, c map[string]any) error {
	if !meta.IsCompanyConnector(connector) {
		if err := rt.refreshIfDue(ctx, org, connector); err != nil && !errors.Is(err, errNoOAuth) {
			return err
		}
		return nil
	}
	_, tested, writesOK, err := rt.checked(ctx, org, connector)
	if err != nil {
		return err
	}
	if !tested && !isTesting(ctx) {
		if err := rt.needsAuth(ctx, org, connector, c); err != nil {
			return err
		}
		return ErrUntested
	}
	// tested content (or the owner's test) may refresh an expired OAuth2 token: a missing access token is obtained here
	if err := rt.refreshIfDue(ctx, org, connector); err != nil && !errors.Is(err, errNoOAuth) {
		return err
	}
	if err := rt.needsAuth(ctx, org, connector, c); err != nil {
		return err
	}
	if writesOK {
		return nil
	}
	for _, w := range meta.WriteActions(c) {
		if w == action && rt.Reg().MoneyTouching(connector) {
			return ErrWritesUnconfirmed
		}
	}
	return nil
}

// needsAuth is ErrNeedsAuth when a required key of the connector is not set for org.
func (rt *Runtime) needsAuth(ctx context.Context, org, connector string, c map[string]any) error {
	missing, err := rt.missingAuth(ctx, org, connector, c)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: %s.%s is not set", ErrNeedsAuth, connector, strings.Join(missing, ", "))
	}
	return nil
}

// retryable follows the action's retry.on; without it, 429 and 5xx are retried.
func retryable(a map[string]any, status int) bool {
	on := meta.AsList(meta.AsMap(a["retry"])["on"])
	if len(on) == 0 {
		return status == 429 || status >= 500
	}
	for _, x := range on {
		if fmt.Sprint(x) == fmt.Sprint(status) {
			return true
		}
	}
	return false
}

// MaxAttempts is retry.max + 1 (at least 1).
func MaxAttempts(a map[string]any) int {
	switch n := meta.AsMap(a["retry"])["max"].(type) {
	case int64:
		return int(n) + 1
	case float64:
		return int(n) + 1
	}
	return 1
}

// readAnswer reads a vendor's answer by the action's response: (contract 0093 §1): JSON (else the scrubbed text),
// XML, or a SOAP envelope whose Fault fails the call; a GraphQL action's errors fail it too (§4). A non-2xx answer
// is an error with its scrubbed text, as before, or the SOAP fault it carries.
func readAnswer(a map[string]any, status int, raw []byte, scrub *Scrubber, name string) (any, *CallError) {
	format, lists := responseSpec(a)
	ok := status >= 200 && status <= 299
	if format == "soap" && len(bytes.TrimSpace(raw)) > 0 {
		body, fault, err := readSOAP(raw, soapNS(a))
		if fault != nil {
			return nil, &CallError{Status: status, Code: "soap_fault", Retryable: fault.retryable(a), Message: scrub.String(fault.message())}
		}
		if ok {
			if err != nil {
				return nil, xmlAnswerErr(status, name, err, scrub)
			}
			return applyLists(body, lists), nil
		}
	}
	text := scrub.String(string(raw))
	if !ok {
		return nil, &CallError{Status: status, Retryable: retryable(a, status), Message: fmt.Sprintf("%s: HTTP %d: %s", name, status, cut(text))}
	}
	switch format {
	case "xml":
		v, err := parseXML(raw)
		if err != nil {
			return nil, xmlAnswerErr(status, name, err, scrub)
		}
		return applyLists(v, lists), nil
	case "soap": // an empty 2xx answer: nothing in Body
		return map[string]any{}, nil
	}
	var parsed any
	if len(bytes.TrimSpace(raw)) > 0 && json.Unmarshal(raw, &parsed) != nil {
		parsed = text
	}
	if graphqlSpec(a) != nil {
		if e := graphqlCheck(a, parsed, scrub); e != nil {
			e.Status = status
			return nil, e
		}
	}
	return parsed, nil
}

// xmlAnswerErr is response_xml: an answer that does not parse, never retried (contract 0093 §1).
func xmlAnswerErr(status int, name string, err error, scrub *Scrubber) *CallError {
	detail := strings.TrimPrefix(err.Error(), ErrResponseXML.Error()+": ")
	return &CallError{Status: status, Code: "response_xml", Message: cut(scrub.String("response_xml: " + name + ": " + detail))}
}

func cut(s string) string {
	if len(s) > maxStored {
		return s[:maxStored] + "…"
	}
	return s
}

// mapOutput reads output: (name → CEL over the answer's fields, response, and http: the answer's status and headers,
// contract 0087 §2); without output: the whole answer is kept. http (nil for a mail action) wins over a body field of
// that name, which stays readable as response.http. An output whose expression fails is null (MapOutputChecked keeps
// the error).
func mapOutput(a map[string]any, parsed any, httpMeta map[string]any) map[string]any {
	out, _ := MapOutputChecked(a, parsed, httpMeta)
	return out
}

// fail audits connector.error (scrubbed) and returns the error the queue sees: a Permanent one when a retry cannot
// help (keys missing, a refused host, a status the action does not retry).
func (rt *Runtime) fail(ctx context.Context, org, connector, action string, req *Rendered, err error) error {
	scrub := (*Scrubber)(nil)
	if req != nil {
		scrub = req.scrub
	} else if s, e := rt.Scrubber(ctx, org, connector); e == nil {
		scrub = s
	}
	msg := scrub.String(err.Error())
	code := "call_failed"
	var ce *CallError
	permanent := true
	switch {
	case errors.Is(err, ErrNeedsAuth):
		code = "connector_needs_auth"
	case errors.Is(err, ErrHostRefused):
		code = "secret_host_refused"
	case errors.Is(err, ErrEnvironmentHost):
		code = "connector_environment_host_refused"
	case errors.Is(err, ErrEnvironmentGone):
		code = "connector_environment_gone"
	case errors.Is(err, ErrEgressRefused) && (meta.IsCompanyConnector(connector) || (req != nil && req.AnyDomain)):
		code = "connector_host_private"
	case errors.Is(err, ErrUntested):
		code = "connector_untested"
	case errors.Is(err, ErrWritesUnconfirmed):
		code = "connector_writes_unconfirmed"
	case errors.Is(err, ErrKeyInvalid):
		code = "connector_key_invalid"
	case errors.Is(err, ErrKeySent):
		code = "private_key_sent"
	case errors.Is(err, ErrSignValueInvalid):
		code = "sign_value_invalid"
	case errors.Is(err, ErrSignBodyTooLarge):
		code = "sign_body_too_large"
	case errors.Is(err, ErrBasicInvalid):
		code = "basic_invalid"
	case errors.Is(err, ErrRequestFile):
		code = "request_file"
	case errors.Is(err, ErrRequestBody):
		code = "request_body"
	case errors.Is(err, ErrConfig):
		code = "connector_config"
	case errors.Is(err, ErrTokenUnavailable):
		code, permanent = "oauth2_token_unavailable", false
	case errors.As(err, &ce):
		permanent = !ce.Retryable
		if ce.Code != "" {
			code = ce.Code
		}
	}
	data := map[string]any{"action": action, "code": code}
	if req != nil && req.Host != "" {
		data["host"] = req.Host // the resolved host (contract 0082 §6)
	}
	env := ""
	if req != nil {
		env = req.Environment
	} else {
		env = rt.EnvironmentName(ctx, org, connector)
	}
	if env != "" {
		data["environment"] = env
	}
	if ce != nil && ce.Status != 0 {
		data["status"] = ce.Status
	}
	if ce != nil && ce.Duration > 0 {
		data["duration_ms"] = ce.Duration.Milliseconds()
	}
	if aerr := store.Audit(context.WithoutCancel(ctx), rt.DB, org, "connector:"+connector, "connector.error", "connector/"+connector,
		action+": "+msg, data); aerr != nil {
		rt.logf("connectors: audit: %v", aerr)
	}
	// the vendor refused the keys a request carried (contract 0080 §8): a 401. A 403 is a missing scope or a
	// resource the key may not see, and a key that is simply missing tells no one
	if ce != nil && ce.Status == 401 && req != nil && req.Secret {
		rt.needsAuthNotice(ctx, org, connector)
	}
	if ce != nil && ce.Code != "" { // a coded message already starts with its code (contract 0093)
		msg = strings.TrimPrefix(msg, code+": ")
	}
	out := &CallError{Message: code + ": " + msg}
	if ce != nil {
		out.Status = ce.Status
	}
	if permanent {
		return &jobs.Permanent{Err: out}
	}
	return out
}

// needsAuthNotice calls OnNeedsAuth (contract 0080 §8), which dedupes per day first and then tells the owner only
// about a connector that has had a successful call or event before. The owner's test run never raises it.
func (rt *Runtime) needsAuthNotice(ctx context.Context, org, connector string) {
	if rt.OnNeedsAuth == nil || isTesting(ctx) || org == "" {
		return
	}
	rt.OnNeedsAuth(context.WithoutCancel(ctx), org, connector)
}

func (rt *Runtime) logf(format string, args ...any) {
	if rt.Log != nil {
		rt.Log(format, args...)
	}
}

func (rt *Runtime) now() time.Time {
	if rt.Now != nil {
		return rt.Now()
	}
	return time.Now()
}

// ResolvePort turns a call target into (connector, action): connector.action, or a port (payment.qris.create) that
// system.rk ports: maps to a connector which provides: it (contract 0002 §B).
func ResolvePort(reg *meta.Registry, call string) (string, string, error) {
	conn, action, ok := strings.Cut(call, ".")
	if !ok {
		return "", "", fmt.Errorf("%w: %s", ErrUnknown, call)
	}
	if reg.Connectors[conn] != nil {
		return conn, action, nil
	}
	i := strings.LastIndex(call, ".")
	port := call[:i]
	name, _ := meta.AsMap(reg.SystemConfig("ports"))[port].(string)
	c := reg.Connectors[name]
	if c == nil {
		return "", "", fmt.Errorf("%w: %s (no connector, and system.rk ports has no %s)", ErrUnknown, call, port)
	}
	data := meta.AsMap(c.Data)
	pv := meta.AsMap(data["provides"])
	if pv == nil {
		pv = meta.AsMap(meta.AsMap(data["experimental"])["provides"])
	}
	act, _ := pv[call].(string)
	if act == "" {
		return "", "", fmt.Errorf("%w: connector %s does not provide %s", ErrUnknown, name, call)
	}
	return name, act, nil
}

// simulate stands in for a call from the ruang coba (contract 0052 §2): nothing is sent. The action and its input
// go to the audit trail and the job result, so the owner sees what would have gone out. The sandbox has no
// connector keys, so the request is not rendered.
func (rt *Runtime) simulate(ctx context.Context, org, connector, action string, input map[string]any) (map[string]any, error) {
	if _, _, err := rt.Action(connector, action); err != nil {
		return nil, &jobs.Permanent{Err: err}
	}
	out := map[string]any{"simulated": true, "connector": connector, "action": action, "input": input}
	if env := rt.EnvironmentName(ctx, org, connector); env != "" {
		out["environment"] = env
	}
	if err := store.Audit(ctx, rt.DB, org, "connector:"+connector, "connector.simulated", "connector/"+connector,
		action+" (ruang coba: tidak dikirim)", out); err != nil {
		rt.logf("connectors: audit: %v", err)
	}
	return out, nil
}
