package connectors

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"strings"
)

// RSA-SHA256 request signatures (contract 0077 §2): SHA256withRSA (RSASSA-PKCS1-v1_5, JWT RS256) over the canonical
// lines, with the org's PEM private key. Errors name what is wrong with the key, never its content.

// readPEM accepts a PEM pasted into one line with literal \n (an environment variable).
func readPEM(text string) *pem.Block {
	text = strings.TrimSpace(text)
	if !strings.Contains(text, "\n") && strings.Contains(text, `\n`) {
		text = strings.ReplaceAll(text, `\n`, "\n")
	}
	block, _ := pem.Decode([]byte(text))
	return block
}

// parseRSAKey reads a PKCS#1 or PKCS#8 RSA private key that is not encrypted.
func parseRSAKey(text string) (*rsa.PrivateKey, error) {
	block := readPEM(text)
	if block == nil {
		return nil, fmt.Errorf("%w: the key is not PEM", ErrKeyInvalid)
	}
	if _, enc := block.Headers["Proc-Type"]; enc || block.Type == "ENCRYPTED PRIVATE KEY" {
		return nil, fmt.Errorf("%w: the key is encrypted; give it without a passphrase", ErrKeyInvalid)
	}
	switch block.Type {
	case "RSA PRIVATE KEY":
		k, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("%w: the PKCS#1 key does not parse", ErrKeyInvalid)
		}
		return k, nil
	case "PRIVATE KEY":
		k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("%w: the PKCS#8 key does not parse", ErrKeyInvalid)
		}
		rk, ok := k.(*rsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("%w: the key is not an RSA key", ErrKeyInvalid)
		}
		return rk, nil
	}
	return nil, fmt.Errorf("%w: a PEM block %q is not a private key", ErrKeyInvalid, block.Type)
}

// rsaSign is SHA256withRSA of msg.
func rsaSign(keyPEM, msg string) ([]byte, error) {
	k, err := parseRSAKey(keyPEM)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(msg))
	sig, err := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, sum[:])
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrKeyInvalid, err)
	}
	return sig, nil
}
