package realtime

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// openStream serves one SSE stream with cred and returns a line reader and a channel closed when the handler returns.
func openStream(t *testing.T, h *Hub, cred Credential) (*bufio.Reader, <-chan struct{}, func()) {
	t.Helper()
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		h.ServeSSE(w, r, "kopi-senja", nil, cred)
	}))
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL, nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(res.Body)
	if l, _ := br.ReadString('\n'); !strings.HasPrefix(l, ": connected") {
		t.Fatalf("first line %q", l)
	}
	br.ReadString('\n')
	return br, done, func() { cancel(); res.Body.Close(); srv.Close() }
}

// readUntilEnd reads frames until the stream closes and reports whether a session_end frame came before the end.
func readUntilEnd(t *testing.T, br *bufio.Reader) bool {
	t.Helper()
	got := make(chan bool, 1)
	go func() {
		saw := false
		for {
			l, err := br.ReadString('\n')
			if strings.HasPrefix(l, "event: "+EndEvent) {
				saw = true
			}
			if err != nil {
				got <- saw
				return
			}
		}
	}()
	select {
	case saw := <-got:
		return saw
	case <-time.After(5 * time.Second):
		t.Fatal("the stream did not close")
	}
	return false
}

func waitSubs(t *testing.T, h *Hub, n int) {
	t.Helper()
	for i := 0; i < 200; i++ {
		h.mu.Lock()
		got := len(h.subs)
		h.mu.Unlock()
		if got == n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("want %d subscribers", n)
}

// Contract 0114 §4: the trigger's session_end and token_end events close the streams of that credential only, after a
// session_end frame; other streams keep going.
func TestEndEventsCloseTheirStreams(t *testing.T) {
	h := NewHub()
	h.Heartbeat = time.Hour
	a, aDone, aStop := openStream(t, h, Credential{Session: "sess-a"})
	defer aStop()
	_, bDone, bStop := openStream(t, h, Credential{Session: "sess-b"})
	defer bStop()
	c, cDone, cStop := openStream(t, h, Credential{Token: 42})
	defer cStop()
	waitSubs(t, h, 3)

	h.Publish(store.Event{Type: "session_end", ID: "sess-a"})
	if !readUntilEnd(t, a) {
		t.Fatal("session_end frame missing")
	}
	<-aDone
	h.Publish(store.Event{Type: "token_end", ID: "42"})
	if !readUntilEnd(t, c) {
		t.Fatal("session_end frame missing on the token's stream")
	}
	<-cDone
	select {
	case <-bDone:
		t.Fatal("another session's stream closed")
	case <-time.After(100 * time.Millisecond):
	}
	// an end event without an id, or naming nobody, closes nothing; it never reaches a client as an event
	h.Publish(store.Event{Type: "session_end"})
	h.Publish(store.Event{Type: "token_end", ID: "0"})
	waitSubs(t, h, 1)
}

// Contract 0114 §4: a stream whose credential no longer holds closes at its next heartbeat.
func TestHeartbeatChecksTheCredential(t *testing.T) {
	h := NewHub()
	h.Heartbeat = 20 * time.Millisecond
	var alive atomic.Bool
	alive.Store(true)
	br, done, stop := openStream(t, h, Credential{Session: "s", Alive: func(context.Context) bool { return alive.Load() }})
	defer stop()
	if l, _ := br.ReadString('\n'); !strings.HasPrefix(l, ": heartbeat") {
		t.Fatalf("want a heartbeat while alive, got %q", l)
	}
	alive.Store(false)
	if !readUntilEnd(t, br) {
		t.Fatal("session_end frame missing")
	}
	<-done
}
