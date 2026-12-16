package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// Web pages (contract 0158 §4): the posts of blog pages and the pictures of pages and posts, per org under row-level
// security, in every backup.

// WebPost is one post of a blog page.
type WebPost struct {
	ID          string     `json:"id"`
	Org         string     `json:"-"`
	Page        string     `json:"page"`
	Slug        string     `json:"slug"`
	Title       string     `json:"title"`
	Summary     string     `json:"summary"`
	Body        string     `json:"body"`
	Category    string     `json:"category"`
	Cover       string     `json:"cover"`
	Status      string     `json:"status"`
	PublishedAt *time.Time `json:"published_at"`
	CreatedBy   string     `json:"created_by"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedBy   string     `json:"updated_by"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// ErrWebSlugTaken: another post of the page holds the slug.
var ErrWebSlugTaken = errors.New("web: slug taken")

const wpCols = "id, org_id, page, slug, title, summary, body, category, cover, status, published_at, created_by, created_at, updated_by, updated_at"

func scanWebPost(r []any) WebPost {
	p := WebPost{ID: str(r[0]), Org: str(r[1]), Page: str(r[2]), Slug: str(r[3]), Title: str(r[4]), Summary: str(r[5]), Body: str(r[6]),
		Category: str(r[7]), Cover: str(r[8]), Status: str(r[9]), CreatedBy: str(r[11]), UpdatedBy: str(r[13])}
	if t, ok := r[10].(time.Time); ok {
		p.PublishedAt = &t
	}
	p.CreatedAt, _ = r[12].(time.Time)
	p.UpdatedAt, _ = r[14].(time.Time)
	return p
}

// NewWebID is prefix ("wp_", "wm_") and 32 random hex characters.
func NewWebID(prefix string) (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(b), nil
}

// WebPostFilter selects posts of one page: published ones only (newest first by published_at) or every one (newest
// first by updated_at), optionally of one category.
type WebPostFilter struct {
	Org, Page, Category string
	Published           bool
	Limit, Offset       int
}

// ListWebPosts returns the posts of f and how many match in all.
func ListWebPosts(ctx context.Context, q pg.Querier, f WebPostFilter) ([]WebPost, int64, error) {
	where := ` from rk_web_posts where org_id = $1 and page = $2`
	args := []any{f.Org, f.Page}
	if f.Published {
		where += ` and status = 'published'`
	}
	if f.Category != "" {
		args = append(args, f.Category)
		where += ` and category = $3`
	}
	order := ` order by updated_at desc, id`
	if f.Published {
		order = ` order by published_at desc, id`
	}
	res, err := q.Query(ctx, `select count(*)`+where, args...)
	if err != nil {
		return nil, 0, err
	}
	total := toInt(res.Rows[0][0])
	if f.Limit <= 0 {
		f.Limit = 50
	}
	res, err = q.Query(ctx, `select `+wpCols+where+order+` limit `+itoa(f.Limit)+` offset `+itoa(max(f.Offset, 0)), args...)
	if err != nil {
		return nil, 0, err
	}
	out := make([]WebPost, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, scanWebPost(r))
	}
	return out, total, nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// GetWebPost returns the post id of org, or ErrNotFound.
func GetWebPost(ctx context.Context, q pg.Querier, org, id string) (WebPost, error) {
	res, err := q.Query(ctx, `select `+wpCols+` from rk_web_posts where org_id = $1 and id = $2`, org, id)
	if err != nil {
		return WebPost{}, err
	}
	if len(res.Rows) == 0 {
		return WebPost{}, ErrNotFound
	}
	return scanWebPost(res.Rows[0]), nil
}

// GetWebPostBySlug returns the post of a page by its slug, or ErrNotFound.
func GetWebPostBySlug(ctx context.Context, q pg.Querier, org, page, slug string) (WebPost, error) {
	res, err := q.Query(ctx, `select `+wpCols+` from rk_web_posts where org_id = $1 and page = $2 and slug = $3`, org, page, slug)
	if err != nil {
		return WebPost{}, err
	}
	if len(res.Rows) == 0 {
		return WebPost{}, ErrNotFound
	}
	return scanWebPost(res.Rows[0]), nil
}

// CountWebPosts counts every post of a page.
func CountWebPosts(ctx context.Context, q pg.Querier, org, page string) (int64, error) {
	res, err := q.Query(ctx, `select count(*) from rk_web_posts where org_id = $1 and page = $2`, org, page)
	if err != nil {
		return 0, err
	}
	return toInt(res.Rows[0][0]), nil
}

// SaveWebPost inserts p (insert true) or writes every editable column of the row p.ID. A slug another post of the page
// holds is ErrWebSlugTaken.
func SaveWebPost(ctx context.Context, q pg.Querier, p WebPost, insert bool) error {
	var err error
	if insert {
		_, err = q.Exec(ctx, `insert into rk_web_posts (`+wpCols+`) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
			p.ID, p.Org, p.Page, p.Slug, p.Title, p.Summary, p.Body, p.Category, p.Cover, p.Status, timeArg(p.PublishedAt), p.CreatedBy, p.CreatedAt, p.UpdatedBy, p.UpdatedAt)
	} else {
		var res *pg.Result
		res, err = q.Exec(ctx, `update rk_web_posts set slug = $3, title = $4, summary = $5, body = $6, category = $7, cover = $8, status = $9,
			published_at = $10, updated_by = $11, updated_at = $12 where org_id = $1 and id = $2 returning id`,
			p.Org, p.ID, p.Slug, p.Title, p.Summary, p.Body, p.Category, p.Cover, p.Status, timeArg(p.PublishedAt), p.UpdatedBy, p.UpdatedAt)
		if err == nil && len(res.Rows) == 0 {
			return ErrNotFound
		}
	}
	if pg.IsCode(err, "23505") {
		return ErrWebSlugTaken
	}
	return err
}

// DeleteWebPost removes a post; ErrNotFound when there is none.
func DeleteWebPost(ctx context.Context, q pg.Querier, org, id string) error {
	res, err := q.Exec(ctx, `delete from rk_web_posts where org_id = $1 and id = $2 returning id`, org, id)
	if err != nil {
		return err
	}
	if len(res.Rows) == 0 {
		return ErrNotFound
	}
	return nil
}

// WebSitemapPost is one published post for the sitemap.
type WebSitemapPost struct {
	Page, Slug string
	Updated    time.Time
}

// WebSitemapPosts returns the newest published posts of the given pages, at most limit.
func WebSitemapPosts(ctx context.Context, q pg.Querier, org string, pages []string, limit int) ([]WebSitemapPost, error) {
	if len(pages) == 0 {
		return nil, nil
	}
	res, err := q.Query(ctx, `select page, slug, updated_at from rk_web_posts where org_id = $1 and status = 'published' and page = any($2)
		order by published_at desc, id limit `+itoa(limit), org, pages)
	if err != nil {
		return nil, err
	}
	out := make([]WebSitemapPost, 0, len(res.Rows))
	for _, r := range res.Rows {
		t, _ := r[2].(time.Time)
		out = append(out, WebSitemapPost{Page: str(r[0]), Slug: str(r[1]), Updated: t})
	}
	return out, nil
}

// WebMedia is one picture; Data is filled by GetWebMedia only.
type WebMedia struct {
	ID          string    `json:"id"`
	Org         string    `json:"-"`
	ContentType string    `json:"content_type"`
	Size        int64     `json:"size"`
	Width       int64     `json:"width"`
	Height      int64     `json:"height"`
	CreatedBy   string    `json:"created_by"`
	CreatedAt   time.Time `json:"created_at"`
	Data        []byte    `json:"-"`
}

const wmCols = "id, org_id, content_type, size, width, height, created_by, created_at"

func scanWebMedia(r []any) WebMedia {
	m := WebMedia{ID: str(r[0]), Org: str(r[1]), ContentType: str(r[2]), Size: toInt(r[3]), Width: toInt(r[4]), Height: toInt(r[5]), CreatedBy: str(r[6])}
	m.CreatedAt, _ = r[7].(time.Time)
	return m
}

// InsertWebMedia stores a picture.
func InsertWebMedia(ctx context.Context, q pg.Querier, m WebMedia) error {
	_, err := q.Exec(ctx, `insert into rk_web_media (`+wmCols+`, data) values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		m.ID, m.Org, m.ContentType, m.Size, m.Width, m.Height, m.CreatedBy, m.CreatedAt, m.Data)
	return err
}

// GetWebMedia returns a picture with its bytes, or ErrNotFound.
func GetWebMedia(ctx context.Context, q pg.Querier, org, id string) (WebMedia, error) {
	res, err := q.Query(ctx, `select `+wmCols+`, data from rk_web_media where org_id = $1 and id = $2`, org, id)
	if err != nil {
		return WebMedia{}, err
	}
	if len(res.Rows) == 0 {
		return WebMedia{}, ErrNotFound
	}
	m := scanWebMedia(res.Rows[0])
	m.Data, _ = res.Rows[0][8].([]byte)
	return m, nil
}

// ListWebMedia returns the org's pictures, newest first, without their bytes.
func ListWebMedia(ctx context.Context, q pg.Querier, org string, limit int) ([]WebMedia, error) {
	res, err := q.Query(ctx, `select `+wmCols+` from rk_web_media where org_id = $1 order by created_at desc, id limit `+itoa(limit), org)
	if err != nil {
		return nil, err
	}
	out := make([]WebMedia, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, scanWebMedia(r))
	}
	return out, nil
}

// WebMediaSizes returns the width and height of the org's pictures among ids, by id (an id the org has not is absent).
func WebMediaSizes(ctx context.Context, q pg.Querier, org string, ids []string) (map[string][2]int64, error) {
	out := map[string][2]int64{}
	if len(ids) == 0 {
		return out, nil
	}
	res, err := q.Query(ctx, `select id, width, height from rk_web_media where org_id = $1 and id = any($2)`, org, ids)
	if err != nil {
		return nil, err
	}
	for _, r := range res.Rows {
		out[str(r[0])] = [2]int64{toInt(r[1]), toInt(r[2])}
	}
	return out, nil
}

// CountWebMedia counts the org's pictures.
func CountWebMedia(ctx context.Context, q pg.Querier, org string) (int64, error) {
	res, err := q.Query(ctx, `select count(*) from rk_web_media where org_id = $1`, org)
	if err != nil {
		return 0, err
	}
	return toInt(res.Rows[0][0]), nil
}

// DeleteWebMedia removes a picture; ErrNotFound when there is none.
func DeleteWebMedia(ctx context.Context, q pg.Querier, org, id string) error {
	res, err := q.Exec(ctx, `delete from rk_web_media where org_id = $1 and id = $2 returning id`, org, id)
	if err != nil {
		return err
	}
	if len(res.Rows) == 0 {
		return ErrNotFound
	}
	return nil
}
