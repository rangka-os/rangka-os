package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// InstallationID is this database's random id (rk_installation), made on first use. It never travels in an archive
// (backup leaves rk_installation out and restore never loads it), so a database restored from another's archive has
// its own (contract 0097 §6). An advisory lock makes two first uses at once agree on one id. The table comes with the
// kernel tables: a database no kernel of this version has migrated yet gives an error naming rangka migrate.
func InstallationID(ctx context.Context, db *pg.Pool) (string, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtext('rk_installation'))"); err != nil {
		return "", err
	}
	r, err := tx.Query(ctx, "select id from rk_installation order by created_at, id limit 1")
	if pg.IsCode(err, "42P01") {
		return "", fmt.Errorf("rk_installation does not exist: run rangka migrate (or start rangka serve once) with this version first")
	}
	if err != nil {
		return "", err
	}
	if len(r.Rows) > 0 {
		return r.Rows[0][0].(string), nil
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b)
	if _, err := tx.Exec(ctx, "insert into rk_installation (id) values ($1)", id); err != nil {
		return "", err
	}
	return id, tx.Commit(ctx)
}

// DatabaseName is current_database(), for messages and the S3 owner marker.
func DatabaseName(ctx context.Context, q pg.Querier) (string, error) {
	r, err := q.Query(ctx, "select current_database()")
	if err != nil {
		return "", err
	}
	return r.Rows[0][0].(string), nil
}
