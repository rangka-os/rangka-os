// Package passkeytest is a software WebAuthn authenticator for tests (contract 0127): it answers the kernel's
// creation and request options the way a browser and a platform authenticator would, with "none" attestation and an
// ES256 key, so the kernel's checks (challenge, origin, relying party id, user presence and verification, signature,
// sign counter) can be driven from Go without a browser. Tests only.
package passkeytest

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"

	"github.com/go-webauthn/webauthn/protocol/webauthncbor"
)

// Credential is one passkey the authenticator holds.
type Credential struct {
	ID      []byte
	RPID    string
	Handle  []byte
	Key     *ecdsa.PrivateKey
	Counter uint32
}

// Authenticator answers ceremonies as a browser at Origin with one authenticator. Its fields shape the next answers:
// UV (user verified), NoCounter (the counter stays 0, as synced passkeys do), Synced (backup eligible and backed up).
type Authenticator struct {
	Origin    string
	UV        bool
	NoCounter bool
	Synced    bool
	Creds     []*Credential
}

// New is an authenticator at origin that verifies its user and counts its signatures.
func New(origin string) *Authenticator { return &Authenticator{Origin: origin, UV: true} }

var b64 = base64.RawURLEncoding

// publicKey reads the {publicKey: …} of a kernel answer ({challenge_id, options: {publicKey}}) or of options alone.
func publicKey(options []byte) (map[string]any, error) {
	var m map[string]any
	if err := json.Unmarshal(options, &m); err != nil {
		return nil, err
	}
	if o, ok := m["options"].(map[string]any); ok {
		m = o
	}
	pk, ok := m["publicKey"].(map[string]any)
	if !ok {
		return nil, errors.New("no publicKey in the options")
	}
	return pk, nil
}

func decode(v any) []byte {
	s, _ := v.(string)
	b, err := b64.DecodeString(s)
	if err != nil {
		b, _ = base64.URLEncoding.DecodeString(s)
	}
	return b
}

func (a *Authenticator) flags(at bool) byte {
	f := byte(0x01) // UP
	if a.UV {
		f |= 0x04
	}
	if a.Synced {
		f |= 0x08 | 0x10
	}
	if at {
		f |= 0x40
	}
	return f
}

func clientData(typ, challenge, origin string) []byte {
	b, _ := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": origin, "crossOrigin": false})
	return b
}

func coseKey(k *ecdsa.PublicKey) ([]byte, error) {
	x, y := make([]byte, 32), make([]byte, 32)
	k.X.FillBytes(x)
	k.Y.FillBytes(y)
	return webauthncbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: x, -3: y})
}

