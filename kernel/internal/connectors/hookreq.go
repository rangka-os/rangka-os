package connectors

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/edi"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Webhook bodies (contract 0086 §1, §2): a trigger's body: says how the raw bytes are read (json, form, text, none).
// hookReq holds one incoming request with its raw body, read once under the 1 MB limit, and the views verify,
// handshakes and emit take of it. The raw body is never logged.
type hookReq struct {
	r        *http.Request
	raw      []byte
	kind     string // json | form | text | none
	public   string // the site's public address (auth.issuer), no trailing slash; "" = the request's own
	received time.Time

	formDone bool
	form     url.Values
	formErr  error

	jsonDone bool
	jsonVal  any // decoded with UseNumber (signing text)
	jsonOK   bool

	timestamp string // the timestamp text of this request (0086 §4), once read
	signature string // the candidate signature that matched, as received
}

func newHookReq(r *http.Request, raw []byte, kind, public string, now time.Time) *hookReq {
	if kind == "" {
		kind = "json"
	}
	return &hookReq{r: r, raw: raw, kind: kind, public: strings.TrimRight(public, "/"), received: now}
}

func bodyKind(t map[string]any) string {
	if k := meta.Str(t, "body"); k != "" {
		return k
	}
	return "json"
}

// formValues parses a form body: urlencoded, or multipart/form-data when the request says so (text fields only).
func (h *hookReq) formValues() (url.Values, error) {
	if h.formDone {
		return h.form, h.formErr
	}
	h.formDone = true
	mt, params, _ := mime.ParseMediaType(h.r.Header.Get("Content-Type"))
	if mt == "multipart/form-data" && params["boundary"] != "" {
		out := url.Values{}
		mr := multipart.NewReader(bytes.NewReader(h.raw), params["boundary"])
		for {
			p, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				h.formErr = errors.New("body is not multipart form data")
				return nil, h.formErr
			}
			if p.FileName() != "" || p.FormName() == "" {
				continue // files of an inbound webhook are not kept (0086, out of scope)
			}
			b, err := io.ReadAll(p)
			if err != nil {
				h.formErr = errors.New("body is not multipart form data")
				return nil, h.formErr
			}
			out.Add(p.FormName(), string(b))
		}
		h.form = out
		return out, nil
	}
	v, err := url.ParseQuery(string(h.raw))
	if err != nil {
		h.formErr = errors.New("body is not form data")
		return nil, h.formErr
	}
	h.form = v
	return v, nil
}

// signedJSON is the body decoded for signing text (numbers keep the text the vendor sent).
func (h *hookReq) signedJSON() (any, bool) {
	if !h.jsonDone {
		h.jsonDone = true
		h.jsonVal, h.jsonOK = decodeSigned(h.raw)
	}
	return h.jsonVal, h.jsonOK
}

// data is the body as emit and for_each see it.
func (h *hookReq) data() (any, error) {
	switch h.kind {
	case "form":
		v, err := h.formValues()
		if err != nil {
			return nil, err
		}
		out := make(map[string]any, len(v))
		for k, vs := range v {
			if len(vs) == 1 {
				out[k] = vs[0]
				continue
			}
			l := make([]any, len(vs))
			for i, s := range vs {
				l[i] = s
			}
			out[k] = l
		}
		return out, nil
	case "text":
		if !utf8.Valid(h.raw) {
			return nil, errors.New("body is not UTF-8 text")
		}
		return string(h.raw), nil
	case "none":
		return nil, nil
	case "edi":
		// an EDIFACT or X12 interchange parsed into its tree (contract 0095 §5); an error names the code, segment and
		// offset, never the body
		tree, err := edi.Parse(h.raw, edi.DefaultLimits)
		if err != nil {
			return nil, errors.New("body is not an EDI interchange: " + err.Error())
		}
		return edi.ToMap(tree), nil
	}
	if len(bytes.TrimSpace(h.raw)) == 0 {
		return nil, errors.New("body is empty")
	}
	var body any
	if err := json.Unmarshal(h.raw, &body); err != nil {
		return nil, errors.New("body is not JSON")
	}
	return body, nil
}

// bodyPath reads {body.<path>} as signing text (0086 §3). A missing field or null is empty text (ok, present=false);
// an object or a list is an error.
func (h *hookReq) bodyPath(path string) (string, bool, error) {
	switch h.kind {
	case "form":
		v, err := h.formValues()
		if err != nil {
			return "", false, err
		}
		if vs, ok := v[path]; ok && len(vs) > 0 {
			return vs[0], true, nil
		}
		return "", false, nil
	case "json":
		body, ok := h.signedJSON()
		if !ok {
			return "", false, errors.New("body is not JSON")
		}
		return pathText(body, path)
	}
	return "", false, errors.New("body has no fields")
}

// pathText walks a dotted path; a numeric segment indexes a list.
func pathText(body any, path string) (string, bool, error) {
	cur := body
	for _, seg := range strings.Split(path, ".") {
		switch c := cur.(type) {
		case map[string]any:
			cur = c[seg]
		case []any:
			i, err := strconv.Atoi(seg)
			if err != nil || i < 0 || i >= len(c) {
				return "", false, nil
			}
			cur = c[i]
		default:
			return "", false, nil
		}
		if cur == nil {
			return "", false, nil
		}
	}
	switch v := cur.(type) {
	case string:
		return v, true, nil
	case json.Number:
		return v.String(), true, nil
	case bool:
		return strconv.FormatBool(v), true, nil
	case nil:
		return "", false, nil
	}
	return "", false, errors.New("a signed body value is an object or a list")
}

// url is the public URL the vendor called: the site's public address, else the request's scheme and host, then the
// path and query exactly as received.
func (h *hookReq) url() string {
	base := h.public
	if base == "" {
		scheme := "http"
		if h.r.TLS != nil {
			scheme = "https"
		}
		base = scheme + "://" + h.r.Host
	}
	return base + h.r.URL.RequestURI()
}

// formSorted is Twilio's string: every field sorted by name, name + value, a repeated name once per value with its
// values sorted.
func (h *hookReq) formSorted() (string, bool) {
	v, err := h.formValues()
	if err != nil {
		return "", false
	}
	names := make([]string, 0, len(v))
	for k := range v {
		names = append(names, k)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, k := range names {
		vs := append([]string(nil), v[k]...)
		sort.Strings(vs)
		for _, x := range vs {
			b.WriteString(k)
			b.WriteString(x)
		}
	}
	return b.String(), true
}

// headerMap is the request headers with lower-case names, first value.
func (h *hookReq) headerMap() map[string]any {
	out := make(map[string]any, len(h.r.Header))
	for k, vs := range h.r.Header {
		if len(vs) > 0 {
			out[strings.ToLower(k)] = vs[0]
		}
	}
	return out
}

// queryMap is the query string with dotted names nested (hub.mode), first value.
func (h *hookReq) queryMap() map[string]any {
	q := map[string]any{}
	for k, vs := range h.r.URL.Query() {
		cur := q
		parts := strings.Split(k, ".")
		for i, p := range parts {
			if i == len(parts)-1 {
				if _, isMap := cur[p].(map[string]any); !isMap {
					cur[p] = vs[0]
				}
				break
			}
			next, ok := cur[p].(map[string]any)
			if !ok {
				next = map[string]any{}
				cur[p] = next
			}
			cur = next
		}
	}
	return q
}
