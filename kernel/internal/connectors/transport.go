package connectors

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rangka-os/rangka-os/kernel/internal/jobs"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// Shared parts of the db: and mqtt: transports (contract 0094): the block rendered for one org, TLS with an optional
// pinned CA, a dial through the egress policy with the operator's private-network allowance, and coded errors.

// privateSpace is where RANGKA_CONNECTOR_PRIVATE_NETS entries must lie (contract 0094 §3).
var privateSpace = func() []*net.IPNet {
	var out []*net.IPNet
	for _, c := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "fc00::/7"} {
		_, n, _ := net.ParseCIDR(c)
		out = append(out, n)
	}
	return out
}()

// ParsePrivateNets reads RANGKA_CONNECTOR_PRIVATE_NETS: CIDRs inside private space only, so loopback (the kernel's
// own sidecars), link-local (the cloud metadata address) and public ranges can never be allowed this way.
func ParsePrivateNets(v string) ([]*net.IPNet, error) {
	var out []*net.IPNet
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		_, n, err := net.ParseCIDR(s)
		if err != nil {
			return nil, fmt.Errorf("RANGKA_CONNECTOR_PRIVATE_NETS: %v", err)
		}
		inside := false
		ones, _ := n.Mask.Size()
		for _, p := range privateSpace {
			pOnes, _ := p.Mask.Size()
			if p.Contains(n.IP) && ones >= pOnes && len(p.IP) == len(n.IP) {
				inside = true
			}
		}
		if !inside {
			return nil, fmt.Errorf("RANGKA_CONNECTOR_PRIVATE_NETS: %s is not inside private space (10/8, 172.16/12, 192.168/16, 100.64/10, fc00::/7)", s)
		}
		out = append(out, n)
	}
	return out, nil
}

// block is a connector's db: or mqtt: block rendered for one org, in memory only.
type block struct {
	vals     map[string]string
	password string
	scrub    *Scrubber
}

func (b *block) get(k string) string { return b.vals[k] }

// renderBlock fills every text value of the connector's kind: block with the org's auth values and the settings. A
// required auth field that is unset is ErrNeedsAuth; the password, when the block has one, must be exactly
// {auth.<secret field>} (configErr otherwise).
func (r *Resolver) renderBlock(ctx context.Context, org, connector string, c map[string]any, kind string, configErr error) (*block, error) {
	spec := meta.AsMap(c[kind])
	if spec == nil {
		return nil, &jobs.Permanent{Err: fmt.Errorf("%w: connector %s has no %s: block", configErr, connector, kind)}
	}
	scrub, err := r.Scrubber(ctx, org, connector)
	if err != nil {
		return nil, err
	}
	set := settings(c)
	var lookupErr error
	lookup := func(name string, _, _ bool) (any, bool) {
		head, rest, dotted := strings.Cut(name, ".")
		switch {
		case dotted && head == "auth":
			val, have, err := r.authValue(ctx, org, connector, rest)
			if err != nil {
				lookupErr = err
				return nil, false
			}
			if !have || val == "" {
				if fieldRequired(c, rest) && lookupErr == nil {
					lookupErr = fmt.Errorf("%w: %s.%s is not set", ErrNeedsAuth, connector, rest)
				}
				return nil, false
			}
			return val, true
		case dotted && head == "settings":
			v, ok := set[rest]
			return v, ok && v != nil
		case !dotted:
			v, ok := set[name]
			return v, ok && v != nil
		}
		return nil, false
	}
	out := &block{vals: map[string]string{}, scrub: scrub}
	for k, x := range spec {
		if _, isText := x.(string); !isText {
			continue
		}
		v := template(x, false, lookup)
		if v != nil {
			out.vals[k] = strings.TrimSpace(fmt.Sprint(v))
		}
	}
	if pw, has := spec["password"].(string); has {
		m := placeholder.FindStringSubmatch(pw)
		field, isAuth := "", false
		if m != nil && m[0] == pw {
			field, isAuth = strings.CutPrefix(m[1], "auth.")
		}
		if !isAuth || !secretFields(c)[field] {
			return nil, &jobs.Permanent{Err: fmt.Errorf("%w: %s.password of %s must be {auth.<secret field>}", configErr, kind, connector)}
		}
		out.password = out.vals["password"]
		delete(out.vals, "password")
	}
	if lookupErr != nil {
		return nil, lookupErr
	}
	return out, nil
}

