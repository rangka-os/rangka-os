package connkit

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScaffoldValidatesAndPassesItsFixtures(t *testing.T) {
	for _, auth := range Auths {
		t.Run(auth, func(t *testing.T) {
			files, err := Scaffold("acme_shop", NewOptions{Auth: auth, Category: "sales"})
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(t.TempDir(), "acme_shop")
			if err := WriteScaffold(dir, files); err != nil {
				t.Fatal(err)
			}
			l, err := Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(l.Problems) != 0 {
				t.Fatalf("validator: %+v", l.Problems)
			}
			res, err := Test(dir, TestOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if !res.OK() || len(res.Warnings) != 0 {
				t.Fatalf("failures %v warnings %v", res.Failures, res.Warnings)
			}
			if res.Checks < 8 {
				t.Fatalf("only %d checks", res.Checks)
			}
			if len(res.Requests) == 0 || res.Requests[0].Action != "get_item" || res.Requests[0].Method != "GET" ||
				res.Requests[0].URL != "https://api.example.com/v1/items/input.item_id" {
				t.Fatalf("requests %+v", res.Requests)
			}
			for _, r := range res.Requests {
				for k, v := range r.Headers {
					if strings.Contains(v, "rk-placeholder") {
						t.Fatalf("%s: header %s shows a secret: %s", r.Action, k, v)
					}
				}
			}
			readme := files["README.md"]
			for _, h := range []string{"## Setup", "## Webhook", "## Needs from the kernel", "## Sources"} {
				if !strings.Contains(readme, h) {
					t.Fatalf("README misses %s", h)
				}
			}
		})
	}
}

func TestScaffoldAuthHeaders(t *testing.T) {
	want := map[string]string{
		"token":  "Bearer [redacted:api_key]",
		"oauth2": "Bearer [redacted:access_token]",
		"basic":  "Basic [redacted:api_key]",
	}
	for auth, header := range want {
		files, _ := Scaffold("acme", NewOptions{Auth: auth})
		dir := filepath.Join(t.TempDir(), "acme")
		if err := WriteScaffold(dir, files); err != nil {
			t.Fatal(err)
		}
		res, err := Test(dir, TestOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Requests[0].Headers["Authorization"]; got != header {
			t.Fatalf("%s: Authorization = %q, want %q", auth, got, header)
		}
	}
	files, _ := Scaffold("acme", NewOptions{Auth: "hmac"})
	dir := filepath.Join(t.TempDir(), "acme")
	if err := WriteScaffold(dir, files); err != nil {
		t.Fatal(err)
	}
	res, _ := Test(dir, TestOptions{})
	h := res.Requests[0].Headers
	if h["Client-Id"] != "auth.client_id" || h["Signature"] == "" || h["Request-Id"] == "" {
		t.Fatalf("hmac headers %v", h)
	}
}

func TestScaffoldRefuses(t *testing.T) {
	for _, bad := range []string{"Acme", "1acme", "acme-shop", "acme__x", "acme_", "", strings.Repeat("a", 41)} {
		if _, err := Scaffold(bad, NewOptions{}); err == nil {
			t.Fatalf("name %q accepted", bad)
		}
	}
	if _, err := Scaffold("acme", NewOptions{Auth: "jwt"}); err == nil {
		t.Fatal("unknown auth accepted")
	}
	if _, err := Scaffold("acme", NewOptions{Category: "toys"}); err == nil {
		t.Fatal("unknown category accepted")
	}
	if _, err := Scaffold("acme", NewOptions{Vendor: "Acme: {x}"}); err == nil {
		t.Fatal("a vendor that breaks the file accepted")
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("x"), 0o644)
	files, _ := Scaffold("acme", NewOptions{})
	if err := WriteScaffold(dir, files); !errors.Is(err, ErrExists) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "connector.rk")); err == nil {
		t.Fatal("wrote into a folder with files")
	}
}

func TestScaffoldCompanyConnector(t *testing.T) {
	files, err := Scaffold("x_inhouse", NewOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(files["connector.rk"], "label: {id: Inhouse}") {
		t.Fatal("vendor defaults to the name without x_")
	}
	dir := filepath.Join(t.TempDir(), "x_inhouse")
	if err := WriteScaffold(dir, files); err != nil {
		t.Fatal(err)
	}
	res, err := Test(dir, TestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK() || len(res.Warnings) != 0 {
		t.Fatalf("a company connector is validated as a site's: %v %v", res.Failures, res.Warnings)
	}
}

func TestScaffoldReservedNames(t *testing.T) {
	for _, n := range []string{"con", "aux", "nul", "prn", "com1", "lpt9", "test", "new", "pack", "help", "connector"} {
		if _, err := Scaffold(n, NewOptions{}); err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Fatalf("%s: err = %v", n, err)
		}
	}
	if _, err := Scaffold("com10", NewOptions{}); err != nil {
		t.Fatalf("com10 is not a device name: %v", err)
	}
}
