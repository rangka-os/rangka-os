package api

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/net/idna"
)

// corsOrigins are the browser origins that may call the kernel with credentials: the kernel's own origin (the
// scheme and host of auth.issuer) and RANGKA_CORS_ORIGINS (exact origins, separated by commas or spaces). There
// is no wildcard and no suffix match: each origin is scheme://host[:port], compared exactly after lower-casing
// and dropping a default port.
type corsOrigins struct {
	once sync.Once
	list map[string]bool
	env  string // tests; "" = read RANGKA_CORS_ORIGINS
}

func (c *corsOrigins) load(issuer string, log func(format string, args ...any)) {
	c.once.Do(func() {
		c.list = map[string]bool{}
		if o := issuerOrigin(issuer); o != "" {
			c.list[o] = true
		}
		raw := c.env
		if raw == "" {
			raw = os.Getenv("RANGKA_CORS_ORIGINS")
		}
		for _, f := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
			o, ok := normOrigin(f)
			if !ok {
				if log != nil {
					log("RANGKA_CORS_ORIGINS: %q is not an origin (scheme://host[:port], http or https, no path or wildcard); ignored", f)
				}
				continue
			}
			c.list[o] = true
		}
	})
}

// normOrigin is raw as a browser serialises an Origin: lower-case scheme://host[:port] without a default port.
// It refuses "null", wildcards, paths, queries, user info and schemes other than http and https.
func normOrigin(raw string) (string, bool) {
	raw = strings.TrimSuffix(strings.TrimSpace(raw), "/")
	if raw == "" || strings.Contains(raw, "*") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Opaque != "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname())
	if (scheme != "http" && scheme != "https") || host == "" {
		return "", false
	}
	// browsers send an internationalised host as punycode
	if !isASCII(host) {
		a, err := idna.Lookup.ToASCII(host)
		if err != nil || a == "" {
			return "", false
		}
		host = strings.ToLower(a)
	}
	port := ""
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return "", false
		}
		if !(scheme == "http" && n == 80) && !(scheme == "https" && n == 443) {
			port = strconv.Itoa(n)
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return "", false
	}
	if port == "" && strings.Contains(host, ":") { // IPv6 literal
		return scheme + "://[" + host + "]", true
	}
	if port == "" {
		return scheme + "://" + host, true
	}
	return scheme + "://" + net.JoinHostPort(host, port), true
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// issuerOrigin is the origin of auth.issuer, which may carry a path; "" when it is not an http(s) URL.
func issuerOrigin(issuer string) string {
	u, err := url.Parse(strings.TrimSpace(issuer))
	if err != nil || u.Host == "" {
		return ""
	}
	o, _ := normOrigin(u.Scheme + "://" + u.Host)
	return o
}

// originAllowed reports whether a browser on origin o may call the kernel with credentials.
func (s *Server) originAllowed(o string) bool {
	s.loadCORSOrigins()
	n, ok := normOrigin(o)
	return ok && s.corsOrigins.list[n]
}

// loadCORSOrigins reads the allow-list once (Handler calls it, so a bad RANGKA_CORS_ORIGINS entry is logged at start).
func (s *Server) loadCORSOrigins() {
	issuer := ""
	if s.Auth != nil {
		issuer = s.Auth.Issuer
	}
	s.corsOrigins.load(issuer, s.Log)
}

// corsPath is a path that answers browsers on allowed origins with credentialed CORS.
func corsPath(p string) bool {
	return strings.HasPrefix(p, "/api/") || p == "/mcp" || strings.HasPrefix(p, "/auth/") || strings.HasPrefix(p, "/oauth/")
}

// publicOAuthPath is an OpenID endpoint that public clients call from any origin. None of them reads a cookie:
// discovery and JWKS are public, the token endpoint takes the code and PKCE verifier in the body, userinfo takes
// a Bearer access token. They answer "Access-Control-Allow-Origin: *" without Allow-Credentials.
func publicOAuthPath(p string) bool {
	return p == "/.well-known/openid-configuration" || p == "/oauth/jwks" || p == "/oauth/token" || p == "/oauth/userinfo"
}

