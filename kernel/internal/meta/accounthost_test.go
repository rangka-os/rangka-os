package meta

import (
	"errors"
	"strings"
	"testing"
)

// Contract 0082 §1, §3: hosts: entries.
func TestParseHostEntry(t *testing.T) {
	for _, tc := range []struct {
		entry                 any
		code, field, suffix   string
		labels                int
		fixed, tail, template string
		any                   bool
	}{
		{entry: "API.Example.com", fixed: "api.example.com"},
		{entry: "{auth.subdomain}.zendesk.com", field: "subdomain", suffix: "zendesk.com", labels: 1, template: "{auth.subdomain}.zendesk.com"},
		{entry: "{auth.tenant}-api.s4hana.cloud.sap", field: "tenant", tail: "-api", suffix: "s4hana.cloud.sap", labels: 1, template: "{auth.tenant}-api.s4hana.cloud.sap"},
		{entry: map[string]any{"pattern": "{auth.service}.clickhouse.cloud", "labels": int64(3)}, field: "service", suffix: "clickhouse.cloud", labels: 3, template: "{auth.service}.clickhouse.cloud"},
		{entry: map[string]any{"pattern": "{auth.site_host}", "any_domain": true}, field: "site_host", any: true, template: "{auth.site_host}"},
		{entry: "*.zendesk.com", code: "host_wildcard"},
		{entry: "{auth.x}.*.example.com", code: "host_wildcard"},
		{entry: "{input.sub}.zendesk.com", code: "account_host_pattern"},
		{entry: "{settings.sub}.zendesk.com", code: "account_host_pattern"},
		{entry: "api.{auth.sub}.zendesk.com", code: "account_host_pattern"},
		{entry: "{auth.a}.{auth.b}.zendesk.com", code: "account_host_pattern"},
		{entry: "{auth.sub}.Zendesk.com", code: "account_host_pattern"},
		{entry: "{auth.sub}.zendesk.com/", code: "account_host_pattern"},
		{entry: "{auth.sub}.-bad.com", code: "account_host_pattern"},
		{entry: "{auth.sub}", code: "account_host_suffix"},
		{entry: "{auth.sub}.com", code: "account_host_suffix"},
		{entry: "{auth.sub}.co.id", code: "account_host_suffix"},
		{entry: "{auth.sub}.com.au", code: "account_host_suffix"},
		{entry: "{auth.sub}.corp.local", code: "account_host_suffix"},
		{entry: "{auth.sub}.svc.internal", code: "account_host_suffix"},
		{entry: "{auth.s}.github.io", code: "account_host_suffix"},
		{entry: "{auth.s}.eu.org", code: "account_host_suffix"},
		{entry: "{auth.s}.ltd.uk", code: "account_host_suffix"},
		{entry: "{auth.s}.com.br", code: "account_host_suffix"},
		{entry: "{auth.s}.shop.vercel.app", code: "account_host_suffix"},
		{entry: "{auth.s}.s3.amazonaws.com", code: "account_host_suffix"},
		{entry: "{auth.s}.azurewebsites.net", code: "account_host_suffix"},
		{entry: "{auth.s}.cloudfront.net", code: "account_host_suffix"},
		{entry: "{auth.s}.onrender.com", code: "account_host_suffix"},
		{entry: "{auth.s}.fly.dev", code: "account_host_suffix"},
		{entry: "{auth.s}.trycloudflare.com", code: "account_host_suffix"},
		{entry: map[string]any{"pattern": "{auth.s}.1.2", "labels": int64(2)}, code: "account_host_suffix"},
		{entry: "{auth.s}.123.example.com", code: "account_host_suffix"},
		{entry: "{auth.s}.example.c0m", code: "account_host_suffix"},
		{entry: "{auth.sub}.tokopedia.co.id", field: "sub", suffix: "tokopedia.co.id", labels: 1, template: "{auth.sub}.tokopedia.co.id"},
		{entry: map[string]any{"pattern": "{auth.h}.example.com", "any_domain": true}, code: "account_host_pattern"},
		{entry: map[string]any{"pattern": "{auth.h}", "any_domain": true, "labels": int64(2)}, code: "account_host_pattern"},
		{entry: map[string]any{"pattern": "api.example.com"}, code: "account_host_pattern"},
		{entry: map[string]any{"pattern": "{auth.h}.example.com", "labels": int64(9)}, code: "schema"},
		{entry: map[string]any{"labels": int64(1)}, code: "schema"},
		{entry: int64(3), code: "schema"},
	} {
		r := ParseHostEntry(tc.entry)
		if r.Code != tc.code {
			t.Errorf("%v: code %q (%s), want %q", tc.entry, r.Code, r.Msg, tc.code)
			continue
		}
		if tc.code != "" {
			if r.Usable() {
				t.Errorf("%v: a malformed entry is usable", tc.entry)
			}
			continue
		}
		if r.Fixed != tc.fixed || r.Field != tc.field || r.Suffix != tc.suffix || r.Labels != tc.labels || r.Tail != tc.tail ||
			r.AnyDomain != tc.any || r.Template() != tc.template || !r.Usable() {
			t.Errorf("%v: %+v (template %q)", tc.entry, r, r.Template())
		}
	}
}

