package auth

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth/passkeytest"
	"github.com/rangka-os/rangka-os/kernel/internal/locale"
)

// Contract 0127 x 0125 §3: the passkey notices are written in each reader's language and time zone.
func TestPasskeyNoticesInTheReadersLanguage(t *testing.T) {
	ctx, s, _, ids := pkEnv(t, TwoFactorOptional)
	uid := ids["own@x.id"]
	var told []Notice
	s.Notify = func(_ context.Context, n Notice) { told = append(told, n) }
	phone, laptop := passkeytest.New(pkOrigin), passkeytest.New(pkOrigin)
	a := addPasskey(t, s, uid, "s", phone, "HP kantor")
	addPasskey(t, s, uid, "s", laptop, "Laptop")
	if err := s.RemovePasskey(ctx, &User{ID: uid, Email: "own@x.id", Org: "pt_alpha"}, a.ID, "10.0.0.1"); err != nil {
		t.Fatal(err)
	}
	jayapura, _ := time.LoadLocation("Asia/Jayapura")
	en := locale.Locale{Lang: locale.EN, Loc: jayapura}
	id := locale.Locale{Lang: locale.ID, Loc: jayapura}
	seen := map[string]bool{}
	for _, n := range told {
		if !strings.HasPrefix(n.Kind, "kernel.auth.passkey_") {
			continue
		}
		if n.Local == nil {
			t.Fatalf("%s (owners %v) has no Local: it reads Indonesian for everyone", n.Kind, n.Owners)
		}
		title, text := n.Local(en)
		itTitle, itText := n.Local(id)
		key := n.Kind
		if n.Owners {
			key += ":owners"
		}
		seen[key] = true
		switch key {
		case "kernel.auth.passkey_added":
			if title != "New passkey added" || !strings.Contains(text, `" was added to your account on`) || !strings.Contains(text, "from address 10.0.0.9") {
				t.Errorf("added, English: %q %q", title, text)
			}
			if itTitle != n.Title || !strings.Contains(itText, `" ditambahkan ke akunmu pada`) {
				t.Errorf("added, Indonesian: %q %q", itTitle, itText)
			}
		case "kernel.auth.passkey_added:owners":
			if title != "Another owner added a passkey" || !strings.Contains(text, "added a passkey on") {
				t.Errorf("added to owners, English: %q %q", title, text)
			}
		case "kernel.auth.passkey_removed":
			if title != "Passkey removed" || text != `Passkey "HP kantor" was removed from your account. If it was not you, change your password and contact the business owner.` {
				t.Errorf("removed, English: %q %q", title, text)
			}
		}
	}
	if !seen["kernel.auth.passkey_added"] || !seen["kernel.auth.passkey_removed"] {
		t.Fatalf("notices: %v", seen)
	}
}