// Create answers navigator.credentials.create: a new ES256 credential, "none" attestation. It refuses (as an
// authenticator does) when it already holds a credential the options exclude.
func (a *Authenticator) Create(options []byte) ([]byte, error) {
	pk, err := publicKey(options)
	if err != nil {
		return nil, err
	}
	rp, _ := pk["rp"].(map[string]any)
	rpID, _ := rp["id"].(string)
	user, _ := pk["user"].(map[string]any)
	handle := decode(user["id"])
	if ex, ok := pk["excludeCredentials"].([]any); ok {
		for _, e := range ex {
			id := decode(e.(map[string]any)["id"])
			for _, c := range a.Creds {
				if bytes.Equal(c.ID, id) {
					return nil, errors.New("InvalidStateError: the authenticator already holds this credential")
				}
			}
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	id := make([]byte, 16)
	rand.Read(id)
	c := &Credential{ID: id, RPID: rpID, Handle: handle, Key: key}
	cose, err := coseKey(&key.PublicKey)
	if err != nil {
		return nil, err
	}
	rpHash := sha256.Sum256([]byte(rpID))
	var ad bytes.Buffer
	ad.Write(rpHash[:])
	ad.WriteByte(a.flags(true))
	binary.Write(&ad, binary.BigEndian, uint32(0))
	ad.Write(make([]byte, 16)) // AAGUID: none
	binary.Write(&ad, binary.BigEndian, uint16(len(id)))
	ad.Write(id)
	ad.Write(cose)
	att, err := webauthncbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": ad.Bytes()})
	if err != nil {
		return nil, err
	}
	challenge, _ := pk["challenge"].(string)
	a.Creds = append(a.Creds, c)
	return json.Marshal(map[string]any{
		"id": b64.EncodeToString(id), "rawId": b64.EncodeToString(id), "type": "public-key", "authenticatorAttachment": "platform",
		"clientExtensionResults": map[string]any{},
		"response": map[string]any{
			"clientDataJSON":    b64.EncodeToString(clientData("webauthn.create", challenge, a.Origin)),
			"attestationObject": b64.EncodeToString(att),
			"transports":        []string{"internal"},
		},
	})
}

// Get answers navigator.credentials.get with the first credential for the options' relying party (and among
// allowCredentials when they are listed).
func (a *Authenticator) Get(options []byte) ([]byte, error) {
	pk, err := publicKey(options)
	if err != nil {
		return nil, err
	}
	rpID, _ := pk["rpId"].(string)
	var allow [][]byte
	if al, ok := pk["allowCredentials"].([]any); ok {
		for _, e := range al {
			allow = append(allow, decode(e.(map[string]any)["id"]))
		}
	}
	for _, c := range a.Creds {
		if c.RPID != rpID {
			continue
		}
		if len(allow) > 0 && !contains(allow, c.ID) {
			continue
		}
		challenge, _ := pk["challenge"].(string)
		return a.Assert(c, challenge, a.Origin)
	}
	return nil, errors.New("NotAllowedError: no credential for " + rpID)
}

func contains(list [][]byte, id []byte) bool {
	for _, x := range list {
		if bytes.Equal(x, id) {
			return true
		}
	}
	return false
}

// Assert signs an assertion of c for challenge as seen from origin (tests use another origin to check the kernel
// refuses it). The counter moves first unless NoCounter.
func (a *Authenticator) Assert(c *Credential, challenge, origin string) ([]byte, error) {
	if !a.NoCounter {
		c.Counter++
	}
	rpHash := sha256.Sum256([]byte(c.RPID))
	var ad bytes.Buffer
	ad.Write(rpHash[:])
	ad.WriteByte(a.flags(false))
	binary.Write(&ad, binary.BigEndian, c.Counter)
	cd := clientData("webauthn.get", challenge, origin)
	h := sha256.Sum256(cd)
	digest := sha256.Sum256(append(ad.Bytes(), h[:]...)) // ES256: ECDSA over SHA-256 of authenticatorData || hash(clientDataJSON)
	sig, err := ecdsa.SignASN1(rand.Reader, c.Key, digest[:])
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{
		"id": b64.EncodeToString(c.ID), "rawId": b64.EncodeToString(c.ID), "type": "public-key", "authenticatorAttachment": "platform",
		"clientExtensionResults": map[string]any{},
		"response": map[string]any{
			"clientDataJSON":    b64.EncodeToString(cd),
			"authenticatorData": b64.EncodeToString(ad.Bytes()),
			"signature":         b64.EncodeToString(sig),
			"userHandle":        b64.EncodeToString(c.Handle),
		},
	})
}

// Challenge is the challenge of options (a kernel answer or options alone).
func Challenge(options []byte) string {
	pk, err := publicKey(options)
	if err != nil {
		return ""
	}
	s, _ := pk["challenge"].(string)
	return s
}

// Copy is a second authenticator holding the same keys (a cloned authenticator: its counter moves on its own).
func (a *Authenticator) Copy() *Authenticator {
	out := &Authenticator{Origin: a.Origin, UV: a.UV, NoCounter: a.NoCounter, Synced: a.Synced}
	for _, c := range a.Creds {
		cc := *c
		out.Creds = append(out.Creds, &cc)
	}
	return out
}

// Forged is an assertion of c signed by another key: the kernel must refuse its signature.
func (a *Authenticator) Forged(c *Credential, challenge string) ([]byte, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	fake := *c
	fake.Key = k
	return a.Assert(&fake, challenge, a.Origin)
}
