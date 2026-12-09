package connkit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An rsa-sha256 auth.sign renders with a throwaway PEM key (contract 0089 with 0077 §2): the request shows the
// signature header instead of failing connector_key_invalid, and the key never appears in it.
func TestRSASignedRequestRenders(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "snap")
	if err := os.MkdirAll(filepath.Join(dir, "fixtures"), 0o755); err != nil {
		t.Fatal(err)
	}
	rk := `name: snap
label: {id: SNAP}
summary: {id: SNAP., en: SNAP.}
version: 0.1.0
category: other
hosts: [api.example.com]
auth:
  type: token
  fields:
    - {name: client_id, required: true}
    - {name: private_key, secret: true, required: true}
  sign:
    alg: rsa-sha256
    key: private_key
    header: X-SIGNATURE
    lines: ['{auth.client_id}|{request.timestamp}']
    headers: {X-CLIENT-KEY: '{auth.client_id}', X-TIMESTAMP: '{request.timestamp}'}
actions:
  - name: token
    request: {method: POST, url: 'https://api.example.com/v1.0/access-token/b2b', body: {grantType: client_credentials}}
`
	if err := os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(rk), 0o644); err != nil {
		t.Fatal(err)
	}
	res := run(t, dir, TestOptions{})
	for _, f := range res.Failures {
		if strings.Contains(f, "does not render") {
			t.Fatalf("failure: %s", f)
		}
	}
	if len(res.Requests) != 1 || res.Requests[0].Headers["X-SIGNATURE"] == "" || strings.Contains(res.Requests[0].Headers["X-SIGNATURE"], "PRIVATE KEY") {
		t.Fatalf("requests %+v", res.Requests)
	}
}
