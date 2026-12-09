package connkit

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// ErrNoConnector is returned for a folder without connector.rk.
var ErrNoConnector = errors.New("no connector.rk")

// Loaded is one connector folder as the kernel reads it, with the validator's report for it alone.
type Loaded struct {
	Name string // the folder name, which the kernel uses as the connector's name
	Dir  string
	Data map[string]any // nil when connector.rk does not parse
	Reg  *meta.Registry
	// Problems are the validator's items for this connector: file connector.rk, level error or warn
	Problems []meta.Item
}

// Errors counts the validator's errors.
func (l *Loaded) Errors() int {
	n := 0
	for _, it := range l.Problems {
		if it.Level == "error" {
			n++
		}
	}
	return n
}

// Load reads <dir>/connector.rk and validates it on its own: the file is copied into a scratch connectors directory
// with no apps or site, so nothing but this connector is checked.
func Load(dir string) (*Loaded, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	src := filepath.Join(abs, "connector.rk")
	st, err := os.Stat(src)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", dir, ErrNoConnector)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: connector.rk is not a regular file", dir)
	}
	text, err := os.ReadFile(src)
	if err != nil {
		return nil, err
	}
	name := filepath.Base(abs)
	tmp, err := os.MkdirTemp("", "rangka-connector-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	apps := filepath.Join(tmp, "apps")
	conns := filepath.Join(tmp, "connectors")
	opts := meta.Options{AppsDir: apps, ConnectorsDir: conns}
	if meta.IsCompanyConnector(name) {
		// a company connector lives in a site (contract 0033 §2): <site>/connectors/<x_name>
		opts = meta.Options{AppsDir: apps, SiteDir: filepath.Join(tmp, "site")}
		conns = filepath.Join(tmp, "site", "connectors")
	}
	if err := os.MkdirAll(apps, 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(conns, name), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(conns, name, "connector.rk"), text, 0o644); err != nil {
		return nil, err
	}
	reg, rep := meta.ValidateOpts(opts, nil, schema.Embedded())
	l := &Loaded{Name: name, Dir: abs, Reg: reg}
	for _, it := range append(append([]meta.Item{}, rep.Items...), rep.Extra...) {
		it.File = "connector.rk"
		l.Problems = append(l.Problems, it)
	}
	if d := reg.Connectors[name]; d != nil {
		l.Data = meta.AsMap(d.Data)
	}
	return l, nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
