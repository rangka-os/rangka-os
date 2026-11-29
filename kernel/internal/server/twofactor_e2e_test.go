package server

import (
	"encoding/base32"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/secrets"
)

// testClock lets a test move the kernel's sign-in clock (TOTP steps, throttle delays) past the fixed one.
type testClock struct {
	mu sync.Mutex
	d  time.Duration
}

func (c *testClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return fixedNow().Add(c.d) }
func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	c.d += d
	c.mu.Unlock()
}

// twoFactorEnv starts Kopi Senja with auth.two_factor: owners and a KEK, so TOTP secrets are sealed.
func twoFactorEnv(t *testing.T) (*env, *testClock) {
	t.Helper()
	kek, _ := secrets.NewKEKText()
	t.Setenv("RANGKA_MASTER_KEY", kek)
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	e := newEnv(t, false, func(apps, site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		out := twoFactorLine.ReplaceAllLiteralString(string(b), "  two_factor: owners\n")
		if out == string(b) {
			t.Fatal("system.rk has no auth.two_factor line")
		}
		os.WriteFile(p, []byte(out), 0o644)
	})
	c := &testClock{}
	e.s.Auth.Now = c.now
	e.s.Auth.TwoFactor = func() any { return e.s.Engine.Reg().SystemConfig("auth.two_factor") }
	return e, c
}