// checkHost refuses a host outside hosts: when the connector declares it (a company connector must, contract 0033
// §2): the password goes nowhere else.
func checkHost(c map[string]any, connector, host string) error {
	if host == "" {
		return fmt.Errorf("%w: %s has no server host", ErrNeedsAuth, connector)
	}
	_, declared := c["hosts"].([]any)
	if !declared {
		_, declared = meta.AsMap(meta.AsMap(c["experimental"]))["hosts"].([]any)
	}
	if declared && !allowedHosts(c)[strings.ToLower(host)] {
		return fmt.Errorf("%w: %s may not send its password to %s", ErrHostRefused, connector, host)
	}
	return nil
}

// ErrTLSConfig is a tls, ca or server_name value the kernel cannot use; the transport reports it under its own code.
var ErrTLSConfig = errors.New("tls_config")

// transportTLS builds the TLS configuration of contract 0094 §1.3: verify-full checks the chain and the name,
// verify-ca the chain only (with a pinned CA). ca pins the trust to that PEM; without it the system roots are used.
func transportTLS(mode, ca, serverName, host string) (*tls.Config, error) {
	if mode == "" {
		mode = "verify-full"
	}
	var roots *x509.CertPool
	if strings.TrimSpace(ca) != "" {
		roots = x509.NewCertPool()
		if !roots.AppendCertsFromPEM([]byte(ca)) {
			return nil, fmt.Errorf("%w: ca is not a PEM certificate", ErrTLSConfig)
		}
	}
	name := serverName
	if name == "" {
		name = host
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: name}
	switch mode {
	case "verify-full":
	case "verify-ca":
		if roots == nil {
			return nil, fmt.Errorf("%w: verify-ca needs ca", ErrTLSConfig)
		}
		// the chain is checked against the pinned CA, the name is not (a private server known by its address)
		cfg.InsecureSkipVerify = true
		cfg.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("tls: the server sent no certificate")
			}
			opts := x509.VerifyOptions{Roots: roots, Intermediates: x509.NewCertPool()}
			for _, c := range cs.PeerCertificates[1:] {
				opts.Intermediates.AddCert(c)
			}
			_, err := cs.PeerCertificates[0].Verify(opts)
			return err
		}
	default:
		return nil, fmt.Errorf("%w: tls %q (use verify-full or verify-ca)", ErrTLSConfig, mode)
	}
	return cfg, nil
}

// dialRecord keeps the address a transport connection reached over a private network, for the audit row.
type dialRecord struct {
	mu      sync.Mutex
	private string
}

func (d *dialRecord) set(addr string) {
	d.mu.Lock()
	d.private = addr
	d.mu.Unlock()
}

func (d *dialRecord) get() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.private
}

// transportDial dials through the egress policy: a catalogue connector follows the platform's policy, a company
// connector reaches public addresses only, and, when its block says network: private, the operator's
// RANGKA_CONNECTOR_PRIVATE_NETS as well (contract 0094 §3). An address reached through that allowance is recorded.
func (rt *Runtime) transportDial(connector string, private bool, rec *dialRecord, timeout time.Duration) func(ctx context.Context, network, addr string) (net.Conn, error) {
	company := meta.IsCompanyConnector(connector)
	e := rt.Egress
	if company {
		e = e.forCompany()
	}
	allowPrivate := company && private && len(rt.Egress.Private) > 0
	d := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	own := func(address string) error {
		if ap, err := netip.ParseAddrPort(address); err == nil {
			ap = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
			for _, o := range rt.Own {
				if o == ap {
					return fmt.Errorf("%w: %s is the kernel's own service", ErrEgressRefused, address)
				}
			}
		}
		return nil
	}
	d.Control = func(_, address string, _ syscall.RawConn) error { return own(address) }
	if e.Public {
		d.Control = func(network, address string, c syscall.RawConn) error {
			if err := own(address); err != nil {
				return err
			}
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return fmt.Errorf("%w: %s", ErrEgressRefused, address)
			}
			ip := net.ParseIP(host)
			if ip != nil && allowPrivate {
				for _, n := range rt.Egress.Private {
					if n.Contains(ip) {
						rec.set(address)
						return nil
					}
				}
			}
			return e.control(network, address, c)
		}
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if e.lookup != nil {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if net.ParseIP(host) == nil {
				addrs, err := e.lookup(ctx, host)
				if err != nil || len(addrs) == 0 {
					return nil, fmt.Errorf("lookup %s: %v", host, err)
				}
				addr = net.JoinHostPort(addrs[0], port)
			}
		}
		return d.DialContext(ctx, network, addr)
	}
}

