package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/apptest"
	"github.com/rangka-os/rangka-os/kernel/internal/server"
)

// testOut is where rangka test writes its report (tests swap it).
var testOut io.Writer = os.Stdout

// cmdTest runs the app tests of the installed units and the site (contract 0137): rangka test [flags] [unit ...].
func cmdTest(args []string) int {
	fs := flag.NewFlagSet("test", flag.ExitOnError)
	var c common
	c.flags(fs)
	// never $DATABASE_URL: the runner creates and drops databases (contract 0137, decision 8)
	db := fs.Lookup("db")
	db.Usage = "Postgres server whose role may create databases (default $RANGKA_TEST_DATABASE_URL; unset: a throwaway cluster)"
	db.DefValue = ""
	_ = db.Value.Set(os.Getenv("RANGKA_TEST_DATABASE_URL"))
	org := fs.String("org", os.Getenv("RANGKA_ORG"), "organisation id (default $RANGKA_ORG, else the site directory name)")
	junit := fs.String("junit", "", "also write JUnit XML to this file")
	run := fs.String("run", "", "only the files whose path, and the cases whose name, contain this text")
	timeout := fs.Duration("timeout", 10*time.Minute, "longest time one test file may take")
	verbose := fs.Bool("v", false, "print the kernel's log lines too")
	fs.Parse(args)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runTests(ctx, &c, apptest.Options{Units: fs.Args(), Run: *run, Timeout: *timeout, Verbose: *verbose, Out: testOut}, *org, *junit)
}

func runTests(ctx context.Context, c *common, o apptest.Options, org, junit string) int {
	reg, err := c.registry()
	if err != nil {
		return fail(err)
	}
	set, err := loadSchemas(c.schemas)
	if err != nil {
		return fail(err)
	}
	o.Registry, o.DB = reg, c.db
	o.Config = server.Config{AppsDir: c.apps, SiteDir: c.site, ConnectorsDir: c.connectorsDir(), ModulesDir: c.modules,
		PackagesDir: c.packagesDir(), Schemas: set, Version: Version, Org: c.orgID(org), DeployTarget: "dev"}
	res, err := apptest.Run(ctx, o)
	if err != nil && res == nil {
		return fail(err)
	}
	if junit != "" {
		f, ferr := os.Create(junit)
		if ferr != nil {
			return fail(ferr)
		}
		werr := apptest.WriteJUnit(f, res)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			return fail(fmt.Errorf("--junit: %w", werr))
		}
	}
	if err != nil {
		return fail(err)
	}
	if res.Bad() {
		return 1
	}
	return 0
}
