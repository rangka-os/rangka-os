package connectors

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	paho "github.com/eclipse/paho.mqtt.golang"
	"github.com/eclipse/paho.mqtt.golang/packets"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// MQTT (contract 0094 §2): a connector with a top-level mqtt: block names an MQTT 3.1.1 broker reached over TLS. An
// action with mqtt: {publish} sends its payload: to a topic (a call job like any other); a trigger with via: mqtt is
// a subscription the kernel keeps open while an installed flow listens to it. A message is acknowledged only after
// its events are stored.

// MQTT error codes (contract 0094 §2); none is retried.
var (
	ErrMQTTConfig   = errors.New("mqtt_config")
	ErrMQTTTLS      = errors.New("mqtt_tls")
	ErrMQTTInput    = errors.New("mqtt_input")
	ErrMQTTTopic    = errors.New("mqtt_topic")
	ErrMQTTAuth     = errors.New("mqtt_auth")
	ErrMQTTTooLarge = errors.New("mqtt_too_large")
)

var mqttCodes = []error{ErrMQTTConfig, ErrMQTTTLS, ErrMQTTInput, ErrMQTTTopic, ErrMQTTAuth, ErrMQTTTooLarge}

// Limits of contract 0094 §2.
const (
	mqttMaxPayload  = 256 << 10
	mqttMaxTopic    = 512
	mqttConnect     = 10 * time.Second
	mqttAckWait     = 10 * time.Second
	mqttKeepAlive   = 30 * time.Second
	mqttMinInterval = 20 * time.Millisecond // 50 messages a second per connection
)

// mqttOp is an action's mqtt: block, nil for an action of another kind.
func mqttOp(a map[string]any) map[string]any {
	m, _ := a["mqtt"].(map[string]any)
	return m
}

// mqttSetup is a connector's mqtt: block rendered for one org, in memory only.
type mqttSetup struct {
	host, user, password    string
	port                    int
	tlsMode, ca, serverName string
	private                 bool
	scrub                   *Scrubber
	fingerprint             string // of the rendered values: a key change reconnects a subscription
}

func (r *Resolver) renderMQTT(ctx context.Context, org, connector string, c map[string]any) (*mqttSetup, error) {
	b, err := r.renderBlock(ctx, org, connector, c, "mqtt", ErrMQTTConfig)
	if err != nil {
		return nil, err
	}
	spec := meta.AsMap(c["mqtt"])
	s := &mqttSetup{host: strings.ToLower(b.get("broker")), port: 8883, user: b.get("username"), password: b.password,
		tlsMode: meta.Str(spec, "tls"), ca: b.get("ca"), serverName: b.get("server_name"),
		private: meta.Str(spec, "network") == "private", scrub: b.scrub}
	if p := b.get("port"); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 || n > 65535 {
			return nil, &jobs.Permanent{Err: fmt.Errorf("%w: port %q is not a number", ErrMQTTConfig, p)}
		}
		s.port = n
	}
	if err := checkHost(c, connector, s.host); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{s.host, strconv.Itoa(s.port), s.user, s.password, s.tlsMode, s.ca, s.serverName}, "\x00")))
	s.fingerprint = hex.EncodeToString(sum[:])
	return s, nil
}

// mqttClientID is rk- and 20 hex of SHA-256 over the installation's random id, the org, the connector, the role, the
// broker and the user name: a subscriber's id is stable, so the broker keeps its session across reconnects, and two
// installations or orgs never share one, even when their org ids are the same (review L1).
func mqttClientID(install, org, connector, role string, s *mqttSetup) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{install, org, connector, role, s.host, strconv.Itoa(s.port), s.user}, "\x00")))
	return "rk-" + hex.EncodeToString(sum[:10])
}

