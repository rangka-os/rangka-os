//go:build unix

package pkg

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

// oNoFollow makes OpenFile refuse a symlink in the last path element.
const oNoFollow = syscall.O_NOFOLLOW

// lockWait bounds how long lockFile waits for another holder.
var lockWait = 30 * time.Second

// lockFile takes an exclusive flock on path (created 0600) and returns its release. Each call opens its own file
// description, so goroutines of one process exclude each other as well as other processes. A filesystem without
// flock gets no lock: extraction is still correct (every copy is verified and renamed into place atomically).
func lockFile(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("berkas kunci cache tidak bisa dibuka: %w", err)
	}
	deadline := time.Now().Add(lockWait)
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			f.Close()
			return func() {}, nil
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, fmt.Errorf("cache paket sedang dikunci proses lain (%s)", path)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
