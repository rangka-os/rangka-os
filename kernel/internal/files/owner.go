package files

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/s3"
)

// OwnerKey is the object under the prefix that names the database owning it: <prefix>.rangka-owner (contract 0097
// §6). No blob key can be it: an org directory never starts with a dot.
const OwnerKey = ".rangka-owner"

// EnvAdopt lets serve take over a prefix another database claimed (RANGKA_S3_ADOPT=1): only when this database
// replaces the one that wrote it. files migrate has --adopt-bucket, restore --into-live-bucket.
const EnvAdopt = "RANGKA_S3_ADOPT"

// ErrForeignPrefix matches the error of Claim when the prefix's owner marker names another database.
var ErrForeignPrefix = errors.New("files: the s3 prefix belongs to another database")

// Owner is the database a store's prefix must belong to.
type Owner struct {
	ID       string // store.InstallationID: in no archive, so a restored copy has its own
	Database string // the database's name, for the marker's reader only
	Adopt    bool   // rewrite a marker that names another database
	Override string // how the operator adopts, named in the refusal (RANGKA_S3_ADOPT=1, --adopt-bucket, …)
}

// Marker is the content of the owner marker.
type Marker struct {
	Installation string    `json:"installation"`
	Database     string    `json:"database,omitempty"`
	ClaimedAt    time.Time `json:"claimed_at"`
}

// ForeignError is the refusal of a prefix another database owns.
type ForeignError struct {
	Root     string
	Marker   *Marker // nil: the marker is unreadable
	Override string
}

func (e *ForeignError) Error() string {
	who := "a marker this kernel cannot read"
	if e.Marker != nil {
		who = fmt.Sprintf("installation %s", e.Marker.Installation)
		if e.Marker.Database != "" {
			who += fmt.Sprintf(" (database %q)", e.Marker.Database)
		}
		if !e.Marker.ClaimedAt.IsZero() {
			who += ", claimed " + e.Marker.ClaimedAt.Format(time.RFC3339)
		}
	}
	s := fmt.Sprintf("files: %s belongs to another database: %s%s names %s. Two databases must never share one prefix: this one would delete the other's files. Set RANGKA_S3_FILES_PREFIX to this database's own prefix", e.Root, e.Root, OwnerKey, who)
	if e.Override != "" {
		s += ", or use " + e.Override + " only when this database replaces the one that wrote it (the bucket survived, the database did not)"
	}
	return s
}

// Is makes a ForeignError match ErrForeignPrefix.
func (e *ForeignError) Is(target error) bool { return target == ErrForeignPrefix }

type ownState struct {
	mu      sync.Mutex
	owner   *Owner
	claimed bool
}

// SetOwner makes the store's writes and deletes wait for the prefix to be this database's: the first Put or Delete
// claims it (Claim) unless a Claim already succeeded. A store without an owner (backup, a read-only migrate) never
// claims.
func (s *S3) SetOwner(o Owner) {
	s.own.mu.Lock()
	defer s.own.mu.Unlock()
	s.own.owner, s.own.claimed = &o, false
}

// ReadOwner returns the prefix's owner marker: nil without one, an error when the marker cannot be read or parsed.
func (s *S3) ReadOwner(ctx context.Context) (*Marker, error) {
	rc, err := s.c.Get(ctx, s.prefix+OwnerKey, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, 64<<10))
	if err != nil {
		return nil, err
	}
	var m Marker
	if err := json.Unmarshal(b, &m); err != nil || m.Installation == "" {
		return nil, &ForeignError{Root: s.Root()}
	}
	return &m, nil
}

// Claim makes sure the prefix belongs to the owner SetOwner named, once per store:
//   - no marker (a new prefix, or one written before markers): it is written with If-None-Match: *, so of two
//     databases claiming at once only one wins (a store without conditional writes: a plain write, see contract
//     0097 §6 for that residual);
//   - a marker naming the owner: nothing to do;
//   - a marker naming another database (or unreadable): an error matching ErrForeignPrefix, unless Owner.Adopt,
//     which rewrites it.
func (s *S3) Claim(ctx context.Context) error {
	s.own.mu.Lock()
	defer s.own.mu.Unlock()
	if s.own.owner == nil {
		return errors.New("files: no owner to claim the s3 prefix for")
	}
	if s.own.claimed {
		return nil
	}
	m, err := s.ReadOwner(ctx)
	var fe *ForeignError
	switch {
	case errors.As(err, &fe) && s.own.owner.Adopt: // unreadable: adopt overwrites
	case errors.As(err, &fe):
		fe.Override = s.own.owner.Override
		return fe
	case err != nil:
		return fmt.Errorf("files: read the owner of %s: %w", s.Root(), err)
	case m != nil && m.Installation == s.own.owner.ID:
		s.own.claimed = true
		return nil
	case m != nil && !s.own.owner.Adopt:
		return &ForeignError{Root: s.Root(), Marker: m, Override: s.own.owner.Override}
	}
	mine := Marker{Installation: s.own.owner.ID, Database: s.own.owner.Database, ClaimedAt: time.Now().UTC().Truncate(time.Second)}
	b, _ := json.Marshal(mine)
	sum := sha256.Sum256(b)
	h := s3.PutHeaders{ContentType: "application/json"}
	key := s.prefix + OwnerKey
	if m != nil || fe != nil { // adopting
		err = s.c.Put(ctx, key, bytes.NewReader(b), int64(len(b)), hex.EncodeToString(sum[:]), h)
	} else {
		err = s.c.PutIfAbsent(ctx, key, bytes.NewReader(b), int64(len(b)), hex.EncodeToString(sum[:]), h)
		if errors.Is(err, s3.ErrConditionalUnsupported) {
			err = s.c.Put(ctx, key, bytes.NewReader(b), int64(len(b)), hex.EncodeToString(sum[:]), h)
		}
		if errors.Is(err, s3.ErrExists) {
			// claimed meanwhile, by another database or by this one (a retry after a lost reply)
			got, rerr := s.ReadOwner(ctx)
			switch {
			case errors.As(rerr, &fe):
				fe.Override = s.own.owner.Override
				return fe
			case rerr != nil:
				return fmt.Errorf("files: read the owner of %s: %w", s.Root(), rerr)
			case got == nil:
				return fmt.Errorf("files: claim %s: the owner marker was written and removed at once; try again", s.Root())
			case got.Installation != s.own.owner.ID:
				return &ForeignError{Root: s.Root(), Marker: got, Override: s.own.owner.Override}
			}
			err = nil
		}
	}
	if err != nil {
		return fmt.Errorf("files: claim %s: %w", s.Root(), err)
	}
	s.own.claimed = true
	return nil
}

// ready claims the prefix before a write or delete when an owner is set.
func (s *S3) ready(ctx context.Context) error {
	s.own.mu.Lock()
	need := s.own.owner != nil && !s.own.claimed
	s.own.mu.Unlock()
	if !need {
		return nil
	}
	return s.Claim(ctx)
}

// AdoptFromEnv reads RANGKA_S3_ADOPT (1, true, yes, on).
func AdoptFromEnv(getenv func(string) string) bool {
	switch strings.ToLower(strings.TrimSpace(getenv(EnvAdopt))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// Claimer is a store whose prefix names the database owning it (the s3 driver).
type Claimer interface {
	Store
	SetOwner(Owner)
	ReadOwner(ctx context.Context) (*Marker, error)
	Claim(ctx context.Context) error
	Empty(ctx context.Context) (bool, error)
}

var _ Claimer = (*S3)(nil)
