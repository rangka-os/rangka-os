// Package push delivers notices to people's devices (contract 0098): Web Push (RFC 8030) with VAPID (RFC 8292) and
// aes128gcm payload encryption (RFC 8291) for browsers and installed PWAs, and Firebase Cloud Messaging HTTP v1 for
// native apps. Credentials come from the operator's environment only; the kernel's server package stores the
// subscriptions and queues one job per recipient.
package push

import (
	"fmt"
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
	// CredentialsFile is where FCMCredentials came from ("" = inline JSON), for messages.
	CredentialsFile string
}

// FromEnv reads the RANGKA_VAPID_*, RANGKA_FCM_* and RANGKA_PUSH_* variables. readFile is os.ReadFile when nil. An
// unreadable key or credentials file is an error; missing variables are not (that transport is off).
func FromEnv(getenv func(string) string, readFile func(string) ([]byte, error)) (Config, error) {
	if readFile == nil {
		readFile = os.ReadFile
	}
	c := Config{
		VAPIDPublic: strings.TrimSpace(getenv(EnvVAPIDPublic)),
		Subject:     strings.TrimSpace(getenv(EnvVAPIDSubject)),
		FCMProject:  strings.TrimSpace(getenv(EnvFCMProject)),
	}
	priv := strings.TrimSpace(getenv(EnvVAPIDPrivate))
	if f := strings.TrimSpace(getenv(EnvVAPIDPrivateFile)); f != "" && priv == "" {
		b, err := readFile(f)
		if err != nil {
			return c, fmt.Errorf("%s: %v", EnvVAPIDPrivateFile, err)
		}
		priv = strings.TrimSpace(string(b))
	}
	c.VAPIDPrivate = NewSecret(priv)
	if cred := strings.TrimSpace(getenv(EnvFCMCredentials)); cred != "" {
		if !strings.HasPrefix(cred, "{") {
			b, err := readFile(cred)
			if err != nil {
				return c, fmt.Errorf("%s: %v", EnvFCMCredentials, err)
			}
			c.CredentialsFile = cred
			cred = strings.TrimSpace(string(b))
		}
		c.FCMCredentials = NewSecret(cred)
	}
	if h := strings.TrimSpace(getenv(EnvEndpointHosts)); h != "" {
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
	return c, nil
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