func (e *env) cookieNamed(name string) *http.Cookie {
	u, _ := url.Parse(e.ts.URL)
	for _, c := range e.jar.Cookies(u) {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func totpNow(t *testing.T, secret string, c *testClock) string {
	t.Helper()
	b, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		t.Fatal(err)
	}
	return auth.TOTPCode(b, auth.TOTPStep(c.now()))
}

// End to end over HTTP (contract 0100): an owner under auth.two_factor: owners is sent to enrolment right after the
// password, enrols with the QR secret, gets recovery codes, signs out, and signs in again with a code; replays,
// wrong codes and recovery codes behave; the API reports the real state.
func TestTwoFactorEnrolAndSignInEndToEnd(t *testing.T) {
	e, c := twoFactorEnv(t)
	login := map[string]any{"email": "ceo@saga.co.id", "password": "rangka-demo"}
	if p := e.must(200, "GET", "/auth/providers", nil).JSON; p["password_min_length"] != 12.0 {
		t.Fatalf("providers: %v", p)
	}

	// 1. the password alone: enrolment, not a session
	r := e.must(200, "POST", "/auth/login", login)
	if r.JSON["step"] != auth.StepEnrol || r.JSON["user"] != nil {
		t.Fatalf("login: %s", r.Body)
	}
	e.must(401, "GET", "/api/v1/meta", nil)
	e.must(401, "GET", "/auth/me", nil)
	e.must(401, "POST", "/auth/two-factor/verify", map[string]any{"code": "123456"}) // an enrol session has no code to verify

	// 2. enrol: the kernel's QR and secret, then the first code
	en := e.must(200, "POST", "/auth/two-factor/enrol", map[string]any{}).JSON
	secret, _ := en["secret"].(string)
	if len(secret) != 32 || !strings.HasPrefix(en["qr"].(string), "data:image/png;base64,") || !strings.Contains(en["uri"].(string), "issuer=Rangka") {
		t.Fatalf("enrolment: %v", en)
	}
	e.must(422, "POST", "/auth/two-factor/confirm", map[string]any{"code": "000000"})
	conf := e.must(200, "POST", "/auth/two-factor/confirm", map[string]any{"code": totpNow(t, secret, c)}).JSON
	codes, _ := conf["recovery_codes"].([]any)
	if len(codes) != auth.RecoveryCodes || get(conf, "user", "email") != "ceo@saga.co.id" {
		t.Fatalf("confirm: %v", conf)
	}
	e.must(200, "GET", "/api/v1/meta", nil)
	if e.cookieNamed(auth.KnownCookieName) == nil {
		t.Fatal("no rk_known after a full sign-in")
	}
	// the secret is sealed under the kernel data key, never stored as typed
	row, err := e.s.DB.Query(t.Context(), "select secret, key_id from rk_two_factor t join rk_users u on u.id = t.user_id where u.email = 'ceo@saga.co.id'")
	if err != nil || len(row.Rows) != 1 || row.Rows[0][1] == "" || strings.Contains(string(row.Rows[0][0].([]byte)), secret) {
		t.Fatalf("stored secret: %v %v", row, err)
	}
	// the API reports the real state
	sec := e.must(200, "GET", "/api/v1/me/security", nil).JSON
	if get(sec, "two_factor", "enabled") != true || get(sec, "two_factor", "required") != true || get(sec, "two_factor", "recovery_left") != 10.0 ||
		get(sec, "password", "min_length") != 12.0 {
		t.Fatalf("security: %v", sec)
	}
	mem := e.must(200, "GET", "/api/v1/orgs/kopi-senja/members", nil).JSON
	for _, m := range mem["data"].([]any) {
		mm := m.(map[string]any)
		if mm["email"] == "ceo@saga.co.id" && mm["two_factor"] != true {
			t.Fatalf("members list: %v", mm)
		}
	}
	st := e.must(200, "GET", "/api/v1/system/status", nil).JSON
	if get(st, "capabilities", "auth", "two_factor") != "owners" || get(st, "capabilities", "auth", "password_min_length") != 12.0 {
		t.Fatalf("status auth: %v", get(st, "capabilities", "auth"))
	}
	// an owner cannot turn it off: the role must use it
	c.add(30 * time.Second)
	e.must(403, "DELETE", "/api/v1/me/two-factor", map[string]any{"code": totpNow(t, secret, c)})

	// 3. sign out, sign in with a code
	e.must(204, "POST", "/auth/logout", nil)
	r = e.must(200, "POST", "/auth/login", login)
	if r.JSON["step"] != auth.StepTwoFactor {
		t.Fatalf("second login: %s", r.Body)
	}
	if r := e.must(401, "POST", "/auth/two-factor/verify", map[string]any{"code": "000000"}); r.JSON["error"].(map[string]any)["code"] != "two_factor_invalid" {
		t.Fatalf("wrong code: %s", r.Body)
	}
	c.add(30 * time.Second)
	code := totpNow(t, secret, c)
	v := e.must(200, "POST", "/auth/two-factor/verify", map[string]any{"code": code}).JSON
	if get(v, "user", "email") != "ceo@saga.co.id" {
		t.Fatalf("verify: %v", v)
	}
	e.must(200, "GET", "/api/v1/meta", nil)

	// 4. the same code again is a replay
	e.must(204, "POST", "/auth/logout", nil)
	e.must(200, "POST", "/auth/login", login)
	e.must(401, "POST", "/auth/two-factor/verify", map[string]any{"code": code})

	// 5. a recovery code, once
	rc := codes[0].(string)
	v = e.must(200, "POST", "/auth/two-factor/verify", map[string]any{"code": strings.ToUpper(rc)}).JSON
	if v["recovery_left"] != 9.0 {
		t.Fatalf("recovery: %v", v)
	}
	e.must(204, "POST", "/auth/logout", nil)
	e.must(200, "POST", "/auth/login", login)
	e.must(401, "POST", "/auth/two-factor/verify", map[string]any{"code": rc})

	// audit
	res, _ := e.s.DB.Query(t.Context(), "select count(*) from rk_audit where kind = 'auth.login' and data->>'two_factor' in ('enrol', 'totp', 'recovery')")
	if res.Rows[0][0].(int64) != 3 {
		t.Fatalf("auth.login with two_factor: %v", res.Rows[0][0])
	}
}

// Over HTTP an unknown email and a locked account get the same status and body (contract 0099 §4); an owner unlocks
// and resets a member, who is told (contract 0100 §7).
func TestLockoutAndOwnerActionsHTTP(t *testing.T) {
	e, c := twoFactorEnv(t)
	ctx := t.Context()
	id, err := auth.EnsureUser(ctx, e.s.DB, "rina@kopisenja.id", "Rina", "rahasia-panjang-1", "kopi-senja", "sales_manager", "")
	if err != nil {
		t.Fatal(err)
	}
	try := func(email string) *resp {
		return (&env{t: t, ts: e.ts, jar: newJar()}).do("POST", "/auth/login", map[string]any{"email": email, "password": "salah-sekali"})
	}
	var real, ghost []string
	for i := 0; i < 7; i++ {
		a, b := try("rina@kopisenja.id"), try("tidak-ada@kopisenja.id")
		real = append(real, fmt.Sprintf("%d %s %s", a.Status, a.Header.Get("Retry-After"), a.Body))
		ghost = append(ghost, fmt.Sprintf("%d %s %s", b.Status, b.Header.Get("Retry-After"), b.Body))
		c.add(500 * time.Millisecond)
	}
	if strings.Join(real, "\n") != strings.Join(ghost, "\n") {
		t.Fatalf("answers differ:\n%s\n---\n%s", strings.Join(real, "\n"), strings.Join(ghost, "\n"))
	}
	if !strings.HasPrefix(real[len(real)-1], "429 ") || !strings.Contains(real[len(real)-1], `"too_many_attempts"`) {
		t.Fatalf("no 429: %v", real)
	}
	// reach the pair lock
	for i := 0; i < 5; i++ {
		c.add(2 * time.Minute)
		try("rina@kopisenja.id")
	}
	ok := (&env{t: t, ts: e.ts, jar: newJar()}).do("POST", "/auth/login", map[string]any{"email": "rina@kopisenja.id", "password": "rahasia-panjang-1"})
	if ok.Status != 429 {
		t.Fatalf("locked member with the right password: %d %s", ok.Status, ok.Body)
	}

	// the owner (enrolled) sees the lock in Tim and unlocks
	owner := &env{t: t, ts: e.ts, jar: newJar()}
	owner.must(200, "POST", "/auth/login", map[string]any{"email": "ceo@saga.co.id", "password": "rangka-demo"})
	en := owner.must(200, "POST", "/auth/two-factor/enrol", map[string]any{}).JSON
	owner.must(200, "POST", "/auth/two-factor/confirm", map[string]any{"code": totpNow(t, en["secret"].(string), c)})
	team := owner.must(200, "GET", "/api/v1/team", nil).JSON
	found := false
	for _, m := range team["members"].([]any) {
		mm := m.(map[string]any)
		if mm["email"] == "rina@kopisenja.id" {
			found = mm["locked"] == true && mm["two_factor"] == false
		}
	}
	if !found {
		t.Fatalf("team: %v", team["members"])
	}
	owner.must(204, "DELETE", fmt.Sprintf("/api/v1/members/%d/lock", id), nil)
	rina := &env{t: t, ts: e.ts, jar: newJar()}
	rina.must(200, "POST", "/auth/login", map[string]any{"email": "rina@kopisenja.id", "password": "rahasia-panjang-1"})

	// Rina turns two-factor on from her session (her password first), then the owner resets it
	rina.must(401, "POST", "/auth/two-factor/enrol", map[string]any{"password": "salah"})
	c.add(time.Minute)
	ren := rina.must(200, "POST", "/auth/two-factor/enrol", map[string]any{"password": "rahasia-panjang-1"}).JSON
	rina.must(200, "POST", "/auth/two-factor/confirm", map[string]any{"code": totpNow(t, ren["secret"].(string), c)})
	rina.must(200, "GET", "/api/v1/me/security", nil)
	if r, _ := e.s.DB.Query(ctx, "select bool_and(two_factor) from rk_sessions where user_id = $1 and stage = ''", id); r.Rows[0][0] != true {
		t.Fatal("the session that confirmed the enrolment does not record its second step")
	}
	ownerID := get(owner.must(200, "GET", "/auth/me", nil).JSON, "user", "id").(float64)
	owner.must(403, "DELETE", fmt.Sprintf("/api/v1/members/%d/two-factor", int64(ownerID)), nil) // not their own
	rina.must(403, "DELETE", fmt.Sprintf("/api/v1/members/%d/two-factor", int64(ownerID)), nil)  // not an owner
	if r := owner.must(200, "DELETE", fmt.Sprintf("/api/v1/members/%d/two-factor", id), nil); len(r.JSON["enrol_code"].(string)) != 14 {
		t.Fatalf("reset: %s", r.Body)
	}
	rina.must(401, "GET", "/api/v1/me/security", nil) // her sessions ended
	res, _ := e.s.DB.Query(ctx, "select actor from rk_audit where kind = 'auth.two_factor_reset' and target = 'user/rina@kopisenja.id'")
	if len(res.Rows) != 1 || res.Rows[0][0] != "ceo@saga.co.id" {
		t.Fatalf("audit: %v", res.Rows)
	}
	res, _ = e.s.DB.Query(ctx, "select title from rk_notices where user_id = $1 and kind = 'kernel.auth.two_factor_reset'", id)
	if len(res.Rows) != 1 {
		t.Fatalf("notice: %v", res.Rows)
	}
	// without a session nobody reaches the owner's member actions
	if r := e.do("DELETE", fmt.Sprintf("/api/v1/members/%d/lock", id), nil); r.Status != 401 {
		t.Fatalf("anonymous unlock: %d", r.Status)
	}
}
