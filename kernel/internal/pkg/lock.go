package pkg

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// LockFile is the lock's name in the site root (contract 0004 §3).
const LockFile = "rangka.lock"

const (
	lockKind   = "lock"
	lockHeader = "# rangka.lock — written by rangka; do not edit\n"
)

// Sources a lock entry may name (contract 0004 §3).
const (
	SourceBundled = "bundled"
	SourceIndex   = "index"
	SourceLocal   = "local"
)

// Lock is rangka.lock: which package versions this site may load, pinned by tree (schema/0.5/lock.json).
type Lock struct {
	Lock     int
	Index    LockIndex
	Units    map[string]LockUnit
	Detached map[string]DetachedUnit
}

// LockIndex is the index the lock was resolved against. Zero means none.
type LockIndex struct {
	URL    string
	Serial int64
}

// LockUnit is one locked package.
type LockUnit struct {
	Kind, Version, Tree string
	Manifest            string // ManifestDigest of rkpkg/manifest.json: pins the metadata the tree does not cover
	Source              string // bundled | index | local
	Key                 string
	Signed              *bool // nil = signed; false only for, and always for, source local
}

// DetachedUnit is an uninstalled unit whose tables are kept until purge (contract 0004 §7).
type DetachedUnit struct {
	LockUnit
	DetachedAt time.Time
	Models     []string
}

// ReadLock reads <siteDir>/rangka.lock. A site without one has an empty lock. set nil means the embedded schemas.
func ReadLock(siteDir string, set *schema.Set) (*Lock, error) {
	b, err := os.ReadFile(filepath.Join(siteDir, LockFile))
	if errors.Is(err, fs.ErrNotExist) {
		return &Lock{Lock: 1}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s tidak terbaca: %w", LockFile, err)
	}
	return ParseLock(b, set)
}

// ParseLock parses lock bytes and checks them against the lock schema. set nil means the embedded schemas; a set
// without the lock schema is refused, because Validate passes an unknown kind.
func ParseLock(b []byte, set *schema.Set) (*Lock, error) {
	if set == nil {
		set = schema.Embedded()
	}
	if !set.Has(lockKind) {
		return nil, fmt.Errorf("%s: skema lock tidak tersedia", LockFile)
	}
	d, err := rk.LoadBytes(LockFile, b)
	if err != nil {
		return nil, fmt.Errorf("%s tidak terbaca: %w", LockFile, err)
	}
	if errs := set.Validate(lockKind, schema.FromNode(d.Root)); len(errs) > 0 {
		e := errs[0]
		return nil, fmt.Errorf("%s tidak sesuai skema: %s: %s", LockFile, e.PathString(), e.Message)
	}
	raw, _ := d.Data.(map[string]any)
	l := &Lock{Lock: 1}
	if ix, ok := raw["index"].(map[string]any); ok {
		l.Index.URL, _ = ix["url"].(string)
		l.Index.Serial, _ = ix["serial"].(int64)
	}
	if us, ok := raw["units"].(map[string]any); ok {
		l.Units = make(map[string]LockUnit, len(us))
		for name, v := range us {
			u := lockUnit(v.(map[string]any))
			if err := checkSigned(name, u); err != nil {
				return nil, err
			}
			if u.Signed != nil && *u.Signed {
				u.Signed = nil // signed is the default; the lock only ever records false
			}
			l.Units[name] = u
		}
	}
	if ds, ok := raw["detached"].(map[string]any); ok {
		l.Detached = make(map[string]DetachedUnit, len(ds))
		for name, v := range ds {
			m := v.(map[string]any)
			du := DetachedUnit{LockUnit: lockUnit(m)}
			s, _ := m["detached_at"].(string)
			at, err := time.Parse(time.RFC3339, s)
			if err != nil {
				return nil, fmt.Errorf("%s: detached/%s/detached_at bukan waktu RFC 3339: %q", LockFile, name, s)
			}
			du.DetachedAt = at.UTC()
			du.Models = []string{}
			for _, x := range m["models"].([]any) {
				du.Models = append(du.Models, x.(string))
			}
			l.Detached[name] = du
		}
	}
	return l, nil
}

// checkSigned enforces that a local (dev mode) entry is recorded signed: false, and only a local one (§3, §8).
// The schema says the same; this keeps a lock built in code honest too.
func checkSigned(name string, u LockUnit) error {
	unsigned := u.Signed != nil && !*u.Signed
	if u.Source == SourceLocal && !unsigned {
		return fmt.Errorf("%s: units/%s/signed: entri source local wajib signed: false", LockFile, name)
	}
	if u.Source != SourceLocal && unsigned {
		return fmt.Errorf("%s: units/%s/signed: false hanya untuk source local", LockFile, name)
	}
	return nil
}

