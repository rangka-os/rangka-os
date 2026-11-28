package s3

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// MinPartSize is the smallest part S3 accepts in a multipart upload (every part but the last).
const MinPartSize = 5 << 20

// maxParts is S3's limit on the parts of one upload.
const maxParts = 10000

// maxListPages bounds one List (1000 keys a page): a store that never stops paging cannot loop it forever.
const maxListPages = 10000

// Options tune a Client; the zero value is right for production.
type Options struct {
	// Guard refuses the kernel's own database and listen address; nil = no guard.
	Guard *Guard
	// Dial replaces the network dial (tests: virtual-host names served by an in-process fake). The guard still
	// checks the address the connection reached.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// Now is the signing clock (tests).
	Now func() time.Time
}

// Client talks to one bucket.
type Client struct {
	cfg  Config
	base *url.URL
	hc   *http.Client
	now  func() time.Time
}

// Object is a listed or inspected object.
type Object struct {
	Key          string
	Size         int64
	LastModified time.Time
}

// Error is an S3 error answer. Its text carries the operation, the key, the status and S3's code and message,
// never a credential.
type Error struct {
	Op, Key   string
	Status    int
	Code, Msg string
	RequestID string
}

func (e *Error) Error() string {
	s := fmt.Sprintf("s3: %s %s: %d", e.Op, e.Key, e.Status)
	if e.Code != "" {
		s += " " + e.Code
	}
	if e.Msg != "" {
		s += ": " + e.Msg
	}
	return s
}

// Is makes a missing object match fs.ErrNotExist (os.ErrNotExist), a missing bucket does not; a refused
// conditional write matches ErrExists, an unsupported one ErrConditionalUnsupported.
func (e *Error) Is(target error) bool {
	switch target {
	case fs.ErrNotExist:
		return e.Status == http.StatusNotFound && (e.Code == "" || e.Code == "NoSuchKey" || e.Code == "NotFound")
	case ErrExists:
		return e.Status == http.StatusPreconditionFailed || e.Status == http.StatusConflict && e.Code == "ConditionalRequestConflict"
	case ErrConditionalUnsupported:
		return e.Status == http.StatusNotImplemented
	}
	return false
}

// Auth reports whether the store refused the credentials or the signature.
func (e *Error) Auth() bool {
	switch e.Code {
	case "InvalidAccessKeyId", "SignatureDoesNotMatch", "AccessDenied", "InvalidToken", "ExpiredToken", "AuthorizationHeaderMalformed":
		return true
	}
	return e.Status == http.StatusForbidden
}

