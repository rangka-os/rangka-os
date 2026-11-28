package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
	"github.com/rangka-os/rangka-os/kernel/internal/s3"
)

// Environment of the backup target (contract 0097 §1, §6).
const (
	EnvS3Bucket = "RANGKA_S3_BACKUP_BUCKET"
	EnvS3Prefix = "RANGKA_S3_BACKUP_PREFIX"
)

// DefaultPartMB is the multipart part size of an upload, in MiB.
const DefaultPartMB = 16

// S3Target keeps archives in a bucket under a prefix.
type S3Target struct {
	C      *s3.Client
	Prefix string
}

// S3TargetFromEnv is the backup bucket: RANGKA_S3_* with RANGKA_S3_BACKUP_BUCKET (default RANGKA_S3_BUCKET) and
// RANGKA_S3_BACKUP_PREFIX (default backups/).
func S3TargetFromEnv(getenv func(string) string, o s3.Options) (*S3Target, error) {
	cfg, err := s3.FromEnv(getenv)
	if err != nil {
		return nil, err
	}
	if b := strings.TrimSpace(getenv(EnvS3Bucket)); b != "" {
		cfg.Bucket = b
	}
	c, err := s3.New(cfg, o)
	if err != nil {
		return nil, err
	}
	prefix := "backups/"
	if p := strings.TrimSpace(getenv(EnvS3Prefix)); p != "" {
		prefix = p
	}
	if !strings.HasSuffix(prefix, "/") || strings.HasPrefix(prefix, "/") || strings.Contains(prefix, "..") {
		return nil, fmt.Errorf("backup: %s %q must end with / (and not start with /)", EnvS3Prefix, prefix)
	}
	return &S3Target{C: c, Prefix: prefix}, nil
}

// Archive is one archive in the bucket.
type Archive struct {
	Name  string    // rangka-<org>-<YYYYMMDD-HHMMSS>.tar.gz, or rangka-_all-<…> for the whole database
	Org   string    // the org; "" for a whole-database archive
	Whole bool      // a whole-database archive
	At    time.Time // from the name (UTC)
	Size  int64
}

var archiveRe = regexp.MustCompile(`^rangka-(.+)-([0-9]{8}-[0-9]{6})\.tar\.gz$`)

// WholeMarker names whole-database archives in a bucket. It starts with "_", which no org id may (auth.ReservedOrgID,
// and files' org directory rule), so an org's archives and the whole database's never share a name or a retention
// scope (review 18.14a M1).
const WholeMarker = "_all"

// underscoreOrg prefixes the archive scope of an existing org whose id starts with "_".
const underscoreOrg = "_o."

// ArchiveName is the bucket name of an archive of org ("" = the whole database) taken at t.
func ArchiveName(org string, t time.Time) string {
	switch {
	case org == "":
		org = WholeMarker
	case strings.HasPrefix(org, "_"):
		// an org created before "_" ids were reserved keeps working (review 18.14a N4): its scope is "_o." + id
		org = underscoreOrg + org
	}
	return fmt.Sprintf("rangka-%s-%s.tar.gz", org, t.UTC().Format("20060102-150405"))
}

// parseArchive reads an archive name; ok is false for other objects.
func parseArchive(name string) (Archive, bool) {
	m := archiveRe.FindStringSubmatch(name)
	if m == nil || strings.ContainsAny(name, "/\\") {
		return Archive{}, false
	}
	at, err := time.Parse("20060102-150405", m[2])
	if err != nil {
		return Archive{}, false
	}
	if org, ok := strings.CutPrefix(m[1], underscoreOrg); ok {
		if !strings.HasPrefix(org, "_") {
			return Archive{}, false // only "_…" ids are written this way, so each org has one name
		}
		return Archive{Name: name, Org: org, At: at}, true
	}
	if strings.HasPrefix(m[1], "_") && m[1] != WholeMarker {
		return Archive{}, false
	}
	if m[1] == WholeMarker {
		return Archive{Name: name, Whole: true, At: at}, true
	}
	return Archive{Name: name, Org: m[1], At: at}, true
}

