package api

import (
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"
)

// openAPIDocs is GET /api/v1/docs (contract 0133 §5): the caller's OpenAPI document as a page people read, rendered on
// the server from the same document openapi.json answers, so the two never disagree. No script runs on it.
func (s *Server) openAPIDocs(w http.ResponseWriter, r *http.Request, c *caller) {
	page := docsPageOf(s.callerOpenAPI(c))
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "private, no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	if err := docsTemplate.Execute(w, page); err != nil && s.Log != nil {
		s.Log("openapi docs: %v", err)
	}
}

type docsPage struct {
	Title, Description string
	Tags               []docsTag
	Schemes            []docsScheme
	Shared             []docsSchema
}

type docsScheme struct{ Name, Kind, Description string }

type docsTag struct {
	Name, Description, ID string
	Ops                   []docsOp
	Schemas               []docsSchema
}

type docsOp struct {
	Method, Path, ID, Summary, Description string
	Params                                 []docsParam
	Body                                   string
	BodyOptional                           bool
	Responses                              []docsResp
}

type docsParam struct {
	Name, In, Type, Description string
	Required                    bool
}

type docsResp struct{ Code, Description, Type string }

type docsSchema struct {
	Name, ID, Title, Description string
	Fields                       []docsField
}

type docsField struct {
	Name, Type, Description       string
	Required, ReadOnly, WriteOnly bool
}

var docsMethods = []string{"get", "put", "post", "patch", "delete"}

// docsPageOf turns an OpenAPI document of BuildOpenAPI into the page's view: one section per tag with its operations
// in path order and the schemas named after it.
func docsPageOf(doc map[string]any) docsPage {
	info, _ := doc["info"].(map[string]any)
	comps, _ := doc["components"].(map[string]any)
	params, _ := comps["parameters"].(map[string]any)
	responses, _ := comps["responses"].(map[string]any)
	schemas, _ := comps["schemas"].(map[string]any)
	page := docsPage{Title: str(info["title"]), Description: str(info["description"])}
	schemes, _ := comps["securitySchemes"].(map[string]any)
	for _, n := range sortedKeys(schemes) {
		sc, _ := schemes[n].(map[string]any)
		kind := str(sc["type"])
		if kind == "http" {
			kind = "HTTP " + str(sc["scheme"])
		} else if kind == "apiKey" {
			kind = "cookie " + str(sc["name"])
		}
		page.Schemes = append(page.Schemes, docsScheme{Name: n, Kind: kind, Description: str(sc["description"])})
	}
	byTag := map[string]*docsTag{}
	tags, _ := doc["tags"].([]any)
	for _, t := range tags {
		tm, _ := t.(map[string]any)
		n := str(tm["name"])
		page.Tags = append(page.Tags, docsTag{Name: n, Description: str(tm["description"]), ID: "tag-" + n})
	}
	for i := range page.Tags {
		byTag[page.Tags[i].Name] = &page.Tags[i]
	}
	paths, _ := doc["paths"].(map[string]any)
	for _, p := range sortedKeys(paths) {
		item, _ := paths[p].(map[string]any)
		for _, method := range docsMethods {
			o, ok := item[method].(map[string]any)
			if !ok {
				continue
			}
			op := docsOp{Method: strings.ToUpper(method), Path: p, ID: str(o["operationId"]), Summary: str(o["summary"]), Description: str(o["description"])}
			pl, _ := o["parameters"].([]any)
			for _, x := range pl {
				pm, _ := x.(map[string]any)
				if r := str(pm["$ref"]); r != "" {
					pm, _ = params[strings.TrimPrefix(r, "#/components/parameters/")].(map[string]any)
				}
				req, _ := pm["required"].(bool)
				op.Params = append(op.Params, docsParam{Name: str(pm["name"]), In: str(pm["in"]), Type: schemaText(pm["schema"]),
					Description: str(pm["description"]), Required: req})
			}
			if rb, ok := o["requestBody"].(map[string]any); ok {
				op.Body = schemaText(bodySchema(rb))
				req, _ := rb["required"].(bool)
				op.BodyOptional = !req
			}
			rs, _ := o["responses"].(map[string]any)
			for _, code := range sortedKeys(rs) {
				rm, _ := rs[code].(map[string]any)
				if r := str(rm["$ref"]); r != "" {
					rm, _ = responses[strings.TrimPrefix(r, "#/components/responses/")].(map[string]any)
				}
				op.Responses = append(op.Responses, docsResp{Code: code, Description: str(rm["description"]), Type: schemaText(bodySchema(rm))})
			}
			tl, _ := o["tags"].([]any)
			if len(tl) > 0 {
				if t := byTag[str(tl[0])]; t != nil {
					t.Ops = append(t.Ops, op)
				}
			}
		}
	}
	for _, n := range sortedKeys(schemas) {
		sc := schemaOf(n, schemas[n])
		base := strings.TrimSuffix(strings.TrimSuffix(n, "Input"), "Update")
		if t := byTag[base]; t != nil && n == strings.ToLower(n[:1])+n[1:] {
			t.Schemas = append(t.Schemas, sc)
			continue
		}
		page.Shared = append(page.Shared, sc)
	}
	return page
}

