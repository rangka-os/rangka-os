package push

import (
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func testVAPID(t *testing.T) (pub, priv string) {
	t.Helper()
	pub, priv, err := GenerateVAPID()
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

// verifyVAPID checks an Authorization header the way a push service does (RFC 8292 §2, §3) and returns the claims.
func verifyVAPID(t *testing.T, h, wantPub string) map[string]any {
	t.Helper()
	rest, ok := strings.CutPrefix(h, "vapid t=")
	if !ok {
		t.Fatalf("authorization %q", h)
	}
	tok, k, ok := strings.Cut(rest, ", k=")
	if !ok || k != wantPub {
		t.Fatalf("k=%q, want %q", k, wantPub)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("jwt %q", tok)
	}
	hdr, _ := base64.RawURLEncoding.DecodeString(parts[0])
	if string(hdr) != `{"typ":"JWT","alg":"ES256"}` {
		t.Fatalf("header %s", hdr)
	}
	pk, _ := base64.RawURLEncoding.DecodeString(k)
	x, y := elliptic.Unmarshal(elliptic.P256(), pk) //nolint:staticcheck // the test only reads a known-good point
	key := &ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	if len(sig) != 64 {
		t.Fatalf("signature is %d bytes, want r||s 64", len(sig))
	}
	hsh := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(key, hsh[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("ES256 signature does not verify")
	}
	cb, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims map[string]any
	if err := json.Unmarshal(cb, &claims); err != nil {
		t.Fatal(err)
	}
	return claims
}

func TestVAPIDKeysAndJWT(t *testing.T) {
	pub, priv := testVAPID(t)
	v, err := newVAPID(pub, NewSecret(priv), "mailto:ops@kopisenja.id")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	h, err := v.authorization("https://fcm.googleapis.com/fcm/send/abc:def?x=1", now)
	if err != nil {
		t.Fatal(err)
	}
	c := verifyVAPID(t, h, pub)
	if c["aud"] != "https://fcm.googleapis.com" || c["sub"] != "mailto:ops@kopisenja.id" || c["exp"] != float64(now.Add(12*time.Hour).Unix()) {
		t.Fatalf("claims %v", c)
	}
	// a public key of another pair, a bad subject, a short key: refused with the variable's name, never the key
	pub2, _ := testVAPID(t)
	for name, tc := range map[string][3]string{
		"mismatch":   {pub2, priv, "mailto:a@b.c"},
		"subject":    {pub, priv, "ops@kopisenja.id"},
		"no subject": {pub, priv, ""},
		"short":      {pub, priv[:20], "mailto:a@b.c"},
		"http":       {pub, priv, "http://kopisenja.id"},
	} {
		_, err := newVAPID(tc[0], NewSecret(tc[1]), tc[2])
		if err == nil {
			t.Errorf("%s accepted", name)
		} else if strings.Contains(err.Error(), priv) {
			t.Errorf("%s: error quotes the key: %v", name, err)
		}
	}
}

func TestSecretMasking(t *testing.T) {
	pub, priv := testVAPID(t)
	cred := fcmCredentials(t, "https://oauth2.example/token")
	cfg := Config{VAPIDPublic: pub, VAPIDPrivate: NewSecret(priv), Subject: "mailto:a@b.c", FCMCredentials: NewSecret(cred)}
	s := New(cfg)
	if !s.WebPush() || !s.FCM() {
		t.Fatalf("not configured: %s / %s", s.WebPushErr, s.FCMErr)
	}
	s.fcm.token = NewSecret("ya29.cached-access-token")
	type holder struct {
		C Config
		S Secret
		P *Service
		V *vapid
		F *fcmClient
	}
	h := holder{C: cfg, S: cfg.VAPIDPrivate, P: s, V: s.vapid, F: s.fcm}
	js, _ := json.Marshal(map[string]any{"s": cfg.VAPIDPrivate, "c": cfg.FCMCredentials})
	outs := []string{string(js)}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%T %v"} {
		outs = append(outs, fmt.Sprintf(verb, h), fmt.Sprintf(verb, &h), fmt.Sprintf(verb, cfg), fmt.Sprintf(verb, cfg.VAPIDPrivate),
			fmt.Sprintf(verb, s), fmt.Sprintf(verb, s.vapid), fmt.Sprintf(verb, s.fcm), fmt.Sprintf(verb, []any{cfg, s}))
	}
	d, _ := decodeKey(priv)
	secretBits := []string{priv, "PRIVATE KEY", "ya29.cached", fmt.Sprintf("%x", d), fmt.Sprintf("%X", d), new(big.Int).SetBytes(d).String()}
	for _, o := range outs {
		for _, bit := range secretBits {
			if strings.Contains(o, bit) {
				t.Fatalf("printed a secret (%q) in %q", bit, o)
			}
		}
	}
	if NewSecret("").String() != "" || cfg.VAPIDPrivate.String() != "***" || cfg.VAPIDPrivate.Reveal() != priv {
		t.Fatal("secret accessors")
	}
}

func TestFromEnv(t *testing.T) {
	files := map[string]string{"/run/vapid": "  priv-from-file\n", "/run/sa.json": `{"client_email":"x"}`}
	read := func(p string) ([]byte, error) {
		if v, ok := files[p]; ok {
			return []byte(v), nil
		}
		return nil, errors.New("no such file")
	}
	env := map[string]string{EnvVAPIDPublic: " pub ", EnvVAPIDPrivateFile: "/run/vapid", EnvVAPIDSubject: "mailto:a@b.c",
		EnvFCMCredentials: "/run/sa.json", EnvEndpointHosts: "Push.Example., fcm.googleapis.com"}
	c, err := FromEnv(func(k string) string { return env[k] }, read)
	if err != nil {
		t.Fatal(err)
	}
	if c.VAPIDPublic != "pub" || c.VAPIDPrivate.Reveal() != "priv-from-file" || c.FCMCredentials.Reveal() != `{"client_email":"x"}` ||
		c.CredentialsFile != "/run/sa.json" || strings.Join(c.Hosts(), ",") != "push.example,fcm.googleapis.com" {
		t.Fatalf("config %+v / %q", c, c.VAPIDPrivate.Reveal())
	}
	env[EnvFCMCredentials], env[EnvEndpointHosts] = `{"inline":true}`, "any"
	if c, _ = FromEnv(func(k string) string { return env[k] }, read); c.FCMCredentials.Reveal() != `{"inline":true}` || c.Hosts() != nil || !c.AnyHost {
		t.Fatalf("inline / any: %+v", c)
	}
	env[EnvVAPIDPrivateFile] = "/missing"
	if _, err := FromEnv(func(k string) string { return env[k] }, read); err == nil || !strings.Contains(err.Error(), EnvVAPIDPrivateFile) {
		t.Fatalf("missing file: %v", err)
	}
	if c, _ := FromEnv(func(string) string { return "" }, read); strings.Join(c.Hosts(), ",") != strings.Join(DefaultEndpointHosts, ",") {
		t.Fatalf("default hosts %v", c.Hosts())
	}
	// nothing configured: off, and the status says what to set
	s := New(Config{})
	if s.Configured() || !strings.Contains(s.Problem(), EnvVAPIDPublic) || !strings.Contains(s.Problem(), "rangka push keys") {
		t.Fatalf("empty: %v %q", s.Configured(), s.Problem())
	}
	// a broken value: that transport is off with the reason
	s = New(Config{VAPIDPublic: "x", Subject: "mailto:a@b.c", FCMCredentials: NewSecret("not json")})
	if s.Configured() || s.WebPushErr == "" || s.FCMErr == "" || !strings.Contains(s.Problem(), "fcm:") {
		t.Fatalf("broken: %q / %q", s.WebPushErr, s.FCMErr)
	}
}

func TestPayloadTruncation(t *testing.T) {
	p := NewPayload("  "+strings.Repeat("Judul ", 30), strings.Repeat("é", 400), "https://evil.example/x", strings.Repeat("k", 100), "high")
	if utf8.RuneCountInString(p.Title) != MaxTitle || !strings.HasSuffix(p.Title, "…") || utf8.RuneCountInString(p.Body) != MaxBody {
		t.Fatalf("title %q body %d runes", p.Title, utf8.RuneCountInString(p.Body))
	}
	if p.URL != "/app/" || len(p.Tag) != MaxTag {
		t.Fatalf("url %q tag %d", p.URL, len(p.Tag))
	}
	for _, bad := range []string{"//evil.example/app/", "/app/\\evil", "javascript:alert(1)", "/other"} {
		if NewPayload("t", "b", bad, "", "").URL != "/app/" {
			t.Errorf("link %q kept", bad)
		}
	}
	if NewPayload("t", "b", "/app/#/r/item/ITM-1", "", "").URL != "/app/#/r/item/ITM-1" {
		t.Fatal("an app link was dropped")
	}
	// over the byte limit: the body goes first, on a rune boundary, and url/tag/severity stay whole
	big := Payload{Title: "T", Body: strings.Repeat("日本", 2000), URL: "/app/#/approvals", Tag: "tag-1", Severity: "warn"}
	b, out, ok := big.Encode(MaxPlaintext)
	if !ok || len(b) > MaxPlaintext || !utf8.ValidString(out.Body) || !strings.HasSuffix(out.Body, "…") || out.URL != big.URL || out.Tag != "tag-1" || out.Title != "T" {
		t.Fatalf("encode: %d bytes ok=%v %+v", len(b), ok, out.URL)
	}
	var back Payload
	if err := json.Unmarshal(b, &back); err != nil || back.Body != out.Body {
		t.Fatalf("json: %v", err)
	}
	// a title that alone is too long is cut once the body is empty
	b, out, ok = Payload{Title: strings.Repeat("<", 200), Body: "x", URL: "/app/"}.Encode(300)
	if !ok || len(b) > 300 || out.Body != "" || out.Title == "" {
		t.Fatalf("title cut: %d %+v", len(b), out)
	}
	if _, _, ok := (Payload{URL: strings.Repeat("u", 400)}).Encode(100); ok {
		t.Fatal("a payload that cannot fit reported ok")
	}
	if Topic("") != "" || len(Topic("site.x:run:1")) != 32 || Topic("a") == Topic("b") {
		t.Fatal("topic")
	}
}

func TestCheckEndpoint(t *testing.T) {
	s := New(Config{})
	s.Allowed = func(ip net.IP) bool { return !ip.IsLoopback() && !ip.IsPrivate() }
	s.Lookup = func(_ context.Context, h string) ([]net.IP, error) {
		switch h {
		case "fcm.googleapis.com":
			return []net.IP{net.ParseIP("142.250.4.95")}, nil
		case "rebind.fcm.googleapis.com":
			return []net.IP{net.ParseIP("142.250.4.95"), net.ParseIP("10.0.0.5")}, nil
		}
		return nil, errors.New("nxdomain")
	}
	ctx := context.Background()
	if err := s.CheckEndpoint(ctx, "https://fcm.googleapis.com/fcm/send/abc"); err != nil {
		t.Fatal(err)
	}
	for name, ep := range map[string]string{
		"http":          "http://fcm.googleapis.com/fcm/send/abc",
		"userinfo":      "https://u:p@fcm.googleapis.com/x",
		"fragment":      "https://fcm.googleapis.com/x#y",
		"unknown host":  "https://push.evil.example/x",
		"suffix trick":  "https://evilfcm.googleapis.com.evil.example/x",
		"private addr":  "https://rebind.fcm.googleapis.com/x",
		"no dns":        "https://nx.fcm.googleapis.com/x",
		"too long":      "https://fcm.googleapis.com/" + strings.Repeat("a", MaxEndpoint),
		"empty":         "",
		"not a url":     "fcm.googleapis.com/x",
		"metadata ip":   "https://169.254.169.254/latest",
		"space":         "https://fcm.googleapis.com/a b",
		"backslash":     "https://fcm.googleapis.com\\@evil/",
		"opaque scheme": "https:fcm.googleapis.com",
	} {
		if err := s.CheckEndpoint(ctx, ep); !errors.Is(err, ErrBadEndpoint) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// with the list switched off, only the address check stays
	s.cfg.AnyHost = true
	if err := s.CheckEndpoint(ctx, "https://203.0.113.9/push"); err != nil {
		t.Fatalf("any host, public ip: %v", err)
	}
	if err := s.CheckEndpoint(ctx, "https://127.0.0.1/push"); !errors.Is(err, ErrBadEndpoint) {
		t.Fatalf("any host, loopback: %v", err)
	}
	if CheckToken("") == nil || CheckToken("a b") == nil || CheckToken(strings.Repeat("a", 4097)) == nil || CheckToken("dGVzdA:APA91b-x_y") != nil {
		t.Fatal("CheckToken")
	}
}

// webPushFake is a push service: it checks VAPID, decrypts with the subscriber's key, and answers from a script.
type webPushFake struct {
	t      *testing.T
	srv    *httptest.Server
	ua     *ecdh.PrivateKey
	auth   []byte
	pub    string
	mu     sync.Mutex
	got    []Payload
	hdrs   []http.Header
	script []func(w http.ResponseWriter) // one per request, the last repeats
	n      atomic.Int32
}

func newWebPushFake(t *testing.T, vapidPub string) *webPushFake {
	f := &webPushFake{t: t, pub: vapidPub, auth: make([]byte, 16)}
	f.ua, _ = ecdh.P256().GenerateKey(rand.Reader)
	rand.Read(f.auth)
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(f.n.Add(1)) - 1
		claims := verifyVAPID(t, r.Header.Get("Authorization"), f.pub)
		if claims["aud"] != f.srv.URL {
			t.Errorf("aud %v, want %s", claims["aud"], f.srv.URL)
		}
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("Content-Encoding") != "aes128gcm" || r.Header.Get("TTL") != "86400" || len(body) > MaxEncrypted {
			t.Errorf("headers %v, %d bytes", r.Header, len(body))
		}
		var p Payload
		if err := json.Unmarshal(decrypt(t, body, f.ua, f.auth), &p); err != nil {
			t.Error(err)
		}
		f.mu.Lock()
		f.got, f.hdrs = append(f.got, p), append(f.hdrs, r.Header.Clone())
		f.mu.Unlock()
		if len(f.script) == 0 {
			w.WriteHeader(http.StatusCreated)
			return
		}
		if i >= len(f.script) {
			i = len(f.script) - 1
		}
		f.script[i](w)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *webPushFake) device() Device {
	return Device{ID: "psh_1", Kind: KindWebPush, Endpoint: f.srv.URL + "/push/sub-1", P256dh: f.ua.PublicKey().Bytes(), Auth: f.auth}
}

func status(code int, hdr ...string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		for i := 0; i+1 < len(hdr); i += 2 {
			w.Header().Set(hdr[i], hdr[i+1])
		}
		w.WriteHeader(code)
	}
}

func webPushService(t *testing.T, f *webPushFake, pub, priv string) (*Service, *[]time.Duration) {
	host := strings.TrimPrefix(f.srv.URL, "https://") // 127.0.0.1:<port>: a port other than 443 must be listed
	s := New(Config{VAPIDPublic: pub, VAPIDPrivate: NewSecret(priv), Subject: "mailto:ops@kopisenja.id", EndpointHosts: []string{host}})
	if !s.WebPush() {
		t.Fatal(s.WebPushErr)
	}
	s.PushHTTP = f.srv.Client()
	var waits []time.Duration
	s.Sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	return s, &waits
}

func TestWebPushSend(t *testing.T) {
	pub, priv := testVAPID(t)
	f := newWebPushFake(t, pub)
	s, waits := webPushService(t, f, pub, priv)
	ctx := context.Background()
	p := NewPayload("Stok minus", "Gula aren tinggal -3.", "/app/#/r/item/GULA", "site.stok:run1:0", "high")
	if r := s.Send(ctx, f.device(), p); r.Outcome != Sent || r.Tries != 1 {
		t.Fatalf("send: %+v", r)
	}
	if f.got[0] != p || f.hdrs[0].Get("Urgency") != "high" || f.hdrs[0].Get("Topic") != Topic(p.Tag) {
		t.Fatalf("delivered %+v %v", f.got[0], f.hdrs[0])
	}

	// 410 and 404: the subscription is gone, no retry
	for _, code := range []int{http.StatusGone, http.StatusNotFound} {
		f.n.Store(0)
		f.script = []func(http.ResponseWriter){status(code)}
		if r := s.Send(ctx, f.device(), p); r.Outcome != Gone || r.Status != code || r.Tries != 1 {
			t.Fatalf("%d: %+v", code, r)
		}
	}
	// 429 with Retry-After, then 503 without, then 201: three tries, the service's wait then backoff
	f.n.Store(0)
	*waits = nil
	f.script = []func(http.ResponseWriter){status(429, "Retry-After", "7"), status(503), status(201)}
	if r := s.Send(ctx, f.device(), p); r.Outcome != Sent || r.Tries != 3 {
		t.Fatalf("retried: %+v", r)
	}
	if len(*waits) != 2 || (*waits)[0] != 7*time.Second || (*waits)[1] < 2*time.Second || (*waits)[1] > 2500*time.Millisecond {
		t.Fatalf("waits %v", *waits)
	}
	// always 500: bounded at MaxTries, failed (retryable)
	f.n.Store(0)
	*waits = nil
	f.script = []func(http.ResponseWriter){status(500)}
	if r := s.Send(ctx, f.device(), p); r.Outcome != Failed || r.Tries != MaxTries || int(f.n.Load()) != MaxTries {
		t.Fatalf("bounded: %+v after %d requests", r, f.n.Load())
	}
	// a Retry-After past 30 s ends the tries at once; an HTTP date counts too
	f.n.Store(0)
	f.script = []func(http.ResponseWriter){status(429, "Retry-After", "3600")}
	if r := s.Send(ctx, f.device(), p); r.Outcome != Failed || r.Tries != 1 || !strings.Contains(r.Code, "Retry-After") {
		t.Fatalf("long retry-after: %+v", r)
	}
	now := time.Now()
	s.Now = func() time.Time { return now }
	f.n.Store(0)
	*waits = nil
	f.script = []func(http.ResponseWriter){status(503, "Retry-After", now.Add(5*time.Second).UTC().Format(http.TimeFormat)), status(201)}
	if r := s.Send(ctx, f.device(), p); r.Outcome != Sent || len(*waits) != 1 || (*waits)[0] < 4*time.Second || (*waits)[0] > 6*time.Second {
		t.Fatalf("date retry-after: %+v %v", r, *waits)
	}
	// 413 and 400 are about this endpoint: refused, no retry
	for _, code := range []int{http.StatusRequestEntityTooLarge, http.StatusBadRequest} {
		f.n.Store(0)
		f.script = []func(http.ResponseWriter){status(code)}
		if r := s.Send(ctx, f.device(), p); r.Outcome != Refused || r.Tries != 1 {
			t.Fatalf("%d: %+v", code, r)
		}
	}
	// a 401 or 403 (RFC 8292: the VAPID authorization is refused, by a mismatched subscription or the kernel's own
	// JWT) is a refusal, never gone, and alone never the transport's health (re-review 2 R1)
	f.n.Store(0)
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		f.script = []func(http.ResponseWriter){status(code)}
		if r := s.Send(ctx, f.device(), p); r.Outcome != Refused || r.Code != CodeVAPIDRefused || r.Tries != 1 || !s.Healthy(KindWebPush) {
			t.Fatalf("%d: %+v healthy=%v", code, r, s.Healthy(KindWebPush))
		}
	}
	f.script = nil
	if r := s.Send(ctx, f.device(), p); r.Outcome != Sent || !s.Healthy(KindWebPush) {
		t.Fatalf("after: %+v", r)
	}
	// a redirect is never followed
	f.n.Store(0)
	f.script = []func(http.ResponseWriter){status(http.StatusTemporaryRedirect, "Location", "https://169.254.169.254/")}
	s.PushHTTP.CheckRedirect = NoRedirect
	if r := s.Send(ctx, f.device(), p); r.Outcome != Refused || f.n.Load() != 1 {
		t.Fatalf("redirect: %+v", r)
	}
	// a host the operator took off the list: unavailable (the device stays) and no request
	s.cfg.EndpointHosts = []string{"fcm.googleapis.com"}
	f.n.Store(0)
	if r := s.Send(ctx, f.device(), p); r.Outcome != Unavailable || r.Code != "endpoint_host" || f.n.Load() != 0 {
		t.Fatalf("host list: %+v", r)
	}
	// web push off while the job runs: unavailable, never refused
	if r := New(Config{}).Send(ctx, f.device(), p); r.Outcome != Unavailable || r.Code != "webpush_off" {
		t.Fatalf("off: %+v", r)
	}
}

// fcmCredentials is a service account JSON with a fresh RSA key and the given token URI.
func fcmCredentials(t *testing.T, tokenURI string) string {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	b, _ := json.Marshal(map[string]string{"type": "service_account", "project_id": "kopi-senja-app", "private_key_id": "kid-1",
		"private_key": pemKey, "client_email": "rangka@kopi-senja-app.iam.gserviceaccount.com", "token_uri": tokenURI})
	return string(b)
}

// fcmFake is Google's token endpoint and FCM's send endpoint.
type fcmFake struct {
	srv       *httptest.Server
	tokens    atomic.Int32
	sends     atomic.Int32
	mu        sync.Mutex
	bodies    []map[string]any
	auths     []string
	sendReply []func(w http.ResponseWriter)
	expiresIn int
}

func newFCMFake(t *testing.T) *fcmFake {
	f := &fcmFake{expiresIn: 3600}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			r.ParseForm()
			parts := strings.Split(r.Form.Get("assertion"), ".")
			if r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" || len(parts) != 3 {
				t.Errorf("token request %v", r.Form)
			}
			cb, _ := base64.RawURLEncoding.DecodeString(parts[1])
			var c map[string]any
			json.Unmarshal(cb, &c)
			if c["scope"] != fcmScope || c["aud"] != f.srv.URL+"/token" || c["iss"] != "rangka@kopi-senja-app.iam.gserviceaccount.com" {
				t.Errorf("assertion claims %v", c)
			}
			n := f.tokens.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"access_token": fmt.Sprintf("ya29.token-%d", n), "expires_in": f.expiresIn, "token_type": "Bearer"})
		case r.URL.Path == "/v1/projects/kopi-senja-app/messages:send":
			i := int(f.sends.Add(1)) - 1
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			f.bodies, f.auths = append(f.bodies, body), append(f.auths, r.Header.Get("Authorization"))
			f.mu.Unlock()
			if len(f.sendReply) == 0 {
				w.Write([]byte(`{"name":"projects/kopi-senja-app/messages/1"}`))
				return
			}
			if i >= len(f.sendReply) {
				i = len(f.sendReply) - 1
			}
			f.sendReply[i](w)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func fcmReply(code int, body string, hdr ...string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		for i := 0; i+1 < len(hdr); i += 2 {
			w.Header().Set(hdr[i], hdr[i+1])
		}
		w.WriteHeader(code)
		w.Write([]byte(body))
	}
}

