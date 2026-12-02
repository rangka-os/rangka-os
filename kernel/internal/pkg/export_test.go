package pkg

import "io"

// ReadStats runs the reader and reports how many tar entries it opened and how many decompressed bytes it read.
func ReadStats(r io.Reader, o ReadOpts) (*Package, int, int64, error) {
	p, st, err := read(r, o)
	return p, st.entries, st.unpacked, err
}

var CheckPath = checkPath

// SetCreateHook makes Cache.Put call f before writing each file; the returned func restores the previous hook.
func SetCreateHook(f func(rel string) error) func() {
	old := createHook
	createHook = f
	return func() { createHook = old }
}

// SetBundled replaces bundle.Packages (and the bundled index signature) for Sources; the returned func restores it.
func SetBundled(f func() (files map[string][]byte, index, sig []byte)) func() {
	old := bundled
	bundled = f
	return func() { bundled = old }
}
