package connectors

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// Contract 0161: an action may send one secret auth field in its URL path (secret_in_path: auth.<field>), for a vendor
// that takes its key nowhere else (Telegram Bot API). The validators check the shape; Render checks again that the
// host is fixed (the request carries a secret, so https and a declared host are already required), and every URL the
// kernel records goes through SafeURL, which redacts that value from the path before the scrubber runs.

// pathSecretRefusal refuses an action whose URL template lets anything but literal text shape the host: the secret
// may sit only in the path of a fixed, declared host.
func pathSecretRefusal(connector, action, rawURL string) error {
	if !strings.HasPrefix(strings.ToLower(rawURL), "https://") || strings.ContainsAny(meta.URLAuthority(rawURL), "{$") {
		return fmt.Errorf("%w: %s.%s sends a secret in its URL path but its host is not a fixed https host", ErrHostRefused, connector, action)
	}
	return nil
}

// SafeURL is the request's URL as the kernel may record it: the path secret (contract 0161) replaced by
// [redacted:<field>] in the path, whatever its length, then every active secret value scrubbed.
func (r *Rendered) SafeURL() string {
	if r == nil {
		return ""
	}
	return r.scrub.String(redactPath(r.URL, r.pathField, r.pathSecret))
}

// redactPath replaces secret in the path of raw only (never the host, the query or a fragment).
func redactPath(raw, field, secret string) string {
	if secret == "" {
		return raw
	}
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok {
		return strings.ReplaceAll(raw, secret, "[redacted:"+field+"]")
	}
	i := strings.Index(rest, "/")
	if i < 0 {
		return raw
	}
	authority, path := rest[:i], rest[i:]
	tail := ""
	if j := strings.IndexAny(path, "?#"); j >= 0 {
		path, tail = path[:j], path[j:]
	}
	return scheme + "://" + authority + strings.ReplaceAll(path, secret, "[redacted:"+field+"]") + tail
}

// redactURLError redacts the URL of a transport error (Go's client writes `Post "<url>": ...`, the URL of the request
// or of the redirect that failed), so neither the queue's error text nor the audit nor a log line ever sees the path
// secret, even before the scrubber runs.
func redactURLError(err error, req *Rendered) error {
	var ue *url.Error
	if req != nil && req.pathSecret != "" && errors.As(err, &ue) {
		ue.URL = req.scrub.String(redactPath(ue.URL, req.pathField, req.pathSecret))
	}
	return err
}
