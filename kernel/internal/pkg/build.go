package pkg

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// dataStepsFile, at the root of a unit's source, declares its data steps (§6.4). It goes into the manifest, not
// into unit/.
const dataStepsFile = "data_steps.rk"

// Build reads a unit source directory (the folder holding module.rk or app.rk) and returns its manifest and files,
// keyed by archive path. It applies the reader's path, type and size rules, so an author sees a refusal at build
// time and not at install time.
func Build(srcDir string, b Built) (*Manifest, map[string][]byte, error) {
	kind, unitFile, err := unitKind(srcDir)
	if err != nil {
		return nil, nil, err
	}
	list, files, err := UnitFiles(srcDir)
	if err != nil {
		return nil, nil, err
	}

	raw, err := loadMap(filepath.Join(srcDir, unitFile))
	if err != nil {
		return nil, nil, err
	}
	m := &Manifest{Format: Format, Kind: kind, Schema: SchemaVersion, Files: list, Tree: TreeHash(list), Built: b}
	m.Built.At = b.At.UTC().Truncate(time.Second)
	m.Name, _ = raw["name"].(string)
	m.Version, _ = raw["version"].(string)
	m.Rangka, _ = raw["rangka"].(string)
	reqKey := "requires"
	if kind == meta.KindApp {
		reqKey = "modules"
	}
	if m.Requires, err = ranges(raw[reqKey], unitFile+" "+reqKey); err != nil {
		return nil, nil, err
	}
	if kind == meta.KindModule {
		if r, ok := m.Requires["rangka"]; ok { // a module names the kernel range among its requires
			if m.Rangka == "" {
				m.Rangka = r
			}
			delete(m.Requires, "rangka")
		}
	}
	if m.Hooks, err = strList(raw["hooks"], unitFile+" hooks"); err != nil {
		return nil, nil, err
	}
	for _, e := range rk.ListDir(filepath.Join(srcDir, "models")) {
		m.Models = append(m.Models, e.Stem)
	}
	sort.Strings(m.Models)
	if m.DataSteps, err = dataSteps(srcDir); err != nil {
		return nil, nil, err
	}
	// The built manifest must be one the reader accepts.
	parsed, err := ParseManifest(m.Bytes())
	if err != nil {
		return nil, nil, err
	}
	return parsed, files, nil
}

// UnitFiles reads the files of a unit source directory as Build packs them: archive paths prefixed unit/, the
// reader's path, type and size rules, data_steps.rk left out (it goes into the manifest), sorted by path. TreeHash of
// the list is the tree a package built from srcDir pins, so a directory copy can be matched against official builds.
func UnitFiles(srcDir string) ([]File, map[string][]byte, error) {
	files := map[string][]byte{}
	var list []File
	var total int64
	seen := map[string]string{}
	err := filepath.WalkDir(srcDir, func(fn string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(srcDir, fn)
		if rerr != nil {
			return rerr
		}
		if rel == "." || rel == dataStepsFile {
			return nil
		}
		ap := "unit/" + filepath.ToSlash(rel)
		if d.IsDir() {
			return checkPath(ap, true, seen)
		}
		if !d.Type().IsRegular() {
			return errf(CodeBadEntry, ap, "jenis entri ditolak; hanya berkas biasa dan folder")
		}
		if err := checkPath(ap, false, seen); err != nil {
			return err
		}
		body, rerr := readCapped(fn)
		if rerr != nil {
			return rerr
		}
		if len(body) > MaxFile {
			return errf(CodeBadEntry, ap, "berkas lebih dari %d byte", MaxFile)
		}
		total += int64(len(body))
		sum := sha256.Sum256(body)
		files[ap] = body
		list = append(list, File{Path: ap, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body))})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if total > MaxUnpacked || len(seen)+2 > MaxEntries {
		return nil, nil, errf(CodeBadEntry, "", "isi unit melebihi batas paket")
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Path < list[j].Path })
	return list, files, nil
}

