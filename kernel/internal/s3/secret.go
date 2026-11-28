package s3

import (
	"encoding/json"
	"fmt"
)

// Secret holds a credential so that no fmt verb, JSON encoding or nesting prints it (review 18.14a N2): its methods
// print "***", and printed without them (an unexported field, where fmt calls no method) it is a struct holding only
// a pointer, which fmt shows as an address.
type Secret struct{ v *string }

// NewSecret wraps a credential; "" is an empty secret.
func NewSecret(s string) Secret {
	if s == "" {
		return Secret{}
	}
	return Secret{v: &s}
}

// Reveal returns the credential, for signing only.
func (s Secret) Reveal() string {
	if s.v == nil {
		return ""
	}
	return *s.v
}

// Empty reports whether no credential is held.
func (s Secret) Empty() bool { return s.v == nil || *s.v == "" }

func (s Secret) mask() string {
	if s.Empty() {
		return ""
	}
	return "***"
}

// String masks the credential.
func (s Secret) String() string { return s.mask() }

// GoString masks the credential.
func (s Secret) GoString() string { return `s3.Secret("` + s.mask() + `")` }

// Format masks the credential for every verb.
func (s Secret) Format(f fmt.State, _ rune) { fmt.Fprint(f, s.mask()) }

// MarshalJSON masks the credential.
func (s Secret) MarshalJSON() ([]byte, error) { return json.Marshal(s.mask()) }
