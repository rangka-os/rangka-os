package server

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/secrets"
)

// M1 (review probe P9): a member promoted to owner while signed in cannot use the old session to mint a token; it is
// held for enrolment, enrols, and is full again. The same for the upgrade and for a role joining two_factor_roles.
func TestStaleSessionHeldHTTP(t *testing.T) {
	e, c := twoFactorEnv(t)
	ctx := t.Context()
	id, err := auth.EnsureUser(ctx, e.s.DB, "rina@kopisenja.id", "Rina", "rahasia-panjang-1", "kopi-senja", "sales_manager", "")
	if err != nil {
		t.Fatal(err)
	}
	rina := &env{t: t, ts: e.ts, jar: newJar()}
	rina.must(200, "POST", "/auth/login", map[string]any{"email": "rina@kopisenja.id", "password": "rahasia-panjang-1"})
	rina.must(200, "GET", "/auth/me", nil)
	e.s.DB.Query(ctx, "update rk_members set role = 'owner' where user_id = $1", id)
	r := rina.do("POST", "/api/v1/tokens", map[string]any{"name": "pintu-belakang"})
	if r.Status != 401 || errCode(r) != "two_factor_required" || get(r.JSON, "error", "step") != auth.StepEnrol {
		t.Fatalf("token from a stale session: %d %s", r.Status, r.Body)
	}
	// every later request on the held cookie still names the step (re-review info), so the app keeps the dialog
	for _, path := range []string{"/api/v1/team", "/auth/me"} {
		if r := rina.do("GET", path, nil); r.Status != 401 || errCode(r) != "two_factor_required" || get(r.JSON, "error", "step") != auth.StepEnrol {
			t.Fatalf("%s on the held cookie: %d %s", path, r.Status, r.Body)
		}
	}
	// the same cookie enrols after proving the password again (re-review N1: no mail here, no enrolment code)
	if r := rina.do("POST", "/auth/two-factor/enrol", map[string]any{}); r.Status != 403 || errCode(r) != "password_required" {
		t.Fatalf("held enrolment without the password: %d %s", r.Status, r.Body)
	}
	rina.must(401, "POST", "/auth/two-factor/enrol", map[string]any{"password": "salah-sekali"})
	en := rina.must(200, "POST", "/auth/two-factor/enrol", map[string]any{"password": "rahasia-panjang-1"}).JSON
	rina.must(200, "POST", "/auth/two-factor/confirm", map[string]any{"code": totpNow(t, en["secret"].(string), c)})
	rina.must(201, "POST", "/api/v1/tokens", map[string]any{"name": "sah"})

	// the upgrade: an owner session opened while two-factor was not required
	e.s.Auth.TwoFactor = func() any { return "optional" }
	owner := &env{t: t, ts: e.ts, jar: newJar()}
	owner.must(200, "POST", "/auth/login", map[string]any{"email": "ceo@saga.co.id", "password": "rangka-demo"})
	owner.must(200, "GET", "/api/v1/team", nil)
	e.s.Auth.TwoFactor = func() any { return "owners" }
	if r := owner.do("POST", "/api/v1/tokens", map[string]any{"name": "x"}); r.Status != 401 || errCode(r) != "two_factor_required" {
		t.Fatalf("pre-upgrade owner session: %d %s", r.Status, r.Body)
	}

	// a role joining two_factor_roles
	e.s.Auth.TwoFactor = func() any { return "optional" }
	_, err = auth.EnsureUser(ctx, e.s.DB, "budi@kopisenja.id", "Budi", "rahasia-panjang-2", "kopi-senja", "sales_rep", "")
	if err != nil {
		t.Fatal(err)
	}
	budi := &env{t: t, ts: e.ts, jar: newJar()}
	budi.must(200, "POST", "/auth/login", map[string]any{"email": "budi@kopisenja.id", "password": "rahasia-panjang-2"})
	budi.must(200, "GET", "/auth/me", nil)
	e.s.Auth.TwoFactorRoles = func() []string { return []string{"sales_rep"} }
	if r := budi.do("GET", "/auth/me", nil); r.Status != 401 || errCode(r) != "two_factor_required" {
		t.Fatalf("sales_rep after two_factor_roles: %d %s", r.Status, r.Body)
	}
}