// Validate checks the lock as ParseLock would read it back, for writers to call before writing: every name is a
// unit name, local entries are signed: false, and Bytes parses under the embedded lock schema to the same bytes.
func (l *Lock) Validate() error {
	if l.Lock != 1 {
		return fmt.Errorf("%s: lock %d tidak didukung", LockFile, l.Lock)
	}
	for name, u := range l.Units {
		if !nameRe.MatchString(name) {
			return fmt.Errorf("%s: units/%s: nama unit tidak sah", LockFile, name)
		}
		if err := checkSigned(name, u); err != nil {
			return err
		}
	}
	for name, d := range l.Detached {
		if !nameRe.MatchString(name) {
			return fmt.Errorf("%s: detached/%s: nama unit tidak sah", LockFile, name)
		}
		for _, m := range d.Models {
			if !nameRe.MatchString(m) {
				return fmt.Errorf("%s: detached/%s/models: nama model %q tidak sah", LockFile, name, m)
			}
		}
	}
	b := l.Bytes()
	back, err := ParseLock(b, nil)
	if err != nil {
		return err
	}
	if string(back.Bytes()) != string(b) {
		return fmt.Errorf("%s: isi lock tidak terbaca kembali sama", LockFile)
	}
	return nil
}

// lockUnit reads the fields the schema has already checked.
func lockUnit(m map[string]any) LockUnit {
	var u LockUnit
	u.Kind, _ = m["kind"].(string)
	u.Version, _ = m["version"].(string)
	u.Tree, _ = m["tree"].(string)
	u.Manifest, _ = m["manifest"].(string)
	u.Source, _ = m["source"].(string)
	u.Key, _ = m["key"].(string)
	if s, ok := m["signed"].(bool); ok {
		u.Signed = &s
	}
	return u
}

// Bytes writes the lock whole: a header comment, a fixed key order, units sorted by name, one flow map per unit.
// The same state always gives the same bytes. Empty index and detached are left out; units is always written.
func (l *Lock) Bytes() []byte {
	var sb strings.Builder
	sb.WriteString(lockHeader)
	sb.WriteString("lock: 1\n")
	if l.Index != (LockIndex{}) {
		fmt.Fprintf(&sb, "index: {url: %s, serial: %d}\n", rk.Scalar(l.Index.URL, true), l.Index.Serial)
	}
	if len(l.Units) == 0 {
		sb.WriteString("units: {}\n")
	} else {
		sb.WriteString("units:\n")
		for _, name := range sortedKeys(l.Units) {
			u := l.Units[name]
			fmt.Fprintf(&sb, "  %s: {%s", name, unitFields(u))
			if u.Source == SourceLocal || (u.Signed != nil && !*u.Signed) {
				sb.WriteString(", signed: false")
			}
			sb.WriteString("}\n")
		}
	}
	if len(l.Detached) > 0 {
		sb.WriteString("detached:\n")
		for _, name := range sortedKeys(l.Detached) {
			d := l.Detached[name]
			models := make([]string, len(d.Models))
			for i, m := range d.Models {
				models[i] = rk.Scalar(m, true)
			}
			fmt.Fprintf(&sb, "  %s: {%s, detached_at: %s, models: [%s]}\n", name, unitFields(d.LockUnit),
				rk.Scalar(d.DetachedAt.UTC().Format(time.RFC3339), true), strings.Join(models, ", "))
		}
	}
	return []byte(sb.String())
}

// unitFields writes kind, version, tree, manifest, then source and key when set.
func unitFields(u LockUnit) string {
	parts := []string{
		"kind: " + rk.Scalar(u.Kind, true),
		"version: " + rk.Scalar(u.Version, true),
		"tree: " + rk.Scalar(u.Tree, true),
		"manifest: " + rk.Scalar(u.Manifest, true),
	}
	if u.Source != "" {
		parts = append(parts, "source: "+rk.Scalar(u.Source, true))
	}
	if u.Key != "" {
		parts = append(parts, "key: "+rk.Scalar(u.Key, true))
	}
	return strings.Join(parts, ", ")
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Clone returns a deep copy.
func (l *Lock) Clone() *Lock {
	c := &Lock{Lock: l.Lock, Index: l.Index}
	if l.Units != nil {
		c.Units = make(map[string]LockUnit, len(l.Units))
		for k, u := range l.Units {
			c.Units[k] = u.clone()
		}
	}
	if l.Detached != nil {
		c.Detached = make(map[string]DetachedUnit, len(l.Detached))
		for k, d := range l.Detached {
			d.LockUnit = d.LockUnit.clone()
			d.Models = append([]string{}, d.Models...)
			c.Detached[k] = d
		}
	}
	return c
}

func (u LockUnit) clone() LockUnit {
	if u.Signed != nil {
		s := *u.Signed
		u.Signed = &s
	}
	return u
}

// Unsigned returns the names of locked units, installed or detached, that are unsigned: source local, or recorded
// signed: false. Installed first, each sorted.
func (l *Lock) Unsigned() []string {
	var out []string
	unsigned := func(u LockUnit) bool { return u.Source == SourceLocal || (u.Signed != nil && !*u.Signed) }
	for _, name := range sortedKeys(l.Units) {
		if unsigned(l.Units[name]) {
			out = append(out, name)
		}
	}
	for _, name := range sortedKeys(l.Detached) {
		if _, dup := l.Units[name]; !dup && unsigned(l.Detached[name].LockUnit) {
			out = append(out, name)
		}
	}
	return out
}
