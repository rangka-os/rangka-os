package push

import (
	"context"
	"encoding/base64"
	"io/fs"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Review 18.14b H1: no misparse path ever echoes the credentials or a path, in FromEnv's error, Problem() or
// StatusError(); quoted, BOM-prefixed and base64 credentials are accepted.
func TestFromEnvNeverEchoesValues(t *testing.T) {
	good := fcmCredentials(t, "https://oauth2.example/token")
	const marker = "-----BEGIN PRIVATE KEY-----"
	files := map[string]string{"/run/sa.json": good, "/run/notjson": "hello " + marker}
	read := func(p string) ([]byte, error) {
		if v, ok := files[p]; ok {
			return []byte(v), nil
		}
		if p == "/run/locked" {
			return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrPermission}
		}
		return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
	}
	accept := map[string]string{
		"inline":        good,
		"single quotes": "'" + good + "'",
		"double quotes": `"` + good + `"`,
		"bom":           "\ufeff" + good,
		"spaces":        "  \n" + good + "\n ",
		"base64":        base64.StdEncoding.EncodeToString([]byte(good)),
		"base64 url":    base64.RawURLEncoding.EncodeToString([]byte(good)),
		"file":          "/run/sa.json",
		"quoted file":   "'/run/sa.json'",
	}
	for name, v := range accept {
		c, err := FromEnv(func(k string) string { return map[string]string{EnvFCMCredentials: v}[k] }, read)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if s := New(c); !s.FCM() {
			t.Fatalf("%s: fcm off: %s", name, s.FCMErr)
		}
	}
	// broken values, each carrying a private key or a path: the problem names the variable and the kind only
	broken := map[string]string{
		"quote mismatch":  "'" + good,
		"broken base64":   "eyJ" + strings.Repeat("!", 40) + marker,
		"multi-line junk": "type=service_account\n" + marker + "\nMIIEvQIBADANBg",
		"long value":      strings.Repeat("A", 600) + marker,
		"missing file":    "/run/secret-path/sa.json",
		"locked file":     "/run/locked",
		"file not json":   "/run/notjson",
		"bad inline json": `{"private_key":"` + marker + `MIIE`,
	}
	for name, v := range broken {
		c, err := FromEnv(func(k string) string {
			return map[string]string{EnvFCMCredentials: v, EnvVAPIDPrivateFile: "/run/secret-path/vapid"}[k]
		}, read)
		s := New(c)
		outs := []string{s.Problem(), s.StatusError(), s.FCMErr, s.WebPushErr, s.String()}
		if err != nil {
			outs = append(outs, err.Error())
		}
		if s.FCM() || s.FCMErr == "" {
			t.Fatalf("%s: accepted (%q)", name, s.FCMErr)
		}
		for _, o := range outs {
			for _, bit := range []string{marker, "MIIE", "secret-path", "/run/", "service_account", "AAAAAAAAAA"} {
				if strings.Contains(o, bit) {
					t.Fatalf("%s: %q leaks %q", name, o, bit)
				}
			}
		}
		if s.StatusError() != "misconfigured: see the server log" {
			t.Fatalf("%s: status error %q", name, s.StatusError())
		}
	}
	// L1: a broken FCM value leaves a good VAPID configuration on, and the problem is FCM's
	pub, priv := testVAPID(t)
	c, err := FromEnv(func(k string) string {
		return map[string]string{EnvVAPIDPublic: pub, EnvVAPIDPrivate: priv, EnvVAPIDSubject: "mailto:a@b.c", EnvFCMCredentials: "/run/missing"}[k]
	}, read)
	s := New(c)
	if err == nil || !s.WebPush() || s.FCM() || s.WebPushErr != "" || !strings.Contains(s.FCMErr, "not found") || s.StatusError() != "" {
		t.Fatalf("independent transports: %v / %q / %q", err, s.WebPushErr, s.FCMErr)
	}
	if New(Config{}).StatusError() != "not configured" {
		t.Fatal("empty status error")
	}
	// the secrets for the log redactor include the PEM and its body lines
	c, _ = FromEnv(func(k string) string { return map[string]string{EnvFCMCredentials: "/run/sa.json"}[k] }, read)
	vals := strings.Join(c.SecretValues(), "\n")
	if !strings.Contains(vals, marker) || !strings.Contains(vals, "MII") {
		t.Fatal("SecretValues misses the private key")
	}
}

