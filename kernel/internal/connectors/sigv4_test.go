package connectors

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// AWS's published SigV4 test suite (aws-sig-v4-test-suite: get-vanilla, get-vanilla-query-order-key-case,
// post-vanilla) uses this key, region, service and time.
const (
	awsKeyID  = "AKIDEXAMPLE"
	awsSecret = "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"
)

func awsSpec(service, region string) *signSpec {
	return parseSign(map[string]any{"alg": "aws-sigv4", "service": service, "region": region, "key_id": "auth.access_key_id",
		"key": "secret_access_key", "session_token": "session_token"})
}

func pinSignNow(t *testing.T, at time.Time) {
	old := signNow
	signNow = func() time.Time { return at }
	t.Cleanup(func() { signNow = old })
}

func TestSigV4TestSuiteVectors(t *testing.T) {
	pinSignNow(t, time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))
	keys := authOf(map[string]string{"access_key_id": awsKeyID, "secret_access_key": awsSecret})
	for _, tc := range []struct {
		name, method, url, wantURL, sig string
	}{
		{"get-vanilla", "GET", "https://example.amazonaws.com/", "https://example.amazonaws.com/",
			"5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"},
		{"get-vanilla-query-order-key-case", "GET", "https://example.amazonaws.com/?Param2=value2&Param1=value1",
			"https://example.amazonaws.com/?Param1=value1&Param2=value2", "b97d918cfa904a5beff61c982a1b6f458b799221646efd99d3219ec94cdf2500"},
		{"post-vanilla", "POST", "https://example.amazonaws.com/", "https://example.amazonaws.com/",
			"5da7c1a2acd57cee7505fc6676e4e544621c30862966e37dddb68e92efbe5d6b"},
		{"no path signs /", "GET", "https://example.amazonaws.com", "https://example.amazonaws.com",
			"5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := &Rendered{Method: tc.method, URL: tc.url, Headers: map[string]string{}}
			if err := signRequest(awsSpec("service", "us-east-1"), out, "", keys, nil); err != nil {
				t.Fatal(err)
			}
			want := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=host;x-amz-date, Signature=" + tc.sig
			if out.Headers["Authorization"] != want {
				t.Fatalf("authorization\n got %s\nwant %s", out.Headers["Authorization"], want)
			}
			if out.Headers["X-Amz-Date"] != "20150830T123600Z" || out.URL != tc.wantURL {
				t.Fatalf("date %q url %q", out.Headers["X-Amz-Date"], out.URL)
			}
		})
	}
}

// Vectors computed outside Go by a stdlib Python SigV4 (hmac, hashlib) that reproduces the suite's vectors above.
func TestSigV4BodyTargetSessionAndS3(t *testing.T) {
	pinSignNow(t, time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))
	token := "AQoDYXdzEPT//////////wEXAMPLEtc764bNrC9SAPBSM22wDOk4x4HIZ8j4FZTwdQWLWsKWHGBuFqwAeMicRXmxfpSPfIeoIYRqTflfKD8YUuwthAx7mSEI/qkPpKPi/kMcGdQrmGdeehM4IC1NtBmUpp2wUE8phUZampKsburEDy0KPkyQDYwT7WZ0wq5VSXDvp75YU9HFvlRd8Tx6q6fE8YQcHNVXAkiY9q6d+xo0rKwT38xVqr7ZD0u0iPPkUL64lIZbqBAz+scqKmlzm8FDrypNC9Yjc8fPOLn9FX9KSYvKTr4rvx3iSIlTJabIQwj2ICCR/oLxBA=="
	out := &Rendered{Method: "GET", URL: "https://example.amazonaws.com/", Headers: map[string]string{}}
	keys := authOf(map[string]string{"access_key_id": awsKeyID, "secret_access_key": awsSecret, "session_token": token})
	if err := signRequest(awsSpec("service", "us-east-1"), out, "", keys, nil); err != nil {
		t.Fatal(err)
	}
	if out.Headers["X-Amz-Security-Token"] != token || out.Headers["Authorization"] != "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=host;x-amz-date;x-amz-security-token, Signature=c8db8b9676d526f735dac5330f17623554c6cad1e2980d321903e9a3884c051b" {
		t.Fatalf("session token: %v", out.Headers)
	}

	// Redshift Data API: a JSON body and the action's X-Amz-Target header (any case) are signed; the region comes
	// from an auth field
	pinSignNow(t, time.Date(2026, 11, 27, 17, 0, 0, 0, time.FixedZone("WIB", 7*3600)))
	out = &Rendered{Method: "POST", URL: "https://redshift-data.ap-southeast-3.amazonaws.com/",
		Headers: map[string]string{"x-amz-target": "RedshiftData.ExecuteStatement", "Content-Type": "application/x-amz-json-1.1"}, BodyBytes: []byte(`{"Sql":"select 1"}`)}
	keys = authOf(map[string]string{"access_key_id": awsKeyID, "secret_access_key": awsSecret, "region": "ap-southeast-3"})
	if err := signRequest(awsSpec("redshift-data", "{auth.region}"), out, "", keys, nil); err != nil {
		t.Fatal(err)
	}
	if got := out.Headers["Authorization"]; got != "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20261127/ap-southeast-3/redshift-data/aws4_request, SignedHeaders=host;x-amz-date;x-amz-target, Signature=ec93a975d4903796514ddf1a56220218c0f75b0e0ebf7a7d32b2e25848ef89f9" {
		t.Fatalf("redshift: %s", got)
	}

	// S3: the path is encoded once (S3's rule), X-Amz-Content-Sha256 is sent and signed; the region is a setting
	out = &Rendered{Method: "PUT", URL: "https://bucket.s3.ap-southeast-1.amazonaws.com/my%20dir/a%2Bb.txt", Headers: map[string]string{}, BodyBytes: []byte("hello")}
	keys = authOf(map[string]string{"access_key_id": awsKeyID, "secret_access_key": awsSecret})
	if err := signRequest(awsSpec("s3", "{settings.region}"), out, "", keys, map[string]any{"region": "ap-southeast-1"}); err != nil {
		t.Fatal(err)
	}
	if out.Headers["X-Amz-Content-Sha256"] != "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824" ||
		out.Headers["Authorization"] != "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20261127/ap-southeast-1/s3/aws4_request, SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=988082930d210f04bfad1b9a2f98de3d3e7f7c80c61ec148f36dc3d5840fb15e" {
		t.Fatalf("s3: %v", out.Headers)
	}
}