// installationID is this installation's random id, made once and kept in rk_installation.
func (rt *Runtime) installationID(ctx context.Context) (string, error) {
	rt.installMu.Lock()
	defer rt.installMu.Unlock()
	if rt.install != "" {
		return rt.install, nil
	}
	b := make([]byte, 16)
	rand.Read(b) //nolint:errcheck // crypto/rand does not fail
	if _, err := rt.DB.Exec(ctx, `insert into rk_installation (id) select $1 where not exists (select 1 from rk_installation)`, hex.EncodeToString(b)); err != nil {
		return "", fmt.Errorf("installation id: %w", err)
	}
	res, err := rt.DB.Query(ctx, `select id from rk_installation order by created_at, id limit 1`)
	if err != nil || len(res.Rows) == 0 {
		return "", fmt.Errorf("installation id: %v", err)
	}
	rt.install, _ = res.Rows[0][0].(string)
	return rt.install, nil
}

// mqttClient builds a client that dials through the egress policy and speaks MQTT 3.1.1 over TLS. Reconnects are
// the kernel's (the subscription loop), never paho's.
func (rt *Runtime) mqttClient(connector string, s *mqttSetup, id string, clean bool, rec *dialRecord, over *atomic.Bool) (*paho.ClientOptions, error) {
	tlsCfg, err := transportTLS(s.tlsMode, s.ca, s.serverName, s.host)
	if err != nil {
		return nil, &jobs.Permanent{Err: fmt.Errorf("%w: %v", ErrMQTTTLS, err)}
	}
	dial := rt.transportDial(connector, s.private, rec, mqttConnect)
	addr := net.JoinHostPort(s.host, strconv.Itoa(s.port))
	o := paho.NewClientOptions()
	o.AddBroker("tls://" + addr)
	o.SetCustomOpenConnectionFn(func(_ *url.URL, _ paho.ClientOptions) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(context.Background(), mqttConnect)
		defer cancel()
		raw, err := dial(ctx, "tcp", addr)
		if err != nil {
			return nil, err
		}
		tc := tls.Client(raw, tlsCfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			raw.Close()
			return nil, fmt.Errorf("%w: %v", ErrMQTTTLS, err)
		}
		return &mqttGuard{Conn: tc, max: mqttMaxPacket, over: over}, nil
	})
	o.SetClientID(id)
	o.SetUsername(s.user)
	o.SetPassword(s.password)
	o.SetCleanSession(clean)
	o.SetProtocolVersion(4)
	o.SetAutoReconnect(false)
	o.SetConnectRetry(false)
	o.SetResumeSubs(false)
	o.SetKeepAlive(mqttKeepAlive)
	o.SetPingTimeout(10 * time.Second)
	o.SetConnectTimeout(mqttConnect)
	o.SetWriteTimeout(mqttAckWait)
	o.SetOrderMatters(true)
	o.SetAutoAckDisabled(true)
	return o, nil
}

// mqttConnectErr maps a refused CONNECT to a code: a bad user name or password, or not authorised, is mqtt_auth.
func mqttConnectErr(err error) error {
	switch {
	case errors.Is(err, packets.ErrorRefusedBadUsernameOrPassword), errors.Is(err, packets.ErrorRefusedNotAuthorised):
		return &jobs.Permanent{Err: fmt.Errorf("%w: the broker refused the login (%v)", ErrMQTTAuth, err)}
	case errors.Is(err, ErrMQTTTLS), errors.Is(err, ErrEgressRefused):
		return err
	}
	return err
}

