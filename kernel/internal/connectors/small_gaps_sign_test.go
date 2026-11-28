package connectors

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"
)

func hmacHex(key, msg string) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(msg))
	return hex.EncodeToString(m.Sum(nil))
}

// Contract 0087 §3, Lalamove: Authorization: hmac <key>:<epoch ms>:<hex HMAC-SHA256 of
// "<ms>\r\n<METHOD>\r\n<path>\r\n\r\n<body>">, recomputed here from the bytes sent.
func TestSignLalamoveEpochMsAndBody(t *testing.T) {
	pinSignNow(t, time.UnixMilli(1764315005123))
	auth := map[string]any{"type": "hmac",
		"fields": []any{map[string]any{"name": "api_key"}, map[string]any{"name": "api_secret", "secret": true}},
		"sign": map[string]any{"alg": "hmac-sha256", "key": "api_secret", "encoding": "hex", "header": "Authorization",
			"value":   "hmac {auth.api_key}:{request.epoch_ms}:{signature}",
			"headers": map[string]any{"Request-ID": "{request.id}"},
			"lines":   []any{"{request.epoch_ms}\r", "{request.method}\r", "{request.target}\r", "\r", "{request.body}"}}}
	conn := connWith(auth, "https://bank.example.com/v3/quotations", nil)
	act := conn["actions"].([]any)[0].(map[string]any)
	act["request"].(map[string]any)["method"] = "POST"
	act["request"].(map[string]any)["body"] = map[string]any{"data": map[string]any{"serviceType": "MOTORCYCLE", "language": "id_ID"}}
	r := signedResolver(conn, map[string]any{"api_key": "pk_test_abc", "api_secret": "sk_test_xyz"})
	out, err := r.Render(context.Background(), "o", "c", "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	body := string(out.BodyBytes)
	if body != `{"data":{"language":"id_ID","serviceType":"MOTORCYCLE"}}` {
		t.Fatalf("body %s", body)
	}
	want := "hmac pk_test_abc:1764315005123:" + hmacHex("sk_test_xyz", "1764315005123\r\nPOST\r\n/v3/quotations\r\n\r\n"+body)
	if out.Headers["Authorization"] != want || len(out.Headers["Request-ID"]) != 36 {
		t.Fatalf("headers %v, want %s", out.Headers, want)
	}
	// a GET signs an empty body and keeps its line
	act["request"].(map[string]any)["method"] = "GET"
	delete(act["request"].(map[string]any), "body")
	out, err = signedResolver(conn, map[string]any{"api_key": "pk_test_abc", "api_secret": "sk_test_xyz"}).Render(context.Background(), "o", "c", "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := "hmac pk_test_abc:1764315005123:" + hmacHex("sk_test_xyz", "1764315005123\r\nGET\r\n/v3/quotations\r\n\r\n"); out.Headers["Authorization"] != want {
		t.Fatalf("GET %s, want %s", out.Headers["Authorization"], want)
	}
}

// Indodana: Authorization: Bearer <key>:<epoch s>:<hex HMAC-SHA256 of "<key>:<epoch s>">; iPaymu's compact timestamp
// header in +07:00; Kirim.Email's Timestamp header equals the signed epoch.
func TestSignEpochAndCompactTimestamp(t *testing.T) {
	at := time.Date(2026, 11, 28, 7, 30, 5, 0, time.UTC)
	pinSignNow(t, at)
	auth := map[string]any{"type": "hmac",
		"fields": []any{map[string]any{"name": "api_key"}, map[string]any{"name": "secret_key", "secret": true}},
		"sign": map[string]any{"alg": "hmac-sha256", "key": "secret_key", "encoding": "hex", "header": "Authorization",
			"value":            "Bearer {auth.api_key}:{request.epoch}:{signature}",
			"timestamp_offset": "+07:00",
			"headers":          map[string]any{"Timestamp": "{request.epoch}", "X-Compact": "{request.timestamp_compact}", "X-ISO": "{request.timestamp}"},
			"lines":            []any{"{auth.api_key}:{request.epoch}"}}}
	r := signedResolver(connWith(auth, "https://bank.example.com/v2/transactions/1", nil), map[string]any{"api_key": "key1", "secret_key": "s3"})
	out, err := r.Render(context.Background(), "o", "c", "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	epoch := "1795851005"
	if got, want := out.Headers["Authorization"], "Bearer key1:"+epoch+":"+hmacHex("s3", "key1:"+epoch); got != want {
		t.Fatalf("Authorization %s, want %s", got, want)
	}
	if out.Headers["Timestamp"] != epoch || out.Headers["X-Compact"] != "20261128143005" || out.Headers["X-ISO"] != "2026-11-28T14:30:05+07:00" {
		t.Fatalf("headers %v", out.Headers)
	}
	// UTC without timestamp_offset
	delete(auth["sign"].(map[string]any), "timestamp_offset")
	out, err = signedResolver(connWith(auth, "https://bank.example.com/x", nil), map[string]any{"api_key": "key1", "secret_key": "s3"}).Render(context.Background(), "o", "c", "a", nil)
	if err != nil || out.Headers["X-Compact"] != "20261128073005" {
		t.Fatalf("UTC compact %v %v", out.Headers, err)
	}
}

// Flip: X-Signature = base64 SHA256withRSA of the body as sent, on create_disbursement only (sign: false elsewhere).
func TestSignRSAOverBodyAndSignFalse(t *testing.T) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	auth := map[string]any{"type": "basic",
		"fields": []any{map[string]any{"name": "secret_key", "secret": true}, map[string]any{"name": "private_key", "secret": true}},
		"sign":   map[string]any{"alg": "rsa-sha256", "key": "private_key", "encoding": "base64", "header": "X-Signature", "lines": []any{"{request.body}"}}}
	conn := map[string]any{"name": "c", "hosts": []any{"bigflip.id"}, "auth": auth, "actions": []any{
		map[string]any{"name": "create_disbursement", "request": map[string]any{"method": "POST", "url": "https://bigflip.id/api/v3/disbursement",
			"body": map[string]any{"account_number": "{input.account}", "amount": "{input.amount}"}}},
		map[string]any{"name": "get_balance", "sign": false, "request": map[string]any{"method": "GET", "url": "https://bigflip.id/api/v2/general/balance"}},
	}}
	vals := map[string]any{"secret_key": "flip-secret", "private_key": pkcs8PEM(t, k)}
	r := signedResolver(conn, vals)
	out, err := r.Render(context.Background(), "o", "c", "create_disbursement", map[string]any{"account": "5465327020", "amount": "10000"})
	if err != nil {
		t.Fatal(err)
	}
	sig, err := base64.StdEncoding.DecodeString(out.Headers["X-Signature"])
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(out.BodyBytes)
	if err := rsa.VerifyPKCS1v15(&k.PublicKey, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatalf("verify over %s: %v", out.BodyBytes, err)
	}
	if !strings.HasPrefix(out.Headers["Authorization"], "Basic ") {
		t.Fatalf("basic auth still applies: %v", out.Headers)
	}
	out, err = r.Render(context.Background(), "o", "c", "get_balance", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, signed := out.Headers["X-Signature"]; signed || !strings.HasPrefix(out.Headers["Authorization"], "Basic ") || !out.Secret {
		t.Fatalf("sign: false: %v secret=%v", out.Headers, out.Secret)
	}
	// a key that only signs is still never sent from an unsigned action
	conn["actions"].([]any)[1].(map[string]any)["request"].(map[string]any)["headers"] = map[string]any{"X-Leak": "{auth.private_key}"}
	if _, err := signedResolver(conn, vals).Render(context.Background(), "o", "c", "get_balance", nil); !errors.Is(err, ErrKeySent) {
		t.Fatalf("key in an unsigned action: %v", err)
	}
}

// {request.body} is signed, never sent; a body above the bound is not signed.
func TestSignBodyRefusals(t *testing.T) {
	base := func() map[string]any {
		return map[string]any{"type": "hmac", "fields": []any{map[string]any{"name": "k", "secret": true}},
			"sign": map[string]any{"alg": "hmac-sha256", "key": "k", "header": "X-Sig", "lines": []any{"{request.body}"}}}
	}
	post := func(auth map[string]any, body any) error {
		conn := connWith(auth, "https://bank.example.com/x", nil)
		req := conn["actions"].([]any)[0].(map[string]any)["request"].(map[string]any)
		req["method"], req["body"] = "POST", body
		_, err := signedResolver(conn, map[string]any{"k": "key"}).Render(context.Background(), "o", "c", "a", nil)
		return err
	}
	a := base()
	a["sign"].(map[string]any)["headers"] = map[string]any{"X-Body": "{request.body}"}
	if err := post(a, map[string]any{"x": "1"}); err == nil || !strings.Contains(err.Error(), "{request.body}") {
		t.Fatalf("body in a header: %v", err)
	}
	a = base()
	a["sign"].(map[string]any)["value"] = "{request.body}:{signature}"
	if err := post(a, map[string]any{"x": "1"}); err == nil || !strings.Contains(err.Error(), "{request.body}") {
		t.Fatalf("body in value: %v", err)
	}
	if err := post(base(), map[string]any{"x": strings.Repeat("a", maxSignBody)}); !errors.Is(err, ErrSignBodyTooLarge) {
		t.Fatalf("large body: %v", err)
	}
	if err := post(base(), map[string]any{"x": strings.Repeat("a", 1000)}); err != nil {
		t.Fatalf("small body: %v", err)
	}
}

// An action with sign: false on a signed connector still uses https and a declared host (contract 0087 §4, 0077 §4).
func TestSignFalseKeepsHostRules(t *testing.T) {
	auth := map[string]any{"type": "hmac", "fields": []any{map[string]any{"name": "api_key"}, map[string]any{"name": "api_secret", "secret": true}},
		"sign": map[string]any{"alg": "hmac-sha256", "key": "api_secret", "header": "X-Sig", "lines": []any{"{request.method}"}}}
	for _, u := range []string{"http://bank.example.com/x", "https://evil.example.net/x"} {
		conn := connWith(auth, u, nil)
		conn["actions"].([]any)[0].(map[string]any)["sign"] = false
		_, err := signedResolver(conn, map[string]any{"api_key": "k", "api_secret": "s"}).Render(context.Background(), "o", "c", "a", nil)
		if !errors.Is(err, ErrHostRefused) {
			t.Errorf("%s: %v", u, err)
		}
	}
}

// SigV4's region and service go into the Authorization header: {request.body} is refused there.
func TestSigV4RefusesBodyInScope(t *testing.T) {
	for _, k := range []string{"region", "service"} {
		sg := map[string]any{"alg": "aws-sigv4", "service": "service", "region": "us-east-1", "key_id": "access_key_id", "key": "secret_access_key"}
		sg[k] = "{request.body}"
		auth := map[string]any{"type": "hmac", "fields": awsAuth["fields"], "sign": sg}
		conn := connWith(auth, "https://example.amazonaws.com/", nil)
		req := conn["actions"].([]any)[0].(map[string]any)["request"].(map[string]any)
		req["method"], req["body"] = "POST", map[string]any{"x": "hello"}
		_, err := signedResolver(conn, map[string]any{"access_key_id": awsKeyID, "secret_access_key": awsSecret}).Render(context.Background(), "o", "c", "a", nil)
		if err == nil || !strings.Contains(err.Error(), "{request.body}") {
			t.Errorf("%s: %v", k, err)
		}
	}
}
