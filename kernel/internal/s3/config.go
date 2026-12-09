// Package s3 is a small S3-compatible object storage client (AWS S3, MinIO, Cloudflare R2, Wasabi, IDCloudHost,
// Biznet Gio): SigV4 with signed payloads, single PUT, multipart upload, ranged GET, HEAD, DELETE and ListObjectsV2.
// Its configuration is the operator's environment (contract 0097 §1); it guards against the kernel's own database
// and listen address (§2).
package s3

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
)

// Config is one S3 endpoint and bucket. Use String to print it: the secret is masked.
type Config struct {
	Endpoint     string // scheme://host[:port], no path
	Region       string
	Bucket       string
	AccessKey    string
	SecretKey    Secret
	SessionToken Secret
	Addressing   string // auto, path or virtual
	SSE          string // "", AES256 or aws:kms
	SSEKMSKeyID  string
	CAFile       string
	AllowHTTP    bool
}

// Environment variable names (contract 0097 §1).
const (
	EnvEndpoint      = "RANGKA_S3_ENDPOINT"
	EnvRegion        = "RANGKA_S3_REGION"
	EnvBucket        = "RANGKA_S3_BUCKET"
	EnvAccessKey     = "RANGKA_S3_ACCESS_KEY_ID"
	EnvSecretKey     = "RANGKA_S3_SECRET_ACCESS_KEY"
	EnvSecretKeyFile = "RANGKA_S3_SECRET_ACCESS_KEY_FILE"
	EnvSessionToken  = "RANGKA_S3_SESSION_TOKEN"
	EnvAddressing    = "RANGKA_S3_ADDRESSING"
	EnvSSE           = "RANGKA_S3_SSE"
	EnvSSEKMSKeyID   = "RANGKA_S3_SSE_KMS_KEY_ID"
	EnvCAFile        = "RANGKA_S3_CA_FILE"
	EnvAllowHTTP     = "RANGKA_S3_ALLOW_HTTP"
)

// SecretEnv names the variables whose values never appear in a log line.
var SecretEnv = []string{EnvSecretKey, EnvSessionToken}

// FromEnv reads the RANGKA_S3_* variables. The bucket may be empty here; New requires one.
func FromEnv(getenv func(string) string) (Config, error) {
	c := Config{
		Endpoint:     strings.TrimSpace(getenv(EnvEndpoint)),
		Region:       strings.TrimSpace(getenv(EnvRegion)),
		Bucket:       strings.TrimSpace(getenv(EnvBucket)),
		AccessKey:    strings.TrimSpace(getenv(EnvAccessKey)),
		SecretKey:    NewSecret(strings.TrimSpace(getenv(EnvSecretKey))),
		SessionToken: NewSecret(strings.TrimSpace(getenv(EnvSessionToken))),
		Addressing:   strings.ToLower(strings.TrimSpace(getenv(EnvAddressing))),
		SSE:          strings.TrimSpace(getenv(EnvSSE)),
		SSEKMSKeyID:  strings.TrimSpace(getenv(EnvSSEKMSKeyID)),
		CAFile:       strings.TrimSpace(getenv(EnvCAFile)),
	}
	switch strings.ToLower(strings.TrimSpace(getenv(EnvAllowHTTP))) {
	case "1", "true", "yes", "on":
		c.AllowHTTP = true
	}
	if f := strings.TrimSpace(getenv(EnvSecretKeyFile)); f != "" {
		if !c.SecretKey.Empty() {
			return c, fmt.Errorf("s3: set %s or %s, not both", EnvSecretKey, EnvSecretKeyFile)
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return c, fmt.Errorf("s3: %s: %w", EnvSecretKeyFile, err)
		}
		c.SecretKey = NewSecret(strings.TrimSpace(string(b)))
	}
	return c, nil
}

// String prints the configuration with the secret key and session token masked.
func (c Config) String() string {
	return fmt.Sprintf("s3{endpoint=%s region=%s bucket=%s access_key=%s secret_key=%s session_token=%s addressing=%s sse=%s}",
		c.Endpoint, c.Region, c.Bucket, c.AccessKey, c.SecretKey.mask(), c.SessionToken.mask(), c.Addressing, c.SSE)
}

// GoString keeps %#v from printing the secret.
func (c Config) GoString() string { return c.String() }

// Format prints String for every verb.
func (c Config) Format(f fmt.State, _ rune) { fmt.Fprint(f, c.String()) }

// bucketRe is the S3 bucket naming rule (3-63 characters, lower case, digits, dots and hyphens).
var bucketRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

// regionRe accepts AWS regions, R2's auto and the custom names other providers use.
var regionRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// normalize fills the defaults and checks every value; it returns the endpoint URL.
func (c *Config) normalize() (*url.URL, error) {
	if c.Region == "" {
		c.Region = "us-east-1"
	}
	if !regionRe.MatchString(c.Region) {
		return nil, fmt.Errorf("s3: %s %q is not a region name", EnvRegion, c.Region)
	}
	if c.Endpoint == "" {
		c.Endpoint = "https://s3." + c.Region + ".amazonaws.com"
	}
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("s3: %s must be scheme://host[:port] with no path, user or query", EnvEndpoint)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !c.AllowHTTP {
			return nil, fmt.Errorf("s3: %s is http://; use https, or set %s=true for a store on a trusted network (the bytes then travel unencrypted)", EnvEndpoint, EnvAllowHTTP)
		}
	default:
		return nil, fmt.Errorf("s3: %s must start with https://", EnvEndpoint)
	}
	u.Path, u.Host = "", strings.ToLower(u.Host)
	if c.Bucket == "" {
		return nil, fmt.Errorf("s3: no bucket: set %s", EnvBucket)
	}
	if !bucketRe.MatchString(c.Bucket) || strings.Contains(c.Bucket, "..") || net.ParseIP(c.Bucket) != nil {
		return nil, fmt.Errorf("s3: bucket %q is not a valid bucket name", c.Bucket)
	}
	if c.AccessKey == "" || c.SecretKey.Empty() {
		return nil, fmt.Errorf("s3: set %s and %s (or %s)", EnvAccessKey, EnvSecretKey, EnvSecretKeyFile)
	}
	if strings.ContainsAny(c.AccessKey, "/, \t\r\n") {
		return nil, errors.New("s3: the access key id has a character S3 key ids never have")
	}
	switch c.Addressing {
	case "", "auto":
		c.Addressing = "path"
		if strings.HasSuffix(u.Hostname(), ".amazonaws.com") && !strings.Contains(c.Bucket, ".") {
			c.Addressing = "virtual"
		}
	case "path":
	case "virtual":
		if strings.Contains(c.Bucket, ".") && u.Scheme == "https" {
			return nil, fmt.Errorf("s3: bucket %q has dots, which breaks TLS with virtual-host addressing; set %s=path", c.Bucket, EnvAddressing)
		}
		if net.ParseIP(u.Hostname()) != nil {
			return nil, fmt.Errorf("s3: virtual-host addressing needs a host name, not an IP address; set %s=path", EnvAddressing)
		}
	default:
		return nil, fmt.Errorf("s3: %s %q: use auto, path or virtual", EnvAddressing, c.Addressing)
	}
	switch c.SSE {
	case "", "AES256":
		if c.SSEKMSKeyID != "" {
			return nil, fmt.Errorf("s3: %s needs %s=aws:kms", EnvSSEKMSKeyID, EnvSSE)
		}
	case "aws:kms":
	default:
		return nil, fmt.Errorf("s3: %s %q: use AES256 or aws:kms", EnvSSE, c.SSE)
	}
	return u, nil
}
