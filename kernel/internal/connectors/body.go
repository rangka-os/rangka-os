package connectors

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"mime"
	"mime/multipart"
	"net/textproto"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Request bodies other than JSON (contract 0083): an action's request.encoding picks how the rendered body is sent.
//
//	json       the default: the rendered body marshalled once (unchanged)
//	form       application/x-www-form-urlencoded: nested maps as a[b], lists by request.arrays
//	multipart  multipart/form-data: the same names as a form, plus file parts from file inputs
//	raw        one file input's bytes, or a text template, with the action's Content-Type
//	xml        a text template whose placeholder values are XML-escaped
//
// File bytes come only from attachments of the call's org (contract 0011), looked up by id, and are streamed.

// ErrRequestFile is a file input the kernel cannot send: an unknown attachment, files off, or too many bytes.
var ErrRequestFile = errors.New("request_file")

// ErrRequestBody is a rendered body the kernel refuses to encode: a map or list in a text placeholder, a bracket in
// an input's map key (contract 0083 §2, §4, §5). Not retried: the same input renders the same way.
var ErrRequestBody = errors.New("request_body")

// maxRequestFiles is the most file bytes one request sends (contract 0083 §7).
const maxRequestFiles = 50 << 20

// File is an attachment a file input names; Open streams its bytes.
type File struct {
	ID          string
	Name        string
	ContentType string
	Size        int64
	Open        func() (io.ReadCloser, error)
}

// Encodings of contract 0083 §1.
const (
	encJSON      = "json"
	encForm      = "form"
	encMultipart = "multipart"
	encRaw       = "raw"
	encXML       = "xml"
)

func encodingOf(req map[string]any) string {
	if e := meta.Str(req, "encoding"); e != "" {
		return e
	}
	return encJSON
}

// bodySeg is one piece of a streamed body: bytes in memory, or a file read when the body is sent.
type bodySeg struct {
	data []byte
	file *File
}

// HasBody says whether the request sends a body.
func (r *Rendered) HasBody() bool { return r.BodyBytes != nil || r.stream != nil }

// OpenBody returns a fresh reader over the exact bytes sent (nil when there is no body). A streamed body opens its
// files as it reaches them, so it may be read again (a redirect, a signature digest).
func (r *Rendered) OpenBody() io.ReadCloser {
	switch {
	case r.stream != nil:
		return &segReader{segs: r.stream}
	case r.BodyBytes != nil:
		return io.NopCloser(bytes.NewReader(r.BodyBytes))
	}
	return nil
}

// BodyLength is the exact number of bytes OpenBody yields.
func (r *Rendered) BodyLength() int64 {
	if r.stream == nil {
		return int64(len(r.BodyBytes))
	}
	var n int64
	for _, s := range r.stream {
		if s.file != nil {
			n += s.file.Size
		} else {
			n += int64(len(s.data))
		}
	}
	return n
}

// bodySum is the SHA-256 of the exact bytes sent (of nothing when there is no body); a streamed body is read once for
// it. Every signer hashes through this (contract 0083 §8, "Merging with 0077"): a streamed body has no BodyBytes.
func (r *Rendered) bodySum() ([]byte, error) {
	h := sha256.New()
	if rc := r.OpenBody(); rc != nil {
		defer rc.Close()
		if _, err := io.Copy(h, rc); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrRequestFile, err)
		}
	}
	return h.Sum(nil), nil
}

// bodyBytes is the exact bytes sent; a streamed body is read for it ({request.body}, which signs at most maxSignBody).
func (r *Rendered) bodyBytes() ([]byte, error) {
	if r.stream == nil {
		return r.BodyBytes, nil
	}
	rc := r.OpenBody()
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRequestFile, err)
	}
	return b, nil
}

// bodyDigest is base64(SHA-256) of the bytes sent ({request.digest}).
func (r *Rendered) bodyDigest() (string, error) {
	sum, err := r.bodySum()
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(sum), nil
}

// bodyDigestHex is lowercase hex SHA-256 of the bytes sent (a SigV4 payload hash, 0077 {request.digest_hex}).
func (r *Rendered) bodyDigestHex() (string, error) {
	sum, err := r.bodySum()
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(sum), nil
}

