package pkg

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/schema"
)

// Format is the manifest format this kernel reads. Scripts, if they ever land, need format 2 (contract 0004 §8).
const Format = 1

// SchemaVersion is the metadata schema this kernel builds packages against, e.g. "0.5".
var SchemaVersion = path.Base(strings.TrimSuffix(schema.Base, "/"))

const manifestKind = "rkpkg-manifest"

// Manifest is rkpkg/manifest.json (schema/0.5/rkpkg-manifest.json). Every field is written, empty or not, because
// the schema requires them all.
type Manifest struct {
	Format    int               `json:"format"`
	Name      string            `json:"name"`
	Kind      string            `json:"kind"` // meta.KindModule or meta.KindApp
	Version   string            `json:"version"`
	Rangka    string            `json:"rangka"`
	Schema    string            `json:"schema"`
	Requires  map[string]string `json:"requires"`
	Hooks     []string          `json:"hooks"`
	Models    []string          `json:"models"`
	DataSteps []meta.DataStep   `json:"data_steps"`
	Files     []File            `json:"files"`
	Tree      string            `json:"tree"`
	Built     Built             `json:"built"`
	Changelog map[string]string `json:"changelog"`

	// Digest is ManifestDigest of the bytes ParseManifest read; a lock pins it beside Tree. Not part of the JSON.
	Digest string `json:"-"`
}

// ManifestDigest is "sha256:" + hex of manifest bytes: what a lock entry's manifest pins.
func ManifestDigest(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// File is one unit file in the manifest.
type File struct {
	Path   string `json:"path"` // relative to the archive root, e.g. unit/models/lead.rk
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Built records where a package came from.
type Built struct {
	Repo   string    `json:"repo"`
	Tag    string    `json:"tag"`
	Commit string    `json:"commit"`
	At     time.Time `json:"at"`
}

// ParseManifest decodes and checks manifest bytes: strict JSON, the embedded schema, sorted unique file paths that
// satisfy §8, and a tree that hashes the file list. It does not check a signature.
func ParseManifest(b []byte) (*Manifest, error) {
	const at = "rkpkg/manifest.json"
	if len(b) > MaxManifest {
		return nil, errf(CodeBadEntry, at, "manifes lebih dari %d byte", MaxManifest)
	}
	set := schema.Embedded()
	if !set.Has(manifestKind) {
		return nil, errf(CodeBadEntry, at, "skema manifes tidak tersedia di kernel ini")
	}
	var plain any
	if err := json.Unmarshal(b, &plain); err != nil {
		return nil, errf(CodeBadEntry, at, "manifes bukan JSON yang sah: %v", err)
	}
	if errs := set.Validate(manifestKind, schema.FromData(plain)); len(errs) > 0 {
		return nil, errf(CodeBadEntry, at, "manifes tidak sesuai skema: %s %s", errs[0].PathString(), errs[0].Message)
	}
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, errf(CodeBadEntry, at, "manifes tidak terbaca: %v", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errf(CodeBadEntry, at, "ada data setelah manifes")
	}
	if m.Format != Format {
		return nil, errf(CodeBadEntry, at, "format manifes %d tidak didukung", m.Format)
	}
	seen := map[string]string{}
	var total int64
	for i, f := range m.Files {
		if i > 0 && m.Files[i-1].Path >= f.Path {
			return nil, errf(CodeBadEntry, f.Path, "daftar berkas manifes tidak urut atau ganda")
		}
		if err := checkPath(f.Path, false, seen); err != nil {
			return nil, err
		}
		if f.Size > MaxFile {
			return nil, errf(CodeBadEntry, f.Path, "berkas lebih dari %d byte", MaxFile)
		}
		total += f.Size
	}
	// A path cannot be both a file and the folder of another file: it could not be extracted.
	dirs := parentDirs(m.Files)
	for _, f := range m.Files {
		if dirs[f.Path] {
			return nil, errf(CodeBadEntry, f.Path, "jalur ini berkas sekaligus folder berkas lain")
		}
	}
	if total > MaxUnpacked || len(m.Files)+2 > MaxEntries {
		return nil, errf(CodeBadEntry, at, "isi paket melebihi batas")
	}
	if TreeHash(m.Files) != m.Tree {
		return nil, errf(CodeTampered, at, "tree manifes tidak cocok dengan daftar berkasnya")
	}
	m.Digest = ManifestDigest(b)
	return &m, nil
}

// Bytes is the canonical JSON of the manifest: the bytes that are signed and packed. Empty lists and maps are
// written as [] and {}; files are sorted by path; built.at is UTC.
func (m *Manifest) Bytes() []byte {
	c := *m
	if c.Requires == nil {
		c.Requires = map[string]string{}
	}
	if c.Changelog == nil {
		c.Changelog = map[string]string{"id": "", "en": ""}
	}
	c.Hooks = nonNil(c.Hooks)
	c.Models = nonNil(c.Models)
	c.DataSteps = nonNil(c.DataSteps)
	c.Files = append(nonNil[File](nil), m.Files...)
	sort.Slice(c.Files, func(i, j int) bool { return c.Files[i].Path < c.Files[j].Path })
	c.Built.At = c.Built.At.UTC()
	b, err := json.Marshal(&c)
	if err != nil {
		panic("pkg: manifest does not marshal: " + err.Error()) // only plain types; cannot happen
	}
	return b
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// TreeHash is "sha256:" + hex over the sorted "path\x00sha256\n" lines: the content checksum the lock pins.
func TreeHash(files []File) string {
	fs := append([]File(nil), files...)
	sort.Slice(fs, func(i, j int) bool { return fs[i].Path < fs[j].Path })
	h := sha256.New()
	for _, f := range fs {
		io.WriteString(h, f.Path+"\x00"+f.SHA256+"\n")
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}
