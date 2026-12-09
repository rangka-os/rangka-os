package connkit

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
)

// ManifestName is the archive's first entry, <name>/rangka-connector.json.
const ManifestName = "rangka-connector.json"

// Pack limits.
const (
	MaxPackFiles = 2000
	MaxPackBytes = 50 << 20
)

// packTime is every entry's modification time, so the same folder packs to the same bytes.
var packTime = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// Manifest describes a packed connector.
type Manifest struct {
	Name    string         `json:"name"`
	Version string         `json:"version"`
	Schema  string         `json:"schema"`
	Files   []ManifestFile `json:"files"`
}

// ManifestFile is one packed file, its path relative to the connector folder.
type ManifestFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// skipped are left out of an archive without a refusal: version control, caches and desktop files.
var skipped = map[string]bool{".git": true, "__pycache__": true, ".DS_Store": true}

// secretLooking reports whether a file name looks like it holds a secret, so it never ships in an archive.
func secretLooking(base string) bool {
	b := strings.ToLower(base)
	switch {
	case b == ".env" || strings.HasPrefix(b, ".env."), b == ".npmrc", b == ".netrc":
		return true
	case strings.HasPrefix(b, "id_rsa"), strings.HasPrefix(b, "id_ed25519"), strings.HasPrefix(b, "id_ecdsa"):
		return true
	}
	for _, ext := range []string{".pem", ".key", ".p12", ".pfx", ".jks"} {
		if strings.HasSuffix(b, ext) {
			return true
		}
	}
	return false
}

// privateKey reports whether a file's content holds a private key: a PEM block (RSA, EC, OpenSSH, PKCS#8, encrypted)
// or a PKCS#12 bundle (a DER SEQUENCE whose first element is the version INTEGER 3).
func privateKey(b []byte) bool {
	if bytes.Contains(b, []byte("PRIVATE KEY-----")) || bytes.Contains(b, []byte("BEGIN OPENSSH PRIVATE KEY")) {
		return true
	}
	if len(b) >= 8 && b[0] == 0x30 {
		switch b[1] {
		case 0x82:
			return bytes.HasPrefix(b[4:], []byte{0x02, 0x01, 0x03})
		case 0x83:
			return bytes.HasPrefix(b[5:], []byte{0x02, 0x01, 0x03})
		case 0x80:
			return bytes.HasPrefix(b[2:], []byte{0x02, 0x01, 0x03})
		}
	}
	return false
}

// archiveName reports whether a file name is an archive: an older pack of the folder must not be packed into a new one.
func archiveName(base string) bool {
	b := strings.ToLower(base)
	return strings.HasSuffix(b, ".tar.gz") || strings.HasSuffix(b, ".tgz") || strings.HasSuffix(b, ".zip")
}

// ErrOutputInside is returned when the archive would be written inside the folder it packs.
var ErrOutputInside = errors.New("the archive would be written inside the folder it packs: write it elsewhere (-o ../<name>-<version>.tar.gz)")

