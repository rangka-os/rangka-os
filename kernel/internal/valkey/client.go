// Package valkey is a minimal client for Valkey and Redis (RESP2 over TCP or TLS), enough for the kernel's cache and
// realtime fan-out drivers (contract 0136): commands on a small connection pool and one subscriber connection per
// channel. Standard library only (contract 0136, decision 1).
package valkey

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The operator's variables (contract 0136 §1).
const (
	EnvURL     = "RANGKA_VALKEY_URL"
	EnvURLFile = "RANGKA_VALKEY_URL_FILE"
	EnvPrefix  = "RANGKA_VALKEY_PREFIX"
	EnvCAFile  = "RANGKA_VALKEY_CA_FILE"
)

// DefaultPrefix starts every key and channel the kernel uses, so one Valkey can serve other software too.
const DefaultPrefix = "rangka:"

var prefixRe = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

// Secret holds the password so that no fmt verb or JSON encoding prints it (the shape of push.Secret, contract 0098).
type Secret struct{ v *string }

// NewSecret wraps a password; "" is an empty secret.
func NewSecret(s string) Secret {
	if s == "" {
		return Secret{}
	}
	return Secret{v: &s}
}

// Reveal returns the password, for AUTH only.
func (s Secret) Reveal() string {
	if s.v == nil {
		return ""
	}
	return *s.v
}

func (s Secret) mask() string {
	if s.v == nil || *s.v == "" {
		return ""
	}
	return "***"
}

func (s Secret) String() string               { return s.mask() }
func (s Secret) GoString() string             { return `valkey.Secret("` + s.mask() + `")` }
func (s Secret) Format(f fmt.State, _ rune)   { fmt.Fprint(f, s.mask()) }
func (s Secret) MarshalJSON() ([]byte, error) { return json.Marshal(s.mask()) }

// Options say where and how to connect.
type Options struct {
	Addr       string // host:port
	TLS        bool
	ServerName string
	RootCAs    *x509.CertPool // nil: the system roots
	Username   string
	Password   Secret
	DB         int
	// DialTimeout bounds connecting and the handshake (default 5 s); Timeout one command without a context deadline
	// (default 3 s); PoolSize the idle connections kept (default 8).
	DialTimeout time.Duration
	Timeout     time.Duration
	PoolSize    int
}

// Config is the environment's Valkey setting: where to connect and the prefix of every key and channel.
type Config struct {
	Options Options
	Prefix  string
}

// clean drops surrounding whitespace, one pair of quotes and a byte order mark (env files that keep them).
func clean(v string) string {
	v = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(v), "\ufeff"))
	if len(v) >= 2 && (v[0] == '\'' || v[0] == '"') && v[len(v)-1] == v[0] {
		v = strings.TrimSpace(v[1 : len(v)-1])
	}
	return v
}

// FromEnv reads RANGKA_VALKEY_URL (or the file RANGKA_VALKEY_URL_FILE names), RANGKA_VALKEY_PREFIX and
// RANGKA_VALKEY_CA_FILE. ok is false when no URL is set. No error quotes a value or a path.
func FromEnv(getenv func(string) string) (cfg Config, ok bool, err error) {
	raw := clean(getenv(EnvURL))
	if raw == "" {
		if p := clean(getenv(EnvURLFile)); p != "" {
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				return cfg, true, fmt.Errorf("%s: not a readable file", EnvURLFile)
			}
			raw = clean(string(b))
			if raw == "" {
				return cfg, true, fmt.Errorf("%s: the file is empty", EnvURLFile)
			}
		}
	}
	if raw == "" {
		return cfg, false, nil
	}
	opt, err := ParseURL(raw)
	if err != nil {
		return cfg, true, fmt.Errorf("%s: %w", EnvURL, err)
	}
	if p := clean(getenv(EnvCAFile)); p != "" {
		pem, rerr := os.ReadFile(p)
		if rerr != nil {
			return cfg, true, fmt.Errorf("%s: not a readable file", EnvCAFile)
		}
		pool, perr := x509.SystemCertPool()
		if perr != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return cfg, true, fmt.Errorf("%s: no PEM certificate in the file", EnvCAFile)
		}
		opt.RootCAs = pool
	}
	prefix := DefaultPrefix
	if p := clean(getenv(EnvPrefix)); p != "" {
		if !prefixRe.MatchString(p) {
			return cfg, true, fmt.Errorf("%s: use 1 to 64 letters, digits, '_', '.', ':' or '-'", EnvPrefix)
		}
		prefix = p
	}
	return Config{Options: opt, Prefix: prefix}, true, nil
}

