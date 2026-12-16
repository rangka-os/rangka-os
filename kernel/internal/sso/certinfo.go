package sso

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// CertInfo describes one provider signing certificate for the owner (contract 0153 §7): during a rotation they add the
// new one, try a sign-in, then remove the old one. Never the certificate body.
type CertInfo struct {
	Subject   string    `json:"subject"`
	Issuer    string    `json:"issuer"`
	NotBefore time.Time `json:"not_before"`
	NotAfter  time.Time `json:"not_after"`
	SHA256    string    `json:"sha256"`
	Expired   bool      `json:"expired"`
}

// CertInfos describes s.IDPCerts in order at now; a certificate that does not parse is left out.
func (s *Settings) CertInfos(now time.Time) []CertInfo {
	out := []CertInfo{}
	for _, c := range s.IDPCerts {
		pc, err := ParseCert(c)
		if err != nil {
			continue
		}
		sum := sha256.Sum256(pc.Raw)
		out = append(out, CertInfo{Subject: pc.Subject.String(), Issuer: pc.Issuer.String(), NotBefore: pc.NotBefore.UTC(),
			NotAfter: pc.NotAfter.UTC(), SHA256: hex.EncodeToString(sum[:]), Expired: now.After(pc.NotAfter) || now.Before(pc.NotBefore)})
	}
	return out
}