func unitKind(srcDir string) (kind, file string, err error) {
	var found []string
	for _, f := range []string{"module.rk", "app.rk"} {
		if fi, err := os.Lstat(filepath.Join(srcDir, f)); err == nil && fi.Mode().IsRegular() {
			found = append(found, f)
		}
	}
	switch {
	case len(found) == 0:
		return "", "", errf(CodeBadEntry, srcDir, "folder unit tidak berisi module.rk atau app.rk")
	case len(found) > 1:
		return "", "", errf(CodeBadEntry, srcDir, "folder unit berisi module.rk dan app.rk sekaligus")
	case found[0] == "app.rk":
		return meta.KindApp, found[0], nil
	}
	return meta.KindModule, found[0], nil
}

func readCapped(fn string) ([]byte, error) {
	fh, err := os.Open(fn)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	return io.ReadAll(io.LimitReader(fh, MaxFile+1))
}

func loadMap(fn string) (map[string]any, error) {
	d, err := rk.Load(fn)
	if err != nil {
		return nil, err
	}
	raw, ok := d.Data.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: not a mapping", fn)
	}
	return raw, nil
}

func ranges(v any, what string) (map[string]string, error) {
	out := map[string]string{}
	if v == nil {
		return out, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: not a mapping", what)
	}
	for k, x := range m {
		s, ok := x.(string)
		if !ok {
			return nil, fmt.Errorf("%s.%s: the range must be a string", what, k)
		}
		out[k] = s
	}
	return out, nil
}

func strList(v any, what string) ([]string, error) {
	if v == nil {
		return nil, nil
	}
	l, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: not a list", what)
	}
	out := make([]string, 0, len(l))
	for _, x := range l {
		s, ok := x.(string)
		if !ok {
			return nil, fmt.Errorf("%s: every item must be a string", what)
		}
		out = append(out, s)
	}
	return out, nil
}

func dataSteps(srcDir string) ([]meta.DataStep, error) {
	fn := filepath.Join(srcDir, dataStepsFile)
	fi, err := os.Lstat(fn)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil || !fi.Mode().IsRegular() {
		return nil, errf(CodeBadEntry, dataStepsFile, "harus berkas biasa")
	}
	raw, err := loadMap(fn)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(raw["data_steps"])
	if err != nil {
		return nil, err
	}
	var steps []meta.DataStep
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&steps); err != nil {
		return nil, fmt.Errorf("%s: %v", dataStepsFile, err)
	}
	return steps, nil
}

// Pack writes a .rkpkg: rkpkg/manifest.json (mb, the signed bytes, written as given), rkpkg/signatures.json, then
// the files in manifest order. mb must parse, and files must hold exactly the manifest's files with their sizes and
// hashes. The output is deterministic: fixed modes and owners, built.at as every mtime, no gzip name or time.
func Pack(w io.Writer, mb []byte, sigs []Signature, files map[string][]byte) error {
	m, err := ParseManifest(mb)
	if err != nil {
		return err
	}
	if len(files) != len(m.Files) {
		for name := range files {
			if !slices.ContainsFunc(m.Files, func(f File) bool { return f.Path == name }) {
				return errf(CodeTampered, name, "berkas tidak tercantum di manifes")
			}
		}
	}
	for _, f := range m.Files {
		body, ok := files[f.Path]
		if !ok {
			return errf(CodeTampered, f.Path, "berkas di manifes tidak ada")
		}
		sum := sha256.Sum256(body)
		if int64(len(body)) != f.Size || hex.EncodeToString(sum[:]) != f.SHA256 {
			return errf(CodeTampered, f.Path, "isi berkas tidak cocok dengan manifes")
		}
	}
	if sigs == nil {
		sigs = []Signature{}
	}
	sb, err := json.Marshal(sigs)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(w)
	tw := tar.NewWriter(zw)
	mtime := m.Built.At.UTC().Truncate(time.Second)
	put := func(name string, body []byte) error {
		h := &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body)), ModTime: mtime}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		_, err := tw.Write(body)
		return err
	}
	if err := put(manifestPath, mb); err != nil {
		return err
	}
	if err := put(signaturesPath, sb); err != nil {
		return err
	}
	for _, f := range m.Files {
		if err := put(f.Path, files[f.Path]); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return zw.Close()
}
