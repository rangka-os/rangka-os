package s3

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// ErrOwnAddress is a connection to the kernel's own database or listen address (contract 0097 §2).
var ErrOwnAddress = errors.New("s3: the endpoint is the kernel's own service")

// Guard refuses connections to the kernel's own database and listen address. The operator's endpoint is otherwise
// trusted: the connector egress policy does not apply to it (contract 0097 §2).
//
// feat/connector-db-bus (contract 0094, connectors.OwnAddresses) resolves the same pairs for db and mqtt dials;
// when both are merged one helper can serve both.
type Guard struct {
	own   map[netip.AddrPort]string // address -> what it is
	ports map[uint16]string         // a listen address on every interface: port -> what it is
	loop  map[uint16]string         // an own loopback address: every loopback address (127/8, ::1) on that port
	local map[netip.Addr]bool       // this machine's addresses (for ports)
}

// NewGuard resolves every host of the database URL (fallbacks included) and the listen address (host:port;
// an empty or unspecified host is every local address on that port). Empty arguments add nothing. A host name that
// does not resolve now is skipped: the kernel could not reach it either.
func NewGuard(databaseURL, listen string) (*Guard, error) {
	g := &Guard{own: map[netip.AddrPort]string{}, ports: map[uint16]string{}, loop: map[uint16]string{}, local: map[netip.Addr]bool{}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if databaseURL != "" {
		pc, err := pgconn.ParseConfig(databaseURL)
		if err != nil {
			return nil, fmt.Errorf("s3: guard: the database URL does not parse: %w", err)
		}
		hosts := []struct {
			host string
			port uint16
		}{{pc.Host, pc.Port}}
		for _, f := range pc.Fallbacks {
			hosts = append(hosts, struct {
				host string
				port uint16
			}{f.Host, f.Port})
		}
		for _, h := range hosts {
			if h.host == "" || strings.HasPrefix(h.host, "/") { // a unix socket is not reachable over TCP
				continue
			}
			g.add(ctx, h.host, h.port, "database")
		}
	}
	if listen != "" {
		host, ps, err := net.SplitHostPort(listen)
		if err != nil {
			return nil, fmt.Errorf("s3: guard: listen address %q: %w", listen, err)
		}
		p, err := strconv.ParseUint(ps, 10, 16)
		if err != nil {
			return nil, fmt.Errorf("s3: guard: listen port %q", ps)
		}
		ip, perr := netip.ParseAddr(host)
		if host == "" || (perr == nil && ip.IsUnspecified()) {
			g.ports[uint16(p)] = "listen address"
			if addrs, err := net.InterfaceAddrs(); err == nil {
				for _, a := range addrs {
					if n, ok := a.(*net.IPNet); ok {
						if ip, ok := netip.AddrFromSlice(n.IP); ok {
							g.local[ip.Unmap()] = true
						}
					}
				}
			}
		} else {
			g.add(ctx, host, uint16(p), "listen address")
		}
	}
	return g, nil
}

func (g *Guard) add(ctx context.Context, host string, port uint16, what string) {
	var ips []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip}
	} else if ips, err = net.DefaultResolver.LookupNetIP(ctx, "ip", host); err != nil {
		return
	}
	for _, ip := range ips {
		ip = ip.Unmap()
		g.own[netip.AddrPortFrom(ip, port)] = what
		if ip.IsLoopback() { // Postgres on 127.0.0.1 usually listens on ::1 too, and 127.0.0.2 is the same host
			g.loop[port] = what
		}
	}
}

// Check refuses a remote address that is one of the kernel's own.
func (g *Guard) Check(addr string) error {
	if g == nil {
		return nil
	}
	ap, err := netip.ParseAddrPort(addr)
	if err != nil {
		return fmt.Errorf("%w: cannot read the address %q", ErrOwnAddress, addr)
	}
	ip := ap.Addr().Unmap()
	if ip.Is6() && ip.Zone() != "" {
		ip = ip.WithZone("")
	}
	if what, ok := g.own[netip.AddrPortFrom(ip, ap.Port())]; ok {
		return fmt.Errorf("%w: %s is the kernel's %s; point %s at the object store", ErrOwnAddress, addr, what, EnvEndpoint)
	}
	if what, ok := g.loop[ap.Port()]; ok && (ip.IsLoopback() || ip.IsUnspecified()) {
		return fmt.Errorf("%w: %s is the kernel's %s; point %s at the object store", ErrOwnAddress, addr, what, EnvEndpoint)
	}
	if what, ok := g.ports[ap.Port()]; ok && (ip.IsLoopback() || ip.IsUnspecified() || g.local[ip]) {
		return fmt.Errorf("%w: %s is the kernel's %s; point %s at the object store", ErrOwnAddress, addr, what, EnvEndpoint)
	}
	return nil
}
