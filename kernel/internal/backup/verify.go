package backup

import "os"

// Verify reads an archive back and checks every file against its manifest's sums: each data/ table copy and each
// site, apps and files entry is extracted to a temp dir and hashed, and an entry the manifest does not list is
// refused. It touches no database. A purge (contract 0004 §7) calls it on its fresh backup before it drops anything;
// an unreadable or truncated archive is ErrCorrupt.
func Verify(path string) (*Manifest, error) {
	tmp, err := os.MkdirTemp("", "rangka-verify-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	m, names, err := extract(path, tmp)
	if err != nil {
		return nil, err
	}
	if err := check(m, tmp, names); err != nil {
		return nil, err
	}
	return m, nil
}
