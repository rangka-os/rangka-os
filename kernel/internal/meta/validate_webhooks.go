package meta

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// Webhook bodies, signed messages, freshness, replay, body values and handshakes (contract 0086 §9;
// check_webhook_verify in rangka_validate.py, same codes and messages).

var (
	hookBrace     = regexp.MustCompile(`\{[^{}]*\}`)
	hookKnown     = regexp.MustCompile(`^\{(body\.[^{}]+|header\.[A-Za-z0-9_-]+|request\.(method|url|target|body_sha256_hex)|form\.sorted|auth\.[A-Za-z0-9_]+|timestamp|signature)\}$`)
	hookOne       = regexp.MustCompile(`^\{[^{}]+\}$`)
	hookMaxAge    = regexp.MustCompile(`^[0-9]+(s|m|h)$`)
	hookBodyWord  = regexp.MustCompile(`(^|[^A-Za-z0-9_.])body([^A-Za-z0-9_]|$)`)
	hookRespKnown = regexp.MustCompile(`^\{(query|header|body)\.[^{}]+\}$`)
)

func (v *validator) webhookVerify(d *rk.Doc, c map[string]any) {
	secret, known := map[string]bool{}, map[string]bool{}
	for _, x := range asList(asMap(c["auth"])["fields"]) {
		f := asMap(x)
		if n, ok := f["name"].(string); ok {
			known[n] = true
			if f["secret"] == true {
				secret[n] = true
			}
		}
	}
	for i, x := range asList(c["triggers"]) {
		t := asMap(x)
		if t == nil {
			continue
		}
		where := fmt.Sprintf("triggers/%d", i)
		kind, _ := t["body"].(string)
		if kind == "" {
			kind = "json"
		}
		vraw, hasVerify := t["verify"]
		vf := asMap(vraw)
		if sg := asMap(vf["signature"]); sg != nil {
			v.hookSignature(d, where+"/verify/signature", sg, kind)
		}
		if hasVerify {
			hd, _ := vf["header"].(string)
			fd, _ := vf["field"].(string)
			eq, _ := vf["equals"].(string)
			if hd != "" && eq == "" {
				v.rep.extra("error", d.Path, where+"/verify/header", "verify_field", "verify.header needs equals, the secret auth field it must equal (contract 0086 §7)")
			}
			if eq != "" && hd == "" && fd == "" {
				v.rep.extra("error", d.Path, where+"/verify/equals", "verify_field", "verify.equals needs header or field (contract 0086 §7)")
			}
			if hd != "" && eq != "" && !known[strings.TrimPrefix(eq, "auth.")] {
				v.rep.extra("error", d.Path, where+"/verify/equals", "verify_field", fmt.Sprintf(`verify.equals "%s" is not an auth field of this connector (contract 0086 §7)`, eq))
			}
			if sg := asMap(vf["signature"]); sg != nil {
				h, _ := sg["header"].(string)
				f, _ := sg["field"].(string)
				if h == "" && f == "" {
					v.rep.extra("error", d.Path, where+"/verify/signature", "verify_none", "verify.signature names neither header nor field: there is no signature to check (contract 0086 §3)")
				}
			}
			// a signature that is not a map is no check either, whatever else the block declares (contract 0002,
			// refinement of 28 Nov 2026: the runtime refuses it)
			sgRaw, hasSig := vf["signature"]
			if (hasSig && asMap(sgRaw) == nil) || (asMap(vf["signature"]) == nil && (eq == "" || (hd == "" && fd == ""))) {
				v.rep.extra("error", d.Path, where+"/verify", "verify_none", "verify: names no check, so the kernel refuses every request: add signature, header + equals or field + equals (contract 0086 §7)")
			}
		}
		if _, has := vf["field"]; has {
			eq, _ := vf["equals"].(string)
			if eq == "" {
				v.rep.extra("error", d.Path, where+"/verify/field", "verify_field", "verify.field needs equals, the secret auth field it must equal (contract 0086 §7)")
			} else if !secret[strings.TrimPrefix(eq, "auth.")] {
				v.rep.extra("error", d.Path, where+"/verify/equals", "sign_key_not_secret", fmt.Sprintf(`verify.equals "%s" must name a secret auth field (contract 0086)`, eq))
			}
			if _, h := vf["header"]; h {
				v.rep.extra("error", d.Path, where+"/verify/field", "verify_field", "verify.field and verify.header do not go together (contract 0086 §7)")
			}
		}
		if hs := asMap(t["handshake"]); hs != nil {
			v.hookHandshake(d, where+"/handshake", t, hs, vf)
		}
	}
}

