package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/connkit"
)

const connectorSDKUsage = `usage: rangka connector new <name> [--auth token|oauth2|basic|hmac|none] [--category <group>] [--vendor <text>] [-o <dir>]
       rangka connector test <dir> [<dir> ...] [--fixture <file>] [--auth <field>=<value> ...] [--json] [-q]
       rangka connector pack <dir> [-o <file.tar.gz>]
       rangka connector pack --verify <file.tar.gz>
       rangka connector import-openapi ...   (contract 0078)
  new     a connector folder that validates: connector.rk with one example action and trigger, README.md, fixtures
  test    validate, check every fixture against expect.json with the kernel's own emit/output and CEL, and print the
          request each action would send (placeholder keys, secrets masked); nothing is sent. Exit 1 when a check fails
  pack    a deterministic tar.gz with a manifest (name, version, sha256 of each file); --verify reads one back
Contract 0089.`

// connectorSDK runs `rangka connector new|test|pack` (contract 0089). It answers ok=false for anything else, so the
// command switch in main handles `rangka connector import-openapi` (contract 0078). A missing or unknown subcommand
// prints the usage of the whole group.
func connectorSDK(args []string) (int, bool) {
	if len(args) == 0 || args[0] != "connector" {
		return 0, false
	}
	sub := ""
	if len(args) > 1 {
		sub = args[1]
	}
	switch sub {
	case "new":
		return cmdConnectorNew(args[2:]), true
	case "test":
		return cmdConnectorTest(args[2:]), true
	case "pack":
		return cmdConnectorPack(args[2:]), true
	case "import-openapi":
		return 0, false
	case "help", "-h", "--help":
		fmt.Fprintln(out(), connectorSDKUsage)
		return 0, true
	}
	fmt.Fprintln(os.Stderr, connectorSDKUsage)
	return 2, true
}

