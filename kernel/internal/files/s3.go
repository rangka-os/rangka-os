package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/s3"
)

// Environment of the attachment store (contract 0097 §1).
const (
	EnvDriver      = "RANGKA_FILES_DRIVER"
	EnvFilesPrefix = "RANGKA_S3_FILES_PREFIX"
)

// S3 stores blobs in a bucket under <prefix><orgdir>/<sum[0:2]>/<sum>, the local layout (contract 0097 §3).
type S3 struct {
	c       *s3.Client
	prefix  string
	timeout time.Duration
	own     *ownState // SetOwner: writes and deletes wait for the prefix to be this database's
}

// NewS3 returns a store for the client's bucket; prefix is "" or ends with "/" (S3FromEnv: files/ by default).
func NewS3(c *s3.Client, prefix string) (*S3, error) {
	if prefix != "" && (!strings.HasSuffix(prefix, "/") || strings.HasPrefix(prefix, "/") || strings.Contains(prefix, "..")) {
		return nil, fmt.Errorf("files: %s %q must be empty or end with / (and not start with /)", EnvFilesPrefix, prefix)
	}
	return &S3{c: c, prefix: prefix, timeout: 10 * time.Minute, own: &ownState{}}, nil
}

// S3FromEnv opens the bucket the operator configured: RANGKA_S3_* and RANGKA_S3_FILES_PREFIX (default files/).
func S3FromEnv(getenv func(string) string, o s3.Options) (*S3, error) {
	cfg, err := s3.FromEnv(getenv)
	if err != nil {
		return nil, err
	}
	c, err := s3.New(cfg, o)
	if err != nil {
		return nil, err
	}
	prefix := "files/"
	if v := strings.TrimSpace(getenv(EnvFilesPrefix)); v != "" {
		prefix = v
	}
	return NewS3(c, prefix)
}

// String names the store without its credentials.
func (s *S3) String() string { return "files.S3(" + s.Root() + ")" }

// Client is the store's S3 client.
func (s *S3) Client() *s3.Client { return s.c }

// Check proves the endpoint, bucket and credentials by listing one key under the prefix.
func (s *S3) Check(ctx context.Context) error { return s.c.Check(ctx, s.prefix) }

func (s *S3) key(org, sum string) (string, error) {
	rel, err := BlobRel(org, sum)
	if err != nil {
		return "", err
	}
	return s.prefix + rel, nil
}

// Empty reports whether no object but the owner marker is under the prefix.
func (s *S3) Empty(ctx context.Context) (bool, error) {
	empty := true
	err := s.c.List(ctx, s.prefix, 2, func(o s3.Object) error {
		if o.Key != s.prefix+OwnerKey {
			empty = false
		}
		return nil
	})
	return empty, err
}

// Root implements Store.
func (s *S3) Root() string { return "s3://" + s.c.Bucket() + "/" + s.prefix }

// Driver implements Store.
func (s *S3) Driver() string { return "s3" }

