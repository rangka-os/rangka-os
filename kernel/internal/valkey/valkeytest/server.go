// Package valkeytest is an in-process RESP2 server with the commands the kernel's Valkey drivers use (contract 0136,
// Tests): strings with expiry, INCR, MGET, DEL, SCAN, DBSIZE, AUTH, SELECT, PING and publish/subscribe. Tests use it
// when no valkey-server or redis-server binary is installed; it is not a Valkey implementation.
package valkeytest

import (
	"bufio"
	"net"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/valkey"
)

type entry struct {
	v   string
	exp time.Time
}

// Server is a fake Valkey.
type Server struct {
	ln       net.Listener
	Password string // AUTH required when set (before New's listener accepts, set with NewAuth)
	mu       sync.Mutex
	data     map[string]entry
	subs     map[string]map[*client]bool
	clients  map[*client]bool
	// Published counts PUBLISH commands; Commands every command by name (upper case)
	Published atomic.Int64
	cmds      map[string]int
	wg        sync.WaitGroup
}

type client struct {
	nc   net.Conn
	wmu  sync.Mutex
	bw   *bufio.Writer
	auth bool
}

// New starts a server on 127.0.0.1 and stops it at the end of the test.
func New(t testing.TB) *Server { return NewAuth(t, "") }

// NewAuth starts a server that requires AUTH with password.
func NewAuth(t testing.TB, password string) *Server {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{ln: ln, Password: password, data: map[string]entry{}, subs: map[string]map[*client]bool{}, clients: map[*client]bool{}, cmds: map[string]int{}}
	s.wg.Add(1)
	go s.accept()
	t.Cleanup(s.Close)
	return s
}

// Addr is host:port.
func (s *Server) Addr() string { return s.ln.Addr().String() }

// URL is redis://[:password@]host:port.
func (s *Server) URL() string {
	if s.Password != "" {
		return "redis://:" + s.Password + "@" + s.Addr()
	}
	return "redis://" + s.Addr()
}

// Count is how many times a command ran.
func (s *Server) Count(cmd string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cmds[strings.ToUpper(cmd)]
}

// Keys lists the stored keys that have not expired.
func (s *Server) Keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	now := time.Now()
	for k, e := range s.data {
		if e.exp.IsZero() || now.Before(e.exp) {
			out = append(out, k)
		}
	}
	return out
}

// Subscribers is the number of connections subscribed to channel.
func (s *Server) Subscribers(channel string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.subs[channel])
}

// Drop closes every client connection (a restart or a network failure, as clients see it); the server keeps its data
// and keeps accepting.
func (s *Server) Drop() {
	s.mu.Lock()
	for c := range s.clients {
		c.nc.Close()
	}
	s.mu.Unlock()
}

// Close stops the server.
func (s *Server) Close() {
	s.ln.Close()
	s.Drop()
	s.wg.Wait()
}

func (s *Server) accept() {
	defer s.wg.Done()
	for {
		nc, err := s.ln.Accept()
		if err != nil {
			return
		}
		c := &client{nc: nc, bw: bufio.NewWriter(nc), auth: s.Password == ""}
		s.mu.Lock()
		s.clients[c] = true
		s.mu.Unlock()
		s.wg.Add(1)
		go s.serve(c)
	}
}

func (s *Server) serve(c *client) {
	defer s.wg.Done()
	defer func() {
		c.nc.Close()
		s.mu.Lock()
		delete(s.clients, c)
		for _, m := range s.subs {
			delete(m, c)
		}
		s.mu.Unlock()
	}()
	br := bufio.NewReader(c.nc)
	for {
		args, err := valkey.ReadCommand(br)
		if err != nil || len(args) == 0 {
			return
		}
		s.handle(c, args)
	}
}

func (c *client) write(parts ...string) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	for _, p := range parts {
		c.bw.WriteString(p)
	}
	c.bw.Flush()
}

func bulk(v string) string   { return "$" + strconv.Itoa(len(v)) + "\r\n" + v + "\r\n" }
func integer(n int64) string { return ":" + strconv.FormatInt(n, 10) + "\r\n" }
func array(items ...string) string {
	return "*" + strconv.Itoa(len(items)) + "\r\n" + strings.Join(items, "")
}

const nilBulk = "$-1\r\n"

func (s *Server) get(k string) (entry, bool) {
	e, ok := s.data[k]
	if ok && !e.exp.IsZero() && !time.Now().Before(e.exp) {
		delete(s.data, k)
		return entry{}, false
	}
	return e, ok
}