func schemaOf(name string, v any) docsSchema {
	m, _ := v.(map[string]any)
	out := docsSchema{Name: name, ID: "schema-" + name, Title: str(m["title"]), Description: str(m["description"])}
	props, _ := m["properties"].(map[string]any)
	req := map[string]bool{}
	switch rl := m["required"].(type) {
	case []string:
		for _, r := range rl {
			req[r] = true
		}
	case []any: // a document read back from JSON
		for _, r := range rl {
			req[str(r)] = true
		}
	}
	for _, p := range sortedKeys(props) {
		pm, _ := props[p].(map[string]any)
		ro, _ := pm["readOnly"].(bool)
		wo, _ := pm["writeOnly"].(bool)
		d := str(pm["description"])
		if t := str(pm["title"]); t != "" {
			d = strings.TrimSuffix(t+". "+d, ". ")
		}
		out.Fields = append(out.Fields, docsField{Name: p, Type: schemaText(pm), Description: d, Required: req[p], ReadOnly: ro, WriteOnly: wo})
	}
	return out
}

func bodySchema(m map[string]any) any {
	c, _ := m["content"].(map[string]any)
	j, _ := c["application/json"].(map[string]any)
	return j["schema"]
}

// schemaText is a short text of a schema's type: a schema's name, "list of …", the enum, the format.
func schemaText(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	if r := str(m["$ref"]); r != "" {
		return r[strings.LastIndex(r, "/")+1:]
	}
	for _, k := range []string{"oneOf", "anyOf"} {
		if l, ok := m[k].([]any); ok && m["type"] == nil {
			parts := make([]string, 0, len(l))
			for _, x := range l {
				parts = append(parts, schemaText(x))
			}
			return strings.Join(parts, " | ")
		}
	}
	var t string
	switch x := m["type"].(type) {
	case string:
		t = x
	case []any:
		parts := make([]string, 0, len(x))
		for _, y := range x {
			parts = append(parts, str(y))
		}
		t = strings.Join(parts, " | ")
	default:
		t = "any"
	}
	if t == "array" {
		return "list of " + schemaText(m["items"])
	}
	if f := str(m["format"]); f != "" {
		t += " (" + f + ")"
	}
	if c, ok := m["const"]; ok {
		t += " = " + quote(c)
	}
	if l, ok := m["enum"].([]any); ok {
		parts := make([]string, 0, len(l))
		for _, x := range l {
			parts = append(parts, quote(x))
		}
		t += ": " + strings.Join(parts, ", ")
	}
	return t
}

func quote(v any) string {
	if s, ok := v.(string); ok {
		return strconv.Quote(s)
	}
	return fmt.Sprint(v)
}

