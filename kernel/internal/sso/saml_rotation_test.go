package sso

import (
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/sso/ssotest"
)

// Contract 0153 §7 and §10: signing certificate rotation, NotOnOrAfter, and the certificate view.

func TestParseResponseCertificateRotation(t *testing.T) {
	s, oldIdP, o := setup(t)
	newIdP := ssotest.New(oldIdP.EntityID, now) // the provider's next signing key, same entityID
	// before the rotation only the old key is trusted
	wantInvalid(t, "new key before it is listed", nil, func() error { _, err := parse(s, newIdP.SignedAssertionResponse(o), nil); return err }())
	// during the rotation both are listed (order does not matter) and both verify
	s.IDPCerts = []string{newIdP.CertPEM, oldIdP.CertPEM}
	for name, idp := range map[string]*ssotest.IdP{"new key": newIdP, "old key": oldIdP} {
		for shape, x := range map[string]string{"signed assertion": idp.SignedAssertionResponse(o), "signed response": idp.SignedResponse(o)} {
			if id, err := parse(s, x, nil); err != nil || id.NameID != "sari@corp.example" {
				t.Fatalf("%s, %s during rotation: %v", name, shape, err)
			}
		}
	}
	// after the owner removes the old certificate, only the new key verifies
	s.IDPCerts = []string{newIdP.CertPEM}
	if _, err := parse(s, newIdP.SignedAssertionResponse(o), nil); err != nil {
		t.Fatalf("new key after rotation: %v", err)
	}
	id, err := parse(s, oldIdP.SignedAssertionResponse(o), nil)
	wantInvalid(t, "old key after rotation", id, err)
	if !strings.Contains(err.Error(), "untrusted") && !strings.Contains(err.Error(), "signature") {
		t.Fatalf("reason: %v", err)
	}
}

func TestParseResponseNotOnOrAfter(t *testing.T) {
	s, idp, o := setup(t)
	// a fresh IssueInstant does not save an assertion whose NotOnOrAfter (Conditions and SubjectConfirmationData)
	// has passed, beyond the clock skew
	o.IssueInstant = now.Add(-5 * time.Second)
	o.NotOnOrAfter = now.Add(-10 * time.Minute)
	for shape, x := range map[string]string{"signed assertion": idp.SignedAssertionResponse(o), "signed response": idp.SignedResponse(o)} {
		id, err := parse(s, x, nil)
		wantInvalid(t, "expired NotOnOrAfter, "+shape, id, err)
		if !strings.Contains(err.Error(), "expired") {
			t.Fatalf("%s reason: %v", shape, err)
		}
	}
	// within the skew it is still accepted
	o.NotOnOrAfter = now.Add(-30 * time.Second)
	if _, err := parse(s, idp.SignedAssertionResponse(o), nil); err != nil {
		t.Fatalf("NotOnOrAfter inside the clock skew: %v", err)
	}
}

func TestCertInfos(t *testing.T) {
	s, idp, _ := setup(t)
	old := ssotest.New(idp.EntityID, now.AddDate(-2, 0, 0)) // valid for a year, two years ago
	s.IDPCerts = []string{idp.CertPEM, old.CertPEM, "rusak"}
	infos := s.CertInfos(now)
	if len(infos) != 2 || infos[0].Expired || !infos[1].Expired || infos[0].Subject != "CN=test idp" || len(infos[0].SHA256) != 64 ||
		!infos[0].NotAfter.After(now) || infos[0].SHA256 == infos[1].SHA256 {
		t.Fatalf("infos %+v", infos)
	}
}
