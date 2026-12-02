package pkg

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"slices"
	"sync"
	"sync/atomic"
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

// compiledTrusted are the keys compiled into the kernel (contract 0004 §1). No environment variable changes them.
//
// These public halves are placeholders generated for development; their private halves were discarded. The real
// public halves of key A (rk-2026-1, GitHub Actions environment of rangka-apps) and key B (rk-2026-2, offline) are
// pasted here from the custody ceremony before the first release that ships contract 0004. Tests always swap them.
var compiledTrusted = []Key{
	{ID: "rk-2026-1", Pub: mustPub("dBbrhiny4Ka7bBpC+yPn7zup6zjbUAZaTrdDVmsGLIU=")},
	{ID: "rk-2026-2", Pub: mustPub("dyFu9sk1L8abkC1pRI97urIonB2KgMJZbX92YBFssrg=")},
}

// compiledRevoked lists revoked keys, each a key id or a Fingerprint. A key is revoked when its id or its
// fingerprint is listed, or when it has the public key of a trusted key whose id is listed; so a revoked key
// re-listed under another id (system.rk packages.keys) stays revoked.
var compiledRevoked = []string{}

// keySet is the key set in force; a test swap pushes one, restore pops it.
type keySet struct {
	trusted []Key
	revoked []string
	prev    *keySet
}

var (
	keys   atomic.Pointer[keySet]
	swapMu sync.Mutex
)

func init() {
	keys.Store(&keySet{trusted: compiledTrusted, revoked: compiledRevoked})
}

// Trusted returns a copy of the trusted keys.
func Trusted() []Key { return slices.Clone(keys.Load().trusted) }

// Revoked returns a copy of the revoked key ids and fingerprints.
func Revoked() []string { return slices.Clone(keys.Load().revoked) }

// Fingerprint is "sha256:" + hex of the raw public key.
func Fingerprint(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return "sha256:" + hex.EncodeToString(sum[:])
}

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

// SetKeysForTest swaps the trusted and revoked keys; it panics unless testing.Testing(). restore undoes it, and a
// second call of the same restore does nothing.
//
// Reads are safe from any goroutine (the set is an atomic pointer). Swaps nest: restores must run in reverse order,
// as t.Cleanup runs them. Tests that swap keys must not run in parallel with each other, because the key set is
// process-wide; an interleaved restore is detected and panics rather than leaving the wrong keys in force.
func SetKeysForTest(trusted []Key, revoked []string) (restore func()) {
	if !testing.Testing() {
		panic("pkg.SetKeysForTest called outside go test")
	}
	swapMu.Lock()
	defer swapMu.Unlock()
	cur := keys.Load()
	next := &keySet{trusted: slices.Clone(trusted), revoked: slices.Clone(revoked), prev: cur}
	keys.Store(next)
	var once sync.Once
	return func() {
		once.Do(func() {
			swapMu.Lock()
			defer swapMu.Unlock()
			if keys.Load() != next {
				panic("pkg.SetKeysForTest: restored out of order (tests that swap keys must not run in parallel)")
			}
			keys.Store(cur)
		})
	}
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
// A signature counts when its key is trusted or in extra, is not revoked (by id or fingerprint), and verifies over
// prefix || msg. Signatures by unknown keys are ignored.
func VerifySigs(prefix string, msg []byte, sigs []Signature, extra []Key) (keyID string, err error) {
	if len(sigs) == 0 {
		return "", errf(CodeUnsigned, "", "paket tidak bertanda tangan")
	}
	ks := keys.Load()
	m := signed(prefix, msg)
	var bad, revoked bool
	for _, s := range sigs {
		raw, derr := base64.StdEncoding.DecodeString(s.Sig)
		for _, k := range keysFor(ks, s.KeyID, extra) {
			valid := derr == nil && ed25519.Verify(k.Pub, m, raw)
			switch {
			case ks.isRevoked(k):
				revoked = revoked || valid
			case valid:
				return s.KeyID, nil
			default:
				bad = true
			}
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

// isRevoked reports whether k is revoked by its id, its fingerprint, or the public key of a revoked trusted id.
func (ks *keySet) isRevoked(k Key) bool {
	if slices.Contains(ks.revoked, k.ID) || slices.Contains(ks.revoked, Fingerprint(k.Pub)) {
		return true
	}
	for _, t := range ks.trusted {
		if slices.Contains(ks.revoked, t.ID) && bytes.Equal(t.Pub, k.Pub) {
			return true
		}
	}
	return false
}

// keysFor returns the well-formed trusted and extra keys with this id.
func keysFor(ks *keySet, id string, extra []Key) []Key {
	var out []Key
	for _, set := range [][]Key{ks.trusted, extra} {
		for _, k := range set {
			if k.ID == id && len(k.Pub) == ed25519.PublicKeySize {
				out = append(out, k)
			}
		}
	}
	return out
}
