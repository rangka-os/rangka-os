package push

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// MaxEndpoint is the longest Web Push endpoint accepted (contract 0098 §4).
const MaxEndpoint = 1024

// ErrBadEndpoint is a Web Push endpoint the kernel will not send to.
var ErrBadEndpoint = errors.New("bad_endpoint")

// hostAllowed reports whether host (with port, "" for the default) is in the list: the host itself or a subdomain,
// on port 443; an entry "host:port" also allows that port on that exact host. With anyHost, every host on port 443.
func hostAllowed(host, port string, list []string, anyHost bool) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if port == "" || port == "443" {
		if anyHost {
			return true
		}
		for _, h := range list {
			if host == h || strings.HasSuffix(host, "."+h) {
				return true
			}
		}
		return false
	}
	hp := net.JoinHostPort(host, port)
	for _, h := range list {
		if h == hp {
			return true
		}
	}
	return false
}

// endpointURL checks an endpoint's shape and host against the list: https, no user info or fragment, at most
// MaxEndpoint bytes, port 443 unless the list names host:port. It does not resolve the host.
func endpointURL(raw string, hosts []string, anyHost bool) (*url.URL, error) {
	if raw == "" || len(raw) > MaxEndpoint {
		return nil, fmt.Errorf("%w: endpoint must be 1-%d bytes", ErrBadEndpoint, MaxEndpoint)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Opaque != "" {
		return nil, fmt.Errorf("%w: endpoint must be an https URL", ErrBadEndpoint)
	}
	if u.User != nil || u.Fragment != "" || strings.ContainsAny(raw, " \t\r\n\\") {
		return nil, fmt.Errorf("%w: endpoint must not carry user info, a fragment or spaces", ErrBadEndpoint)
	}
	if !hostAllowed(u.Hostname(), u.Port(), hosts, anyHost) {
		return nil, fmt.Errorf("%w: not a known push service (%s)", ErrBadEndpoint, EnvEndpointHosts)
	}
	return u, nil
}

// CheckEndpoint is the subscribe-time check of a Web Push endpoint (contract 0098 §4): its shape, the host list,
// and every address the host resolves to must be one the egress policy for client-supplied URLs allows. The send
// still dials through that policy, so a name that later resolves elsewhere is refused then.
func (s *Service) CheckEndpoint(ctx context.Context, raw string) error {
	u, err := endpointURL(raw, s.cfg.Hosts(), s.cfg.AnyHost)
	if err != nil {
		return err
	}
	host := u.Hostname()
	var ips []net.IP
	if ip := net.ParseIP(host); ip != nil {
		ips = []net.IP{ip}
	} else {
		lookup := s.Lookup
		if lookup == nil {
			lookup = func(ctx context.Context, h string) ([]net.IP, error) {
				return net.DefaultResolver.LookupIP(ctx, "ip", h)
			}
		}
		ips, err = lookup(ctx, host)
		if err != nil || len(ips) == 0 {
			return fmt.Errorf("%w: %s does not resolve", ErrBadEndpoint, host)
		}
	}
	for _, ip := range ips {
		if s.Allowed != nil && !s.Allowed(ip) {
			return fmt.Errorf("%w: %s is not a public address", ErrBadEndpoint, host)
		}
	}
	return nil
}

// CheckToken checks an FCM registration token: 1-4096 printable ASCII characters without spaces.
func CheckToken(t string) error {
	if t == "" || len(t) > 4096 {
		return errors.New("token must be 1-4096 characters")
	}
	for i := 0; i < len(t); i++ {
		if t[i] <= ' ' || t[i] > '~' {
			return errors.New("token must be printable ASCII without spaces")
		}
	}
	return nil
}

// Host is the host of a Web Push endpoint, for display ("" for anything else).
func Host(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
