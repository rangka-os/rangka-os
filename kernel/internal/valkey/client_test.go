package valkey_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/valkey"
	"github.com/rangka-os/rangka-os/kernel/internal/valkey/valkeytest"
)

// Contract 0136 §1: the URL forms, and no error ever quotes the URL.
func TestParseURL(t *testing.T) {
	pw := "pw-" + strings.Repeat("z9", 5)
	cases := []struct {
		in       string
		addr     string
		tls      bool
		user, pw string
		db       int
		err      string
	}{
		{in: "redis://cache:6380", addr: "cache:6380"},
		{in: "valkey://cache", addr: "cache:6379"},
		{in: "rediss://u:" + pw + "@cache.internal/3", addr: "cache.internal:6379", tls: true, user: "u", pw: pw, db: 3},
		{in: "valkeys://:" + pw + "@[::1]:7000", addr: "[::1]:7000", tls: true, pw: pw},
		{in: "redis://" + pw + "@cache", addr: "cache:6379", pw: pw},
		{in: "http://" + pw + "@cache", err: "scheme"},
		{in: "redis://:" + pw + "@", err: "no host"},
		{in: "redis://cache:99999", err: "port"},
		{in: "redis://cache/abc", err: "database number"},
		{in: "redis://cache?password=" + pw, err: "query"},
	}
	for _, c := range cases {
		opt, err := valkey.ParseURL(c.in)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) || strings.Contains(err.Error(), pw) {
				t.Errorf("%s: err %v", c.in, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", c.in, err)
		}
		if opt.Addr != c.addr || opt.TLS != c.tls || opt.Username != c.user || opt.Password.Reveal() != c.pw || opt.DB != c.db {
			t.Errorf("%s: %+v", c.in, opt)
		}
		for _, s := range []string{fmt.Sprint(opt), fmt.Sprintf("%+v", opt), fmt.Sprintf("%#v", opt), fmt.Sprintf("%s", opt.Password)} {
			if c.pw != "" && strings.Contains(s, pw) {
				t.Fatalf("password printed: %s", s)
			}
		}
		b, _ := json.Marshal(opt)
		if c.pw != "" && strings.Contains(string(b), pw) {
			t.Fatalf("password in JSON: %s", b)
		}
	}
}

func TestFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if _, ok, err := valkey.FromEnv(env(nil)); ok || err != nil {
		t.Fatalf("empty: %v %v", ok, err)
	}
	cfg, ok, err := valkey.FromEnv(env(map[string]string{valkey.EnvURL: ` "redis://cache:6379" `}))
	if !ok || err != nil || cfg.Options.Addr != "cache:6379" || cfg.Prefix != valkey.DefaultPrefix {
		t.Fatalf("%+v %v %v", cfg, ok, err)
	}
	dir := t.TempDir()
	f := filepath.Join(dir, "url")
	os.WriteFile(f, []byte("valkey://:filepw-123456@cache2\n"), 0o600)
	cfg, ok, err = valkey.FromEnv(env(map[string]string{valkey.EnvURLFile: f, valkey.EnvPrefix: "toko-a:"}))
	if !ok || err != nil || cfg.Options.Addr != "cache2:6379" || cfg.Options.Password.Reveal() != "filepw-123456" || cfg.Prefix != "toko-a:" {
		t.Fatalf("%+v %v %v", cfg, ok, err)
	}
	for _, m := range []map[string]string{
		{valkey.EnvURLFile: filepath.Join(dir, "missing")},
		{valkey.EnvURL: "redis://cache", valkey.EnvPrefix: "bad prefix*"},
		{valkey.EnvURL: "redis://cache", valkey.EnvCAFile: f}, // not PEM
		{valkey.EnvURL: "ftp://secretvalue@cache"},
	} {
		_, ok, err := valkey.FromEnv(env(m))
		if !ok || err == nil || strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), "secretvalue") {
			t.Errorf("%v: %v %v", m, ok, err)
		}
	}
}

func client(t *testing.T, url string) *valkey.Client {
	t.Helper()
	opt, err := valkey.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	c := valkey.New(opt)
	t.Cleanup(c.Close)
	return c
}

