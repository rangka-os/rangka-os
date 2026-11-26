package meta

import (
	"sort"
	"strings"
)

// Certification tiers of a connector (contract 0079 §1).
const (
	TierVerified   = "verified"
	TierCommunity  = "community"
	TierUnofficial = "unofficial"
)

// Certification is a connector's tier: certification.tier, else unofficial when the deprecated experimental.risk
// says so, else community. Reason is set for unofficial, VerifiedAt and VerifiedBy for verified.
type Certification struct {
	Tier       string
	VerifiedAt string
	VerifiedBy string
	Reason     Label
}

// ConnectorCertification reads the tier of a connector manifest. The catalogue (CLI, MCP), GET /api/v1/catalogue
// and the change-set risk all use it.
func ConnectorCertification(c map[string]any) Certification {
	cert := asMap(c["certification"])
	risk := asMap(asMap(c["experimental"])["risk"])
	legacy := str(risk, "level") == TierUnofficial
	switch tier := str(cert, "tier"); {
	case tier == TierVerified:
		return Certification{Tier: tier, VerifiedAt: dateText(cert["verified_at"]), VerifiedBy: str(cert, "verified_by")}
	case tier == TierUnofficial:
		reason := label(cert["reason"])
		if reason == nil && legacy {
			reason = label(risk["reason"])
		}
		return Certification{Tier: tier, Reason: reason}
	case tier == TierCommunity:
		return Certification{Tier: tier}
	}
	if legacy {
		return Certification{Tier: TierUnofficial, Reason: label(risk["reason"])}
	}
	return Certification{Tier: TierCommunity}
}

// dateText is a YYYY-MM-DD value as text (a YAML date may arrive as a time value).
func dateText(v any) string {
	if t, ok := v.(interface{ Format(string) string }); ok {
		return t.Format("2006-01-02")
	}
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// Environment is one named environment of a connector (contract 0079 §2): its values fill {env.<key>}.
type Environment struct {
	Name   string
	Label  Label
	Test   bool
	Values map[string]string
}

// Hosts are the hosts this environment's values name (each value read as a host or a URL).
func (e Environment) Hosts() map[string]bool {
	out := map[string]bool{}
	for _, v := range e.Values {
		if h := NormHost(URLHost(v)); h != "" && !strings.ContainsAny(h, "{$") {
			out[h] = true
		}
	}
	return out
}

// NormHost is a host for comparison: lower case, without a trailing dot (a fully qualified name).
func NormHost(h string) string { return strings.TrimSuffix(strings.ToLower(h), ".") }

// ValueKeys are the environment's value keys, sorted.
func (e Environment) ValueKeys() []string {
	keys := make([]string, 0, len(e.Values))
	for k := range e.Values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ConnectorEnvironments reads environments: in the order the file lists them; nil without the key.
func ConnectorEnvironments(c map[string]any) []Environment {
	var out []Environment
	for _, x := range asList(c["environments"]) {
		m := asMap(x)
		n := str(m, "name")
		if n == "" {
			continue
		}
		e := Environment{Name: n, Label: label(m["label"]), Test: m["test"] == true, Values: map[string]string{}}
		for k, v := range asMap(m["values"]) {
			if s, ok := v.(string); ok {
				e.Values[k] = s
			}
		}
		out = append(out, e)
	}
	return out
}

// DefaultEnvironment is the environment a connector uses until someone switches it: the first test environment,
// else the first listed; "" without environments.
func DefaultEnvironment(envs []Environment) string {
	for _, e := range envs {
		if e.Test {
			return e.Name
		}
	}
	if len(envs) > 0 {
		return envs[0].Name
	}
	return ""
}

// FindEnvironment returns the named environment, or nil.
func FindEnvironment(envs []Environment, name string) *Environment {
	for i := range envs {
		if envs[i].Name == name {
			return &envs[i]
		}
	}
	return nil
}
