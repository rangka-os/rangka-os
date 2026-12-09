package connectors

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"strings"
	"testing"
	"time"
)

// testRSAKey is a 2048-bit key made for these tests only (openssl genrsa); "TESTING KEY" keeps secret scanners
// quiet. The vectors below were signed by OpenSSL (openssl dgst -sha256 -sign), outside Go.
var testRSAKey = strings.ReplaceAll(`-----BEGIN RSA TESTING KEY-----
MIIEpAIBAAKCAQEA8ii1r2GDcItMFmWxH2Z4rPe/fsl6mKJHia8FtuOPkKEmsUUQ
T6lYqruCeVkioNHSNLJwWxZRu0tmZnEG1JZ4FHWRBb3GS07bjnOS94polsoVvtAr
qVscfqa9pD4lxOwMBIZPB1A9JIM2b4gsmle404lePm3tEko/NkBHyC4ex6V8I+Cf
g5VgrXbC1a49AWDDtshnUkCEUN/Nwf8jBZxkyAQC7ifKzuSlsU3g7unFQhqql0kQ
YmgQ1D7o5MFmOcByh26jH54pyw1bekwfjtfgtJNeIUYivuVQTlOezDeLmEb77xj7
qoSs0Y3QMRRGHeIX9bOG1tcrHUfJZ/r89V3sqQIDAQABAoIBAFrumYbxfZtp21j/
t7q8Tm1ZHOH9w1kEewuDGwi5u+PJ988SSZU4WLDH968cnwm3sJEUPmed4nQL1Lh8
Ed4LYK0CFsKKqCcIRh7gXFwy76JL4U2FOxf9vB38+/JsWd9v6fVa/9sVsNgAo5TP
FDyi2ycoCqkzuxWmpsT2712GoA1EZmPpvlGyIBJY1aMNwGpYjMJgEkH93ss2Yr/s
Yz+WUv1iXij2YZNyJqzK37EhgC3DSrxNOg9D2F8kdZbdJEeVGQZmKitjqzdL9TIm
OXD061yN7uG4ajvsk7f+GfaBW7h47K81T2OOkNDYBem5lMDPVP0oNdtsi1JHxUPj
wMTFiocCgYEA/0cNGj6aCwSuHxKYmbb/w/ldLZBmzISh49O5Lz3t9rCkUlnGt5VD
0Hh9H1Ilboptn7AblnfmIK+NyGSNU1a5Bjl1cn/eoTUPJSEeTjZUTZqFmAaGFaKQ
51k+H86CmHgcxDCdfxp5lgTPjH0+xylAwoK/bMiO1nHBZCc+jBlqc/sCgYEA8tgn
dgZ2oeuUP2u7FaOMpDrij8JWiiVJB3x39zPjJNMNPpCeRxlSKwRcQ6NhhGBfle++
llCejx/p6WaRvHyU1Vappt0Clj1SBnRF6LKMhyD36JJQNEMYuBKfquTEy6kOD9Fk
5tn5aU7b9KgW8YJHrUWrX2W6FFJykWI+CIxJHKsCgYAFYBWii9bqjHquJNIZyoSw
N7wCjZvcip5uEbNAj2lHXIjZQxKwIvB+n0rjMfOf1EJirm6mSHgMECZIJfXj31ue
Ce+zLYYeluNuwLfGpdY4nBxcCycfpYCvnm10dgDB/SV97Bgk6QXOZuOH7cs4nmHC
tsYZIFABq/uKhFkI0jAvqQKBgQCdKrYHVdGLo/rzPNb8/zdzxsSAxAbcK5tjI/RE
Yil82Lb2qgQ2AbZDLvRDtkbTtMfIMzyG7jBgcwghTYe+lGaC2C6+VsVo1ND0amYg
XwZCIl0wARm1aUNjRnJd2Odg4829AQkruyEHPclvQyZuMaIQC0oJWL4gjuelHg8F
2z0qNwKBgQC5oQPNnlmZ1rwkQJOZqTOCbzrl6rb/iQPTmozsY2+TGOIQ+fLSU63U
dBXX3cggGWdTNuppUMiZCqDAsc2P5X6f1yLXp+/ZYM+hgTitfPw9Wthc74K0Tr1P
cSaw22eDW987jqRLP1LdqrUmPth45WBJ+vq/tViAgxvHcmsDNQNsAA==
-----END RSA TESTING KEY-----`, "TESTING KEY", "PRIVATE KEY")