// mqttTopic fills a publish topic: each value is one level, so a value holding /, +, # or a control character is
// refused, and so is a topic that would start with $.
func mqttTopic(tmpl string, set, in map[string]any) (string, error) {
	if p := meta.TopicProblem(tmpl, true); p != "" {
		return "", &jobs.Permanent{Err: fmt.Errorf("%w: %s", ErrMQTTTopic, p)}
	}
	var bad error
	out := placeholder.ReplaceAllStringFunc(tmpl, func(h string) string {
		head, rest, _ := strings.Cut(h[1:len(h)-1], ".")
		var v any
		switch head {
		case "input":
			v = in[rest]
		case "settings":
			v = set[rest]
		}
		t := ""
		if v != nil {
			t = fmt.Sprint(dbParam(v))
		}
		if t == "" || strings.ContainsAny(t, "/+#") || strings.IndexFunc(t, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
			bad = fmt.Errorf("%w: %s fills a topic level with %q", ErrMQTTInput, h, t)
		}
		return t
	})
	if bad != nil {
		return "", &jobs.Permanent{Err: bad}
	}
	if strings.HasPrefix(out, "$") { // a value may not turn it into a broker topic ($SYS/...)
		return "", &jobs.Permanent{Err: fmt.Errorf("%w: the topic would start with $", ErrMQTTInput)}
	}
	if len(out) > mqttMaxTopic || !utf8.ValidString(out) {
		return "", &jobs.Permanent{Err: fmt.Errorf("%w: the topic is longer than %d bytes", ErrMQTTInput, mqttMaxTopic)}
	}
	return out, nil
}

// mqttPayload renders payload: like a JSON request body; a text payload is sent as it is.
func mqttPayload(a map[string]any, set, in map[string]any) ([]byte, error) {
	lookup := func(name string, _, _ bool) (any, bool) {
		head, rest, dotted := strings.Cut(name, ".")
		var v any
		var ok bool
		switch {
		case dotted && head == "input":
			v, ok = in[rest]
		case dotted && head == "settings":
			v, ok = set[rest]
		case !dotted:
			v, ok = set[name]
		}
		return v, ok && v != nil
	}
	v := template(a["payload"], false, lookup)
	var b []byte
	switch t := v.(type) {
	case nil:
		b = []byte{}
	case string:
		b = []byte(t)
	default:
		var err error
		if b, err = json.Marshal(t); err != nil {
			return nil, &jobs.Permanent{Err: fmt.Errorf("%w: %v", ErrMQTTInput, err)}
		}
	}
	if len(b) > mqttMaxPayload {
		return nil, &jobs.Permanent{Err: fmt.Errorf("%w: the payload is over %d KiB", ErrMQTTTooLarge, mqttMaxPayload>>10)}
	}
	return b, nil
}

// callMQTT publishes one message after Call's gate (contract 0094 §2.2): one short connection with a clean session;
// QoS 1 waits for the broker's PUBACK.
func (rt *Runtime) callMQTT(ctx context.Context, org, connector, action string, c, a map[string]any, input map[string]any) (map[string]any, error) {
	s, err := rt.renderMQTT(ctx, org, connector, c)
	if err != nil {
		return nil, rt.failCoded(ctx, org, connector, action, nil, err, mqttCodes, true)
	}
	in, err := actionInput(c, a, input, ErrMQTTInput)
	if err != nil {
		return nil, rt.failCoded(ctx, org, connector, action, s.scrub, err, mqttCodes, false)
	}
	spec := mqttOp(a)
	set := settings(c)
	topic, err := mqttTopic(meta.Str(spec, "publish"), set, in)
	if err != nil {
		return nil, rt.failCoded(ctx, org, connector, action, s.scrub, err, mqttCodes, false)
	}
	payload, err := mqttPayload(a, set, in)
	if err != nil {
		return nil, rt.failCoded(ctx, org, connector, action, s.scrub, err, mqttCodes, false)
	}
	qos := byte(1)
	if n, ok := asInt(spec["qos"]); ok && n == 0 {
		qos = 0
	}
	retain := spec["retain"] == true
	nonce := make([]byte, 3)
	rand.Read(nonce) //nolint:errcheck // crypto/rand does not fail
	rec := &dialRecord{}
	install, err := rt.installationID(ctx)
	if err != nil {
		return nil, rt.failCoded(ctx, org, connector, action, s.scrub, err, mqttCodes, true)
	}
	o, err := rt.mqttClient(connector, s, mqttClientID(install, org, connector, "publish", s)+"-"+hex.EncodeToString(nonce), true, rec, &atomic.Bool{})
	if err != nil {
		return nil, rt.failCoded(ctx, org, connector, action, s.scrub, err, mqttCodes, false)
	}
	cl := paho.NewClient(o)
	tok := cl.Connect()
	if !tok.WaitTimeout(mqttConnect + time.Second) {
		return nil, rt.failCoded(ctx, org, connector, action, s.scrub, errors.New("the broker did not answer CONNECT in time"), mqttCodes, true)
	}
	if err := tok.Error(); err != nil {
		return nil, rt.failCoded(ctx, org, connector, action, s.scrub, mqttConnectErr(err), mqttCodes, true)
	}
	defer cl.Disconnect(250)
	pt := cl.Publish(topic, qos, retain, payload)
	if !pt.WaitTimeout(mqttAckWait) {
		return nil, rt.failCoded(ctx, org, connector, action, s.scrub, errors.New("the broker did not acknowledge the message in time"), mqttCodes, true)
	}
	if err := pt.Error(); err != nil {
		return nil, rt.failCoded(ctx, org, connector, action, s.scrub, err, mqttCodes, true)
	}
	answer := map[string]any{"topic": topic, "qos": int64(qos), "bytes": int64(len(payload))}
	out := s.scrub.Value(mapOutput(a, answer, nil)).(map[string]any)
	data := map[string]any{"action": action, "topic": s.scrub.String(topic), "qos": int64(qos), "bytes": len(payload)}
	if p := rec.get(); p != "" {
		data["network"], data["address"] = "private", p
	}
	if err := store.Audit(ctx, rt.DB, org, "connector:"+connector, "connector.call", "connector/"+connector,
		fmt.Sprintf("%s → %s", action, s.scrub.String(topic)), data); err != nil {
		rt.logf("connectors: audit: %v", err)
	}
	return out, nil
}