// New checks the configuration and returns a client for its bucket.
func New(cfg Config, o Options) (*Client, error) {
	base, err := cfg.normalize()
	if err != nil {
		return nil, err
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("s3: %s: %w", EnvCAFile, err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("s3: %s holds no PEM certificate", EnvCAFile)
		}
		tlsCfg.RootCAs = pool
	}
	dial := o.Dial
	if dial == nil {
		d := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
		dial = d.DialContext
	}
	guard := o.Guard
	tr := &http.Transport{
		Proxy: nil, // the guard checks the address dialled: a proxy would hide the endpoint from it
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := dial(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			if err := guard.Check(c.RemoteAddr().String()); err != nil {
				c.Close()
				return nil, err
			}
			if base.Scheme == "http" {
				if err := plainHTTPAllowed(c.RemoteAddr().String()); err != nil {
					c.Close()
					return nil, err
				}
			}
			return c, nil
		},
		TLSClientConfig:       tlsCfg,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute,
		ExpectContinueTimeout: time.Second,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	return &Client{cfg: cfg, base: base, now: now, hc: &http.Client{Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// String prints the client with its configuration's secrets masked (contract 0097 §1).
func (c *Client) String() string { return "s3.Client(" + c.cfg.String() + ")" }

// GoString keeps %#v from printing the secrets.
func (c *Client) GoString() string { return c.String() }

// Format prints String for every verb.
func (c *Client) Format(f fmt.State, _ rune) { fmt.Fprint(f, c.String()) }

// plainHTTPAllowed limits an http:// endpoint to loopback and private addresses: on any other network the session
// token and the object bytes would cross it in clear.
func plainHTTPAllowed(addr string) error {
	ap, err := netip.ParseAddrPort(addr)
	if err != nil {
		return fmt.Errorf("s3: cannot read the address %q", addr)
	}
	ip := ap.Addr().Unmap()
	if ip.IsLoopback() || ip.IsPrivate() {
		return nil
	}
	return fmt.Errorf("s3: %s is http:// to %s, which is neither loopback nor private; use https", EnvEndpoint, ip)
}

// Bucket is the client's bucket.
func (c *Client) Bucket() string { return c.cfg.Bucket }

// Config is the normalized configuration (print it with String).
func (c *Client) Config() Config { return c.cfg }

// request builds a signed request for key (or the bucket itself when key is ""). body must be re-readable from
// the start for retries: nil, *bytes.Reader or an io.ReadSeeker at its start.
func (c *Client) request(ctx context.Context, method, key string, q url.Values, body io.ReadSeeker, size int64, payloadHash string, h http.Header) (*http.Request, error) {
	u := *c.base
	path := "/"
	if c.cfg.Addressing == "virtual" {
		u.Host = c.cfg.Bucket + "." + c.base.Host
		path += key
	} else {
		path += c.cfg.Bucket
		if key != "" {
			path += "/" + key
		} else {
			path += "/"
		}
	}
	u.Path = path
	u.RawPath = encodePath(path)
	u.RawQuery = encodeQuery(q)
	var rb io.Reader
	if body != nil {
		if _, err := body.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		rb = io.NopCloser(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rb)
	if err != nil {
		return nil, err
	}
	req.URL.RawPath = u.RawPath // keep AWS's encoding as signed
	if body != nil {
		req.ContentLength = size
		if size == 0 {
			req.Body = http.NoBody
		}
	}
	for k, v := range h {
		req.Header[k] = v
	}
	req.Header.Set("Accept-Encoding", "identity") // no transparent gzip: sizes and ranges are of the stored bytes
	if payloadHash == "" {
		payloadHash = emptySHA256
	}
	sign(req, &c.cfg, payloadHash, c.now())
	return req, nil
}

// do sends a request, retrying network errors and 500/502/503/504 twice. build makes a fresh request per attempt.
// The answer's status must be one of ok; any other becomes an *Error.
func (c *Client) do(ctx context.Context, op, key string, build func() (*http.Request, error), ok ...int) (*http.Response, error) {
	var last error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt*attempt) * 300 * time.Millisecond):
			}
		}
		req, err := build()
		if err != nil {
			return nil, err
		}
		resp, err := c.hc.Do(req)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, ErrOwnAddress) {
				return nil, fmt.Errorf("s3: %s %s: %w", op, key, err)
			}
			last = fmt.Errorf("s3: %s %s: %w", op, key, err)
			continue
		}
		for _, s := range ok {
			if resp.StatusCode == s {
				return resp, nil
			}
		}
		e := readError(resp, op, key)
		switch resp.StatusCode {
		case 500, 502, 503, 504:
			last = e
			continue
		}
		return nil, e
	}
	return nil, last
}

type errorBody struct {
	XMLName   xml.Name
	Code      string `xml:"Code"`
	Message   string `xml:"Message"`
	RequestID string `xml:"RequestId"`
}