// Pack writes the connector folder as a deterministic tar.gz (contract 0089 §4) and returns its manifest and notes
// (files left out). dest is where the caller will write the archive ("" when not a file): a dest inside the folder is
// refused, since the next pack would read the archive back in. Nothing is written to w when the folder is refused.
func Pack(dir, dest string, w io.Writer) (*Manifest, []string, error) {
	l, err := Load(dir)
	if err != nil {
		return nil, nil, err
	}
	if dest != "" {
		abs, err := filepath.Abs(dest)
		if err != nil {
			return nil, nil, err
		}
		if rel, err := filepath.Rel(l.Dir, abs); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, nil, ErrOutputInside
		}
	}
	if n := l.Errors(); n > 0 || l.Data == nil {
		return nil, nil, fmt.Errorf("%s: connector.rk has %d validator error(s): run rangka connector test first", l.Name, n)
	}
	version := meta.Str(l.Data, "version")
	if version == "" {
		return nil, nil, fmt.Errorf("%s: connector.rk has no version", l.Name)
	}
	var notes, rels []string
	var total int64
	err = filepath.WalkDir(l.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == l.Dir {
			return nil
		}
		rel, err := filepath.Rel(l.Dir, p)
		if err != nil || strings.HasPrefix(rel, "..") {
			return fmt.Errorf("%s is outside the folder", p)
		}
		rel = filepath.ToSlash(rel)
		if skipped[d.Name()] {
			notes = append(notes, "left out "+rel)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink: copy the file in instead", rel)
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", rel)
		}
		if secretLooking(d.Name()) {
			return fmt.Errorf("%s looks like a secret: keys never ship with a connector (contract 0017 §1)", rel)
		}
		if archiveName(d.Name()) {
			return fmt.Errorf("%s is an archive: move it out of the folder (an older pack must not ship inside a new one)", rel)
		}
		if rel == ManifestName {
			return fmt.Errorf("%s is the archive's manifest name: rename the file", rel)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		rels = append(rels, rel)
		if len(rels) > MaxPackFiles || total > MaxPackBytes {
			return fmt.Errorf("more than %d files or %d MB", MaxPackFiles, MaxPackBytes>>20)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	sort.Strings(rels)
	m := &Manifest{Name: l.Name, Version: version, Schema: "0.5", Files: []ManifestFile{}}
	contents := make([][]byte, len(rels))
	for i, rel := range rels {
		b, err := os.ReadFile(filepath.Join(l.Dir, filepath.FromSlash(rel)))
		if err != nil {
			return nil, nil, err
		}
		if privateKey(b) {
			return nil, nil, fmt.Errorf("%s holds a private key: keys never ship with a connector (contract 0017 §1)", rel)
		}
		sum := sha256.Sum256(b)
		contents[i] = b
		m.Files = append(m.Files, ManifestFile{Path: rel, Size: int64(len(b)), SHA256: hex.EncodeToString(sum[:])})
	}
	mb, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, nil, err
	}
	tw := tar.NewWriter(gz)
	add := func(name string, b []byte) error {
		h := &tar.Header{Typeflag: tar.TypeReg, Name: l.Name + "/" + name, Size: int64(len(b)), Mode: 0o644, ModTime: packTime, Format: tar.FormatPAX}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		_, err := tw.Write(b)
		return err
	}
	if err := add(ManifestName, append(mb, '\n')); err != nil {
		return nil, nil, err
	}
	for i, rel := range rels {
		if err := add(rel, contents[i]); err != nil {
			return nil, nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, nil, err
	}
	if _, err := w.Write(buf.Bytes()); err != nil {
		return nil, nil, err
	}
	return m, notes, nil
}

// Verify reads an archive back (contract 0089 §4): the manifest first, every entry a regular file under <name>/ with
// a clean path, sizes and SHA-256 as the manifest says, nothing missing or extra, and the connector validates.
func Verify(r io.Reader) (*Manifest, error) {
	gz, err := gzip.NewReader(io.LimitReader(r, MaxPackBytes+1<<20))
	if err != nil {
		return nil, fmt.Errorf("not a tar.gz: %w", err)
	}
	tr := tar.NewReader(gz)
	h, err := tr.Next()
	if err != nil {
		return nil, fmt.Errorf("empty archive: %w", err)
	}
	name, rest, ok := strings.Cut(h.Name, "/")
	if !ok || rest != ManifestName || h.Typeflag != tar.TypeReg || !nameRe.MatchString(name) {
		return nil, fmt.Errorf("the first entry is %q, not <name>/%s", h.Name, ManifestName)
	}
	mb, err := io.ReadAll(io.LimitReader(tr, 1<<20))
	if err != nil {
		return nil, err
	}
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(mb))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	if m.Name != name {
		return nil, fmt.Errorf("manifest names %q, the archive's folder is %q", m.Name, name)
	}
	want := map[string]ManifestFile{}
	for _, f := range m.Files {
		if _, dup := want[f.Path]; dup {
			return nil, fmt.Errorf("manifest lists %s twice", f.Path)
		}
		want[f.Path] = f
	}
	tmp, err := os.MkdirTemp("", "rangka-connector-verify-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	root := filepath.Join(tmp, name)
	seen := map[string]bool{}
	var total int64
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		rel, ok := strings.CutPrefix(h.Name, name+"/")
		if !ok || rel == "" || path.Clean(rel) != rel || strings.HasPrefix(rel, "../") || rel == ".." ||
			strings.HasPrefix(rel, "/") || strings.Contains(rel, `\`) || rel == ManifestName {
			return nil, fmt.Errorf("entry %q is not a clean path under %s/", h.Name, name)
		}
		if h.Typeflag != tar.TypeReg {
			return nil, fmt.Errorf("entry %s is not a regular file", rel)
		}
		if secretLooking(path.Base(rel)) || archiveName(path.Base(rel)) {
			return nil, fmt.Errorf("entry %s looks like a secret or an archive", rel)
		}
		f, listed := want[rel]
		if !listed {
			return nil, fmt.Errorf("entry %s is not in the manifest", rel)
		}
		if seen[rel] {
			return nil, fmt.Errorf("entry %s appears twice", rel)
		}
		seen[rel] = true
		total += h.Size
		if total > MaxPackBytes {
			return nil, fmt.Errorf("more than %d MB", MaxPackBytes>>20)
		}
		b, err := io.ReadAll(io.LimitReader(tr, h.Size+1))
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(b)
		if int64(len(b)) != f.Size || hex.EncodeToString(sum[:]) != f.SHA256 {
			return nil, fmt.Errorf("entry %s does not match the manifest (size or sha256)", rel)
		}
		if privateKey(b) {
			return nil, fmt.Errorf("entry %s holds a private key", rel)
		}
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(full, b, 0o644); err != nil {
			return nil, err
		}
	}
	for _, p := range sortedKeys(want) {
		if !seen[p] {
			return nil, fmt.Errorf("manifest lists %s, the archive does not hold it", p)
		}
	}
	l, err := Load(root)
	if err != nil {
		return nil, err
	}
	if n := l.Errors(); n > 0 || l.Data == nil {
		return nil, fmt.Errorf("the packed connector.rk has %d validator error(s)", n)
	}
	if v := meta.Str(l.Data, "version"); v != m.Version || meta.Str(l.Data, "name") != m.Name {
		return nil, fmt.Errorf("connector.rk is %s %s, the manifest says %s %s", meta.Str(l.Data, "name"), v, m.Name, m.Version)
	}
	return &m, nil
}

// ArchiveName is the default archive file name of a connector folder: <name>-<version>.tar.gz.
func ArchiveName(dir string) (string, error) {
	l, err := Load(dir)
	if err != nil {
		return "", err
	}
	v := meta.Str(l.Data, "version")
	if v == "" {
		return "", fmt.Errorf("%s: connector.rk has no version", l.Name)
	}
	return l.Name + "-" + v + ".tar.gz", nil
}
