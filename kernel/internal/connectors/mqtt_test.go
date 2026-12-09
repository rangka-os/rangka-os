package connectors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	mqtt "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/hooks/auth"
	"github.com/mochi-mqtt/server/v2/listeners"
	"github.com/mochi-mqtt/server/v2/packets"

	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
)

// mqttConnector is a factory gateway's broker (contract 0094 §2).
const mqttConnector = `name: pabrik_mqtt
label: {id: Pabrik}
summary: {id: Sensor dan perintah pabrik.}
version: 1.0.0
auth:
  type: basic
  fields:
    - {name: broker}
    - {name: port, required: false}
    - {name: username}
    - {name: password, secret: true}
    - {name: ca_cert, required: false}
settings:
  - {name: site, default: "'pabrik-1'"}
mqtt:
  broker: '{auth.broker}'
  port: '{auth.port}'
  username: '{auth.username}'
  password: '{auth.password}'
  ca: '{auth.ca_cert}'
actions:
  - name: publish_setpoint
    mqtt: {publish: 'rangka/{settings.site}/setpoint/{input.line}', qos: 1}
    input: [{name: line, required: true}, {name: celsius, required: true}]
    payload: {line: '{input.line}', celsius: '{input.celsius}', note: 'set by {settings.site}'}
triggers:
  - name: reading_received
    via: mqtt
    topic: 'factory/{settings.site}/+/temperature'
    qos: 1
    emit: {topic: topic, celsius: body.celsius, read_at: body.ts}
`

// broker is an in-process MQTT broker over TLS with one user.
type broker struct {
	srv  *mqtt.Server
	port int
	mu   sync.Mutex
	got  []packets.Packet
}