// readError reads (at most 64 KiB of) an error answer and closes it.
func readError(resp *http.Response, op, key string) *Error {
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	e := &Error{Op: op, Key: key, Status: resp.StatusCode}
	var eb errorBody
	if xml.Unmarshal(b, &eb) == nil {
		e.Code, e.Msg, e.RequestID = eb.Code, oneLine(eb.Message), eb.RequestID
	}
	if e.Code == "" && resp.StatusCode == http.StatusNotFound {
		e.Code = "NotFound"
	}
	if e.Code == "" && resp.StatusCode == http.StatusMovedPermanently {
		e.Msg = "the bucket is in another region (" + resp.Header.Get("X-Amz-Bucket-Region") + "): set " + EnvRegion
	}
	return e
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

// PutHeaders are the object headers a write sets.
type PutHeaders struct {
	ContentType, ContentDisposition string
}

func (c *Client) putHeaders(h PutHeaders) http.Header {
	out := http.Header{}
	if h.ContentType != "" {
		out.Set("Content-Type", h.ContentType)
	}
	if h.ContentDisposition != "" {
		out.Set("Content-Disposition", h.ContentDisposition)
	}
	if c.cfg.SSE != "" {
		out.Set("X-Amz-Server-Side-Encryption", c.cfg.SSE)
		if c.cfg.SSEKMSKeyID != "" {
			out.Set("X-Amz-Server-Side-Encryption-Aws-Kms-Key-Id", c.cfg.SSEKMSKeyID)
		}
	}
	return out
}

// Put writes size bytes of body under key. sum is the hex SHA-256 of those bytes: it is signed, so the store
// refuses bytes that do not match it.
func (c *Client) Put(ctx context.Context, key string, body io.ReadSeeker, size int64, sum string, h PutHeaders) error {
	return c.put(ctx, key, body, size, sum, h, false)
}

// ErrExists matches the error of PutIfAbsent when the key already holds an object (412 PreconditionFailed, or 409
// ConditionalRequestConflict when another conditional write of the key is in flight).
var ErrExists = errors.New("s3: the object already exists")

// ErrConditionalUnsupported matches the error of PutIfAbsent when the store does not implement conditional writes
// (501 NotImplemented).
var ErrConditionalUnsupported = errors.New("s3: the store does not support conditional writes")

// PutIfAbsent is Put with If-None-Match: *: the store writes the object only when the key holds none, atomically
// (AWS S3 since 2024, MinIO, R2). Otherwise the error matches ErrExists. A store that ignores the header writes
// anyway; one that refuses it answers an error matching ErrConditionalUnsupported.
func (c *Client) PutIfAbsent(ctx context.Context, key string, body io.ReadSeeker, size int64, sum string, h PutHeaders) error {
	return c.put(ctx, key, body, size, sum, h, true)
}

func (c *Client) put(ctx context.Context, key string, body io.ReadSeeker, size int64, sum string, h PutHeaders, ifAbsent bool) error {
	if err := checkKey(key); err != nil {
		return err
	}
	hdr := c.putHeaders(h)
	if ifAbsent {
		hdr.Set("If-None-Match", "*")
	}
	resp, err := c.do(ctx, "PUT", key, func() (*http.Request, error) {
		return c.request(ctx, http.MethodPut, key, nil, body, size, sum, hdr)
	}, http.StatusOK)
	if err != nil {
		return err
	}
	drain(resp)
	return nil
}

// Head returns the object's size and time; a missing object is an error matching os.ErrNotExist.
func (c *Client) Head(ctx context.Context, key string) (Object, error) {
	if err := checkKey(key); err != nil {
		return Object{}, err
	}
	resp, err := c.do(ctx, "HEAD", key, func() (*http.Request, error) {
		return c.request(ctx, http.MethodHead, key, nil, nil, 0, "", nil)
	}, http.StatusOK)
	if err != nil {
		return Object{}, err
	}
	drain(resp)
	o := Object{Key: key, Size: resp.ContentLength}
	if o.Size < 0 {
		o.Size, _ = strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64)
	}
	o.LastModified, _ = http.ParseTime(resp.Header.Get("Last-Modified"))
	return o, nil
}

// Get reads the object from offset to its end. A missing object is an error matching os.ErrNotExist.
func (c *Client) Get(ctx context.Context, key string, offset int64) (io.ReadCloser, error) {
	if err := checkKey(key); err != nil {
		return nil, err
	}
	hdr := http.Header{}
	if offset > 0 {
		hdr.Set("Range", "bytes="+strconv.FormatInt(offset, 10)+"-")
	}
	resp, err := c.do(ctx, "GET", key, func() (*http.Request, error) {
		return c.request(ctx, http.MethodGet, key, nil, nil, 0, "", hdr)
	}, http.StatusOK, http.StatusPartialContent, http.StatusRequestedRangeNotSatisfiable)
	if err != nil {
		return nil, err
	}
	switch {
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable: // offset at the end
		drain(resp)
		return io.NopCloser(bytes.NewReader(nil)), nil
	case resp.StatusCode == http.StatusOK && offset > 0: // the range was ignored
		if _, err := io.CopyN(io.Discard, resp.Body, offset); err != nil {
			resp.Body.Close()
			return nil, fmt.Errorf("s3: GET %s: %w", key, err)
		}
	}
	return resp.Body, nil
}

// Delete removes the object; a missing one is not an error.
func (c *Client) Delete(ctx context.Context, key string) error {
	if err := checkKey(key); err != nil {
		return err
	}
	resp, err := c.do(ctx, "DELETE", key, func() (*http.Request, error) {
		return c.request(ctx, http.MethodDelete, key, nil, nil, 0, "", nil)
	}, http.StatusNoContent, http.StatusOK, http.StatusNotFound)
	if err != nil {
		return err
	}
	drain(resp)
	return nil
}

