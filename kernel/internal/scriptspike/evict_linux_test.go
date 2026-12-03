//go:build linux

package scriptspike

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// evictPageCache drops dir's files from the OS page cache without root: fsync, then
// posix_fadvise(POSIX_FADV_DONTNEED). Returns the bytes evicted.
func evictPageCache(tb testing.TB, dir string) int64 {
	var total int64
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		st, _ := f.Stat()
		total += st.Size()
		f.Sync()
		const fadvDontNeed = 4
		if _, _, e := syscall.Syscall6(syscall.SYS_FADVISE64, f.Fd(), 0, 0, fadvDontNeed, 0, 0); e != 0 {
			return e
		}
		return nil
	})
	if err != nil {
		tb.Fatal(err)
	}
	return total
}

// M7: the warm disk-cache compile with the cache files evicted from the page cache
// before every start, so the figure includes reading them from disk.
func BenchmarkColdCompileDiskCacheEvicted(b *testing.B) {
	dir := b.TempDir()
	warm, err := NewRuntimeWithOptions(context.Background(), Options{CacheDir: dir})
	if err != nil {
		b.Fatal(err)
	}
	warm.Close(context.Background())
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		n := evictPageCache(b, dir)
		b.StartTimer()
		r, err := NewRuntimeWithOptions(context.Background(), Options{CacheDir: dir})
		if err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		r.Close(context.Background())
		if i == 0 {
			b.ReportMetric(float64(n), "cache-bytes")
		}
		b.StartTimer()
	}
}
