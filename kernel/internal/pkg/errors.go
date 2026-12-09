// Package pkg reads, verifies, builds and signs .rkpkg app packages (contract 0004 §1, §8).
package pkg

import (
	"errors"
	"fmt"
)

// Error codes (contract 0004, Error codes).
const (
	CodeUnsigned     = "package_unsigned"
	CodeBadSignature = "package_bad_signature"
	CodeRevokedKey   = "package_revoked_key"
	CodeTampered     = "package_tampered"
	CodeMismatch     = "package_mismatch"
	CodeBadEntry     = "package_bad_entry"
	CodeMissing      = "package_missing"
	CodeNotCached    = "package_not_cached"
	CodeFetch        = "package_fetch_unavailable"
	CodeYanked       = "package_yanked"
)

// Error is a package refusal.
type Error struct {
	Code string // one of the Code* constants
	Msg  string // Indonesian, for people
	Path string // archive path or unit name, when there is one
}

func (e *Error) Error() string {
	if e.Path != "" {
		return e.Code + ": " + e.Path + ": " + e.Msg
	}
	return e.Code + ": " + e.Msg
}

func errf(code, path, format string, a ...any) *Error {
	return &Error{Code: code, Path: path, Msg: fmt.Sprintf(format, a...)}
}

// CodeOf returns the code of a *Error in err's chain, or "".
func CodeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}
