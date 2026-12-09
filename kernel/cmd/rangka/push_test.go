package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/rangka-os/rangka-os/kernel/internal/push"
)

func TestPushKeys(t *testing.T) {
	var b bytes.Buffer
	cmdOut = &b
	defer func() { cmdOut = nil }()
	if code := cmdPush([]string{"keys"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	env := map[string]string{push.EnvVAPIDSubject: "mailto:ops@kopisenja.id"}
	for _, line := range strings.Split(strings.TrimSpace(b.String()), "\n") {
		k, v, _ := strings.Cut(line, "=")
		env[k] = v
	}
	c, err := push.FromEnv(func(k string) string { return env[k] }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s := push.New(c); !s.WebPush() || s.PublicKey() != env[push.EnvVAPIDPublic] {
		t.Fatalf("the printed pair does not configure web push: %q", s.WebPushErr)
	}
	if cmdPush(nil) != 2 || cmdPush([]string{"keys", "x"}) != 2 {
		t.Fatal("usage")
	}
}