func TestFCMTokenAndSend(t *testing.T) {
	f := newFCMFake(t)
	s := New(Config{FCMCredentials: NewSecret(fcmCredentials(t, f.srv.URL+"/token"))})
	if !s.FCM() || s.WebPush() {
		t.Fatalf("fcm: %s", s.FCMErr)
	}
	s.FCMHTTP, s.FCMBase = f.srv.Client(), f.srv.URL
	now := time.Unix(1_800_000_000, 0)
	s.Now = func() time.Time { return now }
	var waits []time.Duration
	s.Sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	ctx := context.Background()
	d := Device{ID: "psh_2", Kind: KindFCM, Endpoint: "fcm-token-abc"}
	p := NewPayload("PO-0012 menunggu persetujuanmu", "Rp 7.500.000", "/app/#/approvals", "kernel.approval.requested:apr_1", "high")
	for i := 0; i < 3; i++ {
		if r := s.Send(ctx, d, p); r.Outcome != Sent {
			t.Fatalf("send %d: %+v", i, r)
		}
	}
	// one token for all three sends (cached until a minute before expiry)
	if f.tokens.Load() != 1 || f.auths[2] != "Bearer ya29.token-1" {
		t.Fatalf("tokens %d, auth %q", f.tokens.Load(), f.auths[2])
	}
	msg := f.bodies[0]["message"].(map[string]any)
	if msg["token"] != "fcm-token-abc" || msg["notification"].(map[string]any)["title"] != p.Title ||
		msg["data"].(map[string]any)["url"] != "/app/#/approvals" || msg["android"].(map[string]any)["priority"] != "high" {
		t.Fatalf("message %v", msg)
	}
	// 59 minutes later the token is within a minute of expiry: a new one
	now = now.Add(59*time.Minute + time.Second)
	s.Send(ctx, d, p)
	if f.tokens.Load() != 2 {
		t.Fatalf("expiry: %d tokens", f.tokens.Load())
	}
	// a 401: the cached token is dropped and the send tried once more with a fresh one
	f.sends.Store(0)
	f.sendReply = []func(http.ResponseWriter){fcmReply(401, `{"error":{"code":401,"status":"UNAUTHENTICATED"}}`), fcmReply(200, `{}`)}
	if r := s.Send(ctx, d, p); r.Outcome != Sent || f.tokens.Load() != 3 {
		t.Fatalf("401: %+v, %d tokens", r, f.tokens.Load())
	}
	// dead tokens: UNREGISTERED, SENDER_ID_MISMATCH, INVALID_ARGUMENT about the token
	dead := map[string]string{
		"unregistered": `{"error":{"code":404,"status":"NOT_FOUND","message":"Requested entity was not found.","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"UNREGISTERED"}]}}`,
		"sender":       `{"error":{"code":403,"status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"SENDER_ID_MISMATCH"}]}}`,
		"bad token":    `{"error":{"code":400,"status":"INVALID_ARGUMENT","message":"The registration token is not a valid FCM registration token","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"INVALID_ARGUMENT"}]}}`,
		"token field":  `{"error":{"code":400,"status":"INVALID_ARGUMENT","message":"Invalid value","details":[{"@type":"type.googleapis.com/google.rpc.BadRequest","fieldViolations":[{"field":"message.token","description":"Invalid registration token"}]}]}}`,
	}
	for name, body := range dead {
		f.sends.Store(0)
		f.sendReply = []func(http.ResponseWriter){fcmReply(400, body)}
		if r := s.Send(ctx, d, p); r.Outcome != Gone || r.Tries != 1 {
			t.Fatalf("%s: %+v", name, r)
		}
	}
	// project-level answers keep the token and are not counted against it: INVALID_ARGUMENT about the payload,
	// a bare 404 (a wrong project), 403 PERMISSION_DENIED / THIRD_PARTY_AUTH_ERROR, a 401 after a fresh token
	for name, rep := range map[string][]func(http.ResponseWriter){
		"payload":   {fcmReply(400, `{"error":{"code":400,"status":"INVALID_ARGUMENT","message":"Invalid JSON payload","details":[{"@type":"type.googleapis.com/google.rpc.BadRequest","fieldViolations":[{"field":"message.data"}]}]}}`)},
		"bare 404":  {fcmReply(404, `{"error":{"code":404,"message":"Requested entity was not found.","status":"NOT_FOUND"}}`)},
		"403":       {fcmReply(403, `{"error":{"code":403,"status":"PERMISSION_DENIED","message":"SenderId mismatch? no: permission denied"}}`)},
		"auth":      {fcmReply(401, `{"error":{"code":401,"status":"UNAUTHENTICATED","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"THIRD_PARTY_AUTH_ERROR"}]}}`)},
		"401 twice": {fcmReply(401, `{"error":{"code":401,"status":"UNAUTHENTICATED"}}`)},
	} {
		f.sends.Store(0)
		f.sendReply = rep
		if r := s.Send(ctx, d, p); r.Outcome != Unavailable {
			t.Fatalf("%s: %+v", name, r)
		}
		if s.Healthy(KindFCM) {
			t.Fatalf("%s: fcm still healthy", name)
		}
	}
	f.sendReply = nil
	if r := s.Send(ctx, d, p); r.Outcome != Sent || !s.Healthy(KindFCM) {
		t.Fatalf("recovered: %+v", r)
	}
	// QUOTA_EXCEEDED 429 with Retry-After, then UNAVAILABLE 503, then success
	f.sends.Store(0)
	waits = nil
	f.sendReply = []func(http.ResponseWriter){
		fcmReply(429, `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.firebase.fcm.v1.FcmError","errorCode":"QUOTA_EXCEEDED"}]}}`, "Retry-After", "2"),
		fcmReply(503, `{"error":{"code":503,"status":"UNAVAILABLE"}}`), fcmReply(200, `{}`)}
	if r := s.Send(ctx, d, p); r.Outcome != Sent || r.Tries != 3 || len(waits) != 2 || waits[0] != 2*time.Second {
		t.Fatalf("retries: %+v %v", r, waits)
	}
	// always 500: bounded
	f.sends.Store(0)
	f.sendReply = []func(http.ResponseWriter){fcmReply(500, `{"error":{"code":500,"status":"INTERNAL"}}`)}
	if r := s.Send(ctx, d, p); r.Outcome != Failed || f.sends.Load() != MaxTries {
		t.Fatalf("bounded: %+v %d", r, f.sends.Load())
	}
}

