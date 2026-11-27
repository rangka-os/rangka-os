package meta

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// requestBodies is contract 0083 §9 (check_request_bodies in rangka_validate.py): request.encoding sends a body
// (never on a GET), arrays and json_fields belong to form and multipart, the body has the encoding's shape, a literal
// Content-Type agrees with the encoding, and a file input goes only in a multipart body value or a whole raw body.
func (v *validator) requestBodies(cn string, d *rk.Doc, c map[string]any) {
	for i, x := range asList(c["actions"]) {
		a := asMap(x)
		req, ok := a["request"].(map[string]any)
		if !ok {
			continue
		}
		name := pyStr(a["name"])
		at := func(p string) string { return fmt.Sprintf("actions/%d/request/%s", i, p) }
		enc := "json"
		if e, ok := req["encoding"].(string); ok {
			enc = e
		}
		method, _ := req["method"].(string)
		method = strings.ToUpper(method)
		body, hasBody := req["body"]
		if enc != "json" && method == "GET" {
			v.rep.extra("error", d.Path, at("encoding"), "request_encoding", fmt.Sprintf(`action "%s" sends no body on a GET: drop encoding: %s (contract 0083 §1)`, name, enc))
		}
		for _, k := range []string{"arrays", "json_fields"} {
			if _, has := req[k]; has && enc != "form" && enc != "multipart" {
				v.rep.extra("error", d.Path, at(k), "request_encoding", fmt.Sprintf(`action "%s": %s applies to form and multipart bodies, not %s (contract 0083 §2)`, name, k, enc))
			}
		}
		bodyMap, isMap := body.(map[string]any)
		if hasBody {
			switch enc {
			case "form", "multipart":
				if !isMap {
					v.rep.extra("error", d.Path, at("body"), "request_encoding", fmt.Sprintf(`action "%s": a %s body is a map of fields (contract 0083 §2)`, name, enc))
				}
			case "raw", "xml":
				if _, isText := body.(string); !isText {
					v.rep.extra("error", d.Path, at("body"), "request_encoding", fmt.Sprintf(`action "%s": a %s body is text: a template, or {input.<file input>} for raw (contract 0083 §4, §5)`, name, enc))
				}
			}
		}
		if (enc == "form" || enc == "multipart") && isMap {
			types := map[string]any{}
			for _, x := range asList(a["input"]) {
				if f := asMap(x); f != nil {
					if n, ok := f["name"].(string); ok {
						types[n] = f["type"]
					}
				}
			}
			for _, f := range asList(req["json_fields"]) {
				s, ok := f.(string)
				if !ok {
					continue
				}
				val, in := bodyMap[s]
				if !in {
					v.rep.extra("error", d.Path, at("json_fields"), "request_encoding", fmt.Sprintf(`action "%s": json_fields names "%s", which is not a body key (contract 0083 §2)`, name, s))
					continue
				}
				// a json field sends a json input as JSON text; a data input already holding JSON text would be quoted again
				if text, isText := val.(string); isText {
					if m := inputRef.FindStringSubmatch(text); m != nil {
						if t, typed := types[m[1]].(string); typed && t != "json" {
							v.rep.extra("error", d.Path, at("json_fields"), "request_encoding", fmt.Sprintf(`action "%s": json_fields names "%s", which sends input %s of type %s: make it type json, or leave it out of json_fields (contract 0083 §2)`, name, s, m[1], t))
						}
					}
				}
			}
		}
		headers := asMap(req["headers"])
		if method != "GET" && hasBody {
			for _, k := range sortedKeys(headers) {
				ct, isText := headers[k].(string)
				if !strings.EqualFold(k, "content-type") || !isText || strings.Contains(ct, "{") {
					continue
				}
				mt := strings.ToLower(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0]))
				bad := false
				switch enc {
				case "json":
					bad = mt != "application/json" && !strings.HasSuffix(mt, "+json")
				case "form":
					bad = mt != "application/x-www-form-urlencoded"
				case "multipart":
					bad = mt != "multipart/form-data"
				}
				if bad {
					// a company connector gets a warning for one release (contract 0083 §9)
					level := "error"
					if strings.HasPrefix(cn, "x_") {
						level = "warn"
					}
					v.rep.extra(level, d.Path, at("headers/"+k), "request_content_type", fmt.Sprintf(`action "%s" declares Content-Type %s but sends a %s body: set request.encoding, or drop the header (contract 0083 §6)`, name, ct, enc))
				}
				break
			}
		}
		var files []string
		for _, x := range asList(a["input"]) {
			f := asMap(x)
			if n, ok := f["name"].(string); ok && f["type"] == "file" {
				files = append(files, n)
			}
		}
		if len(files) == 0 {
			continue
		}
		uses := func(x any) []string {
			out := []string{}
			for _, n := range files {
				for _, s := range stringsIn(x) {
					if strings.Contains(s, "{input."+n+"}") {
						out = append(out, n)
						break
					}
				}
			}
			return out
		}
		misplaced := func(path, where string, used []string) {
			if len(used) > 0 {
				v.rep.extra("error", d.Path, at(path), "file_input_misplaced", fmt.Sprintf(`action "%s" uses file input %s in %s: a file goes only in a multipart body value or a whole raw body (contract 0083 §3)`, name, strings.Join(used, ", "), where))
			}
		}
		misplaced("url", "the URL", uses(req["url"]))
		misplaced("query", "the query", uses(req["query"]))
		misplaced("headers", "the headers", uses(req["headers"]))
		whole := func(x any) bool {
			s, ok := x.(string)
			if !ok {
				return false
			}
			for _, n := range files {
				if s == "{input."+n+"}" {
					return true
				}
			}
			return false
		}
		switch {
		case enc == "multipart" && isMap:
			for _, k := range sortedKeys(bodyMap) {
				x := bodyMap[k]
				ok := whole(x)
				if l, isList := x.([]any); isList && len(l) > 0 {
					ok = true
					for _, item := range l {
						ok = ok && whole(item)
					}
				}
				if !ok {
					misplaced("body/"+k, "the body", uses(x))
				}
			}
		case enc == "raw" && whole(body):
		default:
			misplaced("body", "the body", uses(body))
		}
	}
}

var inputRef = regexp.MustCompile(`^\{input\.([a-z_][a-z0-9_]*)\}$`)
