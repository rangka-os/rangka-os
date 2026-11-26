package openapi

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/cel"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Regression tests for the review of contract 0078 (fix round 1). The small repro documents are in
// testdata/adversarial; the large ones (a million levels of nesting) are built here in the same shape.

func adv(t *testing.T, file string) *Doc {
	t.Helper()
	return load(t, filepath.Join("adversarial", file))
}

// validateSite runs the full validator over a draft as a company connector and returns the report.
func validateSite(t *testing.T, dr *Draft) (int, string) {
	t.Helper()
	apps, _ := filepath.Abs("../../testdata/modules-apps/apps")
	site := t.TempDir()
	dir := filepath.Join(site, "connectors", dr.Name)
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(site, "config.rk"), []byte("locale: id-ID\ncurrency: IDR\ntimezone: Asia/Jakarta\napps: [crm]\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(dr.Text), 0o644)
	_, rep := meta.ValidateOpts(meta.Options{AppsDir: apps, SiteDir: site}, nil, schema.Embedded())
	var sb strings.Builder
	n := rep.Print(&sb)
	return n, sb.String()
}

// I1: A: {allOf: [A, A, A]} was 3^32 calls. It now finishes at once.
func TestAllOfSelfReference(t *testing.T) {
	start := time.Now()
	dr, err := Generate(adv(t, "allof.json"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v", d)
	}
	if !strings.Contains(dr.Text, "body: '{input.body}'") {
		t.Errorf("an object without properties is one json input:\n%s", dr.Text)
	}
}

// I1: a document whose schemas are many and reused by many operations stops at the work budget with a clear error.
func TestWorkBudget(t *testing.T) {
	var members []string
	for i := 0; i < 1500; i++ {
		members = append(members, fmt.Sprintf(`{"properties": {"f%d": {"type": "string"}}}`, i))
	}
	var paths []string
	for i := 0; i < 200; i++ {
		paths = append(paths, fmt.Sprintf(`"/p%d": {"post": {"operationId": "p%d", "requestBody": {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/Big"}}}}, "responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Big"}}}}}}}`, i, i))
	}
	src := `{"openapi": "3.0.3", "info": {"title": "W", "version": "1"}, "servers": [{"url": "https://w.example.com"}],
 "paths": {` + strings.Join(paths, ",") + `}, "components": {"schemas": {"Big": {"allOf": [` + strings.Join(members, ",") + `]}}}}`
	d, err := Load([]byte(src), "w.json")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := Generate(d, Options{Max: HardMax}); code(err) != "spec_too_complex" {
		t.Errorf("got %v, want spec_too_complex", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("took %v", d)
	}
}

// I2: nesting a million levels deep (2 MB) is refused quickly with bounded memory, in every YAML shape the review
// used (seq.yaml, flowq.yaml, flow.yaml, block.yaml) and in JSON.
func TestDeepDocuments(t *testing.T) {
	const n = 1_000_000
	var block strings.Builder
	block.WriteString("openapi: 3.0.3\nx:\n")
	for i := 1; i <= 1500; i++ {
		block.WriteString(strings.Repeat(" ", i) + "k:\n")
	}
	block.WriteString(strings.Repeat(" ", 1501) + "v\n")
	cases := map[string]string{
		"seq.yaml":   "openapi: 3.0.3\nx:\n" + strings.Repeat("- ", n) + "a\n",
		"flowq.yaml": "openapi: 3.0.3\nx: [a', " + strings.Repeat("[", n) + strings.Repeat("]", n) + "]\n",
		"flow.yaml":  "openapi: 3.0.3\nx: " + strings.Repeat("[", n) + strings.Repeat("]", n) + "\n",
		"map.yaml":   "openapi: 3.0.3\nx: " + strings.Repeat("{a: ", n) + "1" + strings.Repeat("}", n) + "\n",
		"block.yaml": block.String(),
		"deep.json":  `{"openapi": "3.0.3", "x": ` + strings.Repeat("[", n) + strings.Repeat("]", n) + "}",
	}
	for name, src := range cases {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		start := time.Now()
		_, err := Load([]byte(src), name)
		took := time.Since(start)
		runtime.ReadMemStats(&after)
		if code(err) != "spec_too_deep" {
			t.Errorf("%s: %v, want spec_too_deep", name, err)
		}
		if took > 3*time.Second {
			t.Errorf("%s: took %v", name, took)
		}
		if grown := after.TotalAlloc - before.TotalAlloc; grown > 200<<20 {
			t.Errorf("%s: allocated %d MB", name, grown>>20)
		}
	}
}

// I3: a token URL on another host goes into hosts, so the kernel may send the refresh there; the draft validates.
func TestOAuthTokenHost(t *testing.T) {
	dr, err := Generate(adv(t, "oauth.json"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dr.Text, "hosts: [api.example.com, auth.example.com]") || !hasNote(dr, "token_host", "") {
		t.Errorf("hosts:\n%s", dr.Text)
	}
	if n, rep := validateSite(t, dr); n != 0 {
		t.Errorf("%d errors:\n%s", n, rep)
	}
	// without the token host the validator now refuses it (token_url_host_undeclared)
	bad := *dr
	bad.Text = strings.Replace(dr.Text, "hosts: [api.example.com, auth.example.com]", "hosts: [api.example.com]", 1)
	if n, rep := validateSite(t, &bad); n == 0 || !strings.Contains(rep, "token_url_host_undeclared") {
		t.Errorf("want token_url_host_undeclared:\n%s", rep)
	}
}

// I4: a header parameter that is the apiKey header stays the auth field, never a flow input (any case). M4: action
// names are unique in order of appearance and never take another operation's own name.
func TestAuthParamNotInput(t *testing.T) {
	dr, err := Generate(adv(t, "hdr.json"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	a := action(t, dr, "list_v2")
	if h := a["request"].(map[string]any)["headers"].(map[string]any); h["X-Api-Key"] != "{auth.x_api_key}" || len(h) != 1 {
		t.Errorf("headers %v", h)
	}
	if a["input"] != nil || !hasNote(dr, "auth_param", "list_v2") {
		t.Errorf("input %v notes %v", a["input"], dr.Notes)
	}
	var names []string
	for _, x := range data(t, dr)["actions"].([]any) {
		names = append(names, x.(map[string]any)["name"].(string))
	}
	if fmt.Sprint(names) != "[list_v2 list_v2_2 list_v2_3 list_v_2]" {
		t.Errorf("names %v", names)
	}
	// a different case, and a query key
	src := strings.NewReplacer(`"name":"X-Api-Key","in":"header"`, `"name":"x-api-key","in":"header"`).Replace(mustRead(t, "adversarial/hdr.json"))
	d, err := Load([]byte(src), "hdr2.json")
	if err != nil {
		t.Fatal(err)
	}
	dr, _ = Generate(d, Options{})
	if a := action(t, dr, "list_v2"); a["input"] != nil || len(a["request"].(map[string]any)["headers"].(map[string]any)) != 1 {
		t.Errorf("case-insensitive: %v", a)
	}
	q := `{"openapi": "3.0.0", "info": {"title": "Q", "version": "1"}, "servers": [{"url": "https://q.example.com"}],
 "security": [{"k": []}], "components": {"securitySchemes": {"k": {"type": "apiKey", "in": "query", "name": "key"}}},
 "paths": {"/a": {"get": {"operationId": "a", "parameters": [{"name": "key", "in": "query", "required": true, "schema": {"type": "string"}}], "responses": {"200": {"description": "ok"}}}}}}`
	d, _ = Load([]byte(q), "q.json")
	dr, err = Generate(d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if a := action(t, dr, "a"); a["input"] != nil || fmt.Sprint(a["request"].(map[string]any)["query"]) != "map[key:{auth.key}]" {
		t.Errorf("query key: %v", a)
	}
}

func mustRead(t *testing.T, f string) string {
	b, err := os.ReadFile(filepath.Join("testdata", f))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// I5, M1: a path with ?, #, @, a literal {input.x} or an undeclared {segment} is refused, so no action can call
// another host or carry a raw placeholder.
func TestPathInjection(t *testing.T) {
	for _, f := range []string{"inj.json", "inj2.json"} {
		_, err := Generate(adv(t, f), Options{})
		if code(err) != "ops_none" {
			t.Fatalf("%s: %v", f, err)
		}
		for _, want := range []string{"path_invalid create", "path_invalid x", "path_invalid y"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: no %q in %v", f, want, err)
			}
		}
	}
	for _, c := range []struct{ in, out, why string }{
		{"/pets/{petId}", "/pets/{input.pet_id}", ""},
		{"/files/{petId}:copy", "/files/{input.pet_id}:copy", ""},
		{"/a b", "", "space"},
		{"/a%2Fb/{petId}", "/a%2Fb/{input.pet_id}", ""},
		{"/caf\u00e9", "/caf%C3%A9", ""},
		{"@evil.com/y", "", "single /"},
		{"//evil.com/y", "", "single /"},
		{"/x?admin=1", "", "?"},
		{"/x#f", "", "?"},
		{"/a/../b", "", ".."},
		{"/a/%2e%2e/admin", "", ".."},
		{"/%2E%2E/%2e%2e/x", "", ".."},
		{"/a/%2e/b", "", ".."},
		{"/a/.%2E/b", "", ".."},
		{"/a/%2e%2e%2e/b", "/a/.../b", ""},
		{"/x/{input.zzz}", "", "not a declared"},
		{"/x/{other}", "", "not a declared"},
		{"/x/{token}", "", "secret"},
		{"/x/{petId", "", "unmatched"},
		{"/x\\y", "", "?"},
	} {
		got, why := pathTemplate(c.in, map[string]string{"petId": "pet_id"})
		if got != c.out || (c.why == "") != (why == "") || !strings.Contains(why, c.why) {
			t.Errorf("pathTemplate(%q) = %q, %q; want %q, %q", c.in, got, why, c.out, c.why)
		}
	}
}

// M2, M3: control characters and YAML syntax in names are escaped in the .rk file, and an output name with a
// newline reads in the kernel's CEL. A header parameter or an apiKey header that is not a header name is skipped.
func TestHostileNames(t *testing.T) {
	src := strings.Replace(mustRead(t, "adversarial/inj.json"), `"/items/{id}?admin=1#frag 'x\": y"`, `"/items/{id}"`, 1)
	d, err := Load([]byte(src), "inj-ok.json")
	if err != nil {
		t.Fatal(err)
	}
	dr, err := Generate(d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"\r", "\x00", "\x7f"} {
		if strings.Contains(dr.Text, c) {
			t.Errorf("raw %q in the draft", c)
		}
	}
	root, perr := rk.Parse(dr.Text, "x.rk")
	if perr != nil {
		t.Fatal(perr)
	}
	a := action(t, dr, "create")
	body := a["request"].(map[string]any)["body"].(map[string]any)
	if body["a\rb"] == nil || body["g\x00h"] == nil {
		t.Errorf("body keys read back: %v", body)
	}
	if h := a["request"].(map[string]any)["headers"]; h != nil {
		t.Errorf("no valid header here: %v", h)
	}
	if !hasNote(dr, "header_name", "create") || !hasNote(dr, "auth_unsupported", "") {
		t.Errorf("notes %v", dr.Notes)
	}
	out := a["output"].(map[string]any)
	expr, _ := out["a_b"].(string)
	answer := map[string]any{"a\nb": "nl"}
	env := &cel.Env{Vars: func(n string) (any, bool) {
		if n == "response" {
			return answer, true
		}
		v, ok := answer[n]
		return v, ok
	}}
	if v, err := cel.Eval(expr, env); err != nil || cel.Unwrap(v) != "nl" {
		t.Errorf("%q: %v %v", expr, v, err)
	}
	if !strings.HasPrefix(dr.Text, "# yaml-language-server") || root == nil {
		t.Error("draft header")
	}
	if n, rep := validateSite(t, dr); n != 0 {
		t.Errorf("%d errors:\n%s", n, rep)
	}
}

// M6: two schemes never share one secret field.
func TestSchemesDoNotShareAField(t *testing.T) {
	d, err := Load(doc(`"security": [{"a": [], "b": []}],`, `"a": {"type": "http", "scheme": "bearer"}, "b": {"type": "apiKey", "in": "header", "name": "Access-Token"}`, ""), "t.json")
	if err != nil {
		t.Fatal(err)
	}
	dr, err := Generate(d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dr.Text, "Authorization: 'Bearer {auth.access_token}'") || !strings.Contains(dr.Text, "Access-Token: '{auth.access_token_2}'") {
		t.Errorf("draft:\n%s", dr.Text)
	}
}

// N2: a YAML document whose top level is a flow mapping is read as YAML when it is not JSON.
func TestYAMLFlowDocument(t *testing.T) {
	d, err := Load([]byte("{openapi: 3.0.3, info: {title: F, version: '1'}, paths: {}}\n"), "f.yaml")
	if err != nil || d.Root.Obj("info").Str("title") != "F" {
		t.Errorf("%v", err)
	}
	if _, err := Load([]byte(`{"openapi": `), "bad.json"); code(err) != "spec_json" {
		t.Errorf("bad JSON: %v", err)
	}
}