func TestFCMTokenRefused(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		w.Write([]byte(`{"error":"invalid_grant","error_description":"Invalid JWT Signature."}`))
	}))
	defer srv.Close()
	s := New(Config{FCMCredentials: NewSecret(fcmCredentials(t, srv.URL+"/token"))})
	s.FCMHTTP, s.FCMBase = srv.Client(), srv.URL
	r := s.Send(context.Background(), Device{Kind: KindFCM, Endpoint: "tok"}, NewPayload("t", "b", "", "", ""))
	if r.Outcome != Unavailable || r.Code != "token:invalid_grant" {
		t.Fatalf("%+v", r)
	}
	// credentials whose token_uri is not https are refused at start
	if s := New(Config{FCMCredentials: NewSecret(fcmCredentials(t, "http://169.254.169.254/token"))}); s.FCM() || !strings.Contains(s.FCMErr, "token_uri") {
		t.Fatalf("http token_uri: %q", s.FCMErr)
	}
	if s := New(Config{FCMCredentials: NewSecret(`{"client_email":"a","private_key":"-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n","project_id":"p"}`)}); s.FCM() {
		t.Fatal("a broken key parsed")
	}
}

func TestEgressRefusalIsFinal(t *testing.T) {
	pub, priv := testVAPID(t)
	s := New(Config{VAPIDPublic: pub, VAPIDPrivate: NewSecret(priv), Subject: "mailto:a@b.c", AnyHost: true})
	s.PushHTTP = &http.Client{Transport: refuser{}}
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	r := s.Send(context.Background(), Device{Kind: KindWebPush, Endpoint: "https://10.0.0.5/push", P256dh: ua.PublicKey().Bytes(), Auth: make([]byte, 16)}, Payload{Title: "x", URL: "/app/"})
	if r.Outcome != Refused || r.Code != "egress_refused" || r.Tries != 1 {
		t.Fatalf("%+v", r)
	}
}

