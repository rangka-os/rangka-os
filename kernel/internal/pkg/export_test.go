package pkg

import "io"

// ReadStats runs the reader and reports how many tar entries it opened and how many decompressed bytes it read.
func ReadStats(r io.Reader, o ReadOpts) (*Package, int, int64, error) {
	p, st, err := read(r, o)
	return p, st.entries, st.unpacked, err
}

var CheckPath = checkPath
