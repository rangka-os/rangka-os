package push

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Kinds of subscription.
const (
	KindWebPush = "webpush"
	KindFCM     = "fcm"
)

// Delivery limits (contract 0098 §3).
const (
	TTL           = 86400            // seconds a push service keeps an undelivered message
	MaxTries      = 3                // tries per device for a retryable answer
	MaxRetryAfter = 30 * time.Second // a longer Retry-After ends the tries
)

// Service sends pushes. Build it with New; the server sets the HTTP clients to dial through the egress policy.
type Service struct {
	cfg   Config
	vapid *vapid
	fcm   *fcmClient
	// WebPushErr and FCMErr say why a transport is off ("" when it is on or simply not configured).
	WebPushErr, FCMErr string

	// PushHTTP sends to Web Push endpoints (client-supplied URLs: the strict egress policy, no redirects).
	PushHTTP *http.Client
	// FCMHTTP fetches FCM access tokens and sends FCM messages (operator configuration: the platform policy).
	FCMHTTP *http.Client
	// FCMBase is the FCM API root; "" = DefaultFCMBase (tests point it at a fake).
	FCMBase string
	// Allowed is the strict egress policy's address check, for CheckEndpoint; nil allows every address.
	Allowed func(net.IP) bool
	// Lookup resolves a host for CheckEndpoint; nil = the system resolver.
	Lookup func(ctx context.Context, host string) ([]net.IP, error)
	// Now and Sleep are the clock and the wait between tries (tests replace them).
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
	// Log receives operator-side problems in detail (the status shows only that a transport is unhealthy).
	Log func(format string, args ...any)

	healthMu sync.Mutex
	down     map[string]string // transport -> the last operator-side code, until a delivery on it succeeds
	// per push-service host (HostKey): who saw it refuse the VAPID authorization and when, since when it is down,
	// and when its state was last logged (re-review 3 S1, S2)
	vapidBad    map[string]map[string]time.Time
	vapidDown   map[string]time.Time
	vapidLogged map[string]time.Time
}

// CodeVAPIDRefused is the Result.Code of a Web Push 401 or 403: the push service refused the VAPID authorization.
const CodeVAPIDRefused = "vapid_refused"

// VAPIDRefusedMembers members whose subscriptions on one push service (one host) are refused the VAPID authorization
// within VAPIDRefusedWindow mark that host down: one member (who can register a subscription made for another
// server) never does; a fault in the kernel's JWT for that service (a clock off by hours, a subject the service
// rejects) does at the second member's notice. Members, not organisations: most kernels hold one organisation.
// VAPIDLogEvery spaces the log lines about one host.
const (
	VAPIDRefusedMembers = 2
	VAPIDRefusedWindow  = time.Hour
	VAPIDLogEvery       = 10 * time.Minute
)