// Re-review N2: an egress refusal of a listed push service or of FCM is the kernel's side (DNS or policy changed):
// unavailable, the device is kept. Only with the host list off (above) is it the device's.
func TestEgressRefusalOperatorSide(t *testing.T) {
	pub, priv := testVAPID(t)
	s := New(Config{VAPIDPublic: pub, VAPIDPrivate: NewSecret(priv), Subject: "mailto:a@b.c", EndpointHosts: []string{"fcm.googleapis.com"}})
	s.PushHTTP = &http.Client{Transport: refuser{}}
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	r := s.Send(context.Background(), Device{Kind: KindWebPush, Endpoint: "https://fcm.googleapis.com/fcm/send/x", P256dh: ua.PublicKey().Bytes(), Auth: make([]byte, 16)}, Payload{Title: "x", URL: "/app/"})
	if r.Outcome != Unavailable || r.Code != "egress_refused" {
		t.Fatalf("web push, listed host: %+v", r)
	}
	f := New(Config{FCMCredentials: NewSecret(fcmCredentials(t, "https://oauth2.example/token"))})
	f.FCMHTTP = &http.Client{Transport: refuser{}}
	if r := f.Send(context.Background(), Device{Kind: KindFCM, Endpoint: "tok"}, Payload{Title: "x", URL: "/app/"}); r.Outcome != Unavailable || r.Code != "egress_refused" {
		t.Fatalf("fcm token endpoint: %+v", r)
	}
	f.fcm.token, f.fcm.expires = NewSecret("ya29.x"), time.Now().Add(time.Hour)
	if r := f.Send(context.Background(), Device{Kind: KindFCM, Endpoint: "tok"}, Payload{Title: "x", URL: "/app/"}); r.Outcome != Unavailable || r.Code != "egress_refused" {
		t.Fatalf("fcm send: %+v", r)
	}
}