// cors answers browsers. Credentialed CORS only for an allowed origin (corsOrigins); any other origin gets no
// Access-Control-* headers and its preflight is refused. The public OpenID endpoints allow every origin without
// credentials. State-changing requests that do not carry a Bearer token are refused from a foreign origin
// (sameOriginWrite), which CORS alone does not stop: a form post or simple request is sent with the cookies
// either way, only its answer is hidden.
func (s *Server) cors(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Auth != nil && s.Auth.DevOpen && !s.devOpenHost(r.Host) {
			writeError(w, http.StatusForbidden, "host_not_allowed", "a --dev-open kernel answers only on localhost, a loopback address or the auth.issuer host")
			return
		}
		o := r.Header.Get("Origin")
		preflight := r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != ""
		switch {
		case publicOAuthPath(r.URL.EscapedPath()):
			w.Header().Add("Vary", "Origin")
			if o != "" {
				w.Header().Set("Access-Control-Allow-Origin", "*")
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
				if preflight {
					w.WriteHeader(http.StatusNoContent)
					return
				}
			}
		case corsPath(r.URL.EscapedPath()):
			w.Header().Add("Vary", "Origin")
			if o != "" && s.originAllowed(o) {
				w.Header().Set("Access-Control-Allow-Origin", o)
				w.Header().Set("Access-Control-Allow-Credentials", "true")
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Idempotency-Key, Mcp-Session-Id, Mcp-Protocol-Version, Rangka-Edge-Sync")
				w.Header().Set("Access-Control-Expose-Headers", "Idempotency-Replayed, Location, Retry-After")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
				if preflight {
					w.WriteHeader(http.StatusNoContent)
					return
				}
			} else if preflight {
				writeError(w, http.StatusForbidden, "origin_not_allowed", "this origin may not call the kernel from a browser (RANGKA_CORS_ORIGINS)")
				return
			}
		}
		if !s.sameOriginWrite(r) {
			writeError(w, http.StatusForbidden, "origin_not_allowed", "a request from another origin may not change anything here (RANGKA_CORS_ORIGINS)")
			return
		}
		h.ServeHTTP(w, r)
	})
}

// sameOriginWrite reports whether a request may go on as far as its origin is concerned. Reads always may.
// Writes that authenticate otherwise than by a cookie or the dev-open owner may too: a Bearer token (a browser
// sends Authorization only after a preflight the allow-list passed), webhooks under /hooks/ (signed, server to
// server), customer portal routes under /p/ (the link token in the path, sent with credentials omitted), the
// OAuth token endpoint (code and verifier in the body) and /_rangka/ (its own header token). Every other write
// must come from the kernel's own origin or an allowed one:
//   - Sec-Fetch-Site same-origin or none (set by the browser, a page cannot forge it) passes;
//   - otherwise an Origin must be allowed (corsOrigins), or, from a browser that sends no Sec-Fetch-Site, name
//     the host the request was sent to (Host, or X-Forwarded-Host from RANGKA_TRUSTED_PROXIES);
//   - no Origin and no Sec-Fetch-Site (curl, servers) passes; Sec-Fetch-Site same-site or cross-site without an
//     Origin does not.
func (s *Server) sameOriginWrite(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		return true
	}
	// the escaped path, as the mux routes it: "/p%2Fx" is one segment there, not a portal route
	p := r.URL.EscapedPath()
	if strings.HasPrefix(p, "/hooks/") || strings.HasPrefix(p, "/p/") || strings.HasPrefix(p, "/_rangka/") || p == "/oauth/token" {
		return true
	}
	sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if sfs == "same-origin" || sfs == "none" {
		return true
	}
	o := r.Header.Get("Origin")
	if o == "" {
		return sfs == ""
	}
	if s.originAllowed(o) {
		return true
	}
	return sfs == "" && s.requestHostOrigin(r, o)
}

// requestHostOrigin reports whether origin o names the host the request was addressed to: the Host header, or
// the X-Forwarded-Host a trusted proxy (RANGKA_TRUSTED_PROXIES) set. The scheme is not compared: behind a proxy
// that ends TLS the kernel cannot tell it.
func (s *Server) requestHostOrigin(r *http.Request, o string) bool {
	u, err := url.Parse(o)
	if err != nil || u.Host == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	want := strings.ToLower(u.Host)
	same := func(h string) bool {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			return false
		}
		return h == want || (scheme == "https" && h == want+":443") || (scheme == "http" && h == want+":80")
	}
	if same(r.Host) {
		return true
	}
	fwd := r.Header.Get("X-Forwarded-Host")
	if fwd == "" {
		return false
	}
	s.proxies.load(s.Log)
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	a, err := netip.ParseAddr(host)
	if err != nil || !s.proxies.trusts(a) {
		return false
	}
	first, _, _ := strings.Cut(fwd, ",")
	return same(first)
}

// devOpenHost reports whether a --dev-open kernel answers a request sent to host (the Host header): localhost,
// *.localhost, a loopback address or the host of auth.issuer. Any other name could be a DNS-rebinding domain
// pointed at this machine, whose page is same-origin to itself and would act as the owner without a credential.
func (s *Server) devOpenHost(host string) bool {
	h := host
	if hh, _, err := net.SplitHostPort(host); err == nil {
		h = hh
	}
	h = strings.ToLower(strings.TrimSuffix(strings.Trim(h, "[]"), "."))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if a, err := netip.ParseAddr(h); err == nil && a.Unmap().IsLoopback() {
		return true
	}
	if u, err := url.Parse(strings.TrimSpace(s.Auth.Issuer)); err == nil && u.Hostname() != "" {
		return strings.EqualFold(u.Hostname(), h)
	}
	return false
}