type listResult struct {
	Contents []struct {
		Key          string `xml:"Key"`
		Size         int64  `xml:"Size"`
		LastModified string `xml:"LastModified"`
	} `xml:"Contents"`
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken"`
}

// List calls fn for every object under prefix, in key order (ListObjectsV2). max > 0 stops after that many.
func (c *Client) List(ctx context.Context, prefix string, max int, fn func(Object) error) error {
	token, n, pages := "", 0, 0
	seen := map[string]bool{}
	for {
		if pages++; pages > maxListPages {
			return fmt.Errorf("s3: LIST %s: more than %d pages", prefix, maxListPages)
		}
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
		if max > 0 && max < 1000 {
			q.Set("max-keys", strconv.Itoa(max))
		}
		if token != "" {
			q.Set("continuation-token", token)
		}
		resp, err := c.do(ctx, "LIST", prefix, func() (*http.Request, error) {
			return c.request(ctx, http.MethodGet, "", q, nil, 0, "", nil)
		}, http.StatusOK)
		if err != nil {
			return err
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		if err != nil {
			return fmt.Errorf("s3: LIST %s: %w", prefix, err)
		}
		var lr listResult
		if err := xml.Unmarshal(b, &lr); err != nil {
			return fmt.Errorf("s3: LIST %s: the answer is not a ListBucketResult: %w", prefix, err)
		}
		for _, o := range lr.Contents {
			t, _ := time.Parse(time.RFC3339Nano, o.LastModified)
			if err := fn(Object{Key: o.Key, Size: o.Size, LastModified: t}); err != nil {
				return err
			}
			if n++; max > 0 && n >= max {
				return nil
			}
		}
		if !lr.IsTruncated || lr.NextContinuationToken == "" {
			return nil
		}
		if seen[lr.NextContinuationToken] {
			return fmt.Errorf("s3: LIST %s: the store repeated a continuation token", prefix)
		}
		seen[lr.NextContinuationToken] = true
		token = lr.NextContinuationToken
	}
}

// Check lists one key under prefix: it proves the endpoint, the bucket and the credentials.
func (c *Client) Check(ctx context.Context, prefix string) error {
	return c.List(ctx, prefix, 1, func(Object) error { return nil })
}

// Upload streams r to key. Up to partSize bytes are in memory at a time. A stream shorter than one part is one PUT;
// a longer one is a multipart upload, each part signed with its own SHA-256, and the object exists only once every
// part is in: any error (also one from r) aborts the upload. It returns the bytes written.
func (c *Client) Upload(ctx context.Context, key string, r io.Reader, partSize int, h PutHeaders) (int64, error) {
	if err := checkKey(key); err != nil {
		return 0, err
	}
	if partSize < MinPartSize {
		partSize = MinPartSize
	}
	buf := make([]byte, partSize)
	n, err := io.ReadFull(r, buf)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		sum := sha256.Sum256(buf[:n])
		return int64(n), c.Put(ctx, key, bytes.NewReader(buf[:n]), int64(n), hex.EncodeToString(sum[:]), h)
	}
	if err != nil {
		return 0, err
	}
	started := c.now()
	id, err := c.createMultipart(ctx, key, h)
	if err != nil {
		return 0, err
	}
	var etags []string
	var total int64
	fail := func(err error) (int64, error) {
		actx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if aerr := c.abortMultipart(actx, key, id); aerr != nil {
			return 0, fmt.Errorf("%w (and the upload %s was not aborted: %v; a bucket lifecycle rule for incomplete uploads clears it)", err, key, aerr)
		}
		return 0, err
	}
	for {
		if len(etags) == maxParts {
			return fail(fmt.Errorf("s3: upload %s: more than %d parts; raise the part size", key, maxParts))
		}
		etag, err := c.uploadPart(ctx, key, id, len(etags)+1, buf[:n])
		if err != nil {
			return fail(err)
		}
		etags = append(etags, etag)
		total += int64(n)
		n, err = io.ReadFull(r, buf)
		if err == io.EOF {
			break
		}
		if err == io.ErrUnexpectedEOF {
			etag, err := c.uploadPart(ctx, key, id, len(etags)+1, buf[:n])
			if err != nil {
				return fail(err)
			}
			etags = append(etags, etag)
			total += int64(n)
			break
		}
		if err != nil {
			return fail(err)
		}
	}
	if err := c.completeMultipart(ctx, key, id, etags); err != nil {
		// the store may have completed it and the answer was lost (a retry then gets NoSuchUpload): look
		hctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		o, herr := c.Head(hctx, key)
		cancel()
		if herr == nil && o.Size == total && !o.LastModified.Before(started.Add(-time.Minute)) {
			return total, nil
		}
		return fail(err)
	}
	return total, nil
}

