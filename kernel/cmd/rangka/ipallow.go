package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/auth"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

const ipAllowlistUsage = `usage: rangka ip-allowlist show --org <id> [--db <url>]
       rangka ip-allowlist clear --org <id> [--role <role>] [--db <url>]
show prints the organisation's IP allowlist, one role per line (contract 0114 §5); clear removes it, or one role's,
so an owner whose address changed can sign in again (audited auth.ip_allowlist_changed, actor cli).
--db defaults to $DATABASE_URL, --org to $RANGKA_ORG.`

func cmdIPAllowlist(args []string) int {
	if err := runIPAllowlist(args, out()); err != nil {
		if ue, ok := err.(usageError); ok {
			fmt.Fprintln(os.Stderr, "rangka ip-allowlist:", ue)
			fmt.Fprintln(os.Stderr, ipAllowlistUsage)
			return 2
		}
		return fail(err)
	}
	return 0
}

func runIPAllowlist(args []string, w io.Writer) error {
	if len(args) == 0 || (args[0] != "show" && args[0] != "clear") {
		return usageError{"unknown or missing subcommand (want: show or clear)"}
	}
	sub := args[0]
	fs := flag.NewFlagSet("ip-allowlist "+sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	org := fs.String("org", os.Getenv("RANGKA_ORG"), "organisation id (default $RANGKA_ORG)")
	db := fs.String("db", os.Getenv("DATABASE_URL"), "Postgres URL (default $DATABASE_URL)")
	role := ""
	if sub == "clear" {
		fs.StringVar(&role, "role", "", "clear only this role's list")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return usageError{err.Error()}
	}
	if fs.NArg() > 0 {
		return usageError{"unexpected argument " + fs.Arg(0)}
	}
	if strings.TrimSpace(*org) == "" {
		return usageError{"missing --org"}
	}
	if strings.TrimSpace(*db) == "" {
		return usageError{"missing --db (or set DATABASE_URL)"}
	}
	ctx := context.Background()
	pool, err := pg.NewPool(ctx, *db, 2)
	if err != nil {
		return err
	}
	defer pool.Close()
	if sub == "show" {
		list, err := auth.Allowlist(ctx, pool, *org)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Fprintf(w, "%s has no IP allowlist: every role may be used from any address\n", *org)
			return nil
		}
		roles := make([]string, 0, len(list))
		for r := range list {
			roles = append(roles, r)
		}
		sort.Strings(roles)
		for _, r := range roles {
			fmt.Fprintf(w, "%s: %s\n", r, strings.Join(list[r], ", "))
		}
		return nil
	}
	n, err := (&auth.Service{DB: pool}).ClearAllowlist(ctx, *org, role, "cli")
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "cleared the IP allowlist of %d role(s) in %s\n", n, *org)
	return nil
}
