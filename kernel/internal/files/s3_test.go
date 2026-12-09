package files_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/files"
	"github.com/rangka-os/rangka-os/kernel/internal/s3"
	"github.com/rangka-os/rangka-os/kernel/internal/s3/s3test"
)

func newS3(t *testing.T, srv *s3test.Server) *files.S3 {
	t.Helper()
	env := map[string]string{
		"RANGKA_S3_ENDPOINT": srv.Endpoint(), "RANGKA_S3_ALLOW_HTTP": "true", "RANGKA_S3_BUCKET": "rangka",
		"RANGKA_S3_ACCESS_KEY_ID": srv.AccessKey, "RANGKA_S3_SECRET_ACCESS_KEY": srv.SecretKey, "RANGKA_S3_SSE": "AES256",
	}
	s, err := files.S3FromEnv(func(k string) string { return env[k] }, s3.Options{Dial: srv.Dial})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}

func sumOf(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func TestS3PutOpenSeekDelete(t *testing.T) {
	srv := s3test.New(t, "rangka")
	s := newS3(t, srv)
	if s.Driver() != "s3" || s.Root() != "s3://rangka/files/" {
		t.Fatalf("%s %s", s.Driver(), s.Root())
	}
	data := []byte("<html><script>alert(1)</script></html>")
	sum, size, err := s.Put("Kopi Senja!", bytes.NewReader(data))
	if err != nil || sum != sumOf(data) || size != int64(len(data)) {
		t.Fatalf("put: %s %d %v", sum, size, err)
	}
	rel, _ := files.BlobRel("Kopi Senja!", sum)
	if !strings.HasPrefix(rel, "_") {
		t.Fatalf("rel %s", rel)
	}
	o, ok := srv.Object("rangka", "files/"+rel)
	if !ok || !bytes.Equal(o.Data, data) {
		t.Fatalf("stored under %v", srv.Keys("rangka"))
	}
	// the bucket itself would never render it, and it is encrypted at rest
	if o.Header.Get("Content-Type") != "application/octet-stream" || o.Header.Get("Content-Disposition") != "attachment" || o.Header.Get("X-Amz-Server-Side-Encryption") != "AES256" {
		t.Fatalf("object headers %v", o.Header)
	}
	srv.Log()
	// the same bytes again: no second upload
	if sum2, _, err := s.Put("Kopi Senja!", bytes.NewReader(data)); err != nil || sum2 != sum {
		t.Fatal(err)
	}
	for _, r := range srv.Log() {
		if r.Method == http.MethodPut {
			t.Fatal("uploaded the same blob twice")
		}
	}
	if n, err := s.Stat("Kopi Senja!", sum); err != nil || n != int64(len(data)) {
		t.Fatalf("stat %d %v", n, err)
	}
	f, err := s.Open("Kopi Senja!", sum)
	if err != nil {
		t.Fatal(err)
	}
	if end, _ := f.Seek(0, io.SeekEnd); end != int64(len(data)) {
		t.Fatalf("end %d", end)
	}
	f.Seek(7, io.SeekStart)
	part := make([]byte, 6)
	if _, err := io.ReadFull(f, part); err != nil || string(part) != "script" {
		t.Fatalf("ranged read %q %v", part, err)
	}
	f.Seek(0, io.SeekStart)
	all, err := io.ReadAll(f)
	if err != nil || !bytes.Equal(all, data) {
		t.Fatalf("read all %q %v", all, err)
	}
	f.Close()
	// another org never sees it
	if _, err := s.Open("other", sum); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("other org: %v", err)
	}
	if err := s.Delete("Kopi Senja!", sum); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open("Kopi Senja!", sum); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("after delete: %v", err)
	}
	if err := s.Delete("Kopi Senja!", sum); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Put("", bytes.NewReader(data)); err == nil {
		t.Fatal("empty org accepted")
	}
	if _, err := s.Open("kopi-senja", "../../etc"); err == nil {
		t.Fatal("bad sum accepted")
	}
}

func TestS3BadCredentialsAndPrefix(t *testing.T) {
	srv := s3test.New(t, "rangka")
	env := map[string]string{
		"RANGKA_S3_ENDPOINT": srv.Endpoint(), "RANGKA_S3_ALLOW_HTTP": "true", "RANGKA_S3_BUCKET": "rangka",
		"RANGKA_S3_ACCESS_KEY_ID": srv.AccessKey, "RANGKA_S3_SECRET_ACCESS_KEY": "not-the-secret",
	}
	s, err := files.S3FromEnv(func(k string) string { return env[k] }, s3.Options{Dial: srv.Dial})
	if err != nil {
		t.Fatal(err)
	}
	err = s.Check(context.Background())
	var se *s3.Error
	if !errors.As(err, &se) || !se.Auth() || strings.Contains(err.Error(), "not-the-secret") {
		t.Fatalf("check: %v", err)
	}
	if _, _, err := s.Put("kopi-senja", strings.NewReader("x")); err == nil {
		t.Fatal("put with a bad key pair succeeded")
	}
	env["RANGKA_S3_FILES_PREFIX"] = "/abs/"
	if _, err := files.S3FromEnv(func(k string) string { return env[k] }, s3.Options{Dial: srv.Dial}); err == nil {
		t.Fatal("bad prefix accepted")
	}
}

