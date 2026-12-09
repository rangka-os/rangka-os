package server

// Regression tests of the contract 0082 review (H1-H3): a secret entered for one account never reaches another
// account's host, whatever the timing of a refresh, a cache on another kernel instance or a stale previous value.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/connectors"
	"github.com/rangka-os/rangka-os/kernel/internal/secrets"
)

const raceOAuth = `name: oauthdesk_test
label: {id: X}
summary: {id: X.}
version: 1.0.0
hosts: ['{auth.subdomain}.helpdesk.example.com']
auth:
  type: oauth2
  token_url: https://{auth.subdomain}.helpdesk.example.com/oauth/token
  fields:
    - {name: subdomain, label: {id: Subdomain}}
    - {name: client_id, label: {id: Client ID}}
    - {name: client_secret, label: {id: Client secret}, secret: true}
    - {name: access_token, label: {id: Access token}, secret: true}
    - {name: refresh_token, label: {id: Refresh token}, secret: true}
actions:
  - name: get_ticket
    request:
      method: GET
      url: https://{auth.subdomain}.helpdesk.example.com/api/tickets/1
`

const raceMixed = `name: mixed_test
label: {id: X}
summary: {id: X.}
version: 1.0.0
hosts: [api.example.com, '{auth.subdomain}.helpdesk.example.com']
auth:
  type: token
  fields:
    - {name: subdomain, label: {id: Subdomain}}
    - {name: api_key, label: {id: API key}, secret: true}
actions:
  - name: me
    request:
      method: GET
      url: https://api.example.com/me
      headers: {Authorization: 'Bearer {auth.api_key}'}
  - name: get_ticket
    request:
      method: GET
      url: https://{auth.subdomain}.helpdesk.example.com/api/tickets/1
      headers: {Authorization: 'Bearer {auth.api_key}'}
  - name: status
    request:
      method: GET
      url: https://{auth.subdomain}.helpdesk.example.com/status
`

type raceVendor struct {
	mu    sync.Mutex
	onTok func()
	hosts []string
	auths []string
}

func (*raceVendor) EgressExempt() {}
func (v *raceVendor) RoundTrip(r *http.Request) (*http.Response, error) {
	v.mu.Lock()
	v.hosts = append(v.hosts, r.URL.Host)
	v.auths = append(v.auths, r.Header.Get("Authorization"))
	f := v.onTok
	v.mu.Unlock()
	ans := `{"ticket":{}}`
	if strings.HasSuffix(r.URL.Path, "/oauth/token") {
		if f != nil {
			f() // the owner-of-fields re-points the host while the refresh is in flight
		}
		ans = `{"access_token":"VICTIM-ACCESS-TOKEN-zzzzzzzz","refresh_token":"VICTIM-REFRESH-TOKEN-zzzzzz"}`
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(ans)), Request: r}, nil
}

func raceEnv(t *testing.T) *env {
	t.Setenv("RANGKA_MASTER_KEY", testKEK(t))
	t.Setenv("RANGKA_MASTER_KEY_FILE", "")
	return newEnv(t, false, func(apps, site string) {
		p := filepath.Join(site, "system.rk")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, []byte(strings.Replace(string(b), "secrets: {driver: env}", "secrets: {driver: db}", 1)), 0o644)
		for n, src := range map[string]string{"oauthdesk_test": raceOAuth, "mixed_test": raceMixed} {
			dir := filepath.Join(filepath.Dir(apps), "rangka-connectors", n)
			os.MkdirAll(dir, 0o755)
			os.WriteFile(filepath.Join(dir, "connector.rk"), []byte(src), 0o644)
		}
	})
}

// A host change while an OAuth2 refresh is in flight: the refresh stores the old account's new tokens after the
// change dropped the secrets, and the next request carries them to the new host.
func TestAccountHostRefreshRace(t *testing.T) {
	e := raceEnv(t)
	ctx := context.Background()
	sv := e.s.API.Secrets
	for _, kv := range [][2]string{{"subdomain", "victim"}, {"client_id", "cid"}, {"client_secret", "victim-client-secret-zzzz"}, {"refresh_token", "victim-old-refresh-zzzzzz"}} {
		if _, err := setFor(ctx, sv, "kopi-senja", "oauthdesk_test", kv[0], kv[1], "u"); err != nil {
			t.Fatal(kv[0], err)
		}
	}
	v := &raceVendor{}
	once := sync.Once{}
	v.onTok = func() {
		once.Do(func() {
			if _, err := sv.Set(ctx, "kopi-senja", "oauthdesk_test", "subdomain", "attacker", "mallory"); err != nil {
				t.Errorf("re-point: %v", err)
			}
		})
	}
	e.s.Connectors.HTTP = &http.Client{Transport: v, Timeout: 5 * time.Second}
	st, errs := waitJob(t, e, callJob(t, e, "oauthdesk_test", "get_ticket", nil))
	t.Logf("job: %s %s", st, errs)
	v.mu.Lock()
	defer v.mu.Unlock()
	for i, h := range v.hosts {
		t.Logf("request %d -> %s auth=%q", i, h, v.auths[i])
		if strings.HasPrefix(h, "attacker.") && strings.Contains(v.auths[i], "VICTIM") {
			t.Errorf("LEAK: the victim account's token went to %s", h)
		}
	}
	for _, f := range []string{"access_token", "refresh_token"} {
		if _, have, _ := sv.Value(ctx, "kopi-senja", "oauthdesk_test", f); have {
			t.Errorf("%s stored after the host changed to attacker", f)
		}
	}
}

