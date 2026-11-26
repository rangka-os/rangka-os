package openapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/connectors"
)

// NewClient is the HTTP client a spec is fetched with (contract 0078 §7): public addresses only through the
// connector egress policy, whatever the platform's own policy says (its allow-list still applies), checked after DNS
// and on every redirect; at most 3 redirects, all https; 30 s; no cookies.
func NewClient(platform connectors.Egress) *http.Client {
	e := connectors.Egress{Public: true, Allow: platform.Allow}
	return &http.Client{
		Transport: e.Transport(),
		Timeout:   30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("more than 3 redirects")
			}
			if req.URL.Scheme != "https" {
				return fmt.Errorf("redirect to %s is not https", req.URL.Scheme)
			}
			return nil
		},
	}
}

// Fetch reads a spec from an https URL with c, refusing more than MaxSize bytes.
func Fetch(ctx context.Context, c *http.Client, raw string) ([]byte, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, fail("fetch_scheme", "%q: only https URLs are fetched; read a local or private spec from a file", raw)
	}
	if u.User != nil {
		return nil, fail("fetch_scheme", "%q: a URL with credentials is not fetched", u.Redacted())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fail("fetch_failed", "%v", err)
	}
	req.Header.Set("Accept", "application/json, application/yaml;q=0.9, text/yaml;q=0.8, */*;q=0.1")
	req.Header.Set("User-Agent", "rangka-openapi-import")
	resp, err := c.Do(req)
	if err != nil {
		if errors.Is(err, connectors.ErrEgressRefused) {
			return nil, fail("fetch_refused", "%s: %v (read a spec on a private address from a file)", u.Host, err)
		}
		return nil, fail("fetch_failed", "%v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fail("fetch_failed", "%s answered HTTP %d", u.Redacted(), resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, MaxSize+1))
	if err != nil {
		return nil, fail("fetch_failed", "%v", err)
	}
	if len(b) > MaxSize {
		return nil, fail("spec_too_large", "%s is larger than %d bytes", u.Redacted(), MaxSize)
	}
	return b, nil
}