type refuser struct{}

func (refuser) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, errors.New("egress_refused: 10.0.0.5 is not a public address")
}

// Re-review 2 R1, re-review 3 S1-S3: per push-service host, one member's refusals never mark it down; a second
// member's within the window do, until a delivery to that host (deliveries elsewhere do not count); refusals older
// than the window do not count; a host's log lines are spaced VAPIDLogEvery apart.
func TestNoteVAPIDRefused(t *testing.T) {
	pub, priv := testVAPID(t)
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	var logs []string
	s := New(Config{VAPIDPublic: pub, VAPIDPrivate: NewSecret(priv), Subject: "mailto:a@b.c"})
	s.Now = func() time.Time { return now }
	s.Log = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	const apple, chrome = "web.push.apple.com", "fcm.googleapis.com"
	for i := 0; i < 5; i++ {
		if s.NoteVAPIDRefused(apple, "1") || !s.Healthy(KindWebPush) {
			t.Fatal("one member marked the host down")
		}
	}
	if s.NoteVAPIDRefused(chrome, "2") {
		t.Fatal("members on different hosts counted together")
	}
	now = now.Add(VAPIDRefusedWindow + time.Minute)
	if s.NoteVAPIDRefused(apple, "2") || !s.Healthy(KindWebPush) {
		t.Fatal("a refusal outside the window counted")
	}
	now = now.Add(time.Minute)
	if !s.NoteVAPIDRefused(apple, "3") || s.Healthy(KindWebPush) || fmt.Sprint(s.VAPIDDownHosts()) != "["+apple+"]" {
		t.Fatalf("two members on one host within the window: healthy=%v down=%v", s.Healthy(KindWebPush), s.VAPIDDownHosts())
	}
	if len(logs) != 1 || !strings.Contains(logs[0], apple) || !strings.Contains(logs[0], "RANGKA_VAPID_SUBJECT") || strings.Contains(logs[0], priv) {
		t.Fatalf("log: %v", logs)
	}
	// a delivery to another host changes nothing for this one
	s.vapidDelivered(chrome)
	if !s.NoteVAPIDRefused(apple, "4") || s.Healthy(KindWebPush) {
		t.Fatal("a delivery elsewhere cleared the host")
	}
	// a delivery to the host clears it; flipping again within VAPIDLogEvery logs nothing more
	s.vapidDelivered(apple)
	if !s.Healthy(KindWebPush) || len(s.VAPIDDownHosts()) != 0 || s.NoteVAPIDRefused(apple, "5") {
		t.Fatal("a delivery to the host did not clear it and start the count again")
	}
	if !s.NoteVAPIDRefused(apple, "6") || len(logs) != 1 {
		t.Fatalf("flip lines within %v: %v", VAPIDLogEvery, logs)
	}
	now = now.Add(VAPIDLogEvery)
	s.vapidDelivered(apple)
	if len(logs) != 2 || !strings.Contains(logs[1], "delivers again at "+apple) {
		t.Fatalf("log after %v: %v", VAPIDLogEvery, logs)
	}
}

// Re-review 3 S3: concurrent refusals and deliveries keep one consistent state (run with -race).
func TestNoteVAPIDRefusedConcurrent(t *testing.T) {
	pub, priv := testVAPID(t)
	s := New(Config{VAPIDPublic: pub, VAPIDPrivate: NewSecret(priv), Subject: "mailto:a@b.c"})
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); s.NoteVAPIDRefused("h", strconv.Itoa(i)) }()
		go func() { defer wg.Done(); s.vapidDelivered("h"); _ = s.Healthy(KindWebPush) }()
	}
	wg.Wait()
	s.vapidDelivered("h")
	if !s.Healthy(KindWebPush) {
		t.Fatal("unhealthy after a final delivery")
	}
}