func startBroker(t *testing.T, ca *testCA, user, pass string) *broker {
	t.Helper()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	srv := mqtt.New(&mqtt.Options{InlineClient: true, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err := srv.AddHook(new(auth.Hook), &auth.Options{Ledger: &auth.Ledger{Auth: auth.AuthRules{
		{Username: auth.RString(user), Password: auth.RString(pass), Allow: true},
		{Client: "inline", Allow: true},
	}}}); err != nil {
		t.Fatal(err)
	}
	if err := srv.AddListener(listeners.NewTCP(listeners.Config{ID: "tls", Address: fmt.Sprintf("127.0.0.1:%d", port), TLSConfig: ca.Server})); err != nil {
		t.Fatal(err)
	}
	if err := srv.Serve(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	b := &broker{srv: srv, port: port}
	if err := srv.Subscribe("rangka/#", 1, func(_ *mqtt.Client, _ packets.Subscription, pk packets.Packet) {
		b.mu.Lock()
		b.got = append(b.got, pk)
		b.mu.Unlock()
	}); err != nil {
		t.Fatal(err)
	}
	return b
}

func (b *broker) received() []packets.Packet {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]packets.Packet{}, b.got...)
}

func mqttAuth(port int, pass, ca string) map[string]map[string]any {
	return map[string]map[string]any{"o1": {"pabrik_mqtt": map[string]any{"broker": "127.0.0.1", "port": fmt.Sprint(port),
		"username": "rangka", "password": pass, "ca_cert": ca}}}
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if ok() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func countRows(t *testing.T, rt *Runtime, q string) int {
	t.Helper()
	res, err := rt.DB.Query(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	n, _ := res.Rows[0][0].(int64)
	return int(n)
}

func TestTopicMatches(t *testing.T) {
	for _, c := range []struct {
		f, topic string
		ok       bool
	}{
		{"a/+/c", "a/b/c", true}, {"a/+/c", "a/b/d", false}, {"a/#", "a/b/c", true}, {"a/#", "a", true},
		{"a/b", "a/b/c", false}, {"#", "$SYS/x", false}, {"+/x", "a/x", true}, {"a/+", "a/b/c", false},
	} {
		if got := TopicMatches(c.f, c.topic); got != c.ok {
			t.Errorf("%s ~ %s = %v", c.f, c.topic, got)
		}
	}
}

// Contract 0094 §2.2: a publish waits for the broker's acknowledgement; a value cannot add topic levels; a refused
// login is mqtt_auth and never retried; the password stays out of the audit trail.
func TestMQTTPublish(t *testing.T) {
	ca := newTestCA(t, "127.0.0.1")
	const pass = "broker-pass-0094"
	b := startBroker(t, ca, "rangka", pass)
	ctx := context.Background()
	rt := transportRT(t, map[string]string{"pabrik_mqtt": mqttConnector}, mqttAuth(b.port, pass, ca.PEM))
	out, err := rt.Call(ctx, "o1", "pabrik_mqtt", "publish_setpoint", map[string]any{"line": "L1", "celsius": 4.5})
	if err != nil {
		t.Fatal(err)
	}
	if out["topic"] != "rangka/pabrik-1/setpoint/L1" || out["qos"] != int64(1) {
		t.Fatalf("answer %v", out)
	}
	waitUntil(t, "the message", func() bool { return len(b.received()) == 1 })
	pk := b.received()[0]
	var msg map[string]any
	if err := json.Unmarshal(pk.Payload, &msg); err != nil || pk.TopicName != "rangka/pabrik-1/setpoint/L1" ||
		msg["celsius"] != 4.5 || msg["line"] != "L1" || msg["note"] != "set by pabrik-1" {
		t.Fatalf("published %s %s", pk.TopicName, pk.Payload)
	}
	var perm *jobs.Permanent
	for _, bad := range []string{"L1/../x", "+", "#", "", "a\x00b", "a\x02", "a\nb"} {
		if _, err := rt.Call(ctx, "o1", "pabrik_mqtt", "publish_setpoint", map[string]any{"line": bad, "celsius": 1}); !errors.As(err, &perm) || !strings.Contains(err.Error(), "mqtt_input") {
			t.Fatalf("line %q: %v", bad, err)
		}
	}
	if len(b.received()) != 1 {
		t.Fatal("a refused topic reached the broker")
	}
	const wrong = "wrong-broker-pass-0094"
	bad := transportRT(t, map[string]string{"pabrik_mqtt": mqttConnector}, mqttAuth(b.port, wrong, ca.PEM))
	if _, err := bad.Call(ctx, "o1", "pabrik_mqtt", "publish_setpoint", map[string]any{"line": "L1", "celsius": 1}); !errors.As(err, &perm) || !strings.Contains(err.Error(), "mqtt_auth") || strings.Contains(err.Error(), wrong) {
		t.Fatalf("wrong password: %v", err)
	}
	other := newTestCA(t, "127.0.0.1")
	wrongCA := transportRT(t, map[string]string{"pabrik_mqtt": mqttConnector}, mqttAuth(b.port, pass, other.PEM))
	if _, err := wrongCA.Call(ctx, "o1", "pabrik_mqtt", "publish_setpoint", map[string]any{"line": "L1", "celsius": 1}); !errors.As(err, &perm) || !strings.Contains(err.Error(), "mqtt_tls") {
		t.Fatalf("wrong CA: %v", err)
	}
	if txt := auditText(t, rt) + auditText(t, bad); strings.Contains(txt, pass) || strings.Contains(txt, wrong) {
		t.Fatal("a password reached the audit trail")
	}
}

// Contract 0094 §2.3, §2.4: a subscription turns each message into an event, acknowledges it only after the event
// is stored (a message that could not be stored comes again after the reconnect), drops duplicates, skips payloads
// over the limit without blocking, keeps the real topic over a payload's "topic", and reconnects when its keys change.
func TestMQTTSubscription(t *testing.T) {
	subBackoffMin, subRerender = 50*time.Millisecond, 200*time.Millisecond
	defer func() { subBackoffMin, subRerender = time.Second, time.Minute }()
	ca := newTestCA(t, "127.0.0.1")
	const pass = "broker-pass-0094"
	b := startBroker(t, ca, "rangka", pass)
	auth := mqttAuth(b.port, pass, ca.PEM)
	rt := transportRT(t, map[string]string{"pabrik_mqtt": mqttConnector}, auth)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt.StartSubscriptions(ctx)
	rt.SetSubscriptions("o1", []Subscription{{Connector: "pabrik_mqtt", Triggers: []string{"reading_received"}}})
	defer rt.StopSubscriptions()
	subscribed := func() int {
		return countRows(t, rt, "select count(*) from rk_audit where kind = 'connector.subscribed'")
	}
	events := func() int {
		return countRows(t, rt, "select count(*) from rk_hook_events where connector = 'pabrik_mqtt'")
	}
	waitUntil(t, "the subscription", func() bool { return subscribed() == 1 })

	pub := func(topic, payload string) {
		t.Helper()
		if err := b.srv.Publish(topic, []byte(payload), false, 1); err != nil {
			t.Fatal(err)
		}
	}
	pub("factory/pabrik-1/L2/temperature", `{"celsius": 3.5, "ts": "2026-11-28T07:00:00Z", "topic": "factory/pabrik-1/L9/temperature"}`)
	waitUntil(t, "the first event", func() bool { return events() == 1 })
	ev, _ := rt.DB.Query(context.Background(), "select data::text from rk_audit where kind = 'connector.event'")
	if len(ev.Rows) != 1 || !strings.Contains(ev.Rows[0][0].(string), `"topic": "factory/pabrik-1/L2/temperature"`) || !strings.Contains(ev.Rows[0][0].(string), `"celsius": 3.5`) {
		t.Fatalf("event %v", ev.Rows)
	}
	// the same reading again is a duplicate; another site's topic does not match the filter
	pub("factory/pabrik-1/L2/temperature", `{"celsius": 3.5, "ts": "2026-11-28T07:00:00Z", "topic": "factory/pabrik-1/L9/temperature"}`)
	pub("factory/pabrik-2/L2/temperature", `{"celsius": 9, "ts": "2026-11-28T07:00:01Z"}`)
	// a payload over the limit is acknowledged and audited, and the next message still arrives
	pub("factory/pabrik-1/L3/temperature", `{"pad": "`+strings.Repeat("x", mqttMaxPayload)+`"}`)
	pub("factory/pabrik-1/L3/temperature", `{"celsius": 4, "ts": "2026-11-28T07:00:02Z"}`)
	waitUntil(t, "the event after the large one", func() bool { return events() == 2 })
	if n := countRows(t, rt, "select count(*) from rk_audit where kind = 'connector.error' and data->>'code' = 'mqtt_too_large'"); n != 1 {
		t.Fatalf("too large audited %d times", n)
	}

	// storing fails (the dedupe table is away): the message is not acknowledged, the connection drops, and the broker
	// sends it again once storing works
	if _, err := rt.DB.Exec(context.Background(), "alter table rk_hook_events rename to rk_hook_events_away"); err != nil {
		t.Fatal(err)
	}
	pub("factory/pabrik-1/L4/temperature", `{"celsius": 5, "ts": "2026-11-28T07:00:03Z"}`)
	time.Sleep(500 * time.Millisecond)
	if _, err := rt.DB.Exec(context.Background(), "alter table rk_hook_events_away rename to rk_hook_events"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the redelivered event", func() bool { return events() == 3 })
	waitUntil(t, "the reconnect", func() bool { return subscribed() >= 2 })

	// a key change reconnects with the new key: a wrong password is mqtt_auth, audited once
	setTestAuth(t, rt, mqttAuth(b.port, "rotated-wrong-0094", ca.PEM))
	waitUntil(t, "the refused login", func() bool {
		return countRows(t, rt, "select count(*) from rk_audit where kind = 'connector.error' and data->>'code' = 'mqtt_auth'") == 1
	})
	if txt := auditText(t, rt); strings.Contains(txt, pass) || strings.Contains(txt, "rotated-wrong-0094") {
		t.Fatal("a password reached the audit trail")
	}
}

// Review M1: a message that cannot be stored must not stall the subscription. NUL (refused by jsonb) is removed
// before storing; a message that keeps failing while the database answers is acknowledged and dead-lettered.
func TestMQTTPoisonMessage(t *testing.T) {
	subBackoffMin = 50 * time.Millisecond
	defer func() { subBackoffMin = time.Second }()
	ca := newTestCA(t, "127.0.0.1")
	const pass = "broker-pass-0094"
	b := startBroker(t, ca, "rangka", pass)
	rt := transportRT(t, map[string]string{"pabrik_mqtt": mqttConnector}, mqttAuth(b.port, pass, ca.PEM))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt.StartSubscriptions(ctx)
	rt.SetSubscriptions("o1", []Subscription{{Connector: "pabrik_mqtt", Triggers: []string{"reading_received"}}})
	defer rt.StopSubscriptions()
	subscribed := func() int {
		return countRows(t, rt, "select count(*) from rk_audit where kind = 'connector.subscribed'")
	}
	events := func() int {
		return countRows(t, rt, "select count(*) from rk_hook_events where connector = 'pabrik_mqtt'")
	}
	waitUntil(t, "the subscription", func() bool { return subscribed() == 1 })
	pub := func(payload string) {
		t.Helper()
		if err := b.srv.Publish("factory/pabrik-1/L1/temperature", []byte(payload), false, 1); err != nil {
			t.Fatal(err)
		}
	}
	// the reviewer's probe: \u0000 in a JSON string, then good messages
	pub(`{"celsius": "a\u0000b", "ts": "t0"}`)
	for i := 1; i <= 5; i++ {
		pub(fmt.Sprintf(`{"celsius": %d, "ts": "t%d"}`, i, i))
	}
	waitUntil(t, "six events", func() bool { return events() == 6 })
	if n := subscribed(); n != 1 {
		t.Fatalf("the subscription reconnected %d times", n-1)
	}
	ev, _ := rt.DB.Query(context.Background(), `select count(*) from rk_audit where kind = 'connector.event' and data->'event'->>'celsius' = 'ab'`)
	if ev.Rows[0][0].(int64) != 1 {
		t.Fatal("the NUL was not removed from the stored event")
	}
	// a message the database refuses for another reason (a data exception): acknowledged and dead-lettered at once
	subDispatch = func(rt *Runtime, ctx context.Context, org, connector, trigger string, tr map[string]any, body any, extra map[string]any) (int, int, error) {
		if strings.Contains(fmt.Sprint(body), "poison") {
			return 0, 0, &recordError{"could not record the event", &pgconn.PgError{Code: "22021", Message: "invalid byte sequence"}}
		}
		return rt.dispatch(ctx, org, connector, trigger, tr, body, extra)
	}
	defer func() {
		subDispatch = func(rt *Runtime, ctx context.Context, org, connector, trigger string, tr map[string]any, body any, extra map[string]any) (int, int, error) {
			return rt.dispatch(ctx, org, connector, trigger, tr, body, extra)
		}
	}()
	pub(`{"celsius": "poison", "secret": "` + pass + `"}`)
	pub(`{"celsius": 7, "ts": "t7"}`)
	waitUntil(t, "the event after the poison message", func() bool { return events() == 7 })
	dl, _ := rt.DB.Query(context.Background(), `select data::text from rk_audit where kind = 'connector.error' and data->>'code' = 'mqtt_bad_message'`)
	if len(dl.Rows) != 1 || !strings.Contains(dl.Rows[0][0].(string), "poison") || strings.Contains(dl.Rows[0][0].(string), pass) {
		t.Fatalf("dead letter %v", dl.Rows)
	}
	if n := subscribed(); n != 1 {
		t.Fatalf("%d reconnects for one poison message", n-1)
	}
}

// Review M4: the guard follows MQTT fixed headers across reads and refuses an oversize packet before its body.
func TestMQTTGuard(t *testing.T) {
	small := []byte{0x30, 0x05, 0, 1, 'a', 'h', 'i', 0xd0, 0x00} // PUBLISH (5 bytes), PINGRESP
	big := []byte{0x30, 0x80, 0x80, 0x40}                        // PUBLISH of 1 MiB: refused after its length
	a, b := net.Pipe()
	defer a.Close()
	over := &atomic.Bool{}
	g := &mqttGuard{Conn: b, max: 1000, over: over}
	go func() {
		for _, c := range append(append([]byte{}, small...), big...) {
			a.Write([]byte{c}) // one byte at a time: the parser keeps its state across reads
		}
	}()
	buf := make([]byte, 1)
	read := 0
	for {
		n, err := g.Read(buf)
		read += n
		if err != nil {
			if !errors.Is(err, ErrMQTTTooLarge) || !over.Load() || read != len(small)+3 {
				t.Fatalf("after %d bytes: %v", read, err)
			}
			return
		}
	}
}

// Review M4: a broker that sends a packet over the limit loses the connection before the client allocates it.
func TestMQTTOversizePacket(t *testing.T) {
	subBackoffMin = time.Second
	ca := newTestCA(t, "127.0.0.1")
	const pass = "broker-pass-0094"
	b := startBroker(t, ca, "rangka", pass)
	rt := transportRT(t, map[string]string{"pabrik_mqtt": mqttConnector}, mqttAuth(b.port, pass, ca.PEM))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt.StartSubscriptions(ctx)
	rt.SetSubscriptions("o1", []Subscription{{Connector: "pabrik_mqtt", Triggers: []string{"reading_received"}}})
	defer rt.StopSubscriptions()
	waitUntil(t, "the subscription", func() bool {
		return countRows(t, rt, "select count(*) from rk_audit where kind = 'connector.subscribed'") == 1
	})
	if err := b.srv.Publish("factory/pabrik-1/L1/temperature", make([]byte, 1<<20), false, 0); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the refusal", func() bool {
		return countRows(t, rt, "select count(*) from rk_audit where kind = 'connector.error' and data->>'code' = 'mqtt_too_large'") == 1
	})
}

// Review L4: a value cannot make a publish topic start with $; review L3: nor a filter level a wildcard.
func TestMQTTTopicValues(t *testing.T) {
	set := map[string]any{"site": "\x02"}
	if _, err := mqttTopic("{input.d}/cmd", nil, map[string]any{"d": "$SYS"}); !errors.Is(err, ErrMQTTInput) {
		t.Errorf("$ topic: %v", err)
	}
	if _, err := mqttTopic("a/{settings.site}", set, nil); !errors.Is(err, ErrMQTTInput) {
		t.Errorf("control character in a filter value: %v", err)
	}
	if got, err := mqttTopic("a/{settings.site}/b", map[string]any{"site": "pabrik-1"}, nil); err != nil || got != "a/pabrik-1/b" {
		t.Errorf("good value: %q %v", got, err)
	}
}

// Review L1: client ids carry the installation's random id, so two installations with the same org and connector
// never share a session; one installation keeps its id.
func TestMQTTClientIDPerInstallation(t *testing.T) {
	a := transportRT(t, map[string]string{"pabrik_mqtt": mqttConnector}, nil)
	b := transportRT(t, map[string]string{"pabrik_mqtt": mqttConnector}, nil)
	ctx := context.Background()
	ia, err := a.installationID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ib, _ := b.installationID(ctx)
	a.install = "" // read again from the database
	if again, _ := a.installationID(ctx); again != ia || ia == ib || len(ia) != 32 {
		t.Fatalf("installation ids %q %q %q", ia, again, ib)
	}
	s := &mqttSetup{host: "broker", port: 8883, user: "u"}
	if mqttClientID(ia, "demo", "pabrik_mqtt", "subscribe", s) == mqttClientID(ib, "demo", "pabrik_mqtt", "subscribe", s) {
		t.Fatal("two installations share a client id")
	}
	if id := mqttClientID(ia, "demo", "pabrik_mqtt", "subscribe", s); len(id) != 23 || id != mqttClientID(ia, "demo", "pabrik_mqtt", "subscribe", s) {
		t.Fatalf("client id %q", id)
	}
}
