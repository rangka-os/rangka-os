package connectors

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"testing"
	"time"
)

// A streamed body (a raw file upload) is signed over the bytes sent, never as an empty payload: SigV4's payload hash
// (X-Amz-Content-Sha256 on s3) and the signature equal those of the same bytes held in memory (contract 0083 §8,
// "Merging with 0077").
func TestSigV4StreamedRawUploadSignsSentBytes(t *testing.T) {
	pinSignNow(t, time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))
	f := &memFile{data: bytes.Repeat([]byte("rangka"), 100000)}
	r := bodyResolver(t, `
  - name: put
    request: {method: PUT, url: 'https://bucket.s3.amazonaws.com/o.bin', encoding: raw, body: '{input.file}'}
    input: [{name: file, type: file}]
`, map[string]*File{"org1/att_1": f.file("att_1", "o.bin", "application/octet-stream")})
	streamed := renderAction(t, r, "put", map[string]any{"file": "att_1"})
	if streamed.BodyBytes != nil || streamed.stream == nil {
		t.Fatal("the raw file body is not streamed")
	}
	inMemory := &Rendered{Method: streamed.Method, URL: streamed.URL, Headers: maps.Clone(streamed.Headers), BodyBytes: f.data}
	keys := authOf(map[string]string{"access_key_id": awsKeyID, "secret_access_key": awsSecret})
	for _, out := range []*Rendered{streamed, inMemory} {
		if err := signRequest(awsSpec("s3", "us-east-1"), out, "", keys, nil); err != nil {
			t.Fatal(err)
		}
	}
	sum := sha256.Sum256([]byte(sentBody(t, streamed)))
	if got := streamed.Headers["X-Amz-Content-Sha256"]; got != fmt.Sprintf("%x", sum) {
		t.Fatalf("payload hash %s is not the hash of the bytes sent", got)
	}
	if streamed.Headers["Authorization"] != inMemory.Headers["Authorization"] {
		t.Fatalf("streamed and in-memory signatures differ:\n%s\n%s", streamed.Headers["Authorization"], inMemory.Headers["Authorization"])
	}
}

// {request.digest}, {request.digest_hex} and {request.body} of an HMAC signature read a streamed body as sent; a file
// that cannot be read for them fails the signature with request_file.
func TestHMACStreamedBodyPlaceholders(t *testing.T) {
	pinSignNow(t, time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC))
	f := &memFile{data: []byte("hello file")}
	gone := &File{ID: "att_gone", Name: "a.bin", ContentType: "application/octet-stream", Size: 4,
		Open: func() (io.ReadCloser, error) { return nil, errors.New("blob missing") }}
	r := bodyResolver(t, `
  - name: put
    request: {method: PUT, url: 'https://api.example.com/o', encoding: raw, body: '{input.file}'}
    input: [{name: file, type: file}]
`, map[string]*File{"org1/att_1": f.file("att_1", "o.bin", "application/octet-stream"), "org1/att_gone": gone})
	spec := func() *signSpec {
		return parseSign(map[string]any{"alg": "hmac-sha256", "key": "secret_key", "encoding": "hex", "header": "X-Sig",
			"lines": []any{"{request.digest}", "{request.digest_hex}", "{request.body}"}})
	}
	keys := authOf(map[string]string{"secret_key": "k"})
	streamed := renderAction(t, r, "put", map[string]any{"file": "att_1"})
	inMemory := &Rendered{Method: streamed.Method, URL: streamed.URL, Headers: maps.Clone(streamed.Headers), BodyBytes: f.data}
	for _, out := range []*Rendered{streamed, inMemory} {
		if err := signRequest(spec(), out, "/o", keys, nil); err != nil {
			t.Fatal(err)
		}
	}
	if streamed.Headers["X-Sig"] == "" || streamed.Headers["X-Sig"] != inMemory.Headers["X-Sig"] {
		t.Fatalf("streamed %q, in memory %q", streamed.Headers["X-Sig"], inMemory.Headers["X-Sig"])
	}
	broken := renderAction(t, r, "put", map[string]any{"file": "att_gone"})
	if err := signRequest(spec(), broken, "/o", keys, nil); !errors.Is(err, ErrRequestFile) || broken.Headers["X-Sig"] != "" {
		t.Fatalf("unreadable file: %v, %q", err, broken.Headers["X-Sig"])
	}
}
