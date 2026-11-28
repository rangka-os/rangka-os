package s3_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/s3"
	"github.com/rangka-os/rangka-os/kernel/internal/s3/s3test"
)

func client(t *testing.T, srv *s3test.Server, addressing string, mod ...func(*s3.Config)) *s3.Client {
	t.Helper()
	cfg := s3.Config{Endpoint: srv.Endpoint(), Region: srv.Region, Bucket: "rangka", AccessKey: srv.AccessKey,
		SecretKey: s3.NewSecret(srv.SecretKey), Addressing: addressing, AllowHTTP: true}
	for _, m := range mod {
		m(&cfg)
	}
	c, err := s3.New(cfg, s3.Options{Dial: srv.Dial})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func hexsum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestPutGetHeadDeleteList(t *testing.T) {
	for _, addressing := range []string{"path", "virtual"} {
		t.Run(addressing, func(t *testing.T) {
			srv := s3test.New(t, "rangka")
			c := client(t, srv, addressing)
			ctx := context.Background()
			data := []byte("halo dunia, ini lampiran")
			key := "files/kopi-senja/ab/odd name+%.txt"
			if err := c.Put(ctx, key, bytes.NewReader(data), int64(len(data)), hexsum(data), s3.PutHeaders{ContentType: "application/octet-stream", ContentDisposition: "attachment"}); err != nil {
				t.Fatal(err)
			}
			log := srv.Log()
			if len(log) != 1 || log[0].Bucket != "rangka" || log[0].Key != key {
				t.Fatalf("addressing: %+v", log)
			}
			if want := strings.TrimPrefix(srv.Endpoint(), "http://"); addressing == "virtual" && log[0].Host != "rangka."+want || addressing == "path" && log[0].Host != want {
				t.Fatalf("%s: host %s", addressing, log[0].Host)
			}
			o, err := c.Head(ctx, key)
			if err != nil || o.Size != int64(len(data)) {
				t.Fatalf("head: %+v %v", o, err)
			}
			for _, off := range []int64{0, 5, int64(len(data))} {
				rc, err := c.Get(ctx, key, off)
				if err != nil {
					t.Fatal(err)
				}
				b, _ := io.ReadAll(rc)
				rc.Close()
				if !bytes.Equal(b, data[off:]) {
					t.Fatalf("get from %d: %q", off, b)
				}
			}
			var keys []string
			if err := c.List(ctx, "files/", 0, func(o s3.Object) error { keys = append(keys, o.Key); return nil }); err != nil {
				t.Fatal(err)
			}
			if len(keys) != 1 || keys[0] != key {
				t.Fatalf("list: %v", keys)
			}
			if err := c.Delete(ctx, key); err != nil {
				t.Fatal(err)
			}
			if err := c.Delete(ctx, key); err != nil {
				t.Fatalf("second delete: %v", err)
			}
			if _, err := c.Head(ctx, key); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("head after delete: %v", err)
			}
			if _, err := c.Get(ctx, key, 0); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("get after delete: %v", err)
			}
		})
	}
}

func TestListPages(t *testing.T) {
	srv := s3test.New(t, "rangka")
	for i := 0; i < 2500; i++ {
		srv.SetObject("rangka", fmt.Sprintf("p/%05d", i), []byte("x"))
	}
	srv.SetObject("rangka", "q/other", []byte("x"))
	c := client(t, srv, "path")
	n := 0
	if err := c.List(context.Background(), "p/", 0, func(o s3.Object) error {
		if o.Key != fmt.Sprintf("p/%05d", n) {
			return fmt.Errorf("key %d = %s", n, o.Key)
		}
		n++
		return nil
	}); err != nil || n != 2500 {
		t.Fatalf("%d %v", n, err)
	}
}

func TestPayloadHashIsChecked(t *testing.T) {
	srv := s3test.New(t, "rangka")
	c := client(t, srv, "path")
	data := []byte("the real bytes")
	err := c.Put(context.Background(), "k", bytes.NewReader(data), int64(len(data)), hexsum([]byte("other bytes")), s3.PutHeaders{})
	var se *s3.Error
	if !errors.As(err, &se) || se.Code != "XAmzContentSHA256Mismatch" {
		t.Fatalf("err = %v", err)
	}
	if len(srv.Keys("rangka")) != 0 {
		t.Fatal("stored anyway")
	}
}