// ParseURL reads redis://, rediss://, valkey:// and valkeys:// URLs: [user[:password]@]host[:port][/db]. The
// "s" schemes use TLS. Errors never quote the URL (it can hold the password).
func ParseURL(raw string) (Options, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return Options{}, errors.New("not a URL")
	}
	var opt Options
	switch u.Scheme {
	case "redis", "valkey":
	case "rediss", "valkeys":
		opt.TLS = true
	default:
		return Options{}, errors.New("the scheme must be redis, rediss, valkey or valkeys")
	}
	host := u.Hostname()
	if host == "" {
		return Options{}, errors.New("no host")
	}
	port := u.Port()
	if port == "" {
		port = "6379"
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return Options{}, errors.New("bad port")
	}
	opt.Addr = net.JoinHostPort(host, port)
	opt.ServerName = host
	if u.User != nil {
		opt.Username = u.User.Username()
		if p, ok := u.User.Password(); ok {
			opt.Password = NewSecret(p)
		} else if opt.Username != "" { // redis://secret@host: the one field is the password (requirepass)
			opt.Password, opt.Username = NewSecret(opt.Username), ""
		}
	}
	if p := strings.Trim(u.Path, "/"); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 1<<16 {
			return Options{}, errors.New("the path must be a database number")
		}
		opt.DB = n
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return Options{}, errors.New("query parameters are not read")
	}
	return opt, nil
}