// M2 (review probe P8): 31 junk logins lock the address, and the owner on a known browser still signs in; a browser
// without rk_known is refused. A forwarding header without RANGKA_TRUSTED_PROXIES is reported.
func TestKnownBrowserAfterAddressLockHTTP(t *testing.T) {
	e := newEnv(t, false, nil)
	owner := &env{t: t, ts: e.ts, jar: newJar()}
	owner.must(200, "POST", "/auth/login", map[string]any{"email": "ceo@saga.co.id", "password": "rangka-demo"})
	if owner.cookieNamed(auth.KnownCookieName) == nil {
		t.Fatal("no rk_known")
	}
	owner.must(204, "POST", "/auth/logout", nil)
	for i := 0; i < 31; i++ {
		(&env{t: t, ts: e.ts, jar: newJar()}).do("POST", "/auth/login", map[string]any{"email": fmt.Sprintf("acak%d@contoh.test", i), "password": "x"})
	}
	if r := (&env{t: t, ts: e.ts, jar: newJar()}).do("POST", "/auth/login", map[string]any{"email": "ceo@saga.co.id", "password": "rangka-demo"}); r.Status != 429 {
		t.Fatalf("a new browser behind a locked address: %d", r.Status)
	}
	owner.must(200, "POST", "/auth/login", map[string]any{"email": "ceo@saga.co.id", "password": "rangka-demo"})

	if get(owner.must(200, "GET", "/api/v1/system/status", nil).JSON, "capabilities", "auth", "untrusted_forwarding") != false {
		t.Fatal("untrusted_forwarding before any forwarded request")
	}
	owner.hdr = http.Header{"X-Forwarded-For": {"198.51.100.7"}}
	if get(owner.must(200, "GET", "/api/v1/system/status", nil).JSON, "capabilities", "auth", "untrusted_forwarding") != true {
		t.Fatal("a forwarded request without RANGKA_TRUSTED_PROXIES is not reported")
	}
}

// L1 (review probe P7): an owner cannot unlock an account that belongs to an organisation they do not own.
func TestUnlockElsewhereRefusedHTTP(t *testing.T) {
	e := newEnv(t, false, nil)
	ctx := t.Context()
	if err := auth.EnsureOrg(ctx, e.s.DB, "toko-lain", "Toko Lain"); err != nil {
		t.Fatal(err)
	}
	id, _ := auth.EnsureUser(ctx, e.s.DB, "dua@contoh.test", "Dua", "rahasia-panjang-3", "toko-lain", "owner", "")
	auth.EnsureUser(ctx, e.s.DB, "dua@contoh.test", "Dua", "x", "kopi-senja", "sales_rep", "")
	e.login()
	if r := e.do("DELETE", fmt.Sprintf("/api/v1/members/%d/lock", id), nil); r.Status != 403 || errCode(r) != "unlock_elsewhere" {
		t.Fatalf("unlock elsewhere: %d %s", r.Status, r.Body)
	}
}