func TestBadCredentials(t *testing.T) {
	srv := s3test.New(t, "rangka")
	ctx := context.Background()
	for name, mod := range map[string]func(*s3.Config){
		"secret":    func(c *s3.Config) { c.SecretKey = s3.NewSecret("wrong-secret-value") },
		"key id":    func(c *s3.Config) { c.AccessKey = "AKIAWRONG" },
		"region":    func(c *s3.Config) { c.Region = "ap-southeast-3" },
		"no bucket": func(c *s3.Config) { c.Bucket = "missing" },
	} {
		c := client(t, srv, "path", mod)
		err := c.Check(ctx, "files/")
		var se *s3.Error
		if !errors.As(err, &se) {
			t.Fatalf("%s: %v", name, err)
		}
		if name == "no bucket" {
			if se.Code != "NoSuchBucket" || errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s: %v", name, err)
			}
			continue
		}
		if !se.Auth() {
			t.Fatalf("%s: not an auth error: %v", name, err)
		}
		if strings.Contains(err.Error(), "wrong-secret-value") || strings.Contains(err.Error(), srv.SecretKey) {
			t.Fatalf("%s: the error carries a secret: %v", name, err)
		}
	}
}

func TestMultipart(t *testing.T) {
	srv := s3test.New(t, "rangka")
	c := client(t, srv, "virtual", func(c *s3.Config) { c.SSE = "aws:kms"; c.SSEKMSKeyID = "alias/rangka" })
	ctx := context.Background()
	for _, size := range []int{0, 100, s3.MinPartSize, 2 * s3.MinPartSize, 2*s3.MinPartSize + 12345} {
		data := make([]byte, size)
		rand.Read(data)
		key := fmt.Sprintf("backups/%d.tar.gz", size)
		n, err := c.Upload(ctx, key, bytes.NewReader(data), s3.MinPartSize, s3.PutHeaders{ContentType: "application/gzip"})
		if err != nil || n != int64(size) {
			t.Fatalf("%d: %d %v", size, n, err)
		}
		o, ok := srv.Object("rangka", key)
		if !ok || !bytes.Equal(o.Data, data) {
			t.Fatalf("%d: stored %d bytes", size, len(o.Data))
		}
		wantParts := 0
		if size >= s3.MinPartSize {
			wantParts = (size + s3.MinPartSize - 1) / s3.MinPartSize
		}
		if o.Parts != wantParts {
			t.Fatalf("%d: %d parts, want %d", size, o.Parts, wantParts)
		}
		if o.Header.Get("X-Amz-Server-Side-Encryption") != "aws:kms" || o.Header.Get("X-Amz-Server-Side-Encryption-Aws-Kms-Key-Id") != "alias/rangka" || o.Header.Get("Content-Type") != "application/gzip" {
			t.Fatalf("%d: headers %v", size, o.Header)
		}
	}
	if srv.Uploads() != 0 {
		t.Fatalf("%d uploads left open", srv.Uploads())
	}
}

type failingReader struct {
	r     io.Reader
	after int
}

func (f *failingReader) Read(p []byte) (int, error) {
	if f.after <= 0 {
		return 0, errors.New("the archive writer failed")
	}
	if len(p) > f.after {
		p = p[:f.after]
	}
	n, err := f.r.Read(p)
	f.after -= n
	return n, err
}

func TestMultipartAbortsOnReaderError(t *testing.T) {
	srv := s3test.New(t, "rangka")
	c := client(t, srv, "path")
	data := make([]byte, 3*s3.MinPartSize)
	_, err := c.Upload(context.Background(), "backups/x.tar.gz", &failingReader{r: bytes.NewReader(data), after: 2*s3.MinPartSize + 10}, s3.MinPartSize, s3.PutHeaders{})
	if err == nil || !strings.Contains(err.Error(), "archive writer failed") {
		t.Fatalf("err = %v", err)
	}
	if len(srv.Keys("rangka")) != 0 || srv.Uploads() != 0 {
		t.Fatalf("keys %v, open uploads %d", srv.Keys("rangka"), srv.Uploads())
	}
}

func TestRetriesServerErrors(t *testing.T) {
	srv := s3test.New(t, "rangka")
	fails := 2
	srv.Fail = func(r *http.Request) int {
		if fails > 0 {
			fails--
			return 503
		}
		return 0
	}
	c := client(t, srv, "path")
	data := []byte("retry me")
	if err := c.Put(context.Background(), "k", bytes.NewReader(data), int64(len(data)), hexsum(data), s3.PutHeaders{}); err != nil {
		t.Fatal(err)
	}
	if o, _ := srv.Object("rangka", "k"); !bytes.Equal(o.Data, data) {
		t.Fatalf("stored %q", o.Data)
	}
	srv.Fail = func(*http.Request) int { return 500 }
	if err := c.Put(context.Background(), "k2", bytes.NewReader(data), int64(len(data)), hexsum(data), s3.PutHeaders{}); err == nil {
		t.Fatal("no error after three 500s")
	}
}

