package changeset

import (
	"context"
	"errors"
	"fmt"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Data patches in the preview (contract 0134 §5): the change set's org's pending patches after the change, with a
// rehearsal of the apply that runs them (twice) and rolls everything back.

// patchesPreview fills p.Patches for the registry after the change (reg) and returns the validation items the
// rehearsal found: patch_failed errors and patch_not_idempotent warnings. Nothing pending leaves p untouched. A
// rehearsal that cannot run for another reason (a lock held) lists the patches without numbers and says so in p.Notes.
func (s *Service) patchesPreview(ctx context.Context, cs *ChangeSet, reg *meta.Registry, p *Preview) (errs, warns []meta.Item, err error) {
	if reg == nil || s.DB == nil || len(reg.Patches()) == 0 {
		return nil, nil, nil
	}
	ctx = pg.WithOrg(ctx, "") // the migration is installation-wide (as reloadRegistry runs it)
	var only []string
	if cs.Org != "" {
		only = []string{cs.Org}
	}
	orgs, err := store.PatchOrgs(ctx, s.DB, only)
	if err != nil {
		return nil, nil, err
	}
	pending, err := store.PendingPatches(ctx, s.DB, reg, orgs)
	if err != nil || len(pending) == 0 {
		return nil, nil, err
	}
	res, rerr := store.MigrateWith(ctx, s.DB, reg, store.MigrateOpts{Rehearse: true, PatchOrgs: orgs, Source: "preview"})
	var pe *store.PatchError
	if rerr != nil && !errors.As(rerr, &pe) {
		p.Patches = []store.PatchRun{}
		for _, pp := range pending {
			p.Patches = append(p.Patches, store.PatchRun{Org: pp.Org, Unit: pp.Patch.Unit, Name: pp.Patch.Name, Since: pp.Patch.Since, Label: pp.Patch.Label,
				File: pp.Patch.Key, Steps: []string{}})
		}
		p.Notes = append(p.Notes, "Uji coba perbaikan data tidak bisa dijalankan sekarang: "+rerr.Error())
		return nil, nil, nil
	}
	p.Patches = res.Patches
	for _, r := range res.Patches {
		switch {
		case r.Error != "":
			errs = append(errs, meta.Item{Level: "error", File: r.File, Pos: "1:1", Where: "steps", Code: "patch_failed",
				Message: fmt.Sprintf("the dry run of patch %s/%s failed in %s: %s; it would fail the apply and roll it back (contract 0134 §5)", r.Unit, r.Name, r.Org, r.Error)})
		case !r.Idempotent:
			warns = append(warns, meta.Item{Level: "warn", File: r.File, Pos: "1:1", Where: "steps", Code: "patch_not_idempotent",
				Message: fmt.Sprintf("patch %s/%s run a second time on its own result still writes records in %s; let its find select only the records it has not fixed yet (contract 0134 §4)", r.Unit, r.Name, r.Org)})
		}
	}
	return errs, warns, nil
}
