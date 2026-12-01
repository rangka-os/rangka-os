package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/engine"
)

// Card t_0214482d A4: a request that ended while it waited (a reload, a lock) is not answered as a server fault.
func TestFailBodyContextErrors(t *testing.T) {
	for _, c := range []struct {
		err  error
		want int
	}{
		{context.DeadlineExceeded, http.StatusServiceUnavailable},
		{fmt.Errorf("step 2: %w", context.DeadlineExceeded), http.StatusServiceUnavailable},
		{context.Canceled, 499},
		{fmt.Errorf("boom"), http.StatusInternalServerError},
	} {
		if got, _ := failBody(c.err); got != c.want {
			t.Errorf("%v: status %d, want %d", c.err, got, c.want)
		}
	}
}

// A StatusError's Detail goes into the error object beside code and message (contract 0107 §4: state_locked names
// the state and the field); without Detail the body is unchanged.
func TestFailBodyDetail(t *testing.T) {
	status, body := failBody(&engine.StatusError{Status: 403, Code: "state_locked", Msg: "Terkunci di tahap Diperiksa",
		Detail: map[string]any{"state": "diperiksa", "field": "total", "code": "nope"}})
	b, _ := json.Marshal(body)
	if status != 403 || string(b) != `{"error":{"code":"state_locked","field":"total","message":"Terkunci di tahap Diperiksa","state":"diperiksa"}}` {
		t.Fatalf("%d %s", status, b)
	}
	_, body = failBody(&engine.StatusError{Status: 409, Code: "immutable", Msg: "x"})
	if b, _ := json.Marshal(body); string(b) != `{"error":{"code":"immutable","message":"x"}}` {
		t.Fatalf("%s", b)
	}
}