func TestCommands(t *testing.T) {
	srv := valkeytest.NewAuth(t, "s3cret-pass")
	c := client(t, srv.URL())
	ctx := context.Background()
	if err := c.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	bin := string([]byte{0, 1, '\r', '\n', 0xff})
	if _, err := c.Do(ctx, "SET", "k", []byte(bin), "PX", 60000); err != nil {
		t.Fatal(err)
	}
	rep, err := c.Do(ctx, "GET", "k")
	if err != nil || rep.Str != bin {
		t.Fatalf("%+v %v", rep, err)
	}
	rep, _ = c.Do(ctx, "GET", "nope")
	if !rep.Nil {
		t.Fatalf("missing key %+v", rep)
	}
	rep, _ = c.Do(ctx, "INCR", "n")
	if rep.Int != 1 {
		t.Fatalf("incr %+v", rep)
	}
	rep, _ = c.Do(ctx, "MGET", "k", "nope", "n")
	if len(rep.Array) != 3 || rep.Array[0].Str != bin || !rep.Array[1].Nil || rep.Array[2].Str != "1" {
		t.Fatalf("mget %+v", rep)
	}
	_, err = c.Do(ctx, "INCR", "k")
	var se *valkey.Error
	if !errors.As(err, &se) {
		t.Fatalf("error reply %v", err)
	}
	if err := c.Ping(ctx); err != nil { // an error reply leaves the connection usable
		t.Fatal(err)
	}
	// a wrong password: the error says AUTH failed and never quotes the server's text or the password
	bad := client(t, "redis://:wrong-password@"+srv.Addr())
	if err := bad.Ping(ctx); err == nil || !strings.Contains(err.Error(), "AUTH refused") || strings.Contains(err.Error(), "wrong-password") {
		t.Fatalf("bad auth: %v", err)
	}
}

// An idle connection the server dropped is replaced once, so a restart costs no failed command.
func TestReconnectAfterDrop(t *testing.T) {
	srv := valkeytest.New(t)
	c := client(t, srv.URL())
	ctx := context.Background()
	if err := c.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	srv.Drop()
	time.Sleep(20 * time.Millisecond)
	if err := c.Ping(ctx); err != nil {
		t.Fatalf("after drop: %v", err)
	}
}

func TestSubscribe(t *testing.T) {
	srv := valkeytest.New(t)
	c := client(t, srv.URL())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan string, 4)
	ready := make(chan struct{})
	errc := make(chan error, 1)
	go func() {
		errc <- c.Subscribe(ctx, "rangka:events", func() { close(ready) }, func(p []byte) { got <- string(p) })
	}()
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("not subscribed")
	}
	if rep, err := c.Do(ctx, "PUBLISH", "rangka:events", `{"type":"record"}`); err != nil || rep.Int != 1 {
		t.Fatalf("publish %+v %v", rep, err)
	}
	c.Do(ctx, "PUBLISH", "other", "x")
	select {
	case p := <-got:
		if p != `{"type":"record"}` {
			t.Fatalf("payload %q", p)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no message")
	}
	srv.Drop() // a dropped connection ends the subscription with an error
	select {
	case err := <-errc:
		if err == nil || errors.Is(err, context.Canceled) {
			t.Fatalf("drop: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("subscription did not end")
	}
	go func() { errc <- c.Subscribe(ctx, "rangka:events", nil, func([]byte) {}) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancel did not end the subscription")
	}
}

// A subscriber whose server stops answering (no reply to PING) notices within three intervals.
func TestSubscribeSilentServer(t *testing.T) {
	old := valkey.PingEvery
	valkey.PingEvery = 30 * time.Millisecond
	defer func() { valkey.PingEvery = old }()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go func() {
		nc, err := ln.Accept()
		if err != nil {
			return
		}
		defer nc.Close()
		br := bufio.NewReader(nc)
		valkey.ReadCommand(br)
		nc.Write([]byte("*3\r\n$9\r\nsubscribe\r\n$1\r\nc\r\n:1\r\n"))
		time.Sleep(5 * time.Second) // then silence
	}()
	c := client(t, "redis://"+ln.Addr().String())
	start := time.Now()
	err := c.Subscribe(context.Background(), "c", nil, func([]byte) {})
	if err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("silent server: %v after %v", err, time.Since(start))
	}
}

// The reader refuses oversized and malformed replies instead of allocating them.
func TestProtocolLimits(t *testing.T) {
	for _, reply := range []string{"$999999999\r\n", "*99999999\r\n", "?\r\n", ":abc\r\n", "$3\r\nabcXY"} {
		ln, _ := net.Listen("tcp", "127.0.0.1:0")
		go func() {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			defer nc.Close()
			valkey.ReadCommand(bufio.NewReader(nc))
			nc.Write([]byte(reply))
			time.Sleep(200 * time.Millisecond)
		}()
		c := client(t, "redis://"+ln.Addr().String())
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_, err := c.Do(ctx, "GET", "k")
		cancel()
		ln.Close()
		if err == nil {
			t.Errorf("%q accepted", reply)
		}
	}
}
