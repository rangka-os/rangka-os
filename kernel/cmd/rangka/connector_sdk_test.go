package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func capture(t *testing.T) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	cmdOut = &b
	t.Cleanup(func() { cmdOut = nil })
	return &b
}

func TestConnectorNewTestPack(t *testing.T) {
	dir := t.TempDir()
	b := capture(t)
	if code, ok := connectorSDK([]string{"connector", "new", "acme_pay", "--auth", "basic", "--category", "payments", "-o", dir}); !ok || code != 0 {
		t.Fatalf("new: %d %v", code, ok)
	}
	conn := filepath.Join(dir, "acme_pay")
	if !strings.Contains(b.String(), "wrote "+filepath.Join(conn, "connector.rk")) {
		t.Fatal(b.String())
	}
	// new never overwrites
	if code, _ := connectorSDK([]string{"connector", "new", "acme_pay", "-o", dir}); code != 1 {
		t.Fatalf("second new: %d", code)
	}
	b.Reset()
	if code, _ := connectorSDK([]string{"connector", "test", conn}); code != 0 {
		t.Fatalf("test: %d\n%s", code, b.String())
	}
	got := b.String()
	for _, want := range []string{"send  acme_pay.get_item: GET https://api.example.com/v1/items/input.item_id",
		"Authorization: Basic [redacted:api_key]", "acme_pay: "} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in\n%s", want, got)
		}
	}
	b.Reset()
	if code, _ := connectorSDK([]string{"connector", "test", "-q", "--json", conn}); code != 0 {
		t.Fatalf("test --json: %d", code)
	}
	var res []map[string]any
	if err := json.Unmarshal(b.Bytes(), &res); err != nil || len(res) != 1 || res[0]["name"] != "acme_pay" {
		t.Fatalf("json %v %s", err, b.String())
	}
	// a pinned value that differs fails the run
	os.WriteFile(filepath.Join(conn, "fixtures", "expect.json"), []byte(`{"get_item.json": {"status": "open"}}`), 0o644)
	b.Reset()
	if code, _ := connectorSDK([]string{"connector", "test", conn, "-q"}); code != 1 {
		t.Fatalf("failing test: %d", code)
	}
	if !strings.Contains(b.String(), `FAIL  acme_pay: get_item.json: status = "done", want "open"`) || strings.Contains(b.String(), "send ") {
		t.Fatal(b.String())
	}
	b.Reset()
	if code, _ := connectorSDK([]string{"connector", "test", conn, "--fixture", "fixtures/item_changed.json", "-q"}); code != 0 {
		t.Fatalf("--fixture: %d %s", code, b.String())
	}
	archive := filepath.Join(dir, "a.tar.gz")
	if code, _ := connectorSDK([]string{"connector", "pack", conn, "-o", archive}); code != 0 {
		t.Fatalf("pack: %d", code)
	}
	if code, _ := connectorSDK([]string{"connector", "pack", "--verify", archive}); code != 0 {
		t.Fatalf("verify: %d", code)
	}
	os.WriteFile(filepath.Join(dir, "bad.tar.gz"), []byte("x"), 0o644)
	if code, _ := connectorSDK([]string{"connector", "pack", "--verify", filepath.Join(dir, "bad.tar.gz")}); code != 1 {
		t.Fatalf("bad verify: %d", code)
	}
	os.WriteFile(filepath.Join(conn, "server.key"), []byte("x"), 0o644)
	if code, _ := connectorSDK([]string{"connector", "pack", conn, "-o", filepath.Join(dir, "c.tar.gz")}); code != 1 {
		t.Fatalf("pack with a key file: %d", code)
	}
}

func TestConnectorSDKRouting(t *testing.T) {
	if _, ok := connectorSDK([]string{"validate"}); ok {
		t.Fatal("other commands are not ours")
	}
	if _, ok := connectorSDK([]string{"connector", "import-openapi", "x.json"}); ok {
		t.Fatal("import-openapi is left to the command switch (contract 0078)")
	}
	for _, args := range [][]string{{"connector"}, {"connector", "bogus"}, {"connector", "new"}, {"connector", "test"},
		{"connector", "pack"}, {"connector", "new", "Bad-Name"}, {"connector", "pack", "--verify", "a", "b"}} {
		if code, ok := connectorSDK(args); !ok || code != 2 {
			t.Fatalf("%v: %d %v", args, code, ok)
		}
	}
	if code, _ := connectorSDK([]string{"connector", "test", t.TempDir()}); code != 2 {
		t.Fatalf("a folder without connector.rk: %d", code)
	}
}

func TestConnectorTestAuthFlag(t *testing.T) {
	dir := t.TempDir()
	capture(t)
	connectorSDK([]string{"connector", "new", "acme", "--auth", "hmac", "-o", dir})
	b := capture(t)
	if code, _ := connectorSDK([]string{"connector", "test", filepath.Join(dir, "acme"), "--auth", "client_id=C-1"}); code != 0 {
		t.Fatalf("%d %s", code, b.String())
	}
	if !strings.Contains(b.String(), "Client-Id: C-1") {
		t.Fatal(b.String())
	}
	if code, _ := connectorSDK([]string{"connector", "test", filepath.Join(dir, "acme"), "--auth", "novalue"}); code != 2 {
		t.Fatalf("bad --auth: %d", code)
	}
}

func TestConnectorTestSkipsFoldersWithoutConnector(t *testing.T) {
	dir := t.TempDir()
	capture(t)
	connectorSDK([]string{"connector", "new", "acme", "-o", dir})
	os.MkdirAll(filepath.Join(dir, "docs"), 0o755)
	b := capture(t)
	if code, _ := connectorSDK([]string{"connector", "test", "-q", filepath.Join(dir, "acme"), filepath.Join(dir, "docs")}); code != 0 {
		t.Fatalf("a folder without connector.rk is skipped: %d %s", code, b.String())
	}
	if code, _ := connectorSDK([]string{"connector", "test", filepath.Join(dir, "docs")}); code != 2 {
		t.Fatalf("nothing to test: %d", code)
	}
}

func TestConnectorPackFromInsideTheFolder(t *testing.T) {
	dir := t.TempDir()
	capture(t)
	connectorSDK([]string{"connector", "new", "acme", "-o", dir})
	conn := filepath.Join(dir, "acme")
	wd, _ := os.Getwd()
	t.Cleanup(func() { os.Chdir(wd) })
	if err := os.Chdir(conn); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // the default archive name lands in the folder: refused every time, nothing written
		if code, _ := connectorSDK([]string{"connector", "pack", "."}); code != 1 {
			t.Fatalf("run %d: %d", i, code)
		}
		if _, err := os.Stat(filepath.Join(conn, "acme-0.1.0.tar.gz")); err == nil {
			t.Fatal("wrote the archive into the folder")
		}
	}
	if code, _ := connectorSDK([]string{"connector", "pack", ".", "-o", "../acme.tar.gz"}); code != 0 {
		t.Fatalf("-o outside: %d", code)
	}
	first, _ := os.ReadFile(filepath.Join(dir, "acme.tar.gz"))
	if code, _ := connectorSDK([]string{"connector", "pack", ".", "-o", "../acme.tar.gz"}); code != 0 {
		t.Fatalf("second -o outside: %d", code)
	}
	second, _ := os.ReadFile(filepath.Join(dir, "acme.tar.gz"))
	if !bytes.Equal(first, second) {
		t.Fatal("packing twice from inside the folder gives different bytes")
	}
}