func TestAudienceAndPorts(t *testing.T) {
	for in, want := range map[string]string{
		"https://FCM.googleapis.com/fcm/send/x":     "https://fcm.googleapis.com",
		"https://fcm.googleapis.com:443/fcm/send/x": "https://fcm.googleapis.com",
		"https://127.0.0.1:8443/push":               "https://127.0.0.1:8443",
		"https://[2001:db8::1]/push":                "https://[2001:db8::1]",
	} {
		if got, err := audience(in); err != nil || got != want {
			t.Errorf("%s: %q %v", in, got, err)
		}
	}
	list := DefaultEndpointHosts
	for ep, ok := range map[string]bool{
		"https://fcm.googleapis.com/fcm/send/x":     true,
		"https://fcm.googleapis.com:443/fcm/send/x": true,
		"https://fcm.googleapis.com:22/x":           false,
		"https://fcm.googleapis.com:8443/x":         false,
	} {
		if _, err := endpointURL(ep, list, false); (err == nil) != ok {
			t.Errorf("list %s: %v", ep, err)
		}
	}
	if _, err := endpointURL("https://push.example:8443/x", []string{"push.example:8443"}, false); err != nil {
		t.Errorf("listed port: %v", err)
	}
	if _, err := endpointURL("https://sub.push.example:8443/x", []string{"push.example:8443"}, false); err == nil {
		t.Error("a host:port entry matched a subdomain")
	}
	if _, err := endpointURL("https://anything.example:22/x", nil, true); err == nil {
		t.Error("any host allowed port 22")
	}
	if _, err := endpointURL("https://anything.example/x", nil, true); err != nil {
		t.Errorf("any host, 443: %v", err)
	}
}

func TestAppLink(t *testing.T) {
	for in, want := range map[string]string{
		"/app/#/r/item/ITM-1":   "/app/#/r/item/ITM-1",
		"/app/../x":             "/app/",
		"/app/%2e%2e/x":         "/app/",
		"/app/a/./b?x=1#/r/a/b": "/app/a/b?x=1#/r/a/b",
		"/app/#/approvals":      "/app/#/approvals",
	} {
		if got := NewPayload("t", "b", in, "", "").URL; got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

// FCM sends the title and the link only unless RANGKA_FCM_PAYLOAD=full (review 18.14b I1).
func TestFCMMinimalPayload(t *testing.T) {
	f := newFCMFake(t)
	cred := fcmCredentials(t, f.srv.URL+"/token")
	p := NewPayload("PO-0012 menunggu", "Rp 7.500.000 dari Sari", "/app/#/approvals", "x", "warn")
	for _, full := range []bool{false, true} {
		s := New(Config{FCMCredentials: NewSecret(cred), FCMFull: full})
		s.FCMHTTP, s.FCMBase = f.srv.Client(), f.srv.URL
		if r := s.Send(context.Background(), Device{Kind: KindFCM, Endpoint: "tok"}, p); r.Outcome != Sent {
			t.Fatalf("%+v", r)
		}
		f.mu.Lock()
		n := f.bodies[len(f.bodies)-1]["message"].(map[string]any)["notification"].(map[string]any)
		f.mu.Unlock()
		if n["title"] != p.Title || (n["body"] == p.Body) != full {
			t.Fatalf("full=%v: %v", full, n)
		}
	}
	env := map[string]string{EnvFCMPayload: "full"}
	if c, _ := FromEnv(func(k string) string { return env[k] }, nil); !c.FCMFull {
		t.Fatal("RANGKA_FCM_PAYLOAD=full")
	}
}

// When the tries run out on a 429, the result carries the service's Retry-After for the queue (review 18.14b L2).
func TestResultRetryAfter(t *testing.T) {
	pub, priv := testVAPID(t)
	f := newWebPushFake(t, pub)
	s, _ := webPushService(t, f, pub, priv)
	f.script = []func(http.ResponseWriter){status(429, "Retry-After", "20")}
	r := s.Send(context.Background(), f.device(), Payload{Title: "x", URL: "/app/"})
	if r.Outcome != Failed || r.RetryAfter != 20*time.Second {
		t.Fatalf("%+v", r)
	}
}

func TestKeyID(t *testing.T) {
	pub, priv := testVAPID(t)
	pub2, priv2 := testVAPID(t)
	a := New(Config{VAPIDPublic: pub, VAPIDPrivate: NewSecret(priv), Subject: "mailto:a@b.c"})
	b := New(Config{VAPIDPublic: pub2, VAPIDPrivate: NewSecret(priv2), Subject: "mailto:a@b.c"})
	if len(a.KeyID()) != 16 || a.KeyID() == b.KeyID() || New(Config{}).KeyID() != "" {
		t.Fatalf("%q %q", a.KeyID(), b.KeyID())
	}
}
