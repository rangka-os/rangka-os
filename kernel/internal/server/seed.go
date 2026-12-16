package server

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/engine"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// SeedOptions say what `rangka seed` loads.
type SeedOptions struct {
	Org, FixturesDir string
	Email, Password  string
	UserRecord       string // the core user record the seed user is (USR-001)
	// RecordOptional: UserRecord is only a default (`rangka seed` without --user-record). When no such record exists
	// after the fixtures (a business seeded without sample data), the owner gets no named record and the employee
	// record sync creates one, instead of failing with unknown_record.
	RecordOptional bool
	Now            func() time.Time // clock for defaults (today()); time.Now when nil
	// PatchesPending leaves a freshly seeded org's data patches pending instead of recording them as applied
	// (contract 0134 §2): `rangka test` seeds its template this way and runs them over each file's fixtures (0137).
	PatchesPending bool
}

// Seed migrates, creates the org, loads fixtures and creates the seed user (owner).
func Seed(ctx context.Context, db *pg.Pool, reg *meta.Registry, o SeedOptions) (*engine.SeedStats, error) {
	if _, err := store.Migrate(ctx, db, reg, false, "seed"); err != nil {
		return nil, err
	}
	if err := SyncOrgs(ctx, db, reg); err != nil {
		return nil, err
	}
	// contract 0134 §2: an org seeded for the first time (no member yet) records the data patches as applied, without
	// running them, once it is seeded: its fixtures and defaults are the current version's
	members, err := db.Query(pg.WithOrg(ctx, ""), "select 1 from rk_members where org_id = $1 limit 1", o.Org)
	if err != nil {
		return nil, err
	}
	fresh := len(members.Rows) == 0
	// an existing account linked to an upstream sign-in and not yet in this org would let that upstream
	// identity in as the owner: the seed never does that (`rangka user add --allow-linked` is the deliberate way)
	linked, err := auth.LinkedOutside(ctx, db, o.Email, o.Org)
	if err != nil {
		return nil, err
	}
	if len(linked) > 0 {
		return nil, fmt.Errorf("seed: account %s is linked to upstream sign-in (%s) and is not a member of %s; "+
			"refusing to make it the owner (use another e-mail, or add it with `rangka user add --allow-linked`)",
			strings.ToLower(strings.TrimSpace(o.Email)), strings.Join(linked, ", "), o.Org)
	}
	// contract 0056 §3: the owner's record must not be another account's, or the sync would hand it back and forth.
	// Checked before any write; the record may still come from the fixtures, so unknown_record waits for them.
	if err := seedRecordClaim(ctx, db, o, true); err != nil {
		return nil, err
	}
	if err := auth.EnsureOrg(ctx, db, o.Org, titleCase(o.Org)); err != nil {
		return nil, err
	}
	// contract 0160 §5: the org's own schema or database before its fixtures go in
	if err := store.ReconcileIsolation(ctx, db, reg); err != nil {
		return nil, fmt.Errorf("seed: isolation: %w", err)
	}
	fx, err := engine.LoadFixtures(o.FixturesDir)
	if err != nil {
		return nil, err
	}
	e := engine.New(db, reg)
	if o.Now != nil {
		e.Now = o.Now
	}
	st, err := e.Seed(ctx, engine.Actor{Org: o.Org, ID: o.Email, System: true}, fx)
	if err != nil {
		return nil, err
	}
	// contract 0076: what the fixtures left empty gets the installed modules' defaults (a business seeded without
	// sample data starts with units, not an empty pick list)
	def, err := e.SeedDefaults(ctx, o.Org)
	if err != nil {
		return nil, err
	}
	for m, n := range def.Created {
		st.Created[m] += n
	}
	fullName := ""
	for _, u := range fx["user"] {
		if fmt.Sprint(u["name"]) == o.UserRecord {
			fullName = fmt.Sprint(u["full_name"])
		}
	}
	if err := seedRecordClaim(ctx, db, o, false); err != nil {
		if !o.RecordOptional || !errors.Is(err, engine.ErrUnknownRecord) {
			return nil, err
		}
		o.UserRecord = ""
	}
	owner, err := auth.EnsureUser(ctx, db, o.Email, fullName, o.Password, o.Org, "owner", o.UserRecord)
	if err != nil {
		return nil, err
	}
	// owners have an employee record too (contract 0056 §5)
	if _, err := e.SyncMemberRecord(ctx, o.Org, owner); err != nil {
		return nil, fmt.Errorf("seed: employee record of %s: %w", o.Email, err)
	}
	if fresh && !o.PatchesPending {
		if _, err := store.BaselinePatches(pg.WithOrg(ctx, o.Org), db, reg, o.Org); err != nil {
			return nil, fmt.Errorf("seed: data patches: %w", err)
		}
	}
	return st, nil
}