// OwnAddresses are the kernel's own database (every host of DATABASE_URL) and its listening address, as IP:port
// pairs that db: and mqtt: connections may never reach, whatever the egress policy and the private allowance say
// (review M3): a company connector on a shared network must not dial the kernel's database. An unspecified listen
// host stands for every local address.
func OwnAddresses(databaseURL, listen string, lookup func(host string) ([]string, error)) []netip.AddrPort {
	var out []netip.AddrPort
	add := func(host string, port uint16) {
		if host == "" || strings.HasPrefix(host, "/") || port == 0 {
			return
		}
		var ips []string
		if ip := net.ParseIP(host); ip != nil {
			ips = []string{host}
		} else if l, err := lookup(host); err == nil {
			ips = l
		}
		for _, s := range ips {
			a, err := netip.ParseAddr(s)
			if err != nil {
				continue
			}
			a = a.Unmap()
			if a.IsUnspecified() {
				for _, l := range localAddrs() {
					out = append(out, netip.AddrPortFrom(l, port))
				}
				continue
			}
			out = append(out, netip.AddrPortFrom(a, port))
		}
	}
	if cfg, err := pgconn.ParseConfig(databaseURL); err == nil && databaseURL != "" {
		add(cfg.Host, cfg.Port)
		for _, f := range cfg.Fallbacks {
			add(f.Host, f.Port)
		}
	}
	if h, p, err := net.SplitHostPort(listen); err == nil {
		if n, err := strconv.Atoi(p); err == nil && n > 0 && n < 65536 {
			if h == "" {
				h = "0.0.0.0"
			}
			add(h, uint16(n))
		}
	}
	return out
}

// localAddrs are the machine's own addresses, loopback included.
func localAddrs() []netip.Addr {
	out := []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::1")}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if x, ok := netip.AddrFromSlice(n.IP); ok {
				out = append(out, x.Unmap())
			}
		}
	}
	return out
}

// failCoded audits connector.error with the first code in codes that err matches (else call_failed) and returns
// the error the queue sees: codes are never retried, call_failed is retried unless retry is false.
func (rt *Runtime) failCoded(ctx context.Context, org, connector, action string, scrub *Scrubber, err error, codes []error, retry bool) error {
	if scrub == nil {
		if s, e := rt.Scrubber(ctx, org, connector); e == nil {
			scrub = s
		}
	}
	if errors.Is(err, ErrNeedsAuth) || errors.Is(err, ErrHostRefused) || (errors.Is(err, ErrEgressRefused) && meta.IsCompanyConnector(connector)) {
		return rt.fail(ctx, org, connector, action, nil, err)
	}
	code := ""
	for _, e := range append(codes, ErrEgressRefused) {
		if errors.Is(err, e) {
			code = e.Error()
			break
		}
	}
	var perm *jobs.Permanent
	if code != "" || errors.As(err, &perm) {
		retry = false
	}
	if code == "" {
		code = "call_failed"
	}
	msg := strings.TrimPrefix(scrub.String(err.Error()), code+": ") // one code prefix
	if aerr := store.Audit(context.WithoutCancel(ctx), rt.DB, org, "connector:"+connector, "connector.error", "connector/"+connector,
		action+": "+msg, map[string]any{"action": action, "code": code}); aerr != nil {
		rt.logf("connectors: audit: %v", aerr)
	}
	out := &CallError{Message: code + ": " + msg, Retryable: retry}
	if !retry {
		return &jobs.Permanent{Err: out}
	}
	return out
}
