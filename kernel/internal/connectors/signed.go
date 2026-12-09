package connectors

import (
	"encoding/asn1"
	"encoding/hex"
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// What the signature covers (contract 0086 §3, §4, refinement of the security review): a freshness window and a
// replay value are only worth something when the signature signs them, a signed list item stands for the whole list
// only when it is the list's one item, and a signed form field means one value.

// maxPublicCandidates bounds the public-key verifies one request can cause (several signatures in one header).
const maxPublicCandidates = 5

var placeholderAny = regexp.MustCompile(`\{[^{}]+\}`)

// hasPlaceholder reports whether tpl names ph; header names compare without case.
func hasPlaceholder(tpl, ph string) bool {
	for _, p := range placeholderAny.FindAllString(tpl, -1) {
		if p == ph || (strings.HasPrefix(ph, "{header.") && strings.EqualFold(p, ph)) {
			return true
		}
	}
	return false
}

// Covered reports whether the value of placeholder ph is signed by verify.signature sig: it is in the message (or the
// lines), or it is a body field and the raw body is signed ({body.raw}, no message, or a body digest line).
// {signature} is covered; {timestamp} is covered when the message names it, or names the timestamp's own placeholder.
// The validators apply the same rule (rangka_validate.py hook_covered).
func Covered(sig map[string]any, ph string) bool {
	if ph == "{signature}" {
		return true
	}
	msg := meta.Str(sig, "message")
	lines := []string{}
	for _, l := range meta.AsList(sig["lines"]) {
		lines = append(lines, fmt.Sprint(l))
	}
	if ph == "{timestamp}" {
		if hasPlaceholder(msg, "{timestamp}") {
			return true
		}
		src := strings.TrimSpace(meta.Str(sig, "timestamp"))
		return src != "" && src != "{timestamp}" && Covered(sig, src)
	}
	body := strings.HasPrefix(ph, "{body.")
	if _, concat := sig["concat"]; concat {
		return false // a body-field plain hash takes no timestamp or replay of its own
	}
	switch {
	case msg != "":
		return hasPlaceholder(msg, ph) || (body && hasPlaceholder(msg, "{body.raw}"))
	case len(lines) > 0:
		for _, l := range lines {
			if hasPlaceholder(l, ph) || (body && hasPlaceholder(l, "{request.digest}")) {
				return true
			}
		}
		return false
	}
	return body // no message: the raw body is signed
}

// signedConfig refuses a signature whose freshness window or replay value the signature does not cover (500: the
// connector is wrong, every request would be judged on unsigned values).
func signedConfig(sig map[string]any) (HookResult, bool) {
	if meta.Str(sig, "timestamp") != "" && hasTimestampRole(sig) {
		// the window would read the parse role's value while the message signs the template's (validator verify_timestamp)
		return HookResult{Status: 500, Body: "verify.signature has two timestamp sources"}, false
	}
	if meta.Str(sig, "max_age") != "" && !Covered(sig, "{timestamp}") {
		return HookResult{Status: 500, Body: "verify.signature timestamp is not signed"}, false
	}
	for _, ph := range placeholderAny.FindAllString(meta.Str(sig, "replay"), -1) {
		if !Covered(sig, ph) {
			return HookResult{Status: 500, Body: "verify.signature replay value is not signed"}, false
		}
	}
	return HookResult{}, true
}

func hasTimestampRole(sig map[string]any) bool {
	for _, r := range meta.AsMap(meta.AsMap(sig["parse"])["keys"]) {
		if r == "timestamp" {
			return true
		}
	}
	return false
}

// signedPaths lists the body paths a signature reads (field, message, timestamp, replay), without raw.
func signedPaths(sig map[string]any) []string {
	out := []string{}
	if f := meta.Str(sig, "field"); f != "" {
		out = append(out, f)
	}
	for _, k := range []string{"message", "timestamp", "replay"} {
		for _, m := range messagePlaceholder.FindAllStringSubmatch(meta.Str(sig, k), -1) {
			if m[1] == "body" && m[2] != "raw" {
				out = append(out, m[2])
			}
		}
	}
	return out
}

// signedItems refuses a body where a signed path stands for more than it signs: a path through a list index (Adyen's
// notificationItems.0) signs that one item, so the list must hold exactly that item; a signed form field must be sent
// once, so signing and emit read the same value.
func signedItems(sig map[string]any, h *hookReq) (HookResult, bool) {
	paths := signedPaths(sig)
	if len(paths) == 0 {
		return HookResult{}, true
	}
	if h.kind == "form" {
		v, err := h.formValues()
		if err != nil {
			return refuse("body is not form data")
		}
		for _, p := range paths {
			if len(v[p]) > 1 {
				return refuse("signed field sent more than once")
			}
		}
		return HookResult{}, true
	}
	if h.kind != "json" {
		return HookResult{}, true
	}
	body, ok := h.signedJSON()
	if !ok {
		return HookResult{}, true // the signature check refuses it
	}
	for _, p := range paths {
		cur := body
		// walk as pathText reads: a numeric segment indexes a list (which must hold only that item) and is a key on
		// an object; every list on the path is checked
		for _, seg := range strings.Split(p, ".") {
			switch c := cur.(type) {
			case []any:
				i, err := strconv.Atoi(seg)
				if err != nil || i != 0 || len(c) != 1 {
					return refuse("signed list holds more than one item")
				}
				cur = c[0]
			case map[string]any:
				cur = c[seg]
			default:
				cur = nil
			}
			if cur == nil {
				break
			}
		}
		if l, isList := cur.([]any); isList && len(l) > 1 {
			return refuse("signed list holds more than one item")
		}
	}
	return HookResult{}, true
}

// canonicalSig is one text per signature: lower-case hex of the bytes; an ECDSA signature as r || s with s in the
// lower half of the curve order (s and n-s verify alike).
func canonicalSig(b []byte, n *big.Int) string {
	if n != nil {
		var rs struct{ R, S *big.Int }
		if rest, err := asn1.Unmarshal(b, &rs); err == nil && len(rest) == 0 && rs.R != nil && rs.S != nil {
			if rs.S.Cmp(new(big.Int).Rsh(n, 1)) > 0 {
				rs.S = new(big.Int).Sub(n, rs.S)
			}
			w := (n.BitLen() + 7) / 8 * 2
			return fmt.Sprintf("%0*x%0*x", w, rs.R, w, rs.S)
		}
	}
	return hex.EncodeToString(b)
}