type segReader struct {
	segs []bodySeg
	i    int
	cur  io.Reader
	cl   io.Closer
}

func (s *segReader) Read(p []byte) (int, error) {
	for {
		if s.cur == nil {
			if s.i >= len(s.segs) {
				return 0, io.EOF
			}
			seg := s.segs[s.i]
			s.i++
			if seg.file == nil {
				s.cur = bytes.NewReader(seg.data)
				continue
			}
			rc, err := seg.file.Open()
			if err != nil {
				return 0, fmt.Errorf("%w: attachment %s: %v", ErrRequestFile, seg.file.ID, err)
			}
			// never more than the size the Content-Length announced
			s.cur, s.cl = io.LimitReader(rc, seg.file.Size), rc
		}
		n, err := s.cur.Read(p)
		if err == io.EOF {
			s.closeCur()
			if n > 0 {
				return n, nil
			}
			continue
		}
		return n, err
	}
}

func (s *segReader) closeCur() {
	if s.cl != nil {
		s.cl.Close()
	}
	s.cur, s.cl = nil, nil
}

func (s *segReader) Close() error {
	s.closeCur()
	s.i = len(s.segs)
	return nil
}

var inputPlaceholder = regexp.MustCompile(`^\{input\.([a-z_][a-z0-9_]*)\}$`)

// fileInputs are the action's inputs with type: file.
func fileInputs(a map[string]any) map[string]bool {
	out := map[string]bool{}
	for _, x := range meta.AsList(a["input"]) {
		f := meta.AsMap(x)
		if meta.Str(f, "type") == "file" {
			out[meta.Str(f, "name")] = true
		}
	}
	return out
}

// fileValue reads a body value that is exactly {input.<file input>}, or a list of such placeholders, from the input.
func fileValue(x any, files map[string]bool, in map[string]any) (any, bool) {
	if s, ok := x.(string); ok {
		if m := inputPlaceholder.FindStringSubmatch(s); m != nil && files[m[1]] {
			return in[m[1]], true
		}
		return nil, false
	}
	l, ok := x.([]any)
	if !ok || len(l) == 0 {
		return nil, false
	}
	out := []any{}
	for _, item := range l {
		v, ok := fileValue(item, files, in)
		if !ok {
			return nil, false
		}
		if v != nil {
			out = append(out, v)
		}
	}
	return out, true
}

// fileIDs turns a file input's value into attachment ids: an id, an object with id, or a list of these.
func fileIDs(v any) ([]string, error) {
	switch t := v.(type) {
	case nil:
		return nil, nil
	case string:
		if t == "" {
			return nil, nil
		}
		return []string{t}, nil
	case map[string]any:
		id, _ := t["id"].(string)
		if id == "" {
			return nil, fmt.Errorf("%w: a file input object needs an attachment id", ErrRequestFile)
		}
		return []string{id}, nil
	case []any:
		var out []string
		for _, x := range t {
			ids, err := fileIDs(x)
			if err != nil {
				return nil, err
			}
			out = append(out, ids...)
		}
		return out, nil
	}
	return nil, fmt.Errorf("%w: a file input holds an attachment id, not %T", ErrRequestFile, v)
}

// scalarText is a form or multipart value as text (contract 0083 §2).
func scalarText(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case bool:
		return strconv.FormatBool(t)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case int32:
		return strconv.FormatInt(int64(t), 10)
	case uint64:
		return strconv.FormatUint(t, 10)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(t), 'f', -1, 32)
	case json.Number:
		return t.String()
	case time.Time:
		return t.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprint(v)
}

// isComposite is a map or a list.
func isComposite(v any) bool {
	switch v.(type) {
	case map[string]any, []any:
		return true
	}
	return false
}

// compactJSON is v as compact JSON without HTML escaping.
func compactJSON(v any) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

// headerJSON is a map or list header value as compact JSON with every non-ASCII character as \uXXXX (contract 0083
// §6: Dropbox-API-Arg).
func headerJSON(v any) (string, error) {
	s, err := compactJSON(v)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r < utf8.RuneSelf && r != 0x7f:
			b.WriteRune(r)
		case r > 0xFFFF:
			r -= 0x10000
			fmt.Fprintf(&b, `\u%04x\u%04x`, 0xD800+(r>>10), 0xDC00+(r&0x3FF))
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}
	return b.String(), nil
}

