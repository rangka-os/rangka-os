package connectors

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Contract 0163 §2: an action may send the secret auth fields it names in its request body (secret_in_body:
// [auth.<field>]), for a vendor that takes a credential nowhere else (Telegram setWebhook's secret_token). The
// validators check the shape; Render checks the template again before anything is sent, and the request carries a
// secret, so https, a declared host and same-host redirects apply as for a header (0017 §5). The rendered body is
// never stored (0017 §6); each value is added to the scrubber in every form it knows, and Masked replaces a named
// value wherever it is the whole value of a body key, whatever its length.

// bodySecretRefusal refuses an action whose body template does not hold each named secret exactly once as the whole
// value of a key of a JSON or form map, or holds a secret auth field it does not name.
func bodySecretRefusal(connector, action string, c, req map[string]any, fields []string) error {
	enc := encodingOf(req)
	body, isMap := req["body"].(map[string]any)
	if !isMap || (enc != encJSON && enc != encForm) {
		return fmt.Errorf("%w: %s.%s sends a secret in its body, which must be a json or form map", ErrRequestBody, connector, action)
	}
	for _, f := range fields {
		if whole, partial := meta.BodyPlaceholderUses(body, f); whole != 1 || partial != 0 {
			return fmt.Errorf("%w: %s.%s must hold {auth.%s} once in its body, as the whole value of a key", ErrRequestBody, connector, action, f)
		}
	}
	for n := range secretFields(c) {
		if !contains(fields, n) {
			if whole, partial := meta.BodyPlaceholderUses(body, n); whole+partial > 0 {
				return fmt.Errorf("%w: %s.%s puts auth.%s in its body without naming it in secret_in_body", ErrRequestBody, connector, action, n)
			}
		}
	}
	return nil
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// maskBodySecrets replaces every string of a rendered body equal to a named secret value by [redacted:<field>].
func maskBodySecrets(v any, vals map[string]string) any {
	switch t := v.(type) {
	case string:
		if f, ok := vals[t]; ok {
			return "[redacted:" + f + "]"
		}
		return t
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = maskBodySecrets(x, vals)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = maskBodySecrets(x, vals)
		}
		return out
	}
	return v
}

// maskBodyBytes replaces a named secret value in the encoded body where it is a whole value: a JSON string, or a
// form pair's value.
func maskBodyBytes(b []byte, contentType string, vals map[string]string) []byte {
	if len(vals) == 0 || b == nil {
		return b
	}
	if strings.HasPrefix(contentType, "application/x-www-form-urlencoded") {
		pairs := strings.Split(string(b), "&")
		for i, p := range pairs {
			name, value, ok := strings.Cut(p, "=")
			if !ok {
				continue
			}
			if raw, err := url.QueryUnescape(value); err == nil {
				if f, hit := vals[raw]; hit {
					pairs[i] = name + "=" + url.QueryEscape("[redacted:"+f+"]")
				}
			}
		}
		return []byte(strings.Join(pairs, "&"))
	}
	for v, f := range vals {
		q, err := json.Marshal(v)
		if err != nil {
			continue
		}
		b = bytes.ReplaceAll(b, q, []byte(`"[redacted:`+f+`]"`))
	}
	return b
}
