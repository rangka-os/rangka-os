package realtime

import (
	"context"
	"encoding/json"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
	"github.com/rangka-os/rangka-os/kernel/internal/valkey"
)

// RelayLock names the Postgres advisory lock the relay holds: one kernel instance per database relays (contract
// 0136 §3).
const RelayLock = "rangka:realtime_relay"

// maxMessage is the largest Valkey message the hub reads as an event (a Postgres NOTIFY payload is at most 8000
// bytes; the margin is for growth, not for strangers).
const maxMessage = 64 << 10

// RetryEvery is how long the Valkey loops wait after a failure before they connect again (tests shorten it).
var RetryEvery = 2 * time.Second

// RunValkey is Run for realtime.driver valkey (contract 0136 §3). Events still start in Postgres (NOTIFY on rk_events
// inside the writing transaction, so they leave on commit only). One instance, whichever holds the RelayLock
// advisory lock, listens on rk_events and publishes each payload to the Valkey channel; every instance, the relay
// included, subscribes to that channel and hands what arrives to its own subscribers. When the relay's process or
// connection goes, the lock goes with it and another instance takes over within RetryEvery. Both loops reconnect
// until ctx ends.
func (h *Hub) RunValkey(ctx context.Context, db *pg.Pool, c *valkey.Client, channel string) {
	h.driver.Store("valkey")
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.relay(ctx, db, c, channel)
	}()
	for ctx.Err() == nil {
		err := c.Subscribe(ctx, channel, func() { h.listening.Store(true) }, func(p []byte) {
			if len(p) > maxMessage {
				return
			}
			var ev store.Event
			if json.Unmarshal(p, &ev) == nil && ev.Type != "" {
				h.Publish(ev)
			}
		})
		h.listening.Store(false)
		if ctx.Err() != nil {
			break
		}
		h.Log("realtime: valkey subscribe: %v", err)
		sleepCtx(ctx, RetryEvery)
	}
	<-done
}

// relay holds the RelayLock and moves rk_events to Valkey while it can.
func (h *Hub) relay(ctx context.Context, db *pg.Pool, c *valkey.Client, channel string) {
	for ctx.Err() == nil {
		l, err := db.Listen(ctx)
		if err != nil {
			h.Log("realtime: relay: connect: %v", err)
			sleepCtx(ctx, RetryEvery)
			continue
		}
		h.relayOn(ctx, l, c, channel)
		h.relaying.Store(false)
		l.Close()
		sleepCtx(ctx, RetryEvery)
	}
}

func (h *Hub) relayOn(ctx context.Context, l *pg.Listener, c *valkey.Client, channel string) {
	for { // wait for the lock on this connection
		ok, err := l.TryLock(ctx, RelayLock)
		if err != nil {
			if ctx.Err() == nil {
				h.Log("realtime: relay: lock: %v", err)
			}
			return
		}
		if ok {
			break
		}
		if !sleepCtx(ctx, RetryEvery) {
			return
		}
	}
	if err := l.Listen(ctx, store.EventsChannel); err != nil {
		if ctx.Err() == nil {
			h.Log("realtime: relay: listen: %v", err)
		}
		return
	}
	h.relaying.Store(true)
	h.Log("realtime: this instance relays events to valkey")
	var lastErr time.Time
	for {
		n, err := l.Wait(ctx)
		if err != nil {
			if ctx.Err() == nil {
				h.Log("realtime: relay: %v", err)
			}
			return
		}
		pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, err = c.Do(pctx, "PUBLISH", channel, n.Payload)
		cancel()
		if err != nil && ctx.Err() == nil && time.Since(lastErr) > time.Minute { // at most one line a minute
			lastErr = time.Now()
			h.Log("realtime: relay: publish: %v (events are lost until valkey answers)", err)
		}
	}
}

// sleepCtx waits d or until ctx ends; false when ctx ended.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
