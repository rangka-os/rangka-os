// Package s3test is an in-process S3-compatible server for tests: path-style and virtual-host addressing, SigV4
// header signatures and payload hashes checked, PUT (with If-None-Match: *), ranged GET, HEAD, DELETE,
// ListObjectsV2 and multipart uploads.
// It needs no network beyond loopback and no container (contract 0097 §7).
//
// Its signature check is written apart from the client's signer (from the wire request, with its own encoding), so
// a mistake in one does not hide in the other; the client is also checked against AWS's published examples.
package s3test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Server is the fake store. Its fields may be changed between requests.
type Server struct {
	*httptest.Server
	Region, AccessKey, SecretKey string
	// HostSuffix is the endpoint's host name; a Host header <bucket>.<HostSuffix> is virtual-host addressing.
	HostSuffix string
	// MinPart is the smallest part a multipart upload may have besides the last (S3: 5 MiB).
	MinPart int
	// Fail, when it returns a status, answers that status (with code InternalError for 5xx) instead of serving.
	Fail func(r *http.Request) int
	// LoseReply, when it returns true, serves the request and then answers 500 instead of the real reply (a reply
	// lost on the way back).
	LoseReply func(r *http.Request) bool
	// Stall, when it returns a channel, sends the first 10 bytes of a GET body and then waits for the channel.
	Stall func(r *http.Request) <-chan struct{}
	// NoConditional answers 501 NotImplemented to a PUT with If-None-Match, as a store without conditional writes
	// does; otherwise If-None-Match: * on an existing key answers 412 PreconditionFailed.
	NoConditional bool

	mu      sync.Mutex
	buckets map[string]map[string]*Object
	uploads map[string]*upload
	nextID  int
	log     []Request
}

// Object is a stored object.
type Object struct {
	Data     []byte
	Header   http.Header // Content-Type, Content-Disposition and x-amz-server-side-encryption* as written
	Modified time.Time
	Parts    int // parts of the multipart upload that wrote it (0 = single PUT)
}

// Request is one served request, for assertions.
type Request struct {
	Method, Host, Bucket, Key, Query string
	Header                           http.Header
	Status                           int
}

type upload struct {
	bucket, key string
	header      http.Header
	parts       map[int][]byte
}

// New starts a server with the given buckets; it stops when the test ends.
func New(t testing.TB, buckets ...string) *Server {
	s := &Server{Region: "us-east-1", AccessKey: "AKIATESTFAKE", SecretKey: "fake/secret+key", HostSuffix: "s3.test",
		MinPart: 5 << 20, buckets: map[string]map[string]*Object{}, uploads: map[string]*upload{}}
	for _, b := range buckets {
		s.buckets[b] = map[string]*Object{}
	}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

// Endpoint is http://<HostSuffix>:<port>; dial it with Dial.
func (s *Server) Endpoint() string {
	_, port, _ := net.SplitHostPort(s.Listener.Addr().String())
	return "http://" + s.HostSuffix + ":" + port
}

// Addr is the listener's address (127.0.0.1:port).
func (s *Server) Addr() string { return s.Listener.Addr().String() }

// Dial connects every address to the server, so virtual-host names need no DNS.
func (s *Server) Dial(ctx context.Context, network, _ string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, network, s.Addr())
}

// Object returns a copy of a stored object.
func (s *Server) Object(bucket, key string) (Object, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.buckets[bucket][key]
	if !ok {
		return Object{}, false
	}
	return Object{Data: bytes.Clone(o.Data), Header: o.Header.Clone(), Modified: o.Modified, Parts: o.Parts}, true
}

// SetObject stores data under key directly.
func (s *Server) SetObject(bucket, key string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buckets[bucket][key] = &Object{Data: bytes.Clone(data), Header: http.Header{}, Modified: time.Now().UTC()}
}

// Keys lists a bucket's keys in order.
func (s *Server) Keys(bucket string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for k := range s.buckets[bucket] {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Uploads is the number of multipart uploads neither completed nor aborted.
func (s *Server) Uploads() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.uploads)
}

// Log returns the requests served so far and clears the log.
func (s *Server) Log() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.log
	s.log = nil
	return out
}