// formPair is one flattened name and its text, or a file.
type formPair struct {
	name  string
	value string
	json  bool
	file  *File
}

// flattenBody turns a rendered form or multipart body into pairs (contract 0083 §2): top-level keys as written,
// nested maps as [key], lists by arrays, json_fields as one JSON text. Keys are sorted at every level.
func flattenBody(body map[string]any, arrays string, jsonFields map[string]bool) ([]formPair, error) {
	var out []formPair
	var bad error
	var walk func(name string, v any)
	walk = func(name string, v any) {
		switch t := v.(type) {
		case nil:
		case map[string]any:
			keys := make([]string, 0, len(t))
			for k := range t {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				// a nested key comes from the file or from input: a bracket in it would address another path
				if strings.ContainsAny(k, "[]") {
					if bad == nil {
						bad = fmt.Errorf("%w: key %q under %s has a bracket", ErrRequestBody, k, name)
					}
					continue
				}
				walk(name+"["+k+"]", t[k])
			}
		case []any:
			// nulls are dropped and the rest numbered without gaps (contract 0083 §2)
			i := 0
			for _, x := range t {
				switch x.(type) {
				case nil:
					continue
				case map[string]any, []any:
					walk(name+"["+strconv.Itoa(i)+"]", x)
				default:
					walk(listName(name, i, arrays), x)
				}
				i++
			}
		default:
			out = append(out, formPair{name: name, value: scalarText(v)})
		}
	}
	keys := make([]string, 0, len(body))
	for k := range body {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if jsonFields[k] {
			if body[k] == nil {
				continue
			}
			s, err := compactJSON(body[k])
			if err != nil {
				return nil, fmt.Errorf("body %s: %w", k, err)
			}
			out = append(out, formPair{name: k, value: s, json: true})
			continue
		}
		walk(k, body[k])
	}
	if bad != nil {
		return nil, bad
	}
	return out, nil
}

func listName(name string, i int, arrays string) string {
	switch arrays {
	case "brackets":
		return name + "[]"
	case "repeat":
		return name
	}
	return name + "[" + strconv.Itoa(i) + "]"
}

// formEncode joins pairs as application/x-www-form-urlencoded, in order.
func formEncode(pairs []formPair) []byte {
	var b strings.Builder
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(url.QueryEscape(p.name))
		b.WriteByte('=')
		b.WriteString(url.QueryEscape(p.value))
	}
	return []byte(b.String())
}

var quoteEscaper = strings.NewReplacer("\\", "\\\\", `"`, "\\\"", "\r", "", "\n", "")

