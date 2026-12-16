package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// ManyOpts tune CreateMany and ImportMany.
type ManyOpts struct {
	DryRun bool                                           // roll back at the end, even on success
	Before func(ctx context.Context, tx pg.Querier) error // runs first inside the transaction (import keys, log row)
}

// ManyResult is the outcome of one input: the record name, or the error. Err is a *ValidationError for a create;
// an update may also fail with a *StatusError or *PermissionError (the answer its PATCH would get). Record is the
// saved record as the caller may read it (updates only).
type ManyResult struct {
	Name   string
	Err    error
	Record map[string]any
}

// ImportItem is one write of ImportMany: a create (Name "") or an update of Name with Input as the patch, through the
// drafts-only save of a bulk edit (contract 0132 §2). Stamp is the record's RecordStamp as previewed: a record saved
// since is refused with 409 import_stale.
type ImportItem struct {
	Name  string
	Stamp string
	Input map[string]any
}

// ImportTarget is a link target an import creates before its records (contract 0132 §4). Records refer to it by
// TargetRef(i) in a link or multilink value; ImportMany puts the created name in its place.
type ImportTarget struct {
	Model string
	Input map[string]any
}

// RecordStamp is the fingerprint of a stored record (store.Get, unredacted) an import update carries from its preview
// to its commit: any write since, to a field or a child row, changes it (contract 0132 §5). modified_at alone has whole
// seconds, so two saves within a second would look alike.
func RecordStamp(rec store.Record) string {
	b, err := json.Marshal(rec)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// TargetRef is the placeholder for the i-th ImportTarget in a record input.
func TargetRef(i int) string { return targetRefPrefix + strconv.Itoa(i) }

const targetRefPrefix = "\x1frk-target:"

// ErrTargetFailed marks a record that was not tried because a link target it uses could not be created.
var ErrTargetFailed = errors.New("link target failed")

// errRollback ends the transaction without committing; CreateMany swallows it.
var errRollback = errors.New("rollback")

// CreateMany runs o.create for every input in one transaction. Validation errors are collected per input
// and the loop continues; any other error (a *PermissionError among them) stops and is returned. Without DryRun, any per-input error
// rolls everything back. Nothing is committed on a dry run, so no row, NOTIFY, queued job or OnWrite
// call survives it.
func (e *Engine) CreateMany(ctx context.Context, a Actor, model string, inputs []map[string]any, opts ManyOpts) ([]ManyResult, error) {
	if err := e.VirtualRefusal(model, true); err != nil { // contract 0157 §5
		return nil, err
	}
	items := make([]ImportItem, len(inputs))
	for i, in := range inputs {
		items[i] = ImportItem{Input: in}
	}
	_, out, err := e.ImportMany(ctx, a, model, nil, items, opts)
	return out, err
}

// ImportMany creates the link targets, then runs every item in one transaction (contract 0012 §3, 0132 §5): a create
// as CreateMany does, an update as UpdateDraft does. A create's validation error, and any refusal of an update, is
// kept per item and the loop continues; any other error stops and is returned. Without DryRun, any per-item error
// rolls everything back. A target's validation error is kept per target and the records that use it are not tried
// (ErrTargetFailed).
func (e *Engine) ImportMany(ctx context.Context, a Actor, model string, targets []ImportTarget, items []ImportItem, opts ManyOpts) (tres []ManyResult, out []ManyResult, err error) {
	if err := e.VirtualRefusal(model, true); err != nil { // contract 0157 §5
		return nil, nil, err
	}
	err = e.run(ctx, a, func(o *op) error {
		tres = make([]ManyResult, len(targets)) // per attempt (contract 0025)
		out = make([]ManyResult, len(items))
		if opts.Before != nil {
			if err := opts.Before(ctx, o.tx); err != nil {
				return err
			}
		}
		failed, nameFailed := false, false
		// each write in a savepoint: a unique violation aborts the Postgres transaction, and rolling back to the
		// savepoint lets the next one run; its history goes with it (contract 0101 §2)
		step := func(write func() (*Result, error), perItem func(error) bool) (*Result, error, bool) {
			if _, err := o.tx.Exec(ctx, "savepoint many_input"); err != nil {
				return nil, err, true
			}
			kept := len(o.hist.versions)
			res, err := write()
			if err != nil && perItem(err) {
				if _, rerr := o.tx.Exec(ctx, "rollback to savepoint many_input"); rerr != nil {
					return nil, rerr, true
				}
				o.hist.versions = o.hist.versions[:kept]
				return nil, err, false
			}
			if err != nil {
				return nil, err, true
			}
			if _, err := o.tx.Exec(ctx, "release savepoint many_input"); err != nil {
				return nil, err, true
			}
			return res, nil, false
		}
		// a validation refusal is the input's; so is a script's (contract 0108): validate or before_save refused the
		// record, or the script failed on it, as its POST would answer
		isValidation := func(err error) bool {
			var ve *ValidationError
			var se *StatusError
			return errors.As(err, &ve) || errors.As(err, &se) && se.Code == ScriptFailedCode
		}
		// an update's refusal is the row's (its PATCH would answer it); a create's permission refusal is not a
		// per-input error and rolls back the whole run (imports are a public entry point)
		isRefusal := func(err error) bool {
			var se *StatusError
			var pe *PermissionError
			return isValidation(err) || errors.As(err, &se) || errors.As(err, &pe)
		}
		created := make([]string, len(targets))
		for i, t := range targets {
			res, err, fatal := step(func() (*Result, error) {
				return o.create(t.Model, t.Input, CreateOpts{authorize: true, Guard: true, client: true})
			}, isValidation)
			if fatal {
				return err
			}
			if err != nil {
				tres[i].Err = err
				failed = true
				nameFailed = nameFailed || takenName(err)
				continue
			}
			created[i] = str(res.Record["name"])
			tres[i].Name = created[i]
		}
		for i, it := range items {
			in, ok := FillTargets(it.Input, created)
			if !ok {
				out[i].Err = ErrTargetFailed
				failed = true
				continue
			}
			if it.Name == "" {
				res, err, fatal := step(func() (*Result, error) {
					return o.create(model, in, CreateOpts{authorize: true, Guard: true, client: true})
				}, isValidation)
				if fatal {
					return err
				}
				if err != nil {
					out[i].Err = err
					failed = true
					nameFailed = nameFailed || takenName(err)
					continue
				}
				out[i].Name = str(res.Record["name"])
				continue
			}
			res, err, fatal := step(func() (*Result, error) {
				o.draftOnly, o.stamp = true, it.Stamp
				defer func() { o.draftOnly, o.stamp = false, "" }()
				return o.update(model, it.Name, in, true, true)
			}, isRefusal)
			if fatal {
				return err
			}
			if err != nil {
				out[i].Err = err
				failed = true
				continue
			}
			out[i].Name = str(res.Record["name"])
			if opts.DryRun {
				// the record as a read would answer it (Get), so a preview compares like with like (contract 0132 §3)
				m := o.registry().Model(model)
				rec, err := o.load(m, out[i].Name)
				if err != nil {
					return err
				}
				e.refreshClock(ctx, a, m, rec, true, nil)
				out[i].Record = e.Redact(a, m, e.Output(m, rec))
			}
		}
		if failed && !opts.DryRun {
			// nothing is committed, so no input has a record
			for i := range out {
				out[i].Name = ""
			}
			for i := range tres {
				tres[i].Name = ""
			}
		}
		if failed && nameFailed && len(o.counters) > 0 {
			// a v0 counter gave a name that is already taken (rows written outside it): engine.run moves the
			// counters past the existing names and imports again, once (contract 0009 §4)
			return &staleCounter{refs: o.counters, err: errRollback}
		}
		if opts.DryRun || failed {
			return errRollback
		}
		return nil
	})
	if errors.Is(err, errRollback) {
		err = nil
	}
	if err != nil {
		return nil, nil, err
	}
	return tres, out, nil
}

// takenName reports whether a create's validation error says its name was taken (a stale v0 counter).
func takenName(err error) bool {
	var ve *ValidationError
	return errors.As(err, &ve) && nameTaken(ve)
}

// FillTargets returns a copy of in with every TargetRef replaced by the created target's name (in link values, in
// multilink lists and in table rows); ok is false when a referenced target was not created.
func FillTargets(in map[string]any, created []string) (map[string]any, bool) {
	if len(created) == 0 {
		return in, true
	}
	ok := true
	var walk func(v any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case string:
			if rest, isRef := strings.CutPrefix(x, targetRefPrefix); isRef {
				n, err := strconv.Atoi(rest)
				if err != nil || n < 0 || n >= len(created) || created[n] == "" {
					ok = false
					return x
				}
				return created[n]
			}
			return x
		case []any:
			cp := make([]any, len(x))
			for i, e := range x {
				cp[i] = walk(e)
			}
			return cp
		case map[string]any:
			cp := make(map[string]any, len(x))
			for k, e := range x {
				cp[k] = walk(e)
			}
			return cp
		}
		return v
	}
	out, _ := walk(in).(map[string]any)
	return out, ok
}
