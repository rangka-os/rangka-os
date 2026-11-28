package connectors

import (
	"bufio"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// XML answers (contract 0093 §1, §2): an action with response: xml (or soap) reads its answer as XML into maps, lists
// and texts that output: reads with CEL. There are no DTDs: a document with <!DOCTYPE (or any other <! declaration)
// is refused, so no external entity is ever fetched and no entity is ever expanded.

// ErrResponseXML is an answer the kernel could not read as XML (contract 0093 §1); never retried.
var ErrResponseXML = errors.New("response_xml")

// Limits of contract 0093 §2 (the answer itself is cut at maxResponse).
const (
	xmlMaxDepth = 64
	xmlMaxNodes = 20000
)

const xsiNS = "http://www.w3.org/2001/XMLSchema-instance"

type xmlNode struct {
	name     string
	space    string // the element's namespace URI (SOAP checks its envelope by it)
	attrs    [][2]string
	children []*xmlNode
	text     strings.Builder
	null     bool
}

// parseXML reads one XML document into {<root local name>: <value>} (contract 0093 §2).
func parseXML(raw []byte) (map[string]any, error) {
	root, err := readXMLTree(raw)
	if err != nil {
		return nil, err
	}
	return map[string]any{root.name: root.value()}, nil
}

func xmlErr(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrResponseXML}, args...)...)
}

// readXMLTree parses raw into a tree, refusing declarations, deep or large documents and unknown encodings.
func readXMLTree(raw []byte) (*xmlNode, error) {
	raw = bytes.TrimPrefix(raw, []byte("\xEF\xBB\xBF")) // a UTF-8 byte order mark (some SOAP stacks send one)
	d := xml.NewDecoder(bytes.NewReader(raw))
	d.Strict = true
	d.Entity = nil // only the five predefined entities and character references
	d.CharsetReader = xmlCharset
	var stack []*xmlNode
	var root *xmlNode
	nodes := 0
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, xmlErr("%v", err)
		}
		switch t := tok.(type) {
		case xml.Directive:
			return nil, xmlErr("a document type declaration (<!%s) is not allowed", firstWord(string(t)))
		case xml.StartElement:
			if root != nil && len(stack) == 0 {
				return nil, xmlErr("more than one root element")
			}
			if len(stack) >= xmlMaxDepth {
				return nil, xmlErr("nested deeper than %d levels", xmlMaxDepth)
			}
			n := &xmlNode{name: t.Name.Local, space: t.Name.Space}
			nodes++
			for _, a := range t.Attr {
				if a.Name.Space == "xmlns" || (a.Name.Space == "" && a.Name.Local == "xmlns") {
					continue
				}
				if a.Name.Local == "nil" && (a.Name.Space == "xsi" || a.Name.Space == xsiNS) {
					if v := strings.TrimSpace(a.Value); v == "true" || v == "1" {
						n.null = true
					}
				}
				n.attrs = append(n.attrs, [2]string{a.Name.Local, a.Value})
				nodes++
			}
			if nodes > xmlMaxNodes {
				return nil, xmlErr("more than %d elements and attributes", xmlMaxNodes)
			}
			if len(stack) > 0 {
				p := stack[len(stack)-1]
				p.children = append(p.children, n)
			} else {
				root = n
			}
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) == 0 {
				return nil, xmlErr("unexpected end element %s", t.Name.Local)
			}
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if len(stack) == 0 {
				if len(bytes.TrimSpace(t)) > 0 {
					return nil, xmlErr("text outside the root element")
				}
				continue
			}
			stack[len(stack)-1].text.Write(t)
		}
	}
	if root == nil {
		return nil, xmlErr("no root element")
	}
	if len(stack) > 0 {
		return nil, xmlErr("element %s is not closed", stack[len(stack)-1].name)
	}
	return root, nil
}

func firstWord(s string) string {
	if f := strings.Fields(s); len(f) > 0 {
		return f[0]
	}
	return ""
}

