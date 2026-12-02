package pkg

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// Expect is what a caller asked for: the request, the index entry and the lock. Read requires it.
//
// Normally every field must be set and equal the manifest. Local is the reduced check for a CLI dev install of a
// local file or folder (§8), which has no index entry or lock: only Name is required, and Kind, Version and Tree
// are compared when set.
type Expect struct {
	Name, Kind, Version, Tree string
	Local                     bool
}

// Expect checks the manifest against e (package_mismatch) and against the unit file the package carries:
// unit/<kind>.rk must exist, the other kind's file must not, and its name and version must equal the manifest's.
func (p *Package) Expect(e Expect) error {
	m := p.Manifest
	if e.Name == "" || (!e.Local && (e.Kind == "" || e.Version == "" || e.Tree == "")) {
		return errf(CodeMismatch, e.Name, "permintaan paket tidak lengkap (nama, jenis, versi dan tree wajib)")
	}
	switch {
	case m.Name != e.Name:
		return errf(CodeMismatch, e.Name, "paket berisi %q, bukan %q", m.Name, e.Name)
	case e.Kind != "" && m.Kind != e.Kind:
		return errf(CodeMismatch, e.Name, "paket berjenis %s, bukan %s", m.Kind, e.Kind)
	case e.Version != "" && m.Version != e.Version:
		return errf(CodeMismatch, e.Name, "paket berversi %s, bukan %s", m.Version, e.Version)
	case e.Tree != "" && m.Tree != e.Tree:
		return errf(CodeMismatch, e.Name, "tree paket %s, bukan %s", m.Tree, e.Tree)
	}
	name := e.Name
	var unitFile, other string
	switch m.Kind {
	case meta.KindModule:
		unitFile, other = "unit/module.rk", "unit/app.rk"
	case meta.KindApp:
		unitFile, other = "unit/app.rk", "unit/module.rk"
	default:
		return errf(CodeMismatch, name, "jenis paket %q tidak dikenal", m.Kind)
	}
	if _, ok := p.Files[other]; ok {
		return errf(CodeMismatch, other, "paket %s tidak boleh berisi %s", m.Kind, other)
	}
	b, ok := p.Files[unitFile]
	if !ok {
		return errf(CodeMismatch, unitFile, "paket tidak berisi %s", unitFile)
	}
	d, err := rk.LoadBytes(unitFile, b)
	if err != nil {
		return errf(CodeMismatch, unitFile, "berkas unit tidak terbaca: %v", err)
	}
	raw, _ := d.Data.(map[string]any)
	if raw["name"] != m.Name || raw["version"] != m.Version {
		return errf(CodeMismatch, unitFile, "nama atau versi berkas unit tidak sama dengan manifes (%s %s)", m.Name, m.Version)
	}
	return nil
}

// VerifyDir re-checks an extracted unit: Lstat every file (regular, manifest size), re-hash, compare tree.
// dir holds unit/ (and rkpkg/, which is not checked here). A symlink anywhere under unit/, a file not in the
// manifest, or a manifest file that is missing is package_tampered.
func VerifyDir(dir string, m *Manifest) error {
	want := make(map[string]File, len(m.Files))
	for _, f := range m.Files {
		want[f.Path] = f
	}
	if fi, err := os.Lstat(filepath.Join(dir, "unit")); err != nil || !fi.IsDir() {
		return errf(CodeTampered, "unit", "folder unit tidak ada atau bukan folder")
	}
	dirs := parentDirs(m.Files)
	got := make([]File, 0, len(m.Files))
	err := filepath.WalkDir(filepath.Join(dir, "unit"), func(fn string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(dir, fn)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if !dirs[rel] {
				return errf(CodeTampered, rel, "folder tidak memuat berkas manifes mana pun")
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return errf(CodeTampered, rel, "bukan berkas biasa")
		}
		f, ok := want[rel]
		if !ok {
			return errf(CodeTampered, rel, "berkas tidak tercantum di manifes")
		}
		li, ierr := d.Info()
		if ierr != nil {
			return errf(CodeTampered, rel, "berkas tidak terbaca: %v", ierr)
		}
		sum, size, herr := hashFile(fn, li)
		if herr != nil {
			return errf(CodeTampered, rel, "berkas tidak terbaca: %v", herr)
		}
		if size != f.Size || sum != f.SHA256 {
			return errf(CodeTampered, rel, "isi berkas tidak cocok dengan manifes")
		}
		got = append(got, f)
		return nil
	})
	if err != nil {
		if CodeOf(err) != "" {
			return err
		}
		return errf(CodeTampered, "", "unit tidak terbaca: %v", err)
	}
	if len(got) != len(m.Files) {
		have := make(map[string]bool, len(got))
		for _, f := range got {
			have[f.Path] = true
		}
		for _, f := range m.Files {
			if !have[f.Path] {
				return errf(CodeTampered, f.Path, "berkas di manifes tidak ada")
			}
		}
	}
	if TreeHash(got) != m.Tree {
		return errf(CodeTampered, "", "tree unit tidak cocok dengan manifes")
	}
	return nil
}

// hashFile hashes fn, which must still be the regular file lstat found (li): a swap for a symlink between the walk
// and the open is refused.
func hashFile(fn string, li fs.FileInfo) (string, int64, error) {
	fh, err := os.Open(fn)
	if err != nil {
		return "", 0, err
	}
	defer fh.Close()
	fi, err := fh.Stat()
	if err != nil {
		return "", 0, err
	}
	if !fi.Mode().IsRegular() || !os.SameFile(li, fi) {
		return "", 0, fs.ErrInvalid
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(fh, MaxFile+1))
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
