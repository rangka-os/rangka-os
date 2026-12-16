package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// MoveIsolation changes the installation's mode with the kernel stopped (contract 0160 §7): back to shared first
// when the catalogue is partitioned, then into to, recording origin move. It returns the mode moved from. reg is the
// site's metadata (the catalogue tables to provision).
func MoveIsolation(ctx context.Context, db *pg.Pool, reg *meta.Registry, to string, logf func(string, ...any)) (string, error) {
	if !ValidIsolation(to) {
		return "", fmt.Errorf("--to must be shared, schema or database")
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	ctx = pg.WithOrg(ctx, "")
	st, err := IsolationOf(ctx, db)
	if err != nil {
		return "", err
	}
	if st.Origin == "" {
		return "", fmt.Errorf("this database has no recorded isolation mode: run rangka migrate first")
	}
	if st.Mode == to {
		return st.Mode, nil
	}
	if st.Partitioned() {
		if err := reconcileNames(ctx, db, st.Mode, reg); err != nil {
			return st.Mode, err
		}
		if err := toShared(ctx, db, logf); err != nil {
			return st.Mode, err
		}
		if err := setIsolation(ctx, db, IsolationShared); err != nil {
			return st.Mode, err
		}
	}
	if to != IsolationShared {
		if err := fromShared(ctx, db, to, logf); err != nil {
			return st.Mode, err
		}
		if err := setIsolation(ctx, db, to); err != nil {
			return st.Mode, err
		}
		if err := ReconcileIsolation(ctx, db, reg); err != nil {
			return st.Mode, err
		}
	}
	return st.Mode, nil
}

func setIsolation(ctx context.Context, db *pg.Pool, mode string) error {
	_, err := db.Exec(ctx, "update rk_isolation set mode = $1, origin = 'move', chosen_at = now()", mode)
	return err
}

// toShared moves every organisation's rows back into the holding partitions, drops the org partitions, schemas,
// foreign servers and databases, and turns each holding partition back into the plain table public.<name>.
func toShared(ctx context.Context, db *pg.Pool, logf func(string, ...any)) error {
	parents, _, err := partitions(ctx, db)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(parents))
	for p := range parents {
		names = append(names, p)
	}
	sort.Strings(names)
	for _, table := range names {
		if err := inTx(ctx, db, func(tx *pg.Tx) error { return unpartition(ctx, tx, table) }); err != nil {
			return fmt.Errorf("%s: %w", table, err)
		}
		logf("%s: a plain table again", table)
	}
	orgs, err := IsolatedOrgs(ctx, db)
	if err != nil {
		return err
	}
	for _, o := range orgs {
		if err := inTx(ctx, db, func(tx *pg.Tx) error {
			if _, err := tx.Exec(ctx, "drop schema if exists "+pg.QuoteIdent(OrgSchema(o.Org))+" cascade"); err != nil {
				return err
			}
			if o.Mode == IsolationDatabase {
				if _, err := tx.Exec(ctx, "drop server if exists "+pg.QuoteIdent(orgServer(o.Org))+" cascade"); err != nil {
					return err
				}
			}
			_, err := tx.Exec(ctx, "delete from rk_isolation_orgs where org_id = $1", o.Org)
			return err
		}); err != nil {
			return err
		}
		if o.Mode == IsolationDatabase {
			if _, err := db.Exec(ctx, "drop database if exists "+pg.QuoteIdent(o.Location)+" with (force)"); err != nil {
				return fmt.Errorf("drop database %s: %w", o.Location, err)
			}
		}
		logf("%s: %s dropped", o.Org, o.Location)
	}
	if _, err := db.Exec(ctx, "drop schema if exists "+ControlSchema); err != nil {
		logf("schema %s is kept: %v", ControlSchema, err)
	}
	return nil
}

// unpartition turns public.table back into a plain table holding every organisation's rows.
func unpartition(ctx context.Context, tx *pg.Tx, table string) error {
	tq := pg.QuoteIdent(table)
	if _, err := tx.Exec(ctx, "lock table "+tq+" in access exclusive mode"); err != nil {
		return err
	}
	_, parts, err := partitions(ctx, tx)
	if err != nil {
		return err
	}
	h := holdingOf(parts, table)
	if h == nil {
		return fmt.Errorf("no holding partition")
	}
	hq := qualified(h.schema, h.name)
	cols, _, err := columnsOf(ctx, tx, table)
	if err != nil {
		return err
	}
	list := strings.Join(cols, ", ")
	for _, p := range parts {
		if p.parent != table || p.def {
			continue
		}
		pq := qualified(p.schema, p.name)
		if _, err := tx.Exec(ctx, fmt.Sprintf("alter table %s detach partition %s", tq, pq)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf("insert into %s (%s) select %s from %s", hq, list, list, pq)); err != nil {
			return err
		}
		kind := "table"
		if p.foreign {
			kind = "foreign table"
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf("drop %s %s", kind, pq)); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf("alter table %s detach partition %s", tq, hq)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "drop table "+tq); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf("alter table %s set schema public", hq)); err != nil {
		return err
	}
	if h.name != table {
		if _, err := tx.Exec(ctx, fmt.Sprintf("alter table %s rename to %s", pg.QuoteIdent(h.name), tq)); err != nil {
			return err
		}
	}
	// database mode kept the primary key as a unique index of the holding partition: a primary key again
	pk := identName(table + "_pkey")
	r, err := tx.Query(ctx, `select exists (select 1 from pg_constraint where conrelid = ('public.' || quote_ident($1))::regclass and contype = 'p'),
		exists (select 1 from pg_class where relnamespace = 'public'::regnamespace and relname = $2 and relkind = 'i')`, table, pk)
	if err != nil {
		return err
	}
	if r.Rows[0][0] != true && r.Rows[0][1] == true {
		if _, err := tx.Exec(ctx, fmt.Sprintf("alter table %s add constraint %s primary key using index %s", tq, pg.QuoteIdent(pk), pg.QuoteIdent(pk))); err != nil {
			return err
		}
	}
	for _, s := range RLSStatements(table) {
		if _, err := tx.Exec(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

// fromShared turns every plain r_ table of public into a partitioned parent whose holding partition is the old table.
func fromShared(ctx context.Context, db *pg.Pool, mode string, logf func(string, ...any)) error {
	if _, err := db.Exec(ctx, "create schema if not exists "+ControlSchema); err != nil {
		return err
	}
	if mode == IsolationDatabase {
		if _, err := db.Exec(ctx, "create extension if not exists postgres_fdw"); err != nil {
			return err
		}
	}
	r, err := db.Query(ctx, `select relname from pg_class where relnamespace = 'public'::regnamespace and relkind = 'r' and relname like 'r\_%' order by 1`)
	if err != nil {
		return err
	}
	for _, row := range r.Rows {
		table := str(row[0])
		if err := inTx(ctx, db, func(tx *pg.Tx) error { return partition(ctx, tx, table, mode) }); err != nil {
			return fmt.Errorf("%s: %w", table, err)
		}
		logf("%s: partitioned", table)
	}
	return nil
}

func shortHash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:6])
}

