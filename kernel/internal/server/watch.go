package server

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// rangka serve --watch (contract 0149): in dev, the kernel reloads its metadata when a file under the metadata
// directories changes, through the same Reload a change set uses (validate, migrate, swap the registry). Metadata with
// errors is refused by Reload's own validation: the last good registry keeps serving and the errors are printed.

// WatchInterval is how often the directories are scanned; WatchDebounce is how long they must stay unchanged
// before a reload (an editor's save, a git checkout or a scaffold writing several files reloads once).
var (
	WatchInterval = 500 * time.Millisecond
	WatchDebounce = 300 * time.Millisecond
)

// watchMaxFiles bounds one scan: a directory with more metadata files than this is not a metadata tree.
const watchMaxFiles = 50000

// watchExts are the files that are metadata: .rk, the scripts beside them (contract 0108), print templates (.html)
// and the package lock.
var watchExts = map[string]bool{".rk": true, ".js": true, ".html": true, ".lock": true}

// WatchAllowed refuses --watch outside dev mode: deploy target dev only (not desktop, docker or a host), never with
// --request-only, never with RANGKA_ENV=production. A file saved on a live installation must not change its tables.
func WatchAllowed(c Config) error {
	t := c.DeployTarget
	if t == "" {
		t = "dev"
	}
	switch {
	case t != "dev":
		return fmt.Errorf("--watch hanya untuk --deploy-target dev (sekarang %s): di instalasi lain metadata berubah lewat change set", t)
	case c.RequestOnly:
		return fmt.Errorf("--watch tidak bisa dengan --request-only")
	case Production():
		return fmt.Errorf("--watch tidak bisa dengan RANGKA_ENV=production")
	}
	return nil
}

// WatchDirs are the metadata directories serve reads: apps, modules, the site and connectors (those that exist).
func (c Config) WatchDirs() []string {
	mods := c.ModulesDir
	if mods == "" {
		mods = meta.DefaultModulesDir(c.AppsDir)
	}
	var out []string
	seen := map[string]bool{}
	for _, d := range []string{c.AppsDir, mods, c.SiteDir, c.ConnectorsDir} {
		if d == "" {
			continue
		}
		abs, err := filepath.Abs(d)
		if err != nil || seen[abs] {
			continue
		}
		if st, err := os.Stat(abs); err == nil && st.IsDir() {
			seen[abs] = true
			out = append(out, abs)
		}
	}
	return out
}

// Watch reloads the metadata while ctx lives whenever the watched files change (contract 0149). It refuses outside
// dev mode (WatchAllowed). The loop runs in the background and Wait waits for it.
func (s *Server) Watch(ctx context.Context) error {
	if err := WatchAllowed(s.Cfg); err != nil {
		return err
	}
	w := &watcher{dirs: s.Cfg.WatchDirs(), skip: s.watchSkip(), reload: s.Reload, logf: s.Cfg.Logf, interval: WatchInterval, debounce: WatchDebounce}
	s.Cfg.Logf("watch: reloading metadata on changes under %s", strings.Join(w.dirs, ", "))
	s.wg.Add(1)
	go func() { defer s.wg.Done(); w.run(ctx) }()
	return nil
}

// watchSkip are directories inside the watched ones that hold data, not metadata: the uploads directory and the
// site's data/ and backups/ (as backups leave them out).
func (s *Server) watchSkip() map[string]bool {
	skip := map[string]bool{}
	add := func(p string) {
		if p == "" {
			return
		}
		if abs, err := filepath.Abs(p); err == nil {
			skip[abs] = true
		}
	}
	add(s.Cfg.FilesDir)
	if s.Cfg.SiteDir != "" {
		add(filepath.Join(s.Cfg.SiteDir, "data"))
		add(filepath.Join(s.Cfg.SiteDir, "backups"))
	}
	return skip
}

type watcher struct {
	dirs               []string
	skip               map[string]bool
	reload             func(context.Context) error
	logf               func(string, ...any)
	interval, debounce time.Duration
}

type fileStamp struct {
	size int64
	mod  time.Time
}

// scan lists the metadata files under the directories with their size and modification time. Dot folders
// (.git, .rangka: the package cache is checked through rangka.lock), node_modules and the skipped folders are passed
// over.
func (w *watcher) scan() map[string]fileStamp {
	out := map[string]fileStamp{}
	for _, root := range w.dirs {
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if p != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || w.skip[p]) {
					return filepath.SkipDir
				}
				return nil
			}
			if !watchExts[filepath.Ext(p)] || len(out) >= watchMaxFiles {
				return nil
			}
			if info, err := d.Info(); err == nil {
				out[p] = fileStamp{info.Size(), info.ModTime()}
			}
			return nil
		})
	}
	return out
}

// changed names what differs between two scans (at most three paths, for the log line).
func changed(a, b map[string]fileStamp) []string {
	var out []string
	for p, x := range b {
		if y, ok := a[p]; !ok || y != x {
			out = append(out, p)
		}
	}
	for p := range a {
		if _, ok := b[p]; !ok {
			out = append(out, p)
		}
	}
	return out
}

func (w *watcher) run(ctx context.Context) {
	last := w.scan()
	t := time.NewTicker(w.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := w.scan()
		diff := changed(last, now)
		if len(diff) == 0 {
			continue
		}
		// debounce: wait until the files stay the same for one debounce period
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(w.debounce):
			}
			next := w.scan()
			more := changed(now, next)
			now = next
			if len(more) == 0 {
				break
			}
			diff = append(diff, more...)
		}
		last = now
		w.logf("watch: %s changed; reloading metadata", describe(diff))
		start := time.Now()
		if err := w.reload(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			w.logf("watch: reload refused, still serving the last good metadata: %v", err)
			continue
		}
		w.logf("watch: reloaded in %s", time.Since(start).Round(time.Millisecond))
	}
}

func describe(paths []string) string {
	seen := map[string]bool{}
	var uniq []string
	for _, p := range paths {
		if !seen[p] {
			seen[p] = true
			uniq = append(uniq, p)
		}
	}
	sort.Strings(uniq)
	if len(uniq) <= 3 {
		return strings.Join(uniq, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(uniq[:3], ", "), len(uniq)-3)
}