// M3 (review probe P6): an enrolment from the pending state needs the enrolment code after a reset, or a mailed code
// when the kernel mails; every enrolment tells the person and the other owners.
func TestEnrolmentProofAndNoticesHTTP(t *testing.T) {
	e, c := twoFactorEnv(t)
	ctx := t.Context()
	second, _ := auth.EnsureUser(ctx, e.s.DB, "owner2@kopisenja.id", "Owner Dua", "rahasia-panjang-4", "kopi-senja", "owner", "")
	var mails []string
	e.s.Auth.MailCode = func(_ context.Context, to, subject, body string) error {
		mails = append(mails, to+"|"+body)
		return nil
	}
	e.s.Auth.CanMail = func() bool { return true }

	// the owner's first enrolment: a code mailed first
	owner := &env{t: t, ts: e.ts, jar: newJar()}
	owner.must(200, "POST", "/auth/login", map[string]any{"email": "ceo@saga.co.id", "password": "rangka-demo"})
	r := owner.must(202, "POST", "/auth/two-factor/enrol", map[string]any{})
	if r.JSON["step"] != "email_code" || r.JSON["to"] != "c***@saga.co.id" || len(mails) != 1 {
		t.Fatalf("mailed: %s %v", r.Body, mails)
	}
	owner.must(422, "POST", "/auth/two-factor/enrol", map[string]any{"email_code": "000000"})
	code := regexp.MustCompile(`\b\d{6}\b`).FindString(mails[0])
	en := owner.must(200, "POST", "/auth/two-factor/enrol", map[string]any{"email_code": code}).JSON
	owner.must(200, "POST", "/auth/two-factor/confirm", map[string]any{"code": totpNow(t, en["secret"].(string), c)})
	// the person and the other owner are told, with the address
	res, _ := e.s.DB.Query(ctx, `select n.user_id, n.text from rk_notices n where n.kind = 'kernel.auth.two_factor_enabled' order by n.user_id`)
	toMe, toOther := false, false
	for _, row := range res.Rows {
		txt := row[1].(string)
		if row[0].(int64) == second && strings.Contains(txt, "127.0.0.1") {
			toOther = true
		} else if strings.Contains(txt, "127.0.0.1") && strings.Contains(txt, "akunmu") {
			toMe = true
		}
	}
	if !toMe || !toOther {
		t.Fatalf("notices %v", res.Rows)
	}

	// the second owner is reset by the first: the next enrolment needs the code the owner hands over (mail or not)
	o2 := &env{t: t, ts: e.ts, jar: newJar()}
	o2.must(200, "POST", "/auth/login", map[string]any{"email": "owner2@kopisenja.id", "password": "rahasia-panjang-4"})
	c.add(2 * time.Minute)
	o2.must(202, "POST", "/auth/two-factor/enrol", map[string]any{})
	en2 := o2.must(200, "POST", "/auth/two-factor/enrol", map[string]any{"email_code": regexp.MustCompile(`\b\d{6}\b`).FindString(mails[len(mails)-1])}).JSON
	o2.must(200, "POST", "/auth/two-factor/confirm", map[string]any{"code": totpNow(t, en2["secret"].(string), c)})
	c.add(time.Minute)
	reset := owner.must(200, "DELETE", fmt.Sprintf("/api/v1/members/%d/two-factor", second), nil).JSON
	enrolCode, _ := reset["enrol_code"].(string)
	o2 = &env{t: t, ts: e.ts, jar: newJar()}
	if r := o2.must(200, "POST", "/auth/login", map[string]any{"email": "owner2@kopisenja.id", "password": "rahasia-panjang-4"}); r.JSON["step"] != auth.StepEnrol {
		t.Fatalf("after reset: %s", r.Body)
	}
	before := len(mails)
	if r := o2.do("POST", "/auth/two-factor/enrol", map[string]any{}); r.Status != 403 || errCode(r) != "enrol_code_required" {
		t.Fatalf("no enrolment code: %d %s", r.Status, r.Body)
	}
	o2.must(422, "POST", "/auth/two-factor/enrol", map[string]any{"enrol_code": "aaaa-bbbb-cccc"})
	en3 := o2.must(200, "POST", "/auth/two-factor/enrol", map[string]any{"enrol_code": enrolCode}).JSON
	if len(mails) != before {
		t.Fatal("a mail was sent although an enrolment code was due")
	}
	o2.must(200, "POST", "/auth/two-factor/confirm", map[string]any{"code": totpNow(t, en3["secret"].(string), c)})

	// N6: from a full session too, another KEK answers the fixed message only: no key ids, no underlying error
	o2b := &env{t: t, ts: e.ts, jar: newJar()}
	o2b.must(200, "POST", "/auth/login", map[string]any{"email": "owner2@kopisenja.id", "password": "rahasia-panjang-4"})
	c.add(time.Minute)
	o2b.must(200, "POST", "/auth/two-factor/verify", map[string]any{"code": totpNow(t, en3["secret"].(string), c)})
	other, _ := secrets.NewKEKText()
	k2, _ := secrets.ParseKEK(other)
	e.s.Auth.Sealer = &secrets.Service{DB: e.s.DB, KEK: k2}
	c.add(time.Minute)
	r = o2b.do("POST", "/api/v1/me/two-factor/recovery-codes", map[string]any{"code": totpNow(t, en3["secret"].(string), c)})
	if r.Status != 503 || errCode(r) != "two_factor_key_missing" || get(r.JSON, "error", "message") != auth.ErrSecretKeyMissing.Error() {
		t.Fatalf("full session, another KEK: %d %s", r.Status, r.Body)
	}
	// L3: a sealed secret this kernel cannot open answers 503 two_factor_key_missing, not 500
	e.s.Auth.Sealer = nil
	o2.must(204, "POST", "/auth/logout", nil)
	o2.must(200, "POST", "/auth/login", map[string]any{"email": "owner2@kopisenja.id", "password": "rahasia-panjang-4"})
	c.add(time.Minute)
	if r := o2.do("POST", "/auth/two-factor/verify", map[string]any{"code": totpNow(t, en3["secret"].(string), c)}); r.Status != 503 || errCode(r) != "two_factor_key_missing" {
		t.Fatalf("no key: %d %s", r.Status, r.Body)
	}
}

// L2 (review): the breached-password list must be a file inside the site directory.
func TestBreachListInsideSite(t *testing.T) {
	site, out := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(site, "pwned.txt"), []byte("x\n"), 0o600)
	os.WriteFile(filepath.Join(out, "secret.txt"), []byte("x\n"), 0o600)
	os.Symlink(filepath.Join(out, "secret.txt"), filepath.Join(site, "link.txt"))
	os.MkdirAll(filepath.Join(site, "data"), 0o755)
	os.WriteFile(filepath.Join(site, "data", "list.txt"), []byte("x\n"), 0o600)
	if p, err := siteFile(site, "pwned.txt"); err != nil || filepath.Base(p) != "pwned.txt" {
		t.Fatalf("inside: %q %v", p, err)
	}
	if _, err := siteFile(site, "data/../data/list.txt"); err != nil {
		t.Fatalf("nested: %v", err)
	}
	for _, bad := range []string{filepath.Join(out, "secret.txt"), "../" + filepath.Base(out) + "/secret.txt", "link.txt", "/etc/passwd", "nope.txt"} {
		if p, err := siteFile(site, bad); err == nil {
			t.Errorf("%q accepted as %q", bad, p)
		}
	}
}
