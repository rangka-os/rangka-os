package connectors

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A verify: block that declares no usable check refuses every request (contract 0002, refinement of 28 Nov 2026):
// before, a typo or a half-written check fell through and every unauthenticated POST was accepted.
func TestVerifyWithoutACheckRefuses(t *testing.T) {
	rt := &Runtime{}
	raw := []byte(`{}`)
	for name, v := range map[string]map[string]any{
		"null or not a map":     nil,
		"empty":                 {},
		"unknown keys":          {"token_header": "X-Token", "secret": "webhook_token"},
		"typo":                  {"signatur": map[string]any{"header": "X-Sig", "key": "k"}},
		"header alone":          {"header": "X-Token"},
		"header, empty equals":  {"header": "X-Token", "equals": ""},
		"header, equals a list": {"header": "X-Token", "equals": []any{"k"}},
		"equals alone":          {"equals": "webhook_token"},
		"challenge only":        {"challenge": "hub.verify_token == auth.t"},
		"signature a string":    {"signature": "X-Sig"},
		"signature a list":      {"signature": []any{"X-Sig"}},
		"signature null":        {"signature": nil},
		"signature null, token": {"signature": nil, "header": "X-Token", "equals": "webhook_token"},
	} {
		r := httptest.NewRequest("POST", "/x", strings.NewReader(`{}`))
		r.Header.Set("X-Token", "anything")
		r.Header.Set("X-Sig", "anything")
		if res, ok := rt.verify(context.Background(), "o", "c", true, v, newHookReq(r, raw, "json", "", time.Now())); ok || res.Status != 401 {
			t.Fatalf("%s: accepted (%+v)", name, res)
		}
	}
	// a header check with no secret set, or an empty header, is refused before any compare
	r := httptest.NewRequest("POST", "/x", strings.NewReader(`{}`))
	if res, ok := rt.verify(context.Background(), "o", "c", true, map[string]any{"header": "X-Token", "equals": "t"}, newHookReq(r, raw, "json", "", time.Now())); ok || res.Body != "token missing" {
		t.Fatalf("empty header: %v %+v", ok, res)
	}
	r.Header.Set("X-Token", "x")
	if res, ok := rt.verify(context.Background(), "o", "c", true, map[string]any{"header": "X-Token", "equals": "t"}, newHookReq(r, raw, "json", "", time.Now())); ok || res.Body != "connector_needs_auth" {
		t.Fatalf("no secret: %v %+v", ok, res)
	}
}
