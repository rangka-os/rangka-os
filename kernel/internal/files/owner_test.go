package files_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/files"
	"github.com/rangka-os/rangka-os/kernel/internal/s3/s3test"
)

func marker(t *testing.T, srv *s3test.Server) files.Marker {
	t.Helper()
	o, ok := srv.Object("rangka", "files/"+files.OwnerKey)
	if !ok {
		t.Fatal("no owner marker")
	}
	var m files.Marker
	if err := json.Unmarshal(o.Data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// the prefix's owner marker (review 18.14a N1): claimed on first use, refused for another database, adopted only
// when asked, and an unmarked prefix that already holds blobs (an install from before markers) is claimed
func TestS3OwnerMarker(t *testing.T) {
	ctx := context.Background()
	srv := s3test.New(t, "rangka")
	prod := newS3(t, srv)
	// upgrade path: blobs, no marker
	sum, _, err := prod.Put("kopi-senja", strings.NewReader("lama"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := srv.Object("rangka", "files/"+files.OwnerKey); ok {
		t.Fatal("a store without an owner wrote a marker")
	}
	if empty, err := prod.Empty(ctx); err != nil || empty {
		t.Fatalf("empty = %v, %v", empty, err)
	}
	prod.SetOwner(files.Owner{ID: "prod-id", Database: "prod", Override: "RANGKA_S3_ADOPT=1"})
	srv.Log()
	if err := prod.Delete("kopi-senja", strings.Repeat("0", 64)); err != nil { // the first delete claims
		t.Fatal(err)
	}
	if m := marker(t, srv); m.Installation != "prod-id" || m.Database != "prod" || m.ClaimedAt.IsZero() {
		t.Fatalf("marker %+v", m)
	}
	var conditional bool
	for _, r := range srv.Log() {
		if r.Method == http.MethodPut && r.Header.Get("If-None-Match") == "*" {
			conditional = true
		}
	}
	if !conditional {
		t.Fatal("the claim was not a conditional write")
	}
	if err := prod.Claim(ctx); err != nil {
		t.Fatal(err)
	}
	// a copy on the same prefix: refused, nothing deleted
	cp := newS3(t, srv)
	cp.SetOwner(files.Owner{ID: "copy-id", Database: "copy", Override: "--adopt-bucket"})
	err = cp.Claim(ctx)
	if !errors.Is(err, files.ErrForeignPrefix) || !strings.Contains(err.Error(), "prod-id") || !strings.Contains(err.Error(), "--adopt-bucket") || !strings.Contains(err.Error(), "RANGKA_S3_FILES_PREFIX") {
		t.Fatalf("copy claim: %v", err)
	}
	if err := cp.Delete("kopi-senja", sum); !errors.Is(err, files.ErrForeignPrefix) {
		t.Fatalf("copy delete: %v", err)
	}
	if _, _, err := cp.Put("kopi-senja", strings.NewReader("baru")); !errors.Is(err, files.ErrForeignPrefix) {
		t.Fatalf("copy put: %v", err)
	}
	if _, err := prod.Stat("kopi-senja", sum); err != nil {
		t.Fatalf("production's blob is gone: %v", err)
	}
	// a marker-only prefix counts as empty
	other := newS3(t, srv)
	if empty, _ := other.Empty(ctx); empty {
		t.Fatal("non-empty prefix reads empty")
	}
	// adopt rewrites it
	cp.SetOwner(files.Owner{ID: "copy-id", Database: "copy", Adopt: true})
	if err := cp.Claim(ctx); err != nil {
		t.Fatal(err)
	}
	if m := marker(t, srv); m.Installation != "copy-id" {
		t.Fatalf("adopted marker %+v", m)
	}
	// production now sees the prefix as another's
	prod.SetOwner(files.Owner{ID: "prod-id"})
	if err := prod.Claim(ctx); !errors.Is(err, files.ErrForeignPrefix) {
		t.Fatalf("after adopt: %v", err)
	}
	// an unreadable marker is refused, and adopted only when asked
	srv.SetObject("rangka", "files/"+files.OwnerKey, []byte("not json"))
	if err := prod.Claim(ctx); !errors.Is(err, files.ErrForeignPrefix) || !strings.Contains(err.Error(), "cannot read") {
		t.Fatalf("unreadable: %v", err)
	}
	prod.SetOwner(files.Owner{ID: "prod-id", Adopt: true})
	if err := prod.Claim(ctx); err != nil || marker(t, srv).Installation != "prod-id" {
		t.Fatalf("adopt unreadable: %v", err)
	}
}

// two databases claiming a new prefix at once: exactly one wins
func TestS3OwnerClaimRace(t *testing.T) {
	ctx := context.Background()
	srv := s3test.New(t, "rangka")
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		st := newS3(t, srv)
		st.SetOwner(files.Owner{ID: string(rune('a' + i))})
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = st.Claim(ctx)
		}()
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, files.ErrForeignPrefix):
			t.Fatal(err)
		}
	}
	if won != 1 {
		t.Fatalf("%d claims won: %v", won, errs)
	}
	if m := marker(t, srv); m.Installation[0] < 'a' || m.Installation[0] > 'h' {
		t.Fatalf("marker %+v", m)
	}
}

// a store without conditional writes (501) is claimed with a plain write
func TestS3OwnerWithoutConditionalWrites(t *testing.T) {
	srv := s3test.New(t, "rangka")
	srv.NoConditional = true
	st := newS3(t, srv)
	st.SetOwner(files.Owner{ID: "x"})
	if _, _, err := st.Put("kopi-senja", bytes.NewReader([]byte("a"))); err != nil {
		t.Fatal(err)
	}
	if marker(t, srv).Installation != "x" {
		t.Fatal("no marker")
	}
}
