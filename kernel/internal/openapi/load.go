// Package openapi turns an OpenAPI 3.0 or 3.1 document into a draft connector.rk (contract 0078): hosts from the
// servers, auth from the security schemes, one action per selected operation. The document is data only: $ref is
// resolved inside it, nothing is fetched while reading it, and nothing in it runs.
package openapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// Limits on a document (contract 0078 §7).
const (
	MaxSize  = 5 << 20 // bytes, file or response
	MaxDepth = 64      // nesting of mappings and lists
	maxHops  = 32      // $ref hops while resolving one value
)

// Error is a document or draft the generator refuses, with a stable code.
type Error struct {
	Code string
	Msg  string
}

func (e *Error) Error() string { return e.Code + ": " + e.Msg }

func fail(code, format string, a ...any) error {
	return &Error{Code: code, Msg: fmt.Sprintf(format, a...)}
}

// Obj is a mapping of the document that keeps its key order.
type Obj struct {
	Keys []string
	M    map[string]any
}

func newObj() *Obj { return &Obj{M: map[string]any{}} }

// Set adds or replaces k; a new key goes last.
func (o *Obj) Set(k string, v any) *Obj {
	if _, ok := o.M[k]; !ok {
		o.Keys = append(o.Keys, k)
	}
	o.M[k] = v
	return o
}

// Get returns the value at k (nil on a nil Obj).
func (o *Obj) Get(k string) any {
	if o == nil {
		return nil
	}
	return o.M[k]
}

// Obj returns the mapping at k, or nil.
func (o *Obj) Obj(k string) *Obj { x, _ := o.Get(k).(*Obj); return x }

// Str returns the text at k, or "".
func (o *Obj) Str(k string) string { x, _ := o.Get(k).(string); return x }

// List returns the list at k, or nil.
func (o *Obj) List(k string) []any { x, _ := o.Get(k).([]any); return x }

// Doc is a loaded OpenAPI document.
type Doc struct {
	Root    *Obj
	Version string // the openapi field, e.g. 3.0.3
	SHA256  string // of the bytes read
}

// Load reads an OpenAPI 3.0 or 3.1 document, JSON or YAML. name is used in error messages only.
func Load(data []byte, name string) (*Doc, error) {
	if len(data) > MaxSize {
		return nil, fail("spec_too_large", "%s is %d bytes; the limit is %d", name, len(data), MaxSize)
	}
	sum := sha256.Sum256(data)
	text := bytes.TrimPrefix(data, []byte("\ufeff"))
	trimmed := bytes.TrimSpace(text)
	var v any
	var err error
	if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
		v, err = decodeJSON(trimmed)
	} else {
		if d := flowDepth(text); d > MaxDepth {
			return nil, fail("spec_too_deep", "%s nests deeper than %d levels", name, MaxDepth)
		}
		root, perr := rk.ParseLoose(string(text), name)
		if perr != nil {
			if perr.Code == "anchor" {
				return nil, fail("spec_yaml", "%s: YAML anchors and aliases are not read; expand them first (line %d)", name, perr.Line)
			}
			return nil, fail("spec_yaml", "%s is neither JSON nor YAML this reader understands: %s", name, perr.Error())
		}
		v, err = fromNode(root, 0)
	}
	if err != nil {
		var e *Error
		if errors.As(err, &e) {
			return nil, err
		}
		return nil, fail("spec_json", "%s: %v", name, err)
	}
	root, ok := v.(*Obj)
	if !ok {
		return nil, fail("spec_shape", "%s is not a mapping at the top", name)
	}
	if sw := root.Get("swagger"); sw != nil {
		return nil, fail("openapi_version", "%s is Swagger %v; convert it to OpenAPI 3 first", name, sw)
	}
	ver := fmt.Sprint(root.Get("openapi"))
	if !strings.HasPrefix(ver, "3.0") && !strings.HasPrefix(ver, "3.1") {
		return nil, fail("openapi_version", "%s has openapi %q; only 3.0 and 3.1 are read", name, ver)
	}
	return &Doc{Root: root, Version: ver, SHA256: hex.EncodeToString(sum[:])}, nil
}

