// Package push delivers notices to people's devices (contract 0098): Web Push (RFC 8030) with VAPID (RFC 8292) and
// aes128gcm payload encryption (RFC 8291) for browsers and installed PWAs, and Firebase Cloud Messaging HTTP v1 for
// native apps. Credentials come from the operator's environment only; the kernel's server package stores the
// subscriptions and queues one job per recipient.
package push

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// Environment variable names (contract 0098 §1).
const (
	EnvVAPIDPublic      = "RANGKA_VAPID_PUBLIC_KEY"
	EnvVAPIDPrivate     = "RANGKA_VAPID_PRIVATE_KEY"
	EnvVAPIDPrivateFile = "RANGKA_VAPID_PRIVATE_KEY_FILE"
	EnvVAPIDSubject     = "RANGKA_VAPID_SUBJECT"
	EnvFCMCredentials   = "RANGKA_FCM_CREDENTIALS"
	EnvFCMProject       = "RANGKA_FCM_PROJECT"
	EnvEndpointHosts    = "RANGKA_PUSH_ENDPOINT_HOSTS"
	EnvFCMPayload       = "RANGKA_FCM_PAYLOAD"
)

// SecretEnv names the variables whose values never appear in a log line.
var SecretEnv = []string{EnvVAPIDPrivate, EnvFCMCredentials}

// DefaultEndpointHosts are the browsers' push services (contract 0098 §4), matched as the host or a subdomain.
var DefaultEndpointHosts = []string{
	"fcm.googleapis.com",                // Chrome, Edge on Android, Opera, Samsung Internet, Brave
	"updates.push.services.mozilla.com", // Firefox
	"push.services.mozilla.com",
	"notify.windows.com", // Edge on Windows (WNS)
	"push.apple.com",     // Safari, installed PWAs on iOS 16.4+
}

// Config is the push configuration of the installation. Printing it never shows a credential.
type Config struct {
	VAPIDPublic  string // base64url of the uncompressed P-256 point
	VAPIDPrivate Secret // base64url of the 32-byte scalar
	Subject      string // mailto: or https:
	// FCMCredentials is the service account JSON (read from the file when RANGKA_FCM_CREDENTIALS names one).
	FCMCredentials Secret
	FCMProject     string
	// EndpointHosts are the push-service hosts a Web Push subscription may name; nil = DefaultEndpointHosts.
	EndpointHosts []string
	// AnyHost switches the host list off (RANGKA_PUSH_ENDPOINT_HOSTS=any); the public-address check stays.
	AnyHost bool
	// CredentialsFile is where FCMCredentials came from ("" = inline JSON). Never printed.
	CredentialsFile string
	// FCMFull sends the notice text in FCM messages (RANGKA_FCM_PAYLOAD=full); the default sends the title and the
	// link only, since FCM messages are readable by Google (contract 0098 §3).
	FCMFull bool

	webPushProblem, fcmProblem string // set by FromEnv: why that transport's value cannot be used
}

