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

type insertLockKey struct{}

// WithInsertLock returns ctx whose next Engine.Create of model calls fn first in its transaction, before the record
// or any other is read. A check that takes a lock and then counts rows (a booking page, contract 0130 §4) takes the
// lock here too: in database isolation mode an organisation's records are read under a snapshot taken at the
// transaction's first read of them (postgres_fdw, contract 0160 §4), so the lock must come before that read for the
// count to see what the previous holder committed.
func WithInsertLock(ctx context.Context, model string, fn InsertCheck) context.Context {
	return context.WithValue(ctx, insertLockKey{}, insertCheck{model: model, fn: fn})
}

func insertLockFor(ctx context.Context, model string) InsertCheck {
	c, ok := ctx.Value(insertLockKey{}).(insertCheck)
	if !ok || c.model != model {
		return nil
	}
	return c.fn
}
