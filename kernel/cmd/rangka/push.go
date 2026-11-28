package main

import (
	"fmt"
	"os"

	"github.com/rangka-os/rangka-os/kernel/internal/push"
)

const pushUsage = `usage: rangka push keys
  prints a new VAPID key pair for Web Push (contract 0098 §1) as the two lines to put in the server's environment:
    RANGKA_VAPID_PUBLIC_KEY=...   (base64url, 65 bytes; browsers subscribe with it)
    RANGKA_VAPID_PRIVATE_KEY=...  (base64url, 32 bytes; keep it secret, outside the database and backups)
  Also set RANGKA_VAPID_SUBJECT (mailto: or https:). A new pair invalidates every browser subscription.`

func cmdPush(args []string) int {
	if len(args) != 1 || args[0] != "keys" {
		fmt.Fprintln(os.Stderr, pushUsage)
		return 2
	}
	pub, priv, err := push.GenerateVAPID()
	if err != nil {
		return fail(err)
	}
	fmt.Fprintf(out(), "%s=%s\n%s=%s\n", push.EnvVAPIDPublic, pub, push.EnvVAPIDPrivate, priv)
	return 0
}
