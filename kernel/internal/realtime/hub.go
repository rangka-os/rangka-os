// Package realtime fans out record, change set and job events to SSE clients. Events come from Postgres
// LISTEN/NOTIFY on the rk_events channel, so every kernel instance sees writes made by any instance: each instance
// listens itself (Run), or one instance relays them to a Valkey channel every instance subscribes to (RunValkey,
// contract 0136 §3).
package realtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Hub holds subscribers.
type Hub struct {
	mu        sync.Mutex
	subs      map[*sub]bool
	conns     atomic.Int64
	Heartbeat time.Duration
	listening atomic.Bool
	relaying  atomic.Bool
	driver    atomic.Value // "postgres" or "valkey": what Run or RunValkey delivers with
	Log       func(format string, args ...any)
	// OnProfile is told a profile event (contract 0155 §2.4: an organisation's recording started or stopped on some
	// instance); nil = nobody. It is no client event. Set it before Run.
	OnProfile func(ev store.Event)
}

type sub struct {
	org    string
	models map[string]bool
	ch     chan store.Event
	// the credential the stream was opened with (contract 0114 §4): a session_end or token_end event naming it closes
	// the stream
	session string
	token   int64
	ended   chan struct{}
	endOnce sync.Once
}

func (s *sub) end() { s.endOnce.Do(func() { close(s.ended) }) }

// Credential is what a stream was opened with (contract 0114 §4). Session is the rk_sessions id (sha256 of the
// cookie), Token the rk_tokens id; an event naming either ends the stream at once. Alive, when set, is asked every
// heartbeat whether the credential still holds (not expired, not ended, address still allowed); false ends the stream.
type Credential struct {
	Session string
	Token   int64
	Alive   func(ctx context.Context) bool
}

// EndEvent is the SSE event a stream sends just before the kernel closes it because its session or token ended.
const EndEvent = "session_end"

// NewHub makes a hub with a 15 s heartbeat.
func NewHub() *Hub {
	return &Hub{subs: map[*sub]bool{}, Heartbeat: 15 * time.Second, Log: func(string, ...any) {}}
}

// Connections is the number of open SSE streams.
func (h *Hub) Connections() int64 { return h.conns.Load() }

// Listening reports whether events reach this instance: the NOTIFY listener is connected (postgres) or the Valkey
// subscription is (valkey).
func (h *Hub) Listening() bool { return h.listening.Load() }

// Relaying reports whether this instance relays rk_events to Valkey now (contract 0136 §3).
func (h *Hub) Relaying() bool { return h.relaying.Load() }

// SetDriver records the driver the server will run (status reads it before Start, and in request-only mode).
func (h *Hub) SetDriver(d string) { h.driver.Store(d) }

// Driver is "valkey" once RunValkey runs or SetDriver said so, else "postgres".
func (h *Hub) Driver() string {
	if d, _ := h.driver.Load().(string); d != "" {
		return d
	}
	return "postgres"
}

// Publish delivers an event to matching subscribers (non-blocking: slow clients drop events). A session_end or
// token_end event (the triggers of contract 0114 §4) is no client event: it ends the streams opened with that
// credential.
func (h *Hub) Publish(ev store.Event) {
	if ev.Type == "profile" {
		if h.OnProfile != nil {
			h.OnProfile(ev)
		}
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if ev.Type == "session_end" || ev.Type == "token_end" {
		for s := range h.subs {
			if ev.ID == "" {
				continue
			}
			if ev.Type == "session_end" && s.session == ev.ID || ev.Type == "token_end" && s.token != 0 && strconv.FormatInt(s.token, 10) == ev.ID {
				s.end()
			}
		}
		return
	}
	for s := range h.subs {
		if s.org != "" && ev.Org != "" && s.org != ev.Org {
			continue
		}
		if (ev.Type == "record" || ev.Type == "timeline") && len(s.models) > 0 && !s.models[ev.Model] {
			continue
		}
		select {
		case s.ch <- ev:
		default:
		}
	}
}

// Subscribe registers a subscriber; call the returned func to leave. allow, when not nil, decides per event
// whether this subscriber may see it (the API checks record permissions there). It runs on a goroutine of
// the subscriber, not under the hub's lock, so it may query the database; events keep their order.
func (h *Hub) Subscribe(org string, models []string, allow func(store.Event) bool) (<-chan store.Event, func()) {
	ch, _, leave := h.SubscribeAs(org, models, allow, Credential{})
	return ch, leave
}

// SubscribeAs is Subscribe for a stream opened with cred: the returned ended channel closes when an event says that
// session or token ended (contract 0114 §4).
func (h *Hub) SubscribeAs(org string, models []string, allow func(store.Event) bool, cred Credential) (<-chan store.Event, <-chan struct{}, func()) {
	s := &sub{org: org, models: map[string]bool{}, ch: make(chan store.Event, 64), session: cred.Session, token: cred.Token, ended: make(chan struct{})}
	for _, m := range models {
		if m = strings.TrimSpace(m); m != "" {
			s.models[m] = true
		}
	}
	h.mu.Lock()
	h.subs[s] = true
	h.mu.Unlock()
	unsubscribe := func() {
		h.mu.Lock()
		delete(h.subs, s)
		h.mu.Unlock()
	}
	if allow == nil {
		return s.ch, s.ended, unsubscribe
	}
	out := make(chan store.Event, 64)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case ev := <-s.ch:
				if !allow(ev) {
					continue
				}
				select {
				case out <- ev:
				case <-done:
					return
				}
			}
		}
	}()
	var once sync.Once
	return out, s.ended, func() {
		once.Do(func() {
			unsubscribe()
			close(done)
		})
	}
}

