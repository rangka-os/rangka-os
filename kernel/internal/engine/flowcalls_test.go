package engine

import (
	"context"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// Contract 0139: the pieces of action calls that need no database.
func TestSplitCallError(t *testing.T) {
	for _, c := range []struct{ in, code, msg string }{
		{"call_failed: biteship.get_rates: HTTP 400: {}", "call_failed", "biteship.get_rates: HTTP 400: {}"},
		{"connector_needs_auth: biteship.api_key is not set", "connector_needs_auth", "biteship.api_key is not set"},
		{"no code here", "call_failed", "no code here"},
	} {
		if code, msg := SplitCallError(c.in); code != c.code || msg != c.msg {
			t.Errorf("%q → %q %q", c.in, code, msg)
		}
	}
}

func TestAnswerWait(t *testing.T) {
	for in, want := range map[any]time.Duration{nil: defaultAnswerWait, "3s": 3 * time.Second, "15s": 15 * time.Second, "1s": defaultAnswerWait, "20s": defaultAnswerWait, "x": defaultAnswerWait} {
		if got := answerWait(map[string]any{"timeout": in}); got != want {
			t.Errorf("timeout %v → %s, want %s", in, got, want)
		}
	}
}

func TestActionOutputKeys(t *testing.T) {
	reg := &meta.Registry{Connectors: map[string]*rk.Doc{}}
	reg.Connectors["flip"] = &rk.Doc{Data: map[string]any{"actions": []any{
		map[string]any{"name": "bank_account_inquiry", "output": map[string]any{"status": "status", "account_holder": "account_holder"}},
		map[string]any{"name": "send"},
	}}}
	if k := ActionOutputKeys(reg, "flip", "bank_account_inquiry"); len(k) != 2 || k[0] != "account_holder" || k[1] != "status" {
		t.Fatalf("keys %v", k)
	}
	if len(ActionOutputKeys(reg, "flip", "send")) != 0 || len(ActionOutputKeys(reg, "nope", "x")) != 0 {
		t.Fatal("no output, no keys")
	}
}

// A run's answer across its parts: steps and records in order, where it stands from the last part.
func TestMergeFlowResults(t *testing.T) {
	a := &FlowResult{Flow: "f", Steps: []string{"1: call x (waiting for the answer, job 4)"}, Calls: []string{"x.y"}, WaitingCall: 4, Created: []string{}, Updated: []string{}}
	b := &FlowResult{Flow: "f", Steps: []string{"2: update s"}, Updated: []string{"s/1"}, Returned: "ok", Created: []string{}}
	m := mergeFlowResults(a, b)
	if len(m.Steps) != 2 || m.WaitingCall != 0 || m.Returned != "ok" || len(m.Calls) != 1 || len(m.Updated) != 1 || m.Deleted != nil {
		t.Fatalf("merged %+v", m)
	}
}

// A plain call job (no answer arg) continues nothing; a person's run queues its jobs after the wait plus the grace.
func TestCallAnsweredPlainCall(t *testing.T) {
	e := &Engine{}
	if id, err := e.CallAnswered(context.Background(), "o", 1, map[string]any{"connector": "x"}, map[string]any{}, nil); id != 0 || err != nil {
		t.Fatalf("%d %v", id, err)
	}
	if !handRunAt(context.Background(), time.Second).IsZero() {
		t.Fatal("a kernel run's jobs are due now")
	}
	if at := handRunAt(withHandRun(context.Background()), 3*time.Second); time.Until(at) < 7*time.Second {
		t.Fatalf("a person's run: due %s", time.Until(at))
	}
}