// Put implements Store: the bytes are spooled to a temp file while hashed, then sent with their SHA-256 signed
// (contract 0097 §3). A blob already stored with the same size is not sent again.
func (s *S3) Put(org string, r io.Reader) (string, int64, error) {
	if _, err := orgDir(org); err != nil {
		return "", 0, err
	}
	f, err := os.CreateTemp("", "rangka-up-*")
	if err != nil {
		return "", 0, err
	}
	defer func() {
		f.Close()
		os.Remove(f.Name())
	}()
	h := sha256.New()
	size, err := io.Copy(io.MultiWriter(f, h), r)
	if err != nil {
		return "", 0, err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	key, err := s.key(org, sum)
	if err != nil {
		return "", 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	if err := s.ready(ctx); err != nil {
		return "", 0, err
	}
	if o, err := s.c.Head(ctx, key); err == nil && o.Size == size {
		return sum, size, nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", 0, err
	}
	// never shown inline by the bucket itself, should it ever be reachable (contract 0097 §3)
	err = s.c.Put(ctx, key, f, size, sum, s3.PutHeaders{ContentType: "application/octet-stream", ContentDisposition: "attachment"})
	if err != nil {
		return "", 0, err
	}
	return sum, size, nil
}

// Stat implements Store.
func (s *S3) Stat(org, sum string) (int64, error) {
	key, err := s.key(org, sum)
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	o, err := s.c.Head(ctx, key)
	if err != nil {
		return 0, err
	}
	return o.Size, nil
}

// Open implements Store (OpenContext without a request).
func (s *S3) Open(org, sum string) (io.ReadSeekCloser, error) {
	return s.OpenContext(context.Background(), org, sum)
}

// OpenContext opens a blob for a reader whose work ends with ctx (a download ends with its request). The size comes
// from a HEAD, the bytes from ranged GETs as they are read, so a Seek (an HTTP Range request served with
// http.ServeContent) never downloads what it skips. A body that sends nothing for IdleTimeout is aborted, and a
// read of the whole blob from its start is hashed: bytes that do not hash to the blob's name end in an error
// instead of a clean EOF.
func (s *S3) OpenContext(ctx context.Context, org, sum string) (io.ReadSeekCloser, error) {
	key, err := s.key(org, sum)
	if err != nil {
		return nil, err
	}
	hctx, cancel := context.WithTimeout(ctx, time.Minute)
	o, err := s.c.Head(hctx, key)
	cancel()
	if err != nil {
		return nil, err
	}
	return &object{ctx: ctx, c: s.c, key: key, sum: sum, size: o.Size, idle: s.idle(), h: sha256.New(), hashing: true}, nil
}

// IdleTimeout is how long a blob's body may send nothing before the read is aborted.
var IdleTimeout = time.Minute

func (s *S3) idle() time.Duration { return IdleTimeout }

// Delete implements Store.
func (s *S3) Delete(org, sum string) error {
	key, err := s.key(org, sum)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := s.ready(ctx); err != nil {
		return err
	}
	return s.c.Delete(ctx, key)
}

// object reads an S3 object from its current offset.
type object struct {
	ctx       context.Context
	c         *s3.Client
	key, sum  string
	size, off int64
	idle      time.Duration
	body      io.ReadCloser
	cancel    context.CancelFunc
	timer     *time.Timer
	h         hash.Hash
	hashing   bool // every byte so far was read in order from 0
	read      bool // a byte was read
}

func (o *object) Read(p []byte) (int, error) {
	if o.off >= o.size {
		return 0, io.EOF
	}
	if o.body == nil {
		if o.off != 0 {
			o.hashing = false
		}
		gctx, cancel := context.WithCancel(o.ctx)
		b, err := o.c.Get(gctx, o.key, o.off)
		if err != nil {
			cancel()
			return 0, err
		}
		o.body, o.cancel = b, cancel
		o.timer = time.AfterFunc(o.idle, cancel)
	}
	if rest := o.size - o.off; int64(len(p)) > rest {
		p = p[:rest]
	}
	o.timer.Reset(o.idle)
	o.read = true
	n, err := o.body.Read(p)
	o.timer.Stop()
	if o.hashing {
		o.h.Write(p[:n])
	}
	o.off += int64(n)
	if err == io.EOF && o.off < o.size {
		err = fmt.Errorf("files: %s ended at %d of %d bytes: %w", o.key, o.off, o.size, io.ErrUnexpectedEOF)
	}
	if err != nil && err != io.EOF && o.ctx.Err() == nil && errors.Is(err, context.Canceled) {
		err = fmt.Errorf("files: %s sent nothing for %s: %w", o.key, o.idle, err)
	}
	if o.off == o.size && o.hashing && (err == nil || err == io.EOF) {
		o.hashing = false
		if got := hex.EncodeToString(o.h.Sum(nil)); got != o.sum {
			// hold the last bytes back: the response stays short of its Content-Length, so an HTTP client sees
			// an unexpected EOF, never a clean 200 with damaged bytes (review 18.14a N5)
			o.off -= int64(n)
			return 0, fmt.Errorf("files: %s hashes to %s, not to its name: the stored blob is damaged", o.key, got)
		}
	}
	return n, err
}

func (o *object) Seek(offset int64, whence int) (int64, error) {
	var to int64
	switch whence {
	case io.SeekStart:
		to = offset
	case io.SeekCurrent:
		to = o.off + offset
	case io.SeekEnd:
		to = o.size + offset
	default:
		return 0, errors.New("files: bad whence")
	}
	if to < 0 {
		return 0, errors.New("files: negative position")
	}
	switch {
	case to == 0: // back to the start (http.ServeContent sniffs, then seeks back): hash afresh
		o.h.Reset()
		o.hashing = true
	case to != o.off && o.read:
		o.hashing = false // a range: the bytes no longer run in order from 0
	}
	if to != o.off && o.body != nil {
		o.closeBody()
	}
	o.off = to
	return to, nil
}

func (o *object) closeBody() error {
	err := o.body.Close()
	o.cancel()
	o.timer.Stop()
	o.body = nil
	return err
}

func (o *object) Close() error {
	if o.body != nil {
		return o.closeBody()
	}
	return nil
}