func xmlError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>%s</Message><RequestId>fake</RequestId></Error>`, code, msg)
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(s int) {
	if w.status == 0 {
		w.status = s
	}
	w.ResponseWriter.WriteHeader(s)
}

func (s *Server) serve(rw http.ResponseWriter, r *http.Request) {
	if s.LoseReply != nil && s.LoseReply(r) {
		s.serveReal(httptest.NewRecorder(), r)
		xmlError(rw, 500, "InternalError", "reply lost")
		return
	}
	s.serveReal(rw, r)
}

func (s *Server) serveReal(rw http.ResponseWriter, r *http.Request) {
	w := &statusWriter{ResponseWriter: rw}
	bucket, key := s.route(r)
	defer func() {
		st := w.status
		if st == 0 {
			st = 200
		}
		s.mu.Lock()
		s.log = append(s.log, Request{Method: r.Method, Host: r.Host, Bucket: bucket, Key: key, Query: r.URL.RawQuery, Header: r.Header.Clone(), Status: st})
		s.mu.Unlock()
	}()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		xmlError(w, 400, "IncompleteBody", err.Error())
		return
	}
	if code, msg := s.verify(r, body); code != "" {
		status := 403
		if code == "XAmzContentSHA256Mismatch" {
			status = 400
		}
		xmlError(w, status, code, msg)
		return
	}
	if s.Fail != nil {
		if st := s.Fail(r); st != 0 {
			xmlError(w, st, "InternalError", "injected failure")
			return
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	objs, ok := s.buckets[bucket]
	if !ok {
		xmlError(w, 404, "NoSuchBucket", "The specified bucket does not exist")
		return
	}
	q := r.URL.Query()
	switch {
	case key == "" && r.Method == http.MethodGet && q.Get("list-type") == "2":
		s.list(w, objs, q)
	case key == "":
		xmlError(w, 405, "MethodNotAllowed", "bucket operation not supported by the fake")
	case r.Method == http.MethodPost && q.Has("uploads"):
		s.nextID++
		id := "up" + strconv.Itoa(s.nextID)
		s.uploads[id] = &upload{bucket: bucket, key: key, header: objectHeader(r.Header), parts: map[int][]byte{}}
		fmt.Fprintf(w, `<InitiateMultipartUploadResult><Bucket>%s</Bucket><Key>%s</Key><UploadId>%s</UploadId></InitiateMultipartUploadResult>`, bucket, key, id)
	case r.Method == http.MethodPut && q.Has("uploadId"):
		u := s.uploads[q.Get("uploadId")]
		n, _ := strconv.Atoi(q.Get("partNumber"))
		if u == nil || u.bucket != bucket || u.key != key {
			xmlError(w, 404, "NoSuchUpload", "no such upload")
			return
		}
		if n < 1 || n > 10000 {
			xmlError(w, 400, "InvalidArgument", "bad part number")
			return
		}
		u.parts[n] = body
		sum := md5.Sum(body)
		w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:])+`"`)
		w.WriteHeader(200)
	case r.Method == http.MethodPost && q.Has("uploadId"):
		s.complete(w, objs, bucket, key, q.Get("uploadId"), body)
	case r.Method == http.MethodDelete && q.Has("uploadId"):
		if u := s.uploads[q.Get("uploadId")]; u == nil || u.bucket != bucket || u.key != key {
			xmlError(w, 404, "NoSuchUpload", "no such upload")
			return
		}
		delete(s.uploads, q.Get("uploadId"))
		w.WriteHeader(204)
	case r.Method == http.MethodPut:
		if inm := r.Header.Get("If-None-Match"); inm != "" {
			if s.NoConditional {
				xmlError(w, 501, "NotImplemented", "A header you provided implies functionality that is not implemented")
				return
			}
			if _, ok := objs[key]; ok && inm == "*" {
				xmlError(w, 412, "PreconditionFailed", "At least one of the pre-conditions you specified did not hold")
				return
			}
		}
		objs[key] = &Object{Data: body, Header: objectHeader(r.Header), Modified: time.Now().UTC()}
		sum := md5.Sum(body)
		w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:])+`"`)
		w.WriteHeader(200)
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		o, ok := objs[key]
		if !ok {
			if r.Method == http.MethodHead {
				w.WriteHeader(404)
				return
			}
			xmlError(w, 404, "NoSuchKey", "The specified key does not exist.")
			return
		}
		w.Header().Set("Last-Modified", o.Modified.Format(http.TimeFormat))
		data := o.Data
		status := 200
		if rg := r.Header.Get("Range"); rg != "" && r.Method == http.MethodGet {
			from, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(rg, "bytes="), "-"), 10, 64)
			if err != nil || !strings.HasSuffix(rg, "-") {
				xmlError(w, 400, "InvalidRange", "the fake serves bytes=N- only")
				return
			}
			if from >= int64(len(data)) {
				xmlError(w, 416, "InvalidRange", "The requested range is not satisfiable")
				return
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, len(data)-1, len(data)))
			data, status = data[from:], 206
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		// stored data is never changed in place: send it without the lock, so a slow reader blocks no one
		var stall <-chan struct{}
		if s.Stall != nil && r.Method == http.MethodGet {
			stall = s.Stall(r)
		}
		s.mu.Unlock()
		w.WriteHeader(status)
		if r.Method == http.MethodGet {
			if stall != nil && len(data) > 10 {
				w.Write(data[:10])
				if f, ok := w.ResponseWriter.(http.Flusher); ok {
					f.Flush()
				}
				select {
				case <-stall:
				case <-r.Context().Done():
				}
				data = data[10:]
			}
			w.Write(data)
		}
		s.mu.Lock()
	case r.Method == http.MethodDelete:
		delete(objs, key)
		w.WriteHeader(204)
	default:
		xmlError(w, 405, "MethodNotAllowed", "not supported by the fake")
	}
}

