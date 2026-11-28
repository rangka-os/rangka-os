package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
)

// Blob names one stored blob.
type Blob struct{ Org, Sum string }

// MigrateOptions tune Migrate.
type MigrateOptions struct {
	// Verify reads back a blob already at the target and hashes it, instead of trusting its size.
	Verify bool
	// DeleteSource removes a source blob once its copy at the target is verified: hashed on the way in, or read
	// back and hashed when it was already there.
	DeleteSource bool
	// Progress is told about each blob (nil: silent).
	Progress func(b Blob, what string)
}

// MigrateReport counts what Migrate did. Failed holds one line per blob that could not be moved.
type MigrateReport struct {
	Copied, Skipped, Deleted int
	Bytes                    int64
	Failed                   []string
}

// Migrate copies blobs from one store to another (rangka files migrate, contract 0097 §5). It is idempotent and so
// resumable: a blob already at the target with the source's size (with Verify, the right hash) is skipped. Every
// copied blob is hashed as it is written and must equal its name. A failing blob is reported in Failed and the
// rest are still tried; the error is only for a cancelled context.
func Migrate(ctx context.Context, blobs []Blob, from, to Store, o MigrateOptions) (MigrateReport, error) {
	var rep MigrateReport
	want := map[Blob]bool{}
	for _, b := range blobs {
		want[b] = true
	}
	say := func(b Blob, what string) {
		if o.Progress != nil {
			o.Progress(b, what)
		}
	}
	failed := func(b Blob, format string, args ...any) {
		line := fmt.Sprintf("%s/%s: ", b.Org, b.Sum) + fmt.Sprintf(format, args...)
		rep.Failed = append(rep.Failed, line)
		say(b, "failed: "+fmt.Sprintf(format, args...))
	}
	for _, b := range blobs {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		srcSize, err := from.Stat(b.Org, b.Sum)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				// already moved by an earlier run with DeleteSource: fine when the target has it
				if _, terr := to.Stat(b.Org, b.Sum); terr == nil {
					rep.Skipped++
					say(b, "skipped (only at the target)")
					continue
				}
				failed(b, "missing at the source and at the target")
				continue
			}
			failed(b, "source: %v", err)
			continue
		}
		have, err := to.Stat(b.Org, b.Sum)
		verified := false
		switch {
		case err == nil && have == srcSize && (!o.Verify || hashOK(to, b) == nil):
			verified = o.Verify
			rep.Skipped++
			say(b, "skipped (already at the target)")
		case err != nil && !errors.Is(err, os.ErrNotExist):
			failed(b, "target: %v", err)
			continue
		default:
			if err == nil { // wrong size or hash at the target: replace it
				if derr := to.Delete(b.Org, b.Sum); derr != nil {
					failed(b, "target holds a bad copy that could not be removed: %v", derr)
					continue
				}
			}
			n, err := copyBlob(from, to, b, want)
			if err != nil {
				failed(b, "%v", err)
				continue
			}
			verified = true // Put hashed what it stored, and the S3 driver's write is signed with that hash
			rep.Copied++
			rep.Bytes += n
			say(b, "copied")
		}
		if o.DeleteSource {
			if !verified {
				if err := hashOK(to, b); err != nil {
					failed(b, "the target copy did not check out (%v); the source was kept", err)
					continue
				}
			}
			if err := from.Delete(b.Org, b.Sum); err != nil {
				failed(b, "delete source: %v", err)
				continue
			}
			rep.Deleted++
		}
	}
	return rep, nil
}

// copyBlob streams one blob and checks the hash the target computed against its name. A source whose bytes hash
// to another name leaves a stray blob at the target, which is removed unless another wanted blob has that name.
func copyBlob(from, to Store, b Blob, want map[Blob]bool) (int64, error) {
	src, err := from.Open(b.Org, b.Sum)
	if err != nil {
		return 0, fmt.Errorf("open source: %w", err)
	}
	defer src.Close()
	sum, n, err := to.Put(b.Org, src)
	if err != nil {
		return 0, fmt.Errorf("write target: %w", err)
	}
	if sum != b.Sum {
		if !want[Blob{b.Org, sum}] {
			to.Delete(b.Org, sum)
		}
		return 0, fmt.Errorf("the source bytes hash to %s, not to their name: the source blob is damaged", sum)
	}
	return n, nil
}

// hashOK reads a stored blob and compares its SHA-256 with its name.
func hashOK(s Store, b Blob) error {
	f, err := s.Open(b.Org, b.Sum)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != b.Sum {
		return fmt.Errorf("hashes to %s", got)
	}
	return nil
}