// Client runs commands on pooled connections. Safe for concurrent use.
type Client struct {
	opt    Options
	idle   chan *conn
	closed atomic.Bool
	// Dial opens the TCP connection (tests replace it); nil uses net.Dialer.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// New makes a client; nothing connects until the first command.
func New(opt Options) *Client {
	if opt.DialTimeout <= 0 {
		opt.DialTimeout = 5 * time.Second
	}
	if opt.Timeout <= 0 {
		opt.Timeout = 3 * time.Second
	}
	if opt.PoolSize <= 0 {
		opt.PoolSize = 8
	}
	return &Client{opt: opt, idle: make(chan *conn, opt.PoolSize)}
}

// Addr is the server's host:port (for status pages kept to the operator: it is no secret, but members never see it).
func (c *Client) Addr() string { return c.opt.Addr }

type conn struct {
	nc     net.Conn
	br     *bufio.Reader
	bw     *bufio.Writer
	broken bool
}

func (c *Client) dial(ctx context.Context) (*conn, error) {
	dctx, cancel := context.WithTimeout(ctx, c.opt.DialTimeout)
	defer cancel()
	dial := c.Dial
	if dial == nil {
		d := &net.Dialer{KeepAlive: 30 * time.Second}
		dial = d.DialContext
	}
	nc, err := dial(dctx, "tcp", c.opt.Addr)
	if err != nil {
		return nil, err
	}
	if dl, ok := dctx.Deadline(); ok {
		nc.SetDeadline(dl)
	}
	if c.opt.TLS {
		tc := tls.Client(nc, &tls.Config{ServerName: c.opt.ServerName, RootCAs: c.opt.RootCAs, MinVersion: tls.VersionTLS12})
		if err := tc.HandshakeContext(dctx); err != nil {
			nc.Close()
			return nil, fmt.Errorf("valkey: tls: %w", err)
		}
		nc = tc
	}
	cn := &conn{nc: nc, br: bufio.NewReaderSize(nc, 16<<10), bw: bufio.NewWriterSize(nc, 16<<10)}
	if pw := c.opt.Password.Reveal(); pw != "" {
		args := []any{"AUTH", pw}
		if c.opt.Username != "" {
			args = []any{"AUTH", c.opt.Username, pw}
		}
		if _, err := cn.do(args); err != nil {
			nc.Close()
			var se *Error
			if errors.As(err, &se) { // never echo the server's text: it is short, but say only what failed
				return nil, errors.New("valkey: AUTH refused")
			}
			return nil, err
		}
	}
	if c.opt.DB != 0 {
		if _, err := cn.do([]any{"SELECT", c.opt.DB}); err != nil {
			nc.Close()
			return nil, err
		}
	}
	nc.SetDeadline(time.Time{})
	return cn, nil
}

// do writes one command and reads its reply on cn (deadlines are the caller's).
func (cn *conn) do(args []any) (Reply, error) {
	if err := writeCommand(cn.bw, args); err != nil {
		return Reply{}, err
	}
	if err := cn.bw.Flush(); err != nil {
		cn.broken = true
		return Reply{}, err
	}
	rep, err := readReply(cn.br)
	if err != nil {
		cn.broken = true
		return Reply{}, err
	}
	if rep.Kind == KindError {
		return rep, &Error{Msg: rep.Str}
	}
	return rep, nil
}

func (c *Client) get(ctx context.Context) (cn *conn, pooled bool, err error) {
	if c.closed.Load() {
		return nil, false, errors.New("valkey: client closed")
	}
	select {
	case cn := <-c.idle:
		return cn, true, nil
	default:
	}
	cn, err = c.dial(ctx)
	return cn, false, err
}

func (c *Client) put(cn *conn) {
	if cn.broken || c.closed.Load() {
		cn.nc.Close()
		return
	}
	select {
	case c.idle <- cn:
	default:
		cn.nc.Close()
	}
}

// Do runs one command: Do(ctx, "SET", key, value, "PX", 5000). Arguments are strings, byte slices or integers. An
// error reply comes back as *Error with the reply.
func (c *Client) Do(ctx context.Context, args ...any) (Reply, error) {
	cn, pooled, err := c.get(ctx)
	if err != nil {
		return Reply{}, err
	}
	rep, err := c.run(ctx, cn, args)
	if err != nil && pooled && cn.broken && ctx.Err() == nil {
		// an idle connection the server closed meanwhile (a restart, an idle timeout): once more on a new one. The
		// commands the kernel sends tolerate a repeat (a second INCR only drops more cache, a second PUBLISH is one
		// more refresh hint).
		if cn, err = c.dial(ctx); err != nil {
			return Reply{}, err
		}
		rep, err = c.run(ctx, cn, args)
	}
	return rep, err
}

func (c *Client) run(ctx context.Context, cn *conn, args []any) (Reply, error) {
	dl, ok := ctx.Deadline()
	if !ok {
		dl = time.Now().Add(c.opt.Timeout)
	}
	cn.nc.SetDeadline(dl)
	stop := context.AfterFunc(ctx, func() { cn.nc.SetDeadline(time.Unix(1, 0)) }) // a cancelled context ends the wait
	rep, err := cn.do(args)
	if !stop() {
		cn.broken = true
	}
	cn.nc.SetDeadline(time.Time{})
	c.put(cn)
	return rep, err
}

// Ping checks the server answers.
func (c *Client) Ping(ctx context.Context) error {
	rep, err := c.Do(ctx, "PING")
	if err != nil {
		return err
	}
	if rep.Str != "PONG" {
		return ErrProtocol
	}
	return nil
}

// Close closes the idle connections; later commands fail. Subscriptions end with their contexts.
func (c *Client) Close() {
	if c.closed.Swap(true) {
		return
	}
	for {
		select {
		case cn := <-c.idle:
			cn.nc.Close()
		default:
			return
		}
	}
}

// Subscribe holds one connection subscribed to channel and calls fn with each message's payload until ctx ends or
// the connection fails (the error says which; ctx.Err() after a cancel). ready, when not nil, runs once the
// subscription is confirmed. A PING every PingEvery keeps the connection checked: no answer within three intervals
// ends it, so a silent network failure is noticed.
func (c *Client) Subscribe(ctx context.Context, channel string, ready func(), fn func(payload []byte)) error {
	if c.closed.Load() {
		return errors.New("valkey: client closed")
	}
	cn, err := c.dial(ctx)
	if err != nil {
		return err
	}
	defer cn.nc.Close()
	stop := context.AfterFunc(ctx, func() { cn.nc.Close() })
	defer stop()
	var wmu sync.Mutex
	write := func(args ...any) error {
		wmu.Lock()
		defer wmu.Unlock()
		cn.nc.SetWriteDeadline(time.Now().Add(c.opt.Timeout))
		if err := writeCommand(cn.bw, args); err != nil {
			return err
		}
		return cn.bw.Flush()
	}
	if err := write("SUBSCRIBE", channel); err != nil {
		return orCtx(ctx, err)
	}
	every := PingEvery
	done := make(chan struct{})
	defer close(done)
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if write("PING") != nil {
					cn.nc.Close()
					return
				}
			}
		}
	}()
	for {
		cn.nc.SetReadDeadline(time.Now().Add(3 * every))
		rep, err := readReply(cn.br)
		if err != nil {
			return orCtx(ctx, err)
		}
		if rep.Kind == KindError {
			return &Error{Msg: rep.Str}
		}
		if rep.Kind != KindArray || len(rep.Array) < 2 {
			continue
		}
		switch strings.ToLower(rep.Array[0].Str) {
		case "subscribe":
			if ready != nil {
				ready()
				ready = nil
			}
		case "message":
			if len(rep.Array) == 3 && rep.Array[1].Str == channel {
				fn([]byte(rep.Array[2].Str))
			}
		}
	}
}

// PingEvery is how often a subscriber connection is checked (tests shorten it).
var PingEvery = 10 * time.Second

func orCtx(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
