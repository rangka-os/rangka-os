package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/connectors"
	"github.com/rangka-os/rangka-os/kernel/internal/openapi"
)

const connectorUsage = `usage: rangka connector import-openapi <file|https-url> [--name x_<slug>] [--tags a,b] [--ops id,"GET /path"]
                                       [--server <url>] [--max 25] [--list] [-o <connectors dir>]
  drafts a connector.rk from an OpenAPI 3.0/3.1 document, JSON or YAML (contract 0078).
  --name    connector name (default x_<slug of the title>)
  --tags    keep operations with one of these tags
  --ops     keep operations by operationId or "METHOD /path"
  --server  base URL instead of the document's first server (needed when it is relative or missing)
  --max     at most this many operations (default 25, at most 200)
  --list    print the operations and auth schemes, write nothing
  -o        write <dir>/<name>/connector.rk (a site's connectors directory) instead of stdout; never overwrites
  A URL is fetched over https from public addresses only (the connector egress policy); notes go to stderr.`

// importFetch fetches a spec URL (tests replace it).
var importFetch = func(ctx context.Context, raw string) ([]byte, error) {
	e, err := connectors.EgressFromEnv(os.Getenv)
	if err != nil {
		return nil, err
	}
	return openapi.Fetch(ctx, openapi.NewClient(e), raw)
}

func cmdConnector(args []string) int {
	if len(args) == 0 || args[0] != "import-openapi" {
		fmt.Fprintln(os.Stderr, connectorUsage)
		return 2
	}
	fs := flag.NewFlagSet("connector import-openapi", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var o openapi.Options
	var tags, ops, dir string
	var list bool
	fs.StringVar(&o.Name, "name", "", "")
	fs.StringVar(&tags, "tags", "", "")
	fs.StringVar(&ops, "ops", "", "")
	fs.StringVar(&o.Server, "server", "", "")
	fs.IntVar(&o.Max, "max", 0, "")
	fs.BoolVar(&list, "list", false, "")
	fs.StringVar(&dir, "o", "", "")
	if err := fs.Parse(reorderImport(args[1:])); err != nil || fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, connectorUsage)
		return 2
	}
	o.Tags, o.Ops = splitList(tags), splitList(ops)
	src := fs.Arg(0)

	var data []byte
	var err error
	if strings.Contains(src, "://") {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		data, err = importFetch(ctx, src)
		o.SourceURL = src
	} else {
		data, err = readLimited(src)
	}
	if err != nil {
		return importFail(err)
	}
	o.FetchedAt = time.Now().Format(time.RFC3339)
	doc, err := openapi.Load(data, src)
	if err != nil {
		return importFail(err)
	}
	if list {
		w := out()
		for _, op := range doc.Operations() {
			fmt.Fprintf(w, "%-7s %-40s %-28s [%s] %s\n", op.Method, op.Path, op.ID, strings.Join(op.Tags, ","), op.Summary)
		}
		for _, s := range doc.Schemes() {
			fmt.Fprintln(w, "auth    "+s)
		}
		return 0
	}
	dr, err := openapi.Generate(doc, o)
	if err != nil {
		return importFail(err)
	}
	for _, n := range dr.Notes {
		fmt.Fprintln(os.Stderr, "note: "+n.String())
	}
	if dir == "" {
		fmt.Fprint(out(), dr.Text)
		return 0
	}
	path := filepath.Join(dir, dr.Name, "connector.rk")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fail(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			fmt.Fprintf(os.Stderr, "%s exists; not overwritten (pick another --name or move it)\n", path)
			return 1
		}
		return fail(err)
	}
	if _, err := f.WriteString(dr.Text); err != nil {
		f.Close()
		return fail(err)
	}
	if err := f.Close(); err != nil {
		return fail(err)
	}
	fmt.Fprintf(out(), "wrote %s: %d action(s), %d note(s)\n", path, dr.Actions, len(dr.Notes))
	return 0
}

func importFail(err error) int {
	fmt.Fprintln(os.Stderr, "import-openapi: "+err.Error())
	return 1
}

func readLimited(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, openapi.MaxSize+1))
	if err != nil {
		return nil, err
	}
	if len(b) > openapi.MaxSize {
		return nil, fmt.Errorf("spec_too_large: %s is larger than %d bytes", path, openapi.MaxSize)
	}
	return b, nil
}

func splitList(s string) []string {
	var out []string
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// reorderImport moves flags before the spec argument; --list is the only flag without a value.
func reorderImport(args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if len(a) > 1 && a[0] == '-' {
			flags = append(flags, a)
			if !containsEq(a) && a != "--list" && a != "-list" && i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}