// Contract 0082 §2, §4: the owner's value. Adversarial values never resolve outside the declared suffix.
func TestHostRuleResolve(t *testing.T) {
	one := ParseHostEntry("{auth.subdomain}.zendesk.com")
	three := ParseHostEntry(map[string]any{"pattern": "{auth.service}.clickhouse.cloud", "labels": int64(3)})
	tail := ParseHostEntry("{auth.tenant}-api.s4hana.cloud.sap")
	anyd := ParseHostEntry(map[string]any{"pattern": "{auth.site_host}", "any_domain": true})
	long := strings.Repeat("a", 63)
	for _, tc := range []struct {
		r     HostRule
		value string
		want  string // "" = refused
	}{
		{one, "toko-contoh", "toko-contoh.zendesk.com"},
		{one, "Toko-Contoh", "toko-contoh.zendesk.com"},
		{one, "1234567", "1234567.zendesk.com"},
		{one, long, long + ".zendesk.com"},
		{one, long + "a", ""},
		{one, "", ""},
		{one, "evil.com#", ""},
		{one, "evil.com/", ""},
		{one, "evil.com?", ""},
		{one, "evil.com\\", ""},
		{one, "x@evil", ""},
		{one, "evil.com:443", ""},
		{one, "evil%2ecom", ""},
		{one, "evil.com", ""},
		{one, "zendesk.com.evil.com", ""},
		{one, "a.b", ""},
		{one, "-toko", ""},
		{one, "toko-", ""},
		{one, "to ko", ""},
		{one, "toko\n", ""},
		{one, "to_ko", ""},
		{one, "tökö", ""},
		{one, "xn--tk-viaa", ""},
		{one, "XN--tk-viaa", ""},
		{one, ".", ""},
		{three, "abc123.ap-southeast-1.aws", "abc123.ap-southeast-1.aws.clickhouse.cloud"},
		{three, "abc123", "abc123.clickhouse.cloud"},
		{three, "a.b.c.d", ""},
		{three, "abc..aws", ""},
		{three, "abc.aws.", ""},
		{three, ".abc", ""},
		{tail, "my123456", "my123456-api.s4hana.cloud.sap"},
		{tail, "my123456.evil", ""},
		{tail, "xn-", ""}, // review L1: punycode through the tail (xn--api)
		{tail, "XN-", ""},
		{one, "Kelvin", "kelvin.zendesk.com"},
		{one, "toko。evil", ""},
		{one, "toko.", ""},
		{one, "123", "123.zendesk.com"},            // numeric account ids (NetSuite) stay under a lettered vendor suffix
		{anyd, "0x7f000001.com", "0x7f000001.com"}, // a name, not an address: the dial-time egress check decides
		{anyd, "metadata.google.internal", ""},
		{anyd, "localhost.localdomain", "localhost.localdomain"},
		{anyd, "a.b-", ""},
		{tail, strings.Repeat("a", 60), ""},
		{anyd, "toko.example.com", "toko.example.com"},
		{anyd, "Shop.Example.CO.ID", "shop.example.co.id"},
		{anyd, "example", ""},
		{anyd, "localhost", ""},
		{anyd, "shop.localhost", ""},
		{anyd, "nas.local", ""},
		{anyd, "db.internal", ""},
		{anyd, "10.0.0.5", ""},
		{anyd, "127.0.0.1", ""},
		{anyd, "169.254.169.254", ""},
		{anyd, "[::1]", ""},
		{anyd, "toko.example.com:8443", ""},
		{anyd, "user@toko.example.com", ""},
		{anyd, "toko.example.com/path", ""},
		{anyd, "toko.example.com.", ""},
		{anyd, "toko.xn--p1ai", ""},
		{anyd, "toko.example.123", ""},
		{anyd, strings.Repeat(long+".", 4) + "com", ""},
	} {
		got, err := tc.r.Resolve(tc.value)
		if tc.want == "" {
			if err == nil || !errors.Is(err, ErrAccountHostInvalid) {
				t.Errorf("%s ← %q: resolved %q, want refused", tc.r.Text(), tc.value, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%s ← %q: %q %v, want %q", tc.r.Text(), tc.value, got, err, tc.want)
		}
		if !tc.r.AnyDomain && !strings.HasSuffix(got, "."+tc.r.Suffix) {
			t.Errorf("%s ← %q: %q left the suffix", tc.r.Text(), tc.value, got)
		}
	}
	if _, err := ParseHostEntry("*.zendesk.com").Resolve("x"); err == nil {
		t.Error("a malformed entry resolved a value")
	}
}

func TestHostFields(t *testing.T) {
	c := map[string]any{"hosts": []any{"api.example.com", "{auth.sub}.example.com", "*.bad.com",
		map[string]any{"pattern": "{auth.sub}.eu.example.com"}, map[string]any{"pattern": "{auth.site}", "any_domain": true}}}
	if got := strings.Join(HostFields(c), ","); got != "sub,site" {
		t.Fatalf("HostFields = %s", got)
	}
	if !AnyDomainHosts(c) {
		t.Fatal("AnyDomainHosts = false")
	}
	if r, ok := HostFieldRule(c, "sub"); !ok || r.Suffix != "example.com" {
		t.Fatalf("HostFieldRule = %+v %v", r, ok)
	}
	// review M1: under experimental.hosts only fixed hosts count, so the unvalidated patterns there allow nothing
	exp := map[string]any{"experimental": map[string]any{"hosts": []any{"{auth.sub}.example.com", "api.example.com",
		map[string]any{"pattern": "{auth.site}", "any_domain": true}}}}
	if got := HostFields(exp); len(got) != 0 || AnyDomainHosts(exp) {
		t.Fatalf("experimental hosts: %v", got)
	}
	if rules := HostRules(exp); !rules[1].Usable() || rules[1].Fixed != "api.example.com" || rules[0].Usable() {
		t.Fatalf("experimental rules: %+v", rules)
	}
	// review L3: a tenant in auth.token_url's path is an account field too; a secret placeholder never is
	tok := map[string]any{"hosts": []any{"{auth.sub}.example.com", "login.example.org"}, "auth": map[string]any{
		"token_url": "https://login.example.org/{auth.tenant}/{auth.sub}/{auth.client_secret}/token",
		"fields":    []any{map[string]any{"name": "client_secret", "secret": true}}}}
	if got := strings.Join(AccountFields(tok), ","); got != "sub,tenant" {
		t.Fatalf("AccountFields = %s", got)
	}
}