func TestMigrateLocalS3AndBack(t *testing.T) {
	srv := s3test.New(t, "rangka")
	remote := newS3(t, srv)
	local, err := files.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var blobs []files.Blob
	for i, org := range []string{"kopi-senja", "kopi-senja", "toko-b", "toko-b", "toko-b"} {
		data := make([]byte, 1000+i*500)
		rand.Read(data)
		sum, _, err := local.Put(org, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		blobs = append(blobs, files.Blob{Org: org, Sum: sum})
	}
	ctx := context.Background()
	// a run cut off after two blobs
	cut, cancel := context.WithCancel(ctx)
	n := 0
	rep, err := files.Migrate(cut, blobs, local, remote, files.MigrateOptions{Progress: func(files.Blob, string) {
		if n++; n == 2 {
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) || rep.Copied != 2 {
		t.Fatalf("cut run: %+v %v", rep, err)
	}
	// resumed: the two copied ones are skipped
	srv.Log()
	rep, err = files.Migrate(ctx, blobs, local, remote, files.MigrateOptions{})
	if err != nil || rep.Copied != 3 || rep.Skipped != 2 || len(rep.Failed) != 0 {
		t.Fatalf("resume: %+v %v", rep, err)
	}
	puts := 0
	for _, r := range srv.Log() {
		if r.Method == http.MethodPut {
			puts++
		}
	}
	if puts != 3 {
		t.Fatalf("%d uploads on resume", puts)
	}
	// idempotent, and --verify reads every target copy back
	if rep, err = files.Migrate(ctx, blobs, local, remote, files.MigrateOptions{Verify: true}); err != nil || rep.Skipped != 5 || rep.Copied != 0 {
		t.Fatalf("again: %+v %v", rep, err)
	}
	// a damaged target copy with the right size is replaced under --verify
	rel, _ := files.BlobRel(blobs[0].Org, blobs[0].Sum)
	o, _ := srv.Object("rangka", "files/"+rel)
	o.Data[0] ^= 0xff
	srv.SetObject("rangka", "files/"+rel, o.Data)
	if rep, err = files.Migrate(ctx, blobs, local, remote, files.MigrateOptions{Verify: true}); err != nil || rep.Copied != 1 {
		t.Fatalf("repair: %+v %v", rep, err)
	}
	if got, _ := srv.Object("rangka", "files/"+rel); sumOf(got.Data) != blobs[0].Sum {
		t.Fatal("not repaired")
	}
	// a damaged source is reported, not copied under its name, and leaves no stray object
	p := filepath.Join(local.Root(), filepath.FromSlash(mustRel(t, blobs[4])))
	os.WriteFile(p, []byte("damaged"), 0o640)
	srv.SetObject("rangka", "files/"+mustRel(t, blobs[4]), []byte("x")) // wrong size at the target too
	keys := len(srv.Keys("rangka"))
	rep, err = files.Migrate(ctx, blobs, local, remote, files.MigrateOptions{})
	if err != nil || len(rep.Failed) != 1 || !strings.Contains(rep.Failed[0], "damaged") {
		t.Fatalf("damaged: %+v %v", rep, err)
	}
	if len(srv.Keys("rangka")) != keys-1 {
		t.Fatalf("keys %d -> %d", keys, len(srv.Keys("rangka")))
	}
	blobs = blobs[:4]
	// back to a fresh local dir, moving: the sources go once their copies check out
	back, _ := files.NewLocal(t.TempDir())
	rep, err = files.Migrate(ctx, blobs, remote, back, files.MigrateOptions{DeleteSource: true})
	if err != nil || rep.Copied != 4 || rep.Deleted != 4 || len(rep.Failed) != 0 {
		t.Fatalf("back: %+v %v", rep, err)
	}
	for _, b := range blobs {
		if err := hashMatches(back, b); err != nil {
			t.Fatal(err)
		}
		if _, err := remote.Stat(b.Org, b.Sum); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("source kept: %v", err)
		}
	}
	// run again after the move: everything is only at the target, so it is skipped
	if rep, err = files.Migrate(ctx, blobs, remote, back, files.MigrateOptions{DeleteSource: true}); err != nil || rep.Skipped != 4 || len(rep.Failed) != 0 {
		t.Fatalf("after move: %+v %v", rep, err)
	}
}

func mustRel(t *testing.T, b files.Blob) string {
	rel, err := files.BlobRel(b.Org, b.Sum)
	if err != nil {
		t.Fatal(err)
	}
	return rel
}

func hashMatches(s files.Store, b files.Blob) error {
	f, err := s.Open(b.Org, b.Sum)
	if err != nil {
		return err
	}
	defer f.Close()
	d, _ := io.ReadAll(f)
	if sumOf(d) != b.Sum {
		return errors.New("hash mismatch for " + b.Sum)
	}
	return nil
}

// a body that stalls is aborted after the idle timeout; a request context ends the read; damaged bytes read whole
// end in an error (review 18.14a L3, I1)
func TestS3ReadIdleContextAndHash(t *testing.T) {
	srv := s3test.New(t, "rangka")
	s := newS3(t, srv)
	data := bytes.Repeat([]byte("lampiran "), 1000)
	sum, _, err := s.Put("kopi-senja", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	rel, _ := files.BlobRel("kopi-senja", sum)
	// damaged in the bucket, same size
	bad := bytes.Clone(data)
	bad[len(bad)-1] = 'X'
	srv.SetObject("rangka", "files/"+rel, bad)
	f, _ := s.Open("kopi-senja", sum)
	if _, err := io.ReadAll(f); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Fatalf("damaged whole read: %v", err)
	}
	f.Close()
	// a range read is not hashed (it cannot be)
	f, _ = s.Open("kopi-senja", sum)
	f.Seek(10, io.SeekStart)
	if _, err := io.ReadAll(f); err != nil {
		t.Fatalf("range: %v", err)
	}
	f.Close()
	srv.SetObject("rangka", "files/"+rel, data)
	// a stalled body
	old := files.IdleTimeout
	files.IdleTimeout = 200 * time.Millisecond
	defer func() { files.IdleTimeout = old }()
	release := make(chan struct{})
	defer close(release)
	srv.Stall = func(r *http.Request) <-chan struct{} {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, sum) {
			return release
		}
		return nil
	}
	f, _ = s.Open("kopi-senja", sum)
	start := time.Now()
	_, err = io.ReadAll(f)
	if err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("stalled: %v after %v", err, time.Since(start))
	}
	f.Close()
	// the request's context ends the read
	files.IdleTimeout = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	f, err = s.OpenContext(ctx, "kopi-senja", sum)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(100*time.Millisecond, cancel)
	start = time.Now()
	if _, err := io.ReadAll(f); err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("cancelled: %v after %v", err, time.Since(start))
	}
	f.Close()
}

