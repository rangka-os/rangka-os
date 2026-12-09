package connkit

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func scaffolded(t *testing.T, name string) string {
	t.Helper()
	files, err := Scaffold(name, NewOptions{})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), name)
	if err := WriteScaffold(dir, files); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestPackDeterministicAndVerifies(t *testing.T) {
	a := scaffolded(t, "acme")
	b := scaffolded(t, "acme")
	os.MkdirAll(filepath.Join(a, ".git"), 0o755)
	os.WriteFile(filepath.Join(a, ".git", "HEAD"), []byte("ref"), 0o644)
	os.Chtimes(filepath.Join(a, "README.md"), time.Now(), time.Date(2011, 1, 1, 0, 0, 0, 0, time.UTC))
	var pa, pb bytes.Buffer
	m, notes, err := Pack(a, "", &pa)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Pack(b, "", &pb); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(pa.Bytes(), pb.Bytes()) {
		t.Fatal("the same folder packs to different bytes")
	}
	if len(notes) != 1 || notes[0] != "left out .git" {
		t.Fatalf("notes %v", notes)
	}
	if m.Name != "acme" || m.Version != "0.1.0" || m.Schema != "0.5" || len(m.Files) != 5 || m.Files[0].Path != "README.md" {
		t.Fatalf("manifest %+v", m)
	}
	// entries: the manifest first, then sorted, fixed time and owner
	gz, _ := gzip.NewReader(bytes.NewReader(pa.Bytes()))
	if !gz.ModTime.IsZero() || gz.Name != "" {
		t.Fatalf("gzip header %+v", gz.Header)
	}
	tr := tar.NewReader(gz)
	var got []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if !h.ModTime.Equal(packTime) || h.Uid != 0 || h.Uname != "" || h.Mode != 0o644 {
			t.Fatalf("header %+v", h)
		}
		got = append(got, h.Name)
	}
	want := "acme/rangka-connector.json acme/README.md acme/connector.rk acme/fixtures/expect.json acme/fixtures/get_item.json acme/fixtures/item_changed.json"
	if strings.Join(got, " ") != want {
		t.Fatalf("entries %v", got)
	}
	vm, err := Verify(bytes.NewReader(pa.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if vm.Name != "acme" || len(vm.Files) != 5 {
		t.Fatalf("verify %+v", vm)
	}
}

func TestPackRefuses(t *testing.T) {
	cases := map[string]func(dir string){
		"looks like a secret": func(dir string) { os.WriteFile(filepath.Join(dir, ".env"), []byte("K=v"), 0o644) },
		"looks like a secret ": func(dir string) {
			os.WriteFile(filepath.Join(dir, "fixtures", "client.pem"), []byte("x"), 0o644)
		},
		"holds a private key": func(dir string) {
			os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x\n-----BEGIN RSA PRIVATE KEY-----\nMII\n"), 0o644)
		},
		"holds a private key ": func(dir string) {
			os.WriteFile(filepath.Join(dir, "fixtures", "id"), []byte("-----BEGIN OPENSSH PRIVATE KEY-----\n"), 0o644)
		},
		"holds a private key  ": func(dir string) {
			os.WriteFile(filepath.Join(dir, "bundle.bin"), []byte{0x30, 0x82, 0x0a, 0x00, 0x02, 0x01, 0x03, 0x30, 0x82}, 0o644)
		},
		"is an archive": func(dir string) { os.WriteFile(filepath.Join(dir, "acme-0.1.0.tar.gz"), []byte("x"), 0o644) },
		"is a symlink":  func(dir string) { os.Symlink("/etc/passwd", filepath.Join(dir, "fixtures", "leak.json")) },
		"validator error": func(dir string) {
			os.WriteFile(filepath.Join(dir, "connector.rk"), []byte("name: acme\nlabel: {id: A}\nversion: 0.1.0\nbogus: 1\n"), 0o644)
		},
	}
	for want, mutate := range cases {
		dir := scaffolded(t, "acme")
		mutate(dir)
		var buf bytes.Buffer
		if _, _, err := Pack(dir, "", &buf); err == nil || !strings.Contains(err.Error(), strings.TrimSpace(want)) {
			t.Fatalf("%s: err = %v", want, err)
		}
		if buf.Len() != 0 {
			t.Fatalf("%s: wrote %d bytes", want, buf.Len())
		}
	}
}

// archive builds a tar.gz from entries in order (name, body) with a manifest computed from manifestFiles.
func archive(t *testing.T, entries [][2]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: e[0], Size: int64(len(e[1])), Mode: 0o644})
		tw.Write([]byte(e[1]))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestVerifyRefuses(t *testing.T) {
	dir := scaffolded(t, "acme")
	rk, _ := os.ReadFile(filepath.Join(dir, "connector.rk"))
	manifest := func(files ...string) string {
		out := `{"name": "acme", "version": "0.1.0", "schema": "0.5", "files": [`
		for i := 0; i < len(files); i += 2 {
			if i > 0 {
				out += ","
			}
			out += `{"path": "` + files[i] + `", "size": ` + strconv.Itoa(len(files[i+1])) + `, "sha256": "` + sha(files[i+1]) + `"}`
		}
		return out + "]}"
	}
	good := manifest("connector.rk", string(rk))
	if _, err := Verify(bytes.NewReader(archive(t, [][2]string{{"acme/rangka-connector.json", good}, {"acme/connector.rk", string(rk)}}))); err != nil {
		t.Fatalf("a good archive: %v", err)
	}
	cases := map[string][][2]string{
		"not <name>/rangka-connector.json": {{"acme/connector.rk", string(rk)}},
		"not a clean path":                 {{"acme/rangka-connector.json", good}, {"acme/../evil", "x"}},
		"not in the manifest":              {{"acme/rangka-connector.json", good}, {"acme/connector.rk", string(rk)}, {"acme/extra.txt", "x"}},
		"does not match the manifest":      {{"acme/rangka-connector.json", good}, {"acme/connector.rk", string(rk) + "#"}},
		"does not hold it":                 {{"acme/rangka-connector.json", good}},
		"looks like a secret":              {{"acme/rangka-connector.json", good}, {"acme/.env", "K=v"}},
		"validator error": {{"acme/rangka-connector.json", manifest("connector.rk", "name: acme\nversion: 0.1.0\n")},
			{"acme/connector.rk", "name: acme\nversion: 0.1.0\n"}},
	}
	for want, entries := range cases {
		if _, err := Verify(bytes.NewReader(archive(t, entries))); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: err = %v", want, err)
		}
	}
	if _, err := Verify(strings.NewReader("not gzip")); err == nil {
		t.Fatal("garbage verified")
	}
}

