package push

import (
	"context"
	"crypto"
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
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// FCM HTTP v1 (contract 0098 §3).
const (
	fcmScope        = "https://www.googleapis.com/auth/firebase.messaging"
	defaultTokenURI = "https://oauth2.googleapis.com/token"
	// DefaultFCMBase is the FCM API root.
	DefaultFCMBase = "https://fcm.googleapis.com"
)

// fcmClient holds the service account and the cached OAuth2 access token. It prints without the key.
type fcmClient struct {
	email    string
	keyID    string
	key      *rsa.PrivateKey
	tokenURI string
	project  string

	mu      sync.Mutex
	token   Secret
	expires time.Time
}

func (f *fcmClient) String() string { return "push.fcm{" + f.project + ", " + f.email + "}" }

// GoString prints without the key.
func (f *fcmClient) GoString() string { return f.String() }

// Format prints without the key for every verb.
func (f *fcmClient) Format(s fmt.State, _ rune) { fmt.Fprint(s, f.String()) }

// newFCM parses a service account JSON. Errors never quote the JSON.
func newFCM(cred Secret, project string) (*fcmClient, error) {
	var sa struct {
		Type         string `json:"type"`
		ProjectID    string `json:"project_id"`
		PrivateKeyID string `json:"private_key_id"`
		PrivateKey   string `json:"private_key"`
		ClientEmail  string `json:"client_email"`
		TokenURI     string `json:"token_uri"`
	}
	if err := json.Unmarshal([]byte(cred.Reveal()), &sa); err != nil {
		return nil, fmt.Errorf("%s is not a service account JSON", EnvFCMCredentials)
	}
	if sa.Type != "" && sa.Type != "service_account" {
		return nil, fmt.Errorf("%s: type %q, want service_account", EnvFCMCredentials, sa.Type)
	}
	if sa.ClientEmail == "" || sa.PrivateKey == "" {
		return nil, fmt.Errorf("%s needs client_email and private_key", EnvFCMCredentials)
	}
	blk, _ := pem.Decode([]byte(sa.PrivateKey))
	if blk == nil {
		return nil, fmt.Errorf("%s: private_key is not PEM", EnvFCMCredentials)
	}
	var key *rsa.PrivateKey
	if k, err := x509.ParsePKCS8PrivateKey(blk.Bytes); err == nil {
		rk, ok := k.(*rsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("%s: private_key is not an RSA key", EnvFCMCredentials)
		}
		key = rk
	} else if rk, err := x509.ParsePKCS1PrivateKey(blk.Bytes); err == nil {
		key = rk
	} else {
		return nil, fmt.Errorf("%s: private_key does not parse", EnvFCMCredentials)
	}
	if project == "" {
		project = sa.ProjectID
	}
	if project == "" {
		return nil, fmt.Errorf("%s has no project_id; set %s", EnvFCMCredentials, EnvFCMProject)
	}
	tu := sa.TokenURI
	if tu == "" {
		tu = defaultTokenURI
	}
	if u, err := url.Parse(tu); err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("%s: token_uri must be an https URL", EnvFCMCredentials)
	}
	return &fcmClient{email: sa.ClientEmail, keyID: sa.PrivateKeyID, key: key, tokenURI: tu, project: project}, nil
}

// assertion is the signed JWT exchanged for an access token (RFC 7523, Google's service account flow).
func (f *fcmClient) assertion(now time.Time) (string, error) {
	enc := base64.RawURLEncoding
	hdr := map[string]any{"alg": "RS256", "typ": "JWT"}
	if f.keyID != "" {
		hdr["kid"] = f.keyID
	}
	hb, _ := json.Marshal(hdr)
	cb, _ := json.Marshal(map[string]any{"iss": f.email, "scope": fcmScope, "aud": f.tokenURI, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()})
	input := enc.EncodeToString(hb) + "." + enc.EncodeToString(cb)
	h := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, h[:])
	if err != nil {
		return "", err
	}
	return input + "." + enc.EncodeToString(sig), nil
}

// accessToken returns the cached token, or fetches a new one when it is missing or expires within a minute.
func (f *fcmClient) accessToken(ctx context.Context, c *http.Client, now time.Time) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.token.Empty() && now.Before(f.expires.Add(-time.Minute)) {
		return f.token.Reveal(), nil
	}
	a, err := f.assertion(now)
	if err != nil {
		return "", err
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {a}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.tokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := c.Do(req)
	if err != nil {
		return "", &sendError{transient: true, err: fmt.Errorf("fcm token: %w", err)}
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Error       string `json:"error"`
	}
	_ = json.Unmarshal(b, &out)
	if res.StatusCode != http.StatusOK || out.AccessToken == "" {
		code := out.Error
		if code == "" {
			code = http.StatusText(res.StatusCode)
		}
		return "", &sendError{status: res.StatusCode, code: "token:" + code, transient: retryable(res.StatusCode),
			retryAfter: parseRetryAfter(res.Header.Get("Retry-After"), now)}
	}
	if out.ExpiresIn <= 0 {
		out.ExpiresIn = 3600
	}
	f.token, f.expires = NewSecret(out.AccessToken), now.Add(time.Duration(out.ExpiresIn)*time.Second)
	return out.AccessToken, nil
}

// drop forgets the cached token (a 401 from FCM).
func (f *fcmClient) drop() {
	f.mu.Lock()
	f.token = Secret{}
	f.mu.Unlock()
}

// fcmError is FCM's error body: {"error": {code, message, status, details: [{@type, errorCode, fieldViolations}]}}.
type fcmError struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
		Details []struct {
			Type            string `json:"@type"`
			ErrorCode       string `json:"errorCode"`
			FieldViolations []struct {
				Field string `json:"field"`
			} `json:"fieldViolations"`
		} `json:"details"`
	} `json:"error"`
}

// classify reads an FCM error answer: the error code to record and whether the token is dead.
func (e *fcmError) classify() (code string, dead bool) {
	code = e.Error.Status
	tokenField := false
	for _, d := range e.Error.Details {
		if d.ErrorCode != "" {
			code = d.ErrorCode
		}
		for _, v := range d.FieldViolations {
			if v.Field == "message.token" {
				tokenField = true
			}
		}
	}
	switch code {
	case "UNREGISTERED", "SENDER_ID_MISMATCH":
		return code, true
	case "INVALID_ARGUMENT":
		// a bad payload is INVALID_ARGUMENT too: only an answer about the token deletes it
		return code, tokenField || strings.Contains(strings.ToLower(e.Error.Message), "registration token")
	}
	return code, false
}

// fcmMessage is the HTTP v1 send body.
func fcmMessage(token string, p Payload) ([]byte, error) {
	prio, apns := "normal", "5"
	if p.Severity == "high" {
		prio, apns = "high", "10"
	}
	msg := map[string]any{
		"token":        token,
		"notification": map[string]any{"title": p.Title, "body": p.Body},
		"data":         map[string]string{"url": p.URL, "tag": p.Tag, "severity": p.Severity},
		"android":      map[string]any{"priority": prio},
		"apns":         map[string]any{"headers": map[string]string{"apns-priority": apns}},
	}
	return json.Marshal(map[string]any{"message": msg})
}

var errNoFCM = errors.New("push: FCM is not configured")
