package s3

import (
	"net/http"
	"testing"
)

// The examples of AWS's "Signature Calculations for the Authorization Header: Transferring Payload in a Single Chunk"
// (Amazon S3 API reference, sigv4-header-based-auth): examplebucket, us-east-1, 24 May 2013.
func TestSignatureKnownAnswers(t *testing.T) {
	const secret = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
	const amzDate = "20130524T000000Z"
	scope := "20130524/us-east-1/s3/aws4_request"
	for _, tc := range []struct {
		name, method, path, query, payload string
		headers                            map[string]string
		signed, sig                        string
	}{
		{"GET object", "GET", "/test.txt", "", emptySHA256,
			map[string]string{"Range": "bytes=0-9"},
			"host;range;x-amz-content-sha256;x-amz-date", "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"},
		{"PUT object", "PUT", "/" + encodePath("test$file.text"), "", "44ce7dd67c959e0d3524ffac1771dfbba87d2b6b4b4e99e42034a8b803f8b072",
			map[string]string{"Date": "Fri, 24 May 2013 00:00:00 GMT", "X-Amz-Storage-Class": "REDUCED_REDUNDANCY"},
			"date;host;x-amz-content-sha256;x-amz-date;x-amz-storage-class", "98ad721746da40c64f1a55b78f14c238d841ea1380cd77a1b5971af0ece108bd"},
		{"GET bucket lifecycle", "GET", "/", "lifecycle", emptySHA256, nil,
			"host;x-amz-content-sha256;x-amz-date", "fea454ca298b7da1c68078a5d1bdbfbbe0d65c699e0f91ac7a200a0136783543"},
		{"GET bucket list", "GET", "/", "max-keys=2&prefix=J", emptySHA256, nil,
			"host;x-amz-content-sha256;x-amz-date", "34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7"},
	} {
		h := http.Header{}
		for k, v := range tc.headers {
			h.Set(k, v)
		}
		h.Set("X-Amz-Date", amzDate)
		h.Set("X-Amz-Content-Sha256", tc.payload)
		h.Set("User-Agent", "not signed")
		creq, signed := canonicalRequest(tc.method, tc.path, tc.query, "examplebucket.s3.amazonaws.com", h, tc.payload)
		if signed != tc.signed {
			t.Errorf("%s: signed headers %s", tc.name, signed)
		}
		if got := signature(secret, "20130524", "us-east-1", amzDate, scope, creq); got != tc.sig {
			t.Errorf("%s: signature %s, want %s\n%s", tc.name, got, tc.sig, creq)
		}
	}
}

func TestCheckKey(t *testing.T) {
	for _, k := range []string{"", "/a", "a/../b", "a/./b", "a\nb", "a\x00b"} {
		if checkKey(k) == nil {
			t.Errorf("%q accepted", k)
		}
	}
	if checkKey("files/_0123/ab/x y+z.txt") != nil {
		t.Error("refused a fine key")
	}
}