// TopicMatches reports whether an MQTT topic matches a subscription filter (+ one level, # the rest).
func TopicMatches(filter, topic string) bool {
	if strings.HasPrefix(topic, "$") && !strings.HasPrefix(filter, "$") {
		return false
	}
	f, t := strings.Split(filter, "/"), strings.Split(topic, "/")
	for i, l := range f {
		if l == "#" {
			return true
		}
		if i >= len(t) || (l != "+" && l != t[i]) {
			return false
		}
	}
	return len(f) == len(t)
}

// Subscription is one MQTT connection the kernel keeps: an org's connector with the via: mqtt triggers installed
// flows listen to.
type Subscription struct {
	Connector string
	Triggers  []string // sorted
}

// Subscriptions lists the via: mqtt triggers installed flows listen to, one entry per connector, sorted.
func Subscriptions(reg *meta.Registry) []Subscription {
	by := map[string]map[string]bool{}
	for _, name := range sortedKeys(reg.Flows) {
		f := reg.Flows[name]
		if !reg.IsInstalled(f.App) {
			continue
		}
		conn, trig, ok := strings.Cut(f.On, ".")
		if !ok || reg.Connectors[conn] == nil {
			continue
		}
		for _, x := range meta.AsList(meta.AsMap(reg.Connectors[conn].Data)["triggers"]) {
			t := meta.AsMap(x)
			if meta.Str(t, "name") == trig && meta.Str(t, "via") == "mqtt" {
				if by[conn] == nil {
					by[conn] = map[string]bool{}
				}
				by[conn][trig] = true
			}
		}
	}
	var out []Subscription
	for _, conn := range sortedKeys(by) {
		s := Subscription{Connector: conn, Triggers: sortedKeys(by[conn])}
		if len(s.Triggers) > meta.MaxMQTTFilters {
			s.Triggers = s.Triggers[:meta.MaxMQTTFilters]
		}
		out = append(out, s)
	}
	return out
}

// subs are the running subscriptions of the runtime, keyed org|connector.
type subs struct {
	mu   sync.Mutex
	base context.Context
	m    map[string]*running
}

type running struct {
	sig    string // triggers and connector content: a change restarts it
	cancel context.CancelFunc
	done   chan struct{}
}