func (v *validator) hookSignature(d *rk.Doc, where string, sg map[string]any, kind string) {
	_, hasMsg := sg["message"]
	if _, cc := sg["concat"]; !cc && sg["alg"] == "md5" {
		v.rep.extra("error", d.Path, where+"/alg", "verify_body_signature", "alg md5 is only a body-field plain hash (concat), never an HMAC (contract 0086 §8)")
	}
	if m, _ := sg["message"].(string); hookHas(m, "{request.url}") {
		v.rep.extra("warn", d.Path, where+"/message", "verify_request_url", "{request.url} signs the site's public address: set system.rk auth.issuer to the https origin the vendor calls, else the request's Host header is used (contract 0086 §3)")
	}
	if _, l := sg["lines"]; hasMsg && l {
		v.rep.extra("error", d.Path, where+"/message", "verify_message", "message and lines do not go together (contract 0086 §3)")
	}
	if _, cc := sg["concat"]; hasMsg && cc {
		v.rep.extra("error", d.Path, where+"/message", "verify_message", "message does not go with concat: a body-field plain hash keeps the rules of contract 0002 (contract 0086 §3)")
	}
	for _, k := range []string{"message", "timestamp", "replay"} {
		s, _ := sg[k].(string)
		for _, ph := range hookBrace.FindAllString(s, -1) {
			switch {
			case !hookKnown.MatchString(ph):
				v.rep.extra("error", d.Path, where+"/"+k, "verify_message", fmt.Sprintf(`unknown placeholder "%s" in %s (contract 0086 §3)`, ph, k))
			case ph == "{form.sorted}" && kind != "form":
				v.rep.extra("error", d.Path, where+"/"+k, "verify_message", "{form.sorted} needs body: form (contract 0086 §3)")
			case strings.HasPrefix(ph, "{body.") && ph != "{body.raw}" && (kind == "text" || kind == "none" || kind == "edi"):
				v.rep.extra("error", d.Path, where+"/"+k, "verify_message", fmt.Sprintf("%s reads a field: body: %s has none (contract 0086 §3)", ph, kind))
			case ph == "{signature}" && k != "replay":
				v.rep.extra("error", d.Path, where+"/"+k, "verify_message", "{signature} is for replay only (contract 0086 §4)")
			case strings.HasPrefix(ph, "{body.") && hookOtherIndex.MatchString(ph):
				v.rep.extra("error", d.Path, where+"/"+k, "verify_message", fmt.Sprintf("%s indexes an item other than 0: a signed list item must be the list's only item (contract 0086 §3)", ph))
			}
		}
	}
	if f, _ := sg["field"].(string); hookOtherIndex.MatchString("{body." + f + "}") {
		v.rep.extra("error", d.Path, where+"/field", "verify_message", fmt.Sprintf("{body.%s} indexes an item other than 0: a signed list item must be the list's only item (contract 0086 §3)", f))
	}
	parseTS := false
	if ps, has := sg["parse"]; has {
		pm := asMap(ps)
		roles := asMap(pm["keys"])
		names := make([]string, 0, len(roles))
		for n := range roles {
			names = append(names, n)
		}
		sort.Strings(names)
		hasSig := false
		for _, n := range names {
			r, _ := roles[n].(string)
			switch r {
			case "signature":
				hasSig = true
			case "timestamp":
				parseTS = true
			default:
				v.rep.extra("error", d.Path, where+"/parse/keys/"+n, "verify_parse", fmt.Sprintf(`parse role "%s" of "%s" is not signature or timestamp (contract 0086 §3)`, pyStr(roles[n]), n))
			}
		}
		if !hasSig {
			v.rep.extra("error", d.Path, where+"/parse", "verify_parse", "parse needs keys with a signature role (contract 0086 §3)")
		}
		for _, k := range []string{"separator", "pair"} {
			if s, ok := pm[k].(string); ok && s == "" {
				v.rep.extra("error", d.Path, where+"/parse/"+k, "verify_parse", "parse separator and pair are not empty (contract 0086 §3)")
			}
		}
		_, pre := sg["prefix"]
		_, fld := sg["field"]
		if pre || fld {
			v.rep.extra("error", d.Path, where+"/parse", "verify_parse", "parse does not go with prefix or field (contract 0086 §3)")
		}
	}
	ts, _ := sg["timestamp"].(string)
	if ts != "" && !hookOne.MatchString(strings.TrimSpace(ts)) {
		v.rep.extra("error", d.Path, where+"/timestamp", "verify_timestamp", "timestamp is exactly one placeholder ({header.X} or {body.<path>}) (contract 0086 §4)")
	}
	if ts != "" && parseTS {
		v.rep.extra("error", d.Path, where+"/timestamp", "verify_timestamp", "the timestamp comes from timestamp: or a parse timestamp role, not both (contract 0086 §4)")
	}
	_, hasMax := sg["max_age"]
	if hasMax {
		// the schema refuses another shape; a well-formed one is checked for its range
		ma, _ := sg["max_age"].(string)
		if dur, err := time.ParseDuration(ma); hookMaxAge.MatchString(ma) && (err != nil || dur < time.Second || dur > 24*time.Hour) {
			v.rep.extra("error", d.Path, where+"/max_age", "verify_timestamp", fmt.Sprintf(`max_age "%s" is a duration from 1s to 24h (contract 0086 §4)`, pyStr(sg["max_age"])))
		}
		if ts == "" && !parseTS {
			v.rep.extra("error", d.Path, where+"/max_age", "verify_timestamp", "max_age needs a timestamp (timestamp: or a parse timestamp role) (contract 0086 §4)")
		} else if !hookCovered(sg, "{timestamp}") {
			v.rep.extra("error", d.Path, where+"/max_age", "verify_timestamp", "max_age needs a signed timestamp: the message must name {timestamp} or the timestamp's placeholder (contract 0086 §4)")
		}
	}
	if _, rp := sg["replay"]; rp && !hasMax {
		v.rep.extra("error", d.Path, where+"/replay", "verify_timestamp", "replay needs max_age: seen values are kept for a bounded time (contract 0086 §4)")
	}
	rs, _ := sg["replay"].(string)
	for _, ph := range hookBrace.FindAllString(rs, -1) {
		if hookKnown.MatchString(ph) && !hookCovered(sg, ph) {
			v.rep.extra("error", d.Path, where+"/replay", "verify_timestamp", fmt.Sprintf(`replay placeholder "%s" is not signed: use {signature} or a value the message signs (contract 0086 §4)`, ph))
		}
	}
}

