package store

import (
	"context"
	"encoding/json"
)

// Impersonation is who is behind a request made while viewing the app as a member (contract 0152 §5). It rides in the
// request's context: every audit entry written under it carries it as data.impersonation, every record version names
// By, and a unit of work that writes a record under a ReadOnly one is refused.
type Impersonation struct {
	ID       string `json:"id"`
	By       string `json:"by"`   // the impersonator's email
	Kind     string `json:"kind"` // owner or support
	ReadOnly bool   `json:"-"`
}

type impersonationKey struct{}

// WithImpersonation marks the work run under ctx as done while im impersonates.
func WithImpersonation(ctx context.Context, im Impersonation) context.Context {
	return context.WithValue(ctx, impersonationKey{}, im)
}

// ImpersonationFrom is the impersonation of ctx; ok is false outside one.
func ImpersonationFrom(ctx context.Context) (Impersonation, bool) {
	im, ok := ctx.Value(impersonationKey{}).(Impersonation)
	return im, ok && im.ID != ""
}

// withImpersonation adds ctx's impersonation to an audit entry's data: an object gets the key impersonation; anything
// else (nil, a list, a value) is kept under data.value next to it. Outside an impersonation data is unchanged.
func withImpersonation(ctx context.Context, data any) any {
	im, ok := ImpersonationFrom(ctx)
	if !ok {
		return data
	}
	tag := map[string]any{"id": im.ID, "by": im.By, "kind": im.Kind}
	out := map[string]any{}
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil || json.Unmarshal(b, &out) != nil || out == nil {
			out = map[string]any{"value": data}
		}
	}
	out["impersonation"] = tag
	return out
}