// StartSubscriptions sets the context the subscriptions live in (the server's); it ends them when it is done.
func (rt *Runtime) StartSubscriptions(ctx context.Context) {
	rt.subs.mu.Lock()
	rt.subs.base = ctx
	rt.subs.mu.Unlock()
}

// SetSubscriptions makes org's running subscriptions match want (called at start and after a metadata reload): new
// ones start, changed ones restart, the ones no flow listens to any more stop. It returns once stopped ones are gone.
func (rt *Runtime) SetSubscriptions(org string, want []Subscription) {
	rt.subs.mu.Lock()
	if rt.subs.m == nil {
		rt.subs.m = map[string]*running{}
	}
	base := rt.subs.base
	keep := map[string]string{}
	for _, s := range want {
		data, _ := json.Marshal(rt.Reg().Connectors[s.Connector].Data)
		sum := sha256.Sum256(append([]byte(strings.Join(s.Triggers, ",")+"|"), data...))
		keep[org+"|"+s.Connector] = hex.EncodeToString(sum[:])
	}
	var stopped []*running
	for k, r := range rt.subs.m {
		if strings.HasPrefix(k, org+"|") && keep[k] != r.sig {
			r.cancel()
			stopped = append(stopped, r)
			delete(rt.subs.m, k)
		}
	}
	if base != nil {
		for _, s := range want {
			k := org + "|" + s.Connector
			if _, ok := rt.subs.m[k]; ok {
				continue
			}
			ctx, cancel := context.WithCancel(base)
			r := &running{sig: keep[k], cancel: cancel, done: make(chan struct{})}
			rt.subs.m[k] = r
			go func(s Subscription) {
				defer close(r.done)
				rt.subscriptionLoop(ctx, org, s)
			}(s)
		}
	}
	rt.subs.mu.Unlock()
	for _, r := range stopped {
		<-r.done
	}
}

// StopSubscriptions ends every subscription and waits for them.
func (rt *Runtime) StopSubscriptions() {
	rt.subs.mu.Lock()
	var all []*running
	for k, r := range rt.subs.m {
		r.cancel()
		all = append(all, r)
		delete(rt.subs.m, k)
	}
	rt.subs.mu.Unlock()
	for _, r := range all {
		<-r.done
	}
}

// errReconnect ends a connection to open it again at once (the keys changed).
var errReconnect = errors.New("reconnect")

// errSubSkip is a subscription that is not connected for now (sandbox, needs_auth, untested); it is checked again.
type errSubSkip struct{ why string }

func (e errSubSkip) Error() string { return e.why }

// Waits of the subscription loop (contract 0094 §2.4); tests shorten them.
var (
	subRecheck    = time.Minute
	subBackoffMin = time.Second
	subBackoffMax = 5 * time.Minute
	subAuthWait   = 15 * time.Minute
	subRerender   = time.Minute
)

