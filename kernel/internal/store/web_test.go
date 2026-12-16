package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

// Posts and pictures of web pages (contract 0158 §4) are per org under row-level security: another org's rows can be
// neither read nor written, a slug is unique per (org, page).
func TestWebPostsAndMediaRLS(t *testing.T) {
	dbURL := testdb.New(t)
	ctx := context.Background()
	admin, err := pg.NewPool(ctx, dbURL, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	reg, rep := meta.ValidateOpts(meta.Options{AppsDir: testdb.Catalogue("apps"), SiteDir: testdb.Catalogue("sites/kopi-senja")}, nil, schema.Embedded())
	if rep.Errors() > 0 {
		t.Fatalf("metadata errors: %v", rep.All())
	}
	if _, err := Migrate(ctx, admin, reg, false, "test"); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 4)
	rand.Read(b)
	role, pass := "rk_web_"+hex.EncodeToString(b), "pw"+hex.EncodeToString(b)
	if _, err := admin.Exec(ctx, "create role "+role+" login password '"+pass+"'"); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"grant usage on schema public to " + role, "grant all on all tables in schema public to " + role} {
		if _, err := admin.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	u, _ := url.Parse(dbURL)
	u.User = url.UserPassword(role, pass)
	plain, err := pg.NewPool(ctx, u.String(), 1)
	if err != nil {
		admin.Exec(ctx, "drop role "+role)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		plain.Close()
		admin.Exec(context.Background(), "drop owned by "+role)
		admin.Exec(context.Background(), "drop role if exists "+role)
	})

	now := time.Now().UTC().Truncate(time.Second)
	for _, org := range []string{"a", "b"} {
		p := WebPost{ID: "wp_" + org, Org: org, Page: "kabar", Slug: "halo", Title: "Halo " + org, Status: "published", PublishedAt: &now,
			CreatedBy: "x", CreatedAt: now, UpdatedBy: "x", UpdatedAt: now}
		if err := SaveWebPost(pg.WithOrg(ctx, org), plain, p, true); err != nil {
			t.Fatalf("insert %s: %v", org, err)
		}
		if err := InsertWebMedia(pg.WithOrg(ctx, org), plain, WebMedia{ID: "wm_" + org, Org: org, ContentType: "image/png", Size: 3, Width: 1, Height: 1,
			CreatedBy: "x", CreatedAt: now, Data: []byte{1, 2, 3}}); err != nil {
			t.Fatalf("media %s: %v", org, err)
		}
	}
	a := pg.WithOrg(ctx, "a")
	if _, err := GetWebPost(a, plain, "b", "wp_b"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("org a reads org b's post: %v", err)
	}
	if _, err := GetWebPostBySlug(a, plain, "b", "kabar", "halo"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("org a reads org b's post by slug: %v", err)
	}
	if list, n, err := ListWebPosts(a, plain, WebPostFilter{Org: "b", Page: "kabar", Published: true}); err != nil || n != 0 || len(list) != 0 {
		t.Fatalf("org a lists org b's posts: %v %v %v", list, n, err)
	}
	if _, err := GetWebMedia(a, plain, "b", "wm_b"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("org a reads org b's picture: %v", err)
	}
	if err := DeleteWebMedia(a, plain, "b", "wm_b"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("org a deletes org b's picture: %v", err)
	}
	if err := DeleteWebPost(a, plain, "b", "wp_b"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("org a deletes org b's post: %v", err)
	}
	if err := SaveWebPost(a, plain, WebPost{ID: "wp_x", Org: "b", Page: "kabar", Slug: "x", Title: "x", Status: "draft", CreatedAt: now, UpdatedAt: now}, true); err == nil {
		t.Fatal("org a wrote a post of org b")
	}
	// one slug per (org, page): the same slug in another org or on another page is fine
	dup := WebPost{ID: "wp_a2", Org: "a", Page: "kabar", Slug: "halo", Title: "Lagi", Status: "draft", CreatedAt: now, UpdatedAt: now}
	if err := SaveWebPost(a, plain, dup, true); !errors.Is(err, ErrWebSlugTaken) {
		t.Fatalf("duplicate slug = %v", err)
	}
	dup.Page = "berita"
	if err := SaveWebPost(a, plain, dup, true); err != nil {
		t.Fatal(err)
	}
	m, err := GetWebMedia(a, plain, "a", "wm_a")
	if err != nil || string(m.Data) != "\x01\x02\x03" || m.Width != 1 {
		t.Fatalf("own picture = %v %v", m, err)
	}
	if sizes, err := WebMediaSizes(a, plain, "a", []string{"wm_a", "wm_b"}); err != nil || len(sizes) != 1 {
		t.Fatalf("sizes = %v %v", sizes, err)
	}
	if posts, err := WebSitemapPosts(a, plain, "a", []string{"kabar", "berita"}, 10); err != nil || len(posts) != 1 || posts[0].Slug != "halo" {
		t.Fatalf("sitemap posts = %v %v", posts, err)
	}
	for _, tbl := range []string{"rk_web_posts", "rk_web_media"} {
		res, err := admin.Query(ctx, "select relrowsecurity and relforcerowsecurity from pg_class where relname = $1", tbl)
		if err != nil || len(res.Rows) != 1 || res.Rows[0][0] != true {
			t.Fatalf("%s row-level security: %v %v", tbl, res, err)
		}
	}
}