// partition turns the plain table public.table into the holding partition of a new partitioned parent with the same
// columns, defaults, keys and indexes (in database mode the primary key and unique indexes stay on the holding
// partition only).
func partition(ctx context.Context, tx *pg.Tx, table, mode string) error {
	tq := pg.QuoteIdent(table)
	if _, err := tx.Exec(ctx, "lock table "+tq+" in access exclusive mode"); err != nil {
		return err
	}
	r, err := tx.Query(ctx, `select i.relname, pg_get_indexdef(i.oid), x.indisprimary, x.indisunique,
		coalesce((select array_agg(a.attname::text order by k.ord) from unnest(x.indkey) with ordinality k(attnum, ord)
			join pg_attribute a on a.attrelid = x.indrelid and a.attnum = k.attnum), '{}')
		from pg_index x join pg_class i on i.oid = x.indexrelid
		where x.indrelid = ('public.' || quote_ident($1))::regclass order by 1`, table)
	if err != nil {
		return err
	}
	type index struct {
		name, def, tmp string
		primary, uniq  bool
		cols           []string
	}
	var ixs []index
	for _, row := range r.Rows {
		ix := index{name: str(row[0]), def: str(row[1]), primary: row[2] == true, uniq: row[3] == true}
		if l, ok := row[4].([]any); ok {
			for _, c := range l {
				ix.cols = append(ix.cols, str(c))
			}
		}
		ix.tmp = "rk_conv_" + shortHash(table+"."+ix.name)
		ixs = append(ixs, ix)
	}
	tmp := "rk_conv_" + shortHash(table)
	if _, err := tx.Exec(ctx, fmt.Sprintf("alter table %s rename to %s", tq, pg.QuoteIdent(tmp))); err != nil {
		return err
	}
	for _, ix := range ixs {
		if _, err := tx.Exec(ctx, fmt.Sprintf("alter index %s rename to %s", pg.QuoteIdent(ix.name), pg.QuoteIdent(ix.tmp))); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf("create table %s (like %s including defaults including generated including identity) partition by list (org_id)", tq, pg.QuoteIdent(tmp))); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf("alter table %s set schema %s", pg.QuoteIdent(tmp), ControlSchema)); err != nil {
		return err
	}
	if err := moveAside(ctx, tx, ControlSchema, table); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf("alter table %s rename to %s", qualified(ControlSchema, tmp), tq)); err != nil {
		return err
	}
	hq := qualified(ControlSchema, table)
	if _, err := tx.Exec(ctx, fmt.Sprintf("alter table %s attach partition %s default", tq, hq)); err != nil {
		return err
	}
	for _, ix := range ixs {
		switch {
		case mode == IsolationDatabase && (ix.primary || ix.uniq):
			if _, err := tx.Exec(ctx, fmt.Sprintf("alter index %s rename to %s", qualified(ControlSchema, ix.tmp), pg.QuoteIdent(ix.name))); err != nil {
				return err
			}
		case ix.primary:
			q := make([]string, len(ix.cols))
			for i, c := range ix.cols {
				q[i] = pg.QuoteIdent(c)
			}
			if _, err := tx.Exec(ctx, fmt.Sprintf("alter table %s add constraint %s primary key (%s)", tq, pg.QuoteIdent(ix.name), strings.Join(q, ", "))); err != nil {
				return err
			}
		default:
			m := indexDefRe.FindStringSubmatch(ix.def)
			if m == nil {
				return fmt.Errorf("index %s: cannot read its definition %q", ix.name, ix.def)
			}
			if _, err := tx.Exec(ctx, fmt.Sprintf("create %sindex %s on %s %s", strings.ToLower(m[1]), pg.QuoteIdent(ix.name), tq, m[2])); err != nil {
				return fmt.Errorf("index %s: %w", ix.name, err)
			}
		}
	}
	for _, s := range RLSStatements(table) {
		if _, err := tx.Exec(ctx, s); err != nil {
			return err
		}
	}
	return syncIndexNames(ctx, tx)
}