// FromEnv reads the RANGKA_VAPID_*, RANGKA_FCM_* and RANGKA_PUSH_* variables. readFile is os.ReadFile when nil.
// Values are cleaned of surrounding whitespace, quotes (an env file that keeps them) and a byte order mark. A
// transport whose value cannot be used is cleared and its problem kept for New, so the other transport still works;
// the returned error joins the problems. No problem ever quotes a value or a path (contract 0098 §1): they name the
// variable and the kind of problem only.
func FromEnv(getenv func(string) string, readFile func(string) ([]byte, error)) (Config, error) {
	if readFile == nil {
		readFile = os.ReadFile
	}
	c := Config{
		VAPIDPublic: clean(getenv(EnvVAPIDPublic)),
		Subject:     clean(getenv(EnvVAPIDSubject)),
		FCMProject:  clean(getenv(EnvFCMProject)),
		FCMFull:     strings.EqualFold(clean(getenv(EnvFCMPayload)), "full"),
	}
	priv := clean(getenv(EnvVAPIDPrivate))
	if f := clean(getenv(EnvVAPIDPrivateFile)); f != "" && priv == "" {
		if !looksLikePath(f) {
			c.webPushProblem = EnvVAPIDPrivateFile + ": not a file path"
		} else if b, err := readFile(f); err != nil {
			c.webPushProblem = EnvVAPIDPrivateFile + ": cannot read the key file (" + fileProblem(err) + ")"
		} else {
			priv = clean(string(b))
		}
	}
	if c.webPushProblem == "" {
		c.VAPIDPrivate = NewSecret(priv)
	}
	if cred := clean(getenv(EnvFCMCredentials)); cred != "" {
		switch {
		case strings.HasPrefix(cred, "{"):
			c.FCMCredentials = NewSecret(cred)
		case base64JSON(cred) != "":
			c.FCMCredentials = NewSecret(base64JSON(cred))
		case looksLikePath(cred):
			b, err := readFile(cred)
			if err != nil {
				c.fcmProblem = EnvFCMCredentials + ": cannot read the credentials file (" + fileProblem(err) + ")"
				break
			}
			body := clean(string(b))
			if !strings.HasPrefix(body, "{") {
				c.fcmProblem = EnvFCMCredentials + ": the credentials file is not JSON"
				break
			}
			c.CredentialsFile = cred
			c.FCMCredentials = NewSecret(body)
		default:
			c.fcmProblem = EnvFCMCredentials + ": not a readable file and not JSON"
		}
	}
	if h := clean(getenv(EnvEndpointHosts)); h != "" {
		if strings.EqualFold(h, "any") {
			c.AnyHost = true
		} else {
			c.EndpointHosts = []string{}
			for _, x := range strings.Split(h, ",") {
				if x = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(x), ".")); x != "" {
					c.EndpointHosts = append(c.EndpointHosts, x)
				}
			}
		}
	}
	var errs []error
	for _, p := range []string{c.webPushProblem, c.fcmProblem} {
		if p != "" {
			errs = append(errs, errors.New(p))
		}
	}
	return c, errors.Join(errs...)
}

// clean trims whitespace, a UTF-8 byte order mark and one pair of surrounding quotes.
func clean(v string) string {
	v = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(v), "\ufeff"))
	if len(v) >= 2 && (v[0] == '\'' || v[0] == '"') && v[len(v)-1] == v[0] {
		v = strings.TrimSpace(v[1 : len(v)-1])
	}
	return strings.TrimPrefix(v, "\ufeff")
}

// looksLikePath is a value that can be a file path: short, one line, no JSON.
func looksLikePath(v string) bool {
	return len(v) < 512 && !strings.ContainsAny(v, "{}\"\n\r")
}

// base64JSON decodes a base64 (standard or URL, padded or not) value whose content is a JSON object; "" otherwise.
func base64JSON(v string) string {
	v = strings.Map(func(r rune) rune {
		if r == ' ' || r == '\n' || r == '\r' || r == '\t' {
			return -1
		}
		return r
	}, v)
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(v); err == nil {
			if s := clean(string(b)); strings.HasPrefix(s, "{") {
				return s
			}
		}
	}
	return ""
}

// fileProblem is the kind of a file error, without the path.
func fileProblem(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "not found"
	case errors.Is(err, fs.ErrPermission):
		return "permission denied"
	}
	return "unreadable"
}

// SecretValues are the credential strings this configuration holds (the VAPID private key, the service account
// JSON and its private key PEM), for the log redactor.
func (c Config) SecretValues() []string {
	out := []string{c.VAPIDPrivate.Reveal(), c.FCMCredentials.Reveal()}
	var sa struct {
		PrivateKey string `json:"private_key"`
	}
	if json.Unmarshal([]byte(c.FCMCredentials.Reveal()), &sa) == nil && sa.PrivateKey != "" {
		out = append(out, sa.PrivateKey)
		for _, line := range strings.Split(sa.PrivateKey, "\n") {
			if len(line) >= 32 && !strings.HasPrefix(line, "-----") {
				out = append(out, line)
			}
		}
	}
	return out
}

// Hosts is the push-service host list in force (nil with AnyHost).
func (c Config) Hosts() []string {
	if c.AnyHost {
		return nil
	}
	if c.EndpointHosts == nil {
		return DefaultEndpointHosts
	}
	return c.EndpointHosts
}

// String prints the configuration without credentials.
func (c Config) String() string {
	return fmt.Sprintf("push.Config{VAPIDPublic: %q, VAPIDPrivate: %s, Subject: %q, FCMCredentials: %s, FCMProject: %q, Hosts: %v}",
		c.VAPIDPublic, c.VAPIDPrivate.mask(), c.Subject, c.FCMCredentials.mask(), c.FCMProject, c.Hosts())
}

// GoString prints the configuration without credentials.
func (c Config) GoString() string { return c.String() }

// Format prints the configuration without credentials for every verb.
func (c Config) Format(f fmt.State, _ rune) { fmt.Fprint(f, c.String()) }