func TestPackRefusesAnOutputInsideTheFolder(t *testing.T) {
	dir := scaffolded(t, "acme")
	for _, dest := range []string{filepath.Join(dir, "acme-0.1.0.tar.gz"), filepath.Join(dir, "fixtures", "a.tgz")} {
		var buf bytes.Buffer
		if _, _, err := Pack(dir, dest, &buf); !errors.Is(err, ErrOutputInside) || buf.Len() != 0 {
			t.Fatalf("%s: err = %v, %d bytes", dest, err, buf.Len())
		}
	}
	// next to the folder is fine, and packing twice gives the same bytes
	var a, b bytes.Buffer
	if _, _, err := Pack(dir, filepath.Join(filepath.Dir(dir), "acme-0.1.0.tar.gz"), &a); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Pack(dir, filepath.Join(filepath.Dir(dir), "acme-0.1.0.tar.gz"), &b); err != nil || !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatalf("second pack: %v", err)
	}
	// a sibling folder whose name starts with the folder's is not inside it
	if _, _, err := Pack(dir, dir+"-out.tar.gz", &bytes.Buffer{}); err != nil {
		t.Fatalf("sibling: %v", err)
	}
}

func TestVerifyRefusesAPrivateKey(t *testing.T) {
	dir := scaffolded(t, "acme")
	rk, _ := os.ReadFile(filepath.Join(dir, "connector.rk"))
	key := "-----BEGIN EC PRIVATE KEY-----\nx\n"
	man := `{"name": "acme", "version": "0.1.0", "schema": "0.5", "files": [{"path": "connector.rk", "size": ` + strconv.Itoa(len(rk)) +
		`, "sha256": "` + sha(string(rk)) + `"}, {"path": "notes.txt", "size": ` + strconv.Itoa(len(key)) + `, "sha256": "` + sha(key) + `"}]}`
	_, err := Verify(bytes.NewReader(archive(t, [][2]string{{"acme/rangka-connector.json", man}, {"acme/connector.rk", string(rk)}, {"acme/notes.txt", key}})))
	if err == nil || !strings.Contains(err.Error(), "holds a private key") {
		t.Fatalf("err = %v", err)
	}
}