// Run listens on rk_events until ctx ends, reconnecting after failures.
func (h *Hub) Run(ctx context.Context, db *pg.Pool) {
	for ctx.Err() == nil {
		l, err := db.Listen(ctx, store.EventsChannel)
		if err != nil {
			h.Log("realtime: listen: %v", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			continue
		}
		h.listening.Store(true)
		for {
			n, err := l.Wait(ctx)
			if err != nil {
				break
			}
			var ev store.Event
			if json.Unmarshal([]byte(n.Payload), &ev) == nil {
				h.Publish(ev)
			}
		}
		h.listening.Store(false)
		l.Close()
	}
}

// ServeSSE streams events: `event: record|changeset|job|approval|notice|timeline` with JSON data; `?models=deal,lead` filters
// record events; allow (nil = all) filters per event as in Subscribe; a comment line every Heartbeat keeps
// proxies from closing the stream. The stream ends, after an `event: session_end` frame, when its credential ends
// (an event of the trigger, or cred.Alive false at a heartbeat; contract 0114 §4).
func (h *Hub) ServeSSE(w http.ResponseWriter, r *http.Request, org string, allow func(store.Event) bool, cred Credential) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	var models []string
	if m := r.URL.Query().Get("models"); m != "" {
		models = strings.Split(m, ",")
	}
	ch, ended, leave := h.SubscribeAs(org, models, allow, cred)
	defer leave()
	h.conns.Add(1)
	defer h.conns.Add(-1)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, ": connected\n\n")
	fl.Flush()
	tick := time.NewTicker(h.Heartbeat)
	defer tick.Stop()
	bye := func() {
		fmt.Fprintf(w, "event: %s\ndata: {}\n\n", EndEvent)
		fl.Flush()
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ended:
			bye()
			return
		case <-tick.C:
			if cred.Alive != nil && !cred.Alive(r.Context()) {
				if r.Context().Err() == nil {
					bye()
				}
				return
			}
			fmt.Fprint(w, ": heartbeat\n\n")
			fl.Flush()
		case ev := <-ch:
			var data any
			switch ev.Type {
			case "record":
				d := map[string]any{"model": ev.Model, "name": ev.Name, "op": ev.Op, "docstatus": ev.Docstatus}
				if ev.Was != "" {
					d["was"] = ev.Was
				}
				data = d
			case "timeline": // something new on a record's timeline: no content, the client reads it (contract 0105 §5)
				data = map[string]any{"model": ev.Model, "name": ev.Name}
			case "changeset":
				data = map[string]any{"id": ev.ID, "status": ev.Status}
			case "job":
				data = map[string]any{"id": ev.ID, "kind": ev.Kind, "state": ev.State}
			case "approval":
				data = map[string]any{"id": ev.ID, "model": ev.Model, "name": ev.Name, "state": ev.State}
			case "notice": // the inbox item, to its recipient only (contract 0066 §4.1)
				data = ev.Notice
			default:
				data = ev
			}
			b, _ := json.Marshal(data)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, b)
			fl.Flush()
		}
	}
}
