package push

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

// vapidTTL is how long a VAPID JWT is valid (RFC 8292 §2: at most 24 hours).
const vapidTTL = 12 * time.Hour

// vapid is the application server's identity (RFC 8292). Its fields are unexported and it prints without the key.
type vapid struct {
	public  string // base64url, as sent in k=
	key     *ecdsa.PrivateKey
	subject string
}

func (v *vapid) String() string { return "push.vapid{" + v.public + "}" }

// GoString prints without the key.
func (v *vapid) GoString() string { return v.String() }

// Format prints without the key for every verb.
func (v *vapid) Format(f fmt.State, _ rune) { fmt.Fprint(f, v.String()) }

// newVAPID checks the key pair and the subject.
func newVAPID(public string, private Secret, subject string) (*vapid, error) {
	pub, err := decodeKey(public)
	if err != nil || len(pub) != 65 || pub[0] != 4 {
		return nil, fmt.Errorf("%s must be base64url of an uncompressed P-256 point (65 bytes)", EnvVAPIDPublic)
	}
	d, err := decodeKey(private.Reveal())
	if err != nil || len(d) != 32 {
		return nil, fmt.Errorf("%s must be base64url of a 32-byte P-256 private key", EnvVAPIDPrivate)
	}
	key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), d)
	if err != nil {
		return nil, fmt.Errorf("%s is not a P-256 private key", EnvVAPIDPrivate)
	}
	own, err := key.PublicKey.Bytes()
	if err != nil || !bytes.Equal(own, pub) {
		return nil, fmt.Errorf("%s does not belong to %s", EnvVAPIDPublic, EnvVAPIDPrivate)
	}
	switch {
	case subject == "":
		return nil, fmt.Errorf("%s is required with the VAPID keys (mailto: or https:)", EnvVAPIDSubject)
	case strings.HasPrefix(subject, "mailto:") && strings.Contains(subject, "@"):
	case strings.HasPrefix(subject, "https://"):
	default:
		return nil, fmt.Errorf("%s must be a mailto: address or an https: URL", EnvVAPIDSubject)
	}
	return &vapid{public: base64.RawURLEncoding.EncodeToString(pub), key: key, subject: subject}, nil
}

// GenerateVAPID makes a new key pair: the public key (base64url, 65 bytes) and the private key (base64url, 32 bytes).
func GenerateVAPID() (public, private string, err error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", err
	}
	pub, err := k.PublicKey.Bytes()
	if err != nil {
		return "", "", err
	}
	d, err := k.Bytes()
	if err != nil {
		return "", "", err
	}
	return base64.RawURLEncoding.EncodeToString(pub), base64.RawURLEncoding.EncodeToString(d), nil
}

// audience is the origin of a push endpoint (RFC 8292 §2: the JWT's aud).
func audience(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errors.New("push: endpoint is not an absolute URL")
	}
	// the serialized origin: lower-case host, no default port, brackets around an IPv6 literal
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if port == "443" {
		port = ""
	}
	if port != "" {
		return u.Scheme + "://" + net.JoinHostPort(host, port), nil
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return u.Scheme + "://" + host, nil
}

// authorization is the Authorization header value for a push to endpoint: vapid t=<ES256 JWT>, k=<public key>.
func (v *vapid) authorization(endpoint string, now time.Time) (string, error) {
	aud, err := audience(endpoint)
	if err != nil {
		return "", err
	}
	claims, _ := json.Marshal(map[string]any{"aud": aud, "exp": now.Add(vapidTTL).Unix(), "sub": v.subject})
	tok, err := signES256(v.key, claims)
	if err != nil {
		return "", err
	}
	return "vapid t=" + tok + ", k=" + v.public, nil
}

// signES256 is a compact JWT: header {"typ":"JWT","alg":"ES256"}, the claims, and r||s (32 bytes each, RFC 7518 §3.4).
func signES256(key *ecdsa.PrivateKey, claims []byte) (string, error) {
	enc := base64.RawURLEncoding
	input := enc.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + enc.EncodeToString(claims)
	h := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, key, h[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + enc.EncodeToString(sig), nil
}