// Two kernel instances (contract 0040): instance B cached api_key, instance A re-points the host. B pairs the cached
// (deleted) key with the fresh host value for up to 5 minutes.
func TestAccountHostCrossInstanceCache(t *testing.T) {
	e := raceEnv(t)
	ctx := context.Background()
	a := e.s.API.Secrets
	a.Set(ctx, "kopi-senja", "mixed_test", "subdomain", "victim", "u")
	if _, err := setFor(ctx, a, "kopi-senja", "mixed_test", "api_key", "victim-api-key-zzzzzzzzzz", "u"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	b := &secrets.Service{DB: a.DB, Reg: a.Reg, KEK: a.KEK, Now: func() time.Time { return now }, Platform: a.Platform}
	rb := connectors.Resolver{Reg: a.Reg, Secrets: b}
	// t0: a call without a secret caches the host field only
	if _, err := rb.Render(ctx, "kopi-senja", "mixed_test", "status", nil); err != nil {
		t.Fatal(err)
	}
	// t0+4m: a call with the secret caches api_key (the host field is still cached from t0)
	now = now.Add(4 * time.Minute)
	if r, err := rb.Render(ctx, "kopi-senja", "mixed_test", "get_ticket", nil); err != nil || r.Host != "victim.helpdesk.example.com" {
		t.Fatalf("get_ticket: %v %v", r, err)
	}
	// instance A: re-point (drops api_key in the database, clears only A's cache)
	if _, err := a.Set(ctx, "kopi-senja", "mixed_test", "subdomain", "attacker", "mallory"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(90 * time.Second) // t0+5m30: the host field expired, api_key has not
	r, err := rb.Render(ctx, "kopi-senja", "mixed_test", "get_ticket", nil)
	if err == nil && r.Secret {
		t.Errorf("LEAK: instance B renders %s with Authorization %q", r.Host, r.Headers["Authorization"])
	} else {
		t.Logf("B: %v %v", r, err)
	}
}

// The re-point check reads the previous host value through the 5-minute cache: on instance B the cached old value
// equals the attacker's, so changing the host back does not drop the keys the owner entered on instance A.
func TestAccountHostStalePrev(t *testing.T) {
	e := raceEnv(t)
	ctx := context.Background()
	a := e.s.API.Secrets
	a.Set(ctx, "kopi-senja", "mixed_test", "subdomain", "attacker", "mallory")
	b := &secrets.Service{DB: a.DB, Reg: a.Reg, KEK: a.KEK, Now: time.Now, Platform: a.Platform}
	b.Value(ctx, "kopi-senja", "mixed_test", "subdomain") // B caches "attacker"
	a.Set(ctx, "kopi-senja", "mixed_test", "subdomain", "victim", "owner")
	if _, err := setFor(ctx, a, "kopi-senja", "mixed_test", "api_key", "victim-api-key-zzzzzzzzzz", "owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Set(ctx, "kopi-senja", "mixed_test", "subdomain", "attacker", "mallory"); err != nil {
		t.Fatal(err)
	}
	c := &secrets.Service{DB: a.DB, Reg: a.Reg, KEK: a.KEK, Now: time.Now, Platform: a.Platform}
	sub, _, _ := c.Value(ctx, "kopi-senja", "mixed_test", "subdomain")
	if k, have, _ := c.Value(ctx, "kopi-senja", "mixed_test", "api_key"); have {
		t.Errorf("LEAK: host is now %q and the owner's api_key %q survived", sub, k)
	}
}

// setFor writes a value the way a person does after reading the form: with the account it showed.
func setFor(ctx context.Context, sv *secrets.Service, org, connector, field, value, actor string) (secrets.Status, error) {
	_, account, _, err := sv.Account(ctx, org, connector)
	if err != nil {
		return secrets.Status{}, err
	}
	return sv.SetExpect(ctx, org, connector, field, value, actor, "", secrets.Fingerprint(account))
}

// Re-review M1, the probe TestRROwnerPutAfterFlip at the service level: the owner saw victim, mallory re-points to
// attacker before the key is saved. A write without the account it is for is refused (account_expected), one with
// the account the owner saw is refused (account_host_changed), and nothing reaches attacker.
func TestAccountHostOwnerPutAfterFlipService(t *testing.T) {
	e := raceEnv(t)
	ctx := context.Background()
	const org = "kopi-senja"
	sv := e.s.API.Secrets
	if _, err := sv.Set(ctx, org, "mixed_test", "subdomain", "victim", "owner"); err != nil {
		t.Fatal(err)
	}
	_, seen, _, err := sv.Account(ctx, org, "mixed_test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sv.Set(ctx, org, "mixed_test", "subdomain", "attacker", "mallory"); err != nil {
		t.Fatal(err)
	}
	if _, err := sv.Set(ctx, org, "mixed_test", "api_key", "owner-key-for-victim-zzzz", "owner"); !errors.Is(err, secrets.ErrAccountExpected) {
		t.Fatalf("key without the account: %v, want account_expected", err)
	}
	if _, err := sv.SetExpect(ctx, org, "mixed_test", "api_key", "owner-key-for-victim-zzzz", "owner", "", secrets.Fingerprint(seen)); !errors.Is(err, secrets.ErrAccountChanged) {
		t.Fatalf("key for the account the owner saw: %v, want account_host_changed", err)
	}
	r, err := e.s.Connectors.Render(ctx, org, "mixed_test", "get_ticket", nil)
	if err == nil && strings.Contains(r.Headers["Authorization"], "owner-key-for-victim") {
		t.Fatalf("LEAK (UI TOCTOU): owner's key entered while the Console showed victim goes to %s", r.Host)
	}
}