func pkcs8PEM(t *testing.T, k any) string {
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func snapSpec() *signSpec {
	return parseSign(map[string]any{"alg": "rsa-sha256", "key": "private_key", "encoding": "base64", "header": "X-SIGNATURE",
		"timestamp_offset": "+07:00", "headers": map[string]any{"X-CLIENT-KEY": "{auth.client_id}", "X-TIMESTAMP": "{request.timestamp}"},
		"lines": []any{"{auth.client_id}|{request.timestamp}"}})
}

// SNAP BI B2B access token: X-SIGNATURE = base64(SHA256withRSA(private key, client_id|X-TIMESTAMP)), the timestamp
// in +07:00.
func TestSignRSASnapB2BVector(t *testing.T) {
	pinSignNow(t, time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC))
	const want = "kzGwf3dV7PD9lvhW8skSZTMavvzL8fjNb5zaycRuSYRswf1Fic8Hijec6JhggW7D2HHL2BnUd+hgcyH49B1xTIlRvMpruQV0S1B1guYcDipdTbO2JICrYHcBCwpuqQZR20RYXahkjAU5a55GfW3bsCY3LgqIhXfaFQ1N6z7/yje1Gn7sBI3WIhjNy85zJFwKnqLgofH7XXjqbPceIdYTRvGFGOIC/hzbB1DJXIsj098tiW2DaQgCxq20sOJWDxcAwnKcfwRTqwfhv0u3HqdKsV9DVvfUOHfeuhg9BQgxt7fIxtg5NtKmM2BC6XzsOSbBty76TWFveHlRhzI09ivoVw=="
	block, _ := pem.Decode([]byte(testRSAKey))
	pk1, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	for name, key := range map[string]string{"pkcs1": testRSAKey, "pkcs8": pkcs8PEM(t, pk1),
		"one line with \\n": strings.ReplaceAll(strings.TrimSpace(testRSAKey), "\n", "\\n")} {
		t.Run(name, func(t *testing.T) {
			out := &Rendered{Method: "POST", Headers: map[string]string{"x-signature": "old"}, BodyBytes: []byte(`{"grantType":"client_credentials"}`)}
			auth := authOf(map[string]string{"client_id": "BRN-0001-CONTOH", "private_key": key})
			if err := signRequest(snapSpec(), out, "/openapi/v1.0/access-token/b2b", auth, nil); err != nil {
				t.Fatal(err)
			}
			if out.Headers["X-TIMESTAMP"] != "2026-11-27T17:00:00+07:00" || out.Headers["X-CLIENT-KEY"] != "BRN-0001-CONTOH" {
				t.Fatalf("headers %v", out.Headers)
			}
			if _, old := out.Headers["x-signature"]; old || out.Headers["X-SIGNATURE"] != want {
				t.Fatalf("signature %v", out.Headers)
			}
		})
	}
}