// sdkArgs moves flags before positional arguments; bool flags take no value.
func sdkArgs(args []string, bools ...string) []string {
	isBool := map[string]bool{}
	for _, b := range bools {
		isBool["-"+b], isBool["--"+b] = true, true
	}
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if len(a) > 1 && a[0] == '-' {
			flags = append(flags, a)
			if !strings.Contains(a, "=") && !isBool[a] && i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

func sdkFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet("connector "+name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func sdkUsage(err error) int {
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "rangka connector:", err)
	}
	fmt.Fprintln(os.Stderr, connectorSDKUsage)
	return 2
}

func cmdConnectorNew(args []string) int {
	fs := sdkFlags("new")
	var o connkit.NewOptions
	var dir string
	fs.StringVar(&o.Auth, "auth", "token", "")
	fs.StringVar(&o.Category, "category", "other", "")
	fs.StringVar(&o.Vendor, "vendor", "", "")
	fs.StringVar(&dir, "o", ".", "")
	if err := fs.Parse(sdkArgs(args)); err != nil || fs.NArg() != 1 {
		return sdkUsage(err)
	}
	name := fs.Arg(0)
	files, err := connkit.Scaffold(name, o)
	if err != nil {
		fmt.Fprintln(os.Stderr, "rangka connector new:", err)
		return 2
	}
	target := filepath.Join(dir, name)
	if err := connkit.WriteScaffold(target, files); err != nil {
		fmt.Fprintln(os.Stderr, "rangka connector new:", err)
		if errors.Is(err, connkit.ErrExists) {
			return 1
		}
		return 2
	}
	w := out()
	for _, p := range sortedFiles(files) {
		fmt.Fprintln(w, "wrote "+filepath.Join(target, filepath.FromSlash(p)))
	}
	fmt.Fprintf(w, "next: replace the examples, then rangka connector test %s\n", target)
	return 0
}

func sortedFiles(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func cmdConnectorTest(args []string) int {
	fs := sdkFlags("test")
	var o connkit.TestOptions
	var asJSON, quiet bool
	fs.StringVar(&o.Fixture, "fixture", "", "")
	fs.Func("auth", "", func(v string) error {
		k, val, ok := strings.Cut(v, "=")
		if !ok || k == "" {
			return errors.New("--auth takes <field>=<value>")
		}
		if o.Auth == nil {
			o.Auth = map[string]string{}
		}
		o.Auth[k] = val
		return nil
	})
	fs.BoolVar(&asJSON, "json", false, "")
	fs.BoolVar(&quiet, "q", false, "")
	if err := fs.Parse(sdkArgs(args, "json", "q")); err != nil || fs.NArg() == 0 {
		return sdkUsage(err)
	}
	if o.Fixture != "" {
		o.Fixture = filepath.Base(o.Fixture)
		if fs.NArg() > 1 {
			return sdkUsage(errors.New("--fixture takes one folder"))
		}
	}
	w := out()
	code := 0
	var all []*connkit.Result
	tested := 0
	for _, dir := range fs.Args() {
		res, err := connkit.Test(dir, o)
		if errors.Is(err, connkit.ErrNoConnector) {
			// `test */` over a catalogue meets docs/, tests/ and folders still being written: noted, not an error
			fmt.Fprintf(os.Stderr, "note: %s skipped: no connector.rk\n", dir)
			continue
		}
		tested++
		if err != nil {
			fmt.Fprintln(os.Stderr, "rangka connector test:", err)
			code = 2
			continue
		}
		if !res.OK() && code == 0 {
			code = 1
		}
		if asJSON {
			all = append(all, res)
			continue
		}
		printResult(w, res, quiet)
	}
	if tested == 0 {
		fmt.Fprintln(os.Stderr, "rangka connector test: no folder with a connector.rk")
		return 2
	}
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		if all == nil {
			all = []*connkit.Result{}
		}
		enc.Encode(all)
	}
	return code
}

func printResult(w io.Writer, res *connkit.Result, quiet bool) {
	for _, f := range res.Failures {
		fmt.Fprintf(w, "FAIL  %s: %s\n", res.Name, f)
	}
	if !quiet {
		for _, x := range res.Warnings {
			fmt.Fprintf(w, "warn  %s: %s\n", res.Name, x)
		}
		for _, r := range res.Requests {
			if r.Error != "" {
				continue // reported as a failure
			}
			fmt.Fprintf(w, "send  %s.%s: %s %s\n", res.Name, r.Action, r.Method, r.URL)
			keys := make([]string, 0, len(r.Headers))
			for k := range r.Headers {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				fmt.Fprintf(w, "        %s: %s\n", k, r.Headers[k])
			}
			if r.Body != "" {
				var b bytes.Buffer
				if json.Indent(&b, []byte(r.Body), "        ", "  ") != nil {
					b.Reset()
					b.WriteString(r.Body)
				}
				fmt.Fprintf(w, "        %s\n", b.String())
			}
		}
	}
	fmt.Fprintf(w, "%s: %d checks, %d failed\n", res.Name, res.Checks, len(res.Failures))
}

func cmdConnectorPack(args []string) int {
	fs := sdkFlags("pack")
	var dest, verify string
	fs.StringVar(&dest, "o", "", "")
	fs.StringVar(&verify, "verify", "", "")
	if err := fs.Parse(sdkArgs(args)); err != nil {
		return sdkUsage(err)
	}
	w := out()
	if verify != "" {
		if fs.NArg() != 0 || dest != "" {
			return sdkUsage(errors.New("--verify takes the archive only"))
		}
		f, err := os.Open(verify)
		if err != nil {
			fmt.Fprintln(os.Stderr, "rangka connector pack:", err)
			return 2
		}
		defer f.Close()
		m, err := connkit.Verify(f)
		if err != nil {
			fmt.Fprintf(os.Stderr, "rangka connector pack: %s: %v\n", verify, err)
			return 1
		}
		fmt.Fprintf(w, "%s: %s %s, %d files, verified\n", verify, m.Name, m.Version, len(m.Files))
		return 0
	}
	if fs.NArg() != 1 {
		return sdkUsage(nil)
	}
	if dest == "" {
		name, err := connkit.ArchiveName(fs.Arg(0))
		if err != nil {
			fmt.Fprintln(os.Stderr, "rangka connector pack:", err)
			return 2
		}
		dest = name
	}
	var buf bytes.Buffer
	m, notes, err := connkit.Pack(fs.Arg(0), dest, &buf)
	if err != nil {
		fmt.Fprintln(os.Stderr, "rangka connector pack:", err)
		return 1
	}
	if err := os.WriteFile(dest, buf.Bytes(), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "rangka connector pack:", err)
		return 2
	}
	for _, n := range notes {
		fmt.Fprintln(os.Stderr, "note: "+n)
	}
	fmt.Fprintf(w, "wrote %s: %s %s, %d files\n", dest, m.Name, m.Version, len(m.Files))
	return 0
}