var (
	hookOtherIndex  = regexp.MustCompile(`\.([1-9][0-9]*|0[0-9]+)(\.|\})`)
	hookRespHeaderR = regexp.MustCompile(`^[Xx]-[A-Za-z0-9-]+$`)
	hookPlaceholder = regexp.MustCompile(`\{[^{}]+\}`)
)

// hookRespHeader is connectors.RespondHeaderAllowed: a custom X- header that does not change how a browser treats
// the answer.
func hookRespHeader(name string) bool {
	if !hookRespHeaderR.MatchString(name) {
		return false
	}
	n := strings.ToLower(name)
	switch n {
	case "x-frame-options", "x-xss-protection", "x-content-type-options", "x-permitted-cross-domain-policies", "x-dns-prefetch-control", "x-download-options", "x-real-ip":
		return false
	}
	return !strings.HasPrefix(n, "x-forwarded-")
}

// hookHas reports whether tpl names ph; header names compare without case (connectors.hasPlaceholder).
func hookHas(tpl, ph string) bool {
	for _, p := range hookPlaceholder.FindAllString(tpl, -1) {
		if p == ph || (strings.HasPrefix(ph, "{header.") && strings.EqualFold(p, ph)) {
			return true
		}
	}
	return false
}

// hookCovered is connectors.Covered: whether a placeholder's value is signed by the signature (contract 0086 §4).
func hookCovered(sg map[string]any, ph string) bool {
	if ph == "{signature}" {
		return true
	}
	msg, _ := sg["message"].(string)
	lines := []string{}
	for _, l := range asList(sg["lines"]) {
		if s, ok := l.(string); ok {
			lines = append(lines, s)
		}
	}
	if ph == "{timestamp}" {
		if hookHas(msg, "{timestamp}") {
			return true
		}
		src, _ := sg["timestamp"].(string)
		src = strings.TrimSpace(src)
		return src != "" && src != "{timestamp}" && hookCovered(sg, src)
	}
	body := strings.HasPrefix(ph, "{body.")
	if _, concat := sg["concat"]; concat {
		return false
	}
	switch {
	case msg != "":
		return hookHas(msg, ph) || (body && hookHas(msg, "{body.raw}"))
	case len(lines) > 0:
		for _, l := range lines {
			if hookHas(l, ph) || (body && hookHas(l, "{request.digest}")) {
				return true
			}
		}
		return false
	}
	return body
}