// seedRecordClaim refuses o.UserRecord when it is another account's or would move the owner off the record it already
// has (record_taken), or, unless allowUnknown, when it does not exist (unknown_record). Without a user table with
// account_id nothing is checked.
func seedRecordClaim(ctx context.Context, db *pg.Pool, o SeedOptions, allowUnknown bool) error {
	if o.UserRecord == "" {
		return nil
	}
	email := strings.ToLower(strings.TrimSpace(o.Email))
	owner := int64(0)
	res, err := db.Query(ctx, "select id from rk_users where email = $1", email)
	if err != nil {
		return err
	}
	if len(res.Rows) > 0 {
		owner = res.Rows[0][0].(int64)
	}
	err = engine.MemberRecordClaim(pg.WithOrg(ctx, o.Org), db, o.Org, o.UserRecord, owner)
	switch {
	case errors.Is(err, engine.ErrUnknownRecord):
		if allowUnknown {
			return nil
		}
		return fmt.Errorf("seed: %w: employee record %s does not exist in %s", err, o.UserRecord, o.Org)
	case errors.Is(err, engine.ErrRecordTaken):
		return fmt.Errorf("seed: %w: employee record %s of %s belongs to another account, or %s already has another record",
			err, o.UserRecord, o.Org, email)
	}
	return err
}

// SyncOrgs upserts every org of config.rk's orgs: map into rk_orgs (name and code), in id order, then records or
// checks each org's base currency (store.LockBaseCurrencies).
func SyncOrgs(ctx context.Context, q pg.Querier, reg *meta.Registry) error {
	ids := make([]string, 0, len(reg.Orgs))
	for id := range reg.Orgs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		o := reg.Orgs[id]
		name := o.Name
		if name == "" {
			name = titleCase(id)
		}
		if err := auth.EnsureOrgCode(ctx, q, id, name, o.Code); err != nil {
			return fmt.Errorf("sync org %s (config.rk orgs): %w", id, err)
		}
	}
	return store.LockBaseCurrencies(ctx, q, reg.BaseCurrency) // contract 0159 §2
}

// SeedDefaultsAll fills every org's empty tables from the installed modules' defaults (contract 0076). It runs after
// each migrate (serve start, a reload after a change set, `rangka migrate`, `rangka seed`), so a business built
// before a module shipped defaults, or one that installs a module later, gets them too. Installation-wide: the org
// list is read without an org filter, and each org is then seeded as itself. Only reading the org list fails it; an
// org whose defaults do not seed is logged and skipped.
//
// An org without members has not been seeded yet (`rangka migrate` syncs config.rk's orgs before `rangka seed` runs):
// it waits for its seed, which loads its fixtures first and then the defaults. Seeding the defaults first would take
// the numbers its fixtures use (UOM-001…) and the fixtures would be skipped (kernel CI, demo-fnb, 25 Nov 2026).
func SeedDefaultsAll(ctx context.Context, db *pg.Pool, reg *meta.Registry, logf func(string, ...any)) error {
	res, err := db.Query(pg.WithOrg(ctx, ""),
		"select o.id from rk_orgs o where exists (select 1 from rk_members m where m.org_id = o.id) order by o.id")
	if err != nil {
		return fmt.Errorf("module defaults: orgs: %w", err)
	}
	e := engine.New(db, reg)
	for _, row := range res.Rows {
		org := fmt.Sprint(row[0])
		st, err := e.SeedDefaults(ctx, org)
		if err != nil {
			// a broken defaults file must not stop a business from starting or a change set from applying: the
			// tables stay empty, as before 0076, and the log says why
			if logf != nil {
				logf("module defaults for %s: %v", org, err)
			}
			continue
		}
		if logf != nil {
			for model, n := range st.Created {
				logf("module defaults: %s: %d %s", org, n, model)
			}
		}
	}
	return nil
}
