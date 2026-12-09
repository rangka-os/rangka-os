package openapi

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/connectors"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

var update = flag.Bool("update", false, "rewrite the golden connector.rk files")

const fetchedAt = "2026-11-27T09:00:00+07:00"

func load(t *testing.T, file string) *Doc {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", file))
	if err != nil {
		t.Fatal(err)
	}
	d, err := Load(b, file)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func code(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return fmt.Sprint(err)
}

func hasNote(d *Draft, code, op string) bool {
	for _, n := range d.Notes {
		if n.Code == code && (op == "" || n.Op == op) {
			return true
		}
	}
	return false
}

var fixtures = []struct {
	file, golden string
	opts         Options
}{
	{"petstore.yaml", "petstore.connector.rk", Options{FetchedAt: fetchedAt}},
	{"inventory-3.1.json", "inventory.connector.rk", Options{SourceURL: "https://demo.inventory.example.com/openapi.json", FetchedAt: fetchedAt}},
}

func TestGolden(t *testing.T) {
	for _, f := range fixtures {
		t.Run(f.file, func(t *testing.T) {
			dr, err := Generate(load(t, f.file), f.opts)
			if err != nil {
				t.Fatal(err)
			}
			golden := filepath.Join("testdata", f.golden)
			if *update {
				if err := os.WriteFile(golden, []byte(dr.Text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			if dr.Text != string(want) {
				t.Errorf("draft differs from %s (go test ./internal/openapi -update rewrites it):\n%s", golden, dr.Text)
			}
		})
	}
}

// TestDraftsValidate puts each draft in a site as a company connector and runs the full validator: 0 errors.
func TestDraftsValidate(t *testing.T) {
	apps, _ := filepath.Abs("../../testdata/modules-apps/apps")
	cfg := []byte("locale: id-ID\ncurrency: IDR\ntimezone: Asia/Jakarta\napps: [crm]\n")
	for _, f := range fixtures {
		t.Run(f.file, func(t *testing.T) {
			dr, err := Generate(load(t, f.file), f.opts)
			if err != nil {
				t.Fatal(err)
			}
			site := t.TempDir()
			dir := filepath.Join(site, "connectors", dr.Name)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			os.WriteFile(filepath.Join(site, "config.rk"), cfg, 0o644)
			os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(dr.Text), 0o644)
			_, rep := meta.ValidateOpts(meta.Options{AppsDir: apps, SiteDir: site}, nil, schema.Embedded())
			var sb strings.Builder
			n := rep.Print(&sb)
			if n != 0 {
				t.Fatalf("%d validator errors:\n%s\n%s", n, sb.String(), dr.Text)
			}
			t.Logf("validator report:\n%s", sb.String())
			// the validator does read the draft: the same file with a private host fails
			bad := strings.Replace(dr.Text, "hosts: [", "hosts: [localhost, ", 1)
			os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(bad), 0o644)
			_, rep = meta.ValidateOpts(meta.Options{AppsDir: apps, SiteDir: site}, nil, schema.Embedded())
			sb.Reset()
			if rep.Print(&sb) == 0 || !strings.Contains(sb.String(), "connector_host_private") {
				t.Fatalf("a private host must fail validation:\n%s", sb.String())
			}
		})
	}
}

func TestDraftRoundTrips(t *testing.T) {
	for _, f := range fixtures {
		dr, err := Generate(load(t, f.file), f.opts)
		if err != nil {
			t.Fatal(err)
		}
		root, perr := rk.Parse(dr.Text, "x.rk")
		if perr != nil {
			t.Fatal(perr)
		}
		if got := rk.Dump(root.Data(), root, ""); got == "" {
			t.Fatal("empty dump")
		}
	}
}

func action(t *testing.T, dr *Draft, name string) map[string]any {
	t.Helper()
	root, perr := rk.Parse(dr.Text, "x.rk")
	if perr != nil {
		t.Fatal(perr)
	}
	for _, a := range root.Data().(map[string]any)["actions"].([]any) {
		if m := a.(map[string]any); m["name"] == name {
			return m
		}
	}
	t.Fatalf("no action %s in\n%s", name, dr.Text)
	return nil
}

func data(t *testing.T, dr *Draft) map[string]any {
	root, perr := rk.Parse(dr.Text, "x.rk")
	if perr != nil {
		t.Fatal(perr)
	}
	return root.Data().(map[string]any)
}

func TestPetstore(t *testing.T) {
	dr, err := Generate(load(t, "petstore.yaml"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	c := data(t, dr)
	if dr.Name != "x_petstore_demo" || fmt.Sprint(c["hosts"]) != "[api.petstore.example.com]" {
		t.Fatalf("name %s hosts %v", dr.Name, c["hosts"])
	}
	auth := c["auth"].(map[string]any)
	if auth["type"] != "token" || fmt.Sprint(auth["fields"]) != "[map[help:map[id:A personal access token from the Petstore dashboard.] label:map[id:Access token] name:access_token secret:true]]" {
		t.Fatalf("auth %v", auth)
	}
	list := action(t, dr, "list_pets")
	req := list["request"].(map[string]any)
	if req["url"] != "https://api.petstore.example.com/v1/pets" || req["headers"].(map[string]any)["Authorization"] != "Bearer {auth.access_token}" {
		t.Fatalf("list_pets request %v", req)
	}
	if fmt.Sprint(req["query"]) != "map[limit:{input.limit} status:{input.status} tags:{input.tags}]" || fmt.Sprint(list["output"]) != "map[items:response]" {
		t.Fatalf("list_pets %v", list)
	}
	create := action(t, dr, "create_pet")
	body := create["request"].(map[string]any)["body"].(map[string]any)
	if body["ownerEmail"] != "{input.owner_email}" || body["id"] != nil || body["createdAt"] != nil {
		t.Fatalf("create_pet body %v (readOnly id and createdAt must be left out)", body)
	}
	in := fmt.Sprint(create["input"])
	for _, want := range []string{"name:name required:true type:data", "name:birthday type:date", "name:weight type:float", "name:vaccinated type:check", "name:extra type:json", "name:owner_email type:email"} {
		if !strings.Contains(in, want) {
			t.Errorf("create_pet input lacks %q: %s", want, in)
		}
	}
	if out := fmt.Sprint(create["output"]); !strings.Contains(out, "created_at:createdAt") || !strings.Contains(out, "id:id") {
		t.Errorf("create_pet output %s", out)
	}
	upd := action(t, dr, "update_pet")
	ureq := upd["request"].(map[string]any)
	if ureq["url"] != "https://api.petstore.example.com/v1/pets/{input.pet_id}" || ureq["headers"].(map[string]any)["X-Request-ID"] != "{input.x_request_id}" {
		t.Fatalf("update_pet request %v", ureq)
	}
	if ub := ureq["body"].(map[string]any); ub["petId"] != "{input.body_pet_id}" || ub["name"] != "{input.name}" {
		t.Fatalf("update_pet body %v: a body property named like a path parameter gets body_", ub)
	}
	if upd["label"].(map[string]any)["id"] != "Change a pet." {
		t.Errorf("label from the description's first sentence: %v", upd["label"])
	}
	del := action(t, dr, "delete_pet")
	if del["request"].(map[string]any)["headers"] != nil {
		t.Errorf("security: [] sends no auth header: %v", del)
	}
	inv := action(t, dr, "get_inventory")
	if fmt.Sprint(inv["output"]) != `map[available:available on:on sold_out:response["sold-out"]]` {
		t.Errorf("get_inventory output %v", inv["output"])
	}
	for _, n := range []struct{ code, op string }{{"body_not_json", "uploadPhoto"}, {"secret_in_path", "pingHook"},
		{"query_array", "listPets"}, {"cookie_param", "updatePet"}, {"servers_other", ""}} {
		if !hasNote(dr, n.code, n.op) {
			t.Errorf("no note %s %s in %v", n.code, n.op, dr.Notes)
		}
	}
	if strings.Contains(dr.Text, "upload_photo") || strings.Contains(dr.Text, "ping_hook") {
		t.Error("skipped operations must not become actions")
	}
	src := c["experimental"].(map[string]any)["source"].(map[string]any)
	if src["kind"] != "openapi" || len(src["sha256"].(string)) != 64 {
		t.Errorf("source %v", src)
	}
}

func TestInventory31(t *testing.T) {
	dr, err := Generate(load(t, "inventory-3.1.json"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	c := data(t, dr)
	if fmt.Sprint(c["hosts"]) != "[demo.inventory.example.com login.inventory.example.com]" || !hasNote(dr, "server_variables", "") {
		t.Fatalf("hosts %v notes %v", c["hosts"], dr.Notes)
	}
	exp := c["experimental"].(map[string]any)["openapi"].(map[string]any)
	if exp["server"].(map[string]any)["url"] != "https://{tenant}.inventory.example.com/api" {
		t.Errorf("experimental.openapi.server %v", exp["server"])
	}
	auth := c["auth"].(map[string]any)
	if auth["type"] != "oauth2" || auth["token_url"] != "https://login.inventory.example.com/token" {
		t.Fatalf("auth %v", auth)
	}
	if f := fmt.Sprint(auth["fields"]); !strings.Contains(f, "name:refresh_token") || !strings.Contains(f, "name:x_app_key") {
		t.Errorf("fields %s", f)
	}
	list := action(t, dr, "list_items")
	lreq := list["request"].(map[string]any)
	if lreq["headers"].(map[string]any)["X-App-Key"] != "{auth.x_app_key}" || lreq["headers"].(map[string]any)["Authorization"] != nil {
		t.Errorf("list_items headers %v (oauth2 adds Authorization itself)", lreq["headers"])
	}
	if fmt.Sprint(lreq["query"]) != "map[page_size:{input.page_size} updated_since:{input.updated_since}]" {
		t.Errorf("query %v", lreq["query"])
	}
	if !strings.Contains(fmt.Sprint(list["input"]), "name:updated_since type:datetime") {
		t.Errorf("3.1 type list: %v", list["input"])
	}
	if list["output"].(map[string]any)["odata_count"] != `response["@odata.count"]` {
		t.Errorf("output %v", list["output"])
	}
	bulk := action(t, dr, "bulk_adjust")
	if bulk["request"].(map[string]any)["body"] != "{input.body}" || !strings.Contains(fmt.Sprint(bulk["input"]), "name:body required:true type:json") {
		t.Errorf("array body %v", bulk)
	}
	rep := action(t, dr, "replace_item")
	if rb := rep["request"].(map[string]any)["body"].(map[string]any); rb["sku"] != nil || rb["name"] != "{input.name}" {
		t.Errorf("vnd+json body %v", rb)
	}
	if lbl := action(t, dr, "item_label"); lbl["output"] != nil {
		t.Errorf("a PDF answer has no output: %v", lbl["output"])
	}
	for _, n := range []struct{ code, op string }{{"response_not_json", "itemLabel"}, {"ref_unresolved", "remoteThing"}, {"oauth2_first_token", ""}} {
		if !hasNote(dr, n.code, n.op) {
			t.Errorf("no note %s %s in %v", n.code, n.op, dr.Notes)
		}
	}
}

func TestSelect(t *testing.T) {
	d := load(t, "petstore.yaml")
	dr, err := Generate(d, Options{Tags: []string{"store"}, Name: "x_pets"})
	if err != nil {
		t.Fatal(err)
	}
	if dr.Actions != 1 || dr.Name != "x_pets" {
		t.Fatalf("store tag: %d actions\n%s", dr.Actions, dr.Text)
	}
	dr, err = Generate(d, Options{Ops: []string{"showPetById", "delete /pets/{petId}"}})
	if err != nil || dr.Actions != 2 {
		t.Fatalf("ops: %v %v", err, dr)
	}
	for _, c := range []struct {
		o    Options
		code string
	}{
		{Options{Ops: []string{"nope"}}, "ops_unknown"},
		{Options{Max: 3}, "ops_too_many"},
		{Options{Max: HardMax + 1}, "usage"},
		{Options{Tags: []string{"none"}}, "ops_none"},
		{Options{Ops: []string{"uploadPhoto", "pingHook"}}, "ops_none"},
		{Options{Name: "Bad-Name"}, "usage"},
		{Options{Server: "https://{x}.example.com"}, "usage"},
	} {
		if _, err := Generate(d, c.o); code(err) != c.code {
			t.Errorf("%+v: got %v, want %s", c.o, err, c.code)
		}
	}
	if dr, err := Generate(d, Options{Name: "petstore"}); err != nil || !hasNote(dr, "catalogue_name", "") {
		t.Errorf("a name without x_ is a catalogue connector: %v", err)
	}
}

func doc(security, schemes, extra string) []byte {
	return []byte(`{"openapi": "3.0.0", "info": {"title": "T", "version": "1"},
 "servers": [{"url": "https://api.t.example.com"}], ` + security + `
 "paths": {"/a": {"get": {"operationId": "a", "responses": {"200": {"description": "ok"}}}}` + extra + `},
 "components": {"securitySchemes": {` + schemes + `}}}`)
}

func TestAuthSchemes(t *testing.T) {
	cases := []struct {
		name, security, schemes string
		want                    []string // substrings of the draft
		note                    string
	}{
		{"apiKey header", `"security": [{"k": []}],`, `"k": {"type": "apiKey", "in": "header", "name": "X-API-Key"}`,
			[]string{"type: token", "name: x_api_key", "X-API-Key: '{auth.x_api_key}'"}, ""},
		{"apiKey query", `"security": [{"k": []}],`, `"k": {"type": "apiKey", "in": "query", "name": "appid"}`,
			[]string{"query: {appid: '{auth.appid}'}", "allow_secret_in: [query]"}, "secret_in_query"},
		{"apiKey cookie", `"security": [{"k": []}],`, `"k": {"type": "apiKey", "in": "cookie", "name": "sid"}`,
			[]string{"Cookie: 'sid={auth.sid}'"}, "auth_cookie"},
		{"basic", `"security": [{"b": []}],`, `"b": {"type": "http", "scheme": "basic"}`,
			[]string{"type: basic", "name: username"}, "basic_password"},
		{"client credentials", `"security": [{"o": []}],`, `"o": {"type": "oauth2", "flows": {"clientCredentials": {"tokenUrl": "https://t.example.com/token", "scopes": {}}}}`,
			[]string{"type: token", "Authorization: 'Bearer {auth.access_token}'", "flows: [clientCredentials]"}, "auth_unsupported"},
		{"relative oauth2 token url", `"security": [{"o": []}],`, `"o": {"type": "oauth2", "flows": {"authorizationCode": {"authorizationUrl": "/auth", "tokenUrl": "/oauth/token", "scopes": {}}}}`,
			[]string{"type: oauth2", "token_url: https://api.t.example.com/oauth/token"}, "oauth2_first_token"},
		{"openid", `"security": [{"o": []}],`, `"o": {"type": "openIdConnect", "openIdConnectUrl": "https://t.example.com/.well-known/openid-configuration"}`,
			[]string{"type: token", "open_id_connect_url:"}, "auth_unsupported"},
		{"digest", `"security": [{"d": []}],`, `"d": {"type": "http", "scheme": "digest"}`,
			[]string{"type: none", "scheme: digest"}, "auth_unsupported"},
		{"two in one requirement", `"security": [{"a": [], "b": []}],`, `"a": {"type": "http", "scheme": "bearer"}, "b": {"type": "apiKey", "in": "header", "name": "X-Org"}`,
			[]string{"Authorization: 'Bearer {auth.access_token}'", "X-Org: '{auth.x_org}'"}, ""},
		{"bearer and basic", `"security": [{"a": [], "b": []}],`, `"a": {"type": "http", "scheme": "bearer"}, "b": {"type": "http", "scheme": "basic"}`,
			[]string{"type: token"}, "auth_conflict"},
		{"no global security", ``, `"a": {"type": "http", "scheme": "bearer"}`, []string{"type: none"}, ""},
		{"unknown scheme", `"security": [{"zz": []}],`, `"a": {"type": "http", "scheme": "bearer"}`, []string{"type: none"}, "auth_unknown"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, err := Load(doc(c.security, c.schemes, ""), "t.json")
			if err != nil {
				t.Fatal(err)
			}
			dr, err := Generate(d, Options{})
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range c.want {
				if !strings.Contains(dr.Text, w) {
					t.Errorf("draft lacks %q:\n%s", w, dr.Text)
				}
			}
			if c.note != "" && !hasNote(dr, c.note, "") {
				t.Errorf("no note %s: %v", c.note, dr.Notes)
			}
			if strings.Contains(dr.Text, "default:") {
				t.Error("a credential field never has a default")
			}
		})
	}
}

func TestServers(t *testing.T) {
	plain := func(servers string) []byte {
		return []byte(`{"openapi": "3.0.1", "info": {"title": "S", "version": "1"}, ` + servers + `
 "security": [{"k": []}], "components": {"securitySchemes": {"k": {"type": "apiKey", "in": "header", "name": "K"}}},
 "paths": {"/x": {"get": {"responses": {"200": {"description": "ok"}}}}}}`)
	}
	for _, c := range []struct {
		servers, server, code, url string
	}{
		{``, "", "server_missing", ""},
		{`"servers": [{"url": "/api/v3"}],`, "", "server_missing", ""},
		{`"servers": [{"url": "/api/v3"}],`, "https://shop.example.com/api/v3/", "", "https://shop.example.com/api/v3/x"},
		{`"servers": [{"url": "http://plain.example.com:8080/v1"}],`, "", "", "https://plain.example.com:8080/v1/x"},
		{`"servers": [{"url": "ftp://files.example.com"}],`, "", "server_missing", ""},
	} {
		d, err := Load(plain(c.servers), "s.json")
		if err != nil {
			t.Fatal(err)
		}
		dr, err := Generate(d, Options{Server: c.server})
		if code(err) != c.code && !(c.code == "" && err == nil) {
			t.Errorf("%s %s: %v, want %s", c.servers, c.server, err, c.code)
			continue
		}
		if c.url != "" && !strings.Contains(dr.Text, "url: "+c.url+"\n") {
			t.Errorf("want url %s in\n%s", c.url, dr.Text)
		}
		if c.url != "" && strings.HasPrefix(c.servers, `"servers": [{"url": "http:`) && !hasNote(dr, "server_https", "") {
			t.Errorf("http server with a secret: no server_https note")
		}
		if dr != nil && strings.Contains(dr.Text, "get_x") == false {
			t.Errorf("an operation without operationId is named from method and path:\n%s", dr.Text)
		}
	}
	d, _ := Load(plain(`"servers": [{"url": "https://localhost:9000"}],`), "s.json")
	if dr, err := Generate(d, Options{}); err != nil || !hasNote(dr, "host_private", "") {
		t.Errorf("localhost: %v %v", err, dr)
	}
}

func TestLoadRefusals(t *testing.T) {
	deepJSON := strings.Repeat(`{"a":`, MaxDepth+2) + "1" + strings.Repeat("}", MaxDepth+2)
	deepYAML := "openapi: 3.0.0\nx: " + strings.Repeat("[", MaxDepth+2) + strings.Repeat("]", MaxDepth+2) + "\n"
	for _, c := range []struct {
		name, src, code string
	}{
		{"swagger 2", `{"swagger": "2.0", "info": {}}`, "openapi_version"},
		{"no version", `{"info": {}}`, "openapi_version"},
		{"openapi 4", "openapi: 4.0.0\n", "openapi_version"},
		{"too large", "openapi: 3.0.0\n#" + strings.Repeat("x", MaxSize), "spec_too_large"},
		{"deep json", deepJSON, "spec_too_deep"},
		{"deep yaml", deepYAML, "spec_too_deep"},
		{"anchors", "openapi: 3.0.0\na: &x {b: 1}\nc: *x\n", "spec_yaml"},
		{"bad json", `{"openapi": `, "spec_json"},
		{"bad yaml", "openapi: 3.0.0\n  - x: [\n", "spec_yaml"},
		{"list", `[1]`, "spec_shape"},
	} {
		if _, err := Load([]byte(c.src), c.name); code(err) != c.code {
			t.Errorf("%s: %v, want %s", c.name, err, c.code)
		}
	}
	// YAML that strict .rk would refuse (yes, a repeated key) is read
	if d, err := Load([]byte("openapi: 3.0.0\ninfo: {title: yes, version: 1.0}\ninfo: {title: T, version: '1'}\n"), "y"); err != nil || d.Root.Obj("info").Str("title") != "T" {
		t.Errorf("loose YAML: %v", err)
	}
}

func TestRefCycle(t *testing.T) {
	src := `{"openapi": "3.0.0", "info": {"title": "C", "version": "1"}, "servers": [{"url": "https://c.example.com"}],
 "paths": {"/a": {"post": {"operationId": "a", "requestBody": {"content": {"application/json": {"schema": {"$ref": "#/components/schemas/A"}}}},
   "responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Loop"}}}}}}}},
 "components": {"schemas": {"A": {"allOf": [{"$ref": "#/components/schemas/A"}, {"properties": {"x": {"type": "string"}}}]},
   "Loop": {"$ref": "#/components/schemas/Loop"}}}}`
	d, err := Load([]byte(src), "c.json")
	if err != nil {
		t.Fatal(err)
	}
	dr, err := Generate(d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dr.Text, "x: '{input.x}'") || !hasNote(dr, "ref_unresolved", "a") {
		t.Errorf("cycle:\n%s\n%v", dr.Text, dr.Notes)
	}
}

func TestSnake(t *testing.T) {
	for in, want := range map[string]string{"petId": "pet_id", "X-Request-ID": "x_request_id", "list-items": "list_items",
		"getHTTPResponse": "get_http_response", "@odata.count": "odata_count", "2fa": "n_2fa", "": "", "---": "",
		"get_/pets/{petId}": "get_pets_pet_id", "ünïcode": "n_code"} {
		if got := snake(in); got != want {
			t.Errorf("snake(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFetch(t *testing.T) {
	ctx := context.Background()
	if _, err := Fetch(ctx, http.DefaultClient, "http://api.example.com/openapi.json"); code(err) != "fetch_scheme" {
		t.Errorf("http: %v", err)
	}
	if _, err := Fetch(ctx, http.DefaultClient, "https://user:pw@api.example.com/openapi.json"); code(err) != "fetch_scheme" {
		t.Errorf("credentials in URL: %v", err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/big" {
			w.Write([]byte(strings.Repeat("x", MaxSize+1)))
			return
		}
		w.Write([]byte(`{"openapi": "3.1.0"}`))
	}))
	defer srv.Close()
	// the import client refuses a loopback address, whatever the platform's policy
	if _, err := Fetch(ctx, NewClient(connectors.Egress{}), srv.URL+"/openapi.json"); code(err) != "fetch_refused" {
		t.Errorf("loopback: %v", err)
	}
	// a test client that trusts the test server reads it, up to the size limit
	if b, err := Fetch(ctx, srv.Client(), srv.URL+"/openapi.json"); err != nil || !strings.Contains(string(b), "3.1.0") {
		t.Errorf("fetch: %v %s", err, b)
	}
	if _, err := Fetch(ctx, srv.Client(), srv.URL+"/big"); code(err) != "spec_too_large" {
		t.Errorf("big: %v", err)
	}
}

// TestDeclaredEmptyBodies: some generators declare a form body on every operation (a GET, or an optional body
// without fields); there is nothing to send, so the operation is kept. A $ref may point into a list.
func TestDeclaredEmptyBodies(t *testing.T) {
	form := `"requestBody": {"content": {"application/x-www-form-urlencoded": {"schema": {"type": "object", "properties": {}}}}}`
	src := `{"openapi": "3.0.0", "info": {"title": "E", "version": "1"}, "servers": [{"url": "https://e.example.com"}],
 "paths": {"/c": {"get": {"operationId": "getC", ` + form + `, "responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"$ref": "#/paths/~1c/get/x%2Dlist/1"}}}}}, "x-list": [{}, {"type": "object", "properties": {"n": {"type": "integer"}}}]},
   "delete": {"operationId": "deleteC", ` + form + `, "responses": {"200": {"description": "ok"}}},
   "put": {"operationId": "putC", "requestBody": {"content": {"application/octet-stream": {"schema": {"type": "string", "format": "binary"}}}}, "responses": {"200": {"description": "ok"}}},
   "post": {"operationId": "postC", "requestBody": {"content": {"application/x-www-form-urlencoded": {"schema": {"type": "object", "properties": {"a": {"type": "string"}}}}}}, "responses": {"200": {"description": "ok"}}}}}}`
	d, err := Load([]byte(src), "e.json")
	if err != nil {
		t.Fatal(err)
	}
	dr, err := Generate(d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if dr.Actions != 2 || !hasNote(dr, "body_not_json", "postC") || !hasNote(dr, "body_not_json", "putC") || !strings.Contains(dr.Text, "output: {'n': 'n'}") {
		t.Errorf("%d actions, notes %v\n%s", dr.Actions, dr.Notes, dr.Text)
	}
}

func TestFirstSentence(t *testing.T) {
	for in, want := range map[string]string{
		"## OAuth Authentication\n\nUse a **personal** `token`. More text.": "Use a personal token.",
		"## Only a heading":                     "Only a heading",
		"First line\nsecond line.\n\nNext para": "First line second line.",
		"Costs 1.5 dollars. Then more":          "Costs 1.5 dollars.",
	} {
		if got := firstSentence(in, 140); got != want {
			t.Errorf("firstSentence(%q) = %q, want %q", in, got, want)
		}
	}
}
