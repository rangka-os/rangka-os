package meta

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// certification is contract 0079 §1 (check_certification in rangka_validate.py): a verified connector has its date,
// an unofficial one its reason, a company connector is never verified, and the deprecated experimental.risk agrees
// with certification.tier. An unofficial connector warns connector_unofficial once, from either key.
func (v *validator) certification(cn string, d *rk.Doc, c map[string]any) {
	cert := asMap(c["certification"])
	risk := asMap(asMap(c["experimental"])["risk"])
	legacy := risk != nil && risk["level"] == TierUnofficial
	tier, _ := cert["tier"].(string)
	if cert != nil && legacy && tier != TierUnofficial {
		v.rep.extra("error", d.Path, "certification/tier", "certification_conflict", fmt.Sprintf(`connector "%s" is tier %s but experimental.risk says unofficial: keep certification only (contract 0079 §1)`, cn, pyStr(cert["tier"])))
	}
	if cert != nil {
		_, hasAt := cert["verified_at"]
		switch {
		case tier == TierVerified && !hasAt:
			v.rep.extra("error", d.Path, "certification", "certification_verified_date", fmt.Sprintf(`connector "%s" is tier verified without verified_at: say the day the team ran it against the live vendor (contract 0079 §1)`, cn))
		case tier != TierVerified:
			for _, k := range []string{"verified_at", "verified_by"} {
				if _, ok := cert[k]; ok {
					v.rep.extra("error", d.Path, "certification/"+k, "certification_verified_date", fmt.Sprintf(`connector "%s" sets %s but is tier %s: only a verified connector has it (contract 0079 §1)`, cn, k, pyStr(cert["tier"])))
				}
			}
		}
		if tier == TierUnofficial && cert["reason"] == nil && !(legacy && risk["reason"] != nil) {
			v.rep.extra("error", d.Path, "certification", "certification_reason_missing", fmt.Sprintf(`connector "%s" is tier unofficial without a reason: say why the vendor may ban numbers or accounts (contract 0079 §1)`, cn))
		}
		if tier == TierVerified && IsCompanyConnector(cn) {
			v.rep.extra("error", d.Path, "certification/tier", "certification_company", fmt.Sprintf(`company connector "%s" cannot be tier verified: only the Rangka team verifies a catalogue connector (contract 0079 §1)`, cn))
		}
	}
	switch {
	case tier == TierUnofficial:
		v.rep.extra("warn", d.Path, "certification/tier", "connector_unofficial", fmt.Sprintf(`connector "%s" uses an unofficial API (certification.tier); numbers or accounts may be banned by the vendor`, cn))
	case legacy && cert == nil:
		v.rep.extra("warn", d.Path, "experimental/risk", "connector_unofficial", fmt.Sprintf(`connector "%s" uses an unofficial API (experimental.risk); numbers or accounts may be banned by the vendor`, cn))
	}
	if risk != nil {
		v.rep.extra("warn", d.Path, "experimental/risk", "experimental_risk_deprecated", fmt.Sprintf(`connector "%s" uses experimental.risk: move it to certification: {tier: unofficial, reason} (contract 0079 §1)`, cn))
	}
}

var envRef = regexp.MustCompile(`\{env\.([a-z_][a-z0-9_]*)\}`)

// environments is contract 0079 §2 (check_environments in rangka_validate.py): names are unique, every environment
// declares the same value keys, an action's {env.x} names a declared key, and an action URL filled with each
// environment's values goes to a host in hosts:.
func (v *validator) environments(d *rk.Doc, c map[string]any) {
	envs := asList(c["environments"])
	keys := map[string]bool{}
	var first []string
	seen := map[string]bool{}
	anyTest := false
	for i, x := range envs {
		e := asMap(x)
		n, _ := e["name"].(string)
		if n != "" && seen[n] {
			v.rep.extra("error", d.Path, fmt.Sprintf("environments/%d/name", i), "environment_duplicate", fmt.Sprintf(`environment "%s" is declared twice (contract 0079 §2)`, n))
		}
		seen[n] = true
		anyTest = anyTest || e["test"] == true
		var ks []string
		for k := range asMap(e["values"]) {
			ks = append(ks, k)
			keys[k] = true
		}
		sort.Strings(ks)
		if i == 0 {
			first = ks
		} else if strings.Join(ks, ",") != strings.Join(first, ",") {
			v.rep.extra("error", d.Path, fmt.Sprintf("environments/%d/values", i), "environment_values_mismatch", fmt.Sprintf(`environment "%s" has values [%s], the first environment has [%s]: every environment declares the same keys (contract 0079 §2)`, pyStr(e["name"]), strings.Join(ks, ", "), strings.Join(first, ", ")))
		}
	}
	hostList, declared := c["hosts"].([]any)
	if len(envs) > 0 {
		if !anyTest {
			v.rep.extra("warn", d.Path, "environments", "environment_no_test", "no environment is test: true, so a new install talks to the first one listed (contract 0079 §2)")
		}
		if !declared {
			v.rep.extra("error", d.Path, "environments", "environment_host_undeclared", "a connector with environments lists every host of every environment in hosts: (contract 0079 §2)")
		}
		if _, mail := c["mail"]; mail {
			v.rep.extra("error", d.Path, "environments", "environment_mail", "a mail connector cannot declare environments: its servers come from the mail: block (contract 0079 §2)")
		}
	}
	hosts := map[string]bool{}
	for _, h := range hostList {
		if s, ok := h.(string); ok {
			hosts[strings.ToLower(s)] = true
		}
	}
	for i, x := range asList(c["actions"]) {
		a := asMap(x)
		req := asMap(a["request"])
		if req == nil {
			continue
		}
		unknown := map[string]bool{}
		walkStrings(req, func(s string) {
			for _, m := range envRef.FindAllStringSubmatch(s, -1) {
				if !keys[m[1]] {
					unknown[m[1]] = true
				}
			}
		})
		if len(unknown) > 0 {
			names := sortedKeysM(unknown)
			v.rep.extra("error", d.Path, fmt.Sprintf("actions/%d/request", i), "environment_value_unknown", fmt.Sprintf(`action "%s" uses {env.%s}, which no environment declares (contract 0079 §2)`, pyStr(a["name"]), strings.Join(names, "}, {env.")))
			continue
		}
		raw, _ := req["url"].(string)
		if !declared || !envRef.MatchString(raw) {
			continue
		}
		for _, x := range envs {
			e := asMap(x)
			vals := asMap(e["values"])
			missing := false
			u := envRef.ReplaceAllStringFunc(raw, func(s string) string {
				val, ok := vals[s[5:len(s)-1]].(string)
				missing = missing || !ok
				return val
			})
			if missing { // environment_values_mismatch already says so
				continue
			}
			host := URLHost(u)
			if host == "" || strings.ContainsAny(host, "{$") || hosts[host] {
				continue
			}
			v.rep.extra("error", d.Path, fmt.Sprintf("actions/%d/request/url", i), "environment_host_undeclared", fmt.Sprintf(`action "%s" goes to %s in environment "%s", which is not in hosts (contract 0079 §2)`, pyStr(a["name"]), host, pyStr(e["name"])))
		}
	}
}

// walkStrings calls f with every string inside x (maps and lists, in any order).
func walkStrings(x any, f func(string)) {
	switch t := x.(type) {
	case string:
		f(t)
	case map[string]any:
		for _, e := range t {
			walkStrings(e, f)
		}
	case []any:
		for _, e := range t {
			walkStrings(e, f)
		}
	}
}