func TestSigV4CanonicalURIAndQuery(t *testing.T) {
	for _, tc := range []struct{ path, service, want string }{
		{"", "ses", "/"},
		{"/documents%20and%20settings/", "ses", "/documents%2520and%2520settings/"}, // non-S3: encoded again
		{"/documents%20and%20settings/", "s3", "/documents%20and%20settings/"},
		{"/a%2Fb/c~d", "s3", "/a%2Fb/c~d"}, // an encoded slash stays inside its segment
		{"/caf%C3%A9", "s3", "/caf%C3%A9"},
	} {
		if got := sigv4URI(tc.path, tc.service); got != tc.want {
			t.Errorf("sigv4URI(%q, %s) = %q, want %q", tc.path, tc.service, got, tc.want)
		}
	}
	if got := sigv4Query("b=2&a=x+y&a=1&c&d=%7E%2A"); got != "a=1&a=x%20y&b=2&c=&d=~%2A" {
		t.Errorf("query %q", got)
	}
}

func TestSigV4Fails(t *testing.T) {
	out := func() *Rendered {
		return &Rendered{Method: "GET", URL: "https://example.amazonaws.com/", Headers: map[string]string{}}
	}
	// the secret is not set: needs auth, nothing signed
	o := out()
	if err := signRequest(awsSpec("service", "us-east-1"), o, "", authOf(map[string]string{"access_key_id": awsKeyID}), nil); !errors.Is(err, ErrNeedsAuth) || o.Headers["Authorization"] != "" {
		t.Fatalf("missing secret: %v %v", err, o.Headers)
	}
	// the key id is not set
	if err := signRequest(awsSpec("service", "us-east-1"), out(), "", authOf(map[string]string{"secret_access_key": awsSecret}), nil); !errors.Is(err, ErrNeedsAuth) {
		t.Fatalf("missing key id: %v", err)
	}
	// the region field is not set
	if err := signRequest(awsSpec("service", "{auth.region}"), out(), "", authOf(map[string]string{"access_key_id": awsKeyID, "secret_access_key": awsSecret}), nil); !errors.Is(err, ErrNeedsAuth) {
		t.Fatalf("missing region: %v", err)
	}
	// no service
	if err := signRequest(awsSpec("", "us-east-1"), out(), "", authOf(map[string]string{"access_key_id": awsKeyID, "secret_access_key": awsSecret}), nil); err == nil {
		t.Fatal("no service accepted")
	}
	// the secret in the region template would be sent in the credential scope
	s := awsSpec("service", "{auth.secret_access_key}")
	s.never = map[string]bool{"secret_access_key": true}
	if err := signRequest(s, out(), "", authOf(map[string]string{"access_key_id": awsKeyID, "secret_access_key": awsSecret}), nil); !errors.Is(err, ErrKeySent) {
		t.Fatalf("secret in region: %v", err)
	}
}

func TestSigV4HostCaseNormalisedPathsAndDuplicateHeaders(t *testing.T) {
	pinSignNow(t, time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))
	keys := authOf(map[string]string{"access_key_id": awsKeyID, "secret_access_key": awsSecret})
	// a mixed-case host is sent and signed in lower case (get-vanilla again)
	out := &Rendered{Method: "GET", URL: "https://Example.AmazonAWS.com/", Headers: map[string]string{}}
	if err := signRequest(awsSpec("service", "us-east-1"), out, "", keys, nil); err != nil {
		t.Fatal(err)
	}
	if out.URL != "https://example.amazonaws.com/" || !strings.HasSuffix(out.Headers["Authorization"], "Signature=5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31") {
		t.Fatalf("host case: %s %s", out.URL, out.Headers["Authorization"])
	}
	// non-S3 paths are normalised like AWS's suite (get-slash-dot-slash, get-slashes, get-relative-relative,
	// get-slash-pointless-dot); S3 keys are not
	for _, tc := range []struct{ path, service, want string }{
		{"/./", "service", "/"},
		{"//example//", "service", "/example/"},
		{"/example1/example2/../..", "service", "/"},
		{"/./example", "service", "/example"},
		{"/a/../b/./c/", "service", "/b/c/"},
		{"//a/./b/../c", "s3", "//a/./b/../c"},
	} {
		if got := sigv4URI(tc.path, tc.service); got != tc.want {
			t.Errorf("sigv4URI(%q, %s) = %q, want %q", tc.path, tc.service, got, tc.want)
		}
	}
	// two headers that differ only in case are refused, not signed one way and sent another
	out = &Rendered{Method: "POST", URL: "https://example.amazonaws.com/", Headers: map[string]string{"X-Amz-Target": "A", "x-amz-target": "B"}}
	if err := signRequest(awsSpec("service", "us-east-1"), out, "", keys, nil); err == nil || !strings.Contains(err.Error(), "X-Amz-Target and x-amz-target differ only in case") || out.Headers["Authorization"] != "" {
		t.Fatalf("duplicate headers: %v", err)
	}
}
