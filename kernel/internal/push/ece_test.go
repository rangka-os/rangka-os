package push

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"testing"
)

func b64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// RFC 8291 §5 / Appendix A: the worked example, with the server key and salt it fixes.
func TestEncryptRFC8291Vector(t *testing.T) {
	plaintext := []byte("When I grow up, I want to be a watermelon")
	asPriv := b64(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw")
	asPub := b64(t, "BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8")
	uaPub := b64(t, "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4")
	salt := b64(t, "DGv6ra1nlYgDCS1FRnbzlw")
	auth := b64(t, "BTBZMqHH6r4Tts7J_aSIgg")
	// Appendix A: the 86-byte header and the ciphertext, each base64url on its own
	wantHeader := "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8"
	wantCipher := "8pfeW0KbunFT06SuDKoJH9Ql87S1QUrdirN6GcG7sFz1y1sqLgVi1VhjVkHsUoEsbI_0LpXMuGvnzQ"

	as, err := ecdh.P256().NewPrivateKey(asPriv)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(as.PublicKey().Bytes(), asPub) {
		t.Fatal("the vector's server public key does not match its private key")
	}
	got, err := encrypt(plaintext, uaPub, auth, as, salt)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 86+len(b64(t, wantCipher)) {
		t.Fatalf("length %d", len(got))
	}
	if s := base64.RawURLEncoding.EncodeToString(got[:86]); s != wantHeader {
		t.Fatalf("header\n got %s\nwant %s", s, wantHeader)
	}
	if s := base64.RawURLEncoding.EncodeToString(got[86:]); s != wantCipher {
		t.Fatalf("ciphertext\n got %s\nwant %s", s, wantCipher)
	}
	// and the user agent's side of the vector decrypts it
	ua, err := ecdh.P256().NewPrivateKey(b64(t, "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"))
	if err != nil || !bytes.Equal(ua.PublicKey().Bytes(), uaPub) {
		t.Fatalf("ua key: %v", err)
	}
	if pt := decrypt(t, got, ua, auth); !bytes.Equal(pt, plaintext) {
		t.Fatalf("decrypted %q", pt)
	}
}

// decrypt is the user agent's side (RFC 8291 §3.4 in reverse), to check Encrypt's fresh keys round-trip.
func decrypt(t *testing.T, msg []byte, ua *ecdh.PrivateKey, auth []byte) []byte {
	t.Helper()
	salt, rs, idlen := msg[:16], binary.BigEndian.Uint32(msg[16:20]), int(msg[20])
	if rs != 4096 || idlen != 65 {
		t.Fatalf("header: rs %d idlen %d", rs, idlen)
	}
	asPub := msg[21 : 21+idlen]
	as, err := ecdh.P256().NewPublicKey(asPub)
	if err != nil {
		t.Fatal(err)
	}
	shared, _ := ua.ECDH(as)
	ikm, _ := hkdf.Key(sha256.New, shared, auth, "WebPush: info\x00"+string(ua.PublicKey().Bytes())+string(asPub), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	blk, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(blk)
	pt, err := gcm.Open(nil, nonce, msg[21+idlen:], nil)
	if err != nil {
		t.Fatal(err)
	}
	if pt[len(pt)-1] != 2 {
		t.Fatalf("delimiter %x", pt[len(pt)-1])
	}
	return pt[:len(pt)-1]
}

func TestEncryptRoundTripAndLimit(t *testing.T) {
	ua, _ := ecdh.P256().GenerateKey(nil)
	auth := bytes.Repeat([]byte{7}, 16)
	msg := []byte(`{"title":"Stok minus"}`)
	a, err := Encrypt(msg, ua.PublicKey().Bytes(), auth)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Encrypt(msg, ua.PublicKey().Bytes(), auth)
	if bytes.Equal(a, b) {
		t.Fatal("two messages share a key and salt")
	}
	if got := decrypt(t, a, ua, auth); !bytes.Equal(got, msg) {
		t.Fatalf("round trip: %q", got)
	}
	full := bytes.Repeat([]byte("x"), MaxPlaintext)
	enc, err := Encrypt(full, ua.PublicKey().Bytes(), auth)
	if err != nil || len(enc) != MaxEncrypted {
		t.Fatalf("a full payload: %d bytes, %v", len(enc), err)
	}
	if _, err := Encrypt(append(full, 'x'), ua.PublicKey().Bytes(), auth); err != ErrTooLarge {
		t.Fatalf("over the limit: %v", err)
	}
	if _, err := Encrypt(msg, []byte{4, 1, 2}, auth); err == nil {
		t.Fatal("a bad p256dh key encrypted")
	}
}

func TestParseKeys(t *testing.T) {
	ua, _ := ecdh.P256().GenerateKey(nil)
	pub := ua.PublicKey().Bytes()
	auth := bytes.Repeat([]byte{1}, 16)
	// base64url without padding (browsers), with padding, and the standard alphabet
	for _, enc := range []*base64.Encoding{base64.RawURLEncoding, base64.URLEncoding, base64.StdEncoding} {
		p, a, err := ParseKeys(enc.EncodeToString(pub), enc.EncodeToString(auth))
		if err != nil || !bytes.Equal(p, pub) || !bytes.Equal(a, auth) {
			t.Fatalf("%v: %v", enc, err)
		}
	}
	bad := append([]byte{}, pub...)
	bad[64] ^= 1 // off the curve
	for name, k := range map[string][2]string{
		"short key":    {base64.RawURLEncoding.EncodeToString(pub[:33]), base64.RawURLEncoding.EncodeToString(auth)},
		"off curve":    {base64.RawURLEncoding.EncodeToString(bad), base64.RawURLEncoding.EncodeToString(auth)},
		"short auth":   {base64.RawURLEncoding.EncodeToString(pub), base64.RawURLEncoding.EncodeToString(auth[:8])},
		"not base64":   {"!!!", "???"},
		"empty fields": {"", ""},
	} {
		if _, _, err := ParseKeys(k[0], k[1]); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