func (s *Server) handle(c *client, args []string) {
	cmd := strings.ToUpper(args[0])
	s.mu.Lock()
	s.cmds[cmd]++
	s.mu.Unlock()
	if !c.auth && cmd != "AUTH" {
		c.write("-NOAUTH Authentication required.\r\n")
		return
	}
	switch cmd {
	case "AUTH":
		pw := args[len(args)-1]
		if s.Password == "" || pw != s.Password {
			c.write("-WRONGPASS invalid username-password pair or user is disabled.\r\n")
			return
		}
		c.auth = true
		c.write("+OK\r\n")
	case "PING":
		s.mu.Lock()
		subscribed := false
		for _, m := range s.subs {
			if m[c] {
				subscribed = true
			}
		}
		s.mu.Unlock()
		if subscribed {
			c.write(array(bulk("pong"), bulk("")))
		} else {
			c.write("+PONG\r\n")
		}
	case "SELECT":
		c.write("+OK\r\n")
	case "GET":
		s.mu.Lock()
		e, ok := s.get(args[1])
		s.mu.Unlock()
		if !ok {
			c.write(nilBulk)
		} else {
			c.write(bulk(e.v))
		}
	case "SET":
		e := entry{v: args[2]}
		for i := 3; i+1 < len(args); i += 2 {
			n, _ := strconv.ParseInt(args[i+1], 10, 64)
			switch strings.ToUpper(args[i]) {
			case "PX":
				e.exp = time.Now().Add(time.Duration(n) * time.Millisecond)
			case "EX":
				e.exp = time.Now().Add(time.Duration(n) * time.Second)
			}
		}
		s.mu.Lock()
		s.data[args[1]] = e
		s.mu.Unlock()
		c.write("+OK\r\n")
	case "MGET":
		s.mu.Lock()
		items := make([]string, 0, len(args)-1)
		for _, k := range args[1:] {
			if e, ok := s.get(k); ok {
				items = append(items, bulk(e.v))
			} else {
				items = append(items, nilBulk)
			}
		}
		s.mu.Unlock()
		c.write(array(items...))
	case "DEL", "UNLINK":
		var n int64
		s.mu.Lock()
		for _, k := range args[1:] {
			if _, ok := s.get(k); ok {
				delete(s.data, k)
				n++
			}
		}
		s.mu.Unlock()
		c.write(integer(n))
	case "INCR":
		s.mu.Lock()
		e, _ := s.get(args[1])
		n, err := strconv.ParseInt(e.v, 10, 64)
		if e.v != "" && err != nil {
			s.mu.Unlock()
			c.write("-ERR value is not an integer or out of range\r\n")
			return
		}
		n++
		s.data[args[1]] = entry{v: strconv.FormatInt(n, 10), exp: e.exp}
		s.mu.Unlock()
		c.write(integer(n))
	case "DBSIZE":
		s.mu.Lock()
		n := int64(len(s.data))
		s.mu.Unlock()
		c.write(integer(n))
	case "SCAN":
		match := "*"
		for i := 2; i+1 < len(args); i += 2 {
			if strings.ToUpper(args[i]) == "MATCH" {
				match = args[i+1]
			}
		}
		s.mu.Lock()
		var keys []string
		for k := range s.data {
			if ok, _ := path.Match(match, k); ok {
				if _, live := s.get(k); live {
					keys = append(keys, bulk(k))
				}
			}
		}
		s.mu.Unlock()
		c.write("*2\r\n", bulk("0"), array(keys...))
	case "SUBSCRIBE":
		for _, ch := range args[1:] {
			s.mu.Lock()
			if s.subs[ch] == nil {
				s.subs[ch] = map[*client]bool{}
			}
			s.subs[ch][c] = true
			n := len(s.subs[ch])
			s.mu.Unlock()
			c.write(array(bulk("subscribe"), bulk(ch), integer(int64(n))))
		}
	case "PUBLISH":
		s.Published.Add(1)
		s.mu.Lock()
		var to []*client
		for sc := range s.subs[args[1]] {
			to = append(to, sc)
		}
		s.mu.Unlock()
		for _, sc := range to {
			sc.write(array(bulk("message"), bulk(args[1]), bulk(args[2])))
		}
		c.write(integer(int64(len(to))))
	case "QUIT":
		c.write("+OK\r\n")
		c.nc.Close()
	default:
		c.write("-ERR unknown command '" + args[0] + "'\r\n")
	}
}
