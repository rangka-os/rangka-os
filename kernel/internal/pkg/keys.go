package pkg

import (
	"crypto/ed25519"
	"encoding/base64"
	"slices"
	"testing"
)

// Signature domains: a package signature can never be replayed as an index signature, or the reverse.
const (
	PackagePrefix = "rangka-rkpkg-v1\x00"
	IndexPrefix   = "rangka-index-v1\x00"
)

// Key is a trusted ed25519 public key.
type Key struct {
	ID  string
	Pub ed25519.PublicKey
}

// Trusted are the keys compiled into the kernel (contract 0004 §1). No environment variable changes them.
//
// These public halves are placeholders generated for development; their private halves were discarded. The real
// public halves of key A (rk-2026-1, GitHub Actions environment of rangka-apps) and key B (rk-2026-2, offline) are
// pasted here from the custody ceremony before the first release that ships contract 0004. Tests always swap them.
var Trusted = []Key{
	{ID: "rk-2026-1", Pub: mustPub("dBbrhiny4Ka7bBpC+yPn7zup6zjbUAZaTrdDVmsGLIU=")},
	{ID: "rk-2026-2", Pub: mustPub("dyFu9sk1L8abkC1pRI97urIonB2KgMJZbX92YBFssrg=")},
}

// Revoked lists key ids that no longer verify anything, even when they are also in Trusted.
var Revoked = []string{}

func mustPub(b64 string) ed25519.PublicKey {
	b, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(b) != ed25519.PublicKeySize {
		panic("pkg: bad compiled public key " + b64)
	}
	return ed25519.PublicKey(b)
}

// Signature is one entry of rkpkg/signatures.json or of an index version's signatures.
type Signature struct {
	KeyID string `json:"key_id"`
	Sig   string `json:"sig"` // base64 std
}

// SetKeysForTest swaps Trusted and Revoked; it panics unless testing.Testing(). restore undoes it.
func SetKeysForTest(trusted []Key, revoked []string) (restore func()) {
	if !testing.Testing() {
		panic("pkg.SetKeysForTest called outside go test")
	}
	oldT, oldR := Trusted, Revoked
	Trusted, Revoked = trusted, revoked
	return func() { Trusted, Revoked = oldT, oldR }
}

// Sign signs prefix || msg.
func Sign(prefix string, msg []byte, keyID string, priv ed25519.PrivateKey) Signature {
	sig := ed25519.Sign(priv, signed(prefix, msg))
	return Signature{KeyID: keyID, Sig: base64.StdEncoding.EncodeToString(sig)}
}

func signed(prefix string, msg []byte) []byte {
	b := make([]byte, 0, len(prefix)+len(msg))
	return append(append(b, prefix...), msg...)
}

// VerifySigs returns the key that verified, or package_unsigned / package_bad_signature / package_revoked_key.
// A signature counts when its key is in Trusted or extra, is not revoked, and verifies over prefix || msg.
// Signatures by unknown keys are ignored.
func VerifySigs(prefix string, msg []byte, sigs []Signature, extra []Key) (keyID string, err error) {
	if len(sigs) == 0 {
		return "", errf(CodeUnsigned, "", "paket tidak bertanda tangan")
	}
	m := signed(prefix, msg)
	var bad, revoked bool
	for _, s := range sigs {
		known := false
		valid := false
		for _, k := range keysFor(s.KeyID, extra) {
			known = true
			raw, derr := base64.StdEncoding.DecodeString(s.Sig)
			if derr == nil && ed25519.Verify(k.Pub, m, raw) {
				valid = true
				break
			}
		}
		switch {
		case !known:
		case slices.Contains(Revoked, s.KeyID):
			revoked = revoked || valid
		case valid:
			return s.KeyID, nil
		default:
			bad = true
		}
	}
	switch {
	case revoked:
		return "", errf(CodeRevokedKey, "", "paket hanya ditandatangani kunci yang sudah dicabut")
	case bad:
		return "", errf(CodeBadSignature, "", "tanda tangan paket tidak cocok")
	}
	return "", errf(CodeUnsigned, "", "paket tidak ditandatangani kunci tepercaya")
}

// keysFor returns the well-formed trusted and extra keys with this id.
func keysFor(id string, extra []Key) []Key {
	var out []Key
	for _, set := range [][]Key{Trusted, extra} {
		for _, k := range set {
			if k.ID == id && len(k.Pub) == ed25519.PublicKeySize {
				out = append(out, k)
			}
		}
	}
	return out
}
