package meta

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
	"github.com/rangka-os/rangka-os/kernel/internal/sqlcheck"
)

// MaxMQTTFilters bounds the via: mqtt triggers of one connector (contract 0094 §2.4).
const MaxMQTTFilters = 10

var (
	dbTimeout      = regexp.MustCompile(`^([0-9]+)(s|m)$`)
	topicHolder    = regexp.MustCompile(`\{([a-z_][a-z0-9_]*(?:\.[a-z_][a-z0-9_]*)?)\}`)
	topicPublishOK = map[string]bool{"input": true, "settings": true}
)

// PrivateNetwork reports whether a connector's db: or mqtt: block says network: private (contract 0094 §3).
func PrivateNetwork(c map[string]any) bool {
	return asMap(c["db"])["network"] == "private" || asMap(c["mqtt"])["network"] == "private"
}

// DBTimeout reads a db action's timeout (1s-60s); ok is false for any other text.
func DBTimeout(s string) (int, bool) {
	m := dbTimeout.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	if m[2] == "m" {
		n *= 60
	}
	return n, n >= 1 && n <= 60
}

// TopicProblem is why an MQTT topic template is refused (contract 0094 §2.2, §2.3), "" when it is fine. A publish
// topic takes {input.x} and {settings.x} and no wildcard; a subscribe filter takes {settings.x}, + as a whole level and
// # as the last level.
func TopicProblem(topic string, publish bool) string {
	if strings.TrimSpace(topic) == "" {
		return "it is empty"
	}
	if strings.HasPrefix(topic, "$") {
		return "a topic starting with $ is the broker's own"
	}
	bare := topicHolder.ReplaceAllStringFunc(topic, func(h string) string {
		return strings.Repeat("x", len(h))
	})
	for _, m := range topicHolder.FindAllStringSubmatch(topic, -1) {
		head, _, dotted := strings.Cut(m[1], ".")
		if !dotted || (publish && !topicPublishOK[head]) || (!publish && head != "settings") {
			if publish {
				return fmt.Sprintf("{%s} is not allowed: a topic takes {input.x} and {settings.x}", m[1])
			}
			return fmt.Sprintf("{%s} is not allowed: a filter takes {settings.x}", m[1])
		}
	}
	if strings.ContainsAny(bare, "{}") {
		return "a { or } that is not a placeholder"
	}
	levels := strings.Split(bare, "/")
	for i, l := range levels {
		if l == "" {
			return "an empty level"
		}
		if publish && strings.ContainsAny(l, "+#") {
			return "wildcards (+, #) are for subscriptions"
		}
		if strings.Contains(l, "+") && l != "+" {
			return "+ must be a whole level"
		}
		if strings.Contains(l, "#") && (l != "#" || i != len(levels)-1) {
			return "# must be the last level"
		}
	}
	return ""
}

