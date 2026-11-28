package api

import (
	"sync"
	"testing"
	"time"
)

// one blob's lock never waits for another's (review 18.14a L5), and the map does not grow
func TestKeyedLocks(t *testing.T) {
	var k keyedLocks
	unlockA := k.lock("org/a")
	done := make(chan struct{})
	go func() {
		u := k.lock("org/b")
		u()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("b waited for a")
	}
	var wg sync.WaitGroup
	got := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		u := k.lock("org/a")
		close(got)
		u()
	}()
	select {
	case <-got:
		t.Fatal("a was taken twice")
	case <-time.After(100 * time.Millisecond):
	}
	unlockA()
	wg.Wait()
	if len(k.m) != 0 {
		t.Fatalf("%d locks left", len(k.m))
	}
}