func (v *validator) hookHandshake(d *rk.Doc, where string, t, hs, vf map[string]any) {
	if t["via"] != "webhook" {
		v.rep.extra("error", d.Path, where, "verify_handshake", "handshake: is for a webhook trigger (contract 0086 §6)")
	}
	signed := hs["signed"] == true
	if m, _ := hs["method"].(string); signed && strings.ToUpper(m) != "POST" {
		v.rep.extra("error", d.Path, where+"/signed", "verify_handshake", "a signed handshake is a POST (contract 0086 §6)")
	}
	if w, _ := hs["when"].(string); !signed && hookBodyWord.MatchString(w) {
		v.rep.extra("error", d.Path, where+"/when", "verify_handshake", "when reads body only with signed: true (contract 0086 §6)")
	}
	resp := asMap(hs["respond"])
	tpls := []string{}
	if b, ok := resp["body"].(string); ok {
		tpls = append(tpls, b)
	}
	hdrs := asMap(resp["headers"])
	hk := make([]string, 0, len(hdrs))
	for k := range hdrs {
		hk = append(hk, k)
	}
	sort.Strings(hk)
	for _, k := range hk {
		if !hookRespHeader(k) {
			v.rep.extra("error", d.Path, where+"/respond/headers/"+k, "verify_handshake", fmt.Sprintf(`respond header "%s" is not allowed: a handshake sets custom X- headers only (contract 0086 §6)`, k))
		}
		if s, ok := hdrs[k].(string); ok {
			tpls = append(tpls, s)
		}
	}
	for _, s := range tpls {
		for _, ph := range hookBrace.FindAllString(s, -1) {
			switch {
			case strings.HasPrefix(ph, "{auth."):
				v.rep.extra("error", d.Path, where+"/respond", "verify_handshake", "a handshake never answers a secret: respond takes no {auth.*} (contract 0086 §6)")
			case !hookRespKnown.MatchString(ph):
				v.rep.extra("error", d.Path, where+"/respond", "verify_handshake", fmt.Sprintf(`unknown placeholder "%s" in respond (contract 0086 §6)`, ph))
			case strings.HasPrefix(ph, "{body.") && !signed:
				v.rep.extra("error", d.Path, where+"/respond", "verify_handshake", "respond reads {body.*} only with signed: true (contract 0086 §6)")
			}
		}
	}
	if _, ch := vf["challenge"]; ch {
		v.rep.extra("error", d.Path, where, "verify_handshake", "a trigger has handshake or verify.challenge, not both (contract 0086 §6)")
	}
}