// HostKey is the push service an endpoint belongs to for the health of refused VAPID authorizations: its host and
// port as written (real push services are on 443, so the host).
func HostKey(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

// NoteVAPIDRefused records that member's subscription on host (HostKey) was refused the VAPID authorization (a Web
// Push 401 or 403). At VAPIDRefusedMembers distinct members within VAPIDRefusedWindow the host is down: Web Push is
// unhealthy and the server log names the host and what to check (at most once per VAPIDLogEvery). It reports
// whether the host is down (the caller then keeps the device untouched).
func (s *Service) NoteVAPIDRefused(host, member string) bool {
	now := s.now()
	s.healthMu.Lock()
	if s.vapidBad == nil {
		s.vapidBad, s.vapidDown, s.vapidLogged = map[string]map[string]time.Time{}, map[string]time.Time{}, map[string]time.Time{}
	}
	seen := s.vapidBad[host]
	if seen == nil {
		seen = map[string]time.Time{}
		s.vapidBad[host] = seen
	}
	seen[member] = now
	for m, at := range seen {
		if now.Sub(at) > VAPIDRefusedWindow {
			delete(seen, m)
		}
	}
	_, down := s.vapidDown[host]
	logIt := false
	if !down && len(seen) >= VAPIDRefusedMembers {
		down, s.vapidDown[host] = true, now
		logIt = s.vapidLogTurn(host, now)
	}
	s.healthMu.Unlock()
	if logIt && s.Log != nil {
		s.Log("push: webpush is failing on the server side at %s: vapid_refused, its push service refuses the VAPID authorization for several members (check the server clock and RANGKA_VAPID_SUBJECT; devices are kept)", host)
	}
	return down
}

// vapidLogTurn reports whether a line about host may be logged now (at most one per VAPIDLogEvery); healthMu held.
func (s *Service) vapidLogTurn(host string, now time.Time) bool {
	if at, ok := s.vapidLogged[host]; ok && now.Sub(at) < VAPIDLogEvery {
		return false
	}
	s.vapidLogged[host] = now
	return true
}

// vapidDelivered clears host's refusal count and down state after a delivery to it.
func (s *Service) vapidDelivered(host string) {
	s.healthMu.Lock()
	_, was := s.vapidDown[host]
	delete(s.vapidDown, host)
	delete(s.vapidBad, host)
	logIt := was && s.vapidLogTurn(host, s.now())
	s.healthMu.Unlock()
	if logIt && s.Log != nil {
		s.Log("push: webpush delivers again at %s", host)
	}
}

// VAPIDDownHosts are the push-service hosts that are down for refused VAPID authorizations (for the server log and
// tests; never shown to members).
func (s *Service) VAPIDDownHosts() []string {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	out := make([]string, 0, len(s.vapidDown))
	for h := range s.vapidDown {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}

// New builds the service from the configuration. A transport whose configuration is wrong stays off, with the
// reason in WebPushErr or FCMErr; a transport with no configuration stays off silently.
func New(cfg Config) *Service {
	s := &Service{cfg: cfg, WebPushErr: cfg.webPushProblem, FCMErr: cfg.fcmProblem}
	if cfg.webPushProblem == "" && (cfg.VAPIDPublic != "" || !cfg.VAPIDPrivate.Empty() || cfg.Subject != "") {
		v, err := newVAPID(cfg.VAPIDPublic, cfg.VAPIDPrivate, cfg.Subject)
		if err != nil {
			s.WebPushErr = err.Error()
		} else {
			s.vapid = v
		}
	}
	if cfg.fcmProblem == "" && !cfg.FCMCredentials.Empty() {
		f, err := newFCM(cfg.FCMCredentials, cfg.FCMProject)
		if err != nil {
			s.FCMErr = err.Error()
		} else {
			s.fcm = f
		}
	}
	return s
}

// String prints the service without credentials.
func (s *Service) String() string {
	return fmt.Sprintf("push.Service{webpush: %v, fcm: %v}", s.WebPush(), s.FCM())
}

// GoString prints the service without credentials.
func (s *Service) GoString() string { return s.String() }

// Format prints the service without credentials for every verb.
func (s *Service) Format(f fmt.State, _ rune) { fmt.Fprint(f, s.String()) }

// WebPush reports whether Web Push is configured.
func (s *Service) WebPush() bool { return s != nil && s.vapid != nil }

// FCM reports whether FCM is configured.
func (s *Service) FCM() bool { return s != nil && s.fcm != nil }

// Configured reports whether either transport is on.
func (s *Service) Configured() bool { return s.WebPush() || s.FCM() }

// PublicKey is the VAPID public key a browser subscribes with ("" without Web Push).
func (s *Service) PublicKey() string {
	if !s.WebPush() {
		return ""
	}
	return s.vapid.public
}

// Kinds are the transports that are on.
func (s *Service) Kinds() []string {
	out := []string{}
	if s.WebPush() {
		out = append(out, KindWebPush)
	}
	if s.FCM() {
		out = append(out, KindFCM)
	}
	return out
}

// KeyID is a fingerprint of the VAPID public key ("" without Web Push): each Web Push subscription records the key
// it was made with, and one made with another key is never sent to (re-review 18.14b N3).
func (s *Service) KeyID() string {
	if !s.WebPush() {
		return ""
	}
	h := sha256.Sum256([]byte(s.vapid.public))
	return hex.EncodeToString(h[:8])
}

// Hosts is the push-service host list in force (nil = any host).
func (s *Service) Hosts() []string { return s.cfg.Hosts() }

// Problem says why push is not available, for /system/status ("" when a transport is on).
func (s *Service) Problem() string {
	if s.Configured() {
		return ""
	}
	var why []string
	if s.WebPushErr != "" {
		why = append(why, "web push: "+s.WebPushErr)
	}
	if s.FCMErr != "" {
		why = append(why, "fcm: "+s.FCMErr)
	}
	if len(why) == 0 {
		return "not configured: set " + EnvVAPIDPublic + ", " + EnvVAPIDPrivate + " and " + EnvVAPIDSubject + " (rangka push keys), or " + EnvFCMCredentials
	}
	return strings.Join(why, "; ")
}

// StatusError is what /system/status may show to every member (contract 0098 §1): "" when a transport is on,
// "not configured" when nothing is set, else "misconfigured: see the server log". Detail is in Problem only.
func (s *Service) StatusError() string {
	switch {
	case s.Configured():
		return ""
	case s == nil || (s.WebPushErr == "" && s.FCMErr == ""):
		return "not configured"
	}
	return "misconfigured: see the server log"
}

// Healthy reports whether a transport delivered since its last operator-side failure (a revoked FCM key, a host the
// list no longer allows); Web Push is also unhealthy while any push-service host is down for refused VAPID
// authorizations (NoteVAPIDRefused). A transport that is off is not healthy.
func (s *Service) Healthy(kind string) bool {
	if (kind == KindWebPush && !s.WebPush()) || (kind == KindFCM && !s.FCM()) {
		return false
	}
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	_, bad := s.down[kind]
	return !bad && (kind != KindWebPush || len(s.vapidDown) == 0)
}

func (s *Service) markDown(kind, code string) {
	s.healthMu.Lock()
	if s.down == nil {
		s.down = map[string]string{}
	}
	prev, was := s.down[kind]
	s.down[kind] = code
	s.healthMu.Unlock()
	if s.Log != nil && (!was || prev != code) {
		s.Log("push: %s is failing on the server side: %s (devices are kept; fix the configuration)", kind, code)
	}
}

func (s *Service) markUp(kind string) {
	s.healthMu.Lock()
	_, was := s.down[kind]
	delete(s.down, kind)
	s.healthMu.Unlock()
	if was && s.Log != nil {
		s.Log("push: %s delivers again", kind)
	}
}

// Device is one subscription to send to.
type Device struct {
	ID       string
	Kind     string // webpush or fcm
	Endpoint string // webpush: the URL; fcm: the registration token
	P256dh   []byte
	Auth     []byte
}

// Outcome is what became of one device's push.
type Outcome string

const (
	Sent    Outcome = "sent"    // delivered to the push service
	Gone    Outcome = "gone"    // the subscription no longer exists: delete it
	Refused Outcome = "refused" // refused for a reason a retry cannot fix
	Failed  Outcome = "failed"  // retryable answers until the tries ran out
	// Unavailable is a failure on the kernel's side (the transport is off or misconfigured, the host list changed,
	// the FCM key is refused, a wrong project): never counted against the device (contract 0098 §3).
	Unavailable Outcome = "unavailable"
)

// Result is one device's outcome. Code is the status and the service's error code, never a payload or a key.
type Result struct {
	Outcome Outcome
	Status  int
	Code    string
	Tries   int
	// RetryAfter is the push service's Retry-After when the tries ran out on it (0 = none).
	RetryAfter time.Duration
}

// sendError is one try's failure.
type sendError struct {
	status     int
	code       string
	transient  bool
	gone       bool
	operator   bool          // a failure on the kernel's side, not the device's
	retryAfter time.Duration // -1: none given
	err        error
}

func (e *sendError) Error() string {
	if e.err != nil {
		return e.err.Error()
	}
	return fmt.Sprintf("%d %s", e.status, e.code)
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) sleep(ctx context.Context, d time.Duration) error {
	if s.Sleep != nil {
		return s.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Send pushes p to one device, retrying a 429, a 5xx or a network error at most MaxTries times with backoff (1 s,
// 2 s, with jitter) or the Retry-After the service gave (a longer one than MaxRetryAfter ends the tries).
func (s *Service) Send(ctx context.Context, d Device, p Payload) Result {
	var last *sendError
	for try := 1; ; try++ {
		var err error
		switch d.Kind {
		case KindWebPush:
			err = s.sendWebPush(ctx, d, p)
		case KindFCM:
			err = s.sendFCM(ctx, d, p, true)
		default:
			err = &sendError{code: "unknown kind " + d.Kind}
		}
		if err == nil {
			s.markUp(d.Kind)
			if d.Kind == KindWebPush {
				s.vapidDelivered(HostKey(d.Endpoint))
			}
			return Result{Outcome: Sent, Status: http.StatusCreated, Tries: try}
		}
		var se *sendError
		if !errors.As(err, &se) {
			se = &sendError{err: err}
		}
		last = se
		code := se.code
		if code == "" && se.err != nil {
			code = se.err.Error()
		}
		switch {
		case se.gone:
			return Result{Outcome: Gone, Status: se.status, Code: code, Tries: try}
		case se.operator:
			s.markDown(d.Kind, code)
			return Result{Outcome: Unavailable, Status: se.status, Code: code, Tries: try}
		case !se.transient:
			return Result{Outcome: Refused, Status: se.status, Code: code, Tries: try}
		case try >= MaxTries || ctx.Err() != nil:
			return Result{Outcome: Failed, Status: se.status, Code: code, Tries: try, RetryAfter: max(se.retryAfter, 0)}
		}
		wait := se.retryAfter
		if wait < 0 {
			base := time.Second << (try - 1)
			wait = base + time.Duration(rand.Int64N(int64(base/4)+1))
		}
		if wait > MaxRetryAfter {
			return Result{Outcome: Failed, Status: last.status, Code: code + " (Retry-After " + wait.String() + ")", Tries: try, RetryAfter: wait}
		}
		if err := s.sleep(ctx, wait); err != nil {
			return Result{Outcome: Failed, Status: last.status, Code: code, Tries: try}
		}
	}
}

// retryable is a status worth trying again: 429 and every 5xx.
func retryable(status int) bool { return status == http.StatusTooManyRequests || status >= 500 }

// parseRetryAfter reads Retry-After as seconds or an HTTP date; -1 when absent or unreadable.
func parseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return -1
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
		if n > 86400 {
			n = 86400
		}
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := t.Sub(now); d > 0 {
			return d
		}
		return 0
	}
	return -1
}

// netError turns a transport error into a try's failure: a refusal of the egress policy is final, anything else
// (timeouts, resets, DNS) is retried. The error text keeps no URL (an endpoint is a capability).
func netError(err error) *sendError {
	msg := err.Error()
	if strings.Contains(msg, "egress_refused") {
		return &sendError{code: "egress_refused", retryAfter: -1}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &sendError{code: "timeout", transient: true, retryAfter: -1}
	}
	return &sendError{code: "network", transient: true, retryAfter: -1}
}

func (s *Service) sendWebPush(ctx context.Context, d Device, p Payload) error {
	if s.vapid == nil {
		return &sendError{code: "webpush_off", operator: true, retryAfter: -1}
	}
	if _, err := endpointURL(d.Endpoint, s.cfg.Hosts(), s.cfg.AnyHost); err != nil { // the operator narrowed the list
		return &sendError{code: "endpoint_host", operator: true, retryAfter: -1}
	}
	body, _, ok := p.Encode(MaxPlaintext)
	if !ok {
		return &sendError{code: "payload_too_large", operator: true, retryAfter: -1}
	}
	enc, err := Encrypt(body, d.P256dh, d.Auth)
	if err != nil {
		return &sendError{code: "bad_keys", retryAfter: -1}
	}
	auth, err := s.vapid.authorization(d.Endpoint, s.now())
	if err != nil {
		return &sendError{code: "bad_endpoint", retryAfter: -1}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.Endpoint, bytes.NewReader(enc))
	if err != nil {
		return &sendError{code: "bad_endpoint", retryAfter: -1}
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", strconv.Itoa(TTL))
	if p.Severity == "high" {
		req.Header.Set("Urgency", "high")
	} else {
		req.Header.Set("Urgency", "normal")
	}
	if t := Topic(p.Tag); t != "" {
		req.Header.Set("Topic", t)
	}
	c := s.PushHTTP
	if c == nil {
		c = &http.Client{Timeout: 30 * time.Second, CheckRedirect: noRedirect}
	}
	res, err := c.Do(req)
	if err != nil {
		se := netError(err)
		// a known push service (the host list) that the egress policy now refuses: its DNS answer or the policy
		// changed, the kernel's side; only with the list off can a member's endpoint point at a refused address
		if se.code == "egress_refused" && !s.cfg.AnyHost {
			se.operator = true
		}
		return se
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	switch st := res.StatusCode; {
	case st >= 200 && st < 300:
		return nil
	case st == http.StatusNotFound || st == http.StatusGone:
		return &sendError{status: st, code: http.StatusText(st), gone: true, retryAfter: -1}
	case st == http.StatusUnauthorized || st == http.StatusForbidden:
		// RFC 8292 §2, §4.2: the push service refuses the VAPID authorization. That is a subscription made with
		// another key (rows made with an older key of this kernel are never sent to, so only a client that
		// registered someone else's subscription), or the kernel's own JWT: a clock off by hours, a subject the
		// service rejects, a signing fault (Mozilla answers 401, Apple and Google 403). The device cannot tell
		// which, so it is a refusal, never gone; NoteVAPIDRefused marks that push service's host down when
		// several members see it there (re-review 2 R1, re-review 3 S1)
		return &sendError{status: st, code: CodeVAPIDRefused, retryAfter: -1}
	default:
		return &sendError{status: st, code: http.StatusText(st), transient: retryable(st), retryAfter: parseRetryAfter(res.Header.Get("Retry-After"), s.now())}
	}
}

// noRedirect stops at a redirect: a push service never redirects, and the target would be another URL nobody checked.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// NoRedirect is the CheckRedirect for PushHTTP.
var NoRedirect = noRedirect

func (s *Service) sendFCM(ctx context.Context, d Device, p Payload, again bool) error {
	if s.fcm == nil {
		return &sendError{code: "fcm_off", operator: true, retryAfter: -1}
	}
	c := s.FCMHTTP
	if c == nil {
		c = &http.Client{Timeout: 30 * time.Second}
	}
	tok, err := s.fcm.accessToken(ctx, c, s.now())
	if err != nil {
		var se *sendError
		if errors.As(err, &se) {
			if se.err != nil {
				ne := netError(se.err)
				ne.operator = ne.code == "egress_refused"
				return ne
			}
			se.operator = !se.transient // a refused service account (invalid_grant, a revoked key, clock skew)
			return se
		}
		return &sendError{code: "token", operator: true, retryAfter: -1}
	}
	if !s.cfg.FCMFull { // FCM messages are readable by Google: the title and the link only (contract 0098 §3)
		p.Body = ""
	}
	b, _, ok := p.Encode(MaxPlaintext)
	if !ok {
		return &sendError{code: "payload_too_large", operator: true, retryAfter: -1}
	}
	var trimmed Payload
	if err := json.Unmarshal(b, &trimmed); err != nil {
		return &sendError{code: "payload", operator: true, retryAfter: -1}
	}
	body, err := fcmMessage(d.Endpoint, trimmed)
	if err != nil {
		return &sendError{code: "payload", operator: true, retryAfter: -1}
	}
	base := s.FCMBase
	if base == "" {
		base = DefaultFCMBase
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/v1/projects/"+s.fcm.project+"/messages:send", bytes.NewReader(body))
	if err != nil {
		return &sendError{code: "request", operator: true, retryAfter: -1}
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	res, err := c.Do(req)
	if err != nil {
		se := netError(err)
		se.operator = se.code == "egress_refused" // FCM is the operator's configuration, never the device's
		return se
	}
	defer res.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	st := res.StatusCode
	if st >= 200 && st < 300 {
		return nil
	}
	if st == http.StatusUnauthorized && again { // the cached token was revoked or expired early: one fresh token
		s.fcm.drop()
		return s.sendFCM(ctx, d, p, false)
	}
	var fe fcmError
	_ = json.Unmarshal(rb, &fe)
	code, dead := fe.classify()
	if code == "" {
		code = http.StatusText(st)
	}
	if dead { // only an answer about this token (UNREGISTERED, SENDER_ID_MISMATCH, INVALID_ARGUMENT naming the token)
		return &sendError{status: st, code: code, gone: true, retryAfter: -1}
	}
	if retryable(st) {
		return &sendError{status: st, code: code, transient: true, retryAfter: parseRetryAfter(res.Header.Get("Retry-After"), s.now())}
	}
	// anything else is the project's (a second 401, 403 PERMISSION_DENIED or THIRD_PARTY_AUTH_ERROR, a bare 404 for
	// a wrong project, INVALID_ARGUMENT about the payload): the device stays
	return &sendError{status: st, code: code, operator: true, retryAfter: -1}
}