// xmlCharset accepts the declared encodings of contract 0093 §2: UTF-8 (read natively), US-ASCII and ISO-8859-1.
func xmlCharset(label string, in io.Reader) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "utf-8", "utf8":
		return in, nil
	case "us-ascii", "ascii":
		return &asciiReader{r: bufio.NewReader(in)}, nil
	case "iso-8859-1", "latin1", "latin-1", "iso8859-1":
		return &latin1Reader{r: bufio.NewReader(in)}, nil
	}
	return nil, fmt.Errorf("encoding %q is not supported (use UTF-8)", label)
}

type asciiReader struct{ r *bufio.Reader }

func (a *asciiReader) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	for _, b := range p[:n] {
		if b >= 0x80 {
			return 0, errors.New("a byte outside US-ASCII")
		}
	}
	return n, err
}

type latin1Reader struct {
	r       *bufio.Reader
	pending []byte
}

func (l *latin1Reader) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		if len(l.pending) > 0 {
			c := copy(p[n:], l.pending)
			l.pending = l.pending[c:]
			n += c
			continue
		}
		b, err := l.r.ReadByte()
		if err != nil {
			if n > 0 {
				return n, nil
			}
			return 0, err
		}
		if b < 0x80 {
			p[n] = b
			n++
			continue
		}
		var buf [2]byte
		w := utf8.EncodeRune(buf[:], rune(b))
		l.pending = append(l.pending[:0], buf[:w]...)
	}
	return n, nil
}

func blank(s string) bool { return strings.TrimSpace(s) == "" }

// value is an element as contract 0093 §2 reads it.
func (n *xmlNode) value() any {
	if n.null {
		return nil
	}
	text := n.text.String()
	if len(n.attrs) == 0 && len(n.children) == 0 {
		if blank(text) {
			return ""
		}
		return text
	}
	out := map[string]any{}
	for _, a := range n.attrs {
		out["@"+a[0]] = a[1]
	}
	for _, c := range n.children {
		v := c.value()
		prev, seen := out[c.name]
		if !seen {
			out[c.name] = v
			continue
		}
		if l, ok := prev.(xmlList); ok {
			out[c.name] = append(l, v)
		} else {
			out[c.name] = xmlList{prev, v}
		}
	}
	if !blank(text) {
		out["#text"] = text
	}
	return finishLists(out)
}

// xmlList marks a list made of repeated siblings while a map is built; finishLists turns it into []any.
type xmlList []any

func finishLists(m map[string]any) map[string]any {
	for k, v := range m {
		if l, ok := v.(xmlList); ok {
			m[k] = []any(l)
		}
	}
	return m
}

// applyLists makes every value at the dotted paths a list (contract 0093 §2 lists:): one element becomes a one-item
// list; an absent one stays absent. A list met on the way applies the rest of the path to each item.
func applyLists(v any, paths []string) any {
	for _, p := range paths {
		if p = strings.TrimSpace(p); p != "" {
			v = listAt(v, strings.Split(p, "."))
		}
	}
	return v
}

func listAt(v any, path []string) any {
	switch t := v.(type) {
	case []any:
		for i := range t {
			t[i] = listAt(t[i], path)
		}
		return t
	case map[string]any:
		x, ok := t[path[0]]
		if !ok {
			return t
		}
		if len(path) == 1 {
			if _, isList := x.([]any); !isList {
				t[path[0]] = []any{x}
			}
			return t
		}
		t[path[0]] = listAt(x, path[1:])
		return t
	}
	return v
}

// responseSpec is an action's response: (contract 0093 §1): json (default), xml or soap, with the lists paths. An
// action with request.soap reads soap.
func responseSpec(a map[string]any) (format string, lists []string) {
	switch r := a["response"].(type) {
	case string:
		format = r
	case map[string]any:
		format = meta.Str(r, "format")
		for _, x := range meta.AsList(r["lists"]) {
			if s, ok := x.(string); ok {
				lists = append(lists, s)
			}
		}
	}
	if format == "" && meta.AsMap(meta.AsMap(a["request"])["soap"]) != nil {
		format = "soap"
	}
	if format == "" {
		format = "json"
	}
	return format, lists
}