// dbBus is contract 0094 §1, §2, §4 (check_db_bus in rangka_validate.py).
func (v *validator) dbBus(cn string, d *rk.Doc, c map[string]any) {
	var secret []string
	for _, x := range asList(asMap(c["auth"])["fields"]) {
		f := asMap(x)
		if n, ok := f["name"].(string); ok && f["secret"] == true {
			secret = append(secret, n)
		}
	}
	isSecret := func(n string) bool {
		for _, x := range secret {
			if x == n {
				return true
			}
		}
		return false
	}
	used := func(x any) []string {
		out := []string{}
		for _, n := range secret {
			if carriesSecret(x, []string{n}) {
				out = append(out, n)
			}
		}
		return out
	}
	dbBlock, hasDB := c["db"].(map[string]any)
	mqBlock, hasMQ := c["mqtt"].(map[string]any)
	block := func(kind string, b map[string]any) {
		if pw, has := b["password"]; has {
			s, _ := pw.(string)
			m := mailPassword.FindStringSubmatch(s)
			if _, isText := pw.(string); !isText || m == nil || !isSecret(m[1]) {
				v.rep.extra("error", d.Path, kind+"/password", kind+"_password_not_secret", fmt.Sprintf(`%s.password must be {auth.<field>} of a secret auth field, not "%s" (contract 0094)`, kind, pyStr(pw)))
			}
		}
		for _, k := range sortedKeys(b) {
			if k == "password" {
				continue
			}
			if u := used(b[k]); len(u) > 0 {
				v.rep.extra("error", d.Path, kind+"/"+k, "secret_misplaced", fmt.Sprintf(`%s.%s names secret %s: only %s.password may carry it (contract 0094)`, kind, k, strings.Join(u, ", "), kind))
			}
		}
		if ca, _ := b["ca"].(string); b["tls"] == "verify-ca" && strings.TrimSpace(ca) == "" {
			v.rep.extra("error", d.Path, kind+"/tls", kind+"_tls", fmt.Sprintf(`%s.tls verify-ca checks the chain only, so it needs ca: the CA to trust (contract 0094)`, kind))
		}
		if b["network"] == "private" && !IsCompanyConnector(cn) {
			v.rep.extra("error", d.Path, kind+"/network", "private_network_catalogue", fmt.Sprintf(`connector "%s" is a catalogue connector: only a company connector (x_) may reach a private network (contract 0094 §3)`, cn))
		}
	}
	if hasDB {
		block("db", dbBlock)
	}
	if hasMQ {
		block("mqtt", mqBlock)
	}
	for i, x := range asList(c["actions"]) {
		a, ok := x.(map[string]any)
		if !ok {
			continue
		}
		name := pyStr(a["name"])
		if db, ok := a["db"].(map[string]any); ok {
			if !hasDB {
				v.rep.extra("error", d.Path, fmt.Sprintf("actions/%d/db", i), "db_missing", fmt.Sprintf(`action "%s" reads a database but connector %s has no db: block (contract 0094)`, name, pyStr(c["name"])))
			}
			if q, ok := db["query"].(string); ok {
				st, err := sqlcheck.Check(q)
				if err != nil {
					v.rep.extra("error", d.Path, fmt.Sprintf("actions/%d/db/query", i), "db_query", fmt.Sprintf(`the statement of action "%s" is not allowed: %s (contract 0094 §1.2)`, name, err.Error()))
				} else {
					inputs := map[string]bool{}
					for _, f := range asList(a["input"]) {
						if n, ok := asMap(f)["name"].(string); ok {
							inputs[n] = true
						}
					}
					for _, p := range st.Names() {
						if !inputs[p] {
							v.rep.extra("error", d.Path, fmt.Sprintf("actions/%d/db/query", i), "db_param", fmt.Sprintf(`parameter :%s of action "%s" is not one of its inputs (contract 0094 §1.1)`, p, name))
						}
					}
				}
			}
			if t, has := db["timeout"]; has {
				s, _ := t.(string)
				if _, ok := DBTimeout(s); !ok {
					v.rep.extra("error", d.Path, fmt.Sprintf("actions/%d/db/timeout", i), "db_limits", fmt.Sprintf(`timeout "%s" of action "%s" must be 1s to 60s (contract 0094 §1)`, pyStr(t), name))
				}
			}
		}
		mq, isMQ := a["mqtt"].(map[string]any)
		if isMQ {
			if !hasMQ {
				v.rep.extra("error", d.Path, fmt.Sprintf("actions/%d/mqtt", i), "mqtt_missing", fmt.Sprintf(`action "%s" publishes over MQTT but connector %s has no mqtt: block (contract 0094)`, name, pyStr(c["name"])))
			}
			if t, ok := mq["publish"].(string); ok {
				if prob := TopicProblem(t, true); prob != "" {
					v.rep.extra("error", d.Path, fmt.Sprintf("actions/%d/mqtt/publish", i), "mqtt_topic", fmt.Sprintf(`topic of action "%s": %s (contract 0094 §2.2)`, name, prob))
				}
				if u := used(t); len(u) > 0 {
					v.rep.extra("error", d.Path, fmt.Sprintf("actions/%d/mqtt/publish", i), "secret_misplaced", fmt.Sprintf(`action "%s" puts secret %s in a topic (contract 0094)`, name, strings.Join(u, ", ")))
				}
			}
		}
		if p, has := a["payload"]; has {
			if !isMQ {
				v.rep.extra("error", d.Path, fmt.Sprintf("actions/%d/payload", i), "mqtt_payload", fmt.Sprintf(`action "%s" has a payload but is not an MQTT publish (contract 0094 §2.2)`, name))
			}
			if u := used(p); len(u) > 0 {
				v.rep.extra("error", d.Path, fmt.Sprintf("actions/%d/payload", i), "secret_misplaced", fmt.Sprintf(`action "%s" puts secret %s in a payload (contract 0094)`, name, strings.Join(u, ", ")))
			}
		}
	}
	filters := 0
	for i, x := range asList(c["triggers"]) {
		t, ok := x.(map[string]any)
		if !ok || t["via"] != "mqtt" {
			continue
		}
		name := pyStr(t["name"])
		if !hasMQ {
			v.rep.extra("error", d.Path, fmt.Sprintf("triggers/%d/via", i), "mqtt_missing", fmt.Sprintf(`trigger "%s" subscribes over MQTT but connector %s has no mqtt: block (contract 0094)`, name, pyStr(c["name"])))
		}
		filters++
		topic, _ := t["topic"].(string)
		prob := TopicProblem(topic, false)
		if filters > MaxMQTTFilters {
			prob = fmt.Sprintf("more than %d MQTT triggers in one connector", MaxMQTTFilters)
		}
		if prob != "" {
			v.rep.extra("error", d.Path, fmt.Sprintf("triggers/%d/topic", i), "mqtt_topic", fmt.Sprintf(`topic of trigger "%s": %s (contract 0094 §2.3)`, name, prob))
		}
		if u := used(t["topic"]); len(u) > 0 {
			v.rep.extra("error", d.Path, fmt.Sprintf("triggers/%d/topic", i), "secret_misplaced", fmt.Sprintf(`trigger "%s" puts secret %s in a topic (contract 0094)`, name, strings.Join(u, ", ")))
		}
	}
}