// the store prints no credential in any verb or shape (review 18.14a N2)
func TestS3StorePrintsNoSecret(t *testing.T) {
	srv := s3test.New(t, "rangka")
	st := newS3(t, srv)
	var store files.Store = st
	type holder struct{ s files.Store }
	deref := *st
	for i, v := range []any{st, deref, store, holder{store}, &holder{store}, struct{ S files.Store }{store}} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d", "%t", "%e", "%f", "%U"} {
			out := fmt.Sprintf(verb, v)
			if strings.Contains(out, srv.SecretKey) || strings.Contains(out, hex.EncodeToString([]byte(srv.SecretKey))) {
				t.Fatalf("shape %d %s: %s", i, verb, out)
			}
		}
	}
}

// a damaged blob downloaded whole never reaches the client as a clean response (review 18.14a N5)
func TestS3DamagedDownloadIsCutShort(t *testing.T) {
	srv := s3test.New(t, "rangka")
	st := newS3(t, srv)
	for _, size := range []int{20, 900000} {
		data := bytes.Repeat([]byte("x"), size)
		sum, _, err := st.Put("kopi-senja", bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := files.BlobRel("kopi-senja", sum)
		bad := bytes.Clone(data)
		bad[len(bad)-1] = 'y'
		srv.SetObject("rangka", "files/"+rel, bad)
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			f, err := files.OpenFor(r.Context(), st, "kopi-senja", sum)
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			defer f.Close()
			http.ServeContent(w, r, "", time.Time{}, f)
		}))
		res, err := http.Get(ts.URL)
		if err != nil {
			t.Fatal(err)
		}
		_, rerr := io.ReadAll(res.Body)
		res.Body.Close()
		ts.Close()
		if rerr == nil {
			t.Fatalf("%d bytes: the client got a clean response", size)
		}
	}
}
