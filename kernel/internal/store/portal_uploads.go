package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Files a visitor uploaded to an intake page and not yet sent with the form (contract 0129 §2). The blob is in the
// files capability under the org, like an attachment's; a submit turns the rows into rk_attachments of the created
// record, the minute chores drop the rows that expired.

// PortalUpload is one pending upload.
type PortalUpload struct {
	ID, Org, Link        string
	SHA256, Filename, CT string
	Size                 int64
	CreatedAt, ExpiresAt time.Time
}

const puCols = "id, org_id, link_id, sha256, filename, content_type, size, created_at, expires_at"

func scanPortalUpload(r []any) PortalUpload {
	c, _ := r[7].(time.Time)
	e, _ := r[8].(time.Time)
	return PortalUpload{ID: str(r[0]), Org: str(r[1]), Link: str(r[2]), SHA256: str(r[3]), Filename: str(r[4]), CT: str(r[5]),
		Size: toInt(r[6]), CreatedAt: c, ExpiresAt: e}
}

// NewPortalUploadID is "pu_" and 32 random hex characters: the id is the visitor's only claim on the file.
func NewPortalUploadID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "pu_" + hex.EncodeToString(b), nil
}

// InsertPortalUpload stores a pending upload; u.ID, CreatedAt and ExpiresAt are the caller's.
func InsertPortalUpload(ctx context.Context, q pg.Querier, u *PortalUpload) error {
	_, err := q.Exec(ctx, `insert into rk_portal_uploads (`+puCols+`) values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		u.ID, u.Org, u.Link, u.SHA256, u.Filename, u.CT, u.Size, u.CreatedAt, u.ExpiresAt)
	return err
}

// CountPortalUploadsSince counts the uploads made through an open link since a time, pending or already sent (the
// sent ones are rk_attachments rows made by the link's actor).
func CountPortalUploadsSince(ctx context.Context, q pg.Querier, org, link, actor string, since time.Time) (int64, error) {
	res, err := q.Query(ctx, `select (select count(*) from rk_portal_uploads where org_id = $1 and link_id = $2 and created_at >= $4)
		+ (select count(*) from rk_attachments where org_id = $1 and created_by like 'portal:%' and created_by = $3 and created_at >= $4)`, org, link, actor, since)
	if err != nil {
		return 0, err
	}
	return toInt(res.Rows[0][0]), nil
}

// PendingPortalUploads returns the uploads of ids that are pending on the link and not expired at now.
func PendingPortalUploads(ctx context.Context, q pg.Querier, org, link string, ids []string, now time.Time) ([]PortalUpload, error) {
	res, err := q.Query(ctx, `select `+puCols+` from rk_portal_uploads where org_id = $1 and link_id = $2 and id = any($3) and expires_at > $4`,
		org, link, ids, now)
	if err != nil {
		return nil, err
	}
	out := make([]PortalUpload, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, scanPortalUpload(r))
	}
	return out, nil
}

// ClaimPortalUploads moves the pending, unexpired uploads of ids on the link to attachments of model/record, in one
// transaction: each row is deleted and an rk_attachments row with the same blob is written (created_by actor, rid the
// record's uid or ""). It returns the attachments made; an id another submit claimed first, or one that expired, is
// left out.
func ClaimPortalUploads(ctx context.Context, db *pg.Pool, org, link string, ids []string, now time.Time, model, record, rid, actor string) ([]Attachment, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	res, err := tx.Query(ctx, `delete from rk_portal_uploads where org_id = $1 and link_id = $2 and id = any($3) and expires_at > $4
		returning `+puCols, org, link, ids, now)
	if err != nil {
		return nil, err
	}
	byID := map[string]PortalUpload{}
	for _, r := range res.Rows {
		u := scanPortalUpload(r)
		byID[u.ID] = u
	}
	var out []Attachment
	for _, id := range ids { // in the visitor's order
		u, ok := byID[id]
		if !ok {
			continue
		}
		a := Attachment{Org: org, Model: model, Record: record, Filename: u.Filename, ContentType: u.CT, Size: u.Size,
			SHA256: u.SHA256, CreatedBy: actor, RID: rid}
		if err := InsertAttachment(ctx, tx, &a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return out, nil
}

// ExpiredPortalUpload is a pending upload the sweep removed: the blob it held, for the caller to drop when no other
// row of the org holds it.
type ExpiredPortalUpload struct{ Org, SHA256 string }

// SweepPortalUploads deletes up to limit pending uploads that expired at now, for every org, and returns them.
func SweepPortalUploads(ctx context.Context, q pg.Querier, now time.Time, limit int) ([]ExpiredPortalUpload, error) {
	res, err := q.Query(ctx, `delete from rk_portal_uploads where id in (
		select id from rk_portal_uploads where expires_at <= $1 order by expires_at limit $2) returning org_id, sha256`, now, limit)
	if err != nil {
		return nil, err
	}
	out := make([]ExpiredPortalUpload, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, ExpiredPortalUpload{Org: str(r[0]), SHA256: str(r[1])})
	}
	return out, nil
}
