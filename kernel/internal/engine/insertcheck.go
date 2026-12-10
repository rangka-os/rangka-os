package engine

import (
	"context"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// InsertCheck runs inside the transaction of an Engine.Create, after the record's rules pass and right before its
// insert (contract 0130 §4: a booking page takes its advisory lock and counts the held bookings here). An error rolls
// the whole unit back and is returned by Create as is.
type InsertCheck func(ctx context.Context, tx *pg.Tx) error

type insertCheckKey struct{}

type insertCheck struct {
	model string
	fn    InsertCheck
}

// WithInsertCheck returns ctx whose next Engine.Create of model calls fn before its insert. Only the record Create
// itself makes is checked, never one a flow or hook of the same unit creates.
func WithInsertCheck(ctx context.Context, model string, fn InsertCheck) context.Context {
	return context.WithValue(ctx, insertCheckKey{}, insertCheck{model: model, fn: fn})
}

func insertCheckFor(ctx context.Context, model string) InsertCheck {
	c, ok := ctx.Value(insertCheckKey{}).(insertCheck)
	if !ok || c.model != model {
		return nil
	}
	return c.fn
}
