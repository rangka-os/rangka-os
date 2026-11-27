package connectors

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// The JWT bearer assertion of grant jwt_bearer (RFC 7523, contract 0084 §2): an RS256 JWT signed with a
// service-account private key, posted to token_url as assertion. The key never leaves the kernel.

// reservedClaims are the claims the kernel sets; assertion.claims may not override them.
var reservedClaims = map[string]bool{"iss": true, "sub": true, "aud": true, "iat": true, "exp": true, "jti": true}

// serviceAccountKey is the part of a JSON key file the assertion reads (Google: the file as downloaded).
type serviceAccountKey struct {
	PrivateKey   string `json:"private_key"`
	ClientEmail  string `json:"client_email"`
	PrivateKeyID string `json:"private_key_id"`
}

// assertion builds and signs the JWT. fill renders a template, need reads an auth field that must be set.
func (rt *Runtime) assertion(ctx context.Context, org, connector string, c map[string]any, tokenURL string,
	fill func(tpl string, secretOK bool) (string, error), need func(string) (string, error)) (string, error) {
	as := meta.AsMap(meta.AsMap(c["auth"])["assertion"])
	keyField := strings.TrimPrefix(meta.Str(as, "key"), "auth.")
	if keyField == "" {
		return "", errors.New("grant jwt_bearer needs auth.assertion.key")
	}
	if !secretFields(c)[keyField] {
		return "", fmt.Errorf("auth.assertion.key %s is not a secret field", keyField)
	}
	keyText, err := need(keyField)
	if err != nil {
		return "", err
	}
	var file serviceAccountKey
	if strings.HasPrefix(strings.TrimSpace(keyText), "{") {
		if json.Unmarshal([]byte(keyText), &file) != nil || file.PrivateKey == "" {
			return "", fmt.Errorf("connector_key_invalid: %s is JSON without private_key", keyField)
		}
		keyText = file.PrivateKey
	}
	key, err := parseRSAKey(keyText) // the PEM reader of contract 0077 §2; its errors never carry the key
	if err != nil {
		return "", fmt.Errorf("connector_key_invalid: %s: %s", keyField, strings.TrimPrefix(err.Error(), ErrKeyInvalid.Error()+": "))
	}
	text := func(k string) (string, error) {
		tpl := meta.Str(as, k)
		if tpl == "" {
			return "", nil
		}
		return fill(tpl, false)
	}
	header := map[string]any{"alg": "RS256", "typ": "JWT"}
	if kf := strings.TrimPrefix(meta.Str(as, "key_id"), "auth."); kf != "" {
		if secretFields(c)[kf] {
			// the kid goes out in the JWT header: never a secret, never the key itself (contract 0084 §2)
			return "", fmt.Errorf("%w: auth.assertion.key_id %s is a secret field", ErrKeySent, kf)
		}
		if v, ok, err := rt.authValue(ctx, org, connector, kf); err != nil {
			return "", storeErr(err)
		} else if ok && v != "" {
			header["kid"] = v
		}
	} else if file.PrivateKeyID != "" {
		header["kid"] = file.PrivateKeyID
	}
	now := rt.now()
	ttl := int64(3600)
	switch n := as["ttl"].(type) {
	case int64:
		ttl = n
	case float64:
		ttl = int64(n)
	case int:
		ttl = int64(n)
	}
	if ttl < 1 || ttl > 3600 {
		return "", fmt.Errorf("auth.assertion.ttl %d is not 1..3600", ttl)
	}
	claims := map[string]any{}
	for _, k := range sortedKeys(meta.AsMap(as["claims"])) {
		if reservedClaims[k] {
			return "", fmt.Errorf("auth.assertion.claims may not set %s", k)
		}
		v := meta.AsMap(as["claims"])[k]
		if s, ok := v.(string); ok {
			if v, err = fill(s, false); err != nil {
				return "", err
			}
		}
		claims[k] = v
	}
	iss, err := text("iss")
	if err != nil {
		return "", err
	}
	if iss == "" {
		iss = file.ClientEmail
	}
	if iss == "" {
		return "", errors.New("the assertion has no iss: set auth.assertion.iss or use a JSON key file")
	}
	claims["iss"] = iss
	if sub, err := text("sub"); err != nil {
		return "", err
	} else if sub != "" {
		claims["sub"] = sub
	}
	aud, err := text("aud")
	if err != nil {
		return "", err
	}
	if aud == "" {
		aud = tokenURL
	}
	claims["aud"] = aud
	claims["iat"] = now.Unix()
	claims["exp"] = now.Add(time.Duration(ttl) * time.Second).Unix()
	claims["jti"] = uuid4()
	return signJWT(key, header, claims)
}

// signJWT encodes a compact JWS: base64url(header).base64url(claims).base64url(RS256 signature).
func signJWT(key *rsa.PrivateKey, header, claims map[string]any) (string, error) {
	h, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	cl, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	input := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(cl)
	sum := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}