var docsTemplate = template.Must(template.New("docs").Parse(`<!doctype html>
<html lang="id">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
<title>Dokumentasi API</title>
<style>
:root{--bg:#fff;--fg:#1d2433;--muted:#5a6475;--line:#d9dee7;--code:#f3f5f8;--accent:#1f5fbf;--get:#17703a;--post:#1f5fbf;--put:#8a5a00;--patch:#8a5a00;--delete:#b3261e}
@media (prefers-color-scheme:dark){:root{--bg:#14171c;--fg:#e6e9ef;--muted:#a3abb8;--line:#2e3440;--code:#1d2128;--accent:#8ab4f8;--get:#7fd49a;--post:#8ab4f8;--put:#f2c46d;--patch:#f2c46d;--delete:#f28b82}}
*{box-sizing:border-box}
body{margin:0;background:var(--bg);color:var(--fg);font:16px/1.55 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif}
a{color:var(--accent)}
a:focus-visible,summary:focus-visible{outline:3px solid var(--accent);outline-offset:2px}
.skip{position:absolute;left:-999px}.skip:focus{left:16px;top:8px;background:var(--bg);padding:8px;z-index:1}
header,main{max-width:1040px;margin:0 auto;padding:16px}
header{border-bottom:1px solid var(--line)}
h1{font-size:1.6rem;margin:.2em 0}h2{font-size:1.3rem;margin:2em 0 .4em;border-bottom:1px solid var(--line);padding-bottom:.2em}
h3{font-size:1.05rem;margin:1.4em 0 .3em}h4{font-size:.95rem;margin:1em 0 .3em}
p{margin:.4em 0}.muted{color:var(--muted)}
code,.path{font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;font-size:.9em;overflow-wrap:break-word}
.path,p code{overflow-wrap:anywhere}
.op{border:1px solid var(--line);border-radius:8px;margin:.8em 0}
.op>summary{cursor:pointer;padding:10px 12px;display:flex;flex-wrap:wrap;gap:.2em .6em;align-items:baseline;list-style:none}
.op>summary::-webkit-details-marker{display:none}
.op>div{padding:0 12px 12px}
.m{font-weight:700;font-family:ui-monospace,monospace;min-width:4.5em}
.m-GET{color:var(--get)}.m-POST{color:var(--post)}.m-PUT{color:var(--put)}.m-PATCH{color:var(--patch)}.m-DELETE{color:var(--delete)}
.table{overflow-x:auto}
table{border-collapse:collapse;width:100%;font-size:.92rem}
th,td{text-align:left;vertical-align:top;border-top:1px solid var(--line);padding:6px 8px}
th{font-weight:600}
.tag{display:inline-block;font-size:.75rem;border:1px solid var(--line);border-radius:4px;padding:0 4px;margin-right:2px;color:var(--muted)}
nav ul{columns:14em;padding-left:1.2em;margin:.4em 0}
pre{background:var(--code);padding:10px;border-radius:6px;overflow-x:auto}
</style>
</head>
<body>
<a class="skip" href="#isi">Lewati ke isi</a>
<header>
<h1>Dokumentasi API</h1>
<p class="muted">{{.Title}} · OpenAPI 3.1 · dibuat untuk kamu dari model yang terpasang: hanya data dan tindakan yang boleh kamu pakai.</p>
<p><a href="/api/v1/openapi.json" download="openapi.json">Unduh openapi.json</a></p>
</header>
<main id="isi">
<p>{{.Description}}</p>
<h2 id="masuk">Masuk</h2>
<div class="table"><table>
<thead><tr><th scope="col">Cara</th><th scope="col">Jenis</th><th scope="col">Keterangan</th></tr></thead>
<tbody>{{range .Schemes}}<tr><td><code>{{.Name}}</code></td><td>{{.Kind}}</td><td>{{.Description}}</td></tr>{{end}}</tbody>
</table></div>
<pre><code>curl -H "Authorization: Bearer rk_…" "$KERNEL/api/v1/r/&lt;model&gt;?limit=10"</code></pre>
<nav aria-labelledby="daftar"><h2 id="daftar">Daftar isi</h2><ul>
{{range .Tags}}<li><a href="#{{.ID}}">{{.Name}}</a> <span class="muted">{{.Description}}</span></li>{{end}}
<li><a href="#skema-umum">Skema umum</a></li>
</ul></nav>
{{range .Tags}}
<section aria-labelledby="{{.ID}}">
<h2 id="{{.ID}}">{{.Name}}</h2>
<p class="muted">{{.Description}}</p>
{{range .Ops}}
<details class="op">
<summary><span class="m m-{{.Method}}">{{.Method}}</span> <span class="path">{{.Path}}</span> <span>{{.Summary}}</span></summary>
<div>
<p class="muted"><code>{{.ID}}</code></p>
{{if .Description}}<p>{{.Description}}</p>{{end}}
{{if .Params}}<h4>Parameter</h4>
<div class="table"><table><thead><tr><th scope="col">Nama</th><th scope="col">Di</th><th scope="col">Tipe</th><th scope="col">Keterangan</th></tr></thead><tbody>
{{range .Params}}<tr><td><code>{{.Name}}</code>{{if .Required}} <span class="tag">wajib</span>{{end}}</td><td>{{.In}}</td><td><code>{{.Type}}</code></td><td>{{.Description}}</td></tr>{{end}}
</tbody></table></div>{{end}}
{{if .Body}}<h4>Isi permintaan</h4><p><code>{{.Body}}</code>{{if .BodyOptional}} <span class="tag">boleh kosong</span>{{end}}</p>{{end}}
<h4>Jawaban</h4>
<div class="table"><table><thead><tr><th scope="col">Kode</th><th scope="col">Isi</th><th scope="col">Keterangan</th></tr></thead><tbody>
{{range .Responses}}<tr><td>{{.Code}}</td><td><code>{{.Type}}</code></td><td>{{.Description}}</td></tr>{{end}}
</tbody></table></div>
</div>
</details>
{{end}}
{{range .Schemas}}{{template "schema" .}}{{end}}
</section>
{{end}}
<section aria-labelledby="skema-umum">
<h2 id="skema-umum">Skema umum</h2>
{{range .Shared}}{{template "schema" .}}{{end}}
</section>
</main>
</body>
</html>
{{define "schema"}}<h3 id="{{.ID}}">Skema <code>{{.Name}}</code></h3>
{{if .Description}}<p>{{.Description}}</p>{{end}}
{{if .Fields}}<div class="table"><table><thead><tr><th scope="col">Kolom</th><th scope="col">Tipe</th><th scope="col">Keterangan</th></tr></thead><tbody>
{{range .Fields}}<tr><td><code>{{.Name}}</code>{{if .Required}} <span class="tag">wajib</span>{{end}}{{if .ReadOnly}} <span class="tag">hanya dibaca</span>{{end}}{{if .WriteOnly}} <span class="tag">hanya ditulis</span>{{end}}</td><td><code>{{.Type}}</code></td><td>{{.Description}}</td></tr>{{end}}
</tbody></table></div>{{end}}{{end}}`))