func TestGuardRefusesOwnAddresses(t *testing.T) {
	srv := s3test.New(t, "rangka")
	_, port, _ := strings.Cut(srv.Addr(), ":")
	for name, g := range map[string]func() (*s3.Guard, error){
		"database":        func() (*s3.Guard, error) { return s3.NewGuard("postgres://u@"+srv.Addr()+"/db", "") },
		"database name":   func() (*s3.Guard, error) { return s3.NewGuard("postgres://u@localhost:"+port+"/db", "") },
		"database backup": func() (*s3.Guard, error) { return s3.NewGuard("host=10.9.9.9,127.0.0.1 port=1,"+port+" dbname=x", "") },
		"listen":          func() (*s3.Guard, error) { return s3.NewGuard("", srv.Addr()) },
		"listen any":      func() (*s3.Guard, error) { return s3.NewGuard("", ":"+port) },
		"listen v6 any":   func() (*s3.Guard, error) { return s3.NewGuard("", "[::]:"+port) },
	} {
		guard, err := g()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		cfg := s3.Config{Endpoint: srv.Endpoint(), Region: srv.Region, Bucket: "rangka", AccessKey: srv.AccessKey, SecretKey: s3.NewSecret(srv.SecretKey), AllowHTTP: true}
		c, err := s3.New(cfg, s3.Options{Dial: srv.Dial, Guard: guard})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Check(context.Background(), ""); !errors.Is(err, s3.ErrOwnAddress) {
			t.Fatalf("%s: err = %v", name, err)
		}
		if n := len(srv.Log()); n != 0 {
			t.Fatalf("%s: %d requests reached the store", name, n)
		}
	}
	// another port on the same host is fine
	guard, err := s3.NewGuard("postgres://u@127.0.0.1:1/db", ":2")
	if err != nil {
		t.Fatal(err)
	}
	cfg := s3.Config{Endpoint: srv.Endpoint(), Region: srv.Region, Bucket: "rangka", AccessKey: srv.AccessKey, SecretKey: s3.NewSecret(srv.SecretKey), AllowHTTP: true}
	c, _ := s3.New(cfg, s3.Options{Dial: srv.Dial, Guard: guard})
	if err := c.Check(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
}

func TestConfig(t *testing.T) {
	env := map[string]string{
		"RANGKA_S3_ENDPOINT": "https://minio.internal:9000", "RANGKA_S3_BUCKET": "rangka-files",
		"RANGKA_S3_ACCESS_KEY_ID": "AKIAEXAMPLE", "RANGKA_S3_SECRET_ACCESS_KEY": "super-secret-value",
		"RANGKA_S3_SESSION_TOKEN": "session-token-value",
	}
	cfg, err := s3.FromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{cfg.String(), fmt.Sprintf("%v %+v %#v", cfg, cfg, cfg)} {
		if strings.Contains(s, "super-secret-value") || strings.Contains(s, "session-token-value") {
			t.Fatalf("printed secret: %s", s)
		}
	}
	c, err := s3.New(cfg, s3.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Config(); got.Addressing != "path" || got.Region != "us-east-1" {
		t.Fatalf("defaults: %v", got)
	}
	aws, err := s3.New(s3.Config{Region: "ap-southeast-3", Bucket: "rangka-files", AccessKey: "a", SecretKey: s3.NewSecret("b")}, s3.Options{})
	if err != nil || aws.Config().Endpoint != "https://s3.ap-southeast-3.amazonaws.com" || aws.Config().Addressing != "virtual" {
		t.Fatalf("aws defaults: %v %v", aws.Config(), err)
	}
	dir := t.TempDir()
	os.WriteFile(dir+"/secret", []byte("from-file\n"), 0o600)
	env2 := map[string]string{"RANGKA_S3_SECRET_ACCESS_KEY_FILE": dir + "/secret"}
	if c, err := s3.FromEnv(func(k string) string { return env2[k] }); err != nil || c.SecretKey.Reveal() != "from-file" {
		t.Fatalf("file: %q %v", c.SecretKey.Reveal(), err)
	}
	for name, bad := range map[string]s3.Config{
		"http":            {Endpoint: "http://minio:9000", Bucket: "b-1", AccessKey: "a", SecretKey: s3.NewSecret("b")},
		"path in url":     {Endpoint: "https://minio/x", Bucket: "b-1", AccessKey: "a", SecretKey: s3.NewSecret("b")},
		"user in url":     {Endpoint: "https://u:p@minio", Bucket: "b-1", AccessKey: "a", SecretKey: s3.NewSecret("b")},
		"no bucket":       {Endpoint: "https://minio", AccessKey: "a", SecretKey: s3.NewSecret("b")},
		"bad bucket":      {Endpoint: "https://minio", Bucket: "Bad_Bucket", AccessKey: "a", SecretKey: s3.NewSecret("b")},
		"no secret":       {Endpoint: "https://minio", Bucket: "b-1", AccessKey: "a"},
		"addressing":      {Endpoint: "https://minio", Bucket: "b-1", AccessKey: "a", SecretKey: s3.NewSecret("b"), Addressing: "dns"},
		"dots virtual":    {Endpoint: "https://minio", Bucket: "b.1", AccessKey: "a", SecretKey: s3.NewSecret("b"), Addressing: "virtual"},
		"ip virtual":      {Endpoint: "https://10.0.0.1", Bucket: "b-1", AccessKey: "a", SecretKey: s3.NewSecret("b"), Addressing: "virtual"},
		"sse":             {Endpoint: "https://minio", Bucket: "b-1", AccessKey: "a", SecretKey: s3.NewSecret("b"), SSE: "aes"},
		"kms without sse": {Endpoint: "https://minio", Bucket: "b-1", AccessKey: "a", SecretKey: s3.NewSecret("b"), SSEKMSKeyID: "k"},
		"ftp":             {Endpoint: "ftp://minio", Bucket: "b-1", AccessKey: "a", SecretKey: s3.NewSecret("b")},
	} {
		if _, err := s3.New(bad, s3.Options{}); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), bad.SecretKey.Reveal()+"x") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// every verb, every shape (review 18.14a N2)
func TestClientPrintsNoSecret(t *testing.T) {
	srv := s3test.New(t, "rangka")
	c := client(t, srv, "path", func(c *s3.Config) { c.SessionToken = s3.NewSecret("session-token-value") })
	cfg := c.Config()
	type hidden struct {
		c   *s3.Client
		cfg s3.Config
		p   *s3.Config
	}
	type shown struct {
		C   *s3.Client
		Cfg s3.Config
		P   *s3.Config
	}
	deref := *c
	shapes := []any{c, deref, &deref, cfg, &cfg, hidden{c, cfg, &cfg}, &hidden{c, cfg, &cfg}, shown{c, cfg, &cfg},
		[]any{c, cfg}, map[string]any{"c": c, "cfg": cfg}, cfg.SecretKey, &cfg.SecretKey}
	for i, v := range shapes {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%t", "%e", "%o", "%b", "%c", "%f", "%U", "%p", "%T"} {
			out := fmt.Sprintf(verb, v)
			if strings.Contains(out, srv.SecretKey) || strings.Contains(out, "session-token-value") ||
				strings.Contains(out, hex.EncodeToString([]byte(srv.SecretKey))) || strings.Contains(out, strings.ToUpper(hex.EncodeToString([]byte(srv.SecretKey)))) {
				t.Fatalf("shape %d %s printed a secret: %s", i, verb, out)
			}
		}
		if b, err := json.Marshal(v); err == nil && (bytes.Contains(b, []byte(srv.SecretKey)) || bytes.Contains(b, []byte("session-token-value"))) {
			t.Fatalf("shape %d JSON printed a secret: %s", i, b)
		}
	}
}

func TestListStopsOnRepeatedToken(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<ListBucketResult><Contents><Key>k</Key><Size>1</Size></Contents><IsTruncated>true</IsTruncated><NextContinuationToken>same</NextContinuationToken></ListBucketResult>`)
	}))
	defer ts.Close()
	c, err := s3.New(s3.Config{Endpoint: ts.URL, Bucket: "rangka", AccessKey: "a", SecretKey: s3.NewSecret("b"), AllowHTTP: true}, s3.Options{})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	err = c.List(context.Background(), "", 0, func(s3.Object) error { n++; return nil })
	if err == nil || !strings.Contains(err.Error(), "repeated") || n > 2 {
		t.Fatalf("%d objects, %v", n, err)
	}
}

func TestPlainHTTPOnlyToPrivateAddresses(t *testing.T) {
	srv := s3test.New(t, "rangka")
	cfg := s3.Config{Endpoint: "http://" + srv.Addr(), Bucket: "rangka", AccessKey: srv.AccessKey, SecretKey: s3.NewSecret(srv.SecretKey), AllowHTTP: true}
	public := func(ctx context.Context, network, _ string) (net.Conn, error) {
		// a connection whose remote address is public: the fake behind a lying address
		c, err := srv.Dial(ctx, network, "")
		if err != nil {
			return nil, err
		}
		return fakeRemote{c, &net.TCPAddr{IP: net.ParseIP("203.0.113.7"), Port: 80}}, nil
	}
	c, _ := s3.New(cfg, s3.Options{Dial: public})
	if err := c.Check(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "neither loopback nor private") {
		t.Fatalf("public http: %v", err)
	}
	c, _ = s3.New(cfg, s3.Options{})
	if err := c.Check(context.Background(), ""); err != nil {
		t.Fatalf("loopback http: %v", err)
	}
}

type fakeRemote struct {
	net.Conn
	addr net.Addr
}

func (f fakeRemote) RemoteAddr() net.Addr { return f.addr }

func TestGuardLoopbackAliases(t *testing.T) {
	srv := s3test.New(t, "rangka")
	_, port, _ := strings.Cut(srv.Addr(), ":")
	// the database on 127.0.0.2 (or ::1) shares a port with the endpoint on 127.0.0.1
	for _, db := range []string{"postgres://u@127.0.0.2:" + port + "/db", "postgres://u@[::1]:" + port + "/db"} {
		g, err := s3.NewGuard(db, "")
		if err != nil {
			t.Fatal(err)
		}
		cfg := s3.Config{Endpoint: "http://" + srv.Addr(), Bucket: "rangka", AccessKey: srv.AccessKey, SecretKey: s3.NewSecret(srv.SecretKey), AllowHTTP: true}
		c, _ := s3.New(cfg, s3.Options{Guard: g})
		if err := c.Check(context.Background(), ""); !errors.Is(err, s3.ErrOwnAddress) {
			t.Fatalf("%s: %v", db, err)
		}
	}
}

func TestUploadCompleteReplyLost(t *testing.T) {
	srv := s3test.New(t, "rangka")
	srv.LoseReply = func(r *http.Request) bool { return r.Method == http.MethodPost && r.URL.Query().Has("uploadId") }
	c := client(t, srv, "path")
	data := make([]byte, s3.MinPartSize+10)
	n, err := c.Upload(context.Background(), "backups/x.tar.gz", bytes.NewReader(data), s3.MinPartSize, s3.PutHeaders{})
	if err != nil || n != int64(len(data)) {
		t.Fatalf("%d %v", n, err)
	}
	if o, ok := srv.Object("rangka", "backups/x.tar.gz"); !ok || len(o.Data) != len(data) {
		t.Fatal("object missing")
	}
}

func TestPutIfAbsent(t *testing.T) {
	srv := s3test.New(t, "rangka")
	c := client(t, srv, "path")
	ctx := context.Background()
	put := func(data string) error {
		return c.PutIfAbsent(ctx, "files/.rangka-owner", strings.NewReader(data), int64(len(data)), hexsum([]byte(data)), s3.PutHeaders{})
	}
	if err := put("first"); err != nil {
		t.Fatal(err)
	}
	if log := srv.Log(); log[0].Header.Get("If-None-Match") != "*" {
		t.Fatalf("no If-None-Match: %v", log[0].Header)
	}
	err := put("second")
	if !errors.Is(err, s3.ErrExists) || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("second put: %v", err)
	}
	if o, _ := srv.Object("rangka", "files/.rangka-owner"); string(o.Data) != "first" {
		t.Fatalf("overwritten: %q", o.Data)
	}
	// a reply lost after the write: the retry finds the key taken, which the caller resolves by reading it
	lost := false
	srv.LoseReply = func(r *http.Request) bool {
		if r.Method != http.MethodPut || lost {
			return false
		}
		lost = true
		return true
	}
	if err := c.PutIfAbsent(ctx, "files/other", strings.NewReader("x"), 1, hexsum([]byte("x")), s3.PutHeaders{}); !errors.Is(err, s3.ErrExists) {
		t.Fatalf("lost reply: %v", err)
	}
	srv.LoseReply = nil
	srv.NoConditional = true
	if err := put("third"); !errors.Is(err, s3.ErrConditionalUnsupported) {
		t.Fatalf("no conditional writes: %v", err)
	}
}
