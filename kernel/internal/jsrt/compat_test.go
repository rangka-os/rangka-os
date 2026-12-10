package jsrt

import (
	"context"
	"time"
)

// testHost is the spike's three-call host (rk.get, rk.find, rk.log), which most sandbox and limit tests use:
// it maps onto Host.Call the way the engine's host does, with rk.find's limit read from its options and
// clamped to MaxFindLimit.
type testHost struct {
	Get  func(ctx context.Context, model, name string) (any, error)
	Find func(ctx context.Context, model, filter string, limit int) (any, error)
	Log  func(ctx context.Context, line string)
	Now  time.Time
	Seed uint64
}

func argString(args []any, i int) string {
	if i < len(args) {
		if s, ok := args[i].(string); ok {
			return s
		}
	}
	return ""
}

// findLimit reads {limit} from rk.find's third argument, clamped to MaxFindLimit; 0 when absent.
func findLimit(args []any) int {
	if len(args) < 3 {
		return 0
	}
	o, _ := args[2].(map[string]any)
	f, ok := o["limit"].(float64)
	if !ok || f <= 0 {
		return 0
	}
	return int(min(f, MaxFindLimit))
}

func (h testHost) host() Host {
	return Host{Now: h.Now, Seed: h.Seed, Log: h.Log, Call: func(ctx context.Context, op Op, args []any) (any, error) {
		switch op {
		case OpGet:
			if h.Get == nil {
				return nil, errNotAvailable(op)
			}
			return h.Get(ctx, argString(args, 0), argString(args, 1))
		case OpFind:
			if h.Find == nil {
				return nil, errNotAvailable(op)
			}
			return h.Find(ctx, argString(args, 0), argString(args, 1), findLimit(args))
		}
		return nil, errNotAvailable(op)
	}}
}

type notAvailable struct{ op Op }

func (e notAvailable) Error() string { return e.op.String() + " is not available" }
func errNotAvailable(op Op) error    { return notAvailable{op} }

// Call is the spike's Call: fn(arg, {}) from src in the server realm.
func (r *Runtime) Call(ctx context.Context, src, fn string, arg any, h testHost, l Limits) (any, error) {
	res, err := r.Run(ctx, Run{Source: src, Func: fn, Arg: arg, Host: h.host(), Limits: l})
	return res.Value, err
}

// CallRaw is Call returning the exact JSON text of the result (nil for undefined).
func (r *Runtime) CallRaw(ctx context.Context, src, fn string, arg any, h testHost, l Limits) (*string, error) {
	res, err := r.Run(ctx, Run{Source: src, Func: fn, Arg: arg, Host: h.host(), Limits: l})
	return res.Raw, err
}