// subscriptionLoop keeps one subscription connected until ctx ends: it reconnects with backoff, waits longer after a
// refused login, and audits each change of state once.
func (rt *Runtime) subscriptionLoop(ctx context.Context, org string, s Subscription) {
	ctx = pg.WithOrg(ctx, org) // as a poll job runs: the org's rows only
	backoff := subBackoffMin
	last := ""
	for ctx.Err() == nil {
		began := time.Now()
		err := rt.subscribeOnce(ctx, org, s)
		if ctx.Err() != nil {
			return
		}
		wait := backoff
		code := "call_failed"
		var skip errSubSkip
		switch {
		case errors.Is(err, errReconnect):
			continue
		case errors.As(err, &skip):
			code, wait = skip.why, subRecheck
		case errors.Is(err, ErrMQTTAuth):
			code, wait = ErrMQTTAuth.Error(), subAuthWait
		case err != nil:
			for _, e := range append(mqttCodes, ErrEgressRefused, ErrHostRefused, ErrNeedsAuth) {
				if errors.Is(err, e) {
					code = e.Error()
					break
				}
			}
		}
		if time.Since(began) > time.Minute {
			backoff, last = subBackoffMin, "" // it was up for a while: start over
		} else if backoff *= 2; backoff > subBackoffMax {
			backoff = subBackoffMax
		}
		if err != nil && code != last && !errors.As(err, &skip) {
			scrub, _ := rt.Scrubber(ctx, org, s.Connector)
			store.Audit(context.WithoutCancel(ctx), rt.DB, org, "connector:"+s.Connector, "connector.error", "connector/"+s.Connector, //nolint:errcheck // best effort
				"subscription: "+scrub.String(err.Error()), map[string]any{"code": code, "triggers": anyList(s.Triggers)})
		}
		last = code
		if code == "call_failed" || code == ErrMQTTAuth.Error() {
			wait += time.Duration(time.Now().UnixNano() % int64(wait/4+1)) // jitter
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func anyList(l []string) []any {
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}

// subscribeOnce connects, subscribes and turns messages into events until the connection ends, a message cannot be
// stored, the keys change or ctx ends.
func (rt *Runtime) subscribeOnce(ctx context.Context, org string, s Subscription) error {
	c, ok := rt.connector(s.Connector)
	if !ok {
		return errSubSkip{"unknown"}
	}
	if sb, err := store.IsSandbox(ctx, rt.DB, org); err != nil {
		return err
	} else if sb {
		return errSubSkip{"sandbox"}
	}
	if meta.IsCompanyConnector(s.Connector) {
		_, tested, _, err := rt.checked(ctx, org, s.Connector)
		if err != nil {
			return err
		}
		if !tested {
			return errSubSkip{"untested"}
		}
	}
	if err := rt.needsAuth(ctx, org, s.Connector, c); errors.Is(err, ErrNeedsAuth) {
		return errSubSkip{"needs_auth"}
	} else if err != nil {
		return err
	}
	setup, err := rt.renderMQTT(ctx, org, s.Connector, c)
	if errors.Is(err, ErrNeedsAuth) {
		return errSubSkip{"needs_auth"}
	} else if err != nil {
		return err
	}
	set := settings(c)
	type sub struct {
		filter string
		t      map[string]any
	}
	var list []sub
	filters := map[string]byte{}
	for _, name := range s.Triggers {
		_, t, ok := rt.triggerVia(s.Connector, name, "mqtt")
		if !ok {
			continue
		}
		raw := meta.Str(t, "topic")
		if p := meta.TopicProblem(raw, false); p != "" {
			return &jobs.Permanent{Err: fmt.Errorf("%w: trigger %s: %s", ErrMQTTTopic, name, p)}
		}
		f, err := mqttTopic(strings.NewReplacer("+", "\x01", "#", "\x02").Replace(raw), set, nil)
		if err != nil {
			return err
		}
		f = strings.NewReplacer("\x01", "+", "\x02", "#").Replace(f)
		qos := byte(1)
		if n, ok := asInt(t["qos"]); ok && n == 0 {
			qos = 0
		}
		list = append(list, sub{f, t})
		if q, ok := filters[f]; !ok || qos > q {
			filters[f] = qos
		}
	}
	if len(list) == 0 {
		return errSubSkip{"no_triggers"}
	}
	rec := &dialRecord{}
	over := &atomic.Bool{}
	install, err := rt.installationID(ctx)
	if err != nil {
		return err
	}
	o, err := rt.mqttClient(s.Connector, setup, mqttClientID(install, org, s.Connector, "subscribe", setup), false, rec, over)
	if err != nil {
		return err
	}
	failed := make(chan error, 1)
	signal := func(err error) {
		select {
		case failed <- err:
		default:
		}
	}
	var last time.Time
	handle := func(_ paho.Client, m paho.Message) {
		if d := time.Since(last); d < mqttMinInterval { // backpressure: the broker holds the rest
			time.Sleep(mqttMinInterval - d)
		}
		last = time.Now()
		if len(m.Payload()) > mqttMaxPayload {
			store.Audit(context.WithoutCancel(ctx), rt.DB, org, "connector:"+s.Connector, "connector.error", "connector/"+s.Connector, //nolint:errcheck // best effort
				fmt.Sprintf("subscription: a message on %s is over %d KiB and was dropped", setup.scrub.String(m.Topic()), mqttMaxPayload>>10),
				map[string]any{"code": ErrMQTTTooLarge.Error(), "bytes": len(m.Payload())})
			m.Ack()
			return
		}
		var body any
		if json.Unmarshal(m.Payload(), &body) != nil {
			body = string(m.Payload())
		}
		// Postgres refuses NUL in text and jsonb, and invalid UTF-8: such a message would fail to store on every
		// delivery and stall the subscription (review M1)
		body = storable(body)
		topic := storable(m.Topic()).(string)
		extra := map[string]any{"topic": topic, "retained": m.Retained()}
		dctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		for _, x := range list {
			if !TopicMatches(x.filter, m.Topic()) {
				continue
			}
			if _, _, err := subDispatch(rt, dctx, org, s.Connector, meta.Str(x.t, "name"), x.t, body, extra); err != nil {
				if poisonMessage(err) {
					// the database refuses this message for good: acknowledge it and keep it in the audit trail
					// instead of receiving it forever
					rt.deadLetter(ctx, org, s.Connector, setup.scrub, m, err)
					m.Ack()
					return
				}
				// not acknowledged: the broker sends it again after the reconnect
				signal(fmt.Errorf("could not store a message: %w", err))
				return
			}
		}
		m.Ack()
	}
	o.SetDefaultPublishHandler(handle)
	o.SetConnectionLostHandler(func(_ paho.Client, err error) { signal(fmt.Errorf("connection lost: %w", err)) })
	cl := paho.NewClient(o)
	tok := cl.Connect()
	if !tok.WaitTimeout(mqttConnect + time.Second) {
		cl.Disconnect(0)
		return errors.New("the broker did not answer CONNECT in time")
	}
	if err := tok.Error(); err != nil {
		return mqttConnectErr(err)
	}
	defer cl.Disconnect(250)
	st := cl.SubscribeMultiple(filters, nil)
	if !st.WaitTimeout(mqttAckWait) {
		return errors.New("the broker did not acknowledge SUBSCRIBE in time")
	}
	if err := st.Error(); err != nil {
		return err
	}
	if t, ok := st.(*paho.SubscribeToken); ok {
		for f, q := range t.Result() {
			if q == 0x80 {
				return &jobs.Permanent{Err: fmt.Errorf("%w: the broker refused the subscription to %s", ErrMQTTAuth, setup.scrub.String(f))}
			}
		}
	}
	topics := make([]string, 0, len(filters))
	for f := range filters {
		topics = append(topics, setup.scrub.String(f))
	}
	sort.Strings(topics)
	data := map[string]any{"topics": anyList(topics)}
	if p := rec.get(); p != "" {
		data["network"], data["address"] = "private", p
	}
	store.Audit(ctx, rt.DB, org, "connector:"+s.Connector, "connector.subscribed", "connector/"+s.Connector, //nolint:errcheck // best effort
		"subscribed to "+strings.Join(topics, ", "), data)
	tick := time.NewTicker(subRerender)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-failed:
			if over.Load() {
				return fmt.Errorf("%w: the broker sent a packet over %d KiB: the connection was dropped before reading it (set the broker's message size limit)", ErrMQTTTooLarge, mqttMaxPacket>>10)
			}
			return err
		case <-tick.C:
			now, err := rt.renderMQTT(ctx, org, s.Connector, c)
			if err != nil || now.fingerprint != setup.fingerprint {
				return errReconnect
			}
		}
	}
}

// subDispatch turns a message into events; a test replaces it to make a message fail.
var subDispatch = func(rt *Runtime, ctx context.Context, org, connector, trigger string, t map[string]any, body any, extra map[string]any) (int, int, error) {
	return rt.dispatch(ctx, org, connector, trigger, t, body, extra)
}

// poisonMessage reports whether storing failed because of the message itself, so receiving it again cannot help:
// Postgres refused a value (SQLSTATE class 22, data exception) or hit a size limit (class 54). A database that is
// down or a missing table is not the message's fault: it is received again later.
func poisonMessage(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && (strings.HasPrefix(pe.Code, "22") || strings.HasPrefix(pe.Code, "54"))
}

// deadLetter keeps a poison message in the audit trail: scrubbed, its payload cut to 1 KiB, with its hash.
func (rt *Runtime) deadLetter(ctx context.Context, org, connector string, scrub *Scrubber, m paho.Message, cause error) {
	p := m.Payload()
	preview := p
	if len(preview) > 1024 {
		preview = preview[:1024]
	}
	sum := sha256.Sum256(p)
	topic := storable(m.Topic()).(string)
	if len(topic) > mqttMaxTopic {
		topic = topic[:mqttMaxTopic]
	}
	data := map[string]any{"code": "mqtt_bad_message", "topic": scrub.String(topic), "bytes": len(p),
		"sha256": hex.EncodeToString(sum[:]), "payload": scrub.String(storable(string(preview)).(string)),
		"error": cut(scrub.String(storable(cause.Error()).(string)))}
	if err := store.Audit(context.WithoutCancel(ctx), rt.DB, org, "connector:"+connector, "connector.error", "connector/"+connector,
		fmt.Sprintf("subscription: a message on %s cannot be stored and was set aside", scrub.String(topic)), data); err != nil {
		rt.logf("connectors: dead letter: %v", err)
	}
}

// storable makes a value storable in Postgres text and jsonb: NUL removed and invalid UTF-8 replaced, in strings and
// map keys at any depth.
func storable(v any) any {
	switch x := v.(type) {
	case string:
		if !utf8.ValidString(x) {
			x = strings.ToValidUTF8(x, "\uFFFD")
		}
		return strings.ReplaceAll(x, "\x00", "")
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[storable(k).(string)] = storable(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = storable(e)
		}
		return out
	}
	return v
}

// mqttMaxPacket is the largest packet read from a broker: a payload at the limit with the longest topic. Anything
// bigger drops the connection before the client allocates it (review M4).
const mqttMaxPacket = mqttMaxPayload + 65535 + 64

// mqttGuard follows the MQTT fixed headers in the bytes a connection reads and refuses a packet whose remaining
// length is over max, before the client reads its body.
type mqttGuard struct {
	net.Conn
	max  int
	over *atomic.Bool
	mu   sync.Mutex
	// parser state: 0 = at a fixed header, 1 = in the remaining length, 2 = in the body
	state, mul, val, nlen, left int
}

func (g *mqttGuard) Read(p []byte) (int, error) {
	n, err := g.Conn.Read(p)
	g.mu.Lock()
	defer g.mu.Unlock()
	for i := 0; i < n; i++ {
		switch g.state {
		case 0:
			g.state, g.mul, g.val, g.nlen = 1, 1, 0, 0
		case 1:
			b := p[i]
			g.val += int(b&127) * g.mul
			g.mul *= 128
			g.nlen++
			if b&128 != 0 {
				if g.nlen >= 4 {
					g.Conn.Close()
					return i, fmt.Errorf("%w: a malformed packet length", ErrMQTTTooLarge)
				}
				continue
			}
			if g.val > g.max {
				g.over.Store(true)
				g.Conn.Close()
				return i, fmt.Errorf("%w: a packet of %d bytes", ErrMQTTTooLarge, g.val)
			}
			if g.val == 0 {
				g.state = 0
			} else {
				g.state, g.left = 2, g.val
			}
		case 2:
			skip := min(g.left, n-i)
			i += skip - 1
			g.left -= skip
			if g.left == 0 {
				g.state = 0
			}
		}
	}
	return n, err
}
