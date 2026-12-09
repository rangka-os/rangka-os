package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const petstore = "../../internal/openapi/testdata/petstore.yaml"

func TestConnectorImportOpenAPI(t *testing.T) {
	var buf bytes.Buffer
	cmdOut = &buf
	defer func() { cmdOut = nil }()
	dir := t.TempDir()
	if code := cmdConnector([]string{"import-openapi", petstore, "-o", dir, "--tags", "pets", "--name", "x_pets"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	b, err := os.ReadFile(filepath.Join(dir, "x_pets", "connector.rk"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "name: x_pets\n") || strings.Contains(string(b), "get_inventory") {
		t.Errorf("draft:\n%s", b)
	}
	if !strings.Contains(buf.String(), "wrote "+filepath.Join(dir, "x_pets", "connector.rk")+": 5 action(s)") {
		t.Errorf("output: %s", buf.String())
	}
	// never overwrites
	if code := cmdConnector([]string{"import-openapi", petstore, "-o", dir, "--name", "x_pets"}); code != 1 {
		t.Errorf("overwrite: exit %d", code)
	}
}

func TestConnectorImportStdoutAndList(t *testing.T) {
	var buf bytes.Buffer
	cmdOut = &buf
	defer func() { cmdOut = nil }()
	if code := cmdConnector([]string{"import-openapi", "--ops", "getInventory", petstore}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.HasPrefix(buf.String(), "# yaml-language-server") || !strings.Contains(buf.String(), "name: get_inventory") {
		t.Errorf("stdout: %s", buf.String())
	}
	buf.Reset()
	if code := cmdConnector([]string{"import-openapi", petstore, "--list"}); code != 0 {
		t.Fatalf("list: exit %d", code)
	}
	for _, w := range []string{"listPets", "POST    /pets/{petId}/photo", "auth    bearerAuth: http (bearer)"} {
		if !strings.Contains(buf.String(), w) {
			t.Errorf("list lacks %q:\n%s", w, buf.String())
		}
	}
}

func TestConnectorImportErrors(t *testing.T) {
	cmdOut = &bytes.Buffer{}
	defer func() { cmdOut = nil }()
	for _, c := range []struct {
		args []string
		code int
	}{
		{[]string{}, 2},
		{[]string{"export"}, 2},
		{[]string{"import-openapi"}, 2},
		{[]string{"import-openapi", "a.yaml", "b.yaml"}, 2},
		{[]string{"import-openapi", "missing.yaml"}, 1},
		{[]string{"import-openapi", petstore, "--max", "2"}, 1},
		{[]string{"import-openapi", "http://api.example.com/openapi.json"}, 1},
	} {
		if got := cmdConnector(c.args); got != c.code {
			t.Errorf("%v: exit %d, want %d", c.args, got, c.code)
		}
	}
}

func TestConnectorImportURL(t *testing.T) {
	var buf bytes.Buffer
	cmdOut = &buf
	defer func() { cmdOut = nil }()
	spec, _ := os.ReadFile(petstore)
	var fetched string
	orig := importFetch
	importFetch = func(_ context.Context, u string) ([]byte, error) { fetched = u; return spec, nil }
	defer func() { importFetch = orig }()
	if code := cmdConnector([]string{"import-openapi", "https://api.petstore.example.com/openapi.yaml", "--tags", "store"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if fetched != "https://api.petstore.example.com/openapi.yaml" || !strings.Contains(buf.String(), "url: https://api.petstore.example.com/openapi.yaml") {
		t.Errorf("source url: %s", buf.String())
	}
}
