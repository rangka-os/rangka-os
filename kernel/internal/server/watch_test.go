package server

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/testdb"
)

func TestWatchAllowed(t *testing.T) {
	t.Setenv("RANGKA_ENV", "")
	for _, c := range []struct {
		cfg Config
		ok  bool
	}{
		{Config{}, true},
		{Config{DeployTarget: "dev"}, true},
		{Config{DeployTarget: "desktop"}, false},
		{Config{DeployTarget: "docker"}, false},
		{Config{DeployTarget: "cloud"}, false},
		{Config{DeployTarget: "dev", RequestOnly: true}, false},
	} {
		if err := WatchAllowed(c.cfg); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.cfg, err)
		}
	}
	t.Setenv("RANGKA_ENV", "production")
	if WatchAllowed(Config{DeployTarget: "dev"}) == nil {
		t.Error("allowed with RANGKA_ENV=production")
	}
}

// TestWatcherDebounce: a burst of saves reloads once after the files settle; files that are not metadata and the
// skipped folders (uploads, dot folders) never reload; a refused reload is logged and the next change reloads again.
func TestWatcherDebounce(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	for _, d := range []string{"models", "data", ".git"} {
		os.MkdirAll(filepath.Join(dir, d), 0o755)
	}
	var reloads atomic.Int32
	var fail atomic.Bool
	var mu sync.Mutex
	var logs []string
	w := &watcher{dirs: []string{dir}, skip: map[string]bool{data: true}, interval: 20 * time.Millisecond, debounce: 250 * time.Millisecond,
		reload: func(context.Context) error {
			reloads.Add(1)
			if fail.Load() {
				return fmt.Errorf("metadata has 1 error(s):\n  models/a0.rk:1:1 schema x bad")
			}
			return nil
		},
		logf: func(f string, a ...any) { mu.Lock(); logs = append(logs, fmt.Sprintf(f, a...)); mu.Unlock() }}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	time.Sleep(50 * time.Millisecond) // the first scan

	wait := func(n int32) {
		t.Helper()
		for i := 0; i < 500 && reloads.Load() < n; i++ {
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(400 * time.Millisecond) // no extra reload follows
		if got := reloads.Load(); got != n {
			t.Fatalf("reloads = %d, want %d; log %v", got, n, logs)
		}
	}
	// a burst (a checkout, a scaffold writing several files) within the debounce reloads once
	for i := 0; i < 5; i++ {
		os.WriteFile(filepath.Join(dir, "models", fmt.Sprintf("a%d.rk", i)), []byte(fmt.Sprintf("name: a%d\n", i)), 0o644)
	}
	wait(1)
	// not metadata, an upload, a .git file: nothing
	os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(data, "upload.rk"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(dir, ".git", "HEAD.rk"), []byte("x"), 0o644)
	wait(1)
	// a refused reload is logged; the next change tries again; a deleted file counts as a change
	fail.Store(true)
	os.WriteFile(filepath.Join(dir, "models", "b.rk"), []byte("name: b\n"), 0o644)
	wait(2)
	mu.Lock()
	joined := strings.Join(logs, "\n")
	mu.Unlock()
	if !strings.Contains(joined, "reload refused, still serving the last good metadata") || !strings.Contains(joined, "models/a0.rk:1:1 schema") {
		t.Fatalf("the refusal and its errors are not logged:\n%s", joined)
	}
	fail.Store(false)
	os.Remove(filepath.Join(dir, "models", "b.rk"))
	wait(3)
}

// TestServeWatch (DB): rangka serve --watch in dev picks up a new company model, keeps serving the last good metadata
// when a file breaks it (and prints the errors), and reloads again once the file is fixed.
func TestServeWatch(t *testing.T) {
	oldI, oldD := WatchInterval, WatchDebounce
	WatchInterval, WatchDebounce = 50*time.Millisecond, 100*time.Millisecond
	defer func() { WatchInterval, WatchDebounce = oldI, oldD }()
	var mu sync.Mutex
	var logs []string
	e := newEnvCfg(t, false, func(dir string) (string, string) {
		for _, p := range []string{testdb.Catalogue("apps"), testdb.Catalogue("fixtures"), testdb.Catalogue("sites")} {
			if err := exec.Command("cp", "-r", p, filepath.Join(dir, filepath.Base(p))).Run(); err != nil {
				t.Fatal(err)
			}
		}
		return filepath.Join(dir, "apps"), filepath.Join(dir, "sites", "kopi-senja")
	}, func(c *Config) {
		c.DeployTarget = "dev"
		c.Logf = func(f string, a ...any) { mu.Lock(); logs = append(logs, fmt.Sprintf(f, a...)); mu.Unlock() }
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := e.s.Watch(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for i := 0; i < 300; i++ {
			if ok() {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("%s: not within 6s; log:\n%s", what, strings.Join(logs, "\n"))
	}
	logged := func(s string) func() bool {
		return func() bool { mu.Lock(); defer mu.Unlock(); return strings.Contains(strings.Join(logs, "\n"), s) }
	}
	models := filepath.Join(e.site, "models")
	os.MkdirAll(models, 0o755)
	good := "name: x_catatan\nlabel: {id: Catatan}\ntitle_field: judul\nfields:\n  - {name: judul, type: data, label: {id: Judul}, required: true}\n"
	os.WriteFile(filepath.Join(models, "x_catatan.rk"), []byte(good), 0o644)
	waitFor("the new model is served", func() bool { return e.s.Engine.Reg().Model("x_catatan") != nil })
	e.login()
	e.must(201, "POST", "/api/v1/r/x_catatan", map[string]any{"judul": "Pertama"}) // migrated: its table exists

	// broken: the last good registry keeps serving, the errors are printed
	before := e.s.Engine.Reg()
	os.WriteFile(filepath.Join(models, "x_catatan.rk"), []byte(strings.Replace(good, "type: data", "type: bogus", 1)), 0o644)
	waitFor("the refusal is logged", logged("reload refused, still serving the last good metadata"))
	if !logged("x_catatan.rk")() || !logged("bogus")() {
		t.Fatalf("the errors are not printed: %v", logs)
	}
	if e.s.Engine.Reg() != before || e.s.Engine.Reg().Model("x_catatan").Field("judul").Type != "data" {
		t.Fatal("a broken file replaced the registry")
	}
	e.must(200, "GET", "/api/v1/r/x_catatan", nil)

	// fixed: reloads again, with the new field
	os.WriteFile(filepath.Join(models, "x_catatan.rk"), []byte(good+"  - {name: isi, type: text, label: {id: Isi}}\n"), 0o644)
	waitFor("the fixed file is served", func() bool {
		m := e.s.Engine.Reg().Model("x_catatan")
		return m != nil && m.Field("isi") != nil
	})
	e.must(201, "POST", "/api/v1/r/x_catatan", map[string]any{"judul": "Kedua", "isi": "ada kolomnya"})
}