// Write streams an archive (Write, unchanged format) into a multipart upload of <prefix><name>: one part is in
// memory at a time, and a failed archive aborts the upload, so no partial archive is ever stored (contract 0097 §6).
func (t *S3Target) Write(ctx context.Context, db *pg.Pool, name string, o Options, partMB int) (*Manifest, int64, error) {
	a, ok := parseArchive(name)
	if !ok || a.Whole != (o.Org == "") || a.Org != o.Org {
		return nil, 0, fmt.Errorf("backup: %q is not an archive name for this scope (org %q)", name, o.Org)
	}
	if partMB <= 0 {
		partMB = DefaultPartMB
	}
	if partMB < s3.MinPartSize>>20 || partMB > 5<<10 {
		return nil, 0, fmt.Errorf("backup: part size %d MiB: use 5 to 5120", partMB)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr, pw := io.Pipe()
	var m *Manifest
	done := make(chan error, 1)
	go func() {
		var err error
		m, err = Write(ctx, db, pw, o)
		pw.CloseWithError(err) // nil: the upload reads EOF and completes; else it reads err and aborts
		done <- err
	}()
	size, uerr := t.C.Upload(ctx, t.Prefix+name, pr, partMB<<20, s3.PutHeaders{ContentType: "application/gzip"})
	if uerr != nil {
		cancel()
		pr.CloseWithError(uerr) // unblock the writer
	}
	werr := <-done
	if uerr != nil {
		return nil, 0, uerr
	}
	if werr != nil {
		return nil, 0, werr
	}
	return m, size, nil
}

// List returns the archives in the bucket, newest first.
func (t *S3Target) List(ctx context.Context) ([]Archive, error) {
	var out []Archive
	err := t.C.List(ctx, t.Prefix, 0, func(o s3.Object) error {
		name := strings.TrimPrefix(o.Key, t.Prefix)
		a, ok := parseArchive(name)
		if !ok {
			return nil
		}
		a.Size = o.Size
		out = append(out, a)
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.After(out[j].At)
		}
		return out[i].Name > out[j].Name
	})
	return out, err
}

// Retain deletes old archives of one scope (org, or "" for the whole database): an archive goes when it is not among
// the newest keep and, when keepDays > 0, is older than keepDays. keep 0 with keepDays 0 deletes nothing. The archive
// named current is never deleted, nor any object that is not an archive of exactly this scope (contract 0097 §6).
func (t *S3Target) Retain(ctx context.Context, org string, keep, keepDays int, now time.Time, current string) ([]string, error) {
	if keep < 0 || keepDays < 0 {
		return nil, errors.New("backup: --keep and --keep-days cannot be negative")
	}
	if keep == 0 && keepDays == 0 {
		return nil, nil
	}
	all, err := t.List(ctx)
	if err != nil {
		return nil, err
	}
	var deleted []string
	n := 0
	for _, a := range all {
		if a.Whole != (org == "") || a.Org != org {
			continue
		}
		n++
		if a.Name == current {
			continue
		}
		if keep > 0 && n <= keep {
			continue
		}
		if keepDays > 0 && now.Sub(a.At) <= time.Duration(keepDays)*24*time.Hour {
			continue
		}
		if err := t.C.Delete(ctx, t.Prefix+a.Name); err != nil {
			return deleted, err
		}
		deleted = append(deleted, a.Name)
	}
	return deleted, nil
}

// Download writes the archive name to dst (created 0600, must not exist) and checks its size against the bucket's.
func (t *S3Target) Download(ctx context.Context, name, dst string) (int64, error) {
	if _, ok := parseArchive(name); !ok {
		return 0, fmt.Errorf("backup: %q is not an archive name (rangka-<org|all>-<YYYYMMDD-HHMMSS>.tar.gz; rangka backup list shows them)", name)
	}
	key := t.Prefix + name
	obj, err := t.C.Head(ctx, key)
	if err != nil {
		return 0, err
	}
	body, err := t.C.Get(ctx, key, 0)
	if err != nil {
		return 0, err
	}
	defer body.Close()
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != obj.Size {
		err = fmt.Errorf("backup: %s: read %d of %d bytes", name, n, obj.Size)
	}
	if err != nil {
		os.Remove(dst)
		return 0, err
	}
	return n, nil
}
