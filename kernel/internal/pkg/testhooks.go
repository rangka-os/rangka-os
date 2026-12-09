package pkg

import "testing"

// SetBundleForTest makes files, index and sig the bundled packages and officialURL the official index, for other
// packages' tests (pkgtest.Catalog.Bundle); it panics unless testing.Testing(). restore undoes both. Like
// SetKeysForTest, the setting is process-wide: tests that use it must not run in parallel.
func SetBundleForTest(files map[string][]byte, index, sig []byte, officialURL string) (restore func()) {
	if !testing.Testing() {
		panic("pkg.SetBundleForTest called outside go test")
	}
	oldB, oldU := bundled, officialIndexURL
	bundled = func() (map[string][]byte, []byte, []byte) { return files, index, sig }
	officialIndexURL = officialURL
	return func() { bundled, officialIndexURL = oldB, oldU }
}
