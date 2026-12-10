package realtime

import (
	"context"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
	"github.com/rangka-os/rangka-os/kernel/internal/valkey"
	"github.com/rangka-os/rangka-os/kernel/internal/valkey/valkeytest"
)

// Contract 0136 §3, against valkeytest (the in-repo RESP server; no valkey-server binary is assumed).

type node struct {
	hub    *Hub
	db     *pg.Pool
	cancel context.CancelFunc
	done   chan struct{}
}

func startNode(t *testing.T, url string, srv *valkeytest.Server) *node {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	db, err := pg.NewPool(ctx, url, 4)
	if err != nil {
		t.Fatal(err)
	}
	opt, _ := valkey.ParseURL(srv.URL())
	c := valkey.New(opt)
	n := &node{hub: NewHub(), db: db, cancel: cancel, done: make(chan struct{})}
	n.hub.Log = t.Logf
	go func() { defer close(n.done); n.hub.RunValkey(ctx, db, c, "rangka:events") }()
	t.Cleanup(func() { n.stop(); c.Close(); db.Close() })
	return n
}

func (n *node) stop() {
	n.cancel()
	<-n.done
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func expect(t *testing.T, ch <-chan store.Event, name string) {
	t.Helper()
	select {
	case ev := <-ch:
		if ev.Name != name {
			t.Fatalf("event %+v, want %s", ev, name)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("no event %s", name)
	}
}

// Two instances on one database share events through Valkey: exactly one relays, both deliver, and when the relay
// stops the other takes over.
func TestValkeyTwoInstances(t *testing.T) {
	old := RetryEvery
	RetryEvery = 50 * time.Millisecond
	defer func() { RetryEvery = old }()
	url := testdb.New(t)
	srv := valkeytest.New(t)
	a, b := startNode(t, url, srv), startNode(t, url, srv)
	waitFor(t, "both subscribed and one relay", func() bool {
		return a.hub.Listening() && b.hub.Listening() && (a.hub.Relaying() != b.hub.Relaying())
	})
	if a.hub.Driver() != "valkey" {
		t.Fatalf("driver %s", a.hub.Driver())
	}
	ca, leaveA := a.hub.Subscribe("kopi", nil, nil)
	defer leaveA()
	cb, leaveB := b.hub.Subscribe("kopi", nil, nil)
	defer leaveB()
	ctx := context.Background()
	// a write's NOTIFY on instance a's pool reaches both instances' streams exactly once
	if err := store.Notify(ctx, a.db, store.Event{Type: "record", Org: "kopi", Model: "deal", Name: "D-1", Op: "create"}); err != nil {
		t.Fatal(err)
	}
	expect(t, ca, "D-1")
	expect(t, cb, "D-1")
	select {
	case ev := <-cb:
		t.Fatalf("a second copy %+v", ev)
	case <-time.After(150 * time.Millisecond):
	}
	if srv.Published.Load() != 1 {
		t.Fatalf("published %d times, want once", srv.Published.Load())
	}
	// the relay stops: the other instance takes the lock and events keep flowing to it
	relay, other, co := a, b, cb
	if b.hub.Relaying() {
		relay, other, co = b, a, ca
	}
	relay.stop()
	waitFor(t, "the other instance relays", other.hub.Relaying)
	if err := store.Notify(ctx, relay.db, store.Event{Type: "record", Org: "kopi", Model: "deal", Name: "D-2", Op: "update"}); err != nil {
		t.Fatal(err)
	}
	expect(t, co, "D-2")
}

// A dropped Valkey connection is reconnected; a message that is no event, or is too large, is ignored.
func TestValkeyResubscribesAndFilters(t *testing.T) {
	old := RetryEvery
	RetryEvery = 50 * time.Millisecond
	defer func() { RetryEvery = old }()
	url := testdb.New(t)
	srv := valkeytest.New(t)
	n := startNode(t, url, srv)
	waitFor(t, "subscribed", n.hub.Listening)
	ch, leave := n.hub.Subscribe("kopi", nil, nil)
	defer leave()
	srv.Drop()
	waitFor(t, "resubscribed", func() bool {
		return srv.Count("SUBSCRIBE") == 2 && n.hub.Listening() && srv.Subscribers("rangka:events") == 1
	})
	opt, _ := valkey.ParseURL(srv.URL())
	c := valkey.New(opt)
	defer c.Close()
	ctx := context.Background()
	big := make([]byte, maxMessage+1)
	for i := range big {
		big[i] = ' '
	}
	c.Do(ctx, "PUBLISH", "rangka:events", "not json")
	c.Do(ctx, "PUBLISH", "rangka:events", `{}`)
	c.Do(ctx, "PUBLISH", "rangka:events", append(big, []byte(`{"type":"record","org":"kopi","name":"BIG"}`)...))
	c.Do(ctx, "PUBLISH", "rangka:events", `{"type":"record","org":"kopi","model":"deal","name":"D-3"}`)
	expect(t, ch, "D-3")
}