func (c *Client) createMultipart(ctx context.Context, key string, h PutHeaders) (string, error) {
	hdr := c.putHeaders(h)
	resp, err := c.do(ctx, "CREATE-MULTIPART", key, func() (*http.Request, error) {
		return c.request(ctx, http.MethodPost, key, url.Values{"uploads": {""}}, nil, 0, "", hdr)
	}, http.StatusOK)
	if err != nil {
		return "", err
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	if err != nil {
		return "", err
	}
	var res struct {
		UploadID string `xml:"UploadId"`
	}
	if err := xml.Unmarshal(b, &res); err != nil || res.UploadID == "" {
		return "", fmt.Errorf("s3: CREATE-MULTIPART %s: no UploadId in the answer", key)
	}
	return res.UploadID, nil
}

func (c *Client) uploadPart(ctx context.Context, key, id string, n int, part []byte) (string, error) {
	sum := sha256.Sum256(part)
	hash := hex.EncodeToString(sum[:])
	body := bytes.NewReader(part)
	q := url.Values{"partNumber": {strconv.Itoa(n)}, "uploadId": {id}}
	resp, err := c.do(ctx, "UPLOAD-PART", key, func() (*http.Request, error) {
		return c.request(ctx, http.MethodPut, key, q, body, int64(len(part)), hash, nil)
	}, http.StatusOK)
	if err != nil {
		return "", err
	}
	drain(resp)
	etag := resp.Header.Get("ETag")
	if etag == "" {
		return "", fmt.Errorf("s3: UPLOAD-PART %s #%d: no ETag in the answer", key, n)
	}
	return etag, nil
}

func (c *Client) completeMultipart(ctx context.Context, key, id string, etags []string) error {
	var b bytes.Buffer
	b.WriteString("<CompleteMultipartUpload>")
	for i, e := range etags {
		fmt.Fprintf(&b, "<Part><PartNumber>%d</PartNumber><ETag>", i+1)
		xml.EscapeText(&b, []byte(e))
		b.WriteString("</ETag></Part>")
	}
	b.WriteString("</CompleteMultipartUpload>")
	payload := b.Bytes()
	sum := sha256.Sum256(payload)
	body := bytes.NewReader(payload)
	hdr := http.Header{"Content-Type": {"application/xml"}}
	resp, err := c.do(ctx, "COMPLETE-MULTIPART", key, func() (*http.Request, error) {
		return c.request(ctx, http.MethodPost, key, url.Values{"uploadId": {id}}, body, int64(len(payload)), hex.EncodeToString(sum[:]), hdr)
	}, http.StatusOK)
	if err != nil {
		return err
	}
	// S3 may answer 200 and still fail: the error is then the body
	rb, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	if err != nil {
		return fmt.Errorf("s3: COMPLETE-MULTIPART %s: %w", key, err)
	}
	var eb errorBody
	if xml.Unmarshal(rb, &eb) == nil && eb.XMLName.Local == "Error" {
		return &Error{Op: "COMPLETE-MULTIPART", Key: key, Status: resp.StatusCode, Code: eb.Code, Msg: oneLine(eb.Message), RequestID: eb.RequestID}
	}
	return nil
}

func (c *Client) abortMultipart(ctx context.Context, key, id string) error {
	resp, err := c.do(ctx, "ABORT-MULTIPART", key, func() (*http.Request, error) {
		return c.request(ctx, http.MethodDelete, key, url.Values{"uploadId": {id}}, nil, 0, "", nil)
	}, http.StatusNoContent, http.StatusOK, http.StatusNotFound)
	if err != nil {
		return err
	}
	drain(resp)
	return nil
}

func drain(resp *http.Response) {
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
}

// checkKey refuses keys S3 or the path encoding would treat specially.
func checkKey(key string) error {
	if key == "" || len(key) > 1024 || strings.HasPrefix(key, "/") {
		return fmt.Errorf("s3: bad object key %q", key)
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == "." || seg == ".." {
			return fmt.Errorf("s3: bad object key %q", key)
		}
	}
	for i := 0; i < len(key); i++ {
		if key[i] < 0x20 || key[i] == 0x7f {
			return fmt.Errorf("s3: bad object key %q", key)
		}
	}
	return nil
}