// decodeJSON decodes keeping key order, refusing nesting deeper than MaxDepth while it reads.
func decodeJSON(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	v, err := jsonValue(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("extra data after the document")
	}
	return v, nil
}

func jsonValue(dec *json.Decoder, depth int) (any, error) {
	if depth > MaxDepth {
		return nil, fail("spec_too_deep", "the document nests deeper than %d levels", MaxDepth)
	}
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch x := t.(type) {
	case json.Delim:
		switch x {
		case '{':
			o := newObj()
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k, _ := kt.(string)
				v, err := jsonValue(dec, depth+1)
				if err != nil {
					return nil, err
				}
				o.Set(k, v)
			}
			_, err := dec.Token()
			return o, err
		case '[':
			l := []any{}
			for dec.More() {
				v, err := jsonValue(dec, depth+1)
				if err != nil {
					return nil, err
				}
				l = append(l, v)
			}
			_, err := dec.Token()
			return l, err
		}
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i, nil
		}
		f, _ := x.Float64()
		return f, nil
	}
	return t, nil
}

func fromNode(n *rk.Node, depth int) (any, error) {
	if depth > MaxDepth {
		return nil, fail("spec_too_deep", "the document nests deeper than %d levels", MaxDepth)
	}
	if n == nil {
		return nil, nil
	}
	switch n.Kind {
	case rk.MapNode:
		o := newObj()
		for i, k := range n.Keys {
			v, err := fromNode(n.Vals[i], depth+1)
			if err != nil {
				return nil, err
			}
			o.Set(k.Value, v)
		}
		return o, nil
	case rk.SeqNode:
		l := make([]any, 0, len(n.Items))
		for _, it := range n.Items {
			v, err := fromNode(it, depth+1)
			if err != nil {
				return nil, err
			}
			l = append(l, v)
		}
		return l, nil
	}
	return n.Data(), nil
}

// flowDepth is the deepest nesting of YAML flow brackets outside quotes, checked before parsing so a document of
// nested brackets cannot make the reader recurse without end.
func flowDepth(b []byte) int {
	depth, most := 0, 0
	var quote byte
	for _, c := range b {
		switch {
		case quote != 0:
			if c == quote || c == '\n' {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '[' || c == '{':
			depth++
			if depth > most {
				most = depth
			}
		case c == ']' || c == '}':
			if depth > 0 {
				depth--
			}
		}
	}
	return most
}

// resolve follows local $ref pointers ("#/components/schemas/Pet") up to maxHops. A remote or broken $ref gives nil
// and the reason.
func (d *Doc) resolve(v any) (*Obj, string) {
	o, _ := v.(*Obj)
	for hops := 0; o != nil; hops++ {
		ref, ok := o.Get("$ref").(string)
		if !ok {
			return o, ""
		}
		if hops >= maxHops {
			return nil, fmt.Sprintf("$ref chain longer than %d at %s", maxHops, ref)
		}
		if !strings.HasPrefix(ref, "#/") {
			return nil, fmt.Sprintf("$ref %s is not inside the document (remote references are not followed)", ref)
		}
		var cur any = d.Root
		for _, part := range strings.Split(ref[2:], "/") {
			// a URI fragment: percent-decoded first (RFC 6901 §6), then ~1 and ~0
			if p, err := url.PathUnescape(part); err == nil {
				part = p
			}
			part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
			switch c := cur.(type) {
			case *Obj:
				cur = c.Get(part)
			case []any:
				i, err := strconv.Atoi(part)
				if err != nil || i < 0 || i >= len(c) {
					cur = nil
				} else {
					cur = c[i]
				}
			default:
				cur = nil
			}
		}
		next, ok := cur.(*Obj)
		if !ok {
			return nil, fmt.Sprintf("$ref %s points at nothing", ref)
		}
		o = next
	}
	return nil, ""
}
