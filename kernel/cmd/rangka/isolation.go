package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/store"
)

// cmdIsolation is `rangka isolation show|move` (contract 0160 §2.4, §7).
func cmdIsolation(args []string) int {
	if len(args) == 0 || (args[0] != "show" && args[0] != "move") {
		fmt.Fprintln(os.Stderr, "usage: rangka isolation show [--json] [--db <url>] | move --to shared|schema|database [--force] [--apps <dir>] [--site <dir>] [--db <url>]")
		return 2
	}
	sub := args[0]
	fs := flag.NewFlagSet("isolation "+sub, flag.ExitOnError)
	var c common
	c.flags(fs)
	asJSON := fs.Bool("json", false, "show: print JSON")
	to := fs.String("to", "", "move: the mode to move to (shared, schema or database)")
	force := fs.Bool("force", false, "move: go ahead although other sessions are connected to the database")
	fs.Parse(args[1:])
	ctx := pg.WithOrg(context.Background(), "")
	db, err := c.pool(ctx)
	if err != nil {
		return fail(err)
	}
	defer db.Close()
	if sub == "show" {
		st, err := store.IsolationOf(ctx, db)
		if err != nil {
			return fail(err)
		}
		orgs, err := store.IsolatedOrgs(ctx, db)
		if err != nil {
			return fail(err)
		}
		if *asJSON {
			b, _ := json.MarshalIndent(map[string]any{"mode": st.Mode, "origin": st.Origin, "chosen_at": st.ChosenAt, "orgs": orgs}, "", "  ")
			fmt.Println(string(b))
			return 0
		}
		origin := st.Origin
		if origin == "" {
			origin = "not recorded yet: the next migration records it"
		}
		fmt.Printf("mode: %s (%s)\n", st.Mode, origin)
		for _, o := range orgs {
			fmt.Printf("  %s\t%s\t%s\n", o.Org, o.Mode, o.Location)
		}
		return 0
	}
	if !store.ValidIsolation(*to) {
		return fail(fmt.Errorf("--to must be shared, schema or database"))
	}
	// offline only: another connection is a running kernel (or a client) that would see tables change under it
	r, err := db.Query(ctx, `select count(*) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()
		and backend_type = 'client backend'`)
	if err != nil {
		return fail(err)
	}
	if n := r.Rows[0][0].(int64); n > 0 && !*force {
		return fail(fmt.Errorf("%d other session(s) are connected to this database: stop rangka serve (and other clients) first, or pass --force", n))
	}
	reg, err := c.registry()
	if err != nil {
		return fail(err)
	}
	from, err := store.MoveIsolation(ctx, db, reg, *to, func(f string, a ...any) { fmt.Printf("-- "+f+"\n", a...) })
	if err != nil {
		return fail(fmt.Errorf("move from %s to %s: %w (run the same command again to finish it)", from, *to, err))
	}
	if from == *to {
		fmt.Printf("-- already in %s mode: nothing to do\n", *to)
		return 0
	}
	fmt.Printf("-- moved from %s to %s mode; set db.isolation: %s in system.rk (or %s) before the next start\n", from, *to, *to, store.IsolationEnv)
	return 0
}
