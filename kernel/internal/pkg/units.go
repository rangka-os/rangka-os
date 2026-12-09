package pkg

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"path/filepath"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// UnitsOpts are the loader's package options.
type UnitsOpts struct {
	// AllowUnsigned loads source local, signed: false entries (§8 dev mode). The server sets it only with
	// --allow-unsigned-packages on deploy target dev or desktop, and never request-only (§11).
	AllowUnsigned bool
	// Missing, when set, tolerates package_missing (restore, §4): a unit not in the cache is left out of the result
	// and "name@version" is appended here. Every other failure still refuses the load.
	Missing *[]string
}

// Units checks every locked and detached unit in the cache (Cache.Check: signature, manifest pin, tree) and returns
// them for the loader, units first, each set sorted by name. Any failure refuses the whole load: a tampered unit is
// package_tampered, one not in the cache package_missing, an unsigned local one without o.AllowUnsigned
// package_unsigned. Nothing is copied: each unit's Dir is the cache's read-only unit folder.
func Units(l *Lock, c *Cache, o UnitsOpts) ([]meta.PackageUnit, error) {
	if l == nil || (len(l.Units) == 0 && len(l.Detached) == 0) {
		return nil, nil
	}
	if c == nil {
		return nil, errf(CodeMissing, "", "%s menyebut paket, tetapi tidak ada cache paket", LockFile)
	}
	var out []meta.PackageUnit
	for _, name := range sortedKeys(l.Units) {
		if _, ok := l.Detached[name]; ok {
			return nil, errf(CodeMismatch, name, "%s menyebut %s di units dan di detached sekaligus", LockFile, name)
		}
		pu, err := unitFor(c, name, l.Units[name], o)
		if o.skipMissing(name, l.Units[name], err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, pu)
	}
	for _, name := range sortedKeys(l.Detached) {
		pu, err := unitFor(c, name, l.Detached[name].LockUnit, o)
		if o.skipMissing(name, l.Detached[name].LockUnit, err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		pu.Detached = true
		out = append(out, pu)
	}
	return out, nil
}

// skipMissing reports whether err is package_missing and o tolerates it, recording the unit.
func (o UnitsOpts) skipMissing(name string, u LockUnit, err error) bool {
	if o.Missing == nil || err == nil || CodeOf(err) != CodeMissing {
		return false
	}
	*o.Missing = append(*o.Missing, name+"@"+u.Version)
	return true
}

func unitFor(c *Cache, name string, u LockUnit, o UnitsOpts) (meta.PackageUnit, error) {
	if unsignedLocal(u) && !o.AllowUnsigned {
		return meta.PackageUnit{}, errf(CodeUnsigned, name, "paket %s %s tidak bertanda tangan (source local); hanya dimuat dengan --allow-unsigned-packages pada deploy dev atau desktop", name, u.Version)
	}
	m, key, err := c.Check(name, u)
	if err != nil {
		return meta.PackageUnit{}, err
	}
	return meta.PackageUnit{
		Name: name, Kind: m.Kind, Version: m.Version, Tree: m.Tree,
		Dir:    filepath.Join(c.UnitDir(name, u.Version, u.Tree), "unit"),
		Source: u.Source, Key: key,
		DataSteps: m.DataSteps, Hooks: m.Hooks, Rangka: m.Rangka, Changelog: m.Changelog,
	}, nil
}

// SitePackages reads <siteDir>/rangka.lock and returns its units from the cache at cacheDir ("" = DefaultDir), with
// system.rk packages.keys trusted beside the compiled keys. A site without a lock has no packages and an empty lock.
// set nil means the embedded schemas.
func SitePackages(siteDir, cacheDir string, set *schema.Set, o UnitsOpts) ([]meta.PackageUnit, *Lock, error) {
	if siteDir == "" {
		return nil, &Lock{Lock: 1}, nil
	}
	l, err := ReadLock(siteDir, set)
	if err != nil {
		return nil, nil, err
	}
	if len(l.Units) == 0 && len(l.Detached) == 0 {
		return nil, l, nil
	}
	if cacheDir == "" {
		cacheDir = DefaultDir(siteDir)
	}
	c := NewCache(cacheDir)
	if c.Keys, err = SiteKeys(siteDir); err != nil {
		return nil, nil, err
	}
	units, err := Units(l, c, o)
	if err != nil {
		return nil, nil, err
	}
	return units, l, nil
}

// SiteKeys reads system.rk packages.keys: public keys a site trusts for a private catalogue (§1). A site without
// any has none.
func SiteKeys(siteDir string) ([]Key, error) {
	fn := rk.Find(siteDir, "system")
	if fn == "" {
		return nil, nil
	}
	d, err := rk.Load(fn)
	if err != nil {
		return nil, fmt.Errorf("system.rk tidak terbaca: %w", err)
	}
	var out []Key
	for i, x := range meta.AsList(meta.AsMap(meta.AsMap(d.Data)["packages"])["keys"]) {
		k := meta.AsMap(x)
		id, b64 := meta.Str(k, "id"), meta.Str(k, "pub")
		pub, err := base64.StdEncoding.DecodeString(b64)
		if id == "" || err != nil || len(pub) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("system.rk: packages/keys/%d: kunci publik ed25519 (base64) tidak sah", i)
		}
		out = append(out, Key{ID: id, Pub: ed25519.PublicKey(pub)})
	}
	return out, nil
}

// Yanked returns the locked units (installed or detached) whose pinned version the index marks yanked, sorted. A lock
// that pins one keeps working, with the warning package_yanked (§2).
func Yanked(l *Lock, idx *Index) []string {
	out := []string{}
	if l == nil || idx == nil {
		return out
	}
	seen := map[string]bool{}
	for _, name := range sortedKeys(l.Units) {
		if _, v := idx.Find(name, l.Units[name].Version); v != nil && v.Yanked {
			out, seen[name] = append(out, name), true
		}
	}
	for _, name := range sortedKeys(l.Detached) {
		if _, v := idx.Find(name, l.Detached[name].Version); v != nil && v.Yanked && !seen[name] {
			out = append(out, name)
		}
	}
	return out
}
