package push

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
)

// Web Push message encryption (RFC 8291) with the aes128gcm content coding (RFC 8188): one record, no padding.
const (
	recordSize   = 4096
	headerLen    = 16 + 4 + 1 + 65 // salt, record size, key id length, the server's public key
	tagLen       = 16
	MaxEncrypted = 4096 // what every push service must accept (RFC 8030 §7.2)
	// MaxPlaintext is the largest payload that fits MaxEncrypted: 4096 − 86 header − 1 delimiter − 16 tag.
	MaxPlaintext = MaxEncrypted - headerLen - 1 - tagLen
)

// ErrTooLarge is a payload over MaxPlaintext.
var ErrTooLarge = errors.New("push: payload over 3993 bytes")

// Encrypt encrypts plaintext for a subscription's keys (uaPublic: the browser's 65-byte P-256 point, auth: its
// 16-byte secret) with a fresh server key and salt.
func Encrypt(plaintext, uaPublic, auth []byte) ([]byte, error) {
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return encrypt(plaintext, uaPublic, auth, key, salt)
}

// encrypt is RFC 8291 §3.4 with a given server key and salt (the test vectors of RFC 8291 §5 fix both).
func encrypt(plaintext, uaPublic, auth []byte, as *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(plaintext) > MaxPlaintext {
		return nil, ErrTooLarge
	}
	if len(auth) != 16 || len(salt) != 16 {
		return nil, errors.New("push: auth secret and salt must be 16 bytes")
	}
	ua, err := ecdh.P256().NewPublicKey(uaPublic)
	if err != nil {
		return nil, fmt.Errorf("push: the subscription's p256dh key: %v", err)
	}
	shared, err := as.ECDH(ua)
	if err != nil {
		return nil, err
	}
	asPublic := as.PublicKey().Bytes()
	// IKM = HKDF(auth, ecdh_secret, "WebPush: info" || 0x00 || ua_public || as_public, 32)
	info := "WebPush: info\x00" + string(uaPublic) + string(asPublic)
	ikm, err := hkdf.Key(sha256.New, shared, auth, info, 32)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, headerLen+len(plaintext)+1+tagLen)
	out = append(out, salt...)
	out = binary.BigEndian.AppendUint32(out, recordSize)
	out = append(out, byte(len(asPublic)))
	out = append(out, asPublic...)
	record := append(append(make([]byte, 0, len(plaintext)+1), plaintext...), 0x02) // the last record's delimiter
	return gcm.Seal(out, nonce, record, nil), nil
}

// decodeKey reads base64url with or without padding, and the standard alphabet some clients send.
func decodeKey(s string) ([]byte, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "=")
	s = strings.NewReplacer("+", "-", "/", "_").Replace(s)
	return base64.RawURLEncoding.DecodeString(s)
}

// ParseKeys checks a Web Push subscription's keys: p256dh a point on P-256 (65 bytes, uncompressed), auth 16 bytes.
func ParseKeys(p256dh, auth string) (pub, secret []byte, err error) {
	pub, err = decodeKey(p256dh)
	if err != nil || len(pub) != 65 || pub[0] != 4 {
		return nil, nil, errors.New("keys.p256dh must be an uncompressed P-256 public key (base64url, 65 bytes)")
	}
	if _, err := ecdh.P256().NewPublicKey(pub); err != nil {
		return nil, nil, errors.New("keys.p256dh is not a point on P-256")
	}
	secret, err = decodeKey(auth)
	if err != nil || len(secret) != 16 {
		return nil, nil, errors.New("keys.auth must be 16 bytes (base64url)")
	}
	return pub, secret, nil
}

// ParseAuth decodes a subscription's keys.auth (base64url, 16 bytes), as the check route receives it.
func ParseAuth(auth string) ([]byte, error) {
	secret, err := decodeKey(auth)
	if err != nil || len(secret) != 16 {
		return nil, errors.New("keys.auth must be 16 bytes (base64url)")
	}
	return secret, nil
}