// DANA-style transaction signature: METHOD:path:hex(sha256(body)):timestamp in one line.
func TestSignRSADigestHexVector(t *testing.T) {
	pinSignNow(t, time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC))
	s := parseSign(map[string]any{"alg": "rsa-sha256", "key": "private_key", "encoding": "base64", "header": "X-SIGNATURE", "timestamp_offset": "+07:00",
		"lines": []any{"{request.method}:{request.target}:{request.digest_hex}:{request.timestamp}"}})
	out := &Rendered{Method: "POST", Headers: map[string]string{}, BodyBytes: []byte(`{}`)}
	if err := signRequest(s, out, "/v1.0/debit/payment-host-to-host.htm", authOf(map[string]string{"private_key": testRSAKey}), nil); err != nil {
		t.Fatal(err)
	}
	if out.Headers["X-SIGNATURE"] != "TC6goEsBXcFarmI5UniN+wsKDdy3zWz9hHYWBcPdONMfkm/IZcmipPquWdbKDqHLekIpRAzlo0Ppa75T/53dh5vIC+kNS0WnG6lOI7BQUGrcOrnk8HRKEl0vbHAjULvOA00WHk9LiHc2xqjkihIiduiIn+6IZmo9nu4UrpAPFpsevRvjv1XfV8LtZj/VGWq1jMt/p4GQzWJYo+cvwxfgfYqLuoITqvhH1OpUBG27iqWoAKNr//7OglC9it4V8ZA0gGBFiBfoFVT66swDdOnJyuy/j3rdAlUcSqFNhi9FMvAIsrm8moTWx3nCvu7W125HRKvl5ISsxLPQ95iBAnI4Ug==" {
		t.Fatalf("signature %s", out.Headers["X-SIGNATURE"])
	}
	// without a body the hex digest is the hash of nothing, and its line stays
	val, _ := signValues(s, &Rendered{Method: "GET"}, "/x", time.Now(), authOf(nil), nil)
	if v, _ := val("request", "digest_hex"); v != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatalf("empty digest_hex %s", v)
	}
}

// A key generated here signs, and its public key verifies the signature (hex, the default encoding).
func TestSignRSAGeneratedKeyVerifies(t *testing.T) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	s := parseSign(map[string]any{"alg": "rsa-sha256", "key": "private_key", "header": "Signature", "prefix": "RSA ", "lines": []any{"{request.method} {request.target}"}})
	out := &Rendered{Method: "GET", Headers: map[string]string{}}
	if err := signRequest(s, out, "/a", authOf(map[string]string{"private_key": pkcs8PEM(t, k)}), nil); err != nil {
		t.Fatal(err)
	}
	sig, err := decodeSig(strings.TrimPrefix(out.Headers["Signature"], "RSA "), "hex")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("GET /a"))
	if err := rsa.VerifyPKCS1v15(&k.PublicKey, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatalf("verify: %v", err)
	}
}

func TestSignRSAFails(t *testing.T) {
	try := func(key string) error {
		auth := map[string]string{"client_id": "c"}
		if key != "" {
			auth["private_key"] = key
		}
		return signRequest(snapSpec(), &Rendered{Method: "POST", Headers: map[string]string{}}, "/x", authOf(auth), nil)
	}
	if err := try(""); !errors.Is(err, ErrNeedsAuth) {
		t.Fatalf("unset key: %v", err)
	}
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	enc := "-----BEGIN RSA PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,00000000000000000000000000000000\n\nAAAA\n-----END RSA PRIVATE KEY-----\n"
	for name, key := range map[string]string{"not pem": "not a key at all", "ec": pkcs8PEM(t, ec), "encrypted": enc,
		"garbage pkcs1": "-----BEGIN RSA PRIVATE KEY-----\nAAAA\n-----END RSA PRIVATE KEY-----\n"} {
		err := try(key)
		if !errors.Is(err, ErrKeyInvalid) {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), "AAAA") {
			t.Errorf("%s: key material in the error: %v", name, err)
		}
	}
	// the private key named in a header would be sent
	s := snapSpec()
	s.headers["X-Leak"] = "{auth.private_key}"
	s.never = map[string]bool{"private_key": true}
	out := &Rendered{Method: "POST", Headers: map[string]string{}}
	if err := signRequest(s, out, "/x", authOf(map[string]string{"client_id": "c", "private_key": testRSAKey}), nil); !errors.Is(err, ErrKeySent) || out.Headers["X-Leak"] != "" {
		t.Fatalf("key in a header: %v %v", err, out.Headers)
	}
	// a bad offset
	s = snapSpec()
	s.tsOffset = "+7"
	if err := signRequest(s, &Rendered{Method: "POST", Headers: map[string]string{}}, "/x", authOf(map[string]string{"client_id": "c", "private_key": testRSAKey}), nil); err == nil {
		t.Fatal("offset +7 accepted")
	}
}