// multipartBody builds a multipart/form-data body: text parts first, then file parts; files are streamed segments.
func multipartBody(pairs []formPair, boundary string) ([]bodySeg, string, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if err := w.SetBoundary(boundary); err != nil {
		return nil, "", err
	}
	var segs []bodySeg
	for _, p := range pairs {
		if p.file != nil {
			continue
		}
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", `form-data; name="`+quoteEscaper.Replace(p.name)+`"`)
		if p.json {
			h.Set("Content-Type", "application/json")
		}
		pw, err := w.CreatePart(h)
		if err != nil {
			return nil, "", err
		}
		io.WriteString(pw, p.value)
	}
	for _, p := range pairs {
		if p.file == nil {
			continue
		}
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", `form-data; name="`+quoteEscaper.Replace(p.name)+`"; filename="`+quoteEscaper.Replace(p.file.Name)+`"`)
		h.Set("Content-Type", safeContentType(p.file.ContentType))
		if _, err := w.CreatePart(h); err != nil {
			return nil, "", err
		}
		segs = append(segs, bodySeg{data: bytes.Clone(buf.Bytes())}, bodySeg{file: p.file})
		buf.Reset()
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	segs = append(segs, bodySeg{data: bytes.Clone(buf.Bytes())})
	return segs, w.FormDataContentType(), nil
}

// newBoundary is a random multipart boundary (chosen once per call, so a signature digest and the send agree).
func newBoundary() string {
	const chars = "0123456789abcdefghijklmnopqrstuvwxyz"
	b := make([]byte, 30)
	for i := range b {
		b[i] = chars[rand.IntN(len(chars))]
	}
	return "rangka" + string(b)
}

// xmlText escapes a placeholder value for an XML body (contract 0083 §5).
func xmlText(s string) string {
	var b strings.Builder
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

// safeContentType is a stored attachment's content type re-formatted from its parsed media type, so a bad row cannot
// inject a header line; anything unparsable is application/octet-stream (contract 0083 §3).
func safeContentType(ct string) string {
	mt, params, err := mime.ParseMediaType(ct)
	if err != nil {
		return "application/octet-stream"
	}
	if out := mime.FormatMediaType(mt, params); out != "" {
		return out
	}
	return "application/octet-stream"
}

// jsonStringText escapes a value for the inside of a JSON string (a raw text body sent as JSON, contract 0083 §4).
func jsonStringText(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}

// isXMLType is */xml or a +xml media type.
func isXMLType(ct string) bool {
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	return strings.HasSuffix(mt, "/xml") || strings.HasSuffix(mt, "+xml")
}

// headerValue finds a header case-insensitively.
func headerValue(h map[string]string, name string) (string, bool) {
	for k, v := range h {
		if strings.EqualFold(k, name) {
			return v, true
		}
	}
	return "", false
}

// isJSONType is application/json or a +json media type.
func isJSONType(ct string) bool {
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	return mt == "application/json" || strings.HasSuffix(mt, "+json")
}

// pendingBody is the body as rendered, before it is encoded: the rendered tree, raw file input values by body key
// (multipart), the file of a raw body.
type pendingBody struct {
	enc      string
	rendered any
	files    map[string]any
	rawFile  any
	isFile   bool
	present  bool
}

// renderBody fills the placeholders of an action's body for its encoding. Text bodies (raw, xml) keep a placeholder
// without a value as empty text; xml escapes every value.
func renderBody(enc string, b any, files map[string]bool, in map[string]any, headers map[string]string, render func(any, bool) any,
	lookup func(name string, inURL, inQuery bool) (any, bool)) (pendingBody, error) {
	p := pendingBody{enc: enc, present: true}
	var bad error
	text := func(escape func(string) string) any {
		return template(b, true, func(name string, _, _ bool) (any, bool) {
			v, ok := lookup(name, false, false)
			if !ok {
				return nil, false
			}
			if isComposite(v) && bad == nil {
				// a text body has no shape for a map or a list: refuse rather than send Go syntax
				bad = fmt.Errorf("%w: {%s} holds a map or a list, which a %s body cannot carry", ErrRequestBody, name, enc)
			}
			return escape(scalarText(v)), true
		})
	}
	switch enc {
	case encForm, encMultipart:
		rest := map[string]any{}
		for k, x := range meta.AsMap(b) {
			if enc == encMultipart {
				if v, ok := fileValue(x, files, in); ok {
					if p.files == nil {
						p.files = map[string]any{}
					}
					p.files[k] = v
					continue
				}
			}
			rest[k] = x
		}
		p.rendered = render(rest, false)
	case encRaw:
		if v, ok := fileValue(b, files, in); ok {
			p.rawFile, p.isFile = v, true
			return p, nil
		}
		// raw text is filled as is, unless it is declared JSON or XML: then each value is escaped for that syntax
		escape := func(s string) string { return s }
		if ct, ok := headerValue(headers, "Content-Type"); ok && isJSONType(ct) {
			escape = jsonStringText
		} else if ok && isXMLType(ct) {
			escape = xmlText
		}
		p.rendered = text(escape)
	case encXML:
		p.rendered = text(xmlText)
	default:
		p.rendered = render(b, false)
	}
	return p, bad
}

// encode turns the rendered body into the bytes (or streamed segments) sent, and sets the Content-Type
// (contract 0083 §2–§6). It runs only for a method that sends a body.
func (r *Resolver) encode(ctx context.Context, org string, req map[string]any, p pendingBody, out *Rendered) error {
	declared, hasDeclared := headerValue(out.Headers, "Content-Type")
	switch p.enc {
	case encJSON:
		if p.rendered == nil {
			return nil
		}
		b, err := json.Marshal(p.rendered)
		if err != nil {
			return fmt.Errorf("body: %w", err)
		}
		out.BodyBytes = b
		out.ContentType = "application/json"
		if hasDeclared && isJSONType(declared) {
			out.ContentType = declared
		}
	case encForm, encMultipart:
		jf := map[string]bool{}
		for _, x := range meta.AsList(req["json_fields"]) {
			jf[fmt.Sprint(x)] = true
		}
		arrays := meta.Str(req, "arrays")
		pairs, err := flattenBody(meta.AsMap(p.rendered), arrays, jf)
		if err != nil {
			return err
		}
		if p.enc == encForm {
			out.BodyBytes = formEncode(pairs)
			out.ContentType = "application/x-www-form-urlencoded"
			return nil
		}
		keys := make([]string, 0, len(p.files))
		for k := range p.files {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		total := int64(0)
		for _, k := range keys {
			ids, err := fileIDs(p.files[k])
			if err != nil {
				return err
			}
			_, list := p.files[k].([]any)
			for i, id := range ids {
				f, err := r.file(ctx, org, id, &total)
				if err != nil {
					return err
				}
				name := k
				if list {
					name = listName(k, i, arrays)
				}
				pairs = append(pairs, formPair{name: name, file: f})
			}
		}
		segs, ct, err := multipartBody(pairs, newBoundary())
		if err != nil {
			return fmt.Errorf("body: %w", err)
		}
		out.stream, out.ContentType = segs, ct
	case encRaw:
		if p.isFile {
			ids, err := fileIDs(p.rawFile)
			if err != nil {
				return err
			}
			if len(ids) != 1 {
				return fmt.Errorf("%w: a raw body sends exactly one attachment, not %d", ErrRequestFile, len(ids))
			}
			total := int64(0)
			f, err := r.file(ctx, org, ids[0], &total)
			if err != nil {
				return err
			}
			out.stream = []bodySeg{{file: f}}
			out.ContentType = safeContentType(f.ContentType)
		} else {
			s, _ := p.rendered.(string)
			out.BodyBytes = []byte(s)
			out.ContentType = "text/plain; charset=utf-8"
		}
		if hasDeclared && declared != "" {
			out.ContentType = declared
		}
	case encXML:
		s, _ := p.rendered.(string)
		out.BodyBytes = []byte(s)
		out.ContentType = "application/xml; charset=utf-8"
		if hasDeclared && declared != "" {
			out.ContentType = declared
		}
	default:
		return fmt.Errorf("request.encoding %q is not json, form, multipart, raw or xml", p.enc)
	}
	return nil
}

// file looks up one attachment of the org and counts its bytes against the request's limit.
func (r *Resolver) file(ctx context.Context, org, id string, total *int64) (*File, error) {
	if r.Attachments == nil {
		return nil, fmt.Errorf("%w: attachments are off on this site (files disabled)", ErrRequestFile)
	}
	f, err := r.Attachments(ctx, org, id)
	if err != nil {
		return nil, err
	}
	if *total += f.Size; *total > maxRequestFiles {
		return nil, fmt.Errorf("%w: files over %d MB in one request", ErrRequestFile, maxRequestFiles>>20)
	}
	return f, nil
}

// AttachmentFile is the Resolver's Attachments for a site with files on: a row of the org's rk_attachments (contract
// 0011), its bytes from the files store by SHA-256. Never a path, and never another org's file.
func (rt *Runtime) AttachmentFile(ctx context.Context, org, id string) (*File, error) {
	if rt.Files == nil {
		return nil, fmt.Errorf("%w: attachments are off on this site (files disabled)", ErrRequestFile)
	}
	row, err := store.GetAttachment(ctx, rt.DB, org, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%w: attachment %s not found", ErrRequestFile, id)
	}
	if err != nil {
		return nil, err
	}
	files, sum := rt.Files, row.SHA256
	return &File{ID: row.ID, Name: row.Filename, ContentType: row.ContentType, Size: row.Size,
		Open: func() (io.ReadCloser, error) { return files.Open(org, sum) }}, nil
}
