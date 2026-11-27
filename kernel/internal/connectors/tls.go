package connectors

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// mTLS client certificates (contract 0077 §3): auth.tls names the auth field of a PEM certificate (with any
// intermediates) and the secret auth field of its PEM private key. Every action presents the pair on its TLS connection.

// neverSent lists the auth fields that only sign and are never sent (contract 0077 §4): the key of rsa-sha256 and
// aws-sigv4, and auth.tls.client_key. An HMAC key keeps contract 0002's rules.
func neverSent(c map[string]any) map[string]bool {
	out := map[string]bool{}
	auth := meta.AsMap(c["auth"])
	field := func(m map[string]any, k string) string {
		return strings.TrimPrefix(strings.TrimSpace(meta.Str(m, k)), "auth.")
	}
	if sg := meta.AsMap(auth["sign"]); sg != nil {
		switch strings.ToLower(meta.Str(sg, "alg")) {
		case "rsa-sha256", "aws-sigv4":
			if k := field(sg, "key"); k != "" {
				out[k] = true
			}
		}
	}
	if k := field(meta.AsMap(auth["tls"]), "client_key"); k != "" {
		out[k] = true
	}
	return out
}

// pemText undoes a PEM pasted into one line with literal \n (an environment variable).
func pemText(s string) string {
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "\n") && strings.Contains(s, `\n`) {
		s = strings.ReplaceAll(s, `\n`, "\n")
	}
	return s
}

// clientCert reads and parses the org's certificate pair; id is a fingerprint of the pair, so a rotated one gets a
// new connection pool.
func (r *Resolver) clientCert(ctx context.Context, org, connector string, spec map[string]any) (*tls.Certificate, string, error) {
	read := func(k string) (string, error) {
		f := strings.TrimPrefix(strings.TrimSpace(meta.Str(spec, k)), "auth.")
		if f == "" {
			return "", fmt.Errorf("auth.tls needs %s", k)
		}
		v, have, err := r.authValue(ctx, org, connector, f)
		if err != nil {
			return "", err
		}
		if !have || strings.TrimSpace(v) == "" {
			return "", fmt.Errorf("%w: %s.%s is not set", ErrNeedsAuth, connector, f)
		}
		return pemText(v), nil
	}
	certPEM, err := read("client_cert")
	if err != nil {
		return nil, "", err
	}
	keyPEM, err := read("client_key")
	if err != nil {
		return nil, "", err
	}
	pair, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM))
	if err != nil {
		// crypto/tls names what is wrong (no PEM data, a mismatch), never the content
		return nil, "", fmt.Errorf("%w: auth.tls of %s: %v", ErrKeyInvalid, connector, err)
	}
	sum := sha256.Sum256([]byte(certPEM + "\x00" + keyPEM))
	return &pair, hex.EncodeToString(sum[:]), nil
}

// clientCertRef is a parsed certificate pair: id fingerprints the pair, slot is the (org, connector) it belongs to.
type clientCertRef struct {
	cert     *tls.Certificate
	id, slot string
}

// certCache holds one transport per (org, connector) slot, made from the egress-guarded transport with the slot's
// certificate. A slot whose certificate changed (a rotation), or whose guarded transport differs, replaces its entry
// and closes the old transport's idle connections; past maxCertTransports slots every entry is dropped the same way.
// It is the only cache that holds a certificate.
type certCache struct {
	sync.Mutex
	m map[string]certEntry
}

type certEntry struct {
	base *http.Transport // the guarded transport it was made from
	id   string
	t    *http.Transport
	// http1: the transport speaks HTTP/1.1 only (contract 0085 §3)
	http1 bool
}

const maxCertTransports = 256

// with returns c (already guarded) with a transport that presents cert.
func (cc *certCache) with(c *http.Client, company bool, cert *clientCertRef, http1 bool) (*http.Client, error) {
	var base *http.Transport
	switch b := c.Transport.(type) {
	case nil:
		base = http.DefaultTransport.(*http.Transport)
	case *http.Transport:
		base = b
	default:
		// a transport the kernel cannot configure (or the egress refusal): sending without the certificate would only
		// fail at the vendor, so say why here
		return nil, errors.New("the HTTP transport cannot present a client certificate")
	}
	slot := fmt.Sprintf("%t|%s", company, cert.slot)
	cc.Lock()
	defer cc.Unlock()
	e, ok := cc.m[slot]
	// every action of a connector shares its auth.sign, so http1 is the same on every call of a slot
	if !ok || e.id != cert.id || e.base != base || e.http1 != http1 {
		if ok {
			e.t.CloseIdleConnections()
			delete(cc.m, slot)
		}
		if cc.m == nil || len(cc.m) >= maxCertTransports {
			for _, old := range cc.m {
				old.t.CloseIdleConnections()
			}
			cc.m = map[string]certEntry{}
		}
		t := base.Clone() // keeps the guard's DialContext and Proxy = nil
		cfg := &tls.Config{}
		if t.TLSClientConfig != nil {
			cfg = t.TLSClientConfig.Clone()
		}
		cfg.Certificates = []tls.Certificate{*cert.cert}
		cfg.GetClientCertificate = nil
		cfg.ClientSessionCache = nil // a resumed session never carries another slot's identity
		if cfg.MinVersion < tls.VersionTLS12 {
			cfg.MinVersion = tls.VersionTLS12
		}
		t.TLSClientConfig = cfg
		if http1 {
			onlyHTTP1(t)
		}
		e = certEntry{base: base, id: cert.id, t: t, http1: http1}
		cc.m[slot] = e
	}
	out := *c
	out.Transport = e.t
	return &out, nil
}