// route reads the bucket and key from the Host header (virtual host) or the first path segment (path style).
func (s *Server) route(r *http.Request) (bucket, key string) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	p := strings.TrimPrefix(r.URL.Path, "/")
	if b, ok := strings.CutSuffix(host, "."+s.HostSuffix); ok {
		return b, p
	}
	bucket, key, _ = strings.Cut(p, "/")
	return bucket, key
}

func objectHeader(h http.Header) http.Header {
	out := http.Header{}
	for _, k := range []string{"Content-Type", "Content-Disposition", "X-Amz-Server-Side-Encryption", "X-Amz-Server-Side-Encryption-Aws-Kms-Key-Id"} {
		if v := h.Get(k); v != "" {
			out.Set(k, v)
		}
	}
	return out
}

func (s *Server) list(w http.ResponseWriter, objs map[string]*Object, q url.Values) {
	prefix, after := q.Get("prefix"), q.Get("continuation-token")
	max := 1000
	if m, err := strconv.Atoi(q.Get("max-keys")); err == nil && m > 0 && m < 1000 {
		max = m
	}
	var keys []string
	for k := range objs {
		if strings.HasPrefix(k, prefix) && k > after {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	truncated := len(keys) > max
	if truncated {
		keys = keys[:max]
	}
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><ListBucketResult>`)
	for _, k := range keys {
		b.WriteString("<Contents><Key>")
		xml.EscapeText(&b, []byte(k))
		fmt.Fprintf(&b, "</Key><Size>%d</Size><LastModified>%s</LastModified></Contents>", len(objs[k].Data), objs[k].Modified.Format("2006-01-02T15:04:05.000Z"))
	}
	fmt.Fprintf(&b, "<IsTruncated>%t</IsTruncated>", truncated)
	if truncated {
		b.WriteString("<NextContinuationToken>")
		xml.EscapeText(&b, []byte(keys[len(keys)-1]))
		b.WriteString("</NextContinuationToken>")
	}
	b.WriteString("</ListBucketResult>")
	w.Header().Set("Content-Type", "application/xml")
	w.Write(b.Bytes())
}

func (s *Server) complete(w http.ResponseWriter, objs map[string]*Object, bucket, key, id string, body []byte) {
	u := s.uploads[id]
	if u == nil || u.bucket != bucket || u.key != key {
		xmlError(w, 404, "NoSuchUpload", "no such upload")
		return
	}
	var req struct {
		Parts []struct {
			PartNumber int    `xml:"PartNumber"`
			ETag       string `xml:"ETag"`
		} `xml:"Part"`
	}
	if err := xml.Unmarshal(body, &req); err != nil || len(req.Parts) == 0 {
		xmlError(w, 400, "MalformedXML", "bad CompleteMultipartUpload")
		return
	}
	var data []byte
	for i, p := range req.Parts {
		part, ok := u.parts[p.PartNumber]
		sum := md5.Sum(part)
		if !ok || p.PartNumber != i+1 || p.ETag != `"`+hex.EncodeToString(sum[:])+`"` {
			xmlError(w, 400, "InvalidPart", "a part is missing or its ETag does not match")
			return
		}
		if i < len(req.Parts)-1 && len(part) < s.MinPart {
			xmlError(w, 400, "EntityTooSmall", "Your proposed upload is smaller than the minimum allowed object size.")
			return
		}
		data = append(data, part...)
	}
	objs[key] = &Object{Data: data, Header: u.header, Modified: time.Now().UTC(), Parts: len(req.Parts)}
	delete(s.uploads, id)
	fmt.Fprintf(w, `<CompleteMultipartUploadResult><Bucket>%s</Bucket><Key>%s</Key><ETag>"x-%d"</ETag></CompleteMultipartUploadResult>`, bucket, key, len(req.Parts))
}

// verify checks the Authorization header: the key id, the scope, the date (15 minutes), the signature over the
// request as received, and the payload hash against the body.
func (s *Server) verify(r *http.Request, body []byte) (code, msg string) {
	a := r.Header.Get("Authorization")
	rest, ok := strings.CutPrefix(a, "AWS4-HMAC-SHA256 ")
	if !ok {
		return "AccessDenied", "no SigV4 Authorization header"
	}
	fields := map[string]string{}
	for _, f := range strings.Split(rest, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(f), "=")
		fields[k] = v
	}
	cred := strings.Split(fields["Credential"], "/")
	if len(cred) != 5 || cred[4] != "aws4_request" || cred[3] != "s3" {
		return "AuthorizationHeaderMalformed", "bad credential scope"
	}
	if cred[0] != s.AccessKey {
		return "InvalidAccessKeyId", "The AWS Access Key Id you provided does not exist in our records."
	}
	if cred[2] != s.Region {
		return "AuthorizationHeaderMalformed", "the region '" + cred[2] + "' is wrong; expecting '" + s.Region + "'"
	}
	amzDate := r.Header.Get("X-Amz-Date")
	t, err := time.Parse("20060102T150405Z", amzDate)
	if err != nil || cred[1] != amzDate[:8] {
		return "AccessDenied", "bad x-amz-date"
	}
	if d := time.Since(t); d > 15*time.Minute || d < -15*time.Minute {
		return "RequestTimeTooSkewed", "The difference between the request time and the server's time is too large."
	}
	payload := r.Header.Get("X-Amz-Content-Sha256")
	sum := sha256.Sum256(body)
	if payload == "UNSIGNED-PAYLOAD" {
		return "AccessDenied", "the fake wants signed payloads"
	}
	signedNames := strings.Split(fields["SignedHeaders"], ";")
	if !contains(signedNames, "host") || !contains(signedNames, "x-amz-date") || !contains(signedNames, "x-amz-content-sha256") {
		return "AccessDenied", "host, x-amz-date and x-amz-content-sha256 must be signed"
	}
	var ch strings.Builder
	for _, n := range signedNames {
		v := r.Header.Values(n)
		if n == "host" {
			v = []string{r.Host}
		}
		for i := range v {
			v[i] = strings.Join(strings.Fields(v[i]), " ")
		}
		ch.WriteString(n + ":" + strings.Join(v, ",") + "\n")
	}
	creq := strings.Join([]string{r.Method, uriEncodePath(r.URL.Path), canonQuery(r.URL.RawQuery), ch.String(), fields["SignedHeaders"], payload}, "\n")
	cs := sha256.Sum256([]byte(creq))
	scope := strings.Join(cred[1:], "/")
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(cs[:])
	k := mac([]byte("AWS4"+s.SecretKey), cred[1])
	for _, p := range []string{cred[2], "s3", "aws4_request"} {
		k = mac(k, p)
	}
	if !hmac.Equal([]byte(hex.EncodeToString(mac(k, toSign))), []byte(fields["Signature"])) {
		return "SignatureDoesNotMatch", "The request signature we calculated does not match the signature you provided."
	}
	if payload != hex.EncodeToString(sum[:]) {
		return "XAmzContentSHA256Mismatch", "The provided 'x-amz-content-sha256' header does not match what was computed."
	}
	return "", ""
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func mac(k []byte, s string) []byte {
	m := hmac.New(sha256.New, k)
	m.Write([]byte(s))
	return m.Sum(nil)
}

// uriEncodePath encodes the decoded path the way S3 does: each byte outside A-Za-z0-9-_.~ and "/" as %XX.
func uriEncodePath(p string) string {
	if p == "" {
		return "/"
	}
	return encode(p, true)
}

func encode(s string, keepSlash bool) string {
	const hexd = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_', c == '.', c == '~', c == '/' && keepSlash:
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hexd[c>>4])
			b.WriteByte(hexd[c&15])
		}
	}
	return b.String()
}

// canonQuery sorts the query by encoded name, then value.
func canonQuery(raw string) string {
	q, _ := url.ParseQuery(raw)
	type kv struct{ k, v string }
	var pairs []kv
	for k, vs := range q {
		for _, v := range vs {
			pairs = append(pairs, kv{encode(k, false), encode(v, false)})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	out := make([]string, len(pairs))
	for i, p := range pairs {
		out[i] = p.k + "=" + p.v
	}
	return strings.Join(out, "&")
}
