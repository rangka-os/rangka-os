package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/pkg"
)

type common struct {
	apps, site, db, schemas, connectors, modules string
	packages                                     string // package cache (contract 0004 §4); "" = pkg.DefaultDir(site)
	// allowUnsigned loads the lock's unsigned local units (contract 0004 §8 dev mode), as validate's flag does. Only
	// the commands that call unsignedFlag have it; migrate, seed, backup and restore stay strict.
	allowUnsigned bool
}

// unsignedFlag adds --allow-unsigned-packages (sandbox, numbering, user, plan).
func (c *common) unsignedFlag(fs *flag.FlagSet) {
	fs.BoolVar(&c.allowUnsigned, "allow-unsigned-packages", false, "load unsigned local packages named in rangka.lock (deploy target dev or desktop only, never request-only)")
}

// unsignedOK refuses --allow-unsigned-packages outside dev mode: $RANGKA_REQUEST_ONLY, or $RANGKA_DEPLOY_TARGET other
// than dev or desktop (contract 0004 §8, §11).
func unsignedOK() error {
	if t := envOr("RANGKA_DEPLOY_TARGET", "dev"); envBool("RANGKA_REQUEST_ONLY") || !devTarget(t) {
		return fmt.Errorf("--allow-unsigned-packages hanya untuk deploy dev atau desktop, tanpa request-only (sekarang %s)", t)
	}
	return nil
}

func (c *common) flags(fs *flag.FlagSet) {
	fs.StringVar(&c.apps, "apps", envOr("RANGKA_APPS", "apps"), "apps directory")
	fs.StringVar(&c.site, "site", os.Getenv("RANGKA_SITE"), "site directory")
	fs.StringVar(&c.db, "db", os.Getenv("DATABASE_URL"), "Postgres URL (default $DATABASE_URL)")
	fs.StringVar(&c.schemas, "schemas", "", "schema directory (default: built in)")
	fs.StringVar(&c.modules, "modules", os.Getenv("RANGKA_MODULES"), "modules directory (default: modules next to the apps directory)")
	fs.StringVar(&c.connectors, "connectors", os.Getenv("RANGKA_CONNECTORS"), "connectors directory (default: rangka-connectors next to rangka-apps)")
	fs.StringVar(&c.packages, "packages", "", "package cache (default $RANGKA_PACKAGES, else .rangka/packages next to the site)")
}

// packagesDir is --packages, else pkg.DefaultDir(site): $RANGKA_PACKAGES, else <parent of the site>/.rangka/packages.
func (c *common) packagesDir() string {
	if c.packages != "" || c.site == "" {
		return c.packages
	}
	return pkg.DefaultDir(c.site)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// registry validates the metadata and refuses to continue on errors.
func (c *common) registry() (*meta.Registry, error) {
	reg, _, err := c.loadRegistry(false)
	return reg, err
}

// restoreRegistry loads an archived site for rangka restore (contract 0004 §4): a backup carries the lock, not the
// packages, so a locked unit missing from the cache is left out and returned as "name@version" instead of failing.
// When one is missing, the validation errors its absence causes (config.modules naming it, models linking to its
// models) are printed as warnings: the archived tables are restored from the manifest either way, and rangka migrate
// after rangka packages fetch validates the whole site again. A tampered or unsigned unit still refuses the load.
func (c *common) restoreRegistry() (*meta.Registry, []string, error) {
	return c.loadRegistry(true)
}

func (c *common) loadRegistry(tolerateMissing bool) (*meta.Registry, []string, error) {
	set, err := loadSchemas(c.schemas)
	if err != nil {
		return nil, nil, err
	}
	// every locked unit is re-verified in the cache; unsigned dev packages load only under --allow-unsigned-packages
	opts := pkg.UnitsOpts{AllowUnsigned: c.allowUnsigned}
	if c.allowUnsigned {
		if err := unsignedOK(); err != nil {
			return nil, nil, err
		}
	}
	var missing []string
	if tolerateMissing {
		opts.Missing = &missing
	}
	units, _, err := pkg.SitePackages(c.site, c.packagesDir(), set, opts)
	if err != nil {
		return nil, nil, fmt.Errorf("packages: %w", err)
	}
	reg, rep := meta.ValidateOpts(meta.Options{AppsDir: c.apps, SiteDir: c.site, ConnectorsDir: c.connectorsDir(), ModulesDir: c.modules, Packages: units}, nil, set)
	if rep.Errors() > 0 {
		rep.Print(os.Stderr)
		if len(missing) == 0 || reg == nil {
			return nil, nil, fmt.Errorf("metadata has errors; fix them first (rangka validate)")
		}
		fmt.Fprintf(os.Stderr, "rangka: warning: the errors above come with %d package(s) missing from the cache; restoring anyway\n", len(missing))
	}
	return reg, missing, nil
}

func (c *common) pool(ctx context.Context) (*pg.Pool, error) {
	if c.db == "" {
		return nil, fmt.Errorf("no database: pass --db or set DATABASE_URL")
	}
	size := 10
	return pg.NewPool(ctx, c.db, size)
}

// orgID is the organisation a site serves: the site directory name (kopi-senja).
func (c *common) orgID(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	if c.site != "" {
		return filepath.Base(filepath.Clean(c.site))
	}
	return "default"
}

func titleCase(id string) string {
	parts := strings.FieldsFunc(id, func(r rune) bool { return r == '-' || r == '_' })
	for i, p := range parts {
		if p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

func fail(err error) int {
	fmt.Fprintln(os.Stderr, "rangka:", err)
	return 1
}

var errNoDB = fmt.Errorf("no database: pass --db or set DATABASE_URL")

// connectorsDir is --connectors, else rangka-connectors next to the apps repo when it exists.
// modulesDir is the modules directory the loader reads: --modules, else modules next to the apps directory.
func (c *common) modulesDir() string {
	if c.modules != "" {
		return c.modules
	}
	return meta.DefaultModulesDir(c.apps)
}

func (c *common) connectorsDir() string {
	if c.connectors != "" {
		return c.connectors
	}
	d := filepath.Join(filepath.Dir(filepath.Dir(filepath.Clean(c.apps))), "rangka-connectors")
	if st, err := os.Stat(d); err == nil && st.IsDir() {
		return d
	}
	return ""
}
